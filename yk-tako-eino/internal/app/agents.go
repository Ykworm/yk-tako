// 本文件：子代理域（internal/agents）在组合根这一侧的装配。
package app

import (
	"context"
	"time"

	"github.com/cloudwego/eino/adk"
	"github.com/cloudwego/eino/components/model"

	"yk-tako-eino/internal/agents"
	"yk-tako-eino/internal/runengine"
)

func init() {
	wireAgentFuncs()
}

func wireAgentFuncs() {
	runengine.ListSubagentWiresAt = agents.ExportListWires
	runengine.SubagentWireExpiredAt = agents.ExportWireExpired
	runengine.AttachAgents = WireAgents
	runengine.NewAgentSpecHandlerAt = newAgentSpecHandlerAt
}

type agentHost struct {
	store *runengine.Store
}

func (h agentHost) EffectiveSubagentSpecs(ctx context.Context, tenantID, userID string) ([]runengine.AgentSpec, error) {
	return h.store.EffectiveSubagentSpecs(ctx, tenantID, userID)
}

func (h agentHost) TeamInstructions(ctx context.Context) string {
	return h.store.TeamInstructionsFor(ctx)
}

func (h agentHost) RenderRunNotes(ctx context.Context, workspace string) (string, error) {
	return runengine.RenderRunNotes(ctx, h.store, workspace)
}

func (h agentHost) TrySubagentSlot(ctx context.Context) (bool, error) {
	return h.store.TrySubagentSlot(ctx)
}

func (h agentHost) ReleaseSubagentSlot(ctx context.Context) {
	h.store.ReleaseSubagentSlot(ctx)
}

func (h agentHost) HasRedis() bool { return h.store.StoreHasRedis() }

func newAgentSpecHandlerAt(
	dir string,
	store *runengine.Store,
	workspace string,
	m model.BaseChatModel,
	mainRef string,
	mainTranslate runengine.Translator,
	r runengine.ModelResolver,
	sem chan struct{},
	returnCap int,
	counter runengine.TokenCounter,
	window, limit int,
	summarize func(context.Context, string) (string, error),
	fileEffects map[string]string,
	archiveTTL time.Duration,
) adk.ChatModelAgentMiddleware {
	var host agents.Host
	if store != nil {
		host = agentHost{store: store}
	}
	return agents.NewHandler(dir, host, workspace, m, mainRef, mainTranslate, r, sem, returnCap,
		counter, window, limit, summarize, fileEffects, archiveTTL)
}

// WireAgents 装配子代理档案列表与清扫注入（handler 工厂在 init 已装）。
func WireAgents(store *runengine.Store, srv *runengine.Server) {
	_ = store
	_ = srv
	runengine.ListSubagentWiresAt = agents.ExportListWires
	runengine.SubagentWireExpiredAt = agents.ExportWireExpired
}
