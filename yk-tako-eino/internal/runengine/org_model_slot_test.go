package runengine

// 本文件：组织两格落独立表的测试（doc/109 §5.4；施工包 M9／D4／D5）。
//
// 覆盖：写透（PUT → 表行，version 递增，null 删行，缺席不动）、JSON 视图不变、
// 存量搬家（幂等、密钥原样搬、已有更新行跳过）、LookupOrgSlot 读表（D5 版本口径）、
// 即时推挂点（改一格 → 推送函数被调用；清空 → 推软删；没碰格 → 不推）。

import (
	"context"
	"encoding/json"
	"net/http"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Ykworm/yk-tako-mem/modelconfig"
)

// TestPutRuntimeConfigWritesOrgSlotsToTable：PUT 组织格 → 表行落真源；
// 再存 version+1；缺席不动；null 删行。GET 的 JSON 视图由既有契约测试钉（不变）。
func TestPutRuntimeConfigWritesOrgSlotsToTable(t *testing.T) {
	r, s, email, tenantID := slotRouter(t)
	w := cookieLogin(t, r, email)
	cookie := sessionCookieValue(t, w)
	ctx := context.Background()

	// 存一格组织级抽取模型 → 表里 version 1。
	w = slotRequest(t, r, cookie, http.MethodPut, "/api/tenants/"+tenantID+"/runtime-config",
		`{"modelRef":"deepseek/deepseek-chat","mcpServers":{},"secrets":{},"sandbox":{"network":false},`+
			`"memoryExtract":{"ref":"openai/gpt-4o","apiKey":"sk-org"}}`)
	if w.Code != http.StatusOK {
		t.Fatalf("PUT runtime-config = %d %s", w.Code, w.Body.String())
	}
	row, found, err := s.OrgModelSlot(ctx, tenantID, "memory.extract")
	if err != nil || !found {
		t.Fatalf("表里没有 memory.extract 行：found=%v err=%v", found, err)
	}
	if row.Ref != "openai/gpt-4o" || row.Version != 1 {
		t.Fatalf("表行 = %+v, want ref=openai/gpt-4o version=1", row)
	}
	if row.APIKeySealed == "" || row.APIKeySealed == "sk-org" || !strings.HasPrefix(row.APIKeySealed, "seal") {
		t.Fatalf("密钥没有封存落表：%q", row.APIKeySealed)
	}
	if plain, err := unsealSecret(row.APIKeySealed); err != nil || plain != "sk-org" {
		t.Fatalf("表里的密钥解封 = %q err=%v, want sk-org", plain, err)
	}
	if row.KeyFP == "" {
		t.Fatal("key_fp 没落表")
	}

	// 再存一次（换引用）→ version 2。
	w = slotRequest(t, r, cookie, http.MethodPut, "/api/tenants/"+tenantID+"/runtime-config",
		`{"modelRef":"deepseek/deepseek-chat","mcpServers":{},"secrets":{},"sandbox":{"network":false},`+
			`"memoryExtract":{"ref":"deepseek/deepseek-chat","apiKey":"sk-org-2"}}`)
	if w.Code != http.StatusOK {
		t.Fatalf("PUT runtime-config = %d %s", w.Code, w.Body.String())
	}
	row, found, err = s.OrgModelSlot(ctx, tenantID, "memory.extract")
	if err != nil || !found {
		t.Fatalf("表里没有 memory.extract 行：found=%v err=%v", found, err)
	}
	if row.Ref != "deepseek/deepseek-chat" || row.Version != 2 {
		t.Fatalf("表行 = %+v, want ref=deepseek/deepseek-chat version=2", row)
	}

	// 老前端整份回存（body 里没有新键）→ 表行不动（version 不变）。
	w = slotRequest(t, r, cookie, http.MethodPut, "/api/tenants/"+tenantID+"/runtime-config",
		`{"modelRef":"deepseek/deepseek-chat","mcpServers":{},"secrets":{},"sandbox":{"network":false}}`)
	if w.Code != http.StatusOK {
		t.Fatalf("PUT runtime-config = %d %s", w.Code, w.Body.String())
	}
	row, _, err = s.OrgModelSlot(ctx, tenantID, "memory.extract")
	if err != nil || row.Version != 2 || row.Ref != "deepseek/deepseek-chat" {
		t.Fatalf("缺席键动了表行：%+v err=%v", row, err)
	}

	// 给 null = 清空这一格 → 表行删掉。
	w = slotRequest(t, r, cookie, http.MethodPut, "/api/tenants/"+tenantID+"/runtime-config",
		`{"modelRef":"deepseek/deepseek-chat","mcpServers":{},"secrets":{},"sandbox":{"network":false},"memoryExtract":null}`)
	if w.Code != http.StatusOK {
		t.Fatalf("PUT runtime-config = %d %s", w.Code, w.Body.String())
	}
	if _, found, err = s.OrgModelSlot(ctx, tenantID, "memory.extract"); err != nil || found {
		t.Fatalf("null 后表行还在：found=%v err=%v", found, err)
	}
}

// TestPutRuntimeConfigPushesOrgSlots：D4 挂点——碰了格才推；覆盖推真源、清空推软删；
// 没碰格（老前端整份回存）不推。
func TestPutRuntimeConfigPushesOrgSlots(t *testing.T) {
	r, s, email, tenantID := slotRouter(t)
	w := cookieLogin(t, r, email)
	cookie := sessionCookieValue(t, w)

	var truthCalls, deletedCalls int64
	var deletedSlots []string
	origTruth, origDeleted := tmPushOrgSlotsFromTruthHook, tmPushOrgSlotDeletedHook
	tmPushOrgSlotsFromTruthHook = func(store *Store, orgID string) {
		if store != s || orgID != tenantID {
			t.Errorf("推送挂点拿到错的参数：orgID=%s", orgID)
		}
		atomic.AddInt64(&truthCalls, 1)
	}
	tmPushOrgSlotDeletedHook = func(orgID, slot string) {
		deletedSlots = append(deletedSlots, slot)
		atomic.AddInt64(&deletedCalls, 1)
	}
	t.Cleanup(func() {
		tmPushOrgSlotsFromTruthHook = origTruth
		tmPushOrgSlotDeletedHook = origDeleted
	})

	// 存一格 → 推一次真源，不推软删（用 memory.extract：embedding 格的实测要向量臂，
	// 这个测试装配没装——121009 是设计行为，不是这里要钉的东西）。
	w = slotRequest(t, r, cookie, http.MethodPut, "/api/tenants/"+tenantID+"/runtime-config",
		`{"modelRef":"deepseek/deepseek-chat","mcpServers":{},"secrets":{},"sandbox":{"network":false},`+
			`"memoryExtract":{"ref":"openai/gpt-4o","apiKey":"sk-org"}}`)
	if w.Code != http.StatusOK {
		t.Fatalf("PUT runtime-config = %d %s", w.Code, w.Body.String())
	}
	if truthCalls != 1 || deletedCalls != 0 {
		t.Fatalf("存一格后 truth=%d deleted=%d, want 1/0", truthCalls, deletedCalls)
	}

	// 清空这一格 → 推软删一次 + 真源一次。
	w = slotRequest(t, r, cookie, http.MethodPut, "/api/tenants/"+tenantID+"/runtime-config",
		`{"modelRef":"deepseek/deepseek-chat","mcpServers":{},"secrets":{},"sandbox":{"network":false},"memoryExtract":null}`)
	if w.Code != http.StatusOK {
		t.Fatalf("PUT runtime-config = %d %s", w.Code, w.Body.String())
	}
	if truthCalls != 2 || deletedCalls != 1 || len(deletedSlots) != 1 || deletedSlots[0] != "memory.extract" {
		t.Fatalf("清空后 truth=%d deleted=%d slots=%v, want 2/1/[memory.extract]", truthCalls, deletedCalls, deletedSlots)
	}

	// 没碰格（老前端整份回存）→ 一次都不推。
	w = slotRequest(t, r, cookie, http.MethodPut, "/api/tenants/"+tenantID+"/runtime-config",
		`{"modelRef":"deepseek/deepseek-chat","mcpServers":{},"secrets":{},"sandbox":{"network":false}}`)
	if w.Code != http.StatusOK {
		t.Fatalf("PUT runtime-config = %d %s", w.Code, w.Body.String())
	}
	if truthCalls != 2 || deletedCalls != 1 {
		t.Fatalf("没碰格也推了：truth=%d deleted=%d", truthCalls, deletedCalls)
	}
}

// TestOrgModelSlotMigration：存量搬家——从 JSON 搬进表；幂等（重跑不覆盖）；
// 密钥 seal2 原样搬；表里已有更新的行就跳过；坏 JSON 不挡别的租户。
func TestOrgModelSlotMigration(t *testing.T) {
	t.Setenv("TAKO_DATA_KEY", "org-slot-migration-test-key-32bytes!!")
	dir := t.TempDir()
	s := openDurableForTest(t, filepath.Join(dir, "state", "tako.db"), filepath.Join(dir, "workspace"))
	ctx := context.Background()

	sealedEmb, err := sealSecret("sk-migrate-emb")
	if err != nil {
		t.Fatal(err)
	}
	sealedChat, err := sealSecret("sk-migrate-chat")
	if err != nil {
		t.Fatal(err)
	}
	cfg := runtimeConfig{
		MemoryExtract: &runtimeSlot{Ref: "fake/chat", BaseURL: "http://127.0.0.1:8959/v1", Protocol: "openai", APIKeySealed: sealedChat, KeyFP: "fp-chat"},
		Embedding:     &runtimeSlot{Ref: "fake/embed", BaseURL: "http://127.0.0.1:8960/v1", Protocol: "openai", APIKeySealed: sealedEmb, KeyFP: "fp-emb"},
	}
	raw, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	updatedAt := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	if err := s.Postgres().Create(&TenantSetting{TenantID: "t_mig", Config: string(raw), UpdatedBy: "u_admin", UpdatedAt: updatedAt}).Error; err != nil {
		t.Fatal(err)
	}
	// 一家坏 JSON：不挡别家，也不报错。
	if err := s.Postgres().Create(&TenantSetting{TenantID: "t_broken", Config: "{not-json", UpdatedAt: updatedAt}).Error; err != nil {
		t.Fatal(err)
	}

	if err := migrateOrgModelSlotsFromRuntimeConfig(s.Postgres()); err != nil {
		t.Fatalf("搬家: %v", err)
	}
	row, found, err := s.OrgModelSlot(ctx, "t_mig", "embedding")
	if err != nil || !found {
		t.Fatalf("搬完没有 embedding 行：found=%v err=%v", found, err)
	}
	if row.Ref != "fake/embed" || row.Version != 1 || row.APIKeySealed != sealedEmb || row.KeyFP != "fp-emb" || row.UpdatedBy != "u_admin" {
		t.Fatalf("搬过来的行不对（密钥要原样搬、version=1）：%+v", row)
	}
	if _, found, _ := s.OrgModelSlot(ctx, "t_mig", "memory.extract"); !found {
		t.Fatal("搬完没有 memory.extract 行")
	}
	if _, found, _ := s.OrgModelSlot(ctx, "t_broken", "embedding"); found {
		t.Fatal("坏 JSON 的租户不该搬出行来")
	}

	// 重跑：不重复、不覆盖（行还是 version 1，密钥还是原来那串）。
	if err := migrateOrgModelSlotsFromRuntimeConfig(s.Postgres()); err != nil {
		t.Fatalf("搬家重跑: %v", err)
	}
	row, _, _ = s.OrgModelSlot(ctx, "t_mig", "embedding")
	if row.Version != 1 || row.APIKeySealed != sealedEmb {
		t.Fatalf("重跑覆盖了已有行：%+v", row)
	}

	// 表里已有更新的行（version 5，比如搬家后又被保存过）→ 跳过。
	if err := s.Postgres().Exec(`UPDATE org_model_slot_settings SET version = 5, ref = 'fake/newer' WHERE tenant_id = 't_mig' AND slot = 'embedding'`).Error; err != nil {
		t.Fatal(err)
	}
	if err := migrateOrgModelSlotsFromRuntimeConfig(s.Postgres()); err != nil {
		t.Fatalf("搬家三跑: %v", err)
	}
	row, _, _ = s.OrgModelSlot(ctx, "t_mig", "embedding")
	if row.Version != 5 || row.Ref != "fake/newer" {
		t.Fatalf("更新过的行被搬家覆盖了：%+v", row)
	}
}

// TestLookupOrgSlotReadsTable：D5——LookupOrgSlot 读表，version 是表行 version
// （不再是 runtime-config 原文哈希）；密钥解封；没配 found=false。
func TestLookupOrgSlotReadsTable(t *testing.T) {
	t.Setenv("TAKO_DATA_KEY", "org-slot-lookup-test-key-32bytes!!!!")
	dir := t.TempDir()
	s := openDurableForTest(t, filepath.Join(dir, "state", "tako.db"), filepath.Join(dir, "workspace"))
	ctx := context.Background()

	sealed, err := sealSecret("sk-lookup")
	if err != nil {
		t.Fatal(err)
	}
	insertOrgSlotRow(t, s, "t_lookup", "embedding", "fake/embed", "http://127.0.0.1:8960/v1", sealed, "fp-lookup", 3)

	src := hostOrgSource{store: s}
	slot, found, version, err := src.LookupOrgSlot(ctx, "t_lookup", modelconfig.SlotEmbedding)
	if err != nil {
		t.Fatal(err)
	}
	if !found || slot.Ref != "fake/embed" || slot.BaseURL != "http://127.0.0.1:8960/v1" || slot.APIKey != "sk-lookup" {
		t.Fatalf("LookupOrgSlot = %+v found=%v", slot, found)
	}
	if version != "3" {
		t.Fatalf("version = %q want 表行 version \"3\"（D5：不再是 JSON 原文哈希）", version)
	}

	// 没配的格：found=false。
	if _, found, _, err := src.LookupOrgSlot(ctx, "t_lookup", modelconfig.SlotMemoryExtract); err != nil || found {
		t.Fatalf("没配的格 found=%v err=%v", found, err)
	}
	// agent 格不走这张表。
	if _, found, _, err := src.LookupOrgSlot(ctx, "t_lookup", modelconfig.SlotAgent); err != nil || found {
		t.Fatalf("agent 格不该从组织格表读：found=%v err=%v", found, err)
	}
}