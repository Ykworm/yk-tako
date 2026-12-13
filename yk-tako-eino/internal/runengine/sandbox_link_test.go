package runengine_test

// 内核包内测试（package runengine）看不见域包；本文件是外部测试包，在 init 里把
// 沙箱域的装配口接到注入点上——与 media_link_test / modelhost_link_test 同款。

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
