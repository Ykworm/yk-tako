// 本文件：组织级两格的行模型与内核薄封装（doc/109 §5.4）。
//
// 表读写真实现在 internal/modelhost；这里留 OrgModelSlotRow / orgSlotWrite（runtime_config_db
// 与 product_api 直接用）、存量搬家，以及 *Store 方法的委托。
package runengine

import (
	"context"
	"encoding/json"
	"log"
	"strings"

	"gorm.io/gorm"

	"github.com/Ykworm/yk-tako-mem/modelconfig"
)

// OrgModelSlotRow 是 org_model_slot_settings 的一行（组织级一格的真源）。
type OrgModelSlotRow struct {
	TenantID       string
	Slot           string
	Ref            string
	BaseURL        string
	Protocol       string
	APIKeySealed   string
	KeyFP          string
	ProviderID     string
	ReasoningLevel string
	UpdatedBy      string
	Version        int64
}

// OrgModelSlot 读组织级的一格。found=false = 没配（行不在）。
func (s *Store) OrgModelSlot(ctx context.Context, tenantID, slot string) (OrgModelSlotRow, bool, error) {
	if s == nil || OrgModelSlotAt == nil {
		return OrgModelSlotRow{}, false, nil
	}
	return OrgModelSlotAt(ctx, s.db, tenantID, slot)
}

// ListOrgModelSlots 列一个组织的全部格（即时推用；一条 SELECT）。
func (s *Store) ListOrgModelSlots(ctx context.Context, tenantID string) ([]OrgModelSlotRow, error) {
	if s == nil || ListOrgModelSlotsAt == nil {
		return nil, nil
	}
	return ListOrgModelSlotsAt(ctx, s.db, tenantID)
}

// orgSlotWrite 是保存运行时配置时要落到表里的一笔：Clear = 清空这一格（删行），
// 否则按 Row 覆盖（version 在 SQL 里 +1，并发下也单调）。
type orgSlotWrite struct {
	Slot  string
	Clear bool
	Row   OrgModelSlotRow
}

// upsertOrgModelSlotTx 在事务里覆盖一格。真实现经注入点。
func upsertOrgModelSlotTx(tx *gorm.DB, row OrgModelSlotRow) error {
	if UpsertOrgModelSlotTxAt == nil {
		return nil
	}
	return UpsertOrgModelSlotTxAt(tx, row)
}

// migrateOrgModelSlotsFromRuntimeConfig 把存量两格从 tenant_settings 的 JSON 搬进表。
// 搬家逻辑留内核：读的是未导出的 runtimeSlot 字段形状。
func migrateOrgModelSlotsFromRuntimeConfig(db *gorm.DB) error {
	if db == nil {
		return nil
	}
	var rows []TenantSetting
	if err := db.Find(&rows).Error; err != nil {
		return err
	}
	moved := 0
	for _, ts := range rows {
		var cfg runtimeConfig
		if err := json.Unmarshal([]byte(ts.Config), &cfg); err != nil {
			log.Printf("org model slots: 租户 %s 的 runtime-config JSON 解析失败，跳过这家（没有可搬的两格）：%v", ts.TenantID, err)
			continue
		}
		for slotName, slot := range map[string]*runtimeSlot{
			"memory.extract": cfg.MemoryExtract,
			"embedding":      cfg.Embedding,
		} {
			if slot == nil || strings.TrimSpace(slot.Ref) == "" {
				continue
			}
			res := db.Exec(`INSERT INTO org_model_slot_settings
				(tenant_id, slot, ref, base_url, protocol, api_key_sealed, key_fp, updated_by, version, created_at, updated_at)
				VALUES (?, ?, ?, ?, ?, ?, ?, ?, 1, ?, ?)
				ON CONFLICT (tenant_id, slot) DO NOTHING`,
				ts.TenantID, slotName, slot.Ref, slot.BaseURL, slot.Protocol,
				slot.APIKeySealed, slot.KeyFP, ts.UpdatedBy, ts.UpdatedAt, ts.UpdatedAt)
			if res.Error != nil {
				return res.Error
			}
			moved += int(res.RowsAffected)
		}
	}
	if moved > 0 {
		log.Printf("org model slots: 从 runtime-config JSON 搬了 %d 格进 org_model_slot_settings", moved)
	}
	return nil
}

// orgSlotWriteFromPatch 把 PUT 的一格落成表写：null = 删行；对象 = 覆盖。
func orgSlotWriteFromPatch(slot modelconfig.SlotName, clear bool, slotRec *runtimeSlot) orgSlotWrite {
	w := orgSlotWrite{Slot: string(slot), Clear: clear}
	if !clear && slotRec != nil {
		w.Row = OrgModelSlotRow{
			Ref:            slotRec.Ref,
			BaseURL:        slotRec.BaseURL,
			Protocol:       slotRec.Protocol,
			APIKeySealed:   slotRec.APIKeySealed,
			KeyFP:          slotRec.KeyFP,
			ProviderID:     slotRec.ProviderID,
			ReasoningLevel: slotRec.ReasoningLevel,
		}
	}
	return w
}

// PutRuntimeConfigWithOrgSlots 保存运行时配置，并把组织两格的写透到独立表。
func (s *Store) PutRuntimeConfigWithOrgSlots(ctx context.Context, tenantID, userID string, cfg runtimeConfig, writes []orgSlotWrite) error {
	return saveRuntimeConfig(ctx, s.db, tenantID, userID, cfg, writes)
}
