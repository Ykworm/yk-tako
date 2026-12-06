package app_test

// 批次 1（doc/104）§4.9／§10.2 第 1 条：项目删除与会话移动的对话事务端口——
// 外部集成测试。真实 HTTP DELETE／PATCH 驱动（经 app 装配的真实 Router），
// PG 另开只读查询连接核对任务行与 chunk；不经 runengine 未导出符号。

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"

	"yk-tako-eino/internal/app"
	"yk-tako-eino/internal/dialogue"
	"yk-tako-eino/internal/runengine"
)

// signupIdentity 是真实注册拿到的身份（种子归属与请求凭证都从它来）。
type signupIdentity struct {
	Token    string
	UserID   string
	TenantID string
}

func signupIdentityVia(t *testing.T, h http.Handler) signupIdentity {
	t.Helper()
	email := fmt.Sprintf("apptx_%d@example.test", time.Now().UnixNano())
	w := routerCall(t, h, http.MethodPost, "/api/auth/signup", "",
		`{"email":"`+email+`","password":"pass-12345678"}`)
	if w.Code != http.StatusCreated {
		t.Fatalf("signup = %d %s", w.Code, w.Body.String())
	}
	var env struct {
		Data struct {
			AccessToken string `json:"accessToken"`
			User        struct {
				ID string `json:"id"`
			} `json:"user"`
			Tenant struct {
				ID string `json:"id"`
			} `json:"tenant"`
		} `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil {
		t.Fatal(err)
	}
	if env.Data.AccessToken == "" || env.Data.User.ID == "" || env.Data.Tenant.ID == "" {
		t.Fatalf("signup 响应缺身份字段: %s", w.Body.String())
	}
	return signupIdentity{Token: env.Data.AccessToken, UserID: env.Data.User.ID, TenantID: env.Data.Tenant.ID}
}

// seedTxWorkspace 落项目行（归属 = 注册身份；非默认项目才可删）。
func seedTxWorkspace(t *testing.T, db *gorm.DB, id, tenantID, userID, name string) {
	t.Helper()
	ws := runengine.Workspace{ID: id, TenantID: tenantID, UserID: userID, Name: name, CreatedAt: time.Now()}
	if err := db.Create(&ws).Error; err != nil {
		t.Fatalf("种子 workspace %s: %v", id, err)
	}
}

// seedTxSessionRunChunk 落「会话 + 已定稿 run + 对话块」一套（chunk 归属 = 注册身份）。
func seedTxSessionRunChunk(t *testing.T, db *gorm.DB, sid, rid, workspaceID, tenantID, userID, passage string) {
	t.Helper()
	sess := runengine.Session{
		ID: runengine.SessionID(sid), Title: "事务测试会话", TenantID: tenantID, UserID: userID,
		Visibility: "private", Kind: "chat", CreatedAt: time.Now(),
	}
	if workspaceID != "" {
		sess.WorkspaceID = &workspaceID
	}
	if err := db.Create(&sess).Error; err != nil {
		t.Fatalf("种子 session %s: %v", sid, err)
	}
	now := time.Now()
	run := runengine.Run{
		ID: runengine.RunID(rid), SessionID: runengine.SessionID(sid), Status: "complete",
		LeaseEpoch: 1, CreatedAt: now, FinishedAt: &now, ExecutionMode: "agent",
	}
	if workspaceID != "" {
		run.WorkspaceID = &workspaceID
	}
	if err := db.Create(&run).Error; err != nil {
		t.Fatalf("种子 run %s: %v", rid, err)
	}
	ch := dialogue.DialogueChunk{
		RunID: runengine.RunID(rid), SessionID: runengine.SessionID(sid),
		TenantID: tenantID, UserID: userID, Workspace: "/tmp/ws-test",
		Passage: passage, Runes: len([]rune(passage)), IndexedAt: now,
	}
	if err := db.Create(&ch).Error; err != nil {
		t.Fatalf("种子 chunk %s: %v", rid, err)
	}
}

// composeHybridApp 起 hybrid 已登记（指针 v1 + embedding 模型）的完整 app 装配。
func composeHybridApp(t *testing.T) (*runengine.Store, *dialogue.DialogueStore, *runengine.Server, string) {
	t.Helper()
	st, dsn := openAppStore(t)
	if _, err := app.ComposeMemory(st, app.MemorySetup{
		TenantID: "default", Workspace: "/tmp/ws-test", ModeRaw: "pipeline", RAG: true,
	}); err != nil {
		t.Fatal(err)
	}
	ds, err := app.ComposeDialogue(context.Background(), st.Postgres(), st, "default", "/tmp/ws-test", nil)
	if err != nil {
		t.Fatal(err)
	}
	ds.ConfigureDialogueRetrieval(true, "test-embed-model")
	if _, err := ds.EnsureDialogueRetrievalPointer(context.Background(), "tako_dialogue_test", "tako_dialogue_test"); err != nil {
		t.Fatal(err)
	}
	srv := newAppServer(t, st)
	app.WireDialogueHTTP(srv, st, ds)
	return st, ds, srv, dsn
}

func verifyJobRow(t *testing.T, db *gorm.DB, runID, kind, target string) dialogue.DialogueIndexJob {
	t.Helper()
	var job dialogue.DialogueIndexJob
	if err := db.Raw(
		`SELECT * FROM dialogue_index_jobs WHERE run_id = ? AND kind = ? AND target = ?`,
		runID, kind, target).Scan(&job).Error; err != nil {
		t.Fatalf("读任务 %s/%s/%s: %v", runID, kind, target, err)
	}
	if job.ID == "" {
		t.Fatalf("任务 %s/%s/%s 不存在", runID, kind, target)
	}
	return job
}

func verifyCount(t *testing.T, db *gorm.DB, model any, where string, args ...any) int64 {
	t.Helper()
	q := db.Model(model)
	if where != "" {
		q = q.Where(where, args...)
	}
	var n int64
	if err := q.Count(&n).Error; err != nil {
		t.Fatal(err)
	}
	return n
}

// TestDialogueDeleteCascadeRegistersDeleteJobs（外部集成版）：真实 HTTP DELETE 驱动——
// 同一笔事务里先给每个有 chunk 的 run 登记 kind=delete 任务（两个目标共用 event_id），
// 再删 chunk；删完后任务行保留（外部副本的清理凭据）。
func TestDialogueDeleteCascadeRegistersDeleteJobs(t *testing.T) {
	st, _, srv, dsn := composeHybridApp(t)
	r := srv.RouterFor()
	id := signupIdentityVia(t, r)
	db := st.Postgres()

	seedTxWorkspace(t, db, "ws_del", id.TenantID, id.UserID, "要删的项目")
	seedTxSessionRunChunk(t, db, "s_dc", "r_dc", "ws_del", id.TenantID, id.UserID, "删除前的最后一场")

	w := routerCall(t, r, http.MethodDelete, "/api/workspaces/ws_del", id.Token, "")
	if w.Code != http.StatusOK {
		t.Fatalf("DELETE = %d %s", w.Code, w.Body.String())
	}

	// 另开只读连接核对：chunk 没了；delete 任务保留、两目标共用 event_id、归属与状态正确。
	vdb := openVerifyDB(t, dsn)
	if got := verifyCount(t, vdb, &dialogue.DialogueChunk{}, "run_id = ?", "r_dc"); got != 0 {
		t.Fatalf("级联删后 chunk 数 = %d, want 0", got)
	}
	del := verifyJobRow(t, vdb, "r_dc", dialogue.DialogueJobKindDelete, dialogue.DialogueTargetES)
	delMil := verifyJobRow(t, vdb, "r_dc", dialogue.DialogueJobKindDelete, dialogue.DialogueTargetMilvus)
	if del.EventID != delMil.EventID {
		t.Fatalf("delete 任务 event_id 不共用: %s vs %s", del.EventID, delMil.EventID)
	}
	if del.WorkspaceID != "ws_del" || del.Status != dialogue.DialogueJobStatusPending {
		t.Fatalf("delete 任务行 = %+v", del)
	}
	if del.PublishedAt != nil {
		t.Fatal("delete 任务已标记投递（还没 relay 过）")
	}
}

// TestDialogueMoveJobsOnSetSessionWorkspace（外部集成版）：真实 HTTP PATCH 驱动——
// 会话移动的同一笔事务里给每个有 chunk 的 run 登记 kind=move 任务
// （归属 = 新项目 id；解绑 = ""）。
func TestDialogueMoveJobsOnSetSessionWorkspace(t *testing.T) {
	st, _, srv, dsn := composeHybridApp(t)
	r := srv.RouterFor()
	id := signupIdentityVia(t, r)
	db := st.Postgres()

	seedTxWorkspace(t, db, "ws_a", id.TenantID, id.UserID, "项目A")
	seedTxWorkspace(t, db, "ws_b", id.TenantID, id.UserID, "项目B")
	seedTxSessionRunChunk(t, db, "s_mv", "r_mv", "ws_a", id.TenantID, id.UserID, "要搬的一场")

	// A → B：move 任务登记，归属 = B。
	w := routerCall(t, r, http.MethodPatch, "/api/sessions/s_mv", id.Token, `{"workspaceId":"ws_b"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("PATCH A→B = %d %s", w.Code, w.Body.String())
	}
	vdb := openVerifyDB(t, dsn)
	mv := verifyJobRow(t, vdb, "r_mv", dialogue.DialogueJobKindMove, dialogue.DialogueTargetES)
	mvMil := verifyJobRow(t, vdb, "r_mv", dialogue.DialogueJobKindMove, dialogue.DialogueTargetMilvus)
	if mv.EventID != mvMil.EventID || mv.WorkspaceID != "ws_b" {
		t.Fatalf("move 任务 = es(ws=%s evt=%s) mil(evt=%s)", mv.WorkspaceID, mv.EventID, mvMil.EventID)
	}

	// 解绑（B → 无）：move 任务归属 = ""（消费者据此清外部元数据）。
	w = routerCall(t, r, http.MethodPatch, "/api/sessions/s_mv", id.Token, `{"workspaceId":""}`)
	if w.Code != http.StatusOK {
		t.Fatalf("PATCH 解绑 = %d %s", w.Code, w.Body.String())
	}
	un := verifyJobRow(t, vdb, "r_mv", dialogue.DialogueJobKindMove, dialogue.DialogueTargetES)
	if un.WorkspaceID != "" {
		t.Fatalf("解绑 move 任务 workspace = %q, want 空串", un.WorkspaceID)
	}
	// 会话行确实解绑（sessions.workspace_id 由调用方在同一事务写）。
	var wsID *string
	if err := vdb.Raw(`SELECT workspace_id FROM sessions WHERE id = 's_mv'`).Scan(&wsID).Error; err != nil {
		t.Fatal(err)
	}
	if wsID != nil && *wsID != "" {
		t.Fatalf("解绑后 sessions.workspace_id = %v, want NULL/空", *wsID)
	}
}

// TestDialogueProjectDiagnosticsRealChain：诊断端点经 app 适配走 runengine 真实现——
// 项目创建者能诊断项目内他人的私人会话（ChatSessionInWorkspace 的真实语义）。
func TestDialogueProjectDiagnosticsRealChain(t *testing.T) {
	st, _, srv, _ := composeHybridApp(t)
	r := srv.RouterFor()
	id := signupIdentityVia(t, r)
	db := st.Postgres()

	seedTxWorkspace(t, db, "ws_probe", id.TenantID, id.UserID, "探测")
	otherSess := runengine.Session{
		ID: "s_other", Title: "他人的会话", TenantID: id.TenantID, UserID: "u_other",
		Visibility: "private", Kind: "chat", CreatedAt: time.Now(), WorkspaceID: strPtr("ws_probe"),
	}
	if err := db.Create(&otherSess).Error; err != nil {
		t.Fatal(err)
	}

	w := routerCall(t, r, http.MethodGet, "/api/dev/dialogue-retrieval/chunks?workspaceId=ws_probe&sessionId=s_other", id.Token, "")
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"items":[]`) {
		t.Fatalf("项目创建者诊断项目内他人私人会话 = %d %s", w.Code, w.Body.String())
	}
	w = routerCall(t, r, http.MethodGet, "/api/dev/dialogue-retrieval/chunks?workspaceId=ws_probe&sessionId=s_missing", id.Token, "")
	if w.Code != http.StatusNotFound || !strings.Contains(w.Body.String(), `"code":112001`) {
		t.Fatalf("未知会话 = %d %s", w.Code, w.Body.String())
	}
	w = routerCall(t, r, http.MethodGet, "/api/dev/dialogue-retrieval/project?workspaceId=ws_missing", id.Token, "")
	if w.Code != http.StatusNotFound || !strings.Contains(w.Body.String(), `"code":114001`) {
		t.Fatalf("未知项目 = %d %s", w.Code, w.Body.String())
	}
}

func strPtr(s string) *string { return &s }
