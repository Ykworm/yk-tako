// 本文件实现文件式子代理规格的装载 handler、委派包壳与入口快照过滤。
// 规格类型 / 池解析 / 模型表留在内核 agent_spec.go；本包经注入点挂进 NewWorker。
package agents

import (
	"context"
	"fmt"
	"log"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/cloudwego/eino/adk"
	"github.com/cloudwego/eino/components/model"
	"github.com/cloudwego/eino/components/tool"
	"github.com/cloudwego/eino/compose"
	"github.com/cloudwego/eino/schema"

	"yk-tako-eino/internal/runengine"
)

type (
	AgentSpec     = runengine.AgentSpec
	ModelResolver = runengine.ModelResolver
	Translator    = runengine.Translator
	TokenCounter  = runengine.TokenCounter
)

type Handler struct {
	*adk.BaseChatModelAgentMiddleware
	dir       string
	store     Host                // 笔记快照读口（M5；listLiveNotes）
	workspace string              // 笔记分区键（workspace 根 Abs）
	model     model.BaseChatModel // 主 worker 实例：写法一/二（不写 / default|inherit|继承）直接用
	modelRef  string              // 主 ref：继承档的生效 ref（帧 model 字段）
	translate Translator          // 主 translator：继承档的 drain 分发
	resolver  ModelResolver       // 写法三（具体 ref）：进程内注册表
	sem       chan struct{}       // 委派并发闸（容量 = -subagent-concurrency）：全部规格共享一个
	returnCap int                 // 回传上限（字节；<=0 = 不裁剪）：-subagent-return-cap
	// 子代理折叠链（doc/17 §6，台账 17-子代理折叠 A1）：与主 run 同一条链的四件套，
	// BeforeAgent 装配子代理时按规格名造 agentFoldHandler 挂上。
	foldCounter   TokenCounter
	foldWindow    int                                           // = compactWindow（foldInput 的 trim 预算）
	foldLimit     int                                           // = compactLimit
	foldSummarize func(context.Context, string) (string, error) // = w.sum.summarize
	foldEffects   map[string]string                             // = firstPartyFileEffects
	archiveTTL    time.Duration                                 // -archive-ttl，resume 过期与清扫器同一个数
}

// newAgentSpecHandler 组装载 handler。dir 是规格目录（相对 CWD 或绝对路径）；
// store/workspace 是笔记快照读口（M5）；m / mainRef / mainTranslate 是主 worker 的三件套
// （继承档取用）；r 是模型注册表（ref 档取用）；sem/returnCap 是 T3-3 的预算面
// （并发闸 + 回传裁剪），装配点 = NewWorker；counter/window/limit/summarize/fileEffects
// 是子代理折叠链（doc/17 §6）——全部沿用主 run 的实例，不另设旗标。
func NewHandler(dir string, host Host, workspace string, m model.BaseChatModel, mainRef string, mainTranslate Translator,
	r ModelResolver, sem chan struct{}, returnCap int,
	counter TokenCounter, window, limit int, summarize func(context.Context, string) (string, error), fileEffects map[string]string, archiveTTL time.Duration) *Handler {
	return &Handler{BaseChatModelAgentMiddleware: &adk.BaseChatModelAgentMiddleware{},
		dir: dir, store: host, workspace: workspace, model: m, modelRef: mainRef, translate: mainTranslate,
		resolver: r, sem: sem, returnCap: returnCap,
		foldCounter: counter, foldWindow: window, foldLimit: limit, foldSummarize: summarize, foldEffects: fileEffects,
		archiveTTL: archiveTTL}
}

// subagentShell 是委派工具的静态壳（doc/25 §7 翻案，2026-10-23 拍板落地）：run 起手只缓存
// 装配输入（规格 / 工具池 / 模型 / 快照段），不建 eino 实例；模型真正调用时（InvokableRun）
// 才 NewChatModelAgent + NewAgentTool，跑完即弃。装载时点、run 内冻结、拒载时机、
// agent tools / agent system 观测面全部维持 run 级不动；变的是实例生命周期——每场委派一份
// 实例 ⇒ 实例级共享可写状态（msgConf.cancelCtx，上游 #1177）不跨委派存活，将来启用 adk 取消
// 作用域也没有并发同名委派的写字竞态。形态照 resume 的 buildResumeAgent（resume_subagent.go）：
// 调用点装配的先例已在库里（resume 因 GenModelInput 按调用参数化而被迫如此，普通委派这里
// 是主动选择——两者共用 assembleSubagentTool 一个装配核）。
type subagentShell struct {
	h           *Handler            // 装配工厂：handler 链 / 折叠链 / 模型从它拿
	spec        AgentSpec           // 规格原文（Name / Description / Prompt）
	pool        []tool.BaseTool     // run 起手定死的工具池（入口快照解析产物，run 内冻结）
	subModel    model.BaseChatModel // run 起手解析的模型
	instruction string              // = spec.Prompt + "\n\n" + 快照段（run 内冻结）
	wantSearch  bool                // 规格显式要 tool_search 才挂目录分级（2026-10-20 拍）
	toolInfo    *schema.ToolInfo    // 静态工具声明：壳不建实例，Info 不再从实例取
}

// subagentShellRequestParams 复刻 eino 的 defaultAgentToolParam（agent_tool.go 私有，壳的
// Info 不经过实例，得自己给）：委派工具唯一入参 = 必填 string request。形状漂移会改模型可见
// 的声明字节（活体验收的契约面），改它要跟 eino 版本对一遍。
func subagentShellRequestParams() *schema.ParamsOneOf {
	return schema.NewParamsOneOfByParams(map[string]*schema.ParameterInfo{
		"request": {Desc: "request to be processed", Required: true, Type: schema.String},
	})
}

func (s *subagentShell) Info(context.Context) (*schema.ToolInfo, error) { return s.toolInfo, nil }

// InvokableRun：调用点装配（每次委派新实例）→ 内层照跑。装配失败回错误文本（与 resume 同政策），
// 壳在 delegationTool/runSubagentGuarded 内层，占闸、开档案、回传裁剪都在更外层，语义不变。
// opts 原样透传：EmitInternalEvents 的子代理事件转发与 cancel 派生都走 opts（delegationTool 注释）。
func (s *subagentShell) InvokableRun(ctx context.Context, args string, opts ...tool.Option) (string, error) {
	inner, errText := s.h.assembleSubagentTool(ctx, s.spec, s.subModel, s.pool, s.instruction, s.wantSearch, nil)
	if errText != "" {
		return errText, nil
	}
	return inner.InvokableRun(ctx, args, opts...)
}

// assembleSubagentTool 拿解析好的装配输入造一场委派用的子代理实例并包成可调用工具，
// 壳（每次委派）与 resume（每次续跑）共用这一个装配核。genInput 非 nil = resume 形态
// （档案历史 + 新指令作模型输入）；nil = 默认模型输入。失败回 (nil, 错误文本)——
// 调用方这时还没占闸、也还没开档案。
func (h *Handler) assembleSubagentTool(ctx context.Context, spec AgentSpec, subModel model.BaseChatModel, pool []tool.BaseTool, instruction string, wantSearch bool, genInput adk.GenModelInput) (tool.InvokableTool, string) {
	cfg := &adk.ChatModelAgentConfig{
		Name:        spec.Name,
		Description: spec.Description,
		Instruction: instruction,
		Model:       subModel,
		// 子代理与主代理同一条上限（runengine.AgentMaxIterations，2026-10-16 用户裁定放开到 50）。
		MaxIterations: runengine.AgentMaxIterations,
		ToolsConfig: adk.ToolsConfig{ToolsNodeConfig: compose.ToolsNodeConfig{
			Tools:               pool,
			UnknownToolsHandler: runengine.UnknownToolReplier,
		}},
		// handler 每次调用新造（callerStamp / toolSearch / wireAppend / fold 链上均无
		// per-delegation 字段——2026-10-16 禁令二，新造无副作用）。
		Handlers: h.subagentHandlers(spec.Name, wantSearch),
	}
	if genInput != nil {
		cfg.GenModelInput = genInput
	}
	agent, err := adk.NewChatModelAgent(ctx, cfg)
	if err != nil {
		return nil, "错误：子代理 " + spec.Name + " 当前无法装配：" + err.Error()
	}
	inner, ok := adk.NewAgentTool(ctx, agent).(tool.InvokableTool)
	if !ok {
		return nil, "错误：子代理 " + spec.Name + " 当前无法装配：内层不可调用"
	}
	return inner, ""
}

// delegationTool 是委派工具的预算包壳（T3-3）：并发闸（sem）+ 回传裁剪（capBytes），
// 套在委派壳（subagentShell）外面。它必须实现与 AgentTool 相同的调用面（Info + InvokableRun
// 带 opts），且把 ctx/args/opts 原样递给 inner——EmitInternalEvents 的子代理事件转发靠 opts 里
// 携带的 event generator（eino v0.9.21 agent_tool.go 的 getEmitGeneratorAndEnableStreaming 从
// opts 读它），扣下 opts 等于把子代理的帧全掐掉；cancel 派生（extractAndDeriveAgentToolCancelCtx）
// 同走 opts，一并原样传。
type delegationTool struct {
	inner    tool.BaseTool // *adk.typedAgentTool：Info + InvokableRun
	sem      chan struct{} // 池级并发闸：容量 = -subagent-concurrency，所有规格共享
	capBytes int           // 回传上限（字节）；<=0 = 不裁剪
	name     string        // 规格名（错误话术用）
	store    Host          // 租户子代理槽；nil 时只走进程内 sem（单测）
}

func (d *delegationTool) Info(ctx context.Context) (*schema.ToolInfo, error) {
	return d.inner.Info(ctx)
}

// InvokableRun：取闸（满则等，ctx 取消可中断——不无限吊住父循环）→ 内层照跑 → 回传超上限截断。
// 内层错误分流（A2，doc/17 §6 + planning D2）：折叠链错误（handler 的 runengine.FoldChainErrorMark 前缀，
// graph 层的 [NodeRunError] 壳不影响文本匹配）与厂商溢出拒收（runengine.IsOverflowError，待拍①已裁转）
// 同属「终稿出不来」一类——转成错误文本当这次委派的工具结果，父 run 保持 complete；
// 其余错误（含手动停止的 ctx 取消）维持裸上抛。
func (d *delegationTool) InvokableRun(ctx context.Context, args string, opts ...tool.Option) (string, error) {
	inner, ok := d.inner.(tool.InvokableTool)
	if !ok {
		return "", fmt.Errorf("委派工具 %s: 内层不可调用（装配错误）", d.name)
	}
	return runSubagentGuarded(ctx, d.store, d.sem, d.capBytes, d.name, "", func(ctx context.Context) (string, error) {
		return inner.InvokableRun(ctx, args, opts...)
	})
}

// runSubagentGuarded 是委派和 resume 共用的后半段：占闸、开新档案、跑内层、截断后接实例 id、写 terminal。
// 调用方要在进这里之前做完会拒绝的检查。拒绝路径不占闸、不开档案。
// resumedFrom 空字符串是普通委派；resume 填原 sa_id。agentName 是规格名，写进新档案的 agent_name。
func runSubagentGuarded(ctx context.Context, host Host, sem chan struct{}, capBytes int, agentName, resumedFrom string, call func(context.Context) (string, error)) (string, error) {
	// 有 Redis 时租户槽就是闸：进程级 sem 会让 A 占满本进程后，B 即使自己还有额度也在这里等。
	// 没有 Redis（单测）才用进程级 sem。
	useProcessSem := host == nil || !host.HasRedis()
	if host != nil {
		ok, err := host.TrySubagentSlot(ctx)
		if err != nil {
			return fmt.Sprintf("错误：子代理额度检查失败：%v", err), nil
		}
		if !ok {
			return "错误：这个工作区的子代理额度用完了", nil
		}
		defer host.ReleaseSubagentSlot(context.WithoutCancel(ctx))
	}
	if useProcessSem {
		select {
		case sem <- struct{}{}:
			defer func() { <-sem }()
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}
	// 档案在内层开跑前铸。开档失败时 wire 为 nil，回传不带实例 id，调用照旧。
	ctx, wire := beginDelegationWire(ctx, agentName, resumedFrom)
	if wire != nil {
		defer wire.close()
	}
	// 子代理不吃爹的只读技能根（D25）：它池里没有 use_skill（四个保留名被剔掉），
	// 给它空盒——否则爹 use_skill 过的目录会跟着 bash 一起进子代理。
	ctx = runengine.WithSkillBox(ctx, runengine.NewSkillBox())
	out, err := call(ctx)
	if err != nil {
		if strings.Contains(err.Error(), runengine.FoldChainErrorMark) {
			text := withSubagentInstance(fmt.Sprintf("错误：子代理 %s 上下文折叠失败：%v", agentName, err), subagentWireID(wire))
			wire.finish("error", text)
			return text, nil
		}
		if runengine.IsOverflowError(err) {
			text := withSubagentInstance(fmt.Sprintf("错误：子代理 %s 上下文窗口溢出：%v", agentName, err), subagentWireID(wire))
			wire.finish("error", text)
			return text, nil
		}
		// ctx 取消、panic 转成的事件错误、其余上抛：不写 terminal，文件留成半成品。
		return "", err
	}
	// 先按上限截断正文，再把实例 id 接在末尾，上限不会把 id 切掉。
	text := withSubagentInstance(truncateDelegationReturn(out, capBytes), subagentWireID(wire))
	wire.finish("complete", text)
	return text, nil
}

// delegationTruncationNotice 是超上限回传的尾缀模板（照 pi：50 KB 上限、UTF-8 安全 + omitted 提示；
// 全量在子代理 runlog，19v6-05 §4）。%d = 被省略的字节数。
const delegationTruncationNotice = "[Output truncated: %d bytes omitted. Full output preserved in subagent runlog.]"

// truncateDelegationReturn 把超过 capBytes 的回传截成「UTF-8 完整前缀 + 提示尾缀」。
// 截点回退到 rune 边界（绝不劈开多字节字符）；N = 总字节 − 保留字节（含尾缀与原文重合部分不算省略——
// 提示说的是「没进回传的字节数」）。capBytes <= 0 = 不裁剪。
func truncateDelegationReturn(s string, capBytes int) string {
	if capBytes <= 0 || len(s) <= capBytes {
		return s
	}
	kept := capBytes
	for kept > 0 && !utf8.RuneStart(s[kept]) {
		kept--
	}
	return s[:kept] + fmt.Sprintf(delegationTruncationNotice, len(s)-kept)
}

// BeforeAgent：每 run 起手执行一次，整体流程是：
//
//	      进程启动时（只执行一次）
//	      NewWorker
//	         │
//	         ▼
//	冻结基座：[getTime]           ← 真源，写死在代码里（ToolsConfig.Tools），不是扫目录
//	 （保存在 ADK 内部，不改）
//	         │
//	┌────────┴────────┐
//	│  每条 run 克隆  │     ← 所以下面 append 进去的子代理工具不跨 run 累积
//	▼                 ▼
//
// runCtx.Tools     runCtx.Tools
//
//	= [getTime]       = [getTime]
//	 │                 │
//	 ▼                 ▼
//	入口快照 base      入口快照 base   ← 这就是 resolveToolPool 的 base 参数
//	 = [getTime]       = [getTime]
//	 │                 │   （此刻无任何委派工具，子代理继承它 = 天然禁嵌套）
//	 │  扫盘 agents/   │  扫盘 agents/
//	 │  装配子代理     │  装配子代理
//	 ▼                 ▼
//
// runCtx.Tools +=   runCtx.Tools +=
//
//	[AgentTool_A,     [AgentTool_A,
//	 AgentTool_B]      AgentTool_B]
//
// 本函数具体步骤：扫盘 → 读笔记快照（M5）→ 三态解析工具池（resolveToolPool）→ 三写法解析模型
// （继承档用主实例 / ref 档查注册表）→ 装配子代理（Instruction = 规格正文 + 快照段）→
// 包 AgentTool → append runCtx.Tools + 写身份表（agentModelTable），最后打装载日志与逐条 system 日志。
//
// 白名单档的名称空间 = base + 保留名 tool_search：tools: [a, b] 里的 a、b 其实已经在 base
// tools 里面——resolveToolPool 只按名从 base 挑子集（挑不到 = 拒该条并列出可选名单），只收窄。
// 唯一例外是 tool_search：它不在 base（入口快照早于根 handler 入池），由子代理自己的
// toolSearchHandler 在 BeforeAgent 末尾装入并绑定该 agent 的目录；写进 tools: 才是显式要。
//
// 装载面错误（坏规格 / 解析失败 / 装配失败）全部降级为 log 拒该条——run 本身照跑（最差 = 无委派工具）。
// 唯一不降级的 = 笔记快照读库失败走 error：笔记层不可信不静默，与主代理 noteSnapshotHandler 同政策
// （链上紧随其后、对同一次读的失败同判，所以持久故障下 run 必死、瞬时故障下最多差这一场装载）。
func (h *Handler) loadSpecs(ctx context.Context) ([]AgentSpec, error) {
	if p, ok := runengine.PrincipalFromCtx(ctx); ok && p.TenantID != "" && h.store != nil {
		return h.store.EffectiveSubagentSpecs(ctx, p.TenantID, p.UserID)
	}
	return runengine.LoadAgentSpecs(h.dir)
}

func (h *Handler) BeforeAgent(ctx context.Context, runCtx *adk.ChatModelAgentContext) (context.Context, *adk.ChatModelAgentContext, error) {
	if runengine.HasAgentTaskRunBox(ctx) {
		// Task 执行者不委派（doc/70 §6.3）：它的池子由装配口定死（agent_task_runner.go 的
		// resolveToolPool），这里不再附加同步子代理与 resume_subagent。
		return ctx, runCtx, nil
	}
	if runengine.FlowPlanningRunBoxFrom(ctx) != nil {
		// Flow 规划 run 不委派（施工包 §5.2）：工具面只有 start_flow，
		// 由 assembleFlowPlanningRun 装配，这里不再附加委派与 resume。
		return ctx, runCtx, nil
	}
	if runengine.FlowAgentRunBoxFrom(ctx) != nil {
		// Flow 子执行不委派（施工包 §2.3）：按冻结快照装配普通 Agent 工具，
		// 剔除同步委派与 resume_subagent，后置 middleware 不得重新加回。
		return ctx, runCtx, nil
	}
	if runengine.HasCoordinationBox(ctx) {
		// 协调／交付 run 也不委派（doc/72 §4.8）：它们的工具面在启动后由
		// agent_task_delivery.go 收窄（计划复核只剩只读与两把决策工具，交付剔掉再编排），
		// 这里不装载子代理，既省装配也保证入口快照不会把委派再带回来。
		return ctx, runCtx, nil
	}
	specs, err := h.loadSpecs(ctx)
	if err != nil {
		log.Printf("agents: 装载规格失败: %v", err)
		return ctx, runCtx, nil
	}
	// 笔记快照（M5，planning §5 子代理快照缝）：装载时点 = run 起手，此刻读一次未替代行、渲染
	// 快照段，全部规格共用同一份（run 内冻结语义与主代理相同——工具写库不回写，下一场才可见）。
	snap := ""
	if len(specs) > 0 {
		snap, err = h.store.RenderRunNotes(ctx, h.workspace)
		if err != nil {
			return ctx, runCtx, fmt.Errorf("agents: 笔记快照读库失败: %w", err)
		}
	}
	table := runengine.AgentModelTableFrom(ctx) // 本 run 的身份表（worker.Run 建并塞 ctx）；写帧/drain 读它，见 worker.go
	// 拷一份入口快照。后面往 runCtx.Tools 追加的委派工具和 resume_subagent 不在这份里，
	// 子代理继承它 = 拿不到委派，也拿不到 resume。
	// 技能四工具在这里剔掉（doc/52 §2.8）：子代理结构性看不见它们——继承档拿不到，
	// 白名单档写了名字按「未知名」拒载（错误信息会列出可选名单，不含它们）。
	base := runengine.DropSkillTools(ctx, append([]tool.BaseTool(nil), runCtx.Tools...))
	// 记忆工具只给 master（doc/65 §4.4/§4.5/§5.2「普通 subagent 不得继承」）：
	// memory（派工/条目两种形状）与 search_memory（主动查询）都不给子代理。
	// 子代理只读当场冻结的快照，不改记忆、不主动检索。
	// 剔在 base = 三档（继承 / exclude / 白名单）共用一份过滤。
	base = runengine.DropMemoryAndSearchTools(ctx, base)
	// 持久 Task 创建工具也只在 mAgent 根池（doc/70 §6.3）：普通同步子代理不再创建异步编排，
	// Task 执行者的装配面里同样没有它们。剔在 base 同管三档。
	// 按名单过滤（不调编排侧 dropAgentOrchestrationTools——断「子代理→编排」边）。
	base = dropOrchestrationToolsByName(ctx, base)
	ctx = withSubagentAssembly(ctx, &subagentAssembly{base: base, snap: snap, specs: specs})
	var loaded []string
	for _, spec := range specs {
		// 存量行也要挡：写入口校验是 2026-10-23 才加的，之前落库的坏名字（如带空格）仍在表里，
		// 装进池就是这一租户每场 run 都被厂商 400——一条坏规格只该失效它自己。
		if !runengine.ValidAgentName(spec.Name) {
			log.Printf("agents: %q: 拒载: %s", spec.Name, runengine.AgentNameRuleMessage)
			continue
		}
		pool, err := runengine.ResolveToolPool(ctx, spec, base)
		if err != nil {
			log.Printf("agents: %s: 拒载: %v", spec.Name, err)
			continue
		}
		// model 三写法分流（19v6-05 §4）：写法一/二（不写 / default|inherit|继承，大小写不敏感）
		// = 继承主实例，不进注册表；写法三 = ref 档 → ModelResolver 解析，失败拒该条、其余照载。
		subModel, entry, err := h.resolveSpecModel(ctx, spec)
		if err != nil {
			log.Printf("agents: %s: 拒载: %v", spec.Name, err)
			continue
		}
		// 子代理的 Instruction = 规格正文 + 租户规范 + 快照段（与主代理同一份拼装口径）。
		// 租户规范是租户系统提示材料（teamInstructions），跟记忆轴无关，但它对子代理同样成立。
		instruction := spec.Prompt
		if team := runengine.TeamInstructionsSection(h.store.TeamInstructions(ctx)); team != "" {
			instruction = instruction + "\n\n" + team
		}
		instruction = instruction + "\n\n" + snap
		// 子代理的目录分级（T4/T5 A2）：只有显式写进 tools: 才挂自己的 toolSearchHandler——
		// 每条规格一份完整目录/激活集，tool_search 只搜自己的池。继承档与 exclude_tools 档
		// 不自动加（2026-10-20 已拍），其 MCP 工具照旧全部 direct 声明。
		wantSearch := runengine.SpecWantsToolSearch(spec)
		// 装载观测面（doc/26 §6）：这条规格这一场**实际**拿到的有效名单。exclude_tools 形状下规格
		// 文件里只写着例外，实际名单是「父池减去排除项」算出来的、父池一变就变——没这行，想知道某条
		// 子代理能干什么只能人脑跑一遍四态，护栏验收就退化成模型自觉（doc/21 §5 明写不靠模型自觉）。
		// 壳只缓存装配输入，不再起实例 ⇒ 不存在「装配成功才打日志」的先后关系，拒载只有解析面
		// （坏池/坏模型）一种；NewChatModelAgent 的失败面移到调用点（错误文本，见 subagentShell）。
		_, toolNames := runengine.PoolIndex(ctx, pool)
		if wantSearch {
			toolNames = append(toolNames, runengine.ToolSearchToolName) // handler 在 BeforeAgent 末尾装入，排在池尾
		}
		log.Printf("agent tools %s: %s", spec.Name, strings.Join(toolNames, ", "))
		// 子代理 system 全文日志（M5 观测面，转正点 planning §7）：装载时打拼接后 Instruction——
		// 快照句在规格正文之后的活体证据就靠它。instruction 在 run 起手冻结，调用点装配用的就是
		// 这一份，日志与实跑一致。
		log.Printf("agent system %s:\n%s", spec.Name, instruction)
		// 委派工具出池前过预算包壳（T3-3）：并发闸 + 回传裁剪；内层 = 壳（静态声明 + 调用点装配）。
		runCtx.Tools = append(runCtx.Tools, &delegationTool{
			inner: &subagentShell{
				h: h, spec: spec, pool: pool, subModel: subModel,
				instruction: instruction, wantSearch: wantSearch,
				toolInfo: &schema.ToolInfo{
					Name:        spec.Name,
					Desc:        spec.Description,
					ParamsOneOf: subagentShellRequestParams(),
				},
			},
			sem: h.sem, capBytes: h.returnCap, name: spec.Name, store: h.store,
		})
		table.Set(spec.Name, entry)
		loaded = append(loaded, spec.Name)
	}
	if len(loaded) == 0 {
		log.Printf("agents: 0 spec(s)")
	} else {
		log.Printf("agents: %d spec(s): %s", len(loaded), strings.Join(loaded, ", "))
	}
	// resume 挂在入口快照之后，子代理池里没有它。账本包壳在本 handler 之后，根上的这次调用会计账。
	runCtx.Tools = append(runCtx.Tools, newResumeSubagentTool(h))
	return ctx, runCtx, nil
}

// resolveSpecModel 按规格的 model 行选出这一场要用的模型。
// 不写、或 default|inherit|继承：用当前 run 的主模型（租户 profile 优先于进程启动时的那份）。
// 写了具体 ref：问当前解析器要实例。解析失败把原因交回去，调用方决定拒载还是回错误文本。
func (h *Handler) resolveSpecModel(ctx context.Context, spec AgentSpec) (model.BaseChatModel, runengine.AgentModelEntry, error) {
	subModel := h.model
	entry := runengine.AgentModelEntry{Ref: h.modelRef, Translate: h.translate}
	resolver := h.resolver
	if prof := runengine.ProfileFrom(ctx); prof != nil {
		if prof.Model != nil {
			subModel = prof.Model
			entry = runengine.AgentModelEntry{Ref: prof.ModelRef, Translate: prof.Translator}
		}
		if prof.Resolver != nil {
			resolver = prof.Resolver
		}
	}
	ref := strings.TrimSpace(spec.Model)
	if ref == "" || runengine.IsInheritRef(ref) {
		return subModel, entry, nil
	}
	if resolver == nil {
		return nil, runengine.AgentModelEntry{}, fmt.Errorf("model %q: 没有模型注册表", ref)
	}
	inst, err := resolver.Get(ctx, ref)
	if err != nil {
		return nil, runengine.AgentModelEntry{}, fmt.Errorf("model %q: %v", ref, err)
	}
	// 子代理这一份模型：多数情况它已经被租户模型口包过（traced 标记在，包不过去）；
	// 这里只是兜底包一次——级别与指纹由包住它的那一层给。
	return runengine.WrapChatModel(inst.Chat, inst.Ref), runengine.AgentModelEntry{Ref: inst.Ref, Translate: runengine.TranslatorFor(inst.Protocol)}, nil
}

// subagentHandlers 是一条规格的 middleware。wire 紧挨折叠之前：折叠会换短 state.Messages，
// 先把折前新增行追加进档案。这些 handler 无调用态，写句柄在 ctx。
func (h *Handler) subagentHandlers(name string, wantSearch bool) []adk.ChatModelAgentMiddleware {
	handlers := []adk.ChatModelAgentMiddleware{
		runengine.NewCallerStampMiddleware(name),
	}
	if wantSearch {
		handlers = append(handlers, runengine.NewToolSearchHandler())
	}
	handlers = append(handlers, newWireAppendHandler())
	handlers = append(handlers, runengine.NewAgentFoldHandler(name, h.foldCounter, h.foldWindow, h.foldLimit,
		h.foldSummarize, h.foldEffects))
	return handlers
}

// dropOrchestrationToolsByName 按保留名单从入口快照剔掉「创建与改图」类工具
// （doc/70 §6.3、doc/72 §4.8）。名单在子代理侧自持，不调用编排包函数。
func dropOrchestrationToolsByName(ctx context.Context, tools []tool.BaseTool) []tool.BaseTool {
	reserved := map[string]bool{
		"delegate_task": true, "create_orchestration": true,
		"revise_orchestration": true, "continue_orchestration": true,
		"create_successor_orchestration": true,
		"wait_task":                      true,
	}
	out := make([]tool.BaseTool, 0, len(tools))
	for _, t := range tools {
		info, err := t.Info(ctx)
		if err != nil {
			out = append(out, t)
			continue
		}
		if !reserved[info.Name] {
			out = append(out, t)
		}
	}
	return out
}
