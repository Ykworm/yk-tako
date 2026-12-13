// 本文件：租户域（internal/tenant）在组合根这一侧的装配。
//
// 内核不 import 域。身份面、供应商读口、网络工具密钥在 WireTenantIdentity（不依赖 HTTP 服务器，
// 要在 NewAuth 与环境密钥同步之前）。密钥面 12 条与身份面 13 条路由在 WireTenant。
// 域要模型宿主的三件与 tm 推送：由 WireModelHost 造好后经参数递进来。
package app

import (
	"github.com/Ykworm/yk-tako-mem/modelconfig"
	"github.com/gin-gonic/gin"

	"yk-tako-eino/internal/runengine"
	"yk-tako-eino/internal/tenant"
)

// WireTenantIdentity 装配不依赖 HTTP 服务器的口：身份面（AuthIdentity）、运行时配置、
// 租户供应商读口、网络工具密钥。要在 NewAuth、环境密钥同步、以及 durable 播种之前调用
// ——播种会 Signup。
func WireTenantIdentity(store *runengine.Store) {
	if store == nil {
		return
	}
	st := tenant.NewStore(store.Postgres())
	st.SetRuntimeConfig(store)
	runengine.AuthIdentity = st
	store.UseAuthIdentity(st)
	runengine.TenantProviders = st
	runengine.ResolveWebToolKeyAt = st.ResolveWebToolKey
}

// WireTenant 装配租户域的 HTTP 路由（密钥面 12 条 + 身份面 13 条）。store 或 srv 缺一个
// 就整段不装（nil = 未装配：这些路由不注册）。model / push 由 WireModelHost 提供；
// 缺一个时代配一格的端点会回「模型配置还没装上」或跳过推送。
func WireTenant(store *runengine.Store, srv *runengine.Server, model tenant.ModelSlots, push tenant.SlotPusher) {
	if store == nil || srv == nil {
		return
	}
	st := tenant.NewStore(store.Postgres())
	api := tenant.NewAPI(
		st,
		func() *modelconfig.Resolver { return store.ModelConfig() },
		model,
		push,
		productHost{store: store, srv: srv},
	)
	runengine.TenantRoutes = api
	runengine.OpenProductDevHandlers = func(st *runengine.Store, sv *runengine.Server) (func(*gin.Context), func(*gin.Context)) {
		a := tenant.NewAPI(
			tenant.NewStore(st.Postgres()),
			func() *modelconfig.Resolver { return st.ModelConfig() },
			model, push,
			productHost{store: st, srv: sv},
		)
		return a.PostDevMemory, a.GetDevMemoryFile
	}
}
