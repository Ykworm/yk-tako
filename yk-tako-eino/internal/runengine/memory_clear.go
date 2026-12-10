package runengine

// Clear：评测题间清空当前用户记忆（配合 POST /api/memory/remember）。
//
// 物理删行，不走 tombstone。与 remember 同属 pipeline 口；markdown 模式 409。

import (
	"errors"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
)

// ClearMemoryRequest 是 POST /api/memory/clear 的请求体。
type ClearMemoryRequest struct {
	// WorkspaceID 非空：清该用户的 user 域 + 该项目的 workspace 域，以及该项目下的 memory_jobs。
	// 空：清该用户在本租户下的全部 memory_items 与 memory_jobs。
	WorkspaceID string `json:"workspaceId"`
}

// ClearMemoryResult 是清空结果。
type ClearMemoryResult struct {
	ItemsDeleted int64 `json:"itemsDeleted"`
	JobsDeleted  int64 `json:"jobsDeleted"`
}

// postMemoryClear = POST /api/memory/clear（信封 code/message/data）。
func (s *Server) postMemoryClear(c *gin.Context) {
	if ok, _ := s.memoryContext(c); !ok {
		return
	}
	if !s.memoryPipelineOnly(c) {
		return
	}
	p, ok := s.requirePrincipal(c)
	if !ok {
		return
	}
	var req ClearMemoryRequest
	if c.Request.ContentLength != 0 {
		if err := c.ShouldBindJSON(&req); err != nil {
			WriteEnvelope(c, http.StatusBadRequest, codeBadJSON, "请求格式不对", nil)
			return
		}
	}
	workspace := strings.TrimSpace(req.WorkspaceID)
	if workspace != "" {
		if _, err := s.store.VisibleWorkspace(c.Request.Context(), workspace, p.TenantID, p.UserID); err != nil {
			WriteEnvelope(c, http.StatusNotFound, codeWorkspaceMissing, "找不到这个项目", nil)
			return
		}
	}
	if s.store.memPorts.Clear == nil {
		InternalError(c, errors.New("memory ports 未装配"))
		return
	}
	items, jobs, err := s.store.memPorts.Clear(c.Request.Context(), p.TenantID, p.UserID, workspace)
	if err != nil {
		if errors.Is(err, ErrMemoryModeUnsupported) {
			WriteEnvelope(c, http.StatusConflict, codeMemoryMode, ErrMemoryModeUnsupported.Error(), nil)
			return
		}
		InternalError(c, err)
		return
	}
	WriteEnvelope(c, http.StatusOK, codeOK, "", ClearMemoryResult{
		ItemsDeleted: items,
		JobsDeleted:  jobs,
	})
}
