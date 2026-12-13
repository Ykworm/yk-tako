// 本文件：租户供应商配置的 HTTP 端点（doc/111 M2）。
//
// 四个端点（tako 信封，顺序 code→message→data）：
//
//	GET    /api/providers/catalog                 目录 v2 去密钥版（登录即可；不含 patches）
//	GET    /api/tenants/:id/providers             本租户供应商配置列表（admin；只回 keyFP）
//	PUT    /api/tenants/:id/providers/:providerId 按模板填 key/启用（admin；密钥三态同槽位契约）
//	DELETE /api/tenants/:id/providers/:providerId 删掉一家（admin）
//
// 密钥**永不回显**：读接口只回指纹（12 位十六进制）。目录端点不回 patches——
// patch 是引擎渲染细节，不进浏览器（施工包 §7.1）。
package tenant

import (
	"net/http"
	"strings"
	"time"

	"github.com/Ykworm/yk-tako-mem/modelconfig"
	"github.com/gin-gonic/gin"

	"yk-tako-eino/internal/config"
	"yk-tako-eino/internal/runengine"
)

// ===== 目录端点 =====

// catalogModelBody 是目录里一条模型的去密钥视图。键序固定：id,name,kind,vision,
// contextWindow,maxOutputTokens,capabilities,reasoningValues——空值字段整个缺席（omitempty）。
type catalogModelBody struct {
	ID              string                    `json:"id"`
	Name            string                    `json:"name"`
	Kind            string                    `json:"kind"`
	Vision          bool                      `json:"vision"`
	ContextWindow   int                       `json:"contextWindow,omitempty"`
	MaxOutputTokens int                       `json:"maxOutputTokens,omitempty"`
	Capabilities    *config.ModelCapabilities `json:"capabilities,omitempty"`
	ReasoningValues []string                  `json:"reasoningValues,omitempty"`
}

// catalogProviderBody 是目录里一家的去密钥视图。**没有 patches**（引擎渲染细节不进浏览器）。
type catalogProviderBody struct {
	ID               string             `json:"id"`
	Name             string             `json:"name"`
	Group            string             `json:"group,omitempty"`
	Logo             string             `json:"logo,omitempty"`
	KeyManagementURL string             `json:"keyManagementUrl,omitempty"`
	Entry            string             `json:"entry,omitempty"`
	Verified         bool               `json:"verified"`
	Protocol         string             `json:"protocol"`
	BaseURL          string             `json:"baseURL"`
	APIKeyEnv        string             `json:"apiKeyEnv"`
	Models           []catalogModelBody `json:"models"`
}

// getProviderCatalog 回目录 v2 去密钥版 + 本租户已启用的供应商 id 列表（级联下拉的数据源）。
// 登录即可：只读、无密钥、无 patches。enabled 只含 id——「组织启用了哪几家」不是秘密
// （成员保存三格时本来就会撞上 121010）。
func (a *API) getProviderCatalog(c *gin.Context) {
	p, ok := requirePrincipal(c)
	if !ok {
		return
	}
	presets := config.Catalog()
	providers := make([]catalogProviderBody, 0, len(presets))
	for _, preset := range presets {
		models := make([]catalogModelBody, 0, len(preset.Models))
		for _, m := range preset.Models {
			view := catalogModelBody{
				ID:              m.ID,
				Name:            m.Name,
				Kind:            string(m.Kind),
				Vision:          m.Vision,
				ContextWindow:   m.ContextWindow,
				MaxOutputTokens: m.MaxOutputTokens,
				Capabilities:    m.Capabilities,
			}
			if m.Reasoning != nil {
				view.ReasoningValues = m.Reasoning.Values
			}
			models = append(models, view)
		}
		providers = append(providers, catalogProviderBody{
			ID:               preset.ID,
			Name:             preset.Name,
			Group:            preset.Group,
			Logo:             preset.Logo,
			KeyManagementURL: preset.KeyManagementURL,
			Entry:            string(preset.Entry),
			Verified:         preset.Verified,
			Protocol:         string(preset.Protocol),
			BaseURL:          preset.BaseURL,
			APIKeyEnv:        preset.APIKeyEnv,
			Models:           models,
		})
	}
	enabled, err := a.store.enabledTenantProviderIDs(c.Request.Context(), p.TenantID)
	if err != nil {
		runengine.InternalError(c, err)
		return
	}
	if enabled == nil {
		enabled = []string{}
	}
	runengine.WriteEnvelope(c, http.StatusOK, runengine.CodeOK, "", struct {
		Providers []catalogProviderBody `json:"providers"`
		Enabled   []string              `json:"enabled"`
	}{Providers: providers, Enabled: enabled})
}

// ===== 租户供应商配置 =====

// tenantProviderBody 是一家供应商配置读出来的形状（密钥永不回显，只回指纹）。
// 键序固定：providerId,baseUrl,enabled,keyFP,updatedAt。
type tenantProviderBody struct {
	ProviderID string `json:"providerId"`
	BaseURL    string `json:"baseUrl"`
	Enabled    bool   `json:"enabled"`
	KeyFP      string `json:"keyFP"`
	UpdatedAt  string `json:"updatedAt"`
}

func tenantProviderView(row runengine.TenantProvider) tenantProviderBody {
	return tenantProviderBody{
		ProviderID: row.ProviderID,
		BaseURL:    row.BaseURLOverride,
		Enabled:    row.Enabled,
		KeyFP:      row.KeyFP,
		UpdatedAt:  row.UpdatedAt.UTC().Format(time.RFC3339),
	}
}

// listTenantProviders 回本租户全部供应商配置（admin）。
func (a *API) listTenantProviders(c *gin.Context) {
	p, ok := requirePrincipal(c)
	if !ok {
		return
	}
	rows, err := a.store.ListTenantProviders(c.Request.Context(), p.TenantID)
	if err != nil {
		runengine.InternalError(c, err)
		return
	}
	views := make([]tenantProviderBody, 0, len(rows))
	for _, row := range rows {
		views = append(views, tenantProviderView(row))
	}
	runengine.WriteEnvelope(c, http.StatusOK, runengine.CodeOK, "", struct {
		Providers []tenantProviderBody `json:"providers"`
	}{Providers: views})
}

// tenantProviderWriteBody 是 PUT 的请求体。
//
// APIKey 是指针：缺席（nil）与空串是两件事——缺席/「••••」= 保留旧密钥，空串 = 清掉密钥。
// Enabled 也是指针：缺席 = 保留现状（新行默认启用）。
type tenantProviderWriteBody struct {
	APIKey  *string `json:"apiKey"`
	BaseURL string  `json:"baseUrl"`
	Enabled *bool   `json:"enabled"`
}

// putTenantProvider 按模板写一家供应商（admin）。providerId 必须在目录里（121010）。
func (a *API) putTenantProvider(c *gin.Context) {
	p, ok := requirePrincipal(c)
	if !ok {
		return
	}
	providerID := strings.TrimSpace(c.Param("providerId"))
	preset, inCatalog := config.ProviderPresetByID(providerID)
	if !inCatalog {
		runengine.WriteEnvelope(c, http.StatusBadRequest, runengine.CodeProviderUnknown, "这家供应商不在目录里", nil)
		return
	}
	slots := a.slots()
	if slots == nil {
		runengine.WriteEnvelope(c, http.StatusServiceUnavailable, runengine.CodeSlotNotAssembled, "模型配置还没装上", nil)
		return
	}
	var body tenantProviderWriteBody
	if err := c.ShouldBindJSON(&body); err != nil {
		runengine.WriteEnvelope(c, http.StatusBadRequest, runengine.CodeBadJSON, "请求格式不对", nil)
		return
	}
	baseURL, err := modelconfig.NormalizeBaseURL(body.BaseURL)
	if err != nil {
		runengine.WriteEnvelope(c, http.StatusBadRequest, runengine.CodeSlotBadBaseURL, err.Error(), nil)
		return
	}
	if baseURL != "" {
		if err := slots.CheckOutbound(c.Request.Context(), baseURL); err != nil {
			runengine.WriteEnvelope(c, http.StatusBadRequest, runengine.CodeSlotBadBaseURL, err.Error(), nil)
			return
		}
	}
	old, found, err := a.store.GetTenantProvider(c.Request.Context(), p.TenantID, providerID)
	if err != nil {
		runengine.InternalError(c, err)
		return
	}
	// 密钥三态：缺席/「••••」= 保留；空串 = 清掉；有值 = 新封。
	sealed, fp := "", ""
	if found {
		sealed, fp = old.APIKeySealed, old.KeyFP
	}
	switch {
	case body.APIKey == nil || *body.APIKey == runengine.MaskedSecretValue:
		// 保留：厂商没变（路径里的 providerId 就是厂商），旧密钥可以沿用——无 121005 场景。
	case *body.APIKey == "":
		sealed, fp = "", ""
	default:
		if err := modelconfig.ValidateAPIKey(*body.APIKey); err != nil {
			runengine.WriteEnvelope(c, http.StatusBadRequest, runengine.CodeSlotBadAPIKey, err.Error(), nil)
			return
		}
		sealed, err = runengine.SealSecret(*body.APIKey)
		if err != nil {
			runengine.InternalError(c, err)
			return
		}
		fp = config.KeyFingerprint(*body.APIKey)
	}
	enabled := true
	if found {
		enabled = old.Enabled
	}
	if body.Enabled != nil {
		enabled = *body.Enabled
	}
	// 一家供应商至少要有一样生效的东西：key、自定义地址，或目录默认地址 + 实例 env 兜底。
	// 全空（没 key、没地址、目录 apiKeyEnv 为空）的行没有用途，但它不害人——允许存，
	// 级联选它时密钥解析会落到实例 env 并报 121008（与手填 ref 不填 key 同一语义）。
	row := runengine.TenantProvider{
		TenantID:        p.TenantID,
		ProviderID:      preset.ID,
		APIKeySealed:    sealed,
		KeyFP:           fp,
		BaseURLOverride: baseURL,
		Enabled:         enabled,
		UpdatedBy:       p.UserID,
	}
	if err := a.store.UpsertTenantProvider(c.Request.Context(), row); err != nil {
		runengine.InternalError(c, err)
		return
	}
	saved, _, err := a.store.GetTenantProvider(c.Request.Context(), p.TenantID, providerID)
	if err != nil {
		runengine.InternalError(c, err)
		return
	}
	// 组织级配置变了：丢这个租户的全部缓存并发广播（供应商 key 进了生效解析链）。
	if slots != nil {
		slots.OrgChanged(c.Request.Context(), p.TenantID)
	}
	runengine.WriteEnvelope(c, http.StatusOK, runengine.CodeOK, "", tenantProviderView(saved))
}

// deleteTenantProvider 删掉一家（admin）。删了不影响已存的三格——它们的密钥解析
// 落到下一层（实例 env）；级联下拉里这家回到未启用。
func (a *API) deleteTenantProvider(c *gin.Context) {
	p, ok := requirePrincipal(c)
	if !ok {
		return
	}
	providerID := strings.TrimSpace(c.Param("providerId"))
	if _, inCatalog := config.ProviderPresetByID(providerID); !inCatalog {
		runengine.WriteEnvelope(c, http.StatusBadRequest, runengine.CodeProviderUnknown, "这家供应商不在目录里", nil)
		return
	}
	if _, err := a.store.DeleteTenantProvider(c.Request.Context(), p.TenantID, providerID); err != nil {
		runengine.InternalError(c, err)
		return
	}
	if slots := a.slots(); slots != nil {
		slots.OrgChanged(c.Request.Context(), p.TenantID)
	}
	runengine.WriteEnvelope(c, http.StatusOK, runengine.CodeOK, "", nil)
}
