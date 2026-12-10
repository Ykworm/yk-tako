// 本文件：模型配置面的 HTTP 端点（doc/109 第一包 M4；逐字段形状见 tmp/109-tako-mem/契约-模型配置面.md）。
//
// 六个端点（契约 §2–§6）：
//   GET    /api/me/model-slots                      三格的视图，没填的格是 null
//   GET    /api/me/model-slots/effective            三格此刻生效的那一份
//   PUT    /api/me/model-slots/:slot                写自己的一格
//   DELETE /api/me/model-slots/:slot                清自己的一格
//   GET    /api/tenants/:id/members/:user_id/model-slots/:slot   管理员代配：读
//   PUT    /api/tenants/:id/members/:user_id/model-slots/:slot   管理员代配：写
//   DELETE /api/tenants/:id/members/:user_id/model-slots/:slot   管理员代配：清
//
// 密钥**永不回显**：读接口只回指纹（12 位十六进制）。
package runengine

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/Ykworm/yk-tako-mem/modelconfig"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

// maskedSecretValue 是密钥的掩码。客户端拿它回来 = 「保留旧密钥」。
const maskedSecretValue = "••••"

// modelSlotViewBody 是用户级一格读出来的形状（契约 §1）。
//
// 没填的一格整个是 null（不是 {}，不是空串）。
// providerId/reasoningLevel 是 doc/111 的可选键：空值时键整个缺席（旧行的字节不变）。
type modelSlotViewBody struct {
	Ref            string `json:"ref"`
	BaseURL        string `json:"baseUrl"`
	Protocol       string `json:"protocol"`
	ProviderID     string `json:"providerId,omitempty"`
	ReasoningLevel string `json:"reasoningLevel,omitempty"`
	KeyFP          string `json:"keyFP"`
	UpdatedAt      string `json:"updatedAt"`
}

// modelSlotViewsBody 是三格的视图（契约 §2）。
//
// 三个键**永远都在**，顺序固定 agent → memory.extract → embedding——所以用结构体而不是 map
// （map 会被 JSON 编码器按字典序排，顺序就变了）。
type modelSlotViewsBody struct {
	Agent         *modelSlotViewBody `json:"agent"`
	MemoryExtract *modelSlotViewBody `json:"memory.extract"`
	Embedding     *modelSlotViewBody `json:"embedding"`
}

// set 把一格放进对应的键上。
func (b *modelSlotViewsBody) set(slot modelconfig.SlotName, view *modelSlotViewBody) {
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
// providerId/reasoningLevel 同 view：空值时键缺席。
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

// modelSlotEffectivesBody 是三格的生效视图（契约 §3）。三个键永远都在，顺序同上。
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

// modelSlotWriteBody 是一格的写入体（契约 §4）。
//
// APIKey 是指针：缺席（nil）与空串是两件事——缺席 = 保留旧密钥，空串 = 清掉密钥。
// ProviderID/ReasoningLevel 是 doc/111 的可选键：缺席 = 不挂供应商/不调档位（旧客户端行为不变）。
type modelSlotWriteBody struct {
	Ref            string  `json:"ref"`
	BaseURL        string  `json:"baseUrl"`
	Protocol       string  `json:"protocol"`
	APIKey         *string `json:"apiKey"`
	ProviderID     string  `json:"providerId"`
	ReasoningLevel string  `json:"reasoningLevel"`
}

// ===== 自己的三格 =====

// getMyModelSlots 回用户自己的三格视图。
func (s *Server) getMyModelSlots(c *gin.Context) {
	p, ok := s.requirePrincipal(c)
	if !ok {
		return
	}
	slots := s.store.ModelConfig()
	if slots == nil {
		WriteEnvelope(c, http.StatusServiceUnavailable, codeSlotNotAssembled, "模型配置还没装上", nil)
		return
	}
	views, err := slots.ListUserSlots(c.Request.Context(), p.TenantID, p.UserID)
	if err != nil {
		InternalError(c, err)
		return
	}
	body := modelSlotViewsBody{}
	for _, slot := range modelconfig.AllSlots {
		view, ok := views[slot]
		if !ok {
			continue
		}
		body.set(slot, &modelSlotViewBody{
			Ref:            view.Ref,
			BaseURL:        view.BaseURL,
			Protocol:       view.Protocol,
			ProviderID:     view.ProviderID,
			ReasoningLevel: view.ReasoningLevel,
			KeyFP:          view.KeyFP,
			UpdatedAt:      view.UpdatedAt.UTC().Format(time.RFC3339),
		})
	}
	WriteEnvelope(c, http.StatusOK, codeOK, "", struct {
		Slots modelSlotViewsBody `json:"slots"`
	}{Slots: body})
}

// getMyEffectiveModelSlots 回三格此刻生效的那一份。
func (s *Server) getMyEffectiveModelSlots(c *gin.Context) {
	p, ok := s.requirePrincipal(c)
	if !ok {
		return
	}
	slots := s.store.ModelConfig()
	if slots == nil {
		WriteEnvelope(c, http.StatusServiceUnavailable, codeSlotNotAssembled, "模型配置还没装上", nil)
		return
	}
	body := modelSlotEffectivesBody{}
	for _, slot := range modelconfig.AllSlots {
		eff, err := slots.Effective(c.Request.Context(), p.TenantID, p.UserID, slot)
		if err != nil {
			InternalError(c, err)
			return
		}
		body.set(slot, effectiveBody(slot, eff, p.TenantID))
	}
	WriteEnvelope(c, http.StatusOK, codeOK, "", struct {
		Slots modelSlotEffectivesBody `json:"slots"`
	}{Slots: body})
}

// putMyModelSlot 写自己的一格。
func (s *Server) putMyModelSlot(c *gin.Context) {
	p, ok := s.requirePrincipal(c)
	if !ok {
		return
	}
	slot, ok := modelconfig.ParseSlotName(c.Param("slot"))
	if !ok {
		WriteEnvelope(c, http.StatusBadRequest, codeSlotBad, "格名不是 agent / memory.extract / embedding 之一", nil)
		return
	}
	slots := s.store.ModelConfig()
	if slots == nil {
		WriteEnvelope(c, http.StatusServiceUnavailable, codeSlotNotAssembled, "模型配置还没装上", nil)
		return
	}
	var body modelSlotWriteBody
	if err := c.ShouldBindJSON(&body); err != nil {
		WriteEnvelope(c, http.StatusBadRequest, codeBadJSON, "请求格式不对", nil)
		return
	}
	view, err := s.saveUserSlot(c.Request.Context(), p.TenantID, p.UserID, p.UserID, slot, body)
	if err != nil {
		writeSlotError(c, err)
		return
	}
	// tm 推送（tm 第二包 M6）：真源变了就异步推 tm 副本；未配置 = 无操作。
	TmPushUserSlotFromTruth(s.store, p.TenantID, p.UserID, string(slot))
	WriteEnvelope(c, http.StatusOK, codeOK, "", view)
}

// deleteMyModelSlot 清自己的一格。
func (s *Server) deleteMyModelSlot(c *gin.Context) {
	p, ok := s.requirePrincipal(c)
	if !ok {
		return
	}
	slot, ok := modelconfig.ParseSlotName(c.Param("slot"))
	if !ok {
		WriteEnvelope(c, http.StatusBadRequest, codeSlotBad, "格名不是 agent / memory.extract / embedding 之一", nil)
		return
	}
	slots := s.store.ModelConfig()
	if slots == nil {
		WriteEnvelope(c, http.StatusServiceUnavailable, codeSlotNotAssembled, "模型配置还没装上", nil)
		return
	}
	if _, err := slots.Delete(c.Request.Context(), p.TenantID, p.UserID, slot); err != nil {
		InternalError(c, err)
		return
	}
	// tm 推送：清空一格 = 推软删。
	TmPushUserSlotDeleted(p.TenantID, p.UserID, string(slot))
	WriteEnvelope(c, http.StatusOK, codeOK, "", nil)
}

// ===== 管理员代配 =====

// getMemberModelSlot 读被代配那位的那一格。
func (s *Server) getMemberModelSlot(c *gin.Context) {
	p, ok := s.requirePrincipal(c)
	if !ok {
		return
	}
	target, ok := s.memberSlotTarget(c, p)
	if !ok {
		return
	}
	slots := s.store.ModelConfig()
	if slots == nil {
		WriteEnvelope(c, http.StatusServiceUnavailable, codeSlotNotAssembled, "模型配置还没装上", nil)
		return
	}
	slot, ok := modelconfig.ParseSlotName(c.Param("slot"))
	if !ok {
		WriteEnvelope(c, http.StatusBadRequest, codeSlotBad, "格名不是 agent / memory.extract / embedding 之一", nil)
		return
	}
	view, found, err := slots.View(c.Request.Context(), p.TenantID, target, slot)
	if err != nil {
		InternalError(c, err)
		return
	}
	if !found {
		WriteEnvelope(c, http.StatusOK, codeOK, "", nil)
		return
	}
	WriteEnvelope(c, http.StatusOK, codeOK, "", &modelSlotViewBody{
		Ref:            view.Ref,
		BaseURL:        view.BaseURL,
		Protocol:       view.Protocol,
		ProviderID:     view.ProviderID,
		ReasoningLevel: view.ReasoningLevel,
		KeyFP:          view.KeyFP,
		UpdatedAt:      view.UpdatedAt.UTC().Format(time.RFC3339),
	})
}

// putMemberModelSlot 写被代配那位的那一格。
func (s *Server) putMemberModelSlot(c *gin.Context) {
	p, ok := s.requirePrincipal(c)
	if !ok {
		return
	}
	target, ok := s.memberSlotTarget(c, p)
	if !ok {
		return
	}
	slots := s.store.ModelConfig()
	if slots == nil {
		WriteEnvelope(c, http.StatusServiceUnavailable, codeSlotNotAssembled, "模型配置还没装上", nil)
		return
	}
	slot, ok := modelconfig.ParseSlotName(c.Param("slot"))
	if !ok {
		WriteEnvelope(c, http.StatusBadRequest, codeSlotBad, "格名不是 agent / memory.extract / embedding 之一", nil)
		return
	}
	var body modelSlotWriteBody
	if err := c.ShouldBindJSON(&body); err != nil {
		WriteEnvelope(c, http.StatusBadRequest, codeBadJSON, "请求格式不对", nil)
		return
	}
	view, err := s.saveUserSlot(c.Request.Context(), p.TenantID, target, p.UserID, slot, body)
	if err != nil {
		writeSlotError(c, err)
		return
	}
	// tm 推送：管理员代配同样推 tm 副本（§7.3：B 端代配与 C 端同一条路）。
	TmPushUserSlotFromTruth(s.store, p.TenantID, target, string(slot))
	WriteEnvelope(c, http.StatusOK, codeOK, "", view)
}

// deleteMemberModelSlot 清被代配那位的那一格。
func (s *Server) deleteMemberModelSlot(c *gin.Context) {
	p, ok := s.requirePrincipal(c)
	if !ok {
		return
	}
	target, ok := s.memberSlotTarget(c, p)
	if !ok {
		return
	}
	slots := s.store.ModelConfig()
	if slots == nil {
		WriteEnvelope(c, http.StatusServiceUnavailable, codeSlotNotAssembled, "模型配置还没装上", nil)
		return
	}
	slot, ok := modelconfig.ParseSlotName(c.Param("slot"))
	if !ok {
		WriteEnvelope(c, http.StatusBadRequest, codeSlotBad, "格名不是 agent / memory.extract / embedding 之一", nil)
		return
	}
	if _, err := slots.Delete(c.Request.Context(), p.TenantID, target, slot); err != nil {
		InternalError(c, err)
		return
	}
	// tm 推送：管理员代配清空同样推软删（R8——此前只 deleteMyModelSlot 推，
	// 代配清空不同步 tm 是既有缺口；与 deleteMyModelSlot 同一条 TmPushUserSlotDeleted）。
	TmPushUserSlotDeleted(p.TenantID, target, string(slot))
	WriteEnvelope(c, http.StatusOK, codeOK, "", nil)
}

// memberSlotTarget 定出被代配的是谁，并确认他在这个组织里。
//
// 121007：这位用户不是本组织成员。121006：改的不是自己的格，又不是本组织管理员。
func (s *Server) memberSlotTarget(c *gin.Context, p principal) (string, bool) {
	target := strings.TrimSpace(c.Param("user_id"))
	if target == "" {
		WriteEnvelope(c, http.StatusBadRequest, codeBadInput, "缺少成员 id", nil)
		return "", false
	}
	_, active, err := s.store.tenantMemberRole(c.Request.Context(), p.TenantID, target)
	if err != nil {
		InternalError(c, err)
		return "", false
	}
	if !active {
		WriteEnvelope(c, http.StatusNotFound, codeSlotNotMember, "这位用户不是本组织成员", nil)
		return "", false
	}
	if target != p.UserID && roleRank(p.Role) < roleRank("admin") {
		WriteEnvelope(c, http.StatusForbidden, codeSlotForbidden, "只能改自己的模型配置", nil)
		return "", false
	}
	return target, true
}

// saveUserSlot 写一格并回写后的视图。
//
// updatedBy 是写的人：自己写就是自己，管理员代配就是管理员。
func (s *Server) saveUserSlot(ctx context.Context, tenantID, targetUser, updatedBy string, slot modelconfig.SlotName, body modelSlotWriteBody) (*modelSlotViewBody, error) {
	slots := s.store.ModelConfig()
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
	// 密钥三态：缺席 = 保留旧密钥；「••••」= 保留旧密钥；空串 = 清掉密钥。
	if body.APIKey == nil {
		in.KeepKey = true
	} else if *body.APIKey == maskedSecretValue {
		in.KeepKey = true
	} else {
		in.APIKey = *body.APIKey
	}
	view, err := slots.Save(ctx, in)
	if err != nil {
		return nil, err
	}
	return &modelSlotViewBody{
		Ref:            view.Ref,
		BaseURL:        view.BaseURL,
		Protocol:       view.Protocol,
		ProviderID:     view.ProviderID,
		ReasoningLevel: view.ReasoningLevel,
		KeyFP:          view.KeyFP,
		UpdatedAt:      view.UpdatedAt.UTC().Format(time.RFC3339),
	}, nil
}

// effectiveBody 把一次生效结果转成回给前端的那一格。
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

// writeSlotError 把模型配置这一侧的错误分类翻成业务码（121001–121009）。
//
// message 是给人看的中文提示：不含机器码、堆栈、SQL，也不含密钥明文。
func writeSlotError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, modelconfig.ErrInvalidSlot):
		WriteEnvelope(c, http.StatusBadRequest, codeSlotBad, "格名不是 agent / memory.extract / embedding 之一", nil)
	case errors.Is(err, modelconfig.ErrInvalidBaseURL):
		WriteEnvelope(c, http.StatusBadRequest, codeSlotBadBaseURL, err.Error(), nil)
	case errors.Is(err, modelconfig.ErrPrivateAddress):
		WriteEnvelope(c, http.StatusBadRequest, codeSlotBadBaseURL, err.Error(), nil)
	case errors.Is(err, modelconfig.ErrInvalidAPIKey):
		WriteEnvelope(c, http.StatusBadRequest, codeSlotBadAPIKey, err.Error(), nil)
	case errors.Is(err, modelconfig.ErrKeyChanged):
		WriteEnvelope(c, http.StatusConflict, codeSlotKeyChanged, err.Error(), nil)
	case errors.Is(err, modelconfig.ErrEmbedProbe), errors.Is(err, modelconfig.ErrEmbedDimTooLarge):
		WriteEnvelope(c, http.StatusBadRequest, codeSlotEmbedRejected, err.Error(), nil)
	case errors.Is(err, modelconfig.ErrForbidden):
		WriteEnvelope(c, http.StatusForbidden, codeSlotForbidden, err.Error(), nil)
	case errors.Is(err, modelconfig.ErrNotMember):
		WriteEnvelope(c, http.StatusNotFound, codeSlotNotMember, err.Error(), nil)
	case errors.Is(err, modelconfig.ErrNotWired):
		WriteEnvelope(c, http.StatusServiceUnavailable, codeSlotNotAssembled, "模型配置还没装上", nil)
	case errors.Is(err, modelconfig.ErrInvalidRef),
		errors.Is(err, modelconfig.ErrProviderUnknown),
		errors.Is(err, modelconfig.ErrInvalidProtocol):
		WriteEnvelope(c, http.StatusBadRequest, codeSlotBadRef, err.Error(), nil)
	case errors.Is(err, modelconfig.ErrProviderInvalid):
		WriteEnvelope(c, http.StatusBadRequest, codeProviderUnknown, err.Error(), nil)
	case errors.Is(err, modelconfig.ErrReasoningLevel):
		WriteEnvelope(c, http.StatusBadRequest, codeReasoningBadLevel, err.Error(), nil)
	default:
		InternalError(c, err)
	}
}

// tenantMemberRole 查一位用户在本组织的角色与是否有效。
func (s *Store) tenantMemberRole(ctx context.Context, tenantID, userID string) (string, bool, error) {
	var row TenantMember
	err := s.db.WithContext(ctx).Where("tenant_id = ? AND user_id = ?", tenantID, userID).Take(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return row.Role, row.Status == "active", nil
}
