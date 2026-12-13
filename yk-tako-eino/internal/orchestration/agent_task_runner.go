// 本文件是持久 Task 的执行装配、启动与恢复（方案真源 = doc/70 §6.2/§6.3/§7.2/§10.1/§10.3；施工包 §6.2/§6.3/§10.1）。
//
// 与普通聊天的分工：领取（铸 session/run/首条输入）在 agent_task_scheduler.go 的领取事务里；
// 这里只做提交之后的事——装配执行者 profile、启动 Worker.Run、装配失败把 run 收成 error 并把
// Task 落 failed/assembly_failed。resume 两个入口（POST /api/tasks/:id/resume 与普通 run 的
// /api/runs/:runId/resume 撞上执行 session）都复用 ClaimResume → 账本重放 → Redis seed 的
// 现有链条，只把装配口换成执行者（旧 worker 醒来后不得换回管理员身份）。
package orchestration

import "yk-tako-eino/internal/runengine"

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

// taskExecutorPrompt 拼在执行者规格正文之后（doc/70 §7.1）：交付契约写在 system 指令里，
// 与首条输入末尾的执行约定（buildTaskFirstInput）互为冗余，一条丢了另一条还在。
const taskExecutorPrompt = `你是一场持久任务的执行者：你的首条输入里有目标、上游结果与执行约定。
完成约定的工作、把产物写进项目根之后，调用 submit_task_result 提交交接摘要，然后结束本轮。
不要把工具回执当作已经成功交付：结果由程序对账裁决，成功与否以任务状态为准。`

// agentTaskNoTools 是执行者基座里不给的工具名（doc/70 §6.3「不获得超出规格的工具」）：
//   - delegate_task / create_orchestration／create_successor_orchestration：Task 执行者不得再
//     创建异步编排或继任组（§6.3 第 2 条，doc/75 §4.4 重规划归来源会话）；
//   - enter_plan_mode / submit_plan：计划审批是**来源会话**的事，执行者没有本人在场；
//   - revise_orchestration / continue_orchestration：改图与放行归计划复核 run，执行者不得变更计划；
//   - wait_task：按任务号等待是**来源会话**的能力（doc/82 §4-10）——执行者没有本会话的其它 Task
//     可等，它的「等结果」是同步子代理。执行者统一从这张表过滤。
//
// ask_user 不再排除（doc/72 §7.1）：Task 执行者可以提问，问题带 expires_at，由任务页
// 转给来源会话的人回答；超时由调度器收口为 failed/input_timeout。
var agentTaskNoTools = map[string]bool{
	"delegate_task": true, "create_orchestration": true, "create_successor_orchestration": true,
	"enter_plan_mode": true, "submit_plan": true,
	"revise_orchestration": true, "continue_orchestration": true,
	"wait_task": true,
}



// agentTaskRow 按 id 读 Task 与它的组（内部路径：领取/恢复前刚做过可见性判定，这里不再 JOIN 权限）。
func (s *Store) agentTaskRow(ctx context.Context, taskID string) (runengine.AgentTask, runengine.AgentOrchestration, error) {
	var t runengine.AgentTask
	if err := s.db.WithContext(ctx).Where("id = ?", taskID).Take(&t).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return runengine.AgentTask{}, runengine.AgentOrchestration{}, runengine.ErrAgentTaskNotFound
		}
		return runengine.AgentTask{}, runengine.AgentOrchestration{}, err
	}
	var o runengine.AgentOrchestration
	if err := s.db.WithContext(ctx).Where("id = ?", t.OrchestrationID).Take(&o).Error; err != nil {
		return runengine.AgentTask{}, runengine.AgentOrchestration{}, err
	}
	return t, o, nil
}

// agentTaskByExecutionSession 执行 session 反查 Task（普通 run resume 撞上执行 session 时用）。
// kind=agent_task 的会话与 Task 行同事务出生，理论上恒有；查不到 = 数据被动过，按没有处理。
func (s *Store) agentTaskByExecutionSession(ctx context.Context, sessID runengine.SessionID) (runengine.AgentTask, bool, error) {
	var t runengine.AgentTask
	err := s.db.WithContext(ctx).Where("execution_session_id = ?", sessID).Take(&t).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return runengine.AgentTask{}, false, nil
	}
	if err != nil {
		return runengine.AgentTask{}, false, err
	}
	return t, true, nil
}


// 全程条件更新：run 已被停止 / Task 已被对账收走时各步自然空转，不复活任何终态。
func (s *Store) FailClaimedTaskRun(ctx context.Context, runID runengine.RunID, message string) error {
	var taskID, tenantID string
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Exec(
			`UPDATE runs SET status = 'error', finished_at = now(), lease_until = NULL
			 WHERE id = ? AND status = 'running'`, runID).Error; err != nil {
			return err
		}
		var row struct {
			TaskID   string `gorm:"column:task_id"`
			TenantID string `gorm:"column:tenant_id"`
			OrchID   string `gorm:"column:orchestration_id"`
			Receiver string `gorm:"column:source_session_id"`
			Epoch    int64  `gorm:"column:lease_epoch"`
		}
		if err := tx.Raw(`
SELECT t.id AS task_id, t.tenant_id, t.orchestration_id, o.source_session_id, r.lease_epoch
  FROM agent_tasks t
  JOIN agent_orchestrations o ON o.id = t.orchestration_id
  JOIN runs r ON r.id = t.current_run_id
 WHERE t.current_run_id = ?`, runID).Scan(&row).Error; err != nil {
			return err
		}
		if row.TaskID == "" {
			return nil // 不是 Task 的 run：与 ReconcileRun 同一条边界
		}
		r := tx.Model(&runengine.AgentTask{}).
			Where("id = ? AND status = ?", row.TaskID, agentTaskStatusRunning).
			Updates(map[string]any{
				"status": agentTaskStatusFailed, "error_code": taskErrAssemblyFailed,
				"error_message": message, "finished_at": runengine.NowUTC(),
			})
		if r.Error != nil {
			return r.Error
		}
		if r.RowsAffected == 0 {
			return nil // Task 已被对账 / 停止收走：幂等
		}
		taskID, tenantID = row.TaskID, row.TenantID
		return s.insertNotificationTx(tx, runengine.AgentNotification{
			TenantID: row.TenantID, OrchestrationID: row.OrchID, TaskID: row.TaskID,
			ReceiverSessionID: runengine.SessionID(row.Receiver), Kind: runengine.NotifKindTaskFailed,
			DedupKey:  fmt.Sprintf("%s:%s:%s:%d", runengine.NotifKindTaskFailed, row.TaskID, runID, row.Epoch),
			ErrorCode: taskErrAssemblyFailed, Status: notifStatusPending,
		})
	})
	if err != nil {
		return err
	}
	if taskID != "" {
		s.core.PublishEvent(ctx, tenantID, runengine.EventAgentTasksChanged, taskID)
		s.core.PublishTaskWake(ctx, tenantID, "task_failed", taskID)
	}
	return nil
}

// launchTaskRun 启动一场刚领取的执行（§6.2 第 5 步）：准备工作现场（isolated）→ 装配执行者
// → 失败收尾（FailClaimedTaskRun + terminal 帧给轮询的客户端）→ 成功则 go Worker.Run。
// 装配口为 nil（单测）时只记日志：run 行留给显式续跑或死行清扫，这是测试模式的已知边界。
func (ts *TaskScheduler) launchTaskRun(ctx context.Context, c runengine.AgentTaskClaim) {
	if ts.assembleTask == nil {
		log.Printf("task runner %s: 没有装配口（测试模式），run %s 留待显式接管", c.TaskID, c.RunID)
		return
	}
	bg := withAgentTaskRunBox(runengine.LaunchContext(ctx),
		&agentTaskRunBox{TaskID: c.TaskID, OrchestrationID: c.OrchestrationID, SourceRunID: c.SourceRunID,
			InputTimeout: ts.inputTimeout})
	p := runengine.Principal{UserID: c.UserID, TenantID: c.TenantID, Role: "member"}
	bg = runengine.WithPrincipal(bg, p)
	// doc/74／doc/76：先备工作现场（幂等；shared 为 work/shared，isolated 为 work/<taskId>），
	// 失败与装配失败同一条收尾链——不能留下 running 但永远没有 worker 的行。
	work, providerKind, werr := ts.store.prepareTaskWork(bg, c.TaskID)
	if werr != nil {
		log.Printf("task runner %s: 工作区准备失败: %v", c.TaskID, werr)
		ts.failTaskLaunch(bg, c, "工作区准备失败，无法建立隔离工作现场")
		return
	}
	prof, aerr := ts.assembleTask(bg, p, c.TaskID)
	if aerr != nil {
		log.Printf("task runner %s: 装配失败 (%s): %v", c.TaskID, aerr.Message, aerr.Err)
		ts.failTaskLaunch(bg, c, aerr.Message)
		return
	}
	if work.Root != "" {
		tb := agentTaskRunBoxFrom(bg)
		tb.WorkRoot = work.Root
		tb.RuntimeRoot = work.RuntimeRoot
		tb.ExtraWriteRoots = work.ExtraWriteRoots
		tb.WorkspaceMode = workspaceModeIsolated
		tb.WorkspaceProvider = providerKind
		tb.ConflictCount = work.Conflicts
		if work.PromptOverlay != "" {
			prof.Instruction += "\n\n" + work.PromptOverlay
		}
	}
	log.Printf("task runner: launching task %s (key %s) as run %s", c.TaskID, c.TaskKey, c.RunID)
	go ts.launcher.Run(runengine.WithRunProfile(bg, prof), c.SessionID, c.RunID, c.Epoch)
}

// failTaskLaunch 是领取后启动失败的统一收尾：run 翻 error + Task failed/assembly_failed +
// terminal 帧（runlive 写失败走 TTL 收敛）。准备失败与装配失败共用，不另造错误码。
func (ts *TaskScheduler) failTaskLaunch(bg context.Context, c runengine.AgentTaskClaim, message string) {
	finCtx := context.WithoutCancel(bg)
	if err := ts.store.FailClaimedTaskRun(finCtx, c.RunID, message); err != nil {
		log.Printf("task runner %s: 启动失败收尾也失败: %v", c.TaskID, err)
		return
	}
	if tj, jerr := json.Marshal(runengine.Frame{Kind: "terminal", Status: "error"}); jerr == nil {
		if _, ferr := ts.store.core.RunliveFinish(finCtx, c.RunID, string(tj)); ferr != nil {
			log.Printf("task runner %s: terminal 帧写入失败（runlive 走 TTL 收敛）: %v", c.RunID, ferr)
		}
	}
}

// resumeAgentTask 是 POST /api/tasks/:id/resume（doc/70 §10.1；施工包 §10.1）：
//
//	202 {"code":0,"message":"","data":{"taskId":"at_…","runId":"r_…","status":"running","resumeCount":1}}
//	404 117001；409 117103 现在不能恢复（已终态 / 有活执行者 / 次数耗尽同归此码）
//
// 复用 ClaimResume（接管 CAS：epoch+1 + 续租约）→ 账本重放 → Redis seed 的现有链条；
// 装配口换成执行者。任何 claim 之后的失败都 AbandonClaim：租约改到过期，下一发立刻可接。
func (orch *Orchestration) resumeAgentTask(c *gin.Context) {
	ctx := c.Request.Context()
	p, ok := runengine.PrincipalFrom(c)
	if !ok {
		runengine.WriteEnvelope(c, http.StatusUnauthorized, runengine.CodeMissingToken, "请先登录", nil)
		return
	}
	view, err := orch.os.GetAgentTask(ctx, p, c.Param("id"))
	if err != nil {
		if taskStoreErr(c, err) {
			return
		}
		runengine.InternalError(c, err)
		return
	}
	if view.CurrentRunID == "" {
		runengine.WriteEnvelope(c, http.StatusConflict, runengine.CodeTaskNotResumable, "这件任务还没有执行记录，不能恢复", nil)
		return
	}
	// 已到期的提问先收口（doc/72 §7.3）：收口后 Task 是 failed/input_timeout，resume 不能复活它。
	if expired, xerr := orch.os.expireTaskInputsForTask(ctx, view.TaskID); xerr != nil {
		runengine.InternalError(c, xerr)
		return
	} else if expired {
		if _, _, serr := orch.core.StopRun(ctx, runengine.RunID(view.CurrentRunID)); serr != nil {
			log.Printf("task resume timeout stop %s: %v", view.CurrentRunID, serr)
		}
		orch.core.PublishEvent(ctx, p.TenantID, runengine.EventAgentTasksChanged, view.TaskID)
		orch.core.PublishTaskWake(ctx, p.TenantID, "task_timeout", view.TaskID)
		runengine.WriteEnvelope(c, http.StatusConflict, runengine.CodeTaskNotResumable, "这件任务现在不能恢复", nil)
		return
	}
	runID := runengine.RunID(view.CurrentRunID)
	claim, err := orch.core.ClaimResume(ctx, runID, orch.resumeMax)
	switch {
	case errors.Is(err, runengine.ErrRunNotFound), errors.Is(err, runengine.ErrNotResumable), errors.Is(err, runengine.ErrResumeExhausted):
		runengine.WriteEnvelope(c, http.StatusConflict, runengine.CodeTaskNotResumable, "这件任务现在不能恢复", nil)
		return
	case errors.Is(err, runengine.ErrRunAlive):
		runengine.WriteEnvelope(c, http.StatusConflict, runengine.CodeRunAlive, "这件任务的执行还活着，别抢", nil)
		return
	case err != nil:
		runengine.InternalError(c, err)
		return
	}
	// 挂起中的问/方案行接回现场（doc/47 §3.3）：读失败同样放弃认领。
	questions, err := orch.core.ListQuestions(ctx, runID, "")
	if err != nil {
		_ = orch.core.AbandonClaim(context.WithoutCancel(ctx), runID, claim.Epoch)
		runengine.InternalError(c, err)
		return
	}
	replay, err := runengine.ReplayJournal(runID, claim.Rows, questions)
	if err != nil {
		_ = orch.core.AbandonClaim(context.WithoutCancel(ctx), runID, claim.Epoch)
		runengine.InternalError(c, err)
		return
	}
	frameJSON, err := json.Marshal(runengine.Frame{Kind: "resume", Text: replay.Seed})
	if err != nil {
		_ = orch.core.AbandonClaim(context.WithoutCancel(ctx), runID, claim.Epoch)
		runengine.InternalError(c, err)
		return
	}
	if err := orch.core.SeedResume(ctx, runID, claim.Epoch, string(frameJSON)); err != nil {
		_ = orch.core.AbandonClaim(context.WithoutCancel(ctx), runID, claim.Epoch)
		runengine.InternalError(c, err)
		return
	}
	// doc/74／doc/76：恢复前重绑工作现场（PrepareTask 幂等：已存在直接返回，不重新 merge；
	// shared 现场是整组共用那一棵）。失败放弃认领（租约改到过期，下一发立刻可接），
	// 不把 Task 打成 failed——准备失败可能是暂时的。
	work, providerKind, werr := orch.os.prepareTaskWork(ctx, view.TaskID)
	if werr != nil {
		_ = orch.core.AbandonClaim(context.WithoutCancel(ctx), runID, claim.Epoch)
		runengine.InternalError(c, werr)
		return
	}
	prof, aerr := orch.assembleTask(ctx, p, view.TaskID)
	if aerr != nil {
		_ = orch.core.AbandonClaim(context.WithoutCancel(ctx), runID, claim.Epoch)
		runengine.WriteEnvelope(c, aerr.Status, aerr.Code, aerr.Message, nil)
		return
	}
	bg := withAgentTaskRunBox(runengine.LaunchContext(c.Request.Context()),
		&agentTaskRunBox{TaskID: view.TaskID, OrchestrationID: view.OrchestrationID,
			InputTimeout: orch.taskInputTimeout})
	if work.Root != "" {
		tb := agentTaskRunBoxFrom(bg)
		tb.WorkRoot = work.Root
		tb.RuntimeRoot = work.RuntimeRoot
		tb.ExtraWriteRoots = work.ExtraWriteRoots
		tb.WorkspaceMode = workspaceModeIsolated
		tb.WorkspaceProvider = providerKind
		tb.ConflictCount = work.Conflicts
		if work.PromptOverlay != "" {
			prof.Instruction += "\n\n" + work.PromptOverlay
		}
	}
	bg = runengine.WithPrincipal(bg, p)
	go orch.launcher.RunResume(runengine.WithRunProfile(bg, prof), claim.SessionID, runID, claim.Epoch, replay)
	orch.core.PublishEvent(ctx, p.TenantID, runengine.EventAgentTasksChanged, view.TaskID)
	orch.core.PublishTaskWake(ctx, p.TenantID, "task_resume", view.TaskID)
	runengine.WriteEnvelope(c, http.StatusAccepted, runengine.CodeOK, "", resumeTaskResponse{
		TaskID: view.TaskID,RunID: runID, Status: "running", ResumeCount: int(claim.Epoch - 1),
	})
}

// resumeTaskResponse 别名内核（contract 测试钉字节）。
type resumeTaskResponse = runengine.ResumeTaskResponse
