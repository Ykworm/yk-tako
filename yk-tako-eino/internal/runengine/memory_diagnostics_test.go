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
