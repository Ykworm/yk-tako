package runengine

import (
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

func (s *Server) devMemoryItems(c *gin.Context) {
	p, ok := s.requirePrincipal(c)
	if !ok {
		return
	}
	workspaceID := strings.TrimSpace(c.Query("workspaceId"))
	if workspaceID == "" {
		writeEnvelope(c, http.StatusBadRequest, codeBadInput, "workspaceId 不能为空", nil)
		return
	}
	filter := memoryDiagnosticFilter{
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
		writeEnvelope(c, http.StatusBadRequest, codeBadInput, "layer 只能是 resident、recall 或 all", nil)
		return
	}
	if filter.Scope == "" {
		filter.Scope = "all"
	}
	switch filter.Scope {
	case "all", MemoryScopeUser, MemoryScopeWorkspace:
	default:
		writeEnvelope(c, http.StatusBadRequest, codeBadInput, "scope 只能是 user、workspace 或 all", nil)
		return
	}
	if filter.State == "" {
		filter.State = MemoryStateActive
	}
	switch filter.State {
	case MemoryStateActive, MemoryStateSuperseded, MemoryStateRemoved, MemoryStateArchived:
	default:
		writeEnvelope(c, http.StatusBadRequest, codeBadInput, "state 只能是 active、superseded、removed 或 archived", nil)
		return
	}
	limit := devMemoryItemsLimitDefault
	if raw := strings.TrimSpace(c.Query("limit")); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > devMemoryItemsLimitMax {
			writeEnvelope(c, http.StatusBadRequest, codeBadInput, "limit 必须是 1–200 的整数", nil)
			return
		}
		limit = n
	}
	offset := 0
	if raw := strings.TrimSpace(c.Query("offset")); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 0 {
			writeEnvelope(c, http.StatusBadRequest, codeBadInput, "offset 必须是非负整数", nil)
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
	items, total, err := s.store.ListWorkspaceMemoryItems(
		c.Request.Context(), p, ws.ID, filter, limit, offset,
	)
	if err != nil {
		internal(c, err)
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
	writeEnvelope(c, http.StatusOK, codeOK, "", devMemoryItemsData{
		WorkspaceID: ws.ID,
		Mode:        string(MemoryModePipeline),
		Items:       out,
		Total:       total,
	})
}
