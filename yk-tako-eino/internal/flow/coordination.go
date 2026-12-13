package flow

// coordination.go — flow 协调通知的事务内装配（拆包第 1 拆从 runengine 的
// agent_task_delivery.go 迁入）：函数体与 SQL 逐字未动，只是住到 flow 包；
// core 的调度/恢复路径经注入钩子（AttachFlowCoordination）调用。

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"gorm.io/gorm"

	"yk-tako-eino/internal/runengine"
)

// CreateCoordinationAttempt 是初次认领与人工重试共用的事务内创建函数（doc/73 §6.1）：
// 调用方已锁通知行与组行、并完成了各自的准入判定；这里只做「创建一次处理尝试」的机械动作——
// run（epoch=1、现有租约）→ mh 首条 → internal runlog user 行 → attempts 行 → 通知翻 claimed /
// 改写当前 claim → 整组交付翻 delivering / 改写 delivery_run_id → Redis runlive。
// 任何一步失败整笔回滚（含 Redis），不会留下「已认领但永远没有 run」的通知。
//
// bash_job_finished 没有组（doc/82 §5）：租户/项目从 job 读（o 是零值，不写 agent_orchestrations
// 交付列）。
func (s *Store) CreateCoordinationAttempt(ctx context.Context, tx *gorm.DB, n *runengine.AgentNotification, o *runengine.AgentOrchestration,
	rp runengine.CoordinationRecovery, input string) (*runengine.CoordLaunch, error) {
	runID, err := runengine.NewRunID()
	if err != nil {
		return nil, err
	}
	msgID, err := runengine.NewRowID("msg_")
	if err != nil {
		return nil, err
	}
	logID, err := runengine.NewRowID("rl_")
	if err != nil {
		return nil, err
	}
	attemptID, err := runengine.NewRowID("ana_")
	if err != nil {
		return nil, err
	}
	if rp.Attempt < 1 {
		rp.Attempt = 1
	}
	// 租户/项目：编排通知取组；bash 通知取 job；flow 通知取 flow_runs（施工包 §12.1）。
	tenantID := o.TenantID
	workspaceID := o.WorkspaceID
	// flowForRef：flow 通知当前行，file_ref 日志行（doc/89 §2.3）从这里取发布状态与路径。
	var flowForRef *FlowRun
	if n.Kind == runengine.NotifKindBashJobFinished {
		j, err := runengine.NotificationJob(tx, *n)
		if err != nil {
			return nil, err
		}
		tenantID = j.TenantID
		workspaceID = j.WorkspaceID
	}
	if n.Kind == runengine.NotifKindFlowFinished {
		var f FlowRun
		if n.FlowID != nil && *n.FlowID != "" {
			if err := tx.Where("id = ?", *n.FlowID).Take(&f).Error; err != nil {
				return nil, err
			}
		} else if strings.HasPrefix(n.DedupKey, runengine.NotifKindFlowFinished+":") {
			if err := tx.Where("id = ?", strings.TrimPrefix(n.DedupKey, runengine.NotifKindFlowFinished+":")).Take(&f).Error; err != nil {
				return nil, err
			}
		} else {
			return nil, errFlowNotFound
		}
		tenantID = f.TenantID
		workspaceID = f.WorkspaceID
		flowForRef = &f
	}
	if err := tx.Exec(`
INSERT INTO runs (id, session_id, status, lease_epoch, lease_until, workspace_id, created_at)
 VALUES (?, ?, 'running', 1, now() + make_interval(secs => ?), ?, now())`,
		runID, n.ReceiverSessionID, s.core.LeaseTTL().Seconds(), workspaceID).Error; err != nil {
		return nil, err
	}
	if err := tx.Exec(`
INSERT INTO run_model_messages (id, session_id, run_id, seq, role, text, compacted, created_at)
 VALUES (?, ?, ?, 1, 'user', ?, false, now())`,
		msgID, n.ReceiverSessionID, runID, input).Error; err != nil {
		return nil, err
	}
	// internal=true 的 runlog user 行（doc/70 §9.2）：程序写进来的协调输入不是用户说的话，
	// 页面不渲染；用户只看到 mAgent 的交付回答。
	if err := tx.Exec(`
INSERT INTO runlog_entries (id, session_id, seq, run_id, role, message_id, text, internal, created_at)
 VALUES (?, ?, (SELECT COALESCE(MAX(seq), 0) + 1 FROM runlog_entries WHERE session_id = ?),
         ?, 'user', ?, ?, true, now())`,
		logID, n.ReceiverSessionID, n.ReceiverSessionID, runID, msgID, input).Error; err != nil {
		return nil, err
	}
	// flow_finished 交付追加 file_ref 行（doc/89 §2.3）：runlog 是会话结构化内容的唯一
	// 持久载体（帧只进 runlive、收口 300s TTL），实时与历史回放读同一行。已发布写
	// {path,title}（逻辑路径，可点开 md 预览）；未发布（发布仍 pending/blocked 的罕见
	// 竞态）写 {"status":"pending"}，前端不渲染文件行，卡片与详情随 flows_changed 补上。
	if n.Kind == runengine.NotifKindFlowFinished && flowForRef != nil {
		refLogID, err := runengine.NewRowID("rl_")
		if err != nil {
			return nil, err
		}
		var refText string
		if flowForRef.ResultPublishStatus == flowPublishPublished && flowForRef.ResultPath != "" {
			b, err := json.Marshal(fileRefLogText{Path: flowForRef.ResultPath, Title: flowResultTitle(flowForRef.Goal)})
			if err != nil {
				return nil, err
			}
			refText = string(b)
		} else {
			refText = `{"status":"pending"}`
		}
		if err := tx.Exec(`
INSERT INTO runlog_entries (id, session_id, seq, run_id, role, text, internal, created_at)
 VALUES (?, ?, (SELECT COALESCE(MAX(seq), 0) + 1 FROM runlog_entries WHERE session_id = ?),
         ?, 'file_ref', ?, false, now())`,
			refLogID, n.ReceiverSessionID, n.ReceiverSessionID, runID, refText).Error; err != nil {
			return nil, err
		}
	}
	// 每次创建 run 都记一行 attempts：run_id 唯一，双击／双副本的败者在这里或前面的行锁上退出。
	if err := tx.Exec(`
INSERT INTO agent_notification_attempts (id, tenant_id, notification_id, attempt, run_id, created_at)
 VALUES (?, ?, ?, ?, ?, now())`,
		attemptID, tenantID, n.ID, rp.Attempt, runID).Error; err != nil {
		return nil, err
	}
	if err := tx.Exec(`
UPDATE agent_notifications
   SET status = ?, claim_run_id = ?, claimed_at = now(), failed_at = NULL,
       consume_error_code = '', updated_at = now()
 WHERE id = ?`, runengine.NotifStatusClaimed, runID, n.ID).Error; err != nil {
		return nil, err
	}
	if n.Kind == runengine.NotifKindOrchFinished {
		if err := tx.Exec(`
UPDATE agent_orchestrations
   SET delivery_status = ?, delivery_run_id = ?, delivery_error_code = '', updated_at = now()
 WHERE id = ?`, runengine.DeliveryStatusDelivering, runID, o.ID).Error; err != nil {
			return nil, err
		}
	}
	var sess struct {
		UserID  string `gorm:"column:user_id"`
		AgentID string `gorm:"column:agent_id"`
	}
	if err := tx.Raw(`SELECT user_id, COALESCE(agent_id, '') AS agent_id FROM sessions WHERE id = ?`,
		n.ReceiverSessionID).Scan(&sess).Error; err != nil {
		return nil, err
	}
	if sess.UserID == "" {
		return nil, fmt.Errorf("delivery %s: 来源会话缺失", n.ID)
	}
	start, err := json.Marshal(runengine.Frame{Kind: "start"})
	if err != nil {
		return nil, err
	}
	if err := s.core.RunliveStart(ctx, runID, 1, string(start)); err != nil {
		return nil, err
	}
	return &runengine.CoordLaunch{
		NotificationID: n.ID, Kind: n.Kind, OrchID: o.ID, TaskID: n.TaskID,
		SessionID: n.ReceiverSessionID, RunID: runID,
		TenantID: tenantID, UserID: sess.UserID, AgentID: sess.AgentID,
		Attempt: rp.Attempt,
	}, nil
}

// buildCoordinationInput 在认领事务的锁内拼协调 run 的首条输入（doc/70 §9.2；恢复参数见 doc/73 §6.2；
// 决策输入见 doc/75 §7.1）：通知 kind + 原始 goal + 相关 Task／组状态、机器错误、结果摘要、
// 结果版本与产物路径、原组已用工具名、handoff 链与 replanDepth + 执行约定
// （检查这些持久事实并向用户解释／交付；不要宣称未发生的停止、恢复或外部回滚）。
// 人工新尝试（rp.Attempt>1）先声明「这是第几次处理、上次怎样结束、上次已可见的正文是什么」——
// 只作为参考写进输入，不复制成新的 assistant 行。
func (s *Store) BuildCoordinationInput(ctx context.Context, tx *gorm.DB, n runengine.AgentNotification, o runengine.AgentOrchestration, rp runengine.CoordinationRecovery) (string, error) {
	var t runengine.AgentTask
	if n.TaskID != "" {
		if err := tx.Where("id = ?", n.TaskID).Take(&t).Error; err != nil {
			return "", err
		}
	}
	var final runengine.AgentTask
	if n.Kind == runengine.NotifKindOrchFinished && o.FinalTaskID != "" {
		if err := tx.Where("id = ?", o.FinalTaskID).Take(&final).Error; err != nil {
			return "", err
		}
	}
	head := fmt.Sprintf("【协调通知】%s\n", n.Kind)
	if n.Kind != runengine.NotifKindBashJobFinished && n.Kind != runengine.NotifKindFlowFinished {
		head += fmt.Sprintf("编排目标：%s\n", o.Goal)
	}
	if rp.Attempt > 1 {
		head += fmt.Sprintf("这是通知 %s 的第 %d 次人工处理。上一次 run %s 以 %s 结束，机器原因 = %s。\n",
			n.ID, rp.Attempt, rp.PreviousRunID, rp.PreviousTerminalStatus, n.ConsumeErrorCode)
		if txt := strings.TrimSpace(rp.PreviousRootAssistant); txt != "" {
			head += "上一次已保存的用户可见正文（仅作参考，不要原样重发）：\n" +
				runengine.TruncatePlain(txt, 2000) + "\n"
		}
		head += "请核对当前持久结果，补完尚未完成的说明；不要宣称重跑了 Task，不要重复已完成的副作用。\n"
	}
	const contract = "请检查以上持久事实并向用户解释／交付；不要宣称未发生的停止、恢复或外部回滚。"
	switch n.Kind {
	case runengine.NotifKindFlowFinished:
		// Flow 终态交付（施工包 §12.1）：输入带 flowId、目标、真实终态、最终结果或错误；
		// 明确禁止重新执行 Flow 或创建 Task/DAG/Flow。结果定位读当前 flow_runs（不用快照冒充状态）。
		var f FlowRun
		if n.FlowID != nil && *n.FlowID != "" {
			if err := tx.Where("id = ?", *n.FlowID).Take(&f).Error; err != nil {
				return "", err
			}
		} else if strings.HasPrefix(n.DedupKey, runengine.NotifKindFlowFinished+":") {
			// 升级窗口的兜底：旧列没有 flow_id，从去重键（flow_finished:<flowId>）找回。
			fid := strings.TrimPrefix(n.DedupKey, runengine.NotifKindFlowFinished+":")
			if err := tx.Where("id = ?", fid).Take(&f).Error; err != nil {
				return "", err
			}
		} else {
			return "", errFlowNotFound
		}
		body := fmt.Sprintf("后台 Dynamic Workflow（Flow）%s 已结束：终态 = %s。目标：%s。",
			f.ID, f.Status, f.Goal)
		if f.FinalResult != nil {
			summary := runengine.TruncatePlain(*f.FinalResult, 2000)
			body += "\n最终结果（JSON 原文，只作说明用）：\n" + summary
			// doc/89 §2.3：节选帽保留，但旁边给全文入口——已发布指向 content/ 文件，
			// 未发布（pending/blocked，罕见竞态）声明以详情页为准。
			if f.ResultPublishStatus == flowPublishPublished && f.ResultPath != "" {
				body += fmt.Sprintf("\n完整结果已发布到项目文件 `%s`，向用户交付时引用该文件；"+
					"节选可能被截断，不要编造节选之外的结论，以文件与详情页为准。", f.ResultPath)
			} else {
				body += "\n完整结果以 Flow 详情页的结果为准；节选可能被截断，不要编造节选之外的结论。"
			}
		}
		if f.ErrorCode != "" {
			body += fmt.Sprintf("\n机器原因 = %s，说明 = %s。", f.ErrorCode, f.ErrorMessage)
		}
		body += "\n这是后台 Flow 的终态通知，不是新的工作指令：不要重新执行这个 Flow，" +
			"不要创建 Task/DAG/Flow 来重做它，只要向用户说明结果。"
		return head + body + "\n" + contract, nil
	case runengine.NotifKindBashJobFinished:
		// 后台命令终态（doc/82 §6.5）：正文 = job id、终态、退出码、命令原文、两个输出路径。
		// 模型不执行正文句子，只据此向用户说明这条命令的结果（它没有 bash／写盘工具面）。
		j, err := runengine.NotificationJob(tx, n)
		if err != nil {
			return "", err
		}
		body := fmt.Sprintf("后台命令 %s 已到终态：%s。", j.ID, j.Status)
		if j.ExitCode != nil {
			body += fmt.Sprintf("退出码 = %d。", *j.ExitCode)
		} else {
			body += "退出码：无（被停止或进程被信号结束，没有有意义的退出码）。"
		}
		body += fmt.Sprintf("\n命令原文：%s", j.Command)
		body += fmt.Sprintf("\n完整输出落盘的逻辑相对路径：\n- stdout：%s\n- stderr：%s",
			j.StdoutRelPath, j.StderrRelPath)
		if j.Status == runengine.JobStatusStopped {
			body += "\n这条命令是收到停止请求后结束的，结果不代表成功。"
		} else if j.Status == runengine.JobStatusInterrupted {
			body += "\n这条命令的执行者失去联系（进程崩溃或机器重启，租约已过期），不会自动重跑。"
		}
		return head + body + "\n" + contract, nil
	case runengine.NotifKindTaskFailed:
		body := fmt.Sprintf("任务 %s（taskId %s）执行失败：机器原因 = %s",
			t.TaskKey, t.ID, t.ErrorCode)
		if t.ErrorMessage != "" {
			body += "，说明 = " + t.ErrorMessage
		}
		if t.ResultRevision > 0 {
			body += fmt.Sprintf("\n它留有第 %d 版部分结果，可在项目文件里核对。", t.ResultRevision)
		}
		return head + body + "\n" + contract, nil
	case runengine.NotifKindTaskInterrupted:
		body := fmt.Sprintf("任务 %s（taskId %s）的执行者失去联系（进程崩溃或机器重启，租约已过期）。"+
			"任务状态仍按执行中记录，恢复需要用户显式发起，不会自动重放。", t.TaskKey, t.ID)
		return head + body + "\n" + contract, nil
	case runengine.NotifKindPlanReviewRequired:
		// 复核输入 = 当前图 + 版本 + 触发 Task 的结果引用 + 原组已用工具 + 重规划链 +
		// 必须做决定的约定（施工包 §6.3 / doc/75 §7.1）。不复制执行历史：要核对结果就读项目
		// 文件、查历史或直接读结果目录。
		body := fmt.Sprintf("计划暂停等待复核：组已停止领取新 Task（运行中的继续跑完），计划版本 = %d。\n"+
			"触发：任务 %s（taskId %s）第 %d 版结果已保存。", o.PlanRevision, t.TaskKey, t.ID, t.ResultRevision)
		if o.FinalTaskID != "" {
			var final runengine.AgentTask
			if err := tx.Where("id = ?", o.FinalTaskID).Take(&final).Error; err != nil {
				return "", err
			}
			body += fmt.Sprintf("\n最终交付：%s（taskId %s），尚未开始 = %v。", final.TaskKey, final.ID, final.StartedAt == nil)
		}
		var tasks []runengine.AgentTask
		if err := tx.Where("orchestration_id = ?", o.ID).Order("task_key").Find(&tasks).Error; err != nil {
			return "", err
		}
		if len(tasks) > 0 {
			body += "\n当前图："
			for _, x := range tasks {
				body += fmt.Sprintf("\n- %s [%s] %s（taskId %s）：%s", x.TaskKey, x.Status, x.AgentName,
					x.ID, runengine.TruncatePlain(x.Content, 80))
				if x.ErrorCode != "" {
					body += fmt.Sprintf("；失败原因 %s：%s", x.ErrorCode, runengine.TruncatePlain(x.ErrorMessage, 200))
				}
				if r := runengine.ParseTaskResult(x.Result); r != nil && x.ResultRevision > 0 {
					line := fmt.Sprintf("；第 %d 版结果", x.ResultRevision)
					if sum := strings.TrimSpace(r.Summary); sum != "" {
						line += "：" + runengine.TruncatePlain(sum, 300)
					}
					for _, a := range r.Artifacts {
						line += fmt.Sprintf("\n    产物 %s（%s）", a.Path, a.Kind)
					}
					body += line
				}
			}
		}
		var links []runengine.AgentTaskLink
		if err := tx.Where("orchestration_id = ?", o.ID).Find(&links).Error; err != nil {
			return "", err
		}
		if len(links) > 0 {
			byID := make(map[string]string, len(tasks))
			for _, x := range tasks {
				byID[x.ID] = x.TaskKey
			}
			body += "\n依赖边："
			for _, l := range links {
				body += fmt.Sprintf("\n- %s -> %s", byID[l.ParentTaskID], byID[l.ChildTaskID])
			}
		}
		if names, err := runengine.GroupToolNames(tx, o.ID); err != nil {
			return "", err
		} else if len(names) > 0 {
			body += "\n原组执行者已用过的工具：" + strings.Join(names, "、") +
				"（判断「不得重放的动作」时参考：这些工具可能已产生外部副作用）"
		}
		// 重规划链：本组已是第几代、前代是谁。候选复用条目只能用这些组里的成功结果。
		if chain, err := s.core.Orch().ReplanChain(ctx, o); err != nil {
			return "", err
		} else if len(chain) > 1 {
			ids := make([]string, 0, len(chain)-1)
			for _, g := range chain[1:] {
				ids = append(ids, g.ID)
			}
			body += fmt.Sprintf("\n本次是第 %d 层继任组，前代依次为：%s。复用条目只能取自这条链上已成功的结果。",
				len(chain)-1, strings.Join(ids, " → "))
		}
		const reviewContract = "你必须现在做决定，先判断目标本身是否仍然可行：\n" +
			"1. 可行（feasible）：原图仍适合 → 调用 continue_orchestration 按原图继续；只是局部要调整 → 调用 revise_orchestration 改图后继续；" +
			"原计划整体走不通、需要换一条路径 → 调用 create_successor_orchestration 建继任组（目标不变、计划换一套，必须给可行性证据、复用仍有效的结果、声明不得重放的动作）。\n" +
			"2. 不可行（infeasible）：用证据向用户说明目标为什么达不成，不调用任何创建／继续工具。\n" +
			"3. 没把握（uncertain）：先读项目文件、查历史或换个办法调查；仍不确定就向用户说明现状与待定问题，不创建继任组。\n" +
			"4. 先分清执行故障与方案失效：单次模型／工具瞬断、限流、网络错误属于执行故障，先考虑恢复或重试同一计划，不要据此重规划；" +
			"只有计划本身不可行时才改图或换继任组。\n" +
			"5. 同组修订（revise_orchestration）与继任组的区别：图还能改、已开始节点仍有效 → 修订；目标没变但路径整体失效、需要全新 DAG → 继任。\n" +
			"先读项目文件核对结果再决定；不要询问用户以外的方式把本场挂起，不要宣称尚未发生的执行。"
		return head + body + "\n" + reviewContract, nil
	case runengine.NotifKindOrchFinished:
		body := fmt.Sprintf("整组已收口，最终状态 = %s。", o.Status)
		if o.Status == runengine.OrchStatusSucceeded && final.ID != "" {
			body += fmt.Sprintf("\n最终交付：任务 %s（taskId %s），结果版本 %d。", final.TaskKey, final.ID, final.ResultRevision)
			if r := runengine.ParseTaskResult(final.Result); r != nil {
				if r.Summary != "" {
					body += "\n结果摘要：" + r.Summary
				}
				if len(r.Artifacts) > 0 {
					body += "\n产物："
					for _, a := range r.Artifacts {
						body += fmt.Sprintf("\n- %s（%s）", a.Path, a.Kind)
					}
				}
			}
		} else if final.ID != "" {
			body += fmt.Sprintf("\n最终任务 %s（taskId %s）的终态是 %s：机器原因 = %s。",
				final.TaskKey, final.ID, final.Status, final.ErrorCode)
		}
		return head + body + "\n" + contract, nil
	default:
		return "", fmt.Errorf("delivery %s: 未知通知类型 %q", n.ID, n.Kind)
	}
}
