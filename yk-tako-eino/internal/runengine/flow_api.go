// flow_api.go — Flow 的 HTTP 面（施工包 §5.3–§5.7）。
//
// 全部新端点使用统一信封 {code,message,data}；读面登录 + 来源会话可见性；
// 写面另要求 tenant role ≥ member（中间件回 403 111203）。不存在/跨租户/不可见/已删除
// 统一 404 120001（不泄露存在性）。POST /api/runs 的 executionMode 也在本文件校验。
package runengine

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
)

// validExecutionMode 判定 /api/runs 的执行方式（施工包 §5.1）：缺省 agent。
func validExecutionMode(mode string) (string, bool) {
	switch mode {
	case "":
		return runModeAgent, true
	case runModeAgent, runModeFlow:
		return mode, true
	}
	return "", false
}

// flowCursorLimit 解析 limit 查询参数（0 = 端点默认）。
func flowCursorLimit(c *gin.Context) int {
	n, err := strconv.Atoi(c.Query("limit"))
	if err != nil || n < 0 {
		return 0
	}
	return n
}

// writeFlowErr 是 Flow 哨兵 → HTTP 字节的统一映射。
func writeFlowErr(c *gin.Context, err error) {
	switch {
	case errors.Is(err, errFlowNotFound):
		writeEnvelope(c, http.StatusNotFound, codeFlowMissing, "找不到这个 Flow", nil)
	case errors.Is(err, errFlowCallNotFound):
		writeEnvelope(c, http.StatusNotFound, codeFlowCallMissing, "找不到这次调用", nil)
	case errors.Is(err, errFlowBadCursor):
		writeEnvelope(c, http.StatusBadRequest, codeFlowBadInput, "Flow 请求不合法", gin.H{"reason": "游标不合法"})
	case errors.Is(err, errFlowCreateUsed):
		writeEnvelope(c, http.StatusConflict, codeFlowCreateKeyUsed, "这个创建键已经用于另一个 Flow", nil)
	case errors.Is(err, errFlowStateConflict):
		writeEnvelope(c, http.StatusConflict, codeFlowStateConflict, "这个 Flow 现在不能执行这个操作", nil)
	case errors.Is(err, errFlowIncidentStale):
		writeEnvelope(c, http.StatusConflict, codeFlowIncidentStale, "这个处理项已经更新，请重新读取后再试", nil)
	case errors.Is(err, ErrWorkspaceNotFound):
		writeEnvelope(c, http.StatusNotFound, codeWorkspaceMissing, "找不到这个项目", nil)
	case errors.Is(err, errFlowRuntimeUnavailable):
		writeEnvelope(c, http.StatusServiceUnavailable, codeFlowRuntimeDown, "Flow 运行环境不可用", nil)
	default:
		internal(c, err)
	}
}

// listWorkspaceFlows GET /api/workspaces/:id/flows?sessionId=&cursor=&limit=
func (s *Server) listWorkspaceFlows(c *gin.Context) {
	p, ok := principalFrom(c)
	if !ok {
		writeEnvelope(c, http.StatusUnauthorized, codeMissingToken, "请先登录", nil)
		return
	}
	rows, next, err := s.store.ListFlows(c.Request.Context(), p, c.Param("id"),
		c.Query("sessionId"), c.Query("cursor"), flowCursorLimit(c))
	if err != nil {
		writeFlowErr(c, err)
		return
	}
	items := make([]flowListItem, 0, len(rows))
	for _, f := range rows {
		counts, cerr := s.store.flowCountsFor(c.Request.Context(), f.ID)
		if cerr != nil {
			internal(c, cerr)
			return
		}
		items = append(items, flowListItem{
			FlowID: f.ID, Goal: f.Goal, Status: flowDerivedStatus(f),
			CurrentPhase: f.CurrentPhase, Counts: counts,
			CreatedAt: f.CreatedAt, UpdatedAt: f.UpdatedAt,
			ResultPath: f.ResultPath, ResultPublishStatus: f.ResultPublishStatus,
		})
	}
	writeEnvelope(c, http.StatusOK, codeOK, "", flowListData{Flows: items, NextCursor: next})
}

// getFlow GET /api/flows/:id
func (s *Server) getFlow(c *gin.Context) {
	p, ok := principalFrom(c)
	if !ok {
		writeEnvelope(c, http.StatusUnauthorized, codeMissingToken, "请先登录", nil)
		return
	}
	detail, err := s.store.GetFlowDetail(c.Request.Context(), p, c.Param("id"))
	if err != nil {
		writeFlowErr(c, err)
		return
	}
	writeEnvelope(c, http.StatusOK, codeOK, "", detail)
}

// getFlowSteps GET /api/flows/:id/steps?cursor=&limit=
func (s *Server) getFlowSteps(c *gin.Context) {
	p, ok := principalFrom(c)
	if !ok {
		writeEnvelope(c, http.StatusUnauthorized, codeMissingToken, "请先登录", nil)
		return
	}
	steps, next, err := s.store.ListFlowSteps(c.Request.Context(), p, c.Param("id"), c.Query("cursor"), flowCursorLimit(c))
	if err != nil {
		writeFlowErr(c, err)
		return
	}
	writeEnvelope(c, http.StatusOK, codeOK, "", flowStepsData{Steps: steps, NextCursor: next})
}

// getFlowHistory GET /api/flows/:id/history?cursor=&limit=
func (s *Server) getFlowHistory(c *gin.Context) {
	p, ok := principalFrom(c)
	if !ok {
		writeEnvelope(c, http.StatusUnauthorized, codeMissingToken, "请先登录", nil)
		return
	}
	events, next, err := s.store.ListFlowHistory(c.Request.Context(), p, c.Param("id"), c.Query("cursor"), flowCursorLimit(c))
	if err != nil {
		writeFlowErr(c, err)
		return
	}
	writeEnvelope(c, http.StatusOK, codeOK, "", flowHistoryData{Events: events, NextCursor: next})
}

// pauseFlow POST /api/flows/:id/pause
func (s *Server) pauseFlow(c *gin.Context) {
	p, ok := principalFrom(c)
	if !ok {
		writeEnvelope(c, http.StatusUnauthorized, codeMissingToken, "请先登录", nil)
		return
	}
	status, changed, err := s.store.PauseFlow(c.Request.Context(), p, c.Param("id"))
	if err != nil {
		writeFlowErr(c, err)
		return
	}
	s.store.PublishEvent(c.Request.Context(), p.TenantID, eventFlowsChanged, c.Param("id"))
	code := http.StatusOK
	if changed {
		code = http.StatusAccepted
	}
	writeEnvelope(c, code, codeOK, "", flowControlData{FlowID: c.Param("id"), Status: status})
}

// republishFlow POST /api/flows/:id/republish（doc/89 §2.4）：blocked → pending，
// 由下一轮 reconcile 领走实际发布；其他状态回 400 120106。权限与 pause/stop 同档
// （member 起，viewer 由中间件回 403 111203）。
func (s *Server) republishFlow(c *gin.Context) {
	p, ok := principalFrom(c)
	if !ok {
		writeEnvelope(c, http.StatusUnauthorized, codeMissingToken, "请先登录", nil)
		return
	}
	status, err := s.store.RepublishFlow(c.Request.Context(), p, c.Param("id"))
	if err != nil {
		if errors.Is(err, errFlowRepublishState) {
			writeEnvelope(c, http.StatusBadRequest, codeFlowRepublishState, "Flow 结果当前状态不可重新发布", nil)
			return
		}
		writeFlowErr(c, err)
		return
	}
	s.store.PublishEvent(c.Request.Context(), p.TenantID, eventFlowsChanged, c.Param("id"))
	writeEnvelope(c, http.StatusOK, codeOK, "", flowRepublishData{FlowID: c.Param("id"), ResultPublishStatus: status})
}

// resumeFlow POST /api/flows/:id/resume
func (s *Server) resumeFlow(c *gin.Context) {
	p, ok := principalFrom(c)
	if !ok {
		writeEnvelope(c, http.StatusUnauthorized, codeMissingToken, "请先登录", nil)
		return
	}
	status, changed, err := s.store.ResumeFlow(c.Request.Context(), p, c.Param("id"))
	if err != nil {
		writeFlowErr(c, err)
		return
	}
	s.store.PublishEvent(c.Request.Context(), p.TenantID, eventFlowsChanged, c.Param("id"))
	s.store.PublishTaskWake(c.Request.Context(), p.TenantID, "flow_resume", c.Param("id"))
	code := http.StatusOK
	if changed {
		code = http.StatusAccepted
	}
	writeEnvelope(c, code, codeOK, "", flowControlData{FlowID: c.Param("id"), Status: status})
}

// stopFlow POST /api/flows/:id/stop
func (s *Server) stopFlow(c *gin.Context) {
	p, ok := principalFrom(c)
	if !ok {
		writeEnvelope(c, http.StatusUnauthorized, codeMissingToken, "请先登录", nil)
		return
	}
	status, changed, err := s.store.StopFlow(c.Request.Context(), p, c.Param("id"))
	if err != nil {
		writeFlowErr(c, err)
		return
	}
	s.store.PublishEvent(c.Request.Context(), p.TenantID, eventFlowsChanged, c.Param("id"))
	if s.flowCtl != nil {
		s.flowCtl.StopRunner(c.Param("id"))
	}
	code := http.StatusOK
	if changed {
		code = http.StatusAccepted
	}
	writeEnvelope(c, code, codeOK, "", flowControlData{FlowID: c.Param("id"), Status: status})
}

// resolveFlowCall POST /api/flows/:id/calls/:callId/resolve —— 处理 outcome_unknown
// （施工包 §5.7）。决定落库后不启动模型：needs_review 全清 → paused；stopped 上保持 stopped。
func (s *Server) resolveFlowCall(c *gin.Context) {
	p, ok := principalFrom(c)
	if !ok {
		writeEnvelope(c, http.StatusUnauthorized, codeMissingToken, "请先登录", nil)
		return
	}
	var req flowResolveRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		writeEnvelope(c, http.StatusBadRequest, codeBadJSON, "请求格式不对", nil)
		return
	}
	if reason := validateResolveRequest(req); reason != "" {
		writeEnvelope(c, http.StatusBadRequest, codeFlowBadInput, "Flow 请求不合法", gin.H{"reason": reason})
		return
	}
	out, err := s.store.ResolveFlowCall(c.Request.Context(), p, c.Param("id"), c.Param("callId"), req,
		s.mediaRoot, s.store)
	if err != nil {
		writeFlowErr(c, err)
		return
	}
	s.store.PublishEvent(c.Request.Context(), p.TenantID, eventFlowsChanged, c.Param("id"))
	writeEnvelope(c, http.StatusOK, codeOK, "", out)
}

// validateResolveRequest 形状校验（施工包 §5.7）：abandon 必须 incidentId=""+evidence=null；
// accept_evidence 必须带 incidentId，证据只认 file / journal_result 两类。
func validateResolveRequest(req flowResolveRequest) string {
	switch req.Decision {
	case "abandon":
		if req.IncidentID != "" {
			return "abandon 放弃整个调用，incidentId 必须为空"
		}
		// evidence:null（JSON 显式 null）与缺字段都是「无证据」；显式对象才是证据。
		if req.Evidence != nil && string(req.Evidence) != "null" {
			return "abandon 不接受证据"
		}
		return ""
	case "accept_evidence":
		if req.IncidentID == "" {
			return "accept_evidence 必须指定 incidentId"
		}
		if req.Evidence == nil {
			return "accept_evidence 必须提交证据"
		}
		// 先宽松读 kind（file/journal_result 各自的字段集再用严格解码收口）。
		var head struct {
			Kind string `json:"kind"`
		}
		if err := json.Unmarshal(req.Evidence, &head); err != nil || head.Kind == "" {
			return "证据形状不合法"
		}
		switch head.Kind {
		case "file":
			var ev flowEvidenceFile
			if err := jsonUnmarshalStrict(req.Evidence, &ev); err != nil {
				return "file 证据形状不合法"
			}
			if ev.Path == "" || !validFlowSHA256(ev.SHA256) {
				return "file 证据需要 path 与 64 位小写 sha256"
			}
			return ""
		case "journal_result":
			var ev flowEvidenceJournal
			if err := jsonUnmarshalStrict(req.Evidence, &ev); err != nil {
				return "journal_result 证据形状不合法"
			}
			if ev.JournalSeq <= 0 {
				return "journal_result 需要 journalSeq"
			}
			return ""
		default:
			return "证据只接受 file 或 journal_result"
		}
	default:
		return "decision 只接受 accept_evidence 或 abandon"
	}
}

// jsonUnmarshalStrict 未知字段拒绝的 JSON 解码（证据不接受自由形状）。
func jsonUnmarshalStrict(raw []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	return dec.Decode(v)
}

// flowHeartbeatDriftForTests 暴露给单测的派生窗口（生产不改）。
var _ = flowUnresponsiveAfter

// flowStatusDeadline 是 pause 端点 202 的辅助说明常量（无运行语义）。
var _ = time.Second

// registerFlowRoutes 把 Flow 端点挂上 RouterFor（server.go 调用）。
func (s *Server) registerFlowRoutes(r *gin.Engine, authn gin.HandlerFunc, member gin.HandlerFunc) {
	r.GET("/api/workspaces/:id/flows", authn, s.listWorkspaceFlows)
	r.GET("/api/flows/:id", authn, s.getFlow)
	r.GET("/api/flows/:id/steps", authn, s.getFlowSteps)
	r.GET("/api/flows/:id/history", authn, s.getFlowHistory)
	r.POST("/api/flows/:id/pause", authn, member, s.pauseFlow)
	r.POST("/api/flows/:id/resume", authn, member, s.resumeFlow)
	r.POST("/api/flows/:id/stop", authn, member, s.stopFlow)
	r.POST("/api/flows/:id/republish", authn, member, s.republishFlow)
	r.POST("/api/flows/:id/calls/:callId/resolve", authn, member, s.resolveFlowCall)
}

// ensureFlowRuntime 对 /flow 创建前预检（施工包 §3：Node / QuickJS / runner / 沙箱任一不可用
// → 503 120105，不能创建后永远停在 queued）。
func (s *Server) ensureFlowRuntime() error {
	if s.flowCtl == nil {
		return errFlowRuntimeUnavailable
	}
	return s.flowCtl.Precheck()
}

// trimFlowText 统一 trim 请求文本字段。
func trimFlowText(s string) string { return strings.TrimSpace(s) }
