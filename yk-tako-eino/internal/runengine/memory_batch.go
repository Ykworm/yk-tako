package runengine

// Batch：评测夹具直写入 memory_items（不跑抽取模型）。
// 对齐 LongMemEval Runner：第一次 remember 抽完 dump → 之后 POST /api/memory/batch 复用。

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/gin-gonic/gin"
)

const memoryBatchMaxItems = 500

// BatchMemoryItem 是夹具里的一条记忆（不带租户／用户；由登录身份写入）。
type BatchMemoryItem struct {
	Content   string  `json:"content"`
	Layer     string  `json:"layer"`
	Scope     string  `json:"scope"`
	Quote     string  `json:"quote"`
	Source    string  `json:"source"`
	State     string  `json:"state"`
	ValidFrom *string `json:"validFrom"`
	ExpiresAt *string `json:"expiresAt"`
	// CreatedAt 可选：夹具复现观测先后时用（RFC3339）；空则用当前 UTC。
	CreatedAt *string `json:"createdAt"`
	// EvidenceAt 可选：**证据时间**（RFC3339）——这条原话被说出的时刻。
	// 空则行上 evidence_at 为 NULL（不拿 created_at 冒充）。
	EvidenceAt *string `json:"evidenceAt"`
}

// BatchMemoryRequest 是 POST /api/memory/batch 的请求体。
type BatchMemoryRequest struct {
	WorkspaceID string            `json:"workspaceId"`
	Items       []BatchMemoryItem `json:"items"`
}

// BatchMemoryResult 是批量写入摘要。
type BatchMemoryResult struct {
	Written  int `json:"written"`
	Rejected int `json:"rejected"`
}

// BatchInsertMemoryItems 把夹具条目写成当前用户可见的 memory_items（不抽、不写 jobs）。
func (s *Store) BatchInsertMemoryItems(ctx context.Context, tenantID, userID, workspace string, items []BatchMemoryItem) (BatchMemoryResult, error) {
	var out BatchMemoryResult
	if s.markdownMode() {
		return out, ErrMemoryModeUnsupported
	}
	if tenantID == "" || userID == "" {
		return out, fmt.Errorf("缺租户或用户")
	}
	if len(items) == 0 {
		return out, fmt.Errorf("items 不能为空")
	}
	if len(items) > memoryBatchMaxItems {
		return out, fmt.Errorf("items 最多 %d 条", memoryBatchMaxItems)
	}

	rows := make([]MemoryItem, 0, len(items))
	now := time.Now().UTC()
	for i, it := range items {
		content := strings.TrimSpace(it.Content)
		if content == "" {
			return out, fmt.Errorf("items[%d].content 不能为空", i)
		}
		if utf8.RuneCountInString(content) > memoryContentCap {
			return out, fmt.Errorf("items[%d].content 过长", i)
		}
		quote := strings.TrimSpace(it.Quote)
		if utf8.RuneCountInString(quote) > memoryQuoteCap {
			return out, fmt.Errorf("items[%d].quote 过长", i)
		}
		layer := strings.TrimSpace(it.Layer)
		if layer == "" {
			layer = MemoryLayerRecall
		}
		if layer != MemoryLayerRecall && layer != MemoryLayerResident {
			return out, fmt.Errorf("items[%d].layer 只支持 recall/resident", i)
		}
		scope := strings.TrimSpace(it.Scope)
		if scope == "" {
			scope = MemoryScopeUser
		}
		if scope != MemoryScopeUser && scope != MemoryScopeWorkspace {
			return out, fmt.Errorf("items[%d].scope 只支持 user/workspace", i)
		}
		source := strings.TrimSpace(it.Source)
		if source == "" {
			source = MemorySourceExtracted
		}
		state := strings.TrimSpace(it.State)
		if state == "" {
			state = MemoryStateActive
		}
		if state != MemoryStateActive && state != MemoryStateSuperseded && state != MemoryStateRemoved && state != MemoryStateArchived {
			return out, fmt.Errorf("items[%d].state 非法", i)
		}
		ws := ""
		if scope == MemoryScopeWorkspace {
			ws = strings.TrimSpace(workspace)
			if ws == "" {
				return out, fmt.Errorf("items[%d] scope=workspace 需要 workspaceId", i)
			}
		}
		created := now
		if it.CreatedAt != nil && strings.TrimSpace(*it.CreatedAt) != "" {
			t, err := time.Parse(time.RFC3339, strings.TrimSpace(*it.CreatedAt))
			if err != nil {
				return out, fmt.Errorf("items[%d].createdAt 必须是 RFC3339", i)
			}
			created = t.UTC()
		}
		row := MemoryItem{
			TenantID:  tenantID,
			UserID:    userID,
			Workspace: ws,
			Layer:     layer,
			Scope:     scope,
			Content:   content,
			Quote:     quote,
			State:     state,
			Source:    source,
			CreatedAt: created,
			UpdatedAt: now,
		}
		if it.ValidFrom != nil && strings.TrimSpace(*it.ValidFrom) != "" {
			t, err := time.Parse(time.RFC3339, strings.TrimSpace(*it.ValidFrom))
			if err != nil {
				return out, fmt.Errorf("items[%d].validFrom 必须是 RFC3339", i)
			}
			tt := t.UTC()
			row.ValidFrom = &tt
		}
		if it.ExpiresAt != nil && strings.TrimSpace(*it.ExpiresAt) != "" {
			t, err := time.Parse(time.RFC3339, strings.TrimSpace(*it.ExpiresAt))
			if err != nil {
				return out, fmt.Errorf("items[%d].expiresAt 必须是 RFC3339", i)
			}
			tt := t.UTC()
			row.ExpiresAt = &tt
		}
		// 证据时间：解析不了就报错（不许静默忽略——静默忽略 = 写进去的行没有证据时间，
		// 召回时前缀日期退到 created_at，模型对着日期判不了新旧）。
		if it.EvidenceAt != nil && strings.TrimSpace(*it.EvidenceAt) != "" {
			t, err := time.Parse(time.RFC3339, strings.TrimSpace(*it.EvidenceAt))
			if err != nil {
				return out, fmt.Errorf("items[%d].evidenceAt 必须是 RFC3339", i)
			}
			tt := t.UTC()
			row.EvidenceAt = &tt
		}
		rows = append(rows, row)
	}

	res, err := s.WriteMemoryItems(ctx, rows)
	if err != nil {
		return out, err
	}
	out.Written = res.Written
	out.Rejected = res.Rejected
	// 向量写入（实验档位开着时才有这一步）：**写完行再算向量**——embedding 是外部 HTTP
	// 调用，不能放在写行的事务里。失败不阻塞写入：该行向量留空，召回时自然被跳过。
	s.writeMemoryVectors(ctx, res.IDs)
	return out, nil
}

// postMemoryBatch = POST /api/memory/batch（信封 code/message/data）。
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
		writeEnvelope(c, http.StatusBadRequest, codeBadJSON, "请求格式不对", nil)
		return
	}
	if len(req.Items) == 0 {
		writeEnvelope(c, http.StatusBadRequest, codeBadInput, "items 不能为空", nil)
		return
	}
	if len(req.Items) > memoryBatchMaxItems {
		writeEnvelope(c, http.StatusBadRequest, codeBadInput, fmt.Sprintf("items 最多 %d 条", memoryBatchMaxItems), nil)
		return
	}
	workspace := strings.TrimSpace(req.WorkspaceID)
	if workspace != "" {
		if _, err := s.store.VisibleWorkspace(c.Request.Context(), workspace, p.TenantID, p.UserID); err != nil {
			writeEnvelope(c, http.StatusNotFound, codeWorkspaceMissing, "找不到这个项目", nil)
			return
		}
	}
	result, err := s.store.BatchInsertMemoryItems(c.Request.Context(), p.TenantID, p.UserID, workspace, req.Items)
	if err != nil {
		msg := err.Error()
		if strings.Contains(msg, "items") || strings.Contains(msg, "缺租户") || strings.Contains(msg, "workspace") {
			writeEnvelope(c, http.StatusBadRequest, codeBadInput, msg, nil)
			return
		}
		if errors.Is(err, ErrMemoryModeUnsupported) {
			writeEnvelope(c, http.StatusConflict, codeMemoryMode, ErrMemoryModeUnsupported.Error(), nil)
			return
		}
		internal(c, err)
		return
	}
	writeEnvelope(c, http.StatusOK, codeOK, "", result)
}
