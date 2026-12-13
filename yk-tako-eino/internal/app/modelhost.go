// 本文件：模型宿主域（internal/modelhost）在组合根这一侧的装配。
//
// 内核不 import 域。路由、模型配置装配、组织格读写在 WireModelHost；
// 租户域要的 ModelSlots / SlotPusher 也改由模型宿主实现（不再走内核薄封装）。
package app

import (
	"github.com/Ykworm/yk-tako-mem/modelconfig"

	"yk-tako-eino/internal/modelhost"
	"yk-tako-eino/internal/runengine"
	"yk-tako-eino/internal/tenant"
)

func init() {
	// 组织格读写与错误映射：内核包内测试经 modelhost_link_test 再装一次。
	runengine.OrgModelSlotAt = modelhost.OrgModelSlot
	runengine.ListOrgModelSlotsAt = modelhost.ListOrgModelSlots
	runengine.UpsertOrgModelSlotTxAt = modelhost.UpsertOrgModelSlotTx
	runengine.WriteSlotErrorAt = modelhost.WriteSlotError
	runengine.BuildModelConfigAt = buildModelConfig
	runengine.OpenModelRoutes = openModelRoutes
}

func openModelRoutes(store *runengine.Store) runengine.ModelRouteRegistrar {
	if store == nil {
		return nil
	}
	st := modelhost.NewStore(store.Postgres())
	return modelhost.NewAPI(
		st,
		store.ModelConfig,
		func(tenantID, userID, slot string) {
			runengine.TmPushUserSlotFromTruth(store, tenantID, userID, slot)
		},
		runengine.TmPushUserSlotDeleted,
	)
}

func buildModelConfig(in runengine.ModelConfigBuildInput) *modelconfig.Resolver {
	return modelhost.NewResolver(modelhost.BuildInput{
		DB:     in.DB,
		Redis:  in.Redis,
		Models: in.Models,
		Opts:   in.Opts,
		Spaces: in.Spaces,
		Org:    in.Org,
		RT:     in.RT,
	})
}

// WireModelHost 装配模型格 7 条路由，并把租户域的 ModelSlots / SlotPusher 换成模型宿主实现。
// 要在 NewServer 之后、与 WireTenant 同批（或紧挨着）调用——WireTenant 会读 ModelRoutes
// 无关，但租户 API 要的 slots/push 在这里造好后由 WireTenant 注入。
//
// 返回的 api 同时实现 tenant.ModelSlots 与 tenant.SlotPusher，给 WireTenant 用。
func WireModelHost(store *runengine.Store, srv *runengine.Server) (tenant.ModelSlots, tenant.SlotPusher) {
	if store == nil {
		return nil, nil
	}
	st := modelhost.NewStore(store.Postgres())
	api := modelhost.NewAPI(
		st,
		func() *modelconfig.Resolver { return store.ModelConfig() },
		func(tenantID, userID, slot string) {
			runengine.TmPushUserSlotFromTruth(store, tenantID, userID, slot)
		},
		runengine.TmPushUserSlotDeleted,
	)
	if srv != nil {
		runengine.ModelRoutes = api
	}
	return api, api
}
