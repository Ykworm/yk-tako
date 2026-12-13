package flow

// flow_testhelpers_test.go — flow 侧存储测试脚手架（拆包第 1 拆 M5）。
//
// core 的 6 个 helper 原本住在 internal/runengine/store_test.go（package runengine），
// flow 族测试迁过来后不可见，这里按同一语义重写一份。对应关系：
//
//	core store_test.go:30 testLease          → 这里的 testLease（30s，数值不变）
//	core store_test.go:31 testTTL            → 这里的 testTTL（300s，数值不变）
//	core store_test.go:59 newTestStore       → 这里的 newTestStore（flow 侧返回 flow Store）
//	core store_test.go:67 newTestStoreWithDSN→ 这里的 newTestStoreWithDSN（多建 flow 族 schema）
//	core store_test.go:171 (s *Store) count   → 这里的 (s *Store) count
//	core store_test.go:212 (s *Store) mustAcquire → 这里的 (s *Store) mustAcquire
//
// 两处与 core 原件不同，原因都是「拆包」本身，不是改语义：
//  1. core 的 autoMigrate 只建 core 表（core 不得 import flow），flow 族表由
//     flow.MigrateSchema 建——所以 flow 侧多这一步。
//  2. core 的会话/项目动作（AcquireRun / CreateWorkspace / EndRun / CreateTask /
//     DeleteWorkspaceCascade / Reset）都在 core Store 上，flow Store 不重复实现，
//     测试里走 s.core（flow Store 持有 core Store 引用，拆包前是同一个对象）。

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/Ykworm/yk-tako-mem/memory"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"

	"yk-tako-eino/internal/runengine"
	"yk-tako-eino/internal/testpg"
)

const (
	testRedisURL   = "redis://127.0.0.1:6390/1"
	testPGAdminDSN = "host=127.0.0.1 port=5433 dbname=postgres sslmode=disable"
	testLease      = 30 * time.Second
	testTTL        = 300 * time.Second
)

// core 的记忆表迁移钩子（core store.go 的 ApplyMemorySchema，由 app / core 测试装）。
// core 的 autoMigrate 只在钩子非 nil 时建 memory_items / memory_jobs，而 core 的
// Reset 会 TRUNCATE 这两张表——表不存在，Reset 直接失败。core 侧同一钩子装在
// internal/runengine/memory_link_test.go 的 init 里；flow 的测试二进制不 import
// core 的测试文件，这里补同一段（建在 public，与 core 测试一致）。
func init() {
	runengine.ApplyMemorySchema = func(db *gorm.DB) error { return memory.MigrateModels(db, "public") }
}

func testPGDSN(db string) string {
	return fmt.Sprintf("host=127.0.0.1 port=5433 dbname=%s sslmode=disable", db)
}

// testOwner 是存储层单测的会话主人（core store_test.go:210）。core 那边是未导出的
// principal{...}，flow 侧用 core 导出的 Principal 别名，字段与取值不变。
var testOwner = runengine.Principal{UserID: "u_test", TenantID: "t_test", Role: "owner"}

// fakeDialoguePorts 满足 core「未注入即报错」的装配约束（对话删除/会话移动端口）。
// core 的原件在 internal/runengine/store_test.go（包内私有），flow 侧重写一份等价物。
type fakeDialoguePorts struct{}

func (fakeDialoguePorts) OnWorkspaceDeleted(context.Context, *gorm.DB, string) error {
	return nil
}

func (fakeDialoguePorts) OnSessionMoved(context.Context, *gorm.DB, runengine.SessionID, string) error {
	return nil
}

// newTestStore 起一套隔离存储：临时 PG 库（core 表 + flow 表）+ Redis db1（清掉上一轮残留）。
// flow 侧与 core 原件的差别只有一处：core 的 autoMigrate 不建 flow 族表，
// 这里在建完 core 表后补一次 flow.MigrateSchema。
func newTestStore(t *testing.T, leaseTTL, ttl time.Duration) *Store {
	t.Helper()
	store, _ := newTestStoreWithDSN(t, leaseTTL, ttl)
	return store
}

// newTestStoreWithDSN 同 newTestStore，但把 PG 的 DSN 一并交出来：要在**同一个库**上
// 再开一个 Store 实例（= 另一个进程读同一份持久化数据）时用。
func newTestStoreWithDSN(t *testing.T, leaseTTL, ttl time.Duration) (*Store, string) {
	t.Helper()
	ctx := context.Background()
	dbName, err := testpg.NewName()
	if err != nil {
		t.Fatal(err)
	}
	admin, err := gorm.Open(postgres.Open(testPGAdminDSN), &gorm.Config{})
	if err != nil {
		t.Fatalf("连 5433 失败（PG 需先起着）: %v", err)
	}
	if err := admin.Exec("CREATE DATABASE " + dbName).Error; err != nil {
		t.Fatalf("CREATE DATABASE %s: %v", dbName, err)
	}
	// 建库成功立刻挂 DROP：OpenStore 失败也不会漏库。
	testpg.RegisterDrop(t, admin, dbName)
	dsn := testPGDSN(dbName)
	coreStore, err := runengine.OpenStore(ctx, testRedisURL, dsn, ttl, leaseTTL)
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	if runengine.OpenAuthIdentity != nil {
		id := runengine.OpenAuthIdentity(coreStore.Postgres())
		runengine.AuthIdentity = id
		coreStore.UseAuthIdentity(id)
	}
	// flow 族 schema：core 不得 import flow，表只能由 flow 侧建。
	if err := MigrateSchema(ctx, coreStore.Postgres()); err != nil {
		t.Fatalf("flow MigrateSchema: %v", err)
	}
	// 真引擎装配时总会注入作业根；存储测试直接构造 Store，这里给同一个临时根，
	// 让结果提交链能装配组工作区（doc/76 第 4 节后 shared 也走 Provider）。
	coreStore.SetWorkspaceRoot(t.TempDir())
	coreStore.SetWorkspaceDeletionPort(fakeDialoguePorts{})
	coreStore.SetSessionMovedPort(fakeDialoguePorts{})
	t.Cleanup(func() { coreStore.Close() })
	store := NewStore(coreStore)
	store.resetRedisKeys(t)
	return store, dsn
}

// resetRedisKeys 清 db1 的 tk:* 键（不 FLUSHDB——db1 理论上只有我们，但按前缀纪律行事）。
func (s *Store) resetRedisKeys(t *testing.T) {
	t.Helper()
	ctx := context.Background()
	var cursor uint64
	for {
		keys, next, err := s.rdb.Scan(ctx, cursor, runengine.KeyPrefix+"*", 500).Result()
		if err != nil {
			t.Fatalf("SCAN tk:*: %v", err)
		}
		if len(keys) > 0 {
			if err := s.rdb.Unlink(ctx, keys...).Err(); err != nil {
				t.Fatalf("UNLINK: %v", err)
			}
		}
		if next == 0 {
			return
		}
		cursor = next
	}
}

// count 数一张表的行（where 为空则全表）。
func (s *Store) count(t *testing.T, model any, where string, args ...any) int64 {
	t.Helper()
	q := s.db.Model(model)
	if where != "" {
		q = q.Where(where, args...)
	}
	var n int64
	if err := q.Count(&n).Error; err != nil {
		t.Fatalf("COUNT %T (%s): %v", model, where, err)
	}
	return n
}

// mustAcquire 抢一场 run 的闸（core store_test.go:212 的语义）：AcquireRun 在 core Store 上，
// principal 用 core 导出的 Principal 别名。
func (s *Store) mustAcquire(t *testing.T, sid runengine.SessionID, rid runengine.RunID, msgID, text string) {
	t.Helper()
	s.mustAcquireAs(t, testOwner, sid, rid, msgID, text)
}

// mustAcquireAs 是 mustAcquire 的指定主人版本（HTTP 集成场景用真实注册身份）。
func (s *Store) mustAcquireAs(t *testing.T, p runengine.Principal, sid runengine.SessionID, rid runengine.RunID, msgID, text string) {
	t.Helper()
	ok, err := s.core.AcquireRun(context.Background(), sid, rid,
		runengine.Row{RunID: rid, Role: "user", MessageID: msgID, Text: text}, p, "", "agent")
	if err != nil {
		t.Fatalf("AcquireRun(%s, %s): %v", sid, rid, err)
	}
	if !ok {
		t.Fatalf("AcquireRun(%s, %s) = false, want true (会话不应忙)", sid, rid)
	}
}
