// project_exports.go 是项目目录域要用的内核导出（结构重组第 7 步）。
// 布局词汇（路径常量 / EnsureProjectLayout 等）留内核：编排、文件围栏、记忆宿主入边重。
package runengine

import (
	"time"

	"gorm.io/gorm"
)

// 项目容器路径常量：域迁移与内核入边共用同一份字面量。
const (
	ProjectRuntimeDirName = projectRuntimeDirName
	ProjectMediaDirName   = projectMediaDirName
	ProjectContentDirName = projectContentDirName
	ProjectLayoutFileName = projectLayoutFileName
)

// MemoryWorkspaceFileName 是 markdown 模式项目记忆文件名。
const MemoryWorkspaceFileName = memoryWorkspaceFileName

// EventWorkspaceDeleted 是项目磁盘清理完成后的事件名。
const EventWorkspaceDeleted = eventWorkspaceDeleted

// ProjectMemoryDir 算项目记忆文件目录（runtime/memory），不创建它。
func ProjectMemoryDir(root, tenantID, workspaceID string) (string, error) {
	return projectMemoryDir(root, tenantID, workspaceID)
}

// ProjectContainerDir 算项目容器目录，不创建它。
func ProjectContainerDir(root, tenantID, workspaceID string) (string, error) {
	return projectContainerDir(root, tenantID, workspaceID)
}

// ProjectLayoutReady 判断容器是否已是新布局。
func ProjectLayoutReady(root, tenantID, workspaceID string) (bool, error) {
	return projectLayoutReady(root, tenantID, workspaceID)
}

// WriteProjectLayoutAfterMigration 在迁移原子切换后写 layout.json。
func WriteProjectLayoutAfterMigration(container string, createdAt time.Time) error {
	return writeProjectLayoutAfterMigration(container, createdAt)
}

// AutoMigrate 跑 PG 建表（迁移命令自开连接时用；与 OpenStore 同路）。
func AutoMigrate(db *gorm.DB, hooks ...MigrationHooks) error {
	return autoMigrate(db, hooks...)
}

// NewPGFileLocker / NewFlockFileLocker / NewChainFileLocker 给离线迁移组文件锁。
func NewPGFileLocker(db *gorm.DB, timeout time.Duration) FileLocker {
	return newPGFileLocker(db, timeout)
}

func NewFlockFileLocker(root string) FileLocker {
	return newFlockFileLocker(root)
}

func NewChainFileLocker(pg, local FileLocker) FileLocker {
	return newChainFileLocker(pg, local)
}

// ResolveInWorkspace 把相对路径解析到作业根内（越界报错）。
func ResolveInWorkspace(root, path string) (string, error) {
	return resolveInWorkspace(root, path)
}
