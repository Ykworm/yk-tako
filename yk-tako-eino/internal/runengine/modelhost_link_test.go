package runengine_test

// 内核包内测试（package runengine）看不见域包；本文件是外部测试包，在 init 里把
// 模型宿主的装配口接到注入点上——与 media_link_test / tenant_identity_link_test 同款。

import (
	"github.com/Ykworm/yk-tako-mem/modelconfig"

	"yk-tako-eino/internal/modelhost"
	"yk-tako-eino/internal/runengine"
)

func init() {
	runengine.OrgModelSlotAt = modelhost.OrgModelSlot
	runengine.ListOrgModelSlotsAt = modelhost.ListOrgModelSlots
	runengine.UpsertOrgModelSlotTxAt = modelhost.UpsertOrgModelSlotTx
	runengine.WriteSlotErrorAt = modelhost.WriteSlotError
	runengine.BuildModelConfigAt = func(in runengine.ModelConfigBuildInput) *modelconfig.Resolver {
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
	runengine.OpenModelRoutes = func(store *runengine.Store) runengine.ModelRouteRegistrar {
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
}
