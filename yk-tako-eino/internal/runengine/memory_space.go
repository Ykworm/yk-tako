// 本文件：索引空间钩子留内核（结构重组第 9 步前置断环）。
// 模型宿主 → 记忆宿主的小边（hostSpaceEnsurer×1）：留内核适配，经 ApplyMemoryEnsureSpace
// 与 memPorts.RegisterReembed，不逼模型宿主 import 域。
package runengine

import (
	"context"
	"errors"
	"log"

	"github.com/Ykworm/yk-tako-mem/modelconfig"
	"gorm.io/gorm"
)

// errMemoryVectorUnwired 表示记忆内核的向量臂没有装配（app 没指过来）。
var errMemoryVectorUnwired = errors.New("记忆向量臂没有装配")

// ===== 索引空间钩子 =====

// hostSpaceEnsurer 是索引空间的钩子（**真实现**，不是占位）。
//
// 它把「这一格（引用 + 地址 + 维度）」变成一个真的索引空间：建表、建 HNSW 索引、写登记表，
// 一步做完、幂等（doc/109 §9.3；施工包 M6 §4.2）。
//
// 空间号由 modelconfig.SpaceID 决定——宿主与内核算出的是同一个值
// （内核与宿主都调那一个纯函数，不许两边各写一份 sha256）。
type hostSpaceEnsurer struct{ store *Store }

// EnsureSpace 保证这个空间存在，返回空间号。
//
// 顺带登记一条补算任务：用户第一次配 embedding、或换模型时，把这位用户看得见的 active 记忆
// 补到这个空间（键 reembed:<租户>:<用户>:<空间>，已有一条在排队就不重复登记）。
func (h hostSpaceEnsurer) EnsureSpace(ctx context.Context, in modelconfig.EnsureSpaceInput) (string, error) {
	if ApplyMemoryEnsureSpace == nil {
		return "", errMemoryVectorUnwired
	}
	db := (*gorm.DB)(nil)
	if h.store != nil {
		db = h.store.Postgres()
	}
	spaceID, err := ApplyMemoryEnsureSpace(ctx, db, in)
	if err != nil {
		return "", err
	}
	if in.UserID != "" && h.store != nil && h.store.memPorts.RegisterReembed != nil {
		if err := h.store.memPorts.RegisterReembed(ctx, in.TenantID, in.UserID, spaceID); err != nil {
			log.Printf("modelconfig: 登记补算任务失败（租户 %s 用户 %s 空间 %s）：%v",
				in.TenantID, in.UserID, spaceID, err)
		}
	}
	return spaceID, nil
}
