// 本文件是持久 Task 的三个模型工具（方案真源 = doc/70 §5.3/§7.1；施工包 §6.3）：
//
//	delegate_task / create_orchestration —— 只进普通 mAgent 根池（NewWorker 冻结基座），
//	    子代理入口快照剔掉（agents.go dropAgentOrchestrationTools），Task 执行者装配也不给。
//	 submit_task_result —— 不进冻结基座；只在 Task 执行 run 的装配里 append（agent_task_runner.go），
//	    普通聊天 run 的调用面里没有它。
//
// 三把都只做「拆参数 → 调统一创建/提交服务 → 翻人话」，校验只有 store/ graph 层一份。
// 身份全部取自 run context（runengine.TaskBox 的 session/run、journalTarget 的 epoch、agentTaskRunBox 的
// taskId、runengine.WorkspaceFrom 的项目根），不信任模型传来的任何 ID——模型入参里没有这些字段。
package orchestration

import "yk-tako-eino/internal/runengine"

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/cloudwego/eino/components/tool"
	"github.com/cloudwego/eino/components/tool/utils"
	"github.com/cloudwego/eino/compose"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
)

// executionModePrompt 是「执行方式」规则块（doc/82 §6.7；施工包 §6.7 逐字）：静态拼进系统提示，
// 与 taskBoardPrompt 同层。它回答「先判断工作怎样完成，再选工具」——同步子代理、持久 Task、
// 后台命令、编排组各自的适用面，以及不许为显得有计划而造执行单元。
const executionModePrompt = `## 执行方式
先判断工作怎样完成，再选工具。不要为了显得有计划而创建执行单元。
1. 当前上下文能完成：直接做。
2. 需要独立上下文，且下一步就依赖结果：调用同步子代理，等它返回。
3. 工作能离开当前 run、需要持久身份、后台推进或恢复：使用持久 Task。
   拿到 taskId 后，先做不依赖它的工作；需要结果时用 wait_task；
   没有别的工作可结束本轮，等待持久通知。
4. 多件工作共享一个最终交付，且依赖已经确认：创建编排组。
   只连真实结果依赖；最终节点由 finalTaskId 指向。
5. 图执行中发现新工作：最终节点尚未开始时，读取最新 planRevision 后修订；
   已交付或目标整体失效时，走继任组，不重写历史。
6. 命令可能超过前台等待窗口：bash 启动后拿命令号；
   继续独立工作；需要结果时用 bash_output 读取或等待，必要时 stop_bash 停止。
7. shared 组不要并行写同一工作根；需要并行修改时使用 isolated 工作现场。
不要：为了画出复杂图而增加节点；把文件写入冲突伪装成结果依赖；
预先编造尚未确认的未来节点；用提示词代替权限、隔离或执行权。`

// dropAgentOrchestrationTools 把「创建与改图」类工具从入口快照里剔掉（doc/70 §6.3、doc/72 §4.8）。
// 剔在 base = 继承档、exclude_tools 档、tools 白名单档三档的共同来源——一份过滤管三条路。
func dropAgentOrchestrationTools(ctx context.Context, tools []tool.BaseTool) []tool.BaseTool {
	reserved := map[string]bool{
		"delegate_task": true, "create_orchestration": true,
		"revise_orchestration": true, "continue_orchestration": true,
		"create_successor_orchestration": true,
		// wait_task 属于根池（来源会话按任务号等待），子代理入口快照统一剔掉（施工包 §4-10）：
		// 这里是继承档/排除档/白名单档三档的共同来源，不在这里剔新规格会默认继承它。
		"wait_task": true,
	}
	out := make([]tool.BaseTool, 0, len(tools))
	for _, t := range tools {
		info, err := t.Info(ctx)
		if err != nil {
			out = append(out, t) // 拿不到名的原样保留：过滤不该顺手改装配结果
			continue
		}
		if !reserved[info.Name] {
			out = append(out, t)
		}
	}
	return out
}

// agentTaskRunBox 是 Task 执行 run 的身份盒：装配时（agent_task_runner.go）由领取路径塞进
// ctx，submit_task_result 据此知道「我在为哪件 Task 干活」；worker.run 据此打 trace 归属
// 属性（doc/70 §10.3）。普通聊天 run 没有它，submit_task_result 调用即被拒——权限面不是
// 靠池子删干净，而是工具自己再看一眼 ctx。
type agentTaskRunBox struct {
	TaskID          string
	OrchestrationID string
	// SourceRunID 是创建这件编排的来源 run（trace 对读用）；产品 API 手工创建为空串。
	SourceRunID string
	// InputTimeout 是 Task 提问的截止时长（-task-input-timeout）：>0 时 openWaitRow 落 expires_at，
	// 0 表示不限时。装配与 resume 两条路都从这里注入，保证启动与恢复看到同一个值。
	InputTimeout time.Duration
	// doc/74：隔离执行的工作区信息，领取时由 prepareTaskWork 填好。
	// WorkRoot 非空 = worker 用它顶掉原项目目录作为工具根（执行者不直接碰原项目）。
	WorkRoot string
	// RuntimeRoot 是该组的运行资源区：bash/fetch/搜索全文写这里，不写进 content。
	RuntimeRoot       string
	ExtraWriteRoots   []string
	WorkspaceMode     string
	WorkspaceProvider string
	ConflictCount     int
}

type agentTaskRunBoxKey struct{}

func withAgentTaskRunBox(ctx context.Context, b *agentTaskRunBox) context.Context {
	return context.WithValue(ctx, agentTaskRunBoxKey{}, b)
}

func agentTaskRunBoxFrom(ctx context.Context) *agentTaskRunBox {
	b, _ := ctx.Value(agentTaskRunBoxKey{}).(*agentTaskRunBox)
	return b
}

// HasAgentTaskRunBox 报告 ctx 里是否有 Task 执行身份盒（子代理域只问有无，不碰盒字段）。
func HasAgentTaskRunBox(ctx context.Context) bool { return agentTaskRunBoxFrom(ctx) != nil }


// planEnvFromProfile 从当前 run 的装配产物取模型 ref 校验口。没有 profile（单测）时
// resolveModel 为 nil，创建服务跳过模型校验——与 runengine.PlanEnv 的约定一致。
func planEnvFromProfile(ctx context.Context) runengine.PlanEnv {
	prof := runengine.ProfileFrom(ctx)
	if prof == nil || prof.Resolver == nil {
		return runengine.PlanEnv{}
	}
	r := prof.Resolver
	return runengine.NewPlanEnv(func(ctx context.Context, ref string) error {
		_, err := r.Get(ctx, ref)
		return err
	})
}

// taskCreateErrText 把创建服务的业务错误翻成给模型看的句子。错误经 wrapToolErrors 变成
// 「错误：」开头的 tool 结果回注，模型可以改参数重试。
func taskCreateErrText(err error) string {
	var pe *planError
	var wce *workspaceConfigError
	switch {
	case errors.As(err, &pe):
		return "任务计划不合法：" + pe.reason
	case errors.As(err, &wce):
		return "工作区配置不合法：" + wce.reason
	case errors.Is(err, runengine.ErrPlanConflict):
		return "这个创建键已经用于另一份计划，换一个键或改回原计划"
	case errors.Is(err, runengine.ErrCreateSource):
		return "来源会话无效：不存在、已删除或不是本人的普通聊天会话"
	case errors.Is(err, runengine.ErrCreateWorkspace):
		return "项目无效：必须挂在来源会话上且本人可见"
	case errors.Is(err, runengine.ErrCreateAgent):
		return "找不到执行者规格（用当前可用的子代理名）：" + err.Error()
	case errors.Is(err, runengine.ErrCreateModel):
		return "模型不可用（留空继承或换一个已配置的 ref）：" + err.Error()
	default:
		return "创建任务失败：" + err.Error()
	}
}

// delegateTaskInput 是 delegate_task 的入参 schema（InferTool 反射生成）。
// 与看板工具 TaskCreate 明确分开（doc/70 §5.1）：那把记的是本 run 的待办步骤，
// 这把创建的是独立执行的持久 Task——执行者看不到本会话，content 必须自包含。
type delegateTaskInput struct {
	Content  string `json:"content" jsonschema:"description=任务全文：自包含、离开本会话也能独立执行的工作说明（目标、要写的文件、验收标准）"`
	Agent    string `json:"agent" jsonschema:"description=执行者规格名（当前可用的子代理名）"`
	ModelRef string `json:"modelRef,omitempty" jsonschema:"description=可选；缺省继承该执行者的模型配置"`
	// PlanCheckpoint=true：这件 Task 成功后暂停组，等一次计划复核（doc/72 §6.1）。
	PlanCheckpoint bool `json:"planCheckpoint,omitempty" jsonschema:"description=可选；这件任务成功后暂停整组，等一次计划复核再继续"`
	// 工作区配置（doc/74 §4.1）：schema 只讲独立工作现场与通用验证，不出现 Git 要求。
	WorkspaceMode string `json:"workspaceMode,omitempty" jsonschema:"description=可选；isolated=在独立工作现场执行（与其他并行任务互不覆盖），缺省 shared=与本组其他任务共用工作现场；两种模式的结果都验证后发布回项目"`
	VerifyCommand string `json:"verifyCommand,omitempty" jsonschema:"description=可选；仅 isolated 可用：结果接受前在工作现场内运行的通用检查命令（如 npm test），通过才接受结果"`
}

// newDelegateTaskTool 造 delegate_task：创建一件单节点编排组（持久 Task），立即返回
// {taskId, orchestrationId, status}——不在这次调用里等执行完。幂等键由运行时派生
// （当前 run + 工具调用 id）：每次调用是一次独立的创建意图，resume 重放不会重执行工具，
// 因此不需要模型自己发明键。
func newDelegateTaskTool(store *Store) (tool.BaseTool, error) {
	return utils.InferTool("delegate_task",
		"把一件工作委派给独立执行者异步完成：立即返回任务号；需要结果时用 `wait_task` 等待；"+
			"完成/失败会以持久通知回到本会话。"+
			"content 必须自包含（执行者看不到本会话的任何历史，也看不到本次对话）。"+delegationWaitHint,
		func(ctx context.Context, in delegateTaskInput) (string, error) {
			return handleDelegateTask(ctx, store, in)
		})
}

func handleDelegateTask(ctx context.Context, store *Store, in delegateTaskInput) (string, error) {
	box := runengine.TaskBoxFrom(ctx)
	if box == nil {
		return "", fmt.Errorf("delegate_task 不可用（没有 run 身份）")
	}
	p, ok := runengine.PrincipalFromCtx(ctx)
	if !ok {
		return "", fmt.Errorf("delegate_task 不可用（没有租户身份）")
	}
	callID := compose.GetToolCallID(ctx)
	if callID == "" {
		return "", fmt.Errorf("delegate_task 不可用（没有工具调用坐标）")
	}
	ws, err := store.core.RunWorkspace(ctx, box.Run())
	if err != nil || ws == "" {
		return "", fmt.Errorf("读取 run 项目失败: %w", err)
	}
	resp, err := store.CreateAgentTask(ctx, p, runengine.CreateTaskCommand{
		IdempotencyKey:  string(box.Run()) + ":" + callID,
		WorkspaceID:     ws,
		SourceSessionID: box.Session(),
		SourceRunID:     string(box.Run()),
		Content:         in.Content,
		Agent:           in.Agent,
		ModelRef:        in.ModelRef,
		PlanCheckpoint:  in.PlanCheckpoint,
		WorkspaceMode:   in.WorkspaceMode,
		VerifyCommand:   in.VerifyCommand,
	}, planEnvFromProfile(ctx))
	if err != nil {
		return "", fmt.Errorf("%s", taskCreateErrText(err))
	}
	b, _ := json.Marshal(map[string]string{
		"taskId": resp.TaskID, "orchestrationId": resp.OrchestrationID, "status": resp.Status,
	})
	return string(b), nil
}

// orchestrationTaskInput / orchestrationLinkInput 是 create_orchestration 的节点与边入参。
// 不复用 runengine.PlanTask：那份的 json tag 是 plan_hash 规范化的哈希输入（不能动 omitempty），
// 工具 schema 的形状在这里独立声明、创建前转回 runengine.PlanTask。
type orchestrationTaskInput struct {
	Key      string `json:"key" jsonschema:"description=组内唯一标识（字母数字开头的 1–64 位字母数字、_ 或 -）；依赖边用 key 引用"`
	Content  string `json:"content" jsonschema:"description=任务全文：自包含、离开本会话也能独立执行的工作说明"`
	Agent    string `json:"agent" jsonschema:"description=执行者规格名（当前可用的子代理名）"`
	ModelRef string `json:"modelRef,omitempty" jsonschema:"description=可选；缺省继承该执行者的模型配置"`
	// PlanCheckpoint=true：本节点成功后暂停整组，等一次计划复核（doc/72 §4.1）。
	PlanCheckpoint bool `json:"planCheckpoint,omitempty" jsonschema:"description=可选；本节点成功后暂停整组，等一次计划复核再继续"`
}

type orchestrationLinkInput struct {
	Parent string `json:"parent" jsonschema:"description=上游 Task 的 key"`
	Child  string `json:"child" jsonschema:"description=下游 Task 的 key（上游成功后才开跑）"`
}

type createOrchestrationInput struct {
	Goal  string                   `json:"goal" jsonschema:"description=整个编排要达成的目标，写清最终要交付什么"`
	Tasks []orchestrationTaskInput `json:"tasks" jsonschema:"description=全部节点（1–32 件），恰好一个没有下游的节点是最终交付"`
	Links []orchestrationLinkInput `json:"links,omitempty" jsonschema:"description=依赖边：parent 成功后 child 才具备执行资格"`
	// 工作区配置（doc/74 §4.1）：整组一个模式，不允许每节点混合。
	WorkspaceMode string `json:"workspaceMode,omitempty" jsonschema:"description=可选；isolated=整组在各自独立工作现场执行（并行任务互不覆盖），缺省 shared=整组共用一个工作现场；两种模式的结果都验证后发布回项目"`
	VerifyCommand string `json:"verifyCommand,omitempty" jsonschema:"description=可选；仅 isolated 可用：结果接受前在工作现场内运行的通用检查命令（如 npm test），通过才接受结果"`
}

// newCreateOrchestrationTool 造 create_orchestration：一次提交当前已知的节点与边（初始 DAG），
// 原子建组——不存在「先建 A 再补 B」的中间态。建好后调度程序按依赖与容量自动推进。
func newCreateOrchestrationTool(store *Store) (tool.BaseTool, error) {
	return utils.InferTool("create_orchestration",
		"一次提交当前已知的节点与边，之后可按事实修订（例如并行调研 A、B 后汇总成报告）："+
			"原子创建整组，立即返回编排组号与最终节点号；"+
			"各节点完成后按依赖自动推进，整组完成/失败以持久通知回到本会话。"+delegationWaitHint,
		func(ctx context.Context, in createOrchestrationInput) (string, error) {
			return handleCreateOrchestration(ctx, store, in)
		})
}

func handleCreateOrchestration(ctx context.Context, store *Store, in createOrchestrationInput) (string, error) {
	box := runengine.TaskBoxFrom(ctx)
	if box == nil {
		return "", fmt.Errorf("create_orchestration 不可用（没有 run 身份）")
	}
	p, ok := runengine.PrincipalFromCtx(ctx)
	if !ok {
		return "", fmt.Errorf("create_orchestration 不可用（没有租户身份）")
	}
	callID := compose.GetToolCallID(ctx)
	if callID == "" {
		return "", fmt.Errorf("create_orchestration 不可用（没有工具调用坐标）")
	}
	ws, err := store.core.RunWorkspace(ctx, box.Run())
	if err != nil || ws == "" {
		return "", fmt.Errorf("读取 run 项目失败: %w", err)
	}
	cmd := runengine.CreateOrchestrationCommand{
		IdempotencyKey:  string(box.Run()) + ":" + callID,
		WorkspaceID:     ws,
		SourceSessionID: box.Session(),
		SourceRunID:     string(box.Run()),
		Goal:            in.Goal,
		WorkspaceMode:   in.WorkspaceMode,
		VerifyCommand:   in.VerifyCommand,
	}
	for _, t := range in.Tasks {
		cmd.Tasks = append(cmd.Tasks, runengine.PlanTask{
			Key: t.Key, Content: t.Content, Agent: t.Agent, ModelRef: t.ModelRef,
			PlanCheckpoint: t.PlanCheckpoint,
		})
	}
	for _, l := range in.Links {
		cmd.Links = append(cmd.Links, runengine.PlanLink{Parent: l.Parent, Child: l.Child})
	}
	resp, err := store.CreateAgentOrchestration(ctx, p, cmd, planEnvFromProfile(ctx))
	if err != nil {
		return "", fmt.Errorf("%s", taskCreateErrText(err))
	}
	// 回执与 POST /api/orchestrations 同形同序（orchestrationId → status → finalTaskId）：
	// finalTaskId 是组的终点任务号，调用方据此 wait_task／修订（doc/82 §6.3）。
	// 直接 marshal 结构体——map 会按字母序重排键，字节与 HTTP 端点对不上。
	b, _ := json.Marshal(resp)
	return string(b), nil
}

// delegationWaitHint 是两把创建工具共有的行为提示：结果怎么回来（持久通知 + 恢复 run + wait_task），
// 以及「不要在 content 里要求执行者向你汇报」——执行者只向 submit_task_result 交结果。
const delegationWaitHint = "有不依赖结果的工作就继续；需要结果时用 `wait_task` 等待；" +
	"也可以结束本轮，任务失败、中断或整组完成时你会收到持久通知，收到后再决定下一步。"

// revisionToolTaskInput 是修订新增节点的工具入参（与 HTTP 的 revisionTaskInput 同形状，
// 但 schema 要 jsonschema tag）。
type revisionToolTaskInput struct {
	Key            string `json:"key" jsonschema:"description=组内唯一标识（不得与已有节点重复）"`
	Content        string `json:"content" jsonschema:"description=任务全文：自包含、离开本会话也能独立执行"`
	Agent          string `json:"agent" jsonschema:"description=执行者规格名（当前可用的子代理名）"`
	ModelRef       string `json:"modelRef,omitempty" jsonschema:"description=可选；缺省继承该执行者的模型配置"`
	PlanCheckpoint bool   `json:"planCheckpoint,omitempty" jsonschema:"description=可选；本节点成功后暂停整组，等一次计划复核"`
}

type reviseOrchestrationInput struct {
	OrchestrationID string                   `json:"orchestrationId" jsonschema:"description=要修订的编排组 id（来自创建回执或计划复核输入）"`
	BaseRevision    int                      `json:"baseRevision" jsonschema:"description=你看到的计划版本号（组字段 planRevision）；不是最新值会被拒绝"`
	Reason          string                   `json:"reason" jsonschema:"description=这次为什么改计划：写给用户看的说明"`
	AddTasks        []revisionToolTaskInput  `json:"addTasks,omitempty" jsonschema:"description=新增节点"`
	AddLinks        []orchestrationLinkInput `json:"addLinks,omitempty" jsonschema:"description=新增依赖边（端点可为已有 key 或新增 key）"`
	CancelTasks     []string                 `json:"cancelTasks,omitempty" jsonschema:"description=取消尚未开始的节点（pending/ready/blocked）的 key"`
	FinalTaskKey    string                   `json:"finalTaskKey,omitempty" jsonschema:"description=可选：更换最终交付节点（新 key 或已有 pending/ready 节点）"`
}

type continueOrchestrationInput struct {
	OrchestrationID string `json:"orchestrationId" jsonschema:"description=要继续的编排组 id"`
	BaseRevision    int    `json:"baseRevision" jsonschema:"description=你看到的计划版本号；不是最新值会被拒绝"`
}

// revisionErrText 把修订/继续服务的业务错误翻成给模型看的句子。状态类拒绝让模型先读最新计划，
// 而不是盲目重试同一个 baseRevision。
func revisionErrText(err error) string {
	var pe *planError
	switch {
	case errors.As(err, &pe):
		return "计划修订不合法：" + pe.reason
	case errors.Is(err, errRevisionStale):
		return "你手上的 baseRevision 已过期：计划已有新修订，先读取最新计划再重试"
	case errors.Is(err, errOrchNotRevisable):
		return "这个编排组现在不能修订或继续（不在进行中、最终 Task 已开始，或当前状态不允许）"
	case errors.Is(err, errRevisionConflict):
		return "这个修订键已经用于另一次修订，换一个键或改回原命令"
	case errors.Is(err, runengine.ErrOrchNotFound):
		return "找不到这个编排组"
	case errors.Is(err, runengine.ErrCreateAgent), errors.Is(err, runengine.ErrCreateModel):
		return taskCreateErrText(err)
	default:
		return "修订计划失败：" + err.Error()
	}
}

// checkOrchOwnedByRun 校验目标组属于当前 run 的来源会话（doc/72 §4.8）：模型入参里的
// orchestrationId 可能来自别处，归属只看 run context，不信模型自报。
func checkOrchOwnedByRun(ctx context.Context, store *Store, box *runengine.TaskBox, p runengine.Principal, orchID string) error {
	var src string
	res := store.db.WithContext(ctx).Raw(
		`SELECT source_session_id FROM agent_orchestrations WHERE id = ? AND tenant_id = ?`,
		orchID, p.TenantID).Scan(&src)
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return runengine.ErrOrchNotFound
	}
	if runengine.SessionID(src) != box.Session() {
		return runengine.ErrOrchNotFound // 别人的组：与不存在同判，不泄漏存在性
	}
	return nil
}

// newReviseOrchestrationTool 造 revise_orchestration：把一次计划修订提交给统一服务
// （与 POST /api/orchestrations/:id/revisions 同一份校验）。修订只改尚未开始的图，
// 立刻生效；组处于计划暂停时修订成功后暂停解除。
func newReviseOrchestrationTool(store *Store) (tool.BaseTool, error) {
	return utils.InferTool("revise_orchestration",
		"调整一个正在进行的编排组：可新增节点与依赖边、取消尚未开始的节点、更换最终交付节点。"+
			"必须带上你看到的 baseRevision；计划已有新修订时会被拒绝，先读取最新计划再试。"+
			"已经开始执行的节点不能改。修订原因会记入时间线并展示给用户。",
		func(ctx context.Context, in reviseOrchestrationInput) (string, error) {
			return handleReviseOrchestration(ctx, store, in)
		})
}

func handleReviseOrchestration(ctx context.Context, store *Store, in reviseOrchestrationInput) (string, error) {
	box := runengine.TaskBoxFrom(ctx)
	if box == nil {
		return "", fmt.Errorf("revise_orchestration 不可用（没有 run 身份）")
	}
	p, ok := runengine.PrincipalFromCtx(ctx)
	if !ok {
		return "", fmt.Errorf("revise_orchestration 不可用（没有租户身份）")
	}
	callID := compose.GetToolCallID(ctx)
	if callID == "" {
		return "", fmt.Errorf("revise_orchestration 不可用（没有工具调用坐标）")
	}
	if err := checkOrchOwnedByRun(ctx, store, box, p, in.OrchestrationID); err != nil {
		return "", fmt.Errorf("%s", revisionErrText(err))
	}
	cmd := RevisionCommand{
		IdempotencyKey: string(box.Run()) + ":" + callID,
		BaseRevision:   in.BaseRevision,
		Reason:         in.Reason,
		SourceRunID:    string(box.Run()),
		CancelTasks:    in.CancelTasks,
		FinalTaskKey:   in.FinalTaskKey,
	}
	for _, t := range in.AddTasks {
		cmd.AddTasks = append(cmd.AddTasks, runengine.PlanTask{
			Key: t.Key, Content: t.Content, Agent: t.Agent, ModelRef: t.ModelRef,
			PlanCheckpoint: t.PlanCheckpoint,
		})
	}
	for _, l := range in.AddLinks {
		cmd.AddLinks = append(cmd.AddLinks, runengine.PlanLink{Parent: l.Parent, Child: l.Child})
	}
	resp, err := store.CreatePlanRevision(ctx, p, in.OrchestrationID, cmd, planEnvFromProfile(ctx))
	if err != nil {
		return "", fmt.Errorf("%s", revisionErrText(err))
	}
	b, _ := json.Marshal(map[string]any{
		"orchestrationId": resp.OrchestrationID, "revision": resp.Revision,
		"finalTaskId": resp.FinalTaskID, "planHold": resp.PlanHold,
		"addedTaskIds": resp.AddedTaskIDs,
	})
	return string(b), nil
}

// newContinueOrchestrationTool 造 continue_orchestration：确认当前计划、解除计划暂停。
// baseRevision 与组上版本不一致即拒绝——模型看到的是旧图时不能替用户放行。
func newContinueOrchestrationTool(store *Store) (tool.BaseTool, error) {
	return utils.InferTool("continue_orchestration",
		"确认当前计划并按原图继续执行（用于计划复核暂停后放行）。必须带上你看到的 baseRevision，"+
			"计划已有新修订时会被拒绝。若计划需要调整，先用 revise_orchestration 改图。",
		func(ctx context.Context, in continueOrchestrationInput) (string, error) {
			return handleContinueOrchestration(ctx, store, in)
		})
}

func handleContinueOrchestration(ctx context.Context, store *Store, in continueOrchestrationInput) (string, error) {
	box := runengine.TaskBoxFrom(ctx)
	if box == nil {
		return "", fmt.Errorf("continue_orchestration 不可用（没有 run 身份）")
	}
	p, ok := runengine.PrincipalFromCtx(ctx)
	if !ok {
		return "", fmt.Errorf("continue_orchestration 不可用（没有租户身份）")
	}
	if err := checkOrchOwnedByRun(ctx, store, box, p, in.OrchestrationID); err != nil {
		return "", fmt.Errorf("%s", revisionErrText(err))
	}
	resp, err := store.ContinueOrchestration(ctx, p, in.OrchestrationID, in.BaseRevision)
	if err != nil {
		return "", fmt.Errorf("%s", revisionErrText(err))
	}
	b, _ := json.Marshal(map[string]any{
		"orchestrationId": resp.OrchestrationID, "revision": resp.Revision, "planHold": resp.PlanHold,
	})
	return string(b), nil
}

// successorAssessmentInput 是 create_successor_orchestration 的目标可行性判定入参。
type successorAssessmentInput struct {
	Outcome  string `json:"outcome" jsonschema:"description=只有 feasible：按原目标仍有可行路径；其它值会被拒绝（不可行或没把握时不要调用本工具，改为向用户说明）"`
	Evidence string `json:"evidence" jsonschema:"description=可行性证据：为什么原目标仍可达成、哪一步错了、新计划如何绕开"`
}

type successorReuseInput struct {
	TaskID         string `json:"taskId" jsonschema:"description=仍有效结果的来源 Task id（原组或它前代里的成功任务）"`
	ResultRevision int    `json:"resultRevision" jsonschema:"description=该 Task 的结果版本号（result.resultRevision）"`
}

type createSuccessorInput struct {
	OrchestrationID string                   `json:"orchestrationId" jsonschema:"description=要重规划的原编排组 id"`
	GoalAssessment  successorAssessmentInput `json:"goalAssessment" jsonschema:"description=目标可行性判定：必须判定原目标可行才能创建继任组"`
	Reason          string                   `json:"reason" jsonschema:"description=为什么要重规划：哪一步失败、原计划哪里不可行（写给用户看）"`
	SuccessorReason string                   `json:"successorReason" jsonschema:"description=为什么用继任组而不是在原组上改（目标变了／需要从头换路径）"`
	NoReplay        []string                 `json:"noReplay,omitempty" jsonschema:"description=不得重放的动作：已经产生外部副作用、不能再来一遍的步骤（最多 16 条）"`
	Reuse           []successorReuseInput    `json:"reuse,omitempty" jsonschema:"description=仍有效的结果：可被继任组无父节点直接带入工作现场（最多 32 条）"`
	Goal            string                   `json:"goal" jsonschema:"description=继任组要达成的目标（可以就是原目标，路径不同）"`
	Tasks           []orchestrationTaskInput `json:"tasks" jsonschema:"description=继任组的全部节点（1–32 件），恰好一个没有下游的节点是最终交付"`
	Links           []orchestrationLinkInput `json:"links,omitempty" jsonschema:"description=依赖边：parent 成功后 child 才具备执行资格"`
	WorkspaceMode   string                   `json:"workspaceMode,omitempty" jsonschema:"description=可选；缺省继承原组；isolated=各自独立工作现场"`
	VerifyCommand   string                   `json:"verifyCommand,omitempty" jsonschema:"description=可选；缺省继承原组；结果接受前在工作现场运行的检查命令"`
}

// successorErrText 把继任创建的业务错误翻成给模型看的句子。不可重试的拒绝要说清为什么，
// 让模型转成给用户的解释而不是盲目重试。
func successorErrText(err error) string {
	var se *successorError
	switch {
	case errors.As(err, &se):
		return "继任方案不合法：" + se.Reason
	case errors.Is(err, errSuccessorRefused):
		return "这个编排组现在不能创建继任组（已经有过继任组，或状态不允许）"
	case errors.Is(err, runengine.ErrOrchNotFound):
		return "找不到这个编排组"
	case errors.Is(err, runengine.ErrPlanConflict):
		return "这个创建键已经用于另一份继任方案，换一个键或改回原方案"
	case errors.Is(err, runengine.ErrCreateWorkspace), errors.Is(err, runengine.ErrCreateAgent), errors.Is(err, runengine.ErrCreateModel):
		return taskCreateErrText(err)
	default:
		return "创建继任组失败：" + err.Error()
	}
}

// newCreateSuccessorOrchestrationTool 造 create_successor_orchestration（doc/75 §4.1）：
// 目标需要换一条路时，停止原组并建一个继任组；幂等键由 run + 工具调用坐标派生。
// 只有计划复核 run 拿得到它（工具白名单），执行者与子代理都剔掉。
func newCreateSuccessorOrchestrationTool(store *Store) (tool.BaseTool, error) {
	return utils.InferTool("create_successor_orchestration",
		"原目标仍可行、但原计划走不通时，停止原编排组并创建一个继任组按新计划达成同一目标。"+
			"必须给出目标可行性证据、复用仍然有效的结果、声明不得重放的动作；原组已终态则继任组立即开始，"+
			"否则先停止原组、继任组等原组收尾后自动开始。目标本身不可行或没把握时不要调用，改为向用户说明。",
		func(ctx context.Context, in createSuccessorInput) (string, error) {
			return handleCreateSuccessorOrchestration(ctx, store, in)
		})
}

func handleCreateSuccessorOrchestration(ctx context.Context, store *Store, in createSuccessorInput) (string, error) {
	box := runengine.TaskBoxFrom(ctx)
	if box == nil {
		return "", fmt.Errorf("create_successor_orchestration 不可用（没有 run 身份）")
	}
	p, ok := runengine.PrincipalFromCtx(ctx)
	if !ok {
		return "", fmt.Errorf("create_successor_orchestration 不可用（没有租户身份）")
	}
	callID := compose.GetToolCallID(ctx)
	if callID == "" {
		return "", fmt.Errorf("create_successor_orchestration 不可用（没有工具调用坐标）")
	}
	if err := checkOrchOwnedByRun(ctx, store, box, p, in.OrchestrationID); err != nil {
		return "", fmt.Errorf("%s", successorErrText(err))
	}
	cmd := SuccessorCommand{
		IdempotencyKey:  string(box.Run()) + ":" + callID,
		GoalAssessment:  GoalAssessment{Outcome: in.GoalAssessment.Outcome, Evidence: in.GoalAssessment.Evidence},
		Reason:          in.Reason,
		SuccessorReason: in.SuccessorReason,
		NoReplay:        in.NoReplay,
		Goal:            in.Goal,
		WorkspaceMode:   in.WorkspaceMode,
		VerifyCommand:   in.VerifyCommand,
		SourceRunID:     string(box.Run()),
	}
	for _, r := range in.Reuse {
		cmd.Reuse = append(cmd.Reuse, SuccessorReuseRef{TaskID: r.TaskID, ResultRevision: r.ResultRevision})
	}
	for _, t := range in.Tasks {
		cmd.Tasks = append(cmd.Tasks, runengine.PlanTask{
			Key: t.Key, Content: t.Content, Agent: t.Agent, ModelRef: t.ModelRef,
			PlanCheckpoint: t.PlanCheckpoint,
		})
	}
	for _, l := range in.Links {
		cmd.Links = append(cmd.Links, runengine.PlanLink{Parent: l.Parent, Child: l.Child})
	}
	resp, err := store.CreateSuccessorOrchestration(ctx, p, in.OrchestrationID, cmd, planEnvFromProfile(ctx))
	if err != nil {
		return "", fmt.Errorf("%s", successorErrText(err))
	}
	b, _ := json.Marshal(map[string]any{
		"orchestrationId": resp.OrchestrationID, "status": resp.Status,
		"replanOf": resp.ReplanOf, "replanDepth": resp.ReplanDepth,
	})
	return string(b), nil
}

// submitTaskArtifactInput 是结果里一个产物引用的入参形状。
type submitTaskArtifactInput struct {
	Path string `json:"path" jsonschema:"description=产物文件路径（项目根的相对路径，必须是已经写出的真实文件）"`
	Kind string `json:"kind" jsonschema:"description=产物种类标签，如 report / code / data"`
}

// submitTaskResultInput 是 submit_task_result 的入参 schema（doc/70 §7.1 的载荷形状）。
type submitTaskResultInput struct {
	Summary   string                    `json:"summary" jsonschema:"description=交接摘要：完成状态、关键结论与产物位置；下游执行者只看它续工，不看你这次的过程"`
	Artifacts []submitTaskArtifactInput `json:"artifacts,omitempty" jsonschema:"description=产物清单：写进项目根的文件（相对路径）与种类"`
	Metadata  map[string]any            `json:"metadata,omitempty" jsonschema:"description=可选：给下游的结构化补充信息（键值对）"`
}

// submitErrText 把提交服务的业务错误翻成给模型看的句子。stale / not_running 是终态拒绝：
// 这场执行已经没有资格交付，重试无意义。
func submitErrText(err error) string {
	switch {
	case errors.Is(err, errSubmitStale):
		return "这次执行已经不是当前一代（执行者被接管或已收尾），提交被拒绝，结果不会生效"
	case errors.Is(err, errSubmitNotRunning):
		return "任务不在运行中（已取消或已被对账收尾），提交被拒绝"
	case errors.Is(err, errSubmitJobsRunning):
		return "任务仍有后台命令未收口（running 或 stopping），先等待或停止并确认终态后再提交"
	default:
		return err.Error()
	}
}

// taskSubmitToolName 是执行者交付工具的保留名（与 tool_search 同类：由程序装入，不属于规格能力面）。
const (
	taskSubmitToolName = "submit_task_result"
	// TaskSubmitToolName 是执行者交付工具的保留名（子代理域按名单过滤 / 池解析用）。
	TaskSubmitToolName = taskSubmitToolName
)

// newSubmitTaskResultTool 造 submit_task_result（doc/70 §7.1）。taskId / run / epoch 全部取自
// run context；提交只写结果列，Task 翻 succeeded 由对账裁决——所以返回体里的 status 恒是 running
// （此刻的真实状态），模型不凭这个回执宣布「已交付」。
func NewSubmitTaskResultTool(store *Store) (tool.BaseTool, error) {
	return utils.InferTool(taskSubmitToolName,
		"提交这件任务的最终结果（交接摘要 + 产物清单 + 可选补充信息）。完成约定工作、把产物写进项目根之后调用它，"+
			"然后结束本轮。不要把工具回执当作已经成功交付：结果通过程序对账裁决，成功与否以任务状态为准。",
		func(ctx context.Context, in submitTaskResultInput) (string, error) {
			return handleSubmitTaskResult(ctx, store, in)
		})
}

func handleSubmitTaskResult(ctx context.Context, store *Store, in submitTaskResultInput) (string, error) {
	box := runengine.TaskBoxFrom(ctx)
	if box == nil {
		return "", fmt.Errorf("submit_task_result 不可用（没有 run 身份）")
	}
	jt, ok := runengine.JournalTargetFrom(ctx)
	if !ok {
		return "", fmt.Errorf("submit_task_result 不可用（没有执行代次）")
	}
	tb := agentTaskRunBoxFrom(ctx)
	if tb == nil {
		return "", fmt.Errorf("submit_task_result 只在任务执行 run 里可用")
	}
	ref, ok := runengine.WorkspaceFrom(ctx)
	if !ok || ref.Root == "" {
		return "", fmt.Errorf("submit_task_result 不可用（没有项目根）")
	}
	result := runengine.TaskResult{Summary: in.Summary, Metadata: in.Metadata}
	for _, a := range in.Artifacts {
		result.Artifacts = append(result.Artifacts, runengine.TaskArtifact{Path: a.Path, Kind: a.Kind})
	}
	revision, err := store.SubmitTaskResult(ctx, tb.TaskID, jt.RunID, jt.Epoch, result, ref.Root)
	if err != nil {
		return "", fmt.Errorf("%s", submitErrText(err))
	}
	trace.SpanFromContext(ctx).SetAttributes(attribute.Int("tako.workspace.result_revision", revision))
	b, _ := json.Marshal(map[string]any{
		"taskId": tb.TaskID, "resultRevision": revision, "status": agentTaskStatusRunning,
	})
	return string(b), nil
}

// waitTaskInput 是 wait_task 的入参 schema（doc/82 §6.2）。
type waitTaskInput struct {
	TaskID string `json:"taskId" jsonschema:"description=要读取或等待的任务号（创建回执里的 taskId 或 finalTaskId）"`
	Wait   bool   `json:"wait,omitempty" jsonschema:"description=可选；true=最多等到一个等待窗口，任务到终态立即返回；缺省 false=立即返回当前状态"`
}

// waitTaskView 是 wait_task 的返回体（doc/82 §6.2）：键序固定
// taskId → orchestrationId → status → result → error。status 派生规则与 API 视图同一
// （存储 running 而当前 run 租约过期 → interrupted，读侧派生不写回）。
// newWaitTaskTool 造 wait_task（doc/82 §6.2）：按任务号读取或等待一件持久 Task 的状态与结果。
// 只能读当前来源会话创建的 Task（其他会话、其他租户与不存在同形拒绝）。唯一写副作用：读到
// 最终 Task 成功时先收口组、再就地认领整组完成通知（§4-12）——让来源 run 自己消费这次交付，
// 不再铸第二场交付 run；读到失败/中断时认领对应的 pending 通知，消掉重复交付。
// 描述里给 publishing 的指引是软提示不是保证：发布准入按项目静默（doc/76 §10.5.1），而
// delegate_task 强制发起 run 挂项目——发起 run 活着时发布进不了准入，继续轮询只会把自己
// 占住项目，收不到终态（2026-11-15 活体三轮实测确认的死锁形态）。
func newWaitTaskTool(store *Store) (tool.BaseTool, error) {
	return utils.InferTool("wait_task",
		"按任务号读取或等待一件持久 Task 的状态与结果。wait=true 最多等一个等待窗口，"+
			"任务到终态立即返回（含租约过期的中断）；wait=false 立即返回当前快照。"+
			"拿到任务号后先做不依赖它的工作，需要结果时再用它等待。"+
			"若等待后仍返回 publishing：结果已保存、发布收尾要等项目里没有其他活 run，"+
			"继续轮询不会推进——请结束本轮回复，整组完成通知会稍后送达。",
		func(ctx context.Context, in waitTaskInput) (string, error) {
			return handleWaitTask(ctx, store, in)
		})
}

func handleWaitTask(ctx context.Context, store *Store, in waitTaskInput) (string, error) {
	box := runengine.TaskBoxFrom(ctx)
	if box == nil {
		return "", fmt.Errorf("wait_task 不可用（没有 run 身份）")
	}
	taskID := strings.TrimSpace(in.TaskID)
	if taskID == "" {
		return "", fmt.Errorf("wait_task 需要 taskId")
	}
	t, o, err := store.readWaitTask(ctx, box.Session(), taskID)
	if err != nil {
		if errors.Is(err, runengine.ErrAgentTaskNotFound) {
			return "", fmt.Errorf("找不到这个任务")
		}
		return "", err
	}
	status, err := store.waitTaskStatus(ctx, t)
	if err != nil {
		return "", err
	}
	// wait=true 且当前仍在推进：短轮询到终态或窗口结束（§4-3）。
	if in.Wait && taskAwaitable(status) {
		if t, o, err = store.pollTaskUntilFinal(ctx, box.Session(), taskID); err != nil {
			return "", err
		}
		if status, err = store.waitTaskStatus(ctx, t); err != nil {
			return "", err
		}
	}
	// 读到终态时的唯一写副作用（§4-12）：不改返回字节，只顺手把这次交付收进当前 run。
	store.claimTaskNotification(ctx, box, t, o, status)
	// 等待窗口、读到的状态与结果版本记在当前 span 上（§6.6）：轮询本身不打面向用户的进度帧。
	waitSpan := trace.SpanFromContext(ctx)
	waitSpan.SetAttributes(
		attribute.Bool("tako.task.wait", in.Wait),
		attribute.String("tako.task.id", t.ID),
		attribute.String("tako.task.observed_status", status),
		attribute.Int("tako.task.result_revision", t.ResultRevision),
	)
	if in.Wait {
		waitSpan.SetAttributes(attribute.Int64("tako.task.wait_window_ms", runengine.WaitWindow().Milliseconds()))
	}
	view := waitTaskView{
		TaskID: t.ID, OrchestrationID: t.OrchestrationID,
		Status: status, Result: runengine.ParseTaskResult(t.Result),
	}
	if t.ErrorCode != "" || t.ErrorMessage != "" {
		view.Error = &taskError{Code: t.ErrorCode, Message: t.ErrorMessage}
	}
	b, _ := json.Marshal(view)
	return string(b), nil
}

// taskAwaitable 报告 wait_task 是否还应继续等待：pending/ready/running/publishing 都还在推进
// （publishing 不是终态，继续等，§4-12）；其余（succeeded/failed/blocked/cancelled/interrupted
// 派生）立即返回。
func taskAwaitable(status string) bool {
	switch status {
	case agentTaskStatusPending, agentTaskStatusReady, agentTaskStatusRunning, agentTaskStatusPublishing:
		return true
	}
	return false
}

// readWaitTask 按任务号读 Task 与它的组，限定「当前来源会话创建」——其他会话、其他租户与不存在
// 同形拒绝（doc/82 §6.2）。归属只看 run context 的来源会话（box.Session()），不信模型自报。
func (s *Store) readWaitTask(ctx context.Context, sessionID runengine.SessionID, taskID string) (runengine.AgentTask, runengine.AgentOrchestration, error) {
	var rows []runengine.AgentTask
	if err := s.db.WithContext(ctx).Raw(`
SELECT t.* FROM agent_tasks t
  JOIN agent_orchestrations o ON o.id = t.orchestration_id
 WHERE t.id = ? AND o.source_session_id = ?`, taskID, sessionID).Scan(&rows).Error; err != nil {
		return runengine.AgentTask{}, runengine.AgentOrchestration{}, err
	}
	if len(rows) == 0 {
		return runengine.AgentTask{}, runengine.AgentOrchestration{}, runengine.ErrAgentTaskNotFound
	}
	var o runengine.AgentOrchestration
	if err := s.db.WithContext(ctx).Where("id = ?", rows[0].OrchestrationID).Take(&o).Error; err != nil {
		return runengine.AgentTask{}, runengine.AgentOrchestration{}, err
	}
	return rows[0], o, nil
}

// waitTaskStatus 按 API 视图同一规则派生状态：存储 running 且当前 run 不在 alive 集合
// （租约过期或 run 行已不在）→ interrupted（读侧派生，不写回）。
func (s *Store) waitTaskStatus(ctx context.Context, t runengine.AgentTask) (string, error) {
	if t.Status != agentTaskStatusRunning || t.CurrentRunID == nil {
		return t.Status, nil
	}
	alive, err := s.aliveRuns(ctx, []string{*t.CurrentRunID})
	if err != nil {
		return "", err
	}
	if !alive[*t.CurrentRunID] {
		return agentTaskStatusInterrupted, nil
	}
	return t.Status, nil
}

// pollTaskUntilFinal 短轮询一件 Task 到终态或窗口结束（doc/82 §4-3）：主键读、不加锁、起始
// 200ms 指数退避到 1s；命中终态（含租约过期的 interrupted 派生）立即返回。
func (s *Store) pollTaskUntilFinal(ctx context.Context, sessionID runengine.SessionID, taskID string) (runengine.AgentTask, runengine.AgentOrchestration, error) {
	deadline := time.Now().Add(runengine.WaitWindow())
	interval := 200 * time.Millisecond
	for {
		t, o, err := s.readWaitTask(ctx, sessionID, taskID)
		if err != nil {
			return runengine.AgentTask{}, runengine.AgentOrchestration{}, err
		}
		status, err := s.waitTaskStatus(ctx, t)
		if err != nil {
			return runengine.AgentTask{}, runengine.AgentOrchestration{}, err
		}
		if !taskAwaitable(status) || !time.Now().Before(deadline) {
			return t, o, nil
		}
		select {
		case <-ctx.Done():
			return t, o, ctx.Err()
		case <-time.After(interval):
		}
		if interval < time.Second {
			interval *= 2
			if interval > time.Second {
				interval = time.Second
			}
		}
	}
}

// claimTaskNotification 是 wait_task 读到终态时的唯一写副作用（doc/82 §4-12），三种查找范围
// 拍定，不按猜测扩大：
//   - 最终节点成功：先跑一次单组收口（收口事务含 orchestration_finished 通知），再按 dedup 键
//     orchestration_finished:<组id>:<结果版本> 找 pending 行就地认领；收不了口 = 查不到 → 不认领。
//   - 当前 Task 失败：按 task_id + kind=task_failed + status=pending 取最新一条认领。
//   - 派生的 interrupted：只有中断通知已落库为 pending 才认领（读侧派生本身不认领）。
//
// 除这三种外不认领别的 kind（含 plan_review_required）。认领失败只记日志不报错——通知的最终
// 消费由本 run 的 RunEnd 对账与调度器兜底，工具只是顺手把「来源 run 还活着」这场交付收掉。
func (s *Store) claimTaskNotification(ctx context.Context, box *runengine.TaskBox, t runengine.AgentTask, o runengine.AgentOrchestration, status string) {
	var notifID string
	switch {
	case status == agentTaskStatusSucceeded && o.FinalTaskID != "" && t.ID == o.FinalTaskID:
		if _, err := s.advanceOrchestration(ctx, o.ID); err != nil {
			log.Printf("wait_task advance %s: %v", o.ID, err)
			return
		}
		key := fmt.Sprintf("%s:%s:%d", runengine.NotifKindOrchFinished, o.ID, t.ResultRevision)
		id, err := s.pendingNotifIDByDedup(ctx, key)
		if err != nil {
			log.Printf("wait_task find notif %s: %v", key, err)
			return
		}
		notifID = id
	case status == agentTaskStatusFailed:
		id, err := s.pendingTaskNotifID(ctx, t.ID, runengine.NotifKindTaskFailed)
		if err != nil {
			log.Printf("wait_task find failed notif %s: %v", t.ID, err)
			return
		}
		notifID = id
	case status == agentTaskStatusInterrupted:
		id, err := s.pendingTaskNotifID(ctx, t.ID, runengine.NotifKindTaskInterrupted)
		if err != nil {
			log.Printf("wait_task find interrupted notif %s: %v", t.ID, err)
			return
		}
		notifID = id
	}
	if notifID == "" {
		return
	}
	if _, err := s.ClaimNotificationInline(ctx, notifID, box.Run(), box.Session()); err != nil {
		log.Printf("wait_task claim %s: %v", notifID, err)
	}
}

// pendingNotifIDByDedup 按去重键找一条仍 pending 的通知 id（找不到 = 空串）。
func (s *Store) pendingNotifIDByDedup(ctx context.Context, dedupKey string) (string, error) {
	var id string
	res := s.db.WithContext(ctx).Raw(
		`SELECT id FROM agent_notifications WHERE dedup_key = ? AND status = ? LIMIT 1`,
		dedupKey, notifStatusPending).Scan(&id)
	if res.Error != nil {
		return "", res.Error
	}
	return id, nil
}

// pendingTaskNotifID 按 task_id + kind 取最新一条仍 pending 的通知 id（找不到 = 空串）：
// 失败与中断通知去重键里含 run/epoch，工具视图拿不到 epoch，不重建键，直接按行取最新一条。
func (s *Store) pendingTaskNotifID(ctx context.Context, taskID, kind string) (string, error) {
	var id string
	res := s.db.WithContext(ctx).Raw(
		`SELECT id FROM agent_notifications
		 WHERE task_id = ? AND kind = ? AND status = ?
		 ORDER BY created_at DESC, id DESC LIMIT 1`,
		taskID, kind, notifStatusPending).Scan(&id)
	if res.Error != nil {
		return "", res.Error
	}
	return id, nil
}

// AppendPoolTools 把编排根池工具追加进 worker 基座（组合根注入）。
func AppendPoolTools(store *Store, pool []tool.BaseTool) ([]tool.BaseTool, error) {
	if store == nil {
		return pool, nil
	}
	for _, mk := range []func(*Store) (tool.BaseTool, error){
		newDelegateTaskTool, newCreateOrchestrationTool,
		newReviseOrchestrationTool, newContinueOrchestrationTool,
		newCreateSuccessorOrchestrationTool,
	} {
		tt, err := mk(store)
		if err != nil {
			return nil, err
		}
		pool = append(pool, runengine.WrapToolErrors(tt))
	}
	bashOut, err := newBashOutputTool(store)
	if err != nil {
		return nil, err
	}
	pool = append(pool, runengine.WrapToolErrors(bashOut))
	stopBash, err := newStopBashTool(store)
	if err != nil {
		return nil, err
	}
	pool = append(pool, runengine.WrapToolErrors(stopBash))
	waitTask, err := newWaitTaskTool(store)
	if err != nil {
		return nil, err
	}
	pool = append(pool, runengine.WrapToolErrors(waitTask))
	return pool, nil
}
