package media_test

import (
	"time"

	"gorm.io/gorm"

	"yk-tako-eino/internal/filetools"
	"yk-tako-eino/internal/runengine"
)

// 媒体测试二进制不含 app / runengine_test 的 init：自装文件围栏注入点。
func init() {
	runengine.AtomicWriteFileAt = filetools.AtomicWriteFile
	runengine.SyncDirAt = filetools.SyncDir
	runengine.ResolveInWorkspaceAt = filetools.ResolveInWorkspace
	runengine.NewPGFileLockerAt = func(db *gorm.DB, timeout time.Duration) runengine.FileLocker {
		return filetools.NewPGFileLocker(db, timeout)
	}
	runengine.NewFlockFileLockerAt = func(root string) runengine.FileLocker {
		return filetools.NewFlockFileLocker(root)
	}
	runengine.NewChainFileLockerAt = func(pg, local runengine.FileLocker) runengine.FileLocker {
		return filetools.NewChainFileLocker(pg, local)
	}
	runengine.WithFileLockerAt = filetools.WithFileLocker
	runengine.FileLockerFromAt = filetools.FileLockerFrom
	runengine.LockFilePathsAt = filetools.LockFilePaths
	runengine.FingerprintOfAt = filetools.FingerprintOf
	runengine.NewFileBaselineAt = filetools.NewFileBaseline
	runengine.WithFileBaselineAt = filetools.WithFileBaseline
	runengine.FileBaselineFromAt = filetools.FileBaselineFrom
	runengine.ResolveReadMediaPathAt = filetools.ResolveReadMediaPath
	runengine.ResolveToolReadPathAt = filetools.ResolveToolReadPath
	runengine.NewReadMediaFileToolAt = filetools.NewReadMediaFileTool
	runengine.NewWriteFileToolAt = filetools.NewWriteFileTool
	runengine.NewReadFileToolAt = filetools.NewReadFileTool
	runengine.NewReadTextFileToolAt = filetools.NewReadTextFileTool
}
