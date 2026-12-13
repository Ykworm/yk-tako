package memoryhost

// Clear：评测题间清空当前用户记忆（配合 POST /api/memory/remember）。

import (
	"errors"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	"yk-tako-eino/internal/runengine"
)

func (a *API) postMemoryClear(c *gin.Context) {
	if ok, _ := a.host.BindMemoryContext(c); !ok {
		return
	}
	if !a.host.MemoryPipelineOnly(c) {
		return
	}
	p, ok := a.requirePrincipal(c)
	if !ok {
		return
	}
	var req runengine.ClearMemoryRequest
	if c.Request.ContentLength != 0 {
		if err := c.ShouldBindJSON(&req); err != nil {
			runengine.WriteEnvelope(c, http.StatusBadRequest, runengine.CodeBadJSON, "请求格式不对", nil)
			return
		}
	}
	workspace := strings.TrimSpace(req.WorkspaceID)
	if workspace != "" {
		if err := a.host.VisibleWorkspace(c.Request.Context(), workspace, p.TenantID, p.UserID); err != nil {
			runengine.WriteEnvelope(c, http.StatusNotFound, runengine.CodeWorkspaceMissing, "找不到这个项目", nil)
			return
		}
	}
	ports := a.host.MemoryPorts()
	if ports.Clear == nil {
		runengine.InternalError(c, errors.New("memory ports 未装配"))
		return
	}
	items, jobs, err := ports.Clear(c.Request.Context(), p.TenantID, p.UserID, workspace)
	if err != nil {
		if errors.Is(err, runengine.ErrMemoryModeUnsupported) {
			runengine.WriteEnvelope(c, http.StatusConflict, runengine.CodeMemoryMode, runengine.ErrMemoryModeUnsupported.Error(), nil)
			return
		}
		runengine.InternalError(c, err)
		return
	}
	runengine.WriteEnvelope(c, http.StatusOK, runengine.CodeOK, "", runengine.ClearMemoryResult{
		ItemsDeleted: items,
		JobsDeleted:  jobs,
	})
}
