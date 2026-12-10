package app

// 回归断言：flow 族 schema 必须真的被建出来。
//
// 拆包（feat/113-split-flow）把 flow 的 DDL 从 core 迁到 internal/flow，core 不得 import flow，
// 调用点因此上移到组合根 app：app.Migrate（离线/重建路径）与 app.OpenStore（普通启动路径）
// 都在 core 迁移之后调 flow.MigrateSchema。这两个入口一旦漏调，空库起引擎第一次调 flow 接口
// 就是 relation "flow_runs" does not exist。
//
// 表名、列名、索引名全部从各自的 DDL 真源解析出来（flow.FlowV2SQL() 与
// internal/flow/flow_v2_handoff.go 的 migrateFlowHandoffSchema），不许凭印象写死——
// 真源改了断言跟着改，写死的断言只会假绿。

import (
	"context"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"yk-tako-eino/internal/flow"
	"yk-tako-eino/internal/testpg"
)

// migrateFlowRedisURL 是 app 组合根 OpenStore 用的测试 Redis（与 app_test 包同款实例）。
const migrateFlowRedisURL = "redis://127.0.0.1:6390/1"

// TestMigrateCreatesFlowV2Schema 覆盖离线/重建路径：空库上调 app.Migrate，
// flow 表与 Task↔Flow 横切结构都要在，第二次调还必须幂等。
func TestMigrateCreatesFlowV2Schema(t *testing.T) {
	db := openMigrateFlowDB(t)
	if err := Migrate(context.Background(), db, MigrationHooks()); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	assertFlowV2Tables(t, db)
	assertFlowHandoffStructures(t, db)

	if err := Migrate(context.Background(), db, MigrationHooks()); err != nil {
		t.Fatalf("第二次 Migrate 应幂等: %v", err)
	}
	assertFlowV2Tables(t, db)
	assertFlowHandoffStructures(t, db)
}

// TestOpenStoreCreatesFlowV2Schema 覆盖普通启动路径：app.OpenStore 成功后
// flow 族 schema 必须已经在库里（core 迁移 → flow 迁移的顺序由组合根保证）。
func TestOpenStoreCreatesFlowV2Schema(t *testing.T) {
	dsn := createMigrateFlowDB(t)
	store, err := OpenStore(context.Background(), migrateFlowRedisURL, dsn,
		300*time.Second, 30*time.Second, MigrationHooks())
	if err != nil {
		t.Fatalf("app.OpenStore: %v", err)
	}
	defer store.Close()
	assertFlowV2Tables(t, store.Postgres())
	assertFlowHandoffStructures(t, store.Postgres())
}

// createMigrateFlowDB 建一次性空库并挂 DROP cleanup；返回业务库 DSN。
func createMigrateFlowDB(t *testing.T) string {
	t.Helper()
	dbName, err := testpg.NewName()
	if err != nil {
		t.Fatal(err)
	}
	admin, err := gorm.Open(postgres.Open(testPGAdminDSN), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatalf("连 5433: %v", err)
	}
	if err := admin.Exec("CREATE DATABASE " + dbName).Error; err != nil {
		t.Fatalf("CREATE DATABASE: %v", err)
	}
	testpg.RegisterDrop(t, admin, dbName)
	return testPGDSN(dbName)
}

// openMigrateFlowDB 建一次性空库并连上，返回业务库连接。
func openMigrateFlowDB(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(postgres.Open(createMigrateFlowDB(t)), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if sqlDB, err := db.DB(); err == nil {
			sqlDB.Close()
		}
	})
	return db
}

// flowCreateTableRe 从 FlowV2SQL() 里解析 CREATE TABLE 的表名（可带 schema 前缀）。
var flowCreateTableRe = regexp.MustCompile(`(?i)CREATE\s+TABLE\s+(?:IF\s+NOT\s+EXISTS\s+)?([A-Za-z_][A-Za-z0-9_]*(?:\.[A-Za-z_][A-Za-z0-9_]*)?)`)

// flowV2TableNames 从 flow.FlowV2SQL()（flow_v2_schema.sql + flow_v2_role.sql 的 embed 真源）
// 里解析出全部建表名。一个都没解析出来就是断言空转，直接判红。
func flowV2TableNames(t *testing.T) []string {
	t.Helper()
	var out []string
	seen := map[string]bool{}
	for _, m := range flowCreateTableRe.FindAllStringSubmatch(flow.FlowV2SQL(), -1) {
		name := m[1]
		if seen[name] {
			continue
		}
		seen[name] = true
		out = append(out, name)
	}
	if len(out) == 0 {
		t.Fatal("FlowV2SQL() 里没解析出 CREATE TABLE：表名断言会空转")
	}
	return out
}

// assertFlowV2Tables 逐个查库确认 FlowV2SQL() 声明的表都在（to_regclass 查真实 catalog）。
func assertFlowV2Tables(t *testing.T, db *gorm.DB) {
	t.Helper()
	for _, name := range flowV2TableNames(t) {
		schema, table := "public", name
		if i := strings.IndexByte(name, '.'); i >= 0 {
			schema, table = name[:i], name[i+1:]
		}
		var exists bool
		if err := db.Raw(`SELECT to_regclass(?) IS NOT NULL`, schema+"."+table).Row().Scan(&exists); err != nil {
			t.Fatalf("查表 %s: %v", name, err)
		}
		if !exists {
			t.Errorf("flow 表 %s 不存在：FlowV2SQL() 声明了它，迁移没建出来", name)
		}
	}
}

// flowHandoffColumnRe / flowHandoffIndexRe 从 migrateFlowHandoffSchema 的 DDL 里取列名与索引名。
var (
	flowHandoffColumnRe = regexp.MustCompile(`(?i)ALTER\s+TABLE\s+([A-Za-z_][A-Za-z0-9_]*)\s+ADD\s+COLUMN\s+IF\s+NOT\s+EXISTS\s+([A-Za-z_][A-Za-z0-9_]*)`)
	flowHandoffIndexRe  = regexp.MustCompile(`(?i)CREATE\s+(UNIQUE\s+)?INDEX\s+IF\s+NOT\s+EXISTS\s+([A-Za-z_][A-Za-z0-9_]*)\s+ON\s+([A-Za-z_][A-Za-z0-9_]*)\s*\(`)
)

// flowHandoffDDL 从 internal/flow/flow_v2_handoff.go 的 migrateFlowHandoffSchema 里取出 DDL 原文。
func flowHandoffDDL(t *testing.T) []string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "flow", "flow_v2_handoff.go"))
	if err != nil {
		t.Fatalf("读 flow_v2_handoff.go: %v", err)
	}
	src := string(raw)
	const marker = "func migrateFlowHandoffSchema("
	start := strings.Index(src, marker)
	if start < 0 {
		t.Fatal("flow_v2_handoff.go 里找不到 migrateFlowHandoffSchema")
	}
	body := src[start:]
	if next := strings.Index(body[1:], "\nfunc "); next >= 0 {
		body = body[:next+1]
	}
	var ddls []string
	for _, m := range regexp.MustCompile("`([^`]*)`").FindAllStringSubmatch(body, -1) {
		ddls = append(ddls, m[1])
	}
	if len(ddls) == 0 {
		t.Fatal("migrateFlowHandoffSchema 里没解析出 DDL：横切结构断言会空转")
	}
	return ddls
}

// assertFlowHandoffStructures 确认 Task↔Flow 横切结构在库里：migrateFlowHandoffSchema 补的列、
// 普通索引与唯一索引（唯一索引是这条迁移独有的产物——core 的 AutoMigrate 不会建它）。
func assertFlowHandoffStructures(t *testing.T, db *gorm.DB) {
	t.Helper()
	ddls := flowHandoffDDL(t)
	columns, indexes, uniques := 0, 0, 0
	for _, ddl := range ddls {
		for _, m := range flowHandoffColumnRe.FindAllStringSubmatch(ddl, -1) {
			columns++
			table, column := m[1], m[2]
			var exists bool
			if err := db.Raw(`SELECT EXISTS (SELECT 1 FROM information_schema.columns
			  WHERE table_schema = current_schema() AND table_name = ? AND column_name = ?)`,
				table, column).Row().Scan(&exists); err != nil {
				t.Fatalf("查列 %s.%s: %v", table, column, err)
			}
			if !exists {
				t.Errorf("横切列 %s.%s 不存在：migrateFlowHandoffSchema 没补上", table, column)
			}
		}
		for _, m := range flowHandoffIndexRe.FindAllStringSubmatch(ddl, -1) {
			unique := strings.TrimSpace(m[1]) != ""
			indexName, table := m[2], m[3]
			indexes++
			if unique {
				uniques++
			}
			var indexDef string
			err := db.Raw(`SELECT indexdef FROM pg_indexes
			  WHERE schemaname = current_schema() AND indexname = ?`, indexName).Row().Scan(&indexDef)
			if err != nil {
				t.Errorf("查索引 %s: %v", indexName, err)
				continue
			}
			if indexDef == "" {
				t.Errorf("横切索引 %s 不存在：migrateFlowHandoffSchema 没建出来", indexName)
				continue
			}
			if unique && !strings.Contains(indexDef, "UNIQUE") {
				t.Errorf("索引 %s 不是唯一索引：%q", indexName, indexDef)
			}
			if !strings.Contains(indexDef, table) {
				t.Errorf("索引 %s 不在 %s 上：%q", indexName, table, indexDef)
			}
		}
	}
	if columns == 0 {
		t.Error("migrateFlowHandoffSchema 里没解析出 ADD COLUMN：横切列断言空转")
	}
	if indexes == 0 {
		t.Error("migrateFlowHandoffSchema 里没解析出 CREATE INDEX：横切索引断言空转")
	}
	if uniques == 0 {
		t.Error("migrateFlowHandoffSchema 里没解析出唯一索引：唯一索引断言空转")
	}
}
