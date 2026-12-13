package runengine

// 本文件：密钥面搬出后留在内核的用例——网络工具的新两层与旧行为层（websearch.go / webfetch.go）、
// tm 推送体的可选档位键与快照（tmpush.go）、模型错误映射里的预算拒绝行，以及代配清空推 tm 软删
// （R8，deleteMemberModelSlot 是内核自己的 handler）。
//
// 密钥面自己的用例（网关客户端字节与错误映射、租户网关存储、代配 EnsureVK、代配端点全链路、
// 对账 join、供应商存储、网络工具三层解析）在 internal/tenant。

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// TestSearchExecuteTenantKeyDecouplesVendor 钉住 M5 的核心：租户配置命中时
// **厂商不再绑当前 LLM**——vendor=glm 也走 deepseek 搜索；无租户配置时旧行为层
// 逐字节不变（vendor=glm + 进程 env key → searchfree）。
func TestSearchExecuteTenantKeyDecouplesVendor(t *testing.T) {
	var gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"results":[{"title":"t","url":"https://example.com","summary":"s"}]}`))
	}))
	defer srv.Close()

	// 租户层命中：vendor=glm 也走 deepseek（key 与地址都来自租户配置）。
	source, _, hits, err := SearchExecute(context.Background(), "q", "glm",
		webToolKey{Key: "tenant-key", BaseURL: srv.URL, Source: "tenant"})
	if err != nil || source != "deepseek" || len(hits) != 1 {
		t.Fatalf("租户层应走 deepseek: source=%s hits=%v err=%v", source, hits, err)
	}
	if gotAuth != "Bearer tenant-key" {
		t.Fatalf("应带租户 key: %q", gotAuth)
	}

	// 旧行为层：无租户配置 + vendor=glm + 进程 env key → searchfree「厂商 glm 没有搜索实现」。
	// searchfree 兜底指向同一台抓包服务器（它只认 /v1/tools/search 形状，回 200 空 results 也行——
	// 这里要钉的是来源与说明行，不是兜底命中）。
	t.Setenv("DEEPSEEK_API_KEY", "env-llm-key")
	t.Setenv("SEARCHFREE_ENDPOINT", srv.URL+"/searchfree")
	source, note, _, err := SearchExecute(context.Background(), "q", "glm", webToolKey{})
	if err != nil {
		t.Fatal(err)
	}
	if source != "searchfree" || note != "厂商 glm 没有搜索实现" {
		t.Fatalf("旧行为层变了: source=%s note=%q", source, note)
	}

	// env-web 层命中：vendor=glm 也走 deepseek。
	source, _, _, err = SearchExecute(context.Background(), "q", "glm",
		webToolKey{Key: "env-web-key", BaseURL: srv.URL, Source: "env-web"})
	if err != nil || source != "deepseek" {
		t.Fatalf("env-web 层应走 deepseek: source=%s err=%v", source, err)
	}
}

func TestFetchExecuteTenantKeyDecouplesVendor(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"title":"T","content":"正文"}`))
	}))
	defer srv.Close()

	// 租户层命中：vendor=volcengine-cn-agentplan 也能抓。
	page, err := FetchExecute(context.Background(), "https://example.com", "volcengine-cn-agentplan",
		webToolKey{Key: "tenant-key", BaseURL: srv.URL, Source: "tenant"})
	if err != nil || page.Content != "正文" {
		t.Fatalf("租户层应能抓: %+v err=%v", page, err)
	}

	// 旧行为层：无租户配置 + 非 deepseek → 报错（doc/57 的 SSRF 口径不变）。
	if _, err := FetchExecute(context.Background(), "https://example.com", "glm", webToolKey{}); err == nil ||
		!strings.Contains(err.Error(), "没有抓取实现") {
		t.Fatalf("旧行为层变了: %v", err)
	}
}

// TestTmPushBodyCarriesReasoningLevel 钉住推送体的可选键：有档位 → 键在；
// 没档位 → 键整个不在（旧 tm 收到的字节不变）。
func TestTmPushBodyCarriesReasoningLevel(t *testing.T) {
	var mu sync.Mutex
	var bodies []map[string]interface{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var m map[string]interface{}
		_ = json.Unmarshal(raw, &m)
		mu.Lock()
		bodies = append(bodies, m)
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	p := &TmPusher{base: srv.URL, secret: "tm-push-test-secret-32bytes-padding!", issuer: "tako",
		client: &http.Client{Timeout: 5 * time.Second}, stop: make(chan struct{})}
	tmPusherMu.Lock()
	tmPusher = p
	tmPusherMu.Unlock()
	defer func() {
		tmPusherMu.Lock()
		tmPusher = nil
		tmPusherMu.Unlock()
	}()

	TmPushUserSlot("t1", "u1", "agent", "deepseek/deepseek-flash", "", "openai", "k", "low")
	TmPushUserSlot("t1", "u1", "agent", "deepseek/deepseek-flash", "", "openai", "k", "")
	TmPushOrgSlot("t1", "memory.extract", "deepseek/deepseek-flash", "", "openai", "k", "max")

	deadline := time.Now().Add(3 * time.Second)
	for {
		mu.Lock()
		n := len(bodies)
		mu.Unlock()
		if n >= 3 || time.Now().After(deadline) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(bodies) != 3 {
		t.Fatalf("应推到 3 条，实 %d", len(bodies))
	}
	// 推送是 fire-and-forget 并发——到达顺序不定，按内容归组断言。
	var low, max_, plain int
	for _, b := range bodies {
		switch b["reasoningLevel"] {
		case "low":
			low++
		case "max":
			max_++
		case nil:
			plain++
		default:
			t.Fatalf("意外档位: %v", b)
		}
	}
	if low != 1 || max_ != 1 || plain != 1 {
		t.Fatalf("档位分布不对（low=%d max=%d 无键=%d）: %v", low, max_, plain, bodies)
	}
}

// TestTmReconcileSnapshotCarriesReasoningLevel 快照条目带可选档位键（与即时推同口径）。
func TestTmReconcileSnapshotCarriesReasoningLevel(t *testing.T) {
	t.Setenv("TAKO_DATA_KEY", "tm-reconcile-level-data-key-32bytes!!!")
	dir := t.TempDir()
	s := openDurableForTest(t, filepath.Join(dir, "state", "tako.db"), filepath.Join(dir, "workspace"))

	sealed, err := sealSecret("sk-level")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Postgres().Create(&Tenant{ID: "t_lv", Kind: "personal", Name: "L", Status: "active", CreatedAt: time.Now()}).Error; err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	if err := s.Postgres().Exec(`INSERT INTO model_slot_settings
		(tenant_id, user_id, slot, ref, base_url, protocol, api_key_sealed, key_fp, provider_id, reasoning_level, updated_by, version, created_at, updated_at)
		VALUES ('t_lv', 'u1', 'agent', 'deepseek/deepseek-flash', '', 'openai', ?, 'fp', 'deepseek', 'low', 'u1', 1, ?, ?)`,
		sealed, now, now).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.Postgres().Exec(`INSERT INTO org_model_slot_settings
		(tenant_id, slot, ref, base_url, protocol, api_key_sealed, key_fp, provider_id, reasoning_level, updated_by, version, created_at, updated_at)
		VALUES ('t_lv', 'memory.extract', 'deepseek/deepseek-flash', '', 'openai', ?, 'fp', '', '', 'u_admin', 1, ?, ?)`,
		sealed, now, now).Error; err != nil {
		t.Fatal(err)
	}

	snap, err := tmReconcileSnapshot(s)
	if err != nil {
		t.Fatal(err)
	}
	us := snap["userSlots"].([]map[string]interface{})
	if len(us) != 1 || us[0]["reasoningLevel"] != "low" {
		t.Fatalf("用户格快照应带档位: %v", us)
	}
	if us[0]["providerId"] != nil {
		t.Fatalf("快照不该带 providerId（tm 没有供应商概念）: %v", us)
	}
	os := snap["orgSlots"].([]map[string]interface{})
	if len(os) != 1 {
		t.Fatalf("组织格快照: %v", os)
	}
	if _, exists := os[0]["reasoningLevel"]; exists {
		t.Fatalf("空档位不该带键: %v", os)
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

// TestDeleteMemberModelSlotPushesTmSoftDelete 钉住 R8：代配清空后推 tm 软删的推送体。
//
// handler 已迁到 internal/modelhost；这里钉「清空 → TmPushUserSlotDeleted」的推送字节
// （deleted=true），与 deleteMyModelSlot / 域侧 deleteMemberModelSlot 同一条推送口。
func TestDeleteMemberModelSlotPushesTmSoftDelete(t *testing.T) {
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

	TmPushUserSlotDeleted("t1", "u1", "agent")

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
