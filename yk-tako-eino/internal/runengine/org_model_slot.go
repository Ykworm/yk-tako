// 本文件：组织级两格（memory.extract / embedding）的独立表真源（doc/109 §5.4；
// 施工包 M9／D4／D5）。
//
// 真源是 org_model_slot_settings（子仓 modelconfig 拥有，「租户 + 格」一行）；
// tenant_settings 的 JSON 里那两个键**继续按原样回写**，退化为读写视图的映射——
// GET /runtime-config 的形状与字节序一个都不变。
//
// 为什么搬：对账清单读 JSON 要「解析 + 解封」两步，与用户格的一条 SELECT 不同构——
// 第二包就出过「清单里组织格留空数组 → tm 对账把副本组织格全数软删」的事故
// （2026-12-08 盘查）。独立表让四类真源同构，对账就是四条 SELECT。
package runengine

import (
	"context"
	"encoding/json"
	"log"
	"strings"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/Ykworm/yk-tako-mem/modelconfig"
)

// OrgModelSlotRow 是 org_model_slot_settings 的一行（组织级一格的真源）。
// 不带 created_at/updated_at：读侧（解析、推送、对账）都不用它们，
// 也避开 SQLite 与 PG 时间列扫描口径的差异。
// ProviderID/ReasoningLevel 是 doc/111 级联的两列：旧行空值 = 手填 ref、不调档位。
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

// orgModelSlotCols 是 SELECT 的列清单（顺序与 scanOrgModelSlot 一致）。
const orgModelSlotCols = `tenant_id, slot, ref, base_url, protocol, api_key_sealed, key_fp, provider_id, reasoning_level, updated_by, version`

func scanOrgModelSlot(row *OrgModelSlotRow) []any {
	return []any{&row.TenantID, &row.Slot, &row.Ref, &row.BaseURL, &row.Protocol,
		&row.APIKeySealed, &row.KeyFP, &row.ProviderID, &row.ReasoningLevel, &row.UpdatedBy, &row.Version}
}

// OrgModelSlot 读组织级的一格。found=false = 没配（行不在）。
func (s *Store) OrgModelSlot(ctx context.Context, tenantID, slot string) (OrgModelSlotRow, bool, error) {
	var row OrgModelSlotRow
	rows, err := s.db.WithContext(ctx).Raw(
		`SELECT `+orgModelSlotCols+` FROM org_model_slot_settings WHERE tenant_id = ? AND slot = ?`,
		tenantID, slot).Rows()
	if err != nil {
		return OrgModelSlotRow{}, false, err
	}
	defer func() { _ = rows.Close() }()
	if !rows.Next() {
		return OrgModelSlotRow{}, false, nil
	}
	if err := rows.Scan(scanOrgModelSlot(&row)...); err != nil {
		return OrgModelSlotRow{}, false, err
	}
	return row, true, nil
}

// ListOrgModelSlots 列一个组织的全部格（即时推用；一条 SELECT）。
func (s *Store) ListOrgModelSlots(ctx context.Context, tenantID string) ([]OrgModelSlotRow, error) {
	rows, err := s.db.WithContext(ctx).Raw(
		`SELECT `+orgModelSlotCols+` FROM org_model_slot_settings WHERE tenant_id = ? ORDER BY slot`,
		tenantID).Rows()
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []OrgModelSlotRow
	for rows.Next() {
		var row OrgModelSlotRow
		if err := rows.Scan(scanOrgModelSlot(&row)...); err != nil {
			return nil, err
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

// orgSlotWrite 是保存运行时配置时要落到表里的一笔：Clear = 清空这一格（删行），
// 否则按 Row 覆盖（version 在 SQL 里 +1，并发下也单调）。
type orgSlotWrite struct {
	Slot  string
	Clear bool
	Row   OrgModelSlotRow
}

// upsertOrgModelSlotTx 在事务里覆盖一格：新行 version=1，已有行 version+1
// （与用户格「每存一次加一」同口径，D5）。created_at 只在第一次写。
// 时间戳走参数（now() 在 SQLite 上不存在，durable 形态也要能写）。
func upsertOrgModelSlotTx(tx *gorm.DB, row OrgModelSlotRow) error {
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

// migrateOrgModelSlotsFromRuntimeConfig 把存量两格从 tenant_settings 的 JSON 搬进表
// （doc/109 §5.4：建表 + 搬存量 + 读写换表）。
//
// 幂等：搬过去的行 version=1，ON CONFLICT DO NOTHING——表里已有同 version 或更新的行
// 就跳过（搬家跑过、或这一格后来又被保存过，都不覆盖）。密钥保持 seal2 原样搬，
// 不重新封存。一份坏 JSON 不挡别的租户搬家：那家的两格读不出来 = 没有可搬的，记日志跳过。
//
// 调用点：PG 形态在 ApplyModelConfigSchema 之后（pgstore.go），durable 形态在
// ApplyDurableModelConfigSchema 之后（durable_store.go）——表先建，再搬。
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

// orgSlotWriteFromPatch 把 PUT 的一格落成表写：null = 删行；对象 = 覆盖
// （extract/embed 是 orgSlotFromPatch 的产物，对象补丁时非 nil）。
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

// PutRuntimeConfigWithOrgSlots 保存运行时配置，并把组织两格的写透到独立表——
// **同一笔事务**：JSON 视图与表真源要么一起成、要么一起不成（施工包 M9：
// JSON 两键继续按原样回写，退化为视图映射）。
//
// writes 为空 = 只写 JSON（老调用方的行为一个字不变）。
func (s *Store) PutRuntimeConfigWithOrgSlots(ctx context.Context, tenantID, userID string, cfg runtimeConfig, writes []orgSlotWrite) error {
	old, err := s.GetRuntimeConfig(ctx, tenantID)
	if err != nil {
		return err
	}
	sealed, err := sealSecrets(cfg.Secrets, old.Secrets)
	if err != nil {
		return err
	}
	cfg.Secrets = sealed
	cfg = normalizeRuntime(cfg)
	b, err := json.Marshal(cfg)
	if err != nil {
		return err
	}
	row := TenantSetting{TenantID: tenantID, Config: string(b), UpdatedBy: userID, UpdatedAt: time.Now()}
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Clauses(clause.OnConflict{
			Columns:   []clause.Column{{Name: "tenant_id"}},
			DoUpdates: clause.AssignmentColumns([]string{"config", "updated_by", "updated_at"}),
		}).Create(&row).Error; err != nil {
			return err
		}
		for _, w := range writes {
			if w.Clear {
				if err := tx.Exec(`DELETE FROM org_model_slot_settings WHERE tenant_id = ? AND slot = ?`,
					tenantID, w.Slot).Error; err != nil {
					return err
				}
				continue
			}
			w.Row.TenantID = tenantID
			w.Row.Slot = w.Slot
			w.Row.UpdatedBy = userID
			if err := upsertOrgModelSlotTx(tx, w.Row); err != nil {
				return err
			}
		}
		return nil
	})
}