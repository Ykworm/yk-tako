// flow_types.go — Flow v2 持久模型与 API DTO。
// 方案真源：doc/92 §5.2/§6/§12 与 doc/93 §4/§5。
// Flow 子代理不是 session/run；本文件不保留 step、incident、runId 或 Flow 级 driver lease。
package runengine

import (
	"encoding/json"
	"time"
)

// 导出词表供 Driver、supervisor、API 与前端契约测试共用。
const (
	FlowStatusQueued      = "queued"
	FlowStatusRunning     = "running"
	FlowStatusSettling    = "settling"
	FlowStatusWaitingUser = "waiting_user"
	FlowStatusHandedOff   = "handed_off"
	FlowStatusSucceeded   = "succeeded"
	FlowStatusStopping    = "stopping"
	FlowStatusStopped     = "stopped"

	FlowCallQueued      = "queued"
	FlowCallRunning     = "running"
	FlowCallSucceeded   = "succeeded"
	FlowCallFailed      = "failed"
	FlowCallInterrupted = "interrupted"
	FlowCallCancelled   = "cancelled"

	FlowExecutionQueued      = "queued"
	FlowExecutionRunning     = "running"
	FlowExecutionSucceeded   = "succeeded"
	FlowExecutionFailed      = "failed"
	FlowExecutionInterrupted = "interrupted"
	FlowExecutionStopped     = "stopped"

	FlowStopRecover       = "recover"
	FlowStopAbandon       = "abandon"
	FlowPublishPending    = "pending"
	FlowPublishPublishing = "publishing"
	FlowPublishPublished  = "published"
	FlowPublishBlocked    = "blocked"

	FlowNotificationWaiting   = "flow_waiting"
	FlowNotificationSucceeded = "flow_succeeded"
	FlowNotificationPending   = "pending"
	FlowNotificationResolved  = "resolved"
	FlowNotificationDismissed = "dismissed"

	FlowEventFlowCreated           = "flow_created"
	FlowEventExecutionStarted      = "execution_started"
	FlowEventExecutionFinished     = "execution_finished"
	FlowEventCallStarted           = "call_started"
	FlowEventCallFinished          = "call_finished"
	FlowEventCallProgress          = "call_progress"
	FlowEventCallTool              = "call_tool"
	FlowEventPhaseChanged          = "phase_changed"
	FlowEventLog                   = "log"
	FlowEventStopRequested         = "stop_requested"
	FlowEventAbandonRequested      = "abandon_requested"
	FlowEventHandedOff             = "handed_off"
	FlowEventDriverDeadReported    = "driver_dead_reported"
	FlowEventHostClearanceAttested = "host_clearance_attested"
	FlowEventResultPublishStarted  = "result_publish_started"
	FlowEventResultPublished       = "result_published"
	FlowEventResultPublishBlocked  = "result_publish_blocked"

	FlowHealthNormal       = "normal"
	FlowHealthUnresponsive = "unresponsive"
	FlowHealthCleaning     = "cleaning"
)

// 兼容包内新施工面使用的短名；值只有 v2 词表。
const (
	runModeAgent = "agent"
	runModeFlow  = "flow"

	flowStatusQueued               = FlowStatusQueued
	flowStatusRunning              = FlowStatusRunning
	flowStatusSettling             = FlowStatusSettling
	flowStatusWaitingUser          = FlowStatusWaitingUser
	flowStatusHandedOff            = FlowStatusHandedOff
	flowStatusSucceeded            = FlowStatusSucceeded
	flowStatusStopping             = FlowStatusStopping
	flowStatusStopped              = FlowStatusStopped
	flowCallQueued                 = FlowCallQueued
	flowCallRunning                = FlowCallRunning
	flowCallSucceeded              = FlowCallSucceeded
	flowCallFailed                 = FlowCallFailed
	flowCallInterrupted            = FlowCallInterrupted
	flowCallCancelled              = FlowCallCancelled
	flowExecutionQueued            = FlowExecutionQueued
	flowExecutionRunning           = FlowExecutionRunning
	flowExecutionSucceeded         = FlowExecutionSucceeded
	flowExecutionFailed            = FlowExecutionFailed
	flowExecutionInterrupted       = FlowExecutionInterrupted
	flowExecutionStopped           = FlowExecutionStopped
	flowPublishPending             = FlowPublishPending
	flowPublishPublishing          = FlowPublishPublishing
	flowPublishPublished           = FlowPublishPublished
	flowPublishBlocked             = FlowPublishBlocked
	flowEventFlowCreated           = FlowEventFlowCreated
	flowEventExecutionStarted      = FlowEventExecutionStarted
	flowEventExecutionFinished     = FlowEventExecutionFinished
	flowEventCallStarted           = FlowEventCallStarted
	flowEventCallFinished          = FlowEventCallFinished
	flowEventCallProgress          = FlowEventCallProgress
	flowEventCallTool              = FlowEventCallTool
	flowEventPhaseChanged          = FlowEventPhaseChanged
	flowEventLog                   = FlowEventLog
	flowEventStopRequested         = FlowEventStopRequested
	flowEventAbandonRequested      = FlowEventAbandonRequested
	flowEventHandedOff             = FlowEventHandedOff
	flowEventDriverDeadReported    = FlowEventDriverDeadReported
	flowEventHostClearanceAttested = FlowEventHostClearanceAttested
	flowEventResultPublishStarted  = FlowEventResultPublishStarted
	flowEventResultPublished       = FlowEventResultPublished
	flowEventResultPublishBlocked  = FlowEventResultPublishBlocked
	flowUnresponsiveAfter          = 15 * time.Second
)

// v2 固定上限（doc/92 §7.4/§8/§13.4）。
const (
	FlowMaxScriptBytes                     = 65536
	FlowMaxGoalBytes                       = 8192
	FlowMaxArgsBytes                       = 65536
	FlowMaxSchemaBytes                     = 65536
	FlowMaxPromptBytes                     = 32768
	FlowMaxResultBytes                     = 262144
	FlowMaxFinalBytes                      = 262144
	FlowMaxJSONDepth                       = 32
	FlowMaxSchemaNodes                     = 256
	FlowMaxConcurrentCalls                 = 8
	FlowMaxModelRounds                     = 50
	FlowMaxRecoveryDepth                   = 8
	FlowMaxRecoveryProcesses               = 64
	FlowUnresponsiveAfter                  = 15 * time.Second
	FlowMaxEventSummaryBytes               = 2048
	FlowMaxEventPayloadBytes               = 8192
	FlowMaxCallEvents                      = 1000
	FlowDefaultCallStorageBytes      int64 = 33554432
	FlowDefaultExecutionStorageBytes int64 = 268435456
)

// 短上限名供同包新施工面使用。
const (
	flowMaxScriptBytes      = FlowMaxScriptBytes
	flowMaxArgsBytes        = FlowMaxArgsBytes
	flowMaxPromptBytes      = FlowMaxPromptBytes
	flowMaxResultBytes      = FlowMaxResultBytes
	flowMaxFinalBytes       = FlowMaxFinalBytes
	flowMaxJSONDepth        = FlowMaxJSONDepth
	flowMaxSchemaNodes      = FlowMaxSchemaNodes
	flowMaxConcurrentAgents = FlowMaxConcurrentCalls
	flowMaxProtocolBytes    = 1048576
)

// FlowRun = flow_runs。JSON 列用 string 保存数据库原始 JSON 文本；API DTO 再以
// json.RawMessage 注入，避免 map 重排 final_result 的键序或把 JSON null 变成 SQL NULL。
type FlowRun struct {
	ID                   string    `gorm:"primaryKey"`
	TenantID             string    `gorm:"not null"`
	UserID               string    `gorm:"not null"`
	WorkspaceID          string    `gorm:"not null"`
	SourceSessionID      SessionID `gorm:"not null"`
	SourceRunID          RunID     `gorm:"not null"`
	CreateIdempotencyKey string    `gorm:"not null"`
	Goal                 string    `gorm:"not null"`
	Status               string    `gorm:"not null"`
	// NetPolicy 是联网策略（95-flow-net-hitl §4.2）：full / autonomous / ask_each。
	// start_flow 从来源 run 的装配带出；Driver 与 call 出站代理从本列读。
	NetPolicy    string `gorm:"not null;default:'autonomous'"`
	CurrentPhase string `gorm:"not null;default:''"`
	Script               string    `gorm:"not null"`
	ArgsJSON             string    `gorm:"type:jsonb;not null"`
	AllowAgents          string    `gorm:"type:jsonb;not null"`
	RecoveryOf           *string
	RecoveryRoot         string `gorm:"not null"`
	RecoveryDepth        int16  `gorm:"not null;default:0"`
	HandoffFlowID        *string
	ChainProcessCount    int64  `gorm:"not null;default:0"`
	ChainProcessReserved int64  `gorm:"not null;default:0"`
	StopIntent           string `gorm:"not null;default:''"`
	FinalResult          *string
	FinalResultPath      string `gorm:"not null;default:''"`
	ResultPath           string `gorm:"not null;default:''"`
	PublicationEpoch     int64  `gorm:"not null;default:0"`
	ResultPublishStatus  string `gorm:"not null;default:''"`
	ResultPublishError   string `gorm:"not null;default:''"`
	ErrorCode            string `gorm:"not null;default:''"`
	ErrorMessage         string `gorm:"not null;default:''"`
	SettleErrorCode      string `gorm:"not null;default:''"`
	SettleErrorMessage   string `gorm:"not null;default:''"`
	LastExecutionID      *string
	DeletedAt            *time.Time
	CreatedAt            time.Time `gorm:"not null"`
	UpdatedAt            time.Time `gorm:"not null"`
	StartedAt            *time.Time
	FinishedAt           *time.Time
}

func (FlowRun) TableName() string { return "flow_runs" }

// FlowNetApproval = flow_net_approvals（95-flow-net-hitl §4.3）：挂起中的出站联网审批
// 落 PG，引擎重启/页面刷新不丢；autonomous 档 session 级一条、ask_each 档每 call 一条。
type FlowNetApproval struct {
	ID        string `gorm:"primaryKey"`
	TenantID  string `gorm:"not null"`
	SessionID string `gorm:"not null"`
	FlowID    string `gorm:"not null"`
	CallID    string `gorm:"not null"`
	AgentName string `gorm:"not null;default:''"`
	Policy    string `gorm:"not null"`
	Status    string `gorm:"not null;default:'pending'"`
	CreatedAt time.Time `gorm:"not null;default:now()"`
	DecidedAt *time.Time
}

func (FlowNetApproval) TableName() string { return "flow_net_approvals" }

// FlowNetPolicy 三档联网策略（施工包 §4.1）。NetworkFlowNetFull = 完全访问。
const (
	FlowNetFull       = "full"
	FlowNetAutonomous = "autonomous"
	FlowNetAskEach    = "ask_each"
)

// validNetworkMode 校验 POST /api/runs 的 networkMode；空值 = 默认自主模式。
func validNetworkMode(mode string) (string, bool) {
	switch mode {
	case "":
		return FlowNetAutonomous, true
	case FlowNetFull, FlowNetAutonomous, FlowNetAskEach:
		return mode, true
	default:
		return "", false
	}
}

// FlowExecution = flow_executions。只在 Claim 成功时创建。
type FlowExecution struct {
	ID                      string `gorm:"primaryKey"`
	FlowID                  string `gorm:"not null"`
	AttemptNo               int32  `gorm:"not null"`
	Status                  string `gorm:"not null"`
	ExecutionKind           string `gorm:"not null;default:script"`
	Script                  string `gorm:"not null"`
	ArgsJSON                string `gorm:"type:jsonb;not null"`
	ScriptSHA256            string `gorm:"not null"`
	BinaryBuildID           string `gorm:"not null;default:''"`
	DriverInstanceID        string `gorm:"not null;default:''"`
	DriverPID               *int32 `gorm:"column:driver_pid"`
	DriverProcessStart      string `gorm:"not null;default:''"`
	HostPID                 *int32 `gorm:"column:host_pid"`
	HostPGID                *int32 `gorm:"column:host_pgid"`
	HostProcessStart        string `gorm:"not null;default:''"`
	DriverLeaseEpoch        int64  `gorm:"not null;default:1"`
	DriverLeaseUntil        *time.Time
	LastHeartbeatAt         *time.Time
	DriverDeathReportedAt   *time.Time
	DriverDeathReportedBy   string `gorm:"not null;default:''"`
	HostClearanceAttestedAt *time.Time
	HostClearanceAttestedBy string  `gorm:"not null;default:''"`
	HostClearanceReason     string  `gorm:"not null;default:''"`
	RootCgroup              string  `gorm:"not null;default:''"`
	DriverCgroup            string  `gorm:"not null;default:''"`
	HostCgroup              string  `gorm:"not null;default:''"`
	RootPIDsJSON            string  `gorm:"column:root_pids_json;type:jsonb;not null;default:'[]'"`
	ResourceJSON            *string `gorm:"type:jsonb"`
	StartedAt               *time.Time
	FinishedAt              *time.Time
	ErrorCode               string    `gorm:"not null;default:''"`
	ErrorMessage            string    `gorm:"not null;default:''"`
	StorageReservedBytes    int64     `gorm:"not null;default:0"`
	StorageAllocatedBytes   int64     `gorm:"not null;default:0"`
	ResultPath              string    `gorm:"not null;default:''"`
	ResultSHA256            string    `gorm:"not null;default:''"`
	ResultBytes             int64     `gorm:"not null;default:0"`
	CreatedAt               time.Time `gorm:"not null"`
	UpdatedAt               time.Time `gorm:"not null"`
}

func (FlowExecution) TableName() string { return "flow_executions" }

// FlowAgentCall = flow_agent_calls。每个 map_agent 组在 Driver 受理时一次性创建。
type FlowAgentCall struct {
	ID                      string  `gorm:"primaryKey"`
	ExecutionID             string  `gorm:"not null"`
	FlowID                  string  `gorm:"not null"`
	TenantID                string  `gorm:"not null"`
	CallSeq                 int32   `gorm:"not null"`
	Key                     string  `gorm:"not null;default:''"`
	Label                   string  `gorm:"not null;default:''"`
	Phase                   string  `gorm:"not null;default:''"`
	AgentName               string  `gorm:"not null;default:''"`
	Prompt                  string  `gorm:"not null;default:''"`
	OutputSchemaJSON        *string `gorm:"type:jsonb"`
	Status                  string  `gorm:"not null"`
	PID                     *int32 `gorm:"column:pid"`
	PGID                    *int32 `gorm:"column:pgid"`
	ProcessStart            string `gorm:"not null;default:''"`
	Cgroup                  string `gorm:"not null;default:''"`
	NetworkNamespace        string `gorm:"not null;default:''"`
	PGRoleName              string `gorm:"not null;default:''"`
	AgentSnapshotJSON       string `gorm:"type:jsonb;not null"`
	ProcessCounted          bool   `gorm:"not null;default:false"`
	DBNetworkSubnet         string `gorm:"not null;default:''"`
	PGRelayPort             int32  `gorm:"not null;default:0"`
	ModelRounds             int32  `gorm:"not null;default:0"`
	InputTokens             int64  `gorm:"not null;default:0"`
	OutputTokens            int64  `gorm:"not null;default:0"`
	StorageUsedBytes        int64  `gorm:"not null;default:0"`
	LastProgress            string `gorm:"not null;default:''"`
	ActiveCommandCount      int32  `gorm:"not null;default:0"`
	ActiveCommand           string `gorm:"not null;default:''"`
	ActiveCommandStartedAt  *time.Time
	ActiveCommandOutputPath string  `gorm:"not null;default:''"`
	ResourceJSON            *string `gorm:"type:jsonb"`
	ResultPath              string  `gorm:"not null;default:''"`
	ResultSHA256            string  `gorm:"not null;default:''"`
	ErrorCode               string  `gorm:"not null;default:''"`
	ErrorMessage            string  `gorm:"not null;default:''"`
	ResultBytes             int64   `gorm:"not null;default:0"`
	CancelRequestedAt       *time.Time
	CancelReason            string `gorm:"not null;default:''"`
	KillAfter               *time.Time
	StorageReservationID    *string
	ProcessClearedAt        *time.Time
	RoleCleanupAfter        *time.Time
	RoleDroppedAt           *time.Time
	CreatedAt               time.Time `gorm:"not null"`
	StartedAt               *time.Time
	FinishedAt              *time.Time
	UpdatedAt               time.Time `gorm:"not null"`
}

func (FlowAgentCall) TableName() string { return "flow_agent_calls" }

// FlowReservation = flow_call_reservations。
type FlowReservation struct {
	ID                string `gorm:"primaryKey"`
	CallID            string `gorm:"not null;uniqueIndex"`
	TenantID          string `gorm:"not null"`
	ExecutionID       string `gorm:"not null"`
	ReservedBytes     int64  `gorm:"not null"`
	MaterializedBytes int64  `gorm:"not null;default:0"`
	ReleasedAt        *time.Time
	CreatedAt         time.Time `gorm:"not null"`
}

func (FlowReservation) TableName() string { return "flow_call_reservations" }

// FlowEvent = flow_events。event_seq 是展示序号，id 只是物理主键。
type FlowEvent struct {
	ID          int64  `gorm:"primaryKey;autoIncrement"`
	FlowID      string `gorm:"not null"`
	ExecutionID *string
	CallID      *string
	EventSeq    int64     `gorm:"not null"`
	Kind        string    `gorm:"not null"`
	Text        string    `gorm:"not null;default:''"`
	Payload     string    `gorm:"type:jsonb;not null;default:'{}'"`
	CreatedAt   time.Time `gorm:"not null"`
}

func (FlowEvent) TableName() string { return "flow_events" }

// FlowNotification = flow_notifications（doc/93）。只存指针与标题快照。
type FlowNotification struct {
	ID            string `gorm:"primaryKey"`
	TenantID      string `gorm:"not null"`
	UserID        string `gorm:"not null"`
	WorkspaceID   string `gorm:"not null"`
	FlowID        string `gorm:"not null"`
	RelatedFlowID *string
	TaskID        *string
	ExecutionID   string    `gorm:"not null;default:''"`
	Kind          string    `gorm:"not null"`
	Status        string    `gorm:"not null"`
	Title         string    `gorm:"not null"`
	CreatedAt     time.Time `gorm:"not null"`
	UpdatedAt     time.Time `gorm:"not null"`
	ResolvedAt    *time.Time
}

func (FlowNotification) TableName() string { return "flow_notifications" }

// 管理面模型（不出现在公开 DTO）。
type FlowModelReceipt struct {
	ReceiptID         string    `gorm:"primaryKey"`
	CallID            string    `gorm:"not null"`
	TenantID          string    `gorm:"not null"`
	KeyID             string    `gorm:"not null"`
	RoundNo           int32     `gorm:"not null"`
	Model             string    `gorm:"not null"`
	InputTokens       int64     `gorm:"not null"`
	OutputTokens      int64     `gorm:"not null"`
	UsagePresent      bool      `gorm:"not null"`
	PayloadSHA256     string    `gorm:"not null"`
	ProviderRequestID string    `gorm:"not null;default:''"`
	FinishedAt        time.Time `gorm:"not null"`
}

func (FlowModelReceipt) TableName() string { return "flow_model_receipts" }

type FlowModelUsageKey struct {
	KeyID            string    `gorm:"primaryKey"`
	TenantID         string    `gorm:"not null"`
	DriverInstanceID string    `gorm:"not null"`
	SecretBytea      []byte    `gorm:"type:bytea;not null"`
	CreatedAt        time.Time `gorm:"not null"`
	ExpiresAt        time.Time `gorm:"not null"`
	RevokedAt        *time.Time
}

func (FlowModelUsageKey) TableName() string { return "flow_model_usage_keys" }

type FlowDriverInstance struct {
	InstanceID        string `gorm:"primaryKey"`
	BinaryBuildID     string `gorm:"not null"`
	HostID            string `gorm:"not null"`
	BootID            string `gorm:"not null"`
	PID               int32  `gorm:"column:pid;not null"`
	ProcessStart      string `gorm:"not null"`
	OwnerPID          int32  `gorm:"column:owner_pid;not null"`
	OwnerProcessStart string `gorm:"not null"`
	State             string `gorm:"not null"`
	StartedAt         *time.Time
	LastHeartbeatAt   *time.Time
	EndedAt           *time.Time
	ReleasedAt        *time.Time
}

func (FlowDriverInstance) TableName() string { return "flow_driver_instances" }

type FlowDrainingBuild struct {
	BinaryBuildID string    `gorm:"primaryKey"`
	RequestedAt   time.Time `gorm:"not null"`
	DrainAfter    time.Time `gorm:"not null"`
	ForceAfter    time.Time `gorm:"not null"`
	ReleasedAt    *time.Time
}

func (FlowDrainingBuild) TableName() string { return "flow_draining_builds" }

type FlowNetworkLease struct {
	CallID     string `gorm:"primaryKey"`
	Subnet     string `gorm:"not null;uniqueIndex:idx_flow_network_leases_active_subnet,where:released_at IS NULL"`
	CreatedAt  *time.Time
	ReleasedAt *time.Time
}

func (FlowNetworkLease) TableName() string { return "flow_network_leases" }

// ---- API DTO：字段顺序就是 doc/92 §12 的 JSON 键序。 ----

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
	acceptedNow bool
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

// FlowHealth 是读侧派生值，不是存储状态。stopping 的组空证明由 supervisor 持有；
// 在它完成收敛前详情只能显示 cleaning，不能假装正常。
func FlowHealth(status string, heartbeat *time.Time, now time.Time) string {
	if status == FlowStatusStopping {
		return FlowHealthCleaning
	}
	if status == FlowStatusQueued || status == FlowStatusWaitingUser || status == FlowStatusHandedOff ||
		status == FlowStatusSucceeded || status == FlowStatusStopped {
		return FlowHealthNormal
	}
	if heartbeat == nil || now.Sub(*heartbeat) > FlowUnresponsiveAfter {
		return FlowHealthUnresponsive
	}
	return FlowHealthNormal
}
