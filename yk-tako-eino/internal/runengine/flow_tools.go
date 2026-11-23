// flow_tools.go — start_flow 工具与 Flow 规划装配（施工包 §5.2/§5.2a/§2.3）。
//
// start_flow 只出现在 executionMode=flow 的规划 run；工具入参不含 tenant/user/workspace
// /sourceRunId、模型 ref、工具白名单或文件路径策略——归属全部从服务端 context 取，
// 幂等键取 compose.GetToolCallID。规划 run 使用专用 Instruction **替换**默认正文，
// 不叠加 Todo/问答/Plan/技能/委派的操作提示。
package runengine

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strings"

	"github.com/cloudwego/eino/components/tool"
	"github.com/cloudwego/eino/compose"
	"github.com/cloudwego/eino/schema"
	"gorm.io/gorm"
)

// flowPlanningPrompt 是 Flow 规划 run 的专用系统指令正文（施工包 §5.2 全文引用）。
// 装配时只保留平台安全约束、团队约束、记忆上下文与可见 Agent 目录，不拼入
// taskBoardPrompt/askUserPrompt/planPrompt/executionModePrompt。
const flowPlanningPrompt = `你在为后台 Dynamic Workflow 编写一份不可变 JavaScript，不是在当前 run 里执行工作。
用 agent(prompt,{agent,key,label,outputSchema}) 调用 allowAgents 中的普通 Agent；
agent 返回 Promise。直接 await 的业务失败是 FlowAgentError，可用 try/catch；
parallel(thunks) 与 pipeline(items,mapper,{concurrency}) 等整组收拢后逐项返回
{ok:true,value} 或 {ok:false,error}；成功的 value:null 仍是成功。
outputSchema 只约束子 Agent 最终 JSON 输出；缺省返回文本。需要脚本读取字段时显式给出。
用 args 读取创建参数；用 phase(name) 和 log(text) 留展示记录。
不得使用 import/require、Node 全局、文件、shell、网络、数据库、计时器、Date.now、
Math.random、eval 或 Function。需要时间和随机值时从 args 读取。
return 前必须 await/收拢所有已发起调用与 Promise.race 输家；不要留下未处理 rejection。
最终返回单个严格 JSON 值。脚本创建后不能修改，因此把循环、分支、失败处理和停止条件写完整。
调用 start_flow 提交 goal/script/args/allowAgents。拿到 flowId 后结束规划，只告诉用户后台已开始，
不要继续执行 Flow 中的工作。`

// startFlowToolName 是 Flow 规划 run 的唯一工具名。
const startFlowToolName = "start_flow"

// flowAgentCatalog 为规划指令拼一段「当前用户可见且可调用的普通 Agent 名字与描述目录」。
// 只列 runtime=agent 的普通 Agent（subagent / flow 不在列——Flow 不能嵌套）。
func (s *Store) flowAgentCatalog(ctx context.Context, tenantID, userID string) (string, []EffectiveAgent, error) {
	rows, err := s.ListEffectiveAgents(ctx, tenantID, userID, "agent")
	if err != nil {
		return "", nil, err
	}
	if len(rows) == 0 {
		return "", rows, nil
	}
	var b strings.Builder
	b.WriteString("<available_agents>\n")
	for _, r := range rows {
		desc := strings.ReplaceAll(r.Description, "\n", " ")
		fmt.Fprintf(&b, "- %s: %s\n", r.Name, desc)
	}
	b.WriteString("</available_agents>")
	return b.String(), rows, nil
}

// assembleFlowPlanningRun 组规划 run 的 profile：专用 Instruction 替换默认正文 +
// 工具面只有 start_flow。MCP / 子代理委派 / 技能目录 / 看板提示都不进入。
// 首次运行与 RunResume 使用同一分支（resumeRun 的 flow 分支也调这里）。
func (s *Server) assembleFlowPlanningRun(ctx context.Context, p principal, agentID string) (*RunProfile, *assembleError) {
	if s.worker == nil || s.worker.models == nil {
		return nil, failAssemble(0, codeModelUnavailable, "这个工作区的模型还不可用", errors.New("tenant models not configured"))
	}
	cfg, raw, err := s.store.RuntimeConfigRecord(ctx, p.TenantID)
	if err != nil {
		return nil, failAssemble(500, codeInternal, "服务暂时不可用，请再试一次", err)
	}
	secrets, err := unsealSecretMap(cfg.Secrets)
	if err != nil {
		return nil, failAssemble(500, codeInternal, "服务暂时不可用，请再试一次", err)
	}
	// 规划 run 的模型：显式绑定助手可用其模型档；否则租户默认。
	ref := ""
	agentEffective := EffectiveAgent{}
	if agentID != "" {
		row, rerr := s.store.ResolveRunAgent(ctx, p.TenantID, p.UserID, agentID)
		if rerr != nil {
			if errors.Is(rerr, ErrAgentNotFound) {
				return nil, failAssemble(404, codeAgentMissing, "找不到这个助手", rerr)
			}
			return nil, failAssemble(500, codeInternal, "服务暂时不可用，请再试一次", rerr)
		}
		if row.Kind == "subagent" {
			return nil, failAssemble(404, codeAgentMissing, "找不到这个助手", ErrAgentNotFound)
		}
		agentEffective = row
		ref = row.ModelRef
	}
	ref = effectiveModelRef(ref, cfg.ModelRef, s.worker.models.RootRef())
	built, _, err := s.worker.models.Resolve(ctx, p.TenantID, ref, raw, secrets)
	if err != nil {
		return nil, failAssemble(409, codeModelUnavailable, "这个工作区的模型还不可用", err)
	}
	// 工具面只有 start_flow（施工包 §2.3 flow 分支）。
	st, terr := newStartFlowTool(s)
	if terr != nil {
		return nil, failAssemble(500, codeInternal, "服务暂时不可用，请再试一次", terr)
	}
	// Instruction = 专用规划提示词 **替换** 默认正文；保留团队约束与可见 Agent 目录。
	instruction := flowPlanningPrompt
	if team := teamInstructionsSection(s.store.teamInstructionsFor(ctx)); team != "" {
		instruction = instruction + "\n\n" + team
	}
	catalog, agents, cerr := s.store.flowAgentCatalog(ctx, p.TenantID, p.UserID)
	if cerr != nil {
		return nil, failAssemble(500, codeInternal, "服务暂时不可用，请再试一次", cerr)
	}
	if catalog != "" {
		instruction = instruction + "\n\n" + catalog
	}
	_ = agents
	return &RunProfile{
		TenantID: p.TenantID, UserID: p.UserID, AgentID: agentEffective.ID,
		ModelRef: built.Ref, Model: built.Chat, Translator: TranslatorFor(built.Protocol),
		Instruction: instruction, Tools: []tool.BaseTool{st},
		ConfigVer: configVersion(raw), KeyFP: built.KeyFP, Provider: built.Provider,
		Vision: built.Vision,
		Resolver: tenantResolver{models: s.worker.models, tenantID: p.TenantID, raw: raw, secrets: secrets},
	}, nil
}

// freezeAgentSnapshot 冻结 allowAgents 名单里每个普通 Agent 的规格
// （施工包 §6.2 agent_snapshot_json：name/description/instruction/modelRef/tools/excludeTools）。
// instruction 含规格正文 + 团队指令；密钥、模型对象、MCP 连接一律不进快照。
// 执行时按 modelRef 重新解析当前租户的连接与密钥。
func (s *Store) freezeAgentSnapshot(ctx context.Context, tenantID, userID string, allow []string) (string, error) {
	specs, err := s.EffectiveSubagentSpecs(ctx, tenantID, userID)
	if err != nil {
		return "", err
	}
	byName := map[string]AgentSpec{}
	for _, sp := range specs {
		byName[sp.Name] = sp
	}
	snap := map[string]flowAgentSnapshotEntry{}
	for _, name := range allow {
		sp, ok := byName[name]
		if !ok {
			return "", fmt.Errorf("allowAgents 里的 %q 不是可见的普通 Agent", name)
		}
		instruction := sp.Prompt
		if team := teamInstructionsSection(s.teamInstructionsFor(ctx)); team != "" {
			instruction = instruction + "\n\n" + team
		}
		snap[name] = flowAgentSnapshotEntry{
			Name:         sp.Name,
			Description:  sp.Description,
			Instruction:  instruction,
			ModelRef:     sp.Model,
			Tools:        sp.Tools,
			ExcludeTools: sp.ExcludeTools,
		}
	}
	b, err := json.Marshal(snap)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

// flowAgentSnapshotEntry 是 agent_snapshot_json 的一项（施工包 §6.2）。
type flowAgentSnapshotEntry struct {
	Name         string    `json:"name"`
	Description  string    `json:"description"`
	Instruction  string    `json:"instruction"`
	ModelRef     string    `json:"modelRef"`
	Tools        *[]string `json:"tools"`
	ExcludeTools *[]string `json:"excludeTools"`
}

// startFlowArgs 是 start_flow 的入参形状（施工包 §5.2）。
type startFlowArgs struct {
	Goal        string          `json:"goal"`
	Script      string          `json:"script"`
	Args        json.RawMessage `json:"args"`
	AllowAgents []string        `json:"allowAgents"`
}

// flowStartResult 是工具成功回执（JSON 文本，不是 HTTP 响应）。
type flowStartResult struct {
	FlowID string `json:"flowId"`
	Status string `json:"status"`
}

// startFlowTool 实现 start_flow：校验 → 预检 → 冻结快照 → 幂等创建。
type startFlowTool struct {
	store  *Store
	server *Server
	info   *schema.ToolInfo
}

func newStartFlowTool(s *Server) (tool.BaseTool, error) {
	return &startFlowTool{
		store:  s.store,
		server: s,
		info: &schema.ToolInfo{
			Name: startFlowToolName,
			Desc: "创建一个后台 Dynamic Workflow（Flow）：提交目标、一份不可变的受限 JavaScript、" +
				"创建参数与允许调用的普通 Agent 名单。脚本由引擎在沙箱里执行，每个 agent() 调用" +
				"由引擎启动一个普通子代理；拿到 flowId 后立即结束规划，只告诉用户后台已开始。",
			ParamsOneOf: schema.NewParamsOneOfByParams(map[string]*schema.ParameterInfo{
				"goal":        {Desc: "这次 Flow 要达成的目标（一句话）", Required: true, Type: schema.String},
				"script":      {Desc: "不可变的受限 JavaScript，支持 agent/parallel/pipeline/phase/log/args", Required: true, Type: schema.String},
				"args":        {Desc: "脚本里通过 args 读取的创建参数（JSON 值，可省）", Required: false, Type: schema.Object},
				"allowAgents": {Desc: "允许脚本调用的普通 Agent 名字数组（1..16 个，去重）", Required: true, Type: schema.Array},
			}),
		},
	}, nil
}

func (t *startFlowTool) Info(context.Context) (*schema.ToolInfo, error) { return t.info, nil }

// InvokableRun 校验与创建（施工包 §5.2 规则全文）。失败给模型一句可操作人话；
// PG/归属等宿主故障原样上抛（不得伪装成成功创建）。
func (t *startFlowTool) InvokableRun(ctx context.Context, args string, _ ...tool.Option) (string, error) {
	var in startFlowArgs
	if err := json.Unmarshal([]byte(args), &in); err != nil {
		return "错误：start_flow 参数不是合法 JSON，请按 goal/script/args/allowAgents 四个字段重新提交。", nil
	}
	if reason := validateStartFlowArgs(in); reason != "" {
		return "错误：" + reason, nil
	}
	p, ok := principalFromCtx(ctx)
	if !ok || p.TenantID == "" {
		return "", errors.New("start_flow: 调用上下文没有身份（宿主故障）")
	}
	target, ok := journalTargetFrom(ctx)
	if !ok {
		return "", errors.New("start_flow: 调用上下文没有 run 归属（宿主故障）")
	}
	// 接管后旧执行代不得再创建 Flow（施工包 §5.2a 第 4 条 / §5.2「旧 epoch 晚提交」）：
	// 工具所在 run 的 lease_epoch 必须仍等于本执行者的令牌，且 run 仍活着。
	if err := t.store.assertFlowCreatorAlive(ctx, target); err != nil {
		return "错误：这次规划 run 的执行权已经被接管，不能再创建 Flow。结束本轮，不要重试。", nil
	}
	callKey := compose.GetToolCallID(ctx)
	if callKey == "" {
		return "", errors.New("start_flow: 拿不到工具调用 id（宿主故障）")
	}
	// 运行环境预检（施工包 §3/§5.8 120105）：Node / QuickJS / runner / 沙箱。
	if t.server.flowCtl == nil {
		return "错误：Flow 运行环境在本机不可用（Node/QuickJS/沙箱缺失），请稍后再试。", nil
	}
	if err := t.server.flowCtl.Precheck(); err != nil {
		return "错误：Flow 运行环境不可用（" + err.Error() + "），请稍后再试。", nil
	}
	// Agent 可见性 + 快照冻结。
	snap, err := t.store.freezeAgentSnapshot(ctx, p.TenantID, p.UserID, in.AllowAgents)
	if err != nil {
		return "错误：" + err.Error() + "。请修改 allowAgents 后重试。", nil
	}
	// args 规范化 JSON（对象键序不参与语义；数组顺序保留）。
	argsNorm, err := normalizeFlowArgsJSON(in.Args)
	if err != nil {
		return "错误：args 必须是一个合法 JSON 值（" + err.Error() + "）。", nil
	}
	flowID, conflict, err := t.store.CreateFlow(ctx, p, target.runID, callKey, in, argsNorm, snap)
	if err != nil {
		return "", fmt.Errorf("start_flow: 创建失败（宿主故障）: %w", err)
	}
	if conflict {
		return "错误：这个创建键已经用于另一个 Flow（同一次工具调用的重复提交内容不同）。结束规划，不要重试。", nil
	}
	t.store.PublishEvent(context.WithoutCancel(ctx), p.TenantID, eventFlowsChanged, flowID)
	t.store.PublishTaskWake(context.WithoutCancel(ctx), p.TenantID, "flow_created", flowID)
	out, _ := json.Marshal(flowStartResult{FlowID: flowID, Status: flowStatusQueued})
	return string(out), nil
}

// validateStartFlowArgs 形状与上限校验（施工包 §5.2/§10.1）。
func validateStartFlowArgs(in startFlowArgs) string {
	if len([]rune(in.Goal)) == 0 || len(in.Goal) > flowMaxGoalBytes {
		return "goal 必填且不超过 8KiB。"
	}
	if in.Script == "" || len(in.Script) > flowMaxScriptBytes {
		return "script 必填且不超过 64KiB。"
	}
	if len(in.AllowAgents) == 0 || len(in.AllowAgents) > 16 {
		return "allowAgents 必须是非空的普通 Agent 名字数组（最多 16 个）。"
	}
	seen := map[string]bool{}
	for _, name := range in.AllowAgents {
		if !validAgentName(name) {
			return "allowAgents 里有不合法的名字：" + name + "。"
		}
		if seen[name] {
			return "allowAgents 里有重复的名字：" + name + "。"
		}
		seen[name] = true
	}
	if len(in.Args) > flowMaxArgsBytes {
		return "args 超过 64KiB 上限。"
	}
	return ""
}

// normalizeFlowArgsJSON 把 args 规范成 JSON 文本（缺省 "null"？——缺省 {}）。
// 规范化 = 重新序列化，非有限数 / 嵌套超深拒绝。
func normalizeFlowArgsJSON(raw json.RawMessage) (string, error) {
	if len(raw) == 0 {
		return "{}", nil
	}
	v, kind, err := parseStrictJSONText(string(raw), flowMaxJSONDepth)
	if err != nil {
		return "", err
	}
	_ = kind
	norm, err := normalizeJSONValue(v, 0)
	if err != nil {
		return "", err
	}
	b, err := json.Marshal(norm)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

// CreateFlow 幂等创建（施工包 §5.2）：同一 (source_run_id, create_idempotency_key) 重打，
// 逐项比较 goal/script/args/allowAgents；相同返回原 Flow，不同回幂等冲突（不新建）。
// 注意：创建事务必须带「run 仍持有执行权」检查（施工包 §5.2a 第 4 条：接管后旧 epoch
// 不得再提交创建）。
func (s *Store) CreateFlow(ctx context.Context, p principal, sourceRun RunID, callKey string,
	in startFlowArgs, argsNorm, snapshot string) (string, bool, error) {
	var flowID string
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// 归属：从 run → session 取 workspace/tenant/user（不从请求或模型参数接受）。
		var src struct {
			TenantID    string
			UserID      string
			WorkspaceID *string
			Epoch       int64
			Status      string
		}
		if err := tx.Raw(`
SELECT r.lease_epoch AS epoch, r.status, s.tenant_id, s.user_id, s.workspace_id
  FROM runs r JOIN sessions s ON s.id = r.session_id WHERE r.id = ?`, sourceRun).Scan(&src).Error; err != nil {
			return err
		}
		if src.TenantID == "" {
			return errors.New("start_flow: 来源 run 归属丢失")
		}
		if src.Status != "running" || src.Epoch == 0 {
			return errors.New("start_flow: 来源 run 不在执行中")
		}
		// 幂等：先查同键。
		var existing []FlowRun
		if err := tx.Raw(
			`SELECT * FROM flow_runs WHERE source_run_id = ? AND create_idempotency_key = ?`,
			sourceRun, callKey).Scan(&existing).Error; err != nil {
			return err
		}
		if len(existing) > 0 {
			f := existing[0]
			same := f.Goal == in.Goal && f.Script == in.Script && f.ArgsJSON == argsNorm
			var oldAllow []string
			_ = json.Unmarshal([]byte(f.AllowAgents), &oldAllow)
			same = same && flowStringSliceEqual(oldAllow, in.AllowAgents)
			if same {
				flowID = f.ID
				return nil
			}
			return errFlowCreateUsed
		}
		id, err := newFlowID()
		if err != nil {
			return err
		}
		allowJSON, _ := json.Marshal(in.AllowAgents)
		wid := src.WorkspaceID
		if wid == nil || *wid == "" {
			// 会话没挂项目时落到默认工作区（与 AcquireRun 同一条纪律）。
			ws, werr := findDefaultWorkspace(tx, src.TenantID, src.UserID)
			if werr != nil {
				return werr
			}
			if ws.ID == "" {
				return errors.New("start_flow: 来源会话没有可用项目")
			}
			wid = &ws.ID
		}
		allowText := string(allowJSON)
		if err := tx.Exec(
			`INSERT INTO flow_runs (id, tenant_id, user_id, workspace_id, source_kind,
			   source_session_id, source_run_id, create_idempotency_key, goal, status,
			   script, args_json, allow_agents, agent_snapshot_json, created_at, updated_at)
			 VALUES (?, ?, ?, ?, 'flow_slash',
			   (SELECT session_id FROM runs WHERE id = ?), ?, ?, ?, 'queued', ?, ?, ?, ?, now(), now())`,
			id, src.TenantID, src.UserID, *wid, sourceRun, sourceRun, callKey,
			in.Goal, in.Script, argsNorm, allowText, snapshot).Error; err != nil {
			if isUniqueViolation(err) {
				// 并发重打：回读比对。
				var again []FlowRun
				if qerr := tx.Raw(
					`SELECT * FROM flow_runs WHERE source_run_id = ? AND create_idempotency_key = ?`,
					sourceRun, callKey).Scan(&again).Error; qerr == nil && len(again) > 0 {
					f := again[0]
					same := f.Goal == in.Goal && f.Script == in.Script && f.ArgsJSON == argsNorm
					var oldAllow []string
					_ = json.Unmarshal([]byte(f.AllowAgents), &oldAllow)
					same = same && flowStringSliceEqual(oldAllow, in.AllowAgents)
					if same {
						flowID = f.ID
						return nil
					}
				}
				return errFlowCreateUsed
			}
			return err
		}
		flowID = id
		return nil
	})
	if errors.Is(err, errFlowCreateUsed) {
		return "", true, nil
	}
	if err != nil {
		log.Printf("start_flow create: %v", err)
		return "", false, err
	}
	return flowID, false, nil
}

func flowStringSliceEqual(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// flowScriptFingerprint 是脚本的稳定指纹（诊断日志用，不参与重放比对——施工包 §8.5
// 明确不做原文 hash）。
func flowScriptFingerprint(script string) string {
	sum := sha256.Sum256([]byte(script))
	return hex.EncodeToString(sum[:8])
}


// flowRepairStartFlowReceipts 是规划 run 恢复的回执补写分支（施工包 §5.2a）。
// 仅对 execution_mode=flow 的用户规划 run：正常 ClaimResume 成功后、replayJournal 之前，
// 程序检查账本中缺 tool_result 的 start_flow，按原 toolCallId 查回创建事实：
//   - 命中：在新 epoch 下追加该原 toolCallId 的恢复 tool_result（创建成功回执，queued 表示
//     创建时已入队）；不等待 Flow 完成、不接管 driver、不新建 Flow；
//   - 未命中：持久创建事务没有提交——注入明确的「这次调用没有创建 Flow」失败回执，
//     不报成副作用未知，也不由恢复程序自动再建；
//   - 数据库读写失败：返回错误，调用方按现有恢复补偿 AbandonClaim，不启动模型。
// 返回值 repaired 表示补写了几条；已有原 toolCallId 的 tool_result 不重复追加。
func (s *Store) flowRepairStartFlowReceipts(ctx context.Context, runID RunID, epoch int64) (int, error) {
	repaired := 0
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		rows, err := s.JournalRows(ctx, runID)
		if err != nil {
			return err
		}
		results := map[string]bool{}
		for _, r := range rows {
			if r.Role == "tool_result" && r.ToolCallID != "" {
				results[r.ToolCallID] = true
			}
		}
		for _, r := range rows {
			if r.Role != "tool_call" || r.ToolName != startFlowToolName || r.ToolCallID == "" {
				continue
			}
			if results[r.ToolCallID] {
				continue // 已有回执，不重复追加（补写后再次崩溃的窗口）
			}
			// 按 (source_run_id, create_idempotency_key) 查 Flow 并核对原入参（P1-11：
			// 只按 key 命中就回成功会掩盖「同键不同内容」的幂等冲突）。
			var flows []FlowRun
			if err := tx.Raw(
				`SELECT * FROM flow_runs WHERE source_run_id = ? AND create_idempotency_key = ?`,
				runID, r.ToolCallID).Scan(&flows).Error; err != nil {
				return err
			}
			var text string
			if len(flows) > 0 {
				if !flowIntentMatchesRow(r.Args, flows[0]) {
					text = "错误：这次 start_flow 调用命中了创建键，但提交的 goal/script/args/allowAgents " +
						"与已存在的 Flow 不一致（幂等冲突）。不要重试；结束本轮并向用户说明。"
				} else {
					out, _ := json.Marshal(flowStartResult{FlowID: flows[0].ID, Status: flowStatusQueued})
					text = string(out)
				}
			} else {
				text = "错误：这次 start_flow 调用没有创建 Flow（创建事务在进程崩溃前没有提交）。" +
					"引擎不会自动重试。需要的话请重新提交一次完整的 start_flow。"
			}
			if err := tx.Exec(
				`INSERT INTO run_journal (run_id, epoch, role, text, tool_calls, tool_call_id, tool_name, args, model, usage, created_at)
				 VALUES (?, ?, 'tool_result', ?, '', ?, 'start_flow', '', '', '', now())`,
				runID, epoch, text, r.ToolCallID).Error; err != nil {
				return err
			}
			repaired++
		}
		return nil
	})
	return repaired, err
}

// assertFlowCreatorAlive 校验工具所在规划 run 仍归本执行代所有（施工包 §5.2a 第 4 条）：
// 接管发生后 lease_epoch 递增，旧代拿到的 journalTarget.epoch 必然失配——此时任何
// start_flow 创建都必须拒绝，不能让旧执行者在接管后晚提交创建。
func (s *Store) assertFlowCreatorAlive(ctx context.Context, target journalTarget) error {
	var row struct {
		Epoch  int64
		Status string
	}
	res := s.db.WithContext(ctx).Raw(
		`SELECT lease_epoch AS epoch, status FROM runs WHERE id = ?`, target.runID).Scan(&row)
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return errors.New("source run missing")
	}
	if row.Status != "running" || row.Epoch != target.epoch {
		return fmt.Errorf("stale execution epoch: row epoch=%d tool epoch=%d status=%s",
			row.Epoch, target.epoch, row.Status)
	}
	return nil
}

// flowIntentMatchesRow 比较原 tool_call 入参（args JSON）与持久 Flow 行是否一致
// （P1-11：goal/script/args/allowAgents 四项逐项比，args 用规范化文本比）。
func flowIntentMatchesRow(intentArgs string, f FlowRun) bool {
	var in startFlowArgs
	if err := json.Unmarshal([]byte(intentArgs), &in); err != nil {
		return false
	}
	if in.Goal != f.Goal || in.Script != f.Script {
		return false
	}
	var oldAllow []string
	if err := json.Unmarshal([]byte(f.AllowAgents), &oldAllow); err != nil {
		return false
	}
	if !flowStringSliceEqual(oldAllow, in.AllowAgents) {
		return false
	}
	norm, err := normalizeFlowArgsJSON(in.Args)
	if err != nil {
		return false
	}
	// 库里的 args 也是规范化 JSON；再规范化一次消除构造路径差异（键序）。
	rowNorm, err := normalizeFlowArgsJSON(json.RawMessage(f.ArgsJSON))
	if err != nil {
		return false
	}
	return norm == rowNorm
}
