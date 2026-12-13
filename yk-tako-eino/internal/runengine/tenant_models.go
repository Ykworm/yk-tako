// 本文件：租户密钥面四张表的行模型（internal/tenant 域用它们读写）。
//
// 表模型留内核：`pgstore.go` 的建表清单直接列它们，`modelconfig_host.go` 也在读 TenantProvider；
// 域经这些导出名字读写，不另建一套。字段、gorm tag、TableName 与拆包前逐字相同。
package runengine

import "time"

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

// TenantProvider 是 tenant_providers 的一行（租户级一家供应商的配置）。
//
// APIKeySealed 是封存后的密钥（seal2:…）；KeyFP 是明文短指纹，读接口只回它。
// BaseURLOverride 留空 = 用目录默认地址。Enabled=false 的行 key 不参与解析
// （级联里这家供应商显示为未启用）。
type TenantProvider struct {
	TenantID        string    `gorm:"column:tenant_id;primaryKey;type:text"`
	ProviderID      string    `gorm:"column:provider_id;primaryKey;type:text"`
	APIKeySealed    string    `gorm:"column:api_key_sealed;type:text"`
	KeyFP           string    `gorm:"column:key_fp;type:text"`
	BaseURLOverride string    `gorm:"column:base_url_override;type:text"`
	Enabled         bool      `gorm:"column:enabled"`
	UpdatedBy       string    `gorm:"column:updated_by;type:text"`
	Version         int64     `gorm:"column:version"`
	CreatedAt       time.Time `gorm:"column:created_at"`
	UpdatedAt       time.Time `gorm:"column:updated_at"`
}

// TableName 固定表名。
func (TenantProvider) TableName() string { return "tenant_providers" }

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
