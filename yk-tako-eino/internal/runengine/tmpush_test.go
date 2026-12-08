package runengine

// tmReconcileSnapshot 的快闸：钉住对账快照的**完整性**。
//
// 背景（2026-12-08 活体盘查发现）：旧版快照把 orgSlots 写死成空数组，而 tm 的 Reconcile
// 把「快照里没有的活行」当「真源已删」软删——净效果是每小时对账把副本里的组织格全数
// 清空，tm 落到实例默认模型，直到下一次组织格变更才自愈。修复后快照从 tenant_settings
// 的 runtime-config JSON 读出组织两格（memory.extract/embedding，密钥解封）；
// agent 组织格不进快照（与即时推 TmPushOrgSlotsFromRuntime 同口径）。

import (
	"encoding/json"
	"path/filepath"
	"testing"
	"time"
)

func TestTmReconcileSnapshotIncludesOrgSlots(t *testing.T) {
	t.Setenv("TAKO_DATA_KEY", "tm-reconcile-test-data-key-32bytes!!!!!!")
	dir := t.TempDir()
	s := openDurableForTest(t, filepath.Join(dir, "state", "tako.db"), filepath.Join(dir, "workspace"))

	sealedEmb, err := sealSecret("sk-org-embedding")
	if err != nil {
		t.Fatalf("封存 embedding 密钥: %v", err)
	}
	sealedChat, err := sealSecret("sk-org-extract")
	if err != nil {
		t.Fatalf("封存 extract 密钥: %v", err)
	}
	cfg := runtimeConfig{
		MemoryExtract: &runtimeSlot{Ref: "fake/chat", BaseURL: "http://127.0.0.1:8959/v1", Protocol: "openai", APIKeySealed: sealedChat, KeyFP: "fp-chat"},
		Embedding:     &runtimeSlot{Ref: "fake/embed", BaseURL: "http://127.0.0.1:8960/v1", Protocol: "openai", APIKeySealed: sealedEmb, KeyFP: "fp-emb"},
	}
	raw, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Postgres().Create(&Tenant{ID: "t_org1", Kind: "personal", Name: "A", Status: "active", CreatedAt: time.Now()}).Error; err != nil {
		t.Fatalf("建租户: %v", err)
	}
	if err := s.Postgres().Create(&TenantSetting{TenantID: "t_org1", Config: string(raw), UpdatedAt: time.Now()}).Error; err != nil {
		t.Fatalf("建 runtime-config: %v", err)
	}

	snap, err := tmReconcileSnapshot(s)
	if err != nil {
		t.Fatalf("快照: %v", err)
	}

	// 组织两格都进快照，密钥解封回明文（tm 收到后自己再封存）。
	orgSlots, ok := snap["orgSlots"].([]map[string]interface{})
	if !ok || len(orgSlots) != 2 {
		t.Fatalf("orgSlots 应有 2 条（memory.extract+embedding），得到 %v", snap["orgSlots"])
	}
	bySlot := map[string]map[string]interface{}{}
	for _, e := range orgSlots {
		bySlot[e["slot"].(string)] = e
	}
	if emb := bySlot["embedding"]; emb == nil || emb["ref"] != "fake/embed" || emb["apiKey"] != "sk-org-embedding" || emb["orgId"] != "t_org1" {
		t.Fatalf("embedding 格不对（orgId/ref/解封密钥）: %v", emb)
	}
	if ext := bySlot["memory.extract"]; ext == nil || ext["ref"] != "fake/chat" || ext["apiKey"] != "sk-org-extract" {
		t.Fatalf("memory.extract 格不对: %v", ext)
	}
	if _, exists := bySlot["agent"]; exists {
		t.Fatal("agent 组织格不该进快照（与即时推同口径）")
	}

	// 其余三类不受影响：orgs 齐全；无成员/用户格 → 空数组（不是 nil）。
	if orgs := snap["orgs"].([]map[string]interface{}); len(orgs) != 1 || orgs[0]["orgId"] != "t_org1" {
		t.Fatalf("orgs = %v", snap["orgs"])
	}
	if users := snap["users"].([]map[string]interface{}); len(users) != 0 {
		t.Fatalf("users = %v", snap["users"])
	}
	if us := snap["userSlots"].([]map[string]interface{}); len(us) != 0 {
		t.Fatalf("userSlots = %v", snap["userSlots"])
	}
}

// TestTmReconcileSnapshotAbortsOnBrokenTruth 钉住完整性铁律的另一半：
// 真源读不出来（这里用坏掉的 runtime-config JSON 模拟）= 放弃整轮，返回 error——
// 绝不推半份（推半份 = tm 把缺的组织格软删，副本被清空）。
func TestTmReconcileSnapshotAbortsOnBrokenTruth(t *testing.T) {
	t.Setenv("TAKO_DATA_KEY", "tm-reconcile-test-data-key-32bytes!!!!!!")
	dir := t.TempDir()
	s := openDurableForTest(t, filepath.Join(dir, "state", "tako.db"), filepath.Join(dir, "workspace"))

	if err := s.Postgres().Create(&Tenant{ID: "t_bad", Kind: "personal", Name: "B", Status: "active", CreatedAt: time.Now()}).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.Postgres().Create(&TenantSetting{TenantID: "t_bad", Config: "{not-json", UpdatedAt: time.Now()}).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := tmReconcileSnapshot(s); err == nil {
		t.Fatal("真源 JSON 坏掉时快照应该报错放弃整轮，而不是推半份")
	}
}
