// flow_incident.go — 未知副作用扫描、处理项决定与证据验证（施工包 §5.7/§9.2/§9.2a）。
//
// outcome_unknown 的两条铁律：不执行原工具；不靠自由文本冒充证据。accept_evidence 本期
// 只认两类——file（path + SHA-256 程序核验）与 journal_result（同 run 同 toolCallId 的
// tool_result 行）。abandon 放弃整个 call。
package runengine

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"strings"
	"time"

	"github.com/cloudwego/eino/components/tool"
	"gorm.io/gorm"
)

// flowJournalUnknown 是一次扫描发现的一个未知工具结果。
type flowJournalUnknown struct {
	RunID      string
	JournalSeq int64
	ToolCallID string
	ToolName   string
	Args       string
}

// flowScanJournalUnknowns 扫一场 run 的账本：tool_call intent 没有对应 tool_result 的
// 全部登记（一个子 run 多个缺结果工具时全部登记，不后一个覆盖前一个）。
func (s *Store) flowScanJournalUnknowns(ctx context.Context, runID RunID) ([]flowJournalUnknown, error) {
	rows, err := s.JournalRows(ctx, runID)
	if err != nil {
		return nil, err
	}
	results := map[string]bool{}
	var unknowns []flowJournalUnknown
	for _, r := range rows {
		switch r.Role {
		case "tool_result":
			if r.ToolCallID != "" {
				results[r.ToolCallID] = true
			}
		case "tool_call":
			// 先记下来，最后统一筛（tool_result 可能出现在 tool_call 之前——ToolsNode 并行落账）。
		}
	}
	for _, r := range rows {
		if r.Role == "tool_call" && r.ToolCallID != "" && !results[r.ToolCallID] {
			unknowns = append(unknowns, flowJournalUnknown{
				RunID: string(runID), JournalSeq: r.Seq, ToolCallID: r.ToolCallID,
				ToolName: r.ToolName, Args: r.Args,
			})
		}
	}
	return unknowns, nil
}

// ResolveFlowCall 处理一个 call 的处理项（施工包 §5.7）。
// accept_evidence：仅该 incidentId pending→accepted，version+1，保存证据与验证；
// abandon：整 call 全部 pending 项标 abandoned，call=failed/outcome_abandoned。
// 两种决定都重新统计 pending：仍有 → needs_review 保持；全清 → paused（stopped 上保持 stopped）。
// resolve 从不自动 queued、不领取 driver、不恢复模型。
func (s *Store) ResolveFlowCall(ctx context.Context, p principal, flowID, callID string,
	req flowResolveRequest, mediaRoot string, _ *Store) (flowResolveData, error) {
	var out flowResolveData
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		f, err := s.flowVisibleTx(tx, p, flowID)
		if err != nil {
			return err
		}
		// 状态闸（施工包 §5.7）：stopped 上处理保持 stopped；stopping/succeeded/failed 拒绝。
		switch f.Status {
		case flowStatusNeedsReview, flowStatusStopped, flowStatusPaused:
		default:
			return errFlowStateConflict
		}
		var c FlowAgentCall
		if err := tx.Where("id = ? AND flow_id = ?", callID, flowID).Take(&c).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return errFlowCallNotFound
			}
			return err
		}
		if c.IncidentJSON == nil {
			return errFlowCallNotFound
		}
		var set incidentSet
		if err := json.Unmarshal([]byte(*c.IncidentJSON), &set); err != nil {
			return err
		}
		// 版本 CAS：req.IncidentVersion 必须等于当前 incident_version。
		if req.IncidentVersion != c.IncidentVersion {
			return errFlowIncidentStale
		}
		if req.Decision == "accept_evidence" {
			idx := -1
			for i, it := range set.Items {
				if it.IncidentID == req.IncidentID {
					idx = i
					break
				}
			}
			if idx < 0 {
				return errFlowCallNotFound
			}
			item := &set.Items[idx]
			if item.Status != "pending" {
				return errFlowStateConflict
			}
			injected, verify, rerr := s.verifyFlowEvidence(ctx, tx, f, c, item, req.Evidence, p, mediaRoot)
			if rerr != nil {
				// 任何接受证据失败都不改版本、不恢复模型。
				return errFlowStateConflict
			}
			now := time.Now().UTC()
			item.Status = "accepted"
			item.Decision = "accept_evidence"
			item.Evidence = req.Evidence
			item.Verification = verify
			item.InjectedResult = &injected
			item.ResolvedBy = p.UserID
			item.ResolvedAt = &now
			b, merr := json.Marshal(set)
			if merr != nil {
				return merr
			}
			res := tx.Model(&FlowAgentCall{}).
				Where("id = ? AND incident_version = ?", c.ID, c.IncidentVersion).
				Updates(map[string]any{
					"incident_json": string(b), "incident_version": c.IncidentVersion + 1,
					"updated_at": nowUTC(),
				})
			if res.Error != nil {
				return res.Error
			}
			if res.RowsAffected == 0 {
				return errFlowIncidentStale
			}
			if err := appendFlowEventTx(tx, flowID, flowEventIncidentResolved, &c.CallSeq, &c.CreatedStepSeq,
				item.ToolName, fmt.Sprintf(`{"incidentId":%q,"decision":"accept_evidence","kind":%q}`,
					item.IncidentID, verify.Kind)); err != nil {
				return err
			}
		} else {
			// abandon：整个 call 全部 pending 项标 abandoned；已接受项与证据保留。
			anyPending := false
			for i := range set.Items {
				if set.Items[i].Status == "pending" {
					anyPending = true
				}
			}
			if !anyPending {
				return errFlowStateConflict
			}
			now := time.Now().UTC()
			for i := range set.Items {
				if set.Items[i].Status == "pending" {
					set.Items[i].Status = "abandoned"
					set.Items[i].Decision = "abandon"
					set.Items[i].ResolvedBy = p.UserID
					set.Items[i].ResolvedAt = &now
				}
			}
			b, merr := json.Marshal(set)
			if merr != nil {
				return merr
			}
			res := tx.Model(&FlowAgentCall{}).
				Where("id = ? AND incident_version = ?", c.ID, c.IncidentVersion).
				Updates(map[string]any{
					"incident_json": string(b), "incident_version": c.IncidentVersion + 1,
					"status": flowCallFailed, "error_code": "outcome_abandoned",
					"error_message": "用户已放弃这次结果未知的调用",
					"result":        jsonStringLit(""),
					"result_revision": c.ResultRevision + 1,
					"finished_at": nowUTC(), "updated_at": nowUTC(),
				})
			if res.Error != nil {
				return res.Error
			}
			if res.RowsAffected == 0 {
				return errFlowIncidentStale
			}
			if err := appendFlowEventTx(tx, flowID, flowEventIncidentResolved, &c.CallSeq, &c.CreatedStepSeq,
				"abandon", `{"decision":"abandon"}`); err != nil {
				return err
			}
		}
		// 重新统计整个 Flow 的 pending（施工包 §5.7；Go 解析，不用 LIKE）。
		pending, perr := s.flowPendingIncidentCount(ctx, tx, flowID)
		if perr != nil {
			return perr
		}
		newStatus := f.Status
		if pending == 0 && f.Status == flowStatusNeedsReview {
			newStatus = flowStatusPaused
			if err := tx.Exec(
				`UPDATE flow_runs SET status = 'paused', updated_at = now() WHERE id = ? AND status = 'needs_review'`,
				flowID).Error; err != nil {
				return err
			}
		}
		// stopped 上处理决定保持 stopped；resolve 从不 queued。
		out = flowResolveData{
			FlowID: flowID, CallID: callID, Status: newStatus,
			IncidentVersion: c.IncidentVersion + 1,
		}
		return nil
	})
	return out, err
}

// verifyFlowEvidence 程序验证证据（施工包 §5.7）。文件先在事务外读，再在锁内重验；
// 自由文本与「路径相同本身」都不证明原工具成功。
func (s *Store) verifyFlowEvidence(ctx context.Context, tx *gorm.DB, f FlowRun, c FlowAgentCall,
	item *incidentItem, evidence json.RawMessage, p principal, mediaRoot string) (string, *incidentVerify, error) {
	var head struct {
		Kind string `json:"kind"`
	}
	if err := json.Unmarshal(evidence, &head); err != nil {
		return "", nil, err
	}
	switch head.Kind {
	case "file":
		var ev flowEvidenceFile
		if err := json.Unmarshal(evidence, &ev); err != nil {
			return "", nil, err
		}
		// 只用于未知工具为 write_file / edit_file（施工包 §5.7 第 1 类）。
		if item.ToolName != "write_file" && item.ToolName != "edit_file" {
			return "", nil, fmt.Errorf("file 证据只用于 write_file/edit_file")
		}
		// path 必须与 intent args 中的 path 完全相同。
		var intentArgs struct {
			Path string `json:"path"`
		}
		if len(item.Args) > 0 {
			_ = json.Unmarshal(item.Args, &intentArgs)
		}
		if intentArgs.Path == "" || ev.Path != intentArgs.Path {
			return "", nil, fmt.Errorf("file 证据的 path 与原调用不一致")
		}
		// 解析到同一项目 content 根内；事务外读文件、算哈希。
		sha, ferr := flowFileSHA256InProject(mediaRoot, f.TenantID, f.WorkspaceID, ev.Path)
		if ferr != nil {
			log.Printf("flow resolve: file 证据读取失败 flow=%s wid=%s path=%s: %v", f.ID, f.WorkspaceID, ev.Path, ferr)
			return "", nil, ferr
		}
		if sha != ev.SHA256 {
			log.Printf("flow resolve: 文件哈希不一致 flow=%s 实际=%s 证据=%s", f.ID, sha, ev.SHA256)
		}
		_ = tx // 锁已在调用方事务里持有（flow 行锁 → 锁内重验身份）
		if sha != ev.SHA256 {
			return "", nil, fmt.Errorf("文件哈希与证据不一致")
		}
		injected := fmt.Sprintf("原工具调用结果未知；当前文件 %s 的内容已按人工提交的证据核验（sha256=%s）。"+
			"不要自动重发原调用。", ev.Path, sha)
		return injected, &incidentVerify{
			Kind: "file", VerifiedAt: nowUTC().Format(time.RFC3339), VerifiedBy: p.UserID, SHA256: sha,
		}, nil
	case "journal_result":
		var ev flowEvidenceJournal
		if err := json.Unmarshal(evidence, &ev); err != nil {
			return "", nil, err
		}
		// 该行属于该子 run、同一 toolCallId、role=tool_result。
		var rows []RunJournal
		if err := tx.Raw(
			`SELECT * FROM run_journal WHERE run_id = ? AND seq = ? AND role = 'tool_result' AND tool_call_id = ?`,
			item.RunID, ev.JournalSeq, item.ToolCallID).Scan(&rows).Error; err != nil {
			return "", nil, err
		}
		if len(rows) == 0 {
			return "", nil, fmt.Errorf("journal_result 行不存在或不属于该调用")
		}
		return rows[0].Text, &incidentVerify{
			Kind: "journal_result", VerifiedAt: nowUTC().Format(time.RFC3339), VerifiedBy: p.UserID,
		}, nil
	}
	return "", nil, fmt.Errorf("证据类型不支持")
}

// flowFileSHA256InProject 解析 workspaces/<wid>/<path> 并计算 SHA-256（流式，不整读）。
// 路径越出项目 content 根 = 拒绝。
func flowFileSHA256InProject(mediaRoot, tenantID, workspaceID, relPath string) (string, error) {
	contentDir, _, err := ensureProjectLayout(mediaRoot, tenantID, workspaceID)
	if err != nil {
		return "", err
	}
	full, err := resolveInWorkspace(contentDir, relPath)
	if err != nil {
		return "", fmt.Errorf("文件路径不在项目内")
	}
	f, err := os.Open(full)
	if err != nil {
		return "", fmt.Errorf("读不到文件 %s", relPath)
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// assembleFlowAgentRun 用冻结快照装配一个 Flow 子 run（施工包 §2.3/§9.1）：
// 快照里的完整 instruction 与工具两态；模型 ref 执行时按当前租户重解析；
// 剔除 ask_user、计划审批、Task/DAG/Flow 创建与等待、同步委派与 resume_subagent；
// 不装 submit_task_result。恢复不重新读取已修改的 Agent 正文。
func (s *Server) assembleFlowAgentRun(ctx context.Context, p principal, l flowChildLaunch) (*RunProfile, *assembleError) {
	if s.worker == nil || s.worker.models == nil {
		return nil, failAssemble(409, codeModelUnavailable, "这个工作区的模型还不可用", errors.New("tenant models not configured"))
	}
	var f FlowRun
	if err := s.store.db.WithContext(ctx).Where("id = ?", l.FlowID).Take(&f).Error; err != nil {
		return nil, failAssemble(404, codeFlowMissing, "找不到这个 Flow", err)
	}
	var snap map[string]flowAgentSnapshotEntry
	if err := json.Unmarshal([]byte(f.AgentSnapshotJSON), &snap); err != nil {
		return nil, failAssemble(500, codeInternal, "服务暂时不可用，请再试一次", err)
	}
	entry, ok := snap[l.AgentName]
	if !ok {
		return nil, failAssemble(500, codeInternal, "服务暂时不可用，请再试一次",
			fmt.Errorf("快照里没有 %q", l.AgentName))
	}
	cfg, raw, err := s.store.RuntimeConfigRecord(ctx, p.TenantID)
	if err != nil {
		return nil, failAssemble(500, codeInternal, "服务暂时不可用，请再试一次", err)
	}
	secrets, err := unsealSecretMap(cfg.Secrets)
	if err != nil {
		return nil, failAssemble(500, codeInternal, "服务暂时不可用，请再试一次", err)
	}
	// 执行时重新解析当前租户中与 modelRef 对应的连接与密钥（快照不存密钥）。
	ref := strings.TrimSpace(entry.ModelRef)
	if ref == "" || isInheritRef(ref) {
		ref = effectiveModelRef("", cfg.ModelRef, s.worker.models.RootRef())
	}
	built, _, err := s.worker.models.Resolve(ctx, p.TenantID, ref, raw, secrets)
	if err != nil {
		return nil, failAssemble(409, codeModelUnavailable, "这个工作区的模型还不可用", err)
	}
	// 工具池：冻结基座按快照两态过滤，再剔除 Flow 子执行不许拥有的面。
	spec := AgentSpec{
		Name: entry.Name, Description: entry.Description, Prompt: entry.Instruction,
		Tools: entry.Tools, ExcludeTools: entry.ExcludeTools,
	}
	pool, terr := resolveToolPool(ctx, spec, s.worker.flowAgentExecutorBase(ctx, nil))
	if terr != nil {
		return nil, failAssemble(500, codeInternal, "服务暂时不可用，请再试一次",
			fmt.Errorf("call %s 工具解析失败: %w", l.CallID, terr))
	}
	return &RunProfile{
		TenantID: p.TenantID, UserID: p.UserID,
		ModelRef: built.Ref, Model: built.Chat, Translator: TranslatorFor(built.Protocol),
		Instruction: flowInstructionWithOutputSchema(entry.Instruction, l.OptionsJSON), Tools: pool,
		ConfigVer: configVersion(raw), KeyFP: built.KeyFP, Provider: built.Provider,
		Vision: built.Vision,
		Resolver: tenantResolver{models: s.worker.models, tenantID: p.TenantID, raw: raw, secrets: secrets},
	}, nil
}

// flowInstructionWithOutputSchema 在子 Agent 系统指令末尾追加 outputSchema 约束（施工包 §9.1）。
// 只追加可执行约束，不把 schema 当成“希望模型遵守”的普通提示：Go 在结果进入成功前
// 仍会用 parseStrictJSONText + validateFlowSchemaValue 程序校验。没有 schema 或 options
// 不合法时原样返回，不改变无 schema 调用的行为。
func flowInstructionWithOutputSchema(instruction, optionsJSON string) string {
	var opt struct {
		OutputSchema json.RawMessage `json:"outputSchema"`
	}
	if strings.TrimSpace(optionsJSON) == "" || json.Unmarshal([]byte(optionsJSON), &opt) != nil {
		return instruction
	}
	schema := strings.TrimSpace(string(opt.OutputSchema))
	if schema == "" || schema == "null" {
		return instruction
	}
	var b strings.Builder
	b.WriteString(strings.TrimSpace(instruction))
	b.WriteString("\n\n你的最终回复必须是一个符合下面 JSON Schema 的严格 JSON 值。")
	b.WriteString("不要使用 Markdown 代码围栏（不要出现 ``` 或 ```json），不要解释文字，")
	b.WriteString("不要输出第二个 JSON 值；第一个非空白字符必须是 { 或 [。\n")
	b.WriteString("JSON Schema:\n")
	b.WriteString(schema)
	return b.String()
}

// flowAgentExecutorBase 是 Flow 子执行的工具基座：冻结池减去禁用面（施工包 §2.3）。
// 不含 submit_task_result（Flow 子 Agent 不创建 Task、不写交接摘要）。
var flowAgentForbiddenTools = map[string]bool{
	"ask_user": true, "enter_plan_mode": true, "submit_plan": true,
	"delegate_task": true, "create_orchestration": true, "create_successor_orchestration": true,
	"revise_orchestration": true, "continue_orchestration": true,
	"wait_task": true, "resume_subagent": true, "start_flow": true,
}

func (w *Worker) flowAgentExecutorBase(ctx context.Context, mcpTools []tool.BaseTool) []tool.BaseTool {
	base := make([]tool.BaseTool, 0, len(w.tools))
	for _, t := range w.tools {
		info, err := t.Info(ctx)
		if err != nil {
			continue
		}
		if flowAgentForbiddenTools[info.Name] {
			continue
		}
		base = append(base, t)
	}
	base = dropMemoryAndSearchTools(ctx, base)
	base = dropSkillTools(ctx, base)
	return base
}
