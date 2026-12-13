package dialogue

// dialogue 测试二进制不包含 runengine_test / app 的 init，PII 注入点默认 nil。
// 本文件把沙箱域的 MaskPII 指到内核注入点，避免脱敏变成空操作。

import (
	"yk-tako-eino/internal/runengine"
	"yk-tako-eino/internal/sandbox"
)

func init() {
	runengine.MaskPIIAt = sandbox.MaskPII
	runengine.MaskPIIKeepUserMaskedAt = sandbox.MaskPIIKeepUserMasked
	runengine.HasSecretPIIAt = sandbox.HasSecretPII
	runengine.WrapPIIToolAt = sandbox.WrapPIITool
}
