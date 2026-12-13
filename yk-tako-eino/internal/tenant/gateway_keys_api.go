// 本文件：代配开 VK、VK 列表/改额度/禁用、用量对账（doc/112 M3/M4）。
//
//	POST /api/tenants/:id/members/:user_id/gateway-slot   代配一格（开/复用 VK → 写格 → 推 tm）
//	GET  /api/tenants/:id/gateway/keys                    VK 列表（keyFP/额度/状态，永不回明文）
//	PUT  /api/tenants/:id/gateway/keys/:userId            改额度 / 禁用 / 启用
//	GET  /api/tenants/:id/gateway/usage?from&to           对账并排（网关 per-VK vs 本地 per-keyFP）
package tenant

import (
	"context"
	"errors"
	"log"
	"net/http"
	"strings"

	"github.com/Ykworm/yk-tako-mem/modelconfig"
	"github.com/gin-gonic/gin"

	"yk-tako-eino/internal/config"
	"yk-tako-eino/internal/runengine"
)

// gatewayKeyName 是 VK 的命名（查重复用键）：tako-<租户>-<用户>。
func gatewayKeyName(tenantID, userID string) string {
	return "tako-" + tenantID + "-" + userID
}

// resetDurationVocab 是 Bifrost 的 reset_duration 词表（P3 实测 governance.go）。
var resetDurationVocab = map[string]bool{
	"30s": true, "5m": true, "1h": true, "1d": true, "1w": true, "1M": true, "1Q": true,
}

// gatewayBudgetBody 是代配/改额度里的预算形状。
type gatewayBudgetBody struct {
	MaxLimit      float64 `json:"maxLimit"`
	ResetDuration string  `json:"resetDuration"`
}

// validateGatewayBudget 校验预算参数（121015）：maxLimit > 0、resetDuration 在词表里。
func validateGatewayBudget(b *gatewayBudgetBody) error {
	if b == nil {
		return nil
	}
	if b.MaxLimit <= 0 {
		return errors.New("预算上限要大于 0（美元）")
	}
	if !resetDurationVocab[b.ResetDuration] {
		return errors.New("resetDuration 只认 30s / 5m / 1h / 1d / 1w / 1M / 1Q")
	}
	return nil
}

// gatewaySlotWriteBody 是代配一格的请求体。
type gatewaySlotWriteBody struct {
	Slot           string             `json:"slot"`
	Ref            string             `json:"ref"`
	ReasoningLevel string             `json:"reasoningLevel"`
	Budget         *gatewayBudgetBody `json:"budget"`
}

// postMemberGatewaySlot 代配一格：EnsureVK → 复用既有写径写格（D4 形状）→ 推 tm。
func (a *API) postMemberGatewaySlot(c *gin.Context) {
	p, ok := requirePrincipal(c)
	if !ok {
		return
	}
	target, ok := a.model.MemberSlotTarget(c, p)
	if !ok {
		return
	}
	var body gatewaySlotWriteBody
	if err := c.ShouldBindJSON(&body); err != nil {
		runengine.WriteEnvelope(c, http.StatusBadRequest, runengine.CodeBadJSON, "请求格式不对", nil)
		return
	}
	slot, ok := modelconfig.ParseSlotName(strings.TrimSpace(body.Slot))
	if !ok {
		runengine.WriteEnvelope(c, http.StatusBadRequest, runengine.CodeSlotBad, "格名不是 agent / memory.extract / embedding 之一", nil)
		return
	}
	if err := modelconfig.ValidateRef(strings.TrimSpace(body.Ref)); err != nil {
		runengine.WriteEnvelope(c, http.StatusBadRequest, runengine.CodeSlotBadRef, err.Error(), nil)
		return
	}
	if err := validateGatewayBudget(body.Budget); err != nil {
		runengine.WriteEnvelope(c, http.StatusBadRequest, runengine.CodeGatewayConflict, err.Error(), nil)
		return
	}
	slots := a.slots()
	if slots == nil {
		runengine.WriteEnvelope(c, http.StatusServiceUnavailable, runengine.CodeSlotNotAssembled, "模型配置还没装上", nil)
		return
	}
	gw, err := a.store.gatewayClientFor(c.Request.Context(), p.TenantID)
	if err != nil {
		writeGatewayError(c, err)
		return
	}
	gwRow, _, err := a.store.GetTenantGateway(c.Request.Context(), p.TenantID)
	if err != nil {
		runengine.InternalError(c, err)
		return
	}
	// 档位预检（在开国网 VK 之前——别让坏档位留下一把没用的 VK；全量校验写格时还有一道）。
	if lvl := strings.TrimSpace(body.ReasoningLevel); lvl != "" {
		m, found := config.ModelPresetByID(modelconfig.SlotProvider(body.Ref), modelconfig.SlotModelID(body.Ref))
		if !found || m.Reasoning == nil {
			runengine.WriteEnvelope(c, http.StatusBadRequest, runengine.CodeReasoningBadLevel, "这个模型没有档位表："+body.Ref, nil)
			return
		}
		okLevel := false
		for _, v := range m.Reasoning.Values {
			if v == lvl {
				okLevel = true
			}
		}
		if !okLevel {
			runengine.WriteEnvelope(c, http.StatusBadRequest, runengine.CodeReasoningBadLevel, "这个模型没有这一档："+body.Ref+" 的档位是 "+strings.Join(m.Reasoning.Values, " / ")+" 之一", nil)
			return
		}
	}
	vk, plaintext, err := a.ensureGatewayVK(c.Request.Context(), gw, slots, p.TenantID, target, modelconfig.SlotProvider(body.Ref), body.Budget)
	if err != nil {
		writeGatewayError(c, err)
		return
	}
	// 复用既有写径（doc/111）：ref 正典 + baseUrl＝网关地址 + apiKey＝VK（D4）。
	// baseUrl 要指到网关的 OpenAI 兼容入口：管理面在根（/api/…），chat 在 /v1
	// （P2/P3 实测）——格子写 根+/v1，少了会被网关 405（活体场 1 实踩）。
	gwChatBase := strings.TrimRight(gwRow.BaseURL, "/") + "/v1"
	view, err := a.model.SaveUserSlot(c.Request.Context(), p.TenantID, target, p.UserID, slot, runengine.ModelSlotWriteBody{
		Ref:            strings.TrimSpace(body.Ref),
		BaseURL:        gwChatBase,
		APIKey:         &plaintext,
		ReasoningLevel: strings.TrimSpace(body.ReasoningLevel),
	})
	if err != nil {
		a.model.WriteSlotError(c, err)
		return
	}
	budgetMax, resetDuration := 0.0, ""
	if body.Budget != nil {
		budgetMax, resetDuration = body.Budget.MaxLimit, body.Budget.ResetDuration
	}
	if err := a.store.UpsertTenantGatewayKey(c.Request.Context(), runengine.TenantGatewayKey{
		TenantID:      p.TenantID,
		UserID:        target,
		VkID:          vk.ID,
		KeyFP:         config.KeyFingerprint(plaintext),
		BudgetMax:     budgetMax,
		ResetDuration: resetDuration,
		Status:        "active",
	}); err != nil {
		runengine.InternalError(c, err)
		return
	}
	a.push.PushUserSlotFromTruth(p.TenantID, target, string(slot))
	log.Printf("gateway: 代配 tenant=%s admin=%s member=%s slot=%s ref=%s vk=%s",
		p.TenantID, p.UserID, target, slot, body.Ref, vk.ID)
	runengine.WriteEnvelope(c, http.StatusOK, runengine.CodeOK, "", view)
}

// ensureGatewayVK 按名字查重复用（幂等）；没有才开。返回 VK 与它的明文。
//
// 明文从哪来（网关只在创建时回一次明文，P3 实测）：
//   - 新开：创建响应的 value；
//   - 复用：从这位成员**既有格子**里找 keyFP 对得上的那把解封（三格共用一把 VK，
//     总有一格存着它）；一格都没有（全被清了）→ rotate 换一把新的（旧的没人持有，
//     作废无损失）——这就是「网关侧 VK 与本地映射不一致时按 name 查重复用收敛」（施工包 §9）。
//
// 复用时还会把这次 ref 的厂商并进 VK 的授权（三格可能跨厂商），预算不同步就改、禁用就启用。
func (a *API) ensureGatewayVK(ctx context.Context, gw *GatewayClient, slots *modelconfig.Resolver, tenantID, userID, provider string, budget *gatewayBudgetBody) (*GatewayVK, string, error) {
	name := gatewayKeyName(tenantID, userID)
	existing, err := gw.FindVirtualKeyByName(ctx, name)
	if err != nil {
		return nil, "", err
	}
	if existing == nil {
		create := GatewayVKCreate{
			Name:        name,
			Description: "tako 代配（doc/112）",
			Provider:    provider,
			Metadata:    map[string]string{"org": tenantID, "user": userID},
		}
		if budget != nil {
			create.Budget = &GatewayBudget{MaxLimit: budget.MaxLimit, ResetDuration: budget.ResetDuration}
		}
		vk, err := gw.CreateVirtualKey(ctx, create)
		if err != nil {
			return nil, "", err
		}
		return vk, vk.Value, nil
	}
	// 复用：授权并集（这次 ref 的厂商可能不在原授权里）。
	providers := map[string]bool{}
	var pcs []map[string]any
	for _, pc := range existing.ProviderCfgs {
		providers[pc.Provider] = true
		pcs = append(pcs, map[string]any{"provider": pc.Provider, "allowed_models": []string{"*"}, "key_ids": []string{"*"}})
	}
	if !providers[provider] {
		pcs = append(pcs, map[string]any{"provider": provider, "allowed_models": []string{"*"}, "key_ids": []string{"*"}})
	}
	if err := gw.ReplaceVirtualKeyProviders(ctx, existing.ID, pcs); err != nil {
		return nil, "", err
	}
	if budget != nil {
		want := GatewayBudget{MaxLimit: budget.MaxLimit, ResetDuration: budget.ResetDuration}
		same := false
		for _, b := range existing.Budgets {
			if b.MaxLimit == want.MaxLimit && b.ResetDuration == want.ResetDuration {
				same = true
			}
		}
		if !same {
			if err := gw.UpdateVirtualKeyBudget(ctx, existing.ID, want); err != nil {
				return nil, "", err
			}
		}
	}
	if !existing.IsActive {
		if err := gw.SetVirtualKeyActive(ctx, existing.ID, true); err != nil {
			return nil, "", err
		}
	}
	// 明文恢复：先找既有格子（keyFP 对得上 tenant_gateway_keys 里那行的），找不到就 rotate。
	keyRow, found, err := a.store.GetTenantGatewayKey(ctx, tenantID, userID)
	if err != nil {
		return nil, "", err
	}
	if found && keyRow.KeyFP != "" {
		if views, err := slots.ListUserSlots(ctx, tenantID, userID); err == nil {
			for slotName, view := range views {
				if view.KeyFP != keyRow.KeyFP {
					continue
				}
				rec, ok, err := slots.UserSlot(ctx, tenantID, userID, slotName)
				if err == nil && ok && rec.APIKey != "" {
					return existing, rec.APIKey, nil
				}
			}
		}
	}
	rotated, err := gw.RotateVirtualKey(ctx, existing.ID)
	if err != nil {
		return nil, "", err
	}
	log.Printf("gateway: 代配恢复——成员 %s 的格子都不持有 VK %s，已 rotate 换新", userID, existing.ID)
	return rotated, rotated.Value, nil
}

// gatewayKeyBody 是 VK 列表/改额度回给前端的形状（永不回 VK 明文）。
type gatewayKeyBody struct {
	UserID        string  `json:"userId"`
	KeyFP         string  `json:"keyFP"`
	BudgetMax     float64 `json:"budgetMax"`
	ResetDuration string  `json:"resetDuration"`
	Status        string  `json:"status"`
	UsageCost     float64 `json:"usageCost"`
}

// listGatewayKeys 列本租户全部 VK（本地映射 + 网关侧状态/预算窗用量并排）。
func (a *API) listGatewayKeys(c *gin.Context) {
	p, ok := requirePrincipal(c)
	if !ok {
		return
	}
	rows, err := a.store.ListTenantGatewayKeys(c.Request.Context(), p.TenantID)
	if err != nil {
		runengine.InternalError(c, err)
		return
	}
	out := make([]gatewayKeyBody, 0, len(rows))
	if len(rows) > 0 {
		gw, err := a.store.gatewayClientFor(c.Request.Context(), p.TenantID)
		if err != nil {
			writeGatewayError(c, err)
			return
		}
		vks, err := gw.ListVirtualKeys(c.Request.Context())
		if err != nil {
			writeGatewayError(c, err)
			return
		}
		byID := map[string]GatewayVK{}
		for _, vk := range vks {
			byID[vk.ID] = vk
		}
		for _, row := range rows {
			view := gatewayKeyBody{
				UserID: row.UserID, KeyFP: row.KeyFP,
				BudgetMax: row.BudgetMax, ResetDuration: row.ResetDuration,
				Status: row.Status,
			}
			if vk, ok := byID[row.VkID]; ok {
				if !vk.IsActive {
					view.Status = "disabled"
				}
				for _, b := range vk.Budgets {
					view.UsageCost += b.CurrentUsage
				}
			}
			out = append(out, view)
		}
	}
	runengine.WriteEnvelope(c, http.StatusOK, runengine.CodeOK, "", struct {
		Keys []gatewayKeyBody `json:"keys"`
	}{Keys: out})
}

// gatewayKeyWriteBody 是改额度/禁用/启用的请求体。
type gatewayKeyWriteBody struct {
	Budget  *gatewayBudgetBody `json:"budget"`
	Disable *bool              `json:"disable"`
}

// putGatewayKey 改一位成员的 VK：改额度 → 同步网关；禁用 → 网关禁＋状态落表（**禁用不删格**）。
func (a *API) putGatewayKey(c *gin.Context) {
	p, ok := requirePrincipal(c)
	if !ok {
		return
	}
	target := strings.TrimSpace(c.Param("userId"))
	if target == "" {
		runengine.WriteEnvelope(c, http.StatusBadRequest, runengine.CodeBadInput, "缺少成员 id", nil)
		return
	}
	var body gatewayKeyWriteBody
	if err := c.ShouldBindJSON(&body); err != nil {
		runengine.WriteEnvelope(c, http.StatusBadRequest, runengine.CodeBadJSON, "请求格式不对", nil)
		return
	}
	if err := validateGatewayBudget(body.Budget); err != nil {
		runengine.WriteEnvelope(c, http.StatusBadRequest, runengine.CodeGatewayConflict, err.Error(), nil)
		return
	}
	row, found, err := a.store.GetTenantGatewayKey(c.Request.Context(), p.TenantID, target)
	if err != nil {
		runengine.InternalError(c, err)
		return
	}
	if !found {
		runengine.WriteEnvelope(c, http.StatusNotFound, runengine.CodeGatewayNotConfigured, "这位成员还没有代配 VK", nil)
		return
	}
	gw, err := a.store.gatewayClientFor(c.Request.Context(), p.TenantID)
	if err != nil {
		writeGatewayError(c, err)
		return
	}
	if body.Budget != nil {
		if err := gw.UpdateVirtualKeyBudget(c.Request.Context(), row.VkID,
			GatewayBudget{MaxLimit: body.Budget.MaxLimit, ResetDuration: body.Budget.ResetDuration}); err != nil {
			writeGatewayError(c, err)
			return
		}
		row.BudgetMax, row.ResetDuration = body.Budget.MaxLimit, body.Budget.ResetDuration
		log.Printf("gateway: 改额度 tenant=%s admin=%s member=%s vk=%s max=%g/%s",
			p.TenantID, p.UserID, target, row.VkID, body.Budget.MaxLimit, body.Budget.ResetDuration)
	}
	if body.Disable != nil {
		active := !*body.Disable
		if err := gw.SetVirtualKeyActive(c.Request.Context(), row.VkID, active); err != nil {
			writeGatewayError(c, err)
			return
		}
		if *body.Disable {
			row.Status = "disabled"
		} else {
			row.Status = "active"
		}
		log.Printf("gateway: %s tenant=%s admin=%s member=%s vk=%s",
			map[bool]string{true: "禁用", false: "启用"}[*body.Disable], p.TenantID, p.UserID, target, row.VkID)
	}
	if err := a.store.UpsertTenantGatewayKey(c.Request.Context(), row); err != nil {
		runengine.InternalError(c, err)
		return
	}
	runengine.WriteEnvelope(c, http.StatusOK, runengine.CodeOK, "", gatewayKeyBody{
		UserID: row.UserID, KeyFP: row.KeyFP,
		BudgetMax: row.BudgetMax, ResetDuration: row.ResetDuration, Status: row.Status,
	})
}

// gatewayUsageRow 是对账并排的一行。
type gatewayUsageRow struct {
	UserID  string `json:"userId"`
	KeyFP   string `json:"keyFP"`
	Gateway struct {
		Prompt     int     `json:"prompt"`
		Completion int     `json:"completion"`
		Total      int     `json:"total"`
		Cost       float64 `json:"cost"`
		Calls      int     `json:"calls"`
	} `json:"gateway"`
	Local struct {
		Prompt     int `json:"prompt"`
		Completion int `json:"completion"`
		Total      int `json:"total"`
		Calls      int `json:"calls"`
	} `json:"local"`
	Delta struct {
		Total int `json:"total"`
		Calls int `json:"calls"`
	} `json:"delta"`
}

// getGatewayUsage 对账：左表＝网关 per-VK 用量，右表＝本地 model_call_logs 按 key_fp 聚合。
// 拉取失败回 121014 不伪造右表（施工包 M4）。
func (a *API) getGatewayUsage(c *gin.Context) {
	p, ok := requirePrincipal(c)
	if !ok {
		return
	}
	from, to := strings.TrimSpace(c.Query("from")), strings.TrimSpace(c.Query("to"))
	rows, err := a.store.ListTenantGatewayKeys(c.Request.Context(), p.TenantID)
	if err != nil {
		runengine.InternalError(c, err)
		return
	}
	out := make([]gatewayUsageRow, 0, len(rows))
	if len(rows) == 0 {
		runengine.WriteEnvelope(c, http.StatusOK, runengine.CodeOK, "", struct {
			Rows []gatewayUsageRow `json:"rows"`
		}{Rows: out})
		return
	}
	gw, err := a.store.gatewayClientFor(c.Request.Context(), p.TenantID)
	if err != nil {
		writeGatewayError(c, err)
		return
	}
	fps := make([]string, 0, len(rows))
	for _, r := range rows {
		fps = append(fps, r.KeyFP)
	}
	var localMap map[string]GatewayLocalUsage
	if ModelCallUsageByKeyFP != nil {
		localMap, err = ModelCallUsageByKeyFP(c.Request.Context(), p.TenantID, fps, from, to)
		if err != nil {
			runengine.InternalError(c, err)
			return
		}
	}
	for _, row := range rows {
		gu, err := gw.UsageByKey(c.Request.Context(), row.VkID, from, to)
		if err != nil {
			writeGatewayError(c, err)
			return
		}
		var view gatewayUsageRow
		view.UserID, view.KeyFP = row.UserID, row.KeyFP
		view.Gateway.Prompt, view.Gateway.Completion = gu.PromptTokens, gu.CompletionTokens
		view.Gateway.Total, view.Gateway.Cost, view.Gateway.Calls = gu.TotalTokens, gu.Cost, gu.Calls
		if lu, ok := localMap[row.KeyFP]; ok {
			view.Local.Prompt, view.Local.Completion = lu.Prompt, lu.Completion
			view.Local.Total, view.Local.Calls = lu.Total, lu.Calls
		}
		view.Delta.Total = view.Gateway.Total - view.Local.Total
		view.Delta.Calls = view.Gateway.Calls - view.Local.Calls
		out = append(out, view)
	}
	runengine.WriteEnvelope(c, http.StatusOK, runengine.CodeOK, "", struct {
		Rows []gatewayUsageRow `json:"rows"`
	}{Rows: out})
}

// GatewayLocalUsage 是本地 model_call_logs 按 key_fp 聚合的一行（右表）。
type GatewayLocalUsage struct {
	Prompt     int
	Completion int
	Total      int
	Calls      int
}

// ModelCallUsageByKeyFP 是本地用量聚合口（app 装配时指过来——表在 tm schema，
// schema 知识在组合根；SQL 直查，不动子仓 summary 函数，施工包 M4）。
var ModelCallUsageByKeyFP func(ctx context.Context, tenantID string, keyFPs []string, from, to string) (map[string]GatewayLocalUsage, error)
