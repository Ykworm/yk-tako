package runengine

import (
	"context"
	"time"
)

// AttachTaskScheduler 把 Server 的两条装配口交给调度器（main 装配时用）。
func (s *Server) AttachTaskScheduler(ts TaskSchedulerHandle) {
	if s == nil || ts == nil {
		return
	}
	ts.SetAssemble(func(ctx context.Context, p Principal, agentID string) (*RunProfile, *AssembleError) {
		return s.assembleRun(ctx, p, agentID, "")
	})
	ts.SetAssembleTask(s.EnsureOrch().AssembleAgentTaskRun)
	ts.SetInputTimeout(s.taskInputTimeout)
	if CompensateProjectCleanupsAt != nil && s.store != nil {
		root := s.store.WorkspaceRoot()
		db := s.store.Postgres()
		st := s.store
		ts.SetProjectCleanup(func(ctx context.Context) {
			CompensateProjectCleanupsAt(ctx, db, root, func(ctx context.Context, tenantID, event, id string) {
				st.PublishEvent(ctx, tenantID, event, id)
			})
		})
	}
	s.tasks = ts
	// 内核 ensureOrch 仍持装配面；跨包 HTTP 走 OrchestrationRoutes。
	o := s.ensureOrch()
	_ = o
}

// NewTaskScheduler 过渡工厂：经 OpenTaskSchedulerAt 造域调度器。
func NewTaskScheduler(store *Store, worker OrchRunLauncher, interval time.Duration) TaskSchedulerHandle {
	if OpenTaskSchedulerAt == nil {
		return nil
	}
	return OpenTaskSchedulerAt(store, worker, interval)
}
