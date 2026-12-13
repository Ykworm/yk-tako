package runengine

// 证据时间（evidence_at）这一批在**宿主侧**的回归（施工包「证据时间落地」§9.1）。
//
// 钉的是：
//   - remember 收旧名 observedAt → 400（静默忽略比报错更坏）；
//   - batch 收到解析不了的 evidenceAt → 400（不许静默忽略）；
//   - batch 写进去的行带证据时间，观测口按 UTC 回显它。
//
// 字节面（键序、RFC3339、空值 null）由 contract_test.go 的
// TestContractMemoryEvidenceAtBytes 钉；活体回显由 expected.json 用例 116 钉。

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
)

// memoryEvidenceCall 打一个记忆写口（remember / batch）。observeCall 只登记了观测口，
// 写口在这里单独登记——它们走的是各自的 handler。
func memoryEvidenceCall(t *testing.T, s *Server, method, url, body string, p principal) *httptest.ResponseRecorder {
	t.Helper()
	if AttachMemoryHost != nil {
		AttachMemoryHost(s.store, s)
	}
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(method, url, strings.NewReader(body))
	c.Request.Header.Set("Content-Type", "application/json")
	c.Set("tako.principal", p)
	switch {
	case strings.HasPrefix(url, "/api/memory/remember"):
		s.postMemoryRemember(c)
	case strings.HasPrefix(url, "/api/memory/batch"):
		s.postMemoryBatch(c)
	default:
		t.Fatalf("未登记的测试路由: %s", url)
	}
	return w
}

// TestRememberRejectsLegacyObservedAt：旧名 observedAt → 400 111002。
//
// 改名是破坏性的。ShouldBindJSON 默认忽略未知字段 → 旧调用方会静默变成「用当前时间」，
// 写进去的行带着错的证据时间（比报错更坏）。
func TestRememberRejectsLegacyObservedAt(t *testing.T) {
	s := newMemoryStore(t)
	srv := &Server{store: s}
	p := principal{TenantID: "t1", UserID: "u1", Role: "owner"}

	w := memoryEvidenceCall(t, srv, http.MethodPost, "/api/memory/remember",
		`{"observedAt":"2023-05-01T00:32:00Z","messages":[{"role":"user","content":"我捐了 600 美元"}]}`, p)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("旧名 observedAt = %d %s, want 400", w.Code, w.Body.String())
	}
	code, msg, data := observeEnvelope(t, w)
	if code != codeBadInput {
		t.Fatalf("业务码 = %d, want %d（111002）", code, codeBadInput)
	}
	if !strings.Contains(msg, "evidenceAt") {
		t.Fatalf("文案没说清改名: %q", msg)
	}
	if string(data) != "null" {
		t.Fatalf("data = %s, want null", string(data))
	}
}

// TestBatchRejectsBadEvidenceAt：batch 的 evidenceAt 解析不了 → 400 111002。
//
// 静默忽略 = 写进去的行没有证据时间，召回时前缀退回到提交时刻。
func TestBatchRejectsBadEvidenceAt(t *testing.T) {
	s := newMemoryStore(t)
	srv := &Server{store: s}
	p := principal{TenantID: "t1", UserID: "u1", Role: "owner"}

	w := memoryEvidenceCall(t, srv, http.MethodPost, "/api/memory/batch",
		`{"items":[{"content":"用户捐了 600 美元","evidenceAt":"2023-05-01 00:32"}]}`, p)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("坏 evidenceAt = %d %s, want 400", w.Code, w.Body.String())
	}
	code, msg, _ := observeEnvelope(t, w)
	if code != codeBadInput {
		t.Fatalf("业务码 = %d, want %d（111002）", code, codeBadInput)
	}
	if !strings.Contains(msg, "evidenceAt") {
		t.Fatalf("文案没说字段名: %q", msg)
	}
}

// TestBatchWritesEvidenceAt：batch 写进去的行带证据时间，观测口回显它。
func TestBatchWritesEvidenceAt(t *testing.T) {
	s := newMemoryStore(t)
	srv := &Server{store: s}
	p := principal{TenantID: "t1", UserID: "u1", Role: "owner"}

	w := memoryEvidenceCall(t, srv, http.MethodPost, "/api/memory/batch",
		`{"items":[{"content":"用户帮忙组织过一场慈善瑜伽活动，筹集了 600 美元","evidenceAt":"2023-05-01T00:32:00Z"}]}`, p)
	if w.Code != http.StatusOK {
		t.Fatalf("batch = %d %s, want 200", w.Code, w.Body.String())
	}
	var row MemoryItem
	if err := s.db.Where("content LIKE ?", "%600 美元%").First(&row).Error; err != nil {
		t.Fatal(err)
	}
	if row.EvidenceAt == nil {
		t.Fatal("落库行没有证据时间")
	}
	want := time.Date(2023, 5, 1, 0, 32, 0, 0, time.UTC)
	if !row.EvidenceAt.Equal(want) {
		t.Fatalf("证据时间 = %s, want %s", row.EvidenceAt, want)
	}
	// 观测口回显：键在、值对。
	w = observeCall(t, srv, http.MethodGet, "/api/memory/items?limit=10", "", p)
	if w.Code != http.StatusOK {
		t.Fatalf("items = %d %s, want 200", w.Code, w.Body.String())
	}
	var env struct {
		Data struct {
			Items []map[string]any `json:"items"`
		} `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil {
		t.Fatal(err)
	}
	if len(env.Data.Items) != 1 {
		t.Fatalf("观测口回了 %d 行, want 1", len(env.Data.Items))
	}
	got, ok := env.Data.Items[0]["evidenceAt"].(string)
	if !ok {
		t.Fatalf("观测口没有回 evidenceAt: %v", env.Data.Items[0])
	}
	// 回的是 RFC3339 字节（带服务器时区偏移）；比的是**时刻**，不是字符串形状。
	parsed, err := time.Parse(time.RFC3339, got)
	if err != nil {
		t.Fatalf("evidenceAt 不是 RFC3339: %q", got)
	}
	if !parsed.Equal(want) {
		t.Fatalf("evidenceAt = %q（%s）, want 时刻 %s", got, parsed, want)
	}
}
