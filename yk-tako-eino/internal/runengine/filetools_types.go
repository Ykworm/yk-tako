// filetools_types.go 是文件围栏域搬走后仍留在内核的类型与常量。
//
// 理由：
//   - mediaDirName / mediaMaxBytes：export_aliases 与 server / pdftool 入边；媒体域也经别名读。
//   - lock* / errLockTimeout：export_aliases 与 product_api 入边。
//   - Fingerprint：product_api 直接读字段与 Weak；域实现指纹函数，类型留内核以免内核 import 域。
//   - FileLocker：编排 / 记忆 / 项目迁移入边重；接口由内核声明，域实现经注入点回灌。
//   - readTextFileInput / mediaMimeByExt：product_api / server / artifact 入边。
package runengine

import (
	"context"
	"errors"
	"time"
)

const (
	// mediaDirName 是 workspace 根下的媒体目录；占位行里的 path 相对 workspace 根。
	// 媒体域经导出别名 MediaDirName 读同一个值。
	mediaDirName = ".media"
	// mediaMaxBytes 是单文件上限：入口图与 read_media_file、read_pdf_text 同值引用。
	mediaMaxBytes = 5 << 20
)

// lockWaitInterval / lockTimeout 是取锁的轮询节奏与上限（域 flock 与内核别名共用）。
const (
	lockWaitInterval = 20 * time.Millisecond
	lockTimeout      = 30 * time.Second
)

// errLockTimeout 是拿不到写锁的哨兵错误（文案在工具层给模型）。
var errLockTimeout = errors.New("file lock timeout")

// Fingerprint 是一个文件此刻的样子（内容级 sha256；大文件降级为 mtime+size）。
type Fingerprint struct {
	Mtime  time.Time `json:"mtime"`
	Size   int64     `json:"size"`
	SHA256 string    `json:"sha256"` // 空 = 降级（弱判据）
}

func (fp Fingerprint) weak() bool { return fp.SHA256 == "" }

// Weak 是 weak 的导出名（域包与跨包调用方用）。
func (fp Fingerprint) Weak() bool { return fp.weak() }

func (fp Fingerprint) equal(other Fingerprint) bool {
	if fp.SHA256 != "" && other.SHA256 != "" {
		return fp.SHA256 == other.SHA256
	}
	return fp.Mtime.Equal(other.Mtime) && fp.Size == other.Size
}

// Equal 是 equal 的导出名（域包用）。
func (fp Fingerprint) Equal(other Fingerprint) bool { return fp.equal(other) }

// FileLocker 是跨副本（或本机）文件写锁。
type FileLocker interface {
	// Lock 按固定顺序取这些逻辑键的排它锁，返回释放函数。
	Lock(ctx context.Context, keys []string) (release func(), err error)
}

// readTextFileInput 是 read_text_file / dev 读口的入参 schema（product_api 绑定同一份）。
type readTextFileInput struct {
	Path   string `json:"path" jsonschema:"description=相对 workspace 根的路径（POSIX 风格，如 notes/todo.txt）"`
	Offset *int   `json:"offset,omitempty" jsonschema:"description=从第几行开始读（1-based，默认 1）"`
	Limit  *int   `json:"limit,omitempty" jsonschema:"description=本次最多读多少行（默认 2000、上限 2000）"`
}

// ReadTextFileInput 是 readTextFileInput 的导出名（域 InferTool 与内核共用同一形状）。
type ReadTextFileInput = readTextFileInput

// mediaMimeByExt 是 read_media_file / 产物下载的扩展名→MIME 表。
var mediaMimeByExt = map[string]string{
	".png": "image/png", ".jpg": "image/jpeg", ".jpeg": "image/jpeg", ".gif": "image/gif",
	".webp": "image/webp", ".bmp": "image/bmp", ".svg": "image/svg+xml",
	".pdf": "application/pdf", ".mp3": "audio/mpeg", ".wav": "audio/wav", ".mp4": "video/mp4",
}
