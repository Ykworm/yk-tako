// 本文件：租户供应商配置（doc/111 M2）——「模型供应商」页填的 key 落这里（seal2 落 PG）。
//
// 真源是 tenant_providers（「租户 + 供应商」一行）：管理员按目录模板填 key 启用，
// 成员的三格级联选这家供应商时密钥从这张表解析（槽位自己的 key > 租户供应商 key >
// 实例 env）。tm 不消费这张表——tm 只消费槽位（推送体里的解析结果已含 key），
// 供应商表是宿主侧 key 仓（施工包 D2 推导）。
//
// 行模型 runengine.TenantProvider 留在内核（建表清单与模型宿主的三格级联在用），本包只放读写。
package tenant

import (
	"context"
	"errors"
	"time"

	"gorm.io/gorm"

	"yk-tako-eino/internal/runengine"
)

// ListTenantProviders 列一个租户的全部供应商配置（按 provider_id 排序，结果稳定）。
func (s *Store) ListTenantProviders(ctx context.Context, tenantID string) ([]runengine.TenantProvider, error) {
	var rows []runengine.TenantProvider
	if err := s.db.WithContext(ctx).
		Where("tenant_id = ?", tenantID).
		Order("provider_id").
		Find(&rows).Error; err != nil {
		return nil, err
	}
	return rows, nil
}

// GetTenantProvider 读一家。found=false = 没配（行不在）。
func (s *Store) GetTenantProvider(ctx context.Context, tenantID, providerID string) (runengine.TenantProvider, bool, error) {
	var row runengine.TenantProvider
	err := s.db.WithContext(ctx).
		Where("tenant_id = ? AND provider_id = ?", tenantID, providerID).
		Take(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return runengine.TenantProvider{}, false, nil
	}
	if err != nil {
		return runengine.TenantProvider{}, false, err
	}
	return row, true, nil
}

// UpsertTenantProvider 覆盖一家：新行 version=1，已有行 version+1（与组织格同口径）。
// created_at 只在第一次写。
func (s *Store) UpsertTenantProvider(ctx context.Context, row runengine.TenantProvider) error {
	now := time.Now().UTC()
	return s.db.WithContext(ctx).Exec(`INSERT INTO tenant_providers
		(tenant_id, provider_id, api_key_sealed, key_fp, base_url_override, enabled, updated_by, version, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, 1, ?, ?)
		ON CONFLICT (tenant_id, provider_id) DO UPDATE SET
		  api_key_sealed = EXCLUDED.api_key_sealed, key_fp = EXCLUDED.key_fp,
		  base_url_override = EXCLUDED.base_url_override, enabled = EXCLUDED.enabled,
		  updated_by = EXCLUDED.updated_by,
		  version = tenant_providers.version + 1, updated_at = EXCLUDED.updated_at`,
		row.TenantID, row.ProviderID, row.APIKeySealed, row.KeyFP, row.BaseURLOverride,
		row.Enabled, row.UpdatedBy, now, now).Error
}

// DeleteTenantProvider 删掉一家。返回它还在不在（false = 本来就没有）。
func (s *Store) DeleteTenantProvider(ctx context.Context, tenantID, providerID string) (bool, error) {
	res := s.db.WithContext(ctx).
		Where("tenant_id = ? AND provider_id = ?", tenantID, providerID).
		Delete(&runengine.TenantProvider{})
	if res.Error != nil {
		return false, res.Error
	}
	return res.RowsAffected > 0, nil
}

// enabledTenantProviderIDs 列这个租户已启用的供应商 id（目录端点给级联下拉用）。
func (s *Store) enabledTenantProviderIDs(ctx context.Context, tenantID string) ([]string, error) {
	var ids []string
	if err := s.db.WithContext(ctx).Model(&runengine.TenantProvider{}).
		Where("tenant_id = ? AND enabled = ?", tenantID, true).
		Order("provider_id").
		Pluck("provider_id", &ids).Error; err != nil {
		return nil, err
	}
	return ids, nil
}
