package runengine_test

import (
	"context"
	"time"

	"github.com/cloudwego/eino/adk"
	"github.com/cloudwego/eino/components/model"

	"yk-tako-eino/internal/agents"
	"yk-tako-eino/internal/runengine"
)

func init() {
	runengine.ListSubagentWiresAt = agents.ExportListWires
	runengine.SubagentWireExpiredAt = agents.ExportWireExpired
	runengine.NewAgentSpecHandlerAt = func(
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
			host = storeHost{store: store}
		}
		return agents.NewHandler(dir, host, workspace, m, mainRef, mainTranslate, r, sem, returnCap,
			counter, window, limit, summarize, fileEffects, archiveTTL)
	}
}

type storeHost struct{ store *runengine.Store }

func (h storeHost) EffectiveSubagentSpecs(ctx context.Context, tenantID, userID string) ([]runengine.AgentSpec, error) {
	return h.store.EffectiveSubagentSpecs(ctx, tenantID, userID)
}
func (h storeHost) TeamInstructions(ctx context.Context) string {
	return h.store.TeamInstructionsFor(ctx)
}
func (h storeHost) RenderRunNotes(ctx context.Context, workspace string) (string, error) {
	return runengine.RenderRunNotes(ctx, h.store, workspace)
}
func (h storeHost) TrySubagentSlot(ctx context.Context) (bool, error) {
	return h.store.TrySubagentSlot(ctx)
}
func (h storeHost) ReleaseSubagentSlot(ctx context.Context) { h.store.ReleaseSubagentSlot(ctx) }
func (h storeHost) HasRedis() bool                          { return h.store.StoreHasRedis() }
