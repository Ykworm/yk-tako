package agents

import (
	"context"

	"yk-tako-eino/internal/runengine"
)

// Host 是子代理装载 / 委派要的内核能力（组合根用 *Store 适配）。
// 字段全是接口方法，域测试可自造，不出现 *runengine.Store。
type Host interface {
	EffectiveSubagentSpecs(ctx context.Context, tenantID, userID string) ([]runengine.AgentSpec, error)
	TeamInstructions(ctx context.Context) string
	RenderRunNotes(ctx context.Context, workspace string) (string, error)
	TrySubagentSlot(ctx context.Context) (bool, error)
	ReleaseSubagentSlot(ctx context.Context)
	HasRedis() bool
}
