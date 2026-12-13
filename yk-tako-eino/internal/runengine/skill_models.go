// skill_models.go 是技能两张表的行模型与部分唯一索引（结构重组第 5 步）。
// 实现读写在 internal/skills；pgstore 建表清单与契约测试直接列这些类型，所以留内核。
package runengine

import (
	"time"

	"gorm.io/gorm"
)

// SkillRow 是 skill_rows 的一行：一个技能的目录条目（doc/52 §4.7）。
type SkillRow struct {
	ID          string `gorm:"primaryKey"`
	Scope       string `gorm:"not null;default:tenant"`                    // system / tenant（项目层开了再加 project）
	TenantID    string `gorm:"not null;index:skill_rows_scope,priority:1"` // 团队行为租户 id；系统行写空串
	ProjectID   string `gorm:"not null;default:''"`                        // 项目行为项目 id；其余空串
	Name        string `gorm:"not null"`
	Path        string `gorm:"not null"`
	Description string `gorm:"not null;default:''"`
	Requires    string `gorm:"not null;default:'[]'"` // JSON 数组，如 ["python3"]
	Bytes       int64  `gorm:"not null;default:0"`    // 技能目录里所有普通文件之和
	// Valid **不能带 default:true**（2026-10-28 A2 踩到）：GORM 插入时跳过零值字段，
	// 带默认值就意味着「Valid=false 这一列根本不进 INSERT」，数据库落回 true——
	// 坏技能于是被当成生效技能进了目录，且 reason 还挂在行上，看起来像「校验失败但可用」。
	// 不带 default 时 GORM 显式写 false，零值就是零值。
	Valid     bool      `gorm:"not null"`
	Reason    string    `gorm:"not null;default:''"` // valid=false 时的原因
	UpdatedBy string    `gorm:"not null;default:''"`
	CreatedAt time.Time `gorm:"not null"`
	UpdatedAt time.Time `gorm:"not null"`
}

func (SkillRow) TableName() string { return "skill_rows" }

// SkillDisable 是 skill_disables 的一行：这个租户不用这个技能。
type SkillDisable struct {
	TenantID string `gorm:"primaryKey"`
	Name     string `gorm:"primaryKey"`
}

func (SkillDisable) TableName() string { return "skill_disables" }

// skillRowsUniqueIdx 是 skill_rows 的部分唯一索引：(tenant_id, name) WHERE valid。
func skillRowsUniqueIdx(db *gorm.DB) error {
	_ = db.Exec(`ALTER TABLE skill_rows ALTER COLUMN valid DROP DEFAULT`).Error
	return db.Exec(`CREATE UNIQUE INDEX IF NOT EXISTS skill_rows_name_valid
ON skill_rows (tenant_id, name)
WHERE valid`).Error
}
