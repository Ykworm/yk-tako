// 本文件：沙箱与工具根域（internal/sandbox）的注入点。
//
// 内核不 import 域：围栏构造、子进程 PATH、工具根 HTTP、PII 打码经这里的包级变量接进来
// （nil = 未装配）。组合根 internal/app/sandbox.go 装配。
//
// bash.go（newBashTool / runBash）有意留内核：它调编排的 runBashJob，搬出会逼域持 *Store
// 或再开一层编排注入；围栏真身（startBash 等）在域里，经本文件薄封装给 bash / mcp / worker 用。
package runengine

import (
	"context"
	"errors"
	"os/exec"
	"syscall"
	"time"

	"github.com/cloudwego/eino/components/tool"
	"github.com/gin-gonic/gin"
)

var errSandboxNotWired = errors.New("沙箱域未装配")

// ToolRouteRegistrar 是工具根 3 条路由 +（可选）PII 探针的注册口。
type ToolRouteRegistrar interface {
	RegisterTools(r gin.IRouter, authn, admin gin.HandlerFunc)
	RegisterDevPii(r gin.IRouter, authn gin.HandlerFunc)
}

// ToolRoutes 是工具根 / PII 探针路由的注册口。nil = 未装配：这些路由不注册。
var ToolRoutes ToolRouteRegistrar

// bashDevTimeout 是 dev bash 的时长上限。值与域里 sandbox.BashDevTimeout 对齐；
// 留内核常量是为了 product_api 不经注入也能编译（装配前后同值）。
const bashDevTimeout = 4 * time.Second

// ── 围栏 / 子进程 PATH / 附加写根 ──────────────────────────────────────────

var (
	StartBashAt           func(ctx context.Context, workspace, command string, timeout time.Duration, requireSandbox bool) (*exec.Cmd, func(), bool, context.Context, error)
	SandboxWrapAt         func(cmd *exec.Cmd, root string) (*exec.Cmd, error)
	CommandInsideRootAt   func(command, root string) bool
	SandboxAvailableAt    func() bool
	SandboxStatusAt       func() string
	GitSandboxEnvAt       func() []string
	SubprocessPathAt      func(projectRoot, toolsRoot string) string
	ToolsRootForAt        func(ctx context.Context, workspaceDir string) string
	LookPathInAt          func(pathEnv, name string) (string, bool)
	TenantRootForAt       func(ctx context.Context, workspaceDir string) string
	ToolsDirForAt         func(tenantRoot string) string
	WithExtraWriteRootsAt func(ctx context.Context, roots []string) context.Context
	KillProcessGroupAt    func(pgid int64)
	ProcGroupAttrAt       func() *syscall.SysProcAttr
)

// ── PII ──────────────────────────────────────────────────────────────────

var (
	MaskPIIAt               func(text string) (string, []PIIHit)
	MaskPIIKeepUserMaskedAt func(text string) string
	HasSecretPIIAt          func(hits []PIIHit) bool
	WrapPIIToolAt           func(inner tool.BaseTool) tool.BaseTool
)

// 下面一组薄封装保持旧名：内核内 bash_job / mcp / worker / product_api / skilldeps /
// midfold / tools / dialogue 零改动。

func startBash(ctx context.Context, workspace, command string, timeout time.Duration, requireSandbox bool) (*exec.Cmd, func(), bool, context.Context, error) {
	if StartBashAt == nil {
		return nil, func() {}, false, nil, errSandboxNotWired
	}
	return StartBashAt(ctx, workspace, command, timeout, requireSandbox)
}

func sandboxWrap(cmd *exec.Cmd, root string) (*exec.Cmd, error) {
	if SandboxWrapAt == nil {
		return nil, errSandboxNotWired
	}
	return SandboxWrapAt(cmd, root)
}

// SandboxWrap 把一条命令包进当前后端（root 空 = 不包）。MCP 域经此用，不直接 import sandbox。
func SandboxWrap(cmd *exec.Cmd, root string) (*exec.Cmd, error) { return sandboxWrap(cmd, root) }

func commandInsideRoot(command, root string) bool {
	if CommandInsideRootAt == nil {
		return false
	}
	return CommandInsideRootAt(command, root)
}

// CommandInsideRoot 判定待执行命令是否落在围栏根内。MCP 域经此用。
func CommandInsideRoot(command, root string) bool { return commandInsideRoot(command, root) }

func sandboxAvailable() bool {
	if SandboxAvailableAt == nil {
		return false
	}
	return SandboxAvailableAt()
}

// SandboxStatus 供启动日志与诊断。
func SandboxStatus() string {
	if SandboxStatusAt == nil {
		return "none（沙箱域未装配）"
	}
	return SandboxStatusAt()
}

func gitSandboxEnv() []string {
	if GitSandboxEnvAt == nil {
		return nil
	}
	return GitSandboxEnvAt()
}

// SubprocessPath 给出子进程该用的 PATH。
func SubprocessPath(projectRoot, toolsRoot string) string {
	if SubprocessPathAt == nil {
		return ""
	}
	return SubprocessPathAt(projectRoot, toolsRoot)
}

// ToolsRootFor 给出本场 run 的工具根。
func ToolsRootFor(ctx context.Context, workspaceDir string) string {
	if ToolsRootForAt == nil {
		return ""
	}
	return ToolsRootForAt(ctx, workspaceDir)
}

func lookPathIn(pathEnv, name string) (string, bool) {
	if LookPathInAt == nil {
		return "", false
	}
	return LookPathInAt(pathEnv, name)
}

// LookPathIn 在 pathEnv 里找可执行文件（技能依赖检查用）。
func LookPathIn(pathEnv, name string) (string, bool) { return lookPathIn(pathEnv, name) }

func tenantRootFor(ctx context.Context, workspaceDir string) string {
	if TenantRootForAt == nil {
		return ""
	}
	return TenantRootForAt(ctx, workspaceDir)
}

// TenantRootFor 给出租户根（技能依赖 / PATH 用）。
func TenantRootFor(ctx context.Context, workspaceDir string) string {
	return tenantRootFor(ctx, workspaceDir)
}

func toolsDirFor(tenantRoot string) string {
	if ToolsDirForAt == nil {
		return ""
	}
	return ToolsDirForAt(tenantRoot)
}

// ToolsDirFor 给出租户工具根目录。
func ToolsDirFor(tenantRoot string) string { return toolsDirFor(tenantRoot) }

func withExtraWriteRoots(ctx context.Context, roots []string) context.Context {
	if WithExtraWriteRootsAt == nil || len(roots) == 0 {
		return ctx
	}
	return WithExtraWriteRootsAt(ctx, roots)
}

// KillProcessGroup 对整组发 SIGKILL。
func KillProcessGroup(pgid int64) {
	if KillProcessGroupAt != nil {
		KillProcessGroupAt(pgid)
	}
}

// ProcGroupAttr 让子进程自成进程组。
func ProcGroupAttr() *syscall.SysProcAttr {
	if ProcGroupAttrAt == nil {
		return &syscall.SysProcAttr{Setpgid: true}
	}
	return ProcGroupAttrAt()
}

// MaskPII 扫一遍文本，返回打码后的文本与命中列表。
func MaskPII(text string) (string, []PIIHit) {
	if MaskPIIAt == nil {
		return text, nil
	}
	return MaskPIIAt(text)
}

// MaskPIIKeepUserMasked 供模型输入侧用。
func MaskPIIKeepUserMasked(text string) string {
	if MaskPIIKeepUserMaskedAt == nil {
		return text
	}
	return MaskPIIKeepUserMaskedAt(text)
}

func hasSecretPII(hits []PIIHit) bool {
	if HasSecretPIIAt == nil {
		return false
	}
	return HasSecretPIIAt(hits)
}

// wrapPIITool 给工具结果套 PII 打码壳；未装配时原样返回（与「PII 关」同形）。
func wrapPIITool(inner tool.BaseTool) tool.BaseTool {
	if WrapPIIToolAt != nil {
		return WrapPIIToolAt(inner)
	}
	return inner
}
