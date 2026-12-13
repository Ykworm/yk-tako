package tenant

// 本文件：doc/112 快闸——租户网关存储、代配 EnsureVK（新开/复用/rotate）、代配端点全链路、
// 对账 join 口径。网关客户端的字节与错误映射在 gateway_client_test.go。

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Ykworm/yk-tako-mem/modelconfig"
	"github.com/gin-gonic/gin"

	"yk-tako-eino/internal/config"
	"yk-tako-eino/internal/runengine"
)

// ===== M1：存储与客户端装配 =====

func TestTenantGatewayStoreAndClientFor(t *testing.T) {
	t.Setenv("TAKO_DATA_KEY", "tenant-gateway-test-data-key-32byt!")
	s, _ := newTestStore(t)
	ctx := context.Background()

	if _, err := s.gatewayClientFor(ctx, "t1"); !errors.Is(err, errGatewayNotConfigured) {
		t.Fatalf("没配应 121013: %v", err)
	}
	sealed, err := runengine.SealSecret("setup-token-1")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.UpsertTenantGateway(ctx, runengine.TenantGateway{
		TenantID: "t1", BaseURL: "http://127.0.0.1:8080", AdminTokenSealed: sealed, TokenFP: "fp1", Enabled: false,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.gatewayClientFor(ctx, "t1"); !errors.Is(err, errGatewayNotConfigured) {
		t.Fatalf("未启用应 121013: %v", err)
	}
	if err := s.UpsertTenantGateway(ctx, runengine.TenantGateway{
		TenantID: "t1", BaseURL: "http://127.0.0.1:8080", AdminTokenSealed: sealed, TokenFP: "fp1", Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	gw, err := s.gatewayClientFor(ctx, "t1")
	if err != nil || gw == nil {
		t.Fatalf("启用后应能造客户端: %v", err)
	}
	row, found, _ := s.GetTenantGateway(ctx, "t1")
	if !found || row.Version != 2 || row.TokenFP != "fp1" {
		t.Fatalf("行: %+v found=%v", row, found)
	}
}

// ===== M3：EnsureVK 新开 / 复用 / rotate =====

type gatewayFixture struct {
	api    *API
	store  *Store
	slots  *modelconfig.Resolver
	fake   *fakeBifrost
	gwSrv  *httptest.Server
	model  *fakeModelSlots
	pusher *fakeSlotPusher
}

// newGatewayFixture 起一套「PG 背书店 + 真模型配置真源 + 假网关」的代配环境。
func newGatewayFixture(t *testing.T) *gatewayFixture {
	t.Helper()
	t.Setenv("TAKO_DATA_KEY", "gateway-test-data-key-32bytes-padd!")
	s, db := newTestStore(t)
	slots := newTestResolver(db)
	fake := newFakeBifrost("tok-1")
	gwSrv := fake.server(t)
	t.Cleanup(gwSrv.Close)
	model := &fakeModelSlots{slots: slots}
	pusher := &fakeSlotPusher{}
	api := NewAPI(s, func() *modelconfig.Resolver { return slots }, model, pusher, nil)
	return &gatewayFixture{api: api, store: s, slots: slots, fake: fake, gwSrv: gwSrv, model: model, pusher: pusher}
}

func seedGatewayConfig(t *testing.T, s *Store, baseURL string) {
	t.Helper()
	sealed, err := runengine.SealSecret("tok-1")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.UpsertTenantGateway(context.Background(), runengine.TenantGateway{
		TenantID: "t1", BaseURL: baseURL, AdminTokenSealed: sealed, TokenFP: "fp", Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
}

func TestEnsureGatewayVKCreateReuseRotate(t *testing.T) {
	f := newGatewayFixture(t)
	seedGatewayConfig(t, f.store, f.gwSrv.URL)
	gw, err := f.store.gatewayClientFor(context.Background(), "t1")
	if err != nil {
		t.Fatal(err)
	}
	slots := f.slots
	ctx := context.Background()

	// 新开。
	vk, plain, err := f.api.ensureGatewayVK(ctx, gw, slots, "t1", "u1", "deepseek",
		&gatewayBudgetBody{MaxLimit: 5, ResetDuration: "1d"})
	if err != nil {
		t.Fatal(err)
	}
	if plain == "" || vk.ID == "" {
		t.Fatalf("新开: vk=%+v plain=%q", vk, plain)
	}
	if err := f.store.UpsertTenantGatewayKey(ctx, runengine.TenantGatewayKey{
		TenantID: "t1", UserID: "u1", VkID: vk.ID, KeyFP: config.KeyFingerprint(plain),
		BudgetMax: 5, ResetDuration: "1d", Status: "active",
	}); err != nil {
		t.Fatal(err)
	}
	// 把 VK 写进成员 agent 格（模拟首次代配后的状态）。
	if _, err := slots.Save(ctx, modelconfig.WriteInput{
		TenantID: "t1", UserID: "u1", Slot: modelconfig.SlotAgent,
		Ref: "deepseek/deepseek-flash", BaseURL: f.gwSrv.URL, APIKey: plain, UpdatedBy: "admin",
	}); err != nil {
		t.Fatal(err)
	}

	// 复用：同名不再开（fake 里仍只有 1 把），明文从既有格子恢复。
	vk2, plain2, err := f.api.ensureGatewayVK(ctx, gw, slots, "t1", "u1", "deepseek", nil)
	if err != nil {
		t.Fatal(err)
	}
	if vk2.ID != vk.ID || plain2 != plain {
		t.Fatalf("复用应同一把且明文恢复: vk2=%s plain2=%q", vk2.ID, plain2)
	}
	if len(f.fake.vks) != 1 {
		t.Fatalf("复用不该重复开: %d 把", len(f.fake.vks))
	}

	// 复用并厂商：embedding 格配另一家（openai）→ 授权并集。
	if _, _, err := f.api.ensureGatewayVK(ctx, gw, slots, "t1", "u1", "openai", nil); err != nil {
		t.Fatal(err)
	}
	// rotate：把成员的格子全清掉（没人持有明文）→ 代配重进 rotate 换新。
	if _, err := slots.Delete(ctx, "t1", "u1", "agent"); err != nil {
		t.Fatal(err)
	}
	vk3, plain3, err := f.api.ensureGatewayVK(ctx, gw, slots, "t1", "u1", "deepseek", nil)
	if err != nil {
		t.Fatal(err)
	}
	if vk3.ID != vk.ID || plain3 == plain || plain3 == "" {
		t.Fatalf("rotate 应同 id 换新明文: vk3=%s plain3=%q（旧 %q）", vk3.ID, plain3, plain)
	}
}

// ===== M3：代配端点全链路 =====

func TestPostMemberGatewaySlotHandler(t *testing.T) {
	f := newGatewayFixture(t)
	seedGatewayConfig(t, f.store, f.gwSrv.URL)
	ctx := context.Background()

	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Set("tako.principal", runengine.Principal{TenantID: "t1", UserID: "admin", Role: "admin"})
	c.Params = gin.Params{{Key: "user_id", Value: "u1"}}
	body := `{"slot":"agent","ref":"deepseek/deepseek-flash","reasoningLevel":"low","budget":{"maxLimit":5,"resetDuration":"1d"}}`
	c.Request = httptest.NewRequest(http.MethodPost, "/api/tenants/t1/members/u1/gateway-slot", strings.NewReader(body))
	c.Request.Header.Set("Content-Type", "application/json")

	f.api.postMemberGatewaySlot(c)
	if w.Code != http.StatusOK {
		t.Fatalf("代配 HTTP %d: %s", w.Code, w.Body.String())
	}
	var env struct {
		Code int `json:"code"`
		Data struct {
			Ref            string `json:"ref"`
			BaseURL        string `json:"baseUrl"`
			ProviderID     string `json:"providerId"`
			ReasoningLevel string `json:"reasoningLevel"`
			KeyFP          string `json:"keyFP"`
		} `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil {
		t.Fatal(err)
	}
	if env.Code != 0 || env.Data.Ref != "deepseek/deepseek-flash" || env.Data.BaseURL != f.gwSrv.URL+"/v1" ||
		env.Data.ReasoningLevel != "low" || env.Data.KeyFP == "" {
		t.Fatalf("代配视图: %+v", env.Data)
	}
	if env.Data.ProviderID != "" {
		t.Fatalf("代配格不该带 providerId（D4 自定义地址形状）: %q", env.Data.ProviderID)
	}
	// 落库：格子 base_url=网关、key 封的是 VK；映射表一行。
	slotRow, ok, err := f.slots.UserSlot(ctx, "t1", "u1", "agent")
	if err != nil || !ok {
		t.Fatalf("格子: %v %v", ok, err)
	}
	if slotRow.BaseURL != f.gwSrv.URL+"/v1" || !strings.HasPrefix(slotRow.APIKey, "sk-bf-plain-") {
		t.Fatalf("格子内容: %+v", slotRow)
	}
	keyRow, found, _ := f.store.GetTenantGatewayKey(ctx, "t1", "u1")
	if !found || keyRow.BudgetMax != 5 || keyRow.ResetDuration != "1d" || keyRow.Status != "active" {
		t.Fatalf("映射行: %+v", keyRow)
	}
	if keyRow.KeyFP != env.Data.KeyFP {
		t.Fatalf("映射 keyFP 与格子不一致: %q vs %q", keyRow.KeyFP, env.Data.KeyFP)
	}
	// 推送口被调一次（真身在组合根；推送体形状由内核的 tm 用例钉）。
	calls := f.pusher.snapshot()
	if len(calls) != 1 || calls[0] != [3]string{"t1", "u1", "agent"} {
		t.Fatalf("tm 推送口: %v", calls)
	}
}

// ===== M4：对账 join 口径 =====

func TestGetGatewayUsageJoin(t *testing.T) {
	f := newGatewayFixture(t)
	seedGatewayConfig(t, f.store, f.gwSrv.URL)
	ctx := context.Background()
	if err := f.store.UpsertTenantGatewayKey(ctx, runengine.TenantGatewayKey{
		TenantID: "t1", UserID: "u1", VkID: "vk-1", KeyFP: "fp-a", Status: "active",
	}); err != nil {
		t.Fatal(err)
	}
	if err := f.store.UpsertTenantGatewayKey(ctx, runengine.TenantGatewayKey{
		TenantID: "t1", UserID: "u2", VkID: "vk-2", KeyFP: "fp-b", Status: "active",
	}); err != nil {
		t.Fatal(err)
	}
	f.fake.addLog("vk-1", "success", 100, 50, 150, 0.01)
	f.fake.addLog("vk-1", "success", 200, 60, 260, 0.02)
	f.fake.addLog("vk-2", "success", 10, 5, 15, 0.001)
	// 右表（本地）：fp-a 有 300/100/400/2，fp-b 没有行（缺侧）。
	old := ModelCallUsageByKeyFP
	ModelCallUsageByKeyFP = func(ctx context.Context, tenantID string, keyFPs []string, from, to string) (map[string]GatewayLocalUsage, error) {
		return map[string]GatewayLocalUsage{
			"fp-a": {Prompt: 300, Completion: 100, Total: 400, Calls: 2},
		}, nil
	}
	defer func() { ModelCallUsageByKeyFP = old }()

	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Set("tako.principal", runengine.Principal{TenantID: "t1", UserID: "admin", Role: "admin"})
	c.Request = httptest.NewRequest(http.MethodGet, "/api/tenants/t1/gateway/usage", nil)
	f.api.getGatewayUsage(c)
	if w.Code != http.StatusOK {
		t.Fatalf("usage HTTP %d: %s", w.Code, w.Body.String())
	}
	var env struct {
		Data struct {
			Rows []gatewayUsageRow `json:"rows"`
		} `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil {
		t.Fatal(err)
	}
	if len(env.Data.Rows) != 2 {
		t.Fatalf("rows: %+v", env.Data.Rows)
	}
	r1, r2 := env.Data.Rows[0], env.Data.Rows[1]
	if r1.UserID != "u1" || r1.Gateway.Total != 410 || r1.Gateway.Cost != 0.03 || r1.Local.Total != 400 || r1.Delta.Total != 10 || r1.Delta.Calls != 0 {
		t.Fatalf("u1 行: %+v", r1)
	}
	if r2.UserID != "u2" || r2.Gateway.Total != 15 || r2.Local.Total != 0 || r2.Delta.Total != 15 {
		t.Fatalf("u2 行（缺侧按 0）: %+v", r2)
	}
}
