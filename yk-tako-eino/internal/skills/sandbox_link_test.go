package skills

// 域测试不经 app init：技能依赖检查走 runengine.LookPathIn / SubprocessPath，
// 须把沙箱域接到注入点（与内核 sandbox_link_test、tenant helpers_test 同款）。
// 生产 skills 不 import sandbox（域↔域不互相 import）。

import (
	"yk-tako-eino/internal/runengine"
	"yk-tako-eino/internal/sandbox"
)

func init() {
	runengine.SubprocessPathAt = sandbox.SubprocessPath
	runengine.LookPathInAt = sandbox.LookPathIn
	runengine.TenantRootForAt = sandbox.TenantRootFor
	runengine.ToolsDirForAt = sandbox.ToolsDirFor
	runengine.ToolsRootForAt = sandbox.ToolsRootFor
}
