package orchestration

import (
	"context"
	"time"

	"github.com/gin-gonic/gin"

	"yk-tako-eino/internal/runengine"
)

// Orchestration 是编排 HTTP / 装配面。
type Orchestration struct {
	os               *Store
	core             Core
	launcher         runengine.OrchRunLauncher
	models           runengine.OrchModelResolve
	tasks            *TaskScheduler
	taskInputTimeout time.Duration
	resumeMax        int
	rejectUnmigrated func(c *gin.Context, p runengine.Principal, wid string) bool
	assembleTask     func(ctx context.Context, p runengine.Principal, taskID string) (*runengine.RunProfile, *runengine.AssembleError)
}

// NewOrchestration 造 HTTP / 装配面。
func NewOrchestration(os *Store, core Core, launcher runengine.OrchRunLauncher, models runengine.OrchModelResolve) *Orchestration {
	return &Orchestration{os: os, core: core, launcher: launcher, models: models}
}

func (o *Orchestration) SetTaskScheduler(ts *TaskScheduler) {
	if o != nil {
		o.tasks = ts
	}
}

func (o *Orchestration) SetRejectUnmigrated(fn func(c *gin.Context, p runengine.Principal, wid string) bool) {
	if o != nil {
		o.rejectUnmigrated = fn
	}
}

func (o *Orchestration) SetTimeouts(taskInputTimeout time.Duration, resumeMax int) {
	if o != nil {
		o.taskInputTimeout = taskInputTimeout
		o.resumeMax = resumeMax
	}
}

func (o *Orchestration) SetAssembleTask(fn func(ctx context.Context, p runengine.Principal, taskID string) (*runengine.RunProfile, *runengine.AssembleError)) {
	if o != nil {
		o.assembleTask = fn
		if o.tasks != nil {
			o.tasks.assembleTask = fn
		}
	}
}

// RegisterOrchestration 挂编排 HTTP（原 server.RouterFor 24 条）。
func (o *Orchestration) RegisterOrchestration(r gin.IRoutes, authn gin.HandlerFunc, member gin.HandlerFunc) {
	if o == nil {
		return
	}
	r.POST("/api/tasks", authn, member, o.postAgentTask)
	r.POST("/api/orchestrations", authn, member, o.postAgentOrchestration)
	r.GET("/api/tasks/:id", authn, o.getAgentTask)
	r.GET("/api/workspaces/:id/tasks", authn, o.listWorkspaceAgentTasks)
	r.GET("/api/orchestrations/:id", authn, o.getAgentOrchestration)
	r.GET("/api/tasks/:id/questions", authn, o.listTaskQuestions)
	r.GET("/api/workspaces/:id/task-attention", authn, o.getTaskAttention)
	r.POST("/api/orchestrations/:id/revisions", authn, member, o.postOrchestrationRevision)
	r.POST("/api/orchestrations/:id/continue", authn, member, o.postOrchestrationContinue)
	r.GET("/api/orchestrations/:id/revisions", authn, o.getOrchestrationRevisions)
	r.POST("/api/tasks/:id/stop", authn, member, o.stopAgentTask)
	r.POST("/api/orchestrations/:id/stop", authn, member, o.stopAgentOrchestration)
	r.POST("/api/orchestrations/:id/successors", runengine.TraceIngress(), authn, member, o.postOrchestrationSuccessor)
	r.GET("/api/orchestrations/:id/handoff", authn, o.getOrchestrationHandoff)
	r.GET("/api/orchestrations/:id/journey", authn, o.getOrchestrationJourney)
	r.POST("/api/tasks/:id/resume", runengine.TraceIngress(), authn, o.resumeAgentTask)
	r.GET("/api/tasks/:id/artifact", authn, o.getTaskArtifact)
	r.POST("/api/tasks/:id/retry-publication", runengine.TraceIngress(), authn, member, o.retryTaskPublication)
	r.GET("/api/notifications/:id", authn, o.getAgentNotification)
	r.POST("/api/notifications/:id/retry", runengine.TraceIngress(), authn, member, o.retryAgentNotification)
	r.GET("/api/workspaces/:id/jobs", authn, o.listWorkspaceJobs)
	r.GET("/api/jobs/:id", authn, o.getJob)
	r.GET("/api/jobs/:id/output", authn, o.getJobOutput)
	r.POST("/api/jobs/:id/stop", authn, member, o.stopJob)
}
