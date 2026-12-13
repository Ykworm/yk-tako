// 本文件：模型配置面的 HTTP 端点（doc/109 第一包 M4；逐字段形状见 tmp/109-tako-mem/契约-模型配置面.md）。
//
// 七个端点（契约 §2–§6）：
//
//	GET    /api/me/model-slots                      三格的视图，没填的格是 null
//	GET    /api/me/model-slots/effective            三格此刻生效的那一份
//	PUT    /api/me/model-slots/:slot                写自己的一格
//	DELETE /api/me/model-slots/:slot                清自己的一格
//	GET    /api/tenants/:id/members/:user_id/model-slots/:slot   管理员代配：读
//	PUT    /api/tenants/:id/members/:user_id/model-slots/:slot   管理员代配：写
//	DELETE /api/tenants/:id/members/:user_id/model-slots/:slot   管理员代配：清
//
// 密钥**永不回显**：读接口只回指纹（12 位十六进制）。
package modelhost

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/Ykworm/yk-tako-mem/modelconfig"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"yk-tako-eino/internal/runengine"
)

// modelSlotViewsBody 是三格的视图（契约 §2）。三个键永远都在，顺序固定。
type modelSlotViewsBody struct {
	Agent         *runengine.ModelSlotViewBody `json:"agent"`
	MemoryExtract *runengine.ModelSlotViewBody `json:"memory.extract"`
	Embedding     *runengine.ModelSlotViewBody `json:"embedding"`
}

func (b *modelSlotViewsBody) set(slot modelconfig.SlotName, view *runengine.ModelSlotViewBody) {
	switch slot {
	case modelconfig.SlotAgent:
		b.Agent = view
	case modelconfig.SlotMemoryExtract:
		b.MemoryExtract = view
	case modelconfig.SlotEmbedding:
		b.Embedding = view
	}
}

// modelSlotEffectiveBody 是一格此刻生效的那一份（契约 §3）。
type modelSlotEffectiveBody struct {
	Slot           string `json:"slot"`
	Level          string `json:"level"`
	Ref            string `json:"ref"`
	BaseURL        string `json:"baseUrl"`
	Protocol       string `json:"protocol"`
	ProviderID     string `json:"providerId,omitempty"`
	ReasoningLevel string `json:"reasoningLevel,omitempty"`
	KeyFP          string `json:"keyFP"`
	Origin         string `json:"origin"`
}

// modelSlotEffectivesBody 是三格的生效视图。
type modelSlotEffectivesBody struct {
	Agent         modelSlotEffectiveBody `json:"agent"`
	MemoryExtract modelSlotEffectiveBody `json:"memory.extract"`
	Embedding     modelSlotEffectiveBody `json:"embedding"`
}

func (b *modelSlotEffectivesBody) set(slot modelconfig.SlotName, view modelSlotEffectiveBody) {
	switch slot {
	case modelconfig.SlotAgent:
		b.Agent = view
	case modelconfig.SlotMemoryExtract:
		b.MemoryExtract = view
	case modelconfig.SlotEmbedding:
		b.Embedding = view
	}
}

// ===== 自己的三格 =====

func (a *API) getMyModelSlots(c *gin.Context) {
	p, ok := requirePrincipal(c)
	if !ok {
		return
	}
	slots := a.slots()
	if slots == nil {
		runengine.WriteEnvelope(c, http.StatusServiceUnavailable, runengine.CodeSlotNotAssembled, "模型配置还没装上", nil)
		return
	}
	views, err := slots.ListUserSlots(c.Request.Context(), p.TenantID, p.UserID)
	if err != nil {
		runengine.InternalError(c, err)
		return
	}
	body := modelSlotViewsBody{}
	for _, slot := range modelconfig.AllSlots {
		view, ok := views[slot]
		if !ok {
			continue
		}
		body.set(slot, &runengine.ModelSlotViewBody{
			Ref:            view.Ref,
			BaseURL:        view.BaseURL,
			Protocol:       view.Protocol,
			ProviderID:     view.ProviderID,
			ReasoningLevel: view.ReasoningLevel,
			KeyFP:          view.KeyFP,
			UpdatedAt:      view.UpdatedAt.UTC().Format(time.RFC3339),
		})
	}
	runengine.WriteEnvelope(c, http.StatusOK, runengine.CodeOK, "", struct {
		Slots modelSlotViewsBody `json:"slots"`
	}{Slots: body})
}

func (a *API) getMyEffectiveModelSlots(c *gin.Context) {
	p, ok := requirePrincipal(c)
	if !ok {
		return
	}
	slots := a.slots()
	if slots == nil {
		runengine.WriteEnvelope(c, http.StatusServiceUnavailable, runengine.CodeSlotNotAssembled, "模型配置还没装上", nil)
		return
	}
	body := modelSlotEffectivesBody{}
	for _, slot := range modelconfig.AllSlots {
		eff, err := slots.Effective(c.Request.Context(), p.TenantID, p.UserID, slot)
		if err != nil {
			runengine.InternalError(c, err)
			return
		}
		body.set(slot, effectiveBody(slot, eff, p.TenantID))
	}
	runengine.WriteEnvelope(c, http.StatusOK, runengine.CodeOK, "", struct {
		Slots modelSlotEffectivesBody `json:"slots"`
	}{Slots: body})
}

func (a *API) putMyModelSlot(c *gin.Context) {
	p, ok := requirePrincipal(c)
	if !ok {
		return
	}
	slot, ok := modelconfig.ParseSlotName(c.Param("slot"))
	if !ok {
		runengine.WriteEnvelope(c, http.StatusBadRequest, runengine.CodeSlotBad, "格名不是 agent / memory.extract / embedding 之一", nil)
		return
	}
	if a.slots() == nil {
		runengine.WriteEnvelope(c, http.StatusServiceUnavailable, runengine.CodeSlotNotAssembled, "模型配置还没装上", nil)
		return
	}
	var body runengine.ModelSlotWriteBody
	if err := c.ShouldBindJSON(&body); err != nil {
		runengine.WriteEnvelope(c, http.StatusBadRequest, runengine.CodeBadJSON, "请求格式不对", nil)
		return
	}
	view, err := a.saveUserSlot(c.Request.Context(), p.TenantID, p.UserID, p.UserID, slot, body)
	if err != nil {
		writeSlotError(c, err)
		return
	}
	if a.pushUserFromTruth != nil {
		a.pushUserFromTruth(p.TenantID, p.UserID, string(slot))
	}
	runengine.WriteEnvelope(c, http.StatusOK, runengine.CodeOK, "", view)
}

func (a *API) deleteMyModelSlot(c *gin.Context) {
	p, ok := requirePrincipal(c)
	if !ok {
		return
	}
	slot, ok := modelconfig.ParseSlotName(c.Param("slot"))
	if !ok {
		runengine.WriteEnvelope(c, http.StatusBadRequest, runengine.CodeSlotBad, "格名不是 agent / memory.extract / embedding 之一", nil)
		return
	}
	slots := a.slots()
	if slots == nil {
		runengine.WriteEnvelope(c, http.StatusServiceUnavailable, runengine.CodeSlotNotAssembled, "模型配置还没装上", nil)
		return
	}
	if _, err := slots.Delete(c.Request.Context(), p.TenantID, p.UserID, slot); err != nil {
		runengine.InternalError(c, err)
		return
	}
	if a.pushUserDeleted != nil {
		a.pushUserDeleted(p.TenantID, p.UserID, string(slot))
	}
	runengine.WriteEnvelope(c, http.StatusOK, runengine.CodeOK, "", nil)
}

// ===== 管理员代配 =====

func (a *API) getMemberModelSlot(c *gin.Context) {
	p, ok := requirePrincipal(c)
	if !ok {
		return
	}
	target, ok := a.memberSlotTarget(c, p)
	if !ok {
		return
	}
	slots := a.slots()
	if slots == nil {
		runengine.WriteEnvelope(c, http.StatusServiceUnavailable, runengine.CodeSlotNotAssembled, "模型配置还没装上", nil)
		return
	}
	slot, ok := modelconfig.ParseSlotName(c.Param("slot"))
	if !ok {
		runengine.WriteEnvelope(c, http.StatusBadRequest, runengine.CodeSlotBad, "格名不是 agent / memory.extract / embedding 之一", nil)
		return
	}
	view, found, err := slots.View(c.Request.Context(), p.TenantID, target, slot)
	if err != nil {
		runengine.InternalError(c, err)
		return
	}
	if !found {
		runengine.WriteEnvelope(c, http.StatusOK, runengine.CodeOK, "", nil)
		return
	}
	runengine.WriteEnvelope(c, http.StatusOK, runengine.CodeOK, "", &runengine.ModelSlotViewBody{
		Ref:            view.Ref,
		BaseURL:        view.BaseURL,
		Protocol:       view.Protocol,
		ProviderID:     view.ProviderID,
		ReasoningLevel: view.ReasoningLevel,
		KeyFP:          view.KeyFP,
		UpdatedAt:      view.UpdatedAt.UTC().Format(time.RFC3339),
	})
}

func (a *API) putMemberModelSlot(c *gin.Context) {
	p, ok := requirePrincipal(c)
	if !ok {
		return
	}
	target, ok := a.memberSlotTarget(c, p)
	if !ok {
		return
	}
	if a.slots() == nil {
		runengine.WriteEnvelope(c, http.StatusServiceUnavailable, runengine.CodeSlotNotAssembled, "模型配置还没装上", nil)
		return
	}
	slot, ok := modelconfig.ParseSlotName(c.Param("slot"))
	if !ok {
		runengine.WriteEnvelope(c, http.StatusBadRequest, runengine.CodeSlotBad, "格名不是 agent / memory.extract / embedding 之一", nil)
		return
	}
	var body runengine.ModelSlotWriteBody
	if err := c.ShouldBindJSON(&body); err != nil {
		runengine.WriteEnvelope(c, http.StatusBadRequest, runengine.CodeBadJSON, "请求格式不对", nil)
		return
	}
	view, err := a.saveUserSlot(c.Request.Context(), p.TenantID, target, p.UserID, slot, body)
	if err != nil {
		writeSlotError(c, err)
		return
	}
	if a.pushUserFromTruth != nil {
		a.pushUserFromTruth(p.TenantID, target, string(slot))
	}
	runengine.WriteEnvelope(c, http.StatusOK, runengine.CodeOK, "", view)
}

func (a *API) deleteMemberModelSlot(c *gin.Context) {
	p, ok := requirePrincipal(c)
	if !ok {
		return
	}
	target, ok := a.memberSlotTarget(c, p)
	if !ok {
		return
	}
	slots := a.slots()
	if slots == nil {
		runengine.WriteEnvelope(c, http.StatusServiceUnavailable, runengine.CodeSlotNotAssembled, "模型配置还没装上", nil)
		return
	}
	slot, ok := modelconfig.ParseSlotName(c.Param("slot"))
	if !ok {
		runengine.WriteEnvelope(c, http.StatusBadRequest, runengine.CodeSlotBad, "格名不是 agent / memory.extract / embedding 之一", nil)
		return
	}
	if _, err := slots.Delete(c.Request.Context(), p.TenantID, target, slot); err != nil {
		runengine.InternalError(c, err)
		return
	}
	if a.pushUserDeleted != nil {
		a.pushUserDeleted(p.TenantID, target, string(slot))
	}
	runengine.WriteEnvelope(c, http.StatusOK, runengine.CodeOK, "", nil)
}

// memberSlotTarget 定出被代配的是谁，并确认他在这个组织里。
func (a *API) memberSlotTarget(c *gin.Context, p runengine.Principal) (string, bool) {
	target := strings.TrimSpace(c.Param("user_id"))
	if target == "" {
		runengine.WriteEnvelope(c, http.StatusBadRequest, runengine.CodeBadInput, "缺少成员 id", nil)
		return "", false
	}
	_, active, err := a.tenantMemberRole(c.Request.Context(), p.TenantID, target)
	if err != nil {
		runengine.InternalError(c, err)
		return "", false
	}
	if !active {
		runengine.WriteEnvelope(c, http.StatusNotFound, runengine.CodeSlotNotMember, "这位用户不是本组织成员", nil)
		return "", false
	}
	if target != p.UserID && runengine.RoleRank(p.Role) < runengine.RoleRank("admin") {
		runengine.WriteEnvelope(c, http.StatusForbidden, runengine.CodeSlotForbidden, "只能改自己的模型配置", nil)
		return "", false
	}
	return target, true
}

func (a *API) saveUserSlot(ctx context.Context, tenantID, targetUser, updatedBy string, slot modelconfig.SlotName, body runengine.ModelSlotWriteBody) (*runengine.ModelSlotViewBody, error) {
	slots := a.slots()
	in := modelconfig.WriteInput{
		TenantID:       tenantID,
		UserID:         targetUser,
		Slot:           slot,
		Ref:            strings.TrimSpace(body.Ref),
		BaseURL:        strings.TrimSpace(body.BaseURL),
		Protocol:       strings.TrimSpace(body.Protocol),
		ProviderID:     strings.TrimSpace(body.ProviderID),
		ReasoningLevel: strings.TrimSpace(body.ReasoningLevel),
		UpdatedBy:      updatedBy,
	}
	if body.APIKey == nil {
		in.KeepKey = true
	} else if *body.APIKey == runengine.MaskedSecretValue {
		in.KeepKey = true
	} else {
		in.APIKey = *body.APIKey
	}
	view, err := slots.Save(ctx, in)
	if err != nil {
		return nil, err
	}
	return &runengine.ModelSlotViewBody{
		Ref:            view.Ref,
		BaseURL:        view.BaseURL,
		Protocol:       view.Protocol,
		ProviderID:     view.ProviderID,
		ReasoningLevel: view.ReasoningLevel,
		KeyFP:          view.KeyFP,
		UpdatedAt:      view.UpdatedAt.UTC().Format(time.RFC3339),
	}, nil
}

func effectiveBody(slot modelconfig.SlotName, eff modelconfig.Effective, tenantID string) modelSlotEffectiveBody {
	out := modelSlotEffectiveBody{
		Slot:           string(slot),
		Level:          string(eff.Level),
		Ref:            eff.Record.Ref,
		BaseURL:        eff.Record.BaseURL,
		Protocol:       eff.Record.Protocol,
		ProviderID:     eff.Record.ProviderID,
		ReasoningLevel: eff.Record.ReasoningLevel,
		KeyFP:          eff.Fingerprint,
		Origin:         modelconfig.OriginTag(eff.Level, tenantID),
	}
	if eff.Level == modelconfig.LevelNone {
		out.Ref = ""
		out.BaseURL = ""
		out.Protocol = ""
		out.ProviderID = ""
		out.ReasoningLevel = ""
		out.KeyFP = ""
		out.Origin = ""
	}
	return out
}

// WriteSlotError 把模型配置这一侧的错误分类翻成业务码（121001–121009）。
func WriteSlotError(c *gin.Context, err error) { writeSlotError(c, err) }

func writeSlotError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, modelconfig.ErrInvalidSlot):
		runengine.WriteEnvelope(c, http.StatusBadRequest, runengine.CodeSlotBad, "格名不是 agent / memory.extract / embedding 之一", nil)
	case errors.Is(err, modelconfig.ErrInvalidBaseURL):
		runengine.WriteEnvelope(c, http.StatusBadRequest, runengine.CodeSlotBadBaseURL, err.Error(), nil)
	case errors.Is(err, modelconfig.ErrPrivateAddress):
		runengine.WriteEnvelope(c, http.StatusBadRequest, runengine.CodeSlotBadBaseURL, err.Error(), nil)
	case errors.Is(err, modelconfig.ErrInvalidAPIKey):
		runengine.WriteEnvelope(c, http.StatusBadRequest, runengine.CodeSlotBadAPIKey, err.Error(), nil)
	case errors.Is(err, modelconfig.ErrKeyChanged):
		runengine.WriteEnvelope(c, http.StatusConflict, runengine.CodeSlotKeyChanged, err.Error(), nil)
	case errors.Is(err, modelconfig.ErrEmbedProbe), errors.Is(err, modelconfig.ErrEmbedDimTooLarge):
		runengine.WriteEnvelope(c, http.StatusBadRequest, runengine.CodeSlotEmbedRejected, err.Error(), nil)
	case errors.Is(err, modelconfig.ErrForbidden):
		runengine.WriteEnvelope(c, http.StatusForbidden, runengine.CodeSlotForbidden, err.Error(), nil)
	case errors.Is(err, modelconfig.ErrNotMember):
		runengine.WriteEnvelope(c, http.StatusNotFound, runengine.CodeSlotNotMember, err.Error(), nil)
	case errors.Is(err, modelconfig.ErrNotWired):
		runengine.WriteEnvelope(c, http.StatusServiceUnavailable, runengine.CodeSlotNotAssembled, "模型配置还没装上", nil)
	case errors.Is(err, modelconfig.ErrInvalidRef),
		errors.Is(err, modelconfig.ErrProviderUnknown),
		errors.Is(err, modelconfig.ErrInvalidProtocol):
		runengine.WriteEnvelope(c, http.StatusBadRequest, runengine.CodeSlotBadRef, err.Error(), nil)
	case errors.Is(err, modelconfig.ErrProviderInvalid):
		runengine.WriteEnvelope(c, http.StatusBadRequest, runengine.CodeProviderUnknown, err.Error(), nil)
	case errors.Is(err, modelconfig.ErrReasoningLevel):
		runengine.WriteEnvelope(c, http.StatusBadRequest, runengine.CodeReasoningBadLevel, err.Error(), nil)
	default:
		runengine.InternalError(c, err)
	}
}

func (a *API) tenantMemberRole(ctx context.Context, tenantID, userID string) (string, bool, error) {
	var row runengine.TenantMember
	err := a.store.db.WithContext(ctx).Where("tenant_id = ? AND user_id = ?", tenantID, userID).Take(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return row.Role, row.Status == "active", nil
}
