// 本文件：租户级「网络工具」配置（doc/111 M5）——web_search/web_fetch 的 DeepSeek
// Search/Fetch key 与 LLM 厂商解耦：LLM 随便切套餐，搜索抓取照常走 DeepSeek。
//
// 真源是 tenant_web_tools（一行一租户）。解析顺序（施工包 D3）：
// 租户配置 > 进程 env DEEPSEEK_WEB_API_KEY > 旧行为层（厂商 == deepseek 时的
// DEEPSEEK_API_KEY）。新变量名把 Web API 和 LLM 彻底拆开——目录不认它，不污染厂商识别。
package runengine

import (
	"context"
	"errors"
	"os"
	"strings"
	"time"

	"gorm.io/gorm"
)

// TenantWebTool 是 tenant_web_tools 的一行。Vendor 词表只有 "deepseek"（第一版）。
type TenantWebTool struct {
	TenantID     string    `gorm:"column:tenant_id;primaryKey;type:text"`
	Vendor       string    `gorm:"column:vendor;type:text"`
	BaseURL      string    `gorm:"column:base_url;type:text"`
	APIKeySealed string    `gorm:"column:api_key_sealed;type:text"`
	KeyFP        string    `gorm:"column:key_fp;type:text"`
	UpdatedBy    string    `gorm:"column:updated_by;type:text"`
	Version      int64     `gorm:"column:version"`
	CreatedAt    time.Time `gorm:"column:created_at"`
	UpdatedAt    time.Time `gorm:"column:updated_at"`
}

// TableName 固定表名。
func (TenantWebTool) TableName() string { return "tenant_web_tools" }

// GetTenantWebTool 读本租户的网络工具配置。found=false = 没配（行不在）。
func (s *Store) GetTenantWebTool(ctx context.Context, tenantID string) (TenantWebTool, bool, error) {
	var row TenantWebTool
	err := s.db.WithContext(ctx).
		Where("tenant_id = ?", tenantID).
		Take(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return TenantWebTool{}, false, nil
	}
	if err != nil {
		return TenantWebTool{}, false, err
	}
	return row, true, nil
}

// UpsertTenantWebTool 覆盖本租户的网络工具配置：新行 version=1，已有行 version+1。
func (s *Store) UpsertTenantWebTool(ctx context.Context, row TenantWebTool) error {
	now := time.Now().UTC()
	return s.db.WithContext(ctx).Exec(`INSERT INTO tenant_web_tools
		(tenant_id, vendor, base_url, api_key_sealed, key_fp, updated_by, version, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, 1, ?, ?)
		ON CONFLICT (tenant_id) DO UPDATE SET
		  vendor = EXCLUDED.vendor, base_url = EXCLUDED.base_url,
		  api_key_sealed = EXCLUDED.api_key_sealed, key_fp = EXCLUDED.key_fp,
		  updated_by = EXCLUDED.updated_by,
		  version = tenant_web_tools.version + 1, updated_at = EXCLUDED.updated_at`,
		row.TenantID, row.Vendor, row.BaseURL, row.APIKeySealed, row.KeyFP, row.UpdatedBy, now, now).Error
}

// ===== 密钥解析（web_search / web_fetch / Flow 出站共用）=====

// webToolKey 是一次网络工具密钥解析的结果。
//
// Key 非空 = 新两层（租户配置 / DEEPSEEK_WEB_API_KEY）有 key——**厂商不再绑当前 LLM**，
// 直接走 deepseek 搜索/抓取。Key 空 = 新两层都没有，调用方走旧行为层
// （厂商 == deepseek 且进程 DEEPSEEK_API_KEY 非空），行为与今天逐字节一致。
type webToolKey struct {
	Key  string
	// BaseURL 是租户配置的自定义地址（只随租户层命中而来）。空 = 用既有 env/默认地址。
	BaseURL string
	// Source 记命中哪一层（观测用）：tenant / env-web / ""。
	Source string
}

// webKeyResolver 是工具侧拿网络工具密钥的口（普通 run 从租户配置解析；
// Flow 出站代理由路由解析后把结果带进来，两边同一条链）。
type webKeyResolver func(ctx context.Context) (webToolKey, error)

// ResolveWebToolKey 按 D3 顺序解析网络工具密钥：租户配置 > env DEEPSEEK_WEB_API_KEY。
// 两层都没有 → Key 空（不是错误——调用方落旧行为层）。命中落一条 debug 日志（观测）。
func (s *Store) ResolveWebToolKey(ctx context.Context, tenantID string) (webToolKey, error) {
	if s != nil && tenantID != "" {
		row, found, err := s.GetTenantWebTool(ctx, tenantID)
		if err != nil {
			return webToolKey{}, err
		}
		if found && strings.TrimSpace(row.APIKeySealed) != "" {
			key, err := unsealSecret(row.APIKeySealed)
			if err != nil {
				return webToolKey{}, err
			}
			if key != "" {
				logWebToolHit(tenantID, "tenant")
				return webToolKey{Key: key, BaseURL: row.BaseURL, Source: "tenant"}, nil
			}
		}
	}
	if key := strings.TrimSpace(os.Getenv("DEEPSEEK_WEB_API_KEY")); key != "" {
		logWebToolHit(tenantID, "env-web")
		return webToolKey{Key: key, Source: "env-web"}, nil
	}
	return webToolKey{}, nil
}

// storeWebKeyResolver 给工具装配用：从 ctx 的 dataScope 取租户，走 D3 解析链。
func storeWebKeyResolver(s *Store) webKeyResolver {
	return func(ctx context.Context) (webToolKey, error) {
		return s.ResolveWebToolKey(ctx, scopeFrom(ctx).TenantID)
	}
}