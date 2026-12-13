// 本文件：组织级两格（memory.extract / embedding）的独立表真源（doc/109 §5.4）。
//
// 行模型 OrgModelSlotRow / orgSlotWrite 留在内核（runtime_config_db 与 product_api 在用）；
// 存量搬家 migrateOrgModelSlotsFromRuntimeConfig 也留内核（读未导出的 runtimeSlot 字段形状）。
// 这里是按 *gorm.DB 的读写，经组合根接到内核的薄封装上。
package modelhost

import (
	"context"
	"time"

	"gorm.io/gorm"

	"yk-tako-eino/internal/runengine"
)

const orgModelSlotCols = `tenant_id, slot, ref, base_url, protocol, api_key_sealed, key_fp, provider_id, reasoning_level, updated_by, version`

func scanOrgModelSlot(row *runengine.OrgModelSlotRow) []any {
	return []any{&row.TenantID, &row.Slot, &row.Ref, &row.BaseURL, &row.Protocol,
		&row.APIKeySealed, &row.KeyFP, &row.ProviderID, &row.ReasoningLevel, &row.UpdatedBy, &row.Version}
}

// OrgModelSlot 读组织级的一格。found=false = 没配（行不在）。
func OrgModelSlot(ctx context.Context, db *gorm.DB, tenantID, slot string) (runengine.OrgModelSlotRow, bool, error) {
	var row runengine.OrgModelSlotRow
	if db == nil {
		return runengine.OrgModelSlotRow{}, false, nil
	}
	rows, err := db.WithContext(ctx).Raw(
		`SELECT `+orgModelSlotCols+` FROM org_model_slot_settings WHERE tenant_id = ? AND slot = ?`,
		tenantID, slot).Rows()
	if err != nil {
		return runengine.OrgModelSlotRow{}, false, err
	}
	defer func() { _ = rows.Close() }()
	if !rows.Next() {
		return runengine.OrgModelSlotRow{}, false, nil
	}
	if err := rows.Scan(scanOrgModelSlot(&row)...); err != nil {
		return runengine.OrgModelSlotRow{}, false, err
	}
	return row, true, nil
}

// ListOrgModelSlots 列一个组织的全部格（即时推用；一条 SELECT）。
func ListOrgModelSlots(ctx context.Context, db *gorm.DB, tenantID string) ([]runengine.OrgModelSlotRow, error) {
	if db == nil {
		return nil, nil
	}
	rows, err := db.WithContext(ctx).Raw(
		`SELECT `+orgModelSlotCols+` FROM org_model_slot_settings WHERE tenant_id = ? ORDER BY slot`,
		tenantID).Rows()
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []runengine.OrgModelSlotRow
	for rows.Next() {
		var row runengine.OrgModelSlotRow
		if err := rows.Scan(scanOrgModelSlot(&row)...); err != nil {
			return nil, err
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

// UpsertOrgModelSlotTx 在事务里覆盖一格：新行 version=1，已有行 version+1。
func UpsertOrgModelSlotTx(tx *gorm.DB, row runengine.OrgModelSlotRow) error {
	now := time.Now().UTC()
	return tx.Exec(`INSERT INTO org_model_slot_settings
		(tenant_id, slot, ref, base_url, protocol, api_key_sealed, key_fp, provider_id, reasoning_level, updated_by, version, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 1, ?, ?)
		ON CONFLICT (tenant_id, slot) DO UPDATE SET
		  ref = EXCLUDED.ref, base_url = EXCLUDED.base_url, protocol = EXCLUDED.protocol,
		  api_key_sealed = EXCLUDED.api_key_sealed, key_fp = EXCLUDED.key_fp,
		  provider_id = EXCLUDED.provider_id, reasoning_level = EXCLUDED.reasoning_level,
		  updated_by = EXCLUDED.updated_by,
		  version = org_model_slot_settings.version + 1, updated_at = EXCLUDED.updated_at`,
		row.TenantID, row.Slot, row.Ref, row.BaseURL, row.Protocol,
		row.APIKeySealed, row.KeyFP, row.ProviderID, row.ReasoningLevel, row.UpdatedBy, now, now).Error
}
