package runengine

// 本文件：记忆**向量臂**（doc/109 §9；施工包 M6）在宿主这一侧的接缝。
//
// 子仓的 memory 包不认识 tako 的任何包（scripts/check-package-boundaries.sh 是硬规则：
// runengine 生产代码不得 import 记忆内核），所以「这位用户此刻生效的 embedding 客户端是谁」
// 「他看得见哪些项目」「这个租户里谁在用 embedding」这三件事都由这里答，
// 内核只问，不自己找。
//
// 装配（internal/app/memory.go）把这里的东西包成内核的端口递进去。

import (
	"context"
	"strings"

	"github.com/Ykworm/yk-tako-mem/modelconfig"

	"yk-tako-eino/internal/config"
)

// ResolveEmbeddingPlan 解析一位用户此刻生效的 embedding。
//
// ok=false = 这位用户没配 embedding（LevelNone）或模型配置真源没装——调用方退回纯词面检索。
//
// 解析链还是**今天那一条**（internal/config 的 ResolveModelWithRef）：厂商目录只有一份解析链，
// 别处不要另写一遍（modelconfig_host.go 的 hostLocalResolver 也是包它）。
func ResolveEmbeddingPlan(ctx context.Context, store *Store, tenantID, userID string) (EmbeddingPlan, bool, error) {
	if store == nil || store.tenantModels == nil {
		return EmbeddingPlan{}, false, nil
	}
	slots := store.ModelConfig()
	if slots == nil || tenantID == "" || userID == "" {
		return EmbeddingPlan{}, false, nil
	}
	eff, err := slots.Effective(ctx, tenantID, userID, modelconfig.SlotEmbedding)
	if err != nil {
		return EmbeddingPlan{}, false, err
	}
	if eff.Level == modelconfig.LevelNone {
		return EmbeddingPlan{}, false, nil
	}
	// 空间身份：**这一格记录里的**引用与地址。留空的地址 = 厂商目录里的默认地址
	//（地址由引用决定，所以同引用同默认地址就是同一个空间）。
	spaceRef, spaceBase := eff.Record.Ref, eff.Record.BaseURL
	var env []string
	var ref string
	switch eff.Level {
	case modelconfig.LevelUser, modelconfig.LevelOrg:
		pairs, resolvedRef, err := slots.SlotEnvFor(ctx, tenantID, userID, eff)
		if err != nil {
			return EmbeddingPlan{}, false, err
		}
		base, err := slots.BaseEnv(ctx, tenantID, eff.Level)
		if err != nil {
			return EmbeddingPlan{}, false, err
		}
		env = append(append([]string{}, base...), pairs...)
		ref = resolvedRef
	default:
		// 实例默认（TAKO_MEMORY_VECTOR=on）：引用与密钥都按今天的取法
		//（进程环境 + 租户 secrets）。
		cfg, _, err := store.RuntimeConfigRecord(ctx, tenantID)
		if err != nil {
			return EmbeddingPlan{}, false, err
		}
		secrets, err := UnsealSecretMap(cfg.Secrets)
		if err != nil {
			return EmbeddingPlan{}, false, err
		}
		env = tenantEnvPairs(store.tenantModels.platform, secrets, store.tenantModels.keepPlatformKeys)
		ref = store.tenantModels.RootRef()
		spaceRef = ref
		spaceBase = ""
	}
	resolved, err := config.ResolveModelWithRef(config.Env(modelconfig.PairsToMap(env)), ref)
	if err != nil {
		return EmbeddingPlan{}, false, err
	}
	if strings.TrimSpace(resolved.Provider.BaseURL) == "" {
		return EmbeddingPlan{}, false, nil
	}
	return EmbeddingPlan{
		ClientBaseURL: resolved.Provider.BaseURL,
		APIKey:        resolved.Provider.APIKey,
		Model:         resolved.ModelID,
		SpaceRef:      spaceRef,
		SpaceBaseURL:  spaceBase,
		Level:         string(eff.Level),
		KeyFP:         eff.Fingerprint,
	}, true, nil
}

// TenantEmbeddingSpaces 列这个租户里**正在用 embedding** 的空间。
//
// 写一条 scope='workspace' 的记忆时，要给每个这样的空间各补一份向量
// （施工包 M6 §「什么时候补向量」第 2 行）：触发这次写入的人的空间 ∪ 组织级 embedding 的空间
// ∪ 本租户里每一位自己填了 embedding 的成员的空间。去重在函数里做。
func TenantEmbeddingSpaces(ctx context.Context, store *Store, tenantID, actorUserID string) ([]EmbeddingSpace, error) {
	if store == nil {
		return nil, nil
	}
	slots := store.ModelConfig()
	if slots == nil {
		return nil, nil
	}
	seen := map[string]bool{}
	out := []EmbeddingSpace{}
	add := func(ref, baseURL string) {
		if strings.TrimSpace(ref) == "" {
			return
		}
		id := modelconfig.SpaceID(ref, baseURL)
		if seen[id] {
			return
		}
		seen[id] = true
		out = append(out, EmbeddingSpace{SpaceID: id, Ref: ref, BaseURL: baseURL})
	}
	// ① 触发这次写入的人此刻生效的那个空间（他自己的，或组织级回退下来的）。
	if eff, err := slots.Effective(ctx, tenantID, actorUserID, modelconfig.SlotEmbedding); err == nil &&
		eff.Level != modelconfig.LevelNone {
		add(eff.Record.Ref, eff.Record.BaseURL)
	}
	// ② 组织级 embedding 的空间（真源：org_model_slot_settings，doc/109 §5.4）。
	if row, found, err := store.OrgModelSlot(ctx, tenantID, string(modelconfig.SlotEmbedding)); err == nil && found {
		add(row.Ref, row.BaseURL)
	}
	// ③ 本租户里每一位自己填了 embedding 的成员的空间。
	users, err := store.ListTenantEmbeddingUsers(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	for _, uid := range users {
		slot, ok, err := slots.UserSlot(ctx, tenantID, uid, modelconfig.SlotEmbedding)
		if err != nil || !ok {
			continue
		}
		add(slot.Ref, slot.BaseURL)
	}
	return out, nil
}

// ListTenantEmbeddingUsers 列这个租户里**自己填了 embedding** 的成员 id。
//
// 只看用户级那一格（model_slot_settings）：组织级那一格对全租户是一份，不按人分。
func (s *Store) ListTenantEmbeddingUsers(ctx context.Context, tenantID string) ([]string, error) {
	if s == nil || s.db == nil || tenantID == "" {
		return nil, nil
	}
	var ids []string
	err := s.db.WithContext(ctx).Raw(
		`SELECT DISTINCT m.user_id
		   FROM model_slot_settings m
		   JOIN tenant_members tm ON tm.user_id = m.user_id AND tm.tenant_id = m.tenant_id
		  WHERE m.tenant_id = ? AND m.slot = 'embedding' AND m.ref <> ''
		    AND tm.status = 'active'`, tenantID).Scan(&ids).Error
	if err != nil {
		return nil, err
	}
	return ids, nil
}

// ListUserWorkspaces 列一位用户可见的项目 id（补算任务要把项目域的记忆一起补）。
func ListUserWorkspaces(ctx context.Context, store *Store, tenantID, userID string) ([]string, error) {
	if store == nil || tenantID == "" || userID == "" {
		return nil, nil
	}
	rows, err := store.ListWorkspaces(ctx, tenantID, userID, "")
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(rows))
	for _, w := range rows {
		out = append(out, w.ID)
	}
	return out, nil
}

