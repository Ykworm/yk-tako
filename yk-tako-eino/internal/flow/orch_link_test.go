package flow

// orch_link_test.go — flow 测试接线编排域。
// 不 import app（app/memory init 会改记忆 schema；flow 这边 OpenStore 走内核默认口）。

import (
	"context"
	"time"

	"github.com/cloudwego/eino/components/tool"
	"gorm.io/gorm"

	"yk-tako-eino/internal/orchestration"
	"yk-tako-eino/internal/runengine"
)

func openOrchStoreForFlowTest(cs *runengine.Store) *orchestration.Store {
	if cs == nil {
		return nil
	}
	key := cs.CoreKey()
	if existing := orchestration.StoreForCore(key); existing != nil {
		return existing
	}
	os := orchestration.NewStore(cs.Postgres(), cs.Redis(), cs, cs.WorkspaceRoot(), cs.LeaseTTL())
	orchestration.BindToCore(key, os)
	cs.BindOrchReverse(os)
	return os
}

func init() {
	runengine.OrchFace = func(cs *runengine.Store) runengine.OrchAPI {
		return openOrchStoreForFlowTest(cs)
	}
	runengine.NewSubmitTaskResultToolAt = func(cs *runengine.Store) (tool.BaseTool, error) {
		return orchestration.NewSubmitTaskResultTool(openOrchStoreForFlowTest(cs))
	}
	runengine.AppendOrchPoolToolsAt = func(cs *runengine.Store, pool []tool.BaseTool) ([]tool.BaseTool, error) {
		return orchestration.AppendPoolTools(openOrchStoreForFlowTest(cs), pool)
	}
	runengine.RunBashJobAt = func(ctx context.Context, cs *runengine.Store, workspace string, in runengine.BashIn) (string, error) {
		return orchestration.RunBashJob(ctx, openOrchStoreForFlowTest(cs), workspace, in)
	}
	runengine.OpenTaskSchedulerAt = func(cs *runengine.Store, launcher runengine.OrchRunLauncher, interval time.Duration) runengine.TaskSchedulerHandle {
		return orchestration.NewTaskScheduler(openOrchStoreForFlowTest(cs), launcher, interval)
	}
	runengine.SyncOrchFlowCoordinationAt = func(
		cs *runengine.Store,
		create func(ctx context.Context, tx *gorm.DB, n *runengine.AgentNotification, o *runengine.AgentOrchestration, rp runengine.CoordinationRecovery, input string) (*runengine.CoordLaunch, error),
		build func(ctx context.Context, tx *gorm.DB, n runengine.AgentNotification, o runengine.AgentOrchestration, rp runengine.CoordinationRecovery) (string, error),
	) {
		if cs == nil {
			return
		}
		openOrchStoreForFlowTest(cs).SetFlowCoordination(create, build)
	}
}
