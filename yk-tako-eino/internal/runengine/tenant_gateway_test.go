package runengine

// 本文件：doc/112 快闸——网关客户端字节与错误映射、租户网关存储、代配 EnsureVK
// （新开/复用/rotate）、代配端点全链路、对账 join 口径、预算拒绝错误行（M5）、
// R8 代配清空推 tm 软删。

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"yk-tako-eino/internal/config"
)

// ===== 假 Bifrost（管理面 + 调用面）=====

type fakeBifrost struct {
	mu       sync.Mutex
	token    string
	vks      map[string]*GatewayVK // by id
	byName   map[string]string     // name → id
	nextID   int
	logs     []map[string]any
	failMode string // "" / "health500" / "mgmt401"
}

func newFakeBifrost(token string) *fakeBifrost {
	return &fakeBifrost{token: token, vks: map[string]*GatewayVK{}, byName: map[string]string{}}
}

func (f *fakeBifrost) server(t *testing.T) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/health", func(w http.ResponseWriter, r *http.Request) {
		if f.failMode == "health500" {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	})
	auth := func(w http.ResponseWriter, r *http.Request) bool {
		if f.failMode == "mgmt401" || r.Header.Get("X-Bifrost-Setup-Token") != f.token {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":{"message":"bad setup token"}}`))
			return false
		}
		return true
	}
	mux.HandleFunc("/api/governance/virtual-keys", func(w http.ResponseWriter, r *http.Request) {
		if !auth(w, r) {
			return
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch r.Method {
		case http.MethodGet:
			list := make([]*GatewayVK, 0, len(f.vks))
			for _, vk := range f.vks {
				cp := *vk
				cp.Value = "sk-bf-****" // 网关列表掩码（P3 实测）
				list = append(list, &cp)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"count": len(list), "virtual_keys": list})
		case http.MethodPost:
			var body struct {
				Name          string            `json:"name"`
				Description   string            `json:"description"`
				ProviderCfgs  []map[string]any  `json:"provider_configs"`
				Budgets       []GatewayBudget   `json:"budgets"`
				Metadata      map[string]string `json:"metadata"`
			}
			raw, _ := io.ReadAll(r.Body)
			if err := json.Unmarshal(raw, &body); err != nil || body.Name == "" {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"error":{"message":"Virtual key name is required"}}`))
				return
			}
			if strings.Contains(string(raw), "no-such-provider") {
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"error":{"message":"Provider not found: not found"}}`))
				return
			}
			f.nextID++
			id := fmt.Sprintf("vk-%d", f.nextID)
			vk := &GatewayVK{
				ID: id, Name: body.Name, Value: "sk-bf-plain-" + id,
				IsActive: true, Metadata: body.Metadata, Budgets: body.Budgets,
			}
			f.vks[id] = vk
			f.byName[body.Name] = id
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(map[string]any{"message": "Virtual key created successfully", "virtual_key": vk})
		}
	})
	mux.HandleFunc("/api/governance/virtual-keys/", func(w http.ResponseWriter, r *http.Request) {
		if !auth(w, r) {
			return
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		rest := strings.TrimPrefix(r.URL.Path, "/api/governance/virtual-keys/")
		if strings.HasSuffix(rest, "/rotate") {
			id := strings.TrimSuffix(rest, "/rotate")
			vk, ok := f.vks[id]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			vk.Value = "sk-bf-rotated-" + id
			_ = json.NewEncoder(w).Encode(map[string]any{"virtual_key": vk})
			return
		}
		vk, ok := f.vks[rest]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":{"message":"not found"}}`))
			return
		}
		switch r.Method {
		case http.MethodGet:
			cp := *vk
			cp.Value = "sk-bf-****"
			_ = json.NewEncoder(w).Encode(map[string]any{"virtual_key": cp})
		case http.MethodPut:
			var body struct {
				Budgets  []GatewayBudget `json:"budgets"`
				IsActive *bool           `json:"is_active"`
				ProviderCfgs []map[string]any `json:"provider_configs"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body.Budgets != nil {
				vk.Budgets = body.Budgets
			}
			if body.IsActive != nil {
				vk.IsActive = *body.IsActive
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"virtual_key": vk})
		}
	})
	mux.HandleFunc("/api/logs", func(w http.ResponseWriter, r *http.Request) {
		if !auth(w, r) {
			return
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		vkID := r.URL.Query().Get("virtual_key_id")
		offset := 0
		fmt.Sscanf(r.URL.Query().Get("offset"), "%d", &offset)
		limit := 200
		fmt.Sscanf(r.URL.Query().Get("limit"), "%d", &limit)
		var rows []map[string]any
		for _, l := range f.logs {
			if vkID == "" || l["virtual_key_id"] == vkID {
				rows = append(rows, l)
			}
		}
		total := len(rows)
		if offset > len(rows) {
			offset = len(rows)
		}
		end := offset + limit
		if end > len(rows) {
			end = len(rows)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"logs":       rows[offset:end],
			"pagination": map[string]any{"total_count": total, "limit": limit, "offset": offset},
		})
	})
	return httptest.NewServer(mux)
}

func (f *fakeBifrost) addLog(vkID, status string, prompt, completion, total int, cost float64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.logs = append(f.logs, map[string]any{
		"virtual_key_id": vkID, "status": status, "cost": cost,
		"token_usage": map[string]any{
			"prompt_tokens": prompt, "completion_tokens": completion, "total_tokens": total,
		},
	})
}

// ===== M2：客户端字节与错误映射 =====

func TestGatewayClientBytes(t *testing.T) {
	fake := newFakeBifrost("tok-1")
	srv := fake.server(t)
	defer srv.Close()
	gw := NewGatewayClient(srv.URL, "tok-1")
	ctx := context.Background()

	// 开 VK：请求体形状（provider_configs 三层 + budgets + metadata）。
	vk, err := gw.CreateVirtualKey(ctx, GatewayVKCreate{
		Name: "tako-t1-u1", Description: "d", Provider: "deepseek",
		Budget:   &GatewayBudget{MaxLimit: 5, ResetDuration: "1d"},
		Metadata: map[string]string{"org": "t1", "user": "u1"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if vk.Value != "sk-bf-plain-vk-1" || vk.ID != "vk-1" {
		t.Fatalf("创建响应: %+v", vk)
	}
	// 查重复用：列表掩码，按 name 找得到。
	found, err := gw.FindVirtualKeyByName(ctx, "tako-t1-u1")
	if err != nil || found == nil || found.ID != "vk-1" {
		t.Fatalf("查重: %+v err=%v", found, err)
	}
	if found.Value == "sk-bf-plain-vk-1" {
		t.Fatal("列表应掩码（明文只在创建响应）")
	}
	// 改预算 / 禁用 / 启用 / rotate。
	if err := gw.UpdateVirtualKeyBudget(ctx, "vk-1", GatewayBudget{MaxLimit: 9, ResetDuration: "1w"}); err != nil {
		t.Fatal(err)
	}
	if fake.vks["vk-1"].Budgets[0].MaxLimit != 9 || fake.vks["vk-1"].Budgets[0].ResetDuration != "1w" {
		t.Fatalf("改预算没生效: %+v", fake.vks["vk-1"].Budgets)
	}
	if err := gw.SetVirtualKeyActive(ctx, "vk-1", false); err != nil {
		t.Fatal(err)
	}
	if fake.vks["vk-1"].IsActive {
		t.Fatal("禁用没生效")
	}
	rotated, err := gw.RotateVirtualKey(ctx, "vk-1")
	if err != nil || rotated.Value != "sk-bf-rotated-vk-1" {
		t.Fatalf("rotate: %+v err=%v", rotated, err)
	}
	// 用量：翻页累加 + 错误行跳过。
	fake.addLog("vk-1", "success", 10, 5, 15, 0.001)
	fake.addLog("vk-1", "success", 20, 6, 26, 0.002)
	fake.addLog("vk-1", "error", 0, 0, 0, 0)
	u, err := gw.UsageByKey(ctx, "vk-1", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if u.PromptTokens != 30 || u.CompletionTokens != 11 || u.TotalTokens != 41 || u.Calls != 2 || u.Cost < 0.0029 || u.Cost > 0.0031 {
		t.Fatalf("用量聚合: %+v", u)
	}
}

func TestGatewayClientErrorMapping(t *testing.T) {
	fake := newFakeBifrost("tok-1")
	srv := fake.server(t)
	defer srv.Close()
	ctx := context.Background()

	// 凭证错 → errGatewayUnavailable。
	bad := NewGatewayClient(srv.URL, "wrong")
	if _, err := bad.ListVirtualKeys(ctx); !errors.Is(err, errGatewayUnavailable) {
		t.Fatalf("401 应归 unavailable: %v", err)
	}
	// 5xx → unavailable。
	fake.failMode = "health500"
	if err := NewGatewayClient(srv.URL, "tok-1").Health(ctx); !errors.Is(err, errGatewayUnavailable) {
		t.Fatalf("500 应归 unavailable: %v", err)
	}
	fake.failMode = ""
	// Provider not found → errGatewayProviderUnknown。
	gw := NewGatewayClient(srv.URL, "tok-1")
	_, err := gw.CreateVirtualKey(ctx, GatewayVKCreate{Name: "x", Provider: "no-such-provider"})
	if !errors.Is(err, errGatewayProviderUnknown) {
		t.Fatalf("Provider not found 应归 providerUnknown: %v", err)
	}
	// 4xx 参数错 → errGatewayRejected。
	_, err = gw.CreateVirtualKey(ctx, GatewayVKCreate{Name: "", Provider: "deepseek"})
	if !errors.Is(err, errGatewayRejected) {
		t.Fatalf("400 应归 rejected: %v", err)
	}
}

// ===== M1：存储与客户端装配 =====

func TestTenantGatewayStoreAndClientFor(t *testing.T) {
	t.Setenv("TAKO_DATA_KEY", "tenant-gateway-test-data-key-32byt!")
	dir := t.TempDir()
	s := openDurableForTest(t, filepath.Join(dir, "state", "tako.db"), filepath.Join(dir, "workspace"))
	ctx := context.Background()

	if _, err := s.gatewayClientFor(ctx, "t1"); !errors.Is(err, errGatewayNotConfigured) {
		t.Fatalf("没配应 121013: %v", err)
	}
	sealed, err := sealSecret("setup-token-1")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.UpsertTenantGateway(ctx, TenantGateway{
		TenantID: "t1", BaseURL: "http://127.0.0.1:8080", AdminTokenSealed: sealed, TokenFP: "fp1", Enabled: false,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.gatewayClientFor(ctx, "t1"); !errors.Is(err, errGatewayNotConfigured) {
		t.Fatalf("未启用应 121013: %v", err)
	}
	if err := s.UpsertTenantGateway(ctx, TenantGateway{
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

func gatewayTestServer(t *testing.T) (*Server, *Store, *fakeBifrost, *httptest.Server, *httptest.Server) {
	t.Helper()
	t.Setenv("TAKO_DATA_KEY", "gateway-test-data-key-32bytes-padd!")
	// PG 背书店（与 modelconfig_test.go 同一套）：durable/SQLite 形态的 modelconfig 查询
	// 有既存的 public. 前缀潜在 bug（tableInSchema 默认分支），不在本包修——见交付报告。
	s := newTestStore(t, testLease, testTTL)
	models := NewTenantModels(nil, []string{}, "")
	s.SetModelConfig(NewModelConfig(s, models, ModelConfigOptions{AllowPrivate: true}))
	fake := newFakeBifrost("tok-1")
	gwSrv := fake.server(t)
	srv := &Server{store: s}
	return srv, s, fake, gwSrv, nil
}

func seedGatewayConfig(t *testing.T, s *Store, baseURL string) {
	t.Helper()
	sealed, err := sealSecret("tok-1")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.UpsertTenantGateway(context.Background(), TenantGateway{
		TenantID: "t1", BaseURL: baseURL, AdminTokenSealed: sealed, TokenFP: "fp", Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
}

func TestEnsureGatewayVKCreateReuseRotate(t *testing.T) {
	srv, s, fake, gwSrv, _ := gatewayTestServer(t)
	defer gwSrv.Close()
	seedGatewayConfig(t, s, gwSrv.URL)
	gw, err := s.gatewayClientFor(context.Background(), "t1")
	if err != nil {
		t.Fatal(err)
	}
	slots := s.ModelConfig()
	ctx := context.Background()

	// 新开。
	vk, plain, err := srv.ensureGatewayVK(ctx, gw, slots, "t1", "u1", "deepseek",
		&gatewayBudgetBody{MaxLimit: 5, ResetDuration: "1d"})
	if err != nil {
		t.Fatal(err)
	}
	if plain == "" || vk.ID == "" {
		t.Fatalf("新开: vk=%+v plain=%q", vk, plain)
	}
	if err := s.UpsertTenantGatewayKey(ctx, TenantGatewayKey{
		TenantID: "t1", UserID: "u1", VkID: vk.ID, KeyFP: config.KeyFingerprint(plain),
		BudgetMax: 5, ResetDuration: "1d", Status: "active",
	}); err != nil {
		t.Fatal(err)
	}
	// 把 VK 写进成员 agent 格（模拟首次代配后的状态）。
	if _, err := srv.saveUserSlot(ctx, "t1", "u1", "admin", "agent", modelSlotWriteBody{
		Ref: "deepseek/deepseek-flash", BaseURL: gwSrv.URL, APIKey: &plain,
	}); err != nil {
		t.Fatal(err)
	}

	// 复用：同名不再开（fake 里仍只有 1 把），明文从既有格子恢复。
	vk2, plain2, err := srv.ensureGatewayVK(ctx, gw, slots, "t1", "u1", "deepseek", nil)
	if err != nil {
		t.Fatal(err)
	}
	if vk2.ID != vk.ID || plain2 != plain {
		t.Fatalf("复用应同一把且明文恢复: vk2=%s plain2=%q", vk2.ID, plain2)
	}
	if len(fake.vks) != 1 {
		t.Fatalf("复用不该重复开: %d 把", len(fake.vks))
	}

	// 复用并厂商：embedding 格配另一家（openai）→ 授权并集。
	if _, _, err := srv.ensureGatewayVK(ctx, gw, slots, "t1", "u1", "openai", nil); err != nil {
		t.Fatal(err)
	}
	var pcs []map[string]any
	_ = pcs
	// rotate：把成员的格子全清掉（没人持有明文）→ 代配重进 rotate 换新。
	if _, err := slots.Delete(ctx, "t1", "u1", "agent"); err != nil {
		t.Fatal(err)
	}
	vk3, plain3, err := srv.ensureGatewayVK(ctx, gw, slots, "t1", "u1", "deepseek", nil)
	if err != nil {
		t.Fatal(err)
	}
	if vk3.ID != vk.ID || plain3 == plain || plain3 == "" {
		t.Fatalf("rotate 应同 id 换新明文: vk3=%s plain3=%q（旧 %q）", vk3.ID, plain3, plain)
	}
}

// ===== M3：代配端点全链路（含 tm 推送与 R8）=====

func TestPostMemberGatewaySlotHandler(t *testing.T) {
	srv, s, _, gwSrv, _ := gatewayTestServer(t)
	defer gwSrv.Close()
	seedGatewayConfig(t, s, gwSrv.URL)
	ctx := context.Background()
	// 成员行（memberSlotTarget 要查）。
	if err := s.Postgres().Exec(`INSERT INTO tenant_members (tenant_id, user_id, role, status, invited_by, joined_at)
		VALUES ('t1', 'u1', 'member', 'active', 'admin', ?)`, time.Now()).Error; err != nil {
		t.Fatal(err)
	}
	// tm 推送器指向抓包服务器。
	var mu sync.Mutex
	var pushes []map[string]interface{}
	pushSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var m map[string]interface{}
		_ = json.Unmarshal(raw, &m)
		mu.Lock()
		pushes = append(pushes, m)
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer pushSrv.Close()
	pusher := &TmPusher{base: pushSrv.URL, secret: "tm-push-test-secret-32bytes-padding!", issuer: "tako",
		client: &http.Client{Timeout: 5 * time.Second}, stop: make(chan struct{})}
	tmPusherMu.Lock()
	tmPusher = pusher
	tmPusherMu.Unlock()
	defer func() {
		tmPusherMu.Lock()
		tmPusher = nil
		tmPusherMu.Unlock()
	}()

	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Set("tako.principal", principal{TenantID: "t1", UserID: "admin", Role: "admin"})
	c.Params = gin.Params{{Key: "user_id", Value: "u1"}}
	body := `{"slot":"agent","ref":"deepseek/deepseek-flash","reasoningLevel":"low","budget":{"maxLimit":5,"resetDuration":"1d"}}`
	c.Request = httptest.NewRequest(http.MethodPost, "/api/tenants/t1/members/u1/gateway-slot", strings.NewReader(body))
	c.Request.Header.Set("Content-Type", "application/json")

	srv.postMemberGatewaySlot(c)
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
	if env.Code != 0 || env.Data.Ref != "deepseek/deepseek-flash" || env.Data.BaseURL != gwSrv.URL+"/v1" ||
		env.Data.ReasoningLevel != "low" || env.Data.KeyFP == "" {
		t.Fatalf("代配视图: %+v", env.Data)
	}
	if env.Data.ProviderID != "" {
		t.Fatalf("代配格不该带 providerId（D4 自定义地址形状）: %q", env.Data.ProviderID)
	}
	// 落库：格子 base_url=网关、key 封的是 VK；映射表一行。
	slotRow, ok, err := s.ModelConfig().UserSlot(ctx, "t1", "u1", "agent")
	if err != nil || !ok {
		t.Fatalf("格子: %v %v", ok, err)
	}
	if slotRow.BaseURL != gwSrv.URL+"/v1" || !strings.HasPrefix(slotRow.APIKey, "sk-bf-plain-") {
		t.Fatalf("格子内容: %+v", slotRow)
	}
	keyRow, found, _ := s.GetTenantGatewayKey(ctx, "t1", "u1")
	if !found || keyRow.BudgetMax != 5 || keyRow.ResetDuration != "1d" || keyRow.Status != "active" {
		t.Fatalf("映射行: %+v", keyRow)
	}
	if keyRow.KeyFP != env.Data.KeyFP {
		t.Fatalf("映射 keyFP 与格子不一致: %q vs %q", keyRow.KeyFP, env.Data.KeyFP)
	}
	// tm 推送（fire-and-forget，等一下）。
	deadline := time.Now().Add(3 * time.Second)
	for {
		mu.Lock()
		n := len(pushes)
		mu.Unlock()
		if n >= 1 || time.Now().After(deadline) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	mu.Lock()
	firstPushOK := len(pushes) > 0 && pushes[0]["ref"] == "deepseek/deepseek-flash"
	mu.Unlock()
	if !firstPushOK {
		t.Fatalf("tm 推送: %v", pushes)
	}

	// R8：代配清空推 tm 软删。
	w2 := httptest.NewRecorder()
	c2, _ := gin.CreateTestContext(w2)
	c2.Set("tako.principal", principal{TenantID: "t1", UserID: "admin", Role: "admin"})
	c2.Params = gin.Params{{Key: "user_id", Value: "u1"}, {Key: "slot", Value: "agent"}}
	c2.Request = httptest.NewRequest(http.MethodDelete, "/api/tenants/t1/members/u1/model-slots/agent", nil)
	srv.deleteMemberModelSlot(c2)
	if w2.Code != http.StatusOK {
		t.Fatalf("代配清空 HTTP %d: %s", w2.Code, w2.Body.String())
	}
	deadline = time.Now().Add(3 * time.Second)
	for {
		mu.Lock()
		n := len(pushes)
		mu.Unlock()
		if n >= 2 || time.Now().After(deadline) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	mu.Lock()
	var sawDeleted bool
	for _, p := range pushes {
		if p["deleted"] == true {
			sawDeleted = true
		}
	}
	mu.Unlock()
	if !sawDeleted {
		t.Fatalf("R8：代配清空应推 tm 软删: %v", pushes)
	}
}

// ===== M4：对账 join 口径 =====

func TestGetGatewayUsageJoin(t *testing.T) {
	srv, s, fake, gwSrv, _ := gatewayTestServer(t)
	defer gwSrv.Close()
	seedGatewayConfig(t, s, gwSrv.URL)
	ctx := context.Background()
	if err := s.UpsertTenantGatewayKey(ctx, TenantGatewayKey{
		TenantID: "t1", UserID: "u1", VkID: "vk-1", KeyFP: "fp-a", Status: "active",
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.UpsertTenantGatewayKey(ctx, TenantGatewayKey{
		TenantID: "t1", UserID: "u2", VkID: "vk-2", KeyFP: "fp-b", Status: "active",
	}); err != nil {
		t.Fatal(err)
	}
	fake.addLog("vk-1", "success", 100, 50, 150, 0.01)
	fake.addLog("vk-1", "success", 200, 60, 260, 0.02)
	fake.addLog("vk-2", "success", 10, 5, 15, 0.001)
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
	c.Set("tako.principal", principal{TenantID: "t1", UserID: "admin", Role: "admin"})
	c.Request = httptest.NewRequest(http.MethodGet, "/api/tenants/t1/gateway/usage", nil)
	srv.getGatewayUsage(c)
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

// ===== M5：预算拒绝的错误行形状 =====

type fakeStatusError struct {
	status int
	msg    string
}

func (e *fakeStatusError) Error() string   { return e.msg }
func (e *fakeStatusError) StatusCode() int { return e.status }

func TestGatewayBudgetExceededErrorLine(t *testing.T) {
	// 网关 402（P4 形状）经 openai 客户端上抛：StatusCode()=402 + message 带 Budget exceeded。
	err := &fakeStatusError{status: 402, msg: `{"type":"budget_exceeded","error":{"message":"Budget exceeded: vk_model_config * budget exceeded: 0.0000 >= 0.0000 dollars"}}`}
	if got := modelErrCode(err); got != "http_402" {
		t.Fatalf("error_code 应 http_402: %q", got)
	}
	text := modelErrText(err, nil)
	if !strings.Contains(text, "http_402") && !strings.Contains(text, "Budget exceeded") {
		t.Fatalf("错误摘要应留住 402 或 Budget exceeded: %q", text)
	}
	// 密钥永不入日志：maskKeys 里的明文要被清洗。
	err2 := &fakeStatusError{status: 402, msg: "Budget exceeded for key sk-bf-plain-vk-1"}
	text2 := modelErrText(err2, []string{"sk-bf-plain-vk-1"})
	if strings.Contains(text2, "sk-bf-plain-vk-1") {
		t.Fatalf("密钥明文进了错误摘要: %q", text2)
	}
}