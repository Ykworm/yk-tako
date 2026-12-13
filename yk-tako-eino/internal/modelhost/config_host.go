// 本文件：模型配置真源（doc/109 M4）在宿主这一侧的接缝。
//
// 子仓的 modelconfig 包不认 tako 的任何包，所以厂商目录、加解密、广播、底噪环境、
// embedding 实测都由这里递进去。Spaces（索引空间钩子）仍由内核造好递进来——
// 它要碰 memory 补算登记口。
package modelhost

import (
	"context"
	"errors"
	"net"
	"strconv"
	"strings"

	"github.com/redis/go-redis/v9"
	"gorm.io/gorm"

	"github.com/Ykworm/yk-tako-mem/modelconfig"

	"yk-tako-eino/internal/config"
	"yk-tako-eino/internal/runengine"
)

// ===== 加解密与指纹 =====

type hostSealer struct{}

func (hostSealer) Seal(plain string) (string, error) { return runengine.SealSecret(plain) }

func (hostSealer) Open(sealed string) (string, error) { return runengine.UnsealSecret(sealed) }

func (hostSealer) Fingerprint(plain string) string { return config.KeyFingerprint(plain) }

// ===== 变更广播 =====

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

// OrgSlotReader 读组织格独立表（内核 Store 薄封装实现）。
type OrgSlotReader interface {
	OrgModelSlot(ctx context.Context, tenantID, slot string) (runengine.OrgModelSlotRow, bool, error)
}

// RuntimeConfigReader 读组织运行时配置原文（内核 Store 实现）。
type RuntimeConfigReader interface {
	RuntimeConfigRecord(ctx context.Context, tenantID string) (runengine.RuntimeConfig, string, error)
}

type hostOrgSource struct {
	org OrgSlotReader
	rt  RuntimeConfigReader
}

func (s hostOrgSource) LookupOrgSlot(ctx context.Context, tenantID string, slot modelconfig.SlotName) (modelconfig.Slot, bool, string, error) {
	if slot != modelconfig.SlotMemoryExtract && slot != modelconfig.SlotEmbedding {
		return modelconfig.Slot{}, false, "", nil
	}
	row, found, err := s.org.OrgModelSlot(ctx, tenantID, string(slot))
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
	key, err := runengine.UnsealSecret(row.APIKeySealed)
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
	cfg, raw, err := s.rt.RuntimeConfigRecord(ctx, tenantID)
	if err != nil {
		return modelconfig.Slot{}, false, "", err
	}
	version := runengine.ConfigVersion(raw)
	ref := strings.TrimSpace(cfg.ModelRef)
	if ref == "" || runengine.IsInheritRef(ref) {
		return modelconfig.Slot{}, false, version, nil
	}
	return modelconfig.Slot{Ref: ref}, true, version, nil
}

// ===== 底噪环境 =====

type hostEnvProvider struct {
	rt     RuntimeConfigReader
	models *runengine.TenantModels
}

func (p hostEnvProvider) BaseEnv(ctx context.Context, tenantID string, level modelconfig.Level) ([]string, error) {
	cfg, _, err := p.rt.RuntimeConfigRecord(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	secrets, err := runengine.UnsealSecretMap(cfg.Secrets)
	if err != nil {
		return nil, err
	}
	if level == modelconfig.LevelUser {
		secrets = secretsWithoutBaseURL(secrets)
	}
	return runengine.TenantEnvPairs(p.models.PlatformEnv(), secrets, p.models.KeepsPlatformKeys()), nil
}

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

func (hostLocalResolver) ModelReasoning(ctx context.Context, providerID, modelID string) ([]string, bool) {
	m, ok := config.ModelPresetByID(providerID, modelID)
	if !ok || m.Reasoning == nil {
		return nil, false
	}
	return m.Reasoning.Values, true
}

// ===== 租户供应商 =====

type hostTenantProviders struct{}

func (hostTenantProviders) LookupTenantProvider(ctx context.Context, tenantID, providerID string) (modelconfig.TenantProvider, bool, error) {
	if runengine.TenantProviders == nil {
		return modelconfig.TenantProvider{}, false, nil
	}
	row, found, err := runengine.TenantProviders.GetTenantProvider(ctx, tenantID, providerID)
	if err != nil || !found {
		return modelconfig.TenantProvider{}, found, err
	}
	key, err := runengine.UnsealSecret(row.APIKeySealed)
	if err != nil {
		return modelconfig.TenantProvider{}, false, err
	}
	return modelconfig.TenantProvider{
		APIKey:          key,
		BaseURLOverride: row.BaseURLOverride,
		Enabled:         row.Enabled,
	}, true, nil
}

// ===== 装配 =====

// ModelConfigOptions 与内核同形（组合根 / 域测试共用）。
type ModelConfigOptions = runengine.ModelConfigOptions

// BuildInput 是装配解析器要的宿主依赖（不含 *runengine.Store）。
type BuildInput struct {
	DB     *gorm.DB
	Redis  *redis.Client
	Models *runengine.TenantModels
	Opts   runengine.ModelConfigOptions
	// Spaces 由内核造好递进来（要碰 memory 补算登记）。
	Spaces modelconfig.SpaceEnsurer
	Org    OrgSlotReader
	RT     RuntimeConfigReader
}

// NewResolver 装配模型配置真源这一侧。
func NewResolver(in BuildInput) *modelconfig.Resolver {
	if in.DB == nil {
		return nil
	}
	instanceRef := in.Opts.InstanceRef
	if instanceRef == "" && in.Models != nil {
		instanceRef = in.Models.RootRef()
	}
	return modelconfig.NewResolver(modelconfig.Options{
		DB:                       in.DB,
		Sealer:                   hostSealer{},
		Bus:                      hostBus{rdb: in.Redis},
		Org:                      hostOrgSource{org: in.Org, rt: in.RT},
		Env:                      hostEnvProvider{rt: in.RT, models: in.Models},
		Local:                    hostLocalResolver{},
		Spaces:                   in.Spaces,
		Policy:                   modelconfig.AddressPolicy{AllowPrivate: in.Opts.AllowPrivate},
		Lookup:                   modelconfig.HostLookup(netHostLookup),
		Providers:                hostTenantProviders{},
		InstanceRef:              instanceRef,
		InstanceEmbeddingEnabled: in.Opts.InstanceEmbedding,
	})
}

func netHostLookup(ctx context.Context, host string) ([]string, error) {
	return net.DefaultResolver.LookupHost(ctx, host)
}
