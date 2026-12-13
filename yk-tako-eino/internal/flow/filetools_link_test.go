package flow

import (
	"time"

	"gorm.io/gorm"

	"yk-tako-eino/internal/filetools"
	"yk-tako-eino/internal/runengine"
)

// flow 测试二进制不含 app / runengine_test 的 init：自装文件围栏（AtomicWriteFile / 锁）。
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
	runengine.FileLockSubjectAt = filetools.FileLockSubject
	runengine.DedupSortedKeysAt = filetools.DedupSortedKeys
	runengine.PgLockKeyAt = filetools.PgLockKey
	runengine.LockDirForAt = filetools.LockDirFor
	runengine.LockPathForAt = filetools.LockPathFor
	runengine.LockPathsAt = filetools.LockPaths
	runengine.LockPathsCtxAt = filetools.LockPathsCtx
	runengine.FingerprintOfAt = filetools.FingerprintOf
	runengine.NewFileBaselineAt = filetools.NewFileBaseline
	runengine.WithFileBaselineAt = filetools.WithFileBaseline
	runengine.FileBaselineFromAt = filetools.FileBaselineFrom
	runengine.NewWriteFileToolAt = filetools.NewWriteFileTool
	runengine.NewReadTextFileToolAt = filetools.NewReadTextFileTool
	runengine.NewReadFileToolAt = filetools.NewReadFileTool
	runengine.NewEditFileToolAt = filetools.NewEditFileTool
	runengine.NewMoveFileToolAt = filetools.NewMoveFileTool
	runengine.NewCreateDirectoryToolAt = filetools.NewCreateDirectoryTool
	runengine.NewListDirectoryToolAt = filetools.NewListDirectoryTool
	runengine.NewDirectoryTreeToolAt = filetools.NewDirectoryTreeTool
	runengine.NewGetFileInfoToolAt = filetools.NewGetFileInfoTool
	runengine.NewSearchFilesToolAt = filetools.NewSearchFilesTool
	runengine.NewReadMediaFileToolAt = filetools.NewReadMediaFileTool
	runengine.ResolveReadMediaPathAt = filetools.ResolveReadMediaPath
	runengine.ResolveToolReadPathAt = filetools.ResolveToolReadPath
}
