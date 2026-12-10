package runengine

import (
	"errors"
	"net/http"

	"github.com/gin-gonic/gin"
)

func diagnosticWorkspace(c *gin.Context, s *Server, workspaceID string) (Workspace, bool) {
	sc := scopeFrom(c.Request.Context())
	ws, err := s.store.VisibleWorkspace(c.Request.Context(), workspaceID, sc.TenantID, sc.UserID)
	if errors.Is(err, ErrWorkspaceNotFound) {
		WriteEnvelope(c, http.StatusNotFound, CodeWorkspaceMissing, "找不到这个项目", nil)
		return Workspace{}, false
	}
	if err != nil {
		InternalError(c, err)
		return Workspace{}, false
	}
	return ws, true
}