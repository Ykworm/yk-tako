package app_test

// 批次 1（doc/104）§10.2 第 4 条：生产迁移装配——四个入口齐全 hooks 时都执行原表结构
// 自检（三个 dialogue 模型 → 三条 CHECK → scope 索引），顺序钉死；缺项拒绝只在 cmd／app
// 装配层（cmd 在分发前对四分支共用一次 app.ValidateHooks，HTTP 入口由 app.OpenStore 复核，
// 拒绝测试见 app_test.go 的 TestValidateHooksRejectsMissingEachHook /
// TestOpenStoreRejectsHooksBeforeDial）。库函数（OpenStore／两个离线迁移）被内部测试
// 直接调用时零值 hooks 跳过三项，不在本文件断言。

import (
	"context"
	"testing"

	"gorm.io/driver/postgres"
	"gorm.io/gorm"

	"yk-tako-eino/internal/app"
	"yk-tako-eino/internal/runengine"
)

// assertDialogueSchema 核对三个 dialogue 模型、三条 CHECK 与 scope 索引都已就位。
func assertDialogueSchema(t *testing.T, db *gorm.DB) {
	t.Helper()
	for _, table := range []string{"dialogue_chunks", "dialogue_index_jobs", "dialogue_retrieval_pointer"} {
		var n int64
		if err := db.Raw(
			`SELECT COUNT(*) FROM pg_tables WHERE schemaname = current_schema() AND tablename = ?`, table).
			Scan(&n).Error; err != nil {
			t.Fatal(err)
		}
		if n != 1 {
			t.Fatalf("表 %s 不存在（hooks 未执行？）", table)
		}
	}
	for _, ck := range []string{
		"dialogue_index_jobs_status_ck", "dialogue_index_jobs_target_ck", "dialogue_index_jobs_kind_ck",
	} {
		var n int64
		if err := db.Raw(
			`SELECT COUNT(*) FROM pg_constraint WHERE conname = ?`, ck).Scan(&n).Error; err != nil {
			t.Fatal(err)
		}
		if n != 1 {
			t.Fatalf("CHECK %s 不存在", ck)
		}
	}
	var idx string
	if err := db.Raw(
		`SELECT COALESCE((SELECT indexdef FROM pg_indexes
		   WHERE schemaname = current_schema() AND indexname = 'dialogue_chunks_scope'), '')`).
		Scan(&idx).Error; err != nil {
		t.Fatal(err)
	}
	if idx == "" {
		t.Fatal("dialogue_chunks_scope 索引不存在")
	}
}

func openMigratedDB(t *testing.T, dsn string) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(postgres.Open(dsn), &gorm.Config{})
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

// TestMigrateSchemaHookOrder：MigrateSchema 按 models → constraints → scope index 调 hooks，
// 且三段 DDL 真实生效。
func TestMigrateSchemaHookOrder(t *testing.T) {
	dsn := createAppTestDB(t)
	db := openMigratedDB(t, dsn)

	real := app.MigrationHooks()
	var order []string
	wrapped := runengine.MigrationHooks{
		DialogueModels: func(db *gorm.DB) error {
			order = append(order, "models")
			return real.DialogueModels(db)
		},
		DialogueConstraints: func(db *gorm.DB) error {
			order = append(order, "constraints")
			return real.DialogueConstraints(db)
		},
		DialogueScopeIndex: func(db *gorm.DB) error {
			order = append(order, "scope_index")
			return real.DialogueScopeIndex(db)
		},
	}
	if err := runengine.MigrateSchema(context.Background(), db, wrapped); err != nil {
		t.Fatalf("MigrateSchema: %v", err)
	}
	want := []string{"models", "constraints", "scope_index"}
	if len(order) != len(want) {
		t.Fatalf("hooks 调用 = %v, want %v", order, want)
	}
	for i := range want {
		if order[i] != want[i] {
			t.Fatalf("hooks 顺序 = %v, want %v", order, want)
		}
	}
	assertDialogueSchema(t, db)
}

// TestHTTPEntryRunsDialogueMigrations：HTTP 入口（app.OpenStore）带 hooks 完成表结构自检；
// Flow 显式 SQL 仍在同一入口执行（flow_runs 在）。
func TestHTTPEntryRunsDialogueMigrations(t *testing.T) {
	st, _ := openAppStore(t)
	assertDialogueSchema(t, st.Postgres())
	var n int64
	if err := st.Postgres().Raw(
		`SELECT COUNT(*) FROM pg_tables WHERE schemaname = current_schema() AND tablename = 'flow_runs'`).
		Scan(&n).Error; err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatal("flow_runs 不存在（Flow 显式 SQL 未随 HTTP 入口执行）")
	}
}

// TestProjectLayoutMigrationEntryRunsDialogueMigrations：-migrate-project-layout 入口。
func TestProjectLayoutMigrationEntryRunsDialogueMigrations(t *testing.T) {
	dsn := createAppTestDB(t)
	if _, err := runengine.RunProjectLayoutMigration(
		context.Background(), dsn, t.TempDir(), "", app.MigrationHooks()); err != nil {
		t.Fatalf("RunProjectLayoutMigration: %v", err)
	}
	assertDialogueSchema(t, openMigratedDB(t, dsn))
}

// TestMemoryModeMigrationEntryRunsDialogueMigrations：-memory-migrate-to 入口。
func TestMemoryModeMigrationEntryRunsDialogueMigrations(t *testing.T) {
	dsn := createAppTestDB(t)
	if err := runengine.RunMemoryModeMigration(
		context.Background(), runengine.MemoryMigrateToPipeline, dsn, t.TempDir(), app.MigrationHooks()); err != nil {
		t.Fatalf("RunMemoryModeMigration: %v", err)
	}
	assertDialogueSchema(t, openMigratedDB(t, dsn))
}

// TestRebuildEntryMigrateSchemaStep：-rebuild-dialogue-retrieval 入口的表结构自检步
//（cmd 先 MigrateSchema 再把同一 DB 交给 RunDialogueRebuild；重建核心打外部服务，
// 不在单测覆盖——活体验收 dialogue_hybrid_rebuild_live.sh 钉全链）。
func TestRebuildEntryMigrateSchemaStep(t *testing.T) {
	dsn := createAppTestDB(t)
	db := openMigratedDB(t, dsn)
	if err := runengine.MigrateSchema(context.Background(), db, app.MigrationHooks()); err != nil {
		t.Fatalf("MigrateSchema: %v", err)
	}
	assertDialogueSchema(t, db)
}