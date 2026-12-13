package runengine

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/cloudwego/eino/schema"
	"github.com/redis/go-redis/v9"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"

	"yk-tako-eino/internal/testpg"
)

// 存储层不变量的回归网（A4-2 / A7 / A7-2 / D1）。curl 打不到的三类原样在：`gone` 的 TTL 到期、
// 跨键/跨存储写的事务性、Reset 的前缀隔离；A7 的闸租约与 A7-2 的出生窗口改按 DB 形态断言
// （闸互斥 = INSERT 冲突、死行清扫、lease 更新影响行数、过期不可复活）。
//
// 跑在真实例上（2026-10-07 立项裁定：miniredis 退役）：Redis 用真 6390 的**独立 DB index**（db1，
// 不碰 dev 的 db0）、PG 用真 5433 的**临时库**（每测试建/拆一个 tako_test_<unixnano>_<rand>）。
// 前置：PG 5433 与 Redis 6390 都已起（dev.sh 或手动）；环境不在时本文件大声失败，不静默跳过。
// 拨不了钟就把钟调小：TTL 断言从 FastForward 改为「短租约 + 轮询等待」。
const (
	testRedisURL   = "redis://127.0.0.1:6390/1"
	testPGAdminDSN = "host=127.0.0.1 port=5433 dbname=postgres sslmode=disable"
	testLease      = 30 * time.Second
	testTTL        = 300 * time.Second
)

func testPGDSN(db string) string {
	return fmt.Sprintf("host=127.0.0.1 port=5433 dbname=%s sslmode=disable", db)
}

// fakeDialoguePorts 满足「未注入即报错」的装配约束（批次 1 端口）。
// runengine 内部单测用零 hooks OpenStore，库里没有 dialogue_* 表；真实删块／登记由
// dialogue 包或 app 组合测覆盖，这里只回 nil。
type fakeDialoguePorts struct{}

func (fakeDialoguePorts) OnWorkspaceDeleted(context.Context, *gorm.DB, string) error {
	return nil
}

func (fakeDialoguePorts) OnSessionMoved(context.Context, *gorm.DB, SessionID, string) error {
	return nil
}

func attachFakeDialoguePorts(t *testing.T, s *Store) {
	t.Helper()
	s.SetWorkspaceDeletionPort(fakeDialoguePorts{})
	s.SetSessionMovedPort(fakeDialoguePorts{})
}

// ensureFlowTestSchema 在 core 的测试库里建 flow 族表。
//
// 拆包第 1 拆后 core 的 autoMigrate 不再建 flow 表（core 不得 import flow）：
// 真引擎里由 app.Migrate 在 core 迁移之后建。core 自己的单测库必须也有这些表——
// core 的产品代码会查 flow_runs / flow_executions（发布协调的活写者谓词、项目删除
// 的忙保护），表不在时那两处查询直接报 SQL 错，行为与真引擎不同。
//
// 按 flow 族的 DDL 真源建表，不另抄一份 schema：读 ../flow/flow_v2_schema.sql
// （flow 包用 go:embed 嵌进二进制的那同一个文件）。
func ensureFlowTestSchema(t *testing.T, db *gorm.DB) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "flow", "flow_v2_schema.sql"))
	if err != nil {
		t.Fatalf("读 flow v2 schema（internal/flow/flow_v2_schema.sql）: %v", err)
	}
	if err := db.Exec(string(raw)).Error; err != nil {
		t.Fatalf("建 flow v2 schema: %v", err)
	}
}

// newTestStore 起一套隔离存储：临时 PG 库（AutoMigrate 五表）+ Redis db1（清掉上一轮 tk:* 残留）。
// cleanup（LIFO 无关，本函数内显式排序）：先关 Store 连接、再 DROP 库。
func newTestStore(t *testing.T, leaseTTL, ttl time.Duration) *Store {
	t.Helper()
	store, _ := newTestStoreWithDSN(t, leaseTTL, ttl)
	return store
}

// newTestStoreWithDSN 同 newTestStore，但把 PG 的 DSN 一并交出来：要在**同一个库**上再开一个
// Store 实例（= 另一个进程读同一份持久化数据）时用。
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
	store, err := OpenStore(ctx, testRedisURL, dsn, ttl, leaseTTL)
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	if OpenAuthIdentity != nil {
		id := OpenAuthIdentity(store.Postgres())
		AuthIdentity = id
		store.UseAuthIdentity(id)
	}
	if OpenSkillsCatalog != nil {
		BindSkillsCatalog(OpenSkillsCatalog(store.Postgres()))
	}
	// flow 族表：core 不建（core 不得 import flow），测试库自己按 DDL 真源补上。
	ensureFlowTestSchema(t, store.Postgres())
	// 真引擎装配时总会注入作业根；存储测试直接构造 Store，这里给同一个临时根，
	// 让结果提交链能装配组工作区（doc/76 第 4 节后 shared 也走 Provider）。
	store.SetWorkspaceRoot(t.TempDir())
	attachFakeDialoguePorts(t, store)
	installDefaultMemory(store)
	t.Cleanup(func() { store.Close() })
	store.resetRedisKeys(t)
	return store, dsn
}

// resetRedisKeys 清 db1 的 tk:* 键（不 FLUSHDB——db1 理论上只有我们，但按前缀纪律行事）。
func (s *Store) resetRedisKeys(t *testing.T) {
	t.Helper()
	ctx := context.Background()
	var cursor uint64
	for {
		keys, next, err := s.rdb.Scan(ctx, cursor, keyPrefix+"*", 500).Result()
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

func (s *Store) mustOK(t *testing.T, ctx context.Context, key string) {
	t.Helper()
	n, err := s.rdb.Exists(ctx, key).Result()
	if err != nil {
		t.Fatalf("EXISTS %s: %v", key, err)
	}
	if n != 1 {
		t.Fatalf("EXISTS %s = %d, want 1", key, n)
	}
}

func (s *Store) mustGone(t *testing.T, ctx context.Context, key string) {
	t.Helper()
	n, err := s.rdb.Exists(ctx, key).Result()
	if err != nil {
		t.Fatalf("EXISTS %s: %v", key, err)
	}
	if n != 0 {
		t.Fatalf("EXISTS %s = %d, want 0", key, n)
	}
}

func (s *Store) llen(t *testing.T, ctx context.Context, key string) int {
	t.Helper()
	n, err := s.rdb.LLen(ctx, key).Result()
	if err != nil {
		t.Fatalf("LLEN %s: %v", key, err)
	}
	return int(n)
}

// lindex 取 LIST 里的**原文**（未经 Go 侧反序列化），用来钉住落盘字节。
func (s *Store) lindex(t *testing.T, ctx context.Context, key string, i int) string {
	t.Helper()
	v, err := s.rdb.LIndex(ctx, key, int64(i)).Result()
	if err != nil {
		t.Fatalf("LINDEX %s %d: %v", key, i, err)
	}
	return v
}

func (s *Store) ttlOf(t *testing.T, ctx context.Context, key string) time.Duration {
	t.Helper()
	d, err := s.rdb.TTL(ctx, key).Result()
	if err != nil {
		t.Fatalf("TTL %s: %v", key, err)
	}
	return d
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

// sqlBool 跑一条返回单布尔的探针 SQL（行形状断言用），失败即 Fatal。
func (s *Store) sqlBool(t *testing.T, query string, args ...any) bool {
	t.Helper()
	var b bool
	if err := s.db.Raw(query, args...).Row().Scan(&b); err != nil {
		t.Fatalf("SQL %s: %v", query, err)
	}
	return b
}

// waitCond 轮询条件直到成立或超时——真钟下代替 miniredis 的 FastForward。
func waitCond(t *testing.T, desc string, timeout time.Duration, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		if cond() {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("等待超时（%v）: %s", timeout, desc)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// testOwner 是存储层单测的会话主人。AcquireRun 现在把 tenant/user 写进 sessions。
var testOwner = principal{UserID: "u_test", TenantID: "t_test", Role: "owner"}

func (s *Store) mustAcquire(t *testing.T, sid SessionID, rid RunID, msgID, text string) {
	t.Helper()
	ok, err := s.AcquireRun(context.Background(), sid, rid, Row{RunID: rid, Role: "user", MessageID: msgID, Text: text}, testOwner, "", "agent")
	if err != nil {
		t.Fatalf("AcquireRun(%s, %s): %v", sid, rid, err)
	}
	if !ok {
		t.Fatalf("AcquireRun(%s, %s) = false, want true (会话不应忙)", sid, rid)
	}
}

// mustAcquireWithWorkspace 造一场挂在指定项目上的 run（会话的 workspace_id = 项目 id）。
func (s *Store) mustAcquireWithWorkspace(t *testing.T, sid SessionID, rid RunID, msgID, text, workspaceID string) {
	t.Helper()
	ok, err := s.AcquireRun(context.Background(), sid, rid, Row{RunID: rid, Role: "user", MessageID: msgID, Text: text}, testOwner, workspaceID, "agent")
	if err != nil {
		t.Fatalf("AcquireRun(%s, %s): %v", sid, rid, err)
	}
	if !ok {
		t.Fatalf("AcquireRun(%s, %s) = false, want true", sid, rid)
	}
}

func (s *Store) mustDelta(t *testing.T, ctx context.Context, rid RunID, text string) {
	t.Helper()
	// model 传空串：多数用例验的是生命周期语义、不关心 model 值（帧上恒在字段，无 omitempty）。
	// model 值的序列化往返另有专测（TestAppendFrameDeltaThenRead）。
	if accepted, err := s.AppendFrame(ctx, rid, 1, Frame{Kind: "delta", Text: text}); err != nil || !accepted {
		t.Fatalf("AppendFrame delta(%s): accepted=%v err=%v", rid, accepted, err)
	}
}

// 1. 连抢两次闸：第二次 false，且**两半都不写**（19v6-01 §1 POST 事务的原子性：PG 事务持有跨 Redis 写）。
// 闸互斥的证据 = runs INSERT 撞 one_live_run_per_session（D1 形态）。
func TestAcquireRunGateBlocksSecondRun(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t, testLease, testTTL)
	sid, r1, r2 := SessionID("s_1"), RunID("r_1"), RunID("r_2")

	s.mustAcquire(t, sid, r1, "m_1", "hi")
	ok, err := s.AcquireRun(ctx, sid, r2, Row{RunID: r2, Role: "user", MessageID: "m_2", Text: "second"}, testOwner, "", "agent")
	if err != nil {
		t.Fatal(err)
	}
	if ok {
		t.Fatal("第二次抢闸应失败（唯一索引冲突 = 调用方回 409）")
	}

	// PG 半零写入：会话 1 行、run 只 1 行、mh 只 1 行、runlog 只 1 行。
	if got := s.count(t, &Session{}, "id = ?", sid); got != 1 {
		t.Errorf("sessions 行数 = %d, want 1", got)
	}
	if got := s.count(t, &Run{}, "session_id = ?", sid); got != 1 {
		t.Errorf("runs 行数 = %d, want 1（忙时不得为 r2 建行）", got)
	}
	if got := s.count(t, &RunModelMessage{}, "session_id = ?", sid); got != 1 {
		t.Errorf("mh 行数 = %d, want 1", got)
	}
	if got := s.count(t, &RunlogEntry{}, "session_id = ?", sid); got != 1 {
		t.Errorf("runlog 行数 = %d, want 1（忙时不应写入第二条 user 记录）", got)
	}
	// Redis 半零写入：r1 的 start 帧在，r2 两键都不存在。
	if got := s.llen(t, ctx, keyRunlive(r1)); got != 1 {
		t.Errorf("runlive(r1) LLEN = %d, want 1", got)
	}
	s.mustGone(t, ctx, keyRunlive(r2))
	// 闸落点 = runs 活行。
	live, _, _, _, _, err := s.SessionStatus(ctx, sid, testOwner)
	if err != nil {
		t.Fatal(err)
	}
	if live != r1 {
		t.Errorf("liveRunId = %q, want %q", live, r1)
	}
}

// 2. start 帧的 offset 由 LIST index 注入；from 越界得空批且 next 不前进。
func TestReadFramesStartFrameAndBeyondEnd(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t, testLease, testTTL)
	sid, rid := SessionID("s_1"), RunID("r_1")
	s.mustAcquire(t, sid, rid, "m_1", "hi")

	frames, next, exists, err := s.ReadFrames(ctx, rid, 0, 200)
	if err != nil {
		t.Fatal(err)
	}
	if !exists {
		t.Fatal("runlive 刚建，exists 应为 true")
	}
	if len(frames) != 1 || frames[0].EventOffset != 1 || frames[0].Kind != "start" {
		t.Fatalf("ReadFrames(0) = %+v, want 1 帧 {eventOffset:1 kind:start}", frames)
	}
	if next != 1 {
		t.Errorf("nextOffset = %d, want 1", next)
	}

	frames, next, exists, err = s.ReadFrames(ctx, rid, 999, 200)
	if err != nil {
		t.Fatal(err)
	}
	if !exists || len(frames) != 0 || next != 999 {
		t.Fatalf("ReadFrames(999) = (%v, %+v, next=%d), want (exists:true, 空批, next:999)", exists, frames, next)
	}
}

// 3. delta 追加后从上一游标续读，offset 连续；model 值随帧序列化往返（T3-1b 帧上的恒在字段）。
func TestAppendFrameDeltaThenRead(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t, testLease, testTTL)
	sid, rid := SessionID("s_1"), RunID("r_1")
	s.mustAcquire(t, sid, rid, "m_1", "hi")

	for i := 0; i < 2; i++ {
		accepted, err := s.AppendFrame(ctx, rid, 1, Frame{Kind: "delta", Model: "deepseek/deepseek-v4-flash", Text: "你好"})
		if err != nil || !accepted {
			t.Fatalf("AppendFrame delta #%d: accepted=%v err=%v", i, accepted, err)
		}
	}

	frames, next, _, err := s.ReadFrames(ctx, rid, 1, 200)
	if err != nil {
		t.Fatal(err)
	}
	if len(frames) != 2 || frames[0].EventOffset != 2 || frames[1].EventOffset != 3 || next != 3 {
		t.Fatalf("ReadFrames(1) = %+v next=%d, want offset 2,3 next=3", frames, next)
	}
	if frames[0].Model != "deepseek/deepseek-v4-flash" || frames[1].Model != "deepseek/deepseek-v4-flash" {
		t.Fatalf("delta 帧应带 model 生效 ref: %+v", frames)
	}
}

// 4. EndRun(complete) 的一笔 PG 事务：放闸 + 定稿（mh seq2 / runlog assistant 同事务）；
// Redis 半在 commit 后：末帧 terminal + runlive 设 TTL + 删 runepoch。
func TestEndRunCompleteFinalizes(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t, testLease, testTTL)
	sid, rid := SessionID("s_1"), RunID("r_1")
	s.mustAcquire(t, sid, rid, "m_1", "hi")
	s.mustDelta(t, ctx, rid, "Hello, ")
	s.mustDelta(t, ctx, rid, "world")

	// T2 起 mh 的 assistant 半来自 worker 累积的 turn：测试给合成 turn 走同一路。
	turn := []TurnEntry{{Role: "assistant", Text: "Hello, world"}}
	eventOffset, runlogOffset, ok, err := s.EndRun(ctx, sid, rid, 1, "complete", nil, mhRowsFromTurn(rid, turn), turn)
	if err != nil || !ok {
		t.Fatalf("EndRun: ok=%v err=%v", ok, err)
	}
	if eventOffset != 4 {
		t.Errorf("eventOffset = %d, want 4（start+2 delta+terminal）", eventOffset)
	}
	if runlogOffset != 2 {
		t.Errorf("runlogOffset = %d, want 2", runlogOffset)
	}

	// PG 半：放闸 = 活行翻终态（status/ finished_at / lease_until 三处同笔）。
	if !s.sqlBool(t, `SELECT (status = 'complete' AND finished_at IS NOT NULL AND lease_until IS NULL) FROM runs WHERE id = ?`, rid) {
		t.Error("runs 行应为 complete + finished_at + lease_until NULL")
	}
	// 定稿两行与现役契约同序：mh seq2 = assistant 全文（两次 delta 拼接）。
	var mhText string
	if err := s.db.Raw(`SELECT text FROM run_model_messages WHERE run_id = ? AND seq = 2`, rid).Row().Scan(&mhText); err != nil {
		t.Fatal(err)
	}
	if mhText != "Hello, world" {
		t.Errorf("mh seq2 text = %q, want %q", mhText, "Hello, world")
	}
	if got := s.count(t, &RunlogEntry{}, "session_id = ?", sid); got != 2 {
		t.Errorf("runlog 行数 = %d, want 2", got)
	}
	// Redis 半：runepoch 已删；runlive 键还在（done ≠ gone）且带 TTL。
	s.mustGone(t, ctx, keyRunepoch(rid))
	last, _, exists, err := s.ReadFrames(ctx, rid, 3, 200)
	if err != nil || !exists {
		t.Fatalf("定稿后 runlive 键应还在（done ≠ gone）: exists=%v err=%v", exists, err)
	}
	if len(last) != 1 || last[0].Kind != "terminal" || last[0].Status != "complete" {
		t.Errorf("末帧 = %+v, want {kind:terminal status:complete}", last)
	}
	if ttl := s.ttlOf(t, ctx, keyRunlive(rid)); ttl <= 0 {
		t.Errorf("TTL(runlive) = %v, want > 0（19v6-03「生命周期」）", ttl)
	}
}

// 5. TTL 到期才是 gone：ReadFrames 返 exists=false（handler 据此回 status:"gone"，不是 404）；
// 同一时刻 PG 的 runlog 完好（历史真源不受临时态蒸发影响）。
func TestReadFramesGoneAfterTTL(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t, testLease, 2*time.Second)
	sid, rid := SessionID("s_1"), RunID("r_1")
	s.mustAcquire(t, sid, rid, "m_1", "hi")
	if _, _, ok, err := s.EndRun(ctx, sid, rid, 1, "complete", nil, nil, nil); err != nil || !ok {
		t.Fatalf("EndRun: ok=%v err=%v", ok, err)
	}

	if _, _, exists, err := s.ReadFrames(ctx, rid, 0, 200); err != nil || !exists {
		t.Fatalf("TTL 未到期前应可读: exists=%v err=%v", exists, err)
	}

	waitCond(t, "runlive 随 TTL 蒸发", 8*time.Second, func() bool {
		n, err := s.rdb.Exists(ctx, keyRunlive(rid)).Result()
		if err != nil {
			t.Fatalf("EXISTS: %v", err)
		}
		return n == 0
	})
	frames, next, exists, err := s.ReadFrames(ctx, rid, 0, 200)
	if err != nil {
		t.Fatal(err)
	}
	if exists {
		t.Fatal("TTL 到期后 exists 应为 false")
	}
	if len(frames) != 0 || next != 0 {
		t.Errorf("gone 时 = (%+v, next=%d), want (空批, next=0)", frames, next)
	}
	rows, _, ok, err := s.ReadLog(ctx, sid, 0, 200)
	if err != nil || !ok || len(rows) != 2 {
		t.Errorf("runlive 蒸发后 runlog 应完好: ok=%v rows=%d err=%v", ok, len(rows), err)
	}
}

// 6. 落盘原文：runlive 的帧 JSON 不含 offset（读时按 index+1 注入，写侧无计数器、多副本并发不重号），
// 且恒带 agent（T2，空 = root）与 model（T3-1b，空 = 非模型产物；start/terminal 即此形态——delta 的
// model 本位验证在用例 3）；PG 侧钉行形状——assistant 行 message_id 为 NULL（契约：assistant 无此字段）、
// user 行带 m_1、agent/payload 缺省为 NULL。
// 逐字节钉存储形态顺带钉字段序（读出来的字节要被客户端按名取）；重头判据在 curl baseline（A4-1 重跑）。
func TestStoredShapeCarriesNoOffset(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t, testLease, testTTL)
	sid, rid := SessionID("s_1"), RunID("r_1")
	s.mustAcquire(t, sid, rid, "m_1", "hi")
	s.mustDelta(t, ctx, rid, "world")
	if _, _, ok, err := s.EndRun(ctx, sid, rid, 1, "complete", nil, nil, nil); err != nil || !ok {
		t.Fatalf("EndRun: ok=%v err=%v", ok, err)
	}

	wantFrames := []string{
		`{"kind":"start","agent":"","model":"","messageId":"m_1"}`,
		`{"kind":"delta","agent":"","model":"","text":"world"}`,
		`{"kind":"terminal","agent":"","model":"","status":"complete"}`,
	}
	for i, want := range wantFrames {
		if got := s.lindex(t, ctx, keyRunlive(rid), i); got != want {
			t.Errorf("runlive[%d] = %s, want %s", i, got, want)
		}
	}

	if !s.sqlBool(t, `SELECT message_id IS NULL FROM runlog_entries WHERE run_id = ? AND role = 'assistant'`, rid) {
		t.Error("runlog assistant 行的 message_id 应为 NULL")
	}
	if !s.sqlBool(t, `SELECT message_id = 'm_1' FROM runlog_entries WHERE run_id = ? AND role = 'user'`, rid) {
		t.Error("runlog user 行的 message_id 应为 m_1")
	}
	// T2 两列同理走「缺省即 NULL」约定（读侧归一到 "" 对外）：本拍 agent 恒空、payload 只有扩展行有；
	// T3-2 的 model 列同款（本用例 turn 为 nil，终稿行取不到 root ref → NULL）。
	if !s.sqlBool(t, `SELECT bool_and(agent IS NULL AND model IS NULL AND payload IS NULL) FROM runlog_entries WHERE run_id = ?`, rid) {
		t.Error("user/assistant 行 agent/model/payload 应为 NULL（缺省不写字面空串）")
	}
}

// 7. 批上限 W 是一条规则、两个拉取端点共用（19v6-01 §0「拉取一律有界」）——log 侧换成 PG 的
// `seq > from ORDER BY seq LIMIT w`，语义与旧 LRANGE 逐字相同（含往回拨）。
func TestBatchWindowCapsBothEndpoints(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t, testLease, testTTL)
	sid := SessionID("s_1")

	// 造 5 条 runlog：两轮完整 run（每轮 user+assistant）+ 第三轮的 user。
	for _, rid := range []RunID{"r_1", "r_2"} {
		s.mustAcquire(t, sid, rid, "m_u", "q")
		s.mustDelta(t, ctx, rid, "a")
		if _, _, ok, err := s.EndRun(ctx, sid, rid, 1, "complete", nil, nil, nil); err != nil || !ok {
			t.Fatalf("EndRun %s: ok=%v err=%v", rid, ok, err)
		}
	}
	rid3 := RunID("r_open")
	s.mustAcquire(t, sid, rid3, "m_u3", "q3")
	if got := s.count(t, &RunlogEntry{}, "session_id = ?", sid); got != 5 {
		t.Fatalf("runlog 行数 = %d, want 5", got)
	}

	for _, c := range []struct {
		from, wantLen, wantNext int
	}{
		{0, 3, 3}, // 截断：续拉即补齐
		{3, 2, 5},
		{5, 0, 5}, // 空批 next 不动
		{1, 3, 4}, // 往回拨（翻页游标）
	} {
		rows, next, exists, err := s.ReadLog(ctx, sid, c.from, 3)
		if err != nil {
			t.Fatal(err)
		}
		if !exists {
			t.Fatalf("ReadLog(%d): exists = false", c.from)
		}
		if len(rows) != c.wantLen || next != c.wantNext {
			t.Errorf("ReadLog(from=%d, w=3) = %d 条 next=%d, want %d 条 next=%d",
				c.from, len(rows), next, c.wantLen, c.wantNext)
			continue
		}
		for i, r := range rows {
			if want := c.from + i + 1; r.RunlogOffset != want {
				t.Errorf("ReadLog(from=%d) 第 %d 行 offset = %d, want %d", c.from, i, r.RunlogOffset, want)
			}
		}
	}

	// 同一条规则也管 runlive：start+2 delta+terminal = 4 帧，W=1 时每批一帧。
	s.mustDelta(t, ctx, rid3, "d1")
	s.mustDelta(t, ctx, rid3, "d2")
	if _, _, ok, err := s.EndRun(ctx, sid, rid3, 1, "complete", nil, nil, nil); err != nil || !ok {
		t.Fatalf("EndRun %s: ok=%v err=%v", rid3, ok, err)
	}
	for _, c := range []struct {
		from, wantLen, wantNext int
	}{
		{0, 1, 1},
		{1, 1, 2},
		{3, 1, 4}, // 末帧 terminal：offset 4 落在 index 3
	} {
		frames, next, _, err := s.ReadFrames(ctx, rid3, c.from, 1)
		if err != nil {
			t.Fatal(err)
		}
		if len(frames) != c.wantLen || next != c.wantNext {
			t.Errorf("ReadFrames(from=%d, w=1) = %d 帧 next=%d, want %d 帧 next=%d",
				c.from, len(frames), next, c.wantLen, c.wantNext)
		}
	}
}

// 8. 闸已放之后再调 EndRun：返 false 且**不双写** runlog（A7 那条论断的存储级证据；D1 形态的
// 守卫 = 统一谓词「闸在手上」的 UPDATE 影响 0 行）。
func TestEndRunAfterGateLostIsNoop(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t, testLease, testTTL)
	sid, rid := SessionID("s_1"), RunID("r_1")
	s.mustAcquire(t, sid, rid, "m_1", "hi")
	s.mustDelta(t, ctx, rid, "world")

	if _, _, ok, err := s.EndRun(ctx, sid, rid, 1, "complete", nil, nil, nil); err != nil || !ok {
		t.Fatalf("首次 EndRun: ok=%v err=%v", ok, err)
	}
	before := s.count(t, &RunlogEntry{}, "session_id = ?", sid)

	eventOffset, runlogOffset, ok, err := s.EndRun(ctx, sid, rid, 1, "complete", nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if ok {
		t.Fatal("闸已不属于本 run 时 EndRun 应空转（返 false）")
	}
	if eventOffset != 0 || runlogOffset != 0 {
		t.Errorf("空转时返回值 = (%d, %d), want (0, 0)", eventOffset, runlogOffset)
	}
	if after := s.count(t, &RunlogEntry{}, "session_id = ?", sid); after != before {
		t.Errorf("runlog 行数 %d → %d，want 不变（否则两行 assistant）", before, after)
	}
}

// 9. Reset 两半都清、且只删自己的东西：PG 侧的记忆表空（memory_items / memory_jobs）、
// db1 的 tk:* 键清空，而邻居键（非 tk: 前缀）完好——本机 6390 上真跑着别的键空间，这条不是假想需求。
//
// （旧的 notes 表随存量迁移退役，见 doc/65 §6.1 —— 这里改查新结构的两张记忆表。）
func TestResetClearsBothHalvesOnlyOwnPrefix(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t, testLease, testTTL)
	sid, rid := SessionID("s_1"), RunID("r_1")
	s.mustAcquire(t, sid, rid, "m_1", "hi")
	s.mustDelta(t, ctx, rid, "world")
	if err := s.db.Exec(
		`INSERT INTO memory_items (id, tenant_id, user_id, workspace, layer, scope, content, quote,
		        state, source, source_session_id, source_run_id, source_seq, created_at, updated_at)
		 VALUES ('mem_reset_1', 't1', 'u1', 'ws1', 'recall', 'workspace', 'deck 在 output/deck.html', '原话',
		        'active', 'extracted', '', 'r_1', 1, now(), now())`).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.db.Exec(
		`INSERT INTO memory_jobs (id, run_id, session_id, tenant_id, user_id, workspace, kind, status,
		        attempts, next_attempt_at, created_at, updated_at)
		 VALUES ('mj_reset_1', 'r_1', 's_1', 't1', 'u1', 'ws1', 'postrun', 'pending', 0, now(), now(), now())`).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.rdb.Set(ctx, "other:x", "not mine", 0).Err(); err != nil {
		t.Fatal(err)
	}

	deleted, err := s.Reset(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if deleted != 2 {
		t.Errorf("Reset deleted = %d, want 2（runlive + runepoch 两键）", deleted)
	}
	for _, m := range []any{&Session{}, &Run{}, &RunModelMessage{}, &RunlogEntry{}, &RunJournal{}, &MemoryItem{}, &MemoryJob{}} {
		if got := s.count(t, m, ""); got != 0 {
			t.Errorf("reset 后 %T 行数 = %d, want 0", m, got)
		}
	}
	keys, _, err := s.rdb.Scan(ctx, 0, keyPrefix+"*", 500).Result()
	if err != nil {
		t.Fatal(err)
	}
	if len(keys) != 0 {
		t.Errorf("reset 后仍有 tk: 键: %v", keys)
	}
	s.mustOK(t, ctx, "other:x")
	if err := s.rdb.Del(ctx, "other:x").Err(); err != nil {
		t.Fatal(err)
	}

	if _, _, _, _, exists, err := s.SessionStatus(ctx, sid, testOwner); err != nil || exists {
		t.Errorf("reset 后 session 应不存在: exists=%v err=%v", exists, err)
	}
}

// 10. 闸租约全链（A7 / A7-2 的 DB 形态）：出生即带（Redis 两键 TTL + runs.lease_until 同笔）；
// 续约两半同动（lease_until 前进 + 两键 TTL 刷回）；零续约越过租约 → 两键蒸发、读侧即回收
// （liveRunId 空、不等清扫）、再抢闸 202（清扫翻死行）；同 session 两次抢闸 = 真复活。
func TestGateLeaseLifecycle(t *testing.T) {
	ctx := context.Background()
	lease := 1 * time.Second
	s := newTestStore(t, lease, 2*time.Second)
	sid, rid := SessionID("s_1"), RunID("r_1")
	s.mustAcquire(t, sid, rid, "m_1", "hi")
	s.mustDelta(t, ctx, rid, "world")

	// 出生即带租约：Redis 两键 TTL > 0；PG 侧 lease_until 在 (now(), now()+2s) 窗口内（DB 时钟，now() 事务语义）。
	for _, k := range []string{keyRunepoch(rid), keyRunlive(rid)} {
		if ttl := s.ttlOf(t, ctx, k); ttl <= 0 {
			t.Fatalf("抢闸后 %s 应带租约 TTL, got %v", k, ttl)
		}
	}
	if !s.sqlBool(t, `SELECT (lease_until > now() AND lease_until <= now() + interval '2 seconds') FROM runs WHERE id = ?`, rid) {
		t.Fatal("抢闸后 lease_until 应落在 (now(), now()+2s]——出生即带且走 DB 时钟")
	}

	// 续约一拍：PG 半 lease_until 前进；Redis 半两键 TTL 仍在。
	var before, after time.Time
	if err := s.db.Raw(`SELECT lease_until FROM runs WHERE id = ?`, rid).Row().Scan(&before); err != nil {
		t.Fatal(err)
	}
	if ok, err := s.RenewLease(ctx, sid, rid, 1); err != nil || !ok {
		t.Fatalf("RenewLease: ok=%v err=%v", ok, err)
	}
	if err := s.db.Raw(`SELECT lease_until FROM runs WHERE id = ?`, rid).Row().Scan(&after); err != nil {
		t.Fatal(err)
	}
	if !after.After(before) {
		t.Errorf("续约后 lease_until 应前进: %v → %v", before, after)
	}
	for _, k := range []string{keyRunepoch(rid), keyRunlive(rid)} {
		if ttl := s.ttlOf(t, ctx, k); ttl <= 0 {
			t.Errorf("续约后 %s 应带租约 TTL, got %v", k, ttl)
		}
	}

	// 零续约越过租约：两键蒸发（等真钟）。
	waitCond(t, "两键随租约蒸发", 8*time.Second, func() bool {
		n1, err1 := s.rdb.Exists(ctx, keyRunepoch(rid)).Result()
		n2, err2 := s.rdb.Exists(ctx, keyRunlive(rid)).Result()
		if err1 != nil || err2 != nil {
			t.Fatalf("EXISTS: %v %v", err1, err2)
		}
		return n1 == 0 && n2 == 0
	})
	// 读侧即回收：活行还没被清扫，但 lease 已过 → liveRunId 空。
	waitCond(t, "lease 过期（读侧判死）", 8*time.Second, func() bool {
		return s.sqlBool(t, `SELECT lease_until < now() FROM runs WHERE id = ?`, rid)
	})
	live, runlogOffset, _, _, exists, err := s.SessionStatus(ctx, sid, testOwner)
	if err != nil || !exists {
		t.Fatalf("SessionStatus: exists=%v err=%v", exists, err)
	}
	if live != "" {
		t.Errorf("lease 过期后 liveRunId = %q, want \"\"（读侧即回收）", live)
	}
	if runlogOffset != 1 {
		t.Errorf("runlogOffset = %d, want 1（死 run 只留 user 行）", runlogOffset)
	}
	if !s.sqlBool(t, `SELECT (status = 'running' AND lease_until < now()) FROM runs WHERE id = ?`, rid) {
		t.Error("清扫前死行应仍挂 running（清扫只为放行新 INSERT，不保显示正确性）")
	}

	// 再抢闸：不是 409——清扫把死行翻 error，唯一索引放行。
	r2 := RunID("r_2")
	ok, err := s.AcquireRun(ctx, sid, r2, Row{RunID: r2, Role: "user", MessageID: "m_2", Text: "again"}, testOwner, "", "agent")
	if err != nil {
		t.Fatal(err)
	}
	if !ok {
		t.Fatal("闸随租约到期自开后，同 session 应能重新抢闸")
	}
	if !s.sqlBool(t, `SELECT (status = 'error' AND finished_at IS NOT NULL AND lease_until IS NULL) FROM runs WHERE id = ?`, rid) {
		t.Error("死行应被清扫成 error（finished_at 非空、lease_until 清空）")
	}
	if live, _, _, _, _, err := s.SessionStatus(ctx, sid, testOwner); err != nil || live != r2 {
		t.Errorf("重抢后 liveRunId = %q, want %q (err=%v)", live, r2, err)
	}
}

// 11. 易主 no-op（A7 CAS 的 DB 等价物）：行被翻离 running 后，老 run 的 watchdog 续约
// UPDATE 影响 0 行 → 不续、也不改写两键的 TTL（PERSIST 掉 TTL 作探针：被误刷会重新带上）。
func TestRenewLeaseNoopWhenGateLost(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t, testLease, testTTL)
	sid, rid := SessionID("s_1"), RunID("r_1")
	s.mustAcquire(t, sid, rid, "m_1", "hi")
	s.mustDelta(t, ctx, rid, "world")
	if ok, err := s.RenewLease(ctx, sid, rid, 1); err != nil || !ok {
		t.Fatalf("首次续约（闸属本 run）应成功: ok=%v err=%v", ok, err)
	}

	// 易主/放闸的等价物：行翻离 running（status 与 lease_until 双双失效）。
	if err := s.db.Exec(`UPDATE runs SET status = 'error', lease_until = NULL WHERE id = ?`, rid).Error; err != nil {
		t.Fatal(err)
	}
	// 摘掉两键 TTL——续约若被误执行（PEXPIRE）会把 TTL 刷回来，no-op 则保持 -1。
	for _, k := range []string{keyRunepoch(rid), keyRunlive(rid)} {
		if err := s.rdb.Persist(ctx, k).Err(); err != nil {
			t.Fatal(err)
		}
	}

	ok, err := s.RenewLease(ctx, sid, rid, 1)
	if err != nil {
		t.Fatal(err)
	}
	if ok {
		t.Fatal("闸已不在本 run，续约应 no-op（返 false）")
	}
	for _, k := range []string{keyRunepoch(rid), keyRunlive(rid)} {
		s.mustOK(t, ctx, k) // 没被删
		if ttl := s.ttlOf(t, ctx, k); ttl >= 0 {
			t.Errorf("续约 no-op 不应改写 %s 的 TTL: %v", k, ttl)
		}
	}
}

// 12. 出生窗口（A7-2 的 DB 形态）：进程死在「抢闸 → 首次续约」之间（一次续约都没做成）时，
// 两键也随租约一起蒸发、闸自开——修前 runlive/runepoch 出生不带 TTL，这个窗口里死掉会永久泄漏。
func TestGateLeaseBirthWindowExpiresWithoutRenew(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t, 1*time.Second, 2*time.Second)
	sid, rid := SessionID("s_1"), RunID("r_1")
	s.mustAcquire(t, sid, rid, "m_1", "hi")
	s.mustDelta(t, ctx, rid, "world")

	// 零续约（= 进程死在首次续约前），直接等过租约。
	waitCond(t, "两键随租约蒸发（零续约）", 8*time.Second, func() bool {
		n1, err1 := s.rdb.Exists(ctx, keyRunepoch(rid)).Result()
		n2, err2 := s.rdb.Exists(ctx, keyRunlive(rid)).Result()
		if err1 != nil || err2 != nil {
			t.Fatalf("EXISTS: %v %v", err1, err2)
		}
		return n1 == 0 && n2 == 0
	})

	// 闸随租约自开：同 session 再抢成功。
	r2 := RunID("r_2")
	ok, err := s.AcquireRun(ctx, sid, r2, Row{RunID: r2, Role: "user", MessageID: "m_2", Text: "again"}, testOwner, "", "agent")
	if err != nil {
		t.Fatal(err)
	}
	if !ok {
		t.Fatal("出生窗口死亡后闸应随租约自开，同 session 应能重新抢闸")
	}
}

// 13. 过期不可复活：lease 已过但行还挂着 running（没人清扫过）时，续约也必须拒——
// 「lease_until > now()」是续约守卫的另一半；少了它，迟到续约会复活死 run，
// 调用方手里的 turn 会被定稿。
func TestRenewLeaseRefusesExpiredGate(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t, 1*time.Second, 2*time.Second)
	sid, rid := SessionID("s_1"), RunID("r_1")
	s.mustAcquire(t, sid, rid, "m_1", "hi")
	s.mustDelta(t, ctx, rid, "world")

	waitCond(t, "lease 过期（行仍 running、未清扫）", 8*time.Second, func() bool {
		return s.sqlBool(t, `SELECT (status = 'running' AND lease_until < now()) FROM runs WHERE id = ?`, rid)
	})

	ok, err := s.RenewLease(ctx, sid, rid, 1)
	if err != nil {
		t.Fatal(err)
	}
	if ok {
		t.Fatal("lease 已过，续约应拒（过期不可复活）")
	}
	if live, _, _, _, _, err := s.SessionStatus(ctx, sid, testOwner); err != nil || live != "" {
		t.Errorf("过期后 liveRunId = %q, want \"\" (err=%v)", live, err)
	}
}

// 14. POST 跨存储事务的失败支（§8.4 第一行）：Redis 半失败 → 整笔 ROLLBACK → 500 零痕迹，
// 与 409 同形「什么都没写」。用「共享同库 db、连到死端口的 rdb」复刻 Redis 掉线（RunliveStart 必败）。
func TestAcquireRunRollsBackWhenRedisFails(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t, testLease, testTTL)
	deadRdb := redis.NewClient(&redis.Options{Addr: "127.0.0.1:1", DialTimeout: 200 * time.Millisecond})
	t.Cleanup(func() { _ = deadRdb.Close() })
	bad := &Store{db: s.db, rdb: deadRdb, ttl: s.ttl, leaseTTL: s.leaseTTL}

	sid, rid := SessionID("s_1"), RunID("r_1")
	ok, err := bad.AcquireRun(ctx, sid, rid, Row{RunID: rid, Role: "user", MessageID: "m_1", Text: "hi"}, testOwner, "", "agent")
	if err == nil {
		t.Fatal("Redis 半不可达时 AcquireRun 应报错（调用方回 500）")
	}
	if ok {
		t.Fatal("Redis 半失败时不可能是成功抢闸")
	}
	for _, m := range []any{&Session{}, &Run{}, &RunModelMessage{}, &RunlogEntry{}} {
		if got := s.count(t, m, ""); got != 0 {
			t.Errorf("回滚后 %T 行数 = %d, want 0", m, got)
		}
	}
}

// 15. 过期不可复活（EndRun 侧，test 13 的孪生）：lease 已过、两键蒸发后，迟到的
// EndRun(complete) 即使带着非空 turn 也必须空转——少了守卫会把调用方手里的正文定稿。
func TestLateEndRunWithTextStillBlockedByLease(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t, 1*time.Second, 2*time.Second)
	sid, rid := SessionID("s_1"), RunID("r_1")
	s.mustAcquire(t, sid, rid, "m_1", "hi")
	s.mustDelta(t, ctx, rid, "world")

	waitCond(t, "lease 过期且两键蒸发", 8*time.Second, func() bool {
		n1, err1 := s.rdb.Exists(ctx, keyRunepoch(rid)).Result()
		n2, err2 := s.rdb.Exists(ctx, keyRunlive(rid)).Result()
		if err1 != nil || err2 != nil {
			t.Fatalf("EXISTS: %v %v", err1, err2)
		}
		return n1 == 0 && n2 == 0 && s.sqlBool(t, `SELECT lease_until < now() FROM runs WHERE id = ?`, rid)
	})

	late := []TurnEntry{{Role: "assistant", Text: "late"}}
	eventOffset, runlogOffset, ok, err := s.EndRun(ctx, sid, rid, 1, "complete", nil, mhRowsFromTurn(rid, late), late)
	if err != nil {
		t.Fatal(err)
	}
	if ok {
		t.Fatal("lease 已过，EndRun 应空转（过期不可复活）")
	}
	if eventOffset != 0 || runlogOffset != 0 {
		t.Errorf("空转时返回值 = (%d, %d), want (0, 0)", eventOffset, runlogOffset)
	}
	if got := s.count(t, &RunlogEntry{}, "session_id = ? AND role = 'assistant'", sid); got != 0 {
		t.Errorf("assistant 行数 = %d, want 0（租约过期不得定稿）", got)
	}
	if !s.sqlBool(t, `SELECT (status = 'running' AND lease_until IS NOT NULL) FROM runs WHERE id = ?`, rid) {
		t.Error("空转的 EndRun 不应动行（清扫归下次 AcquireRun）")
	}
}

// 16. EndRun(error) 的形状（kill -9 冒烟 ⓒ 的活体孪生）：放闸 + terminal 帧，但**不定稿**——
// runlog 无 assistant 行、mh 只留 user 半、runlogOffset = 当前高水位（旧 Lua 的 LLEN 语义）。
// 失败留痕（2026-10-22）：error 终态现在会写「这一轮已产出的内容」（半截回答 + 工具行）。
// 本用例覆盖的是**失败且无产出**那一档（turn 空 = 还没说出话就失败）→ 与改造前同形：一行不写。
func TestEndRunErrorWithoutOutputKeepsLogUntouched(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t, testLease, testTTL)
	sid, rid := SessionID("s_1"), RunID("r_1")
	s.mustAcquire(t, sid, rid, "m_1", "hi")
	s.mustDelta(t, ctx, rid, "partial...")

	eventOffset, runlogOffset, ok, err := s.EndRun(ctx, sid, rid, 1, "error", nil, nil, nil)
	if err != nil || !ok {
		t.Fatalf("EndRun(error): ok=%v err=%v", ok, err)
	}
	if eventOffset != 3 {
		t.Errorf("eventOffset = %d, want 3（start+delta+terminal）", eventOffset)
	}
	if runlogOffset != 1 {
		t.Errorf("runlogOffset = %d, want 1（高水位只含 user 行）", runlogOffset)
	}
	if !s.sqlBool(t, `SELECT (status = 'error' AND finished_at IS NOT NULL AND lease_until IS NULL) FROM runs WHERE id = ?`, rid) {
		t.Error("runs 行应为 error + finished_at + lease_until NULL（放闸）")
	}
	if got := s.count(t, &RunlogEntry{}, "session_id = ? AND role = 'assistant'", sid); got != 0 {
		t.Errorf("assistant 行数 = %d, want 0（失败且无产出 → 不写）", got)
	}
	if got := s.count(t, &RunModelMessage{}, "session_id = ?", sid); got != 1 {
		t.Errorf("mh 行数 = %d, want 1（失败且无产出 → 只留 user 半）", got)
	}
	s.mustGone(t, ctx, keyRunepoch(rid))
	last, _, exists, err := s.ReadFrames(ctx, rid, 2, 200)
	if err != nil || !exists {
		t.Fatalf("收尾后 runlive 应还在: exists=%v err=%v", exists, err)
	}
	if len(last) != 1 || last[0].Kind != "terminal" || last[0].Status != "error" {
		t.Errorf("末帧 = %+v, want {kind:terminal status:error}", last)
	}
}

// 16b. CountMediaPlaceholders（doc/32 A6 seq 计数）：按**出现次数**数（一条 user 行可带
// 多个占位）、role=user 过滤（tool_result 行也含 [media 字样但不计）、未知会话 = 0。
func TestCountMediaPlaceholdersCountsOccurrences(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t, testLease, testTTL)
	sid, rid := SessionID("s_media"), RunID("r_media")
	rows := []RunlogEntry{
		{ID: "rl_1", SessionID: sid, Seq: 1, RunID: rid, Role: "user", MessageID: "m_1",
			Text: "看两张图\n[media seq=1 path=.media/aaaa.png mime=image/png size=1B sha=a；x]\n[media seq=2 path=.media/bbbb.png mime=image/png size=2B sha=b；x]"},
		{ID: "rl_2", SessionID: sid, Seq: 2, RunID: rid, Role: "tool_result",
			Text: "[media path=.media/aaaa.png mime=image/png size=1B sha=a；已按路径读取。媒体字节不会写入对话记录，请勿重复调用]"},
		{ID: "rl_3", SessionID: sid, Seq: 3, RunID: rid, Role: "user", MessageID: "m_2", Text: "这条没图"},
	}
	for i := range rows {
		if err := s.db.Create(&rows[i]).Error; err != nil {
			t.Fatal(err)
		}
	}
	n, err := s.CountMediaPlaceholders(ctx, sid)
	if err != nil || n != 2 {
		t.Fatalf("user 行占位出现次数应 2: n=%d err=%v", n, err)
	}
	if n, err := s.CountMediaPlaceholders(ctx, SessionID("s_absent")); err != nil || n != 0 {
		t.Fatalf("未知会话应 0: n=%d err=%v", n, err)
	}
}

// 17. T2 的 turn 落库（tool loop 的存储级证据）：assistant 轮（带 tool_calls）→ tool 轮 → assistant 终轮——
// mh 逐轮落（seq 2/3/4；tool_calls/tool_call_id 两列按 OpenAI 工具协议回填，ModelMessages 原样读回 =
// prepareInput 回放链的实证），runlog 落 tool_call/tool_result 扩展行（text 可展示、payload 结构化）+ 终稿行。
func TestEndRunLandsTurnRows(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t, testLease, testTTL)
	sid, rid := SessionID("s_1"), RunID("r_1")
	s.mustAcquire(t, sid, rid, "m_1", "现在几点")
	s.mustDelta(t, ctx, rid, "我查一下")
	s.mustDelta(t, ctx, rid, "，现在是 15:04")

	call := schema.ToolCall{ID: "call_1", Type: "function",
		Function: schema.FunctionCall{Name: "get_time", Arguments: `{"timezone":"Asia/Shanghai"}`}}
	turn := []TurnEntry{
		{Role: "assistant", Text: "我查一下", ToolCalls: []schema.ToolCall{call}},
		{Role: "tool", Text: "2026-10-08 15:04:05 +0800 CST", ToolCallID: "call_1", ToolName: "get_time"},
		{Role: "assistant", Text: "，现在是 15:04"},
	}
	if _, _, ok, err := s.EndRun(ctx, sid, rid, 1, "complete", nil, mhRowsFromTurn(rid, turn), turn); err != nil || !ok {
		t.Fatalf("EndRun: ok=%v err=%v", ok, err)
	}

	// mh：4 行（user + 3 轮）；tool_calls 的 args 原样（模型原始 JSON 字串，不重编码）。
	mh, err := s.ModelMessages(ctx, sid)
	if err != nil {
		t.Fatal(err)
	}
	if len(mh) != 4 {
		t.Fatalf("mh 行数 = %d, want 4", len(mh))
	}
	if mh[1].Role != "assistant" || len(mh[1].ToolCalls) != 1 ||
		mh[1].ToolCalls[0].ID != "call_1" || mh[1].ToolCalls[0].Function.Name != "get_time" ||
		mh[1].ToolCalls[0].Function.Arguments != `{"timezone":"Asia/Shanghai"}` {
		t.Errorf("mh[1] = %+v, want assistant + get_time 调用（args 原样）", mh[1])
	}
	if mh[2].Role != "tool" || mh[2].ToolCallID != "call_1" || mh[2].Text != "2026-10-08 15:04:05 +0800 CST" {
		t.Errorf("mh[2] = %+v, want tool + 回指 call_1", mh[2])
	}
	if mh[3].Role != "assistant" || mh[3].Text != "，现在是 15:04" {
		t.Errorf("mh[3] = %+v, want 终轮 assistant 本体", mh[3])
	}
	// 两列「缺席即 NULL」（存储形态级）：assistant 行无 tool_call_id、tool 行无 tool_calls、终轮两列皆空。
	if !s.sqlBool(t, `SELECT (tool_calls IS NOT NULL AND tool_call_id IS NULL) FROM run_model_messages WHERE run_id = ? AND seq = 2`, rid) {
		t.Error("seq2 assistant 行应为 tool_calls 非空 + tool_call_id NULL")
	}
	if !s.sqlBool(t, `SELECT (tool_calls IS NULL AND tool_call_id = 'call_1') FROM run_model_messages WHERE run_id = ? AND seq = 3`, rid) {
		t.Error("seq3 tool 行应为 tool_calls NULL + tool_call_id 回指")
	}
	if !s.sqlBool(t, `SELECT (tool_calls IS NULL AND tool_call_id IS NULL) FROM run_model_messages WHERE run_id = ? AND seq = 4`, rid) {
		t.Error("seq4 终轮 assistant 行两列皆 NULL（缺省不写字面空串）")
	}

	// runlog：user + tool_call + tool_result + assistant 四行；扩展行 payload 与帧字段一一对应。
	rows, _, exists, err := s.ReadLog(ctx, sid, 0, 200)
	if err != nil || !exists {
		t.Fatalf("ReadLog: exists=%v err=%v", exists, err)
	}
	if len(rows) != 4 {
		t.Fatalf("runlog 行数 = %d, want 4", len(rows))
	}
	if rows[1].Role != "tool_call" || rows[1].Text != `get_time({"timezone":"Asia/Shanghai"})` ||
		rows[1].Payload != `{"name":"get_time","args":"{\"timezone\":\"Asia/Shanghai\"}","toolCallId":"call_1"}` {
		t.Errorf("rows[1] = %+v, want tool_call 扩展行（text 可展示 + payload 结构化）", rows[1])
	}
	if rows[2].Role != "tool_result" || rows[2].Text != "2026-10-08 15:04:05 +0800 CST" ||
		rows[2].Payload != `{"name":"get_time","output":"2026-10-08 15:04:05 +0800 CST","toolCallId":"call_1"}` {
		t.Errorf("rows[2] = %+v, want tool_result 扩展行", rows[2])
	}
	if rows[3].Role != "assistant" || rows[3].Text != "我查一下，现在是 15:04" {
		t.Errorf("rows[3] = %+v, want 终稿 = Σ delta", rows[3])
	}
	for i, r := range rows {
		if r.Agent != "" {
			t.Errorf("rows[%d].agent = %q, want \"\"（本拍恒空，读侧从 NULL 归一）", i, r.Agent)
		}
	}
	if !s.sqlBool(t, `SELECT bool_and(agent IS NULL) FROM runlog_entries WHERE run_id = ? AND role IN ('tool_call','tool_result')`, rid) {
		t.Error("扩展行 agent 应为 NULL（缺省不写字面空串）")
	}
}

// 18. T3-2 的委派落库：turn 混入子代理条目（Agent 归属）——两个投影分拣的存储级证据。
// mh 只装 root 条目且 seq 连续（子代理中间过程不进模型输入）；runlog 全量（子代理的工具动作行 +
// 终稿行，agent/model 两列随行；root 委派回传行 = 完整回传文本）；root 终稿行 model = 主 ref。
func TestEndRunLandsDelegationRows(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t, testLease, testTTL)
	sid, rid := SessionID("s_1"), RunID("r_1")
	s.mustAcquire(t, sid, rid, "m_1", "帮我查一下时间")
	s.mustDelta(t, ctx, rid, "好的，")
	s.mustDelta(t, ctx, rid, "已经查完：15:04")

	const mainRef, subRef = "deepseek/deepseek-flash", "deepseek/deepseek-v4-pro"
	deleg := schema.ToolCall{ID: "call_1", Type: "function",
		Function: schema.FunctionCall{Name: "researcher", Arguments: `{"request":"查时间"}`}}
	subCall := schema.ToolCall{ID: "call_2", Type: "function",
		Function: schema.FunctionCall{Name: "get_time", Arguments: `{"timezone":"Asia/Shanghai"}`}}
	turn := []TurnEntry{
		{Role: "assistant", Agent: "", Text: "好的，", ToolCalls: []schema.ToolCall{deleg}, Model: mainRef},
		{Role: "assistant", Agent: "researcher", Text: "", ToolCalls: []schema.ToolCall{subCall}, Model: subRef},
		{Role: "tool", Agent: "researcher", Text: "2026-10-11 15:04:05 +0800 CST", ToolCallID: "call_2", ToolName: "get_time", Model: subRef},
		{Role: "assistant", Agent: "researcher", Text: "现在是 15:04。", Model: subRef},
		{Role: "tool", Agent: "", Text: "现在是 15:04。", ToolCallID: "call_1", ToolName: "researcher", Model: mainRef},
		{Role: "assistant", Agent: "", Text: "已经查完：15:04", Model: mainRef},
	}
	if _, _, ok, err := s.EndRun(ctx, sid, rid, 1, "complete", nil, mhRowsFromTurn(rid, turn), turn); err != nil || !ok {
		t.Fatalf("EndRun: ok=%v err=%v", ok, err)
	}

	// mh：root-only 四行（user + 委派轮 assistant/tool + 终轮），seq 连续——子代理的 get_time 调用
	// 与其结果一行都不在（模型输入看不到子代理中间过程）。
	mh, err := s.ModelMessages(ctx, sid)
	if err != nil {
		t.Fatal(err)
	}
	if len(mh) != 4 {
		t.Fatalf("mh 行数 = %d, want 4（root-only，子代理条目被过滤）", len(mh))
	}
	for i, m := range mh {
		if m.Seq != i+1 {
			t.Errorf("mh[%d].Seq = %d, want %d（跳过子代理后 seq 仍连续）", i, m.Seq, i+1)
		}
	}
	if mh[1].ToolCalls[0].Function.Name != "researcher" || mh[1].Text != "好的，" {
		t.Errorf("mh[1] = %+v, want root 委派调用（前导语随行）", mh[1])
	}
	if mh[2].Role != "tool" || mh[2].ToolCallID != "call_1" || mh[2].Text != "现在是 15:04。" {
		t.Errorf("mh[2] = %+v, want 委派回传（tool 行文本 = 子代理终稿全文、回指 call_1）", mh[2])
	}
	if mh[3].Role != "assistant" || mh[3].Text != "已经查完：15:04" {
		t.Errorf("mh[3] = %+v, want root 终轮", mh[3])
	}

	// runlog：七行——user → tool_call(委派，root) → [researcher：tool_call + tool_result + 终稿] →
	// tool_result(回传，root) → assistant(root 终稿=Σ root turn)。agent/model 两列随行直查。
	rows, _, exists, err := s.ReadLog(ctx, sid, 0, 200)
	if err != nil || !exists {
		t.Fatalf("ReadLog: exists=%v err=%v", exists, err)
	}
	if len(rows) != 7 {
		t.Fatalf("runlog 行数 = %d, want 7", len(rows))
	}
	type want struct{ role, agent, model, text string }
	wants := []want{
		{"user", "", "", "帮我查一下时间"},
		{"tool_call", "", mainRef, `researcher({"request":"查时间"})`},
		{"tool_call", "researcher", subRef, `get_time({"timezone":"Asia/Shanghai"})`},
		{"tool_result", "researcher", subRef, "2026-10-11 15:04:05 +0800 CST"},
		{"assistant", "researcher", subRef, "现在是 15:04。"},
		{"tool_result", "", mainRef, "现在是 15:04。"},
		{"assistant", "", mainRef, "好的，已经查完：15:04"},
	}
	for i, w := range wants {
		r := rows[i]
		if r.Role != w.role || r.Agent != w.agent || r.Model != w.model || r.Text != w.text {
			t.Errorf("rows[%d] = {role:%q agent:%q model:%q text:%q}, want {role:%q agent:%q model:%q text:%q}",
				i, r.Role, r.Agent, r.Model, r.Text, w.role, w.agent, w.model, w.text)
		}
		if r.RunlogOffset != i+1 {
			t.Errorf("rows[%d].RunlogOffset = %d, want %d", i, r.RunlogOffset, i+1)
		}
	}
	if rows[1].Payload != `{"name":"researcher","args":"{\"request\":\"查时间\"}","toolCallId":"call_1"}` {
		t.Errorf("rows[1].Payload = %s, want 委派调用结构化负载", rows[1].Payload)
	}
	if rows[5].Payload != `{"name":"researcher","output":"现在是 15:04。","toolCallId":"call_1"}` {
		t.Errorf("rows[5].Payload = %s, want 回传结构化负载", rows[5].Payload)
	}
	// NULL 惯例（存储形态级）：user 行两列 NULL；root 行 agent NULL + model 非 NULL；
	// researcher 行两列都非 NULL。
	if !s.sqlBool(t, `SELECT (agent IS NULL AND model IS NULL) FROM runlog_entries WHERE run_id = ? AND role = 'user'`, rid) {
		t.Error("user 行 agent/model 应为 NULL")
	}
	if !s.sqlBool(t, `SELECT bool_and(agent IS NULL AND model = '`+mainRef+`') FROM runlog_entries WHERE run_id = ? AND agent IS NULL AND role IN ('tool_call','tool_result','assistant')`, rid) {
		t.Error("root 行应为 agent NULL + model 主 ref")
	}
	if !s.sqlBool(t, `SELECT bool_and(agent = 'researcher' AND model = '`+subRef+`') FROM runlog_entries WHERE run_id = ? AND role IN ('tool_call','tool_result','assistant') AND agent IS NOT NULL`, rid) {
		t.Error("researcher 行应为 agent=researcher + model 其生效 ref")
	}
}

// 19. doc/27 A3：定稿 assistant 行 payload 列落 usage JSON——root 取最后一枪账单、子代理终稿行
// 随行落本枪账单；ReadLog 解出注入 usage 字段（payload 原文不透出）；user/tool 行无该字段；
// 账单缺失（厂商没报）= 不写列、usage 缺席。
func TestEndRunLandsUsagePayload(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t, testLease, testTTL)
	sid, rid, rid2 := SessionID("s_1"), RunID("r_1"), RunID("r_2")
	s.mustAcquire(t, sid, rid, "m_1", "帮我查一下时间")
	s.mustDelta(t, ctx, rid, "好的，查完了。")

	const mainRef = "deepseek/deepseek-flash"
	deleg := schema.ToolCall{ID: "call_1", Type: "function",
		Function: schema.FunctionCall{Name: "researcher", Arguments: `{"request":"查时间"}`}}
	turn := []TurnEntry{
		{Role: "assistant", Agent: "", Text: "好的，", ToolCalls: []schema.ToolCall{deleg}, Model: mainRef,
			Usage: &UsageBill{PromptTokens: 100, CompletionTokens: 10, TotalTokens: 110}},
		{Role: "assistant", Agent: "researcher", Text: "查完了。", Model: mainRef,
			Usage: &UsageBill{PromptTokens: 200, CompletionTokens: 20, ReasoningTokens: 5, TotalTokens: 225, Window: 256000}},
		{Role: "tool", Agent: "", Text: "查完了。", ToolCallID: "call_1", ToolName: "researcher", Model: mainRef},
		{Role: "assistant", Agent: "", Text: "好的，查完了。", Model: mainRef,
			Usage: &UsageBill{PromptTokens: 300, CompletionTokens: 30, TotalTokens: 330, Window: 256000}},
	}
	if _, _, ok, err := s.EndRun(ctx, sid, rid, 1, "complete", nil, mhRowsFromTurn(rid, turn), turn); err != nil || !ok {
		t.Fatalf("EndRun: ok=%v err=%v", ok, err)
	}

	// 五行：user → tool_call(root) → assistant(researcher 终稿) → tool_result(root) → assistant(root 终稿)。
	rows, _, exists, err := s.ReadLog(ctx, sid, 0, 200)
	if err != nil || !exists {
		t.Fatalf("ReadLog: exists=%v err=%v", exists, err)
	}
	if len(rows) != 5 {
		t.Fatalf("runlog 行数 = %d, want 5", len(rows))
	}
	if rows[0].Usage != nil || rows[1].Usage != nil || rows[3].Usage != nil {
		t.Errorf("user/tool_call/tool_result 行不该有 usage: %+v %+v %+v", rows[0], rows[1], rows[3])
	}
	if rows[1].Payload == "" {
		t.Error("tool 扩展行 payload 应照旧原样透出")
	}
	sub := rows[2]
	if sub.Usage == nil || sub.Usage.PromptTokens != 200 || sub.Usage.ReasoningTokens != 5 ||
		sub.Usage.Window != 256000 {
		t.Errorf("researcher 终稿行 usage = %+v, want 本枪账单（含 reasoning/window）", sub.Usage)
	}
	if sub.Payload != "" {
		t.Errorf("assistant 行 payload 原文不该透出: %q", sub.Payload)
	}
	root := rows[4]
	if root.Usage == nil || root.Usage.PromptTokens != 300 || root.Usage.PromptTokens == 100 {
		t.Errorf("root 终稿行 usage = %+v, want 最后一枪账单（300，不是第一枪 100）", root.Usage)
	}

	// 账单缺失路径：同会话第二场 run 全程无 Usage → assistant 行 usage 缺席 + payload 列 NULL。
	s.mustAcquire(t, sid, rid2, "m_2", "再来一条")
	s.mustDelta(t, ctx, rid2, "好。")
	turn2 := []TurnEntry{{Role: "assistant", Agent: "", Text: "好。", Model: mainRef}}
	if _, _, ok, err := s.EndRun(ctx, sid, rid2, 1, "complete", nil, mhRowsFromTurn(rid2, turn2), turn2); err != nil || !ok {
		t.Fatalf("EndRun(r2): ok=%v err=%v", ok, err)
	}
	rows2, _, exists, err := s.ReadLog(ctx, sid, 5, 200)
	if err != nil || !exists {
		t.Fatalf("ReadLog(r2): exists=%v err=%v", exists, err)
	}
	if len(rows2) != 2 {
		t.Fatalf("r2 行数 = %d, want 2", len(rows2))
	}
	if rows2[1].Usage != nil || rows2[1].Payload != "" {
		t.Errorf("无账单 assistant 行不该有 usage/payload: %+v", rows2[1])
	}
	if !s.sqlBool(t, `SELECT payload IS NULL FROM runlog_entries WHERE run_id = ? AND role = 'assistant'`, rid2) {
		t.Error("无账单 assistant 行 payload 应为 NULL（缺省不写字面空串）")
	}
}

// 20. 提问分段（planning §3.1）：含 ask_user 的 run 仍只写一条 root assistant 行，正文是 Σ，
// payload 追加 segments（提问前正文的 rune 偏移 + 该次调用 id）；账单与分段共存时同一 JSON；
// 无账单只有分段时 usage 缺席、segments 照出；无提问 run 的 payload 形状不变（上条已覆盖）。
func TestEndRunLandsQuestionSegments(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t, testLease, testTTL)
	sid, rid, rid2 := SessionID("s_1"), RunID("r_1"), RunID("r_2")
	s.mustAcquire(t, sid, rid, "m_1", "帮我选一个")
	s.mustDelta(t, ctx, rid, "我先问一下。")

	const mainRef = "deepseek/deepseek-flash"
	ask1 := schema.ToolCall{ID: "call_ask_1", Type: "function",
		Function: schema.FunctionCall{Name: "ask_user", Arguments: `{"question":"选 A 还是 B？"}`}}
	ask2 := schema.ToolCall{ID: "call_ask_2", Type: "function",
		Function: schema.FunctionCall{Name: "ask_user", Arguments: `{"question":"确定吗？"}`}}
	turn := []TurnEntry{
		{Role: "assistant", Agent: "", Text: "我先问一下。", ToolCalls: []schema.ToolCall{ask1}, Model: mainRef,
			Usage: &UsageBill{PromptTokens: 100, CompletionTokens: 10, TotalTokens: 110}},
		{Role: "tool", Agent: "", Text: "A", ToolCallID: "call_ask_1", ToolName: "ask_user", Model: mainRef},
		{Role: "assistant", Agent: "", Text: "那再确认：", ToolCalls: []schema.ToolCall{ask2}, Model: mainRef},
		{Role: "tool", Agent: "", Text: "确定", ToolCallID: "call_ask_2", ToolName: "ask_user", Model: mainRef},
		{Role: "assistant", Agent: "", Text: "好的。", Model: mainRef,
			Usage: &UsageBill{PromptTokens: 300, CompletionTokens: 30, TotalTokens: 330}},
	}
	if _, _, ok, err := s.EndRun(ctx, sid, rid, 1, "complete", nil, mhRowsFromTurn(rid, turn), turn); err != nil || !ok {
		t.Fatalf("EndRun: ok=%v err=%v", ok, err)
	}

	// 六个 runlog 行：user + 两次（tool_call / tool_result）+ 唯一一条 root assistant。
	rows, _, exists, err := s.ReadLog(ctx, sid, 0, 200)
	if err != nil || !exists {
		t.Fatalf("ReadLog: exists=%v err=%v", exists, err)
	}
	if len(rows) != 6 {
		t.Fatalf("runlog 行数 = %d, want 6（Σ 行不拆行）", len(rows))
	}
	root := rows[5]
	if root.Role != "assistant" || root.Text != "我先问一下。那再确认：好的。" {
		t.Fatalf("root 行 = %+v, want assistant + Σ 正文", root)
	}
	// 偏移按 rune 算：第一段「我先问一下。」= 6，第二段再加「那再确认：」= 11。
	wantSegs := []RunlogSegment{
		{End: 6, ToolCallID: "call_ask_1"},
		{End: 11, ToolCallID: "call_ask_2"},
	}
	if len(root.Segments) != len(wantSegs) {
		t.Fatalf("segments = %+v, want %+v", root.Segments, wantSegs)
	}
	for i, w := range wantSegs {
		if root.Segments[i] != w {
			t.Errorf("segments[%d] = %+v, want %+v", i, root.Segments[i], w)
		}
	}
	if root.Usage == nil || root.Usage.PromptTokens != 300 {
		t.Errorf("root usage = %+v, want 最后一枪账单与分段共存于同一 payload", root.Usage)
	}
	if root.Payload != "" {
		t.Errorf("assistant 行 payload 原文不该透出: %q", root.Payload)
	}
	var payload string
	if err := s.db.Raw(`SELECT payload FROM runlog_entries WHERE run_id = ? AND role = 'assistant'`, rid).Scan(&payload).Error; err != nil {
		t.Fatal(err)
	}
	wantPayload := `{"promptTokens":300,"completionTokens":30,"totalTokens":330,` +
		`"segments":[{"end":6,"toolCallId":"call_ask_1"},{"end":11,"toolCallId":"call_ask_2"}]}`
	if payload != wantPayload {
		t.Errorf("assistant payload = %s, want %s", payload, wantPayload)
	}

	// 只有分段、没有账单：payload 只含 segments，读侧 usage 缺席、segments 照出。
	s.mustAcquire(t, sid, rid2, "m_2", "再问一次")
	s.mustDelta(t, ctx, rid2, "好的。")
	ask3 := schema.ToolCall{ID: "call_ask_3", Type: "function",
		Function: schema.FunctionCall{Name: "ask_user", Arguments: `{"question":"先问再答"}`}}
	turn2 := []TurnEntry{
		{Role: "assistant", Agent: "", Text: "", ToolCalls: []schema.ToolCall{ask3}, Model: mainRef},
		{Role: "tool", Agent: "", Text: "答", ToolCallID: "call_ask_3", ToolName: "ask_user", Model: mainRef},
		{Role: "assistant", Agent: "", Text: "好的。", Model: mainRef},
	}
	if _, _, ok, err := s.EndRun(ctx, sid, rid2, 1, "complete", nil, mhRowsFromTurn(rid2, turn2), turn2); err != nil || !ok {
		t.Fatalf("EndRun(r2): ok=%v err=%v", ok, err)
	}
	rows2, _, exists, err := s.ReadLog(ctx, sid, 6, 200)
	if err != nil || !exists {
		t.Fatalf("ReadLog(r2): exists=%v err=%v", exists, err)
	}
	if len(rows2) != 4 {
		t.Fatalf("r2 行数 = %d, want 4", len(rows2))
	}
	root2 := rows2[3]
	if root2.Usage != nil {
		t.Errorf("无账单 assistant 行不该有 usage: %+v", root2.Usage)
	}
	// 提问前没有正文 → 首个切点 end=0（前端据此得到空首段，只画问题卡）。
	if len(root2.Segments) != 1 || root2.Segments[0].End != 0 || root2.Segments[0].ToolCallID != "call_ask_3" {
		t.Errorf("r2 segments = %+v, want [{0 call_ask_3}]", root2.Segments)
	}
	if !s.sqlBool(t, `SELECT payload = '{"segments":[{"end":0,"toolCallId":"call_ask_3"}]}' FROM runlog_entries WHERE run_id = ? AND role = 'assistant'`, rid2) {
		t.Error("无账单 run 的 assistant payload 应只含 segments")
	}
}

// ---- C 系列（compact）存储面回归网（C3 第 1/2/4/5 条；渲染/验货/重试/stall 边界在 compact_test.go）----
// C3-1+2+5：EndRun(complete, staged) 同笔事务——被压行 compacted=true（原文保留）+ 新 seq=0 摘要行
// （role=user / compacted=false / 三字段形状）一起成；读侧 ModelMessages 只见非 compacted 行。
func TestEndRunCompleteWithStagedCompaction(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t, testLease, testTTL)
	sid, r1, r2 := SessionID("s_1"), RunID("r_1"), RunID("r_2")
	s.mustAcquire(t, sid, r1, "m_1", "run1 用户消息")
	s.mustDelta(t, ctx, r1, "run1 回答")
	turn1 := []TurnEntry{{Role: "assistant", Text: "run1 回答"}}
	if _, _, ok, err := s.EndRun(ctx, sid, r1, 1, "complete", nil, mhRowsFromTurn(r1, turn1), turn1); err != nil || !ok {
		t.Fatalf("EndRun(r1): ok=%v err=%v", ok, err)
	}
	s.mustAcquire(t, sid, r2, "m_2", "run2 用户消息")

	staged := []StagedCompaction{{DropRunIDs: []RunID{r1}, Summary: "摘要：run1 谈过的事", AttachRun: r1}}
	turn2 := []TurnEntry{{Role: "assistant", Text: "run2 回答"}}
	if _, _, ok, err := s.EndRun(ctx, sid, r2, 1, "complete", staged, mhRowsFromTurn(r2, turn2), turn2); err != nil || !ok {
		t.Fatalf("EndRun(r2, staged): ok=%v err=%v", ok, err)
	}

	// 被压原文行翻死但保留（审计原料，§0 不动 runlog 的真源划分）。
	if !s.sqlBool(t, `SELECT bool_and(compacted) FROM run_model_messages WHERE run_id = ? AND seq >= 1`, r1) {
		t.Error("r1 的原文行应全部 compacted=true（保留不删）")
	}
	// 摘要行三字段形状（C3-5）：seq=0 / role=user / compacted=false，挂在 AttachRun。
	var role string
	var compacted bool
	var summary string
	if err := s.db.Raw(`SELECT role, compacted, text FROM run_model_messages WHERE run_id = ? AND seq = 0`, r1).
		Row().Scan(&role, &compacted, &summary); err != nil {
		t.Fatal(err)
	}
	if role != "user" || compacted || summary != "摘要：run1 谈过的事" {
		t.Errorf("摘要行 = {role:%q compacted:%v text:%q}, want user/false/原文", role, compacted, summary)
	}
	// 读侧过滤（C3-2）：ModelMessages 只见 seq0 摘要 + r2 的行（r1 原文不可见）。
	msgs, err := s.ModelMessages(ctx, sid)
	if err != nil {
		t.Fatal(err)
	}
	if len(msgs) != 3 || msgs[0].Seq != 0 || msgs[0].Text != "摘要：run1 谈过的事" ||
		msgs[1].RunID != r2 || msgs[1].Role != "user" || msgs[2].RunID != r2 || msgs[2].Role != "assistant" {
		t.Fatalf("ModelMessages = %+v, want [seq0 摘要, r2 user, r2 assistant]", msgs)
	}
}

// C3-1 后半：EndRun(error, staged) 零写入——staged 只属 complete 分支，error 时既不翻 compacted 也不插 seq0。
func TestEndRunErrorWithStagedZeroWrite(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t, testLease, testTTL)
	sid, r1, r2 := SessionID("s_1"), RunID("r_1"), RunID("r_2")
	s.mustAcquire(t, sid, r1, "m_1", "run1 用户消息")
	s.mustDelta(t, ctx, r1, "run1 回答")
	turn1 := []TurnEntry{{Role: "assistant", Text: "run1 回答"}}
	if _, _, ok, err := s.EndRun(ctx, sid, r1, 1, "complete", nil, mhRowsFromTurn(r1, turn1), turn1); err != nil || !ok {
		t.Fatalf("EndRun(r1): ok=%v err=%v", ok, err)
	}
	s.mustAcquire(t, sid, r2, "m_2", "run2 用户消息")

	staged := []StagedCompaction{{DropRunIDs: []RunID{r1}, Summary: "不该落库的摘要", AttachRun: r1}}
	if _, _, ok, err := s.EndRun(ctx, sid, r2, 1, "error", staged, nil, nil); err != nil || !ok {
		t.Fatalf("EndRun(r2, error, staged): ok=%v err=%v", ok, err)
	}
	if !s.sqlBool(t, `SELECT bool_and(compacted = false) FROM run_model_messages WHERE session_id = ?`, sid) {
		t.Error("error 结局：全 session 零 compacted 翻转")
	}
	if n := s.count(t, &RunModelMessage{}, "session_id = ? AND seq = 0", sid); n != 0 {
		t.Errorf("error 结局：seq0 摘要行 %d 行，want 0（零写入家族）", n)
	}
	// run2 是「失败且无产出」那一档 → 只留 user 半（与改造前同形）；
	// 「失败但有产出」那一档见 failtrace_test.go 的 TestEndRunErrorLeavesTrace。
	if n := s.count(t, &RunModelMessage{}, "session_id = ? AND run_id = ?", sid, r2); n != 1 {
		t.Errorf("run2 mh 行数 = %d, want 1（只 user 半）", n)
	}
}

// C3-4：同一被压段二次压缩不撞 UNIQUE(run_id, seq)——重压合并：旧 seq0 翻死、新 seq0 挂新 run，
// 任意时刻活摘要（compacted=false 的 seq0）恒 ≤ 1。
func TestSecondCompactionReattaches(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t, testLease, testTTL)
	sid := SessionID("s_1")
	runs := []RunID{"r_1", "r_2", "r_3"}
	for i, rid := range runs {
		s.mustAcquire(t, sid, rid, fmt.Sprintf("m_%d", i+1), fmt.Sprintf("run%d 用户消息", i+1))
		var staged []StagedCompaction
		if i == 1 {
			staged = []StagedCompaction{{DropRunIDs: []RunID{runs[0]}, Summary: "S1", AttachRun: runs[0]}}
		}
		if i == 2 {
			// 第二次压缩：旧摘要所在 run（runs[0]）+ 新被压 run（runs[1]），挂 runs[1]。
			staged = []StagedCompaction{{DropRunIDs: []RunID{runs[0], runs[1]}, Summary: "S2", AttachRun: runs[1]}}
		}
		turn := []TurnEntry{{Role: "assistant", Text: fmt.Sprintf("run%d 回答", i+1)}}
		if _, _, ok, err := s.EndRun(ctx, sid, rid, 1, "complete", staged, mhRowsFromTurn(rid, turn), turn); err != nil || !ok {
			t.Fatalf("EndRun(%s, staged=%d): ok=%v err=%v", rid, len(staged), ok, err)
		}
	}

	if !s.sqlBool(t, `SELECT compacted FROM run_model_messages WHERE run_id = ? AND seq = 0`, runs[0]) {
		t.Error("旧摘要行（r_1 seq0）应翻 compacted=true（死行留档）")
	}
	var liveSummary string
	var liveRun RunID
	if err := s.db.Raw(`SELECT run_id, text FROM run_model_messages WHERE session_id = ? AND seq = 0 AND compacted = false`, sid).
		Row().Scan(&liveRun, &liveSummary); err != nil {
		t.Fatal(err)
	}
	if liveRun != runs[1] || liveSummary != "S2" {
		t.Errorf("活摘要 = {%s %q}, want 挂 r_2 的 S2", liveRun, liveSummary)
	}
	if !s.sqlBool(t, `SELECT bool_and(compacted) FROM run_model_messages WHERE run_id = ? AND seq >= 1`, runs[1]) {
		t.Error("r_2 原文行应全部 compacted=true")
	}
	// 读侧：只剩活摘要 + r_3 的行。
	msgs, err := s.ModelMessages(ctx, sid)
	if err != nil {
		t.Fatal(err)
	}
	if len(msgs) != 3 || msgs[0].Seq != 0 || msgs[0].Text != "S2" || msgs[1].RunID != runs[2] || msgs[2].RunID != runs[2] {
		t.Fatalf("ModelMessages = %+v, want [S2 seq0, r3 user, r3 assistant]", msgs)
	}
}

// A3-1：同槽换代（UPSERT）——一轮 run 的 staged 先把摘要挂自己（mid-run 折自己的形态），
// 后续 run 的折叠再整体折入该 run（AttachRun 又是它）→ 挂点槽换代：id 不动、text 焕新、恒一行。
func TestEndRunSameSlotUpsert(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t, testLease, testTTL)
	sid, r1, r2 := SessionID("s_1"), RunID("r_1"), RunID("r_2")

	// r_1 收尾时已经历一次 mid-run 折叠（挂自己）：seq0=S1 + 原文行（seq2..）活着。
	s.mustAcquire(t, sid, r1, "m_1", "run1 用户消息")
	turn1 := []TurnEntry{{Role: "assistant", Text: "run1 回答"}}
	staged1 := []StagedCompaction{{Summary: "S1", AttachRun: r1}}
	if _, _, ok, err := s.EndRun(ctx, sid, r1, 1, "complete", staged1, mhRowsFromTurn(r1, turn1), turn1); err != nil || !ok {
		t.Fatalf("EndRun(r1): ok=%v err=%v", ok, err)
	}
	var id1 string
	if err := s.db.Raw(`SELECT id FROM run_model_messages WHERE run_id = ? AND seq = 0`, r1).Row().Scan(&id1); err != nil {
		t.Fatalf("r_1 seq0 应存在: %v", err)
	}

	// r_2 的折叠整体折入 r_1（AttachRun 又是 r_1）→ 旧摘要槽换代（先翻死、再焕新）。
	s.mustAcquire(t, sid, r2, "m_2", "run2 用户消息")
	staged2 := []StagedCompaction{{DropRunIDs: []RunID{r1}, Summary: "S2", AttachRun: r1}}
	if _, _, ok, err := s.EndRun(ctx, sid, r2, 1, "complete", staged2, nil, nil); err != nil || !ok {
		t.Fatalf("EndRun(r2, staged): ok=%v err=%v", ok, err)
	}

	// 断言：同一行（id 不变）、text 换代、翻回可见；r_1 原文行全翻死；全 session 活 seq0 恒 1。
	var id2, text string
	var compacted bool
	if err := s.db.Raw(`SELECT id, text, compacted FROM run_model_messages WHERE run_id = ? AND seq = 0`, r1).
		Row().Scan(&id2, &text, &compacted); err != nil {
		t.Fatal(err)
	}
	if id2 != id1 {
		t.Errorf("seq0 id = %s, want %s（换代不换行）", id2, id1)
	}
	if text != "S2" {
		t.Errorf("seq0 text = %q, want S2（换代）", text)
	}
	if compacted {
		t.Error("换代后的 seq0 应 compacted=false（焕新可见）")
	}
	if !s.sqlBool(t, `SELECT bool_and(compacted) FROM run_model_messages WHERE run_id = ? AND seq >= 1`, r1) {
		t.Error("r_1 原文行应全部 compacted=true（整翻已覆盖挂点 run）")
	}
	if n := s.count(t, &RunModelMessage{}, "session_id = ? AND seq = 0 AND compacted = false", sid); n != 1 {
		t.Errorf("活 seq0 = %d 行, want 1", n)
	}
}

// A3-2：keep 区活摘要 run 只翻 seq=0——原文行还活着的旧摘要 run 进 MergedSummaryRunIDs 时，
// 只退役它的 seq0（旧摘要），保留的原文行一行不动；新摘要挂别处。
func TestEndRunMergedSummaryFlipsSeq0Only(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t, testLease, testTTL)
	sid, r1, r2 := SessionID("s_1"), RunID("r_1"), RunID("r_2")

	// r_1：seq0=S1 活 + 原文行（seq2）活——mid-run 折过自己、保留轮次还在的形态。
	s.mustAcquire(t, sid, r1, "m_1", "run1 用户消息")
	turn1 := []TurnEntry{{Role: "assistant", Text: "run1 回答"}}
	staged1 := []StagedCompaction{{Summary: "S1", AttachRun: r1}}
	if _, _, ok, err := s.EndRun(ctx, sid, r1, 1, "complete", staged1, mhRowsFromTurn(r1, turn1), turn1); err != nil || !ok {
		t.Fatalf("EndRun(r1): ok=%v err=%v", ok, err)
	}

	// r_2 的折叠把 r_1 放进保留区（MergedSummaryRunIDs）、挂点别处（r_2 自己）。
	s.mustAcquire(t, sid, r2, "m_2", "run2 用户消息")
	staged2 := []StagedCompaction{{MergedSummaryRunIDs: []RunID{r1}, Summary: "S2", AttachRun: r2}}
	if _, _, ok, err := s.EndRun(ctx, sid, r2, 1, "complete", staged2, nil, nil); err != nil || !ok {
		t.Fatalf("EndRun(r2, staged): ok=%v err=%v", ok, err)
	}

	// r_1 seq0 退役；r_1 原文行保留活；r_2 seq0 = S2。
	if !s.sqlBool(t, `SELECT compacted FROM run_model_messages WHERE run_id = ? AND seq = 0`, r1) {
		t.Error("r_1 旧摘要（seq0）应翻 compacted=true（只翻 seq0）")
	}
	if !s.sqlBool(t, `SELECT bool_and(compacted = false) FROM run_model_messages WHERE run_id = ? AND seq >= 1`, r1) {
		t.Error("r_1 保留原文行应仍 compacted=false（keep 区不丢行）")
	}
	var text string
	if err := s.db.Raw(`SELECT text FROM run_model_messages WHERE run_id = ? AND seq = 0 AND compacted = false`, r2).Row().Scan(&text); err != nil {
		t.Fatal(err)
	}
	if text != "S2" {
		t.Errorf("新摘要挂 r_2 seq0 = %q, want S2", text)
	}
}

// A3-3：staged 列表——一轮 run 两次折叠（Run fold 折 r_1 + mid-run 折 r_2）一次交 EndRun：
// 翻转 = 全列表并集（两笔 DropRunIDs 都翻）；摘要只落最后一份（挂 r_1 的第一份被弃、从未落库）。
func TestEndRunStagedListLandsLastSummary(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t, testLease, testTTL)
	sid := SessionID("s_1")
	r1, r2, r3 := RunID("r_1"), RunID("r_2"), RunID("r_3")

	s.mustAcquire(t, sid, r1, "m_1", "run1 用户消息")
	turn1 := []TurnEntry{{Role: "assistant", Text: "run1 回答"}}
	if _, _, ok, err := s.EndRun(ctx, sid, r1, 1, "complete", nil, mhRowsFromTurn(r1, turn1), turn1); err != nil || !ok {
		t.Fatalf("EndRun(r1): ok=%v err=%v", ok, err)
	}
	s.mustAcquire(t, sid, r2, "m_2", "run2 用户消息")
	turn2 := []TurnEntry{{Role: "assistant", Text: "run2 回答"}}
	if _, _, ok, err := s.EndRun(ctx, sid, r2, 1, "complete", nil, mhRowsFromTurn(r2, turn2), turn2); err != nil || !ok {
		t.Fatalf("EndRun(r2): ok=%v err=%v", ok, err)
	}

	s.mustAcquire(t, sid, r3, "m_3", "run3 用户消息")
	staged := []StagedCompaction{
		{DropRunIDs: []RunID{r1}, Summary: "S1", AttachRun: r1},
		{DropRunIDs: []RunID{r2}, Summary: "S2", AttachRun: r2},
	}
	if _, _, ok, err := s.EndRun(ctx, sid, r3, 1, "complete", staged, nil, nil); err != nil || !ok {
		t.Fatalf("EndRun(r3, staged 列表): ok=%v err=%v", ok, err)
	}

	// 并集翻转：两笔 DropRunIDs 的 run 原文行都翻死。
	if !s.sqlBool(t, `SELECT bool_and(compacted) FROM run_model_messages WHERE run_id IN (?, ?) AND seq >= 1`, r1, r2) {
		t.Error("两笔 DropRunIDs 的原文行应全翻 compacted=true（并集）")
	}
	// 只落最后一份：第一份摘要（挂 r_1）从未落库。
	if n := s.count(t, &RunModelMessage{}, "run_id = ? AND seq = 0", r1); n != 0 {
		t.Errorf("r_1 seq0 %d 行——第一份摘要应被弃（从未落库）", n)
	}
	var text string
	if err := s.db.Raw(`SELECT text FROM run_model_messages WHERE run_id = ? AND seq = 0 AND compacted = false`, r2).Row().Scan(&text); err != nil {
		t.Fatal(err)
	}
	if text != "S2" {
		t.Errorf("r_2 seq0 = %q, want S2（最后一份）", text)
	}
	if n := s.count(t, &RunModelMessage{}, "session_id = ? AND seq = 0 AND compacted = false", sid); n != 1 {
		t.Errorf("活 seq0 = %d 行, want 1", n)
	}
}

// C3 变异检查锚（挪事务探测器）：闸已放后再 EndRun（带 staged）→ 空转，staged 一笔都不许多写。
// 若有人把 staged 写挪出「闸在手上」的事务守卫，这条立刻红。
func TestEndRunGateLostWithStagedNoop(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t, testLease, testTTL)
	sid, r1, r2 := SessionID("s_1"), RunID("r_1"), RunID("r_2")
	s.mustAcquire(t, sid, r1, "m_1", "run1 用户消息")
	s.mustDelta(t, ctx, r1, "run1 回答")
	turn1 := []TurnEntry{{Role: "assistant", Text: "run1 回答"}}
	if _, _, ok, err := s.EndRun(ctx, sid, r1, 1, "complete", nil, mhRowsFromTurn(r1, turn1), turn1); err != nil || !ok {
		t.Fatalf("EndRun(r1): ok=%v err=%v", ok, err)
	}
	s.mustAcquire(t, sid, r2, "m_2", "run2 用户消息")

	// r2 的闸先被别人放掉（模拟清扫/易主），再带 staged 调 EndRun：必须整笔空转。
	if _, _, ok, err := s.EndRun(ctx, sid, r2, 1, "error", nil, nil, nil); err != nil || !ok {
		t.Fatalf("前置 EndRun(r2, error): ok=%v err=%v", ok, err)
	}
	staged := []StagedCompaction{{DropRunIDs: []RunID{r1, r2}, Summary: "幽灵摘要", AttachRun: r1}}
	if _, _, ok, err := s.EndRun(ctx, sid, r2, 1, "complete", staged, nil, nil); err != nil || ok {
		t.Fatalf("闸失后 EndRun: ok=%v err=%v, want false/nil（空转）", ok, err)
	}
	if n := s.count(t, &RunModelMessage{}, "session_id = ? AND seq = 0", sid); n != 0 {
		t.Errorf("闸失后写出 seq0 行 %d 笔——staged 写越过了「闸在手上」守卫", n)
	}
	if !s.sqlBool(t, `SELECT bool_and(compacted = false) FROM run_model_messages WHERE session_id = ?`, sid) {
		t.Error("闸失后出现了 compacted 翻转——staged 写越过了「闸在手上」守卫")
	}
}

// TestRunStatusDerivation 盖 doc/30 A1 的读侧派生：五种状态、resumeCount 边界、resumable、
// 未知 run，以及 session 端点新加的 lastRunId（与 lastRunStatus 指同一场 run）。
// 拨表代替等租约：lease_until 直接改到过去 = 「执行者已经不在了」，与进程真死同一条判定。
func TestRunStatusDerivation(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t, testLease, testTTL)
	sid, rid := SessionID("s_1"), RunID("r_1")
	s.mustAcquire(t, sid, rid, "m_1", "hi")
	exec := func(query string, args ...any) {
		t.Helper()
		if err := s.db.WithContext(ctx).Exec(query, args...).Error; err != nil {
			t.Fatalf("SQL %s: %v", query, err)
		}
	}
	statusOf := func() RunState {
		t.Helper()
		st, found, err := s.RunStatus(ctx, rid, 3)
		if err != nil || !found {
			t.Fatalf("RunStatus(%s): found=%v err=%v", rid, found, err)
		}
		return st
	}

	// 1) running：租约活着（AcquireRun 出生即带）；session 的 live/last 两处都指它。
	st := statusOf()
	if st.SessionID != sid || st.Status != "running" || st.ResumeCount != 0 || st.Resumable {
		t.Fatalf("running 派生 = %+v, want status=running count=0 resumable=false", st)
	}
	live, _, lastStatus, lastRunID, exists, err := s.SessionStatus(ctx, sid, testOwner)
	if err != nil || !exists || live != rid || lastStatus != "running" || lastRunID != rid {
		t.Fatalf("session(running) = live:%q status:%q last:%q exists:%v err:%v", live, lastStatus, lastRunID, exists, err)
	}

	// 2) interrupted：租约过期，runs.status 仍是 running——读侧当场派生，不用等清扫。
	exec(`UPDATE runs SET lease_until = now() - interval '1 second' WHERE id = ?`, rid)
	st = statusOf()
	if st.Status != "interrupted" || st.ResumeCount != 0 || !st.Resumable {
		t.Fatalf("interrupted 派生 = %+v, want status=interrupted count=0 resumable=true", st)
	}
	live, _, lastStatus, lastRunID, _, _ = s.SessionStatus(ctx, sid, testOwner)
	if live != "" || lastStatus != "interrupted" || lastRunID != rid {
		t.Fatalf("session(interrupted) = live:%q status:%q last:%q, want \"\"/interrupted/%q", live, lastStatus, lastRunID, rid)
	}

	// 3) resumeCount 边界：epoch-1；恰等于上限（3）时不再可续。
	exec(`UPDATE runs SET lease_epoch = 3 WHERE id = ?`, rid)
	if st = statusOf(); st.ResumeCount != 2 || !st.Resumable {
		t.Fatalf("epoch=3 = %+v, want count=2 resumable=true", st)
	}
	exec(`UPDATE runs SET lease_epoch = 4 WHERE id = ?`, rid)
	if st = statusOf(); st.ResumeCount != 3 || st.Resumable {
		t.Fatalf("epoch=4(上限 3) = %+v, want count=3 resumable=false", st)
	}

	// 4) 终态原样透出（complete/error/stopped），resumable 恒 false；lastRunStatus 同步。
	for _, status := range []string{"complete", "error", "stopped"} {
		exec(`UPDATE runs SET status = ?, lease_until = NULL WHERE id = ?`, status, rid)
		if st = statusOf(); st.Status != status || st.Resumable {
			t.Fatalf("终态 %s 派生 = %+v, want status=%s resumable=false", status, st, status)
		}
		_, _, lastStatus, _, _, _ = s.SessionStatus(ctx, sid, testOwner)
		if lastStatus != status {
			t.Fatalf("session lastRunStatus = %q, want %q", lastStatus, status)
		}
	}

	// 5) 未知 run：found=false（HTTP 层 404），不伪造状态。
	if _, found, err := s.RunStatus(ctx, "r_nope", 3); err != nil || found {
		t.Fatalf("未知 run: found=%v err=%v, want false/nil", found, err)
	}
}

// scanTK 扫本库 tk:*。测试库在 newTestStore 开头已清空，扫出来的就是这一场造的键。
func (s *Store) scanTK(t *testing.T, ctx context.Context) []string {
	t.Helper()
	var out []string
	var cursor uint64
	for {
		keys, next, err := s.rdb.Scan(ctx, cursor, keyPrefix+"*", 500).Result()
		if err != nil {
			t.Fatalf("SCAN tk:*: %v", err)
		}
		out = append(out, keys...)
		if next == 0 {
			return out
		}
		cursor = next
	}
}

func keysOnly(keys []string, allow ...string) error {
	ok := map[string]bool{}
	for _, k := range allow {
		ok[k] = true
	}
	for _, k := range keys {
		if !ok[k] {
			return fmt.Errorf("意外的键 %s（允许 %v）", k, allow)
		}
	}
	return nil
}

// TestEndRunRootTextComesFromTurn：定稿正文来自 turn 的 root assistant 累计，不读 Redis。
// 不写 delta；旧实现 GET 空串，会把 assistant 行写成空。
func TestEndRunRootTextComesFromTurn(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t, testLease, testTTL)
	sid, rid := SessionID("s_turn"), RunID("r_turn")
	s.mustAcquire(t, sid, rid, "m_turn", "hi")
	turn := []TurnEntry{
		{Role: "assistant", Text: "A"},
		{Role: "assistant", Text: "B"},
	}
	if _, _, ok, err := s.EndRun(ctx, sid, rid, 1, "complete", nil, mhRowsFromTurn(rid, turn), turn); err != nil || !ok {
		t.Fatalf("EndRun: ok=%v err=%v", ok, err)
	}
	var text string
	if err := s.db.Raw(`SELECT text FROM runlog_entries WHERE run_id = ? AND role = 'assistant' AND agent IS NULL`, rid).Row().Scan(&text); err != nil {
		t.Fatal(err)
	}
	if text != "AB" {
		t.Errorf("runlog assistant text = %q, want %q", text, "AB")
	}
}

// TestEndRunSurvivesRedisOutage：PG 事务提交之后 Redis 才写 terminal。
// 把 rdb 换成不可达客户端后，EndRun 仍 ok=true、正文已落库，err 来自 terminal 写失败。
func TestEndRunSurvivesRedisOutage(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t, testLease, testTTL)
	sid, rid := SessionID("s_outage"), RunID("r_outage")
	s.mustAcquire(t, sid, rid, "m_outage", "hi")
	s.mustDelta(t, ctx, rid, "ignored")
	old := s.rdb
	dead := redis.NewClient(&redis.Options{Addr: "127.0.0.1:1", DialTimeout: 50 * time.Millisecond, MaxRetries: -1})
	s.rdb = dead
	defer func() {
		s.rdb = old
		_ = dead.Close()
	}()
	turn := []TurnEntry{{Role: "assistant", Text: "AB"}}
	_, _, ok, err := s.EndRun(ctx, sid, rid, 1, "complete", nil, mhRowsFromTurn(rid, turn), turn)
	if !ok {
		t.Fatalf("Redis 不可达时 PG 事务仍应提交: ok=%v err=%v", ok, err)
	}
	if err == nil {
		t.Fatal("terminal 写失败应让 err 非 nil")
	}
	var text string
	if err := s.db.Raw(`SELECT text FROM runlog_entries WHERE run_id = ? AND role = 'assistant' AND agent IS NULL`, rid).Row().Scan(&text); err != nil {
		t.Fatal(err)
	}
	if text != "AB" {
		t.Errorf("runlog assistant text = %q, want %q", text, "AB")
	}
}

// TestAppendStillRejectsWrongEpoch：令牌不等时 delta 与工具帧都不进 runlive；本代令牌仍可写。
func TestAppendStillRejectsWrongEpoch(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t, testLease, testTTL)
	sid, rid := SessionID("s_epoch"), RunID("r_epoch")
	s.mustAcquire(t, sid, rid, "m_epoch", "hi")
	before := s.llen(t, ctx, keyRunlive(rid))
	if accepted, err := s.AppendFrame(ctx, rid, 2, Frame{Kind: "delta", Text: "x"}); err != nil || accepted {
		t.Fatalf("错 epoch AppendFrame(delta) accepted=%v err=%v, want false", accepted, err)
	}
	if accepted, err := s.AppendFrame(ctx, rid, 2, Frame{Kind: "tool_call"}); err != nil || accepted {
		t.Fatalf("错 epoch AppendFrame(tool_call) accepted=%v err=%v, want false", accepted, err)
	}
	if got := s.llen(t, ctx, keyRunlive(rid)); got != before {
		t.Fatalf("拒写后 LLEN = %d, want %d", got, before)
	}
	if accepted, err := s.AppendFrame(ctx, rid, 1, Frame{Kind: "delta", Text: "x"}); err != nil || !accepted {
		t.Fatalf("本代 AppendFrame(delta) accepted=%v err=%v, want true", accepted, err)
	}
	if got := s.llen(t, ctx, keyRunlive(rid)); got != before+1 {
		t.Fatalf("本代写入后 LLEN = %d, want %d", got, before+1)
	}
}

// TestRunLeavesOnlyRunliveAndEpoch：一场 run 的 Redis 键只有 runlive 与 runepoch；收尾后只剩 runlive。
func TestRunLeavesOnlyRunliveAndEpoch(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t, testLease, testTTL)
	sid, rid := SessionID("s_only"), RunID("r_only")
	s.mustAcquire(t, sid, rid, "m_only", "hi")
	s.mustDelta(t, ctx, rid, "A")
	s.mustDelta(t, ctx, rid, "B")
	if accepted, err := s.AppendFrame(ctx, rid, 1, Frame{Kind: "tool_call", Name: "get_time"}); err != nil || !accepted {
		t.Fatalf("AppendFrame: accepted=%v err=%v", accepted, err)
	}
	mid := s.scanTK(t, ctx)
	if err := keysOnly(mid, keyRunlive(rid), keyRunepoch(rid)); err != nil {
		t.Fatal(err)
	}
	if len(mid) != 2 {
		t.Fatalf("进行中键 = %v, want runlive + runepoch", mid)
	}
	turn := []TurnEntry{{Role: "assistant", Text: "AB"}}
	if _, _, ok, err := s.EndRun(ctx, sid, rid, 1, "complete", nil, mhRowsFromTurn(rid, turn), turn); err != nil || !ok {
		t.Fatalf("EndRun: ok=%v err=%v", ok, err)
	}
	left := s.scanTK(t, ctx)
	// EndRun 提交后追加一条调度器唤醒（doc/72 §9.1）；那是调度器共享流，不是 run 自己的键。
	if err := keysOnly(left, keyRunlive(rid), keyTaskWake); err != nil {
		t.Fatal(err)
	}
	var runScoped int
	for _, k := range left {
		if k != keyTaskWake {
			runScoped++
		}
	}
	if runScoped != 1 {
		t.Fatalf("EndRun 后 run 作用域键 = %v, want 只剩 runlive", left)
	}
}

// TestSeedResumeLeavesOnlyRunliveAndEpoch：续跑种子只留两键；旧令牌拒写、新令牌可写。
func TestSeedResumeLeavesOnlyRunliveAndEpoch(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t, testLease, testTTL)
	sid, rid := SessionID("s_seed"), RunID("r_seed")
	s.mustAcquire(t, sid, rid, "m_seed", "hi")
	s.mustDelta(t, ctx, rid, "半")
	if err := s.db.WithContext(ctx).Exec(
		`UPDATE runs SET lease_until = now() - interval '1 second' WHERE id = ?`, rid).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.InsertJournal(ctx, RunJournal{RunID: rid, Epoch: 1, Role: "assistant", Text: "半场"}); err != nil {
		t.Fatal(err)
	}
	claim, err := s.ClaimResume(ctx, rid, 3)
	if err != nil {
		t.Fatalf("ClaimResume: %v", err)
	}
	frame := `{"kind":"resume","agent":"","model":"","text":"半场"}`
	if err := s.seedResume(ctx, rid, claim.Epoch, frame); err != nil {
		t.Fatalf("seedResume: %v", err)
	}
	keys := s.scanTK(t, ctx)
	if err := keysOnly(keys, keyRunlive(rid), keyRunepoch(rid)); err != nil {
		t.Fatal(err)
	}
	if len(keys) != 2 {
		t.Fatalf("seed 后键 = %v, want runlive + runepoch", keys)
	}
	if ttl := s.ttlOf(t, ctx, keyRunepoch(rid)); ttl <= 0 {
		t.Fatalf("seed 后 runepoch TTL = %v, want > 0（SET 之后要补 PEXPIRE）", ttl)
	}
	before := s.llen(t, ctx, keyRunlive(rid))
	if accepted, err := s.AppendFrame(ctx, rid, 1, Frame{Kind: "delta", Text: "x"}); err != nil || accepted {
		t.Fatalf("旧 epoch AppendFrame(delta) accepted=%v err=%v, want false", accepted, err)
	}
	if accepted, err := s.AppendFrame(ctx, rid, 1, Frame{Kind: "tool_call"}); err != nil || accepted {
		t.Fatalf("旧 epoch AppendFrame(tool_call) accepted=%v err=%v, want false", accepted, err)
	}
	if got := s.llen(t, ctx, keyRunlive(rid)); got != before {
		t.Fatalf("旧令牌拒写后 LLEN = %d, want %d", got, before)
	}
	if accepted, err := s.AppendFrame(ctx, rid, claim.Epoch, Frame{Kind: "delta", Text: "新"}); err != nil || !accepted {
		t.Fatalf("新 epoch AppendFrame(delta) accepted=%v err=%v, want true", accepted, err)
	}
	if accepted, err := s.AppendFrame(ctx, rid, claim.Epoch, Frame{Kind: "tool_result", Output: "ok"}); err != nil || !accepted {
		t.Fatalf("新 epoch AppendFrame accepted=%v err=%v, want true", accepted, err)
	}
}

// TestTenantGateConcurrent：租户并发闸的存储级证据（doc/43）。
//
// 场景：同一个租户（max_concurrent_runs=2），8 个请求**同时**开跑，每个都是不同的
// 会话 → 会话闸（one_live_run_per_session）不参与，只考租户闸。
//
// 闸在 DB 里（Store.lockTenantGate）：数活 run 与插 run 行在同一笔 PG 事务里，中间持一把
// 所有副本共享的顾问锁 → 并发下**恰好放行上限那么多**，其余被闸拒（errTenantFull，
// 调用方回 429）。
//
// 这条用例就是那把锁的回归网：把锁去掉（退回 API 层「数一遍 → 比上限 → 放行」）→
// 8 个请求都数到「还没人提交」→ 全部放行 → 放行数变 8，本用例立刻红。
//
// 顺带钉住两件事：① 被闸拒的请求**零痕迹**（它插的会话行随整笔事务回滚）；
// ② 库里活着的场数恰好等于上限（不是小于，是等于）。
func TestTenantGateConcurrent(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t, testLease, testTTL)

	// 一个真的租户行：闸要读它的 max_concurrent_runs（缺行会落回默认 8，那是另一条分支）。
	if err := s.db.Create(&Tenant{
		ID: "t_gate", Kind: "personal", Name: "gate", Status: "active", Plan: "free",
		CreatedBy: "u_test", MaxConcurrentRuns: 2,
	}).Error; err != nil {
		t.Fatalf("建租户行: %v", err)
	}

	const n = 8
	var wg sync.WaitGroup
	var mu sync.Mutex
	ok, full, other := 0, 0, 0

	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			sid := SessionID(fmt.Sprintf("s_gate_%d", i))
			rid := RunID(fmt.Sprintf("r_gate_%d", i))
			acquired, err := s.AcquireRun(ctx, sid, rid,
				Row{RunID: rid, Role: "user", MessageID: fmt.Sprintf("m_g%d", i), Text: "hi"},
				principal{UserID: "u_test", TenantID: "t_gate", Role: "owner"}, "", "agent")
			mu.Lock()
			defer mu.Unlock()
			switch {
			case err == nil && acquired:
				ok++
			case errors.Is(err, errTenantFull):
				full++
			default:
				other++
				t.Logf("第 %d 个请求：意外结果 acquired=%v err=%v", i, acquired, err)
			}
		}(i)
	}
	wg.Wait()

	t.Logf("放行=%d 闸拒=%d 其他=%d（上限 2，并发 %d）", ok, full, other, n)
	if ok != 2 {
		t.Errorf("放行 %d 场，上限 2 —— 超发或误拒", ok)
	}
	if full != n-2 {
		t.Errorf("闸拒 %d 个，应为 %d", full, n-2)
	}
	if other != 0 {
		t.Errorf("%d 个请求既没放行也没被闸拒（不该有别的结局）", other)
	}
	// 活着的场数恰好等于上限。
	live, err := s.CountLiveRuns(ctx, "t_gate")
	if err != nil {
		t.Fatal(err)
	}
	if live != 2 {
		t.Errorf("库里活 run %d 场，上限 2", live)
	}
	// 被闸拒的请求零痕迹：会话行与 run 行都只有放行的那两场。
	if got := s.count(t, &Session{}, "tenant_id = ?", "t_gate"); got != 2 {
		t.Errorf("sessions 行数 = %d, want 2（被闸拒的请求不得留下会话行）", got)
	}
	if got := s.count(t, &Run{}, "status = ?", "running"); got != 2 {
		t.Errorf("runs 活行数 = %d, want 2", got)
	}
}
