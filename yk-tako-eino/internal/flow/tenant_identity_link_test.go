package flow

// flow 的测试二进制不包含 runengine 的外部测试包，工厂要在这里再装一次。
// newTestStore 看到 OpenAuthIdentity 之后，把身份面绑到这套库上。

import (
	"github.com/Ykworm/yk-tako-mem/modelconfig"
	"gorm.io/gorm"

	"yk-tako-eino/internal/modelhost"
	"yk-tako-eino/internal/runengine"
	"yk-tako-eino/internal/tenant"
)

func init() {
	runengine.OpenAuthIdentity = func(db *gorm.DB) runengine.AuthStore {
		return tenant.NewStore(db)
	}
	runengine.OrgModelSlotAt = modelhost.OrgModelSlot
	runengine.ListOrgModelSlotsAt = modelhost.ListOrgModelSlots
	runengine.UpsertOrgModelSlotTxAt = modelhost.UpsertOrgModelSlotTx
	runengine.WriteSlotErrorAt = modelhost.WriteSlotError
	runengine.BuildModelConfigAt = func(in runengine.ModelConfigBuildInput) *modelconfig.Resolver {
		return modelhost.NewResolver(modelhost.BuildInput{
			DB: in.DB, Redis: in.Redis, Models: in.Models, Opts: in.Opts,
			Spaces: in.Spaces, Org: in.Org, RT: in.RT,
		})
	}
}
