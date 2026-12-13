package tenant

// 本文件：doc/111 宿主侧单测——租户供应商存储、网络工具三层解析。
// searchExecute / fetchExecute 的新两层与旧行为层、tm 推送体的档位键留在内核（webtools_tm_test.go）。

import (
	"context"
	"testing"

	"yk-tako-eino/internal/runengine"
)

func TestTenantProviderStoreCRUD(t *testing.T) {
	t.Setenv("TAKO_DATA_KEY", "tenant-provider-test-data-key-32bytes!")
	s, _ := newTestStore(t)
	ctx := context.Background()

	if err := s.UpsertTenantProvider(ctx, runengine.TenantProvider{
		TenantID: "t1", ProviderID: "deepseek", APIKeySealed: "seal2:v1", KeyFP: "fp1", Enabled: true, UpdatedBy: "u1",
	}); err != nil {
		t.Fatal(err)
	}
	row, found, err := s.GetTenantProvider(ctx, "t1", "deepseek")
	if err != nil || !found {
		t.Fatalf("get: found=%v err=%v", found, err)
	}
	if row.Version != 1 || row.KeyFP != "fp1" || !row.Enabled {
		t.Fatalf("row = %+v", row)
	}
	// 覆盖：version +1。
	if err := s.UpsertTenantProvider(ctx, runengine.TenantProvider{
		TenantID: "t1", ProviderID: "deepseek", APIKeySealed: "seal2:v2", KeyFP: "fp2", Enabled: false, UpdatedBy: "u1",
	}); err != nil {
		t.Fatal(err)
	}
	row, _, _ = s.GetTenantProvider(ctx, "t1", "deepseek")
	if row.Version != 2 || row.KeyFP != "fp2" || row.Enabled {
		t.Fatalf("覆盖后 row = %+v", row)
	}
	// enabled 列表只含启用的。
	if err := s.UpsertTenantProvider(ctx, runengine.TenantProvider{TenantID: "t1", ProviderID: "mimo", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	ids, err := s.enabledTenantProviderIDs(ctx, "t1")
	if err != nil || len(ids) != 1 || ids[0] != "mimo" {
		t.Fatalf("enabled = %v err=%v", ids, err)
	}
	// 删除。
	gone, err := s.DeleteTenantProvider(ctx, "t1", "deepseek")
	if err != nil || !gone {
		t.Fatalf("delete: %v %v", gone, err)
	}
	if _, found, _ := s.GetTenantProvider(ctx, "t1", "deepseek"); found {
		t.Fatal("删了还在")
	}
}

func TestResolveWebToolKeyLayers(t *testing.T) {
	t.Setenv("TAKO_DATA_KEY", "webtool-key-test-data-key-32bytes!!!!")
	s, _ := newTestStore(t)
	ctx := context.Background()

	// 三层全空 → Key 空（落旧行为层）。
	t.Setenv("DEEPSEEK_WEB_API_KEY", "")
	wk, err := s.ResolveWebToolKey(ctx, "t1")
	if err != nil || wk.Key != "" {
		t.Fatalf("全空应 Key 空: %+v err=%v", wk, err)
	}

	// env DEEPSEEK_WEB_API_KEY 层。
	t.Setenv("DEEPSEEK_WEB_API_KEY", "env-web-key")
	wk, err = s.ResolveWebToolKey(ctx, "t1")
	if err != nil || wk.Key != "env-web-key" || wk.Source != "env-web" {
		t.Fatalf("env-web 层: %+v err=%v", wk, err)
	}

	// 租户配置层盖住 env。
	sealed, err := runengine.SealSecret("tenant-web-key")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.UpsertTenantWebTool(ctx, runengine.TenantWebTool{
		TenantID: "t1", Vendor: "deepseek", BaseURL: "https://proxy.example", APIKeySealed: sealed, KeyFP: "fp",
	}); err != nil {
		t.Fatal(err)
	}
	wk, err = s.ResolveWebToolKey(ctx, "t1")
	if err != nil || wk.Key != "tenant-web-key" || wk.Source != "tenant" || wk.BaseURL != "https://proxy.example" {
		t.Fatalf("租户层: %+v err=%v", wk, err)
	}

	// 租户行没 key（只配了地址）→ 落到 env-web 层。
	if err := s.UpsertTenantWebTool(ctx, runengine.TenantWebTool{TenantID: "t1", Vendor: "deepseek", BaseURL: "https://proxy.example"}); err != nil {
		t.Fatal(err)
	}
	wk, err = s.ResolveWebToolKey(ctx, "t1")
	if err != nil || wk.Key != "env-web-key" || wk.Source != "env-web" {
		t.Fatalf("租户行无 key 应落 env-web: %+v err=%v", wk, err)
	}
}
