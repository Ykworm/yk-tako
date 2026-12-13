// 本文件是协调通知的读面与人工恢复（方案真源 = doc/73 §4.1/§4.2/§8/§9；施工包 §4.1/§4.2）。
//
//	GET  /api/notifications/:id         通知详情、结果定位与每次处理尝试
//	POST /api/notifications/:id/retry   人工创建一次新的处理尝试（只从 failed 出发）
//
// 两条端点共用同一条属主链（通知 → 编排组 → 来源会话 → 本人在租户内），非本人、跨租户与
// 已删除来源会话一律 404 117003。重试的事务本体在 Store.Orch().RetryAgentNotification：
// 与初次认领共用 CreateCoordinationAttempt，准入条件各自判定（pending 归调度器，failed 归人）。
package orchestration

import "yk-tako-eino/internal/runengine"

import (
	"context"
	"errors"
	"net/http"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

var (
)

// notificationOwnerQuery 是通知可见性链的公共 SQL：通知 → 来源会话 → 本人。
// 与 taskOwnerQuery 同一条纪律：非本人与不存在同形（117003），不给探测通道。
// 软删的会话整条落空——「来源会话已删除」与「不存在」也不区分。
//
// 来源会话按 kind 二选一取（doc/82 §6.5）：编排通知经编排组（o.source_session_id），bash 通知
// 经 job（j.source_session_id）——bash 行的 orchestration_id 是空串，只 JOIN 组会让它整条查不到、
// 详情与重试全 404。两个 LEFT JOIN 互不冲突：编排行 background_job_id 为 NULL，bash 行
// orchestration_id 为空串，各自只命中一个；两条来源都取不到时 COALESCE 为 NULL，`s.id = NULL`
// 不成立，整条落空——这正是「来源会话已删除」要的 404。
const notificationOwnerQuery = `
SELECT n.* FROM agent_notifications n
  LEFT JOIN agent_orchestrations o ON o.id = n.orchestration_id
  LEFT JOIN background_jobs j ON j.id = n.background_job_id
  JOIN sessions s ON s.id = COALESCE(o.source_session_id, j.source_session_id)
 WHERE n.tenant_id = ? AND s.user_id = ? AND s.deleted_at IS NULL`

// GetAgentNotification 读一条通知的完整视图（doc/73 §4.1）。结果只在 orchestration_finished
// 上给出：那才是「最终交付」的对象；其他通知的 Task 结果走任务详情。
func (s *Store) GetAgentNotification(ctx context.Context, p runengine.Principal, id string) (runengine.AgentNotificationView, error) {
	var rows []runengine.AgentNotification
	if err := s.db.WithContext(ctx).Raw(notificationOwnerQuery+` AND n.id = ?`,
		p.TenantID, p.UserID, id).Scan(&rows).Error; err != nil {
		return runengine.AgentNotificationView{}, err
	}
	if len(rows) == 0 {
		return runengine.AgentNotificationView{}, runengine.ErrNotifNotFound
	}
	n := rows[0]
	attempts, err := s.notificationAttempts(ctx, n.ID)
	if err != nil {
		return runengine.AgentNotificationView{}, err
	}
	// background_job_id 是 NULL 可空列：编排类通知为 NULL，扫成空串给前端（与 orchestrationId 同口径）。
	bgJobID := ""
	if n.BackgroundJobID != nil {
		bgJobID = *n.BackgroundJobID
	}
	flowID := ""
	if n.FlowID != nil {
		flowID = *n.FlowID
	}
	view := runengine.AgentNotificationView{
		NotificationID: n.ID, OrchestrationID: n.OrchestrationID, TaskID: n.TaskID,
		Kind: n.Kind, Status: n.Status,RunID: runengine.RunID(n.ClaimRunID),
		Attempt:   latestAttempt(attempts),
		ErrorCode: n.ConsumeErrorCode,
		CreatedAt: n.CreatedAt, ClaimedAt: n.ClaimedAt, FailedAt: n.FailedAt,
		ConsumedAt: n.ConsumedAt, UpdatedAt: n.UpdatedAt,
		Attempts:        attempts,
		BackgroundJobID: bgJobID,
		FlowID:          flowID,
	}
	if n.Kind == runengine.NotifKindOrchFinished {
		result, err := s.finalTaskResultView(ctx, n.OrchestrationID)
		if err != nil {
			return runengine.AgentNotificationView{}, err
		}
		view.Result = result
	}
	return view, nil
}

// notificationAttempts 按 attempt 升序读处理历史，status 现读自 runs。
func (s *Store) notificationAttempts(ctx context.Context, notifID string) ([]runengine.NotificationAttemptView, error) {
	rows := make([]runengine.NotificationAttemptView, 0)
	if err := s.db.WithContext(ctx).Raw(`
SELECT a.run_id, a.attempt, COALESCE(r.status, '') AS status, a.created_at
  FROM agent_notification_attempts a
  LEFT JOIN runs r ON r.id = a.run_id
 WHERE a.notification_id = ?
 ORDER BY a.attempt, a.created_at`, notifID).Scan(&rows).Error; err != nil {
		return nil, err
	}
	return rows, nil
}

// latestAttempt 取历史里最大的 attempt；没有处理过 = 0。
func latestAttempt(attempts []runengine.NotificationAttemptView) int {
	max := 0
	for _, a := range attempts {
		if a.Attempt > max {
			max = a.Attempt
		}
	}
	return max
}

// finalTaskResultView 现读组当前最终 Task 的结果（doc/73 §9）：没有结果（revision 0 / 空载荷）
// 时返回 nil，字段在 JSON 里是 null 而不是省略。
func (s *Store) finalTaskResultView(ctx context.Context, orchID string) (*runengine.NotificationResultView, error) {
	var o runengine.AgentOrchestration
	if err := s.db.WithContext(ctx).Where("id = ?", orchID).Take(&o).Error; err != nil {
		return nil, err
	}
	if o.FinalTaskID == "" {
		return nil, nil
	}
	var t runengine.AgentTask
	if err := s.db.WithContext(ctx).Where("id = ?", o.FinalTaskID).Take(&t).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, nil
		}
		return nil, err
	}
	r := runengine.ParseTaskResult(t.Result)
	if r == nil || t.ResultRevision == 0 {
		return nil, nil
	}
	arts := r.Artifacts
	if arts == nil {
		arts = []runengine.TaskArtifact{}
	}
	return &runengine.NotificationResultView{
		FinalTaskID: t.ID, ResultRevision: t.ResultRevision, Summary: r.Summary, Artifacts: arts,
	}, nil
}

// RetryAgentNotification 是人工重新处理（doc/73 §8.2；施工包 §4.2）：只在通知 failed 且当前
// run 已 error／stopped 时创建一场新 run。rootBase 是引擎作业根（Server 的 worker.Workspace()），
// 结果产物在事务之前按项目真实目录校验——文件系统工作不进 PG 锁。
//
// 返回 launch 非空 = 这次真的创建了新尝试（调用方提交后启动 worker）；launch 为空 = 幂等命中
// （已有正在处理的 run / 计划决策已接受而直接补 consumed），只回当前状态。
func (s *Store) RetryAgentNotification(ctx context.Context, p runengine.Principal, notifID, rootBase string) (runengine.NotificationRetryView, *runengine.CoordLaunch, error) {
	var rows []runengine.AgentNotification
	if err := s.db.WithContext(ctx).Raw(notificationOwnerQuery+` AND n.id = ?`,
		p.TenantID, p.UserID, notifID).Scan(&rows).Error; err != nil {
		return runengine.NotificationRetryView{}, nil, err
	}
	if len(rows) == 0 {
		return runengine.NotificationRetryView{}, nil, runengine.ErrNotifNotFound
	}
	pre := rows[0]
	// 恢复前的产物校验（doc/73 §13.3）：文件型结果的每个声明产物都必须是项目根下真实可读的
	// 普通文件；路径越界、目录、软链跳根、已删除一律 117110，不把缺失产物交付成成功。
	if pre.Kind == runengine.NotifKindOrchFinished {
		var o runengine.AgentOrchestration
		if err := s.db.WithContext(ctx).Where("id = ?", pre.OrchestrationID).Take(&o).Error; err != nil {
			return runengine.NotificationRetryView{}, nil, err
		}
		result, err := s.finalTaskResultView(ctx, pre.OrchestrationID)
		if err != nil {
			return runengine.NotificationRetryView{}, nil, err
		}
		if result != nil && len(result.Artifacts) > 0 {
			// 产物路径相对于用户内容根（doc/76 §5：content/），不是项目容器根。
			root, _, err := runengine.EnsureProjectLayout(rootBase, o.TenantID, o.WorkspaceID)
			if err != nil {
				return runengine.NotificationRetryView{}, nil, runengine.ErrNotifArtifactInvalid
			}
			for _, a := range result.Artifacts {
				if _, err := resolveArtifactPath(root, a.Path); err != nil {
					return runengine.NotificationRetryView{}, nil, runengine.ErrNotifArtifactInvalid
				}
			}
		}
	}

	var out runengine.NotificationRetryView
	var launch *runengine.CoordLaunch
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var n runengine.AgentNotification
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id = ?", pre.ID).Take(&n).Error; err != nil {
			return err
		}
		// 按 kind 二选一取事实源（§5 表）：bash 通知没有编排组，锁组行会 `id = ''` 空手而归、
		// 整笔事务回滚；它的租户/项目/来源会话全从 job 读（`NotificationJob` 在 delivery 面）。
		var o runengine.AgentOrchestration
		if n.Kind != runengine.NotifKindBashJobFinished {
			if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id = ?", n.OrchestrationID).Take(&o).Error; err != nil {
				return err
			}
		}
		// 组租户门按 kind 取（bash 行 o 是零值，用组租户会锁错租户的门）。
		tenantID := o.TenantID
		if n.Kind == runengine.NotifKindBashJobFinished {
			j, jerr := NotificationJob(tx, n)
			if jerr != nil {
				return jerr
			}
			tenantID = j.TenantID
		}
		var cur struct {
			Status string `gorm:"column:status"`
		}
		if err := tx.Raw(`SELECT status FROM runs WHERE id = ?`, n.ClaimRunID).Scan(&cur).Error; err != nil {
			return err
		}
		maxAttempt := 0
		if err := tx.Raw(`SELECT COALESCE(MAX(attempt), 0) FROM agent_notification_attempts
 WHERE notification_id = ?`, n.ID).Scan(&maxAttempt).Error; err != nil {
			return err
		}
		switch n.Status {
		case runengine.NotifStatusClaimed:
			// 双击／多标签／双副本：第一次已经翻成 claimed 且 run 还在跑——回现状，不再开 run。
			if cur.Status == "running" {
				out = runengine.NotificationRetryView{NotificationID: n.ID,RunID: runengine.RunID(n.ClaimRunID),
					Status: runengine.NotifStatusClaimed, Attempt: maxAttempt}
				return nil
			}
			return runengine.ErrNotifNotRetryable // claimed 但 run 已终态：等对账收口，不允许从这里跳过
		case notifStatusFailed:
			if cur.Status != "error" && cur.Status != "stopped" {
				return runengine.ErrNotifNotRetryable // failed 但当前 run 仍在跑 = 矛盾状态
			}
		default:
			return runengine.ErrNotifNotRetryable // pending / consumed / 未知
		}
		// 计划复核：决策已经被接受（组不再 active 或已放行）时不得再改图——直接把通知补成
		// consumed，返回现状；只有职责确实未消费时才创建新 run（doc/73 §4.2 第 5 条）。
		if n.Kind == runengine.NotifKindPlanReviewRequired && (o.Status != orchStatusActive || !o.PlanHold) {
			if err := tx.Exec(`
UPDATE agent_notifications
   SET status = ?, consumed_at = now(), failed_at = NULL, consume_error_code = '', updated_at = now()
 WHERE id = ? AND status = ?`, notifStatusConsumed, n.ID, notifStatusFailed).Error; err != nil {
				return err
			}
			out = runengine.NotificationRetryView{NotificationID: n.ID,RunID: runengine.RunID(n.ClaimRunID),
				Status: notifStatusConsumed, Attempt: maxAttempt}
			return nil
		}
		// 来源会话忙检查：用户正在聊就不打断；通知保持 failed，等用户稍后再点。
		// 先清扫租约已过的死行（AcquireRun 同一条扫尾）：忙检查按租约判，唯一索引只认
		// status='running'，不清会撞 one_live_run_per_session。
		if err := runengine.ExpireDeadSessionRunsTx(tx, n.ReceiverSessionID); err != nil {
			return err
		}
		var live int64
		if err := tx.Raw(
			`SELECT COUNT(*) FROM runs WHERE session_id = ? AND status = 'running' AND lease_until > now()`,
			n.ReceiverSessionID).Scan(&live).Error; err != nil {
			return err
		}
		if live > 0 {
			return runengine.ErrSessionBusy
		}
		if err := s.core.LockTenant(tx, tenantID); err != nil {
			return err
		}
		// 上一次用户可见正文：从 PG runlog 现读 root assistant（不是易失 Redis），
		// 只进恢复输入作参考，不复制成新的 assistant 行。
		var prev string
		if n.ClaimRunID != "" {
			if err := tx.Raw(`SELECT text FROM runlog_entries
 WHERE run_id = ? AND role = 'assistant' AND agent IS NULL
 ORDER BY seq DESC LIMIT 1`, n.ClaimRunID).Scan(&prev).Error; err != nil {
				return err
			}
		}
		rp := runengine.CoordinationRecovery{
			Attempt: maxAttempt + 1, PreviousRunID: runengine.RunID(n.ClaimRunID),
			PreviousTerminalStatus: cur.Status, PreviousRootAssistant: prev,
		}
		// flow 未装配（core 不得 import flow，钩子由组合根注入）：不铸新 run，
		// 事务回滚后通知仍是 failed，等下一次人工重试（fail closed）。形态同 tasktools.go
		// 里 flowHandoffPrepare 的 nil 检查。
		if s.flowCoordinationBuild == nil || s.flowCoordinationCreate == nil {
			return errors.New("flow coordination 未装配")
		}
		input, err := s.flowCoordinationBuild(ctx, tx, n, o, rp)
		if err != nil {
			return err
		}
		launch, err = s.flowCoordinationCreate(ctx, tx, &n, &o, rp, input)
		if err != nil {
			return err
		}
		out = runengine.NotificationRetryView{NotificationID: n.ID,RunID: launch.RunID,
			Status: runengine.NotifStatusClaimed, Attempt: launch.Attempt}
		return nil
	})
	if err != nil {
		return runengine.NotificationRetryView{}, nil, err
	}
	return out, launch, nil
}

// getAgentNotification = GET /api/notifications/:id（施工包 §4.1）。
func (orch *Orchestration) getAgentNotification(c *gin.Context) {
	p, ok := runengine.PrincipalFrom(c)
	if !ok {
		runengine.WriteEnvelope(c, http.StatusUnauthorized, runengine.CodeMissingToken, "请先登录", nil)
		return
	}
	view, err := orch.os.GetAgentNotification(c.Request.Context(), p, c.Param("id"))
	if err != nil {
		if notificationStoreErr(c, err) {
			return
		}
		runengine.InternalError(c, err)
		return
	}
	runengine.WriteEnvelope(c, http.StatusOK, runengine.CodeOK, "", view)
}

// retryAgentNotification = POST /api/notifications/:id/retry（施工包 §4.2）。
//
//	202 {"code":0,"message":"","data":{"notificationId":"an_…","runId":"r_…","status":"claimed","attempt":2}}
//	200 已有一场正在处理的 run（双击／多副本）或计划决策已接受（status=consumed）
//	404 117003；409 117109 现在不能重新处理；409 117110 产物不可读；409 112101 会话忙；429 113001
func (orch *Orchestration) retryAgentNotification(c *gin.Context) {
	p, ok := runengine.PrincipalFrom(c)
	if !ok {
		runengine.WriteEnvelope(c, http.StatusUnauthorized, runengine.CodeMissingToken, "请先登录", nil)
		return
	}
	if orch.tasks == nil || orch.tasks.assemble == nil || orch.launcher == nil {
		runengine.InternalError(c, errors.New("task scheduler not attached"))
		return
	}
	view, launch, err := orch.os.RetryAgentNotification(
		c.Request.Context(), p, c.Param("id"), orch.launcher.Workspace())
	if err != nil {
		if notificationStoreErr(c, err) {
			return
		}
		runengine.InternalError(c, err)
		return
	}
	status := http.StatusOK
	if launch != nil {
		status = http.StatusAccepted
		orch.tasks.launchCoordinationRun(c.Request.Context(), launch)
	}
	if v, gerr := orch.os.GetAgentNotification(c.Request.Context(), p, view.NotificationID); gerr == nil {
		if v.TaskID != "" {
			orch.core.PublishEvent(c.Request.Context(), p.TenantID, runengine.EventAgentTasksChanged, v.TaskID)
		}
		if v.OrchestrationID != "" {
			orch.core.PublishEvent(c.Request.Context(), p.TenantID, runengine.EventAgentOrchestrationsChanged, v.OrchestrationID)
		}
	}
	orch.core.PublishTaskWake(c.Request.Context(), p.TenantID, "notification_retry", view.NotificationID)
	runengine.WriteEnvelope(c, status, runengine.CodeOK, "", view)
}

// notificationStoreErr 把恢复面的业务错误翻成信封。true = 已写响应。
func notificationStoreErr(c *gin.Context, err error) bool {
	switch {
	case errors.Is(err, runengine.ErrNotifNotFound):
		runengine.WriteEnvelope(c, http.StatusNotFound, runengine.CodeNotifMissing, "找不到这条通知", nil)
	case errors.Is(err, runengine.ErrNotifNotRetryable):
		runengine.WriteEnvelope(c, http.StatusConflict, runengine.CodeNotifNotRetryable, "这条通知现在不能重新处理", nil)
	case errors.Is(err, runengine.ErrNotifArtifactInvalid):
		runengine.WriteEnvelope(c, http.StatusConflict, runengine.CodeArtifactInvalid, "结果产物已不可读取", nil)
	case errors.Is(err, runengine.ErrSessionBusy):
		runengine.WriteEnvelope(c, http.StatusConflict, runengine.CodeSessionRunning, "这场会话正在生成，请稍后再试", nil)
	case errors.Is(err, runengine.ErrTenantFull):
		runengine.WriteEnvelope(c, http.StatusTooManyRequests, runengine.CodeQuota, "同时在跑的任务已达上限，请稍后再试", nil)
	default:
		return false
	}
	return true
}
