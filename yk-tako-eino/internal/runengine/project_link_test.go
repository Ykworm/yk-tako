package runengine_test

import (
	"yk-tako-eino/internal/project"
	"yk-tako-eino/internal/runengine"
)

func init() {
	runengine.CleanupProjectStorageAt = project.CleanupStorage
	runengine.CompensateProjectCleanupsAt = project.CompensateCleanups
	runengine.RunProjectLayoutMigrationAt = project.RunProjectLayoutMigration
}
