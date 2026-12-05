package runengine

import (
	"context"
	"errors"
	"net/http/httptest"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
)

func newStreamRouter(t *testing.T, s *Store) *gin.Engine {
	t.Helper()
	gin.SetMode(gin.TestMode)
	srv := &Server{store: s, w: 200}
	r := gin.New()
	r.Use(func(c *gin.Context) {
		c.Set("tako.principal", testOwner)
		c.Next()
	})
	r.GET("/api/runs/:runId/stream", srv.getRunStream)
	return r
}

// doStream 打一次流。lastEventID 空 = 不带头；ctx 非 nil 时挂到请求上（心跳/取消测用）。
func doStream(t *testing.T, r *gin.Engine, runID, lastEventID string, ctx context.Context) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest("GET", "/api/runs/"+runID+"/stream", nil)
	if ctx != nil {
		req = req.WithContext(ctx)
	}
	if lastEventID != "" {
		req.Header.Set("Last-Event-ID", lastEventID)
	}
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	return rec
}

// 1. 已定稿 run 的存量重放：start/delta/terminal 各一个 event 块，data = 帧 JSON 原文，
// terminal 是最后一块，其后零字节（服务端关连接）。
func TestRunStreamReplaysTerminalRun(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t, testLease, testTTL)
	sid, rid := SessionID("s_1"), RunID("r_1")
	s.mustAcquire(t, sid, rid, "m_1", "hi")
	s.mustDelta(t, ctx, rid, "你好")
	if _, _, _, err := s.EndRun(ctx, sid, rid, 1, "complete", nil, nil, nil); err != nil {
		t.Fatal(err)
	}

	body := doStream(t, newStreamRouter(t, s), string(rid), "", nil).Body.String()
	wantStart := "id: 1\nevent: frame\ndata: {\"eventOffset\":1,\"kind\":\"start\",\"agent\":\"\",\"model\":\"\",\"messageId\":\"m_1\"}\n\n"
	wantDelta := "id: 2\nevent: frame\ndata: {\"eventOffset\":2,\"kind\":\"delta\",\"agent\":\"\",\"model\":\"\",\"text\":\"你好\"}\n\n"
	wantTerminal := "id: 3\nevent: frame\ndata: {\"eventOffset\":3,\"kind\":\"terminal\",\"agent\":\"\",\"model\":\"\",\"status\":\"complete\"}\n\n"
	if !strings.Contains(body, wantStart) {
		t.Errorf("缺 start 块，body =\n%s", body)
	}
	if !strings.Contains(body, wantDelta) {
		t.Errorf("缺 delta 块，body =\n%s", body)
	}
	if !strings.HasSuffix(body, wantTerminal) {
		t.Errorf("terminal 不是最后一块（其后应零字节），body =\n%s", body)
	}
}

// 2. runlive 键不存在（从未存在与 TTL 过期同语义）→ 一条 gone 事件后关闭。
func TestRunStreamGone(t *testing.T) {
	s := newTestStore(t, testLease, testTTL)
	rec := doStream(t, newStreamRouter(t, s), "r_never", "", nil)
	if got := rec.Body.String(); got != "event: gone\n\n" {
		t.Errorf("body = %q, want %q", got, "event: gone\n\n")
	}
}

// 3. Last-Event-ID 续传：从 offset > N 继续（首块 id=N+1），N 之前的帧不重放；
// 非法值与缺省同宽容 = 0（全量重放）。
func TestRunStreamLastEventID(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t, testLease, testTTL)
	sid, rid := SessionID("s_1"), RunID("r_1")
	s.mustAcquire(t, sid, rid, "m_1", "hi")
	s.mustDelta(t, ctx, rid, "一")
	s.mustDelta(t, ctx, rid, "二")
	if _, _, _, err := s.EndRun(ctx, sid, rid, 1, "complete", nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	r := newStreamRouter(t, s)

	body := doStream(t, r, string(rid), "2", nil).Body.String()
	if strings.Contains(body, "id: 1\n") || strings.Contains(body, "id: 2\n") {
		t.Errorf("Last-Event-ID=2 不应重放前两帧，body =\n%s", body)
	}
	if !strings.HasPrefix(body, "id: 3\nevent: frame\n") {
		t.Errorf("首块应是 id: 3，body =\n%s", body)
	}
	if !strings.Contains(body, "\"kind\":\"terminal\"") {
		t.Errorf("应推到 terminal 收尾，body =\n%s", body)
	}

	if got := doStream(t, r, string(rid), "abc", nil).Body.String(); !strings.Contains(got, "id: 1\n") {
		t.Errorf("非法 Last-Event-ID 应按 0 全量重放，body =\n%s", got)
	}
}

// 4. 心跳：静默期（无 terminal、无新帧）按间隔写出 `: ping` 注释帧；
// 请求 ctx 取消（客户端断开）时循环退出。
func TestRunStreamHeartbeat(t *testing.T) {
	oldTail, oldBeat := sseTailInterval, sseHeartbeatInterval
	sseTailInterval, sseHeartbeatInterval = 20*time.Millisecond, 40*time.Millisecond
	defer func() { sseTailInterval, sseHeartbeatInterval = oldTail, oldBeat }()

	s := newTestStore(t, testLease, testTTL)
	sid, rid := SessionID("s_1"), RunID("r_1")
	s.mustAcquire(t, sid, rid, "m_1", "hi")

	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	body := doStream(t, newStreamRouter(t, s), string(rid), "", ctx).Body.String()
	if n := strings.Count(body, ": ping\n\n"); n < 2 {
		t.Errorf("200ms 静默期 : ping 出现 %d 次, want >= 2；body =\n%s", n, body)
	}
}

// cappedStreamWriter 写满 limit 次后返回错误 = 模拟客户端被写断。
// 目的是万一将来回归（读满一批不推进游标），测试判红而不是全速空转挂死。
type cappedStreamWriter struct {
	*httptest.ResponseRecorder
	writes int
	limit  int
}

func (c *cappedStreamWriter) Write(p []byte) (int, error) {
	c.writes++
	if c.writes > c.limit {
		return 0, errors.New("stream test: client disconnected")
	}
	return c.ResponseRecorder.Write(p)
}

func (c *cappedStreamWriter) WriteString(s string) (int, error) {
	return c.Write([]byte(s))
}

var streamIDLine = regexp.MustCompile(`(?m)^id: (\d+)$`)

// assertStreamBacklogBeyondBatch 以单批上限 W=2 打一次流，断言已造好的 7 帧
// （start + 5 delta + terminal）id 恰为 1..7 各一次、最后一块是 terminal、其后零字节。
func assertStreamBacklogBeyondBatch(t *testing.T, s *Store, rid RunID, p principal) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	srv := &Server{store: s, w: 2}
	r := gin.New()
	r.Use(func(c *gin.Context) { c.Set("tako.principal", p); c.Next() })
	r.GET("/api/runs/:runId/stream", srv.getRunStream)

	req := httptest.NewRequest("GET", "/api/runs/"+string(rid)+"/stream", nil)
	rec := &cappedStreamWriter{ResponseRecorder: httptest.NewRecorder(), limit: 40}
	r.ServeHTTP(rec, req)
	body := rec.Body.String()

	var ids []string
	for _, m := range streamIDLine.FindAllStringSubmatch(body, -1) {
		ids = append(ids, m[1])
	}
	if got := strings.Join(ids, ","); got != "1,2,3,4,5,6,7" {
		t.Errorf("id 序列 = %v, want 1..7 各一次（写入 %d 次，上限 %d，触顶 = 模拟客户端被写断）；body 前 400 字节 =\n%s",
			ids, rec.writes, rec.limit, body[:min(400, len(body))])
	}
	blocks := strings.Split(strings.TrimSuffix(body, "\n\n"), "\n\n")
	if last := blocks[len(blocks)-1]; !strings.HasPrefix(last, "id: 7\nevent: frame\n") || !strings.Contains(last, `"kind":"terminal"`) {
		t.Errorf("最后一块应是 id: 7 的 terminal 帧，实际 =\n%s", last)
	}
	if !strings.HasSuffix(body, "\n\n") {
		t.Errorf("terminal 之后应零字节，body 结尾 = %q", body[max(0, len(body)-40):])
	}
}

// 5. 积压超过单批上限 W（server / Redis 路径）：7 帧、W=2，逐帧递增推到 terminal，零重复。
func TestRunStreamBacklogBeyondBatch(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t, testLease, testTTL)
	sid, rid := SessionID("s_1"), RunID("r_1")
	s.mustAcquire(t, sid, rid, "m_1", "hi")
	for i := 0; i < 5; i++ {
		s.mustDelta(t, ctx, rid, "d"+strconv.Itoa(i))
	}
	if _, _, _, err := s.EndRun(ctx, sid, rid, 1, "complete", nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	assertStreamBacklogBeyondBatch(t, s, rid, testOwner)
}

// 6. 同一条契约走 durable（SQLite durable_live_frames）路径：W=2、7 帧积压，逐帧递增到 terminal。
func TestDurableRunStreamBacklogBeyondBatch(t *testing.T) {
	dir := t.TempDir()
	s := openDurableForTest(t, filepath.Join(dir, "state", "tako.db"), filepath.Join(dir, "workspace"))
	ctx := context.Background()
	if err := s.SeedDurableOperator(ctx, "durable-stream@example.com", "durable-pass"); err != nil {
		t.Fatal(err)
	}
	var user User
	if err := s.db.Where("email = ?", "durable-stream@example.com").Take(&user).Error; err != nil {
		t.Fatal(err)
	}
	var wsRow Workspace
	if err := s.db.Where("user_id = ? AND is_default = ?", user.ID, true).Take(&wsRow).Error; err != nil {
		t.Fatal(err)
	}
	p := principal{UserID: user.ID, Email: user.Email, TenantID: *user.DefaultTenantID, Role: "owner"}
	sid, rid := SessionID("s_durable"), RunID("r_durable")
	if ok, err := s.AcquireRun(ctx, sid, rid, Row{MessageID: "m_1", Role: "user", Text: "hi"}, p, wsRow.ID, "agent"); err != nil || !ok {
		t.Fatalf("AcquireRun = %v, %v", ok, err)
	}
	for i := 0; i < 5; i++ {
		if accepted, err := s.AppendFrame(ctx, rid, 1, Frame{Kind: "delta", Text: "d" + strconv.Itoa(i)}); err != nil || !accepted {
			t.Fatalf("AppendFrame delta %d: accepted=%v err=%v", i, accepted, err)
		}
	}
	if _, _, _, err := s.EndRun(ctx, sid, rid, 1, "complete", nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	assertStreamBacklogBeyondBatch(t, s, rid, p)
}

// 7. 单批上限 W=0：ReadFrames 走「只答存在性」的探测分支（redisstore.go:154 /
//    durable_live.go:65），永远返回空批。handler 判「读满」时必须把空批排除，
//    否则它不睡地空转（每轮读 0 条、100% CPU）。
//    判据是**心跳条数**：心跳按 sseHeartbeatInterval 写一次。空转时循环体每轮都跑，
//    300ms 内能写几百上千条；睡对了（tail=20ms）就只有十几条。
//    注意不能用「handler 是否返回」当判据：ctx 到期后 ReadFrames 报错也会让它返回，
//    两种实现都返回，红绿不分。
func TestRunStreamBatchWindowZeroDoesNotSpin(t *testing.T) {
	oldTail, oldBeat := sseTailInterval, sseHeartbeatInterval
	sseTailInterval, sseHeartbeatInterval = 20*time.Millisecond, time.Millisecond
	defer func() { sseTailInterval, sseHeartbeatInterval = oldTail, oldBeat }()

	s := newTestStore(t, testLease, testTTL)
	sid, rid := SessionID("s_1"), RunID("r_1")
	s.mustAcquire(t, sid, rid, "m_1", "hi")
	// 写一帧 → runlive 键存在（exists=true）：空转的前提是「键在、但一帧也读不出来」。
	// 没有这一步，handler 会因 !exists 直接回 gone 退出，压根走不到循环体。
	s.mustDelta(t, context.Background(), rid, "x")

	gin.SetMode(gin.TestMode)
	srv := &Server{store: s, w: 0}
	r := gin.New()
	r.Use(func(c *gin.Context) { c.Set("tako.principal", testOwner); c.Next() })
	r.GET("/api/runs/:runId/stream", srv.getRunStream)

	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	req := httptest.NewRequest("GET", "/api/runs/"+string(rid)+"/stream", nil).WithContext(ctx)
	rec := httptest.NewRecorder()

	done := make(chan struct{})
	go func() {
		r.ServeHTTP(rec, req)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("W=0 时流 handler 没有退出：它不睡地空转，ctx 到期也不返回")
	}
	body := rec.Body.String()
	// 睡对了：300ms / 20ms ≈ 15 轮，每轮一条心跳。空转：几百上千条。
	if pings := strings.Count(body, ": ping\n\n"); pings > 60 {
		t.Errorf("W=0 时 handler 在空转：300ms 内写了 %d 条心跳（睡对了应 ≤ 60）", pings)
	}
	// W=0 的语义是「只答存在性」：流这一路读不出帧（frames 端点同样读不出）。
	if strings.Contains(body, "event: frame") {
		t.Errorf("W=0 时不该推出帧，body =\n%s", body)
	}
}
