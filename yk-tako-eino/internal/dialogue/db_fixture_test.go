package dialogue

// openDialogueDB：隔离 PG 临时库 + 全 schema（runengine.MigrateSchema + dialogue hooks）。
// 批次 1 施工包 §4.9：dialogue 包测试只依赖本包类型与 *gorm.DB——自己开库、自己迁表、
// 用 runengine 导出的 GORM 模型种子数据；不持有 *runengine.Store，也不调用 Postgres()。

import (
	"context"
	"crypto/rand"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/oklog/ulid/v2"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"

	"yk-tako-eino/internal/runengine"
)

const (
	testPGAdminDSN = "host=127.0.0.1 port=5433 dbname=postgres sslmode=disable"

	// 种子归属：与 RuntimeConfig.TenantID 一致（无身份时的租户回退）。
	testTenantID      = "t_test"
	testUserID        = "u_test"
	testWorkspaceRoot = "/tmp/ws-test"
)

func testPGDSN(db string) string {
	return fmt.Sprintf("host=127.0.0.1 port=5433 dbname=%s sslmode=disable", db)
}

// createDialogueTestDB 建一次性 PG 库并挂上 cleanup；返回 DSN。
func createDialogueTestDB(t *testing.T) string {
	t.Helper()
	id, err := ulid.New(ulid.Now(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	dbName := "tako_test_dlg_" + strings.ToLower(id.String())
	admin, err := gorm.Open(postgres.Open(testPGAdminDSN), &gorm.Config{})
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
	return testPGDSN(dbName)
}

// openDialogueDBOn 在既有库上再开一个连接（多副本替身）；migrate=false 时只做连接。
func openDialogueDBOn(t *testing.T, dsn string, migrate bool) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(postgres.Open(dsn), &gorm.Config{TranslateError: true})
	if err != nil {
		t.Fatal(err)
	}
	if migrate {
		if err := runengine.MigrateSchema(context.Background(), db, DialogueMigrationHooks()); err != nil {
			t.Fatalf("MigrateSchema: %v", err)
		}
	}
	t.Cleanup(func() {
		if sqlDB, err := db.DB(); err == nil {
			sqlDB.Close()
		}
	})
	return db
}

func newTestDialogueStore(db *gorm.DB) *DialogueStore {
	ds := NewDialogueStore(db, RuntimeConfig{
		TenantID: testTenantID, WorkspaceRoot: testWorkspaceRoot, RAG: true,
	}, DialogueRetrievalCfg{}, nil)
	ds.SetScopeReader(runengine.NewDialogueScope)
	return ds
}

// openDialogueDB 开隔离库 + 全 schema + RAG 开的 DialogueStore。
func openDialogueDB(t *testing.T) (*gorm.DB, *DialogueStore) {
	t.Helper()
	dsn := createDialogueTestDB(t)
	db := openDialogueDBOn(t, dsn, true)
	return db, newTestDialogueStore(db)
}

// openHybridDialogueDB：hybrid 已装配（指针已播种 version=1、登记口已知 embedding 模型）。
func openHybridDialogueDB(t *testing.T) (*gorm.DB, *DialogueStore) {
	t.Helper()
	db, ds := openDialogueDB(t)
	ds.ConfigureDialogueRetrieval(true, "test-embed-model")
	if _, err := ds.EnsureDialogueRetrievalPointer(context.Background(), "tako_dialogue_test", "tako_dialogue_test"); err != nil {
		t.Fatal(err)
	}
	return db, ds
}

// ── 种子（runengine 导出模型的直接落库；不走 Store 方法，不碰 Redis）─────────────

func seedDialogueSession(t *testing.T, db *gorm.DB, sid runengine.SessionID) {
	t.Helper()
	row := runengine.Session{
		ID: sid, Title: "种子会话", TenantID: testTenantID, UserID: testUserID,
		Visibility: "private", Kind: "chat", CreatedAt: time.Now(),
	}
	if err := db.Create(&row).Error; err != nil {
		t.Fatalf("种子 session %s: %v", sid, err)
	}
}

// seedDialogueRun 落一条 runs 行；status=complete 时补 finished_at（索引反查与召回日期都用它）。
func seedDialogueRun(t *testing.T, db *gorm.DB, rid runengine.RunID, sid runengine.SessionID, workspaceID, status string) {
	t.Helper()
	now := time.Now()
	row := runengine.Run{
		ID: rid, SessionID: sid, Status: status, LeaseEpoch: 1,
		CreatedAt: now, ExecutionMode: "agent",
	}
	if workspaceID != "" {
		row.WorkspaceID = &workspaceID
	}
	if status == "complete" {
		row.FinishedAt = &now
	}
	if err := db.Create(&row).Error; err != nil {
		t.Fatalf("种子 run %s: %v", rid, err)
	}
}

// seedDialogueRunlog 落一条 runlog 行（seq = 会话内当前最大 seq + 1）。
func seedDialogueRunlog(t *testing.T, db *gorm.DB, sid runengine.SessionID, rid runengine.RunID, role, text string) {
	t.Helper()
	var seq int64
	if err := db.Model(&runengine.RunlogEntry{}).Where("session_id = ?", sid).
		Select("COALESCE(MAX(seq), 0) + 1").Scan(&seq).Error; err != nil {
		t.Fatalf("取 runlog seq %s: %v", sid, err)
	}
	row := runengine.RunlogEntry{
		ID: "rl_" + strings.ToLower(ulid.MustNew(ulid.Now(), rand.Reader).String()),
		SessionID: sid, Seq: seq, RunID: rid,
		Role: role, Text: text, CreatedAt: time.Now(),
	}
	if err := db.Create(&row).Error; err != nil {
		t.Fatalf("种子 runlog %s/%s: %v", sid, rid, err)
	}
}

// seedCompleteRun 落「一场已定稿的 run」全套：session + runs(complete) + 一条 user runlog。
func seedCompleteRun(t *testing.T, db *gorm.DB, sid runengine.SessionID, rid runengine.RunID, text, workspaceID string) {
	t.Helper()
	seedDialogueSession(t, db, sid)
	seedDialogueRun(t, db, rid, sid, workspaceID, "complete")
	seedDialogueRunlog(t, db, sid, rid, "user", text)
}

// addDialogueChunk 直接落一条 chunk（召回/对账/重建测试的种子）。
func addDialogueChunk(t *testing.T, db *gorm.DB, rid runengine.RunID, sid runengine.SessionID, workspace, passage string) {
	t.Helper()
	row := DialogueChunk{
		RunID: rid, SessionID: sid, TenantID: testTenantID, UserID: testUserID,
		Workspace: workspace, Passage: passage, Runes: len([]rune(passage)),
		Truncated: false, IndexedAt: time.Now(),
	}
	if err := db.Create(&row).Error; err != nil {
		t.Fatalf("种子 chunk %s: %v", rid, err)
	}
}

// testCountRows 数表行（模型 + 可选 where）。
func testCountRows(t *testing.T, db *gorm.DB, model any, where string, args ...any) int64 {
	t.Helper()
	q := db.Model(model)
	if where != "" {
		q = q.Where(where, args...)
	}
	var n int64
	if err := q.Count(&n).Error; err != nil {
		t.Fatalf("COUNT %T (%s): %v", model, where, err)
	}
	return n
}

// dialogueJobRow 读一条任务行（无行 Fatal）。
func dialogueJobRow(t *testing.T, db *gorm.DB, runID, kind, target string) *DialogueIndexJob {
	t.Helper()
	var job DialogueIndexJob
	if err := db.Raw(
		`SELECT * FROM dialogue_index_jobs WHERE run_id = ? AND kind = ? AND target = ?`,
		runID, kind, target).Scan(&job).Error; err != nil {
		t.Fatalf("读任务 %s/%s/%s: %v", runID, kind, target, err)
	}
	if job.ID == "" {
		t.Fatalf("任务 %s/%s/%s 不存在", runID, kind, target)
	}
	return &job
}

// forceDialogueJobDue 把租约拨过期、退避拨到期（真钟下代替 FastForward）。
func forceDialogueJobDue(t *testing.T, db *gorm.DB, id string) {
	t.Helper()
	if err := db.Exec(
		`UPDATE dialogue_index_jobs SET lease_until = now() - interval '1 hour',
		        next_attempt_at = now() - interval '1 hour' WHERE id = ?`, id).Error; err != nil {
		t.Fatal(err)
	}
}