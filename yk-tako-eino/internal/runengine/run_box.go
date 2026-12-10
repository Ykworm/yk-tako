package runengine

// run_box.go — Flow 规划 run 与 Flow 子执行 run 的 ctx 身份盒（拆包第 1 拆从
// flow_box.go/flow_steps.go 挪入）。core 的 BeforeAgent 探测与 flow 包的装配共用
// 这份协议：盒子只是 ctx 标记，不含任何 flow 内部状态，所以归 core。

import "context"

// FlowPlanningRunBox 标记这是一场 executionMode=flow 的规划 run：工具面只有 start_flow，
// worker 的委派/MCP/技能装载 handler 据它跳过（施工包 §5.2「后置 middleware 不得覆盖」）。
type FlowPlanningRunBox struct{}

type flowPlanningRunBoxKey struct{}

func WithFlowPlanningBox(ctx context.Context, b *FlowPlanningRunBox) context.Context {
	return context.WithValue(ctx, flowPlanningRunBoxKey{}, b)
}

func FlowPlanningRunBoxFrom(ctx context.Context) *FlowPlanningRunBox {
	b, _ := ctx.Value(flowPlanningRunBoxKey{}).(*FlowPlanningRunBox)
	return b
}

// FlowAgentRunBox 标记这是一场 Flow 子执行 run（flow_steps.go 原盒，字段只两枚 ID）。
type FlowAgentRunBox struct {
	FlowID string
	CallID string
}

type flowAgentRunBoxKey struct{}

func WithFlowAgentRunBox(ctx context.Context, b *FlowAgentRunBox) context.Context {
	return context.WithValue(ctx, flowAgentRunBoxKey{}, b)
}

func FlowAgentRunBoxFrom(ctx context.Context) *FlowAgentRunBox {
	b, _ := ctx.Value(flowAgentRunBoxKey{}).(*FlowAgentRunBox)
	return b
}
