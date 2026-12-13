package runengine

// 运行时配置的读写抽成按 *gorm.DB 的函数，给两处用：
// Store 的方法仍是原来的入口；身份面的域测试没有 *Store，用 RuntimeConfigOnDB。

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

func loadRuntimeConfig(ctx context.Context, db *gorm.DB, tenantID string) (runtimeConfig, error) {
	var row TenantSetting
	err := db.WithContext(ctx).Where("tenant_id = ?", tenantID).Take(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return normalizeRuntime(runtimeConfig{}), nil
	}
	if err != nil {
		return runtimeConfig{}, err
	}
	var cfg runtimeConfig
	if err := json.Unmarshal([]byte(row.Config), &cfg); err != nil {
		return runtimeConfig{}, err
	}
	cfg = normalizeRuntime(cfg)
	// 存量明文在读到时封存回库。运行时另走 RuntimeConfigRecord，读的是封存后的那一串。
	if secretsNeedSeal(cfg.Secrets) {
		sealed, serr := sealSecrets(cfg.Secrets, nil)
		if serr == nil {
			cfg.Secrets = sealed
			if b, merr := json.Marshal(cfg); merr == nil {
				_ = db.WithContext(ctx).Model(&TenantSetting{}).Where("tenant_id = ?", tenantID).Update("config", string(b)).Error
			}
		}
	}
	return cfg, nil
}

func saveRuntimeConfig(ctx context.Context, db *gorm.DB, tenantID, userID string, cfg runtimeConfig, writes []orgSlotWrite) error {
	old, err := loadRuntimeConfig(ctx, db, tenantID)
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
	return db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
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

// RuntimeConfigOnDB 按一条 PG 连接读写运行时配置。域测试用它，签名不带 *Store。
type RuntimeConfigOnDB struct{ DB *gorm.DB }

func (r RuntimeConfigOnDB) GetRuntimeConfig(ctx context.Context, tenantID string) (RuntimeConfig, error) {
	return loadRuntimeConfig(ctx, r.DB, tenantID)
}

func (r RuntimeConfigOnDB) PutRuntimeConfig(ctx context.Context, tenantID, userID string, cfg RuntimeConfig) error {
	return saveRuntimeConfig(ctx, r.DB, tenantID, userID, cfg, nil)
}
