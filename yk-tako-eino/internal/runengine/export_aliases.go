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
	CodeForbidden          = codeForbidden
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

// 媒体域（internal/media）读的目录名与单文件上限：内核的读侧（read_media_file、
// read_pdf_text、GET /api/media）用同一对值，两边不许各写一份。
const (
	MediaDirName  = mediaDirName
	MediaMaxBytes = mediaMaxBytes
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
	// PostImage 是入口图的请求体形状（postRuns 的 images 数组元素）：媒体域的
	// IngestImagesAt 按它收图，字段与 JSON tag 仍由内核的 postRunsRequest 定。
	PostImage = postImage
)

// 组工作区模式常量（组级配置，flow 侧造图时要指名 isolated）。
const (
	WorkspaceModeShared   = workspaceModeShared
	WorkspaceModeIsolated = workspaceModeIsolated
)

const (
	WorkspaceProviderDirectory = workspaceProviderDirectory
	WorkspaceProviderGit       = workspaceProviderGit
)

// 租户密钥面（internal/tenant）用的业务码：码值登记在 auth.go 常量块（doc/40 §4），
// 域不重复数字字面量，也不自己再声明一份。
const (
	CodeSlotBad                 = codeSlotBad
	CodeSlotBadRef              = codeSlotBadRef
	CodeSlotBadBaseURL          = codeSlotBadBaseURL
	CodeSlotBadAPIKey           = codeSlotBadAPIKey
	CodeSlotNotAssembled        = codeSlotNotAssembled
	CodeSlotKeyChanged          = codeSlotKeyChanged
	CodeSlotForbidden           = codeSlotForbidden
	CodeSlotNotMember           = codeSlotNotMember
	CodeSlotEmbedRejected       = codeSlotEmbedRejected
	CodeProviderUnknown         = codeProviderUnknown
	CodeReasoningBadLevel       = codeReasoningBadLevel
	CodeWebToolsBad             = codeWebToolsBad
	CodeGatewayNotConfigured    = codeGatewayNotConfigured
	CodeGatewayUnavailable      = codeGatewayUnavailable
	CodeGatewayConflict         = codeGatewayConflict
	CodeGatewayModelUnregistered = codeGatewayModelUnregistered
	// 身份面（internal/tenant）用的业务码。码值仍在 auth.go 常量块。
	CodeEmailTaken = codeEmailTaken
	CodeNotMember  = codeNotMember
	CodeLastOwner  = codeLastOwner
	CodeLastAdmin  = codeLastAdmin
	// 沙箱 / 工具根（internal/sandbox）用的业务码。
	CodeQuota         = codeQuota
	CodeToolBadInput  = codeToolBadInput
	CodeToolTooLarge  = codeToolTooLarge
	CodeToolMissing   = codeToolMissing
	// 技能域（internal/skills）用的业务码。码值仍在 auth.go。
	CodeSkillMissing            = codeSkillMissing
	CodeSkillNameBad            = codeSkillNameBad
	CodeSkillNoDescription      = codeSkillNoDescription
	CodeSkillDescriptionTooLong = codeSkillDescriptionTooLong
	CodeSkillFrontmatterBad     = codeSkillFrontmatterBad
	CodeSkillPackageBad         = codeSkillPackageBad
	CodeSkillConflict           = codeSkillConflict
	CodeSkillDisabled           = codeSkillDisabled
	CodeSkillAmbiguous          = codeSkillAmbiguous
	CodeSkillSourceBad          = codeSkillSourceBad
	CodeSkillFetchFailed        = codeSkillFetchFailed
	CodeSkillPackageEmpty       = codeSkillPackageEmpty
	CodeSkillPackageTooLarge    = codeSkillPackageTooLarge
	CodeSkillPathBad            = codeSkillPathBad
	CodeSkillFileTooLarge       = codeSkillFileTooLarge
	CodeSkillBodyTooLarge       = codeSkillBodyTooLarge
	// 记忆宿主（internal/memoryhost）用的业务码。
	CodeMemoryMode = codeMemoryMode
)

// MaskedSecretValue 是密钥的掩码（客户端拿它回来 = 「保留旧密钥」）：密钥面三处写入
// （网关凭证 / 供应商 key / 网络工具 key）与模型宿主共用同一个值。
const MaskedSecretValue = maskedSecretValue

// 模型宿主的一格写入体与视图：代配一格（网关 VK 写进成员格子）要按原形状写格并回视图。
// 类型 alias 不复制值，JSON 键序与 omitempty 行为不变。
type (
	ModelSlotWriteBody = modelSlotWriteBody
	ModelSlotViewBody  = modelSlotViewBody
	// 身份面注册 / 建用户响应里的三块。别名不复制值，JSON 键序不变。
	UserBody   = userBody
	TenantBody = tenantBody
	MemberBody = memberBody
	// RuntimeConfig 是租户运行时配置的落库形状。身份面同步环境密钥时按它读写。
	RuntimeConfig = runtimeConfig
)

// 联网工具域（internal/nettools）用的密钥解析口与 note 盒。
type (
	WebKeyResolver = webKeyResolver
	NoteBox        = noteBox
)


