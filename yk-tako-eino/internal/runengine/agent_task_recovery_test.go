// 本文件是协调通知生命周期的存储半回归测试（施工包 §8.1）：真 PG（5433 隔离临时库）+ 真 Redis。
//
// 覆盖面：通知详情视图的空值形态、升级回填可重复执行。
//
// **认领／重试／attempt 编号那一族已随协调实现迁到 internal/flow**（拆包第 1 拆 M5-1 尾部，
// 见下方说明）：attempt 行、协调 run、通知翻 claimed、组交付翻 delivering 全是 flow 的
// CreateCoordinationAttempt 写的，留在 core 只能靠测试替身、覆盖就空了。
//
// 这些测试不装配模型、不启动 worker goroutine：认领、重试、对账全是 store 方法。
package runengine

import (
	"context"
	"testing"
)

// deliverySeed 是一套「组已收口 + 通知 failed + 一条历史尝试」的造态。
type deliverySeed struct {
	wsID, orchID, taskID, notifID, claimRun string
	sessID                                  SessionID
}

// seedFailedDelivery 造一条可人工重试的整组完成通知（doc/73 §4.2）：
// Task completed 带摘要结果 → 组 succeeded + delivery_status failed + delivery_run_error
// → 一条 error 的 claim run → 通知 failed（consume_error_code=delivery_run_error）→ attempt=1。
func seedFailedDelivery(t *testing.T, s *Store, wsID string, sessID SessionID, key string) deliverySeed {
	t.Helper()
	ctx := context.Background()
	resp, err := s.Orch().CreateAgentTask(ctx, testOwner, CreateTaskCommand{
		IdempotencyKey: "delivery-" + key, WorkspaceID: wsID, SourceSessionID: sessID,
		Content: "交付一件", Agent: "researcher",
	}, planEnv{})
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
		OrchStatusSucceeded, resp.TaskID, deliveryStatusFailed, deliveryErrRunError, resp.OrchestrationID)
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
		NotifKindOrchFinished, "orchestration_finished:"+key, claimRun, deliveryErrRunError)
	mustExec(t, s, `INSERT INTO agent_notification_attempts
	(id, tenant_id, notification_id, attempt, run_id, created_at)
	VALUES (?, ?, ?, 1, ?, now() - interval '9 minutes')`,
		"ana_"+key, testOwner.TenantID, notifID, claimRun)
	return deliverySeed{wsID: wsID, orchID: resp.OrchestrationID, taskID: resp.TaskID,
		notifID: notifID, claimRun: claimRun, sessID: sessID}
}

func mustExec(t *testing.T, s *Store, sql string, args ...any) {
	t.Helper()
	if err := s.db.Exec(sql, args...).Error; err != nil {
		t.Fatalf("SQL 失败: %v\n%s", err, sql)
	}
}

// 这一组协调通知的测试随协调实现迁到 internal/flow（拆包第 1 拆 M5-1 尾部）：
// TestNotificationAttemptNumbering / TestNotificationRetryAdmission /
// TestNotificationRetryTwoStoresSingleLaunch / TestDeliveryReconcileOnlyCurrentClaim。
// 理由：attempt 行、协调 run、通知翻 claimed、组交付翻 delivering 全是 flow 的
// CreateCoordinationAttempt 写的，core 只算 MAX(attempt)+1——留在 core 只能靠测试替身，
// 替身会把 flow 的逻辑抄一遍、覆盖就空了。原件见
// internal/flow/flow_v2_coordination_test.go 与 internal/flow/flow_v2_delivery_test.go。

// TestNotificationDetailShape 钉住详情视图的两个形态（doc/73 §4.1）：
// 没认领过 → runId 空串、attempt 0、result null、三个时间 null、attempts []；
// 非整组通知即便 Task 有结果也不给 result（结果定位只属于最终交付）。
func TestNotificationDetailShape(t *testing.T) {
	s := newTestStore(t, testLease, testTTL)
	ctx := context.Background()
	wsID, sessID := seedTaskEnv(t, s, "researcher")
	seed := seedFailedDelivery(t, s, wsID, sessID, "detail")

	// 未认领的 task_failed。
	taskFailedID := "an_detail_pending"
	mustExec(t, s, `INSERT INTO agent_notifications
	(id, tenant_id, orchestration_id, task_id, receiver_session_id, kind, dedup_key, status,
	 error_code, created_at, updated_at)
	VALUES (?, ?, ?, ?, ?, ?, 'task_failed:detail-pending', 'pending', 'task_failed', now(), now())`,
		taskFailedID, testOwner.TenantID, seed.orchID, seed.taskID, seed.sessID, NotifKindTaskFailed)
	view, err := s.Orch().GetAgentNotification(ctx, testOwner, taskFailedID)
	if err != nil {
		t.Fatal(err)
	}
	if view.RunID != "" || view.Attempt != 0 || view.Result != nil ||
		view.ClaimedAt != nil || view.FailedAt != nil || view.ConsumedAt != nil {
		t.Fatalf("未认领视图 = %+v", view)
	}
	if view.Attempts == nil || len(view.Attempts) != 0 {
		t.Fatalf("未认领 attempts = %#v, want 非 nil 空切片", view.Attempts)
	}

	// 非整组通知：Task 有结果但视图 result 仍 nil，attempt 历史现读自 runs。
	var task AgentTask
	if err := s.db.Where("id = ?", seed.taskID).Take(&task).Error; err != nil {
		t.Fatal(err)
	}
	// 尝试表的 run_id 唯一：这条通知要有自己的 claim run。
	claimedRun := "r_detail_claimed"
	mustExec(t, s, `INSERT INTO runs (id, session_id, status, lease_epoch, lease_until, workspace_id, created_at)
	VALUES (?, ?, 'running', 1, now() + interval '1 hour', ?, now())`, claimedRun, seed.sessID, seed.wsID)
	taskFailedClaimedID := "an_detail_claimed"
	mustExec(t, s, `INSERT INTO agent_notifications
	(id, tenant_id, orchestration_id, task_id, receiver_session_id, kind, dedup_key, status,
	 claim_run_id, error_code, created_at, claimed_at, updated_at)
	VALUES (?, ?, ?, ?, ?, ?, 'task_failed:detail-claimed', 'claimed', ?, 'task_failed',
	        now() - interval '2 minutes', now() - interval '2 minutes', now() - interval '2 minutes')`,
		taskFailedClaimedID, testOwner.TenantID, seed.orchID, seed.taskID, seed.sessID,
		NotifKindTaskFailed, claimedRun)
	mustExec(t, s, `INSERT INTO agent_notification_attempts
	(id, tenant_id, notification_id, attempt, run_id, created_at)
	VALUES ('ana_detail_claimed', ?, ?, 1, ?, now() - interval '2 minutes')`,
		testOwner.TenantID, taskFailedClaimedID, claimedRun)
	view, err = s.Orch().GetAgentNotification(ctx, testOwner, taskFailedClaimedID)
	if err != nil {
		t.Fatal(err)
	}
	if view.Result != nil {
		t.Fatalf("非整组通知给了 result：%+v", view.Result)
	}
	if view.Attempt != 1 || len(view.Attempts) != 1 || view.Attempts[0].Status != "running" {
		t.Fatalf("任务通知 attempts = %+v, want 1 条且 status 现读自 runs=running", view.Attempts)
	}
}

// TestNotificationMigrationBackfillIdempotent 钉住升级回填可重复执行（doc/73 §5）：
// 已 failed 但没写原因的组补 delivery_run_error；已认领过的通知补一行 attempt=1；
// 同库再开 Store（第二次启动）不重复插行、不改已填的码。
func TestNotificationMigrationBackfillIdempotent(t *testing.T) {
	s, dsn := newTestStoreWithDSN(t, testLease, testTTL)
	ctx := context.Background()
	wsID, sessID := seedTaskEnv(t, s, "researcher")
	resp, err := s.Orch().CreateAgentTask(ctx, testOwner, CreateTaskCommand{
		IdempotencyKey: "backfill", WorkspaceID: wsID, SourceSessionID: sessID,
		Content: "存量件", Agent: "researcher",
	}, planEnv{})
	if err != nil {
		t.Fatal(err)
	}
	mustExec(t, s, `UPDATE agent_orchestrations
	SET status = ?, delivery_status = ?, delivery_error_code = ''
	WHERE id = ?`, OrchStatusSucceeded, deliveryStatusFailed, resp.OrchestrationID)
	mustExec(t, s, `INSERT INTO runs (id, session_id, status, lease_epoch, lease_until, workspace_id, created_at)
	VALUES ('r_backfill', ?, 'error', 1, now(), ?, now())`, sessID, wsID)
	mustExec(t, s, `INSERT INTO agent_notifications
	(id, tenant_id, orchestration_id, task_id, receiver_session_id, kind, dedup_key, status,
	 claim_run_id, error_code, created_at, claimed_at, updated_at)
	VALUES ('an_backfill', ?, ?, ?, ?, ?, 'orchestration_finished:backfill', 'claimed',
	        'r_backfill', '', now() - interval '1 hour', now() - interval '59 minutes', now())`,
		testOwner.TenantID, resp.OrchestrationID, resp.TaskID, sessID, NotifKindOrchFinished)

	// 第一次重开 = 第二次启动：回填生效。
	if st := secondStore(t, dsn, s.workspaceRoot); st != nil {
		if got := st.count(t, &AgentNotificationAttempt{}, "notification_id = 'an_backfill'"); got != 1 {
			t.Fatalf("回填 attempt = %d, want 1", got)
		}
	}
	// 第二次重开：不重复插、不改已填的码。
	st := secondStore(t, dsn, s.workspaceRoot)
	var code string
	if err := st.db.Raw(`SELECT delivery_error_code FROM agent_orchestrations WHERE id = ?`,
		resp.OrchestrationID).Scan(&code).Error; err != nil {
		t.Fatal(err)
	}
	if code != deliveryErrRunError {
		t.Fatalf("组 delivery_error_code = %q, want %q", code, deliveryErrRunError)
	}
	if got := st.count(t, &AgentNotificationAttempt{}, "notification_id = 'an_backfill'"); got != 1 {
		t.Fatalf("二次回填 attempt = %d, want 1（重复启动不重复插）", got)
	}
}
