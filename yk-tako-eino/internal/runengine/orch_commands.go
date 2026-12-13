package runengine

// orch_commands.go — 编排写入口令 DTO。

type RevisionCommand struct {
	IdempotencyKey string
	BaseRevision   int
	Reason         string
	SourceRunID    string
	AddTasks       []PlanTask
	AddLinks       []PlanLink
	CancelTasks    []string
	FinalTaskKey   string
}

type SuccessorCommand struct {
	IdempotencyKey  string
	GoalAssessment  GoalAssessment
	Reason          string
	SuccessorReason string
	NoReplay        []string
	Reuse           []SuccessorReuseRef
	// WorkspaceID 省略 = 沿用原组项目；换项目时按本人所有权校验。
	WorkspaceID string
	Goal        string
	// WorkspaceMode / VerifyCommand 同时省略 = 继承原组；否则按既有规则规范化后作为本次变更
	// 写入 handoff（施工包 §4.1）。
	WorkspaceMode string
	VerifyCommand string
	SourceRunID   string
	Tasks         []PlanTask
	Links         []PlanLink
}

type SuccessorReuseRef struct {
	TaskID         string
	ResultRevision int
}

type GoalAssessment struct {
	Outcome  string `json:"outcome"`
	Evidence string `json:"evidence"`
}


// SuccessorError 是继任方案校验失败（API 400/117115）。
type SuccessorError struct{ Reason string }

func (e *SuccessorError) Error() string {
	if e == nil {
		return ""
	}
	return e.Reason
}

type successorError = SuccessorError
