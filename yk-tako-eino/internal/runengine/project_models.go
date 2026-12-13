// project_models.go：项目清理行模型留内核（pgstore 建表清单直接列它）。
package runengine

import "time"

// 项目清理记录的状态词表（doc/76 §5.4）。
const (
	projectCleanupPending = "pending"
	projectCleanupDone    = "done"
)

// ProjectCleanup = `project_cleanups` 表：一次项目删除的物理清理进度。
// 只记通用 ID 与状态，不记 Provider 路径或 Git 字段；补偿靠 sessions.workspace_id 反查会话目录。
type ProjectCleanup struct {
	WorkspaceID string    `gorm:"primaryKey"`
	TenantID    string    `gorm:"not null;index"`
	Status      string    `gorm:"not null;default:pending"`
	Error       string    `gorm:"type:text"`
	CreatedAt   time.Time `gorm:"not null"`
	UpdatedAt   time.Time `gorm:"not null;default:now()"`
}

func (ProjectCleanup) TableName() string { return "project_cleanups" }

// ProjectCleanupPending / ProjectCleanupDone 给域侧补偿扫描用。
const (
	ProjectCleanupPending = projectCleanupPending
	ProjectCleanupDone    = projectCleanupDone
)

// ProjectLayoutMigrationResult 是一个项目的迁移结果。Status：
//
//	initialized —— 空容器就地建新布局（没有旧字节要搬）
//	migrated    —— 复制、切换完成
//	recovered   —— 上次中断的迁移被对账续完
//	skipped     —— 已是新布局
//	failed      —— 该项目未切换，旧容器仍可用
type ProjectLayoutMigrationResult struct {
	WorkspaceID string
	TenantID    string
	Status      string
	Files       int
	Orches      int
	Warnings    []string
	Err         error
}

// ProjectLayoutMigrationReport 是整批结果；Failed = 任一项目有错误。
type ProjectLayoutMigrationReport struct {
	Results []ProjectLayoutMigrationResult
}

func (r ProjectLayoutMigrationReport) Failed() bool {
	for _, res := range r.Results {
		if res.Status == "failed" || res.Err != nil {
			return true
		}
	}
	return false
}
