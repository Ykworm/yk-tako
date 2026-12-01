package dialogue

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"

	"yk-tako-eino/internal/runengine"
)

// Handlers 持有 HTTP 处理所需依赖（不引用 *runengine.Server / *Store）。
type Handlers struct {
	DS *DialogueStore
	BindRecall       func(*gin.Context) (bool, runengine.DialogueScope)
	RequireUser      func(*gin.Context) bool
	VisibleWorkspace func(ctx context.Context, workspaceID string, sc runengine.DialogueScope) (runengine.Workspace, error)
	SessionInProject func(ctx context.Context, sessionID runengine.SessionID, tenantID, workspaceID string) (bool, error)
	ProjectDirs      func(tenantID, workspaceID string) (container, content, runtime string, ready bool, version int, needsMigration bool, err error)
}

// AttachHTTP 返回 runengine 可注入的五条路由处理函数。
func (h *Handlers) AttachHTTP() runengine.DialogueHTTP {
	if h == nil {
		return runengine.DialogueHTTP{}
	}
	return runengine.DialogueHTTP{
		GetMemoryDialogue:   h.GetMemoryDialogue,
		DevRetrievalQuery:   h.DevDialogueRetrievalQuery,
		DevRetrievalStatus:  h.DevDialogueRetrievalStatus,
		DevRetrievalProject: h.DevDialogueRetrievalProject,
		DevRetrievalChunks:  h.DevDialogueRetrievalChunks,
	}
}

func (h *Handlers) diagnosticWorkspace(c *gin.Context, workspaceID string, sc runengine.DialogueScope) (runengine.Workspace, bool) {
	ws, err := h.VisibleWorkspace(c.Request.Context(), workspaceID, sc)
	if errors.Is(err, runengine.ErrWorkspaceNotFound) {
		writeEnvelope(c, http.StatusNotFound, runengine.CodeWorkspaceMissing, "找不到这个项目", nil)
		return runengine.Workspace{}, false
	}
	if err != nil {
		writeInternal(c, err)
		return runengine.Workspace{}, false
	}
	return ws, true
}

func (h *Handlers) diagnosticProjectSession(c *gin.Context, sessionID, workspaceID string, sc runengine.DialogueScope) bool {
	if sessionID == "" {
		return true
	}
	ok, err := h.SessionInProject(c.Request.Context(), runengine.SessionID(sessionID), sc.TenantID, workspaceID)
	if err != nil {
		writeInternal(c, err)
		return false
	}
	if !ok {
		writeEnvelope(c, http.StatusNotFound, runengine.CodeSessionMissing, "找不到这个会话", nil)
		return false
	}
	return true
}

// GetMemoryDialogue 对应 GET /api/memory/dialogue。
func (h *Handlers) GetMemoryDialogue(c *gin.Context) {
	if ok, _ := h.BindRecall(c); !ok {
		return
	}
	if h.DS == nil {
		writeInternal(c, errors.New("dialogue store 未注入"))
		return
	}
	chunks, err := h.DS.ListDialogueChunks(c.Request.Context(), runengine.RunID(c.Query("runId")))
	if err != nil {
		writeInternal(c, err)
		return
	}
	out := make([]dialogueChunkResponse, 0, len(chunks))
	for _, ch := range chunks {
		out = append(out, dialogueChunkResponse{
			RunID: string(ch.RunID), SessionID: string(ch.SessionID), Runes: ch.Runes,
			Truncated: ch.Truncated, IndexedAt: ch.IndexedAt, Passage: ch.Passage,
		})
	}
	writeEnvelope(c, http.StatusOK, runengine.CodeOK, "", gin.H{"chunks": out})
}

type dialogueChunkResponse struct {
	RunID     string    `json:"runId"`
	SessionID string    `json:"sessionId"`
	Runes     int       `json:"runes"`
	Truncated bool      `json:"truncated"`
	IndexedAt time.Time `json:"indexedAt"`
	Passage   string    `json:"passage"`
}