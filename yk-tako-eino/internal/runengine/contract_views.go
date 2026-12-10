package runengine

// contract_views.go — Flow v2 的 API 契约视图 DTO（拆包第 1 拆从 flow_types.go 挪入）。
// 字段顺序就是 doc/92 §12 的 JSON 键序；contract_test.go 逐字节钉住这些形状，
// 所以 DTO 归 core 的契约面所有，flow 包 import core 使用。定义一字未动。

import (
	"encoding/json"
	"time"
)

type FlowListItem struct {
	FlowID              string     `json:"flowId"`
	Goal                string     `json:"goal"`
	Status              string     `json:"status"`
	CurrentPhase        string     `json:"currentPhase"`
	Counts              FlowCounts `json:"counts"`
	SourceSessionID     SessionID  `json:"sourceSessionId"`
	SourceRunID         RunID      `json:"sourceRunId"`
	RecoveryOf          string     `json:"recoveryOf"`
	RecoveryDepth       int16      `json:"recoveryDepth"`
	ChainProcessCount   int64      `json:"chainProcessCount"`
	ResultPath          string     `json:"resultPath"`
	ResultPublishStatus string     `json:"resultPublishStatus"`
	CreatedAt           time.Time  `json:"createdAt"`
	UpdatedAt           time.Time  `json:"updatedAt"`
}

type FlowCounts struct {
	Total       int64 `json:"total"`
	Queued      int64 `json:"queued"`
	Running     int64 `json:"running"`
	Succeeded   int64 `json:"succeeded"`
	Failed      int64 `json:"failed"`
	Interrupted int64 `json:"interrupted"`
	Cancelled   int64 `json:"cancelled"`
	Attention   int64 `json:"attention"`
}

type FlowListData struct {
	Flows      []FlowListItem `json:"flows"`
	NextCursor string         `json:"nextCursor"`
}

type FlowErrorView struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

type FlowResourceLimitView struct {
	MemoryBytes int64 `json:"memoryBytes"`
	PIDs        int32 `json:"pids"`
}

type FlowResourceView struct {
	MemoryBytes int64                 `json:"memoryBytes"`
	CPUPercent  float64               `json:"cpuPercent"`
	PIDs        int32                 `json:"pids"`
	Limit       FlowResourceLimitView `json:"limit"`
	Source      string                `json:"source"`
}

type FlowCallView struct {
	CallID                  string            `json:"callId"`
	CallSeq                 int32             `json:"callSeq"`
	ExecutionID             string            `json:"executionId"`
	AttemptNo               int32             `json:"attemptNo"`
	Key                     string            `json:"key"`
	Label                   string            `json:"label"`
	Phase                   string            `json:"phase"`
	Agent                   string            `json:"agent"`
	Prompt                  string            `json:"prompt"`
	OutputSchema            json.RawMessage   `json:"outputSchema"`
	Status                  string            `json:"status"`
	ModelRounds             int32             `json:"modelRounds"`
	InputTokens             int64             `json:"inputTokens"`
	OutputTokens            int64             `json:"outputTokens"`
	LastProgress            string            `json:"lastProgress"`
	ActiveCommand           string            `json:"activeCommand"`
	ActiveCommandCount      int32             `json:"activeCommandCount"`
	ActiveCommandStartedAt  *time.Time        `json:"activeCommandStartedAt"`
	ActiveCommandOutputPath string            `json:"activeCommandOutputPath"`
	Resource                *FlowResourceView `json:"resource"`
	ResultPath              string            `json:"resultPath"`
	Error                   *FlowErrorView    `json:"error"`
	CreatedAt               time.Time         `json:"createdAt"`
	StartedAt               *time.Time        `json:"startedAt"`
	FinishedAt              *time.Time        `json:"finishedAt"`
}

type FlowExecutionView struct {
	ExecutionID      string            `json:"executionId"`
	AttemptNo        int32             `json:"attemptNo"`
	Status           string            `json:"status"`
	BinaryBuildID    string            `json:"binaryBuildId"`
	DriverInstanceID string            `json:"driverInstanceId"`
	Health           string            `json:"health"`
	Resource         *FlowResourceView `json:"resource"`
	Error            *FlowErrorView    `json:"error"`
	StartedAt        *time.Time        `json:"startedAt"`
	FinishedAt       *time.Time        `json:"finishedAt"`
}

type FlowDetail struct {
	FlowID               string              `json:"flowId"`
	WorkspaceID          string              `json:"workspaceId"`
	SourceSessionID      SessionID           `json:"sourceSessionId"`
	SourceRunID          RunID               `json:"sourceRunId"`
	Goal                 string              `json:"goal"`
	Status               string              `json:"status"`
	Health               string              `json:"health"`
	CurrentPhase         string              `json:"currentPhase"`
	Script               string              `json:"script"`
	Args                 json.RawMessage     `json:"args"`
	AllowAgents          []string            `json:"allowAgents"`
	StopIntent           string              `json:"stopIntent"`
	Calls                []FlowCallView      `json:"calls"`
	Executions           []FlowExecutionView `json:"executions"`
	HasResult            bool                `json:"hasResult"`
	Result               json.RawMessage     `json:"result"`
	Error                *FlowErrorView      `json:"error"`
	SettleError          *FlowErrorView      `json:"settleError"`
	RecoveryOf           string              `json:"recoveryOf"`
	RecoveryDepth        int16               `json:"recoveryDepth"`
	ChainProcessCount    int64               `json:"chainProcessCount"`
	ChainProcessReserved int64               `json:"chainProcessReserved"`
	LinkedTaskIDs        []string            `json:"linkedTaskIds"`
	HandoffFlowID        string              `json:"handoffFlowId"`
	LastHeartbeatAt      *time.Time          `json:"lastHeartbeatAt"`
	CreatedAt            time.Time           `json:"createdAt"`
	StartedAt            *time.Time          `json:"startedAt"`
	FinishedAt           *time.Time          `json:"finishedAt"`
	UpdatedAt            time.Time           `json:"updatedAt"`
	ResultPath           string              `json:"resultPath"`
	ResultPublishStatus  string              `json:"resultPublishStatus"`
	ResultPublishError   string              `json:"resultPublishError"`
}

type FlowEventView struct {
	EventSeq    int64           `json:"eventSeq"`
	Kind        string          `json:"kind"`
	ExecutionID string          `json:"executionId"`
	CallID      string          `json:"callId"`
	Text        string          `json:"text"`
	Payload     json.RawMessage `json:"payload"`
	CreatedAt   time.Time       `json:"createdAt"`
}

type FlowHistoryData struct {
	Events     []FlowEventView `json:"events"`
	NextCursor string          `json:"nextCursor"`
}

type FlowControlData struct {
	FlowID      string `json:"flowId"`
	Status      string `json:"status"`
	// AcceptedNow 是 flow 内部的「本次请求新受理」标记（拆包时从 acceptedNow 导出）：
	// json:"-" 保证它不进入任何响应字节，与原未导出字段的序列化行为逐字节一致。
	AcceptedNow bool `json:"-"`
}

type FlowRepublishData struct {
	FlowID              string `json:"flowId"`
	ResultPublishStatus string `json:"resultPublishStatus"`
}

type FlowNotificationDTO struct {
	NotificationID string     `json:"notificationId"`
	FlowID         string     `json:"flowId"`
	RelatedFlowID  string     `json:"relatedFlowId"`
	TaskID         string     `json:"taskId"`
	Kind           string     `json:"kind"`
	Status         string     `json:"status"`
	ExecutionID    string     `json:"executionId"`
	Title          string     `json:"title"`
	CreatedAt      time.Time  `json:"createdAt"`
	UpdatedAt      time.Time  `json:"updatedAt"`
	ResolvedAt     *time.Time `json:"resolvedAt"`
}

type FlowNotificationListData struct {
	Items        []FlowNotificationDTO `json:"items"`
	NextCursor   string                `json:"nextCursor"`
	PendingCount int64                 `json:"pendingCount"`
}
