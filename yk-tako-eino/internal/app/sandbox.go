// 本文件：沙箱与工具根域（internal/sandbox）在组合根这一侧的装配。
//
// 内核不 import 域。围栏 / PATH / 工具根路由 / PII 在 WireSandbox 与 init 里接线。
package app

import (
	"context"
	"os/exec"
	"syscall"
	"time"

	"github.com/cloudwego/eino/components/tool"

	"yk-tako-eino/internal/runengine"
	"yk-tako-eino/internal/sandbox"
)

func init() {
	wireSandboxFuncs()
}

func wireSandboxFuncs() {
	runengine.StartBashAt = sandbox.StartBash
	runengine.SandboxWrapAt = sandbox.SandboxWrap
	runengine.CommandInsideRootAt = sandbox.CommandInsideRoot
	runengine.SandboxAvailableAt = sandbox.SandboxAvailable
	runengine.SandboxStatusAt = sandbox.SandboxStatus
	runengine.GitSandboxEnvAt = sandbox.GitSandboxEnv
	runengine.SubprocessPathAt = sandbox.SubprocessPath
	runengine.ToolsRootForAt = sandbox.ToolsRootFor
	runengine.LookPathInAt = sandbox.LookPathIn
	runengine.TenantRootForAt = sandbox.TenantRootFor
	runengine.ToolsDirForAt = sandbox.ToolsDirFor
	runengine.WithExtraWriteRootsAt = sandbox.WithExtraWriteRoots
	runengine.KillProcessGroupAt = sandbox.KillProcessGroup
	runengine.ProcGroupAttrAt = sandbox.ProcGroupAttr
	runengine.MaskPIIAt = sandbox.MaskPII
	runengine.MaskPIIKeepUserMaskedAt = sandbox.MaskPIIKeepUserMasked
	runengine.HasSecretPIIAt = sandbox.HasSecretPII
	runengine.WrapPIIToolAt = sandbox.WrapPIITool
}

// toolHost 把 *Store/*Server 摊成 sandbox.ToolHost（域测试与边界扫描看不到这两个类型）。
type toolHost struct {
	mediaRoot string
	store     *runengine.Store
	server    *runengine.Server
}

func (h toolHost) MediaRoot() string { return h.mediaRoot }

func (h toolHost) TenantQuota(ctx context.Context, tenantID string) (int, int, int64, int64, error) {
	return h.store.TenantQuota(ctx, tenantID)
}

func (h toolHost) ReserveStorage(ctx context.Context, tenantID string, adding, maxBytes int64, used func() int64) (func(), error) {
	return h.store.ReserveStorage(ctx, tenantID, adding, maxBytes, used)
}

func (h toolHost) WithSkillLock(ctx context.Context, tenantID string, globalExclusive bool, fn func() error) error {
	return h.store.WithSkillLock(ctx, tenantID, globalExclusive, fn)
}

func (h toolHost) PublishToolsChanged(ctx context.Context, tenantID, name string) {
	h.server.PublishToolsChanged(ctx, tenantID, name)
}

func (h toolHost) DirectoryBytes(root string) int64 { return runengine.DirectoryBytes(root) }

func (h toolHost) SweepTempDirs(root string, now time.Time) { runengine.SweepTempDirs(root, now) }

func (h toolHost) SweepTempDirsKeeping(root string, now time.Time, keepStaging string) {
	runengine.SweepTempDirsKeeping(root, now, keepStaging)
}

func (h toolHost) StagingKeep(root, staging string) string {
	return runengine.StagingKeep(root, staging)
}

// WireSandbox 装配工具根 3 条路由与（dev 模式下）PII 探针。
// 要在 NewServer 之后调用。函数注入点已在 init 里装好。
func WireSandbox(store *runengine.Store, srv *runengine.Server) {
	if store == nil || srv == nil {
		return
	}
	api := sandbox.NewAPI(toolHost{
		mediaRoot: srv.MediaRoot(),
		store:     store,
		server:    srv,
	})
	runengine.ToolRoutes = api
}

// 下面几个符号只为让 goimports / 编译器确认注入签名与域导出逐字同型。
var (
	_ func(context.Context, string, string, time.Duration, bool) (*exec.Cmd, func(), bool, context.Context, error) = sandbox.StartBash
	_ func(*exec.Cmd, string) (*exec.Cmd, error)                                                                   = sandbox.SandboxWrap
	_ func() *syscall.SysProcAttr                                                                                  = sandbox.ProcGroupAttr
	_ func(tool.BaseTool) tool.BaseTool                                                                            = sandbox.WrapPIITool
)
