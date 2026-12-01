package app

// 施工包 10.2：dialogue_chunks 的 legacy align 须用真实 hooks 验证（零值 hooks 会假绿）。

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"strings"
	"testing"

	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"yk-tako-eino/internal/runengine"
)

const testPGAdminDSN = "host=127.0.0.1 port=5433 dbname=postgres sslmode=disable"

func testPGDSN(db string) string {
	return "host=127.0.0.1 port=5433 dbname=" + db + " sslmode=disable"
}

func TestAutoMigrateAlignsLegacyDialogueShape(t *testing.T) {
	var raw [8]byte
	if _, err := rand.Read(raw[:]); err != nil {
		t.Fatal(err)
	}
	dbName := "tako_test_dlg_" + hex.EncodeToString(raw[:])
	admin, err := gorm.Open(postgres.Open(testPGAdminDSN), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatalf("连 5433: %v", err)
	}
	if err := admin.Exec("CREATE DATABASE " + dbName).Error; err != nil {
		t.Fatalf("CREATE DATABASE: %v", err)
	}
	t.Cleanup(func() {
		_ = admin.Exec("DROP DATABASE " + dbName + " WITH (FORCE)").Error
		if sqlDB, err := admin.DB(); err == nil {
			sqlDB.Close()
		}
	})
	db, err := gorm.Open(postgres.Open(testPGDSN(dbName)), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if sqlDB, err := db.DB(); err == nil {
			sqlDB.Close()
		}
	}()

	for _, ddl := range []string{
		`CREATE TABLE dialogue_chunks (
			run_id text PRIMARY KEY, session_id text NOT NULL, tenant_id text NOT NULL,
			workspace text NOT NULL, passage text NOT NULL, runes bigint NOT NULL,
			truncated boolean NOT NULL, indexed_at timestamptz NOT NULL)`,
		`CREATE INDEX dialogue_chunks_scope ON dialogue_chunks (tenant_id, workspace)`,
	} {
		if err := db.Exec(ddl).Error; err != nil {
			t.Fatalf("造旧 dialogue 表: %v", err)
		}
	}

	if err := runengine.MigrateSchema(context.Background(), db, MigrationHooks()); err != nil {
		t.Fatalf("MigrateSchema: %v", err)
	}

	mustBool := func(query string, args ...any) bool {
		t.Helper()
		var b bool
		if err := db.Raw(query, args...).Row().Scan(&b); err != nil {
			t.Fatalf("SQL: %v", err)
		}
		return b
	}
	if !mustBool(
		`SELECT column_default IS NOT NULL FROM information_schema.columns
		  WHERE table_schema = current_schema() AND table_name = 'dialogue_chunks' AND column_name = 'user_id'`) {
		t.Error("dialogue_chunks.user_id 仍缺 DEFAULT ''")
	}
	var indexDef string
	if err := db.Raw(
		`SELECT indexdef FROM pg_indexes
		  WHERE schemaname = current_schema() AND indexname = 'dialogue_chunks_scope'`).
		Scan(&indexDef).Error; err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(indexDef, "(tenant_id, user_id, workspace)") {
		t.Errorf("dialogue_chunks_scope = %q, want 三列索引", indexDef)
	}

	if err := runengine.MigrateSchema(context.Background(), db, MigrationHooks()); err != nil {
		t.Fatalf("第二次 MigrateSchema 应幂等: %v", err)
	}
}