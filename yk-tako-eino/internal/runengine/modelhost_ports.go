// 本文件：模型宿主域（internal/modelhost）的注入点。
//
// 内核不 import 域：路由注册、模型配置装配、组织格读写经这里的包级变量接进来
// （nil = 未装配）。组合根 internal/app/modelhost.go 装配。
// tm 推送（tmpush.go）本步仍留内核——未导出全局与内核测试钩子缠在一起，下步再搬。
package runengine

import (
	"context"

	"github.com/Ykworm/yk-tako-mem/modelconfig"
	"github.com/gin-gonic/gin"
	"github.com/redis/go-redis/v9"
	"gorm.io/gorm"
)

// ModelRouteRegistrar 是模型格 7 条路由的注册口。
//
// RouterFor 在两个原位各调一次：用户自己的 4 条在 /api/me；管理员代配 3 条在
// /api/tenants/:id 组上（成员 7 条之后）。
type ModelRouteRegistrar interface {
	RegisterMeSlots(r gin.IRouter, authn gin.HandlerFunc)
	RegisterMemberSlots(g gin.IRouter, admin gin.HandlerFunc)
}

// ModelRoutes 是模型格路由的注册口。nil = 未装配：这 7 条不注册。
var ModelRoutes ModelRouteRegistrar

// OpenModelRoutes 是测试与组合根的装配工厂：给一套库的 *Store，返回模型格路由实现。
// 组合根 WireModelHost 直接造 API；内核包内测试经 modelhost_link_test 装上后，
// slotRouter 等用例在 RouterFor 前调它。
var OpenModelRoutes func(store *Store) ModelRouteRegistrar

// ModelConfigBuildInput 是装配模型配置真源要的宿主依赖（组合根从 *Store 摊平）。
type ModelConfigBuildInput struct {
	DB     *gorm.DB
	Redis  *redis.Client
	Models *TenantModels
	Opts   ModelConfigOptions
	Spaces modelconfig.SpaceEnsurer
	// Org / RT 由 *Store 自身满足（OrgModelSlot / RuntimeConfigRecord）。
	Org interface {
		OrgModelSlot(ctx context.Context, tenantID, slot string) (OrgModelSlotRow, bool, error)
	}
	RT interface {
		RuntimeConfigRecord(ctx context.Context, tenantID string) (RuntimeConfig, string, error)
	}
}

// BuildModelConfigAt 是模型配置真源的装配口。nil = 没装域，NewModelConfig 回 nil。
var BuildModelConfigAt func(in ModelConfigBuildInput) *modelconfig.Resolver

// 组织格读写（按 *gorm.DB）。nil = 读不到 / 写失败由调用方处理。
var (
	OrgModelSlotAt         func(ctx context.Context, db *gorm.DB, tenantID, slot string) (OrgModelSlotRow, bool, error)
	ListOrgModelSlotsAt    func(ctx context.Context, db *gorm.DB, tenantID string) ([]OrgModelSlotRow, error)
	UpsertOrgModelSlotTxAt func(tx *gorm.DB, row OrgModelSlotRow) error
)

// WriteSlotErrorAt 把模型配置错误翻成业务码。nil 时 writeSlotError 回 500。
var WriteSlotErrorAt func(c *gin.Context, err error)
