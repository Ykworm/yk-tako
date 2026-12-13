// 本文件是编排创建计划的词汇（节点/边/命令/限额）。校验函数在 internal/orchestration。
package runengine

import (
	"regexp"
)

// PlanTask / PlanLink 是创建计划的原始节点与边（HTTP 请求体与模型工具入参共用形状）。
type PlanTask struct {
	Key      string `json:"key"`
	Content  string `json:"content"`
	Agent    string `json:"agent"`
	ModelRef string `json:"modelRef"`
	// PlanCheckpoint 省略时必须不进入规范化哈希字节：旧计划（没有这个字段）与显式 false
	// 的 plan_hash 保持一致（doc/72 §4.1）。
	PlanCheckpoint bool `json:"planCheckpoint,omitempty"`
}

type PlanLink struct {
	Parent string `json:"parent"`
	Child  string `json:"child"`
}

// 小写别名：同包过渡。
type (
	planTask = PlanTask
	planLink = PlanLink
)

// CreateOrchestrationCommand 是统一创建服务的入参（施工包 §6.1）。
type CreateOrchestrationCommand struct {
	IdempotencyKey  string
	WorkspaceID     string
	SourceSessionID SessionID
	// SourceRunID 是模型工具创建时的当前 run（trace 对读）；产品 API 手工创建留空。
	SourceRunID string
	Goal        string
	Tasks       []PlanTask
	Links       []PlanLink
	// WorkspaceMode / VerifyCommand 是组级工作区配置（doc/74 §4.1）：
	// 省略或 shared = 既有共享行为；isolated = 整组独立工作现场 + 可选通用验证命令。
	WorkspaceMode string
	VerifyCommand string
}

// CreateTaskCommand 是单件 Task 的入参；创建服务内部把它转成单节点编排命令。
type CreateTaskCommand struct {
	IdempotencyKey  string
	WorkspaceID     string
	SourceSessionID SessionID
	SourceRunID     string
	Content         string
	Agent           string
	ModelRef        string
	PlanCheckpoint  bool
	WorkspaceMode   string
	VerifyCommand   string
}

// PlanError 是计划校验失败：API 层翻成 117101，data.reason 带具体原因（不含 SQL）。
type PlanError struct{ Reason string }

func (e *PlanError) Error() string {
	if e == nil {
		return ""
	}
	return e.Reason
}

type planError = PlanError

type WorkspaceConfigError struct{ Reason string }

func (e *WorkspaceConfigError) Error() string {
	if e == nil {
		return ""
	}
	return e.Reason
}

type workspaceConfigError = WorkspaceConfigError

var TaskKeyRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$`)

var taskKeyRe = TaskKeyRe

// 限额（施工包 §4.2）。
const (
	TaskGoalMaxRunes       = 8000
	TaskContentMaxRunes    = 16000
	IdempotencyMaxBytes    = 128
	TaskSummaryMaxRunes    = 8000
	TaskArtifactsMax       = 32
	TaskMetadataMaxBytes   = 16 << 10
	VerifyCommandMaxBytes  = 4000
	SingleTaskKey          = "main"
	taskGoalMaxRunes       = TaskGoalMaxRunes
	taskContentMaxRunes    = TaskContentMaxRunes
	idempotencyMaxBytes    = IdempotencyMaxBytes
	taskSummaryMaxRunes    = TaskSummaryMaxRunes
	taskArtifactsMax       = TaskArtifactsMax
	taskMetadataMaxBytes   = TaskMetadataMaxBytes
	verifyCommandMaxBytes  = VerifyCommandMaxBytes
	singleTaskKey          = SingleTaskKey
)

// OrchPlan 是校验后的规范计划。
type OrchPlan struct {
	SourceSessionID string     `json:"sourceSessionId"`
	WorkspaceID     string     `json:"workspaceId"`
	Goal            string     `json:"goal"`
	Tasks           []PlanTask `json:"tasks"`
	Links           []PlanLink `json:"links"`
	WorkspaceMode   string     `json:"workspaceMode,omitempty"`
	VerifyCommand   string     `json:"verifyCommand,omitempty"`
}

type orchPlan = OrchPlan
