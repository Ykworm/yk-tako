package orchestration

// 域 FS / 验证命令测试需要沙箱注入；与 runengine/sandbox_link_test.go 同装。

import (
	"yk-tako-eino/internal/runengine"
	"yk-tako-eino/internal/sandbox"
)

func init() {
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
