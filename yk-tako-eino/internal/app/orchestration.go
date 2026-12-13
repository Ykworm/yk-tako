// 本文件：编排域（internal/orchestration）在组合根这一侧的装配。
package app

import (
	"context"
	"time"

	"github.com/cloudwego/eino/components/tool"
	"gorm.io/gorm"

	"yk-tako-eino/internal/orchestration"
	"yk-tako-eino/internal/runengine"
)

// orchModelResolve 把 *Worker 适配成 OrchModelResolve。
type orchModelResolve struct{ w *runengine.Worker }

func (m orchModelResolve) ResolveAgent(ctx context.Context, tenantID, userID, explicitRef, tenantRef, configRaw string, secrets map[string]string) (runengine.TenantBuilt, string, error) {
	if m.w == nil || m.w.Models() == nil {
		return runengine.TenantBuilt{}, "", errOrchModels
	}
	return m.w.Models().ResolveAgent(ctx, tenantID, userID, explicitRef, tenantRef, configRaw, secrets)
}

func (m orchModelResolve) Models() *runengine.TenantModels {
	if m.w == nil {
		return nil
	}
	return m.w.Models()
}

type orchModelsErr struct{}

func (orchModelsErr) Error() string { return "tenant models not configured" }

var errOrchModels = orchModelsErr{}

// WireOrchestration 装配编排域：OrchFace、反向接缝、工具/bash 注入、路由、调度器工厂。
func WireOrchestration(store *runengine.Store, srv *runengine.Server) {
	if store == nil {
		return
	}
	os := openOrchStore(store)
	store.BindOrchReverse(os)

	runengine.OrchFace = func(cs *runengine.Store) runengine.OrchAPI {
		if cs == nil {
			return nil
		}
		return openOrchStore(cs)
	}

	runengine.NewSubmitTaskResultToolAt = func(cs *runengine.Store) (tool.BaseTool, error) {
		return orchestration.NewSubmitTaskResultTool(openOrchStore(cs))
	}
	runengine.AppendOrchPoolToolsAt = func(cs *runengine.Store, pool []tool.BaseTool) ([]tool.BaseTool, error) {
		return orchestration.AppendPoolTools(openOrchStore(cs), pool)
	}
	runengine.RunBashJobAt = func(ctx context.Context, cs *runengine.Store, workspace string, in runengine.BashIn) (string, error) {
		return orchestration.RunBashJob(ctx, openOrchStore(cs), workspace, in)
	}
	runengine.SyncOrchFlowCoordinationAt = func(
		cs *runengine.Store,
		create func(ctx context.Context, tx *gorm.DB, n *runengine.AgentNotification, o *runengine.AgentOrchestration, rp runengine.CoordinationRecovery, input string) (*runengine.CoordLaunch, error),
		build func(ctx context.Context, tx *gorm.DB, n runengine.AgentNotification, o runengine.AgentOrchestration, rp runengine.CoordinationRecovery) (string, error),
	) {
		if cs == nil {
			return
		}
		openOrchStore(cs).SetFlowCoordination(create, build)
	}
	runengine.OpenTaskSchedulerAt = func(cs *runengine.Store, launcher runengine.OrchRunLauncher, interval time.Duration) runengine.TaskSchedulerHandle {
		return orchestration.NewTaskScheduler(openOrchStore(cs), launcher, interval)
	}

	if srv == nil {
		return
	}
	var launcher runengine.OrchRunLauncher
	var models runengine.OrchModelResolve
	if w := srv.GetWorker(); w != nil {
		launcher = w
		models = orchModelResolve{w: w}
	}
	api := orchestration.NewOrchestration(os, store, launcher, models)
	api.SetRejectUnmigrated(srv.RejectUnmigratedWorkspace)
	api.SetTimeouts(srv.GetTaskInputTimeout(), srv.GetResumeMax())
	api.SetAssembleTask(srv.EnsureOrch().AssembleAgentTaskRun)
	runengine.OrchestrationRoutes = api
}

func openOrchStore(cs *runengine.Store) *orchestration.Store {
	key := cs.CoreKey()
	if existing := orchestration.StoreForCore(key); existing != nil {
		return existing
	}
	os := orchestration.NewStore(cs.Postgres(), cs.Redis(), cs, cs.WorkspaceRoot(), cs.LeaseTTL())
	orchestration.BindToCore(key, os)
	return os
}

// OpenOrchStore 给测试 / flow 装配用。
func OpenOrchStore(cs *runengine.Store) *orchestration.Store {
	if cs == nil {
		return nil
	}
	return openOrchStore(cs)
}

// BindOrchFlowCoordination 把 flow 协调两口抄到域 Store（flow.NewStore / Attach 之后调）。
func BindOrchFlowCoordination(
	cs *runengine.Store,
	create func(ctx context.Context, tx *gorm.DB, n *runengine.AgentNotification, o *runengine.AgentOrchestration, rp runengine.CoordinationRecovery, input string) (*runengine.CoordLaunch, error),
	build func(ctx context.Context, tx *gorm.DB, n runengine.AgentNotification, o runengine.AgentOrchestration, rp runengine.CoordinationRecovery) (string, error),
) {
	if cs == nil {
		return
	}
	openOrchStore(cs).SetFlowCoordination(create, build)
}
