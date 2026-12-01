package runengine

import "context"

// DialogueScope 是从 HTTP 请求上下文解析出的召回/诊断归属（导出给 app → dialogue，不导出 principal）。
type DialogueScope struct {
	Active      bool
	TenantID    string
	UserID      string
	Scope       string
	WorkspaceID string
}

// NewDialogueScope 供 app 注入 dialogue 的 scope 读取器。
func NewDialogueScope(ctx context.Context) DialogueScope {
	sc := scopeFrom(ctx)
	if !scopeActive(sc) {
		return DialogueScope{Active: false}
	}
	out := DialogueScope{Active: true, TenantID: sc.TenantID, UserID: sc.UserID, Scope: sc.Scope}
	if ref, ok := workspaceFrom(ctx); ok {
		out.WorkspaceID = ref.WorkspaceID
	}
	return out
}