package runengine

import "time"

// HandoffDoc 是交接文件 frontmatter（域读写；测试经 OrchAPI 取）。
type HandoffDoc struct {
	Kind            string              `json:"kind"`
	OrchestrationID string              `json:"orchestrationId"`
	ReplanOf        string              `json:"replanOf"`
	ReplanDepth     int                 `json:"replanDepth"`
	Reuse           []HandoffReuseEntry `json:"reuse"`
}

// SuccessorMarkView 是原组 successor.json。
type SuccessorMarkView struct {
	OrchestrationID          string    `json:"orchestrationId"`
	SuccessorOrchestrationID string    `json:"successorOrchestrationId"`
	CreationKey              string    `json:"creationKey"`
	CreatedAt                time.Time `json:"createdAt"`
}

// GroupReuseEntry 是 reuse.json 一条。
type GroupReuseEntry struct {
	SourceOrchestrationID string         `json:"sourceOrchestrationId,omitempty"`
	TaskID                string         `json:"taskId"`
	ResultRevision        int            `json:"resultRevision"`
	Provider              string         `json:"provider,omitempty"`
	Reference             string         `json:"reference,omitempty"`
	Artifacts             []TaskArtifact `json:"artifacts,omitempty"`
}

// GroupReuseFile 是继任组 reuse.json。
type GroupReuseFile struct {
	OrchestrationID string            `json:"orchestrationId"`
	ReplanOf        string            `json:"replanOf"`
	Reuse           []GroupReuseEntry `json:"reuse"`
}

const (
	HandoffFileName    = "handoff.md"
	SuccessorFileName  = "successor.json"
	GroupReuseFileName = "reuse.json"
)

const (
	handoffFileName    = HandoffFileName
	successorFileName  = SuccessorFileName
	groupReuseFileName = GroupReuseFileName
)
