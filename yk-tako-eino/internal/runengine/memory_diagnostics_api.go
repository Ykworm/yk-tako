package runengine

import (
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
)

const (
	devMemoryItemsLimitDefault = 10
	devMemoryItemsLimitMax     = 200
)

type devMemoryItemsData struct {
	WorkspaceID string                  `json:"workspaceId"`
	Mode        string                  `json:"mode"`
	Items       []devMemoryItemResponse `json:"items"`
	Total       int64                   `json:"total"`
}

type devMemoryItemResponse struct {
	ID              string     `json:"id"`
	Layer           string     `json:"layer"`
	Scope           string     `json:"scope"`
	State           string     `json:"state"`
	Workspace       string     `json:"workspace"`
	Content         string     `json:"content"`
	Quote           string     `json:"quote"`
	Source          string     `json:"source"`
	SourceSessionID SessionID  `json:"sourceSessionId"`
	SourceRunID     RunID      `json:"sourceRunId"`
	SourceSeq       int64      `json:"sourceSeq"`
	SupersededBy    *string    `json:"supersededBy"`
	ConflictWith    *string    `json:"conflictWith"`
	ValidFrom       *time.Time `json:"validFrom"`
	ExpiresAt       *time.Time `json:"expiresAt"`
	CreatedAt       time.Time  `json:"createdAt"`
	UpdatedAt       time.Time  `json:"updatedAt"`
	LeftActiveAt    *time.Time `json:"leftActiveAt"`
	RemovedAt       *time.Time `json:"removedAt"`
}

// devMemoryItemsDeleteData 是批量删除的响应体；键序固定 deleted → skipped。
type devMemoryItemsDeleteData struct {
	Deleted []string              `json:"deleted"`
	Skipped []devMemoryDeleteSkip `json:"skipped"`
}

// devMemoryDeleteSkip 是「这条没删」的逐条说明：id → reason（not_found | not_active）。
type devMemoryDeleteSkip struct {
	ID     string `json:"id"`
	Reason string `json:"reason"`
}

func (s *Server) devMemoryItems(c *gin.Context) {
	p, ok := s.requirePrincipal(c)
	if !ok {
		return
	}
	workspaceID := strings.TrimSpace(c.Query("workspaceId"))
	if workspaceID == "" {
		WriteEnvelope(c, http.StatusBadRequest, codeBadInput, "workspaceId 不能为空", nil)
		return
	}
	filter := MemoryDiagFilter{
		Layer: strings.TrimSpace(c.Query("layer")),
		Scope: strings.TrimSpace(c.Query("scope")),
		State: strings.TrimSpace(c.Query("state")),
	}
	if filter.Layer == "" {
		filter.Layer = "all"
	}
	switch filter.Layer {
	case "all", MemoryLayerResident, MemoryLayerRecall:
	default:
		WriteEnvelope(c, http.StatusBadRequest, codeBadInput, "layer 只能是 resident、recall 或 all", nil)
		return
	}
	if filter.Scope == "" {
		filter.Scope = "all"
	}
	switch filter.Scope {
	case "all", MemoryScopeUser, MemoryScopeWorkspace:
	default:
		WriteEnvelope(c, http.StatusBadRequest, codeBadInput, "scope 只能是 user、workspace 或 all", nil)
		return
	}
	if filter.State == "" {
		filter.State = MemoryStateActive
	}
	switch filter.State {
	case MemoryStateActive, MemoryStateSuperseded, MemoryStateRemoved, MemoryStateArchived:
	default:
		WriteEnvelope(c, http.StatusBadRequest, codeBadInput, "state 只能是 active、superseded、removed 或 archived", nil)
		return
	}
	limit := devMemoryItemsLimitDefault
	if raw := strings.TrimSpace(c.Query("limit")); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > devMemoryItemsLimitMax {
			WriteEnvelope(c, http.StatusBadRequest, codeBadInput, "limit 必须是 1–200 的整数", nil)
			return
		}
		limit = n
	}
	offset := 0
	if raw := strings.TrimSpace(c.Query("offset")); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 0 {
			WriteEnvelope(c, http.StatusBadRequest, codeBadInput, "offset 必须是非负整数", nil)
			return
		}
		offset = n
	}
	sc := dataScope{TenantID: p.TenantID, UserID: p.UserID, Scope: "user"}
	c.Request = c.Request.WithContext(withScope(c.Request.Context(), sc))
	ws, ok := diagnosticWorkspace(c, s, workspaceID)
	if !ok {
		return
	}
	if !s.memoryPipelineOnly(c) {
		return
	}
	if s.store.memPorts.ListDiag == nil {
		InternalError(c, errors.New("memory ports 未装配"))
		return
	}
	items, total, err := s.store.memPorts.ListDiag(
		c.Request.Context(), p.TenantID, p.UserID, ws.ID, filter, limit, offset,
	)
	if err != nil {
		InternalError(c, err)
		return
	}
	out := make([]devMemoryItemResponse, 0, len(items))
	for _, item := range items {
		out = append(out, devMemoryItemResponse{
			ID: item.ID, Layer: item.Layer, Scope: item.Scope, State: item.State,
			Workspace: item.Workspace, Content: item.Content, Quote: item.Quote,
			Source: item.Source, SourceSessionID: item.SourceSessionID,
			SourceRunID: item.SourceRunID, SourceSeq: item.SourceSeq,
			SupersededBy: item.SupersededBy, ConflictWith: item.ConflictWith,
			ValidFrom: item.ValidFrom, ExpiresAt: item.ExpiresAt,
			CreatedAt: item.CreatedAt, UpdatedAt: item.UpdatedAt,
			LeftActiveAt: item.LeftActiveAt, RemovedAt: item.RemovedAt,
		})
	}
	WriteEnvelope(c, http.StatusOK, codeOK, "", devMemoryItemsData{
		WorkspaceID: ws.ID,
		Mode:        string(MemoryModePipeline),
		Items:       out,
		Total:       total,
	})
}

// devMemoryItemsDelete 是 Memory items 页签的多选删除口（doc/102 §4.1；2026-12-03 用户两次拍定：
// 「删除所选要做真的 remove」＝物理删行，「所有状态的都可以删除」＝可见即删，不分状态）。
//
// 顺序照 devMemoryItems：身份 → 解析 body → 参数校验 → 项目可见性（404）→ 模式（409）→
// store 批量物理删除（可见即删，skip 只剩 not_found）→ 200。
func (s *Server) devMemoryItemsDelete(c *gin.Context) {
	p, ok := s.requirePrincipal(c)
	if !ok {
		return
	}
	var req struct {
		WorkspaceID string   `json:"workspaceId"`
		IDs         []string `json:"ids"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		WriteEnvelope(c, http.StatusBadRequest, codeBadJSON, "请求格式不对", nil)
		return
	}
	workspaceID := strings.TrimSpace(req.WorkspaceID)
	if workspaceID == "" {
		WriteEnvelope(c, http.StatusBadRequest, codeBadInput, "workspaceId 不能为空", nil)
		return
	}
	ids := make([]string, 0, len(req.IDs))
	for _, id := range req.IDs {
		if trimmed := strings.TrimSpace(id); trimmed != "" {
			ids = append(ids, trimmed)
		}
	}
	if len(ids) == 0 {
		WriteEnvelope(c, http.StatusBadRequest, codeBadInput, "ids 不能为空", nil)
		return
	}
	if len(ids) > devMemoryItemsLimitMax {
		WriteEnvelope(c, http.StatusBadRequest, codeBadInput, "ids 一次最多 200 条", nil)
		return
	}
	sc := dataScope{TenantID: p.TenantID, UserID: p.UserID, Scope: "user"}
	c.Request = c.Request.WithContext(withScope(c.Request.Context(), sc))
	ws, ok := diagnosticWorkspace(c, s, workspaceID)
	if !ok {
		return
	}
	if !s.memoryPipelineOnly(c) {
		return
	}
	if s.store.memPorts.DeleteDiag == nil {
		InternalError(c, errors.New("memory ports 未装配"))
		return
	}
	deleted, skipped, err := s.store.memPorts.DeleteDiag(c.Request.Context(), p.TenantID, p.UserID, ws.ID, ids)
	if err != nil {
		InternalError(c, err)
		return
	}
	out := make([]devMemoryDeleteSkip, 0, len(skipped))
	for _, skip := range skipped {
		out = append(out, devMemoryDeleteSkip{ID: skip.ID, Reason: skip.Reason})
	}
	WriteEnvelope(c, http.StatusOK, codeOK, "", devMemoryItemsDeleteData{
		Deleted: deleted,
		Skipped: out,
	})
}
