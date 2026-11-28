package runengine

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"
)

const eventFlowNotificationsChanged = FlowEventStreamNotificationsChanged

var (
	errFlowNotificationMissing = errors.New("flow notification missing")
	errFlowNotificationState   = errors.New("flow notification state conflict")
)

func validExecutionMode(mode string) (string, bool) {
	switch mode {
	case "", runModeAgent, runModeFlow:
		if mode == "" {
			return runModeAgent, true
		}
		return mode, true
	default:
		return "", false
	}
}

func flowCursorLimit(c *gin.Context) int {
	n, err := strconv.Atoi(c.Query("limit"))
	if err != nil || n <= 0 {
		return 50
	}
	if n > 200 {
		return 200
	}
	return n
}

func writeFlowErr(c *gin.Context, err error) {
	switch {
	case errors.Is(err, ErrFlowV2NotFound), errors.Is(err, errFlowNotFound), errors.Is(err, errFlowNotificationMissing):
		writeEnvelope(c, http.StatusNotFound, 120001, "找不到这个 Flow", nil)
	case errors.Is(err, ErrFlowV2CursorInvalid), errors.Is(err, errFlowBadCursor):
		writeEnvelope(c, http.StatusBadRequest, 120101, "Flow 请求不合法", gin.H{"reason": "游标不合法"})
	case errors.Is(err, errFlowCreateUsed):
		writeEnvelope(c, http.StatusConflict, 120102, "这个创建键已经用于另一个 Flow", nil)
	case errors.Is(err, ErrFlowV2StateConflict), errors.Is(err, errFlowStateConflict), errors.Is(err, errFlowRepublishState):
		writeEnvelope(c, http.StatusConflict, 120103, "这个 Flow 现在不能执行这个操作", nil)
	case errors.Is(err, ErrFlowV2Busy):
		writeEnvelope(c, http.StatusConflict, 120103, "这个 Flow 所在项目正在处理另一项发布或删除，请稍后重试", nil)
	case errors.Is(err, ErrFlowV2Quota), errors.Is(err, ErrFlowV2ProcessLimit):
		writeEnvelope(c, http.StatusTooManyRequests, 120107, "这个 Flow 已达到运行或资源上限", nil)
	case errors.Is(err, ErrFlowV2LeaseConflict), errors.Is(err, ErrFlowV2Clearance):
		writeEnvelope(c, http.StatusConflict, 120103, "这条 Flow 的执行现场尚未收口", nil)
	case errors.Is(err, errFlowRuntimeUnavailable):
		writeEnvelope(c, http.StatusServiceUnavailable, 120105, "Flow 运行环境不可用", nil)
	case errors.Is(err, ErrWorkspaceNotFound):
		writeEnvelope(c, http.StatusNotFound, codeWorkspaceMissing, "找不到这个项目", nil)
	default:
		internal(c, err)
	}
}

func (s *Server) listWorkspaceFlows(c *gin.Context) {
	p, ok := principalFrom(c)
	if !ok {
		writeEnvelope(c, http.StatusUnauthorized, codeMissingToken, "请先登录", nil)
		return
	}
	visible, err := s.store.VisibleWorkspace(c.Request.Context(), c.Param("id"), p.TenantID, p.UserID)
	if err != nil {
		writeFlowErr(c, err)
		return
	}
	out, err := s.store.ListFlowsV2(c.Request.Context(), FlowV2ListQuery{
		TenantID: p.TenantID, UserID: p.UserID, WorkspaceID: visible.ID, SessionID: c.Query("sessionId"),
		Status: c.Query("status"), Cursor: c.Query("cursor"), Limit: flowCursorLimit(c),
	})
	if err != nil {
		writeFlowErr(c, err)
		return
	}
	writeEnvelope(c, http.StatusOK, 0, "", out)
}

func (s *Server) getFlow(c *gin.Context) {
	p, ok := principalFrom(c)
	if !ok {
		writeEnvelope(c, http.StatusUnauthorized, codeMissingToken, "请先登录", nil)
		return
	}
	out, err := s.store.GetFlowDetailV2(c.Request.Context(), p, c.Param("id"))
	if err != nil {
		writeFlowErr(c, err)
		return
	}
	writeEnvelope(c, http.StatusOK, 0, "", out)
}

func (s *Server) getFlowHistory(c *gin.Context) {
	p, ok := principalFrom(c)
	if !ok {
		writeEnvelope(c, http.StatusUnauthorized, codeMissingToken, "请先登录", nil)
		return
	}
	out, err := s.store.ListFlowHistoryV2(c.Request.Context(), p, c.Param("id"), FlowV2HistoryQuery{
		Cursor: c.Query("cursor"), Limit: flowCursorLimit(c),
	})
	if err != nil {
		writeFlowErr(c, err)
		return
	}
	writeEnvelope(c, http.StatusOK, 0, "", out)
}

func (s *Server) flowOperationRetired(c *gin.Context) {
	writeEnvelope(c, http.StatusGone, 120204, "这个 Flow 操作已下线", nil)
}

func (s *Server) stopFlow(c *gin.Context) {
	out, err := s.store.StopFlowV2(c.Request.Context(), principalMust(c), c.Param("id"))
	if err != nil {
		writeFlowErr(c, err)
		return
	}
	s.publishFlowMutation(c.Request.Context(), principalMust(c).TenantID, out.FlowID)
	status := http.StatusOK
	if out.Status == FlowStatusStopping && out.acceptedNow {
		status = http.StatusAccepted
	}
	writeEnvelope(c, status, 0, "", out)
}

func (s *Server) abandonFlow(c *gin.Context) {
	out, err := s.store.AbandonFlowV2(c.Request.Context(), principalMust(c), c.Param("id"))
	if err != nil {
		writeFlowErr(c, err)
		return
	}
	s.publishFlowMutation(c.Request.Context(), principalMust(c).TenantID, out.FlowID)
	writeEnvelope(c, http.StatusAccepted, 0, "", out)
}

func (s *Server) republishFlow(c *gin.Context) {
	p := principalMust(c)
	out, err := s.store.RepublishFlowWithPublicationLock(c.Request.Context(), p, c.Param("id"))
	if err != nil {
		if errors.Is(err, errFlowRepublishState) {
			writeEnvelope(c, http.StatusBadRequest, 120106, "Flow 结果当前状态不可重新发布", nil)
			return
		}
		writeFlowErr(c, err)
		return
	}
	s.publishFlowMutation(c.Request.Context(), p.TenantID, c.Param("id"))
	writeEnvelope(c, http.StatusOK, 0, "", FlowRepublishData{FlowID: c.Param("id"), ResultPublishStatus: out})
}

func (s *Server) publishFlowMutation(ctx context.Context, tenantID, flowID string) {
	s.store.PublishEvent(ctx, tenantID, FlowEventStreamFlowsChanged, flowID)
	s.store.PublishEvent(ctx, tenantID, FlowEventStreamNotificationsChanged, flowID)
}

func principalMust(c *gin.Context) principal {
	p, _ := principalFrom(c)
	return p
}

func (s *Server) listFlowNotifications(c *gin.Context) {
	p, ok := principalFrom(c)
	if !ok {
		writeEnvelope(c, http.StatusUnauthorized, codeMissingToken, "请先登录", nil)
		return
	}
	out, err := s.store.ListFlowNotificationsV2(c.Request.Context(), FlowV2NotificationQuery{
		TenantID: p.TenantID, UserID: p.UserID, Cursor: c.Query("cursor"), Limit: flowCursorLimit(c),
	})
	if err != nil {
		writeFlowErr(c, err)
		return
	}
	writeEnvelope(c, http.StatusOK, 0, "", out)
}

func (s *Server) dismissFlowNotification(c *gin.Context) {
	p, ok := principalFrom(c)
	if !ok {
		writeEnvelope(c, http.StatusUnauthorized, codeMissingToken, "请先登录", nil)
		return
	}
	out, err := s.store.DismissFlowNotificationV2(c.Request.Context(), p, c.Param("id"))
	if err != nil {
		switch {
		case errors.Is(err, ErrFlowV2NotFound):
			writeEnvelope(c, http.StatusNotFound, 120201, "找不到这条 Flow 通知", nil)
		case errors.Is(err, ErrFlowV2StateConflict):
			writeEnvelope(c, http.StatusConflict, 120202, "这条 Flow 通知当前状态不能这样处理", nil)
		default:
			writeFlowErr(c, err)
		}
		return
	}
	s.publishFlowMutation(c.Request.Context(), p.TenantID, out.FlowID)
	writeEnvelope(c, http.StatusOK, 0, "", out)
}

func (s *Server) registerFlowRoutes(r *gin.Engine, authn gin.HandlerFunc, member gin.HandlerFunc) {
	r.GET("/api/workspaces/:id/flows", authn, s.listWorkspaceFlows)
	r.GET("/api/flows/:id", authn, s.getFlow)
	r.GET("/api/flows/:id/history", authn, s.getFlowHistory)
	r.POST("/api/flows/:id/stop", authn, member, s.stopFlow)
	r.POST("/api/flows/:id/abandon", authn, member, s.abandonFlow)
	r.POST("/api/flows/:id/republish", authn, member, s.republishFlow)
	// Flow 联网审批（95-flow-net-hitl §4.4）：静态段在 gin 里优先于 :id 段，先注册也不冲突。
	r.POST("/api/flows/net-approval", authn, member, s.postNetApproval)
	r.GET("/api/flows/net-approval", authn, s.getNetApprovals)
	r.GET("/api/flows/:id/steps", authn, s.flowOperationRetired)
	r.POST("/api/flows/:id/pause", authn, member, s.flowOperationRetired)
	r.POST("/api/flows/:id/resume", authn, member, s.flowOperationRetired)
	r.POST("/api/flows/:id/continue", authn, member, s.flowOperationRetired)
	r.POST("/api/flows/:id/calls/:callId/resolve", authn, member, s.flowOperationRetired)
	r.GET("/api/flow-notifications", authn, s.listFlowNotifications)
	r.POST("/api/flow-notifications/:id/dismiss", authn, member, s.dismissFlowNotification)
}

func (s *Server) ensureFlowRuntime() error {
	if s.flowRuntime == nil {
		return errFlowRuntimeUnavailable
	}
	return s.flowRuntime.Ready()
}

func trimFlowText(s string) string { return strings.TrimSpace(s) }
