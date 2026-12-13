package runengine_test

// 记忆宿主域接线：外部测试包直接装域，不 import app（避免盖掉记忆 schema）。

import (
	"context"

	"github.com/gin-gonic/gin"

	"yk-tako-eino/internal/memoryhost"
	"yk-tako-eino/internal/runengine"
)

func init() {
	runengine.ReadMemoryViewerAt = memoryhost.ReadMemoryViewer
	runengine.MemoryRunFromAt = memoryhost.MemoryRunFrom
	runengine.MemoryEvidenceAtAt = memoryhost.MemoryEvidenceAt
	runengine.MemoryRunlogWindowAt = memoryhost.MemoryRunlogWindow
	runengine.MemoryRunlogTrajectoryAt = memoryhost.MemoryRunlogTrajectory
	runengine.MemoryUserDirAt = memoryhost.MemoryUserDir
	runengine.MemoryProjectDirAt = memoryhost.MemoryProjectDir
	runengine.MemoryLockAt = memoryhost.MemoryLock
	runengine.MemoryWriteAtomicAt = memoryhost.MemoryWriteAtomic
	runengine.AttachMemoryHost = attachMemoryHostForTest
}

type testMemoryHost struct {
	store *runengine.Store
	srv   *runengine.Server
}

func (h testMemoryHost) BindMemoryContext(c *gin.Context) (bool, bool) {
	return h.srv.BindMemoryContext(c)
}
func (h testMemoryHost) MemoryPipelineOnly(c *gin.Context) bool {
	return h.srv.MemoryPipelineOnly(c)
}
func (h testMemoryHost) VisibleWorkspace(ctx context.Context, workspaceID, tenantID, userID string) error {
	_, err := h.store.VisibleWorkspace(ctx, workspaceID, tenantID, userID)
	return err
}
func (h testMemoryHost) MemoryPorts() runengine.MemoryPorts {
	return h.store.MemoryPortsOf()
}

func attachMemoryHostForTest(store *runengine.Store, srv *runengine.Server) {
	if store == nil || srv == nil {
		return
	}
	runengine.MemoryRoutes = memoryhost.NewAPI(testMemoryHost{store: store, srv: srv})
}
