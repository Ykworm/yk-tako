// 本文件：租户级「网络工具」配置（doc/111 M5）——web_search/web_fetch 的 DeepSeek
// Search/Fetch key 与 LLM 厂商解耦：LLM 随便切套餐，搜索抓取照常走 DeepSeek。
//
// 真源是 tenant_web_tools（一行一租户）。解析顺序（施工包 D3）：
// 租户配置 > 进程 env DEEPSEEK_WEB_API_KEY > 旧行为层（厂商 == deepseek 时的
// DEEPSEEK_API_KEY）。新变量名把 Web API 和 LLM 彻底拆开——目录不认它，不污染厂商识别。
//
// 行模型 runengine.TenantWebTool 与解析结果 webToolKey 留在内核（后者是 web_search / web_fetch /
// worker / flow 共用的形状），本包放读写与前两层解析。
package tenant

import (
	"context"
	"errors"
	"os"
	"strings"
	"time"

	"gorm.io/gorm"

	"yk-tako-eino/internal/runengine"
)

// GetTenantWebTool 读本租户的网络工具配置。found=false = 没配（行不在）。
func (s *Store) GetTenantWebTool(ctx context.Context, tenantID string) (runengine.TenantWebTool, bool, error) {
	var row runengine.TenantWebTool
	err := s.db.WithContext(ctx).
		Where("tenant_id = ?", tenantID).
		Take(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return runengine.TenantWebTool{}, false, nil
	}
	if err != nil {
		return runengine.TenantWebTool{}, false, err
	}
	return row, true, nil
}

// UpsertTenantWebTool 覆盖本租户的网络工具配置：新行 version=1，已有行 version+1。
func (s *Store) UpsertTenantWebTool(ctx context.Context, row runengine.TenantWebTool) error {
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

// ResolveWebToolKey 按 D3 顺序解析网络工具密钥：租户配置 > env DEEPSEEK_WEB_API_KEY。
// 两层都没有 → Key 空（不是错误——调用方落旧行为层）。命中落一条 debug 日志（观测）。
//
// 结果的形状是内核的 WebToolKey（web_search / web_fetch / worker / flow 共用）；内核的
// (*Store).ResolveWebToolKey 经注入点 ResolveWebToolKeyAt 调到这里。
func (s *Store) ResolveWebToolKey(ctx context.Context, tenantID string) (runengine.WebToolKey, error) {
	if s != nil && tenantID != "" {
		row, found, err := s.GetTenantWebTool(ctx, tenantID)
		if err != nil {
			return runengine.WebToolKey{}, err
		}
		if found && strings.TrimSpace(row.APIKeySealed) != "" {
			key, err := runengine.UnsealSecret(row.APIKeySealed)
			if err != nil {
				return runengine.WebToolKey{}, err
			}
			if key != "" {
				logWebToolHit(tenantID, "tenant")
				return runengine.WebToolKey{Key: key, BaseURL: row.BaseURL, Source: "tenant"}, nil
			}
		}
	}
	if key := strings.TrimSpace(os.Getenv("DEEPSEEK_WEB_API_KEY")); key != "" {
		logWebToolHit(tenantID, "env-web")
		return runengine.WebToolKey{Key: key, Source: "env-web"}, nil
	}
	return runengine.WebToolKey{}, nil
}
