package app_test

// app_test 的外部集成夹具（批次 1 §4.9）：经 app 的公开装配、真实 Router／HTTP 与
// 公开 Store 方法验证。不访问 runengine 未导出符号（principal／scopeFrom／Store.db）；
// 连接串与临时库管理是本测试包自己的实现。

import (
	"context"
	"crypto/rand"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/Ykworm/yk-tako-mem/memory"
	"github.com/oklog/ulid/v2"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"

	"yk-tako-eino/internal/app"
	"yk-tako-eino/internal/runengine"
	"yk-tako-eino/internal/testpg"
)

const (
	appTestRedisURL   = "redis://127.0.0.1:6390/1"
	appTestPGAdminDSN = "host=127.0.0.1 port=5433 dbname=postgres sslmode=disable"
	appTestLease      = 30 * time.Second
	appTestTTL        = 300 * time.Second
)

func appTestPGDSN(db string) string {
	return fmt.Sprintf("host=127.0.0.1 port=5433 dbname=%s sslmode=disable", db)
}

// createAppTestDB 建一次性 PG 库并立刻挂 DROP cleanup；返回 DSN。
func createAppTestDB(t *testing.T) string {
	t.Helper()
	dbName, err := testpg.NewName()
	if err != nil {
		t.Fatal(err)
	}
	admin, err := gorm.Open(postgres.Open(appTestPGAdminDSN), &gorm.Config{})
	if err != nil {
		t.Fatalf("连 5433: %v", err)
	}
	if err := admin.Exec("CREATE DATABASE " + dbName).Error; err != nil {
		t.Fatalf("CREATE DATABASE: %v", err)
	}
	testpg.RegisterDrop(t, admin, dbName)
	return appTestPGDSN(dbName)
}

// openAppStore 经 app.OpenStore（含 hooks 校验与全量迁移）开一套隔离 Store；
// 返回 Store 与 DSN（另开只读核对连接用）。
func openAppStore(t *testing.T) (*runengine.Store, string) {
	t.Helper()
	dsn := createAppTestDB(t)
	store, err := app.OpenStore(context.Background(), appTestRedisURL, dsn,
		appTestTTL, appTestLease, app.MigrationHooks())
	if err != nil {
		t.Fatalf("app.OpenStore: %v", err)
	}
	app.WireTenantIdentity(store)
	store.SetWorkspaceRoot(t.TempDir())
	t.Cleanup(func() { store.Close() })
	return store, dsn
}

// openVerifyDB 另开一条只读核对连接（§4.9：任务行与 chunk 的核对不走 Store）。
func openVerifyDB(t *testing.T, dsn string) *gorm.DB {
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

// newAppServer 造一台 -dev Server（无 Worker：只挂路由）并接好 Auth。
func newAppServer(t *testing.T, store *runengine.Store) *runengine.Server {
	t.Helper()
	t.Setenv("TAKO_JWT_SECRET", "dev-only-jwt-secret-change-me-32bytes")
	auth, err := runengine.NewAuth(runengine.AuthIdentity, true)
	if err != nil {
		t.Fatal(err)
	}
	srv := runengine.NewServer(store, 200, true, nil, 3, auth, "")
	app.WireSandbox(store, srv)
	slots, push := app.WireModelHost(store, srv)
	app.WireTenant(store, srv, slots, push)
	return srv
}

// seedAppMemory 往记忆库插一行（BM25 召回断言用）。
func seedAppMemory(t *testing.T, db *gorm.DB, content string, at time.Time) {
	t.Helper()
	id, err := ulid.New(ulid.Now(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	it := memory.MemoryItem{
		ID: "mem_test_" + strings.ToLower(id.String()), TenantID: "default", UserID: "u1",
		Workspace: "/tmp/ws-test", Layer: runengine.MemoryLayerRecall, Scope: runengine.MemoryScopeUser,
		State: runengine.MemoryStateActive, Source: runengine.MemorySourceExtracted, Content: content,
		SourceSessionID: "s_seed", SourceRunID: "r_seed", SourceSeq: 1, CreatedAt: at,
	}
	// doc/109 后 memory_items 在 tm schema；裸会话的 Create 会按默认 Namer 写 public。
	if err := db.Table("tm.memory_items").Create(&it).Error; err != nil {
		t.Fatal(err)
	}
}
