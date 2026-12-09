// 本文件：模型配置真源（doc/109 M4）在宿主这一侧的接缝。
//
// 子仓的 modelconfig 包**不认** tako 的任何包（scripts/check-package-boundaries.sh 是硬规则），
// 所以厂商目录、加解密、广播、底噪环境、embedding 实测都由这里递进去——它只问，不自己找。
//
// 这一层只做「翻译」：把子仓问的问题接到宿主已有的那几处实现上，不重写一遍逻辑。
package runengine

import (
	"context"
	"errors"
	"net"
	"strconv"
	"strings"

	"github.com/redis/go-redis/v9"

	"github.com/Ykworm/yk-tako-mem/modelconfig"

	"yk-tako-eino/internal/config"
)

// ===== 加解密与指纹 =====

// hostSealer 把子仓要的加解密与指纹接到 tako 自己那两把函数上。
//
// 指纹沿用 internal/config 里算 KeyFP 的那个函数（modelregistry.go 的 keyFingerprint，
// sha256 前 6 字节的十六进制 = 12 位）——**不许另发明一个哈希**。
type hostSealer struct{}

func (hostSealer) Seal(plain string) (string, error) { return sealSecret(plain) }

func (hostSealer) Open(sealed string) (string, error) { return unsealSecret(sealed) }

func (hostSealer) Fingerprint(plain string) string { return config.KeyFingerprint(plain) }

// ===== 变更广播 =====

// hostBus 是 Redis 广播。频道 tm:modelcfg:v1，消息里只有租户与用户——**没有密钥**。
type hostBus struct{ rdb *redis.Client }

func (b hostBus) Publish(ctx context.Context, channel string, msg []byte) error {
	if b.rdb == nil {
		return errors.New("redis 没有装配，广播发不出去")
	}
	return b.rdb.Publish(ctx, channel, msg).Err()
}

func (b hostBus) Subscribe(ctx context.Context, channel string, handle func(msg []byte)) (func(), error) {
	if b.rdb == nil {
		return nil, errors.New("redis 没有装配，订阅发不出去")
	}
	sub := b.rdb.Subscribe(ctx, channel)
	go func() {
		for msg := range sub.Channel() {
			handle([]byte(msg.Payload))
		}
	}()
	return func() { _ = sub.Close() }, nil
}

// ===== 组织级配置 =====

// hostOrgSource 读组织级的配置。
//
// 组织级两格（memory.extract / embedding）的真源是 org_model_slot_settings
// （doc/109 §5.4，2026-12-08 拍板落独立表）；agent 那一格沿用 tenant_settings 的
// ModelRef + Secrets（它同时是 run 的默认模型，不进记忆的格表）。
// version 是表行的 version 列（D5）——不再用 runtime-config 原文哈希：
// 哈希口径在换表后没有对应物，而且缓存键不该跟着 JSON 里任何无关改动一起失效。
type hostOrgSource struct{ store *Store }

func (s hostOrgSource) LookupOrgSlot(ctx context.Context, tenantID string, slot modelconfig.SlotName) (modelconfig.Slot, bool, string, error) {
	if slot != modelconfig.SlotMemoryExtract && slot != modelconfig.SlotEmbedding {
		return modelconfig.Slot{}, false, "", nil
	}
	row, found, err := s.store.OrgModelSlot(ctx, tenantID, string(slot))
	if err != nil {
		return modelconfig.Slot{}, false, "", err
	}
	version := ""
	if found {
		version = strconv.FormatInt(row.Version, 10)
	}
	if !found || strings.TrimSpace(row.Ref) == "" {
		return modelconfig.Slot{}, false, version, nil
	}
	key, err := unsealSecret(row.APIKeySealed)
	if err != nil {
		return modelconfig.Slot{}, false, version, err
	}
	return modelconfig.Slot{
		Ref:            row.Ref,
		BaseURL:        row.BaseURL,
		Protocol:       row.Protocol,
		APIKey:         key,
		ProviderID:     row.ProviderID,
		ReasoningLevel: row.ReasoningLevel,
	}, true, version, nil
}

func (s hostOrgSource) LookupOrgAgent(ctx context.Context, tenantID string) (modelconfig.Slot, bool, string, error) {
	cfg, raw, err := s.store.RuntimeConfigRecord(ctx, tenantID)
	if err != nil {
		return modelconfig.Slot{}, false, "", err
	}
	version := configVersion(raw)
	ref := strings.TrimSpace(cfg.ModelRef)
	if ref == "" || isInheritRef(ref) {
		return modelconfig.Slot{}, false, version, nil
	}
	return modelconfig.Slot{Ref: ref}, true, version, nil
}

// ===== 底噪环境 =====

// hostEnvProvider 给一次解析提供底噪：平台环境（去掉 *_API_KEY）再叠组织 Secrets。
//
// 用户级那一档**不带组织 Secrets 里的 *_BASE_URL**：成员自己的密钥不该被发到
// 管理员填的地址去（doc/109 M4 §「一格长什么样」）。
type hostEnvProvider struct {
	store  *Store
	models *TenantModels
}

func (p hostEnvProvider) BaseEnv(ctx context.Context, tenantID string, level modelconfig.Level) ([]string, error) {
	cfg, _, err := p.store.RuntimeConfigRecord(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	secrets, err := unsealSecretMap(cfg.Secrets)
	if err != nil {
		return nil, err
	}
	if level == modelconfig.LevelUser {
		secrets = secretsWithoutBaseURL(secrets)
	}
	return tenantEnvPairs(p.models.platform, secrets, p.models.keepPlatformKeys), nil
}

// secretsWithoutBaseURL 去掉组织 Secrets 里的 *_BASE_URL 键。
func secretsWithoutBaseURL(secrets map[string]string) map[string]string {
	out := make(map[string]string, len(secrets))
	for k, v := range secrets {
		if strings.HasSuffix(strings.ToUpper(k), "_BASE_URL") {
			continue
		}
		out[k] = v
	}
	return out
}

// ===== 厂商目录 =====

// hostLocalResolver 是厂商目录的本地试解析。
//
// 纯本地：读目录与环境变量，不发网络请求。宿主的实现包住 internal/config 的
// ResolveModelWithRef——**厂商目录只有这一份解析链**，别处不要另写一遍。
type hostLocalResolver struct{}

func (hostLocalResolver) ResolveLocal(ctx context.Context, ref string, env map[string]string) (modelconfig.LocalResolved, error) {
	resolved, err := config.ResolveModelWithRef(config.Env(env), ref)
	if err != nil {
		return modelconfig.LocalResolved{}, err
	}
	return modelconfig.LocalResolved{
		Provider: resolved.Provider.ID,
		ModelID:  resolved.ModelID,
		BaseURL:  resolved.Provider.BaseURL,
		Protocol: string(resolved.Provider.Protocol),
	}, nil
}

func (hostLocalResolver) Provider(ctx context.Context, id string) (modelconfig.ProviderInfo, bool) {
	preset, ok := config.ProviderPresetByID(id)
	if !ok {
		return modelconfig.ProviderInfo{}, false
	}
	return modelconfig.ProviderInfo{
		ID:        preset.ID,
		APIKeyEnv: preset.APIKeyEnv,
		BaseURL:   preset.BaseURL,
		Protocol:  string(preset.Protocol),
	}, true
}

// ModelReasoning 查目录里「厂商 + 模型」那一条的档位表（doc/111 M3 校验用）。
func (hostLocalResolver) ModelReasoning(ctx context.Context, providerID, modelID string) ([]string, bool) {
	m, ok := config.ModelPresetByID(providerID, modelID)
	if !ok || m.Reasoning == nil {
		return nil, false
	}
	return m.Reasoning.Values, true
}

// ===== 租户供应商 =====

// hostTenantProviders 把子仓问的「租户供应商 key」接到 tenant_providers 表上（doc/111 M2）。
// 只回**启用**的行：没启用的行当「这一层没有」处理（Enabled 原样带出，由子仓判）。
type hostTenantProviders struct{ store *Store }

func (s hostTenantProviders) LookupTenantProvider(ctx context.Context, tenantID, providerID string) (modelconfig.TenantProvider, bool, error) {
	row, found, err := s.store.GetTenantProvider(ctx, tenantID, providerID)
	if err != nil || !found {
		return modelconfig.TenantProvider{}, found, err
	}
	key, err := unsealSecret(row.APIKeySealed)
	if err != nil {
		return modelconfig.TenantProvider{}, false, err
	}
	return modelconfig.TenantProvider{
		APIKey:          key,
		BaseURLOverride: row.BaseURLOverride,
		Enabled:         row.Enabled,
	}, true, nil
}

// ===== 索引空间钩子 =====
//
// 真实现在 memory_vector_host.go（hostSpaceEnsurer）：建表、建 HNSW 索引、写登记表，
// 一步做完、幂等。空间号由 modelconfig.SpaceID 决定——宿主与内核算出的是同一个值。

// ===== 装配 =====

// ModelConfigOptions 是装配模型配置真源要的东西。
type ModelConfigOptions struct {
	// AllowPrivate 放开用户自填地址的出站校验（TAKO_MODEL_URL_ALLOW_PRIVATE=on 或 -dev 模式）。
	AllowPrivate bool
	// InstanceRef 是实例默认的模型引用（TAKO_MODEL）。
	InstanceRef string
	// InstanceEmbedding 是 TAKO_MEMORY_VECTOR=on。off 时 embedding 没有实例默认。
	InstanceEmbedding bool
}

// NewModelConfig 装配模型配置真源这一侧。
//
// 装出来的东西挂在 store 上（SetModelConfig）；八处按租户解析模型的调用点与六个新端点都走它。
func NewModelConfig(store *Store, models *TenantModels, opts ModelConfigOptions) *modelconfig.Resolver {
	if store == nil {
		return nil
	}
	instanceRef := opts.InstanceRef
	if instanceRef == "" && models != nil {
		instanceRef = models.RootRef()
	}
	return modelconfig.NewResolver(modelconfig.Options{
		DB:     store.Postgres(),
		Sealer: hostSealer{},
		Bus:    hostBus{rdb: store.Redis()},
		Org:    hostOrgSource{store: store},
		Env:    hostEnvProvider{store: store, models: models},
		Local:  hostLocalResolver{},
		Spaces: hostSpaceEnsurer{store: store},
		Policy: modelconfig.AddressPolicy{AllowPrivate: opts.AllowPrivate},
		Lookup: modelconfig.HostLookup(netHostLookup),
		// 租户供应商 key 仓（doc/111 M2）：三格级联的「供应商 → key」解析层。
		Providers: hostTenantProviders{store: store},
		// InstanceRef 由宿主按今天的取法给（TAKO_MODEL）。
		InstanceRef:             instanceRef,
		InstanceEmbeddingEnabled: opts.InstanceEmbedding,
	})
}

// netHostLookup 是生产用的主机名解析。
func netHostLookup(ctx context.Context, host string) ([]string, error) {
	return net.DefaultResolver.LookupHost(ctx, host)
}
