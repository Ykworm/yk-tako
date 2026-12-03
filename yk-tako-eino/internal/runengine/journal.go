// 本文件是崩溃续跑的账本层（doc/30 §6）：把「模型说到哪、哪些工具可能已经跑过」写成 PG 行。
//
// 三处写入全部 root-only：assistant 行由 worker 的事件循环写，tool_call / tool_result 由
// 工具包装层写。包装点必须在 handler 链尾（journalWrapHandler）：一手池在 NewWorker 装配，
// 但 MCP 工具（mcp.go）与委派工具（agents.go）是 run 起手才 append 进 runCtx.Tools 的——
// 只包池会让整类调用漏账。链尾包壳的顺序同时定义了子代理边界：agentSpecHandler 先跑，
// 给子代理的入口快照拿的是未包壳工具；journalTool 里的 callerNameFrom 守卫是第二道闸。
//
// 执行顺序是 journalTool(wrapToolErrors(t))：错误回注在内层（工具自己的错误变成「错误：…」
// 结果、不再上抛），记账在外层——正常结果、工具报错、错误回注都会先留下一条 tool_result 行。
package runengine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"yk-tako-eino/internal/observability"

	"github.com/cloudwego/eino/adk"
	"github.com/cloudwego/eino/components/tool"
	"github.com/cloudwego/eino/compose"
	"github.com/cloudwego/eino/schema"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
)

// errJournalGateLost = 账本写入时本执行者已不是当前令牌持有者（doc/30 §7 围栏）：
// 旧进程的 assistant/tool 行不许落在接管者的账本读取之后。写失败一律升级为 run error。
var errJournalGateLost = errors.New("账本写入时闸已不属于本 run")

// interruptedResultText 是缺 result 的调用在重放时回注给模型的合成结果（doc/30 §9.2，
// 文本逐字节固定）：账本只知道「intent 存在、result 不存在」，不知道工具到底执行没执行——
// 自动重跑会让副作用重复，如实说「结果未知」是唯一安全的默认（at-most-once）。
const interruptedResultText = "错误：工具调用在执行中被进程中断，没有拿到结果；引擎不会自动重跑这次调用。需要的话请重新发起。"

// sanitizeToolText 把工具输出变成 PG text 列能安全接收的字符串：非法 UTF-8 与 NUL 字节
// 都换成 U+FFFD（PG 的 text 两样都不收），合法内容原样保留。
func sanitizeToolText(s string) string {
	return strings.ReplaceAll(strings.ToValidUTF8(s, "\uFFFD"), "\x00", "\uFFFD")
}

// journalTarget 是账本的写入坐标：哪一场 run、哪个接管令牌。由 Worker.Run 塞进 ctx
// （epoch 来自 Run 参数：POST 路径 1，A4a 的 resume 路径传 claim 返回值）。工具与 assistant 行都从这里取。
type journalTarget struct {
	runID RunID
	epoch int64
}

type journalTargetKey struct{}

func withJournalTarget(ctx context.Context, t journalTarget) context.Context {
	return context.WithValue(ctx, journalTargetKey{}, t)
}

func journalTargetFrom(ctx context.Context) (journalTarget, bool) {
	t, ok := ctx.Value(journalTargetKey{}).(journalTarget)
	return t, ok
}

// journalWrapHandler 注册在 handler 链最后一位（overflow guard 之后）：此时一手池、MCP 工具、
// 委派工具都已进 runCtx.Tools，一次遍历把整池换成记账壳。子代理入口快照在 agentSpecHandler
// 里已经做完，拿到的是未包壳工具——子代理内部调用天然不记账。
type journalWrapHandler struct {
	*adk.BaseChatModelAgentMiddleware
	store *Store
}

func (h *journalWrapHandler) BeforeAgent(ctx context.Context, runCtx *adk.ChatModelAgentContext) (context.Context, *adk.ChatModelAgentContext, error) {
	for i, t := range runCtx.Tools {
		runCtx.Tools[i] = journalTool(h.store, t)
	}
	return ctx, runCtx, nil
}

// journalTool 只包可调用工具（ToolsNode 也只执行可调用工具）；Info 透传，声明面不变。
func journalTool(store *Store, t tool.BaseTool) tool.BaseTool {
	inner, ok := t.(tool.InvokableTool)
	if !ok {
		return t
	}
	return &journalInvokableTool{inner: inner, store: store}
}

// journalInvokableTool 是记账壳。intent 写失败**不执行底层工具**（不会出现「副作用发生了但
// 账本没有」）；result 写失败时副作用已经发生，返回错误让 run 走 error——账本留下无结果的
// intent，续跑按「已中断、不自动重跑」处理（doc/30 §9.2）。
type journalInvokableTool struct {
	inner tool.InvokableTool
	store *Store
}

func (t *journalInvokableTool) Info(ctx context.Context) (*schema.ToolInfo, error) {
	return t.inner.Info(ctx)
}

func (t *journalInvokableTool) InvokableRun(ctx context.Context, argumentsInJSON string, opts ...tool.Option) (out string, err error) {
	target, ok := journalTargetFrom(ctx)
	if !ok {
		return t.inner.InvokableRun(ctx, argumentsInJSON, opts...)
	}
	// 第二道子代理闸：即使将来有人把包装点挪到入口快照之前，子代理调用也不落账。
	if name, ok := callerNameFrom(ctx); ok && name != "" {
		return t.inner.InvokableRun(ctx, argumentsInJSON, opts...)
	}
	// 两道直通闸之后才开 span：子代理内部工具调用不是本包装链的记账对象
	// （doc/54 §6），给它半条无名 span 只会污染时间线。kind 用 CLIENT 对齐
	// eino 官方 APMPlus callback 的工具 span（doc/54 §2.7）。
	ctx, span := observability.Tracer().Start(ctx, "execute_tool", trace.WithSpanKind(trace.SpanKindClient))
	span.SetAttributes(
		attribute.String(attrOperation, "execute_tool"),
		attribute.String("gen_ai.tool.type", "function"),
		attribute.String(attrSpanKind, "tool"),
		attribute.String(attrSystem, "tako"),
	)
	defer func() {
		switch {
		case err == nil:
			span.SetStatus(codes.Ok, "")
		case errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded):
			span.SetStatus(codes.Unset, "")
		default:
			span.SetAttributes(attribute.String("error.type", "tool_error"))
			span.RecordError(err)
			span.SetStatus(codes.Error, err.Error())
		}
		span.End()
	}()
	info, err := t.inner.Info(ctx)
	if err != nil {
		return "", err
	}
	callID := compose.GetToolCallID(ctx)
	span.SetName("execute_tool " + info.Name)
	span.SetAttributes(attribute.String("gen_ai.tool.name", info.Name),
		attribute.String(attrRunInfoName, info.Name),
		attribute.String(attrRunInfoComp, "Tool"))
	if callID != "" {
		span.SetAttributes(attribute.String("gen_ai.tool.call.id", callID))
	}
	observability.SetTextJSON(span, "gen_ai.tool.call.arguments", argumentsInJSON)
	if err := t.store.InsertJournal(ctx, RunJournal{
		RunID: target.runID, Epoch: target.epoch, Role: "tool_call",
		ToolCallID: callID, ToolName: info.Name, Args: argumentsInJSON,
	}); err != nil {
		return "", fmt.Errorf("账本 tool_call 写入失败，工具未执行: %w", err)
	}
	out, err = t.inner.InvokableRun(ctx, argumentsInJSON, opts...)
	if err != nil {
		// 工具错误已被内层 wrapToolErrors 转成结果，能走到这里的是取消/中断一类的真错误：
		// 不写 result，run 照常走 error 出口；账本留下 intent = 「可能执行过、结果不可知」。
		return "", err
	}
	// 工具输出可以是任意字节（read_text_file 读到 .git 对象、bash 回二进制）。账本、mh 与 runlog
	// 都是 PG text 列：无效 UTF-8 与 NUL 字节都会让整场 run 在记账或收尾时失败（实测：交付 run
	// 读 git 对象 → INSERT run_journal 报 SQLSTATE 22021）。在工具出口统一换成 U+FFFD，
	// 下游（帧／runlog／resume 输入）看到的也是同一个字符串。
	out = sanitizeToolText(out)
	observability.SetTextJSON(span, "gen_ai.tool.call.result", out)
	if err := t.store.InsertJournal(ctx, RunJournal{
		RunID: target.runID, Epoch: target.epoch, Role: "tool_result",
		Text: out, ToolCallID: callID, ToolName: info.Name,
	}); err != nil {
		return "", fmt.Errorf("账本 tool_result 写入失败（工具已执行）: %w", err)
	}
	return out, nil
}

// journalReplay 是账本重放的产物（doc/30 §9.1）：模型输入行、EndRun 的两个投影所用 turn、
// resume 帧正文（所有 root assistant 正文拼接）、以及「最后一条 assistant 没有 tool_calls」的终点判定。
//
// Waits / PlanApproved 是 doc/47 §3.3 的 resume 第三分支：缺结果的「等人」调用按 ToolCallID
// 对上 run_questions 行——pending 的记进 Waits（worker 重发帧继续等），answered 的答案已就地
// 换进 tool 行；PlanApproved = 已答的 plan 行还欠一次「退出 plan mode」（崩溃发生在工具醒来前），
// worker 起手补写 runs.plan_mode=false。
type journalReplay struct {
	Rows         []ModelMessage
	Turn         []TurnEntry
	Seed         string
	Final        bool
	Waits        []RunQuestion
	PlanApproved bool
}

// replayJournal 把账本规范重放成续跑所需的四样产物。纯函数（单测直测）。
//
// 排序按 call id、不按 seq（doc/30 §9.1）：工具在 ToolsNode 里并行执行，result 的真实落账
// 顺序可能早于/晚于其他调用；模型输入必须是「assistant(tool_calls) → 它名下各 result」
// 的规范形状。输出 Seq 从 2 连续排（user 占 1），RunID 固定当前 run。
//
// 缺结果的调用**不报错、不重跑**：回注 interruptedResultText（doc/30 §9.2，at-most-once）；
// 但「等人」调用（ask_user / submit_plan）有 run_questions 行可对账（doc/47 §3.3）：
//   - 行 pending  → 记进 Waits，worker 起手重发 question 帧并继续等；
//   - 行 answered → 答案/批准文直接作为 tool_result（plan 行额外置 PlanApproved）；
//   - 无行 / stale → 仍是 interruptedResultText（现场不可重建，维持 at-most-once）。
//
// 孤儿 intent/result（不属于任何 assistant 行的调用）按相邻出现归成一组，输出一条合成的
// assistant 行让 tool 行在协议里有合法发起者——参数取 intent 的 args。
func replayJournal(runID RunID, rows []RunJournal, questions []RunQuestion) (journalReplay, error) {
	var out journalReplay
	results := make(map[string]RunJournal, len(rows))
	owned := make(map[string]bool)
	waits := make(map[string]RunQuestion, len(questions))
	for _, q := range questions {
		if q.ToolCallID != "" {
			waits[q.ToolCallID] = q
		}
	}
	for _, r := range rows {
		switch r.Role {
		case "assistant":
			calls, err := parseJournalCalls(r)
			if err != nil {
				return out, err
			}
			for _, c := range calls {
				owned[c.ID] = true
			}
		case "tool_result":
			if r.ToolCallID != "" {
				if _, dup := results[r.ToolCallID]; !dup {
					results[r.ToolCallID] = r
				}
			}
		}
	}

	seq := 2
	appendRow := func(m ModelMessage, t TurnEntry) {
		m.RunID, m.Seq = runID, seq
		seq++
		out.Rows = append(out.Rows, m)
		out.Turn = append(out.Turn, t)
	}
	appendTool := func(callID, toolName, text, model string) {
		appendRow(ModelMessage{Role: "tool", Text: text, ToolCallID: callID},
			TurnEntry{Role: "tool", Text: text, ToolCallID: callID, ToolName: toolName, Model: model})
	}
	emitCalls := func(calls []schema.ToolCall, model string) {
		for _, c := range calls {
			name := c.Function.Name
			text := interruptedResultText
			switch res, ok := results[c.ID]; {
			case ok:
				if name == "" {
					name = res.ToolName
				}
				text = res.Text
			default:
				if q, ok := waits[c.ID]; ok {
					switch q.Status {
					case questionStatusPending:
						out.Waits = append(out.Waits, q)
					case questionStatusAnswered:
						text = q.Answer
						if q.Kind == questionKindPlan {
							if q.Decision == questionDecisionRevise {
								// 驳回：模型接着改方案重交，plan_mode 不清。
								text = planRevisionText(q.Answer)
							} else {
								text = planApprovalText(q.Answer)
								out.PlanApproved = true
							}
						}
					}
				}
			}
			appendTool(c.ID, name, text, model)
		}
	}

	var orphans []RunJournal
	flushOrphans := func() {
		if len(orphans) == 0 {
			return
		}
		group := orphans
		orphans = nil
		// 相邻孤儿按 call id 归组（保留首次出现顺序）；intent 给参数与工具名，result 给正文。
		intents := map[string]RunJournal{}
		order := make([]string, 0, len(group))
		for _, r := range group {
			if r.ToolCallID == "" {
				continue
			}
			if _, seen := intents[r.ToolCallID]; !seen {
				order = append(order, r.ToolCallID)
			}
			if r.Role == "tool_call" || intents[r.ToolCallID].Role == "" {
				intents[r.ToolCallID] = r
			}
		}
		calls := make([]schema.ToolCall, 0, len(order))
		for _, id := range order {
			in := intents[id]
			args := in.Args
			if args == "" {
				args = "{}"
			}
			calls = append(calls, schema.ToolCall{ID: id, Type: "function",
				Function: schema.FunctionCall{Name: in.ToolName, Arguments: args}})
		}
		appendRow(ModelMessage{Role: "assistant", ToolCalls: calls},
			TurnEntry{Role: "assistant", ToolCalls: calls})
		emitCalls(calls, "")
	}

	for _, r := range rows {
		switch r.Role {
		case "assistant":
			flushOrphans()
			calls, err := parseJournalCalls(r)
			if err != nil {
				return out, err
			}
			bill, err := parseJournalUsage(r)
			if err != nil {
				return out, err
			}
			appendRow(ModelMessage{Role: "assistant", Text: r.Text, ToolCalls: calls},
				TurnEntry{Role: "assistant", Text: r.Text, ToolCalls: calls, Model: r.Model, Usage: bill})
			out.Seed += r.Text
			if len(calls) == 0 {
				// 这一轮是终点：输出它、停（之后的行是异常写入，不参与模型输入）。
				out.Final = true
				return out, nil
			}
			emitCalls(calls, r.Model)
		case "tool_call", "tool_result":
			if r.ToolCallID != "" && !owned[r.ToolCallID] {
				orphans = append(orphans, r)
			}
			// 属于某条 assistant 的 result 已在 assistant 那一拍按计划顺序输出，这里跳过。
		}
	}
	flushOrphans()
	return out, nil
}

func parseJournalCalls(r RunJournal) ([]schema.ToolCall, error) {
	if r.ToolCalls == "" {
		return nil, nil
	}
	var calls []schema.ToolCall
	if err := json.Unmarshal([]byte(r.ToolCalls), &calls); err != nil {
		return nil, fmt.Errorf("账本 assistant 行 seq=%d tool_calls 解析失败: %w", r.Seq, err)
	}
	return calls, nil
}

func parseJournalUsage(r RunJournal) (*UsageBill, error) {
	if r.Usage == "" {
		return nil, nil
	}
	var bill UsageBill
	if err := json.Unmarshal([]byte(r.Usage), &bill); err != nil {
		return nil, fmt.Errorf("账本 assistant 行 seq=%d usage 解析失败: %w", r.Seq, err)
	}
	return &bill, nil
}

// writeJournalAssistant 写 root 一枪的 assistant 行：drain 排干、拿到 merged 之后立即写，
// 先于 usage / tool_call 帧与 turn（doc/30 §6.3）。思考不进账本（与 stripReasoning 的输入侧同源）。
// 只由 agent == "" 的事件调用；子代理的 assistant 对 root 只是委派工具的一次结果。
func writeJournalAssistant(ctx context.Context, store *Store, merged *schema.Message, model string, bill *UsageBill) error {
	target, ok := journalTargetFrom(ctx)
	if !ok {
		return nil
	}
	calls := ""
	if len(merged.ToolCalls) > 0 {
		b, err := json.Marshal(merged.ToolCalls)
		if err != nil {
			return err
		}
		calls = string(b)
	}
	usage := ""
	if bill != nil {
		b, err := json.Marshal(bill)
		if err != nil {
			return err
		}
		usage = string(b)
	}
	return store.InsertJournal(ctx, RunJournal{
		RunID: target.runID, Epoch: target.epoch, Role: "assistant",
		Text: merged.Content, ToolCalls: calls, Model: model, Usage: usage,
	})
}
