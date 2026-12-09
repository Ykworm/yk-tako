// 本文件：租户网关连接配置（doc/112 M1）——「LLM 网关」块填的地址与管理凭证落这里。
//
// 真源是 tenant_gateway（一行一租户）：管理员配 Bifrost 的地址与 setup token（seal2），
// 代配开 VK、拉用量都经这条连接。虚拟 key 只在网关侧，tako/tm 只存「网关地址 + 凭证 +
// 成员格子里那把 VK」（doc/109 §5.11 落地 6）。
package runengine

import (
	"context"
	"errors"
	"time"

	"gorm.io/gorm"
)

// TenantGateway 是 tenant_gateway 的一行（租户级网关连接）。
//
// AdminTokenSealed 是封存后的管理凭证（seal2:…）；TokenFP 是明文短指纹，读接口只回它。
type TenantGateway struct {
	TenantID         string    `gorm:"column:tenant_id;primaryKey;type:text"`
	BaseURL          string    `gorm:"column:base_url;type:text"`
	AdminTokenSealed string    `gorm:"column:admin_token_sealed;type:text"`
	TokenFP          string    `gorm:"column:token_fp;type:text"`
	Enabled          bool      `gorm:"column:enabled"`
	UpdatedBy        string    `gorm:"column:updated_by;type:text"`
	Version          int64     `gorm:"column:version"`
	CreatedAt        time.Time `gorm:"column:created_at"`
	UpdatedAt        time.Time `gorm:"column:updated_at"`
}

// TableName 固定表名。
func (TenantGateway) TableName() string { return "tenant_gateway" }

// GetTenantGateway 读本租户的网关连接。found=false = 没配（行不在）。
func (s *Store) GetTenantGateway(ctx context.Context, tenantID string) (TenantGateway, bool, error) {
	var row TenantGateway
	err := s.db.WithContext(ctx).
		Where("tenant_id = ?", tenantID).
		Take(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return TenantGateway{}, false, nil
	}
	if err != nil {
		return TenantGateway{}, false, err
	}
	return row, true, nil
}

// UpsertTenantGateway 覆盖本租户的网关连接：新行 version=1，已有行 version+1。
func (s *Store) UpsertTenantGateway(ctx context.Context, row TenantGateway) error {
	now := time.Now().UTC()
	return s.db.WithContext(ctx).Exec(`INSERT INTO tenant_gateway
		(tenant_id, base_url, admin_token_sealed, token_fp, enabled, updated_by, version, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, 1, ?, ?)
		ON CONFLICT (tenant_id) DO UPDATE SET
		  base_url = EXCLUDED.base_url, admin_token_sealed = EXCLUDED.admin_token_sealed,
		  token_fp = EXCLUDED.token_fp, enabled = EXCLUDED.enabled,
		  updated_by = EXCLUDED.updated_by,
		  version = tenant_gateway.version + 1, updated_at = EXCLUDED.updated_at`,
		row.TenantID, row.BaseURL, row.AdminTokenSealed, row.TokenFP, row.Enabled, row.UpdatedBy, now, now).Error
}

// gatewayClientFor 按租户配置造网关客户端。没配/未启用 → errGatewayNotConfigured（121013）；
// 凭证解封失败 → errGatewayUnavailable（121014）。
func (s *Store) gatewayClientFor(ctx context.Context, tenantID string) (*GatewayClient, error) {
	row, found, err := s.GetTenantGateway(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	if !found || !row.Enabled || row.BaseURL == "" {
		return nil, errGatewayNotConfigured
	}
	token, err := unsealSecret(row.AdminTokenSealed)
	if err != nil {
		return nil, err
	}
	return NewGatewayClient(row.BaseURL, token), nil
}