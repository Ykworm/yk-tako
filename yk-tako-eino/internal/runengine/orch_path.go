package runengine

import "path/filepath"

// SamePath 比较两个路径是否指向同一处（与域 git samePath 同算法）。
func SamePath(a, b string) bool {
	ra, err := filepath.EvalSymlinks(a)
	if err != nil {
		ra = filepath.Clean(a)
	}
	rb, err := filepath.EvalSymlinks(b)
	if err != nil {
		rb = filepath.Clean(b)
	}
	return ra == rb
}

func samePath(a, b string) bool { return SamePath(a, b) }
