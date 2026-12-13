package runengine

import (
	"context"
	"sync"
	"unsafe"

	"gorm.io/gorm"
)

// OrchAPI 是跨包调用方（flow / main / 测试）看到的编排面。
// 迁出完成后由 orchestration.Store 经 OrchFace 接入。
type OrchAPI interface {
	OrchReverse
	StartJobSupervisor(ctx context.Context) func()
	CreateAgentTask(ctx context.Context, p Principal, cmd CreateTaskCommand, env PlanEnv) (CreateTaskResp, error)
	CreateAgentOrchestration(ctx context.Context, p Principal, cmd CreateOrchestrationCommand, env PlanEnv) (CreateOrchestrationResp, error)
	ClaimReadyInGroup(ctx context.Context, orchID string) ([]AgentTaskClaim, error)
	PrepareTaskWork(ctx context.Context, taskID string) (TaskWork, string, error)
	SubmitTaskResult(ctx context.Context, taskID string, runID RunID, epoch int64, result TaskResult, wsRoot string) (int, error)
	RetryAgentNotification(ctx context.Context, p Principal, notifID, rootBase string) (NotificationRetryView, *CoordLaunch, error)
	GetAgentNotification(ctx context.Context, p Principal, id string) (AgentNotificationView, error)
	AdvanceOrchestrations(ctx context.Context) (int, error)
	ReplanChain(ctx context.Context, start AgentOrchestration) ([]AgentOrchestration, error)
	EndRunErrorOnly(ctx context.Context, sessionID SessionID, runID RunID) (int64, bool, error)
	GetAgentTask(ctx context.Context, p Principal, id string) (AgentTaskView, error)
	GetAgentOrchestration(ctx context.Context, p Principal, id string) (OrchestrationView, error)
	ListWorkspaceTasks(ctx context.Context, p Principal, workspaceID, sessionID string) ([]AgentTaskView, error)
	StopAgentTask(ctx context.Context, p Principal, id string) (string, RunID, error)
	StopAgentOrchestration(ctx context.Context, p Principal, id string) (string, []RunID, error)
	PropagateBlockedTasks(ctx context.Context) (int64, error)
	PromoteReadyTasks(ctx context.Context) (int64, error)
	FailClaimedTaskRun(ctx context.Context, runID RunID, message string) error
	CreatePlanRevision(ctx context.Context, p Principal, orchID string, cmd RevisionCommand, env PlanEnv) (RevisionResp, error)
	ContinueOrchestration(ctx context.Context, p Principal, orchID string, baseRevision int) (ContinueResp, error)
	ListPlanRevisions(ctx context.Context, p Principal, orchID string) ([]RevisionView, error)
	CreateSuccessorOrchestration(ctx context.Context, p Principal, originalID string, cmd SuccessorCommand, env PlanEnv) (SuccessorResp, error)
	GetOrchestrationHandoff(ctx context.Context, p Principal, id string) (HandoffView, error)
	GetOrchestrationJourney(ctx context.Context, p Principal, id string) (OrchestrationJourneyView, error)
	TaskAttention(ctx context.Context, p Principal, workspaceID string) ([]AttentionItem, error)
	TaskArtifact(ctx context.Context, p Principal, taskID, path string) ([]byte, error)
	RetryTaskPublication(ctx context.Context, p Principal, taskID string) (PublicationRetryView, *AgentTaskClaim, error)
	GetJob(ctx context.Context, p Principal, jobID string) (JobView, error)
	ListWorkspaceJobs(ctx context.Context, p Principal, workspaceID, sessionID string) ([]JobView, error)
	StopJob(ctx context.Context, p Principal, jobID string) (string, bool, error)
	WorkspaceGroupHandle(o AgentOrchestration) (*GroupHandle, error)
	ExpireTaskInputsForTask(ctx context.Context, taskID string) (bool, error)
	InsertNotificationTx(tx *gorm.DB, n AgentNotification) error
	TaskByKey(ctx context.Context, p Principal, orchID, key string) (AgentTask, error)
	GroupContainerDir(o AgentOrchestration) (string, error)
	ReconcileSuccessor(ctx context.Context, o AgentOrchestration) error
	ReadHandoffDoc(container, orchestrationID string) (*HandoffDoc, string, error)
	ReadSuccessorMarkView(container string) (*SuccessorMarkView, error)
	ReadGroupReuseFile(container string) (*GroupReuseFile, error)
	ReadImmutableResultAt(g *GroupHandle, ref ResultRef) (ImmutableResult, error)
	RenderHandoff(doc HandoffDoc, reason, successorReason, evidence, configNote string, noReplay []string, artifactsByTask map[string][]TaskArtifact) ([]byte, error)
	WriteHandoff(container string, content []byte) error
	WriteSuccessorMark(container string, m SuccessorMarkView) error
	ReconcileOrchestrationPublication(ctx context.Context, orchID string) error
}

// OrchFace 由组合根赋值。非 nil 时 OrchAPIOf 走它。
var OrchFace func(cs *Store) OrchAPI

// SyncOrchFlowCoordinationAt 由组合根赋值：把 flow 协调两口抄到域 Store。
var SyncOrchFlowCoordinationAt func(
	cs *Store,
	create func(ctx context.Context, tx *gorm.DB, n *AgentNotification, o *AgentOrchestration, rp CoordinationRecovery, input string) (*CoordLaunch, error),
	build func(ctx context.Context, tx *gorm.DB, n AgentNotification, o AgentOrchestration, rp CoordinationRecovery) (string, error),
)

// OrchReverse 是内核要的编排反向接缝。
type OrchReverse interface {
	CoordinationClaimForRun(ctx context.Context, runID RunID) (*CoordinationClaim, error)
	IsStaleCoordinationAttempt(ctx context.Context, runID RunID) (bool, error)
	AgentTaskRow(ctx context.Context, taskID string) (AgentTask, AgentOrchestration, error)
	AgentTaskByExecutionSession(ctx context.Context, sessID SessionID) (AgentTask, bool, error)
	ReconcileRun(ctx context.Context, runID RunID) error
	ReconcileDeliveryRun(ctx context.Context, runID RunID) error
	InsertInterruptedOnClaimTx(tx *gorm.DB, runID RunID, epoch int64) error
}

var orchFaceMu sync.Mutex

// Orch 返回编排面：OrchFace 优先。
func (s *Store) Orch() OrchAPI {
	return s.OrchAPIOf()
}

// OrchAPIOf 给 flow / main / 测试：OrchFace 必须已装配。
func (s *Store) OrchAPIOf() OrchAPI {
	if s == nil {
		return nil
	}
	if OrchFace != nil {
		return OrchFace(s)
	}
	return nil
}

func (s *Store) BindOrchReverse(r OrchReverse) {
	if s != nil {
		s.orchReverse = r
	}
}

func (s *Store) CoreKey() uintptr {
	if s == nil {
		return 0
	}
	return uintptr(unsafe.Pointer(s))
}

func (s *Store) reverse() OrchReverse {
	if s == nil {
		return nil
	}
	if s.orchReverse != nil {
		return s.orchReverse
	}
	if OrchFace != nil {
		if r, ok := OrchFace(s).(OrchReverse); ok {
			s.orchReverse = r
			return r
		}
	}
	return s.orchReverse
}
