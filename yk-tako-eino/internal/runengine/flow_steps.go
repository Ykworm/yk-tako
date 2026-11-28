package runengine

import "context"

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
