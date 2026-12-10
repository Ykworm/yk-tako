package runengine

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/gin-gonic/gin"
)

func (s *Server) postMemoryBatch(c *gin.Context) {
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
	var req BatchMemoryRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		WriteEnvelope(c, http.StatusBadRequest, codeBadJSON, "请求格式不对", nil)
		return
	}
	if len(req.Items) == 0 {
		WriteEnvelope(c, http.StatusBadRequest, codeBadInput, "items 不能为空", nil)
		return
	}
	if len(req.Items) > memoryBatchMaxItems {
		WriteEnvelope(c, http.StatusBadRequest, codeBadInput, fmt.Sprintf("items 最多 %d 条", memoryBatchMaxItems), nil)
		return
	}
	workspace := strings.TrimSpace(req.WorkspaceID)
	if workspace != "" {
		if _, err := s.store.VisibleWorkspace(c.Request.Context(), workspace, p.TenantID, p.UserID); err != nil {
			WriteEnvelope(c, http.StatusNotFound, codeWorkspaceMissing, "找不到这个项目", nil)
			return
		}
	}
	if s.store.memPorts.Batch == nil {
		InternalError(c, errors.New("memory ports 未装配"))
		return
	}
	written, rejected, err := s.store.memPorts.Batch(c.Request.Context(), p.TenantID, p.UserID, workspace, req.Items)
	if err != nil {
		msg := err.Error()
		if strings.Contains(msg, "items") || strings.Contains(msg, "缺租户") || strings.Contains(msg, "workspace") {
			WriteEnvelope(c, http.StatusBadRequest, codeBadInput, msg, nil)
			return
		}
		if errors.Is(err, ErrMemoryModeUnsupported) {
			WriteEnvelope(c, http.StatusConflict, codeMemoryMode, ErrMemoryModeUnsupported.Error(), nil)
			return
		}
		InternalError(c, err)
		return
	}
	WriteEnvelope(c, http.StatusOK, codeOK, "", batchMemoryResult{Written: written, Rejected: rejected})
}

func (s *Server) postMemoryRemember(c *gin.Context) {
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
	var req RememberRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		WriteEnvelope(c, http.StatusBadRequest, codeBadJSON, "请求格式不对", nil)
		return
	}
	if len(req.Messages) == 0 {
		WriteEnvelope(c, http.StatusBadRequest, codeBadInput, "messages 不能为空", nil)
		return
	}
	for i, m := range req.Messages {
		role := strings.TrimSpace(m.Role)
		if role != "" && role != "user" && role != "assistant" && role != "system" {
			WriteEnvelope(c, http.StatusBadRequest, codeBadInput, fmt.Sprintf("messages[%d].role 只支持 user/assistant/system", i), nil)
			return
		}
		if utf8.RuneCountInString(m.Content) > 8000 {
			WriteEnvelope(c, http.StatusBadRequest, codeBadInput, fmt.Sprintf("messages[%d].content 过长", i), nil)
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
	// 旧名 observedAt：明确报错，不静默忽略。
	// （ShouldBindJSON 默认忽略未知字段 → 旧调用方会静默变成「用当前时间」，
	//  写进去的行带着错的证据时间，召回时模型对着日期判不了新旧。报错比写错好。）
	if strings.TrimSpace(req.ObservedAt) != "" {
		WriteEnvelope(c, http.StatusBadRequest, codeBadInput, "observedAt 已改名为 evidenceAt，请改用 evidenceAt（RFC3339）", nil)
		return
	}
	var evidenceAt time.Time
	if strings.TrimSpace(req.EvidenceAt) != "" {
		t, err := time.Parse(time.RFC3339, strings.TrimSpace(req.EvidenceAt))
		if err != nil {
			WriteEnvelope(c, http.StatusBadRequest, codeBadInput, "evidenceAt 必须是 RFC3339", nil)
			return
		}
		evidenceAt = t.UTC()
	}
	if s.store.memPorts.Remember == nil {
		InternalError(c, errors.New("memory ports 未装配"))
		return
	}
	entries, written, actions, err := s.store.memPorts.Remember(c.Request.Context(), p.TenantID, p.UserID, workspace, req.Messages, evidenceAt)
	if err != nil {
		msg := err.Error()
		if strings.Contains(msg, "messages") || strings.Contains(msg, "缺租户") {
			WriteEnvelope(c, http.StatusBadRequest, codeBadInput, msg, nil)
			return
		}
		if strings.Contains(msg, "抽取模型") || strings.Contains(msg, "没配") || strings.Contains(msg, "解析") {
			WriteEnvelope(c, http.StatusBadRequest, codeModelUnavailable, "租户还没装好模型，无法抽取记忆", nil)
			return
		}
		InternalError(c, err)
		return
	}
	WriteEnvelope(c, http.StatusOK, codeOK, "", rememberResult{Entries: entries, ItemsWritten: written, Actions: actions})
}
