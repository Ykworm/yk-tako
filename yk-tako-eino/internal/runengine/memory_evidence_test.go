package runengine

// 证据时间（evidence_at）这一批的回归（施工包「证据时间落地」§9.1）。
//
// 钉的是**语义**，不是字节：
//   - 事实时间取值链：evidence_at → valid_from → created_at → 空串；
//   - 注入块每行前缀印的是事实时间（不是提交时间 created_at）；
//   - 注入块提示语改完后总长不许变贵（600 rune 预算是硬成本）；
//   - remember 收旧名 observedAt → 400（静默忽略比报错更坏）；
//   - batch 收到解析不了的 evidenceAt → 400（不许静默忽略）。
//
// 字节面（键序、RFC3339、空值 null）由 contract_test.go 的
// TestContractMemoryEvidenceAtBytes 钉；活体回显由 expected.json 用例 111 钉。

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/gin-gonic/gin"
)

// memoryEvidenceCall 打一个记忆写口（remember / batch）。observeCall 只登记了观测口，
// 写口在这里单独登记——它们走的是各自的 handler。
func memoryEvidenceCall(t *testing.T, s *Server, method, url, body string, p principal) *httptest.ResponseRecorder {
	t.Helper()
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

// TestMemoryFactAtFallbackChain：事实时间的取值链。
//
// 三行同一批写进去，只改 evidence_at／valid_from／created_at 的组合：
//
//	有 evidence_at      → 用它（2023-05-01，原话被说出的时刻）；
//	只有 valid_from     → 用它（2024-01-01，事实何时为真）；
//	只有 created_at     → 用它（2026-01-01，写进库的时刻）。
//
// 排序也按事实时间倒序（排序与渲染同键）。
func TestMemoryFactAtFallbackChain(t *testing.T) {
	ctx := memCtx()
	s := newMemoryStoreWithSearch(t)
	if err := s.EnsureMemoryIndexes(ctx); err != nil {
		t.Fatalf("EnsureMemoryIndexes: %v", err)
	}

	ev := time.Date(2023, 5, 1, 0, 32, 0, 0, time.UTC)
	vf := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
	ca := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	// 正文一样 → BM25 分一样 → 位次只由事实时间决定。
	// 探针词用纯 ASCII 数字（pg_search 的 chinese_lindera 对它切得稳）。
	const body = "20230501 慈善活动筹款记录"
	rowEv := seedMem(t, s, MemoryItem{Layer: MemoryLayerRecall, Scope: MemoryScopeUser,
		Content: body, State: MemoryStateActive, EvidenceAt: &ev, ValidFrom: &vf, CreatedAt: ca})
	rowVf := seedMem(t, s, MemoryItem{Layer: MemoryLayerRecall, Scope: MemoryScopeUser,
		Content: body, State: MemoryStateActive, ValidFrom: &vf, CreatedAt: ca})
	rowCa := seedMem(t, s, MemoryItem{Layer: MemoryLayerRecall, Scope: MemoryScopeUser,
		Content: body, State: MemoryStateActive, CreatedAt: ca})

	rows, err := s.bm25MemoryRows(ctx, "20230501", 10, memoryBM25Active, time.Time{})
	if err != nil {
		t.Fatalf("BM25 查询: %v", err)
	}
	if len(rows) != 3 {
		t.Fatalf("命中 %d 行, want 3", len(rows))
	}
	want := map[string]time.Time{
		rowEv.ID: ev,
		rowVf.ID: vf,
		rowCa.ID: ca,
	}
	for _, r := range rows {
		w, ok := want[r.ID]
		if !ok {
			t.Fatalf("意外命中行 %s", r.ID)
		}
		if !r.FactAt.Equal(w) {
			t.Fatalf("行 %s 的事实时间 = %s, want %s", r.ID, r.FactAt, w)
		}
	}
	// 位次：事实时间倒序（created_at 2026 → valid_from 2024 → evidence_at 2023）。
	gotOrder := []string{rows[0].ID, rows[1].ID, rows[2].ID}
	wantOrder := []string{rowCa.ID, rowVf.ID, rowEv.ID}
	for i := range wantOrder {
		if gotOrder[i] != wantOrder[i] {
			t.Fatalf("位次 = %v, want %v（排序与渲染同键：事实时间倒序）", gotOrder, wantOrder)
		}
	}
}

// TestRenderMemoryBlockUsesFactTime：注入块每行前缀印的是**事实时间**。
//
// 提交时间（createdAt）与事实时间不同时，前缀必须是事实时间——
// 模型要拿它判断「这件事什么时候发生的」，不是「什么时候写进来的」。
func TestRenderMemoryBlockUsesFactTime(t *testing.T) {
	block, n := RenderMemoryBlock([]MemoryCandidate{{
		ID:        "mem_1",
		Content:   "用户帮忙组织过一场慈善瑜伽活动，筹集了 600 美元",
		CreatedAt: time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC),
		FactAt:    time.Date(2023, 5, 1, 0, 32, 0, 0, time.UTC),
	}})
	if n != 1 {
		t.Fatalf("注入条数 = %d, want 1", n)
	}
	if !strings.Contains(block, "- 2023-05-01 用户帮忙组织过一场慈善瑜伽活动") {
		t.Fatalf("前缀不是事实时间:\n%s", block)
	}
	if strings.Contains(block, "2026-12-06") {
		t.Fatalf("前缀印了提交时间:\n%s", block)
	}
	// 三者都空 → 空串（那一行少一个分隔符，不让模型对着 0001-01-01 猜）。
	block, n = RenderMemoryBlock([]MemoryCandidate{{ID: "mem_2", Content: "没有时间的记忆"}})
	if n != 1 {
		t.Fatalf("注入条数 = %d, want 1", n)
	}
	if !strings.Contains(block, "-  没有时间的记忆") {
		t.Fatalf("零值时间应印空串:\n%s", block)
	}
	// 前缀按 UTC 渲染：同一瞬间不被 PG 服务器时区挪到隔壁那天。
	block, n = RenderMemoryBlock([]MemoryCandidate{{
		ID: "mem_3", Content: "晚上那场活动",
		FactAt: time.Date(2023, 5, 1, 22, 7, 0, 0, time.FixedZone("CST", 8*3600)),
	}})
	if n != 1 || !strings.Contains(block, "- 2023-05-01 晚上那场活动") {
		t.Fatalf("前缀应按 UTC 渲染成 2023-05-01:\n%s", block)
	}
}

// TestMemoryContextNoteBudget：注入块提示语改完后**总长不许超过改前**。
//
// 600 rune 是整块的硬预算，header+footer 是每轮都要付的固定成本。
// 改前的口径：note 51 rune、header+footer 86 rune（硬编码在这里当基线）。
func TestMemoryContextNoteBudget(t *testing.T) {
	const oldNoteRunes = 51
	const oldHeaderFooterRunes = 86

	noteRunes := utf8.RuneCountInString(memoryContextNote)
	if noteRunes > oldNoteRunes {
		t.Fatalf("提示语 %d rune，超过改前的 %d", noteRunes, oldNoteRunes)
	}
	header := "<memory-context>\n" + memoryContextNote + "\n"
	footer := "</memory-context>"
	total := utf8.RuneCountInString(header) + utf8.RuneCountInString(footer)
	if total > oldHeaderFooterRunes {
		t.Fatalf("header+footer %d rune，超过改前的 %d", total, oldHeaderFooterRunes)
	}
	// 它必须说清「日期=事实发生时间」——这是这批改动的全部意义。
	if !strings.Contains(memoryContextNote, "日期=事实发生时间") {
		t.Fatalf("提示语没说清日期语义: %s", memoryContextNote)
	}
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
