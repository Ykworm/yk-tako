package flow

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"
	"yk-tako-eino/internal/runengine"
)

const eventFlowNotificationsChanged = FlowEventStreamNotificationsChanged

var (
	errFlowNotificationMissing = errors.New("flow notification missing")
	errFlowNotificationState   = errors.New("flow notification state conflict")
)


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

func WriteFlowErr(c *gin.Context, err error) {
	switch {
	case errors.Is(err, ErrFlowV2NotFound), errors.Is(err, errFlowNotFound), errors.Is(err, errFlowNotificationMissing):
		runengine.WriteEnvelope(c, http.StatusNotFound, 120001, "找不到这个 Flow", nil)
	case errors.Is(err, ErrFlowV2CursorInvalid), errors.Is(err, errFlowBadCursor):
		runengine.WriteEnvelope(c, http.StatusBadRequest, 120101, "Flow 请求不合法", gin.H{"reason": "游标不合法"})
	case errors.Is(err, errFlowCreateUsed):
		runengine.WriteEnvelope(c, http.StatusConflict, 120102, "这个创建键已经用于另一个 Flow", nil)
	case errors.Is(err, ErrFlowV2StateConflict), errors.Is(err, errFlowStateConflict), errors.Is(err, errFlowRepublishState):
		runengine.WriteEnvelope(c, http.StatusConflict, 120103, "这个 Flow 现在不能执行这个操作", nil)
	case errors.Is(err, ErrFlowV2Busy):
		runengine.WriteEnvelope(c, http.StatusConflict, 120103, "这个 Flow 所在项目正在处理另一项发布或删除，请稍后重试", nil)
	case errors.Is(err, ErrFlowV2Quota), errors.Is(err, ErrFlowV2ProcessLimit):
		runengine.WriteEnvelope(c, http.StatusTooManyRequests, 120107, "这个 Flow 已达到运行或资源上限", nil)
	case errors.Is(err, ErrFlowV2LeaseConflict), errors.Is(err, ErrFlowV2Clearance):
		runengine.WriteEnvelope(c, http.StatusConflict, 120103, "这条 Flow 的执行现场尚未收口", nil)
	case errors.Is(err, errFlowRuntimeUnavailable):
		runengine.WriteEnvelope(c, http.StatusServiceUnavailable, 120105, "Flow 运行环境不可用", nil)
	case errors.Is(err, runengine.ErrWorkspaceNotFound):
		runengine.WriteEnvelope(c, http.StatusNotFound, runengine.CodeWorkspaceMissing, "找不到这个项目", nil)
	default:
		runengine.InternalError(c, err)
	}
}

func (s *Handlers) listWorkspaceFlows(c *gin.Context) {
	p, ok := runengine.PrincipalFrom(c)
	if !ok {
		runengine.WriteEnvelope(c, http.StatusUnauthorized, runengine.CodeMissingToken, "请先登录", nil)
		return
	}
	visible, err := s.core.VisibleWorkspace(c.Request.Context(), c.Param("id"), p.TenantID, p.UserID)
	if err != nil {
		WriteFlowErr(c, err)
		return
	}
	out, err := s.store.ListFlowsV2(c.Request.Context(), FlowV2ListQuery{
		TenantID: p.TenantID, UserID: p.UserID, WorkspaceID: visible.ID, SessionID: c.Query("sessionId"),
		Status: c.Query("status"), Cursor: c.Query("cursor"), Limit: flowCursorLimit(c),
	})
	if err != nil {
		WriteFlowErr(c, err)
		return
	}
	runengine.WriteEnvelope(c, http.StatusOK, 0, "", out)
}

func (s *Handlers) getFlow(c *gin.Context) {
	p, ok := runengine.PrincipalFrom(c)
	if !ok {
		runengine.WriteEnvelope(c, http.StatusUnauthorized, runengine.CodeMissingToken, "请先登录", nil)
		return
	}
	out, err := s.store.GetFlowDetailV2(c.Request.Context(), p, c.Param("id"))
	if err != nil {
		WriteFlowErr(c, err)
		return
	}
	runengine.WriteEnvelope(c, http.StatusOK, 0, "", out)
}

func (s *Handlers) getFlowHistory(c *gin.Context) {
	p, ok := runengine.PrincipalFrom(c)
	if !ok {
		runengine.WriteEnvelope(c, http.StatusUnauthorized, runengine.CodeMissingToken, "请先登录", nil)
		return
	}
	out, err := s.store.ListFlowHistoryV2(c.Request.Context(), p, c.Param("id"), FlowV2HistoryQuery{
		Cursor: c.Query("cursor"), Limit: flowCursorLimit(c),
	})
	if err != nil {
		WriteFlowErr(c, err)
		return
	}
	runengine.WriteEnvelope(c, http.StatusOK, 0, "", out)
}

func (s *Handlers) flowOperationRetired(c *gin.Context) {
	runengine.WriteEnvelope(c, http.StatusGone, 120204, "这个 Flow 操作已下线", nil)
}

func (s *Handlers) stopFlow(c *gin.Context) {
	out, err := s.store.StopFlowV2(c.Request.Context(), principalMust(c), c.Param("id"))
	if err != nil {
		WriteFlowErr(c, err)
		return
	}
	s.publishFlowMutation(c.Request.Context(), principalMust(c).TenantID, out.FlowID)
	status := http.StatusOK
	if out.Status == FlowStatusStopping && out.AcceptedNow {
		status = http.StatusAccepted
	}
	runengine.WriteEnvelope(c, status, 0, "", out)
}

func (s *Handlers) abandonFlow(c *gin.Context) {
	out, err := s.store.AbandonFlowV2(c.Request.Context(), principalMust(c), c.Param("id"))
	if err != nil {
		WriteFlowErr(c, err)
		return
	}
	s.publishFlowMutation(c.Request.Context(), principalMust(c).TenantID, out.FlowID)
	runengine.WriteEnvelope(c, http.StatusAccepted, 0, "", out)
}

func (s *Handlers) republishFlow(c *gin.Context) {
	p := principalMust(c)
	out, err := s.store.RepublishFlowWithPublicationLock(c.Request.Context(), p, c.Param("id"))
	if err != nil {
		if errors.Is(err, errFlowRepublishState) {
			runengine.WriteEnvelope(c, http.StatusBadRequest, 120106, "Flow 结果当前状态不可重新发布", nil)
			return
		}
		WriteFlowErr(c, err)
		return
	}
	s.publishFlowMutation(c.Request.Context(), p.TenantID, c.Param("id"))
	runengine.WriteEnvelope(c, http.StatusOK, 0, "", runengine.FlowRepublishData{FlowID: c.Param("id"), ResultPublishStatus: out})
}

func (s *Handlers) publishFlowMutation(ctx context.Context, tenantID, flowID string) {
	s.core.PublishEvent(ctx, tenantID, FlowEventStreamFlowsChanged, flowID)
	s.core.PublishEvent(ctx, tenantID, FlowEventStreamNotificationsChanged, flowID)
}

func principalMust(c *gin.Context) runengine.Principal {
	p, _ := runengine.PrincipalFrom(c)
	return p
}

func (s *Handlers) listFlowNotifications(c *gin.Context) {
	p, ok := runengine.PrincipalFrom(c)
	if !ok {
		runengine.WriteEnvelope(c, http.StatusUnauthorized, runengine.CodeMissingToken, "请先登录", nil)
		return
	}
	out, err := s.store.ListFlowNotificationsV2(c.Request.Context(), FlowV2NotificationQuery{
		TenantID: p.TenantID, UserID: p.UserID, Cursor: c.Query("cursor"), Limit: flowCursorLimit(c),
	})
	if err != nil {
		WriteFlowErr(c, err)
		return
	}
	runengine.WriteEnvelope(c, http.StatusOK, 0, "", out)
}

func (s *Handlers) dismissFlowNotification(c *gin.Context) {
	p, ok := runengine.PrincipalFrom(c)
	if !ok {
		runengine.WriteEnvelope(c, http.StatusUnauthorized, runengine.CodeMissingToken, "请先登录", nil)
		return
	}
	out, err := s.store.DismissFlowNotificationV2(c.Request.Context(), p, c.Param("id"))
	if err != nil {
		switch {
		case errors.Is(err, ErrFlowV2NotFound):
			runengine.WriteEnvelope(c, http.StatusNotFound, 120201, "找不到这条 Flow 通知", nil)
		case errors.Is(err, ErrFlowV2StateConflict):
			runengine.WriteEnvelope(c, http.StatusConflict, 120202, "这条 Flow 通知当前状态不能这样处理", nil)
		default:
			WriteFlowErr(c, err)
		}
		return
	}
	s.publishFlowMutation(c.Request.Context(), p.TenantID, out.FlowID)
	runengine.WriteEnvelope(c, http.StatusOK, 0, "", out)
}

func (s *Handlers) RegisterRoutes(r *gin.Engine, authn gin.HandlerFunc, member gin.HandlerFunc) {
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

func (s *Handlers) EnsureFlowRuntime() error {
	if s.runtime == nil {
		return errFlowRuntimeUnavailable
	}
	return s.runtime.Ready()
}

func trimFlowText(s string) string { return strings.TrimSpace(s) }
