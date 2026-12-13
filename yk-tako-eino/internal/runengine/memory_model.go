// 本文件：记忆抽取模型解析留内核（结构重组第 9 步有意偏离）。
// 依赖 tenantmodel / modelcall（第 3 步有意留内核），搬走会逼导出 wrapChatModel / modelPlan。
package runengine

import (
	"context"
	"errors"
	"log"
	"strings"

	"github.com/Ykworm/yk-tako-mem/calllog"
	"github.com/Ykworm/yk-tako-mem/modelconfig"
	"github.com/cloudwego/eino/components/model"
)

// ErrTenantModelsUnwired 表示这份 Store 还没 SetTenantModels。
var ErrTenantModelsUnwired = errors.New("租户模型未装配")

// ResolveTenantMemoryModel 解析记忆抽取用的模型。
//
// 五跳（doc/109 §5.7）：用户的记忆抽取 → 组织的记忆抽取 → 用户的 agent → 组织的 agent → 实例默认。
// 前三跳命中 = 用户级或组织级抽取格命中，按 M4 的办法建客户端（缓存键用 Origin）。
// 第四跳（组织的 agent，也就是组织 ModelRef）与第五跳（实例默认）走**今天的路**——
// 那一档不是 Slot 记录（组织 agent 是 ModelRef + Secrets），今天的 Resolve 原样处理；
// 走今天的路还保证「谁都没填」时引用、环境变量对、缓存键三样与今天逐字节相同。
func (s *Store) ResolveTenantMemoryModel(ctx context.Context, tenantID, userID string) (model.BaseChatModel, error) {
	if s == nil || s.tenantModels == nil {
		return nil, ErrTenantModelsUnwired
	}
	plan, err := s.planMemoryModel(ctx, tenantID, userID)
	if err != nil {
		return nil, err
	}
	built, _, err := s.tenantModels.buildPlan(ctx, plan)
	if err != nil {
		return nil, err
	}
	log.Printf("memory model tenant=%s user=%s ref=%s provider=%s", tenantID, userID, built.Ref, built.Provider)
	return built.Chat, nil
}

// planMemoryModel 算出这场记忆抽取用哪份模型（引用 / 环境变量对 / 缓存键）。
func (s *Store) planMemoryModel(ctx context.Context, tenantID, userID string) (modelPlan, error) {
	cfg, raw, err := s.RuntimeConfigRecord(ctx, tenantID)
	if err != nil {
		return modelPlan{}, err
	}
	secrets, err := UnsealSecretMap(cfg.Secrets)
	if err != nil {
		return modelPlan{}, err
	}
	if slots := s.ModelConfig(); slots != nil && tenantID != "" {
		eff, err := slots.Effective(ctx, tenantID, userID, modelconfig.SlotMemoryExtract)
		if err != nil {
			return modelPlan{}, err
		}
		if eff.Level == modelconfig.LevelUser ||
			(eff.Level == modelconfig.LevelOrg && eff.Via == modelconfig.SlotMemoryExtract) {
			return s.planSlotModel(ctx, tenantID, userID, eff)
		}
	}
	// 都没命中：原样走今天的公式（引用、环境变量对、缓存键三样都不变）。
	ref := EffectiveModelRef("", cfg.ModelRef, s.tenantModels.RootRef())
	level := calllog.LevelOrg
	if strings.TrimSpace(cfg.ModelRef) == "" {
		// 组织没配 ModelRef → 落到实例主模型。
		level = calllog.LevelInstance
	}
	meta := extractCallMeta()
	meta.Level = level
	meta.TenantID = tenantID
	meta.UserID = userID
	return modelPlan{
		Ref:      ref,
		Env:      tenantEnvPairs(s.tenantModels.platform, secrets, s.tenantModels.keepPlatformKeys),
		CacheKey: tenantID + "\x00" + ref + "\x00" + ConfigVersion(raw),
		Call:     meta,
	}, nil
}

// planSlotModel 按一次生效结果算解析计划（引用 / 环境变量对 / 缓存键）。
func (s *Store) planSlotModel(ctx context.Context, tenantID, userID string, eff modelconfig.Effective) (modelPlan, error) {
	slots := s.ModelConfig()
	pairs, ref, err := slots.SlotEnvFor(ctx, tenantID, userID, eff)
	if err != nil {
		return modelPlan{}, err
	}
	base, err := slots.BaseEnv(ctx, tenantID, eff.Level)
	if err != nil {
		return modelPlan{}, err
	}
	meta := extractCallMeta()
	meta.Level = string(eff.Level)
	meta.TenantID = tenantID
	meta.UserID = userID
	return modelPlan{
		Ref:            ref,
		Env:            append(append([]string{}, base...), pairs...),
		CacheKey:       eff.Origin + "\x00" + ref + "\x00" + eff.Version,
		ReasoningLevel: eff.Record.ReasoningLevel,
		CatalogRef:     eff.Record.Ref,
		Call:           meta,
	}, nil
}

// MemoryResidentRunes 读租户常驻预算。出错由内核退回默认 2200。
func (s *Store) MemoryResidentRunes(ctx context.Context, tenantID string) (int, error) {
	cfg, err := s.GetRuntimeConfig(ctx, tenantID)
	if err != nil {
		return 0, err
	}
	return cfg.Memory.ResidentRunes, nil
}
