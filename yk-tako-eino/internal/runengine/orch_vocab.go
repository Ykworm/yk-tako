package runengine

import (
	"context"
	"errors"
)

// 编排错误与小词汇（迁出后仍由内核导出，flow / 域按 errors.Is 用）。
var (
	errNotifNotFound        = errors.New("notification not found")
	errNotifNotRetryable    = errors.New("notification not retryable")
	errNotifArtifactInvalid = errors.New("notification artifact invalid")
	ErrAgentTaskNotFound = errors.New("agent task not found")
	errTaskNotFound = ErrAgentTaskNotFound
	ErrOrchNotFound = errors.New("agent orchestration not found")
	errOrchNotFound = ErrOrchNotFound
)

// PlanEnv 是造 Task 的环境参数（解引用模型槽的闭包）。
type PlanEnv struct {
	resolveModel func(ctx context.Context, ref string) error
}

type planEnv = PlanEnv

// AgentTaskClaim 是领取一件 ready Task 的产出。
type AgentTaskClaim struct {
	TaskID          string
	TaskKey         string
	SessionID       SessionID
	RunID           RunID
	TenantID        string
	UserID          string
	WorkspaceID     string
	Epoch           int64
	FirstInput      string
	OrchestrationID string
	SourceRunID     string
}

type agentTaskClaim = AgentTaskClaim


const SuccessorOutcomeFeasible = "feasible"

const successorOutcomeFeasible = SuccessorOutcomeFeasible


const SuccessorKeyPrefix = "successor:"

const successorKeyPrefix = SuccessorKeyPrefix


const SuccessorMaxDepth = 8

const successorMaxDepth = SuccessorMaxDepth


const HandoffKind = "orchestration-replan"

const handoffKind = HandoffKind
