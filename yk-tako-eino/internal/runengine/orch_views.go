package runengine

// orch_views.go — 编排视图 DTO 留内核（域与测试共用；命令类型见 agent_task_types / graph）。

import (
	"encoding/json"
	"time"
)

type PublicationRetryView struct {
	TaskID           string `json:"taskId"`
	RunID            RunID  `json:"runId"`
	Status           string `json:"status"`
	PublicationEpoch int64  `json:"publicationEpoch"`
}

type AttentionItem struct {
	Kind            string `json:"kind"`
	TaskID          string `json:"taskId"`
	OrchestrationID string `json:"orchestrationId"`
	Title           string `json:"title"`
	Count           int    `json:"count"`
	QuestionID      string `json:"questionId"`
	RunID           RunID  `json:"runId"`
	// NotificationID 跟随 runId（doc/73 §4.4）：交付失败行直接带着可恢复的通知，
	// 前端据此调用 POST /api/notifications/:id/retry；没有对应通知时为空串。
	NotificationID string    `json:"notificationId"`
	Status         string    `json:"status"`
	UpdatedAt      time.Time `json:"updatedAt"`
}

type HandoffView struct {
	OrchestrationID string              `json:"orchestrationId"`
	ReplanOf        string              `json:"replanOf"`
	ReplanDepth     int                 `json:"replanDepth"`
	Reuse           []HandoffReuseEntry `json:"reuse"`
	Body            string              `json:"body"`
}

type HandoffReuseEntry struct {
	TaskID         string `json:"taskId"`
	ResultRevision int    `json:"resultRevision"`
}

type RevisionTaskView struct {
	Key            string `json:"key"`
	Content        string `json:"content"`
	Agent          string `json:"agent"`
	ModelRef       string `json:"modelRef"`
	PlanCheckpoint bool   `json:"planCheckpoint"`
}

type RevisionView struct {
	RevisionID   string             `json:"revisionId"`
	Revision     int                `json:"revision"`
	BaseRevision int                `json:"baseRevision"`
	Reason       string             `json:"reason"`
	AddTasks     []RevisionTaskView `json:"addTasks"`
	AddLinks     []planLink         `json:"addLinks"`
	CancelTasks  []string           `json:"cancelTasks"`
	FinalTaskKey string             `json:"finalTaskKey"`
	SourceRunID  string             `json:"sourceRunId"`
	CreatedAt    time.Time          `json:"createdAt"`
}

type RevisionResp struct {
	RevisionID      string   `json:"revisionId"`
	OrchestrationID string   `json:"orchestrationId"`
	Revision        int      `json:"revision"`
	FinalTaskID     string   `json:"finalTaskId"`
	PlanHold        bool     `json:"planHold"`
	AddedTaskIDs    []string `json:"addedTaskIds"`
}

type ContinueResp struct {
	OrchestrationID string `json:"orchestrationId"`
	Revision        int    `json:"revision"`
	PlanHold        bool   `json:"planHold"`
}

type SuccessorResp struct {
	OrchestrationID string `json:"orchestrationId"`
	Status          string `json:"status"`
	ReplanOf        string `json:"replanOf"`
	ReplanDepth     int    `json:"replanDepth"`
}

type WaitTaskView struct {
	TaskID          string      `json:"taskId"`
	OrchestrationID string      `json:"orchestrationId"`
	Status          string      `json:"status"`
	Result          *TaskResult `json:"result"`
	Error           *TaskError  `json:"error"`
}

type JobView struct {
	JobID                 string     `json:"jobId"`
	WorkspaceID           string     `json:"workspaceId"`
	SourceSessionID       string     `json:"sourceSessionId"`
	SourceRunID           string     `json:"sourceRunId"`
	SourceTaskID          string     `json:"sourceTaskId"`
	SourceOrchestrationID string     `json:"sourceOrchestrationId"`
	Status                string     `json:"status"`
	ExitCode              *int       `json:"exitCode"`
	StopRequested         bool       `json:"stopRequested"`
	Backgrounded          bool       `json:"backgrounded"`
	Command               string     `json:"command"`
	StdoutPath            string     `json:"stdoutPath"`
	StderrPath            string     `json:"stderrPath"`
	CreatedAt             time.Time  `json:"createdAt"`
	StartedAt             *time.Time `json:"startedAt"`
	EndedAt               *time.Time `json:"endedAt"`
}

type JobOutputView struct {
	JobID      string `json:"jobId"`
	Status     string `json:"status"`
	ExitCode   *int   `json:"exitCode"`
	Stdout     string `json:"stdout"`
	Stderr     string `json:"stderr"`
	StdoutPath string `json:"stdoutPath"`
	StderrPath string `json:"stderrPath"`
}

type JobStopView struct {
	JobID         string `json:"jobId"`
	Status        string `json:"status"`
	StopRequested bool   `json:"stopRequested"`
}

type OrchestrationJourneyView struct {
	OrchestrationID string            `json:"orchestrationId"`
	PlanRevision    int               `json:"planRevision"`
	Summary         JourneySummary    `json:"summary"`
	Steps           []json.RawMessage `json:"steps"`
	// RelatedOrchestrationIDs 是跨组追踪的邻接：指向本组的前代（replanOf）与继任组，供页面互相打开。
	RelatedOrchestrationIDs []string `json:"relatedOrchestrationIds"`
}

type JourneySummary struct {
	PlanRevisions    int `json:"planRevisions"`
	TasksCreated     int `json:"tasksCreated"`
	Succeeded        int `json:"succeeded"`
	Failed           int `json:"failed"`
	Cancelled        int `json:"cancelled"`
	Blocked          int `json:"blocked"`
	ReusedResults    int `json:"reusedResults"`
	SuccessorGroups  int `json:"successorGroups"`
	DeliveryAttempts int `json:"deliveryAttempts"`
}

// 小写别名：同包测试过渡。
type publicationRetryView = PublicationRetryView
type attentionItem = AttentionItem
type handoffView = HandoffView
type handoffReuseEntry = HandoffReuseEntry
type revisionTaskView = RevisionTaskView
type revisionView = RevisionView
type revisionResp = RevisionResp
type continueResp = ContinueResp
type successorResp = SuccessorResp
type waitTaskView = WaitTaskView
type jobView = JobView
type jobOutputView = JobOutputView
type jobStopView = JobStopView
type orchestrationJourneyView = OrchestrationJourneyView
type journeySummary = JourneySummary
