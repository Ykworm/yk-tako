// 本文件：记忆宿主域（internal/memoryhost）在组合根这一侧的装配。
package app

import (
	"context"

	"github.com/gin-gonic/gin"

	"yk-tako-eino/internal/memoryhost"
	"yk-tako-eino/internal/runengine"
)

func init() {
	wireMemoryHostFuncs()
}

func wireMemoryHostFuncs() {
	runengine.ReadMemoryViewerAt = memoryhost.ReadMemoryViewer
	runengine.MemoryRunFromAt = memoryhost.MemoryRunFrom
	runengine.MemoryEvidenceAtAt = memoryhost.MemoryEvidenceAt
	runengine.MemoryRunlogWindowAt = memoryhost.MemoryRunlogWindow
	runengine.MemoryRunlogTrajectoryAt = memoryhost.MemoryRunlogTrajectory
	runengine.MemoryUserDirAt = memoryhost.MemoryUserDir
	runengine.MemoryProjectDirAt = memoryhost.MemoryProjectDir
	runengine.MemoryLockAt = memoryhost.MemoryLock
	runengine.MemoryWriteAtomicAt = memoryhost.MemoryWriteAtomic
	runengine.AttachMemoryHost = WireMemoryHost
}

type memoryHost struct {
	store *runengine.Store
	srv   *runengine.Server
}

func (h memoryHost) BindMemoryContext(c *gin.Context) (bool, bool) {
	return h.srv.BindMemoryContext(c)
}

func (h memoryHost) MemoryPipelineOnly(c *gin.Context) bool {
	return h.srv.MemoryPipelineOnly(c)
}

func (h memoryHost) VisibleWorkspace(ctx context.Context, workspaceID, tenantID, userID string) error {
	_, err := h.store.VisibleWorkspace(ctx, workspaceID, tenantID, userID)
	return err
}

func (h memoryHost) MemoryPorts() runengine.MemoryPorts {
	return h.store.MemoryPortsOf()
}

// WireMemoryHost 装配记忆宿主注入点与评测三 POST 路由。
func WireMemoryHost(store *runengine.Store, srv *runengine.Server) {
	wireMemoryHostFuncs()
	if store == nil || srv == nil {
		return
	}
	api := memoryhost.NewAPI(memoryHost{store: store, srv: srv})
	runengine.MemoryRoutes = api
}

// 编译期核对注入签名与域导出逐字同型。
var (
	_ func(context.Context) runengine.MemoryViewer = memoryhost.ReadMemoryViewer
)
