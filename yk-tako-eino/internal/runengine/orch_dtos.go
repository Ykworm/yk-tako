package runengine

import "time"

// orch_dtos.go — 编排跨包后仍留在内核的 DTO / 工作区词汇。
// pgstore、flow、OrchAPI、OrchReverse 入边需要这些具名类型；方法体进 internal/orchestration。

// CreateTaskResp 是 POST /api/tasks 的 data。
type CreateTaskResp struct {
	TaskID          string `json:"taskId"`
	OrchestrationID string `json:"orchestrationId"`
	Status          string `json:"status"`
	CurrentRunID    string `json:"currentRunId"`
}

// CreateOrchestrationResp 是 POST /api/orchestrations 的 data。
type CreateOrchestrationResp struct {
	OrchestrationID string `json:"orchestrationId"`
	Status          string `json:"status"`
	FinalTaskID     string `json:"finalTaskId"`
}

// CoordinationClaim 是 resume 前反查到的协调身份。
type CoordinationClaim struct {
	NotificationID  string
	OrchestrationID string
	Kind            string
	AgentID         string
	Attempt         int
}

// CoordLaunch 是一次成功认领的产出。
type CoordLaunch struct {
	NotificationID string
	Kind           string
	OrchID         string
	SessionID      SessionID
	RunID          RunID
	TenantID       string
	UserID         string
	AgentID        string
	TaskID         string
	Attempt        int
}

// CoordinationRecovery 是协调输入的恢复参数。
type CoordinationRecovery struct {
	Attempt                int
	PreviousRunID          RunID
	PreviousTerminalStatus string
	PreviousRootAssistant  string
}

// NotificationResultView 是详情里的结果定位。
type NotificationResultView struct {
	FinalTaskID    string         `json:"finalTaskId"`
	ResultRevision int            `json:"resultRevision"`
	Summary        string         `json:"summary"`
	Artifacts      []TaskArtifact `json:"artifacts"`
}

// NotificationAttemptView 是一次处理尝试。
type NotificationAttemptView struct {
	RunID     RunID     `json:"runId"`
	Attempt   int       `json:"attempt"`
	Status    string    `json:"status"`
	CreatedAt time.Time `json:"createdAt"`
}

// AgentNotificationView 是 GET /api/notifications/:id 的完整视图。
type AgentNotificationView struct {
	NotificationID  string                    `json:"notificationId"`
	OrchestrationID string                    `json:"orchestrationId"`
	TaskID          string                    `json:"taskId"`
	Kind            string                    `json:"kind"`
	Status          string                    `json:"status"`
	RunID           RunID                     `json:"runId"`
	Attempt         int                       `json:"attempt"`
	ErrorCode       string                    `json:"errorCode"`
	Result          *NotificationResultView   `json:"result"`
	CreatedAt       time.Time                 `json:"createdAt"`
	ClaimedAt       *time.Time                `json:"claimedAt"`
	FailedAt        *time.Time                `json:"failedAt"`
	ConsumedAt      *time.Time                `json:"consumedAt"`
	UpdatedAt       time.Time                 `json:"updatedAt"`
	Attempts        []NotificationAttemptView `json:"attempts"`
	BackgroundJobID string                    `json:"backgroundJobId"`
	FlowID          string                    `json:"flowId"`
}

// NotificationRetryView 是 POST retry 的响应体。
type NotificationRetryView struct {
	NotificationID string `json:"notificationId"`
	RunID          RunID  `json:"runId"`
	Status         string `json:"status"`
	Attempt        int    `json:"attempt"`
}

// TaskWork 是 Provider 给一场 Task 准备的工作现场。
type TaskWork struct {
	Root            string
	RuntimeRoot     string
	PromptOverlay   string
	ExtraWriteRoots []string
	Conflicts       int
}

// ImmutableResult 是 results/<taskId>/<resultRevision>/result.json 的形状。
type ImmutableResult struct {
	TaskID         string         `json:"taskId"`
	ResultRevision int            `json:"resultRevision"`
	Provider       string         `json:"provider"`
	Artifacts      []TaskArtifact `json:"artifacts"`
	CreatedAt      time.Time      `json:"createdAt"`
	Reference      string         `json:"reference"`
}

// PublicationPlan 是发布计划的引擎可见部分。
type PublicationPlan struct {
	Summary string
}

// PublishOutcome 发布结果。
type PublishOutcome struct {
	Status    string
	ErrorCode string
	Detail    string
}

// CleanupReport 是过窗清理的回执。
type CleanupReport struct {
	Removed []string
	Kept    []string
}


// ResumeTaskResponse 是 task resume 的响应体（doc/70 §4）。
type ResumeTaskResponse struct {
	TaskID      string `json:"taskId"`
	RunID       RunID  `json:"runId"`
	Status      string `json:"status"`
	ResumeCount int    `json:"resumeCount"`
}

type resumeTaskResponse = ResumeTaskResponse


// DirectoryPubEntry / DirectoryPublication 是 Directory Provider 发布进度记录形状。
type DirectoryPubEntry struct {
	Path        string    `json:"path"`
	Op          string    `json:"op"`
	BaselineSHA string    `json:"baselineSha"`
	TargetSHA   string    `json:"targetSha"`
	Mode        uint32    `json:"mode"`
	Status      string    `json:"status"`
	Error       string    `json:"error"`
	UpdatedAt   time.Time `json:"updatedAt"`
}

type DirectoryPublication struct {
	FormatVersion  int                  `json:"formatVersion"`
	Epoch          int64                `json:"epoch"`
	TaskID         string               `json:"taskId"`
	ResultRevision int                  `json:"resultRevision"`
	CreatedAt      time.Time            `json:"createdAt"`
	UpdatedAt      time.Time            `json:"updatedAt"`
	Entries        []DirectoryPubEntry  `json:"entries"`
}

const (
	DirPubPending  = "pending"
	DirPubDone     = "done"
	DirPubConflict = "conflict"
)

type (
	directoryPublication = DirectoryPublication
	directoryPubEntry    = DirectoryPubEntry
)

const (
	dirPubPending  = DirPubPending
	dirPubDone     = DirPubDone
	dirPubConflict = DirPubConflict
)
