// Package modelhost 是模型宿主域：用户 / 组织模型格 HTTP、模型配置真源装配、
// 组织格独立表读写、以及 tm 配置推送。
//
// 边界（详见 README.md）：
//   - 内核不 import 本包。路由经 ModelRoutes 注入；NewModelConfig / TmPush* /
//     组织格读写经 modelhost_ports 的包级口由组合根装配；
//   - 本包只用内核的导出符号，不持有 *runengine.Store / *Server / *Worker；
//   - TenantModels / modelCallMeta / DialogueHTTP 仍在内核（Store/Worker 字段与
//     trace 包装器同包才能调未导出的 wrapChatModel）。
package modelhost

import (
	"context"
	"net/http"

	"github.com/Ykworm/yk-tako-mem/modelconfig"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"yk-tako-eino/internal/runengine"
)

// Store 是模型宿主的读写口（组织格表、用户格推送真源重读）。
type Store struct {
	db *gorm.DB
}

// NewStore 造读写口（组合根给 PG 连接）。
func NewStore(db *gorm.DB) *Store { return &Store{db: db} }

// DB 给组合根与测试拿底层连接（签名不带 *runengine.Store）。
func (s *Store) DB() *gorm.DB {
	if s == nil {
		return nil
	}
	return s.db
}

// API 是模型格 7 条 HTTP 端点。
type API struct {
	store *Store
	// slots 取模型配置真源（内核装配；nil = 没装上，端点回 121008）。
	slots func() *modelconfig.Resolver
	// pushUserFromTruth 真源变了就推 tm（组合根注入；nil = 不推）。
	pushUserFromTruth func(tenantID, userID, slot string)
	// pushUserDeleted 清空一格后推软删。
	pushUserDeleted func(tenantID, userID, slot string)
}

// NewAPI 造端点。slots / 推送口由组合根注入。
func NewAPI(
	store *Store,
	slots func() *modelconfig.Resolver,
	pushUserFromTruth func(tenantID, userID, slot string),
	pushUserDeleted func(tenantID, userID, slot string),
) *API {
	return &API{
		store:             store,
		slots:             slots,
		pushUserFromTruth: pushUserFromTruth,
		pushUserDeleted:   pushUserDeleted,
	}
}

// RegisterMeSlots 注册用户自己的四条模型格路由（登录即可）。
func (a *API) RegisterMeSlots(r gin.IRouter, authn gin.HandlerFunc) {
	r.GET("/api/me/model-slots", authn, a.getMyModelSlots)
	r.GET("/api/me/model-slots/effective", authn, a.getMyEffectiveModelSlots)
	r.PUT("/api/me/model-slots/:slot", authn, a.putMyModelSlot)
	r.DELETE("/api/me/model-slots/:slot", authn, a.deleteMyModelSlot)
}

// RegisterMemberSlots 注册管理员代配的三条（admin 门槛由调用方挂上）。
func (a *API) RegisterMemberSlots(g gin.IRouter, admin gin.HandlerFunc) {
	g.GET("/members/:user_id/model-slots/:slot", admin, a.getMemberModelSlot)
	g.PUT("/members/:user_id/model-slots/:slot", admin, a.putMemberModelSlot)
	g.DELETE("/members/:user_id/model-slots/:slot", admin, a.deleteMemberModelSlot)
}

// MemberSlotTarget 定出被代配的是谁，并确认他在这个组织里（121006 / 121007）。
// 实现 tenant.ModelSlots，组合根直接把 *API 交给租户域。
func (a *API) MemberSlotTarget(c *gin.Context, p runengine.Principal) (string, bool) {
	return a.memberSlotTarget(c, p)
}

// SaveUserSlot 写一格并回写后的视图。
func (a *API) SaveUserSlot(ctx context.Context, tenantID, targetUser, updatedBy string, slot modelconfig.SlotName, body runengine.ModelSlotWriteBody) (*runengine.ModelSlotViewBody, error) {
	return a.saveUserSlot(ctx, tenantID, targetUser, updatedBy, slot, body)
}

// WriteSlotError 把模型配置这一侧的错误分类翻成业务码（121001–121009）。
func (a *API) WriteSlotError(c *gin.Context, err error) { writeSlotError(c, err) }

// PushUserSlotFromTruth 实现 tenant.SlotPusher。
func (a *API) PushUserSlotFromTruth(tenantID, userID, slot string) {
	if a == nil || a.pushUserFromTruth == nil {
		return
	}
	a.pushUserFromTruth(tenantID, userID, slot)
}

// requirePrincipal 取登录态；没登录回 401 111102。
func requirePrincipal(c *gin.Context) (runengine.Principal, bool) {
	p, ok := runengine.PrincipalFrom(c)
	if !ok {
		runengine.WriteEnvelope(c, http.StatusUnauthorized, runengine.CodeMissingToken, "请先登录", nil)
		return runengine.Principal{}, false
	}
	return p, true
}
