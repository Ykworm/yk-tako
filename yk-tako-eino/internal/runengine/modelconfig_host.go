// 本文件：模型配置真源装配的内核薄封装。真实现已迁到 internal/modelhost；
// Spaces（hostSpaceEnsurer）仍在本包造——它要碰 memory 补算登记口。
package runengine

import (
	"github.com/Ykworm/yk-tako-mem/modelconfig"
	"gorm.io/gorm"
)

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
	if store == nil || BuildModelConfigAt == nil {
		return nil
	}
	return BuildModelConfigAt(ModelConfigBuildInput{
		DB:     store.Postgres(),
		Redis:  store.Redis(),
		Models: models,
		Opts:   opts,
		Spaces: hostSpaceEnsurer{store: store},
		Org:    store,
		RT:     store,
	})
}

// NewModelConfigOnDB 是给迁出域单测用的装配口：只给 PG 连接（签名不带 *Store），其余与
// NewModelConfig 逐项相同。生产装配走 NewModelConfig。
func NewModelConfigOnDB(db *gorm.DB, models *TenantModels, opts ModelConfigOptions) *modelconfig.Resolver {
	return NewModelConfig(NewBareStore(db, ""), models, opts)
}
