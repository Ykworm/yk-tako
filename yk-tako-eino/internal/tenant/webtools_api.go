// 本文件：租户级「网络工具」配置的 HTTP 端点（doc/111 M5）。
//
//	GET /api/tenants/:id/web-tools   读本租户配置（admin；密钥永不回显，只回 keyFP）
//	PUT /api/tenants/:id/web-tools   写本租户配置（admin；密钥三态同槽位契约）
//
// 形状：{vendor:"deepseek", baseUrl?, apiKey 三态, keyFP}。vendor 词表第一版只有 deepseek。
package tenant

import (
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/Ykworm/yk-tako-mem/modelconfig"
	"github.com/gin-gonic/gin"

	"yk-tako-eino/internal/config"
	"yk-tako-eino/internal/runengine"
)

// webToolsBody 是网络工具配置读出来的形状。键序固定：vendor,baseUrl,keyFP,updatedAt。
type webToolsBody struct {
	Vendor    string `json:"vendor"`
	BaseURL   string `json:"baseUrl"`
	KeyFP     string `json:"keyFP"`
	UpdatedAt string `json:"updatedAt"`
}

func webToolsView(row runengine.TenantWebTool) webToolsBody {
	return webToolsBody{
		Vendor:    row.Vendor,
		BaseURL:   row.BaseURL,
		KeyFP:     row.KeyFP,
		UpdatedAt: row.UpdatedAt.UTC().Format(time.RFC3339),
	}
}

// getWebTools 读本租户的网络工具配置。没配过回 data:null（与槽位「没填是 null」同口径）。
func (a *API) getWebTools(c *gin.Context) {
	p, ok := requirePrincipal(c)
	if !ok {
		return
	}
	row, found, err := a.store.GetTenantWebTool(c.Request.Context(), p.TenantID)
	if err != nil {
		runengine.InternalError(c, err)
		return
	}
	if !found {
		runengine.WriteEnvelope(c, http.StatusOK, runengine.CodeOK, "", nil)
		return
	}
	runengine.WriteEnvelope(c, http.StatusOK, runengine.CodeOK, "", webToolsView(row))
}

// webToolsWriteBody 是 PUT 的请求体。APIKey 三态：缺席/「••••」= 保留，空串 = 清掉，有值 = 新封。
type webToolsWriteBody struct {
	Vendor  string  `json:"vendor"`
	BaseURL string  `json:"baseUrl"`
	APIKey  *string `json:"apiKey"`
}

// putWebTools 写本租户的网络工具配置（admin）。
func (a *API) putWebTools(c *gin.Context) {
	p, ok := requirePrincipal(c)
	if !ok {
		return
	}
	var body webToolsWriteBody
	if err := c.ShouldBindJSON(&body); err != nil {
		runengine.WriteEnvelope(c, http.StatusBadRequest, runengine.CodeBadJSON, "请求格式不对", nil)
		return
	}
	vendor := strings.TrimSpace(body.Vendor)
	if vendor == "" {
		vendor = "deepseek"
	}
	if vendor != "deepseek" {
		runengine.WriteEnvelope(c, http.StatusBadRequest, runengine.CodeWebToolsBad, "网络工具的厂商词表第一版只有 deepseek", nil)
		return
	}
	baseURL, err := modelconfig.NormalizeBaseURL(body.BaseURL)
	if err != nil {
		runengine.WriteEnvelope(c, http.StatusBadRequest, runengine.CodeWebToolsBad, err.Error(), nil)
		return
	}
	if baseURL != "" {
		slots := a.slots()
		if slots == nil {
			runengine.WriteEnvelope(c, http.StatusServiceUnavailable, runengine.CodeSlotNotAssembled, "模型配置还没装上", nil)
			return
		}
		if err := slots.CheckOutbound(c.Request.Context(), baseURL); err != nil {
			runengine.WriteEnvelope(c, http.StatusBadRequest, runengine.CodeWebToolsBad, err.Error(), nil)
			return
		}
	}
	old, found, err := a.store.GetTenantWebTool(c.Request.Context(), p.TenantID)
	if err != nil {
		runengine.InternalError(c, err)
		return
	}
	sealed, fp := "", ""
	if found {
		sealed, fp = old.APIKeySealed, old.KeyFP
	}
	switch {
	case body.APIKey == nil || *body.APIKey == runengine.MaskedSecretValue:
		// 保留旧密钥。
	case *body.APIKey == "":
		sealed, fp = "", ""
	default:
		if err := modelconfig.ValidateAPIKey(*body.APIKey); err != nil {
			runengine.WriteEnvelope(c, http.StatusBadRequest, runengine.CodeWebToolsBad, err.Error(), nil)
			return
		}
		sealed, err = runengine.SealSecret(*body.APIKey)
		if err != nil {
			runengine.InternalError(c, err)
			return
		}
		fp = config.KeyFingerprint(*body.APIKey)
	}
	row := runengine.TenantWebTool{
		TenantID:     p.TenantID,
		Vendor:       vendor,
		BaseURL:      baseURL,
		APIKeySealed: sealed,
		KeyFP:        fp,
		UpdatedBy:    p.UserID,
	}
	if err := a.store.UpsertTenantWebTool(c.Request.Context(), row); err != nil {
		runengine.InternalError(c, err)
		return
	}
	saved, _, err := a.store.GetTenantWebTool(c.Request.Context(), p.TenantID)
	if err != nil {
		runengine.InternalError(c, err)
		return
	}
	runengine.WriteEnvelope(c, http.StatusOK, runengine.CodeOK, "", webToolsView(saved))
}

// logWebToolHit 记一条网络工具解析命中（观测；不含密钥）。
func logWebToolHit(tenantID, source string) {
	log.Printf("web tools: 密钥命中层=%s tenant=%s", source, tenantID)
}
