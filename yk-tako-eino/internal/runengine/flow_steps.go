// flow_steps.go — step 引擎的存储方法（施工包 §8.4/§8.5/§9.1）：
// evaluating 写入、整批接受事务、重放比对、调用创建与结果交付、成功/失败收尾。
package runengine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strings"

	"gorm.io/gorm"
)

// flowStepStateRow 是 flow_steps 的原始行（驱动侧重放比对用）。
type flowStepStateRow struct {
	StepSeq         int64
	Status          string
	AgentOutputJSON string
	AgentInputJSON  *string
	State           *string
	Value           *string
	Error           *string
	PendingCount    *int
}

// flowReplayState 返回 (最大 accepted stepSeq, evaluating 尾行)。尾行全程保留，
// 恢复用它原输入重求并只更新一次为 accepted（施工包 §8.5）。
func (s *Store) flowReplayState(ctx context.Context, flowID string) (int64, *flowStepStateRow, error) {
	var rows []flowStepStateRow
	if err := s.db.WithContext(ctx).Raw(
		`SELECT step_seq, status, agent_output_json, agent_input_json, state, value, error, pending_count
		   FROM flow_steps WHERE flow_id = ? ORDER BY step_seq DESC LIMIT 2`, flowID).Scan(&rows).Error; err != nil {
		return 0, nil, err
	}
	var maxAccepted int64
	var tail *flowStepStateRow
	for _, r := range rows {
		if r.Status == "accepted" && r.StepSeq > maxAccepted {
			maxAccepted = r.StepSeq
		}
		if r.Status == "evaluating" && tail == nil {
			tail = &flowStepStateRow{StepSeq: r.StepSeq, Status: r.Status,
				AgentOutputJSON: r.AgentOutputJSON}
		}
	}
	return maxAccepted, tail, nil
}

// flowStepOutput 读某 accepted step 的 agent_output（重放喂入用）。
func (s *Store) flowStepOutput(ctx context.Context, flowID string, seq int64) (string, error) {
	var rows []flowStepStateRow
	if err := s.db.WithContext(ctx).Raw(
		`SELECT step_seq, status, agent_output_json FROM flow_steps
		  WHERE flow_id = ? AND step_seq = ? AND status = 'accepted'`, flowID, seq).Scan(&rows).Error; err != nil {
		return "", err
	}
	if len(rows) == 0 {
		return "", fmt.Errorf("accepted step %d 不存在", seq)
	}
	return rows[0].AgentOutputJSON, nil
}

// flowStatusOf 读当前存储状态（driver 的控制检查用）。
func (s *Store) flowStatusOf(ctx context.Context, flowID string) (string, error) {
	var rows []FlowRun
	if err := s.db.WithContext(ctx).Raw(
		`SELECT status, driver_lease_until, driver_lease_epoch, last_heartbeat_at FROM flow_runs WHERE id = ?`,
		flowID).Scan(&rows).Error; err != nil {
		return "", err
	}
	if len(rows) == 0 {
		return "", errFlowNotFound
	}
	return flowDerivedStatus(rows[0]), nil
}

// flowNextReadyResult 选下一个待交付结果（施工包 §8.4 第 6 步）：
// ORDER BY finished_at, call_seq LIMIT 1，settled_step_seq 为 NULL。
// 一旦写 evaluating 就固定，崩溃后不得改选另一个就绪结果。
func (s *Store) flowNextReadyResult(ctx context.Context, flowID string) (string, error) {
	var rows []FlowAgentCall
	if err := s.db.WithContext(ctx).Raw(
		`SELECT * FROM flow_agent_calls
		  WHERE flow_id = ? AND status IN ('succeeded','failed') AND settled_step_seq IS NULL
		  ORDER BY finished_at, call_seq LIMIT 1`, flowID).Scan(&rows).Error; err != nil {
		return "", err
	}
	if len(rows) == 0 {
		return "", nil
	}
	out := map[string]any{"callSeq": rows[0].CallSeq}
	ok := rows[0].Status == flowCallSucceeded
	out["ok"] = ok
	if ok {
		out["result"] = jsonRawText(derefStr(rows[0].Result))
	} else {
		out["error"] = map[string]string{"code": rows[0].ErrorCode, "message": rows[0].ErrorMessage}
	}
	b, err := json.Marshal(out)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

func derefStr(p *string) string {
	if p == nil {
		return "null"
	}
	return *p
}

// flowInsertEvaluating 写 evaluating 行（固定 stepSeq 与 agent_output；施工包 §7）。
// 唯一索引 flow_steps_one_evaluating 挡住第二条。
// ON CONFLICT DO NOTHING：崩溃恢复重放 evaluating 尾行时（flow_service.go 的
// resume_tail 分支，用原输入重求），同 (flow_id, step_seq) 的 evaluating 行已存在——
// 「一旦写 evaluating 就固定」（flowNextReadyResult 的约束）要求原行原样复用，
// 重插一条只会撞 flow_steps_pkey。driver 每 Flow 单写者 + seq 单调，正常新步不会撞。
func (s *Store) flowInsertEvaluating(ctx context.Context, flowID string, seq int64, agentOutputJSON string) error {
	return s.db.WithContext(ctx).Exec(
		`INSERT INTO flow_steps (flow_id, step_seq, status, agent_output_json, created_at)
		 VALUES (?, ?, 'evaluating', ?, now())
		 ON CONFLICT (flow_id, step_seq) DO NOTHING`,
		flowID, seq, agentOutputJSON).Error
}

// flowCompareAccepted 重放比对（施工包 §8.5）：结构化深比较 agentInput/state/value/error/
// pendingCount；对象键序与空白不参与，数组顺序、字符串字节、null 与缺失字段区分。
// 历史行、calls、settled_step_seq 与业务事件不变。
func (s *Store) flowCompareAccepted(ctx context.Context, flowID string, seq int64, msg *flowStepMsg) error {
	var rows []flowStepStateRow
	if err := s.db.WithContext(ctx).Raw(
		`SELECT step_seq, status, agent_output_json, agent_input_json, state, value, error, pending_count
		   FROM flow_steps WHERE flow_id = ? AND step_seq = ?`, flowID, seq).Scan(&rows).Error; err != nil {
		return err
	}
	if len(rows) == 0 {
		return fmt.Errorf("step %d 不存在", seq)
	}
	r := rows[0]
	if r.Status != "accepted" {
		return fmt.Errorf("step %d 不是 accepted（=%s）", seq, r.Status)
	}
	var histInput []map[string]any
	if r.AgentInputJSON != nil && *r.AgentInputJSON != "" {
		if err := json.Unmarshal([]byte(*r.AgentInputJSON), &histInput); err != nil {
			return err
		}
	}
	var gotInput []map[string]any
	if len(msg.AgentInput) > 0 {
		if err := json.Unmarshal(msg.AgentInput, &gotInput); err != nil {
			return err
		}
	}
	// 结构化深比较（施工包 §8.5）：键序与空白不参与，数组顺序/字符串字节/null 缺失区分。
	// 两侧都过 json.Marshal（map 键按字典序输出）后逐字节比——具体类型差异
	// （[]map[string]any vs []any 这类）不会再让实现自身的类型开关漏判
	//（2026-11-21 活体实翻：[]map[string]any 绕过 []any 分支导致永远 mismatch）。
	if !flowCanonicalEqual(histInput, gotInput) {
		hb, _ := json.Marshal(histInput)
		gb, _ := json.Marshal(gotInput)
		log.Printf("replay mismatch step %d:\n  hist=%s\n  got =%s", seq, hb, gb)
		return fmt.Errorf("step %d agentInput 不一致", seq)
	}
	histState := derefPtr(r.State)
	if histState != msg.State {
		return fmt.Errorf("step %d state 不一致（hist=%s got=%s）", seq, histState, msg.State)
	}
	histPending := 0
	if r.PendingCount != nil {
		histPending = *r.PendingCount
	}
	if histPending != msg.PendingCount {
		return fmt.Errorf("step %d pendingCount 不一致（hist=%d got=%d）", seq, histPending, msg.PendingCount)
	}
	histValue := derefPtr(r.Value)
	if !flowCanonicalEqual(jsonTextValue(histValue), jsonTextValue(string(msg.Value))) {
		return fmt.Errorf("step %d value 不一致", seq)
	}
	histErr := derefPtr(r.Error)
	if !flowCanonicalEqual(jsonTextValue(histErr), jsonTextValue(flowErrJSON(msg.Error))) {
		return fmt.Errorf("step %d error 不一致", seq)
	}
	return nil
}

func derefPtr(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

// flowCanonicalEqual 把两侧分别解析→规范化→Marshal（键序字典序）→逐字节比。
// 任何一侧解析失败 = 不等（坏 JSON 本身就是 mismatch）。
func flowCanonicalEqual(a, b any) bool {
	ab, aerr := json.Marshal(normalizeForCompare(a))
	if aerr != nil {
		return false
	}
	bb, berr := json.Marshal(normalizeForCompare(b))
	if berr != nil {
		return false
	}
	// Marshal 后的文本再各解析一次并二次 Marshal：消掉 []map[string]any 这类
	// 具体类型差异——Marshal 的输入决定输出的具体形状，重解析统一成 []any/map[string]any。
	var av, bv any
	if err := json.Unmarshal(ab, &av); err != nil {
		return false
	}
	if err := json.Unmarshal(bb, &bv); err != nil {
		return false
	}
	ab2, aerr2 := json.Marshal(normalizeForCompare(av))
	if aerr2 != nil {
		return false
	}
	bb2, berr2 := json.Marshal(normalizeForCompare(bv))
	if berr2 != nil {
		return false
	}
	return string(ab2) == string(bb2)
}

// jsonTextValue 把 JSON 文本转成可比值；空文本 = null。
func jsonTextValue(text string) any {
	if text == "" {
		return nil
	}
	var v any
	if err := json.Unmarshal([]byte(text), &v); err != nil {
		return text // 非法 JSON 按原文比较（不该发生：写入侧已保证）
	}
	return normalizeForCompare(v)
}

func flowErrJSON(e *flowErrorView) string {
	if e == nil {
		return ""
	}
	b, _ := json.Marshal(e)
	return string(b)
}

// normalizeForCompare 把 json.Number 统一成 float64（深度可比）。
func normalizeForCompare(v any) any {
	switch t := v.(type) {
	case json.Number:
		f, _ := t.Float64()
		return f
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, sub := range t {
			out[k] = normalizeForCompare(sub)
		}
		return out
	case []any:
		out := make([]any, len(t))
		for i, sub := range t {
			out[i] = normalizeForCompare(sub)
		}
		return out
	}
	return v
}

// flowReturnAllowed 判定 returned/thrown step 是否可接受（施工包 §8.4）：
// pendingCount=0、未处理 rejection=0、没有该 Flow 子 Agent 的 running/stopping 后台命令。
func (s *Store) flowReturnAllowed(ctx context.Context, flowID string, msg *flowStepMsg) (bool, string, error) {
	if msg.PendingCount != 0 {
		return false, fmt.Sprintf("returned step 仍有 %d 个未收拢的调用（unjoined_calls）", msg.PendingCount), nil
	}
	if msg.UnhandledRejections != 0 {
		return false, fmt.Sprintf("returned step 有 %d 个未处理 rejection", msg.UnhandledRejections), nil
	}
	var jobs int64
	if err := s.db.WithContext(ctx).Raw(`
SELECT COUNT(*) FROM background_jobs j
  JOIN flow_agent_calls c ON c.execution_session_id = j.source_session_id
 WHERE c.flow_id = ? AND j.status IN ('running','stopping','interrupted')`, flowID).Scan(&jobs).Error; err != nil {
		return false, "", err
	}
	if jobs > 0 {
		return false, fmt.Sprintf("仍有 %d 条后台命令未收口", jobs), nil
	}
	return true, "", nil
}

// flowAcceptStep 整批接受事务（施工包 §8.4 第 4-5 步）：driver 校验通过后，
// 单事务 evaluating→accepted + 写新 calls + phase/log 事件 + step_accepted 事件。
// 任一非法整批拒绝。callSeq 不与历史重复、key 非空时唯一、agent 在快照内、
// prompt/options/outputSchema 合法、预算未超。
func (s *Store) flowAcceptStep(ctx context.Context, flowID string, epoch int64, seq int64, agentOutputJSON string, msg *flowStepMsg, ctl *FlowController) error {
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		f, err := lockFlowRowTx(tx, flowID)
		if err != nil {
			return err
		}
		if f.DriverLeaseEpoch != epoch || f.Status != flowStatusRunning {
			return fmt.Errorf("step 接受时 Flow 已不属于本 driver（epoch=%d status=%s）", f.DriverLeaseEpoch, f.Status)
		}
		var inputs []map[string]any
		if len(msg.AgentInput) > 0 {
			if err := json.Unmarshal(msg.AgentInput, &inputs); err != nil {
				return err
			}
		}
		// 预算与词表校验（提前在锁内做完；snapshot 解析一次）。
		var snap map[string]flowAgentSnapshotEntry
		if err := json.Unmarshal([]byte(f.AgentSnapshotJSON), &snap); err != nil {
			return err
		}
		var existingMax int64
		if err := tx.Raw(`SELECT COALESCE(MAX(call_seq), 0) FROM flow_agent_calls WHERE flow_id = ?`,
			flowID).Scan(&existingMax).Error; err != nil {
			return err
		}
		seenKey := map[string]bool{}
		agentInputJSON := string(msg.AgentInput)
		var state, value, errText *string
		st := msg.State
		state = &st
		pending := msg.PendingCount
		if msg.State == "returned" || msg.State == "thrown" {
			v := string(msg.Value)
			e := flowErrJSON(msg.Error)
			if msg.Value != nil {
				value = &v
			}
			if msg.Error != nil {
				errText = &e
			}
		}
		var newCalls []FlowAgentCall
		for _, item := range inputs {
			kind, _ := item["kind"].(string)
			switch kind {
			case "phase":
				name, _ := item["name"].(string)
				if name == "" || len(name) > flowMaxPhaseBytes {
					return fmt.Errorf("phase 名不合法")
				}
				if err := appendFlowEventTx(tx, flowID, flowEventPhase, nil, &seq, name, "{}"); err != nil {
					return err
				}
				if err := tx.Exec(`UPDATE flow_runs SET current_phase = ?, updated_at = now() WHERE id = ?`,
					name, flowID).Error; err != nil {
					return err
				}
				// f 在事务开头读入（锁行时的旧相位）：同批后续 agent 调用的相位快照
				// 必须取本批新相位，否则紧跟 phase() 的调用全部落到上一个相位。
				f.CurrentPhase = name
			case "log":
				text, _ := item["text"].(string)
				if len(text) > flowMaxLogEntryBytes {
					return fmt.Errorf("log 超过 8KiB")
				}
				if err := appendFlowEventTx(tx, flowID, flowEventLog, nil, &seq, text, "{}"); err != nil {
					return err
				}
			case "agent":
				callSeqF, _ := item["callSeq"].(float64)
				callSeq := int64(callSeqF)
				agent, _ := item["agent"].(string)
				prompt, _ := item["prompt"].(string)
				key, _ := item["key"].(string)
				label, _ := item["label"].(string)
				if callSeq <= 0 {
					return fmt.Errorf("callSeq 不合法")
				}
				if callSeq <= existingMax {
					return fmt.Errorf("callSeq %d 与历史重复", callSeq)
				}
				if _, ok := snap[agent]; !ok {
					return fmt.Errorf("agent %q 不在 allowAgents 快照内", agent)
				}
				if len(prompt) > flowMaxPromptBytes {
					return fmt.Errorf("prompt 超过 32KiB")
				}
				if len(key) > flowMaxKeyBytes || len(label) > flowMaxLabelBytes {
					return fmt.Errorf("key/label 超长")
				}
				if key != "" {
					if seenKey[key] {
						return fmt.Errorf("key %q 重复", key)
					}
					seenKey[key] = true
					var dup int64
					if err := tx.Raw(
						`SELECT COUNT(*) FROM flow_agent_calls WHERE flow_id = ? AND node_key = ?`,
						flowID, key).Scan(&dup).Error; err != nil {
						return err
					}
					if dup > 0 {
						return fmt.Errorf("key %q 已存在", key)
					}
				}
				schemaRaw, hasSchema := item["outputSchema"]
				schemaText := ""
				if hasSchema && schemaRaw != nil {
					sb, err := json.Marshal(schemaRaw)
					if err != nil {
						return err
					}
					schemaText = string(sb)
					// outputSchema 在接受时编译；非法 = 本批拒绝（施工包 §10.3）。
					if _, err := compileFlowSchema(schemaText); err != nil {
						return err
					}
				}
				optJSON, _ := json.Marshal(map[string]any{
					"agent": agent, "key": key, "label": label,
					"outputSchema": json.RawMessage(orNull(schemaText)),
				})
				id, err := newFlowCallID()
				if err != nil {
					return err
				}
				nodeKey := &key
				if key == "" {
					nodeKey = nil // 空 key 不参与唯一索引（施工包 §6.4）
				}
				call := FlowAgentCall{
					ID: id, FlowID: flowID, CallSeq: callSeq, NodeKey: nodeKey,
					Phase: f.CurrentPhase, AgentName: agent, Prompt: prompt,
					OptionsJSON: string(optJSON), Status: flowCallQueued,
					CreatedStepSeq: seq,
				}
				if err := tx.Create(&call).Error; err != nil {
					return err
				}
				newCalls = append(newCalls, call)
				if err := appendFlowEventTx(tx, flowID, flowEventAgentRequested, &callSeq, &seq, agent,
					fmt.Sprintf(`{"callId":%q,"prompt":%q}`, id, prompt)); err != nil {
					return err
				}
			default:
				return fmt.Errorf("agentInput 有未知 kind %q", kind)
			}
		}
		// 本步消费的结果（agent_output 携带 callSeq）在同一事务标记 settled_step_seq
		// （施工包 §6.4：终态但未交付给 JS 与已交付不能混淆；重复注入由 runner 拒绝）。
		if out := jsonRawText(agentOutputJSON); out != nil && string(out) != "null" {
			var consumed struct {
				CallSeq int64 `json:"callSeq"`
			}
			if err := json.Unmarshal(out, &consumed); err == nil && consumed.CallSeq > 0 {
				if err := tx.Exec(
					`UPDATE flow_agent_calls SET settled_step_seq = ? WHERE flow_id = ? AND call_seq = ?`,
					seq, flowID, consumed.CallSeq).Error; err != nil {
					return err
				}
			}
		}
		// evaluating → accepted（一次性固定完整输出；之后不可更新）。
		if err := tx.Exec(
			`UPDATE flow_steps SET status = 'accepted', agent_input_json = ?, state = ?, value = ?,
			    error = ?, pending_count = ?, accepted_at = now()
			  WHERE flow_id = ? AND step_seq = ? AND status = 'evaluating'`,
			agentInputJSON, *state, value, errText, pending, flowID, seq).Error; err != nil {
			return err
		}
		if err := appendFlowEventTx(tx, flowID, flowEventStepAccepted, nil, &seq,
			fmt.Sprintf("state=%s pending=%d", msg.State, msg.PendingCount),
			fmt.Sprintf(`{"calls":%d,"pendingCount":%d,"unhandled":%d}`, len(newCalls), msg.PendingCount, msg.UnhandledRejections)); err != nil {
			return err
		}
		return nil
	})
	return err
}

func orNull(s string) string {
	if s == "" {
		return "null"
	}
	return s
}

// flowLaunchAcceptedCalls 把 queued calls 领取为真实子 run（施工包 §9.1）。
// 单 Flow 同时 running 子 Agent ≤ maxConcurrentAgents(8)：超出部分保持 queued，
// 由对账（flowLaunchQueuedCalls）补位。每个调用：锁 Flow → call → lockTenantGate（容量）
// → 同事务建 sessions(kind=flow_agent) + runs + 首条输入 + 绑定 call。
// 提交后装配 + go worker.Run（装配失败 call 明确 failed）。
func (s *Store) flowLaunchAcceptedCalls(ctx context.Context, ctl *FlowController, flowID string, seq int64, d *flowDriver) error {
	var calls []FlowAgentCall
	if err := s.db.WithContext(ctx).
		Where("flow_id = ? AND created_step_seq = ? AND status = ?", flowID, seq, flowCallQueued).
		Order("call_seq").Find(&calls).Error; err != nil {
		return err
	}
	// 并发上限（施工包 §7.3）：扣掉已经 running 的调用。
	var running int64
	if err := s.db.WithContext(ctx).Raw(
		`SELECT COUNT(*) FROM flow_agent_calls WHERE flow_id = ? AND status = 'running'`, flowID).Scan(&running).Error; err != nil {
		return err
	}
	budget := int64(flowMaxConcurrentAgents) - running
	if budget <= 0 {
		return nil // 满：留 queued，对账补位
	}
	if int64(len(calls)) > budget {
		calls = calls[:budget]
	}
	for _, call := range calls {
		launch, err := s.flowLaunchOneCall(ctx, ctl, flowID, call)
		if err != nil {
			// 容量满：保持 queued，下一对账再试（施工包 §7.3），不创建第二个 run。
			if errors.Is(err, errTenantFull) {
				continue
			}
			// 装配/绑定失败：call 明确 failed，错误回 JS（施工包 §9.1）。
			if err2 := s.flowFailCallDirect(ctx, flowID, call.ID, "assembly_failed", err.Error()); err2 != nil {
				log.Printf("flow call %s fail-call also failed: %v", call.ID, err2)
			}
			continue
		}
		_ = launch
	}
	return nil
}

// flowLaunchOneCall 创建一个调用的执行现场并启动 worker。
func (s *Store) flowLaunchOneCall(ctx context.Context, ctl *FlowController, flowID string, call FlowAgentCall) (flowChildLaunch, error) {
	var launch flowChildLaunch
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		f, err := lockFlowRowTx(tx, flowID)
		if err != nil {
			return err
		}
		if f.Status != flowStatusRunning && f.Status != flowStatusPausing {
			return errFlowStateConflict
		}
		// 容量：lockTenantGate 在准入事务调用（施工包 §7.3）。
		if err := s.lockTenantGate(tx, f.TenantID); err != nil {
			return err
		}
		sessID, err := newSessionID()
		if err != nil {
			return err
		}
		runID, err := newRunID()
		if err != nil {
			return err
		}
		msgID, err := newRowID("msg_")
		if err != nil {
			return err
		}
		logID, err := newRowID("rl_")
		if err != nil {
			return err
		}
		if err := tx.Exec(
			`INSERT INTO sessions (id, title, tenant_id, user_id, visibility, workspace_id, kind, created_at)
			 VALUES (?, ?, ?, ?, 'private', ?, ?, now())`,
			sessID, truncateTitle(call.Prompt), f.TenantID, f.UserID, f.WorkspaceID, sessionKindFlowAgent).Error; err != nil {
			return err
		}
		if err := tx.Exec(
			`INSERT INTO runs (id, session_id, status, lease_epoch, lease_until, workspace_id, execution_mode, created_at)
			 VALUES (?, ?, 'running', 1, now() + make_interval(secs => ?), ?, 'agent', now())`,
			runID, sessID, s.leaseTTL.Seconds(), f.WorkspaceID).Error; err != nil {
			return err
		}
		if err := tx.Exec(
			`INSERT INTO run_model_messages (id, session_id, run_id, seq, role, text, compacted, created_at)
			 VALUES (?, ?, ?, 1, 'user', ?, false, now())`,
			msgID, sessID, runID, call.Prompt).Error; err != nil {
			return err
		}
		if err := tx.Exec(
			`INSERT INTO runlog_entries (id, session_id, seq, run_id, role, message_id, text, created_at)
			 VALUES (?, ?, (SELECT COALESCE(MAX(seq), 0) + 1 FROM runlog_entries WHERE session_id = ?),
			         ?, 'user', ?, ?, now())`,
			logID, sessID, sessID, runID, msgID, call.Prompt).Error; err != nil {
			return err
		}
		res := tx.Model(&FlowAgentCall{}).
			Where("id = ? AND status = ?", call.ID, flowCallQueued).
			Updates(map[string]any{
				"status": flowCallRunning, "execution_session_id": sessID,
				"current_run_id": runID, "started_at": nowUTC(), "updated_at": nowUTC(),
			})
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return errFlowStateConflict
		}
		if err := appendFlowEventTx(tx, flowID, flowEventAgentRunning, &call.CallSeq, &call.CreatedStepSeq,
			call.AgentName, fmt.Sprintf(`{"callId":%q,"runId":%q}`, call.ID, runID)); err != nil {
			return err
		}
		// Redis 半殿后（AcquireRun/CreateCoordinationAttempt 同一纪律）：runlive/runepoch
		// 两键出生。漏了它，child worker 的第一帧 AppendFrame 就会令牌失配静默失败，
		// run 以 complete+空正文收场（2026-11-21 活体实翻的空子 run 根因）。
		startJSON, serr := json.Marshal(Frame{Kind: "start"})
		if serr != nil {
			return serr
		}
		if err := s.runliveStart(ctx, runID, 1, string(startJSON)); err != nil {
			return err
		}
		launch = flowChildLaunch{
			FlowID: flowID, CallID: call.ID, SessionID: sessID, RunID: runID,
			TenantID: f.TenantID, UserID: f.UserID, WorkspaceID: f.WorkspaceID,
			AgentName: call.AgentName, Prompt: call.Prompt,
			OptionsJSON: call.OptionsJSON,
		}
		return nil
	})
	if err != nil {
		return flowChildLaunch{}, err
	}
	// 提交后装配 + 启动（§9.1：装配失败 run 收 error、call 明确 failed）。
	go func() {
		ctl.launchFlowChild(launch)
	}()
	return launch, nil
}

// flowChildLaunch 是启动一个 Flow 子执行所需的全部事实（提交后使用）。
type flowChildLaunch struct {
	FlowID      string
	CallID      string
	SessionID   SessionID
	RunID       RunID
	TenantID    string
	UserID      string
	WorkspaceID string
	AgentName   string
	Prompt      string
	OptionsJSON string
}

// launchFlowChild 用冻结快照装配 Flow 子 run 并启动（施工包 §2.3/§9.1）。
func (fc *FlowController) launchFlowChild(l flowChildLaunch) {
	ctx := context.Background()
	p := principal{UserID: l.UserID, TenantID: l.TenantID, Role: "member"}
	prof, aerr := fc.server.assembleFlowAgentRun(ctx, p, l)
	if aerr != nil {
		log.Printf("flow child %s assembly failed: %v", l.CallID, aerr.Err)
		fc.store.flowFailCallDirect(context.WithoutCancel(ctx), l.FlowID, l.CallID, "assembly_failed", aerr.Message)
		return
	}
	bg := withFlowAgentRunBox(launchContext(ctx), &flowAgentRunBox{FlowID: l.FlowID, CallID: l.CallID})
	bg = withPrincipal(bg, p)
	go fc.server.worker.Run(withRunProfile(bg, prof), l.SessionID, l.RunID, 1)
}

// flowAgentRunBox 是 Flow 子执行 run 的身份盒：agentSpecHandler / mcpToolHandler /
// 计划工具据它收窄（子 Agent 不得委派、提问、建 Task/DAG/Flow 或恢复别人）。
type flowAgentRunBox struct {
	FlowID string
	CallID string
}

type flowAgentRunBoxKey struct{}

func withFlowAgentRunBox(ctx context.Context, b *flowAgentRunBox) context.Context {
	return context.WithValue(ctx, flowAgentRunBoxKey{}, b)
}

func flowAgentRunBoxFrom(ctx context.Context) *flowAgentRunBox {
	b, _ := ctx.Value(flowAgentRunBoxKey{}).(*flowAgentRunBox)
	return b
}

// flowFailCallDirect 直接把一个 call 收成 failed（装配失败等明确失败；不恢复模型）。
func (s *Store) flowFailCallDirect(ctx context.Context, flowID, callID, code, message string) error {
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if _, err := lockFlowRowTx(tx, flowID); err != nil {
			return err
		}
		res := tx.Model(&FlowAgentCall{}).
			Where("id = ? AND status IN ('queued','running')", callID).
			Updates(map[string]any{
				"status": flowCallFailed, "error_code": code, "error_message": message,
				"finished_at": nowUTC(), "updated_at": nowUTC(),
			})
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return nil
		}
		var c FlowAgentCall
		if err := tx.Where("id = ?", callID).Take(&c).Error; err != nil {
			return err
		}
		return appendFlowEventTx(tx, flowID, flowEventAgentResult, &c.CallSeq, &c.CreatedStepSeq,
			code, fmt.Sprintf(`{"callId":%q,"status":"failed"}`, callID))
	})
	if err == nil {
		s.PublishEvent(ctx, "", eventFlowsChanged, flowID)
	}
	return err
}

// ReconcileFlowCalls 对账：终态 run 的 call 结果结算（幂等；driver 与调度循环都会跑）。
func (s *Store) ReconcileFlowCalls(ctx context.Context, ctl *FlowController, driverEpoch ...int64) error {
	var expectEpoch int64
	if len(driverEpoch) > 0 {
		expectEpoch = driverEpoch[0]
	}
	var calls []FlowAgentCall
	if err := s.db.WithContext(ctx).Raw(`
SELECT c.* FROM flow_agent_calls c
  JOIN runs r ON r.id = c.current_run_id
 WHERE c.status = 'running' AND r.status IN ('complete','error','stopped')
   AND c.settled_step_seq IS NULL`).Scan(&calls).Error; err != nil {
		return err
	}
	for _, call := range calls {
		if err := s.flowSettleCall(ctx, ctl, call, expectEpoch); err != nil {
			log.Printf("flow settle call %s: %v", call.ID, err)
		}
	}
	// §9.2.2：expired running 子 run 接回（幂等；CAS 挡住重复接管）
	var interrupted []FlowAgentCall
	if err := s.db.WithContext(ctx).Raw(`
SELECT c.* FROM flow_agent_calls c
  JOIN runs r ON r.id = c.current_run_id
 WHERE c.status = 'running' AND r.status = 'running'
   AND r.lease_until < now()
 ORDER BY c.call_seq`).Scan(&interrupted).Error; err != nil {
		return err
	}
	for _, call := range interrupted {
		if set, ok, perr := parseIncidentSet(call.IncidentJSON); perr == nil && ok {
			hasPending := false
			for _, it := range set.Items {
				if it.Status == "pending" {
					hasPending = true
				}
			}
			if hasPending {
				continue // 已有 pending incident：等 resolve，不接管模型
			}
		}
		if err := s.flowRecoverInterruptedCall(ctx, call, ctl); err != nil {
			if !errors.Is(err, errFlowStateConflict) {
				log.Printf("flow recover call %s: %v", call.ID, err)
			}
		}
	}
	// 补位：accepted step 留下的 queued calls（并发上限内）。
	var flowIDs []string
	if err := s.db.WithContext(ctx).Raw(
		`SELECT DISTINCT flow_id FROM flow_agent_calls WHERE status = 'queued'`).Scan(&flowIDs).Error; err != nil {
		return err
	}
	for _, fid := range flowIDs {
		if st, err := s.flowStatusOf(ctx, fid); err == nil && st == flowStatusRunning {
			if err := s.flowLaunchQueuedCalls(ctx, ctl, fid); err != nil {
				log.Printf("flow launch queued %s: %v", fid, err)
			}
		}
	}
	// §9.2 分支 4：outcome_unknown + 全部证据已接受 + 原 run 仍是 error → 同 session 续接。
	var continuable []FlowAgentCall
	if err := s.db.WithContext(ctx).Raw(`
SELECT c.* FROM flow_agent_calls c
  JOIN runs r ON r.id = c.current_run_id
 WHERE c.status = 'outcome_unknown' AND r.status = 'error' AND c.stop_requested = false
 ORDER BY c.call_seq`).Scan(&continuable).Error; err != nil {
		return err
	}
	for _, call := range continuable {
		if err := s.flowContinueErrorCall(ctx, ctl, call); err != nil {
			if !errors.Is(err, errFlowStateConflict) {
				log.Printf("flow continue error call %s: %v", call.ID, err)
			}
		}
	}
	return nil
}

// flowSettleCall 结算一个终态 call（施工包 §9.2 分支 3/5、§10.3）：
//   - complete：读最终 root assistant 正文 → outputSchema 校验 → succeeded；
//   - error：扫描账本；无未知项 = 明确失败；有未知项 = outcome_unknown + needs_review；
//   - stopped：journal 完整且明确停止 → failed/agent_stopped。
func (s *Store) flowSettleCall(ctx context.Context, ctl *FlowController, call FlowAgentCall, expectEpoch int64) error {
	var runRow struct {
		Status string
		ID     RunID
	}
	if err := s.db.WithContext(ctx).Raw(
		`SELECT status, id FROM runs WHERE id = ?`, derefNs(call.CurrentRunID)).Scan(&runRow).Error; err != nil {
		return err
	}
	switch runRow.Status {
	case "complete":
		return s.flowSettleSucceeded(ctx, call, expectEpoch)
	case "error":
		return s.flowSettleError(ctx, call, expectEpoch)
	case "stopped":
		return s.flowSettleStopped(ctx, call, expectEpoch)
	}
	return nil
}

func derefNs(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

// flowFinalAssistantText 读一场 run 的最终 root assistant 正文（runlog 定稿行）。
func (s *Store) flowFinalAssistantText(ctx context.Context, runID RunID) (string, error) {
	var rows []struct {
		Text string
	}
	if err := s.db.WithContext(ctx).Raw(`
SELECT text FROM runlog_entries
 WHERE run_id = ? AND role = 'assistant' AND agent IS NULL
 ORDER BY seq DESC LIMIT 1`, runID).Scan(&rows).Error; err != nil {
		return "", err
	}
	if len(rows) == 0 {
		return "", nil
	}
	return rows[0].Text, nil
}

// flowSettleSucceeded 接受成功结果（施工包 §10.3）：有 outputSchema 的必须是严格 JSON 且
// 匹配；失败分别记 invalid_json / output_schema_mismatch 作为明确业务失败交给 JS。
// 校验失败不自动重试模型。后台命令未收口不接受成功（施工包 §9.4）。
func (s *Store) flowSettleSucceeded(ctx context.Context, call FlowAgentCall, expectEpoch int64) error {
	var opt struct {
		OutputSchema json.RawMessage `json:"outputSchema"`
	}
	_ = json.Unmarshal([]byte(call.OptionsJSON), &opt)
	runID := derefNs(call.CurrentRunID)
	text, err := s.flowFinalAssistantText(ctx, RunID(runID))
	if err != nil {
		return err
	}
	// 后台命令保护（施工包 §9.4）：本 call 任意执行尝试仍有 running/stopping job → 不接受成功。
	// 施工包 §9.4：running/stopping 不接受成功；interrupted（执行者失联、进程可能还在）
	// 以 failed/background_job_interrupted 收 call——不声称进程已停，也不自动重启命令。
	var jobs, interrupted int64
	if err := s.db.WithContext(ctx).Raw(`
SELECT COALESCE(SUM(CASE WHEN status IN ('running','stopping') THEN 1 ELSE 0 END), 0) AS jobs,
       COALESCE(SUM(CASE WHEN status = 'interrupted' THEN 1 ELSE 0 END), 0) AS interrupted
  FROM background_jobs WHERE source_session_id = ?`,
		derefNs(call.ExecutionSessionID)).Scan(&struct {
		Jobs        *int64
		Interrupted *int64
	}{&jobs, &interrupted}).Error; err != nil {
		return err
	}
	if interrupted > 0 {
		return s.flowFailCallDirect(ctx, call.FlowID, call.ID, "background_job_interrupted",
			fmt.Sprintf("有 %d 条后台命令的执行者失联，结果不可判为成功", interrupted))
	}
	if jobs > 0 {
		return s.flowFailCallDirect(ctx, call.FlowID, call.ID, "background_jobs_running",
			fmt.Sprintf("仍有 %d 条后台命令未收口，不接受成功结果", jobs))
	}
	resultText := strings.TrimSpace(text)
	// 空正文不是成功（施工包 §10.3：成功必须有可交付正文；空文本既不是文本也不是 JSON）。
	// 必须在任何 json.Marshal 之前判——marshal `""` 会把空文本包装成合法 JSON 字符串，
	// 让后面的空串判断永远不成立（2026-11-21 实翻）。
	if resultText == "" {
		return s.flowFailCallDirect(ctx, call.FlowID, call.ID, "empty_result",
			"子 Agent 没有产出任何正文")
	}
	status := flowCallSucceeded
	errCode, errMsg := "", ""
	if len(opt.OutputSchema) > 0 && string(opt.OutputSchema) != "null" {
		node, cerr := compileFlowSchema(string(opt.OutputSchema))
		if cerr != nil {
			status, errCode, errMsg = flowCallFailed, "output_schema_invalid", cerr.Error()
		} else {
			v, kind, perr := parseStrictJSONText(resultText, flowMaxJSONDepth)
			if perr != nil {
				status, errCode, errMsg = flowCallFailed, kind, perr.Error()
			} else {
				norm, nerr := normalizeJSONValue(v, 0)
				if nerr != nil {
					status, errCode, errMsg = flowCallFailed, "invalid_json", nerr.Error()
				} else if verr := validateFlowSchemaValue(node, norm, 0); verr != nil {
					status, errCode, errMsg = flowCallFailed, "output_schema_mismatch", verr.Error()
				} else {
					// 交付给 JS 的是解析后的值（文本结果仍是普通文本）。
					nb, merr := json.Marshal(norm)
					if merr != nil {
						return merr
					}
					resultText = string(nb)
				}
			}
		}
	} else {
		// 无 schema：普通文本，原样交付（仍是 JSON 字符串编码给 JS）。
		tb, _ := json.Marshal(resultText)
		resultText = string(tb)
	}
	if errCode == "" && resultText == "" {
		// 空正文按 invalid 结果处理（成功必须有正文）。
		status, errCode, errMsg = flowCallFailed, "invalid_json", "子 Agent 没有产出任何正文"
	}
	return s.flowWriteCallResult(ctx, call, status, resultText, errCode, errMsg, expectEpoch)
}

// flowSettleError error 终态结算（施工包 §9.2 分支 3）：先扫描账本再决定；
// 无未知项 = 明确失败交 JS；有未知项 = outcome_unknown + needs_review。
func (s *Store) flowSettleError(ctx context.Context, call FlowAgentCall, expectEpoch int64) error {
	unknowns, err := s.flowScanJournalUnknowns(ctx, RunID(derefNs(call.CurrentRunID)))
	if err != nil {
		return err
	}
	if len(unknowns) == 0 {
		// 明确失败：读 run 的最后 root assistant 或 error 文本作为错误说明。
		text, _ := s.flowFinalAssistantText(ctx, RunID(derefNs(call.CurrentRunID)))
		msg := strings.TrimSpace(text)
		if msg == "" {
			msg = "子代理执行以 error 结束"
		}
		return s.flowWriteCallResult(ctx, call, flowCallFailed,
			jsonStringLit(""), "agent_error", truncatePlain(msg, 500), expectEpoch)
	}
	return s.flowMarkOutcomeUnknown(ctx, call, unknowns)
}

// flowSettleStopped stopped 终态结算（施工包 §9.3）：journal 完整且明确停止 →
// failed/agent_stopped；结果未知则保留 incident、Flow 清理收口为 stopped。
func (s *Store) flowSettleStopped(ctx context.Context, call FlowAgentCall, expectEpoch int64) error {
	unknowns, err := s.flowScanJournalUnknowns(ctx, RunID(derefNs(call.CurrentRunID)))
	if err != nil {
		return err
	}
	if len(unknowns) > 0 {
		return s.flowMarkOutcomeUnknown(ctx, call, unknowns)
	}
	return s.flowWriteCallResult(ctx, call, flowCallFailed,
		jsonStringLit(""), "agent_stopped", "子代理被用户停止", expectEpoch)
}

func jsonStringLit(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

// flowWriteCallResult 把终态结果写回 call（施工包 §6.4）：
// 结果更新必须同时匹配 current_run_id 与 runs.lease_epoch（旧代写 0 行）；
// 首次接受终态结果 result_revision 0→1；agent_result 事件同事务。
func (s *Store) flowWriteCallResult(ctx context.Context, call FlowAgentCall, status, resultJSON, errCode, errMsg string, driverEpoch ...int64) error {
	expectEpoch := int64(0)
	if len(driverEpoch) > 0 {
		expectEpoch = driverEpoch[0]
	}
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		f, err := lockFlowRowTx(tx, call.FlowID)
		if err != nil {
			return err
		}
		// 旧 driver/旧执行者不得写回结果（P1-8）：条件更新校验 Flow driver epoch。
		if expectEpoch > 0 && f.DriverLeaseEpoch != expectEpoch {
			return nil // 旧代：0 行
		}
		res := tx.Exec(
			`UPDATE flow_agent_calls SET status = ?, result = ?, error_code = ?, error_message = ?,
			    result_revision = CASE WHEN result_revision = 0 THEN 1 ELSE result_revision END,
			    finished_at = now(), updated_at = now()
			  WHERE id = ? AND status = 'running' AND current_run_id = ?`,
			status, resultJSON, errCode, errMsg, call.ID, derefNs(call.CurrentRunID))
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return nil // 已被别的对账收走
		}
		return appendFlowEventTx(tx, call.FlowID, flowEventAgentResult, &call.CallSeq, &call.CreatedStepSeq,
			status, fmt.Sprintf(`{"callId":%q,"status":%q,"error":%q}`, call.ID, status, errCode))
	})
	if err == nil {
		s.PublishEvent(ctx, "", eventFlowsChanged, call.FlowID)
	}
	return err
}

// flowMarkOutcomeUnknown 登记未知结果（施工包 §9.2a）：按 (runId, toolCallId) 合并 incident
// 集合（不执行原工具），call → outcome_unknown，Flow → needs_review；同事务撤销旧 run
// 执行代次（旧 worker 后到的条件更新失败）。反复扫描无新增不递增版本。
func (s *Store) flowMarkOutcomeUnknown(ctx context.Context, call FlowAgentCall, unknowns []flowJournalUnknown) error {
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if _, err := lockFlowRowTx(tx, call.FlowID); err != nil {
			return err
		}
		var c FlowAgentCall
		if err := tx.Where("id = ?", call.ID).Take(&c).Error; err != nil {
			return err
		}
		set := incidentSet{}
		if c.IncidentJSON != nil && *c.IncidentJSON != "" {
			if err := json.Unmarshal([]byte(*c.IncidentJSON), &set); err != nil {
				return err
			}
		}
		existing := map[string]bool{}
		for _, it := range set.Items {
			existing[it.RunID+"|"+it.ToolCallID] = true
		}
		added := 0
		for _, u := range unknowns {
			key := u.RunID + "|" + u.ToolCallID
			if existing[key] {
				continue
			}
			if len(set.Items) >= flowMaxIncidentItems {
				return s.flowFailCleanupLocked(tx, call.FlowID, "incident_limit",
					"未知副作用超过 256 项上限，停止恢复", false)
			}
			item := incidentItem{
				IncidentID: "fi_" + u.ToolCallID + "-" + fmt.Sprint(u.JournalSeq),
				Status:     "pending", RunID: u.RunID, JournalSeq: u.JournalSeq,
				ToolCallID: u.ToolCallID, ToolName: u.ToolName,
				Args: json.RawMessage(orJSON(u.Args)),
			}
			set.Items = append(set.Items, item)
			added++
		}
		if added > 0 {
			b, err := json.Marshal(set)
			if err != nil {
				return err
			}
			// 同事务撤销旧 run 执行代次（施工包 §9.2a）：lease_epoch+1、租约保持过期。
			if err := tx.Exec(
				`UPDATE runs SET lease_epoch = lease_epoch + 1
				  WHERE id = ? AND status = 'running' AND lease_until < now()`,
				derefNs(c.CurrentRunID)).Error; err != nil {
				return err
			}
			res := tx.Model(&FlowAgentCall{}).
				Where("id = ? AND status = 'running'", c.ID).
				Updates(map[string]any{
					"status": flowCallOutcomeUnknown,
					"incident_json": string(b),
					"incident_version": c.IncidentVersion + 1,
					"updated_at": nowUTC(),
				})
			if res.Error != nil {
				return res.Error
			}
			if res.RowsAffected == 0 {
				return nil
			}
			for _, u := range unknowns[:added] {
				if err := appendFlowEventTx(tx, call.FlowID, flowEventIncidentOpened, &c.CallSeq, &c.CreatedStepSeq,
					u.ToolName, fmt.Sprintf(`{"toolCallId":%q,"runId":%q}`, u.ToolCallID, u.RunID)); err != nil {
					return err
				}
			}
		}
		// Flow → needs_review（幂等；已是 needs_review / stopping / stopped 不覆盖）。
		if err := tx.Exec(
			`UPDATE flow_runs SET status = 'needs_review', updated_at = now()
			  WHERE id = ? AND status IN ('running','pausing')`,
			call.FlowID).Error; err != nil {
			return err
		}
		return nil
	})
	if err == nil {
		s.PublishEvent(ctx, "", eventFlowsChanged, call.FlowID)
	}
	return err
}

func orJSON(s string) string {
	if s == "" {
		return "null"
	}
	return s
}

// flowFailCleanupLocked 在已锁 Flow 行的事务里落 failed + 通知（failFlow / 清理共用）。
// notify=false 只翻状态不发模型交付（stopped 的分支自己发事件）。
func (s *Store) flowFailCleanupLocked(tx *gorm.DB, flowID, code, message string, notify bool) error {
	res := tx.Exec(
		`UPDATE flow_runs SET status = 'failed', error_code = ?, error_message = ?,
		    finished_at = now(), updated_at = now()
		  WHERE id = ? AND status NOT IN ('failed','succeeded','stopped')`,
		code, message, flowID)
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return nil
	}
	if err := appendFlowEventTx(tx, flowID, flowEventFailed, nil, nil, code,
		fmt.Sprintf(`{"code":%q,"message":%q}`, code, message)); err != nil {
		return err
	}
	if notify {
		return s.insertFlowFinishedNotificationTx(tx, flowID, "failed", code, message)
	}
	return nil
}

// flowFailCleanup 是 driver 的失败收尾入口（施工包 §9.3）：尚未开始调用标 cancelled，
// 活跃子 run 走停止清理，已有结果与事件保留；清理收拢后才写 failed + flow_finished。
func (s *Store) flowFailCleanup(ctx context.Context, flowID string, epoch int64, code, message, owner string, ctl *FlowController) error {
	if err := ctl.stopFlowChildren(ctx, flowID); err != nil {
		log.Printf("flow %s stop children: %v", flowID, err)
	}
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if _, err := lockFlowRowTx(tx, flowID); err != nil {
			return err
		}
		// 尚未开始的 call 标 cancelled（取消不释放预算）。
		if err := tx.Exec(
			`UPDATE flow_agent_calls SET status = 'cancelled', updated_at = now()
			  WHERE flow_id = ? AND status = 'queued'`, flowID).Error; err != nil {
			return err
		}
		return s.flowFailCleanupLocked(tx, flowID, code, message, true)
	})
	if err == nil {
		s.PublishEvent(ctx, "", eventFlowsChanged, flowID)
	}
	return err
}

// flowFinishSucceeded 接受最终结果（施工包 §12.1）：succeeded + final_result + 通知
// + 结果发布登记（doc/89 §2.1：同事务置 result_publish_status='pending'，保证「成功必有
// pending」；发布执行在事务提交后，由 finishSucceeded 同步跑一次、crash 由 reconcile 补）。
func (s *Store) flowFinishSucceeded(ctx context.Context, flowID string, epoch int64, value json.RawMessage, owner string) error {
	var resultText string
	if len(value) == 0 {
		resultText = "null"
	} else {
		resultText = string(value)
	}
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		f, err := lockFlowRowTx(tx, flowID)
		if err != nil {
			return err
		}
		if f.DriverLeaseEpoch != epoch || f.Status != flowStatusRunning {
			return errors.New("最终接受时 Flow 已不属于本 driver")
		}
		// 尺寸与严格 JSON 校验（施工包 §10.1：最终结果 ≤256KiB）。
		if len(resultText) > flowMaxFinalBytes {
			return errors.New("最终结果超过 256KiB")
		}
		if resultText != "null" {
			if _, _, err := parseStrictJSONText(resultText, flowMaxJSONDepth); err != nil {
				return err
			}
		}
		res := tx.Exec(
			`UPDATE flow_runs SET status = 'succeeded', final_result = ?, finished_at = now(),
			   result_publish_status = 'pending', updated_at = now()
			  WHERE id = ? AND status = 'running' AND driver_lease_epoch = ?`,
			resultText, flowID, epoch)
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return nil
		}
		return s.insertFlowFinishedNotificationTx(tx, flowID, "succeeded", "", "")
	})
	if err == nil {
		s.PublishEvent(ctx, "", eventFlowsChanged, flowID)
	}
	return err
}

// insertFlowFinishedNotificationTx 与终态翻转同事务写通知（施工包 §12.1）：
// kind=flow_finished、flow_id、receiver=来源会话、dedup=flow_finished:<flowId>。
func (s *Store) insertFlowFinishedNotificationTx(tx *gorm.DB, flowID, terminal, code, message string) error {
	var f FlowRun
	if err := tx.Where("id = ?", flowID).Take(&f).Error; err != nil {
		return err
	}
	fid := flowID
	return s.insertNotificationTx(tx, AgentNotification{
		TenantID: f.TenantID, ReceiverSessionID: f.SourceSessionID,
		Kind: notifKindFlowFinished, DedupKey: notifKindFlowFinished + ":" + flowID,
		ErrorCode: code, Status: notifStatusPending, FlowID: &fid,
	})
}

// ReconcileStoppingFlows 收口 stopping 的 Flow（施工包 §9.3）：取消子 run / 杀后台命令 →
// stopped（用户停止）或 failed（失败清理：error_code 非空）。
func (s *Store) ReconcileStoppingFlows(ctx context.Context, ctl *FlowController) error {
	var flows []FlowRun
	if err := s.db.WithContext(ctx).
		Where("status = ?", flowStatusStopping).Find(&flows).Error; err != nil {
		return err
	}
	for _, f := range flows {
		if err := ctl.stopFlowChildren(ctx, f.ID); err != nil {
			log.Printf("flow %s stopping children: %v", f.ID, err)
		}
		err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			row, err := lockFlowRowTx(tx, f.ID)
			if err != nil {
				return err
			}
			if row.Status != flowStatusStopping {
				return nil
			}
			// 活跃 call：仍在跑的子 run 已被 stopFlowChildren 停止；journal 完整且明确停止
			// → failed/agent_stopped；结果未知 → 保留 incident，Flow 收口 stopped。
			unknown, err := s.flowPendingIncidentCount(ctx, tx, f.ID)
			if err != nil {
				return err
			}
			if err := tx.Exec(
				`UPDATE flow_agent_calls SET status = 'cancelled', updated_at = now()
				  WHERE flow_id = ? AND status = 'queued'`, f.ID).Error; err != nil {
				return err
			}
			if row.ErrorCode != "" {
				// 失败清理（§9.3 stopping 期间引擎崩溃：error_code 非空 = 失败清理）。
				return s.flowFailCleanupLocked(tx, f.ID, row.ErrorCode, row.ErrorMessage, true)
			}
			if unknown > 0 {
				// 用户停止上保留全部 incident；处理卡仍可用；pending 未解决不允许 resume。
				if err := tx.Exec(
					`UPDATE flow_runs SET status = 'stopped', finished_at = now(), updated_at = now()
					  WHERE id = ?`, f.ID).Error; err != nil {
					return err
				}
				return appendFlowEventTx(tx, f.ID, flowEventStopped, nil, nil, "用户停止（保留处理项）", "{}")
			}
			if err := tx.Exec(
				`UPDATE flow_runs SET status = 'stopped', finished_at = now(), updated_at = now()
				  WHERE id = ?`, f.ID).Error; err != nil {
				return err
			}
			if err := appendFlowEventTx(tx, f.ID, flowEventStopped, nil, nil, "用户停止", "{}"); err != nil {
				return err
			}
			// stopped 不发模型交付（施工包 §12.1：只发 flows_changed）。
			return nil
		})
		if err != nil {
			log.Printf("flow stopping %s: %v", f.ID, err)
		}
		s.PublishEvent(ctx, f.TenantID, eventFlowsChanged, f.ID)
	}
	return nil
}

// stopFlowChildren 停止一个 Flow 的全部活跃子 run 与后台命令（施工包 §9.3/§9.4）。
func (fc *FlowController) stopFlowChildren(ctx context.Context, flowID string) error {
	var calls []FlowAgentCall
	if err := fc.store.db.WithContext(ctx).
		Where("flow_id = ? AND status IN ('running','outcome_unknown')", flowID).
		Find(&calls).Error; err != nil {
		return err
	}
	for _, c := range calls {
		runID := derefNs(c.CurrentRunID)
		if runID == "" {
			continue
		}
		// 条件 UPDATE = stop 端点同一竞态裁决；取消注册表命中即 cancel。
		status, found, err := fc.store.StopRun(ctx, RunID(runID))
		if err != nil {
			continue
		}
		if found && status == "stopped" {
			if cancel, hit := fc.server.worker.runCancels.Load(RunID(runID)); hit {
				cancel.(*runCancel).cancel()
			}
		}
	}
	return nil
}

// flowRecoverInterruptedCall 尝试接回一个子 run 租约已过期但状态仍 running 的 call
// （施工包 §9.2 分支 2）：扫 journal → 无 pending 项 → Flow 准入事务内 ClaimResume
// (epoch+1) → RunResume（原 run 原地接管）。有 pending 项 → outcome_unknown + needs_review。
// 该函数幂等：多次调用不会重复接管（ClaimResume 的 CAS 挡住重复）。
func (s *Store) flowRecoverInterruptedCall(ctx context.Context, call FlowAgentCall, ctl *FlowController) error {
	runID := derefNs(call.CurrentRunID)
	if runID == "" {
		return nil
	}
	// 扫 journal：有 intent 无 result 的项
	unknowns, err := s.flowScanJournalUnknowns(ctx, RunID(runID))
	if err != nil {
		return err
	}
	if len(unknowns) > 0 {
		return s.flowMarkOutcomeUnknown(ctx, call, unknowns)
	}
	// 无 pending 项 → 接管原 run（epoch+1 CAS）→ 重放 journal → RunResume
	var sessionID SessionID
	var newEpoch int64
	var journalRows []RunJournal
	err = s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		f, ferr := lockFlowRowTx(tx, call.FlowID)
		if ferr != nil {
			return ferr
		}
		if f.Status != flowStatusRunning {
			return errFlowStateConflict
		}
		// CAS: 只接管 expired running
		res := tx.Exec(
			`UPDATE runs SET lease_epoch = lease_epoch + 1,
			    lease_until = now() + make_interval(secs => ?), finished_at = NULL
			  WHERE id = ? AND status = 'running' AND lease_until < now()`,
			s.leaseTTL.Seconds(), runID)
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return errFlowStateConflict
		}
		// 读接管后的 epoch 和账本
		var row struct {
			LeaseEpoch int64
			SessionID  SessionID
		}
		if err := tx.Raw(`SELECT lease_epoch, session_id FROM runs WHERE id = ?`, runID).Scan(&row).Error; err != nil {
			return err
		}
		newEpoch = row.LeaseEpoch
		sessionID = row.SessionID
		if err := tx.Where("run_id = ?", runID).Order("seq").Find(&journalRows).Error; err != nil {
			return err
		}
		// 更新 call 的 updated_at（幂等标记）
		return tx.Exec(`UPDATE flow_agent_calls SET updated_at = now() WHERE id = ? AND status = 'running'`, call.ID).Error
	})
	if err != nil {
		return err
	}
	// 账本重放 → RunResume
	questions, err := s.ListQuestions(ctx, RunID(runID), "")
	if err != nil {
		return err
	}
	replay, err := replayJournal(RunID(runID), journalRows, questions)
	if err != nil {
		return fmt.Errorf("journal replay after takeover: %w", err)
	}
	// 种 Redis 现场
	startJSON, _ := json.Marshal(Frame{Kind: "resume", Text: replay.Seed})
	if err := s.seedResume(ctx, RunID(runID), newEpoch, string(startJSON)); err != nil {
		return fmt.Errorf("seedResume after takeover: %w", err)
	}
	// 装配 + 启动
	go ctl.recoverFlowChild(call, RunID(runID), sessionID, newEpoch, replay)
	return nil
}

// recoverFlowChild 用 Flow 子执行装配启动 RunResume（§9.2.2 接管路径）。
func (fc *FlowController) recoverFlowChild(call FlowAgentCall, runID RunID, sessionID SessionID, epoch int64, replay journalReplay) {
	ctx := context.Background()
	// 从 flow_runs 取归属
	var f FlowRun
	if err := fc.store.db.WithContext(ctx).Where("id = ?", call.FlowID).Take(&f).Error; err != nil {
		log.Printf("flow recover child %s: flow not found: %v", call.ID, err)
		return
	}
	p := principal{UserID: f.UserID, TenantID: f.TenantID, Role: "member"}
	launch := flowChildLaunch{
		FlowID: call.FlowID, CallID: call.ID,
		SessionID: sessionID, RunID: runID,
		TenantID: f.TenantID, UserID: f.UserID, WorkspaceID: f.WorkspaceID,
		AgentName: call.AgentName, Prompt: call.Prompt,
		OptionsJSON: call.OptionsJSON,
	}
	prof, aerr := fc.server.assembleFlowAgentRun(ctx, p, launch)
	if aerr != nil {
		log.Printf("flow recover child %s: assembly failed: %v", call.ID, aerr.Err)
		fc.store.flowFailCallDirect(context.WithoutCancel(ctx), call.FlowID, call.ID, "assembly_failed", aerr.Message)
		return
	}
	bg := withFlowAgentRunBox(launchContext(ctx), &flowAgentRunBox{FlowID: call.FlowID, CallID: call.ID})
	bg = withPrincipal(bg, p)
	go fc.server.worker.RunResume(withRunProfile(bg, prof), sessionID, runID, epoch, replay)
	log.Printf("flow recover child %s: resumed run %s epoch=%d", call.ID, runID, epoch)
}

// flowContinueErrorCall 处理 outcome_unknown 且全部 incident 已接受、stop_requested=false、
// 原 run 仍是 error 的调用（施工包 §9.2 分支 4）：在**同一 execution session** 创建续接 run，
// 复制原 run 的 journal（新 run 行、新 epoch）并为每个已验证结果补持久的 tool_result，
// 更新 current_run_id、call 回 running，写 agent_run_continued{previousRunId, runId,
// reason:"verified_outcome"}，然后 RunResume。原 error 终态不改；预算不重置；再次崩溃只会
// 接当前新 run（current_run_id 已指向它）。
func (s *Store) flowContinueErrorCall(ctx context.Context, ctl *FlowController, call FlowAgentCall) error {
	return s.flowContinueErrorCallWithLaunch(ctx, ctl, call, nil)
}

// flowContinueErrorCallWithLaunch 同 flowContinueErrorCall，launch 可注入（单测不启动真实
// RunResume；nil = 走 ctl.recoverFlowChild）。
func (s *Store) flowContinueErrorCallWithLaunch(ctx context.Context, ctl *FlowController, call FlowAgentCall,
	launch func(call FlowAgentCall, runID RunID, sessionID SessionID, epoch int64, replay journalReplay)) error {
	if call.Status != flowCallOutcomeUnknown || call.StopRequested {
		return nil
	}
	set, ok, err := parseIncidentSet(call.IncidentJSON)
	if err != nil {
		return err
	}
	if !ok || len(set.Items) == 0 {
		return nil // 没有处理项，不属于本分支
	}
	for _, it := range set.Items {
		if it.Status == "pending" {
			return nil // 仍有待处理项：等 resolve + resume
		}
	}
	oldRun := derefNs(call.CurrentRunID)
	if oldRun == "" || call.ExecutionSessionID == nil || *call.ExecutionSessionID == "" {
		return nil
	}
	// 恢复次数上限（每 call 最多 8 次实际恢复合计）：已写过几条续接事件。
	var continued int64
	if err := s.db.WithContext(ctx).Raw(
		`SELECT COUNT(*) FROM flow_events WHERE flow_id = ? AND kind = 'agent_run_continued' AND call_seq = ?`,
		call.FlowID, call.CallSeq).Scan(&continued).Error; err != nil {
		return err
	}
	if continued >= 8 {
		return s.flowFailCallDirect(ctx, call.FlowID, call.ID, "resume_exhausted",
			"这个调用的恢复次数用完了")
	}
	var newRun RunID
	var newEpoch int64 = 1
	err = s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		f, err := lockFlowRowTx(tx, call.FlowID)
		if err != nil {
			return err
		}
		if f.Status != flowStatusRunning {
			return errFlowStateConflict
		}
		var cur FlowAgentCall
		if err := tx.Where("id = ?", call.ID).Take(&cur).Error; err != nil {
			return err
		}
		if cur.Status != flowCallOutcomeUnknown || derefNs(cur.CurrentRunID) != oldRun {
			return errFlowStateConflict // 已被别的对账接手
		}
		var old struct {
			Status    string
			Workspace *string
		}
		if err := tx.Raw(`SELECT status, workspace_id FROM runs WHERE id = ?`, oldRun).Scan(&old).Error; err != nil {
			return err
		}
		if old.Status != "error" {
			return errFlowStateConflict // 只续接 error 终态（expired running 走接管分支）
		}
		runID, err := newRunID()
		if err != nil {
			return err
		}
		if err := tx.Exec(
			`INSERT INTO runs (id, session_id, status, lease_epoch, lease_until, workspace_id, execution_mode, created_at)
			 VALUES (?, ?, 'running', 1, now() + make_interval(secs => ?), ?, 'agent', now())`,
			runID, *cur.ExecutionSessionID, s.leaseTTL.Seconds(), old.Workspace).Error; err != nil {
			return err
		}
		// 首条输入继承原 run：复制 run_model_messages（保留 seq）。
		if err := tx.Exec(
			`INSERT INTO run_model_messages (id, session_id, run_id, seq, role, text, tool_calls, tool_call_id, compacted, created_at)
			 SELECT 'msg_' || replace(gen_random_uuid()::text, '-', ''), session_id, ?, seq, role, text,
			        COALESCE(tool_calls, ''), COALESCE(tool_call_id, ''), compacted, now()
			   FROM run_model_messages WHERE run_id = ?`, runID, oldRun).Error; err != nil {
			return err
		}
		// 复制账本：新 run 行、epoch=1，role/text/toolCallId/args/顺序逐字不变。
		if err := tx.Exec(
			`INSERT INTO run_journal (run_id, epoch, role, text, tool_calls, tool_call_id, tool_name, args, model, usage, created_at)
			 SELECT ?, 1, role, text, tool_calls, tool_call_id, tool_name, args, model, usage, now()
			   FROM run_journal WHERE run_id = ? ORDER BY seq`, runID, oldRun).Error; err != nil {
			return err
		}
		// 已验证结果补成持久的 tool_result（新 run 自己的 journal），再次崩溃也不会变未知。
		for _, it := range set.Items {
			if it.Status != "accepted" || it.InjectedResult == nil {
				continue
			}
			if err := tx.Exec(
				`INSERT INTO run_journal (run_id, epoch, role, text, tool_calls, tool_call_id, tool_name, args, model, usage, created_at)
				 VALUES (?, 1, 'tool_result', ?, '', ?, ?, '', '', '', now())`,
				runID, *it.InjectedResult, it.ToolCallID, it.ToolName).Error; err != nil {
				return err
			}
		}
		// Todo（run_tasks）随任务身份迁移到当前 run，避免复制出第二份。
		if err := tx.Exec(`UPDATE run_tasks SET run_id = ? WHERE run_id = ?`, runID, oldRun).Error; err != nil {
			return err
		}
		res := tx.Exec(
			`UPDATE flow_agent_calls SET current_run_id = ?, status = 'running',
			    started_at = now(), finished_at = NULL, updated_at = now()
			  WHERE id = ? AND status = 'outcome_unknown' AND current_run_id = ?`,
			runID, call.ID, oldRun)
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return errFlowStateConflict
		}
		if err := appendFlowEventTx(tx, call.FlowID, flowEventAgentRunContinued, &call.CallSeq, &call.CreatedStepSeq,
			"verified_outcome",
			fmt.Sprintf(`{"previousRunId":%q,"runId":%q,"reason":"verified_outcome"}`, oldRun, runID)); err != nil {
			return err
		}
		startJSON, _ := json.Marshal(Frame{Kind: "start"})
		if err := s.runliveStart(ctx, runID, newEpoch, string(startJSON)); err != nil {
			return err
		}
		newRun = RunID(runID)
		return nil
	})
	if err != nil {
		return err
	}
	// 用新 run 自己的账本重放 → RunResume。
	rows, err := s.JournalRows(ctx, newRun)
	if err != nil {
		return err
	}
	questions, err := s.ListQuestions(ctx, newRun, "")
	if err != nil {
		return err
	}
	replay, err := replayJournal(newRun, rows, questions)
	if err != nil {
		return err
	}
	seedJSON, _ := json.Marshal(Frame{Kind: "resume", Text: replay.Seed})
	if err := s.seedResume(ctx, newRun, newEpoch, string(seedJSON)); err != nil {
		return err
	}
	if launch != nil {
		launch(call, newRun, SessionID(*call.ExecutionSessionID), newEpoch, replay)
		return nil
	}
	go ctl.recoverFlowChild(call, newRun, SessionID(*call.ExecutionSessionID), newEpoch, replay)
	return nil
}

// parseIncidentSet 解析 call.incident_json（P1-7：Go 解析，不用 SQL LIKE 数 pending）。
func parseIncidentSet(raw *string) (incidentSet, bool, error) {
	if raw == nil || *raw == "" {
		return incidentSet{}, false, nil
	}
	var set incidentSet
	if err := json.Unmarshal([]byte(*raw), &set); err != nil {
		return incidentSet{}, false, err
	}
	return set, true, nil
}

// flowPendingIncidentCount 用 Go 解析 incident_json 统计全 Flow 的 pending 项
// （P1-7：不用 SQL LIKE 数 "pending" —— args/evidence 里出现字面量会误判）。
func (s *Store) flowPendingIncidentCount(ctx context.Context, tx *gorm.DB, flowID string) (int, error) {
	var raw []struct {
		IncidentJSON *string
	}
	if err := tx.Raw(`SELECT incident_json FROM flow_agent_calls WHERE flow_id = ?`, flowID).Scan(&raw).Error; err != nil {
		return 0, err
	}
	n := 0
	for _, r := range raw {
		set, ok, perr := parseIncidentSet(r.IncidentJSON)
		if perr != nil {
			return 0, perr
		}
		if !ok {
			continue
		}
		for _, it := range set.Items {
			if it.Status == "pending" {
				n++
			}
		}
	}
	return n, nil
}

// flowLaunchQueuedCalls 对账补位：把任意 accepted step 留下的 queued calls 在容量允许时启动
// （施工包 §7.3：容量满保持 queued，下一对账再试，不创建第二个 run）。
func (s *Store) flowLaunchQueuedCalls(ctx context.Context, ctl *FlowController, flowID string) error {
	var queued []FlowAgentCall
	if err := s.db.WithContext(ctx).
		Where("flow_id = ? AND status = ?", flowID, flowCallQueued).
		Order("call_seq").Find(&queued).Error; err != nil {
		return err
	}
	if len(queued) == 0 {
		return nil
	}
	var running int64
	if err := s.db.WithContext(ctx).Raw(
		`SELECT COUNT(*) FROM flow_agent_calls WHERE flow_id = ? AND status = 'running'`, flowID).Scan(&running).Error; err != nil {
		return err
	}
	budget := int64(flowMaxConcurrentAgents) - running
	if budget <= 0 {
		return nil
	}
	for i := 0; i < len(queued) && int64(i) < budget; i++ {
		if _, err := s.flowLaunchOneCall(ctx, ctl, flowID, queued[i]); err != nil {
			if errors.Is(err, errTenantFull) {
				return nil
			}
			if err2 := s.flowFailCallDirect(ctx, flowID, queued[i].ID, "assembly_failed", err.Error()); err2 != nil {
				log.Printf("flow queued call %s fail: %v", queued[i].ID, err2)
			}
		}
	}
	return nil
}
