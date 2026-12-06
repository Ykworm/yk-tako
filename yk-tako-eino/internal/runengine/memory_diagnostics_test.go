package runengine

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
)

func TestDevMemoryItemsVisibilityFiltersAndPagination(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t, testLease, testTTL)
	s.ConfigureMemory(MemoryConfig{TenantID: testOwner.TenantID, Workspace: t.TempDir(), Extract: true, Recall: true, Mode: MemoryModePipeline})
	wsID := seedMemoryDiagnosticWorkspace(t, s)
	base := time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)
	expired := base.Add(-time.Hour)
	items := []MemoryItem{
		{ID: "mem_01", TenantID: testOwner.TenantID, UserID: testOwner.UserID, Workspace: wsID, Layer: MemoryLayerResident, Scope: MemoryScopeWorkspace, State: MemoryStateActive, Content: "当前项目常驻", CreatedAt: base.Add(time.Minute), UpdatedAt: base.Add(time.Minute)},
		{ID: "mem_02", TenantID: testOwner.TenantID, UserID: testOwner.UserID, Workspace: "ws_other", Layer: MemoryLayerRecall, Scope: MemoryScopeUser, State: MemoryStateActive, Content: "跨项目召回", CreatedAt: base.Add(3 * time.Minute), UpdatedAt: base.Add(3 * time.Minute)},
		{ID: "mem_03", TenantID: testOwner.TenantID, UserID: testOwner.UserID, Workspace: "ws_other", Layer: MemoryLayerResident, Scope: MemoryScopeUser, State: MemoryStateActive, Content: "跨项目常驻", CreatedAt: base.Add(2 * time.Minute), UpdatedAt: base.Add(2 * time.Minute)},
		{ID: "mem_04", TenantID: testOwner.TenantID, UserID: testOwner.UserID, Workspace: "ws_other", Layer: MemoryLayerRecall, Scope: MemoryScopeWorkspace, State: MemoryStateActive, Content: "其他项目", CreatedAt: base.Add(4 * time.Minute), UpdatedAt: base.Add(4 * time.Minute)},
		{ID: "mem_05", TenantID: testOwner.TenantID, UserID: "u_other", Workspace: wsID, Layer: MemoryLayerRecall, Scope: MemoryScopeUser, State: MemoryStateActive, Content: "其他用户", CreatedAt: base.Add(5 * time.Minute), UpdatedAt: base.Add(5 * time.Minute)},
		{ID: "mem_06", TenantID: testOwner.TenantID, UserID: "u_other", Workspace: wsID, Layer: MemoryLayerRecall, Scope: MemoryScopeWorkspace, State: MemoryStateActive, Content: "当前项目共享召回", CreatedAt: base.Add(6 * time.Minute), UpdatedAt: base.Add(6 * time.Minute)},
		{ID: "mem_07", TenantID: testOwner.TenantID, UserID: testOwner.UserID, Workspace: wsID, Layer: MemoryLayerResident, Scope: MemoryScopeWorkspace, State: MemoryStateActive, Content: "已过期", ExpiresAt: &expired, CreatedAt: base.Add(7 * time.Minute), UpdatedAt: base.Add(7 * time.Minute)},
		{ID: "mem_08", TenantID: testOwner.TenantID, UserID: testOwner.UserID, Workspace: wsID, Layer: MemoryLayerRecall, Scope: MemoryScopeWorkspace, State: MemoryStateSuperseded, Content: "已替代历史", ExpiresAt: &expired, CreatedAt: base.Add(8 * time.Minute), UpdatedAt: base.Add(8 * time.Minute)},
		{ID: "mem_09", TenantID: "t_other", UserID: testOwner.UserID, Workspace: wsID, Layer: MemoryLayerRecall, Scope: MemoryScopeWorkspace, State: MemoryStateActive, Content: "其他租户", CreatedAt: base.Add(9 * time.Minute), UpdatedAt: base.Add(9 * time.Minute)},
	}
	if err := s.db.WithContext(ctx).Create(&items).Error; err != nil {
		t.Fatal(err)
	}
	srv := &Server{store: s}
	assertPage := func(query string, wantIDs []string, wantTotal int64) {
		t.Helper()
		w := memoryDiagnosticAPICall(t, srv, "/api/dev/memory/items?workspaceId="+wsID+query)
		if w.Code != http.StatusOK {
			t.Fatalf("查询 %s = %d %s", query, w.Code, w.Body.String())
		}
		var got struct {
			Code    int                `json:"code"`
			Message string             `json:"message"`
			Data    devMemoryItemsData `json:"data"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		if got.Code != 0 || got.Message != "" || got.Data.WorkspaceID != wsID || got.Data.Mode != string(MemoryModePipeline) || got.Data.Total != wantTotal {
			t.Fatalf("查询 %s 信封 = %s", query, w.Body.String())
		}
		ids := make([]string, 0, len(got.Data.Items))
		for _, item := range got.Data.Items {
			ids = append(ids, item.ID)
		}
		if strings.Join(ids, ",") != strings.Join(wantIDs, ",") {
			t.Fatalf("查询 %s ids = %v, want %v", query, ids, wantIDs)
		}
	}
	assertPage("&limit=2&offset=0", []string{"mem_06", "mem_02"}, 4)
	assertPage("&limit=2&offset=2", []string{"mem_03", "mem_01"}, 4)
	assertPage("&limit=2&offset=4", []string{}, 4)
	assertPage("&scope=workspace", []string{"mem_06", "mem_01"}, 2)
	assertPage("&scope=user", []string{"mem_02", "mem_03"}, 2)
	assertPage("&layer=resident", []string{"mem_03", "mem_01"}, 2)
	assertPage("&layer=recall", []string{"mem_06", "mem_02"}, 2)
	assertPage("&state=superseded", []string{"mem_08"}, 1)
}

func TestDevMemoryItemsSuccessBytesWithEmptyEvidence(t *testing.T) {
	s := newTestStore(t, testLease, testTTL)
	s.ConfigureMemory(MemoryConfig{TenantID: testOwner.TenantID, Workspace: t.TempDir(), Extract: true, Recall: true, Mode: MemoryModePipeline})
	wsID := seedMemoryDiagnosticWorkspace(t, s)
	stamp := time.Date(2026, 11, 29, 10, 0, 0, 0, time.Local)
	item := MemoryItem{
		ID: "mem_empty_evidence", TenantID: testOwner.TenantID, UserID: testOwner.UserID,
		Workspace: wsID, Layer: MemoryLayerRecall, Scope: MemoryScopeUser,
		State: MemoryStateActive, Content: "无证据指针的推断", Quote: "", Source: "",
		SourceSessionID: "", SourceRunID: "", SourceSeq: 0,
		CreatedAt: stamp, UpdatedAt: stamp,
	}
	if err := s.db.Create(&item).Error; err != nil {
		t.Fatal(err)
	}
	srv := &Server{store: s}
	w := memoryDiagnosticAPICall(t, srv, "/api/dev/memory/items?workspaceId="+wsID)
	want := fmt.Sprintf(`{"code":0,"message":"","data":{"workspaceId":"ws_current","mode":"pipeline","items":[{"id":"mem_empty_evidence","layer":"recall","scope":"user","state":"active","workspace":"ws_current","content":"无证据指针的推断","quote":"","source":"extracted","sourceSessionId":"","sourceRunId":"","sourceSeq":0,"supersededBy":null,"conflictWith":null,"validFrom":null,"expiresAt":null,"createdAt":"%s","updatedAt":"%s","leftActiveAt":null,"removedAt":null}],"total":1}}`, stamp.Format(time.RFC3339), stamp.Format(time.RFC3339))
	if w.Code != http.StatusOK || w.Body.String() != want {
		t.Fatalf("成功响应字节 = %d %s, want %d %s", w.Code, w.Body.String(), http.StatusOK, want)
	}
}

func TestDevMemoryItemsGuardsAndModes(t *testing.T) {
	s := newTestStore(t, testLease, testTTL)
	s.ConfigureMemory(MemoryConfig{TenantID: testOwner.TenantID, Workspace: t.TempDir(), Extract: true, Recall: true, Mode: MemoryModePipeline})
	wsID := seedMemoryDiagnosticWorkspace(t, s)
	srv := &Server{store: s}
	cases := []struct {
		url  string
		code int
		body string
	}{
		{"/api/dev/memory/items", http.StatusBadRequest, `{"code":111002,"message":"workspaceId 不能为空","data":null}`},
		{"/api/dev/memory/items?workspaceId=" + wsID + "&layer=bad", http.StatusBadRequest, `{"code":111002,"message":"layer 只能是 resident、recall 或 all","data":null}`},
		{"/api/dev/memory/items?workspaceId=" + wsID + "&scope=tenant", http.StatusBadRequest, `{"code":111002,"message":"scope 只能是 user、workspace 或 all","data":null}`},
		{"/api/dev/memory/items?workspaceId=" + wsID + "&state=bad", http.StatusBadRequest, `{"code":111002,"message":"state 只能是 active、superseded、removed 或 archived","data":null}`},
		{"/api/dev/memory/items?workspaceId=" + wsID + "&limit=0", http.StatusBadRequest, `{"code":111002,"message":"limit 必须是 1–200 的整数","data":null}`},
		{"/api/dev/memory/items?workspaceId=" + wsID + "&limit=201", http.StatusBadRequest, `{"code":111002,"message":"limit 必须是 1–200 的整数","data":null}`},
		{"/api/dev/memory/items?workspaceId=" + wsID + "&offset=-1", http.StatusBadRequest, `{"code":111002,"message":"offset 必须是非负整数","data":null}`},
		{"/api/dev/memory/items?workspaceId=ws_missing", http.StatusNotFound, `{"code":114001,"message":"找不到这个项目","data":null}`},
		{"/api/dev/memory/items?workspaceId=ws_hidden", http.StatusNotFound, `{"code":114001,"message":"找不到这个项目","data":null}`},
	}
	for _, tc := range cases {
		w := memoryDiagnosticAPICall(t, srv, tc.url)
		if w.Code != tc.code || w.Body.String() != tc.body {
			t.Fatalf("守卫 %s = %d %s, want %d %s", tc.url, w.Code, w.Body.String(), tc.code, tc.body)
		}
	}
	s.ConfigureMemory(MemoryConfig{Mode: MemoryModeMarkdown})
	w := memoryDiagnosticAPICall(t, srv, "/api/dev/memory/items?workspaceId="+wsID)
	want := `{"code":118001,"message":"当前记忆模式不提供这个观测口","data":null}`
	if w.Code != http.StatusConflict || w.Body.String() != want {
		t.Fatalf("markdown 守卫 = %d %s", w.Code, w.Body.String())
	}
}

func TestDevMemoryItemsRouteRequiresDevAndAuth(t *testing.T) {
	s := newTestStore(t, testLease, testTTL)
	s.ConfigureMemory(MemoryConfig{TenantID: testOwner.TenantID, Workspace: t.TempDir(), Extract: true, Recall: true, Mode: MemoryModePipeline})
	for _, tc := range []struct {
		dev  bool
		want int
	}{{false, http.StatusNotFound}, {true, http.StatusUnauthorized}} {
		srv := &Server{store: s, auth: &Auth{}, dev: tc.dev}
		router := srv.RouterFor()
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/dev/memory/items?workspaceId=ws_any", nil))
		if w.Code != tc.want {
			t.Fatalf("dev=%v 路由状态 = %d %s, want %d", tc.dev, w.Code, w.Body.String(), tc.want)
		}
	}
}

func TestDevMemoryItemsDeleteBatch(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t, testLease, testTTL)
	s.ConfigureMemory(MemoryConfig{TenantID: testOwner.TenantID, Workspace: t.TempDir(), Extract: true, Recall: true, Mode: MemoryModePipeline})
	wsID := seedMemoryDiagnosticWorkspace(t, s)
	base := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	leftActive := base
	items := []MemoryItem{
		{ID: "mem_del_01", TenantID: testOwner.TenantID, UserID: testOwner.UserID, Workspace: wsID, Layer: MemoryLayerResident, Scope: MemoryScopeWorkspace, State: MemoryStateActive, Content: "本项目 active", CreatedAt: base, UpdatedAt: base},
		{ID: "mem_del_02", TenantID: testOwner.TenantID, UserID: testOwner.UserID, Workspace: "ws_other", Layer: MemoryLayerRecall, Scope: MemoryScopeUser, State: MemoryStateActive, Content: "跨项目 active", CreatedAt: base.Add(time.Minute), UpdatedAt: base.Add(time.Minute)},
		{ID: "mem_del_03", TenantID: testOwner.TenantID, UserID: testOwner.UserID, Workspace: wsID, Layer: MemoryLayerRecall, Scope: MemoryScopeWorkspace, State: MemoryStateSuperseded, Content: "已替代", CreatedAt: base.Add(2 * time.Minute), UpdatedAt: base.Add(2 * time.Minute), LeftActiveAt: &leftActive},
		{ID: "mem_del_04", TenantID: testOwner.TenantID, UserID: testOwner.UserID, Workspace: wsID, Layer: MemoryLayerResident, Scope: MemoryScopeWorkspace, State: MemoryStateArchived, Content: "已归档", CreatedAt: base.Add(3 * time.Minute), UpdatedAt: base.Add(3 * time.Minute), LeftActiveAt: &leftActive},
		{ID: "mem_del_05", TenantID: testOwner.TenantID, UserID: "u_other", Workspace: wsID, Layer: MemoryLayerRecall, Scope: MemoryScopeUser, State: MemoryStateActive, Content: "其他用户", CreatedAt: base.Add(4 * time.Minute), UpdatedAt: base.Add(4 * time.Minute)},
		{ID: "mem_del_06", TenantID: testOwner.TenantID, UserID: testOwner.UserID, Workspace: "ws_other", Layer: MemoryLayerRecall, Scope: MemoryScopeWorkspace, State: MemoryStateActive, Content: "其他项目", CreatedAt: base.Add(5 * time.Minute), UpdatedAt: base.Add(5 * time.Minute)},
		{ID: "mem_del_07", TenantID: "t_other", UserID: testOwner.UserID, Workspace: wsID, Layer: MemoryLayerRecall, Scope: MemoryScopeWorkspace, State: MemoryStateActive, Content: "其他租户", CreatedAt: base.Add(6 * time.Minute), UpdatedAt: base.Add(6 * time.Minute)},
	}
	if err := s.db.WithContext(ctx).Create(&items).Error; err != nil {
		t.Fatal(err)
	}
	srv := &Server{store: s}
	// 请求序刻意打乱：deleted/skipped 必须各自按**去重后的请求序**排列；
	// mem_del_01 重复一次（去重）、mem_del_02 带空白（trim）都要归一。
	body := `{"workspaceId":"ws_current","ids":["mem_del_01","mem_del_05","mem_del_03","mem_del_02","mem_del_07","mem_del_missing","mem_del_06","mem_del_04","mem_del_01","  mem_del_02  ","   "]}`
	w := memoryDiagnosticDeleteCall(t, srv, body)
	want := `{"code":0,"message":"","data":{"deleted":["mem_del_01","mem_del_03","mem_del_02","mem_del_04"],"skipped":[{"id":"mem_del_05","reason":"not_found"},{"id":"mem_del_07","reason":"not_found"},{"id":"mem_del_missing","reason":"not_found"},{"id":"mem_del_06","reason":"not_found"}]}}`
	if w.Code != http.StatusOK || w.Body.String() != want {
		t.Fatalf("批量删除字节 = %d %s, want %d %s", w.Code, w.Body.String(), http.StatusOK, want)
	}
	// 所有状态都物理删行：active（01/02）与 superseded（03）/archived（04）一并消失。
	for _, id := range []string{"mem_del_01", "mem_del_02", "mem_del_03", "mem_del_04"} {
		var row MemoryItem
		if err := s.db.WithContext(ctx).Where("id = ?", id).First(&row).Error; err == nil {
			t.Fatalf("%s 应被物理删除，还在库里（state=%s）", id, row.State)
		}
	}
	for _, id := range []string{"mem_del_05", "mem_del_06", "mem_del_07"} {
		var row MemoryItem
		if err := s.db.WithContext(ctx).Where("id = ?", id).First(&row).Error; err != nil {
			t.Fatalf("不可见行 %s 被物理删除了（应跳过保留）：%v", id, err)
		}
		if row.State != MemoryStateActive {
			t.Fatalf("不可见行 %s 状态变成了 %s", id, row.State)
		}
	}
}

func TestDevMemoryItemsDeleteGuards(t *testing.T) {
	s := newTestStore(t, testLease, testTTL)
	s.ConfigureMemory(MemoryConfig{TenantID: testOwner.TenantID, Workspace: t.TempDir(), Extract: true, Recall: true, Mode: MemoryModePipeline})
	wsID := seedMemoryDiagnosticWorkspace(t, s)
	srv := &Server{store: s}
	tooMany := make([]string, 201)
	for i := range tooMany {
		tooMany[i] = fmt.Sprintf("mem_%03d", i)
	}
	tooManyJSON, err := json.Marshal(map[string]any{"workspaceId": wsID, "ids": tooMany})
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name string
		body string
		code int
		want string
	}{
		{"坏 JSON", `{`, http.StatusBadRequest, `{"code":111001,"message":"请求格式不对","data":null}`},
		{"workspaceId 空", `{"workspaceId":"","ids":["mem_x"]}`, http.StatusBadRequest, `{"code":111002,"message":"workspaceId 不能为空","data":null}`},
		{"ids 缺失", `{"workspaceId":"ws_current"}`, http.StatusBadRequest, `{"code":111002,"message":"ids 不能为空","data":null}`},
		{"ids 空数组", `{"workspaceId":"ws_current","ids":[]}`, http.StatusBadRequest, `{"code":111002,"message":"ids 不能为空","data":null}`},
		{"ids trim 后全空", `{"workspaceId":"ws_current","ids":["","   "]}`, http.StatusBadRequest, `{"code":111002,"message":"ids 不能为空","data":null}`},
		{"ids 201 条", string(tooManyJSON), http.StatusBadRequest, `{"code":111002,"message":"ids 一次最多 200 条","data":null}`},
		{"项目不存在", `{"workspaceId":"ws_missing","ids":["mem_x"]}`, http.StatusNotFound, `{"code":114001,"message":"找不到这个项目","data":null}`},
		{"项目不可见", `{"workspaceId":"ws_hidden","ids":["mem_x"]}`, http.StatusNotFound, `{"code":114001,"message":"找不到这个项目","data":null}`},
	}
	for _, tc := range cases {
		w := memoryDiagnosticDeleteCall(t, srv, tc.body)
		if w.Code != tc.code || w.Body.String() != tc.want {
			t.Fatalf("%s = %d %s, want %d %s", tc.name, w.Code, w.Body.String(), tc.code, tc.want)
		}
	}
	s.ConfigureMemory(MemoryConfig{Mode: MemoryModeMarkdown})
	w := memoryDiagnosticDeleteCall(t, srv, `{"workspaceId":"ws_current","ids":["mem_x"]}`)
	want := `{"code":118001,"message":"当前记忆模式不提供这个观测口","data":null}`
	if w.Code != http.StatusConflict || w.Body.String() != want {
		t.Fatalf("markdown 守卫 = %d %s", w.Code, w.Body.String())
	}
}

func TestDevMemoryItemsDeleteRouteRequiresDevAndAuth(t *testing.T) {
	s := newTestStore(t, testLease, testTTL)
	s.ConfigureMemory(MemoryConfig{TenantID: testOwner.TenantID, Workspace: t.TempDir(), Extract: true, Recall: true, Mode: MemoryModePipeline})
	for _, tc := range []struct {
		dev  bool
		want int
	}{{false, http.StatusNotFound}, {true, http.StatusUnauthorized}} {
		srv := &Server{store: s, auth: &Auth{}, dev: tc.dev}
		router := srv.RouterFor()
		w := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/api/dev/memory/items/delete", strings.NewReader(`{"workspaceId":"ws_any","ids":["mem_x"]}`))
		req.Header.Set("Content-Type", "application/json")
		router.ServeHTTP(w, req)
		if w.Code != tc.want {
			t.Fatalf("dev=%v 路由状态 = %d %s, want %d", tc.dev, w.Code, w.Body.String(), tc.want)
		}
	}
}

func TestDevMemoryItemsDeleteIdempotent(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t, testLease, testTTL)
	s.ConfigureMemory(MemoryConfig{TenantID: testOwner.TenantID, Workspace: t.TempDir(), Extract: true, Recall: true, Mode: MemoryModePipeline})
	wsID := seedMemoryDiagnosticWorkspace(t, s)
	item := MemoryItem{
		ID: "mem_del_twice", TenantID: testOwner.TenantID, UserID: testOwner.UserID,
		Workspace: wsID, Layer: MemoryLayerRecall, Scope: MemoryScopeUser,
		State: MemoryStateActive, Content: "删两次", CreatedAt: time.Now(), UpdatedAt: time.Now(),
	}
	if err := s.db.WithContext(ctx).Create(&item).Error; err != nil {
		t.Fatal(err)
	}
	srv := &Server{store: s}
	w := memoryDiagnosticDeleteCall(t, srv, `{"workspaceId":"ws_current","ids":["mem_del_twice"]}`)
	if w.Code != http.StatusOK || w.Body.String() != `{"code":0,"message":"","data":{"deleted":["mem_del_twice"],"skipped":[]}}` {
		t.Fatalf("第一次删除 = %d %s", w.Code, w.Body.String())
	}
	var gone int64
	if err := s.db.WithContext(ctx).Model(&MemoryItem{}).Where("id = ?", "mem_del_twice").Count(&gone).Error; err != nil {
		t.Fatal(err)
	}
	if gone != 0 {
		t.Fatal("第一次删除后行还在（应为物理删除）")
	}
	// 物理删除后行已不存在：重复删除同一 id 走 not_found（不再有 not_active 的「已删过」态）。
	w = memoryDiagnosticDeleteCall(t, srv, `{"workspaceId":"ws_current","ids":["mem_del_twice"]}`)
	if w.Code != http.StatusOK || w.Body.String() != `{"code":0,"message":"","data":{"deleted":[],"skipped":[{"id":"mem_del_twice","reason":"not_found"}]}}` {
		t.Fatalf("第二次删除 = %d %s", w.Code, w.Body.String())
	}
}

func TestDevMemoryItemsDeleteSuccessBytes(t *testing.T) {
	s := newTestStore(t, testLease, testTTL)
	s.ConfigureMemory(MemoryConfig{TenantID: testOwner.TenantID, Workspace: t.TempDir(), Extract: true, Recall: true, Mode: MemoryModePipeline})
	wsID := seedMemoryDiagnosticWorkspace(t, s)
	item := MemoryItem{
		ID: "mem_del_bytes", TenantID: testOwner.TenantID, UserID: testOwner.UserID,
		Workspace: wsID, Layer: MemoryLayerRecall, Scope: MemoryScopeWorkspace,
		State: MemoryStateActive, Content: "字节夹具", CreatedAt: time.Now(), UpdatedAt: time.Now(),
	}
	if err := s.db.Create(&item).Error; err != nil {
		t.Fatal(err)
	}
	srv := &Server{store: s}
	w := memoryDiagnosticDeleteCall(t, srv, `{"workspaceId":"ws_current","ids":["mem_del_bytes"]}`)
	want := `{"code":0,"message":"","data":{"deleted":["mem_del_bytes"],"skipped":[]}}`
	if w.Code != http.StatusOK || w.Body.String() != want {
		t.Fatalf("成功响应字节 = %d %s, want %d %s", w.Code, w.Body.String(), http.StatusOK, want)
	}
}

func TestDevMemoryItemsDeleteEmptyArraysNotNull(t *testing.T) {
	s := newTestStore(t, testLease, testTTL)
	s.ConfigureMemory(MemoryConfig{TenantID: testOwner.TenantID, Workspace: t.TempDir(), Extract: true, Recall: true, Mode: MemoryModePipeline})
	wsID := seedMemoryDiagnosticWorkspace(t, s)
	srv := &Server{store: s}
	w := memoryDiagnosticDeleteCall(t, srv, `{"workspaceId":"`+wsID+`","ids":["mem_none"]}`)
	want := `{"code":0,"message":"","data":{"deleted":[],"skipped":[{"id":"mem_none","reason":"not_found"}]}}`
	if w.Code != http.StatusOK || w.Body.String() != want {
		t.Fatalf("空结果字节 = %d %s, want %s", w.Code, w.Body.String(), want)
	}
}

func seedMemoryDiagnosticWorkspace(t *testing.T, s *Store) string {
	t.Helper()
	rows := []Workspace{
		{ID: "ws_current", TenantID: testOwner.TenantID, UserID: testOwner.UserID, Name: "当前项目", Visibility: "private", CreatedAt: time.Now()},
		{ID: "ws_other", TenantID: testOwner.TenantID, UserID: testOwner.UserID, Name: "其他项目", Visibility: "private", CreatedAt: time.Now()},
		{ID: "ws_hidden", TenantID: testOwner.TenantID, UserID: "u_other", Name: "不可见项目", Visibility: "private", CreatedAt: time.Now()},
	}
	if err := s.db.Create(&rows).Error; err != nil {
		t.Fatal(err)
	}
	return rows[0].ID
}

func memoryDiagnosticAPICall(t *testing.T, s *Server, url string) *httptest.ResponseRecorder {
	t.Helper()
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodGet, url, nil)
	c.Set("tako.principal", testOwner)
	s.devMemoryItems(c)
	return w
}

// memoryDiagnosticDeleteCall 是 POST 版的同款直调（带 JSON body；Content-Type 必须设，
// ShouldBindJSON 按它选解析器）。
func memoryDiagnosticDeleteCall(t *testing.T, s *Server, body string) *httptest.ResponseRecorder {
	t.Helper()
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPost, "/api/dev/memory/items/delete", strings.NewReader(body))
	c.Request.Header.Set("Content-Type", "application/json")
	c.Set("tako.principal", testOwner)
	s.devMemoryItemsDelete(c)
	return w
}
