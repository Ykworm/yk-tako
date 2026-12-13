package project_test

import (
	"yk-tako-eino/internal/filetools"
	"yk-tako-eino/internal/runengine"
)

// 项目目录测试二进制不含 app / runengine_test 的 init：自装原子写。
func init() {
	runengine.AtomicWriteFileAt = filetools.AtomicWriteFile
	runengine.SyncDirAt = filetools.SyncDir
	runengine.ResolveInWorkspaceAt = filetools.ResolveInWorkspace
}
