package tenant

// 本文件：doc/112 快闸——网关客户端字节与错误映射（M2）。
// 假 Bifrost 同时给 gateway_test.go 用。

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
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
				Name         string            `json:"name"`
				Description  string            `json:"description"`
				ProviderCfgs []map[string]any  `json:"provider_configs"`
				Budgets      []GatewayBudget   `json:"budgets"`
				Metadata     map[string]string `json:"metadata"`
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
				Budgets      []GatewayBudget  `json:"budgets"`
				IsActive     *bool            `json:"is_active"`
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
