// 本文件：代配 VK 的本地映射（doc/112 M3）——tenant_gateway_keys。
//
// 一行 = 「这个租户的这个成员有一把网关 VK」。VK 明文**只进成员格子的 api_key_sealed**
// （既有写径），本表不存第二份——列表/对账只回 keyFP。P3 实测依据：网关列表/单条的
// value 字段是掩码，明文只在创建响应出现一次，丢了补不回来（只能 rotate）。
package runengine

import (
	"context"
	"errors"
	"time"

	"gorm.io/gorm"
)

// TenantGatewayKey 是 tenant_gateway_keys 的一行。
type TenantGatewayKey struct {
	TenantID      string    `gorm:"column:tenant_id;primaryKey;type:text"`
	UserID        string    `gorm:"column:user_id;primaryKey;type:text"`
	VkID          string    `gorm:"column:vk_id;type:text"`
	KeyFP         string    `gorm:"column:key_fp;type:text"`
	BudgetMax     float64   `gorm:"column:budget_max"`
	ResetDuration string    `gorm:"column:reset_duration;type:text"`
	Status        string    `gorm:"column:status;type:text"` // active / disabled
	CreatedAt     time.Time `gorm:"column:created_at"`
	UpdatedAt     time.Time `gorm:"column:updated_at"`
}

// TableName 固定表名。
func (TenantGatewayKey) TableName() string { return "tenant_gateway_keys" }

// GetTenantGatewayKey 读一位成员的 VK 映射。found=false = 没代配过。
func (s *Store) GetTenantGatewayKey(ctx context.Context, tenantID, userID string) (TenantGatewayKey, bool, error) {
	var row TenantGatewayKey
	err := s.db.WithContext(ctx).
		Where("tenant_id = ? AND user_id = ?", tenantID, userID).
		Take(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return TenantGatewayKey{}, false, nil
	}
	if err != nil {
		return TenantGatewayKey{}, false, err
	}
	return row, true, nil
}

// ListTenantGatewayKeys 列本租户全部 VK 映射（按 user_id 排序，结果稳定）。
func (s *Store) ListTenantGatewayKeys(ctx context.Context, tenantID string) ([]TenantGatewayKey, error) {
	var rows []TenantGatewayKey
	if err := s.db.WithContext(ctx).
		Where("tenant_id = ?", tenantID).
		Order("user_id").
		Find(&rows).Error; err != nil {
		return nil, err
	}
	return rows, nil
}

// UpsertTenantGatewayKey 覆盖一行（代配重进/改额度/禁用都走它）。
func (s *Store) UpsertTenantGatewayKey(ctx context.Context, row TenantGatewayKey) error {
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