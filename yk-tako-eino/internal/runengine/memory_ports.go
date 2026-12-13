package runengine

import (
	"context"
	"errors"
	"time"

	"github.com/Ykworm/yk-tako-mem/modelconfig"
	"github.com/cloudwego/eino/components/tool"
	"gorm.io/gorm"
)

// 词表与内核 memory 包同一套字节。HTTP 校验和迁移工具用这里的常量，不 import 内核。
const (
	MemoryLayerResident   = "resident"
	MemoryLayerRecall     = "recall"
	MemoryScopeUser       = "user"
	MemoryScopeWorkspace  = "workspace"
	MemoryStateActive     = "active"
	MemoryStateSuperseded = "superseded"
	MemoryStateRemoved    = "removed"
	MemoryStateArchived   = "archived"
	MemoryModePipeline    = "pipeline"
	MemoryModeMarkdown    = "markdown"
	MemorySourceUser      = "user"
	MemorySourceModel     = "model"
	MemorySourceExtracted = "extracted"

	memoryBatchMaxItems       = 500
	memoryTargetUser          = "user"
	memoryTargetWorkspace     = "workspace"
	memoryModeUnsupportedText = "当前记忆模式不提供这个观测口"
	memoryFileIDText          = "id 不合法，定位不到记忆文件"
)

// ErrMemoryModeUnsupported 映射成 409 / 118001。文案与内核哨兵相同。
var ErrMemoryModeUnsupported = errors.New(memoryModeUnsupportedText)

// ErrMemoryFileID 是记忆文件路径算不出来。
var ErrMemoryFileID = errors.New(memoryFileIDText)

// MemoryBatchMaxItems 是 batch 口一次最多条数（域 HTTP 用）。
const MemoryBatchMaxItems = memoryBatchMaxItems

// PostrunJob 是 run 定稿时要登记的那条兜底抽取任务。
type PostrunJob struct {
	RunID         RunID
	SessionID     SessionID
	TenantID      string
	DefaultTenant string
	UserID        string
	Workspace     string
}

// MemoryItemDTO 是观测口和诊断口要的记忆行。字段对齐内核 MemoryItem 里 HTTP 会读的那些。
type MemoryItemDTO struct {
	ID              string
	Layer           string
	Scope           string
	State           string
	Workspace       string
	Content         string
	Quote           string
	Source          string
	SourceSessionID SessionID
	SourceRunID     RunID
	SourceSeq       int64
	SupersededBy    *string
	ConflictWith    *string
	ValidFrom       *time.Time
	ExpiresAt       *time.Time
	CreatedAt       time.Time
	UpdatedAt       time.Time
	LeftActiveAt    *time.Time
	RemovedAt       *time.Time
	// EvidenceAt 是**证据时间**：这条原话被说出的时刻（不是 created_at 的提交时刻）。
	// 空 = 这行没有证据时间（调用方据此知道「别拿 createdAt 冒充」）。
	EvidenceAt *time.Time
}

// MemoryJobDTO 是任务观测口要的一行。
type MemoryJobDTO struct {
	ID          string
	RunID       RunID
	Kind        string
	TargetLayer string
	// TargetID 是向量任务的**目标**：embed 任务 = 记忆 id；reembed 任务 = 空间号。
	// 旧的三种任务不带它（空串）——它们的行字节不变。
	TargetID       string
	Status        string
	Attempts      int
	ClaimEpoch    int64
	LeaseUntil    *time.Time
	NextAttemptAt time.Time
	LastError     string
	CreatedAt     time.Time
	UpdatedAt     time.Time
}

// MemoryDiagFilter 是诊断列表的筛选。空 layer/scope 由 handler 先填成 all。
type MemoryDiagFilter struct {
	Layer string
	Scope string
	State string
}

// MemoryDeleteSkip 是「这条没删」的说明。
type MemoryDeleteSkip struct {
	ID     string
	Reason string
}

// MemoryPorts 是引擎向记忆内核要的口。装配在 app，参数都是本包的类型。
type MemoryPorts struct {
	Markdown      bool
	PostrunActive bool

	RegisterPostrun    func(ctx context.Context, tx *gorm.DB, job PostrunJob) error
	OnWorkspaceDeleted func(ctx context.Context, tx *gorm.DB, workspaceID string) error
	TruncateAll        func(ctx context.Context, tx *gorm.DB) error
	Tools              func() ([]tool.BaseTool, error)
	Snapshot           func(ctx context.Context) (string, error)

	ListItems func(ctx context.Context, layer, state string, limit int) ([]MemoryItemDTO, error)
	ListJobs  func(ctx context.Context, runID RunID) ([]MemoryJobDTO, error)
	// RegisterReembed 登记一条补算任务：把这位用户看得见的 active 记忆补到这个索引空间。
	// 模型配置真源保存 embedding 格时调它（用户第一次配、或换模型）。
	RegisterReembed func(ctx context.Context, tenantID, userID, spaceID string) error
	Clear     func(ctx context.Context, tenantID, userID, workspace string) (items, jobs int64, err error)
	Batch     func(ctx context.Context, tenantID, userID, workspace string, items []BatchMemoryItem) (written, rejected int, err error)
	Remember  func(ctx context.Context, tenantID, userID, workspace string, messages []RememberMessage, evidenceAt time.Time) (entries, itemsWritten, actions int, err error)
	Seed      func(ctx context.Context, seed DevMemorySeed) (string, error)
	ReadFile  func(ctx context.Context, root, target, tenantID, userID, workspaceID string) (DevMemoryFileData, error)
	ListDiag  func(ctx context.Context, tenantID, userID, workspaceID string, filter MemoryDiagFilter, limit, offset int) ([]MemoryItemDTO, int64, error)
	DeleteDiag func(ctx context.Context, tenantID, userID, workspaceID string, ids []string) (deleted []string, skipped []MemoryDeleteSkip, err error)
}

// BatchMemoryItem / RememberMessage 是评测口的请求字段。JSON 标签与内核同一套。
type BatchMemoryItem struct {
	Content   string  `json:"content"`
	Layer     string  `json:"layer"`
	Scope     string  `json:"scope"`
	Quote     string  `json:"quote"`
	Source    string  `json:"source"`
	State     string  `json:"state"`
	ValidFrom *string `json:"validFrom"`
	ExpiresAt *string `json:"expiresAt"`
	CreatedAt *string `json:"createdAt"`
	// EvidenceAt 可选：**证据时间**（RFC3339）——这条原话被说出的时刻。
	// 空则行上 evidence_at 为 NULL（不拿 createdAt 冒充）。
	EvidenceAt *string `json:"evidenceAt"`
}

type BatchMemoryRequest struct {
	WorkspaceID string            `json:"workspaceId"`
	Items       []BatchMemoryItem `json:"items"`
}

type batchMemoryResult struct {
	Written  int `json:"written"`
	Rejected int `json:"rejected"`
}

// BatchMemoryResult 是 batch 口响应体（域 HTTP 用）。
type BatchMemoryResult = batchMemoryResult

type RememberMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type RememberRequest struct {
	WorkspaceID string            `json:"workspaceId"`
	Messages    []RememberMessage `json:"messages"`
	// EvidenceAt 是**证据时间**（RFC3339）：这段对话**被说出**的时刻。
	// 可空：空则不落证据时间（行上 evidence_at 为 NULL），抽取输入改印【当前时间】。
	EvidenceAt string `json:"evidenceAt"`
	// ObservedAt 是**旧名**（已改名为 evidenceAt）。仍然解析它，只是为了回一条明确的
	// 400：ShouldBindJSON 默认忽略未知字段 → 旧调用方会静默变成「用当前时间」，
	// 那比报错更坏（写进去的行带着错的证据时间，召回时模型对着日期判不了新旧）。
	ObservedAt string `json:"observedAt"`
}

type rememberResult struct {
	Entries      int `json:"entries"`
	ItemsWritten int `json:"itemsWritten"`
	Actions      int `json:"actions"`
}

// RememberResult 是 remember 口响应体（域 HTTP 用）。
type RememberResult = rememberResult

// ApplyMemorySchema / ApplyMemoryViews 由 app 在 init 里指到内核的迁移函数。
// 引擎自己的 AutoMigrate 在原来的位置调用它们，不 import 内核。
var (
	ApplyMemorySchema        func(db *gorm.DB) error
	ApplyMemoryViews         func(db *gorm.DB) error
	ApplyDurableMemorySchema func(db *gorm.DB) error
	ApplyDurableMemoryViews  func(db *gorm.DB) error
)

// ApplyModelConfigSchema / ApplyDurableModelConfigSchema 是用户级模型配置那张表
// （doc/109 M4）的迁移。由 app 在 init 里指到子仓的迁移函数；引擎在自己的迁移位置调它们。
var (
	ApplyModelConfigSchema        func(db *gorm.DB) error
	ApplyDurableModelConfigSchema func(db *gorm.DB) error
)

// ApplyCallLogSchema / ApplyDurableCallLogSchema 是模型调用日志那张表（doc/109 M7）的迁移。
// 由 app 在 init 里指到子仓的迁移函数；引擎在自己的迁移位置调它们。
// **两种形态都要建**——向量臂与 Redpanda 不在 durable 形态里，调用日志要。
var (
	ApplyCallLogSchema        func(db *gorm.DB) error
	ApplyDurableCallLogSchema func(db *gorm.DB) error
)

// ApplyMemoryVectorSchema 建索引空间登记表（doc/109 M6）。
// 由 app 在 init 里指到内核的迁移函数；引擎在自己的迁移位置调它（PG 形态才建——
// 向量臂和 Redpanda 一样不在 durable 形态里）。
var ApplyMemoryVectorSchema func(db *gorm.DB) error

// ApplyMemoryEnsureSpace 保证一个索引空间存在：建表、建 HNSW 索引、写登记表，一步做完、幂等。
// 由 app 在 init 里指到内核的函数；宿主（模型配置真源保存 embedding 格时）调它。
// 空间号由 modelconfig.SpaceID 决定——宿主与内核算出的是同一个值。
var ApplyMemoryEnsureSpace func(ctx context.Context, db *gorm.DB, in modelconfig.EnsureSpaceInput) (string, error)

// 模式迁移工具够当前形态文件规则和视图重建的口。app init 填上。
var (
	memoryMigrateEnsureViews func(db *gorm.DB) error
	memoryMigrateParse       func([]byte) ([]string, error)
	memoryMigrateRunes       func([]string) int
)

// SetMemoryMigrationKit 装上迁移工具要用的内核函数。
func SetMemoryMigrationKit(ensure func(*gorm.DB) error, parse func([]byte) ([]string, error), runes func([]string) int) {
	memoryMigrateEnsureViews = ensure
	memoryMigrateParse = parse
	memoryMigrateRunes = runes
}

// memoryBlockQuery 是每回合召回要拼进输入的那一块。app 在组合根填上。
type memoryBlockQuery func(ctx context.Context, query string) (block string, hits int, err error)

func (s *Store) SetMemoryBlockQuery(f memoryBlockQuery) {
	if s != nil {
		s.memoryQuery = f
	}
}

func (s *Store) MemoryBlockQuery() memoryBlockQuery {
	if s == nil {
		return nil
	}
	return s.memoryQuery
}

// SetMemoryPorts 装上记忆口。测试和 app 都走这一处。
func (s *Store) SetMemoryPorts(p MemoryPorts) {
	if s == nil {
		return
	}
	s.memPorts = p
}

// SetMemoryRecall 记下每回合召回开没开。和 RAG 一样是 Store 上的布尔，不读内核配置。
func (s *Store) SetMemoryRecall(on bool) {
	if s != nil {
		s.memoryRecall = on
	}
}

// MemoryRecall 报告每回合召回开没开。
func (s *Store) MemoryRecall() bool {
	return s != nil && s.memoryRecall
}

// SetRAG / RAG 管对话检索，不是记忆开关。
func (s *Store) SetRAG(on bool) {
	if s != nil {
		s.rag = on
	}
}

func (s *Store) RAG() bool {
	return s != nil && s.rag
}
