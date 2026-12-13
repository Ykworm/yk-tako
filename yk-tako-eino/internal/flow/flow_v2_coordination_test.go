package flow

// flow_v2_coordination_test.go — 协调通知的 attempt 编号端到端覆盖（拆包第 1 拆 M5-1 尾部）。
//
// 这个测试原先住在 internal/runengine（agent_task_recovery_test.go 的
// TestNotificationAttemptNumbering）。D-C 把协调实现迁进 flow 之后，attempt 行是
// flow 的 CreateCoordinationAttempt 写的，core 只算 MAX(attempt)+1——留在 core 只能靠
// 测试替身，替身会把 flow 的逻辑抄一遍、覆盖就空了。所以它跟着实现走，搬到 flow 包：
// 这里驱动的是 core 的认领入口（runengine.TaskScheduler.ClaimNotification）→ core 调
// flow 注入的两个钩子（BuildCoordinationInput / CreateCoordinationAttempt）→ flow 写
// attempts 行、翻通知状态、铸协调 run。
//
// 覆盖（doc/73 §5.2/§6.3）：首次认领 = 1；同一场 run 的崩溃 resume 只增 lease_epoch、
// 不增 attempt；装配失败把认领退回 pending 后重新认领，编号接着走（MAX+1），不重置成 1。

import (
	"context"
	"testing"

	"gorm.io/gorm"

	"yk-tako-eino/internal/runengine"
)

// seedTaskEnv 建一套 Task 测试的最小环境（core 原件 internal/runengine/agent_task_store_test.go:45）：
// 出厂 researcher 规格（validatePlanAgents 读全局 agent_defaults）+ 一个项目 + 一场挂在该
// 项目下的普通聊天会话。返回项目 ID 与来源会话 ID。
//
// flow 侧与 core 原件只差两处，都是「拆包」本身：会话 ID 用 core 导出的
// runengine.NewRowID("s_")（core 原件用未导出的 newSessionID()，前缀同为 "s_"）；
// 插行用 flow 自己的 s.db（同一个库）。
func seedTaskEnv(t *testing.T, s *Store, name string) (string, runengine.SessionID) {
	t.Helper()
	ctx := context.Background()
	if err := s.db.Create(&runengine.AgentDefault{ID: "ad_test_" + name, Name: name, Kind: "subagent"}).Error; err != nil {
		t.Fatalf("seed agent default: %v", err)
	}
	ws, err := s.core.CreateWorkspace(ctx, testOwner.TenantID, testOwner.UserID, "项目-"+name)
	if err != nil {
		t.Fatalf("seed workspace: %v", err)
	}
	sid, err := runengine.NewRowID("s_")
	if err != nil {
		t.Fatal(err)
	}
	sess := runengine.Session{
		ID: runengine.SessionID(sid), Title: "来源会话", TenantID: testOwner.TenantID, UserID: testOwner.UserID,
		Visibility: "private", WorkspaceID: &ws.ID, Kind: "chat",
	}
	if err := s.db.Create(&sess).Error; err != nil {
		t.Fatalf("seed source session: %v", err)
	}
	return ws.ID, sess.ID
}

// insertNotification 落一条协调通知（core 原件 internal/runengine/agent_task_scheduler.go:236
// 的 Store.Orch().insertNotificationTx）：那个是 core 的未导出方法，flow 侧照抄同一条 INSERT
// （dedup_key 唯一索引 + ON CONFLICT DO NOTHING），ID 用 core 导出的 runengine.NewRowID("an_")。
func insertNotification(t *testing.T, s *Store, n runengine.AgentNotification) {
	t.Helper()
	id, err := runengine.NewRowID("an_")
	if err != nil {
		t.Fatal(err)
	}
	n.ID = id
	if err := s.db.Exec(`INSERT INTO agent_notifications
		(id, tenant_id, orchestration_id, task_id, background_job_id, receiver_session_id, kind, dedup_key, status, error_code, flow_id, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, now())
		ON CONFLICT (dedup_key) DO NOTHING`,
		n.ID, n.TenantID, n.OrchestrationID, n.TaskID, n.BackgroundJobID, n.ReceiverSessionID,
		n.Kind, n.DedupKey, n.Status, n.ErrorCode, n.FlowID).Error; err != nil {
		t.Fatalf("insert notification: %v", err)
	}
}

// revertDeliveryClaim 把一次启动失败的认领退回 pending（core 原件
// internal/runengine/agent_task_delivery.go:369 的 Store.Orch().revertDeliveryClaim）：那个是 core
// 的未导出方法，flow 侧照抄同一段事务：通知回 pending、清认领坐标；整组交付的
// delivery_status 回 pending、清 delivery_run_id（条件更新：只在 delivering 时退）。
//
// core 原件把事务错误吞进日志，测试帮手改成直接判红——这里失败就该红。
func revertDeliveryClaim(t *testing.T, s *Store, l *runengine.CoordLaunch) {
	t.Helper()
	err := s.db.WithContext(context.Background()).Transaction(func(tx *gorm.DB) error {
		if err := tx.Model(&runengine.AgentNotification{}).Where("id = ? AND status = ?", l.NotificationID, runengine.NotifStatusClaimed).
			Updates(map[string]any{"status": "pending", "claim_run_id": "", "claimed_at": nil}).Error; err != nil {
			return err
		}
		if l.Kind != runengine.NotifKindOrchFinished {
			return nil
		}
		return tx.Model(&runengine.AgentOrchestration{}).
			Where("id = ? AND delivery_status = ? AND delivery_run_id = ?", l.OrchID, runengine.DeliveryStatusDelivering, l.RunID).
			Updates(map[string]any{"delivery_status": "pending", "delivery_run_id": ""}).Error
	})
	if err != nil {
		t.Fatalf("revert delivery claim: %v", err)
	}
}

// mustExec 跑一条 SQL（core 原件 internal/runengine/agent_task_recovery_test.go:82）。
func mustExec(t *testing.T, s *Store, sql string, args ...any) {
	t.Helper()
	if err := s.db.Exec(sql, args...).Error; err != nil {
		t.Fatalf("SQL 失败: %v\n%s", err, sql)
	}
}

// attemptCount 数一条通知的尝试行（core 原件 internal/runengine/agent_task_recovery_test.go:89）。
func attemptCount(t *testing.T, s *Store, notifID string) int64 {
	t.Helper()
	return s.count(t, &runengine.AgentNotificationAttempt{}, "notification_id = ?", notifID)
}

// notifStatus 读一条通知的 status 与 claim_run_id（core 原件
// internal/runengine/agent_task_store_test.go:1059）。
func notifStatus(t *testing.T, s *Store, id string) (string, string) {
	t.Helper()
	var row struct {
		Status     string
		ClaimRunID string
	}
	if err := s.db.Raw(`SELECT status, claim_run_id FROM agent_notifications WHERE id = ?`, id).
		Scan(&row).Error; err != nil {
		t.Fatalf("read notif: %v", err)
	}
	return row.Status, row.ClaimRunID
}

// notifClaimRun 读一条通知当前的认领 run（core 原件
// internal/runengine/agent_task_recovery_test.go:94）。
func notifClaimRun(t *testing.T, s *Store, id string) string {
	t.Helper()
	_, run := notifStatus(t, s, id)
	return run
}

// TestNotificationAttemptNumbering 钉住 attempt 语义（doc/73 §5.2/§6.3）：
// 首次认领 = 1；同一场 run 的崩溃 resume 只增 lease_epoch，不增 attempt；
// 装配失败把认领退回 pending 后重新认领，编号接着走（MAX+1），不重置成 1。
func TestNotificationAttemptNumbering(t *testing.T) {
	s := newTestStore(t, testLease, testTTL)
	ctx := context.Background()
	wsID, sessID := seedTaskEnv(t, s, "researcher")
	resp, err := s.core.Orch().CreateAgentTask(ctx, testOwner, runengine.CreateTaskCommand{
		IdempotencyKey: "attempt-num", WorkspaceID: wsID, SourceSessionID: sessID,
		Content: "失败一件", Agent: "researcher",
	}, runengine.PlanEnv{})
	if err != nil {
		t.Fatal(err)
	}
	insertNotification(t, s, runengine.AgentNotification{
		TenantID: testOwner.TenantID, OrchestrationID: resp.OrchestrationID, TaskID: resp.TaskID,
		ReceiverSessionID: sessID, Kind: runengine.NotifKindTaskFailed, DedupKey: "task_failed:attempt-num",
		Status: "pending",
	})
	var notif runengine.AgentNotification
	if err := s.db.Where("dedup_key = ?", "task_failed:attempt-num").Take(&notif).Error; err != nil {
		t.Fatal(err)
	}

	// 认领入口是 core 的 TaskScheduler：它的 store 是 core Store，而 core Store 上的
	// 协调钩子由 flow.NewStore 注入（BuildCoordinationInput / CreateCoordinationAttempt）——
	// 所以这一行驱动的是 flow 的真实现，不是替身。
	ts := runengine.NewTaskScheduler(s.core, nil, 0)
	l1 := ts.ClaimNotification(ctx, notif.ID)
	if l1 == nil {
		t.Fatalf("首次认领失败")
	}
	if l1.Attempt != 1 || attemptCount(t, s, notif.ID) != 1 {
		t.Fatalf("首次尝试 = %d / %d 行, want 1 / 1", l1.Attempt, attemptCount(t, s, notif.ID))
	}

	// 同一场 run 的崩溃恢复：epoch+1，attempt 与认领坐标都不动。
	mustExec(t, s, `UPDATE runs SET lease_until = now() - interval '1 second' WHERE id = ?`, l1.RunID)
	claim, err := s.core.ClaimResume(ctx, l1.RunID, 3)
	if err != nil {
		t.Fatalf("ClaimResume: %v", err)
	}
	if claim.Epoch != 2 {
		t.Fatalf("resume epoch = %d, want 2", claim.Epoch)
	}
	if attemptCount(t, s, notif.ID) != 1 {
		t.Fatalf("resume 新增了尝试行：%d", attemptCount(t, s, notif.ID))
	}
	if got := notifClaimRun(t, s, notif.ID); got != string(l1.RunID) {
		t.Fatalf("resume 换了认领 run：%s, want %s", got, l1.RunID)
	}
	view, err := s.core.Orch().GetAgentNotification(ctx, testOwner, notif.ID)
	if err != nil {
		t.Fatal(err)
	}
	if view.Attempt != 1 {
		t.Fatalf("resume 后详情 attempt = %d, want 1", view.Attempt)
	}

	// 装配失败：run 收 error、认领退回 pending；重新认领编号 +1。
	if _, ok, err := s.core.Orch().EndRunErrorOnly(ctx, l1.SessionID, l1.RunID); err != nil || !ok {
		t.Fatalf("EndRunErrorOnly = %v/%v", ok, err)
	}
	revertDeliveryClaim(t, s, l1)
	if st, run := notifStatus(t, s, notif.ID); st != "pending" || run != "" {
		t.Fatalf("退回后 = %s/%q, want pending/空", st, run)
	}
	l2 := ts.ClaimNotification(ctx, notif.ID)
	if l2 == nil {
		t.Fatalf("二次认领失败")
	}
	if l2.Attempt != 2 || attemptCount(t, s, notif.ID) != 2 {
		t.Fatalf("二次尝试 = %d / %d 行, want 2 / 2", l2.Attempt, attemptCount(t, s, notif.ID))
	}
}
