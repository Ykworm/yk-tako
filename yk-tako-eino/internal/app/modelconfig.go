// 本文件：模型配置真源（doc/109 第一包 M4）在组合根这一侧的装配。
//
// 子仓的 modelconfig 包不认 tako 的任何包，所以：
//   - 迁移函数由 app 指给引擎（引擎在自己的迁移位置调它，不 import 子仓）；
//   - embedding 维度实测口的真身在 memory 包里，由 app 转接（app 可以 import memory）。
package app

import (
	"context"

	"github.com/Ykworm/yk-tako-mem/memory"
	"github.com/Ykworm/yk-tako-mem/modelconfig"
	"gorm.io/gorm"

	"yk-tako-eino/internal/runengine"
)

func init() {
	// 用户级模型配置那张表（model_slot_settings）。引擎在自己的迁移位置按原顺序调它。
	runengine.ApplyModelConfigSchema = func(db *gorm.DB) error { return modelconfig.Migrate(db, "public") }
	runengine.ApplyDurableModelConfigSchema = func(db *gorm.DB) error { return modelconfig.Migrate(db, "") }
}

// ModelConfigSetup 是启动期从环境和旗标抄来的模型配置开关。
type ModelConfigSetup struct {
	// AllowPrivate 放开用户自填地址的出站校验（TAKO_MODEL_URL_ALLOW_PRIVATE=on，或 -dev 模式）。
	AllowPrivate bool
	// InstanceEmbedding 是 TAKO_MEMORY_VECTOR=on。off 时 embedding 没有实例默认。
	InstanceEmbedding bool
}

// ComposeModelConfig 装配模型配置真源这一侧，并把装配好的东西挂到 store 与租户模型口上。
//
// 装配好的解析器同时订阅变更广播（Redis 频道 tm:modelcfg:v1）。
func ComposeModelConfig(store *runengine.Store, models *runengine.TenantModels, setup ModelConfigSetup) *modelconfig.Resolver {
	if store == nil || models == nil {
		return nil
	}
	resolver := runengine.NewModelConfig(store, models, runengine.ModelConfigOptions{
		AllowPrivate:      setup.AllowPrivate,
		InstanceEmbedding: setup.InstanceEmbedding,
	})
	if resolver == nil {
		return nil
	}
	resolver.SetProber(embedProber{})
	store.SetModelConfig(resolver)
	models.SetSlots(resolver)
	resolver.Start(context.Background())
	return resolver
}

// embedProber 把「embedding 维度实测」这个口转调记忆内核的 embedding 客户端
// （third_party/yk-tako-mem/memory/embedding.go 的 ProbeDim）。
type embedProber struct{}

func (embedProber) ProbeDim(ctx context.Context, in modelconfig.ProbeInput) (int, error) {
	client := memory.NewEmbedder(memory.EmbedConfig{
		BaseURL: in.BaseURL,
		APIKey:  in.APIKey,
		Model:   in.Model,
		Timeout: in.Timeout,
	})
	return client.ProbeDim(ctx)
}
