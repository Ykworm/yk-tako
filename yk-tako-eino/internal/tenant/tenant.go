// Package tenant 是租户域：密钥面（租户网关连接与代配 VK、租户供应商、租户级网络工具）
// 与身份面（注册、成员、网页会话、平台管理员、环境密钥同步）。
//
// 边界（详见 README.md）：
//   - 表的行模型留在内核（建表清单、登录判定、模型宿主的三格级联在用），本包只放读写与 HTTP 端点；
//   - 路由经内核注入点 TenantRoutes 注册（RouterFor 在原位各调一次）；
//   - 代配一格要模型宿主的三件（定被代配的人 / 写格 / 错误翻业务码）与 tm 推送，都经
//     组合根注入的接口进来，本包不 import 模型宿主；
//   - 身份面的登录判定留在内核 Auth，本包只实现 AuthStore 那 18 个方法与成员面读写。
package tenant

import (
	"context"
	"net/http"

	"github.com/Ykworm/yk-tako-mem/modelconfig"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"yk-tako-eino/internal/runengine"
)

// Store 是密钥面四张表与身份面的读写口。
type Store struct {
	db      *gorm.DB
	runtime RuntimeConfigAccess
}

// NewStore 造读写口（组合根给 PG 连接）。运行时配置口另经 SetRuntimeConfig 装上。
func NewStore(db *gorm.DB) *Store { return &Store{db: db} }

// SetRuntimeConfig 装上运行时配置读写。环境密钥同步在这之后才能写租户配置。
func (s *Store) SetRuntimeConfig(a RuntimeConfigAccess) {
	if s != nil {
		s.runtime = a
	}
}

// ModelSlots 是代配一格要模型宿主做的三件事。
//
// 组合根用 internal/modelhost.API 实现本接口（WireModelHost 返回），再交给 NewAPI。
type ModelSlots interface {
	// MemberSlotTarget 定出被代配的是谁，并确认他在这个组织里（121006 / 121007）。
	MemberSlotTarget(c *gin.Context, p runengine.Principal) (string, bool)
	// SaveUserSlot 写一格并回写后的视图。
	SaveUserSlot(ctx context.Context, tenantID, targetUser, updatedBy string, slot modelconfig.SlotName, body runengine.ModelSlotWriteBody) (*runengine.ModelSlotViewBody, error)
	// WriteSlotError 把模型配置这一侧的错误分类翻成业务码（121001–121009）。
	WriteSlotError(c *gin.Context, err error)
}

// SlotPusher 是「真源变了就推 tm」的口（代配成功后调一次）。
type SlotPusher interface {
	PushUserSlotFromTruth(tenantID, userID, slot string)
}

// API 是密钥面 + 身份面 + 控制面（原 product_api）的 HTTP 端点。
type API struct {
	store *Store
	// slots 取模型配置真源（内核装配；nil = 没装上，端点回 121008）。
	slots func() *modelconfig.Resolver
	model ModelSlots
	push  SlotPusher
	// host 是控制面要内核做的事（工作区 / 代理 / 邀请 / runtime / dev）；nil = 控制面路由不注册。
	host ProductHost
}

// NewAPI 造端点。slots / model / push / host 由组合根注入。
func NewAPI(store *Store, slots func() *modelconfig.Resolver, model ModelSlots, push SlotPusher, host ProductHost) *API {
	return &API{store: store, slots: slots, model: model, push: push, host: host}
}

// requirePrincipal 取登录态；没登录回 401 111102（与内核的 (*Server).requirePrincipal 逐字相同）。
func requirePrincipal(c *gin.Context) (runengine.Principal, bool) {
	p, ok := runengine.PrincipalFrom(c)
	if !ok {
		runengine.WriteEnvelope(c, http.StatusUnauthorized, runengine.CodeMissingToken, "请先登录", nil)
		return runengine.Principal{}, false
	}
	return p, true
}

// RegisterCatalog 注册目录端点（1 条，登录即可）。
func (a *API) RegisterCatalog(r gin.IRouter, authn gin.HandlerFunc) {
	r.GET("/api/providers/catalog", authn, a.getProviderCatalog)
}

// RegisterProviders 注册租户供应商配置（3 条，admin）。
func (a *API) RegisterProviders(g gin.IRouter, admin gin.HandlerFunc) {
	g.GET("/providers", admin, a.listTenantProviders)
	g.PUT("/providers/:providerId", admin, a.putTenantProvider)
	g.DELETE("/providers/:providerId", admin, a.deleteTenantProvider)
}

// RegisterWebTools 注册租户网络工具配置（2 条，admin）。
func (a *API) RegisterWebTools(g gin.IRouter, admin gin.HandlerFunc) {
	g.GET("/web-tools", admin, a.getWebTools)
	g.PUT("/web-tools", admin, a.putWebTools)
}

// RegisterGateway 注册 LLM 网关六条（连接配置、代配开 VK、keys 列表与用量对账，全 admin）。
func (a *API) RegisterGateway(g gin.IRouter, admin gin.HandlerFunc) {
	g.GET("/gateway", admin, a.getGateway)
	g.PUT("/gateway", admin, a.putGateway)
	g.POST("/members/:user_id/gateway-slot", admin, a.postMemberGatewaySlot)
	g.GET("/gateway/keys", admin, a.listGatewayKeys)
	g.PUT("/gateway/keys/:userId", admin, a.putGatewayKey)
	g.GET("/gateway/usage", admin, a.getGatewayUsage)
}

// RegisterProductTenants 注册建租户 + 工作区 7 条（原 product_api 前半；host 缺则空操作）。
func (a *API) RegisterProductTenants(r gin.IRouter, authn gin.HandlerFunc) {
	if a == nil || a.host == nil {
		return
	}
	r.POST("/api/tenants", authn, a.createTenant)
	r.POST("/api/workspaces", authn, a.postWorkspaces)
	r.GET("/api/workspaces", authn, a.listWorkspaces)
	r.GET("/api/workspaces/:id/files", authn, a.listWorkspaceFiles)
	r.PATCH("/api/workspaces/:id", authn, a.patchWorkspace)
	r.PATCH("/api/workspaces/:id/icon", authn, a.patchWorkspaceIcon)
	r.PATCH("/api/workspaces/:id/visibility", authn, a.patchWorkspaceVisibility)
	r.DELETE("/api/workspaces/:id", authn, a.deleteWorkspace)
}

// RegisterProductSession 注册 DELETE /api/sessions/:id（与会话读口原位相邻）。
func (a *API) RegisterProductSession(r gin.IRouter, authn gin.HandlerFunc) {
	if a == nil || a.host == nil {
		return
	}
	r.DELETE("/api/sessions/:id", authn, a.deleteSession)
}

// RegisterProductInvitesMe 注册租户列表与「我的邀请」三件。
func (a *API) RegisterProductInvitesMe(r gin.IRouter, authn gin.HandlerFunc) {
	if a == nil || a.host == nil {
		return
	}
	r.GET("/api/tenants", authn, a.listTenants)
	r.GET("/api/me/invitations", authn, a.myInvitations)
	r.POST("/api/me/invitations/:id/accept", authn, a.acceptInvitation)
	r.POST("/api/me/invitations/:id/decline", authn, a.declineInvitation)
}

// RegisterProductInvitePublic 注册公开邀请两件（无 authn）。
func (a *API) RegisterProductInvitePublic(r gin.IRouter) {
	if a == nil || a.host == nil {
		return
	}
	r.GET("/api/invitations/:token", a.lookupInvitation)
	r.POST("/api/auth/register-by-invite", a.registerByInvite)
}

// RegisterProductTenantAdmin 注册租户 CRUD + 代理 + usage + runtime（gateway 之前的原位）。
func (a *API) RegisterProductTenantAdmin(r gin.IRouter, g gin.IRouter, authn, pathMatch, viewer, member, owner, admin gin.HandlerFunc) {
	if a == nil || a.host == nil {
		return
	}
	r.GET("/api/tenants/:id", authn, pathMatch, viewer, a.getTenant)
	r.PUT("/api/tenants/:id", authn, pathMatch, owner, a.putTenant)
	r.DELETE("/api/tenants/:id", authn, pathMatch, owner, a.deleteTenant)
	g.GET("/agents", viewer, a.listAgents)
	g.POST("/agents", member, a.createAgent)
	g.POST("/agents/import", member, a.importAgents)
	g.PUT("/agents/:agent_id", member, a.updateAgent)
	g.DELETE("/agents/:agent_id", member, a.deleteAgent)
	g.GET("/usage", admin, a.tenantUsage)
	g.GET("/runtime-config", viewer, a.getRuntimeConfig)
	g.PUT("/runtime-config", admin, a.putRuntimeConfig)
}

// RegisterProductModelResolve 注册 model-resolve（gateway 之后、mcp-status 之前）。
func (a *API) RegisterProductModelResolve(g gin.IRouter, viewer gin.HandlerFunc) {
	if a == nil || a.host == nil {
		return
	}
	g.GET("/model-resolve", viewer, a.getModelResolve)
}

// RegisterProductTenantInvites 注册租户组上的邀请三件（mcp-status 之后）。
func (a *API) RegisterProductTenantInvites(g gin.IRouter, viewer, owner gin.HandlerFunc) {
	if a == nil || a.host == nil {
		return
	}
	g.POST("/invitations", owner, a.createInvitation)
	g.GET("/invitations", viewer, a.listInvitations)
	g.DELETE("/invitations/:inv_id", owner, a.revokeInvitation)
}

// RegisterProductDevMemory 注册 dev memory 两件（在内核 memory/items 之前）。
func (a *API) RegisterProductDevMemory(r gin.IRouter, authn gin.HandlerFunc) {
	if a == nil || a.host == nil {
		return
	}
	r.POST("/api/dev/memory", authn, a.postDevMemory)
	r.GET("/api/dev/memory-file", authn, a.getDevMemoryFile)
}

// RegisterProductDevWorkspace 注册 workspace/file·bash·read 与指纹/锁观测口（在 memory/items 之后）。
func (a *API) RegisterProductDevWorkspace(r gin.IRouter, authn gin.HandlerFunc) {
	if a == nil || a.host == nil {
		return
	}
	r.POST("/api/dev/workspace/file", authn, a.postDevFile)
	r.GET("/api/dev/workspace/file", authn, a.getDevFile)
	r.POST("/api/dev/workspace/bash", authn, a.postDevBash)
	r.POST("/api/dev/workspace/read", authn, a.postDevRead)
	r.POST("/api/dev/file-fingerprint", authn, a.devFileFingerprint)
	r.POST("/api/dev/file-lock-check", authn, a.devFileLockCheck)
}
