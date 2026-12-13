package runengine

// media_ports.go — 媒体域（internal/media）迁出后留在内核的接缝。内核不 import 媒体域：
// 这里只有声明与薄封装，实现全在 internal/media，由 app 在 init 里指过来（nil = 未装配）。
//
// 三样东西：
//  1. 五个注入点——入口落盘、占位 path 解析、工具回执占位、图片 token 标价、发送侧包壳；
//  2. MediaSendBox——媒体域要的 run 级发送记账面（实现者是 *foldBox）；
//  3. 媒体域单测搭 ctx 用的三个薄封装（NewFoldBox / WithFoldBox / WithRunProfile）。
//
// nil = 未装配时各调用点的行为（生产由 app 装配，走不到）：
//   - IngestImagesAt 为 nil：postRuns 收图分支回 500，不落盘、不建 run；
//   - ParseSessionMediaPath 为 nil：getMedia 回 404「媒体路径不对」；read_media_file / read_pdf_text
//     的工作区分支不命中，路径按作业根相对路径解析（仍在作业根的路径解析之内，但不做工作区可见性检查）。
//   - MediaReceiptPlaceholder 为 nil：read_media_file 工具回错误；
//   - AnnotateMediaTokens 为 nil：跳过标价，行上 MediaTokens 保持原值；
//   - NewMediaRestoreHandler 为 nil：worker 不挂发送侧包壳（链与 TAKO_MEDIA_SEND=off 相同）。

import (
	"context"

	"github.com/cloudwego/eino/adk"
)

// 注入点：app 在 init 里把它们指到 internal/media 的实现。
var (
	// IngestImagesAt 校验并落盘一批入口图，返回拼好的占位行块（doc/32 A1）。
	IngestImagesAt func(mediaDir string, images []PostImage, seqStart int, relPrefix string, quota func(int) (func(), error)) (string, error)
	// ParseSessionMediaPath 把占位 path 收成「工作区 id + 工作区目录内的相对路径」。
	ParseSessionMediaPath func(path string) (wid, rel string, ok bool)
	// MediaReceiptPlaceholder 渲染 read_media_file 的回执占位（doc/32 A3）。
	MediaReceiptPlaceholder func(relPath, mime string, size int, shaHex string) string
	// AnnotateMediaTokens 给这一枪还会发出去的图标图片 token（doc/32 A3-5）。
	AnnotateMediaTokens func(ctx context.Context, rows []ModelMessage, box MediaSendBox, resolve func(context.Context, string) (string, error))
	// NewMediaRestoreHandler 造发送侧包壳；resolve 是内核的路径闸（readMediaPathResolver）。
	NewMediaRestoreHandler func(resolve func(context.Context, string) (string, error)) adk.ChatModelAgentMiddleware
)

// MediaSendBox 是媒体域要的 run 级发送记账（doc/32 A3-2/A3-3）。实现者是内核的 *foldBox。
// 媒体域直接用这个类型（域内叫 SendBox，是它的别名）：注入点变量的类型必须与域导出函数的签名
// 逐字同型，而函数类型要求参数类型完全相同，所以这条接缝上的接口只能由内核声明。
// 记账号的 5 个字段仍留在 foldBox 里（已知债务）：它们与折叠容器的同一把锁共生，
// 后续可经注入的 box 工厂整体搬进媒体域。
type MediaSendBox interface {
	Session() SessionID
	Run() RunID
	ToolMediaSent(id string) bool
	NoteToolMediaPending(id string)
	UserMediaSent() bool
	NoteUserMediaPending()
	CommitMediaSend()
	CachedMediaTokens(path, sha string) (int, bool)
	RememberMediaTokens(path, sha string, n int)
}

// MediaSendBoxOf 把 *foldBox 收成接口；b 为 nil 时返回**无类型 nil 接口**——调用方靠
// `box == nil` 判「旁路调用没有容器」，带类型的 nil 会让这个判断失效并在方法里解引用空指针。
func MediaSendBoxOf(b *foldBox) MediaSendBox {
	if b == nil {
		return nil
	}
	return b
}

// MediaSendBoxFrom 从 ctx 取这场 run 的记账容器；缺失返回无类型 nil 接口。
func MediaSendBoxFrom(ctx context.Context) MediaSendBox {
	return MediaSendBoxOf(foldBoxFrom(ctx))
}

// Session / Run 给媒体域打日志用（两个字段建箱后不再变，无锁读）。
func (b *foldBox) Session() SessionID { return b.session }
func (b *foldBox) Run() RunID         { return b.run }

// UserMediaPending / ToolMediaPending 只给测试读记账中间态（生产只经 MediaSendBox 的已发送面）。
func (b *foldBox) UserMediaPending() bool {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return b.mediaPendingUser
}

func (b *foldBox) ToolMediaPending() []string {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return append([]string(nil), b.mediaPendingTools...)
}

// 媒体域单测搭 ctx 用的薄封装（生产在同包内直接用未导出的原名）。
func NewFoldBox(session SessionID, run RunID) *foldBox { return newFoldBox(session, run) }

func WithFoldBox(ctx context.Context, b *foldBox) context.Context { return withFoldBox(ctx, b) }

func WithRunProfile(ctx context.Context, p *RunProfile) context.Context {
	return withRunProfile(ctx, p)
}
