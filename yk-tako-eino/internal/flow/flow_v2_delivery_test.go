package flow

// flow_v2_delivery_test.go — 协调通知的认领与交付对账端到端覆盖（拆包第 1 拆 M5-1 尾部）。
//
// 这批测试原先住在 internal/runengine 的三个 core 测试文件里：
//
//	agent_task_store_test.go    TestAgentTaskNotificationBusyReceiver
//	                            TestAgentTaskNotificationExpiredReceiverRunReclaimed
//	                            TestAgentTaskDeliveryReconcile
//	                            TestAgentTaskInterruptedDeliveryConsumed
//	agent_task_revision_test.go TestPlanReviewClaim
//	agent_task_recovery_test.go TestNotificationRetryAdmission
//	                            TestNotificationRetryTwoStoresSingleLaunch
//	                            TestDeliveryReconcileOnlyCurrentClaim
//
// 它们都驱动「认领 → 铸协调 run」这条链路，而这条链路的实现（D-C 之后）住在 flow：
// attempt 行、runs 行、通知翻 claimed、组交付翻 delivering、协调输入正文，全是
// flow 的 CreateCoordinationAttempt / BuildCoordinationInput 写的。留在 core 只能靠
// 测试替身——替身会把 flow 的逻辑抄一遍，覆盖就空了（TestPlanReviewClaim 更直接：
// 它断言协调输入正文里有 "continue_orchestration"、"当前图"，那是 flow 拼的字符串）。
// core 又永远 import 不了 internal/flow（方向单向，flow import core），
// 所以这些测试只能跟着实现走。
//
// 断言一条没改：每个测试验的还是原来那件事，只是从「拥有实现的那个包」验。

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"yk-tako-eino/internal/runengine"
)

// deliverySeed 是一套「组已收口 + 通知 failed + 一条历史尝试」的造态。
type deliverySeed struct {
	wsID, orchID, taskID, notifID, claimRun string
	sessID                                  runengine.SessionID
}

// mkChatSession 在既有项目下再开一场普通聊天会话（每条通知要有自己的收件会话，
// 否则上一场认领 run 还活着，下一条会被「来源会话忙」挡住）。
// core 原件 internal/runengine/agent_task_recovery_test.go:26。
func mkChatSession(t *testing.T, s *Store, wsID, title string) runengine.SessionID {
	t.Helper()
	sid, err := runengine.NewRowID("s_")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.db.Create(&runengine.Session{
		ID: runengine.SessionID(sid), Title: title, TenantID: testOwner.TenantID, UserID: testOwner.UserID,
		Visibility: "private", WorkspaceID: &wsID, Kind: "chat",
	}).Error; err != nil {
		t.Fatal(err)
	}
	return runengine.SessionID(sid)
}

// seedFailedDelivery 造一条可人工重试的整组完成通知（doc/73 §4.2）：
// Task completed 带摘要结果 → 组 succeeded + delivery_status failed + delivery_run_error
// → 一条 error 的 claim run → 通知 failed（consume_error_code=delivery_run_error）→ attempt=1。
// core 原件 internal/runengine/agent_task_recovery_test.go:44。
func seedFailedDelivery(t *testing.T, s *Store, wsID string, sessID runengine.SessionID, key string) deliverySeed {
	t.Helper()
	ctx := context.Background()
	resp, err := s.core.Orch().CreateAgentTask(ctx, testOwner, runengine.CreateTaskCommand{
		IdempotencyKey: "delivery-" + key, WorkspaceID: wsID, SourceSessionID: sessID,
		Content: "交付一件", Agent: "researcher",
	}, runengine.PlanEnv{})
	if err != nil {
		t.Fatalf("CreateAgentTask: %v", err)
	}
	mustExec(t, s, `UPDATE agent_tasks
	SET status = 'completed', result = ?, result_revision = 1, finished_at = now(), updated_at = now()
	WHERE id = ?`,
		`{"summary":"交付摘要正文","artifacts":[],"metadata":{}}`, resp.TaskID)
	mustExec(t, s, `UPDATE agent_orchestrations
	SET status = ?, final_task_id = ?, final_result_revision = 1,
	    delivery_status = ?, delivery_error_code = ?, finished_at = now(), updated_at = now()
	WHERE id = ?`,
		runengine.OrchStatusSucceeded, resp.TaskID, "failed", "delivery_run_error", resp.OrchestrationID)
	claimRun := "r_fail_" + key
	mustExec(t, s, `INSERT INTO runs (id, session_id, status, lease_epoch, lease_until, workspace_id, created_at)
	VALUES (?, ?, 'error', 1, now(), ?, now())`, claimRun, sessID, wsID)
	notifID := "an_" + key
	mustExec(t, s, `INSERT INTO agent_notifications
	(id, tenant_id, orchestration_id, task_id, receiver_session_id, kind, dedup_key, status,
	 claim_run_id, error_code, consume_error_code, created_at, claimed_at, failed_at, updated_at)
	VALUES (?, ?, ?, ?, ?, ?, ?, 'failed', ?, '', ?, now() - interval '10 minutes',
	        now() - interval '9 minutes', now() - interval '1 minute', now() - interval '1 minute')`,
		notifID, testOwner.TenantID, resp.OrchestrationID, resp.TaskID, sessID,
		runengine.NotifKindOrchFinished, "orchestration_finished:"+key, claimRun, "delivery_run_error")
	mustExec(t, s, `INSERT INTO agent_notification_attempts
	(id, tenant_id, notification_id, attempt, run_id, created_at)
	VALUES (?, ?, ?, 1, ?, now() - interval '9 minutes')`,
		"ana_"+key, testOwner.TenantID, notifID, claimRun)
	return deliverySeed{wsID: wsID, orchID: resp.OrchestrationID, taskID: resp.TaskID,
		notifID: notifID, claimRun: claimRun, sessID: sessID}
}

// deliveryState 读一组的交付状态与交付 run（core 原件
// internal/runengine/agent_task_recovery_test.go:100）。
func deliveryState(t *testing.T, s *Store, orchID string) (string, string) {
	t.Helper()
	var row runengine.AgentOrchestration
	if err := s.db.Where("id = ?", orchID).Take(&row).Error; err != nil {
		t.Fatalf("read orchestration: %v", err)
	}
	return row.DeliveryStatus, row.DeliveryRunID
}

// notifConsumeCode 读一条通知的 consume_error_code（core 原件
// internal/runengine/agent_task_store_test.go:1578）。
func notifConsumeCode(t *testing.T, s *Store, id string) string {
	t.Helper()
	var code string
	if err := s.db.Raw(`SELECT consume_error_code FROM agent_notifications WHERE id = ?`, id).
		Scan(&code).Error; err != nil {
		t.Fatalf("read consume_error_code: %v", err)
	}
	return code
}

// notifFailedAt 读一条通知的 failed_at（core 原件
// internal/runengine/agent_task_store_test.go:1588）。
func notifFailedAt(t *testing.T, s *Store, id string) time.Time {
	t.Helper()
	var at time.Time
	if err := s.db.Raw(`SELECT failed_at FROM agent_notifications WHERE id = ?`, id).
		Scan(&at).Error; err != nil {
		t.Fatalf("read failed_at: %v", err)
	}
	return at
}

// claimOne 领取组里恰一件 ready Task（断言恰好一件）。core 原件
// internal/runengine/agent_task_store_test.go:89；core 的 agentTaskClaim 未导出，
// flow 侧用 core 导出的 AgentTaskClaim 别名。
func claimOne(t *testing.T, s *Store, orchID string) runengine.AgentTaskClaim {
	t.Helper()
	claims, err := s.core.Orch().ClaimReadyInGroup(context.Background(), orchID)
	if err != nil {
		t.Fatalf("ClaimReadyInGroup: %v", err)
	}
	if len(claims) != 1 {
		t.Fatalf("claims = %d, want 1", len(claims))
	}
	return claims[0]
}

// setRunStatus 把一场 run 摆到指定终态（模拟 worker 定稿 / 崩溃后的库上事实）。
// core 原件 internal/runengine/agent_task_store_test.go:138。
func setRunStatus(t *testing.T, s *Store, runID runengine.RunID, status string) {
	t.Helper()
	if err := s.db.Exec(`UPDATE runs SET status = ?, finished_at = now() WHERE id = ?`, status, runID).
		Error; err != nil {
		t.Fatalf("set run %s = %s: %v", runID, status, err)
	}
}

// submitOK 提交一份合法结果（无产物）。先按真实执行链准备工作现场——shared 与 isolated
// 的提交都要在 Provider 的工作现场里验证并固化结果（doc/76 §4），不能绕过。
// core 原件 internal/runengine/agent_task_store_test.go:148。
func submitOK(t *testing.T, s *Store, taskID string, runID runengine.RunID, epoch int64) int {
	t.Helper()
	ctx := context.Background()
	work, _, err := s.core.Orch().PrepareTaskWork(ctx, taskID)
	if err != nil {
		t.Fatalf("PrepareTaskWork: %v", err)
	}
	rev, err := s.core.Orch().SubmitTaskResult(ctx, taskID, runID, epoch, runengine.TaskResult{Summary: "完成"}, work.Root)
	if err != nil {
		t.Fatalf("SubmitTaskResult: %v", err)
	}
	return rev
}

// mkTwoLayerCmd 造「A、B 并行 → C 汇总」的标准两层图命令。
// 用 isolated 模式：A、B 是并行兄弟（doc/82 §9.2），只有 isolated 组才允许同组多件并行。
// core 原件 internal/runengine/agent_task_store_test.go:72。
func mkTwoLayerCmd(wsID string, sessID runengine.SessionID, key string) runengine.CreateOrchestrationCommand {
	return runengine.CreateOrchestrationCommand{
		IdempotencyKey:  key,
		WorkspaceID:     wsID,
		SourceSessionID: sessID,
		WorkspaceMode:   runengine.WorkspaceModeIsolated,
		Goal:            "调研 A、B 后汇总",
		Tasks: []runengine.PlanTask{
			{Key: "A", Content: "调研 A", Agent: "researcher"},
			{Key: "B", Content: "调研 B", Agent: "researcher"},
			{Key: "C", Content: "汇总成报告", Agent: "researcher"},
		},
		Links: []runengine.PlanLink{{Parent: "A", Child: "C"}, {Parent: "B", Child: "C"}},
	}
}

// secondStore 在同一个 PG 库上再开一个 core Store 实例（= 另一个进程读同一份持久化数据）。
// 作业根必须与第一个实例相同（多副本共享同一份磁盘），否则结果固化/对账看不到现场。
// core 原件 internal/runengine/agent_task_store_test.go:31。
//
// 与 core 原件差一处：协调钩子要装到这个第二实例上——生产上由组合根装（cmd/yktako），
// 测试里手工装同一份 flow 实现（flow.NewStore 干的就是这件事）。
func secondStore(t *testing.T, s *Store, dsn, root string) *runengine.Store {
	t.Helper()
	st, err := runengine.OpenStore(context.Background(), testRedisURL, dsn, testTTL, testLease)
	if err != nil {
		t.Fatalf("OpenStore(2nd): %v", err)
	}
	st.SetWorkspaceRoot(root)
	st.SetWorkspaceDeletionPort(fakeDialoguePorts{})
	st.SetSessionMovedPort(fakeDialoguePorts{})
	st.AttachFlowCoordination(s.CreateCoordinationAttempt, s.BuildCoordinationInput)
	t.Cleanup(func() { st.Close() })
	return st
}

// TestNotificationRetryAdmission 钉住人工重试的准入矩阵（doc/73 §4.2）：
// 失败矩阵按文档顺序逐条验，成功路径只造一次（attempt=2，组转 delivering）。
func TestNotificationRetryAdmission(t *testing.T) {
	s := newTestStore(t, testLease, testTTL)
	ctx := context.Background()
	root := t.TempDir()
	wsID, baseSess := seedTaskEnv(t, s, "researcher")
	seed := seedFailedDelivery(t, s, wsID, baseSess, "admit")

	if _, _, err := s.core.Orch().RetryAgentNotification(ctx, testOwner, "an_nope", root); !errors.Is(err, runengine.ErrNotifNotFound) {
		t.Fatalf("未知通知 err = %v, want errNotifNotFound", err)
	}
	other := runengine.Principal{UserID: "u_other", TenantID: "t_other", Role: "owner"}
	if _, _, err := s.core.Orch().RetryAgentNotification(ctx, other, seed.notifID, root); !errors.Is(err, runengine.ErrNotifNotFound) {
		t.Fatalf("跨租户 err = %v, want errNotifNotFound", err)
	}
	viewer := runengine.Principal{UserID: "u_viewer", TenantID: testOwner.TenantID, Role: "viewer"}
	if _, _, err := s.core.Orch().RetryAgentNotification(ctx, viewer, seed.notifID, root); !errors.Is(err, runengine.ErrNotifNotFound) {
		t.Fatalf("同租户非本人 err = %v, want errNotifNotFound", err)
	}

	// pending：调度器还没认领，人工不抢先。
	insertNotification(t, s, runengine.AgentNotification{
		TenantID: testOwner.TenantID, OrchestrationID: seed.orchID, TaskID: seed.taskID,
		ReceiverSessionID: seed.sessID, Kind: runengine.NotifKindTaskFailed,
		DedupKey: "task_failed:admit-pending", Status: "pending",
	})
	var pendingNotif runengine.AgentNotification
	if err := s.db.Where("dedup_key = ?", "task_failed:admit-pending").Take(&pendingNotif).Error; err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.core.Orch().RetryAgentNotification(ctx, testOwner, pendingNotif.ID, root); !errors.Is(err, runengine.ErrNotifNotRetryable) {
		t.Fatalf("pending err = %v, want errNotifNotRetryable", err)
	}

	// claimed 且 run 在跑：双击／双副本的第二次回现状，不开新 run。
	ts := runengine.NewTaskScheduler(s.core, nil, 0)
	claim := ts.ClaimNotification(ctx, pendingNotif.ID)
	if claim == nil {
		t.Fatalf("pending 认领失败")
	}
	view, launch, err := s.core.Orch().RetryAgentNotification(ctx, testOwner, pendingNotif.ID, root)
	if err != nil || launch != nil {
		t.Fatalf("claimed+在跑 = %v/%v, want nil launch, nil err", launch, err)
	}
	if view.RunID != claim.RunID || view.Status != runengine.NotifStatusClaimed || view.Attempt != 1 {
		t.Fatalf("claimed+在跑回现状 = %+v", view)
	}
	if attemptCount(t, s, pendingNotif.ID) != 1 {
		t.Fatalf("claimed+在跑多了尝试行：%d", attemptCount(t, s, pendingNotif.ID))
	}

	// claimed 但 run 已终态：矛盾态，等对账收口，不允许人工从这里跳过。
	setRunStatus(t, s, claim.RunID, "error")
	if _, _, err := s.core.Orch().RetryAgentNotification(ctx, testOwner, pendingNotif.ID, root); !errors.Is(err, runengine.ErrNotifNotRetryable) {
		t.Fatalf("claimed+终态 err = %v, want errNotifNotRetryable", err)
	}

	// failed 但来源会话有活 run（用户正在聊）：不打断。
	busySess := mkChatSession(t, s, wsID, "忙会话")
	mustExec(t, s, `INSERT INTO runs (id, session_id, status, lease_epoch, lease_until, created_at)
		VALUES (?, ?, 'running', 1, now() + interval '1 hour', now())`, "r_admit_busy", busySess)
	mustExec(t, s, `INSERT INTO agent_notifications
	(id, tenant_id, orchestration_id, task_id, receiver_session_id, kind, dedup_key, status,
	 claim_run_id, error_code, consume_error_code, created_at, claimed_at, failed_at, updated_at)
	VALUES ('an_admit_busy', ?, ?, ?, ?, ?, 'task_failed:admit-busy', 'failed',
	        ?, '', ?, now() - interval '5 minutes', now() - interval '4 minutes',
	        now() - interval '1 minute', now() - interval '1 minute')`,
		testOwner.TenantID, seed.orchID, seed.taskID, busySess, runengine.NotifKindTaskFailed,
		seed.claimRun, "delivery_run_error")
	if _, _, err := s.core.Orch().RetryAgentNotification(ctx, testOwner, "an_admit_busy", root); !errors.Is(err, runengine.ErrSessionBusy) {
		t.Fatalf("忙会话 err = %v, want ErrSessionBusy", err)
	}

	// 产物缺失：组结果声明了文件但盘上没有 → 拒绝，不把缺失产物交付成成功。
	missing := seedFailedDelivery(t, s, wsID, mkChatSession(t, s, wsID, "产物会话"), "admit-artifact")
	mustExec(t, s, `UPDATE agent_tasks
	SET result = '{"summary":"有产物","artifacts":[{"path":"nope/missing.txt","kind":"file"}],"metadata":{}}',
	    result_revision = 1
	WHERE id = ?`, missing.taskID)
	if _, _, err := s.core.Orch().RetryAgentNotification(ctx, testOwner, missing.notifID, root); !errors.Is(err, runengine.ErrNotifArtifactInvalid) {
		t.Fatalf("产物缺失 err = %v, want errNotifArtifactInvalid", err)
	}

	// 来源会话已删：整条归零，与不存在同形。
	mustExec(t, s, `UPDATE sessions SET deleted_at = now() WHERE id = ?`, missing.sessID)
	if _, _, err := s.core.Orch().RetryAgentNotification(ctx, testOwner, missing.notifID, root); !errors.Is(err, runengine.ErrNotifNotFound) {
		t.Fatalf("来源会话已删 err = %v, want errNotifNotFound", err)
	}
	if _, err := s.core.Orch().GetAgentNotification(ctx, testOwner, missing.notifID); !errors.Is(err, runengine.ErrNotifNotFound) {
		t.Fatalf("来源会话已删详情 err = %v, want errNotifNotFound", err)
	}

	// 成功：failed + 当前 run error → 新 run，attempt=2，组转 delivering。
	view, launch, err = s.core.Orch().RetryAgentNotification(ctx, testOwner, seed.notifID, root)
	if err != nil || launch == nil {
		t.Fatalf("成功重试 = %v/%v", launch, err)
	}
	if launch.Attempt != 2 || view.Attempt != 2 || view.Status != runengine.NotifStatusClaimed {
		t.Fatalf("成功重试视图 = %+v / launch %+v", view, launch)
	}
	if attemptCount(t, s, seed.notifID) != 2 {
		t.Fatalf("成功重试后尝试行 = %d, want 2", attemptCount(t, s, seed.notifID))
	}
	if status, run := deliveryState(t, s, seed.orchID); status != runengine.DeliveryStatusDelivering || run != string(launch.RunID) {
		t.Fatalf("组交付 = %s/%s, want delivering/%s", status, run, launch.RunID)
	}

	// 租户配额满：默认 8 场活 run，再凑满就拒绝（不在事务里铸 run）。
	mustExec(t, s, `UPDATE runs SET status = 'complete' WHERE id = 'r_admit_busy'`)
	for i := 0; i < 8; i++ {
		sid := mkChatSession(t, s, wsID, "配额会话")
		mustExec(t, s, `INSERT INTO runs (id, session_id, status, lease_epoch, lease_until, workspace_id, created_at)
			VALUES (?, ?, 'running', 1, now() + interval '1 hour', ?, now())`, "r_quota_"+sid[2:], sid, wsID)
	}
	quota := seedFailedDelivery(t, s, wsID, mkChatSession(t, s, wsID, "配额通知"), "admit-quota")
	if _, _, err := s.core.Orch().RetryAgentNotification(ctx, testOwner, quota.notifID, root); !errors.Is(err, runengine.ErrTenantFull) {
		t.Fatalf("配额满 err = %v, want errTenantFull", err)
	}
}

// TestNotificationRetryTwoStoresSingleLaunch 钉住双击与双副本（doc/73 §4.2/§6.1）：
// 两个 Store 实例（= 两个进程）同时重试同一条 failed 通知，事务行锁只放一个进来铸 run，
// 另一个读回现状；尝试表恰好两行（原 1 + 新 1），来源会话上恰好两场 run（原 error + 新）。
func TestNotificationRetryTwoStoresSingleLaunch(t *testing.T) {
	s, dsn := newTestStoreWithDSN(t, testLease, testTTL)
	wsID, sessID := seedTaskEnv(t, s, "researcher")
	seed := seedFailedDelivery(t, s, wsID, sessID, "race")
	s2 := secondStore(t, s, dsn, s.core.WorkspaceRoot())
	ctx := context.Background()
	root := t.TempDir()

	var wg sync.WaitGroup
	var mu sync.Mutex
	launches := make([]*runengine.CoordLaunch, 0, 2)
	errs := make([]error, 0, 2)
	for _, st := range []*runengine.Store{s.core, s2} {
		st := st
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, launch, err := st.Orch().RetryAgentNotification(ctx, testOwner, seed.notifID, root)
			mu.Lock()
			defer mu.Unlock()
			launches = append(launches, launch)
			errs = append(errs, err)
		}()
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			t.Fatalf("并发重试报错: %v", err)
		}
	}
	created := 0
	for _, l := range launches {
		if l != nil {
			created++
		}
	}
	if created != 1 {
		t.Fatalf("并发重试铸了 %d 场新 run, want 1", created)
	}
	if got := attemptCount(t, s, seed.notifID); got != 2 {
		t.Fatalf("并发后尝试行 = %d, want 2", got)
	}
	if got := s.count(t, &runengine.Run{}, "session_id = ?", seed.sessID); got != 2 {
		t.Fatalf("来源会话 run = %d, want 2（原 error + 新）", got)
	}
}

// TestDeliveryReconcileOnlyCurrentClaim 钉住旧尝试不能收口新认领（doc/73 §6.4/§6.5）：
// 人工重试换 claim_run_id 之后，旧 run 的 complete／error 对账一律空转；
// 协调身份反查只认当前 claim，旧 attempt 被判 stale（resume 入口据此拒绝）。
func TestDeliveryReconcileOnlyCurrentClaim(t *testing.T) {
	s := newTestStore(t, testLease, testTTL)
	ctx := context.Background()
	wsID, sessID := seedTaskEnv(t, s, "researcher")
	seed := seedFailedDelivery(t, s, wsID, sessID, "stale")
	root := t.TempDir()
	_, launch, err := s.core.Orch().RetryAgentNotification(ctx, testOwner, seed.notifID, root)
	if err != nil || launch == nil {
		t.Fatalf("重试失败: %v", err)
	}

	// 旧 run 补成 complete：不消费、不改组交付。
	setRunStatus(t, s, runengine.RunID(seed.claimRun), "complete")
	if err := s.core.Orch().ReconcileDeliveryRun(ctx, runengine.RunID(seed.claimRun)); err != nil {
		t.Fatal(err)
	}
	if st, run := notifStatus(t, s, seed.notifID); st != runengine.NotifStatusClaimed || run != string(launch.RunID) {
		t.Fatalf("旧 run 收口改了通知：%s/%s", st, run)
	}
	if status, run := deliveryState(t, s, seed.orchID); status != runengine.DeliveryStatusDelivering || run != string(launch.RunID) {
		t.Fatalf("旧 run 收口改了组交付：%s/%s", status, run)
	}

	// 协调身份：旧 run 查不到 claim 且判 stale；新 run 是当前 claim、不 stale。
	if cc, err := s.core.Orch().CoordinationClaimForRun(ctx, runengine.RunID(seed.claimRun)); err != nil {
		t.Fatal(err)
	} else if cc != nil {
		t.Fatalf("旧 run 仍被当成协调认领：%+v", cc)
	}
	if stale, err := s.core.Orch().IsStaleCoordinationAttempt(ctx, runengine.RunID(seed.claimRun)); err != nil {
		t.Fatal(err)
	} else if !stale {
		t.Fatalf("旧 attempt 没被判 stale")
	}
	cc, err := s.core.Orch().CoordinationClaimForRun(ctx, launch.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if cc == nil || cc.Attempt != 2 || cc.NotificationID != seed.notifID {
		t.Fatalf("当前 claim 反查 = %+v", cc)
	}
	if stale, err := s.core.Orch().IsStaleCoordinationAttempt(ctx, launch.RunID); err != nil {
		t.Fatal(err)
	} else if stale {
		t.Fatalf("当前 claim 被判 stale")
	}

	// 当前 run complete → consumed + delivered；此后旧 run 的 error 仍不能改写。
	setRunStatus(t, s, launch.RunID, "complete")
	if err := s.core.Orch().ReconcileDeliveryRun(ctx, launch.RunID); err != nil {
		t.Fatal(err)
	}
	if st, _ := notifStatus(t, s, seed.notifID); st != "consumed" {
		t.Fatalf("当前 run complete 后通知 = %s, want consumed", st)
	}
	if status, _ := deliveryState(t, s, seed.orchID); status != "delivered" {
		t.Fatalf("当前 run complete 后组交付 = %s, want delivered", status)
	}
	setRunStatus(t, s, runengine.RunID(seed.claimRun), "error")
	if err := s.core.Orch().ReconcileDeliveryRun(ctx, runengine.RunID(seed.claimRun)); err != nil {
		t.Fatal(err)
	}
	if st, _ := notifStatus(t, s, seed.notifID); st != "consumed" {
		t.Fatalf("旧 run error 改写了通知：%s", st)
	}
	if status, _ := deliveryState(t, s, seed.orchID); status != "delivered" {
		t.Fatalf("旧 run error 改写了组交付：%s", status)
	}
}

// TestPlanReviewClaim 钉住计划复核通知的认领（doc/75 §7.1）：
// 未暂停的复核通知直接标 consumed 不造 run；暂停中的才铸一场协调 run，
// 且复核 run 不改组交付状态（它不是最终交付）。
func TestPlanReviewClaim(t *testing.T) {
	s := newTestStore(t, testLease, testTTL)
	wsID, sessID := seedTaskEnv(t, s, "researcher")
	ctx := context.Background()
	resp, err := s.core.Orch().CreateAgentOrchestration(ctx, testOwner, mkTwoLayerCmd(wsID, sessID, "pr-claim"), runengine.PlanEnv{})
	if err != nil {
		t.Fatal(err)
	}
	orchID := resp.OrchestrationID
	var taskID string
	if err := s.db.Raw(`SELECT id FROM agent_tasks WHERE orchestration_id = ? AND task_key = ?`,
		orchID, "A").Scan(&taskID).Error; err != nil {
		t.Fatal(err)
	}
	insert := func(dedup string) runengine.AgentNotification {
		t.Helper()
		n := runengine.AgentNotification{
			TenantID: testOwner.TenantID, OrchestrationID: orchID, TaskID: taskID,
			ReceiverSessionID: sessID, Kind: runengine.NotifKindPlanReviewRequired,
			DedupKey: dedup, Status: "pending",
		}
		insertNotification(t, s, n)
		var id string
		if err := s.db.Raw(`SELECT id FROM agent_notifications WHERE dedup_key = ?`, dedup).Scan(&id).Error; err != nil {
			t.Fatal(err)
		}
		n.ID = id
		return n
	}

	// 未暂停 / 已解除：认领直接 consumed，不造 run。
	n0 := insert("pr:off")
	ts := runengine.NewTaskScheduler(s.core, nil, 0)
	if launch := ts.ClaimNotification(ctx, n0.ID); launch != nil {
		t.Fatalf("未暂停也造了协调 run")
	}
	if st, _ := notifStatus(t, s, n0.ID); st != "consumed" {
		t.Fatalf("未暂停通知状态 = %s, want consumed", st)
	}

	// active + plan_hold：认领成功，组 delivery_status 不变。
	if err := s.db.Exec(`UPDATE agent_orchestrations SET plan_hold = true WHERE id = ?`, orchID).Error; err != nil {
		t.Fatal(err)
	}
	n1 := insert("pr:on")
	launch := ts.ClaimNotification(ctx, n1.ID)
	if launch == nil || launch.Kind != runengine.NotifKindPlanReviewRequired {
		t.Fatalf("暂停中认领 = %+v", launch)
	}
	var delivery string
	if err := s.db.Raw(`SELECT delivery_status FROM agent_orchestrations WHERE id = ?`, orchID).
		Scan(&delivery).Error; err != nil {
		t.Fatal(err)
	}
	if delivery != "" {
		t.Fatalf("计划复核改了 delivery_status = %q", delivery)
	}
	// 输入带图与决策约定。
	var input string
	if err := s.db.Raw(`SELECT text FROM run_model_messages WHERE run_id = ? AND seq = 1`, launch.RunID).
		Scan(&input).Error; err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"plan_review_required", "continue_orchestration", "revise_orchestration", "当前图"} {
		if !strings.Contains(input, want) {
			t.Fatalf("协调输入缺 %q：\n%s", want, input)
		}
	}
	// complete → 只消费通知，不动组交付状态；plan_hold 仍由 continue/revision 清。
	setRunStatus(t, s, launch.RunID, "complete")
	if err := s.core.Orch().ReconcileDeliveryRun(ctx, launch.RunID); err != nil {
		t.Fatal(err)
	}
	if st, _ := notifStatus(t, s, n1.ID); st != "consumed" {
		t.Fatalf("复核 run 完成后通知状态 = %s, want consumed", st)
	}
	var o runengine.AgentOrchestration
	if err := s.db.Where("id = ?", orchID).Take(&o).Error; err != nil {
		t.Fatal(err)
	}
	if !o.PlanHold || o.DeliveryStatus != "" {
		t.Fatalf("复核后组 = hold %v delivery %q（未作决定应保持暂停）", o.PlanHold, o.DeliveryStatus)
	}
}

// TestAgentTaskNotificationBusyReceiver 钉住「来源会话忙不打断」：
// 用户正在聊时通知留在 pending；释放后再认领，恰好一场协调 run、通知 claimed、组 delivering。
func TestAgentTaskNotificationBusyReceiver(t *testing.T) {
	s := newTestStore(t, testLease, testTTL)
	wsID, sessID := seedTaskEnv(t, s, "researcher")
	ctx := context.Background()
	resp, err := s.core.Orch().CreateAgentTask(ctx, testOwner, runengine.CreateTaskCommand{
		IdempotencyKey: "k1", WorkspaceID: wsID, SourceSessionID: sessID, Content: "交付一件", Agent: "researcher",
	}, runengine.PlanEnv{})
	if err != nil {
		t.Fatal(err)
	}
	c := claimOne(t, s, resp.OrchestrationID)
	submitOK(t, s, c.TaskID, c.RunID, c.Epoch)
	setRunStatus(t, s, c.RunID, "complete")
	if err := s.core.Orch().ReconcileRun(ctx, c.RunID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.core.Orch().AdvanceOrchestrations(ctx); err != nil {
		t.Fatal(err)
	}
	var notif runengine.AgentNotification
	if err := s.db.Where("orchestration_id = ? AND kind = ?", resp.OrchestrationID, runengine.NotifKindOrchFinished).
		Take(&notif).Error; err != nil {
		t.Fatalf("整组完成通知缺失: %v", err)
	}

	// 来源会话忙：挂一场活 run（租约有效）→ 不认领。
	busyRun := "r_busy_" + notif.ID[:8]
	if err := s.db.Exec(`INSERT INTO runs (id, session_id, status, lease_epoch, lease_until, created_at)
		VALUES (?, ?, 'running', 1, now() + make_interval(secs => 120), now())`, busyRun, sessID).Error; err != nil {
		t.Fatal(err)
	}
	ts := runengine.NewTaskScheduler(s.core, nil, 0)
	if launch := ts.ClaimNotification(ctx, notif.ID); launch != nil {
		t.Fatalf("来源会话忙还被认领了")
	}
	if st, _ := notifStatus(t, s, notif.ID); st != "pending" {
		t.Fatalf("忙时通知状态 = %s, want pending", st)
	}

	// 释放后再认领：恰好一场协调 run，通知 claimed，组 delivering。
	setRunStatus(t, s, runengine.RunID(busyRun), "complete")
	launch := ts.ClaimNotification(ctx, notif.ID)
	if launch == nil {
		t.Fatalf("释放后没有认领")
	}
	if launch.SessionID != sessID || launch.Kind != runengine.NotifKindOrchFinished {
		t.Fatalf("认领产出 = %+v", launch)
	}
	if st, _ := notifStatus(t, s, notif.ID); st != runengine.NotifStatusClaimed {
		t.Fatalf("认领后状态 = %s, want claimed", st)
	}
	var delivery string
	if err := s.db.Raw(`SELECT delivery_status FROM agent_orchestrations WHERE id = ?`, resp.OrchestrationID).
		Scan(&delivery).Error; err != nil {
		t.Fatal(err)
	}
	if delivery != runengine.DeliveryStatusDelivering {
		t.Fatalf("组交付状态 = %s, want delivering", delivery)
	}
	// 重复消费：通知已 claimed，不再产生第二场协调 run。
	if again := ts.ClaimNotification(ctx, notif.ID); again != nil {
		t.Fatalf("重复认领成功")
	}
	// 协调 run 确实挂在来源会话上（receiver），busy run 已 complete。
	if got := s.count(t, &runengine.Run{}, "session_id = ? AND status = 'running'", sessID); got != 1 {
		t.Fatalf("来源会话上的活 run = %d, want 1（协调 run）", got)
	}
	_ = launch.RunID
}

// TestAgentTaskNotificationExpiredReceiverRunReclaimed 钉住 2026-11-11 活体抓到的永久重试：
// 来源会话上挂着一场 kill -9 留下的活行（status='running'、租约已过）时，忙检查按租约放行，
// 但 one_live_run_per_session 只认 status——认领的 INSERT 撞唯一索引，每轮对账都失败、永不收敛。
// 认领前必须像 AcquireRun 一样先把过期行翻 error 并删账本，然后才能铸协调 run。
func TestAgentTaskNotificationExpiredReceiverRunReclaimed(t *testing.T) {
	s := newTestStore(t, testLease, testTTL)
	wsID, sessID := seedTaskEnv(t, s, "researcher")
	ctx := context.Background()
	resp, err := s.core.Orch().CreateAgentTask(ctx, testOwner, runengine.CreateTaskCommand{
		IdempotencyKey: "k1", WorkspaceID: wsID, SourceSessionID: sessID, Content: "交付一件", Agent: "researcher",
	}, runengine.PlanEnv{})
	if err != nil {
		t.Fatal(err)
	}
	c := claimOne(t, s, resp.OrchestrationID)
	submitOK(t, s, c.TaskID, c.RunID, c.Epoch)
	setRunStatus(t, s, c.RunID, "complete")
	if err := s.core.Orch().ReconcileRun(ctx, c.RunID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.core.Orch().AdvanceOrchestrations(ctx); err != nil {
		t.Fatal(err)
	}
	var notif runengine.AgentNotification
	if err := s.db.Where("orchestration_id = ? AND kind = ?", resp.OrchestrationID, runengine.NotifKindOrchFinished).
		Take(&notif).Error; err != nil {
		t.Fatalf("整组完成通知缺失: %v", err)
	}

	// 崩溃残留：租约已过的活行 + 它的在途账本。
	deadRun := "r_dead_" + notif.ID[:8]
	if err := s.db.Exec(`INSERT INTO runs (id, session_id, status, lease_epoch, lease_until, created_at)
		VALUES (?, ?, 'running', 1, now() - make_interval(secs => 120), now())`, deadRun, sessID).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.db.Exec(`INSERT INTO run_journal (run_id, epoch, role, text, created_at)
		VALUES (?, 1, 'user', '半截', now())`, deadRun).Error; err != nil {
		t.Fatal(err)
	}

	ts := runengine.NewTaskScheduler(s.core, nil, 0)
	launch := ts.ClaimNotification(ctx, notif.ID)
	if launch == nil {
		t.Fatalf("过期活行没有挡住认领")
	}
	if st, _ := notifStatus(t, s, notif.ID); st != runengine.NotifStatusClaimed {
		t.Fatalf("认领后通知状态 = %s, want claimed", st)
	}
	var deadStatus string
	if err := s.db.Raw(`SELECT status FROM runs WHERE id = ?`, deadRun).Scan(&deadStatus).Error; err != nil {
		t.Fatal(err)
	}
	if deadStatus != "error" {
		t.Fatalf("过期活行状态 = %s, want error", deadStatus)
	}
	if got := s.count(t, &runengine.RunJournal{}, "run_id = ?", deadRun); got != 0 {
		t.Fatalf("过期活行的账本没删，剩 %d 行", got)
	}
	if got := s.count(t, &runengine.Run{}, "session_id = ? AND status = 'running'", sessID); got != 1 {
		t.Fatalf("来源会话上的活 run = %d, want 1（协调 run）", got)
	}
}

// TestAgentTaskDeliveryReconcile 钉住交付对账（施工包 §12.2）：
// 协调 run complete → delivered + 通知 consumed，重复对账幂等；
// 协调 run error → delivery failed；非协调 run 的 run 不进对账。
func TestAgentTaskDeliveryReconcile(t *testing.T) {
	s := newTestStore(t, testLease, testTTL)
	wsID, sessID := seedTaskEnv(t, s, "researcher")
	ctx := context.Background()

	getToDelivering := func(key string) (orchID, deliveryRunID string) {
		resp, err := s.core.Orch().CreateAgentTask(ctx, testOwner, runengine.CreateTaskCommand{
			IdempotencyKey: key, WorkspaceID: wsID, SourceSessionID: sessID, Content: "交付 " + key, Agent: "researcher",
		}, runengine.PlanEnv{})
		if err != nil {
			t.Fatal(err)
		}
		c := claimOne(t, s, resp.OrchestrationID)
		submitOK(t, s, c.TaskID, c.RunID, c.Epoch)
		setRunStatus(t, s, c.RunID, "complete")
		if err := s.core.Orch().ReconcileRun(ctx, c.RunID); err != nil {
			t.Fatal(err)
		}
		if _, err := s.core.Orch().AdvanceOrchestrations(ctx); err != nil {
			t.Fatal(err)
		}
		var notif runengine.AgentNotification
		if err := s.db.Where("orchestration_id = ? AND kind = ?", resp.OrchestrationID, runengine.NotifKindOrchFinished).
			Take(&notif).Error; err != nil {
			t.Fatal(err)
		}
		ts := runengine.NewTaskScheduler(s.core, nil, 0)
		launch := ts.ClaimNotification(ctx, notif.ID)
		if launch == nil {
			t.Fatalf("%s: 认领失败", key)
		}
		return resp.OrchestrationID, string(launch.RunID)
	}

	// complete → delivered。
	orchID, deliveryRun := getToDelivering("k1")
	setRunStatus(t, s, runengine.RunID(deliveryRun), "complete")
	if err := s.core.Orch().ReconcileDeliveryRun(ctx, runengine.RunID(deliveryRun)); err != nil {
		t.Fatal(err)
	}
	var o runengine.AgentOrchestration
	if err := s.db.Where("id = ?", orchID).Take(&o).Error; err != nil {
		t.Fatal(err)
	}
	if o.DeliveryStatus != "delivered" || o.DeliveredAt == nil {
		t.Fatalf("交付状态 = %s/%v, want delivered/非空", o.DeliveryStatus, o.DeliveredAt)
	}
	if got := s.count(t, &runengine.AgentNotification{}, "orchestration_id = ? AND status = ?", orchID, "consumed"); got != 1 {
		t.Fatalf("consumed 通知 = %d, want 1", got)
	}
	// 幂等：再对账一次不报错、不变化。
	if err := s.core.Orch().ReconcileDeliveryRun(ctx, runengine.RunID(deliveryRun)); err != nil {
		t.Fatal(err)
	}
	if got := s.count(t, &runengine.AgentNotification{}, "orchestration_id = ?", orchID); got != 1 {
		t.Fatalf("重复对账后通知 = %d, want 1", got)
	}

	// error → failed。
	orchID2, deliveryRun2 := getToDelivering("k2")
	setRunStatus(t, s, runengine.RunID(deliveryRun2), "error")
	if err := s.core.Orch().ReconcileDeliveryRun(ctx, runengine.RunID(deliveryRun2)); err != nil {
		t.Fatal(err)
	}
	var o2 runengine.AgentOrchestration
	s.db.Where("id = ?", orchID2).Take(&o2)
	if o2.DeliveryStatus != "failed" {
		t.Fatalf("error 交付 = %s, want failed", o2.DeliveryStatus)
	}

	// 非协调 run：no-op。
	setRunStatus(t, s, runengine.RunID(deliveryRun), "complete")
	if err := s.core.Orch().ReconcileDeliveryRun(ctx, "r_无关run"); err != nil {
		t.Fatalf("非协调 run 对账报错: %v", err)
	}
}

// TestAgentTaskInterruptedDeliveryConsumed 钉住中断通知的交付收口：
// 协调 run complete → 通知 consumed（重复对账幂等）；error／stopped → 通知 failed
// （机器原因 delivery_run_error / delivery_stopped），留给用户显式重试；非整组通知不碰组交付状态。
func TestAgentTaskInterruptedDeliveryConsumed(t *testing.T) {
	s := newTestStore(t, testLease, testTTL)
	wsID, sessID := seedTaskEnv(t, s, "researcher")
	ctx := context.Background()
	resp, err := s.core.Orch().CreateAgentTask(ctx, testOwner, runengine.CreateTaskCommand{
		IdempotencyKey: "k1", WorkspaceID: wsID, SourceSessionID: sessID, Content: "中断交付的件", Agent: "researcher",
	}, runengine.PlanEnv{})
	if err != nil {
		t.Fatal(err)
	}
	c := claimOne(t, s, resp.OrchestrationID)
	mkNotif := func(key string) string {
		t.Helper()
		insertNotification(t, s, runengine.AgentNotification{
			TenantID: testOwner.TenantID, OrchestrationID: resp.OrchestrationID, TaskID: c.TaskID,
			ReceiverSessionID: sessID,
			Kind:              runengine.NotifKindTaskInterrupted, DedupKey: "task_interrupted:t:" + key,
			Status: "pending",
		})
		var n runengine.AgentNotification
		if err := s.db.Where("dedup_key = ?", "task_interrupted:t:"+key).Take(&n).Error; err != nil {
			t.Fatal(err)
		}
		return n.ID
	}

	// complete 的交付 run：认领 → 翻 run 终态 → 对账收 consumed，重复对账幂等。
	n1 := mkNotif("c1")
	ts := runengine.NewTaskScheduler(s.core, nil, 0)
	l1 := ts.ClaimNotification(ctx, n1)
	if l1 == nil {
		t.Fatalf("认领失败（来源会话应空闲）")
	}
	setRunStatus(t, s, l1.RunID, "complete")
	if err := s.core.Orch().ReconcileDeliveryRun(ctx, l1.RunID); err != nil {
		t.Fatal(err)
	}
	if st, _ := notifStatus(t, s, n1); st != "consumed" {
		t.Fatalf("complete 后通知 = %s, want consumed", st)
	}
	if err := s.core.Orch().ReconcileDeliveryRun(ctx, l1.RunID); err != nil {
		t.Fatal(err)
	}
	if got := s.count(t, &runengine.AgentNotification{}, "id = ?", n1); got != 1 {
		t.Fatalf("重复对账多出了行 = %d, want 1", got)
	}

	// error 的交付 run：通知 claimed→failed（机器原因 delivery_run_error），只等用户显式
	// 重新处理；非整组通知不碰组交付状态，所以组没有 delivery_run_id 可写。
	n2 := mkNotif("e1")
	l2 := ts.ClaimNotification(ctx, n2)
	if l2 == nil {
		t.Fatalf("第二条认领失败")
	}
	setRunStatus(t, s, l2.RunID, "error")
	if err := s.core.Orch().ReconcileDeliveryRun(ctx, l2.RunID); err != nil {
		t.Fatal(err)
	}
	if st, _ := notifStatus(t, s, n2); st != "failed" {
		t.Fatalf("error 后通知 = %s, want failed（留给用户显式重试）", st)
	}
	if code := notifConsumeCode(t, s, n2); code != "delivery_run_error" {
		t.Fatalf("error 后 consume_error_code = %q, want %q", code, "delivery_run_error")
	}
	var g runengine.AgentOrchestration
	if err := s.db.Where("id = ?", resp.OrchestrationID).Take(&g).Error; err != nil {
		t.Fatal(err)
	}
	if g.DeliveryStatus != "" || g.DeliveryRunID != "" {
		t.Fatalf("非整组通知改了组交付：%s/%s", g.DeliveryStatus, g.DeliveryRunID)
	}
	// 重复对账幂等：仍是一行 failed，不重复写 failed_at。
	firstFailed := notifFailedAt(t, s, n2)
	if err := s.core.Orch().ReconcileDeliveryRun(ctx, l2.RunID); err != nil {
		t.Fatal(err)
	}
	if st, _ := notifStatus(t, s, n2); st != "failed" {
		t.Fatalf("重复对账后通知 = %s, want failed", st)
	}
	if again := notifFailedAt(t, s, n2); !again.Equal(firstFailed) {
		t.Fatalf("重复对账改写了 failed_at：%v → %v", firstFailed, again)
	}

	// stopped 的交付 run：同样是 failed + delivery_stopped。
	n3 := mkNotif("s1")
	l3 := ts.ClaimNotification(ctx, n3)
	if l3 == nil {
		t.Fatalf("第三条认领失败")
	}
	setRunStatus(t, s, l3.RunID, "stopped")
	if err := s.core.Orch().ReconcileDeliveryRun(ctx, l3.RunID); err != nil {
		t.Fatal(err)
	}
	if st, _ := notifStatus(t, s, n3); st != "failed" {
		t.Fatalf("stopped 后通知 = %s, want failed", st)
	}
	if code := notifConsumeCode(t, s, n3); code != "delivery_stopped" {
		t.Fatalf("stopped 后 consume_error_code = %q, want %q", code, "delivery_stopped")
	}
}
