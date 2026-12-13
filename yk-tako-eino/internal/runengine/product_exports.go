// product_exports.go —— 租户控制面（product_api）跨包要用的内核抬升（结构重组第 12 步）。
//
// 业务码别名进 export_aliases.go；这里只放函数 / 类型 / 事件名 / 少数常量。
package runengine

import (
	"context"
	"time"

	"github.com/Ykworm/yk-tako-mem/modelconfig"
	"github.com/gin-gonic/gin"
)

// ── 业务码（控制面专用；码值仍在 auth.go）──────────────────────────────────

const (
	CodeNameRequired            = codeNameRequired
	CodeAgentTaken              = codeAgentTaken
	CodeInviteInvalid           = codeInviteInvalid
	CodeInviteMember            = codeInviteMember
	CodeInviteOwner             = codeInviteOwner
	CodeWorkspaceDefault        = codeWorkspaceDefault
	CodeWorkspacePublishing     = codeWorkspacePublishing
	CodeWorkspaceBusyLive       = codeWorkspaceBusyLive
	CodeWorkspaceUnfinishedFlow = codeWorkspaceUnfinishedFlow
	CodeWorkspaceNameRequired   = codeWorkspaceNameRequired
	CodeSessionBusy             = codeSessionBusy
	CodeMediaMissing            = codeMediaMissing
	CodeNotOwner                = codeNotOwner
)

// ── 事件名 ─────────────────────────────────────────────────────────────────

const (
	EventSessionDeleted       = eventSessionDeleted
	EventWorkspaceRenamed     = eventWorkspaceRenamed
	EventWorkspaceIconChanged = eventWorkspaceIconChanged
)

// ── 记忆 / 沙箱常量 ────────────────────────────────────────────────────────

const (
	MemoryTargetUser      = memoryTargetUser
	MemoryTargetWorkspace = memoryTargetWorkspace
	BashDevTimeout        = bashDevTimeout
)

// ── 类型别名 ───────────────────────────────────────────────────────────────

type (
	IconData            = iconData
	RuntimeSandbox      = runtimeSandbox
	RuntimeSlot         = runtimeSlot
	RuntimeConfigView   = runtimeConfigView
	MemoryRuntimeConfig = memoryRuntimeConfig
	OrgSlotWrite        = orgSlotWrite
	TenantListRow       = tenantListRow
)

// ── 函数薄封装 ─────────────────────────────────────────────────────────────

// ProjectContentDir 算项目 content/ 目录。
func ProjectContentDir(root, tenantID, workspaceID string) (string, error) {
	return projectContentDir(root, tenantID, workspaceID)
}

// SessionWorkspace 算会话作业根目录。
func SessionWorkspace(root, tenantID string, sessionID SessionID) (string, error) {
	return sessionWorkspace(root, tenantID, sessionID)
}

// WriteLayoutUnmigrated 回「项目布局未迁移」信封。
func WriteLayoutUnmigrated(c *gin.Context) { writeLayoutUnmigrated(c) }

// ParseToolPolicy / ParseSkillPolicy 把落库 JSON 解成策略结构。
func ParseToolPolicy(raw string) ToolPolicy   { return parseToolPolicy(raw) }
func ParseSkillPolicy(raw string) SkillPolicy { return parseSkillPolicy(raw) }

// PolicyJSON / SkillPolicyJSON 把策略结构编回落库 JSON。
func PolicyJSON(p ToolPolicy) (string, error)       { return policyJSON(p) }
func SkillPolicyJSON(p SkillPolicy) (string, error) { return skillPolicyJSON(p) }

// PolicyFromSpec / SkillPolicyFromSpec 从 AgentSpec 抽出策略。
func PolicyFromSpec(sp AgentSpec) ToolPolicy       { return policyFromSpec(sp) }
func SkillPolicyFromSpec(sp AgentSpec) SkillPolicy { return skillPolicyFromSpec(sp) }

// ValidateRuntime 校验运行时配置（MCP 名、常驻预算、团队规范长度）。
func ValidateRuntime(cfg RuntimeConfig) error { return validateRuntime(cfg) }

// RuntimeConfigViewOf 把落库形状转成 GET 响应（密钥列丢掉）。
func RuntimeConfigViewOf(cfg RuntimeConfig) RuntimeConfigView {
	return runtimeConfigViewOf(cfg)
}

// OrgSlotWriteFromPatch 把 PUT 的一格变成写表指令。
func OrgSlotWriteFromPatch(slot modelconfig.SlotName, clear bool, slotRec *RuntimeSlot) OrgSlotWrite {
	return orgSlotWriteFromPatch(slot, clear, slotRec)
}

// FingerprintOf / LockPaths / LockPathFor 是文件围栏观测口（经注入点转发）。
func FingerprintOf(path string) (Fingerprint, error) { return fingerprintOf(path) }
func LockPaths(lockDir string, paths []string) (func(), error) {
	return lockPaths(lockDir, paths)
}
func LockPathFor(lockDir, absPath string) string { return lockPathFor(lockDir, absPath) }

// RunBash 跑一条 bash（dev 口与工具层共用）。
func RunBash(ctx context.Context, workspace, command string, timeout time.Duration, requireSandbox bool) (string, error) {
	return runBash(ctx, workspace, command, timeout, requireSandbox)
}

// SandboxAvailable 报告本机是否有沙箱。
func SandboxAvailable() bool { return sandboxAvailable() }

// StripToolShell 剥工具错误外壳成用户可读文案。
func StripToolShell(err error) string { return stripToolShell(err) }

// DeleteEvents 清租户事件流（租户归档时）。
func (st *Store) DeleteEvents(ctx context.Context, tenantID string) {
	st.deleteEvents(ctx, tenantID)
}

// PublishEventOn 是 Server 侧发事件的导出薄封装（与未导出 publishEvent 同体）。
func (s *Server) PublishEventOn(ctx context.Context, tenantID, typ, id string) {
	s.publishEvent(ctx, tenantID, typ, id)
}

// WorkerModels 取 worker 上的模型表（nil = 模型面没配）。控制面 getModelResolve 用。
func (s *Server) WorkerModels() *TenantModels {
	if s == nil || s.worker == nil {
		return nil
	}
	return s.worker.models
}

// OpenProductDevHandlers 是控制面两件 dev 记忆口的工厂（内核 memory_observe_test 用；
// 外部 link_test 装配）。组合根 WireTenant 另走 TenantRoutes.RegisterProductDevMemory。
var OpenProductDevHandlers func(store *Store, srv *Server) (postMemory, getMemoryFile func(c *gin.Context))

// OpenProductRoutes 是控制面完整 TenantRouteRegistrar 的工厂（slotRouter 等 RouterFor
// 活体测用；与 OpenModelRoutes 同款）。nil = 未装配。
var OpenProductRoutes func(store *Store, srv *Server) TenantRouteRegistrar

// postDevMemory / getDevMemoryFile 留内核薄封装，经工厂拿到域实现（nil = 未装配）。
func (s *Server) postDevMemory(c *gin.Context) {
	if OpenProductDevHandlers == nil {
		return
	}
	post, _ := OpenProductDevHandlers(s.store, s)
	if post != nil {
		post(c)
	}
}

func (s *Server) getDevMemoryFile(c *gin.Context) {
	if OpenProductDevHandlers == nil {
		return
	}
	_, get := OpenProductDevHandlers(s.store, s)
	if get != nil {
		get(c)
	}
}

// TmPushOrgSlotDeletedAt / TmPushOrgSlotsFromTruthAt 是组织格推送口（域不碰 *Store 钩子变量）。
func TmPushOrgSlotDeletedAt(orgID, slot string) {
	tmPushOrgSlotDeletedHook(orgID, slot)
}

// TmPushOrgSlotsFromTruthAt 从真源表重读并推组织两格。
// store 由组合根的 Host 适配器持有，域只经 Host 调，不直接碰 *Store。
func TmPushOrgSlotsFromTruthAt(store *Store, orgID string) {
	tmPushOrgSlotsFromTruthHook(store, orgID)
}
