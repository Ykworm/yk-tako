// 本文件：代配 VK 的本地映射（doc/112 M3）——tenant_gateway_keys。
//
// 一行 = 「这个租户的这个成员有一把网关 VK」。VK 明文**只进成员格子的 api_key_sealed**
// （既有写径），本表不存第二份——列表/对账只回 keyFP。P3 实测依据：网关列表/单条的
// value 字段是掩码，明文只在创建响应出现一次，丢了补不回来（只能 rotate）。
//
// 行模型 runengine.TenantGatewayKey 留在内核（建表清单在用），本包只放读写。
package tenant

import (
	"context"
	"errors"
	"time"

	"gorm.io/gorm"

	"yk-tako-eino/internal/runengine"
)

// GetTenantGatewayKey 读一位成员的 VK 映射。found=false = 没代配过。
func (s *Store) GetTenantGatewayKey(ctx context.Context, tenantID, userID string) (runengine.TenantGatewayKey, bool, error) {
	var row runengine.TenantGatewayKey
	err := s.db.WithContext(ctx).
		Where("tenant_id = ? AND user_id = ?", tenantID, userID).
		Take(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return runengine.TenantGatewayKey{}, false, nil
	}
	if err != nil {
		return runengine.TenantGatewayKey{}, false, err
	}
	return row, true, nil
}

// ListTenantGatewayKeys 列本租户全部 VK 映射（按 user_id 排序，结果稳定）。
func (s *Store) ListTenantGatewayKeys(ctx context.Context, tenantID string) ([]runengine.TenantGatewayKey, error) {
	var rows []runengine.TenantGatewayKey
	if err := s.db.WithContext(ctx).
		Where("tenant_id = ?", tenantID).
		Order("user_id").
		Find(&rows).Error; err != nil {
		return nil, err
	}
	return rows, nil
}

// UpsertTenantGatewayKey 覆盖一行（代配重进/改额度/禁用都走它）。
func (s *Store) UpsertTenantGatewayKey(ctx context.Context, row runengine.TenantGatewayKey) error {
	now := time.Now().UTC()
	return s.db.WithContext(ctx).Exec(`INSERT INTO tenant_gateway_keys
		(tenant_id, user_id, vk_id, key_fp, budget_max, reset_duration, status, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (tenant_id, user_id) DO UPDATE SET
		  vk_id = EXCLUDED.vk_id, key_fp = EXCLUDED.key_fp,
		  budget_max = EXCLUDED.budget_max, reset_duration = EXCLUDED.reset_duration,
		  status = EXCLUDED.status, updated_at = EXCLUDED.updated_at`,
		row.TenantID, row.UserID, row.VkID, row.KeyFP, row.BudgetMax, row.ResetDuration, row.Status, now, now).Error
}

// gatewayKeyFPs 回本租户全部 VK 指纹（对账右表的过滤集）。
func (s *Store) gatewayKeyFPs(ctx context.Context, tenantID string) (map[string]string, error) {
	rows, err := s.ListTenantGatewayKeys(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	out := make(map[string]string, len(rows))
	for _, r := range rows {
		out[r.KeyFP] = r.UserID
	}
	return out, nil
}
