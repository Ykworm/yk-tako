// filetools_exports.go 是文件围栏域要用的内核导出薄封装（结构重组第 8 步）。
package runengine

import (
	"context"
)

// ActiveRoot 取 ctx 上的作业根；没有就回 fallback。
func ActiveRoot(ctx context.Context, fallback string) string {
	return activeRoot(ctx, fallback)
}

// CallerNameFrom 取当前工具调用者名（root 挂空串，子代理 = 规格名）。
func CallerNameFrom(ctx context.Context) (string, bool) {
	return callerNameFrom(ctx)
}

// ProjectLayoutNeedsMigration 判断存量项目是否必须先跑迁移命令。
func ProjectLayoutNeedsMigration(root, tenantID, workspaceID string) (bool, error) {
	return projectLayoutNeedsMigration(root, tenantID, workspaceID)
}

// ResolveRuntimeReadPath 把 runtime/ 与历史 .tako 路径映射到项目运行资源区。
func ResolveRuntimeReadPath(ctx context.Context, ref WorkspaceRef, path string) (string, bool, error) {
	return resolveRuntimeReadPath(ctx, ref, path)
}

// MediaMimeByExt 查扩展名对应的 MIME；没有就空串。
func MediaMimeByExt(ext string) string {
	return mediaMimeByExt[ext]
}
