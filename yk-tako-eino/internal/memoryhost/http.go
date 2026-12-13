package memoryhost

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/gin-gonic/gin"

	"yk-tako-eino/internal/runengine"
)

func (a *API) postMemoryBatch(c *gin.Context) {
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
	var req runengine.BatchMemoryRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		runengine.WriteEnvelope(c, http.StatusBadRequest, runengine.CodeBadJSON, "请求格式不对", nil)
		return
	}
	if len(req.Items) == 0 {
		runengine.WriteEnvelope(c, http.StatusBadRequest, runengine.CodeBadInput, "items 不能为空", nil)
		return
	}
	if len(req.Items) > runengine.MemoryBatchMaxItems {
		runengine.WriteEnvelope(c, http.StatusBadRequest, runengine.CodeBadInput, fmt.Sprintf("items 最多 %d 条", runengine.MemoryBatchMaxItems), nil)
		return
	}
	workspace := strings.TrimSpace(req.WorkspaceID)
	if workspace != "" {
		if err := a.host.VisibleWorkspace(c.Request.Context(), workspace, p.TenantID, p.UserID); err != nil {
			runengine.WriteEnvelope(c, http.StatusNotFound, runengine.CodeWorkspaceMissing, "找不到这个项目", nil)
			return
		}
	}
	ports := a.host.MemoryPorts()
	if ports.Batch == nil {
		runengine.InternalError(c, errors.New("memory ports 未装配"))
		return
	}
	written, rejected, err := ports.Batch(c.Request.Context(), p.TenantID, p.UserID, workspace, req.Items)
	if err != nil {
		msg := err.Error()
		if strings.Contains(msg, "items") || strings.Contains(msg, "缺租户") || strings.Contains(msg, "workspace") {
			runengine.WriteEnvelope(c, http.StatusBadRequest, runengine.CodeBadInput, msg, nil)
			return
		}
		if errors.Is(err, runengine.ErrMemoryModeUnsupported) {
			runengine.WriteEnvelope(c, http.StatusConflict, runengine.CodeMemoryMode, runengine.ErrMemoryModeUnsupported.Error(), nil)
			return
		}
		runengine.InternalError(c, err)
		return
	}
	runengine.WriteEnvelope(c, http.StatusOK, runengine.CodeOK, "", runengine.BatchMemoryResult{Written: written, Rejected: rejected})
}

func (a *API) postMemoryRemember(c *gin.Context) {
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
	var req runengine.RememberRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		runengine.WriteEnvelope(c, http.StatusBadRequest, runengine.CodeBadJSON, "请求格式不对", nil)
		return
	}
	if len(req.Messages) == 0 {
		runengine.WriteEnvelope(c, http.StatusBadRequest, runengine.CodeBadInput, "messages 不能为空", nil)
		return
	}
	for i, m := range req.Messages {
		role := strings.TrimSpace(m.Role)
		if role != "" && role != "user" && role != "assistant" && role != "system" {
			runengine.WriteEnvelope(c, http.StatusBadRequest, runengine.CodeBadInput, fmt.Sprintf("messages[%d].role 只支持 user/assistant/system", i), nil)
			return
		}
		if utf8.RuneCountInString(m.Content) > 8000 {
			runengine.WriteEnvelope(c, http.StatusBadRequest, runengine.CodeBadInput, fmt.Sprintf("messages[%d].content 过长", i), nil)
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
	if strings.TrimSpace(req.ObservedAt) != "" {
		runengine.WriteEnvelope(c, http.StatusBadRequest, runengine.CodeBadInput, "observedAt 已改名为 evidenceAt，请改用 evidenceAt（RFC3339）", nil)
		return
	}
	var evidenceAt time.Time
	if strings.TrimSpace(req.EvidenceAt) != "" {
		t, err := time.Parse(time.RFC3339, strings.TrimSpace(req.EvidenceAt))
		if err != nil {
			runengine.WriteEnvelope(c, http.StatusBadRequest, runengine.CodeBadInput, "evidenceAt 必须是 RFC3339", nil)
			return
		}
		evidenceAt = t.UTC()
	}
	ports := a.host.MemoryPorts()
	if ports.Remember == nil {
		runengine.InternalError(c, errors.New("memory ports 未装配"))
		return
	}
	entries, written, actions, err := ports.Remember(c.Request.Context(), p.TenantID, p.UserID, workspace, req.Messages, evidenceAt)
	if err != nil {
		msg := err.Error()
		if strings.Contains(msg, "messages") || strings.Contains(msg, "缺租户") {
			runengine.WriteEnvelope(c, http.StatusBadRequest, runengine.CodeBadInput, msg, nil)
			return
		}
		if strings.Contains(msg, "抽取模型") || strings.Contains(msg, "没配") || strings.Contains(msg, "解析") {
			runengine.WriteEnvelope(c, http.StatusBadRequest, runengine.CodeModelUnavailable, "租户还没装好模型，无法抽取记忆", nil)
			return
		}
		runengine.InternalError(c, err)
		return
	}
	runengine.WriteEnvelope(c, http.StatusOK, runengine.CodeOK, "", runengine.RememberResult{Entries: entries, ItemsWritten: written, Actions: actions})
}
