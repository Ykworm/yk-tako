// 本文件：文件围栏域（internal/filetools）的注入点。
//
// 内核不 import 域：路径牢笼、原子写、文件锁、指纹基准、读窗、F 系列工具经这里的
// 包级变量接进来（nil = 未装配）。组合根 internal/app/filetools.go 装配。
//
// fileops.go 有意留内核：compact / midfold / skillops 入边重（同 skillops 留内核）。
// hashFile / runGit 已在第 7 步抽到 hashfile.go / gitexec.go，本步不搬。
package runengine

import (
	"context"
	"errors"
	"os"
	"time"

	"github.com/cloudwego/eino/components/tool"
	"gorm.io/gorm"
)

var errFiletoolsNotWired = errors.New("文件围栏域未装配")

// WorkspaceVisibleFunc 是 resolveReadMediaPath 要的「工作区是否对当前人可见」回调。
// 内核用 *Store.VisibleWorkspace 填；域测试可塞假实现。签名不带 *Store。
type WorkspaceVisibleFunc func(ctx context.Context, wid, tenantID, userID string) error

// ── 注入点 ────────────────────────────────────────────────────────────────

var (
	AtomicWriteFileAt func(path string, content []byte, perm os.FileMode) error
	SyncDirAt         func(dir string)

	ResolveInWorkspaceAt func(root, path string) (string, error)

	NewPGFileLockerAt    func(db *gorm.DB, timeout time.Duration) FileLocker
	NewFlockFileLockerAt func(root string) FileLocker
	NewChainFileLockerAt func(pg, local FileLocker) FileLocker
	WithFileLockerAt     func(ctx context.Context, l FileLocker) context.Context
	FileLockerFromAt     func(ctx context.Context) FileLocker
	LockFilePathsAt      func(ctx context.Context, root string, paths []string) (func(), error)
	FileLockSubjectAt    func(absPath string) string
	DedupSortedKeysAt    func(keys []string) []string
	PgLockKeyAt          func(tenant, subject string) string
	TenantKeyFromAt      func(ctx context.Context) string

	FingerprintOfAt           func(path string) (Fingerprint, error)
	FingerprintHashMaxBytesAt func() int64
	NewFileBaselineAt         func() FileBaseline
	WithFileBaselineAt        func(ctx context.Context, b FileBaseline) context.Context
	FileBaselineFromAt        func(ctx context.Context) FileBaseline
	LockDirForAt              func(ctx context.Context, root string) string
	LockPathForAt             func(lockDir, absPath string) string
	LockPathsAt               func(lockDir string, paths []string) (func(), error)
	LockPathsCtxAt            func(ctx context.Context, lockDir string, paths []string) (func(), error)

	ResolveReadMediaPathAt func(ctx context.Context, visible WorkspaceVisibleFunc, fallbackRoot, rootBase, path string) (string, error)
	ResolveToolReadPathAt  func(ctx context.Context, fallbackRoot, path string) (string, error)

	NewWriteFileToolAt       func(root string) (tool.BaseTool, error)
	NewReadTextFileToolAt    func(root string) (tool.BaseTool, error)
	NewReadFileToolAt        func(root string) (tool.BaseTool, error)
	NewEditFileToolAt        func(root string) (tool.BaseTool, error)
	NewMoveFileToolAt        func(root string) (tool.BaseTool, error)
	NewCreateDirectoryToolAt func(root string) (tool.BaseTool, error)
	NewListDirectoryToolAt   func(root string) (tool.BaseTool, error)
	NewDirectoryTreeToolAt   func(root string) (tool.BaseTool, error)
	NewGetFileInfoToolAt     func(root string) (tool.BaseTool, error)
	NewSearchFilesToolAt     func(root string) (tool.BaseTool, error)
	NewReadMediaFileToolAt   func(resolve func(context.Context, string) (string, error)) (tool.BaseTool, error)
)

// FileBaseline 是「某个 agent 读到的是哪一版」的基准表（run 级）。
// 接口由内核声明，域实现；方法集与域 fileBaseline 对齐。
type FileBaseline interface {
	Get(agent, path string) (Fingerprint, bool)
	Set(agent, path string, fp Fingerprint)
}

// AttachFiletools 由组合根赋成 WireFiletools；内核测试造完库后可调。
var AttachFiletools func(store *Store, srv *Server)

// ── 薄封装：保持旧名，内核调用方零改动 ───────────────────────────────────

func AtomicWriteFile(path string, content []byte, perm os.FileMode) error {
	if AtomicWriteFileAt == nil {
		return errFiletoolsNotWired
	}
	return AtomicWriteFileAt(path, content, perm)
}

func syncDir(dir string) {
	if SyncDirAt != nil {
		SyncDirAt(dir)
	}
}

func resolveInWorkspace(root, path string) (string, error) {
	if ResolveInWorkspaceAt == nil {
		return "", errFiletoolsNotWired
	}
	return ResolveInWorkspaceAt(root, path)
}

func newPGFileLocker(db *gorm.DB, timeout time.Duration) FileLocker {
	if NewPGFileLockerAt == nil {
		return nil
	}
	return NewPGFileLockerAt(db, timeout)
}

func newFlockFileLocker(root string) FileLocker {
	if NewFlockFileLockerAt == nil {
		return nil
	}
	return NewFlockFileLockerAt(root)
}

func newChainFileLocker(pg, local FileLocker) FileLocker {
	if NewChainFileLockerAt == nil {
		return nil
	}
	return NewChainFileLockerAt(pg, local)
}

// WithFileLocker 把写锁提供者挂进 ctx。
func WithFileLocker(ctx context.Context, l FileLocker) context.Context {
	if WithFileLockerAt == nil {
		return ctx
	}
	return WithFileLockerAt(ctx, l)
}

func fileLockerFrom(ctx context.Context) FileLocker {
	if FileLockerFromAt == nil {
		return nil
	}
	return FileLockerFromAt(ctx)
}

func lockFilePaths(ctx context.Context, root string, paths []string) (func(), error) {
	if LockFilePathsAt == nil {
		return nil, errFiletoolsNotWired
	}
	return LockFilePathsAt(ctx, root, paths)
}

func fileLockSubject(absPath string) string {
	if FileLockSubjectAt == nil {
		return absPath
	}
	return FileLockSubjectAt(absPath)
}

// DedupSortedKeys 去重并按字典序排序。
func DedupSortedKeys(keys []string) []string {
	if DedupSortedKeysAt == nil {
		return keys
	}
	return DedupSortedKeysAt(keys)
}

// PgLockKey 造 PG advisory lock 的文本键。
func PgLockKey(tenant, subject string) string {
	if PgLockKeyAt == nil {
		return tenant + "|" + subject
	}
	return PgLockKeyAt(tenant, subject)
}

func tenantKeyFrom(ctx context.Context) string {
	if TenantKeyFromAt == nil {
		return ""
	}
	return TenantKeyFromAt(ctx)
}

func fingerprintOf(path string) (Fingerprint, error) {
	if FingerprintOfAt == nil {
		return Fingerprint{}, errFiletoolsNotWired
	}
	return FingerprintOfAt(path)
}

// NewFileBaseline 造空基准表。
func NewFileBaseline() FileBaseline {
	if NewFileBaselineAt == nil {
		return nil
	}
	return NewFileBaselineAt()
}

// WithFileBaseline 把基准表挂进 ctx。
func WithFileBaseline(ctx context.Context, b FileBaseline) context.Context {
	if WithFileBaselineAt == nil {
		return ctx
	}
	return WithFileBaselineAt(ctx, b)
}

func fileBaselineFrom(ctx context.Context) FileBaseline {
	if FileBaselineFromAt == nil {
		return nil
	}
	return FileBaselineFromAt(ctx)
}

func lockDirFor(ctx context.Context, root string) string {
	if LockDirForAt == nil {
		return ""
	}
	return LockDirForAt(ctx, root)
}

func lockPathFor(lockDir, absPath string) string {
	if LockPathForAt == nil {
		return ""
	}
	return LockPathForAt(lockDir, absPath)
}

func lockPaths(lockDir string, paths []string) (func(), error) {
	if LockPathsAt == nil {
		return nil, errFiletoolsNotWired
	}
	return LockPathsAt(lockDir, paths)
}

func lockPathsCtx(ctx context.Context, lockDir string, paths []string) (func(), error) {
	if LockPathsCtxAt == nil {
		return nil, errFiletoolsNotWired
	}
	return LockPathsCtxAt(ctx, lockDir, paths)
}

func resolveReadMediaPath(ctx context.Context, store *Store, fallbackRoot, rootBase, path string) (string, error) {
	if ResolveReadMediaPathAt == nil {
		return "", errFiletoolsNotWired
	}
	var visible WorkspaceVisibleFunc
	if store != nil {
		visible = func(ctx context.Context, wid, tenantID, userID string) error {
			_, err := store.VisibleWorkspace(ctx, wid, tenantID, userID)
			return err
		}
	}
	return ResolveReadMediaPathAt(ctx, visible, fallbackRoot, rootBase, path)
}

func resolveToolReadPath(ctx context.Context, fallbackRoot, path string) (string, error) {
	if ResolveToolReadPathAt == nil {
		return "", errFiletoolsNotWired
	}
	return ResolveToolReadPathAt(ctx, fallbackRoot, path)
}

func readMediaPathResolver(store *Store, fallbackRoot, rootBase string) func(context.Context, string) (string, error) {
	return func(ctx context.Context, path string) (string, error) {
		return resolveReadMediaPath(ctx, store, fallbackRoot, rootBase, path)
	}
}

// JobRootMediaPathResolver 造「只在作业根里解析」的媒体路径口（签名不带 *Store）。
func JobRootMediaPathResolver(root string) func(context.Context, string) (string, error) {
	return readMediaPathResolver(nil, root, root)
}

// NewWriteFileTool 造 write_file。
func NewWriteFileTool(root string) (tool.BaseTool, error) {
	if NewWriteFileToolAt == nil {
		return nil, errFiletoolsNotWired
	}
	return NewWriteFileToolAt(root)
}

// NewReadTextFileTool 造 read_text_file。
func NewReadTextFileTool(root string) (tool.BaseTool, error) {
	if NewReadTextFileToolAt == nil {
		return nil, errFiletoolsNotWired
	}
	return NewReadTextFileToolAt(root)
}

// NewReadFileTool 造 read_file。
func NewReadFileTool(root string) (tool.BaseTool, error) {
	if NewReadFileToolAt == nil {
		return nil, errFiletoolsNotWired
	}
	return NewReadFileToolAt(root)
}

// NewEditFileTool 造 edit_file。
func NewEditFileTool(root string) (tool.BaseTool, error) {
	if NewEditFileToolAt == nil {
		return nil, errFiletoolsNotWired
	}
	return NewEditFileToolAt(root)
}

func newMoveFileTool(root string) (tool.BaseTool, error) {
	if NewMoveFileToolAt == nil {
		return nil, errFiletoolsNotWired
	}
	return NewMoveFileToolAt(root)
}

func newCreateDirectoryTool(root string) (tool.BaseTool, error) {
	if NewCreateDirectoryToolAt == nil {
		return nil, errFiletoolsNotWired
	}
	return NewCreateDirectoryToolAt(root)
}

// NewListDirectoryTool 造 list_directory。
func NewListDirectoryTool(root string) (tool.BaseTool, error) {
	if NewListDirectoryToolAt == nil {
		return nil, errFiletoolsNotWired
	}
	return NewListDirectoryToolAt(root)
}

// NewDirectoryTreeTool 造 directory_tree。
func NewDirectoryTreeTool(root string) (tool.BaseTool, error) {
	if NewDirectoryTreeToolAt == nil {
		return nil, errFiletoolsNotWired
	}
	return NewDirectoryTreeToolAt(root)
}

// NewGetFileInfoTool 造 get_file_info。
func NewGetFileInfoTool(root string) (tool.BaseTool, error) {
	if NewGetFileInfoToolAt == nil {
		return nil, errFiletoolsNotWired
	}
	return NewGetFileInfoToolAt(root)
}

// NewSearchFilesTool 造 search_files。
func NewSearchFilesTool(root string) (tool.BaseTool, error) {
	if NewSearchFilesToolAt == nil {
		return nil, errFiletoolsNotWired
	}
	return NewSearchFilesToolAt(root)
}

// NewReadMediaFileTool 造 read_media_file（内核侧仍收 *Store，域侧只收 resolve）。
func NewReadMediaFileTool(store *Store, root string) (tool.BaseTool, error) {
	if NewReadMediaFileToolAt == nil {
		return nil, errFiletoolsNotWired
	}
	return NewReadMediaFileToolAt(readMediaPathResolver(store, root, root))
}
