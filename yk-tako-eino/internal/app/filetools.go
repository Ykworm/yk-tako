// 本文件：文件围栏域（internal/filetools）在组合根这一侧的装配。
package app

import (
	"context"
	"os"
	"time"

	"github.com/cloudwego/eino/components/tool"
	"gorm.io/gorm"

	"yk-tako-eino/internal/filetools"
	"yk-tako-eino/internal/runengine"
)

func init() {
	wireFiletoolsFuncs()
}

func wireFiletoolsFuncs() {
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
	runengine.TenantKeyFromAt = filetools.TenantKeyFrom

	runengine.FingerprintOfAt = filetools.FingerprintOf
	runengine.FingerprintHashMaxBytesAt = filetools.FingerprintHashMaxBytes
	runengine.NewFileBaselineAt = filetools.NewFileBaseline
	runengine.WithFileBaselineAt = filetools.WithFileBaseline
	runengine.FileBaselineFromAt = filetools.FileBaselineFrom
	runengine.LockDirForAt = filetools.LockDirFor
	runengine.LockPathForAt = filetools.LockPathFor
	runengine.LockPathsAt = filetools.LockPaths
	runengine.LockPathsCtxAt = filetools.LockPathsCtx

	runengine.ResolveReadMediaPathAt = filetools.ResolveReadMediaPath
	runengine.ResolveToolReadPathAt = filetools.ResolveToolReadPath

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

	runengine.AttachFiletools = WireFiletools
}

// WireFiletools 装配文件围栏域注入点（init 已装；给测试重绑用）。
func WireFiletools(store *runengine.Store, srv *runengine.Server) {
	_ = store
	_ = srv
	wireFiletoolsFuncs()
}

// 编译期核对注入签名与域导出逐字同型。
var (
	_ func(string, []byte, os.FileMode) error                                                       = filetools.AtomicWriteFile
	_ func(context.Context, runengine.WorkspaceVisibleFunc, string, string, string) (string, error) = filetools.ResolveReadMediaPath
	_ func(func(context.Context, string) (string, error)) (tool.BaseTool, error)                    = filetools.NewReadMediaFileTool
)
