package runengine

import "strings"

// sandboxDenied 是跨后端统一的「围栏拒绝」判据（原在 linux_sandbox_test.go，
// 随沙箱域搬走后 bashfence / skillfence 仍要用）：
//   - seatbelt：Operation not permitted
//   - bwrap 未挂载的路径：No such file or directory
//   - bwrap 只读挂载的写：Read-only file system / Permission denied
func sandboxDenied(out string) bool {
	for _, s := range []string{"not permitted", "No such file or directory", "Read-only file system", "Permission denied"} {
		if strings.Contains(out, s) {
			return true
		}
	}
	return false
}
