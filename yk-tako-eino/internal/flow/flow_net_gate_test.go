package flow

// Flow 联网审批网关的存储半回归网（doc/95 §4.5 修订「一个提示一直等」+ 终态收口器）。
// 跑在真实例上（与 store_test 同一前置）：PG 5433 临时库 + Redis 6390 db1；
// 环境不在时大声失败（newTestStore 内 t.Fatalf），不静默跳过。
//
// 钉住的行为：
//  1. 三档放行判定与 session 记忆（已决定行 24h 内免审批）；
//  2. 并发 call 合流同一条 pending（advisory lock + 复用最早行）；
//  3. 无上限等待：多轮轮询不删行、不返回；唯一退出路径是 ctx 取消；
//  4. 终态收口器：run 收场/行缺失 → 条件删行 + resolved(flow_ended)；
//     run 仍活着（running/settling/stopping/waiting_user）→ 行不动；
//  5. 代理面：deny → 403 net_denied 原句；gate 放行 → 进 serveNetSearch 校验。

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"gorm.io/gorm"

	"yk-tako-eino/internal/runengine"
)

// netGateTestReq 造一次放行判定的输入。session 决定记忆键，flow 挂审批行，call 合流键。
func netGateTestReq(tenant, session, flow, call, policy string) FlowNetGateRequest {
	return FlowNetGateRequest{
		TenantID: tenant, SessionID: session, FlowID: flow, CallID: call,
		AgentName: "researcher", Policy: policy,
	}
}

// seedNetGateFlowRun 造一条 flow_runs 行（终态收口器的 JOIN 靶子）。status 由调用方给。
func seedNetGateFlowRun(t *testing.T, db *gorm.DB, id, tenant, status string) {
	t.Helper()
	now := time.Now().UTC()
	err := db.Exec(`INSERT INTO flow_runs (id,tenant_id,user_id,workspace_id,source_session_id,source_run_id,
	  create_idempotency_key,goal,status,net_policy,script,args_json,allow_agents,recovery_root,created_at,updated_at)
	  VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		id, tenant, "u_"+tenant, "w_"+tenant, "s_"+id, "r_"+id, "k_"+id, "goal "+id, status,
		runengine.FlowNetAutonomous, "def agent(): pass", "{}", "[]", id, now, now).Error
	if err != nil {
		t.Fatalf("seed flow run %s(%s): %v", id, status, err)
	}
}

// waitNetGatePending 轮询等一条 pending 审批行出现，返回行 id。
func waitNetGatePending(t *testing.T, db *gorm.DB, session string) string {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		var row FlowNetApproval
		err := db.Where("session_id=? AND status='pending'", session).Order("created_at,id").Take(&row).Error
		if err == nil {
			return row.ID
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("pending approval for session %s never appeared", session)
	return ""
}

// netGateResolvedEvents 读本租户事件流里 resolved 事件的载荷。
func netGateResolvedEvents(t *testing.T, s *Store, tenant string) []FlowNetApprovalResolvedPayload {
	t.Helper()
	msgs, err := s.rdb.XRange(context.Background(), runengine.KeyEvents(tenant), "-", "+").Result()
	if err != nil {
		t.Fatalf("XRange events: %v", err)
	}
	out := []FlowNetApprovalResolvedPayload{}
	for _, m := range msgs {
		if m.Values["type"] != eventFlowNetApprovalResolved {
			continue
		}
		var p FlowNetApprovalResolvedPayload
		raw, _ := m.Values["data"].(string)
		if json.Unmarshal([]byte(raw), &p) == nil {
			out = append(out, p)
		}
	}
	return out
}

func netGateEventIDs(t *testing.T, s *Store, tenant string) []string {
	t.Helper()
	msgs, err := s.rdb.XRange(context.Background(), runengine.KeyEvents(tenant), "-", "+").Result()
	if err != nil {
		t.Fatalf("XRange events: %v", err)
	}
	out := []string{}
	for _, m := range msgs {
		if m.Values["type"] == eventFlowNetApprovalResolved {
			id, _ := m.Values["id"].(string)
			out = append(out, id)
		}
	}
	return out
}

func TestFlowNetGateAuthorizeDecisions(t *testing.T) {
	s := newTestStore(t, testLease, testTTL)
	g := NewFlowNetGate(s.db)
	ctx := context.Background()
	ten := "t_gate_" + strings.ToLower(mustULID(t))

	// full：直接放行，不落任何审批行。
	dec, err := g.Authorize(ctx, netGateTestReq(ten, "s_full", "fl_full", "c_full", runengine.FlowNetFull))
	if err != nil || !dec.Allow {
		t.Fatalf("full: dec=%+v err=%v", dec, err)
	}
	var n int64
	s.db.Model(&FlowNetApproval{}).Where("tenant_id=?", ten).Count(&n)
	if n != 0 {
		t.Fatalf("full mode created %d approval rows, want 0", n)
	}

	// autonomous：无记忆 → 落 pending 并挂起；旁路（本测试替「人点卡」）决定 allow → 放行。
	allowDone := make(chan FlowNetDecision, 1)
	allowErr := make(chan error, 1)
	go func() {
		dec, err := g.Authorize(ctx, netGateTestReq(ten, "s_auto", "fl_auto", "c_auto_1", runengine.FlowNetAutonomous))
		allowDone <- dec
		allowErr <- err
	}()
	id := waitNetGatePending(t, s.db, "s_auto")
	if _, err := s.DecideFlowNetApproval(ctx, runengine.Principal{TenantID: ten}, id, "allow"); err != nil {
		t.Fatalf("decide allow: %v", err)
	}
	select {
	case dec := <-allowDone:
		if !dec.Allow {
			t.Fatalf("autonomous allow: dec=%+v", dec)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("autonomous authorize did not return after allow")
	}
	if err := <-allowErr; err != nil {
		t.Fatalf("autonomous allow err: %v", err)
	}

	// 决定后的第二个 call 走 session 记忆：立即返回 allow，不再建行。
	dec, err = g.Authorize(ctx, netGateTestReq(ten, "s_auto", "fl_auto", "c_auto_2", runengine.FlowNetAutonomous))
	if err != nil || !dec.Allow {
		t.Fatalf("autonomous memory: dec=%+v err=%v", dec, err)
	}
	s.db.Model(&FlowNetApproval{}).Where("tenant_id=?", ten).Count(&n)
	if n != 1 {
		t.Fatalf("autonomous rows = %d, want exactly the one decided row", n)
	}

	// deny 原句 + deny 记忆。
	askDone := make(chan FlowNetDecision, 1)
	askErr := make(chan error, 1)
	go func() {
		dec, err := g.Authorize(ctx, netGateTestReq(ten, "s_deny", "fl_deny", "c_deny_1", runengine.FlowNetAutonomous))
		askDone <- dec
		askErr <- err
	}()
	id = waitNetGatePending(t, s.db, "s_deny")
	if _, err := s.DecideFlowNetApproval(ctx, runengine.Principal{TenantID: ten}, id, "deny"); err != nil {
		t.Fatalf("decide deny: %v", err)
	}
	select {
	case dec := <-askDone:
		if dec.Allow || dec.DenyText != flowNetDenyText {
			t.Fatalf("autonomous deny: dec=%+v (want DenyText 原句)", dec)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("autonomous authorize did not return after deny")
	}
	if err := <-askErr; err != nil {
		t.Fatalf("autonomous deny err: %v", err)
	}
	dec, err = g.Authorize(ctx, netGateTestReq(ten, "s_deny", "fl_deny", "c_deny_2", runengine.FlowNetAutonomous))
	if err != nil || dec.Allow || dec.DenyText != flowNetDenyText {
		t.Fatalf("autonomous deny memory: dec=%+v err=%v", dec, err)
	}

	// ask_each：同 session 不共享决定——deny 记忆不拦 ask_each 的新 call。
	ask2 := make(chan FlowNetDecision, 1)
	ask2err := make(chan error, 1)
	go func() {
		dec, err := g.Authorize(ctx, netGateTestReq(ten, "s_deny", "fl_ask", "c_ask_1", runengine.FlowNetAskEach))
		ask2 <- dec
		ask2err <- err
	}()
	id = waitNetGatePending(t, s.db, "s_deny")
	if _, err := s.DecideFlowNetApproval(ctx, runengine.Principal{TenantID: ten}, id, "allow"); err != nil {
		t.Fatalf("decide allow (ask_each): %v", err)
	}
	select {
	case dec := <-ask2:
		if !dec.Allow {
			t.Fatalf("ask_each allow: dec=%+v", dec)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("ask_each authorize did not return after allow")
	}
	if err := <-ask2err; err != nil {
		t.Fatalf("ask_each allow err: %v", err)
	}
}

func TestFlowNetGateConcurrentCallsMerge(t *testing.T) {
	s := newTestStore(t, testLease, testTTL)
	g := NewFlowNetGate(s.db)
	ctx := context.Background()
	ten := "t_gate_" + strings.ToLower(mustULID(t))

	// 并发两个 call（同 session，autonomous）合流同一条 pending；决定后两边都放行。
	const callers = 2
	results := make([]FlowNetDecision, callers)
	errs := make([]error, callers)
	var wg sync.WaitGroup
	for i := 0; i < callers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			results[i], errs[i] = g.Authorize(ctx, netGateTestReq(ten, "s_merge", "fl_merge", "c_merge_"+string(rune('a'+i)), runengine.FlowNetAutonomous))
		}(i)
	}
	id := waitNetGatePending(t, s.db, "s_merge")
	// 稳定窗：等两个 goroutine 都进到挂起循环（多个轮询间隔）再决定。决定早于第二个
	// call 的 adopt 的话，它会走 session 记忆提前返回、留下自己的 pending——那是产码
	// 的正确行为，不是合流失效；这里要钉的是「同窗内只有一条 pending」。
	time.Sleep(2*flowNetApprovalPoll + 200*time.Millisecond)
	var pendingN int64
	s.db.Model(&FlowNetApproval{}).Where("session_id=? AND status='pending'", "s_merge").Count(&pendingN)
	if pendingN != 1 {
		t.Fatalf("pending rows in stabilization window = %d, want exactly one merged pending", pendingN)
	}
	if _, err := s.DecideFlowNetApproval(ctx, runengine.Principal{TenantID: ten}, id, "allow"); err != nil {
		t.Fatalf("decide allow: %v", err)
	}
	wg.Wait()
	for i := range results {
		if errs[i] != nil || !results[i].Allow {
			t.Fatalf("merged caller %d: dec=%+v err=%v", i, results[i], errs[i])
		}
	}
	var n int64
	s.db.Model(&FlowNetApproval{}).Where("session_id=? AND status='pending'", "s_merge").Count(&n)
	if n != 0 {
		t.Fatalf("pending rows after decide = %d, want 0", n)
	}
	s.db.Model(&FlowNetApproval{}).Where("session_id=?", "s_merge").Count(&n)
	if n != 1 {
		t.Fatalf("session rows = %d, want exactly one merged pending", n)
	}
}

func TestFlowNetGateWaitsWithoutDeadline(t *testing.T) {
	s := newTestStore(t, testLease, testTTL)
	g := NewFlowNetGate(s.db)
	ten := "t_gate_" + strings.ToLower(mustULID(t))

	// 无上限：pending 行在远超旧 120s 上限的采样窗里不被删、call 不返回（500ms 一轮，
	// 采样 ≥4 轮）。用真实 DB 状态断言，产码不留测试开关。
	askDone := make(chan FlowNetDecision, 1)
	askErr := make(chan error, 1)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		dec, err := g.Authorize(ctx, netGateTestReq(ten, "s_wait", "fl_wait", "c_wait", runengine.FlowNetAskEach))
		askDone <- dec
		askErr <- err
	}()
	id := waitNetGatePending(t, s.db, "s_wait")
	time.Sleep(4*flowNetApprovalPoll + 200*time.Millisecond)
	var status string
	if err := s.db.Model(&FlowNetApproval{}).Where("id=?", id).Select("status").Take(&status).Error; err != nil {
		t.Fatalf("reload pending: %v", err)
	}
	if status != "pending" {
		t.Fatalf("row status = %q after 4 poll rounds, want pending (无上限等待)", status)
	}
	select {
	case dec := <-askDone:
		t.Fatalf("authorize returned while still pending: %+v", dec)
	default:
	}
	// 人决定 deny → 挂起的 call 拿拒绝原句，行收口为 denied（不删，留记忆/审计）。
	if _, err := s.DecideFlowNetApproval(context.Background(), runengine.Principal{TenantID: ten}, id, "deny"); err != nil {
		t.Fatalf("decide deny: %v", err)
	}
	select {
	case dec := <-askDone:
		if dec.Allow || dec.DenyText != flowNetDenyText {
			t.Fatalf("deny decision: dec=%+v", dec)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("authorize did not return after deny")
	}
	if err := <-askErr; err != nil {
		t.Fatalf("authorize err: %v", err)
	}
	var row FlowNetApproval
	if err := s.db.Where("id=?", id).Take(&row).Error; err != nil {
		t.Fatalf("reload decided row: %v", err)
	}
	if row.Status != "denied" || row.DecidedAt == nil {
		t.Fatalf("row = %+v, want denied with decided_at", row)
	}

	// 唯一的另一条退出路径：call 的 ctx 取消（工具被杀/进程退出）→ 返回 ctx 错误，行留原样。
	ctx2, cancel2 := context.WithCancel(context.Background())
	hangDone := make(chan error, 1)
	go func() {
		_, err := g.Authorize(ctx2, netGateTestReq(ten, "s_wait", "fl_wait", "c_cancel", runengine.FlowNetAskEach))
		hangDone <- err
	}()
	cancelID := waitNetGatePending(t, s.db, "s_wait")
	cancel2()
	select {
	case err := <-hangDone:
		if err != context.Canceled {
			t.Fatalf("cancelled authorize err = %v, want context.Canceled", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("authorize did not exit after ctx cancel")
	}
	var orphan FlowNetApproval
	if err := s.db.Where("id=?", cancelID).Take(&orphan).Error; err != nil || orphan.Status != "pending" {
		t.Fatalf("orphan row = %+v err=%v, want untouched pending（行留给收口器）", orphan, err)
	}
}

func TestFlowNetApprovalFinalizer(t *testing.T) {
	s := newTestStore(t, testLease, testTTL)
	ctx := context.Background()
	ten := "t_fin_" + strings.ToLower(mustULID(t))
	seed := func(runID, approvalID, runStatus string) {
		t.Helper()
		if runStatus != "" {
			seedNetGateFlowRun(t, s.db, runID, ten, runStatus)
		}
		now := time.Now().UTC()
		if err := s.db.Exec(`INSERT INTO flow_net_approvals (id,tenant_id,session_id,flow_id,call_id,agent_name,policy,status,created_at)
		  VALUES (?,?,?,?,?,'researcher','autonomous','pending',?)`,
			approvalID, ten, "s_"+approvalID, runID, "c_"+approvalID, now).Error; err != nil {
			t.Fatalf("seed approval %s: %v", approvalID, err)
		}
	}

	// 1) run 收场（succeeded）→ 行删 + resolved(flow_ended)。
	seed("fl_fin_ok", "fna_fin_ok", FlowStatusSucceeded)
	// 2) run 仍在跑（running）→ 行不动。
	seed("fl_fin_run", "fna_fin_run", FlowStatusRunning)
	// 3) run 行不存在 → 行删 + 事件。
	seed("", "fna_fin_orphan", "")
	// 4) 收场但已 decided 的行不归收口器管（CAS 语义只清 pending）。
	seed("fl_fin_dec", "fna_fin_dec", FlowStatusStopped)
	if err := s.db.Exec(`UPDATE flow_net_approvals SET status='approved', decided_at=now() WHERE id='fna_fin_dec'`).Error; err != nil {
		t.Fatal(err)
	}

	s.finalizeEndedFlowNetApprovals(ctx)

	count := func(id string) int64 {
		var n int64
		s.db.Model(&FlowNetApproval{}).Where("id=?", id).Count(&n)
		return n
	}
	if n := count("fna_fin_ok"); n != 0 {
		t.Fatalf("succeeded-run pending still exists (count=%d), want deleted", n)
	}
	if n := count("fna_fin_run"); n != 1 {
		t.Fatalf("running-run pending deleted, want kept (count=%d)", n)
	}
	if n := count("fna_fin_orphan"); n != 0 {
		t.Fatalf("orphan pending still exists (count=%d), want deleted", n)
	}
	if n := count("fna_fin_dec"); n != 1 {
		t.Fatalf("decided row deleted by finalizer, want kept (count=%d)", n)
	}

	// 事件载荷：两条被删的行各有一条 resolved(flow_ended)；running 的没有。
	events := netGateResolvedEvents(t, s, ten)
	got := map[string]string{}
	for _, e := range events {
		got[e.ApprovalID] = e.Decision
	}
	if got["fna_fin_ok"] != "flow_ended" || got["fna_fin_orphan"] != "flow_ended" {
		t.Fatalf("resolved payloads = %v, want flow_ended for the two deleted rows", got)
	}
	if _, ok := got["fna_fin_run"]; ok {
		t.Fatalf("running-run row got a resolved event: %v", got)
	}

	// 5) waiting_user 不是收场态：恢复轮会复用同一条 pending，不许提前清。
	seed("fl_fin_wait", "fna_fin_wait", FlowStatusWaitingUser)
	s.finalizeEndedFlowNetApprovals(ctx)
	if n := count("fna_fin_wait"); n != 1 {
		t.Fatalf("waiting_user pending deleted, want kept (count=%d)", n)
	}
}

func TestFlowNetApprovalFinalizerTicker(t *testing.T) {
	s := newTestStore(t, testLease, testTTL)
	ten := "t_fin_" + strings.ToLower(mustULID(t))
	seedNetGateFlowRun(t, s.db, "fl_fin_tick", ten, FlowStatusSucceeded)
	now := time.Now().UTC()
	if err := s.db.Exec(`INSERT INTO flow_net_approvals (id,tenant_id,session_id,flow_id,call_id,agent_name,policy,status,created_at)
	  VALUES ('fna_fin_tick',?,'s_tick','fl_fin_tick','c_tick','researcher','autonomous','pending',?)`, ten, now).Error; err != nil {
		t.Fatal(err)
	}
	stop := s.RunFlowNetApprovalFinalizer(context.Background())
	// ticker 间隔与 relay 同拍（500ms）：5 秒内行必须被收口。
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		var n int64
		s.db.Model(&FlowNetApproval{}).Where("id='fna_fin_tick'").Count(&n)
		if n == 0 {
			ids := netGateEventIDs(t, s, ten)
			for _, eid := range ids {
				if eid == "fna_fin_tick" {
					stop()
					return
				}
			}
			t.Fatalf("row finalized but no resolved event; events=%v", ids)
		}
		time.Sleep(100 * time.Millisecond)
	}
	stop()
	t.Fatal("finalizer ticker did not close the pending row within 5s")
}

// TestFlowNetProxyDenyAndAllow 走真 socket 代理面（§10.4）：deny → 403 net_denied 原句
// 逐字；gate 放行 → 进 serveNetSearch（用空 query 的 400 校验证明放行，不真出网）。
func TestFlowNetProxyDenyAndAllow(t *testing.T) {
	s := newTestStore(t, testLease, testTTL)
	g := NewFlowNetGate(s.db)
	ten := "t_pxy_" + strings.ToLower(mustULID(t))
	root := flowProxyTestRoot(t)
	socket := filepath.Join(root, "net.sock")
	signer, _ := NewFlowHMACReceiptSigner("mk_net")
	ingest := &flowV2ProxyIngestFake{root: root}
	config := proxyRouteConfigForTest("openai", root, signer, ingest, func(r *http.Request) (*http.Response, error) {
		t.Fatal("model relay must not be reached by net outbound")
		return nil, nil
	})
	config.SessionID = "s_pxy"
	config.FlowID = "fl_pxy"
	config.AgentName = "researcher"
	config.NetPolicy = runengine.FlowNetAskEach
	config.NetGate = g

	issuer, _ := NewFlowTicketIssuer()
	identity := FlowTicketIdentity{TenantID: ten, CallID: "c_pxy", ExecutionID: "fex_pxy", PGID: syscall.Getpgrp(), Nonce: "nonce"}
	// serveNetOutbound 把 route config 的 CallID 交给 gate（放行判定不读 ticket），与 identity 同源对齐。
	config.CallID = identity.CallID
	ticket, err := issuer.Issue(identity)
	if err != nil {
		t.Fatal(err)
	}
	proxy, err := NewFlowHTTPModelProxy(socket, config, ticket)
	if err != nil {
		t.Fatal(err)
	}
	defer proxy.Close()
	if err := proxy.BindProcessGroup(identity.PGID); err != nil {
		t.Fatal(err)
	}
	client := flowV2UnixClient(socket)
	post := func(body string) *http.Response {
		t.Helper()
		req, _ := http.NewRequest(http.MethodPost, "http://unix"+flowNetSearchPath, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+ticket)
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}

	// deny：预插本 call 的 denied 行（gate 直接回拒绝，不落新 pending）→ 403 + 原句逐字。
	now := time.Now().UTC()
	if err := s.db.Exec(`INSERT INTO flow_net_approvals (id,tenant_id,session_id,flow_id,call_id,agent_name,policy,status,decided_at,created_at)
	  VALUES ('fna_pxy_deny',?,?,?,?,?,'ask_each','denied',?,?)`,
		ten, "s_pxy", "fl_pxy", "c_pxy", "researcher", now, now).Error; err != nil {
		t.Fatal(err)
	}
	resp := post(`{"query":""}`)
	raw, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("deny status = %d body=%s, want 403", resp.StatusCode, raw)
	}
	var payload struct {
		Error   string `json:"error"`
		Message string `json:"message"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatalf("deny body not JSON: %s", raw)
	}
	if payload.Error != "net_denied" || payload.Message != flowNetDenyText {
		t.Fatalf("deny payload = %+v, want net_denied + 原句逐字", payload)
	}

	// allow：翻转成 approved → gate 放行 → 进 serveNetSearch 的入参校验（400 invalid，
	// 不出网）——证明 403 与放行都发生在同一处 gate 判定之后。
	if err := s.db.Exec(`UPDATE flow_net_approvals SET status='approved', decided_at=now() WHERE id='fna_pxy_deny'`).Error; err != nil {
		t.Fatal(err)
	}
	resp = post(`{"query":""}`)
	raw, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("allow status = %d body=%s, want 400 invalid net request from serveNetSearch", resp.StatusCode, raw)
	}
	if !strings.Contains(string(raw), "invalid net request") {
		t.Fatalf("allow body = %s, want serveNetSearch validation error", raw)
	}
}

// mustULID 生成无连字符的 id 片段（租户/session 命名用，避免测试间串键）。
func mustULID(t *testing.T) string {
	t.Helper()
	id, err := runengine.NewRowID("")
	if err != nil {
		t.Fatal(err)
	}
	return id
}
