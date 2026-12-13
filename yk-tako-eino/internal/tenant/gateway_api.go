// 本文件：租户网关连接的 HTTP 端点（doc/112 M1）。
//
//	GET /api/tenants/:id/gateway   读本租户网关连接（admin；凭证永不回显，只回 tokenFP）
//	PUT /api/tenants/:id/gateway   写连接（admin；token 三态；PUT 做连通校验，不通 121014 不落库）
package tenant

import (
	"errors"
	"net/http"
	"time"

	"github.com/Ykworm/yk-tako-mem/modelconfig"
	"github.com/gin-gonic/gin"

	"yk-tako-eino/internal/config"
	"yk-tako-eino/internal/runengine"
)

// errGatewayNotConfigured 是 121013：网关未配置或未启用。
var errGatewayNotConfigured = errors.New("网关未配置或未启用")

// gatewayBody 是网关连接读出来的形状。键序固定：baseUrl,enabled,tokenFP,updatedAt。
type gatewayBody struct {
	BaseURL   string `json:"baseUrl"`
	Enabled   bool   `json:"enabled"`
	TokenFP   string `json:"tokenFP"`
	UpdatedAt string `json:"updatedAt"`
}

func gatewayView(row runengine.TenantGateway) gatewayBody {
	return gatewayBody{
		BaseURL:   row.BaseURL,
		Enabled:   row.Enabled,
		TokenFP:   row.TokenFP,
		UpdatedAt: row.UpdatedAt.UTC().Format(time.RFC3339),
	}
}

// getGateway 读本租户的网关连接。没配过回 data:null（与网络工具同口径）。
func (a *API) getGateway(c *gin.Context) {
	p, ok := requirePrincipal(c)
	if !ok {
		return
	}
	row, found, err := a.store.GetTenantGateway(c.Request.Context(), p.TenantID)
	if err != nil {
		runengine.InternalError(c, err)
		return
	}
	if !found {
		runengine.WriteEnvelope(c, http.StatusOK, runengine.CodeOK, "", nil)
		return
	}
	runengine.WriteEnvelope(c, http.StatusOK, runengine.CodeOK, "", gatewayView(row))
}

// gatewayWriteBody 是 PUT 的请求体。AdminToken 三态：缺席/「••••」= 保留，空串 = 清掉，有值 = 新封。
type gatewayWriteBody struct {
	BaseURL    string  `json:"baseUrl"`
	AdminToken *string `json:"adminToken"`
	Enabled    *bool   `json:"enabled"`
}

// putGateway 写本租户的网关连接（admin）。
//
// 连通校验（施工包 M1）：地址过出站校验后，真调一次 /health + 管理面只读调用——
// 不通回 121014 **不落库**（配错地址/凭证不该存进去等下次炸）。
func (a *API) putGateway(c *gin.Context) {
	p, ok := requirePrincipal(c)
	if !ok {
		return
	}
	var body gatewayWriteBody
	if err := c.ShouldBindJSON(&body); err != nil {
		runengine.WriteEnvelope(c, http.StatusBadRequest, runengine.CodeBadJSON, "请求格式不对", nil)
		return
	}
	baseURL, err := modelconfig.NormalizeBaseURL(body.BaseURL)
	if err != nil {
		runengine.WriteEnvelope(c, http.StatusBadRequest, runengine.CodeSlotBadBaseURL, err.Error(), nil)
		return
	}
	slots := a.slots()
	if slots == nil {
		runengine.WriteEnvelope(c, http.StatusServiceUnavailable, runengine.CodeSlotNotAssembled, "模型配置还没装上", nil)
		return
	}
	if baseURL != "" {
		if err := slots.CheckOutbound(c.Request.Context(), baseURL); err != nil {
			runengine.WriteEnvelope(c, http.StatusBadRequest, runengine.CodeSlotBadBaseURL, err.Error(), nil)
			return
		}
	}
	old, found, err := a.store.GetTenantGateway(c.Request.Context(), p.TenantID)
	if err != nil {
		runengine.InternalError(c, err)
		return
	}
	sealed, fp := "", ""
	if found {
		sealed, fp = old.AdminTokenSealed, old.TokenFP
	}
	switch {
	case body.AdminToken == nil || *body.AdminToken == runengine.MaskedSecretValue:
		// 保留旧凭证。
	case *body.AdminToken == "":
		sealed, fp = "", ""
	default:
		if err := modelconfig.ValidateAPIKey(*body.AdminToken); err != nil {
			runengine.WriteEnvelope(c, http.StatusBadRequest, runengine.CodeWebToolsBad, err.Error(), nil)
			return
		}
		sealed, err = runengine.SealSecret(*body.AdminToken)
		if err != nil {
			runengine.InternalError(c, err)
			return
		}
		fp = config.KeyFingerprint(*body.AdminToken)
	}
	enabled := true
	if found {
		enabled = old.Enabled
	}
	if body.Enabled != nil {
		enabled = *body.Enabled
	}
	// 连通校验：只在「启用且地址与凭证都齐」时做——没凭证的保存（先存地址后补 token）
	// 与显式停用的保存不挡（它们不声称可用）。
	if enabled && baseURL != "" && sealed != "" {
		token, err := runengine.UnsealSecret(sealed)
		if err != nil {
			runengine.InternalError(c, err)
			return
		}
		probe := NewGatewayClient(baseURL, token)
		if err := probe.Ping(c.Request.Context()); err != nil {
			writeGatewayError(c, err)
			return
		}
	}
	row := runengine.TenantGateway{
		TenantID:         p.TenantID,
		BaseURL:          baseURL,
		AdminTokenSealed: sealed,
		TokenFP:          fp,
		Enabled:          enabled,
		UpdatedBy:        p.UserID,
	}
	if err := a.store.UpsertTenantGateway(c.Request.Context(), row); err != nil {
		runengine.InternalError(c, err)
		return
	}
	saved, _, err := a.store.GetTenantGateway(c.Request.Context(), p.TenantID)
	if err != nil {
		runengine.InternalError(c, err)
		return
	}
	runengine.WriteEnvelope(c, http.StatusOK, runengine.CodeOK, "", gatewayView(saved))
}

// writeGatewayError 把网关错误分类翻成业务码（121013–121016）。
func writeGatewayError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, errGatewayNotConfigured):
		runengine.WriteEnvelope(c, http.StatusBadRequest, runengine.CodeGatewayNotConfigured, err.Error(), nil)
	case errors.Is(err, errGatewayProviderUnknown):
		runengine.WriteEnvelope(c, http.StatusBadRequest, runengine.CodeGatewayModelUnregistered, err.Error(), nil)
	case errors.Is(err, errGatewayRejected):
		runengine.WriteEnvelope(c, http.StatusBadRequest, runengine.CodeGatewayConflict, err.Error(), nil)
	case errors.Is(err, errGatewayUnavailable):
		runengine.WriteEnvelope(c, http.StatusBadGateway, runengine.CodeGatewayUnavailable, err.Error(), nil)
	default:
		runengine.InternalError(c, err)
	}
}
