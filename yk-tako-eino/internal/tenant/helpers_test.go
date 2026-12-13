package tenant

// helpers_test.go — 域侧存储测试脚手架。
//
// 内核的测试助手（newTestStore / openDurableForTest）是包内私有的，域测试看不见；这里按同一
// 语义起一套：testpg 临时库 + 内核的 MigrateSchema（零 hooks，建表清单仍是内核那一份）。
// 与内核原件的差别只有一处：不经 runengine.OpenStore——域测试里不允许出现 *runengine.Store
// （scripts/check-dialogue-boundary-types.go 的硬规则）。

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Ykworm/yk-tako-mem/modelconfig"
	"github.com/gin-gonic/gin"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"

	"yk-tako-eino/internal/modelhost"
	"yk-tako-eino/internal/runengine"
	"yk-tako-eino/internal/testpg"
)

const testPGAdminDSN = "host=127.0.0.1 port=5433 dbname=postgres sslmode=disable"

func init() {
	// 用户级模型配置那张表：内核的迁移位置按原顺序调它（生产由 app 指过来）。
	runengine.ApplyModelConfigSchema = func(db *gorm.DB) error { return modelconfig.Migrate(db, "public") }
	// 模型宿主装配口：域测试不经 app init，这里再装一次（只在 _test.go，生产 tenant 不 import modelhost）。
	runengine.OrgModelSlotAt = modelhost.OrgModelSlot
	runengine.ListOrgModelSlotsAt = modelhost.ListOrgModelSlots
	runengine.UpsertOrgModelSlotTxAt = modelhost.UpsertOrgModelSlotTx
	runengine.WriteSlotErrorAt = modelhost.WriteSlotError
	runengine.BuildModelConfigAt = func(in runengine.ModelConfigBuildInput) *modelconfig.Resolver {
		return modelhost.NewResolver(modelhost.BuildInput{
			DB: in.DB, Redis: in.Redis, Models: in.Models, Opts: in.Opts,
			Spaces: in.Spaces, Org: in.Org, RT: in.RT,
		})
	}
}

func testPGDSN(db string) string {
	return fmt.Sprintf("host=127.0.0.1 port=5433 dbname=%s sslmode=disable", db)
}

// newTestStore 起一套隔离存储：临时 PG 库（内核建表清单）+ 域读写口。返回读写口与底层连接。
func newTestStore(t *testing.T) (*Store, *gorm.DB) {
	t.Helper()
	dbName, err := testpg.NewName()
	if err != nil {
		t.Fatal(err)
	}
	admin, err := gorm.Open(postgres.Open(testPGAdminDSN), &gorm.Config{})
	if err != nil {
		t.Fatalf("连 5433 失败（PG 需先起着）: %v", err)
	}
	if err := admin.Exec("CREATE DATABASE " + dbName).Error; err != nil {
		t.Fatalf("CREATE DATABASE %s: %v", dbName, err)
	}
	// 建库成功立刻挂 DROP：后面哪一步失败都不会漏库。
	testpg.RegisterDrop(t, admin, dbName)
	db, err := gorm.Open(postgres.Open(testPGDSN(dbName)), &gorm.Config{})
	if err != nil {
		t.Fatalf("连临时库 %s: %v", dbName, err)
	}
	if err := runengine.MigrateSchema(context.Background(), db, runengine.MigrationHooks{}); err != nil {
		t.Fatalf("MigrateSchema: %v", err)
	}
	t.Cleanup(func() {
		if sqlDB, err := db.DB(); err == nil {
			_ = sqlDB.Close()
		}
	})
	return NewStore(db), db
}

// newTestResolver 造模型配置真源：只给 PG 连接（签名不带 *Store），地址政策放开内网。
func newTestResolver(db *gorm.DB) *modelconfig.Resolver {
	models := runengine.NewTenantModels(nil, []string{}, "")
	return runengine.NewModelConfigOnDB(db, models, runengine.ModelConfigOptions{AllowPrivate: true})
}

// fakeModelSlots 是代配一格要模型宿主做的三件事的替身。
//
// 写格走真的 modelconfig.Resolver（真落库）；「回视图」这一步照内核 saveUserSlot 的映射写一遍——
// 真映射在内核，由内核的模型格用例钉；这里钉的是本包递给它的写入体与拿回来的视图。
type fakeModelSlots struct {
	slots *modelconfig.Resolver
	mu    sync.Mutex
	saved []runengine.ModelSlotWriteBody
}

func (f *fakeModelSlots) MemberSlotTarget(c *gin.Context, p runengine.Principal) (string, bool) {
	target := strings.TrimSpace(c.Param("user_id"))
	if target == "" {
		runengine.WriteEnvelope(c, http.StatusBadRequest, runengine.CodeBadInput, "缺少成员 id", nil)
		return "", false
	}
	return target, true
}

func (f *fakeModelSlots) SaveUserSlot(ctx context.Context, tenantID, targetUser, updatedBy string, slot modelconfig.SlotName, body runengine.ModelSlotWriteBody) (*runengine.ModelSlotViewBody, error) {
	f.mu.Lock()
	f.saved = append(f.saved, body)
	f.mu.Unlock()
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
	if body.APIKey == nil || *body.APIKey == runengine.MaskedSecretValue {
		in.KeepKey = true
	} else {
		in.APIKey = *body.APIKey
	}
	view, err := f.slots.Save(ctx, in)
	if err != nil {
		return nil, err
	}
	return &runengine.ModelSlotViewBody{
		Ref:            view.Ref,
		BaseURL:        view.BaseURL,
		Protocol:       view.Protocol,
		ProviderID:     view.ProviderID,
		ReasoningLevel: view.ReasoningLevel,
		KeyFP:          view.KeyFP,
		UpdatedAt:      view.UpdatedAt.UTC().Format(time.RFC3339),
	}, nil
}

func (f *fakeModelSlots) WriteSlotError(c *gin.Context, err error) {
	runengine.WriteEnvelope(c, http.StatusInternalServerError, runengine.CodeInternal, "测试替身不翻模型错误", nil)
}

// fakeSlotPusher 记下「真源变了就推 tm」被调了什么。真身在组合根（包内核的
// TmPushUserSlotFromTruth），推送体形状由内核的 tm 用例钉。
type fakeSlotPusher struct {
	mu    sync.Mutex
	calls [][3]string
}

func (p *fakeSlotPusher) PushUserSlotFromTruth(tenantID, userID, slot string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.calls = append(p.calls, [3]string{tenantID, userID, slot})
}

func (p *fakeSlotPusher) snapshot() [][3]string {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make([][3]string, len(p.calls))
	copy(out, p.calls)
	return out
}
