package runengine_test

// orch_link_test.go — 外部测试包接线编排域（与 media_link_test 同形）。
//
// 不 import app：app/memory 的 init 会把 ApplyMemorySchema 改成 tm schema，
// 而 memory_link_test 仍按 public 建表——一 import app 整包记忆测就红
// （与 skills_link_test.go 头注同因）。

import (
	"context"
	"time"

	"github.com/cloudwego/eino/components/tool"
	"gorm.io/gorm"

	"yk-tako-eino/internal/orchestration"
	"yk-tako-eino/internal/runengine"
)

func openOrchStoreForTest(cs *runengine.Store) *orchestration.Store {
	if cs == nil {
		return nil
	}
	key := cs.CoreKey()
	if existing := orchestration.StoreForCore(key); existing != nil {
		return existing
	}
	os := orchestration.NewStore(cs.Postgres(), cs.Redis(), cs, cs.WorkspaceRoot(), cs.LeaseTTL())
	orchestration.BindToCore(key, os)
	return os
}

func init() {
	runengine.OrchFace = func(cs *runengine.Store) runengine.OrchAPI {
		return openOrchStoreForTest(cs)
	}
	runengine.NewSubmitTaskResultToolAt = func(cs *runengine.Store) (tool.BaseTool, error) {
		return orchestration.NewSubmitTaskResultTool(openOrchStoreForTest(cs))
	}
	runengine.AppendOrchPoolToolsAt = func(cs *runengine.Store, pool []tool.BaseTool) ([]tool.BaseTool, error) {
		return orchestration.AppendPoolTools(openOrchStoreForTest(cs), pool)
	}
	runengine.RunBashJobAt = func(ctx context.Context, cs *runengine.Store, workspace string, in runengine.BashIn) (string, error) {
		return orchestration.RunBashJob(ctx, openOrchStoreForTest(cs), workspace, in)
	}
	runengine.OpenTaskSchedulerAt = func(cs *runengine.Store, launcher runengine.OrchRunLauncher, interval time.Duration) runengine.TaskSchedulerHandle {
		return orchestration.NewTaskScheduler(openOrchStoreForTest(cs), launcher, interval)
	}
	runengine.SyncOrchFlowCoordinationAt = func(
		cs *runengine.Store,
		create func(ctx context.Context, tx *gorm.DB, n *runengine.AgentNotification, o *runengine.AgentOrchestration, rp runengine.CoordinationRecovery, input string) (*runengine.CoordLaunch, error),
		build func(ctx context.Context, tx *gorm.DB, n runengine.AgentNotification, o runengine.AgentOrchestration, rp runengine.CoordinationRecovery) (string, error),
	) {
		if cs == nil {
			return
		}
		openOrchStoreForTest(cs).SetFlowCoordination(create, build)
	}
}
