package runengine

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"sort"
	"strings"

	"github.com/Ykworm/yk-tako-mem/calllog"
	"github.com/Ykworm/yk-tako-mem/modelconfig"
	"github.com/cloudwego/eino/components/model"
)

// TenantBuilt 是一次租户模型解析的成品。KeyFP 是密钥指纹，不是密钥。
type TenantBuilt struct {
	Chat     model.BaseChatModel
	Ref      string
	Protocol string
	Provider string
	ModelID  string
	KeyFP    string
	Vision   bool
	// ReasoningLevel 是这次建客户端烘焙进去的思考档位（doc/111）。空串 = 没调。
	ReasoningLevel string
}

// TenantModelSource 按调用方给的环境和缓存键建客户端。实现在 config.ModelRegistry，main 做适配。
// reasoningLevel 是思考档位（doc/111）：非空时按目录 patch 烘焙进客户端。
// catalogRef 是格子的正典 ref（doc/112 D4）：解析走自定义 token 时按它补目录元数据；空 = 不需要。
type TenantModelSource interface {
	Build(ctx context.Context, cacheKey, ref string, env []string, reasoningLevel, catalogRef string) (TenantBuilt, error)
}

// TenantModels 是一场租户 run、子代理、记忆抽取、摘要共用的解析口。
// 默认丢掉平台进程里的 *_API_KEY，只使用租户自己解开的密钥。
// durable 没有把密钥写进 SQLite，调用 UsePlatformKeys 后继续用进程环境里的密钥。
type TenantModels struct {
	source           TenantModelSource
	platform         []string
	rootRef          string
	keepPlatformKeys bool
	// slots 是模型配置真源（doc/109 M4）。空 = 没有用户级覆盖，一切与今天一致。
	slots *modelconfig.Resolver
}

// SetSlots 注入模型配置真源（app 装配时调一次，之后只读）。
func (m *TenantModels) SetSlots(r *modelconfig.Resolver) {
	if m != nil {
		m.slots = r
	}
}

// Slots 返回模型配置真源。没装返回 nil。
func (m *TenantModels) Slots() *modelconfig.Resolver {
	if m == nil {
		return nil
	}
	return m.slots
}

// UsePlatformKeys 让解析保留进程环境里的 *_API_KEY。租户自己带了同名密钥时，仍以租户的为准。
func (m *TenantModels) UsePlatformKeys() {
	if m != nil {
		m.keepPlatformKeys = true
	}
}

func NewTenantModels(source TenantModelSource, platform []string, rootRef string) *TenantModels {
	return &TenantModels{source: source, platform: append([]string{}, platform...), rootRef: rootRef}
}

func (m *TenantModels) RootRef() string {
	if m == nil {
		return ""
	}
	return m.rootRef
}

// PlatformEnv 是进程环境底噪（KEY=VALUE）。模型配置真源装配（域包）叠组织 Secrets 时用。
func (m *TenantModels) PlatformEnv() []string {
	if m == nil {
		return nil
	}
	return append([]string{}, m.platform...)
}

// KeepsPlatformKeys 报告解析是否保留进程环境里的 *_API_KEY（durable 形态）。
func (m *TenantModels) KeepsPlatformKeys() bool {
	return m != nil && m.keepPlatformKeys
}

// TenantEnvPairs 丢掉平台进程里的全部 *_API_KEY，再叠上租户自己的 secrets。
// 模型宿主域装配底噪环境时走这一份，与包内 tenantEnvPairs 同实现。
func TenantEnvPairs(platform []string, secrets map[string]string, keepPlatformKeys bool) []string {
	return tenantEnvPairs(platform, secrets, keepPlatformKeys)
}

// modelPlan 是一次模型解析的成品：给解析器的引用、环境变量对、客户端缓存键。
//
// 三个样是「同一份客户端」的身份：引用说调哪家哪个模型，环境变量对说拿哪把密钥走哪个地址，
// 缓存键说这份客户端归谁。三样齐了才是可比较的。
//
// Call 是模型调用日志要的那几样（用途、来源、级别、密钥指纹——见 modelcall.go）。
// **它们在建客户端的那一处填**：那一刻才知道这一份配置来自哪一级、用的哪一把密钥。
type modelPlan struct {
	// Ref 是给解析器的引用（厂商/模型）。
	Ref string
	// Env 是环境变量对（KEY=VALUE）。
	Env []string
	// CacheKey 是客户端缓存键。
	CacheKey string
	// ReasoningLevel 是思考档位（doc/111）：随生效记录带下来，烘焙进客户端。
	ReasoningLevel string
	// CatalogRef 是格子的正典 ref（doc/112 D4）：自定义 token 解析时按它补目录元数据。
	CatalogRef string
	// Call 是模型调用日志的身份。
	Call modelCallMeta
}

// Resolve 用租户解开的 secrets 盖住平台环境里的密钥，再按 tenant + ref + 配置版本取客户端。
//
// level 是这一份配置的生效级别（doc/109 M7 的调用日志要它）：
// 这一档走的是**组织**的配置（组织的 ModelRef + 组织 Secrets），记 org；
// 引用落到实例主模型时记 instance。
func (m *TenantModels) Resolve(ctx context.Context, tenantID, ref, level, configRaw string, secrets map[string]string) (TenantBuilt, string, error) {
	ref = strings.TrimSpace(ref)
	ver := ConfigVersion(configRaw)
	meta := agentCallMeta()
	meta.Level = level
	meta.TenantID = tenantID
	return m.buildPlan(ctx, modelPlan{
		Ref:      ref,
		Env:      tenantEnvPairs(m.platform, secrets, m.keepPlatformKeys),
		CacheKey: tenantID + "\x00" + ref + "\x00" + ver,
		Call:     meta,
	})
}

// buildPlan 按一份解析计划建客户端。返回的第二个值是缓存键的摘要（与今天同形）。
func (m *TenantModels) buildPlan(ctx context.Context, plan modelPlan) (TenantBuilt, string, error) {
	built, err := m.source.Build(ctx, plan.CacheKey, plan.Ref, plan.Env, plan.ReasoningLevel, plan.CatalogRef)
	if err != nil {
		return TenantBuilt{}, "", err
	}
	sum := sha256.Sum256([]byte(plan.CacheKey))
	if built.Chat != nil {
		meta := plan.Call
		// 这一把密钥的指纹：建客户端时才知道（拿到的是解析后的那把）。
		meta.KeyFP = built.KeyFP
		// 档位随客户端烘焙（doc/111）：调用日志记的是真正发出去的那一份。
		meta.ReasoningLevel = built.ReasoningLevel
		// 密钥明文只为清洗失败原因（不进任何日志）。
		meta.maskKeys = apiKeyValues(plan.Env)
		built.Chat = wrapChatModel(built.Chat, built.Ref, meta)
	}
	return built, hex.EncodeToString(sum[:]), nil
}

func ConfigVersion(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}

// ResolveAgent 解析这场 run 的模型。八处按租户解析模型的调用点统一走它。
//
// 优先级（doc/109 M5）：
//  1. 这次调用**显式要的**模型（子代理自带模型、任务自带 ref）——照旧优先，不叠用户级覆盖
//     （「让他们自己乱来就好」，不加约束）；
//  2. 用户自己填的 agent 格；
//  3. 组织 ModelRef；
//  4. 实例主模型。
//
// 用户级没生效时，引用、环境变量对、缓存键三样与今天**逐字节相同**——走的就是今天的 Resolve。
func (m *TenantModels) ResolveAgent(ctx context.Context, tenantID, userID, explicitRef, tenantRef, configRaw string, secrets map[string]string) (TenantBuilt, string, error) {
	ref := strings.TrimSpace(explicitRef)
	level := calllog.LevelOrg
	if ref == "" || IsInheritRef(ref) {
		eff, ok, err := m.userEffective(ctx, tenantID, userID, modelconfig.SlotAgent)
		if err != nil {
			return TenantBuilt{}, "", err
		}
		if ok {
			return m.resolveEffective(ctx, tenantID, userID, eff)
		}
		ref = tenantRef
		if strings.TrimSpace(tenantRef) == "" {
			// 组织没配 ModelRef、这次也没显式要模型 → 落到实例主模型。
			level = calllog.LevelInstance
		}
	}
	return m.Resolve(ctx, tenantID, EffectiveModelRef(ref, "", m.rootRef), level, configRaw, secrets)
}

// userEffective 问用户自己填的那一格。没填（或没装模型配置真源）→ found=false。
func (m *TenantModels) userEffective(ctx context.Context, tenantID, userID string, slot modelconfig.SlotName) (modelconfig.Effective, bool, error) {
	if m == nil || m.slots == nil || tenantID == "" || userID == "" {
		return modelconfig.Effective{}, false, nil
	}
	eff, err := m.slots.Effective(ctx, tenantID, userID, slot)
	if err != nil {
		return modelconfig.Effective{}, false, err
	}
	if eff.Level != modelconfig.LevelUser {
		return modelconfig.Effective{}, false, nil
	}
	return eff, true, nil
}

// resolveEffective 按生效记录建客户端：引用 + 环境变量对 + 缓存键。
//
// 缓存键 = Origin + "\x00" + 引用 + "\x00" + Version。Origin 带用户（用户级）或租户（组织级），
// 所以同租户两个填了同一把模型但密钥不同的人各拿各的客户端。
// 档位（doc/111）随生效记录进 Build——recordVersion 含档位列，换档即换缓存键。
func (m *TenantModels) resolveEffective(ctx context.Context, tenantID, userID string, eff modelconfig.Effective) (TenantBuilt, string, error) {
	pairs, ref, err := m.slots.SlotEnvFor(ctx, tenantID, userID, eff)
	if err != nil {
		return TenantBuilt{}, "", err
	}
	base, err := m.slots.BaseEnv(ctx, tenantID, eff.Level)
	if err != nil {
		return TenantBuilt{}, "", err
	}
	env := append(append([]string{}, base...), pairs...)
	cacheKey := eff.Origin + "\x00" + ref + "\x00" + eff.Version
	meta := agentCallMeta()
	meta.Level = string(eff.Level)
	meta.TenantID = tenantID
	meta.UserID = userID
	built, err := m.source.Build(ctx, cacheKey, ref, env, eff.Record.ReasoningLevel, eff.Record.Ref)
	if err != nil {
		return TenantBuilt{}, "", err
	}
	sum := sha256.Sum256([]byte(cacheKey))
	if built.Chat != nil {
		meta.KeyFP = built.KeyFP
		meta.ReasoningLevel = built.ReasoningLevel
		meta.maskKeys = apiKeyValues(env)
		built.Chat = wrapChatModel(built.Chat, built.Ref, meta)
	}
	return built, hex.EncodeToString(sum[:]), nil
}

func isAPIKeyEnv(name string) bool {
	return strings.HasSuffix(strings.ToUpper(name), "_API_KEY")
}

// IsAPIKeyEnv 报告这个环境变量名是不是 *_API_KEY。身份面把进程环境同步进租户密钥时用同一条规则。
func IsAPIKeyEnv(name string) bool { return isAPIKeyEnv(name) }

func hasKey(keys map[string]struct{}, key string) bool {
	_, ok := keys[key]
	return ok
}

// tenantEnvPairs 丢掉平台进程里的全部 *_API_KEY，再叠上租户自己的 secrets。
// 平台的 base URL、模型目录这类非密钥配置留着。租户没给的密钥不会从进程环境补上。
func tenantEnvPairs(platform []string, secrets map[string]string, keepPlatformKeys bool) []string {
	secretKeys := map[string]struct{}{}
	for k, v := range secrets {
		if strings.TrimSpace(k) != "" && v != "" {
			secretKeys[k] = struct{}{}
		}
	}
	out := make([]string, 0, len(platform)+len(secrets))
	for _, pair := range platform {
		k, _, ok := strings.Cut(pair, "=")
		if !ok {
			continue
		}
		if isAPIKeyEnv(k) && (!keepPlatformKeys || hasKey(secretKeys, k)) {
			continue
		}
		out = append(out, pair)
	}
	extras := make([]string, 0, len(secrets))
	for k, v := range secrets {
		if strings.TrimSpace(k) == "" || v == "" {
			continue
		}
		extras = append(extras, k+"="+v)
	}
	sort.Strings(extras)
	return append(out, extras...)
}

func UnsealSecretMap(in map[string]string) (map[string]string, error) {
	out := map[string]string{}
	for k, v := range in {
		plain, err := unsealSecret(v)
		if err != nil {
			return nil, err
		}
		if plain != "" {
			out[k] = plain
		}
	}
	return out, nil
}

func EffectiveModelRef(agentRef, tenantRef, rootRef string) string {
	if s := strings.TrimSpace(agentRef); s != "" && !IsInheritRef(s) {
		return s
	}
	if s := strings.TrimSpace(tenantRef); s != "" && !IsInheritRef(s) {
		return s
	}
	return strings.TrimSpace(rootRef)
}
