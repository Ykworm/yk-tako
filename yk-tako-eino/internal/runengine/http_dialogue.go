package runengine

import (
	"context"

	"github.com/gin-gonic/gin"
)

// DialogueHTTP 由 app 注入的五条对话路由处理函数（runengine 不 import dialogue）。
type DialogueHTTP struct {
	GetMemoryDialogue  gin.HandlerFunc
	DevRetrievalQuery  gin.HandlerFunc
	DevRetrievalStatus gin.HandlerFunc
	DevRetrievalProject gin.HandlerFunc
	DevRetrievalChunks gin.HandlerFunc
}

// SetDialogueHTTP 注入对话路由处理函数。
func (s *Server) SetDialogueHTTP(h DialogueHTTP) {
	if s == nil {
		return
	}
	s.dialogueHTTP = h
}

// WriteInternal 导出给 dialogue：500 / 111901，与 internal 相同。
func WriteInternal(c *gin.Context, err error) {
	InternalError(c, err)
}

// BindRecallScope 导出 memoryContext（登录、scope=tenant、tenantId 覆盖）。
func (s *Server) BindRecallScope(c *gin.Context) (bool, DialogueScope) {
	ok, _ := s.memoryContext(c)
	if !ok {
		return false, DialogueScope{}
	}
	return true, NewDialogueScope(c.Request.Context())
}

// RequireUser 导出 requirePrincipal 的布尔语义（响应已写时返回 false）。
func (s *Server) RequireUser(c *gin.Context) bool {
	_, ok := s.requirePrincipal(c)
	return ok
}

// ProjectView 是 dev project 诊断的可见字段（app 从 runengine 抄进 dialogue）。
type ProjectView struct {
	WorkspaceID    string
	TenantID       string
	Name           string
	ContainerDir   string
	ContentDir     string
	RuntimeDir     string
	LayoutVersion  int
	LayoutReady    bool
	NeedsMigration bool
}

// VisibleProject 解析项目可见性；找不到时 err == ErrWorkspaceNotFound。
func (s *Store) VisibleProject(ctx context.Context, workspaceID, tenantID, userID string) (Workspace, error) {
	return s.VisibleWorkspace(ctx, workspaceID, tenantID, userID)
}