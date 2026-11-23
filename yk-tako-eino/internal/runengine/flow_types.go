// flow_types.go — Dynamic Workflow / Flow 的持久 model 与 API DTO。
// 方案真源 = doc/85-动态工作流Flow.md；契约真源 = tmp/85-动态工作流/施工包.md §6/§5。
//
// 四张表各管一件持久事实：
//   - flow_runs：一次 Flow——不可变脚本、args、来源归属、driver 租约与终态。
//     (source_run_id, create_idempotency_key) 唯一约束就是 start_flow 的创建幂等本身。
//   - flow_steps：求值 step——evaluating 固定输入、accepted 一次性固定完整输出，之后不可改。
//   - flow_agent_calls：一次 agent() 调用——执行 session/run 绑定、结果版本、incident 集合。
//   - flow_events：append-only 执行历史（页面与审计），event_seq 展示序，不参与重放身份。
//
// 「interrupted / unresponsive」不是存储状态：driver 租约过期为 interrupted（读侧派生），
// runner 超 15 秒无心跳而租约仍有效为 unresponsive（health 读侧派生）。
package runengine

import (
	"encoding/json"
	"time"
)

// Flow 存储状态词表（施工包 §7.1）。resume 把 paused/stopped/派生 interrupted 显式带回 queued；
// resolve 从不直接 queued。paused/stopped/needs_review/failed/succeeded 不持有有效 driver 租约。
const (
	flowStatusQueued      = "queued"
	flowStatusRunning     = "running"
	flowStatusPausing     = "pausing"
	flowStatusPaused      = "paused"
	flowStatusStopping    = "stopping"
	flowStatusStopped     = "stopped"
	flowStatusNeedsReview = "needs_review"
	flowStatusFailed      = "failed"
	flowStatusSucceeded   = "succeeded"
)

// flowDerivedInterrupted 是读侧派生值（非存储值）：需要 driver 的业务状态 +
// driver_lease_until < now()。queued 尚未领取（租约为空）不误报。
const flowDerivedInterrupted = "interrupted"

// flowActiveStatuses 判定一个存储状态是否需要有效 driver（派生 interrupted 的定义域）。
func flowActiveStatuses(s string) bool {
	switch s {
	case flowStatusRunning, flowStatusPausing, flowStatusStopping:
		return true
	}
	return false
}

// 调用状态词表（施工包 §7.2）。调用上的 interrupted 同样是读侧派生（current_run 租约过期）。
const (
	flowCallQueued         = "queued"
	flowCallRunning        = "running"
	flowCallSucceeded      = "succeeded"
	flowCallFailed         = "failed"
	flowCallOutcomeUnknown = "outcome_unknown"
	flowCallCancelled      = "cancelled"
)

// 执行历史 kind 词表（施工包 §6.5）。
const (
	flowEventPhase             = "phase"
	flowEventLog               = "log"
	flowEventStepAccepted      = "step_accepted"
	flowEventAgentRequested    = "agent_requested"
	flowEventAgentRunning      = "agent_running"
	flowEventAgentResult       = "agent_result"
	flowEventReplayed          = "replayed"
	flowEventResumed           = "resumed"
	flowEventAgentRunContinued = "agent_run_continued"
	flowEventIncidentOpened    = "incident_opened"
	flowEventIncidentResolved  = "incident_resolved"
	flowEventFailed            = "failed"
	flowEventStopped           = "stopped"
)

// source_kind 词表：第一版只有 /flow 临时来源。
const flowSourceSlash = "flow_slash"

// 会话 kind 词表追加（施工包 §6.1）：flow_agent 是 Flow 子 Agent 的独占执行会话，
// 不进普通聊天列表；公共 run resume 入口对它一律拒绝（施工包 §5.7a）。
const sessionKindFlowAgent = "flow_agent"

// runs.execution_mode 词表（施工包 §5.1）：缺省 agent；恢复从该列读，不读页面选择。
const (
	runModeAgent = "agent"
	runModeFlow  = "flow"
)

// Flow 新业务码（施工包 §5.8；落地同批登记 doc/40 §4）。
const (
	codeFlowMissing       = 120001 // 404 找不到这个 Flow（不存在/不可见/跨租户/已删除）
	codeFlowCallMissing   = 120002 // 404 找不到这次调用
	codeFlowBadInput      = 120101 // 400 Flow 请求不合法（原因进 data.reason）
	codeFlowCreateKeyUsed = 120102 // 409 这个创建键已经用于另一个 Flow
	codeFlowStateConflict = 120103 // 409 这个 Flow 现在不能执行这个操作
	codeFlowIncidentStale = 120104 // 409 这个处理项已经更新，请重新读取后再试
	codeFlowRuntimeDown   = 120105 // 503 Flow 运行环境不可用
	codeFlowRepublishState = 120106 // 400 Flow 结果当前状态不可重新发布（仅 blocked 可 republish）
)

// Flow 结果发布状态词表（doc/89 §2.1）：空串 = 未登记（Flow 未成功或终态事务之前）；
// succeeded 的终态事务同事务置 pending，之后由发布器驱动 publishing → published/blocked。
const (
	flowPublishPending    = "pending"
	flowPublishPublishing = "publishing"
	flowPublishPublished  = "published"
	flowPublishBlocked    = "blocked"
)

// Flow 预算（施工包 §7.3/§10.1/§8.1；main 旗标只调调度节奏，不动这些契约上限）。
const (
	flowMaxAgentCalls       = 64
	flowMaxConcurrentAgents = 8
	flowPipelineConcurrency = 4
	flowMaxResultBytes      = 262144
	flowMaxFinalBytes       = 262144
	flowMaxJSONDepth        = 32
	flowMaxGoalBytes        = 8192
	flowMaxScriptBytes      = 65536
	flowMaxArgsBytes        = 65536
	flowMaxPromptBytes      = 32768
	flowMaxKeyBytes         = 128
	flowMaxLabelBytes       = 256
	flowMaxSchemaNodes      = 256
	flowMaxLogEntries       = 256
	flowMaxLogEntryBytes    = 8192
	flowMaxPhaseEntries     = 64
	flowMaxPhaseBytes       = 256
	flowMaxProtocolBytes    = 1048576
	flowMaxHistoryBytes     = 16777216
	flowMemoryBytes         = 67108864
	flowStackBytes          = 1048576
	flowMaxIncidentItems    = 256
	flowUnresponsiveAfter   = 15 * time.Second
)

// FlowRun = `flow_runs` 表（施工包 §6.2）。
type FlowRun struct {
	ID         string `gorm:"primaryKey"` // fl_<ULID>
	TenantID   string `gorm:"not null;index"`
	UserID     string `gorm:"not null"`
	WorkspaceID string `gorm:"not null;index:flow_runs_workspace_list,priority:1"`
	SourceKind string    `gorm:"not null;default:flow_slash"`
	SourceSessionID SessionID `gorm:"not null;index:flow_runs_source_session"`
	// SourceRunID + CreateIdempotencyKey 是 start_flow 的创建幂等（部分唯一约束在 DDL 里：
	// UNIQUE (source_run_id, create_idempotency_key)——同一 toolCallId 重打只有一行）。
	SourceRunID           RunID  `gorm:"not null;uniqueIndex:flow_runs_create_idem,priority:1"`
	CreateIdempotencyKey  string `gorm:"not null;uniqueIndex:flow_runs_create_idem,priority:2;size:128"`
	Goal                  string `gorm:"not null"`
	Status                string `gorm:"not null;default:queued"`
	Script                string `gorm:"not null"` // 原 JS 字符串，创建后不可改
	ArgsJSON              string `gorm:"not null"` // 规范 JSON；'null' 文本 = 合法 JSON null
	CurrentPhase          string `gorm:"not null;default:''"`
	AllowAgents           string `gorm:"not null"` // JSON 数组文本
	AgentSnapshotJSON     string `gorm:"not null"` // 对象：agent 名 → 冻结规格（不含密钥）
	DriverLeaseEpoch      int64  `gorm:"not null;default:0"`
	DriverLeaseUntil      *time.Time
	DriverOwner           string `gorm:"not null;default:''"`
	LastHeartbeatAt       *time.Time
	FinalResult           *string // SQL NULL = 无最终结果；文本 'null' = 合法 JSON null
	ErrorCode             string `gorm:"not null;default:''"`
	ErrorMessage          string `gorm:"not null;default:''"`
	CreatedAt             time.Time `gorm:"not null;index:flow_runs_workspace_list,priority:2"`
	StartedAt             *time.Time
	FinishedAt            *time.Time
	UpdatedAt             time.Time `gorm:"not null;default:now()"`
	DeletedAt             *time.Time
	// 结果发布（doc/89）：succeeded 终态事务置 pending；发布器驱动到 published/blocked。
	// ResultPath 是逻辑路径（相对 content 根，如 2026-11-23-标题.md），content/ 前缀不进字节。
	ResultPath          string `gorm:"not null;default:''"`
	ResultPublishStatus string `gorm:"not null;default:''"`
	ResultPublishError  string `gorm:"not null;default:''"`
}

func (FlowRun) TableName() string { return "flow_runs" }

// FlowStep = `flow_steps` 表（施工包 §6.3）。
type FlowStep struct {
	FlowID         string `gorm:"primaryKey;column:flow_id"`
	StepSeq        int64  `gorm:"primaryKey;column:step_seq"`
	Status         string `gorm:"not null"` // evaluating / accepted
	AgentOutputJSON string `gorm:"not null"` // 首步 'null'；之后 {callSeq,ok,result|error}
	AgentInputJSON *string
	State          *string // waiting / returned / thrown（accepted 才非空）
	Value          *string
	Error          *string
	PendingCount   *int
	CreatedAt      time.Time `gorm:"not null"`
	AcceptedAt     *time.Time
}

func (FlowStep) TableName() string { return "flow_steps" }

// FlowAgentCall = `flow_agent_calls` 表（施工包 §6.4）。
type FlowAgentCall struct {
	ID        string `gorm:"primaryKey"` // fc_<ULID>
	FlowID    string `gorm:"not null;uniqueIndex:flow_agent_calls_flow_seq,priority:1"`
	CallSeq   int64  `gorm:"not null;uniqueIndex:flow_agent_calls_flow_seq,priority:2"`
	NodeKey   *string `gorm:"index:flow_agent_calls_key_once"` // 非空时同 Flow 唯一（部分索引）
	Phase     string `gorm:"not null;default:''"`
	AgentName string `gorm:"not null"`
	Prompt    string `gorm:"not null"`
	OptionsJSON string `gorm:"not null"` // 规范化 {agent,key,label,outputSchema}
	Status    string `gorm:"not null;default:queued"`
	ExecutionSessionID *string `gorm:"index:flow_agent_calls_session_once"`
	CurrentRunID       *string `gorm:"index:flow_agent_calls_run_once"`
	CreatedStepSeq int64  `gorm:"not null"`
	SettledStepSeq *int64
	Result         *string // JSON 文本；无结果 SQL NULL，合法 null 存 'null'
	ResultRevision int    `gorm:"not null;default:0"`
	ErrorCode      string `gorm:"not null;default:''"`
	ErrorMessage   string `gorm:"not null;default:''"`
	IncidentJSON   *string
	IncidentVersion int `gorm:"not null;default:0"`
	StopRequested  bool `gorm:"not null;default:false"`
	CreatedAt      time.Time `gorm:"not null"`
	StartedAt      *time.Time
	FinishedAt     *time.Time
	UpdatedAt      time.Time `gorm:"not null;default:now()"`
}

func (FlowAgentCall) TableName() string { return "flow_agent_calls" }

// FlowEvent = `flow_events` 表（施工包 §6.5）。append-only；event_seq 在锁 flow 行的事务内分配。
type FlowEvent struct {
	ID          int64  `gorm:"primaryKey;autoIncrement"`
	FlowID      string `gorm:"not null;uniqueIndex:flow_events_flow_seq,priority:1"`
	EventSeq    int64  `gorm:"not null;uniqueIndex:flow_events_flow_seq,priority:2"`
	Kind        string `gorm:"not null"`
	CallSeq     *int64
	StepSeq     *int64
	Text        string `gorm:"not null;default:''"`
	PayloadJSON string `gorm:"not null;default:'{}'"`
	CreatedAt   time.Time `gorm:"not null"`
}

func (FlowEvent) TableName() string { return "flow_events" }

// incidentItem 是 call.incident_json 的一项（施工包 §6.4）：一个 (runId, toolCallId) 的
// 未知工具结果。已处理项不可覆盖或删除；反复扫描无新增不递增版本。
type incidentItem struct {
	IncidentID     string          `json:"incidentId"`
	Status         string          `json:"status"` // pending / accepted / abandoned
	RunID          string          `json:"runId"`
	JournalSeq     int64           `json:"journalSeq"`
	ToolCallID     string          `json:"toolCallId"`
	ToolName       string          `json:"toolName"`
	Args           json.RawMessage `json:"args"`
	Decision       string          `json:"decision"` // accept_evidence / abandon；无决定 ""
	Verification   *incidentVerify `json:"verification"`
	Evidence       json.RawMessage `json:"evidence"`
	InjectedResult *string         `json:"injectedResult"`
	ResolvedBy     string          `json:"resolvedBy"`
	ResolvedAt     *time.Time      `json:"resolvedAt"`
}

type incidentVerify struct {
	Kind      string `json:"kind"` // file / journal_result
	VerifiedAt string `json:"verifiedAt"`
	VerifiedBy string `json:"verifiedBy"`
	SHA256     string `json:"sha256,omitempty"`
}

// incidentSet 是 incident_json 的整体形状。
type incidentSet struct {
	Items []incidentItem `json:"items"`
}

// ---- API DTO（施工包 §5.4/§5.5/§5.6/§5.7：键序即契约字节序） ----

// flowListItem 是列表行。字段序由 struct 顺序定：flowId → goal → status → currentPhase
// → counts → createdAt → updatedAt。
type flowListItem struct {
	FlowID       string       `json:"flowId"`
	Goal         string       `json:"goal"`
	Status       string       `json:"status"`
	CurrentPhase string       `json:"currentPhase"`
	Counts       flowCounts   `json:"counts"`
	CreatedAt    time.Time    `json:"createdAt"`
	UpdatedAt    time.Time    `json:"updatedAt"`
	ResultPath           string `json:"resultPath"`
	ResultPublishStatus  string `json:"resultPublishStatus"`
}

type flowCounts struct {
	Total     int64 `json:"total"`
	Queued    int64 `json:"queued"`
	Running   int64 `json:"running"`
	Succeeded int64 `json:"succeeded"`
	Failed    int64 `json:"failed"`
	Attention int64 `json:"attention"`
}

type flowListData struct {
	Flows      []flowListItem `json:"flows"`
	NextCursor string         `json:"nextCursor"`
}

// flowDetail 是详情体。键序：flowId → workspaceId → sourceSessionId → sourceRunId → goal
// → status → health → currentPhase → script → args → allowAgents → calls → hasResult
// → result → error → driverEpoch → lastHeartbeatAt → createdAt → startedAt → finishedAt
// → updatedAt → resultPath → resultPublishStatus → resultPublishError。
// resultPublishError 只在详情给（blocked 的错误文案，列表不承载）。agent_snapshot_json 不从详情暴露。
type flowDetail struct {
	FlowID          string          `json:"flowId"`
	WorkspaceID     string          `json:"workspaceId"`
	SourceSessionID SessionID       `json:"sourceSessionId"`
	SourceRunID     RunID           `json:"sourceRunId"`
	Goal            string          `json:"goal"`
	Status          string          `json:"status"`
	Health          string          `json:"health"`
	CurrentPhase    string          `json:"currentPhase"`
	Script          string          `json:"script"`
	Args            json.RawMessage `json:"args"`
	AllowAgents     []string        `json:"allowAgents"`
	Calls           []flowCallView  `json:"calls"`
	HasResult       bool            `json:"hasResult"`
	Result          json.RawMessage `json:"result"`
	Error           *flowErrorView  `json:"error"`
	DriverEpoch     int64           `json:"driverEpoch"`
	LastHeartbeatAt *time.Time      `json:"lastHeartbeatAt"`
	CreatedAt       time.Time       `json:"createdAt"`
	StartedAt       *time.Time      `json:"startedAt"`
	FinishedAt      *time.Time      `json:"finishedAt"`
	UpdatedAt       time.Time       `json:"updatedAt"`
	ResultPath           string `json:"resultPath"`
	ResultPublishStatus  string `json:"resultPublishStatus"`
	ResultPublishError   string `json:"resultPublishError"`
}

type flowErrorView struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// flowCallView 是详情里一个 calls[] 项。键序：callId → callSeq → key → label → phase
// → agent → prompt → outputSchema → status → runId → hasResult → result → error
// → incident → createdAt → startedAt → finishedAt。
type flowCallView struct {
	CallID       string          `json:"callId"`
	CallSeq      int64           `json:"callSeq"`
	Key          string          `json:"key"`
	Label        string          `json:"label"`
	Phase        string          `json:"phase"`
	Agent        string          `json:"agent"`
	Prompt       string          `json:"prompt"`
	OutputSchema json.RawMessage `json:"outputSchema"`
	Status       string          `json:"status"`
	RunID        string          `json:"runId"`
	HasResult    bool            `json:"hasResult"`
	Result       json.RawMessage `json:"result"`
	Error        *flowErrorView  `json:"error"`
	Incident     *flowIncident   `json:"incident"`
	CreatedAt    time.Time       `json:"createdAt"`
	StartedAt    *time.Time      `json:"startedAt"`
	FinishedAt   *time.Time      `json:"finishedAt"`
}

// flowIncident 存在时为 {version,pendingCount,items:[...]}；items 按 journal 身份排序。
type flowIncident struct {
	Version      int                    `json:"version"`
	PendingCount int                    `json:"pendingCount"`
	Items        []flowIncidentItemView `json:"items"`
}

// flowIncidentItemView 键序：incidentId → status → runId → journalSeq → toolCallId
// → toolName → args → decision → verification → evidence。
type flowIncidentItemView struct {
	IncidentID   string          `json:"incidentId"`
	Status       string          `json:"status"`
	RunID        string          `json:"runId"`
	JournalSeq   int64           `json:"journalSeq"`
	ToolCallID   string          `json:"toolCallId"`
	ToolName     string          `json:"toolName"`
	Args         json.RawMessage `json:"args"`
	Decision     string          `json:"decision"`
	Verification *incidentVerify `json:"verification"`
	Evidence     json.RawMessage `json:"evidence"`
}

// flowStepView 是 GET steps 的一行。键序：stepSeq → status → agentOutput → agentInput
// → state → value → error → pendingCount → createdAt → acceptedAt。
type flowStepView struct {
	StepSeq      int64           `json:"stepSeq"`
	Status       string          `json:"status"`
	AgentOutput  json.RawMessage `json:"agentOutput"`
	AgentInput   json.RawMessage `json:"agentInput"`
	State        *string         `json:"state"`
	Value        json.RawMessage `json:"value"`
	Error        json.RawMessage `json:"error"`
	PendingCount *int            `json:"pendingCount"`
	CreatedAt    time.Time       `json:"createdAt"`
	AcceptedAt   *time.Time      `json:"acceptedAt"`
}

type flowStepsData struct {
	Steps      []flowStepView `json:"steps"`
	NextCursor string         `json:"nextCursor"`
}

// flowEventView 是 GET history 的一行。键序：eventSeq → kind → callSeq → stepSeq → text
// → payload → createdAt。
type flowEventView struct {
	EventSeq  int64           `json:"eventSeq"`
	Kind      string          `json:"kind"`
	CallSeq   *int64          `json:"callSeq"`
	StepSeq   *int64          `json:"stepSeq"`
	Text      string          `json:"text"`
	Payload   json.RawMessage `json:"payload"`
	CreatedAt time.Time       `json:"createdAt"`
}

type flowHistoryData struct {
	Events     []flowEventView `json:"events"`
	NextCursor string          `json:"nextCursor"`
}

// flowControlData 是 pause/resume/stop 的响应体 {flowId,status}。
type flowControlData struct {
	FlowID string `json:"flowId"`
	Status string `json:"status"`
}

// flowRepublishData 是 POST /flows/:id/republish 的响应体（doc/89 §2.4）：
// {flowId,resultPublishStatus}，status 恒为回置后的 pending。
type flowRepublishData struct {
	FlowID              string `json:"flowId"`
	ResultPublishStatus string `json:"resultPublishStatus"`
}

// flowResolveRequest 是 POST /flows/:id/calls/:callId/resolve 的请求（施工包 §5.7 键序：
// incidentVersion → incidentId → decision → evidence）。
type flowResolveRequest struct {
	IncidentVersion int             `json:"incidentVersion"`
	IncidentID      string          `json:"incidentId"`
	Decision        string          `json:"decision"`
	Evidence        json.RawMessage `json:"evidence"`
}

type flowResolveData struct {
	FlowID          string `json:"flowId"`
	CallID          string `json:"callId"`
	Status          string `json:"status"`
	IncidentVersion int    `json:"incidentVersion"`
}

// flowResolveResponse 之外，accept_evidence 的两类证据形状（程序验证，自由文本不接受）：
//   {"kind":"file","path":"…","sha256":"64 位小写十六进制"}
//   {"kind":"journal_result","journalSeq":123}
type flowEvidenceFile struct {
	Kind   string `json:"kind"`
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
}

type flowEvidenceJournal struct {
	Kind       string `json:"kind"`
	JournalSeq int64  `json:"journalSeq"`
}
