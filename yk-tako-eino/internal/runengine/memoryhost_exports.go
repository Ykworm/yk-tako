// memoryhost_exports.go 是记忆宿主域要用的内核导出（结构重组第 9 步）。
package runengine

import (
	"context"

	"github.com/gin-gonic/gin"
)

// ScopeActive 判断范围是否有效。
func ScopeActive(sc DataScope) bool { return scopeActive(sc) }

// PrincipalPresentFromCtx 取身份：principal 在 ctx 里就算有，不要求 UserID 非空
// （与旧 ReadMemoryViewer 同口径；PrincipalFromCtx 要求 UserID 非空）。
func PrincipalPresentFromCtx(ctx context.Context) (Principal, bool) {
	p, ok := ctx.Value(principalKey).(principal)
	return p, ok
}

// WorkspaceRefFromCtx 取作业目录引用：不要求 Root 非空（记忆 viewer 要的是 WorkspaceID；
// WorkspaceFrom / workspaceFrom 要求 Root 非空，给文件工具用）。
func WorkspaceRefFromCtx(ctx context.Context) (WorkspaceRef, bool) {
	ref, ok := ctx.Value(workspaceKey).(WorkspaceRef)
	return ref, ok
}

// FileLockerFrom 从 ctx 取写锁提供者。
func FileLockerFrom(ctx context.Context) FileLocker { return fileLockerFrom(ctx) }

// LockDirFor 算本机 flock 目录。
func LockDirFor(ctx context.Context, root string) string { return lockDirFor(ctx, root) }

// LockPathsCtx 按路径列表取锁。
func LockPathsCtx(ctx context.Context, lockDir string, paths []string) (func(), error) {
	return lockPathsCtx(ctx, lockDir, paths)
}

// BindMemoryContext 把请求绑到记忆观测 scope。
func (s *Server) BindMemoryContext(c *gin.Context) (ok bool, forbiddenHandled bool) {
	return s.memoryContext(c)
}

// MemoryPipelineOnly 是 pipeline 观测口的模式守卫。
func (s *Server) MemoryPipelineOnly(c *gin.Context) bool {
	return s.memoryPipelineOnly(c)
}

// MemoryPortsOf 读 Store 上已装配的记忆口。
func (s *Store) MemoryPortsOf() MemoryPorts {
	if s == nil {
		return MemoryPorts{}
	}
	return s.memPorts
}
