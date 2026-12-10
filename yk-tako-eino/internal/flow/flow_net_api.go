package flow

// Flow 联网审批 REST（95-flow-net-hitl §4.4）。走响应信封：
//
//	POST /api/flows/net-approval {"approvalId":"…","decision":"allow"|"deny"}
//	  → 200 {"code":0,"message":"","data":{"status":"approved"}}（deny 回 "denied"）
//	  → 404 120301 审批不存在或看不见（跨租户同形）；409 120303 已决定过；400 120302 decision 不合法
//	GET /api/flows/net-approval?sessionId=…
//	  → 200 {"code":0,"message":"","data":{"approvals":[…]}}（pending 在前，重连恢复用）

import (
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"yk-tako-eino/internal/runengine"
)

type postNetApprovalRequest struct {
	ApprovalID string `json:"approvalId"`
	Decision   string `json:"decision"`
}

// 字段序 = 契约字节序（施工包 §4.4）：status。
type postNetApprovalResponse struct {
	Status string `json:"status"`
}

type netApprovalItem struct {
	ApprovalID string  `json:"approvalId"`
	SessionID  string  `json:"sessionId"`
	FlowID     string  `json:"flowId"`
	CallID     string  `json:"callId"`
	AgentName  string  `json:"agentName"`
	Policy     string  `json:"policy"`
	Status     string  `json:"status"`
	CreatedAt  string  `json:"createdAt"`
	DecidedAt  *string `json:"decidedAt"`
}

type netApprovalListResponse struct {
	Approvals []netApprovalItem `json:"approvals"`
}

func writeNetApprovalErr(c *gin.Context, err error) {
	switch {
	case errors.Is(err, errFlowNetApprovalNotFound):
		runengine.WriteEnvelope(c, http.StatusNotFound, runengine.CodeNetApprovalMissing, "找不到这条联网审批", nil)
	case errors.Is(err, errFlowNetApprovalDecided):
		runengine.WriteEnvelope(c, http.StatusConflict, runengine.CodeNetApprovalDecided, "这条联网审批已经决定了", nil)
	default:
		runengine.InternalError(c, err)
	}
}

func (s *Handlers) postNetApproval(c *gin.Context) {
	p, ok := runengine.PrincipalFrom(c)
	if !ok {
		runengine.WriteEnvelope(c, http.StatusUnauthorized, runengine.CodeMissingToken, "请先登录", nil)
		return
	}
	var req postNetApprovalRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		runengine.WriteEnvelope(c, http.StatusBadRequest, runengine.CodeBadJSON, "请求格式不对", nil)
		return
	}
	if strings.TrimSpace(req.ApprovalID) == "" {
		runengine.WriteEnvelope(c, http.StatusBadRequest, runengine.CodeBadInput, "approvalId 必填", nil)
		return
	}
	if req.Decision != "allow" && req.Decision != "deny" {
		runengine.WriteEnvelope(c, http.StatusBadRequest, runengine.CodeNetDecisionBad, "decision 只能是 allow 或 deny", nil)
		return
	}
	status, err := s.store.DecideFlowNetApproval(c.Request.Context(), p, strings.TrimSpace(req.ApprovalID), req.Decision)
	if err != nil {
		writeNetApprovalErr(c, err)
		return
	}
	runengine.WriteEnvelope(c, http.StatusOK, runengine.CodeOK, "", postNetApprovalResponse{Status: status})
}

func (s *Handlers) getNetApprovals(c *gin.Context) {
	p, ok := runengine.PrincipalFrom(c)
	if !ok {
		runengine.WriteEnvelope(c, http.StatusUnauthorized, runengine.CodeMissingToken, "请先登录", nil)
		return
	}
	sessionID := strings.TrimSpace(c.Query("sessionId"))
	if sessionID == "" {
		runengine.WriteEnvelope(c, http.StatusBadRequest, runengine.CodeBadInput, "sessionId 必填", nil)
		return
	}
	rows, err := s.store.ListFlowNetApprovals(c.Request.Context(), p, sessionID)
	if err != nil {
		writeNetApprovalErr(c, err)
		return
	}
	items := make([]netApprovalItem, 0, len(rows))
	for _, row := range rows {
		item := netApprovalItem{
			ApprovalID: row.ID, SessionID: row.SessionID, FlowID: row.FlowID, CallID: row.CallID,
			AgentName: row.AgentName, Policy: row.Policy, Status: row.Status,
			CreatedAt: row.CreatedAt.UTC().Format(time.RFC3339Nano),
		}
		if row.DecidedAt != nil {
			decided := row.DecidedAt.UTC().Format(time.RFC3339Nano)
			item.DecidedAt = &decided
		}
		items = append(items, item)
	}
	runengine.WriteEnvelope(c, http.StatusOK, runengine.CodeOK, "", netApprovalListResponse{Approvals: items})
}
