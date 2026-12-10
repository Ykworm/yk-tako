// flow_tools.go — start_flow 工具与 Flow 规划装配（施工包 §5.2/§5.2a/§2.3）。
//
// start_flow 只出现在 executionMode=flow 的规划 run；工具入参不含 tenant/user/workspace
// /sourceRunId、模型 ref、工具白名单或文件路径策略——归属全部从服务端 context 取，
// 幂等键取 compose.GetToolCallID。规划 run 使用专用 Instruction **替换**默认正文，
// 不叠加 Todo/问答/Plan/技能/委派的操作提示。
package flow

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/cloudwego/eino/components/tool"
	"github.com/cloudwego/eino/compose"
	"github.com/cloudwego/eino/schema"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"yk-tako-eino/internal/flowhost"
	"yk-tako-eino/internal/runengine"
)

// flowPlanningPrompt 是 Flow 规划 run 的专用系统指令正文（施工包 §5.2 全文引用）。
// 装配时只保留平台安全约束、团队约束、记忆上下文与可见 Agent 目录，不拼入
// taskBoardPrompt/askUserPrompt/planPrompt/executionModePrompt。
const flowPlanningPrompt = `你在为后台 Dynamic Workflow 编写一份不可变 Starlark 脚本，不是在当前 run 里执行工作。
用 agent(prompt, agent="researcher", key="collect", label="收集", outputSchema={...}) 调用 allowAgents 中的普通 Agent。
agent() 直接返回业务值：有 outputSchema 时就是那个 JSON 对象（例如 plan["topics"]），没有外层 value 信封，禁止写 plan["value"]。
整组并行用 map_agent(["提示词一", "提示词二"], agent="researcher", concurrency=4)；Driver 收齐整组后才受理，按输入顺序返回结果对象列表。
map_agent 没有 label= 或 key= 单数参数；要给每项标注或定键，用 labels=["标注一", "标注二"]、keys=["键一", "键二"]（长度必须等于 prompts），或把每项写成字典 {"prompt": "提示词", "key": "键", "label": "标注"}（字段只允许 prompt/key/label/schema）。
只有 map_agent 的每一项才是结果对象（callId、callSeq、agent、key、label、value）；业务正文在 value 里，用 drafts[i]["value"] 取值，需要认人时用 callId／callSeq。
业务调用失败会停止脚本；失败后已在运行的调用会收尾，尚未创建的后续调用不会执行。
outputSchema 使用有界 JSON Schema 子集；需要脚本读取字段时显式给出。map_agent 成功项的 value 可以是 null。
Starlark 字典键必须是字符串字面量：写 "type":"object"、"properties":{...}，禁止裸写 type / properties（那会变成未定义名字，开跑前检查直接拒收）。示例：outputSchema={"type":"object","properties":{"topics":{"type":"array"}},"required":["topics"]}。
用 args 读取创建参数；用 phase(name) 和 log(text) 留展示记录；len/range/str/json.encode/json.decode 可用。
数字或对象拼进字符串优先用 json.encode(x)；str(x) 也可以（只做转字符串）。
不得使用 while/load、文件、shell、网络、数据库、计时器或随机数。需要时间和随机值时从 args 读取。
脚本必须恰好有一个顶层 result 赋值，不能再次赋值 result。字符串 result 按原文保存，其他值用 JSON 保存。
脚本创建后不能修改，因此把循环、分支和停止条件写完整。调用 start_flow 提交 goal/script/args/allowAgents。
拿到 flowId 后结束规划，只告诉用户后台已开始，不要继续执行 Flow 中的工作。`

func ValidateFlowScript(script string, allowAgents []string) error {
	if len(script) > flowMaxScriptBytes {
		return fmt.Errorf("脚本超过 %d 字节", flowMaxScriptBytes)
	}
	if len(allowAgents) > FlowMaxConcurrentCalls {
		return fmt.Errorf("allowAgents 超过 %d 项", FlowMaxConcurrentCalls)
	}
	if err := flowhost.ValidateFlowScript(script); err != nil {
		return err
	}
	return flowhost.StaticAgentChecks(script)
}

// flowAgentCatalog 为规划指令拼一段「当前用户可见且可调用的普通 Agent 名字与描述目录」。
// 只列 runtime=agent 的普通 Agent（subagent / flow 不在列——Flow 不能嵌套）。
func (s *Store) flowAgentCatalog(ctx context.Context, tenantID, userID string) (string, []runengine.EffectiveAgent, error) {
	rows, err := s.core.ListEffectiveAgents(ctx, tenantID, userID, "agent")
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

// AssembleFlowPlanningRun 组规划 run 的 profile：专用 Instruction 替换默认正文 +
// 工具面只有 start_flow。MCP / 子代理委派 / 技能目录 / 看板提示都不进入。
// 首次运行与 RunResume 使用同一分支（resumeRun 的 flow 分支也调这里）。
func (s *Handlers) AssembleFlowPlanningRun(ctx context.Context, p runengine.Principal, agentID string) (*runengine.RunProfile, *runengine.AssembleError) {
	if s.models == nil {
		return nil, runengine.FailAssemble(0, runengine.CodeModelUnavailable, "这个工作区的模型还不可用", errors.New("tenant models not configured"))
	}
	cfg, raw, err := s.core.RuntimeConfigRecord(ctx, p.TenantID)
	if err != nil {
		return nil, runengine.FailAssemble(500, runengine.CodeInternal, "服务暂时不可用，请再试一次", err)
	}
	secrets, err := runengine.UnsealSecretMap(cfg.Secrets)
	if err != nil {
		return nil, runengine.FailAssemble(500, runengine.CodeInternal, "服务暂时不可用，请再试一次", err)
	}
	// 规划 run 的模型：显式绑定助手可用其模型档；否则租户默认。
	ref := ""
	agentEffective := runengine.EffectiveAgent{}
	if agentID != "" {
		row, rerr := s.core.ResolveRunAgent(ctx, p.TenantID, p.UserID, agentID)
		if rerr != nil {
			if errors.Is(rerr, runengine.ErrAgentNotFound) {
				return nil, runengine.FailAssemble(404, runengine.CodeAgentMissing, "找不到这个助手", rerr)
			}
			return nil, runengine.FailAssemble(500, runengine.CodeInternal, "服务暂时不可用，请再试一次", rerr)
		}
		if row.Kind == "subagent" {
			return nil, runengine.FailAssemble(404, runengine.CodeAgentMissing, "找不到这个助手", runengine.ErrAgentNotFound)
		}
		agentEffective = row
		ref = row.ModelRef
	}
	built, _, err := s.models.ResolveAgent(ctx, p.TenantID, p.UserID, ref, cfg.ModelRef, raw, secrets)
	if err != nil {
		return nil, runengine.FailAssemble(409, runengine.CodeModelUnavailable, "这个工作区的模型还不可用", err)
	}
	// 工具面只有 start_flow（施工包 §2.3 flow 分支）。
	st, terr := NewStartFlowTool(s)
	if terr != nil {
		return nil, runengine.FailAssemble(500, runengine.CodeInternal, "服务暂时不可用，请再试一次", terr)
	}
	// Instruction = 专用规划提示词 **替换** 默认正文；保留团队约束与可见 Agent 目录。
	instruction := flowPlanningPrompt
	if team := runengine.TeamInstructionsSection(s.core.TeamInstructionsFor(ctx)); team != "" {
		instruction = instruction + "\n\n" + team
	}
	catalog, agents, cerr := s.store.flowAgentCatalog(ctx, p.TenantID, p.UserID)
	if cerr != nil {
		return nil, runengine.FailAssemble(500, runengine.CodeInternal, "服务暂时不可用，请再试一次", cerr)
	}
	if catalog != "" {
		instruction = instruction + "\n\n" + catalog
	}
	_ = agents
	return &runengine.RunProfile{
		TenantID: p.TenantID, UserID: p.UserID, AgentID: agentEffective.ID,
		ModelRef: built.Ref, Model: built.Chat, Translator: runengine.TranslatorFor(built.Protocol),
		Instruction: instruction, Tools: []tool.BaseTool{st},
		ConfigVer: runengine.ConfigVersion(raw), KeyFP: built.KeyFP, Provider: built.Provider,
		Vision:   built.Vision,
		Resolver: runengine.TenantResolver{Models: s.models, TenantID: p.TenantID, UserID: p.UserID, Raw: raw, Secrets: secrets},
	}, nil
}

type readFlowArgs struct {
	FlowID string `json:"flowId"`
}

type readFlowTool struct{ server *Handlers }

func NewReadFlowTool(s *Handlers) (*readFlowTool, error) { return &readFlowTool{server: s}, nil }

func (t *readFlowTool) Info(ctx context.Context) (*schema.ToolInfo, error) {
	return &schema.ToolInfo{Name: runengine.ReadFlowToolName, Desc: "读取当前用户可处理的 Flow 现场：状态、执行与调用错误、结果路径和接手关系；不返回秘密。",
		ParamsOneOf: schema.NewParamsOneOfByParams(map[string]*schema.ParameterInfo{
			"flowId": {Desc: "要读取的 Flow ID", Required: true, Type: schema.String},
		})}, nil
}

func (t *readFlowTool) InvokableRun(ctx context.Context, argumentsInJSON string, opts ...tool.Option) (string, error) {
	p, ok := runengine.PrincipalFromCtx(ctx)
	if !ok {
		return "", errors.New("read_flow: 调用上下文没有身份")
	}
	var in readFlowArgs
	if err := json.Unmarshal([]byte(argumentsInJSON), &in); err != nil || strings.TrimSpace(in.FlowID) == "" {
		return "错误：read_flow 需要非空 flowId。", nil
	}
	detail, err := t.server.store.GetFlowDetailV2(ctx, p, strings.TrimSpace(in.FlowID))
	if err != nil {
		return "", fmt.Errorf("read_flow: %w", err)
	}
	out, err := json.Marshal(detail)
	if err != nil {
		return "", err
	}
	return string(out), nil
}

// startFlowArgs 是 start_flow 的入参形状（施工包 §5.2）。
type startFlowArgs struct {
	Goal        string          `json:"goal"`
	Script      string          `json:"script"`
	Args        json.RawMessage `json:"args"`
	AllowAgents []string        `json:"allowAgents"`
	RecoveryOf  string          `json:"recoveryOf,omitempty"`
}

// flowStartResult 是工具成功回执（JSON 文本，不是 HTTP 响应）。
type flowStartResult struct {
	FlowID string `json:"flowId"`
	Status string `json:"status"`
}

// startFlowTool 实现 start_flow：校验 → 预检 → 冻结快照 → 幂等创建。
type startFlowTool struct {
	store  *Store
	server *Handlers
	info   *schema.ToolInfo
}

func NewStartFlowTool(s *Handlers) (tool.BaseTool, error) {
	return &startFlowTool{
		store:  s.store,
		server: s,
		info: &schema.ToolInfo{
			Name: runengine.StartFlowToolName,
			Desc: "创建一个后台 Dynamic Workflow（Flow）：提交目标、一份不可变的受限 Starlark 脚本、" +
				"创建参数与允许调用的普通 Agent 名单。脚本由独立 Driver 在沙箱里执行；拿到 flowId 后立即结束规划。" +
				"普通主 Agent 只在处理 waiting_user Flow 时声明此工具，且必须提供 recoveryOf 创建独立恢复 Flow。",
			ParamsOneOf: schema.NewParamsOneOfByParams(map[string]*schema.ParameterInfo{
				"goal":        {Desc: "这次 Flow 要达成的目标（一句话）", Required: true, Type: schema.String},
				"script":      {Desc: "不可变 Starlark，支持 agent/map_agent/phase/log/args，必须有唯一顶层 result 赋值", Required: true, Type: schema.String},
				"args":        {Desc: "脚本里通过 args 读取的创建参数（JSON 值，可省）", Required: false, Type: schema.Object},
				"allowAgents": {Desc: "允许脚本调用的普通 Agent 名字数组（1..16 个，去重）", Required: true, Type: schema.Array},
				"recoveryOf":  {Desc: "普通主 Agent 接手 waiting_user Flow 时必填；规划 run 必须留空", Required: false, Type: schema.String},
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
	p, ok := runengine.PrincipalFromCtx(ctx)
	if !ok || p.TenantID == "" {
		return "", errors.New("start_flow: 调用上下文没有身份（宿主故障）")
	}
	target, ok := runengine.JournalTargetFrom(ctx)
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
	if err := t.server.EnsureFlowRuntime(); err != nil {
		return "错误：Flow 运行环境不可用（" + err.Error() + "），请稍后再试。", nil
	}
	if err := ValidateFlowScript(in.Script, in.AllowAgents); err != nil {
		return "错误：Starlark 脚本不合法（" + err.Error() + "）。", nil
	}
	_, agents, err := t.store.flowAgentCatalog(ctx, p.TenantID, p.UserID)
	if err != nil {
		return "", err
	}
	allowed := make(map[string]bool, len(agents))
	for _, a := range agents {
		allowed[a.Name] = true
	}
	for _, name := range in.AllowAgents {
		if !allowed[name] {
			return "错误：allowAgents 里的 " + name + " 不是当前可见的普通 Agent。", nil
		}
	}
	mode, err := t.store.core.RunExecutionMode(ctx, target.RunID)
	if err != nil {
		return "", err
	}
	if mode == runengine.RunModeFlow && in.RecoveryOf != "" {
		return "错误：规划 run 不能用 recoveryOf 创建 Flow。", nil
	}
	if mode == runengine.RunModeAgent && in.RecoveryOf == "" {
		return "错误：普通主 Agent 只能用 recoveryOf 接手一条 waiting_user Flow。", nil
	}
	argsNorm, err := normalizeFlowArgsJSON(in.Args)
	if err != nil {
		return "错误：args 必须是一个合法 JSON 值（" + err.Error() + "）。", nil
	}
	// 联网策略是 run 级装配（95-flow-net-hitl §4.1）：从 ctx 上的 profile 读用户当次选择；
	// 恢复路径没有这个字段时落默认 autonomous。模型工具入参不感知策略（施工包 §4.2）。
	netPolicy := runengine.FlowNetAutonomous
	if prof := runengine.ProfileFrom(ctx); prof != nil && prof.NetworkMode != "" {
		netPolicy = prof.NetworkMode
	}
	flowID, conflict, err := t.store.createFlowV2(ctx, p, target.RunID, target.Epoch, callKey, in, argsNorm, netPolicy)
	if errors.Is(err, errFlowCreateLimit) {
		return "错误：这次规划已经提交过 3 个 Flow，不能继续创建。结束规划。", nil
	}
	if errors.Is(err, errRecoveryDepthLimit) {
		return "错误：这条恢复链已经达到上限。", nil
	}
	if errors.Is(err, errRecoveryProcessLimit) {
		return "错误：这条恢复链已经达到进程上限。", nil
	}
	if errors.Is(err, errFlowDraining) {
		return "错误：Flow 正在排空，暂不接收新 Flow。", nil
	}
	if errors.Is(err, errFlowStateConflict) {
		return "错误：这条 Flow 已不再是 waiting_user，可能已被其他方式接手。请重新读取现场。", nil
	}
	if err != nil {
		return "", fmt.Errorf("start_flow: 创建失败（宿主故障）: %w", err)
	}
	if conflict {
		return "错误：这个创建键已经用于另一个 Flow（同一次工具调用的重复提交内容不同）。结束规划，不要重试。", nil
	}
	t.store.core.PublishEvent(context.WithoutCancel(ctx), p.TenantID, eventFlowsChanged, flowID)
	if in.RecoveryOf != "" {
		t.store.core.PublishEvent(context.WithoutCancel(ctx), p.TenantID, eventFlowsChanged, in.RecoveryOf)
		t.store.core.PublishEvent(context.WithoutCancel(ctx), p.TenantID, eventFlowNotificationsChanged, in.RecoveryOf)
	}
	out, _ := json.Marshal(flowStartResult{FlowID: flowID, Status: flowStatusQueued})
	return string(out), nil
}

// validateStartFlowArgs 形状与上限校验（施工包 §5.2/§10.1）。
func validateStartFlowArgs(in startFlowArgs) string {
	if len([]rune(in.Goal)) == 0 || len(in.Goal) > FlowMaxGoalBytes {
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
		if !runengine.ValidAgentName(name) {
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

func flowArgsJSONEqual(a, b string) bool {
	return flowJSONTextEqual(a, b)
}

var (
	errFlowCreateLimit = errors.New("this planning run already created three flows")
	errFlowDraining    = errors.New("flow binary build is draining")
	errFlowCreateRace  = errors.New("concurrent flow creation")
)

func (s *Store) createFlowV2(ctx context.Context, p runengine.Principal, sourceRun runengine.RunID, sourceEpoch int64, callKey string,
	in startFlowArgs, argsNorm string, netPolicy string) (string, bool, error) {
	var flowID string
	var sourceSession runengine.SessionID
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var src struct {
			TenantID    string
			UserID      string
			WorkspaceID *string
			SessionID   string
		}
		if err := tx.Raw(`SELECT s.tenant_id,s.user_id,s.workspace_id,s.id AS session_id FROM runs r
		 JOIN sessions s ON s.id=r.session_id AND s.deleted_at IS NULL WHERE r.id=?`, sourceRun).Scan(&src).Error; err != nil {
			return err
		}
		if src.TenantID == "" || src.TenantID != p.TenantID || src.UserID != p.UserID {
			return errors.New("start_flow: 来源 run 不属于当前用户")
		}
		sourceSession = runengine.SessionID(src.SessionID)
		wid := src.WorkspaceID
		if wid == nil || *wid == "" {
			ws, err := runengine.FindDefaultWorkspace(tx, src.TenantID, src.UserID)
			if err != nil {
				return err
			}
			wid = &ws.ID
		}
		if wid == nil || *wid == "" {
			return errors.New("start_flow: 来源会话没有可用项目")
		}
		res := tx.Exec(`SELECT id FROM workspaces WHERE id=? AND tenant_id=? AND user_id=? FOR UPDATE`, *wid, p.TenantID, p.UserID)
		if res.Error != nil || res.RowsAffected == 0 {
			if res.Error != nil {
				return res.Error
			}
			return errors.New("start_flow: 来源项目不可用")
		}
		if err := runengine.LockWorkspacePublicationTx(tx, *wid); err != nil {
			return err
		}
		var live struct {
			Epoch  int64
			Status string
		}
		res = tx.Raw(`SELECT r.lease_epoch AS epoch,r.status FROM runs r
		 JOIN sessions s ON s.id=r.session_id AND s.deleted_at IS NULL
		 WHERE r.id=? AND r.session_id=? AND s.tenant_id=? AND s.user_id=? FOR UPDATE OF r`,
			sourceRun, src.SessionID, p.TenantID, p.UserID).Scan(&live)
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 || live.Status != "running" || live.Epoch != sourceEpoch {
			return errors.New("start_flow: 来源 run 的执行权已经变化")
		}
		var existing []FlowRun
		if err := tx.Where("source_run_id=? AND create_idempotency_key=?", sourceRun, callKey).Find(&existing).Error; err != nil {
			return err
		}
		if len(existing) > 0 {
			if flowCreateMatches(existing[0], p, runengine.SessionID(src.SessionID), sourceRun, callKey, in, argsNorm) {
				flowID = existing[0].ID
				return nil
			}
			return errFlowCreateUsed
		}
		var draining int64
		if err := tx.Raw(`SELECT COUNT(*) FROM flow_draining_builds WHERE binary_build_id=? AND released_at IS NULL`, currentFlowBuildID()).Scan(&draining).Error; err != nil {
			return err
		}
		if draining > 0 {
			return errFlowDraining
		}
		var created int64
		if err := tx.Model(&FlowRun{}).Where("source_run_id=?", sourceRun).Count(&created).Error; err != nil {
			return err
		}
		if created >= 3 {
			return errFlowCreateLimit
		}
		var old *FlowRun
		if in.RecoveryOf != "" {
			row := FlowRun{}
			if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id=? AND deleted_at IS NULL", in.RecoveryOf).Take(&row).Error; err != nil {
				if errors.Is(err, gorm.ErrRecordNotFound) {
					return errFlowNotFound
				}
				return err
			}
			if row.TenantID != p.TenantID || row.UserID != p.UserID || row.SourceSessionID != runengine.SessionID(src.SessionID) || row.Status != flowStatusWaitingUser {
				return errFlowStateConflict
			}
			if row.RecoveryDepth >= flowMaxRecoveryDepth {
				return errRecoveryDepthLimit
			}
			rootID := row.RecoveryRoot
			if rootID == "" {
				rootID = row.ID
			}
			var root FlowRun
			if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id=?", rootID).Take(&root).Error; err != nil {
				return err
			}
			if root.ChainProcessCount+root.ChainProcessReserved >= flowMaxChainProcesses {
				return errRecoveryProcessLimit
			}
			old = &row
		}
		rootID, depth := "", 0
		if old != nil {
			rootID = old.RecoveryRoot
			if rootID == "" {
				rootID = old.ID
			}
			depth = int(old.RecoveryDepth) + 1
		}
		id, err := newFlowID()
		if err != nil {
			return err
		}
		if old == nil {
			rootID = id
		}
		allowJSON, err := json.Marshal(in.AllowAgents)
		if err != nil {
			return err
		}
		now := time.Now().UTC()
		row := map[string]any{
			"id": id, "tenant_id": p.TenantID, "user_id": p.UserID, "workspace_id": *wid,
			"source_session_id": src.SessionID, "source_run_id": sourceRun, "create_idempotency_key": callKey,
			"goal": in.Goal, "status": flowStatusQueued, "net_policy": netPolicy, "script": in.Script, "args_json": argsNorm,
			"allow_agents": string(allowJSON), "recovery_of": runengine.Nullable(in.RecoveryOf), "recovery_root": rootID,
			"recovery_depth": depth, "current_phase": "", "stop_intent": "", "publication_epoch": 0,
			"created_at": now, "updated_at": now,
		}
		if err := tx.Table("flow_runs").Create(row).Error; err != nil {
			if runengine.IsUniqueViolation(err) {
				return errFlowCreateRace
			}
			return err
		}
		if err := appendFlowHandoffEventTx(tx, id, "", "", flowEventFlowCreated, "Flow 已创建", map[string]any{"recoveryOf": in.RecoveryOf}); err != nil {
			return err
		}
		if old != nil {
			res := tx.Model(&FlowRun{}).Where("id=? AND status='waiting_user'", old.ID).Updates(map[string]any{
				"status": flowStatusHandedOff, "handoff_flow_id": id, "stop_intent": "", "finished_at": now, "updated_at": now,
			})
			if res.Error != nil {
				return res.Error
			}
			if res.RowsAffected == 0 {
				return errFlowStateConflict
			}
			if err := appendFlowHandoffEventTx(tx, old.ID, "", "", flowEventHandedOff, "已由恢复 Flow 接手", map[string]any{"handoffFlowId": id}); err != nil {
				return err
			}
			if err := s.ResolveFlowWaitingTx(tx, old.ID, "", id); err != nil {
				return err
			}
		}
		flowID = id
		return nil
	})
	if errors.Is(err, errFlowCreateRace) {
		var winner FlowRun
		if lookupErr := s.db.WithContext(ctx).Where("source_run_id=? AND create_idempotency_key=?", sourceRun, callKey).Take(&winner).Error; lookupErr != nil {
			return "", false, lookupErr
		}
		if !flowCreateMatches(winner, p, sourceSession, sourceRun, callKey, in, argsNorm) {
			return "", true, nil
		}
		return winner.ID, false, nil
	}
	if errors.Is(err, errFlowCreateUsed) {
		return "", true, nil
	}
	if err != nil {
		log.Printf("start_flow create: %v", err)
		return "", false, err
	}
	return flowID, false, nil
}

func flowCreateMatches(f FlowRun, p runengine.Principal, sessionID runengine.SessionID, sourceRun runengine.RunID, callKey string,
	in startFlowArgs, argsNorm string) bool {
	if f.TenantID != p.TenantID || f.UserID != p.UserID || f.SourceSessionID != sessionID ||
		f.SourceRunID != sourceRun || f.CreateIdempotencyKey != callKey || f.Goal != in.Goal ||
		f.Script != in.Script || recoveryOfString(f.RecoveryOf) != in.RecoveryOf || !flowArgsJSONEqual(f.ArgsJSON, argsNorm) {
		return false
	}
	var allowed []string
	if err := json.Unmarshal([]byte(f.AllowAgents), &allowed); err != nil {
		return false
	}
	return flowStringSliceEqual(allowed, in.AllowAgents)
}

func recoveryOfString(value *string) string {
	if value == nil {
		return ""
	}
	return *value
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

// FlowRepairStartFlowReceipts 是规划 run 恢复的回执补写分支（施工包 §5.2a）。
// 仅对 execution_mode=flow 的用户规划 run：正常 ClaimResume 成功后、replayJournal 之前，
// 程序检查账本中缺 tool_result 的 start_flow，按原 toolCallId 查回创建事实：
//   - 命中：在新 epoch 下追加该原 toolCallId 的恢复 tool_result（创建成功回执，queued 表示
//     创建时已入队）；不等待 Flow 完成、不接管 driver、不新建 Flow；
//   - 未命中：持久创建事务没有提交——注入明确的「这次调用没有创建 Flow」失败回执，
//     不报成副作用未知，也不由恢复程序自动再建；
//   - 数据库读写失败：返回错误，调用方按现有恢复补偿 AbandonClaim，不启动模型。
//
// 返回值 repaired 表示补写了几条；已有原 toolCallId 的 tool_result 不重复追加。
func (s *Store) FlowRepairStartFlowReceipts(ctx context.Context, runID runengine.RunID, epoch int64) (int, error) {
	repaired := 0
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		rows, err := s.core.JournalRows(ctx, runID)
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
			if r.Role != "tool_call" || r.ToolName != runengine.StartFlowToolName || r.ToolCallID == "" {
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
func (s *Store) assertFlowCreatorAlive(ctx context.Context, target runengine.JournalTarget) error {
	var row struct {
		Epoch  int64
		Status string
	}
	res := s.db.WithContext(ctx).Raw(
		`SELECT lease_epoch AS epoch, status FROM runs WHERE id = ?`, target.RunID).Scan(&row)
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return errors.New("source run missing")
	}
	if row.Status != "running" || row.Epoch != target.Epoch {
		return fmt.Errorf("stale execution epoch: row epoch=%d tool epoch=%d status=%s",
			row.Epoch, target.Epoch, row.Status)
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
