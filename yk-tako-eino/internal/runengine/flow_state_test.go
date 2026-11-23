package runengine

// Flow 状态机 / 租约 / 续接的存储层测试（施工包 §13.1；P1-12）。
// 用 store_test.go 的隔离库夹具（临时 PG 库 + Redis db1）。

import (
	"context"
	"encoding/json"
	"testing"
	"time"
)

const flowTestPrincipalUser = "u_flow_test"
const flowTestTenant = "t_flow_test"

func flowTestPrincipal() principal {
	return principal{UserID: flowTestPrincipalUser, TenantID: flowTestTenant, Role: "owner"}
}

// insertFlowSession 建一行会话（可见性判定用）。
func insertFlowSession(t *testing.T, s *Store, sid string) {
	t.Helper()
	if err := s.db.Exec(
		`INSERT INTO sessions (id, title, tenant_id, user_id, visibility, kind, created_at)
		 VALUES (?, 'flow test', ?, ?, 'private', 'chat', now())`,
		sid, flowTestTenant, flowTestPrincipalUser).Error; err != nil {
		t.Fatalf("insert session: %v", err)
	}
}

// insertFlowRow 建一行 Flow。
func insertFlowRow(t *testing.T, s *Store, id, status, sid, runKey string, leaseUntil *time.Time) {
	t.Helper()
	var lease any
	if leaseUntil != nil {
		lease = *leaseUntil
	}
	snapshot := `{"researcher":{"name":"researcher","description":"","instruction":"x","modelRef":"","tools":null,"excludeTools":null}}`
	if err := s.db.Exec(
		`INSERT INTO flow_runs (id, tenant_id, user_id, workspace_id, source_kind, source_session_id,
		   source_run_id, create_idempotency_key, goal, status, script, args_json, allow_agents,
		   agent_snapshot_json, driver_lease_until, created_at, updated_at)
		 VALUES (?, ?, ?, 'ws_test', 'flow_slash', ?, ?, ?, 'goal', ?, 'return 1;', '{}', '["researcher"]', ?, ?, now(), now())`,
		id, flowTestTenant, flowTestPrincipalUser, sid, "r_"+runKey, runKey, status, snapshot, lease).Error; err != nil {
		t.Fatalf("insert flow: %v", err)
	}
}

func flowStatusOf(t *testing.T, s *Store, id string) string {
	t.Helper()
	var st string
	if err := s.db.Raw(`SELECT status FROM flow_runs WHERE id = ?`, id).Scan(&st).Error; err != nil {
		t.Fatalf("read status: %v", err)
	}
	return st
}

// TestFlowPauseResumeStop 覆盖 P0-1：pausing 不直接变 queued；driver 退出后落 paused；
// paused → resume → queued；stop 幂等。
func TestFlowPauseResumeStop(t *testing.T) {
	store := newTestStore(t, testLease, testTTL)
	defer store.Close()
	ctx := context.Background()
	p := flowTestPrincipal()
	insertFlowSession(t, store, "s_pause")
	future := time.Now().Add(30 * time.Second)
	insertFlowRow(t, store, "fl_pause", "running", "s_pause", "k_pause", &future)
	if err := store.db.Exec(`UPDATE flow_runs SET driver_lease_epoch = 3, driver_owner = 'x' WHERE id = 'fl_pause'`).Error; err != nil {
		t.Fatal(err)
	}

	// pause：running → pausing（changed）
	st, changed, err := store.PauseFlow(ctx, p, "fl_pause")
	if err != nil || st != flowStatusPausing || !changed {
		t.Fatalf("pause: st=%s changed=%v err=%v", st, changed, err)
	}
	// 重复 pause：pausing（未变更，200）
	st, changed, err = store.PauseFlow(ctx, p, "fl_pause")
	if err != nil || st != flowStatusPausing || changed {
		t.Fatalf("repeat pause: st=%s changed=%v err=%v", st, changed, err)
	}
	// resume pausing：必须拒绝（P0-1：pausing 直接改 queued 不换 epoch 是错的）
	if _, _, err := store.ResumeFlow(ctx, p, "fl_pause"); err == nil {
		t.Fatal("resume on pausing must conflict")
	}
	// 旧 epoch 的 driver 收尾写 0 行
	if wrote, err := store.flowFinishPausing(ctx, "fl_pause", 2); err != nil || wrote {
		t.Fatalf("stale epoch finish: wrote=%v err=%v", wrote, err)
	}
	// 本代 driver 收尾 → paused
	if wrote, err := store.flowFinishPausing(ctx, "fl_pause", 3); err != nil || !wrote {
		t.Fatalf("finish pausing: wrote=%v err=%v", wrote, err)
	}
	if st := flowStatusOf(t, store, "fl_pause"); st != flowStatusPaused {
		t.Fatalf("after finish: %s", st)
	}
	// paused → resume → queued（changed）
	st, changed, err = store.ResumeFlow(ctx, p, "fl_pause")
	if err != nil || st != flowStatusQueued || !changed {
		t.Fatalf("resume paused: st=%s changed=%v err=%v", st, changed, err)
	}
	// queued 重复 resume：queued（未变更）
	if st, changed, err = store.ResumeFlow(ctx, p, "fl_pause"); err != nil || st != flowStatusQueued || changed {
		t.Fatalf("repeat resume: st=%s changed=%v err=%v", st, changed, err)
	}
	// stop：queued → stopping（changed）
	st, changed, err = store.StopFlow(ctx, p, "fl_pause")
	if err != nil || st != flowStatusStopping || !changed {
		t.Fatalf("stop: st=%s changed=%v err=%v", st, changed, err)
	}
	// 重复 stop：stopping（未变更）
	if st, changed, err = store.StopFlow(ctx, p, "fl_pause"); err != nil || st != flowStatusStopping || changed {
		t.Fatalf("repeat stop: st=%s changed=%v err=%v", st, changed, err)
	}
}

// TestFlowReconcilePausingQueued 覆盖 queued→pausing 无 driver 时由对账收口 paused。
func TestFlowReconcilePausingQueued(t *testing.T) {
	store := newTestStore(t, testLease, testTTL)
	defer store.Close()
	ctx := context.Background()
	insertFlowSession(t, store, "s_qpause")
	insertFlowRow(t, store, "fl_qpause", "queued", "s_qpause", "k_qpause", nil)
	p := flowTestPrincipal()
	if st, _, err := store.PauseFlow(ctx, p, "fl_qpause"); err != nil || st != flowStatusPausing {
		t.Fatalf("pause queued: %s %v", st, err)
	}
	if err := store.ReconcilePausingFlows(ctx); err != nil {
		t.Fatal(err)
	}
	if st := flowStatusOf(t, store, "fl_qpause"); st != flowStatusPaused {
		t.Fatalf("queued pause should reconcile to paused, got %s", st)
	}
}

// TestFlowClaimAndLeaseCAS 覆盖 §7.3 driver 领取与续约 CAS。
func TestFlowClaimAndLeaseCAS(t *testing.T) {
	store := newTestStore(t, testLease, testTTL)
	defer store.Close()
	ctx := context.Background()
	insertFlowSession(t, store, "s_claim")
	insertFlowRow(t, store, "fl_claim", "queued", "s_claim", "k_claim", nil)

	f, ok, err := store.ClaimQueuedFlow(ctx, "owner-a", testLease, 8)
	if err != nil || !ok || f.ID != "fl_claim" {
		t.Fatalf("claim: ok=%v err=%v", ok, err)
	}
	// 再领一次：queued 已被抢走
	if _, ok2, err2 := store.ClaimQueuedFlow(ctx, "owner-b", testLease, 8); err2 != nil || ok2 {
		t.Fatalf("second claim should not win: ok=%v err=%v", ok2, err2)
	}
	var epoch int64
	_ = store.db.Raw(`SELECT driver_lease_epoch FROM flow_runs WHERE id='fl_claim'`).Scan(&epoch)
	if epoch != 1 {
		t.Fatalf("epoch after first claim = %d", epoch)
	}
	// 错误 epoch 续约 → 0 行
	if ok3, err3 := store.RenewFlowLease(ctx, "fl_claim", epoch-1, "owner-a", testLease); err3 != nil || ok3 {
		t.Fatalf("stale renew: ok=%v err=%v", ok3, err3)
	}
	if ok4, err4 := store.RenewFlowLease(ctx, "fl_claim", epoch, "owner-a", testLease); err4 != nil || !ok4 {
		t.Fatalf("valid renew: ok=%v err=%v", ok4, err4)
	}
	// 模拟接管：epoch+1 后旧代续约 0 行
	if err := store.db.Exec(`UPDATE flow_runs SET driver_lease_epoch = driver_lease_epoch + 1, driver_owner='owner-b' WHERE id='fl_claim'`).Error; err != nil {
		t.Fatal(err)
	}
	if ok5, err5 := store.RenewFlowLease(ctx, "fl_claim", epoch, "owner-a", testLease); err5 != nil || ok5 {
		t.Fatalf("taken-over renew must fail: ok=%v err=%v", ok5, err5)
	}
}

// TestFlowPendingIncidentCounting 覆盖 P1-7：args 里出现字面量 pending 不误判。
func TestFlowPendingIncidentCounting(t *testing.T) {
	store := newTestStore(t, testLease, testTTL)
	defer store.Close()
	ctx := context.Background()
	insertFlowSession(t, store, "s_inc")
	insertFlowRow(t, store, "fl_inc_cnt", "needs_review", "s_inc", "k_inc", nil)
	// 无 pending（args 里含字面量 "pending"）
	raw1 := `{"items":[{"incidentId":"fi_1","status":"accepted","runId":"r1","journalSeq":1,"toolCallId":"c1","toolName":"write_file","args":{"path":"pending/x.md"},"decision":"accept_evidence","verification":null,"evidence":{"kind":"file","path":"pending/x.md"},"injectedResult":"ok","resolvedBy":"u","resolvedAt":null}]}`
	if err := store.db.Exec(
		`INSERT INTO flow_agent_calls (id, flow_id, call_seq, agent_name, prompt, options_json, status, incident_json, incident_version, created_step_seq, created_at, updated_at)
		 VALUES ('fc_inc1','fl_inc_cnt',1,'researcher','p','{}','outcome_unknown',?,1,1,now(),now())`, raw1).Error; err != nil {
		t.Fatal(err)
	}
	n, err := store.flowPendingIncidentCount(ctx, store.db, "fl_inc_cnt")
	if err != nil || n != 0 {
		t.Fatalf("accepted-only incidents: n=%d err=%v", n, err)
	}
	// 一条 pending
	raw2 := `{"items":[{"incidentId":"fi_2","status":"pending","runId":"r1","journalSeq":2,"toolCallId":"c2","toolName":"bash","args":{},"decision":"","verification":null,"evidence":null,"injectedResult":null,"resolvedBy":"","resolvedAt":null}]}`
	if err := store.db.Exec(
		`INSERT INTO flow_agent_calls (id, flow_id, call_seq, agent_name, prompt, options_json, status, incident_json, incident_version, created_step_seq, created_at, updated_at)
		 VALUES ('fc_inc2','fl_inc_cnt',2,'researcher','p','{}','outcome_unknown',?,1,1,now(),now())`, raw2).Error; err != nil {
		t.Fatal(err)
	}
	if n, err := store.flowPendingIncidentCount(ctx, store.db, "fl_inc_cnt"); err != nil || n != 1 {
		t.Fatalf("one pending: n=%d err=%v", n, err)
	}
}

// TestFlowIntentMatchesRow 覆盖 P1-11：回执核对四项入参。
func TestFlowIntentMatchesRow(t *testing.T) {
	row := FlowRun{
		Goal: "g1", Script: "return 1;", ArgsJSON: `{"b":2,"a":1}`, AllowAgents: `["researcher"]`,
	}
	intent := `{"goal":"g1","script":"return 1;","args":{"a":1,"b":2},"allowAgents":["researcher"]}`
	if !flowIntentMatchesRow(intent, row) {
		t.Fatal("same content (args key order differs) should match")
	}
	if flowIntentMatchesRow(`{"goal":"other","script":"return 1;","args":{},"allowAgents":["researcher"]}`, row) {
		t.Fatal("different goal must not match")
	}
	if flowIntentMatchesRow(`{"goal":"g1","script":"return 2;","args":{},"allowAgents":["researcher"]}`, row) {
		t.Fatal("different script must not match")
	}
	if flowIntentMatchesRow(`{"goal":"g1","script":"return 1;","args":{},"allowAgents":["coder"]}`, row) {
		t.Fatal("different allowAgents must not match")
	}
}

// TestFlowCreatorEpochGuard 覆盖 P0-6：接管后旧 epoch 不得再创建。
func TestFlowCreatorEpochGuard(t *testing.T) {
	store := newTestStore(t, testLease, testTTL)
	defer store.Close()
	ctx := context.Background()
	insertFlowSession(t, store, "s_epoch")
	if err := store.db.Exec(
		`INSERT INTO runs (id, session_id, status, lease_epoch, lease_until, execution_mode, created_at)
		 VALUES ('r_epoch', 's_epoch', 'running', 2, now() + interval '30 seconds', 'flow', now())`).Error; err != nil {
		t.Fatal(err)
	}
	if err := store.assertFlowCreatorAlive(ctx, journalTarget{runID: "r_epoch", epoch: 2}); err != nil {
		t.Fatalf("current epoch should pass: %v", err)
	}
	if err := store.assertFlowCreatorAlive(ctx, journalTarget{runID: "r_epoch", epoch: 1}); err == nil {
		t.Fatal("old epoch must be rejected")
	}
}

// TestFlowAcceptStepBatch 覆盖 §8.4 整批事务：evaluating→accepted + calls + 事件。
func TestFlowAcceptStepBatch(t *testing.T) {
	store := newTestStore(t, testLease, testTTL)
	defer store.Close()
	ctx := context.Background()
	insertFlowSession(t, store, "s_accept")
	future := time.Now().Add(30 * time.Second)
	insertFlowRow(t, store, "fl_accept", "running", "s_accept", "k_accept", &future)
	if err := store.db.Exec(
		`UPDATE flow_runs SET driver_lease_epoch = 1, driver_owner = 'd', driver_lease_until = now() + interval '30 seconds' WHERE id='fl_accept'`).Error; err != nil {
		t.Fatal(err)
	}
	if err := store.flowInsertEvaluating(ctx, "fl_accept", 1, "null"); err != nil {
		t.Fatal(err)
	}
	msg := &flowStepMsg{
		State:        "waiting",
		PendingCount: 1,
		AgentInput: json.RawMessage(`[
			{"kind":"phase","name":"审查"},
			{"kind":"agent","callSeq":1,"agent":"researcher","key":"a","label":"","prompt":"p1","outputSchema":null}
		]`),
	}
	if err := store.flowAcceptStep(ctx, "fl_accept", 1, 1, "null", msg, nil); err != nil {
		t.Fatalf("accept: %v", err)
	}
	var st string
	_ = store.db.Raw(`SELECT status FROM flow_steps WHERE flow_id='fl_accept' AND step_seq=1`).Scan(&st)
	if st != "accepted" {
		t.Fatalf("step status=%s", st)
	}
	var calls int64
	_ = store.db.Raw(`SELECT COUNT(*) FROM flow_agent_calls WHERE flow_id='fl_accept'`).Scan(&calls)
	if calls != 1 {
		t.Fatalf("calls=%d", calls)
	}
	var events int64
	_ = store.db.Raw(`SELECT COUNT(*) FROM flow_events WHERE flow_id='fl_accept'`).Scan(&events)
	if events < 3 { // phase + agent_requested + step_accepted
		t.Fatalf("events=%d", events)
	}
	// 同批 phase 条目后的 agent 快照取本批新相位（2026-11-23 实翻：
	// 快照用了事务开头读入的旧 f.CurrentPhase，调用整体错位到上一个相位）。
	var callPhase string
	if err := store.db.Raw(`SELECT phase FROM flow_agent_calls WHERE flow_id='fl_accept' AND call_seq=1`).Scan(&callPhase).Error; err != nil {
		t.Fatal(err)
	}
	if callPhase != "审查" {
		t.Fatalf("call phase=%q, want 审查", callPhase)
	}
	var runPhase string
	_ = store.db.Raw(`SELECT current_phase FROM flow_runs WHERE id='fl_accept'`).Scan(&runPhase)
	if runPhase != "审查" {
		t.Fatalf("current_phase=%q, want 审查", runPhase)
	}
	// 同 callSeq 不同 agent 再接受 → 拒绝（重复 callSeq）
	if err := store.flowInsertEvaluating(ctx, "fl_accept", 2, "null"); err != nil {
		t.Fatal(err)
	}
	msg2 := &flowStepMsg{
		State: "waiting", PendingCount: 1,
		AgentInput: json.RawMessage(`[{"kind":"agent","callSeq":1,"agent":"researcher","key":"b","label":"","prompt":"p2","outputSchema":null}]`),
	}
	if err := store.flowAcceptStep(ctx, "fl_accept", 1, 2, "null", msg2, nil); err == nil {
		t.Fatal("duplicate callSeq must be rejected")
	}
}

// TestFlowReplayStateTail 覆盖 §8.5：accepted 历史 + evaluating 尾行保留。
func TestFlowReplayStateTail(t *testing.T) {
	store := newTestStore(t, testLease, testTTL)
	defer store.Close()
	ctx := context.Background()
	insertFlowSession(t, store, "s_tail")
	future := time.Now().Add(30 * time.Second)
	insertFlowRow(t, store, "fl_tail", "running", "s_tail", "k_tail", &future)
	if err := store.db.Exec(
		`INSERT INTO flow_steps (flow_id, step_seq, status, agent_output_json, agent_input_json, state, value, pending_count, created_at, accepted_at)
		 VALUES ('fl_tail', 1, 'accepted', 'null', '[]', 'waiting', 'null', 1, now(), now())`).Error; err != nil {
		t.Fatal(err)
	}
	if err := store.db.Exec(
		`INSERT INTO flow_steps (flow_id, step_seq, status, agent_output_json, created_at)
		 VALUES ('fl_tail', 2, 'evaluating', '{"callSeq":1,"ok":true,"result":"x"}', now())`).Error; err != nil {
		t.Fatal(err)
	}
	maxSeq, tail, err := store.flowReplayState(ctx, "fl_tail")
	if err != nil || maxSeq != 1 || tail == nil || tail.StepSeq != 2 {
		t.Fatalf("replay state: max=%d tail=%+v err=%v", maxSeq, tail, err)
	}
	if tail.AgentOutputJSON == "" || tail.AgentOutputJSON == "null" {
		t.Fatalf("tail agentOutput lost: %q", tail.AgentOutputJSON)
	}
}

// TestFlowResumeTailReinsert 钉 doc/89 施工 2c 翻出的 doc/85 v1 缺口：崩溃恢复用原输入
// 重放 evaluating 尾行时，flowInsertEvaluating 不得再插一条（撞 flow_steps_pkey 让
// resume_tail 直接 failed）——同 (flow_id, step_seq) 的行必须原样复用（evaluating 固定
// 约束），新 stepSeq 照常插入。
func TestFlowResumeTailReinsert(t *testing.T) {
	store := newTestStore(t, testLease, testTTL)
	defer store.Close()
	ctx := context.Background()
	insertFlowSession(t, store, "s_reins")
	future := time.Now().Add(30 * time.Second)
	insertFlowRow(t, store, "fl_reins", "running", "s_reins", "k_reins", &future)
	if err := store.db.Exec(
		`INSERT INTO flow_steps (flow_id, step_seq, status, agent_output_json, created_at)
		 VALUES ('fl_reins', 1, 'evaluating', '{"callSeq":1,"ok":true,"result":"x"}', now())`).Error; err != nil {
		t.Fatal(err)
	}
	// 恢复路径：同 seq 同输出重放 → 幂等，不报错、行数不变、原输出不被改写。
	if err := store.flowInsertEvaluating(ctx, "fl_reins", 1, `{"callSeq":1,"ok":true,"result":"x"}`); err != nil {
		t.Fatalf("tail reinsert must be idempotent: %v", err)
	}
	var n int
	if err := store.db.Raw(
		`SELECT count(*) FROM flow_steps WHERE flow_id='fl_reins' AND step_seq=1`).Scan(&n).Error; err != nil || n != 1 {
		t.Fatalf("tail rows = %d, want 1 (err=%v)", n, err)
	}
	var out string
	if err := store.db.Raw(
		`SELECT agent_output_json FROM flow_steps WHERE flow_id='fl_reins' AND step_seq=1`).Scan(&out).Error; err != nil {
		t.Fatal(err)
	}
	if out != `{"callSeq":1,"ok":true,"result":"x"}` {
		t.Fatalf("tail output rewritten: %q", out)
	}
	// 同 Flow 同时至多一条 evaluating（部分唯一索引 flow_steps_one_evaluating）：
	// 尾行未接受前，新 evaluating 仍被挡——幂等改动没削弱这条闸。
	if err := store.flowInsertEvaluating(ctx, "fl_reins", 2, `{"callSeq":2,"ok":true,"result":"y"}`); err == nil {
		t.Fatal("second evaluating while tail open must be rejected")
	}
}

// TestFlowWriteCallResultOldEpoch 覆盖 P1-8：旧 driver epoch 写回 0 行。
func TestFlowWriteCallResultOldEpoch(t *testing.T) {
	store := newTestStore(t, testLease, testTTL)
	defer store.Close()
	ctx := context.Background()
	insertFlowSession(t, store, "s_write")
	future := time.Now().Add(30 * time.Second)
	insertFlowRow(t, store, "fl_write", "running", "s_write", "k_write", &future)
	if err := store.db.Exec(
		`UPDATE flow_runs SET driver_lease_epoch = 2, driver_owner='d', driver_lease_until = now() + interval '30 seconds' WHERE id='fl_write'`).Error; err != nil {
		t.Fatal(err)
	}
	if err := store.db.Exec(
		`INSERT INTO runs (id, session_id, status, lease_epoch, lease_until, execution_mode, created_at)
		 VALUES ('r_child','s_write','complete',1,now(),'agent',now())`).Error; err != nil {
		t.Fatal(err)
	}
	if err := store.db.Exec(
		`INSERT INTO flow_agent_calls (id, flow_id, call_seq, agent_name, prompt, options_json, status, current_run_id, created_step_seq, created_at, updated_at)
		 VALUES ('fc_write','fl_write',1,'researcher','p','{}','running','r_child',1,now(),now())`).Error; err != nil {
		t.Fatal(err)
	}
	call := FlowAgentCall{ID: "fc_write", FlowID: "fl_write", CallSeq: 1}
	runPtr := "r_child"
	call.CurrentRunID = &runPtr
	// 旧 epoch 1 写：0 行（仍是 running）
	if err := store.flowWriteCallResult(ctx, call, flowCallSucceeded, `"ok"`, "", "", 1); err != nil {
		t.Fatal(err)
	}
	var st string
	_ = store.db.Raw(`SELECT status FROM flow_agent_calls WHERE id='fc_write'`).Scan(&st)
	if st != "running" {
		t.Fatalf("stale epoch wrote result: %s", st)
	}
	// 当前 epoch 2 写：成功
	if err := store.flowWriteCallResult(ctx, call, flowCallSucceeded, `"ok"`, "", "", 2); err != nil {
		t.Fatal(err)
	}
	_ = store.db.Raw(`SELECT status FROM flow_agent_calls WHERE id='fc_write'`).Scan(&st)
	if st != "succeeded" {
		t.Fatalf("current epoch should write: %s", st)
	}
}

// TestFlowConcurrencyBudget 覆盖 P1-9：单 Flow running 达 8 时 queued 不启动。
func TestFlowConcurrencyBudget(t *testing.T) {
	store := newTestStore(t, testLease, testTTL)
	defer store.Close()
	ctx := context.Background()
	insertFlowSession(t, store, "s_conc")
	future := time.Now().Add(30 * time.Second)
	insertFlowRow(t, store, "fl_conc", "running", "s_conc", "k_conc", &future)
	for i := 1; i <= 8; i++ {
		if err := store.db.Exec(
			`INSERT INTO flow_agent_calls (id, flow_id, call_seq, agent_name, prompt, options_json, status, created_step_seq, created_at, updated_at)
			 VALUES (?, 'fl_conc', ?, 'researcher', 'p', '{}', 'running', 1, now(), now())`,
			"fc_run_"+string(rune('a'+i)), i).Error; err != nil {
			t.Fatal(err)
		}
	}
	if err := store.db.Exec(
		`INSERT INTO flow_agent_calls (id, flow_id, call_seq, agent_name, prompt, options_json, status, created_step_seq, created_at, updated_at)
		 VALUES ('fc_q', 'fl_conc', 9, 'researcher', 'p', '{}', 'queued', 1, now(), now())`).Error; err != nil {
		t.Fatal(err)
	}
	ctl := &FlowController{store: store}
	if err := store.flowLaunchQueuedCalls(ctx, ctl, "fl_conc"); err != nil {
		t.Fatal(err)
	}
	// 预算 0：queued 仍是 queued，也没有新 session/run
	var st string
	_ = store.db.Raw(`SELECT status FROM flow_agent_calls WHERE id='fc_q'`).Scan(&st)
	if st != "queued" {
		t.Fatalf("queued call launched over budget: %s", st)
	}
	var sessions int64
	_ = store.db.Raw(`SELECT COUNT(*) FROM sessions WHERE kind='flow_agent'`).Scan(&sessions)
	if sessions != 0 {
		t.Fatalf("created %d flow_agent sessions over budget", sessions)
	}
}

// TestFlowEmptyResultRejected 覆盖 P0-4：空正文不判成功。
func TestFlowEmptyResultRejected(t *testing.T) {
	store := newTestStore(t, testLease, testTTL)
	defer store.Close()
	ctx := context.Background()
	insertFlowSession(t, store, "s_empty")
	future := time.Now().Add(30 * time.Second)
	insertFlowRow(t, store, "fl_empty", "running", "s_empty", "k_empty", &future)
	if err := store.db.Exec(
		`UPDATE flow_runs SET driver_lease_epoch = 1, driver_owner='d', driver_lease_until = now() + interval '30 seconds' WHERE id='fl_empty'`).Error; err != nil {
		t.Fatal(err)
	}
	if err := store.db.Exec(
		`INSERT INTO runs (id, session_id, status, lease_epoch, lease_until, execution_mode, created_at)
		 VALUES ('r_empty','s_empty','complete',1,now(),'agent',now())`).Error; err != nil {
		t.Fatal(err)
	}
	if err := store.db.Exec(
		`INSERT INTO runlog_entries (id, session_id, seq, run_id, role, text, internal, created_at)
		 VALUES ('rl_empty','s_empty',1,'r_empty','assistant','   ',false,now())`).Error; err != nil {
		t.Fatal(err)
	}
	if err := store.db.Exec(
		`INSERT INTO flow_agent_calls (id, flow_id, call_seq, agent_name, prompt, options_json, status, current_run_id, execution_session_id, created_step_seq, created_at, updated_at)
		 VALUES ('fc_empty','fl_empty',1,'researcher','p','{}','running','r_empty','s_empty',1,now(),now())`).Error; err != nil {
		t.Fatal(err)
	}
	call := FlowAgentCall{ID: "fc_empty", FlowID: "fl_empty", CallSeq: 1}
	runPtr, sessPtr := "r_empty", "s_empty"
	call.CurrentRunID, call.ExecutionSessionID = &runPtr, &sessPtr
	if err := store.flowSettleSucceeded(ctx, call, 1); err != nil {
		t.Fatal(err)
	}
	var row struct {
		Status    string
		ErrorCode string
	}
	_ = store.db.Raw(`SELECT status, error_code FROM flow_agent_calls WHERE id='fc_empty'`).Scan(&row)
	st, code := row.Status, row.ErrorCode
	if st != "failed" || code != "empty_result" {
		t.Fatalf("empty result: status=%s code=%s", st, code)
	}
}

// TestFlowContinueErrorCall 覆盖 P0-3（§9.2 分支 4）：outcome_unknown + 全部证据已接受 +
// 原 run error → 同 execution session 新 run；journal 复制 + 已验证结果注入；
// current_run_id 更新；agent_run_continued 事件；原 error 终态不变。
func TestFlowContinueErrorCall(t *testing.T) {
	store := newTestStore(t, testLease, testTTL)
	defer store.Close()
	ctx := context.Background()
	insertFlowSession(t, store, "s_cont")
	future := time.Now().Add(30 * time.Second)
	insertFlowRow(t, store, "fl_cont", "running", "s_cont", "k_cont", &future)
	if err := store.db.Exec(
		`UPDATE flow_runs SET driver_lease_epoch = 1, driver_owner = 'd', driver_lease_until = now() + interval '30 seconds' WHERE id='fl_cont'`).Error; err != nil {
		t.Fatal(err)
	}
	// 执行 session（flow_agent）+ 原 run（error）
	if err := store.db.Exec(
		`INSERT INTO sessions (id,title,tenant_id,user_id,visibility,kind,created_at)
		 VALUES ('s_agent','x',?,?,'private','flow_agent',now())`,
		flowTestTenant, flowTestPrincipalUser).Error; err != nil {
		t.Fatal(err)
	}
	if err := store.db.Exec(
		`INSERT INTO runs (id, session_id, status, lease_epoch, lease_until, execution_mode, created_at)
		 VALUES ('r_old','s_agent','error',1,now(),'agent',now())`).Error; err != nil {
		t.Fatal(err)
	}
	// 原 journal：一条 tool_call intent（无结果）+ 一条终稿 assistant
	if err := store.db.Exec(
		`INSERT INTO run_journal (run_id, epoch, role, text, tool_calls, tool_call_id, tool_name, args, model, usage, created_at)
		 VALUES ('r_old',1,'tool_call','','','c1','write_file','{"path":"a.md"}','','',now())`).Error; err != nil {
		t.Fatal(err)
	}
	if err := store.db.Exec(
		`INSERT INTO run_journal (run_id, epoch, role, text, tool_calls, tool_call_id, tool_name, args, model, usage, created_at)
		 VALUES ('r_old',1,'assistant','完成','','','','','m','',now())`).Error; err != nil {
		t.Fatal(err)
	}
	// call：outcome_unknown，一条已接受 incident（带注入文本）
	inc := `{"items":[{"incidentId":"fi_1","status":"accepted","runId":"r_old","journalSeq":1,"toolCallId":"c1","toolName":"write_file","args":{"path":"a.md"},"decision":"accept_evidence","verification":{"kind":"file","verifiedAt":"2026-11-21T00:00:00Z","verifiedBy":"u","sha256":"aa"},"evidence":{"kind":"file","path":"a.md","sha256":"aa"},"injectedResult":"原工具结果未知；文件已核验","resolvedBy":"u","resolvedAt":"2026-11-21T00:00:00Z"}]}`
	if err := store.db.Exec(
		`INSERT INTO flow_agent_calls (id, flow_id, call_seq, agent_name, prompt, options_json, status,
		   execution_session_id, current_run_id, created_step_seq, incident_json, incident_version, created_at, updated_at)
		 VALUES ('fc_cont','fl_cont',1,'researcher','p','{}','outcome_unknown','s_agent','r_old',1,?,1,now(),now())`, inc).Error; err != nil {
		t.Fatal(err)
	}
	call := FlowAgentCall{ID: "fc_cont", FlowID: "fl_cont", CallSeq: 1, Status: flowCallOutcomeUnknown}
	sessPtr, runPtr := "s_agent", "r_old"
	call.ExecutionSessionID, call.CurrentRunID = &sessPtr, &runPtr
	call.IncidentJSON = &inc // 对账路径从 DB 读出；单测构造时显式带上

	var launched bool
	var newRunIDStr string
	err := store.flowContinueErrorCallWithLaunch(ctx, &FlowController{store: store}, call,
		func(c FlowAgentCall, runID RunID, sid SessionID, epoch int64, replay journalReplay) {
			launched = true
			newRunIDStr = string(runID)
			if epoch != 1 {
				t.Errorf("continuation epoch=%d want 1", epoch)
			}
		})
	if err != nil {
		t.Fatal(err)
	}
	if !launched || newRunIDStr == "" {
		t.Fatal("continuation launch not invoked")
	}
	// 新 run：running、同 session、epoch=1
	var nrun struct {
		SessionID string
		Status    string
		Epoch     int64
	}
	_ = store.db.Raw(`SELECT session_id, status, lease_epoch AS epoch FROM runs WHERE id=?`, newRunIDStr).Scan(&nrun)
	if nrun.SessionID != "s_agent" || nrun.Status != "running" || nrun.Epoch != 1 {
		t.Fatalf("new run: %+v", nrun)
	}
	// 原 run 仍 error
	var oldStatus string
	_ = store.db.Raw(`SELECT status FROM runs WHERE id='r_old'`).Scan(&oldStatus)
	if oldStatus != "error" {
		t.Fatalf("old run changed: %s", oldStatus)
	}
	// 新 journal：tool_call 复制 + 注入的 tool_result + assistant 复制
	var jr struct {
		Intents   int64
		Results   int64
		Assists   int64
		Injected  int64
	}
	_ = store.db.Raw(`SELECT
	  (SELECT COUNT(*) FROM run_journal WHERE run_id=? AND role='tool_call') AS intents,
	  (SELECT COUNT(*) FROM run_journal WHERE run_id=? AND role='tool_result') AS results,
	  (SELECT COUNT(*) FROM run_journal WHERE run_id=? AND role='assistant') AS assists,
	  (SELECT COUNT(*) FROM run_journal WHERE run_id=? AND role='tool_result' AND text LIKE '%已核验%') AS injected`,
		newRunIDStr, newRunIDStr, newRunIDStr, newRunIDStr).Scan(&jr)
	if jr.Intents != 1 || jr.Results != 1 || jr.Assists != 1 || jr.Injected != 1 {
		t.Fatalf("journal copy: %+v", jr)
	}
	// call：current_run_id 指向新 run，状态 running
	var c2 struct {
		Status     string
		CurrentRun string
	}
	_ = store.db.Raw(`SELECT status, current_run_id AS current_run FROM flow_agent_calls WHERE id='fc_cont'`).Scan(&c2)
	if c2.Status != "running" || c2.CurrentRun != newRunIDStr {
		t.Fatalf("call after continuation: %+v", c2)
	}
	// agent_run_continued 事件
	var ev int64
	_ = store.db.Raw(`SELECT COUNT(*) FROM flow_events WHERE flow_id='fl_cont' AND kind='agent_run_continued' AND call_seq=1`).Scan(&ev)
	if ev != 1 {
		t.Fatalf("agent_run_continued events=%d", ev)
	}
}
