package runengine

// 本文件是 hybrid 检索的两个 dev 诊断端点（doc/84 §8.3；施工包 §6.2/§6.3）：
//
//	POST /api/dev/dialogue-retrieval/query   一次完整查询的诊断视图（词法/向量/合并三段）
//	GET  /api/dev/dialogue-retrieval/status  指针、两臂健康、覆盖水位与消费 lag
//
// 仅 -dev 且登录（路由在 server.go 的 dev 块 + authn）。全部 {code,message,data} 信封，
// 失败 data:null；不写底层堆栈、正文、凭据。响应 data 用结构体保键序（gin.H 是 map，
// 字节序会按字典序排，钉不住契约）。
//
// query 的守卫次序：119005（未启用 hybrid）→ 111001（JSON 坏）→ 111002（query 空 /
// limit 非法）→ 114001（项目不可见）→ 执行（臂失败按 119001/119002/119003/119004 映射）。

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
)

// dialogueQueryLimitDefault / Max 是 dev query 的 limit 口径（施工包 §6.2：缺省 10、最大 20）。
const (
	dialogueQueryLimitDefault = 10
	dialogueQueryLimitMax     = 20
)

// dialogueQueryRequest 是 POST query 的请求体。limit 用 RawMessage 自己解析：
// 「limit 非法」按施工包沿用 111002，而不是 gin 绑定失败的 111001。
type dialogueQueryRequest struct {
	Query       string          `json:"query"`
	WorkspaceID string          `json:"workspaceId"`
	SessionID   string          `json:"sessionId,omitempty"`
	Limit       json.RawMessage `json:"limit"`
}

// 响应 data 结构（键序即字节序，契约机器真源按它钉）。
type dialogueQueryData struct {
	Mode    string                    `json:"mode"`
	Binding string                    `json:"binding"`
	Lexical []dialogueQueryArmItem    `json:"lexical"`
	Vector  []dialogueQueryArmItem    `json:"vector"`
	Merged  []dialogueQueryMergedItem `json:"merged"`
}

type dialogueQueryArmItem struct {
	RunID      string     `json:"runId"`
	SessionID  string     `json:"sessionId"`
	Passage    string     `json:"passage"`
	Score      float64    `json:"score"`
	FinishedAt *time.Time `json:"finishedAt"`
	IndexedAt  *time.Time `json:"indexedAt"`
}

type dialogueQueryMergedItem struct {
	RunID      string     `json:"runId"`
	SessionID  string     `json:"sessionId"`
	Passage    string     `json:"passage"`
	RRFScore   float64    `json:"rrfScore"`
	Sources    []string   `json:"sources"`
	FinishedAt *time.Time `json:"finishedAt"`
}

type dialogueChunksRequest struct {
	Query       string `form:"q"`
	WorkspaceID string `form:"workspaceId"`
	SessionID   string `form:"sessionId"`
	Limit       string `form:"limit"`
	Offset      string `form:"offset"`
}

type dialogueChunksData struct {
	Mode    string             `json:"mode"`
	Binding string             `json:"binding"`
	Items   []dialogueChunkHit `json:"items"`
	Total   int64              `json:"total"`
}

type dialogueChunkHit struct {
	RunID      string     `json:"runId"`
	SessionID  string     `json:"sessionId"`
	Passage    string     `json:"passage"`
	Runes      int        `json:"runes"`
	Truncated  bool       `json:"truncated"`
	IndexedAt  *time.Time `json:"indexedAt"`
	FinishedAt *time.Time `json:"finishedAt"`
}

type dialogueProjectData struct {
	WorkspaceID    string `json:"workspaceId"`
	Name           string `json:"name"`
	ContainerDir   string `json:"containerDir"`
	ContentDir     string `json:"contentDir"`
	RuntimeDir     string `json:"runtimeDir"`
	LayoutVersion  int    `json:"layoutVersion"`
	LayoutReady    bool   `json:"layoutReady"`
	NeedsMigration bool   `json:"needsMigration"`
}

// devDialogueRetrievalQuery：一次完整 hybrid 查询的诊断视图。两臂与召回链同口径
// （同脱敏、同归属过滤、同代次过滤、同 RRF），只是把三段候选都摆出来给操作员对质。
func (s *Server) devDialogueRetrievalQuery(c *gin.Context) {
	rt := s.store.dialogueHybrid()
	if rt == nil {
		// 未启用 hybrid：端点没有可诊断的对象。409 119005（关停窗口同样按此答——
		// 这个端点在 hybrid 关闭时不存在「部分可用」形态）。
		writeEnvelope(c, http.StatusConflict, codeDialogueRetrievalOff, ErrDialogueRetrievalOff.Error(), nil)
		return
	}
	if ok, _ := s.memoryContext(c); !ok {
		return
	}
	var req dialogueQueryRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		writeEnvelope(c, http.StatusBadRequest, codeBadJSON, "请求格式不对", nil)
		return
	}
	query := strings.TrimSpace(req.Query)
	if query == "" {
		writeEnvelope(c, http.StatusBadRequest, codeBadInput, "query 不能为空", nil)
		return
	}
	limit, ok := dialogueQueryLimit(req.Limit)
	if !ok {
		writeEnvelope(c, http.StatusBadRequest, codeBadInput, "limit 必须是 1–20 的整数", nil)
		return
	}
	sc := scopeFrom(c.Request.Context())
	ws, ok := diagnosticWorkspace(c, s, strings.TrimSpace(req.WorkspaceID))
	if !ok {
		return
	}
	userID := sc.UserID
	if sc.Scope == "tenant" || c.Query("scope") == "project" {
		userID = ""
	}
	sessionID := strings.TrimSpace(req.SessionID)
	if sessionID != "" {
		ok, err := s.store.ChatSessionInWorkspace(c.Request.Context(), SessionID(sessionID), sc.TenantID, ws.ID)
		if err != nil {
			internal(c, err)
			return
		}
		if !ok {
			writeEnvelope(c, http.StatusNotFound, codeSessionMissing, "找不到这个会话", nil)
			return
		}
	}

	ptr, err := s.store.dialoguePointer(c.Request.Context())
	if err != nil {
		internal(c, err)
		return
	}
	result, err := dialogueHybridSearchArms(c.Request.Context(), rt, ptr, query,
		sc.TenantID, userID, ws.ID, sessionID, limit)
	if err != nil {
		if status, code, msg, ok := dialogueRetrievalHTTPError(err); ok {
			writeEnvelope(c, status, code, msg, nil)
			return
		}
		internal(c, err)
		return
	}

	binding := "ready"
	if !result.Bound {
		binding = "stale"
	}
	data := dialogueQueryData{
		Mode:    DialogueModeHybrid,
		Binding: binding,
		Lexical: make([]dialogueQueryArmItem, 0, len(result.Lexical)),
		Vector:  make([]dialogueQueryArmItem, 0, len(result.Vector)),
		Merged:  make([]dialogueQueryMergedItem, 0, len(result.Fused)),
	}
	for _, h := range result.Lexical {
		data.Lexical = append(data.Lexical, dialogueQueryArmItem{
			RunID: h.RunID, SessionID: h.SessionID, Passage: h.Passage,
			Score: h.Score, FinishedAt: h.FinishedAt, IndexedAt: h.IndexedAt,
		})
	}
	for _, h := range result.Vector {
		data.Vector = append(data.Vector, dialogueQueryArmItem{
			RunID: h.RunID, SessionID: h.SessionID, Passage: h.Passage,
			Score: h.Score, FinishedAt: h.FinishedAt, IndexedAt: h.IndexedAt,
		})
	}
	for _, h := range result.Fused {
		data.Merged = append(data.Merged, dialogueQueryMergedItem{
			RunID: h.RunID, SessionID: h.SessionID, Passage: h.Passage,
			RRFScore: h.RRFScore, Sources: h.Sources, FinishedAt: h.FinishedAt,
		})
	}
	writeEnvelope(c, http.StatusOK, codeOK, "", data)
}

// dialogueQueryLimit 解析 limit：缺省 10；非法（非整数 / ≤0 / >20）回 false（111002）。
func dialogueQueryLimit(raw json.RawMessage) (int, bool) {
	if len(raw) == 0 || string(raw) == "null" {
		return dialogueQueryLimitDefault, true
	}
	var n int
	if err := json.Unmarshal(raw, &n); err != nil {
		return 0, false
	}
	if n < 1 || n > dialogueQueryLimitMax {
		return 0, false
	}
	return n, true
}

func diagnosticWorkspace(c *gin.Context, s *Server, workspaceID string) (Workspace, bool) {
	sc := scopeFrom(c.Request.Context())
	ws, err := s.store.VisibleWorkspace(c.Request.Context(), workspaceID, sc.TenantID, sc.UserID)
	if errors.Is(err, ErrWorkspaceNotFound) {
		writeEnvelope(c, http.StatusNotFound, codeWorkspaceMissing, "找不到这个项目", nil)
		return Workspace{}, false
	}
	if err != nil {
		internal(c, err)
		return Workspace{}, false
	}
	return ws, true
}

func diagnosticProjectSession(c *gin.Context, s *Server, sessionID, workspaceID string) bool {
	if sessionID == "" {
		return true
	}
	sc := scopeFrom(c.Request.Context())
	ok, err := s.store.ChatSessionInWorkspace(c.Request.Context(), SessionID(sessionID), sc.TenantID, workspaceID)
	if err != nil {
		internal(c, err)
		return false
	}
	if !ok {
		writeEnvelope(c, http.StatusNotFound, codeSessionMissing, "找不到这个会话", nil)
		return false
	}
	return true
}

func (s *Server) devDialogueRetrievalProject(c *gin.Context) {
	if _, ok := s.requirePrincipal(c); !ok {
		return
	}
	if ok, _ := s.memoryContext(c); !ok {
		return
	}
	ws, ok := diagnosticWorkspace(c, s, strings.TrimSpace(c.Query("workspaceId")))
	if !ok {
		return
	}
	container, err := projectContainerDir(s.store.workspaceRoot, ws.TenantID, ws.ID)
	if err != nil {
		internal(c, err)
		return
	}
	content, err := projectContentDir(s.store.workspaceRoot, ws.TenantID, ws.ID)
	if err != nil {
		internal(c, err)
		return
	}
	runtime, err := projectRuntimeDir(s.store.workspaceRoot, ws.TenantID, ws.ID)
	if err != nil {
		internal(c, err)
		return
	}
	container, err = filepath.Abs(container)
	if err != nil {
		internal(c, err)
		return
	}
	content, err = filepath.Abs(content)
	if err != nil {
		internal(c, err)
		return
	}
	runtime, err = filepath.Abs(runtime)
	if err != nil {
		internal(c, err)
		return
	}
	ready, err := projectLayoutReady(s.store.workspaceRoot, ws.TenantID, ws.ID)
	if err != nil {
		internal(c, err)
		return
	}
	needsMigration, err := projectLayoutNeedsMigration(s.store.workspaceRoot, ws.TenantID, ws.ID)
	if err != nil {
		internal(c, err)
		return
	}
	version := 0
	if ready {
		layout, err := readProjectLayout(container)
		if err != nil {
			internal(c, err)
			return
		}
		if layout != nil {
			version = layout.FormatVersion
		}
	}
	writeEnvelope(c, http.StatusOK, codeOK, "", dialogueProjectData{
		WorkspaceID: ws.ID, Name: ws.Name, ContainerDir: container,
		ContentDir: content, RuntimeDir: runtime, LayoutVersion: version,
		LayoutReady: ready, NeedsMigration: needsMigration,
	})
}

func (s *Server) devDialogueRetrievalChunks(c *gin.Context) {
	if ok, _ := s.memoryContext(c); !ok {
		return
	}
	var req dialogueChunksRequest
	if err := c.ShouldBindQuery(&req); err != nil {
		writeEnvelope(c, http.StatusBadRequest, codeBadInput, "查询参数不对", nil)
		return
	}
	ws, ok := diagnosticWorkspace(c, s, strings.TrimSpace(req.WorkspaceID))
	if !ok {
		return
	}
	sessionID := strings.TrimSpace(req.SessionID)
	if !diagnosticProjectSession(c, s, sessionID, ws.ID) {
		return
	}
	query := strings.TrimSpace(req.Query)
	limit := dialogueQueryLimitDefault
	if req.Limit != "" {
		n, err := strconv.Atoi(req.Limit)
		if err != nil || n < 1 || n > dialogueQueryLimitMax {
			writeEnvelope(c, http.StatusBadRequest, codeBadInput, "limit 必须是 1–20 的整数", nil)
			return
		}
		limit = n
	}
	offset := 0
	if req.Offset != "" {
		n, err := strconv.Atoi(req.Offset)
		if err != nil || n < 0 {
			writeEnvelope(c, http.StatusBadRequest, codeBadInput, "offset 必须是非负整数", nil)
			return
		}
		offset = n
	}
	items, total, err := s.store.SearchDialogueChunks(c.Request.Context(), ws.TenantID, ws.ID, sessionID, query, limit, offset)
	if err != nil {
		internal(c, err)
		return
	}
	mode := DialogueModePGSearch
	if s.store.dialogueHybrid() != nil {
		mode = DialogueModeHybrid
	}
	writeEnvelope(c, http.StatusOK, codeOK, "", dialogueChunksData{
		Mode: mode, Binding: "ready", Items: items, Total: total,
	})
}

// status 响应 data 结构（键序即字节序）。非 hybrid 只回 mode 与 coverage——
// pointer/lexical/vector 三段缺席（omitempty），不虚构健康状态（施工包 §6.3）。
type dialogueStatusData struct {
	Mode     string                 `json:"mode"`
	Pointer  *dialogueStatusPointer `json:"pointer,omitempty"`
	Lexical  *dialogueStatusLexical `json:"lexical,omitempty"`
	Vector   *dialogueStatusVector  `json:"vector,omitempty"`
	Coverage dialogueStatusCoverage `json:"coverage"`
}

type dialogueStatusPointer struct {
	IndexVersion     int64  `json:"indexVersion"`
	EsIndex          string `json:"esIndex"`
	MilvusCollection string `json:"milvusCollection"`
}

type dialogueStatusLexical struct {
	Kind    string `json:"kind"`
	Index   string `json:"index"`
	Healthy bool   `json:"healthy"`
}

type dialogueStatusVector struct {
	Kind           string `json:"kind"`
	Collection     string `json:"collection"`
	Healthy        bool   `json:"healthy"`
	EmbeddingModel string `json:"embeddingModel"`
	Dimensions     int    `json:"dimensions"`
}

type dialogueStatusCoverage struct {
	Pending         int64      `json:"pending"`
	Running         int64      `json:"running"`
	Retry           int64      `json:"retry"`
	Failed          int64      `json:"failed"`
	OldestPendingAt *time.Time `json:"oldestPendingAt"`
	ConsumerLag     int64      `json:"consumerLag"`
}

// devDialogueRetrievalStatus：指针 + 两臂健康 + 覆盖水位与消费 lag。
func (s *Server) devDialogueRetrievalStatus(c *gin.Context) {
	if _, ok := s.requirePrincipal(c); !ok {
		return
	}
	ctx := c.Request.Context()
	coverage, err := s.store.DialogueCoverage(ctx)
	if err != nil {
		internal(c, err)
		return
	}
	data := dialogueStatusData{
		Mode: DialogueModePGSearch,
		Coverage: dialogueStatusCoverage{
			Pending:         coverage.Pending,
			Running:         coverage.Running,
			Retry:           coverage.Retry,
			Failed:          coverage.Failed,
			OldestPendingAt: coverage.OldestPendingAt,
			ConsumerLag:     dialogueStatusLag(ctx, s.store.dialogueHybrid()),
		},
	}
	if rt := s.store.dialogueHybrid(); rt != nil {
		data.Mode = DialogueModeHybrid
		ptr, err := s.store.dialoguePointer(ctx)
		if err != nil {
			internal(c, err)
			return
		}
		data.Pointer = &dialogueStatusPointer{
			IndexVersion:     ptr.IndexVersion,
			EsIndex:          ptr.EsIndex,
			MilvusCollection: ptr.MilvusCollection,
		}
		// 健康探测限 8s：诊断端点不该被半死的外部依赖拖满整个客户端超时。
		probeCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
		defer cancel()
		lexErr, vecErr := rt.es.Healthy(probeCtx), rt.mil.Healthy(probeCtx)
		data.Lexical = &dialogueStatusLexical{Kind: "elasticsearch", Index: rt.esIndex, Healthy: lexErr == nil}
		data.Vector = &dialogueStatusVector{
			Kind:           "milvus",
			Collection:     rt.milColl,
			Healthy:        vecErr == nil,
			EmbeddingModel: rt.cfg.Embedding.Model,
			Dimensions:     rt.mil.Dim(),
		}
		if lexErr != nil || vecErr != nil {
			// 探测失败只压低 healthy 布尔值；分类与原因进日志（不含凭据与正文）。
			log.Printf("dialogue status: 健康探测 lexical=%v vector=%v", lexErr, vecErr)
		}
	}
	writeEnvelope(c, http.StatusOK, codeOK, "", data)
}

// dialogueStatusLag 汇总两个消费者组的积压（词法 + 向量）。任一臂查不动 → -1
// （「未知」），操作员从日志看原因，端点不虚构一个 0。
func dialogueStatusLag(ctx context.Context, rt *dialogueHybridRuntime) int64 {
	if rt == nil {
		return 0
	}
	esLag, esErr := dialogueQueueLag(ctx, rt.esQ)
	vecLag, vecErr := dialogueQueueLag(ctx, rt.vecQ)
	if esErr != nil || vecErr != nil {
		log.Printf("dialogue status: 消费 lag 查询失败 es=%v vector=%v", esErr, vecErr)
		return -1
	}
	return esLag + vecLag
}
