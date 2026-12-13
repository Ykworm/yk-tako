package nettools_test

import (
	"yk-tako-eino/internal/filetools"
	"yk-tako-eino/internal/runengine"
)

// 联网工具测试二进制不含 app init：自装文件围栏路径口（JobRootMediaPathResolver 经此）。
func init() {
	runengine.ResolveInWorkspaceAt = filetools.ResolveInWorkspace
	runengine.ResolveReadMediaPathAt = filetools.ResolveReadMediaPath
	runengine.ResolveToolReadPathAt = filetools.ResolveToolReadPath
}
