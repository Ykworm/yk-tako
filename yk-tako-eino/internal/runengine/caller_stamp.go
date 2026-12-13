package runengine

import (
	"context"

	"github.com/cloudwego/eino/adk"
)

// callerNameKey 是 ctx 携带调用方名字的私有 key 类型（防撞车惯例同 agentModelTableKey）。
type callerNameKey struct{}

// callerNameFrom 读调用方标记（"" = 主代理，与 agentModelTable 的 root key 一致）。
// 不读 ADK react state 的 AgentName：它对主代理的值是 "yktako" 不是空串，且那是 compose 图
// 执行期的内部结构（doc/22 §4）。
func callerNameFrom(ctx context.Context) (string, bool) {
	name, ok := ctx.Value(callerNameKey{}).(string)
	return name, ok
}

// callerStampMiddleware 只干一件事：BeforeAgent 把调用方名字打进 ctx。eino 把 BeforeAgent
// 返回的 ctx 流进该 agent 的整张图执行（getRunFunc → applyBeforeAgent → run），所以它触发的
// 工具调用都读得到；researcher 的 ctx 经委派壳原样下传，标记不丢。主代理挂写 ""（worker.go
// 构造点），子代理挂写规格名（agents.go 装配点）。
type callerStampMiddleware struct {
	*adk.BaseChatModelAgentMiddleware
	name string
}

func (m *callerStampMiddleware) BeforeAgent(ctx context.Context, runCtx *adk.ChatModelAgentContext) (context.Context, *adk.ChatModelAgentContext, error) {
	return context.WithValue(ctx, callerNameKey{}, m.name), runCtx, nil
}
