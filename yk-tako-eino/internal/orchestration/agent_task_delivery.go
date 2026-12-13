// 本文件是持久协调通知的消费与最终交付（方案真源 = doc/70 §9；施工包 §9.2/§9.3）。
//
// 三类事件才进模型（§9.1）：task_failed / task_interrupted / orchestration_finished——普通进度
// 只进 run 账本。消费纪律：来源会话忙不认领（保持 pending，下一轮再看）；认领 + 铸协调 run +
// 写 claim_run_id 在同一笔事务里（崩溃不会留下「已认领但永远没有 run」的通知）；整组交付的
// deliveryStatus 三步（pending → delivering → delivered）各由条件更新推进，重复通知、引擎重启、
// 两个副本同时消费都造不出第二场交付 run（§9.3）。
package orchestration

import "yk-tako-eino/internal/runengine"

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"time"

	"github.com/cloudwego/eino/components/tool"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// coordinationBox 是协调 run 的身份盒：worker.run 据此打 trace 属性（doc/70 §10.3——
// 协调／交付 run 增加组和通知 ID），交付对账据此不掺和（协调 run 不进 Task 对账）。
type coordinationBox struct {
	OrchestrationID string
	NotificationID  string
	Kind            string
	// Attempt 是这次通知的第几次处理（doc/73 §6.3）：首次认领为 1，崩溃 resume 不变，
	// 只有人工「重新处理」才 +1。trace 与日志用它区分同一通知的不同 run。
	Attempt int
}

type coordinationBoxKey struct{}

// CoordinationClaimForRun 按 run 反查当前协调认领。没有 = 不是协调 run 或通知已不归这场 run。
// 就地认领（claimed_in_place=true）不算协调身份（doc/82 §4-12）：那条通知的 claim_run_id 指向的
// 是来源聊天 run，把它当成交付身份会让普通聊天 run 在 resume 时被裁成只读工具面。
func (s *Store) CoordinationClaimForRun(ctx context.Context, runID runengine.RunID) (*runengine.CoordinationClaim, error) {
	if runengine.SqliteDB(s.db) {
		return nil, nil
	}
	var row struct {
		NotificationID  string `gorm:"column:notification_id"`
		OrchestrationID string `gorm:"column:orchestration_id"`
		Kind            string `gorm:"column:kind"`
		AgentID         string `gorm:"column:agent_id"`
		Attempt         int    `gorm:"column:attempt"`
	}
	res := s.db.WithContext(ctx).Raw(`
SELECT n.id AS notification_id, n.orchestration_id, n.kind,
       COALESCE(s.agent_id, '') AS agent_id,
       COALESCE((SELECT MAX(a.attempt) FROM agent_notification_attempts a WHERE a.run_id = n.claim_run_id), 0) AS attempt
  FROM agent_notifications n
  JOIN sessions s ON s.id = n.receiver_session_id
 WHERE n.claim_run_id = ? AND n.status = ? AND NOT n.claimed_in_place`, runID, runengine.NotifStatusClaimed).Scan(&row)
	if res.Error != nil {
		return nil, res.Error
	}
	if res.RowsAffected == 0 || row.NotificationID == "" {
		return nil, nil
	}
	return &runengine.CoordinationClaim{
		NotificationID: row.NotificationID, OrchestrationID: row.OrchestrationID,
		Kind: row.Kind, AgentID: row.AgentID, Attempt: row.Attempt,
	}, nil
}

// IsStaleCoordinationAttempt 报告这场 run 是否是某条通知的历史尝试、且已不是它当前的认领者
// （doc/73 §6.4 第 2 条）：是的话不得 ClaimResume——旧交付不能借恢复复活。
func (s *Store) IsStaleCoordinationAttempt(ctx context.Context, runID runengine.RunID) (bool, error) {
	if runengine.SqliteDB(s.db) {
		return false, nil
	}
	var one int
	err := s.db.WithContext(ctx).Raw(`
SELECT 1 FROM agent_notification_attempts a
  JOIN agent_notifications n ON n.id = a.notification_id
 WHERE a.run_id = ? AND (n.claim_run_id <> a.run_id OR n.status <> ?) LIMIT 1`,
		runID, runengine.NotifStatusClaimed).Scan(&one).Error
	if err != nil {
		return false, err
	}
	return one == 1, nil
}

func withCoordinationBox(ctx context.Context, b *coordinationBox) context.Context {
	return context.WithValue(ctx, coordinationBoxKey{}, b)
}

func coordinationBoxFrom(ctx context.Context) *coordinationBox {
	b, _ := ctx.Value(coordinationBoxKey{}).(*coordinationBox)
	return b
}

// HasCoordinationBox 报告 ctx 里是否有协调／交付身份盒（子代理域只问有无）。
func HasCoordinationBox(ctx context.Context) bool { return coordinationBoxFrom(ctx) != nil }


// NotificationJob 取一条 bash 通知指向的命令行（doc/82 §6.5）：认领铸交付 run 与拼正文
// 都要从 job 现读事实（终态、退出码、输出路径、命令原文、租户/项目/来源会话）。
func NotificationJob(tx *gorm.DB, n runengine.AgentNotification) (runengine.BackgroundJob, error) {
	if n.BackgroundJobID == nil || *n.BackgroundJobID == "" {
		return runengine.BackgroundJob{}, fmt.Errorf("bash 通知 %s 缺少命令号", n.ID)
	}
	var j runengine.BackgroundJob
	if err := tx.Where("id = ?", *n.BackgroundJobID).Take(&j).Error; err != nil {
		return runengine.BackgroundJob{}, err
	}
	return j, nil
}

// consumeAgentNotifications 每轮取至多 8 条 pending 通知逐条消费。assemble 为 nil（单测）时
// 直接返回：认领而无法启动会把通知卡在 claimed，不如整步不做——测试只验存储半。
func (ts *TaskScheduler) consumeAgentNotifications(ctx context.Context) {
	if ts.assemble == nil {
		return
	}
	for _, id := range ts.pendingNotificationIDs(ctx) {
		if v, ok := ts.retryAfter.Load(id); ok {
			if at, ok := v.(time.Time); ok && time.Now().Before(at) {
				continue // 进程内节流：装配刚失败过的通知歇一分钟再试（只管节奏，正确性在 PG）
			}
			ts.retryAfter.Delete(id)
		}
		if launch := ts.claimNotification(ctx, id); launch != nil {
			ts.launchCoordinationRun(ctx, launch)
		}
	}
}

// pendingNotificationIDs 取本轮的候选：来源会话正忙、且认领后真会铸 run 的行留在 pending（§9.2），
// 但**不占本轮名额**——否则积压的忙通知恒占前几条，别的会话的交付永远排不到。已经终止的通知
// （组停/继续过了的 plan_review、已无交付可做的 orchestration_finished）与会话忙无关，照常进来收口。
// 忙检查在 claimNotification 的事务里锁行后仍会重做一次，这里只决定「先看谁」。
//
// LEFT JOIN 组（doc/82 §5）：bash_job_finished 通知没有编排组（orchestration_id 为空串），
// 也要进候选——它靠「接收会话无活 run」这一条被选中，由 claimNotification 铸一场交付 run。
// 前两条组相关判定对 bash 行恒为假（o 列为 NULL），不影响它进候选。
func (ts *TaskScheduler) PendingNotificationIDs(ctx context.Context) []string {
	return ts.pendingNotificationIDs(ctx)
}

func (ts *TaskScheduler) pendingNotificationIDs(ctx context.Context) []string {
	var ids []string
	if err := ts.store.db.WithContext(ctx).Raw(`
SELECT n.id FROM agent_notifications n
  LEFT JOIN agent_orchestrations o ON o.id = n.orchestration_id
 WHERE n.status = ?
   AND (
     (n.kind = ? AND (o.status <> ? OR NOT o.plan_hold))
     OR (n.kind = ? AND o.delivery_status NOT IN (?, ?))
     OR NOT EXISTS (SELECT 1 FROM runs r
                     WHERE r.session_id = n.receiver_session_id
                       AND r.status = 'running' AND r.lease_until > now())
   )
 ORDER BY n.created_at, n.id LIMIT 8`,
		notifStatusPending,
		runengine.NotifKindPlanReviewRequired, orchStatusActive,
		runengine.NotifKindOrchFinished, deliveryStatusPending, runengine.DeliveryStatusDelivering).
		Scan(&ids).Error; err != nil {
		log.Printf("task delivery list: %v", err)
		return nil
	}
	return ids
}

// claimNotification 认领一条通知并铸它的协调 run（§9.2）。同一笔事务里依次：
// 锁通知行（两副本抢同一条只有一个进得来）→ 锁组行（交付状态翻转与认领串行化）→
// 来源会话忙检查（有活 run 不认领，保持 pending）→ 通知翻 claimed + claim_run_id →
// 铸协调 run（runs 行 + mh 首条 + runlog internal=true 的 user 行）→ 整组交付的把
// deliveryStatus 推到 delivering → Redis runlive（AcquireRun 同一条纪律：PG 写完、COMMIT 前写，
// 失败整笔回滚）。
//
// bash_job_finished 没有组（doc/82 §5）：跳过组锁与组交付判定，租户/项目/来源会话与正文事实
// 从 job 读（CreateCoordinationAttempt / buildCoordinationInput 按 kind 分支）。
func (ts *TaskScheduler) claimNotification(ctx context.Context, notifID string) *runengine.CoordLaunch {
	var launch *runengine.CoordLaunch
	err := ts.store.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var n runengine.AgentNotification
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id = ?", notifID).Take(&n).Error; err != nil {
			return err
		}
		if n.Status != notifStatusPending {
			return nil // 另一个副本先到了
		}
		var o runengine.AgentOrchestration
		// bash_job_finished 与 flow_finished 都没有编排组（doc/82 §6.4；施工包 §12.1）：
		// 跳过组锁与组交付判定；租户/项目/正文事实分别从 job / flow_runs 读。
		if n.Kind != runengine.NotifKindBashJobFinished && n.Kind != runengine.NotifKindFlowFinished {
			if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id = ?", n.OrchestrationID).Take(&o).Error; err != nil {
				return err
			}
			if n.Kind == runengine.NotifKindOrchFinished {
				// 整组交付只认领 delivery_status=pending 的组（§9.3）：delivering = 已有交付 run 在跑，
				// 重启后由对账补状态；delivered = 已交付，通知标 consumed 清账；failed 或没有交付状态
				// （组本身 failed／cancelled）不自动重放，通知到此终止——留在 pending 会永久占住消费名额。
				switch o.DeliveryStatus {
				case deliveryStatusPending:
				case runengine.DeliveryStatusDelivering:
					return nil
				default:
					return tx.Model(&runengine.AgentNotification{}).Where("id = ?", n.ID).
						Updates(map[string]any{"status": notifStatusConsumed, "consumed_at": runengine.NowUTC()}).Error
				}
			}
			if n.Kind == runengine.NotifKindPlanReviewRequired {
				// 计划复核只在「组仍 active 且仍暂停」时才有意义（施工包 §6.3）：人已经点了继续、
				// 组被停止或收口后，通知没有可复核的暂停了——标 consumed 清账，不造协调 run。
				// 计划复核不是最终交付，全程不写 delivery_status。
				if o.Status != orchStatusActive || !o.PlanHold {
					return tx.Model(&runengine.AgentNotification{}).Where("id = ?", n.ID).
						Updates(map[string]any{"status": notifStatusConsumed, "consumed_at": runengine.NowUTC()}).Error
				}
			}
		}
		// 来源会话忙检查（§9.2）：用户正在聊就不打断——通知留在 pending，下一轮再看。
		// 先同 AcquireRun 清扫租约已过的死行：忙检查按「租约仍有效」判，但唯一索引只认
		// status='running'，不清会撞 one_live_run_per_session 且每轮重试都撞（永不收敛）。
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
			return nil
		}
		// 协调 run 的输入在锁内现读现拼：task_failed / task_interrupted 带单任务事实，
		// orchestration_finished 带最终 Task 的结果与产物。
		// attempt 取该通知已有最大值 +1：首次认领自然是 1；装配失败退回 pending 后重新认领
		// 会铸新 run，编号必须继续（(notification_id, attempt) 唯一是并发判负的数据库事实）。
		var maxAttempt int
		if err := tx.Raw(`SELECT COALESCE(MAX(attempt), 0) FROM agent_notification_attempts
 WHERE notification_id = ?`, n.ID).Scan(&maxAttempt).Error; err != nil {
			return err
		}
		rp := runengine.CoordinationRecovery{Attempt: maxAttempt + 1}
		// flow 未装配（core 不得 import flow，钩子由组合根注入）：不认领、不铸 run，
		// 事务回滚后通知留 pending，下一轮再认领（fail closed）。形态同 tasktools.go
		// 里 flowHandoffPrepare 的 nil 检查。
		if ts.store.flowCoordinationBuild == nil || ts.store.flowCoordinationCreate == nil {
			return errors.New("flow coordination 未装配")
		}
		input, err := ts.store.flowCoordinationBuild(ctx, tx, n, o, rp)
		if err != nil {
			return err
		}
		launch, err = ts.store.flowCoordinationCreate(ctx, tx, &n, &o, rp, input)
		return err
	})
	if err != nil {
		log.Printf("task delivery claim %s: %v", notifID, err)
		return nil
	}
	return launch
}

// ClaimNotification 是 claimNotification 的导出入口（拆包第 1 拆）：flow 包的协调端到端
// 覆盖要直接驱动「认领 → attempt 编号」这条链路，而认领方法本身未导出、flow 调不到。
// 本方法只转发，不改任何行为。
func (ts *TaskScheduler) ClaimNotification(ctx context.Context, notifID string) *runengine.CoordLaunch {
	return ts.claimNotification(ctx, notifID)
}

// launchCoordinationRun 启动协调 run：来源会话的 mAgent + 原用户身份（§9.2）。装配失败把
// run 收成 error、认领退回 pending（整组交付的 deliveryStatus 同步退回），进程内节流一分钟——
// 持续失败不烧库，瞬时故障下一轮自愈。
func (ts *TaskScheduler) launchCoordinationRun(ctx context.Context, l *runengine.CoordLaunch) {
	p := runengine.Principal{UserID: l.UserID, TenantID: l.TenantID, Role: "member"}
	bg := withCoordinationBox(runengine.LaunchContext(ctx), &coordinationBox{
		OrchestrationID: l.OrchID, NotificationID: l.NotificationID, Kind: l.Kind, Attempt: l.Attempt,
	})
	bg = runengine.WithPrincipal(bg, p)
	prof, aerr := ts.assemble(bg, p, l.AgentID)
	if aerr != nil {
		log.Printf("task delivery %s: 协调 run 装配失败 (%s): %v", l.RunID, aerr.Message, aerr.Err)
		finCtx := context.WithoutCancel(bg)
		if _, ok, err := ts.store.EndRunErrorOnly(finCtx, l.SessionID, l.RunID); err == nil && ok {
			ts.store.revertDeliveryClaim(finCtx, l)
		}
		ts.retryAfter.Store(l.NotificationID, time.Now().Add(time.Minute))
		return
	}
	prof.Tools = coordinationTools(bg, l.Kind, prof.Tools)
	log.Printf("task delivery: launching %s notification %s attempt %d as run %s", l.Kind, l.NotificationID, l.Attempt, l.RunID)
	go ts.launcher.Run(runengine.WithRunProfile(bg, prof), l.SessionID, l.RunID, 1)
}

// coordinationTools 是协调 run 的工具面按职责分派（doc/73 §6.3）：初次启动、人工新尝试与
// resume 共用这一个入口。计划复核沿用 doc/72 的白名单；其他协调／交付 run 只拿只读文件工具——
// 「读取结果并说明」与「执行新工作」分开，恢复不会顺带获得 bash／写盘／MCP／子代理。
func coordinationTools(ctx context.Context, kind string, in []tool.BaseTool) []tool.BaseTool {
	if kind == runengine.NotifKindPlanReviewRequired {
		return keepPlanReviewTools(ctx, in)
	}
	return keepDeliveryReadOnlyTools(ctx, in)
}

// planReviewToolNames 是计划复核 run 的全部工具（施工包 §4.8/§6.3）：只读文件与历史检索
// + 三把决策工具（改图、放行、换继任组）。没有 bash、写工具、记忆、技能、新建编排、等人工具——
// 复核 run 必须确定性终结（作出决定或什么都不做），不能把来源会话挂在这里等人。
var planReviewToolNames = map[string]bool{
	"read_text_file": true, "read_file": true, "read_pdf_text": true, "read_media_file": true,
	"list_directory": true, "directory_tree": true, "get_file_info": true, "search_files": true,
	"search_history":       true,
	"revise_orchestration": true, "continue_orchestration": true,
	"create_successor_orchestration": true,
}

// keepPlanReviewTools 反向过滤：名单之外一律拿掉（与 dropDeliveryNoTools 的黑名单相反，
// 因为复核面的正确失败方向是「新工具默认不可用」）。
func keepPlanReviewTools(ctx context.Context, in []tool.BaseTool) []tool.BaseTool {
	kept := make([]tool.BaseTool, 0, len(in))
	for _, t := range in {
		info, err := t.Info(ctx)
		if err != nil {
			continue // 拿不到名 = 不在名单里
		}
		if planReviewToolNames[info.Name] {
			kept = append(kept, t)
		}
	}
	return kept
}

// deliveryReadOnlyToolNames 是交付／说明 run 的全部工具（doc/73 §10）：只读文件与目录。
// 白名单而不是黑名单的理由：交付面的正确失败方向是「新工具默认不可用」——未来接进来的
// bash／写盘／MCP／子代理不需要记得再来这里补一条排除。
var deliveryReadOnlyToolNames = map[string]bool{
	"read_text_file": true, "read_file": true, "read_pdf_text": true, "read_media_file": true,
	"list_directory": true, "directory_tree": true, "get_file_info": true, "search_files": true,
}

// keepDeliveryReadOnlyTools 反向过滤：名单之外一律拿掉；拿不到工具名的也拿掉（无法证明只读）。
func keepDeliveryReadOnlyTools(ctx context.Context, in []tool.BaseTool) []tool.BaseTool {
	kept := make([]tool.BaseTool, 0, len(in))
	for _, t := range in {
		info, err := t.Info(ctx)
		if err != nil {
			continue
		}
		if deliveryReadOnlyToolNames[info.Name] {
			kept = append(kept, t)
		}
	}
	return kept
}

// revertDeliveryClaim 把一次启动失败的认领退回 pending：通知回 pending、清认领坐标；
// 整组交付的 deliveryStatus 回 pending、清 delivery_run_id（条件更新：只在 delivering 时退）。
func (s *Store) revertDeliveryClaim(ctx context.Context, l *runengine.CoordLaunch) {
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Model(&runengine.AgentNotification{}).Where("id = ? AND status = ?", l.NotificationID, runengine.NotifStatusClaimed).
			Updates(map[string]any{"status": notifStatusPending, "claim_run_id": "", "claimed_at": nil}).Error; err != nil {
			return err
		}
		if l.Kind != runengine.NotifKindOrchFinished {
			return nil
		}
		return tx.Model(&runengine.AgentOrchestration{}).
			Where("id = ? AND delivery_status = ? AND delivery_run_id = ?", l.OrchID, runengine.DeliveryStatusDelivering, l.RunID).
			Updates(map[string]any{"delivery_status": deliveryStatusPending, "delivery_run_id": ""}).Error
	})
	if err != nil {
		log.Printf("task delivery revert %s: %v", l.NotificationID, err)
	}
}

// ClaimNotificationInline 由来源 run 就地认领一条通知（doc/82 §4-12；供 wait_task／bash_output 调用）：
// 锁通知行 → 校验 status=pending 且接收会话 == 当前 run 会话 → 写 status=claimed、claim_run_id=当前 run、
// claimed_at、claimed_in_place=true。**不建 runs 行、不做忙检查、不写 attempt 行**：
//   - attempt 行的 run_id 是唯一索引，一场 run 会先后认领 job 与 Task 两条通知，第二条会撞索引整笔回滚；
//   - 更关键的是 attempt 行就是「这场 run 是交付 run」的身份标记（CoordinationClaimForRun／启动回填
//     都以它为据），混入就地认领会让普通聊天 run 在 resume 时被裁成只读工具面。
//
// 组状态按 kind 分：orchestration_finished 与正常认领一样写 delivery_status=delivering、
// delivery_run_id=当前 run（否则该组永远停在 pending）；bash_job_finished 没有组状态可写。
// 用 status=pending 的条件更新，同 run 重复调用是幂等空操作。返回 true = 本次真认领。
func (s *Store) ClaimNotificationInline(ctx context.Context, notifID string, runID runengine.RunID, sessionID runengine.SessionID) (bool, error) {
	claimed := false
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var n runengine.AgentNotification
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id = ?", notifID).Take(&n).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return nil
			}
			return err
		}
		if n.Status != notifStatusPending || n.ReceiverSessionID != sessionID {
			return nil // 已被别人认领 / 已消费 / 不是本会话的通知：不认领
		}
		if n.Kind == runengine.NotifKindOrchFinished && n.OrchestrationID != "" {
			// 条件守卫：组已在别的尝试名下交付中（delivering）或已收口（delivered）时不覆写
			// delivery_run_id，也不认领通知——否则旧交付 run 的归属被就地认领冲掉，对账收不了口。
			res := tx.Exec(`
UPDATE agent_orchestrations
   SET delivery_status = ?, delivery_run_id = ?, delivery_error_code = '', updated_at = now()
 WHERE id = ? AND delivery_status IN (?, ?)`, runengine.DeliveryStatusDelivering, runID, n.OrchestrationID,
				deliveryStatusPending, deliveryStatusFailed)
			if res.Error != nil {
				return res.Error
			}
			if res.RowsAffected == 0 {
				return nil
			}
		}
		res := tx.Exec(`
UPDATE agent_notifications
   SET status = ?, claim_run_id = ?, claimed_at = now(), claimed_in_place = true, updated_at = now()
 WHERE id = ? AND status = ?`, runengine.NotifStatusClaimed, runID, n.ID, notifStatusPending)
		if res.Error != nil {
			return res.Error
		}
		claimed = res.RowsAffected > 0
		return nil
	})
	return claimed, err
}

// ReconcileDeliveryRun 是交付对账（doc/73 §6.5；doc/82 §4-12 多行）：RunEnd 快路径与调度慢路径
// 都只调这一个函数。一场 run 可能同时就地认领一条 bash 通知与一条 Task／组通知（doc/82 §4-12），
// 所以按 claim_run_id 取**全部** claimed 行逐条裁决——Scan 进单结构体只处理一行会让另一条永远
// 停在 claimed，调度器补偿循环又反复撞同一行。
//
// 裁决表（每行独立；run 终态对所有行相同）：
//   - running：不动作。租约过期只产生中断读面与恢复入口，不自动 resume；
//   - complete：通知 claimed → consumed；整组交付（kind=orchestration_finished 且组仍在 delivering）
//     再把组 delivering → delivered（同一事务，条件同时匹配当前 delivery_run_id 与状态，
//     旧尝试完成不能收口新尝试）；
//   - error/stopped：通知 claimed → failed + consume_error_code（delivery_run_error／delivery_stopped）；
//     整组当前交付同步 delivering → failed；不自动重启。
//
// 组状态与组事件只在 orchestration_id 非空时写；bash 行（orchestration_id 空串）改发
// background_jobs_changed。所有状态写 updated_at，failed 写 failed_at；条件更新保证
// 重复 EndRun／多副本对账幂等。
func (s *Store) ReconcileDeliveryRun(ctx context.Context, runID runengine.RunID) error {
	var rows []struct {
		NotificationID  string `gorm:"column:notification_id"`
		OrchID          string `gorm:"column:orchestration_id"`
		BackgroundJobID string `gorm:"column:background_job_id"`
		TaskID          string `gorm:"column:task_id"`
		TenantID        string `gorm:"column:tenant_id"`
		RunStatus       string `gorm:"column:run_status"`
		Kind            string `gorm:"column:kind"`
		NotifStatus     string `gorm:"column:notif_status"`
	}
	res := s.db.WithContext(ctx).Raw(`
SELECT n.id AS notification_id, n.orchestration_id,
       COALESCE(n.background_job_id, '') AS background_job_id,
       n.task_id, n.tenant_id, r.status AS run_status, n.kind, n.status AS notif_status
  FROM agent_notifications n JOIN runs r ON r.id = n.claim_run_id
 WHERE n.claim_run_id = ? AND r.status <> 'running'`, runID).Scan(&rows)
	if res.Error != nil {
		return res.Error
	}
	for _, row := range rows {
		if row.NotifStatus != runengine.NotifStatusClaimed {
			continue // 已 consumed／failed：重复对账空转（旧 attempt 的指针也早已不在这里）
		}
		changed := false
		err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			switch row.RunStatus {
			case "complete":
				if row.Kind == runengine.NotifKindOrchFinished && row.OrchID != "" {
					r := tx.Exec(`
UPDATE agent_orchestrations
   SET delivery_status = ?, delivered_at = now(), delivery_error_code = '', updated_at = now()
 WHERE id = ? AND delivery_status = ? AND delivery_run_id = ?`,
						deliveryStatusDelivered, row.OrchID, runengine.DeliveryStatusDelivering, runID)
					if r.Error != nil {
						return r.Error
					}
					if r.RowsAffected == 0 {
						return nil // 组已不归这场 run：旧尝试的 complete 不能收口当前交付
					}
				}
				r := tx.Exec(`
UPDATE agent_notifications
   SET status = ?, consumed_at = now(), updated_at = now()
 WHERE id = ? AND claim_run_id = ? AND status = ?`,
					notifStatusConsumed, row.NotificationID, runID, runengine.NotifStatusClaimed)
				if r.Error != nil {
					return r.Error
				}
				changed = r.RowsAffected > 0
				return nil
			case "error", "stopped":
				code := deliveryErrRunError
				if row.RunStatus == "stopped" {
					code = deliveryErrStopped
				}
				r := tx.Exec(`
UPDATE agent_notifications
   SET status = ?, consume_error_code = ?, failed_at = now(), updated_at = now()
 WHERE id = ? AND claim_run_id = ? AND status = ?`,
					notifStatusFailed, code, row.NotificationID, runID, runengine.NotifStatusClaimed)
				if r.Error != nil {
					return r.Error
				}
				if r.RowsAffected == 0 {
					return nil
				}
				changed = true
				if row.Kind != runengine.NotifKindOrchFinished || row.OrchID == "" {
					return nil // 单件 Task／bash 的协调失败不动组交付状态
				}
				return tx.Exec(`
UPDATE agent_orchestrations
   SET delivery_status = ?, delivery_error_code = ?, updated_at = now()
 WHERE id = ? AND delivery_status = ? AND delivery_run_id = ?`,
					deliveryStatusFailed, code, row.OrchID, runengine.DeliveryStatusDelivering, runID).Error
			default:
				return nil // 未知终态：留给人工排查，不猜
			}
		})
		if err != nil {
			return err
		}
		if !changed {
			continue
		}
		if row.TaskID != "" {
			s.core.PublishEvent(ctx, row.TenantID, runengine.EventAgentTasksChanged, row.TaskID)
		}
		if row.OrchID != "" {
			s.core.PublishEvent(ctx, row.TenantID, runengine.EventAgentOrchestrationsChanged, row.OrchID)
			s.core.PublishTaskWake(ctx, row.TenantID, "delivery_reconciled", row.OrchID)
		}
		if row.BackgroundJobID != "" {
			s.core.PublishEvent(ctx, row.TenantID, runengine.EventBackgroundJobsChanged, row.BackgroundJobID)
		}
	}
	return nil
}

// reconcileDeliveries 是调度侧的交付对账补偿（§6.5）：两条来源合并——
//   - 通知 claimed 且当前 claim run 已终态：覆盖 task_failed／task_interrupted／plan_review
//     等所有通知，不依赖组是否有 delivery_status；
//   - 组仍 delivering 且 delivery run 已终态：兜历史漂移。
//
// worker 活着时 EndRun 钩子先到，这里全部空转；崩溃后由这里收口。限批 64 条，避免一次扫全表。
func (ts *TaskScheduler) reconcileDeliveries(ctx context.Context) {
	var runIDs []string
	if err := ts.store.db.WithContext(ctx).Raw(`
SELECT r.id FROM agent_notifications n JOIN runs r ON r.id = n.claim_run_id
 WHERE n.status = ? AND r.status <> 'running'
 ORDER BY n.updated_at, n.id LIMIT 64`, runengine.NotifStatusClaimed).Scan(&runIDs).Error; err != nil {
		log.Printf("task delivery reconcile list: %v", err)
		return
	}
	for _, id := range runIDs {
		if err := ts.store.ReconcileDeliveryRun(ctx, runengine.RunID(id)); err != nil {
			log.Printf("task delivery reconcile %s: %v", id, err)
		}
	}
	var deliveryRuns []string
	if err := ts.store.db.WithContext(ctx).Raw(`
SELECT o.delivery_run_id FROM agent_orchestrations o JOIN runs r ON r.id = o.delivery_run_id
 WHERE o.delivery_status = ? AND r.status <> 'running' LIMIT 64`, runengine.DeliveryStatusDelivering).
		Scan(&deliveryRuns).Error; err != nil {
		log.Printf("task delivery reconcile group list: %v", err)
		return
	}
	for _, id := range deliveryRuns {
		if err := ts.store.ReconcileDeliveryRun(ctx, runengine.RunID(id)); err != nil {
			log.Printf("task delivery reconcile group %s: %v", id, err)
		}
	}
}

// GroupToolNames 取一个编排组执行者用过的工具名（doc/75 §7.1 的决策输入之一）：
// runlog 的 tool_call 文本是「工具名({参数})」，只取 root 行的前缀、去重、封顶。
// 拿不到名字的行（空文本）不计；读失败只让调用方决定要不要当错误——这里是查询错误原样返回。
func GroupToolNames(tx *gorm.DB, orchID string) ([]string, error) {
	var names []string
	err := tx.Raw(`
SELECT DISTINCT btrim(split_part(e.text, '(', 1)) AS name
  FROM agent_tasks t
  JOIN runs r ON r.session_id = t.execution_session_id
  JOIN runlog_entries e ON e.run_id = r.id AND e.role = 'tool_call' AND e.agent IS NULL
 WHERE t.orchestration_id = ? AND btrim(e.text) <> ''
 ORDER BY name LIMIT 40`, orchID).Scan(&names).Error
	return names, err
}


// EndRunErrorOnly 把一场 run 收成 error（协调 run 装配失败专用）：不动 mh / runlog / 账本——
// 没有产出可定稿，只翻状态、清租约。返回 ok = 这次翻赢了（false = 已被收走）。
func (s *Store) EndRunErrorOnly(ctx context.Context, sessionID runengine.SessionID, runID runengine.RunID) (int64, bool, error) {
	res := s.db.WithContext(ctx).Exec(
		`UPDATE runs SET status = 'error', finished_at = now(), lease_until = NULL
		 WHERE id = ? AND session_id = ? AND status = 'running'`, runID, sessionID)
	if res.Error != nil {
		return 0, false, res.Error
	}
	if res.RowsAffected == 0 {
		return 0, false, nil
	}
	// terminal 帧给轮询的客户端；Redis 败不影响 PG 终态（runlive 走 TTL 收敛）。
	if tj, err := json.Marshal(runengine.Frame{Kind: "terminal", Status: "error"}); err == nil {
		if _, ferr := s.core.RunliveFinish(ctx, runID, string(tj)); ferr != nil {
			log.Printf("delivery runlive finish %s: %v", runID, ferr)
		}
	}
	return 0, true, nil
}
