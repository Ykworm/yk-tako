package app_test

// 施工包第 10.2 节：hybrid／合并召回走 ComposeDialogue + WireDialogueHTTP / Router。
// 打桩两臂的内部链仍在 internal/dialogue（未导出类型），这里钉组合根装配后的
// Store.Recall 合并块与五条对话路由经 Router 的守卫形状。

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/gin-gonic/gin"

	"yk-tako-eino/internal/app"
	"yk-tako-eino/internal/dialogue"
	"yk-tako-eino/internal/runengine"
)

func composeApp(t *testing.T, mem runengine.MemoryConfig) (*runengine.Store, *dialogue.DialogueStore, *runengine.Server) {
	t.Helper()
	st, _ := openAppStore(t)
	if err := st.Postgres().Exec(`CREATE EXTENSION IF NOT EXISTS pg_search CASCADE`).Error; err != nil {
		t.Fatalf("CREATE EXTENSION pg_search: %v", err)
	}
	if mem.TenantID == "" {
		mem.TenantID = "default"
	}
	if mem.Workspace == "" {
		mem.Workspace = "/tmp/ws-test"
	}
	st.ConfigureMemory(mem)
	ds, err := app.ComposeDialogue(context.Background(), st.Postgres(), st, mem, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := ds.EnsureDialogueIndex(context.Background()); err != nil {
		t.Fatalf("EnsureDialogueIndex: %v", err)
	}
	if mem.Recall {
		if err := st.EnsureMemoryIndexes(context.Background()); err != nil {
			t.Fatalf("EnsureMemoryIndexes: %v", err)
		}
	}
	srv := newAppServer(t, st)
	app.WireDialogueHTTP(srv, st, ds)
	return st, ds, srv
}

func signupToken(t *testing.T, h http.Handler) string {
	t.Helper()
	gin.SetMode(gin.TestMode)
	email := fmt.Sprintf("app_%d_%d@example.test", time.Now().UnixNano(), time.Now().Unix()%1000)
	w := httptest.NewRecorder()
	body := `{"email":"` + email + `","password":"pass-12345678"}`
	req := httptest.NewRequest(http.MethodPost, "/api/auth/signup", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	h.ServeHTTP(w, req)
	if w.Code != http.StatusCreated {
		t.Fatalf("signup = %d %s", w.Code, w.Body.String())
	}
	var env struct {
		Data struct {
			AccessToken string `json:"accessToken"`
		} `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil || env.Data.AccessToken == "" {
		t.Fatalf("signup token: %v %s", err, w.Body.String())
	}
	return env.Data.AccessToken
}

func routerCall(t *testing.T, h http.Handler, method, path, token, body string) *httptest.ResponseRecorder {
	t.Helper()
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	var req *http.Request
	if body != "" {
		req = httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
	} else {
		req = httptest.NewRequest(method, path, nil)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	h.ServeHTTP(w, req)
	return w
}

func addAppDialogueChunk(t *testing.T, st *runengine.Store, rid, sid, workspace, passage string) {
	t.Helper()
	ch := dialogue.DialogueChunk{
		RunID: runengine.RunID(rid), SessionID: runengine.SessionID(sid),
		TenantID: "default", Workspace: workspace, Passage: passage,
		Runes: utf8.RuneCountInString(passage), IndexedAt: time.Now(),
	}
	if err := st.Postgres().Create(&ch).Error; err != nil {
		t.Fatalf("插入 chunk: %v", err)
	}
}

// TestRecallMergedBlock：ComposeDialogue 注入的组合器把 memory 块放在前、dialogue 块放在后。
func TestRecallMergedBlock(t *testing.T) {
	ctx := context.Background()
	mem := runengine.MemoryConfig{
		TenantID: "default", Workspace: "/tmp/ws-test",
		Extract: true, Recall: true, RAG: true, Mode: runengine.MemoryModePipeline,
	}
	st, _, _ := composeApp(t, mem)
	seedAppMemory(t, st.Postgres(), "dev 库是 PostgreSQL 5433 端口", time.Now())
	addAppDialogueChunk(t, st, "r_merged", "s_merged", "/tmp/ws-test",
		"用户问过 5433 端口，助手确认是本机 dev 库")

	res, err := st.Recall(ctx, "5433")
	if err != nil {
		t.Fatal(err)
	}
	if res.MemoryHits < 1 || res.DialogueHits < 1 {
		t.Fatalf("两线都应命中: %+v\n%s", res, res.Block)
	}
	if !strings.Contains(res.Block, "<memory-context>") || !strings.Contains(res.Block, "<dialogue-context>") {
		t.Fatalf("合并块缺标签:\n%s", res.Block)
	}
	memIdx := strings.Index(res.Block, "<memory-context>")
	dlgIdx := strings.Index(res.Block, "<dialogue-context>")
	if memIdx < 0 || dlgIdx < 0 || memIdx > dlgIdx {
		t.Fatalf("memory 块应在 dialogue 块前面:\n%s", res.Block)
	}
	if !strings.Contains(res.Block, "\n\n") {
		t.Fatalf("两块之间应有空行:\n%s", res.Block)
	}
}

// TestWireDialogueHTTPQueryOff：组合根注入后，未挂 hybrid 运行时的 query 经 Router 回 409 119005。
func TestWireDialogueHTTPQueryOff(t *testing.T) {
	_, _, srv := composeApp(t, runengine.MemoryConfig{
		TenantID: "default", Workspace: "/tmp/ws-test", RAG: true, Mode: runengine.MemoryModePipeline,
	})
	r := srv.RouterFor()
	tok := signupToken(t, r)
	w := routerCall(t, r, http.MethodPost, "/api/dev/dialogue-retrieval/query", tok, `{"query":"5433"}`)
	if w.Code != http.StatusConflict {
		t.Fatalf("status = %d %s", w.Code, w.Body.String())
	}
	want := `{"code":119005,"message":"当前未启用历史对话混合检索","data":null}`
	if w.Body.String() != want {
		t.Fatalf("119005 字节 = %s\nwant %s", w.Body.String(), want)
	}
}

// TestWireDialogueHTTPStatusPGSearch：未挂 hybrid 运行时 status 只回 mode 与 coverage。
func TestWireDialogueHTTPStatusPGSearch(t *testing.T) {
	_, _, srv := composeApp(t, runengine.MemoryConfig{
		TenantID: "default", Workspace: "/tmp/ws-test", RAG: true, Mode: runengine.MemoryModePipeline,
	})
	r := srv.RouterFor()
	tok := signupToken(t, r)
	w := routerCall(t, r, http.MethodGet, "/api/dev/dialogue-retrieval/status", tok, "")
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d %s", w.Code, w.Body.String())
	}
	want := `{"code":0,"message":"","data":{"mode":"pg_search","coverage":{"pending":0,"running":0,"retry":0,"failed":0,"oldestPendingAt":null,"consumerLag":0}}}`
	if w.Body.String() != want {
		t.Fatalf("pg_search status = %s\nwant %s", w.Body.String(), want)
	}
}
