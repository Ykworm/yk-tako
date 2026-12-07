package runengine

// Remember：把一段对话 messages 同步抽进 memory_items（对齐 Mem0 add 测法）。
//
// 不登记 memory_jobs、不写 runlog、不跑 Agent。复用抽取三段（抽取模型输出 → 筛相关 → 裁决）
// 与写库治理；用进程内 synthetic job 只携带 tenant/user/workspace，不落 jobs 表。

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/gin-gonic/gin"
	"github.com/oklog/ulid/v2"
	"gorm.io/gorm"
)

// MemoryJobKindRemember 仅用于进程内 synthetic job（不入库、不对账）。
const MemoryJobKindRemember = "remember"

// RememberMessage 是 Remember 请求里的一轮对话。
type RememberMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

// RememberRequest 是 POST /api/memory/remember 的请求体。
type RememberRequest struct {
	WorkspaceID string            `json:"workspaceId"`
	Messages    []RememberMessage `json:"messages"`
	// EvidenceAt 是**证据时间**（RFC3339）：这段对话**被说出**的时刻。
	// 可空：空则不落证据时间（行上 evidence_at 为 NULL），抽取输入改印【当前时间】。
	EvidenceAt string `json:"evidenceAt"`
	// ObservedAt 是**旧名**（已改名为 evidenceAt）。这里仍然解析它，只是为了回一条明确的
	// 400：ShouldBindJSON 默认忽略未知字段 → 旧调用方会静默变成「用当前时间」，
	// 那比报错更坏（写进去的行带着错的证据时间，召回时模型对着日期判不了新旧）。
	ObservedAt string `json:"observedAt"`
}

// RememberResult 是同步抽取的结果摘要。
type RememberResult struct {
	Entries      int `json:"entries"`
	ItemsWritten int `json:"itemsWritten"`
	Actions      int `json:"actions"`
}

// renderRememberInput 把 messages 收成抽取器吃的对话文本（带时间锚点）。
//
// **锚点只有一个**：有证据时间（这段对话被说出的时刻）就印【观测时间】，
// 没有才印墙钟【当前时间】。两个时间摆在一起，模型一定用错一个
//（把「什么时候说的」当成「什么时候写的」，相对日期就整体错位）。
func renderRememberInput(messages []RememberMessage, evidenceAt time.Time) string {
	var b strings.Builder
	if evidenceAt.IsZero() {
		b.WriteString(memoryNowLine())
	} else {
		b.WriteString("【观测时间（UTC）】")
		b.WriteString(evidenceAt.UTC().Format(time.RFC3339))
		b.WriteString("\n")
	}
	for _, m := range messages {
		role := strings.TrimSpace(m.Role)
		content := strings.TrimSpace(m.Content)
		if content == "" {
			continue
		}
		switch role {
		case "assistant":
			b.WriteString("助手：")
		case "system":
			b.WriteString("系统：")
		default:
			b.WriteString("用户：")
		}
		b.WriteString(clipMemoryText(content, memoryContentCap))
		b.WriteString("\n")
	}
	return clipMemoryText(b.String(), memoryExtractInputCap)
}

// processRemember 同步跑抽取三段并写库（无 MemoryJob 行、无 runlog）。
//
// evidenceAt 是**证据时间**（这段对话被说出的时刻）：零值 = 调用方没给 →
// 抽取输入改印墙钟，落库时行上 evidence_at 留 NULL（**不拿墙钟冒充证据时间**）。
func (e *memoryExtractor) processRemember(ctx context.Context, tenantID, userID, workspace string, messages []RememberMessage, evidenceAt time.Time) (RememberResult, error) {
	var out RememberResult
	if e == nil || e.store == nil {
		return out, errors.New("抽取器未装配")
	}
	if tenantID == "" || userID == "" {
		return out, errors.New("缺租户或用户")
	}
	if len(messages) == 0 {
		return out, errors.New("messages 不能为空")
	}
	hasContent := false
	for _, m := range messages {
		if strings.TrimSpace(m.Content) != "" {
			hasContent = true
			break
		}
	}
	if !hasContent {
		return out, errors.New("messages 没有有效正文")
	}

	job := &MemoryJob{
		ID:         "remember_" + strings.ToLower(ulid.Make().String()),
		Kind:       MemoryJobKindRemember,
		TenantID:   tenantID,
		UserID:     userID,
		Workspace:  workspace,
		Status:     MemoryJobStatusRunning,
		ClaimEpoch: 1,
	}
	// 证据时间带在 job 上（瞬态）：落行时写进 memory_items.evidence_at。
	if !evidenceAt.IsZero() {
		at := evidenceAt.UTC()
		job.EvidenceAt = &at
	}

	m, err := e.memoryModel(ctx, job)
	if err != nil {
		return out, err
	}
	input := renderRememberInput(messages, evidenceAt)
	entries, err := e.extractEntries(ctx, m, job, input)
	if err != nil {
		return out, err
	}
	out.Entries = len(entries)
	if len(entries) == 0 {
		return out, nil
	}

	candidates, err := e.loadCandidates(ctx, job)
	if err != nil {
		return out, err
	}
	relevant, _, _, _, err := e.screenCandidates(ctx, m, job, entries, candidates)
	if err != nil {
		return out, err
	}
	byIndex := make(map[int]memoryExtractCandidate, len(candidates))
	for _, c := range candidates {
		byIndex[c.Index] = c
	}
	relevantCands := make([]memoryExtractCandidate, 0, len(relevant))
	for _, i := range relevant {
		if c, ok := byIndex[i]; ok {
			relevantCands = append(relevantCands, c)
		}
	}
	actions, err := e.finalActions(ctx, m, job, entries, relevantCands)
	if err != nil {
		return out, err
	}
	out.Actions = len(actions)
	written, err := e.applyRememberActions(ctx, job, candidates, actions)
	if err != nil {
		return out, err
	}
	out.ItemsWritten = written
	return out, nil
}

// applyRememberActions 与 applyActions 同款写库治理，但不碰 memory_jobs（无认领、无批次行）。
func (e *memoryExtractor) applyRememberActions(ctx context.Context, job *MemoryJob, candidates []memoryExtractCandidate, actions []memoryAction) (int, error) {
	byIndex := make(map[int]memoryExtractCandidate, len(candidates))
	for _, c := range candidates {
		byIndex[c.Index] = c
	}
	if actions == nil {
		actions = []memoryAction{}
	}
	written := 0
	err := e.store.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if len(actions) > memoryMaxActions {
			return fmt.Errorf("最终动作 %d 条，超过上限 %d 条", len(actions), memoryMaxActions)
		}
		ws := job.Workspace
		if ws == "" {
			ws = "remember:" + job.UserID
		}
		if err := tx.Exec(`SELECT pg_advisory_xact_lock(hashtextextended('memory:' || ?, 0))`, ws).Error; err != nil {
			return err
		}
		now := time.Now()
		for _, a := range actions {
			switch a.Op {
			case memoryOpCoveredByResident:
				continue
			case memoryOpInsert:
				id, err := e.insertAction(ctx, tx, job, a, now)
				if err != nil {
					return err
				}
				if id != "" {
					written++
				}
			case memoryOpReplace:
				n, err := e.replaceAction(ctx, tx, job, a, byIndex, now)
				if err != nil {
					return err
				}
				written += n
			case memoryOpMerge:
				n, err := e.mergeAction(ctx, tx, job, a, byIndex, now)
				if err != nil {
					return err
				}
				written += n
			case memoryOpConflict:
				if err := e.conflictAction(tx, a, byIndex, now); err != nil {
					return err
				}
			case memoryOpSupersedeByResident:
				if err := e.supersedeByResidentAction(tx, a, byIndex, now); err != nil {
					return err
				}
			case memoryOpRemove:
				n, err := e.removeAction(tx, job, a, byIndex, now)
				if err != nil {
					return err
				}
				written += n
			}
		}
		return e.checkResidentBudget(ctx, tx, job)
	})
	if err != nil {
		return 0, err
	}
	return written, nil
}

// postMemoryRemember = POST /api/memory/remember（信封 code/message/data）。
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
		writeEnvelope(c, http.StatusBadRequest, codeBadJSON, "请求格式不对", nil)
		return
	}
	if len(req.Messages) == 0 {
		writeEnvelope(c, http.StatusBadRequest, codeBadInput, "messages 不能为空", nil)
		return
	}
	for i, m := range req.Messages {
		role := strings.TrimSpace(m.Role)
		if role != "" && role != "user" && role != "assistant" && role != "system" {
			writeEnvelope(c, http.StatusBadRequest, codeBadInput, fmt.Sprintf("messages[%d].role 只支持 user/assistant/system", i), nil)
			return
		}
		if utf8.RuneCountInString(m.Content) > 8000 {
			writeEnvelope(c, http.StatusBadRequest, codeBadInput, fmt.Sprintf("messages[%d].content 过长", i), nil)
			return
		}
	}
	workspace := strings.TrimSpace(req.WorkspaceID)
	if workspace != "" {
		if _, err := s.store.VisibleWorkspace(c.Request.Context(), workspace, p.TenantID, p.UserID); err != nil {
			writeEnvelope(c, http.StatusNotFound, codeWorkspaceMissing, "找不到这个项目", nil)
			return
		}
	}
	// 旧名 observedAt：明确报错，不静默忽略。
	// （ShouldBindJSON 默认忽略未知字段 → 旧调用方会静默变成「用当前时间」，
	//  写进去的行带着错的证据时间，召回时模型对着日期判不了新旧。报错比写错好。）
	if strings.TrimSpace(req.ObservedAt) != "" {
		writeEnvelope(c, http.StatusBadRequest, codeBadInput, "observedAt 已改名为 evidenceAt，请改用 evidenceAt（RFC3339）", nil)
		return
	}
	var evidenceAt time.Time
	if strings.TrimSpace(req.EvidenceAt) != "" {
		t, err := time.Parse(time.RFC3339, strings.TrimSpace(req.EvidenceAt))
		if err != nil {
			writeEnvelope(c, http.StatusBadRequest, codeBadInput, "evidenceAt 必须是 RFC3339", nil)
			return
		}
		evidenceAt = t.UTC()
	}

	ext := newMemoryExtractor(s.store, nil, nil)
	result, err := ext.processRemember(c.Request.Context(), p.TenantID, p.UserID, workspace, req.Messages, evidenceAt)
	if err != nil {
		msg := err.Error()
		if strings.Contains(msg, "messages") || strings.Contains(msg, "缺租户") {
			writeEnvelope(c, http.StatusBadRequest, codeBadInput, msg, nil)
			return
		}
		if strings.Contains(msg, "抽取模型") || strings.Contains(msg, "没配") || strings.Contains(msg, "解析") {
			writeEnvelope(c, http.StatusBadRequest, codeModelUnavailable, "租户还没装好模型，无法抽取记忆", nil)
			return
		}
		internal(c, err)
		return
	}
	writeEnvelope(c, http.StatusOK, codeOK, "", result)
}
