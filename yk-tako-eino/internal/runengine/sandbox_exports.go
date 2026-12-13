// sandbox_exports.go 是沙箱域要用的内核导出薄封装（结构重组第 4 步）。
// 实现仍在原文件的未导出名；这里只抬一层给 internal/sandbox 用。
package runengine

import (
	"context"
	"time"

	"github.com/gin-gonic/gin"
)

// SkillReadRoots 是 startBash 拼围栏要的那份只读根（技能盒子里登记过的；经注入点）。
func SkillReadRoots(ctx context.Context) []string { return skillReadRoots(ctx) }

// TenantRootFromCtx 从 ctx 的 WorkspaceRef 取租户根；没有就回空串。
func TenantRootFromCtx(ctx context.Context) string {
	if ref, ok := workspaceFrom(ctx); ok && ref.TenantRoot != "" {
		return ref.TenantRoot
	}
	return ""
}

// WithTenantScope 把租户 / 用户写进 ctx（工具根上传与删除用）。
func WithTenantScope(ctx context.Context, tenantID, userID string) context.Context {
	return withScope(ctx, dataScope{TenantID: tenantID, UserID: userID, Scope: "tenant"})
}

// SkillWriteError 造一个写路径失败（工具根删除与技能安装共用）。
func SkillWriteError(status, code int, msg string) *skillWriteErr {
	return skillWriteError(status, code, msg)
}

// WriteSkillWriteError 把写路径失败翻成信封。
func WriteSkillWriteError(c *gin.Context, err error) { writeSkillWriteError(c, err) }

// WithSkillLock 是技能 / 工具根写面的租户锁。
func (s *Store) WithSkillLock(ctx context.Context, tenantID string, globalExclusive bool, fn func() error) error {
	return s.withSkillLock(ctx, tenantID, globalExclusive, fn)
}

// DirectoryBytes 数目录下普通文件字节之和。
func DirectoryBytes(root string) int64 { return directoryBytes(root) }

// SweepTempDirs 清扫 root 下过期的 .staging / .trash。
func SweepTempDirs(root string, now time.Time) { sweepTempDirs(root, now) }

// SweepTempDirsKeeping 同上，但豁免指定 staging 目录名。
func SweepTempDirsKeeping(root string, now time.Time, keepStaging string) {
	sweepTempDirsKeeping(root, now, keepStaging)
}

// StagingKeep 从 staging 全路径取出目录名，供 SweepTempDirsKeeping 豁免。
func StagingKeep(root, staging string) string { return stagingKeep(root, staging) }

// PublishToolsChanged 发 tools_changed 事件（工具根上传 / 删除后）。
func (s *Server) PublishToolsChanged(ctx context.Context, tenantID, name string) {
	s.publishEvent(ctx, tenantID, eventToolsChanged, name)
}

// MediaRoot 是入口媒体与工具根共用的作业根（组合根装配工具根 API 时用）。
func (s *Server) MediaRoot() string {
	if s == nil {
		return ""
	}
	return s.mediaRoot
}
