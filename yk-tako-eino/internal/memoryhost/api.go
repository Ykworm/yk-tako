package memoryhost

import (
	"context"
	"net/http"

	"github.com/gin-gonic/gin"

	"yk-tako-eino/internal/runengine"
)

// Host 是评测 / 诊断 HTTP 要的内核能力（组合根从 *Store/*Server 摊平）。
// 字段全是接口 / 函数类型，域测试与生产都不出现 *runengine.Store|Server|Worker。
type Host interface {
	BindMemoryContext(c *gin.Context) (ok bool, forbiddenHandled bool)
	MemoryPipelineOnly(c *gin.Context) bool
	VisibleWorkspace(ctx context.Context, workspaceID, tenantID, userID string) error
	MemoryPorts() runengine.MemoryPorts
}

// API 是记忆评测口与诊断口。
type API struct {
	host Host
}

// NewAPI 造端点。
func NewAPI(host Host) *API {
	if host == nil {
		return nil
	}
	return &API{host: host}
}

func (a *API) requirePrincipal(c *gin.Context) (runengine.Principal, bool) {
	return runengine.RequirePrincipal(c)
}

// RegisterMemory 注册 /api/memory/{remember,batch,clear}（原位保序）。
func (a *API) RegisterMemory(r gin.IRouter, authn gin.HandlerFunc) {
	if a == nil || r == nil {
		return
	}
	r.POST("/api/memory/remember", authn, a.postMemoryRemember)
	r.POST("/api/memory/batch", authn, a.postMemoryBatch)
	r.POST("/api/memory/clear", authn, a.postMemoryClear)
}

// RegisterDevMemory 本步有意留空：诊断口仍在内核（契约类型 + diagnosticWorkspace）。
// 组合根仍调它，保证注册口形状稳定；dev items 路由继续由 server.go 原位注册。
func (a *API) RegisterDevMemory(r gin.IRouter, authn gin.HandlerFunc) {
	_ = a
	_ = r
	_ = authn
}

// PostRemember / PostBatch / PostClear 给内核测试直接调（不经 Router）。
func (a *API) PostRemember(c *gin.Context) {
	if a != nil {
		a.postMemoryRemember(c)
	}
}
func (a *API) PostBatch(c *gin.Context) {
	if a != nil {
		a.postMemoryBatch(c)
	}
}
func (a *API) PostClear(c *gin.Context) {
	if a != nil {
		a.postMemoryClear(c)
	}
}

// 编译期核对 Host 被用到。
var _ = http.StatusOK
