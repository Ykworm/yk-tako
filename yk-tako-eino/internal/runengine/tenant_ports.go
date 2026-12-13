// 本文件：租户域（internal/tenant）的注入点。
//
// 内核不 import 域：路由注册、租户供应商读、网络工具密钥解析、身份面经这里的包级变量
// 接进来（nil = 未装配）。组合根 internal/app/tenant.go 装配。
//
// 模型宿主代配一格的三件已随第 3 步搬走：组合根用 modelhost.API 直接实现 tenant.ModelSlots。
package runengine

import (
	"context"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

// TenantRouteRegistrar 是租户域路由的注册口：密钥面 12 条 + 身份面 13 条。
//
// RouterFor 在原位各调一次。密钥面四个原位（目录 1 条在引擎上；供应商 3 / 网络工具 2 /
// 网关 6 在 /api/tenants/:id 组上）。身份面两个原位：成员 7 条在同一租户组上
// （viewer / owner / admin 三个门槛），系统管理员 6 条在已经挂了登录与系统管理员校验的组上。
type TenantRouteRegistrar interface {
	RegisterCatalog(r gin.IRouter, authn gin.HandlerFunc)
	RegisterProviders(g gin.IRouter, admin gin.HandlerFunc)
	RegisterWebTools(g gin.IRouter, admin gin.HandlerFunc)
	RegisterGateway(g gin.IRouter, admin gin.HandlerFunc)
	RegisterMembers(g gin.IRouter, viewer, owner, admin gin.HandlerFunc)
	RegisterSystemAdmin(g gin.IRouter)
	// 控制面（原 product_api.go）保序注册口。
	RegisterProductTenants(r gin.IRouter, authn gin.HandlerFunc)
	RegisterProductSession(r gin.IRouter, authn gin.HandlerFunc)
	RegisterProductInvitesMe(r gin.IRouter, authn gin.HandlerFunc)
	RegisterProductInvitePublic(r gin.IRouter)
	RegisterProductTenantAdmin(r gin.IRouter, g gin.IRouter, authn, pathMatch, viewer, member, owner, admin gin.HandlerFunc)
	RegisterProductModelResolve(g gin.IRouter, viewer gin.HandlerFunc)
	RegisterProductTenantInvites(g gin.IRouter, viewer, owner gin.HandlerFunc)
	RegisterProductDevMemory(r gin.IRouter, authn gin.HandlerFunc)
	RegisterProductDevWorkspace(r gin.IRouter, authn gin.HandlerFunc)
}

// TenantRoutes 是密钥面路由的注册口。nil = 未装配：这 12 条路由不注册。
var TenantRoutes TenantRouteRegistrar

// TenantProviderReader 是三格级联里「租户供应商 key」那一层的读口。
type TenantProviderReader interface {
	GetTenantProvider(ctx context.Context, tenantID, providerID string) (TenantProvider, bool, error)
}

// TenantProviders 是上面那个读口（modelconfig_host.go 的 hostTenantProviders 经它读）。
// nil = 这一层没有：级联解析落到下一层。
var TenantProviders TenantProviderReader

// ResolveWebToolKeyAt 是网络工具密钥的解析口（租户配置 > env DEEPSEEK_WEB_API_KEY）。
// nil = 两层都没有 key，调用方落旧行为层。
var ResolveWebToolKeyAt func(ctx context.Context, tenantID string) (webToolKey, error)

// WriteSlotError 把模型配置这一侧的错误分类翻成业务码（121001–121009）。
// 真实现经 WriteSlotErrorAt（模型宿主域）；没装上回 500。
func WriteSlotError(c *gin.Context, err error) { writeSlotError(c, err) }

// AuthStore 是 auth.go 现调用的 18 个方法。身份面（internal/tenant）实现它。
// 成员面、会话撤销与环境密钥同步不在这 18 个里：内核 Store 的薄封装对具体实现做类型断言。
type AuthStore interface {
	Signup(ctx context.Context, email, hash string) (User, Tenant, TenantMember, error)
	GetUserByEmail(ctx context.Context, email string) (User, error)
	GetUserByUsername(ctx context.Context, username string) (User, error)
	GetUserByID(ctx context.Context, id string) (User, error)
	GetTenant(ctx context.Context, id string) (Tenant, error)
	ListMemberships(ctx context.Context, userID string) ([]MemberListing, error)
	ActiveTenantFor(ctx context.Context, user User) (Tenant, MemberListing, []MemberListing, error)
	HasActiveMembership(ctx context.Context, userID, tenantID string) (bool, error)
	IssueRefreshToken(ctx context.Context, userID, tenantID string, ttl time.Duration) (string, error)
	RotateRefreshToken(ctx context.Context, presentedHash string, ttl time.Duration) (string, string, error)
	SwitchDefaultTenant(ctx context.Context, userID, tenantID, presentedHash string) error
	RevokeUserRefreshTokens(ctx context.Context, userID string) error
	CreateWebSession(ctx context.Context, userID, tenantID string, ttl time.Duration) (string, error)
	GetActiveWebSession(ctx context.Context, id string) (WebSession, error)
	TouchWebSession(ctx context.Context, id string, ttl time.Duration)
	RevokeWebSession(ctx context.Context, id string) error
	SwitchWebSessionTenant(ctx context.Context, userID, oldSID, tenantID string, ttl time.Duration) (string, error)
	CreateTeamTenant(ctx context.Context, ownerID, name string) (Tenant, TenantMember, error)
}

// AuthIdentity 是已装配的身份面。nil = 未装配。
var AuthIdentity AuthStore

// OpenAuthIdentity 是测试与组合根的装配工厂：给一套库的 *gorm.DB，返回身份面实现。
var OpenAuthIdentity func(db *gorm.DB) AuthStore
