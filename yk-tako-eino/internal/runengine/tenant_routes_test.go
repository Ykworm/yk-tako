package runengine

// 本文件：租户域路由的注册位置（保序注入的回归钉）。
//
// 密钥面四个原位 + 身份面两个原位各被调一次。替身只登记、按同样的路径注册空 handler。
// 断言：原位次序、25 条都在、不带凭证一律 401、递给域的 admin / owner 就是对应的
// RequireTenantRole（viewer 403，够格放行）。换成 nil，这 25 条一条都不在，其余路由逐条不变。

import (
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

type stubTenantRoutes struct {
	calls       []string
	admin       gin.HandlerFunc
	memberOwner gin.HandlerFunc
	memberAdmin gin.HandlerFunc
}

func (s *stubTenantRoutes) RegisterCatalog(r gin.IRouter, authn gin.HandlerFunc) {
	s.calls = append(s.calls, "catalog")
	r.GET("/api/providers/catalog", authn, func(c *gin.Context) {})
}

func (s *stubTenantRoutes) RegisterProviders(g gin.IRouter, admin gin.HandlerFunc) {
	s.calls = append(s.calls, "providers")
	s.admin = admin
	g.GET("/providers", admin, func(c *gin.Context) {})
	g.PUT("/providers/:providerId", admin, func(c *gin.Context) {})
	g.DELETE("/providers/:providerId", admin, func(c *gin.Context) {})
}

func (s *stubTenantRoutes) RegisterWebTools(g gin.IRouter, admin gin.HandlerFunc) {
	s.calls = append(s.calls, "webtools")
	g.GET("/web-tools", admin, func(c *gin.Context) {})
	g.PUT("/web-tools", admin, func(c *gin.Context) {})
}

func (s *stubTenantRoutes) RegisterGateway(g gin.IRouter, admin gin.HandlerFunc) {
	s.calls = append(s.calls, "gateway")
	g.GET("/gateway", admin, func(c *gin.Context) {})
	g.PUT("/gateway", admin, func(c *gin.Context) {})
	g.POST("/members/:user_id/gateway-slot", admin, func(c *gin.Context) {})
	g.GET("/gateway/keys", admin, func(c *gin.Context) {})
	g.PUT("/gateway/keys/:userId", admin, func(c *gin.Context) {})
	g.GET("/gateway/usage", admin, func(c *gin.Context) {})
}

func (s *stubTenantRoutes) RegisterMembers(g gin.IRouter, viewer, owner, admin gin.HandlerFunc) {
	s.calls = append(s.calls, "members")
	s.memberOwner = owner
	s.memberAdmin = admin
	g.GET("/members", viewer, func(c *gin.Context) {})
	g.POST("/members", owner, func(c *gin.Context) {})
	g.PUT("/members/:user_id", owner, func(c *gin.Context) {})
	g.DELETE("/members/:user_id", owner, func(c *gin.Context) {})
	g.POST("/leave", viewer, func(c *gin.Context) {})
	g.POST("/transfer-owner", owner, func(c *gin.Context) {})
	g.GET("/audit-log", admin, func(c *gin.Context) {})
}

func (s *stubTenantRoutes) RegisterSystemAdmin(g gin.IRouter) {
	s.calls = append(s.calls, "system")
	g.GET("/tenants", func(c *gin.Context) {})
	g.GET("/users", func(c *gin.Context) {})
	g.POST("/users", func(c *gin.Context) {})
	g.POST("/promote", func(c *gin.Context) {})
	g.POST("/revoke", func(c *gin.Context) {})
	g.GET("/audit-log", func(c *gin.Context) {})
}

func (s *stubTenantRoutes) RegisterProductTenants(r gin.IRouter, authn gin.HandlerFunc) {
	s.calls = append(s.calls, "product_tenants")
}
func (s *stubTenantRoutes) RegisterProductSession(r gin.IRouter, authn gin.HandlerFunc) {
	s.calls = append(s.calls, "product_session")
}
func (s *stubTenantRoutes) RegisterProductInvitesMe(r gin.IRouter, authn gin.HandlerFunc) {
	s.calls = append(s.calls, "product_invites_me")
}
func (s *stubTenantRoutes) RegisterProductInvitePublic(r gin.IRouter) {
	s.calls = append(s.calls, "product_invite_public")
}
func (s *stubTenantRoutes) RegisterProductTenantAdmin(r gin.IRouter, g gin.IRouter, authn, pathMatch, viewer, member, owner, admin gin.HandlerFunc) {
	s.calls = append(s.calls, "product_tenant_admin")
}
func (s *stubTenantRoutes) RegisterProductModelResolve(g gin.IRouter, viewer gin.HandlerFunc) {
	s.calls = append(s.calls, "product_model_resolve")
}
func (s *stubTenantRoutes) RegisterProductTenantInvites(g gin.IRouter, viewer, owner gin.HandlerFunc) {
	s.calls = append(s.calls, "product_tenant_invites")
}
func (s *stubTenantRoutes) RegisterProductDevMemory(r gin.IRouter, authn gin.HandlerFunc) {
	s.calls = append(s.calls, "product_dev_memory")
}
func (s *stubTenantRoutes) RegisterProductDevWorkspace(r gin.IRouter, authn gin.HandlerFunc) {
	s.calls = append(s.calls, "product_dev_workspace")
}

// tenantKeyRoutes 是密钥面 12 条路由的「方法 + 路径」（RouterFor 拆包前的原样）。
var tenantKeyRoutes = []string{
	"GET /api/providers/catalog",
	"GET /api/tenants/:id/providers",
	"PUT /api/tenants/:id/providers/:providerId",
	"DELETE /api/tenants/:id/providers/:providerId",
	"GET /api/tenants/:id/web-tools",
	"PUT /api/tenants/:id/web-tools",
	"GET /api/tenants/:id/gateway",
	"PUT /api/tenants/:id/gateway",
	"POST /api/tenants/:id/members/:user_id/gateway-slot",
	"GET /api/tenants/:id/gateway/keys",
	"PUT /api/tenants/:id/gateway/keys/:userId",
	"GET /api/tenants/:id/gateway/usage",
}

// tenantIdentityRoutes 是身份面 13 条（ten 组 7 + 系统管理员 6）。
var tenantIdentityRoutes = []string{
	"GET /api/tenants/:id/members",
	"POST /api/tenants/:id/members",
	"PUT /api/tenants/:id/members/:user_id",
	"DELETE /api/tenants/:id/members/:user_id",
	"POST /api/tenants/:id/leave",
	"POST /api/tenants/:id/transfer-owner",
	"GET /api/tenants/:id/audit-log",
	"GET /api/system/admin/tenants",
	"GET /api/system/admin/users",
	"POST /api/system/admin/users",
	"POST /api/system/admin/promote",
	"POST /api/system/admin/revoke",
	"GET /api/system/admin/audit-log",
}

func routeTable(r *gin.Engine) []string {
	out := make([]string, 0, len(r.Routes()))
	for _, rt := range r.Routes() {
		out = append(out, rt.Method+" "+rt.Path)
	}
	sort.Strings(out)
	return out
}

func TestTenantKeyRoutesRegistration(t *testing.T) {
	s := newTestStore(t, testLease, testTTL)

	// 1) 四个原位按 catalog → providers → webtools → gateway 的次序各调一次。
	stub := &stubTenantRoutes{}
	old := TenantRoutes
	TenantRoutes = stub
	defer func() { TenantRoutes = old }()
	srv := &Server{store: s, auth: &Auth{store: s}}
	router := srv.RouterFor()
	// 控制面原位穿插在密钥/身份面之间；次序由 RouterFor 构造保证。
	wantCalls := "product_session,product_tenants,product_invites_me,catalog,product_invite_public,members,product_tenant_admin,providers,webtools,gateway,product_model_resolve,product_tenant_invites,system"
	if got := strings.Join(stub.calls, ","); got != wantCalls {
		t.Fatalf("注册口调用次序 = %s\nwant %s", got, wantCalls)
	}

	// 2) 密钥面 12 + 身份面 13 都在；不带凭证一律 401（authn 在链上，不是 404）。
	pinned := append(append([]string{}, tenantKeyRoutes...), tenantIdentityRoutes...)
	withStub := routeTable(router)
	keyRoutes := map[string]bool{}
	for _, r := range pinned {
		keyRoutes[r] = true
	}
	have := map[string]bool{}
	for _, r := range withStub {
		have[r] = true
	}
	for _, want := range pinned {
		if !have[want] {
			t.Fatalf("路由表缺 %s", want)
		}
	}
	gin.SetMode(gin.TestMode)
	for _, want := range pinned {
		parts := strings.SplitN(want, " ", 2)
		method, path := parts[0], parts[1]
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest(method, path, nil))
		if w.Code != http.StatusUnauthorized {
			t.Fatalf("%s 不带凭证 = %d %s，want 401", want, w.Code, w.Body.String())
		}
	}

	// 3) 递给域的 admin 就是 RequireTenantRole("admin")：viewer 403，admin 放行。
	if stub.admin == nil {
		t.Fatal("注册口没拿到 admin 中间件")
	}
	for _, tc := range []struct {
		role string
		want int
	}{{"viewer", http.StatusForbidden}, {"admin", http.StatusOK}} {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Set("tako.principal", principal{TenantID: "t1", UserID: "u1", Role: tc.role})
		c.Request = httptest.NewRequest(http.MethodGet, "/api/tenants/t1/gateway", nil)
		stub.admin(c)
		if w.Code != tc.want || c.IsAborted() != (tc.want == http.StatusForbidden) {
			t.Fatalf("admin 中间件 role=%s = %d aborted=%v，want %d", tc.role, w.Code, c.IsAborted(), tc.want)
		}
	}

	// 3b) 身份面递给域的 owner / admin 也是 RequireTenantRole。
	if stub.memberOwner == nil || stub.memberAdmin == nil {
		t.Fatal("注册口没拿到成员面的 owner / admin 中间件")
	}
	for _, tc := range []struct {
		name string
		mw   gin.HandlerFunc
		role string
		want int
	}{
		{"owner", stub.memberOwner, "viewer", http.StatusForbidden},
		{"owner", stub.memberOwner, "owner", http.StatusOK},
		{"audit-admin", stub.memberAdmin, "viewer", http.StatusForbidden},
		{"audit-admin", stub.memberAdmin, "admin", http.StatusOK},
	} {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Set("tako.principal", principal{TenantID: "t1", UserID: "u1", Role: tc.role})
		c.Request = httptest.NewRequest(http.MethodPost, "/api/tenants/t1/members", nil)
		tc.mw(c)
		if w.Code != tc.want || c.IsAborted() != (tc.want == http.StatusForbidden) {
			t.Fatalf("%s 中间件 role=%s = %d aborted=%v，want %d", tc.name, tc.role, w.Code, c.IsAborted(), tc.want)
		}
	}

	// 4) 换成 nil：这 25 条一条都不在，其余路由逐条不变。
	TenantRoutes = nil
	without := routeTable(srv.RouterFor())
	if len(withStub)-len(without) != len(pinned) {
		t.Fatalf("路由条数差 = %d，want %d", len(withStub)-len(without), len(pinned))
	}
	have = map[string]bool{}
	for _, r := range without {
		have[r] = true
	}
	for _, r := range withStub {
		if !have[r] && !keyRoutes[r] {
			t.Fatalf("换 nil 后少了不该少的路由 %s", r)
		}
	}
}
