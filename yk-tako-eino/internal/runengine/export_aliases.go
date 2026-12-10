package runengine

// export_aliases.go — 拆包期导出别名（沿用 auth.go「导出别名」块先例）：
// 迁出的子包（flow 等）引用这些别名访问 core 的常量/变量/纯传递类型，
// 原名不 rename、core 内使用零改动。类型 alias 不复制值，error 比较与
// ctx key 语义不变。

// 业务码常量（码段口径见 auth.go const 块注释；codeOK/codeBadJSON/codeBadInput/
// codeWorkspaceMissing 的别名已在 auth.go）。
const (
	CodeMissingToken       = codeMissingToken
	CodeModelUnavailable   = codeModelUnavailable
	CodeAgentMissing       = codeAgentMissing
	CodeNetApprovalMissing = codeNetApprovalMissing
	CodeNetDecisionBad     = codeNetDecisionBad
	CodeNetApprovalDecided = codeNetApprovalDecided
	CodeInternal           = codeInternal
)

// 配置与上限常量。
const (
	KeyPrefix             = keyPrefix
	EventsMaxLen          = eventsMaxLen
	BashOutputCap         = bashOutputCap
	LockWaitInterval      = lockWaitInterval
	LockTimeout           = lockTimeout
	WebFetchURLMax        = webFetchURLMax
	WebSearchQueryMaxRunes = webSearchQueryMaxRunes
)

// 变量别名：error 为同值（errors.Is 有效），slice 共享底层数组（只读使用）。
var (
	BashEnvWhitelist       = bashEnvWhitelist
	ErrLockTimeout         = errLockTimeout
	ErrStorageQuota        = errStorageQuota
	ErrWorkspacePublishing = errWorkspacePublishing
	// 通知重试与租户闸的机器原因（flow 侧的协调测试按 errors.Is 判准入结果）。
	ErrNotifNotFound        = errNotifNotFound
	ErrNotifNotRetryable    = errNotifNotRetryable
	ErrNotifArtifactInvalid = errNotifArtifactInvalid
	ErrTenantFull           = errTenantFull
)

// 纯传递类型 alias：迁出包只做值传递/零值构造，字段本就导出或未触及。
type (
	Principal     = principal
	AssembleError = assembleError
	WebToolKey    = webToolKey
	CallerNameKey = callerNameKey
	// PlanEnv 是造 Task 的环境参数（解引用模型槽的那个闭包）：flow 包调用 core 的
	// CreateAgentTask 需要能命名它，否则调不了 core 的造任务接口。
	PlanEnv = planEnv
	// PlanTask / PlanLink 是创建计划的原始节点与边：flow 侧要直接造一张计划图，
	// 命令的 Tasks/Links 字段用的是这两个未导出类型。
	PlanTask = planTask
	PlanLink = planLink
	// AgentTaskClaim 是领取一件 ready Task 的产出：flow 侧的协调测试要按它
	// （TaskID / RunID / Epoch）驱动 Task 执行链。
	AgentTaskClaim = agentTaskClaim
)

// 组工作区模式常量（组级配置，flow 侧造图时要指名 isolated）。
const (
	WorkspaceModeIsolated = workspaceModeIsolated
)
