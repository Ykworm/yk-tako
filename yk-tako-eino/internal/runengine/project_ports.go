// 本文件：项目目录域（internal/project）的注入点。
//
// 内核不 import 域：离线迁移入口、磁盘清理、调度补偿经这里的包级变量接进来
// （nil = 未装配）。组合根 internal/app/project.go 装配。
//
// 布局词汇（project_layout.go）留内核：编排 / 文件围栏 / 记忆宿主入边重。
// durable_* 有意留内核（Store 的 SQLite 模式，不是项目布局）。
package runengine

import (
	"context"
	"errors"

	"gorm.io/gorm"
)

var errProjectNotWired = errors.New("项目目录域未装配")

// CleanupProjectStorageAt 删项目磁盘并收口 project_cleanups。nil = 回「未装配」。
var CleanupProjectStorageAt func(ctx context.Context, db *gorm.DB, workspaceRoot, tenantID, workspaceID string) error

// CompensateProjectCleanupsAt 是调度慢路径：扫 pending 继续清。nil = 跳过。
var CompensateProjectCleanupsAt func(ctx context.Context, db *gorm.DB, workspaceRoot string, publish func(ctx context.Context, tenantID, event, id string))

// RunProjectLayoutMigrationAt 是离线迁移入口。nil = 回「未装配」。
var RunProjectLayoutMigrationAt func(ctx context.Context, pgDSN, root, onlyWorkspaceID string, hooks ...MigrationHooks) (ProjectLayoutMigrationReport, error)

// AttachProject 由组合根赋成 WireProject；内核测试造完库后可调。
var AttachProject func(store *Store, srv *Server)

// CleanupProjectStorage 删除一个项目的磁盘资源并收口清理记录（幂等）。
func (s *Store) CleanupProjectStorage(ctx context.Context, tenantID, workspaceID string) error {
	if CleanupProjectStorageAt == nil {
		return errProjectNotWired
	}
	if s == nil {
		return errors.New("store 为空")
	}
	return CleanupProjectStorageAt(ctx, s.db, s.workspaceRoot, tenantID, workspaceID)
}

// RunProjectLayoutMigration 是离线迁移入口（main 的 -migrate-project-layout）。
func RunProjectLayoutMigration(ctx context.Context, pgDSN, root, onlyWorkspaceID string, hooks ...MigrationHooks) (ProjectLayoutMigrationReport, error) {
	if RunProjectLayoutMigrationAt == nil {
		return ProjectLayoutMigrationReport{}, errProjectNotWired
	}
	return RunProjectLayoutMigrationAt(ctx, pgDSN, root, onlyWorkspaceID, hooks...)
}
