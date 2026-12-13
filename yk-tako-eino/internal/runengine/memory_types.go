// 本文件：记忆宿主的类型词汇留内核（结构重组第 9 步）。
// 域实现经注入点回灌；app / link 测继续用 runengine 上的这些名字。
package runengine

import "time"

// MemoryViewer 是给记忆内核的身份快照。字段和内核 Viewer 对齐。
type MemoryViewer struct {
	TenantID         string
	UserID           string
	HasPrincipal     bool
	WorkspaceID      string
	WorkspaceTenant  string
	WorkspacePresent bool
	WorkspaceRootOK  bool
	Scope            string
	ScopeTenant      string
	ScopeUser        string
	ScopeActive      bool
}

// MemoryRunlogLine 是交给抽取器的一行。
type MemoryRunlogLine struct {
	Role      string
	Content   string
	Agent     string
	Seq       int64
	CreatedAt time.Time
}

// EmbeddingPlan 是一次 embedding 解析的成品。
type EmbeddingPlan struct {
	ClientBaseURL string
	APIKey        string
	Model         string
	SpaceRef      string
	SpaceBaseURL  string
	Level         string
	KeyFP         string
}

// EmbeddingSpace 是「某个模型 + 某个地址」对应的那张向量表。
type EmbeddingSpace struct {
	SpaceID string
	Ref     string
	BaseURL string
}

// ClearMemoryRequest 是 POST /api/memory/clear 的请求体。
type ClearMemoryRequest struct {
	WorkspaceID string `json:"workspaceId"`
}

// ClearMemoryResult 是清空结果。
type ClearMemoryResult struct {
	ItemsDeleted int64 `json:"itemsDeleted"`
	JobsDeleted  int64 `json:"jobsDeleted"`
}

// markdown 文件面常量（migrate / project_exports 共用同一份）。
const (
	memoryUserCap           = 1375
	memoryWorkspaceCap      = 2200
	memoryUserFileName      = "USER.md"
	memoryWorkspaceFileName = "MEMORY.md"
	memoryEntrySep          = "\n§\n"
)

// 离线互切目标。
const (
	MemoryMigrateToMarkdown = "markdown"
	MemoryMigrateToPipeline = "pipeline"
)
