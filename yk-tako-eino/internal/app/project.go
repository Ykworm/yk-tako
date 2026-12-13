// 本文件：项目目录域（internal/project）在组合根这一侧的装配。
package app

import (
	"yk-tako-eino/internal/project"
	"yk-tako-eino/internal/runengine"
)

func init() {
	wireProjectFuncs()
}

func wireProjectFuncs() {
	runengine.CleanupProjectStorageAt = project.CleanupStorage
	runengine.CompensateProjectCleanupsAt = project.CompensateCleanups
	runengine.RunProjectLayoutMigrationAt = project.RunProjectLayoutMigration
	runengine.AttachProject = WireProject
}

// WireProject 装配项目目录域注入点（init 已装；给测试重绑用）。
func WireProject(store *runengine.Store, srv *runengine.Server) {
	_ = store
	_ = srv
	runengine.CleanupProjectStorageAt = project.CleanupStorage
	runengine.CompensateProjectCleanupsAt = project.CompensateCleanups
	runengine.RunProjectLayoutMigrationAt = project.RunProjectLayoutMigration
}
