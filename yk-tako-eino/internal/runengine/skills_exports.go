// skills_exports.go 是技能域要用的内核导出（结构重组第 5 步）。
package runengine

import (
	"context"
	"net/http"

	"github.com/gin-gonic/gin"
)

// DataScope 是笔记/记忆/技能工具的读写范围。
type DataScope = dataScope

// WithScope 把范围写进 ctx。
func WithScope(ctx context.Context, sc DataScope) context.Context { return withScope(ctx, sc) }

// ScopeFrom 从 ctx 取范围。
func ScopeFrom(ctx context.Context) DataScope { return scopeFrom(ctx) }

// WorkspaceFrom 从 ctx 取作业目录。
func WorkspaceFrom(ctx context.Context) (WorkspaceRef, bool) { return workspaceFrom(ctx) }

// ToolCallPayload / ToolResultPayload 是 runlog 工具扩展行的载荷形状。
type ToolCallPayload = toolCallPayload
type ToolResultPayload = toolResultPayload

// QuestionKindInstall 是对话内安装行的 kind。
const QuestionKindInstall = questionKindInstall

// EventSkillsChanged 是技能目录变更事件名。
const EventSkillsChanged = eventSkillsChanged

// FileOpsTableCap 是折叠减灾档单表上限（skillops 与 fileops 共用）。
const FileOpsTableCap = fileOpsTableCap

// SkillWriteErr 是写路径结构化失败（域靠 Error() 取文案）。
type SkillWriteErr = skillWriteErr

// SkillWriteErrorData 带 data 的写路径失败。
func SkillWriteErrorData(status, code int, msg string, data any) *skillWriteErr {
	return skillWriteErrorData(status, code, msg, data)
}

// RequirePrincipal 给域 HTTP 用（与 (*Server).requirePrincipal 同字节）。
func RequirePrincipal(c *gin.Context) (Principal, bool) {
	p, ok := PrincipalFrom(c)
	if !ok {
		WriteEnvelope(c, http.StatusUnauthorized, codeMissingToken, "请先登录", nil)
		return Principal{}, false
	}
	return p, true
}

// OpenInstallWait 是 skill_install 挂起行的入口（组合根 Host 用）。
func OpenInstallWait(ctx context.Context, store *Store, payload any, text string) (RunQuestion, error) {
	return openWaitRow(ctx, store, questionKindInstall, "skill_install", payload, text)
}

// WaitInstallAnswer 等安装行有答案。
func WaitInstallAnswer(ctx context.Context, store *Store, id string) (RunQuestion, error) {
	return waitForAnswer(ctx, store, id)
}

// SystemSkillsDir 是系统技能根路径。
func (s *Server) SystemSkillsDir() string {
	if s == nil {
		return ""
	}
	return s.systemSkillsDir
}
