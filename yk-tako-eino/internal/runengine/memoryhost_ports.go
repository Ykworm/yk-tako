// 本文件：记忆宿主域（internal/memoryhost）的注入点。
//
// 内核不 import 域。组合根 internal/app/memoryhost.go 装配（nil = 未装配，走内核回退）。
package runengine

import (
	"context"
	"io/fs"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

// MemoryRouteRegistrar 是记忆评测 / 诊断 HTTP 的注册口。
type MemoryRouteRegistrar interface {
	RegisterMemory(r gin.IRouter, authn gin.HandlerFunc)
	RegisterDevMemory(r gin.IRouter, authn gin.HandlerFunc)
	// 内核测试直接调 handler（不经 Router）时走这三口。
	PostRemember(c *gin.Context)
	PostBatch(c *gin.Context)
	PostClear(c *gin.Context)
}

// MemoryRoutes 由组合根赋成 memoryhost.API；nil = 评测/诊断条仍走 Server 方法（未接线）。
var MemoryRoutes MemoryRouteRegistrar

var (
	ReadMemoryViewerAt       func(ctx context.Context) MemoryViewer
	MemoryRunFromAt          func(ctx context.Context) (RunID, SessionID, int64, bool)
	MemoryEvidenceAtAt       func(ctx context.Context, db *gorm.DB, runID RunID, seq int64) (time.Time, bool, error)
	MemoryRunlogWindowAt     func(ctx context.Context, db *gorm.DB, runID RunID, seq int64, n int) ([]MemoryRunlogLine, error)
	MemoryRunlogTrajectoryAt func(ctx context.Context, db *gorm.DB, runID RunID) ([]MemoryRunlogLine, error)
	MemoryUserDirAt          func(root, tenantID, userID string) (string, error)
	MemoryProjectDirAt       func(root, tenantID, workspaceID string) (string, error)
	MemoryLockAt             func(ctx context.Context, root string, keys ...string) (func(), error)
	MemoryWriteAtomicAt      func(path string, data []byte, perm fs.FileMode) error
)

// AttachMemoryHost 由组合根赋成 WireMemoryHost。
var AttachMemoryHost func(store *Store, srv *Server)
