package dialogue

// P4-4 单测（doc/84 第 7 节；施工包第 5.6 / 6.2 节）：hybrid 召回链行为（零命中不注入、
// 有命中引用注入、臂失败 fail closed 不退回 pg_search）
// 与两个 dev 诊断端点的守卫序与响应形状。打桩两臂检索器与 embedder，不打外部服务。
//
// 批次 1（doc/104）§4.9：纯查询半留本包——组合器路径经 `DialogueStore.RecallDialogue`
// 断言（它就是 app 注入组合器的那个函数）；组合器合并与 Router 守卫在 internal/app 的
// app_test。本包测试只持有 *gorm.DB。

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"

	"yk-tako-eino/internal/runengine"
)

// fakeDialogueLexSearcher 打桩词法臂：记下查询参数供断言，按 preset 回命中或错误。
// browse* 字段与 Browse 方法是浏览模式（施工包 §9.1.3/§9.1.4）专用面。
type fakeDialogueLexSearcher struct {
	hits        []dialogueLexHit
	err         error
	healthy     error
	calls       int
	browseHits  []dialogueLexHit
	browseErr   error
	browseCalls int

	gotQuery   string
	gotTenant  string
	gotWS      string
	gotUser    string
	gotSession string
	gotVersion int64
	gotTopK    int

	gotBrowseTenant  string
	gotBrowseWS      string
	gotBrowseUser    string
	gotBrowseSession string
	gotBrowseVersion int64
	gotBrowseTopK    int
}

func (f *fakeDialogueLexSearcher) Search(ctx context.Context, query, tenantID, workspaceID, userID, sessionID string, indexVersion int64, topK int) ([]dialogueLexHit, error) {
	f.calls++
	f.gotQuery, f.gotTenant, f.gotWS, f.gotUser, f.gotSession, f.gotVersion, f.gotTopK =
		query, tenantID, workspaceID, userID, sessionID, indexVersion, topK
	return f.hits, f.err
}

func (f *fakeDialogueLexSearcher) Browse(ctx context.Context, tenantID, workspaceID, userID, sessionID string, indexVersion int64, topK int) ([]dialogueLexHit, error) {
	f.browseCalls++
	f.gotBrowseTenant, f.gotBrowseWS, f.gotBrowseUser, f.gotBrowseSession, f.gotBrowseVersion, f.gotBrowseTopK =
		tenantID, workspaceID, userID, sessionID, indexVersion, topK
	return f.browseHits, f.browseErr
}

func (f *fakeDialogueLexSearcher) Healthy(ctx context.Context) error { return f.healthy }

// fakeDialogueVecSearcher 打桩向量臂。
type fakeDialogueVecSearcher struct {
	hits        []dialogueVecHit
	err         error
	healthy     error
	dim         int
	calls       int
	browseHits  []dialogueVecHit
	browseErr   error
	browseCalls int

	gotExpr string
	gotTopK int

	gotBrowseTenant  string
	gotBrowseWS      string
	gotBrowseUser    string
	gotBrowseSession string
	gotBrowseVersion int64
	gotBrowseTopK    int
}

func (f *fakeDialogueVecSearcher) Search(ctx context.Context, vec []float32, expr string, topK int) ([]dialogueVecHit, error) {
	f.calls++
	f.gotExpr, f.gotTopK = expr, topK
	return f.hits, f.err
}

func (f *fakeDialogueVecSearcher) BrowseLatest(ctx context.Context, tenantID, workspaceID, userID, sessionID string, indexVersion int64, topK int) ([]dialogueVecHit, error) {
	f.browseCalls++
	f.gotBrowseTenant, f.gotBrowseWS, f.gotBrowseUser, f.gotBrowseSession, f.gotBrowseVersion, f.gotBrowseTopK =
		tenantID, workspaceID, userID, sessionID, indexVersion, topK
	return f.browseHits, f.browseErr
}

func (f *fakeDialogueVecSearcher) Healthy(ctx context.Context) error { return f.healthy }
func (f *fakeDialogueVecSearcher) Dim() int                          { return f.dim }

// stubEmbedder 覆盖错误与形状异常路径（happy path 用 dialogue_clients_test.go 的
// fakeDialogueEmbedder——同包直接复用）。
type stubEmbedder struct {
	vecs [][]float32
	err  error
}

func (f *stubEmbedder) EmbedBatch(ctx context.Context, texts []string) ([][]float32, error) {
	return f.vecs, f.err
}
func (f *stubEmbedder) Dim() int { return 4 }

// newHybridDialogue 起 hybrid 查询面已挂载（打桩两臂 + 指针已播种 v1）的 DialogueStore。
func newHybridDialogue(t *testing.T) (*gorm.DB, *DialogueStore, *fakeDialogueLexSearcher, *fakeDialogueVecSearcher, *fakeDialogueEmbedder) {
	t.Helper()
	db, ds := openRagDialogueDB(t)
	ds.ConfigureDialogueRetrieval(true, "unit-embed")
	if _, err := ds.EnsureDialogueRetrievalPointer(context.Background(), "tako_dialogue_unit", "tako_dialogue_unit"); err != nil {
		t.Fatal(err)
	}
	lex := &fakeDialogueLexSearcher{}
	vec := &fakeDialogueVecSearcher{dim: 4}
	emb := &fakeDialogueEmbedder{dim: 4}
	ds.attachDialogueRuntime(&dialogueHybridRuntime{
		cfg: DialogueRetrievalConfig{Mode: DialogueModeHybrid, Embedding: dialogueEmbeddingConfig{Model: "unit-embed"}},
		es:  lex, mil: vec, embed: emb,
		esQ: newFakeDialogueQueue(), vecQ: newFakeDialogueQueue(),
		esIndex: "tako_dialogue_unit", milColl: "tako_dialogue_unit",
	})
	return db, ds, lex, vec, emb
}

// doc/84 第 7.3 节：Milvus 零命中 → 即使 ES 有候选也不生成 <dialogue-context>，连空壳和
// 提示语都不给 LLM；并且不静默退回 pg_search（库里种了 pg_search 能命中的 chunk 也一样）。
func TestRecallHybridZeroVectorNoInject(t *testing.T) {
	ctx := context.Background()
	db, ds, lex, vec, _ := newHybridDialogue(t)

	lex.hits = []dialogueLexHit{{RunID: "r_lex", SessionID: "s1", Passage: "词法臂命中", Score: 2.0}}
	addDialogueChunk(t, db, "r_pg", "s_pg", testWorkspaceRoot, "5433 端口 pg_search 会命中这条")

	block, hits, err := ds.RecallDialogue(ctx, "5433")
	if err != nil {
		t.Fatalf("零命中不是失败: %v", err)
	}
	if block != "" || hits != 0 {
		t.Fatalf("零命中应整块不注入: block=%q hits=%d", block, hits)
	}
	if lex.calls != 1 || vec.calls != 1 {
		t.Fatalf("两臂各应查一次: lex=%d vec=%d", lex.calls, vec.calls)
	}
}

// 有命中：引用块按模板拼接、注入条数正确、两臂查询参数与召回链同口径
// （脱敏文本、tenant/workspace/user 过滤、活跃代次、Top-10 候选）。
func TestRecallHybridInjectCitations(t *testing.T) {
	ctx := context.Background()
	_, ds, lex, vec, _ := newHybridDialogue(t)

	fin := time.Date(2026, 11, 20, 10, 0, 0, 0, time.UTC)
	lex.hits = []dialogueLexHit{
		{RunID: "r1", SessionID: "s1", Passage: "[会话 s1 · 场 r1]\n用户：数据库端口在哪", Score: 3.2, FinishedAt: &fin},
		{RunID: "r2", SessionID: "s2", Passage: "[会话 s2 · 场 r2]\n助手：5433", Score: 2.1},
	}
	vec.hits = []dialogueVecHit{{RunID: "r1", Score: 0.9}}

	block, hits, err := ds.RecallDialogue(ctx, "5433 端口")
	if err != nil {
		t.Fatal(err)
	}
	if hits != 2 {
		t.Fatalf("hits = %d, want 2", hits)
	}
	for _, frag := range []string{
		"<dialogue-context>",
		dialogueContextNoteHybrid,
		"- (2026-11-20, 会话 s1, run r1) 用户：数据库端口在哪\n",
		"- (, 会话 s2, run r2) 助手：5433\n",
		"</dialogue-context>",
	} {
		if !strings.Contains(block, frag) {
			t.Fatalf("引用块缺片段 %q:\n%s", frag, block)
		}
	}
	if strings.Count(block, "会话 s1") != 1 {
		t.Fatalf("坐标头应剥离只留引用前缀:\n%s", block)
	}
	if lex.gotTopK != dialogueRecallCandidates || lex.gotVersion != 1 {
		t.Fatalf("词法臂参数: topK=%d version=%d", lex.gotTopK, lex.gotVersion)
	}
	if lex.gotTenant != testTenantID || lex.gotUser != "" || lex.gotWS != "" {
		t.Fatalf("词法臂 scope: tenant=%q user=%q ws=%q", lex.gotTenant, lex.gotUser, lex.gotWS)
	}
	if !strings.Contains(vec.gotExpr, "tenant_id") || !strings.Contains(vec.gotExpr, "index_version == 1") {
		t.Fatalf("向量臂过滤表达式: %s", vec.gotExpr)
	}
}

// 查询文本先过 MaskPIIKeepUserMasked：两臂拿到的都是脱敏后的文本（doc/84 第 7 节）。
func TestRecallHybridQueryMasked(t *testing.T) {
	ctx := context.Background()
	_, ds, lex, vec, _ := newHybridDialogue(t)
	vec.hits = []dialogueVecHit{{RunID: "r1", Score: 0.9}}

	if _, _, err := ds.recallDialogueHybrid(ctx, "联系 13800138000 的记录"); err != nil {
		t.Fatal(err)
	}
	masked := runengine.MaskPIIKeepUserMasked("联系 13800138000 的记录")
	if masked == "联系 13800138000 的记录" {
		t.Fatal("测试前置：手机号应命中脱敏规则")
	}
	if lex.gotQuery != masked || !strings.Contains(lex.gotQuery, "*") {
		t.Fatalf("词法臂应拿脱敏文本: got %q want %q", lex.gotQuery, masked)
	}
	if !strings.Contains(masked, "*") {
		t.Fatalf("脱敏结果应带掩码星号: %q", masked)
	}
}

// 任一臂失败：本次召回不注入、错误上抛（run 侧记日志继续）——绝不静默退回 pg_search。
func TestRecallHybridArmFailureNoFallback(t *testing.T) {
	ctx := context.Background()
	db, ds, lex, _, _ := newHybridDialogue(t)
	lex.err = &dialogueClientError{Class: dlgErrESUnavailable}
	addDialogueChunk(t, db, "r_pg", "s_pg", testWorkspaceRoot, "5433 端口 pg_search 会命中这条")

	block, hits, err := ds.RecallDialogue(ctx, "5433")
	if err == nil {
		t.Fatal("词法臂失败应上抛错误")
	}
	if block != "" || hits != 0 {
		t.Fatalf("臂失败应不注入（也不退回 pg_search）: block=%q hits=%d", block, hits)
	}
}

// 向量臂失败同样上抛不退回；embedding 服务不可用走同一纪律。
func TestRecallHybridVectorArmFailure(t *testing.T) {
	ctx := context.Background()
	_, ds, lex, vec, _ := newHybridDialogue(t)

	lex.hits = []dialogueLexHit{{RunID: "r1", Passage: "p", Score: 1.0}}
	vec.err = &dialogueClientError{Class: dlgErrMilvusUnavailable}

	block, hits, err := ds.RecallDialogue(ctx, "5433")
	if err == nil || block != "" || hits != 0 {
		t.Fatalf("向量臂失败应上抛且不注入: block=%q hits=%d err=%v", block, hits, err)
	}
}

// 查询 embedding 形状异常（0 条或空向量）→ embedding_bad_response，不注入。
func TestRecallHybridEmbeddingShapeError(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name string
		emb  *stubEmbedder
	}{
		{"零条", &stubEmbedder{vecs: [][]float32{}}},
		{"空向量", &stubEmbedder{vecs: [][]float32{{}}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, ds, _, _, _ := newHybridDialogue(t)
			ds.attachDialogueRuntime(&dialogueHybridRuntime{
				cfg: DialogueRetrievalConfig{Mode: DialogueModeHybrid, Embedding: dialogueEmbeddingConfig{Model: "unit-embed"}},
				es:  &fakeDialogueLexSearcher{}, mil: &fakeDialogueVecSearcher{dim: 4}, embed: tc.emb,
				esQ: newFakeDialogueQueue(), vecQ: newFakeDialogueQueue(),
				esIndex: "tako_dialogue_unit", milColl: "tako_dialogue_unit",
			})
			_, _, err := ds.recallDialogueHybrid(ctx, "查询")
			if err == nil || !strings.Contains(err.Error(), dlgErrEmbedBadResponse) {
				t.Fatalf("%s: err = %v, want %s", tc.name, err, dlgErrEmbedBadResponse)
			}
		})
	}
}

// 关停窗口：Hybrid=true 但查询面已摘（attachDialogueRuntime(nil)）→ fail closed 报错，
// 不注入、不退回 pg_search（分支判定看登记开关，不看运行时存在性）。
func TestRecallHybridShutdownFailClosed(t *testing.T) {
	ctx := context.Background()
	db, ds, _, _, _ := newHybridDialogue(t)
	addDialogueChunk(t, db, "r_pg", "s_pg", testWorkspaceRoot, "5433 端口 pg_search 会命中这条")
	ds.attachDialogueRuntime(nil)

	block, hits, err := ds.RecallDialogue(ctx, "5433")
	if err == nil || !strings.Contains(err.Error(), "不注入") {
		t.Fatalf("关停窗口应 fail closed: err=%v", err)
	}
	if block != "" || hits != 0 {
		t.Fatalf("关停窗口应不注入: block=%q hits=%d", block, hits)
	}
}

// 指针切换（版本化重建切了指针）而本进程未重启：客户端仍绑旧索引 → 零候选不注入，
// 也不是失败（与对账器「等重启重绑」同语义）；两臂不再真查。
func TestRecallHybridPointerSwitchNoInject(t *testing.T) {
	ctx := context.Background()
	db, ds, lex, _, _ := newHybridDialogue(t)
	lex.hits = []dialogueLexHit{{RunID: "r1", Passage: "p", Score: 1.0}}
	if err := db.Exec(`UPDATE dialogue_retrieval_pointer
		SET es_index = 'tako_dialogue_new', milvus_collection = 'tako_dialogue_new' WHERE id = 1`).Error; err != nil {
		t.Fatal(err)
	}

	block, hits, err := ds.RecallDialogue(ctx, "5433")
	if err != nil {
		t.Fatalf("绑定错位不是失败: %v", err)
	}
	if block != "" || hits != 0 {
		t.Fatalf("绑定错位应零候选不注入: block=%q hits=%d", block, hits)
	}
	if lex.calls != 0 {
		t.Fatalf("绑定错位不应真查词法臂: %d 次", lex.calls)
	}
}

// hybrid 两臂零命中时对话半边为空（线一记忆召回不受 hybrid 影响——合并断言在
// app_test 的 TestRecallMergedBlock；这里钉对话半边的产出）。
func TestRecallHybridMemoryLineUnchanged(t *testing.T) {
	ctx := context.Background()
	_, ds, _, _, _ := newHybridDialogue(t)

	block, hits, err := ds.RecallDialogue(ctx, "5433 端口")
	if err != nil {
		t.Fatal(err)
	}
	if block != "" || hits != 0 {
		t.Fatalf("两臂零命中时对话半边应为空: block=%q hits=%d", block, hits)
	}
}

// hybrid 召回的项目过滤真源 = scope 的 WorkspaceID（run 起跑时由 runengine 注入 ctx）；
// 预览端点没有 run 上下文 = 空串，只匹配未挂项目的块。scope 读取器由 app 注入，
// 这里打桩同形状返回值。
func TestRecallHybridWorkspaceFromCtx(t *testing.T) {
	ctx := context.Background()
	_, ds, lex, vec, _ := newHybridDialogue(t)
	ds.SetScopeReader(func(context.Context) runengine.DialogueScope {
		return runengine.DialogueScope{Active: true, TenantID: testTenantID, UserID: testUserID, WorkspaceID: "w_proj"}
	})
	vec.hits = []dialogueVecHit{{RunID: "r1", Score: 0.9}}

	if _, _, err := ds.recallDialogueHybrid(ctx, "查询"); err != nil {
		t.Fatal(err)
	}
	if lex.gotWS != "w_proj" {
		t.Fatalf("词法臂 workspace = %q, want w_proj（取 scope WorkspaceID）", lex.gotWS)
	}
	if lex.gotTenant != testTenantID {
		t.Fatalf("词法臂 tenant = %q, want %q（scope 盖掉配置回退）", lex.gotTenant, testTenantID)
	}
}

// ── dev 诊断端点 ─────────────────────────────────────────────────────────────

// 非 hybrid（查询面未挂载）→ 409 119005，字节数固定。
func TestDevDialogueRetrievalQueryOff(t *testing.T) {
	db, ds := openDialogueDB(t)
	ds.ConfigureDialogueRetrieval(true, "unit-embed") // 登记开关在、运行时未挂载（启动失败/关停窗口同形）
	h := newDevDialogueHandlers(t, db, ds, t.TempDir())
	w := dialogueAPICall(t, h, http.MethodPost, "/api/dev/dialogue-retrieval/query",
		`{"query":"5433"}`)
	if w.Code != http.StatusConflict {
		t.Fatalf("status = %d, want 409", w.Code)
	}
	want := `{"code":119005,"message":"当前未启用历史对话混合检索","data":null}`
	if w.Body.String() != want {
		t.Fatalf("119005 字节 = %s\nwant %s", w.Body.String(), want)
	}
}

// query 守卫序（2026-12-03 起 query 空 = 浏览模式，不再是守卫）：JSON 坏 → 111001；
// limit 非法 → 111002；项目不可见 → 404 114001。全部 data:null。
// 空 query 的 200 browse 形状在 TestDevDialogueRetrievalQueryBrowse。
func TestDevDialogueRetrievalQueryGuards(t *testing.T) {
	db, ds, _, _, _ := newHybridDialogue(t)
	h := newDevDialogueHandlers(t, db, ds, t.TempDir())

	t.Run("limit非法_111002", func(t *testing.T) {
		for _, raw := range []string{`{"query":"x","limit":0}`, `{"query":"x","limit":21}`, `{"query":"x","limit":"9"}`} {
			w := dialogueAPICall(t, h, http.MethodPost, "/api/dev/dialogue-retrieval/query", raw)
			if w.Code != http.StatusBadRequest {
				t.Fatalf("%s: status = %d, want 400", raw, w.Code)
			}
			want := `{"code":111002,"message":"limit 必须是 1–20 的整数","data":null}`
			if w.Body.String() != want {
				t.Fatalf("%s 字节 = %s\nwant %s", raw, w.Body.String(), want)
			}
		}
	})

	t.Run("项目不可见_114001", func(t *testing.T) {
		w := dialogueAPICall(t, h, http.MethodPost, "/api/dev/dialogue-retrieval/query",
			`{"query":"x","workspaceId":"ws_missing"}`)
		if w.Code != http.StatusNotFound {
			t.Fatalf("status = %d, want 404", w.Code)
		}
		want := `{"code":114001,"message":"找不到这个项目","data":null}`
		if w.Body.String() != want {
			t.Fatalf("114001 字节 = %s\nwant %s", w.Body.String(), want)
		}
	})

	t.Run("坏JSON_111001", func(t *testing.T) {
		w := dialogueAPICall(t, h, http.MethodPost, "/api/dev/dialogue-retrieval/query",
			`{query`)
		if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), `"code":111001`) {
			t.Fatalf("坏 JSON = %d %s", w.Code, w.Body.String())
		}
	})
}

// hybrid 成功：data 键序 mode → queryMode → binding → lexical → vector → merged
// （结构体字段序即字节序）；queryMode=search；merged 的 rrfScore 与 sources 按 RRF 结果；
// limit 缺省 10、显式 20 贯通到两臂 topK。
func TestDevDialogueRetrievalQueryShape(t *testing.T) {
	ctx := context.Background()
	db, ds, lex, vec, _ := newHybridDialogue(t)

	if err := db.WithContext(ctx).Create(&runengine.Workspace{
		ID: "ws_probe", TenantID: testTenantID, UserID: testUserID,
		Name: "探测", CreatedAt: time.Now(),
	}).Error; err != nil {
		t.Fatal(err)
	}
	workspaceID := "ws_probe"
	if err := db.WithContext(ctx).Create(&runengine.Session{
		ID: "s1", TenantID: testTenantID, UserID: testUserID,
		WorkspaceID: &workspaceID, Kind: "chat",
	}).Error; err != nil {
		t.Fatal(err)
	}
	fin := time.Date(2026, 11, 20, 10, 0, 0, 0, time.UTC)
	lex.hits = []dialogueLexHit{
		{RunID: "r1", SessionID: "s1", Passage: "p1", Score: 2.5, FinishedAt: &fin},
		{RunID: "r2", SessionID: "s2", Passage: "p2", Score: 1.5},
	}
	vec.hits = []dialogueVecHit{{RunID: "r1", Score: 0.9}}
	h := newDevDialogueHandlers(t, db, ds, t.TempDir())

	w := dialogueAPICall(t, h, http.MethodPost, "/api/dev/dialogue-retrieval/query",
		`{"query":"5433","workspaceId":"ws_probe"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d %s", w.Code, w.Body.String())
	}
	want := `{"code":0,"message":"","data":{"mode":"hybrid","queryMode":"search","binding":"ready","lexical":[{"runId":"r1","sessionId":"s1","passage":"p1","score":2.5,"finishedAt":"2026-11-20T10:00:00Z","indexedAt":null},{"runId":"r2","sessionId":"s2","passage":"p2","score":1.5,"finishedAt":null,"indexedAt":null}],"vector":[{"runId":"r1","sessionId":"","passage":"","score":0.9,"finishedAt":null,"indexedAt":null}],"merged":[{"runId":"r1","sessionId":"s1","passage":"p1","rrfScore":` +
		strconv.FormatFloat(2.0/61.0, 'f', -1, 64) +
		`,"sources":["lexical","vector"],"finishedAt":"2026-11-20T10:00:00Z"},{"runId":"r2","sessionId":"s2","passage":"p2","rrfScore":` +
		strconv.FormatFloat(1.0/62.0, 'f', -1, 64) +
		`,"sources":["lexical"],"finishedAt":null}]}}`
	if w.Body.String() != want {
		t.Fatalf("query 形状 = %s\nwant %s", w.Body.String(), want)
	}
	body := w.Body.String()
	idx := []int{
		strings.Index(body, `"mode"`), strings.Index(body, `"queryMode"`),
		strings.Index(body, `"binding"`), strings.Index(body, `"lexical"`),
		strings.Index(body, `"vector"`), strings.Index(body, `"merged"`),
	}
	if idx[0] < 0 || idx[0] > idx[1] || idx[1] > idx[2] || idx[2] > idx[3] || idx[3] > idx[4] || idx[4] > idx[5] {
		t.Fatalf("data 键序错: %v in %s", idx, body)
	}
	if lex.gotTopK != 10 || vec.gotTopK != 10 {
		t.Fatalf("缺省 limit: lex=%d vec=%d", lex.gotTopK, vec.gotTopK)
	}

	w = dialogueAPICall(t, h, http.MethodPost, "/api/dev/dialogue-retrieval/query?scope=project",
		`{"query":"5433","workspaceId":"ws_probe","sessionId":"s1","limit":20}`)
	if lex.gotUser != "" || lex.gotSession != "s1" || !strings.Contains(vec.gotExpr, `session_id == "s1"`) {
		t.Fatalf("项目诊断过滤: user=%q session=%q expr=%s", lex.gotUser, lex.gotSession, vec.gotExpr)
	}
	if w.Code != http.StatusOK {
		t.Fatalf("limit 20 status = %d %s", w.Code, w.Body.String())
	}
	if lex.gotTopK != 20 || vec.gotTopK != 20 {
		t.Fatalf("limit 20 贯通: lex=%d vec=%d", lex.gotTopK, vec.gotTopK)
	}
	if !strings.Contains(w.Body.String(), `"lexical":[{"runId":"r1","sessionId":"s1","passage":"p1","score":2.5,"finishedAt":"2026-11-20T10:00:00Z","indexedAt":null},{"runId":"r2","sessionId":"s2","passage":"p2","score":1.5,"finishedAt":null,"indexedAt":null}]`) ||
		!strings.Contains(w.Body.String(), `"vector":[{"runId":"r1","sessionId":"","passage":"","score":0.9,"finishedAt":null,"indexedAt":null}]`) {
		t.Fatalf("臂内名次序列:\n%s", w.Body.String())
	}
}

// 额外命中解析：同 run 两臂都出现时 sources 两个词都在（词法在前）——这里覆盖
// merged 列表对 sources 的透传（RRF 本体已在纯函数测试钉死）。
func TestDevDialogueRetrievalQuerySources(t *testing.T) {
	ctx := context.Background()
	db, ds, lex, vec, _ := newHybridDialogue(t)

	if err := db.WithContext(ctx).Create(&runengine.Workspace{
		ID: "ws_probe", TenantID: testTenantID, UserID: testUserID,
		Name: "探测", CreatedAt: time.Now(),
	}).Error; err != nil {
		t.Fatal(err)
	}
	lex.hits = []dialogueLexHit{{RunID: "r9", Passage: "p", Score: 1.0}}
	vec.hits = []dialogueVecHit{{RunID: "r9", Score: 0.5}}
	h := newDevDialogueHandlers(t, db, ds, t.TempDir())

	w := dialogueAPICall(t, h, http.MethodPost, "/api/dev/dialogue-retrieval/query",
		`{"query":"x","workspaceId":"ws_probe"}`)
	var envBody struct {
		Code int             `json:"code"`
		Data json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &envBody); err != nil || envBody.Code != 0 {
		t.Fatalf("响应 = %s err=%v", w.Body.String(), err)
	}
	if !strings.Contains(string(envBody.Data), `"sources":["lexical","vector"]`) {
		t.Fatalf("两臂同 run 的 sources:\n%s", envBody.Data)
	}
}

// 空 query = 浏览模式（施工包 §9.1.4）：200、queryMode=browse、两臂从 browse 结果填
// （score 已为 0）、merged 空切片不塌 null；带 sessionId 且不属于项目仍 404 112001；
// 走的是 Browse/BrowseLatest 桩而不是 Search/RRF。
func TestDevDialogueRetrievalQueryBrowse(t *testing.T) {
	ctx := context.Background()
	db, ds, lex, vec, emb := newHybridDialogue(t)

	if err := db.WithContext(ctx).Create(&runengine.Workspace{
		ID: "ws_probe", TenantID: testTenantID, UserID: testUserID,
		Name: "探测", CreatedAt: time.Now(),
	}).Error; err != nil {
		t.Fatal(err)
	}
	workspaceID := "ws_probe"
	if err := db.WithContext(ctx).Create(&runengine.Session{
		ID: "s1", TenantID: testTenantID, UserID: testUserID,
		WorkspaceID: &workspaceID, Kind: "chat",
	}).Error; err != nil {
		t.Fatal(err)
	}
	fin := time.Date(2026, 11, 20, 10, 0, 0, 0, time.UTC)
	lex.browseHits = []dialogueLexHit{
		{RunID: "r1", SessionID: "s1", Passage: "最近原文", Score: 0, FinishedAt: &fin},
	}
	vec.browseHits = []dialogueVecHit{{RunID: "r1", SessionID: "s1", Passage: "最近原文", Score: 0, FinishedAt: &fin}}
	h := newDevDialogueHandlers(t, db, ds, t.TempDir())

	w := dialogueAPICall(t, h, http.MethodPost, "/api/dev/dialogue-retrieval/query?scope=project",
		`{"query":"","workspaceId":"ws_probe","limit":10}`)
	if w.Code != http.StatusOK {
		t.Fatalf("空 query status = %d %s", w.Code, w.Body.String())
	}
	want := `{"code":0,"message":"","data":{"mode":"hybrid","queryMode":"browse","binding":"ready","lexical":[{"runId":"r1","sessionId":"s1","passage":"最近原文","score":0,"finishedAt":"2026-11-20T10:00:00Z","indexedAt":null}],"vector":[{"runId":"r1","sessionId":"s1","passage":"最近原文","score":0,"finishedAt":"2026-11-20T10:00:00Z","indexedAt":null}],"merged":[]}}`
	if w.Body.String() != want {
		t.Fatalf("browse 形状 = %s\nwant %s", w.Body.String(), want)
	}
	// browse 不调 embedding、不 RRF：embedding 桩 0 次、Search 桩 0 次、Fused 空。
	if len(emb.calls) != 0 || lex.calls != 0 || vec.calls != 0 {
		t.Fatalf("browse 不该走 search/embedding: emb=%d lex=%d vec=%d", len(emb.calls), lex.calls, vec.calls)
	}
	if lex.browseCalls != 1 || vec.browseCalls != 1 {
		t.Fatalf("browse 两臂各应查一次: lex=%d vec=%d", lex.browseCalls, vec.browseCalls)
	}
	if lex.gotBrowseTopK != 10 || vec.gotBrowseTopK != 10 {
		t.Fatalf("limit 贯通 browse: lex=%d vec=%d", lex.gotBrowseTopK, vec.gotBrowseTopK)
	}
	if lex.gotBrowseUser != "" || vec.gotBrowseUser != "" {
		t.Fatalf("scope=project 应不限人: lex user=%q vec user=%q", lex.gotBrowseUser, vec.gotBrowseUser)
	}

	// 空 query + 不属于项目的 sessionId：仍是 404 112001（会话校验在 browse 分支之前）。
	w = dialogueAPICall(t, h, http.MethodPost, "/api/dev/dialogue-retrieval/query?scope=project",
		`{"query":"","workspaceId":"ws_probe","sessionId":"s_missing"}`)
	if w.Code != http.StatusNotFound || w.Body.String() != `{"code":112001,"message":"找不到这个会话","data":null}` {
		t.Fatalf("空 query 未知会话 = %d %s", w.Code, w.Body.String())
	}
}

// browse 两臂的绑定检查与召回链同款（施工包 §9.1.3）：指针已切 → 空结果 + Bound=false、
// 两臂不真查、embedding 0 次；ptr=nil 上抛错误。Fused 恒空切片（browse 不 RRF）。
func TestDialogueHybridBrowseArms(t *testing.T) {
	ctx := context.Background()

	t.Run("绑定stale", func(t *testing.T) {
		db, ds, lex, vec, emb := newHybridDialogue(t)
		if err := db.Exec(`UPDATE dialogue_retrieval_pointer
			SET es_index = 'tako_dialogue_new', milvus_collection = 'tako_dialogue_new' WHERE id = 1`).Error; err != nil {
			t.Fatal(err)
		}
		ptr, err := ds.dialoguePointer(ctx)
		if err != nil {
			t.Fatal(err)
		}
		result, err := dialogueHybridBrowseArms(ctx, ds.dialogueHybrid(), ptr, testTenantID, "", "", "", 10)
		if err != nil {
			t.Fatalf("绑定错位不是失败: %v", err)
		}
		if result.Bound || len(result.Lexical) != 0 || len(result.Vector) != 0 || result.Fused == nil || len(result.Fused) != 0 {
			t.Fatalf("stale 应空结果 Bound=false Fused 空切片: %+v", result)
		}
		if lex.browseCalls != 0 || vec.browseCalls != 0 || len(emb.calls) != 0 {
			t.Fatalf("stale 不该真查/调 embedding: lex=%d vec=%d emb=%d", lex.browseCalls, vec.browseCalls, len(emb.calls))
		}
	})

	t.Run("正常透传", func(t *testing.T) {
		_, ds, lex, vec, emb := newHybridDialogue(t)
		lex.browseHits = []dialogueLexHit{{RunID: "r1", Passage: "p", Score: 0}}
		vec.browseHits = []dialogueVecHit{{RunID: "r1", Passage: "p", Score: 0}}
		ptr, err := ds.dialoguePointer(ctx)
		if err != nil {
			t.Fatal(err)
		}
		result, err := dialogueHybridBrowseArms(ctx, ds.dialogueHybrid(), ptr, testTenantID, "u1", "w1", "s1", 5)
		if err != nil {
			t.Fatal(err)
		}
		if !result.Bound || len(result.Lexical) != 1 || len(result.Vector) != 1 {
			t.Fatalf("两臂结果透传: %+v", result)
		}
		if result.Fused == nil || len(result.Fused) != 0 {
			t.Fatalf("browse 不 RRF，Fused 应空切片而非 nil: %#v", result.Fused)
		}
		if len(emb.calls) != 0 {
			t.Fatalf("browse 不调 embedding: %d 次", len(emb.calls))
		}
		if lex.gotBrowseTenant != testTenantID || lex.gotBrowseWS != "w1" || lex.gotBrowseUser != "u1" ||
			lex.gotBrowseSession != "s1" || lex.gotBrowseTopK != 5 {
			t.Fatalf("词法臂 browse 参数: tenant=%q ws=%q user=%q session=%q topK=%d",
				lex.gotBrowseTenant, lex.gotBrowseWS, lex.gotBrowseUser, lex.gotBrowseSession, lex.gotBrowseTopK)
		}
		if vec.gotBrowseSession != "s1" || vec.gotBrowseTopK != 5 {
			t.Fatalf("向量臂 browse 参数: session=%q topK=%d", vec.gotBrowseSession, vec.gotBrowseTopK)
		}
	})

	t.Run("ptr-nil上抛", func(t *testing.T) {
		_, ds, _, _, _ := newHybridDialogue(t)
		if _, err := dialogueHybridBrowseArms(ctx, ds.dialogueHybrid(), nil, testTenantID, "", "", "", 10); err == nil {
			t.Fatal("ptr=nil 应上抛错误")
		}
	})
}

// status 形状：非 hybrid 只回 mode 与 coverage（pointer/lexical/vector 缺席）；
// hybrid 回五段全形状。两台都是全新库（覆盖水位全零）。
func TestDevDialogueRetrievalStatusShape(t *testing.T) {
	t.Run("非hybrid只回mode与coverage", func(t *testing.T) {
		db, ds := openDialogueDB(t)
		h := newDevDialogueHandlers(t, db, ds, t.TempDir())
		w := dialogueAPICall(t, h, http.MethodGet, "/api/dev/dialogue-retrieval/status", "")
		if w.Code != http.StatusOK {
			t.Fatalf("status = %d %s", w.Code, w.Body.String())
		}
		want := `{"code":0,"message":"","data":{"mode":"pg_search","coverage":{"pending":0,"running":0,"retry":0,"failed":0,"oldestPendingAt":null,"consumerLag":0}}}`
		if w.Body.String() != want {
			t.Fatalf("pg_search status = %s\nwant %s", w.Body.String(), want)
		}
	})

	t.Run("hybrid五段全形状", func(t *testing.T) {
		db, ds, _, _, _ := newHybridDialogue(t)
		h := newDevDialogueHandlers(t, db, ds, t.TempDir())
		w := dialogueAPICall(t, h, http.MethodGet, "/api/dev/dialogue-retrieval/status", "")
		if w.Code != http.StatusOK {
			t.Fatalf("status = %d %s", w.Code, w.Body.String())
		}
		want := `{"code":0,"message":"","data":{"mode":"hybrid",` +
			`"pointer":{"indexVersion":1,"esIndex":"tako_dialogue_unit","milvusCollection":"tako_dialogue_unit"},` +
			`"lexical":{"kind":"elasticsearch","index":"tako_dialogue_unit","healthy":true},` +
			`"vector":{"kind":"milvus","collection":"tako_dialogue_unit","healthy":true,"embeddingModel":"unit-embed","dimensions":4},` +
			`"coverage":{"pending":0,"running":0,"retry":0,"failed":0,"oldestPendingAt":null,"consumerLag":0}}}`
		if w.Body.String() != want {
			t.Fatalf("hybrid status = %s\nwant %s", w.Body.String(), want)
		}
	})
}

// status 的 consumerLag = 两臂之和；任一臂查不动 → -1（「未知」），不虚构 0。
func TestDialogueStatusLag(t *testing.T) {
	ctx := context.Background()
	esQ, vecQ := newFakeDialogueQueue(), newFakeDialogueQueue()
	rt := &dialogueHybridRuntime{esQ: esQ, vecQ: vecQ}
	if got := dialogueStatusLag(ctx, rt); got != 0 {
		t.Fatalf("零积压 lag = %d, want 0", got)
	}
	esQ.lagOverride = 3
	vecQ.lagOverride = 4
	if got := dialogueStatusLag(ctx, rt); got != 7 {
		t.Fatalf("两臂之和 = %d, want 7", got)
	}
	vecQ.lagErr = errors.New("lag 查询失败")
	if got := dialogueStatusLag(ctx, rt); got != -1 {
		t.Fatalf("任一臂失败 lag = %d, want -1", got)
	}
	if got := dialogueStatusLag(ctx, nil); got != 0 {
		t.Fatalf("非 hybrid（nil 运行时）lag = %d, want 0", got)
	}
}

func TestSearchDialogueChunksProjectScopeAndEscaping(t *testing.T) {
	ctx := context.Background()
	db, ds := openDialogueDB(t)
	for _, row := range []struct {
		runID, sessionID, wsID, passage string
	}{
		{"r_percent", "s1", "w1", "进度 100% 与 a_b"},
		{"r_plain", "s2", "w1", "进度 1000 与 axb"},
		{"r_other", "s3", "w2", "进度 100% 与 a_b"},
	} {
		if err := db.WithContext(ctx).Exec(`INSERT INTO runs (id, session_id, status, workspace_id, lease_epoch, lease_until, created_at) VALUES (?, ?, 'complete', ?, 1, now(), now())`, row.runID, row.sessionID, row.wsID).Error; err != nil {
			t.Fatal(err)
		}
		if err := db.WithContext(ctx).Exec(`INSERT INTO dialogue_chunks (run_id, session_id, tenant_id, user_id, workspace, passage, runes, truncated, indexed_at) VALUES (?, ?, 't_test', 'u_test', '/not-a-project-id', ?, 1, false, now())`, row.runID, row.sessionID, row.passage).Error; err != nil {
			t.Fatal(err)
		}
	}
	rows, total, err := ds.SearchDialogueChunks(ctx, "t_test", "w1", "", "100%", 10, 0)
	if err != nil {
		t.Fatal(err)
	}
	if total != 1 || len(rows) != 1 || rows[0].RunID != "r_percent" {
		t.Fatalf("百分号查询 = %+v total=%d", rows, total)
	}
	rows, total, err = ds.SearchDialogueChunks(ctx, "t_test", "w1", "", "a_b", 10, 0)
	if err != nil {
		t.Fatal(err)
	}
	if total != 1 || len(rows) != 1 || rows[0].RunID != "r_percent" {
		t.Fatalf("下划线查询 = %+v total=%d", rows, total)
	}
	rows, total, err = ds.SearchDialogueChunks(ctx, "t_test", "w1", "s2", "", 10, 0)
	if err != nil {
		t.Fatal(err)
	}
	if total != 1 || len(rows) != 1 || rows[0].RunID != "r_plain" {
		t.Fatalf("会话查询 = %+v total=%d", rows, total)
	}
}

func TestSearchDialogueChunksEmptyQueryPagination(t *testing.T) {
	ctx := context.Background()
	db, ds := openDialogueDB(t)
	for _, row := range []struct {
		runID    string
		finished time.Time
	}{
		{"r_old", time.Date(2026, 11, 1, 10, 0, 0, 0, time.UTC)},
		{"r_new", time.Date(2026, 11, 3, 10, 0, 0, 0, time.UTC)},
		{"r_mid", time.Date(2026, 11, 2, 10, 0, 0, 0, time.UTC)},
	} {
		if err := db.WithContext(ctx).Exec(`INSERT INTO runs (id, session_id, status, workspace_id, lease_epoch, lease_until, created_at, finished_at) VALUES (?, 's1', 'complete', 'w1', 1, now(), ?, ?)`, row.runID, row.finished, row.finished).Error; err != nil {
			t.Fatal(err)
		}
		if err := db.WithContext(ctx).Exec(`INSERT INTO dialogue_chunks (run_id, session_id, tenant_id, user_id, workspace, passage, runes, truncated, indexed_at) VALUES (?, 's1', 't_test', '', '/not-a-project-id', ?, 1, false, now())`, row.runID, row.runID).Error; err != nil {
			t.Fatal(err)
		}
	}
	rows, total, err := ds.SearchDialogueChunks(ctx, "t_test", "w1", "", "", 2, 0)
	if err != nil {
		t.Fatal(err)
	}
	if total != 3 || len(rows) != 2 || rows[0].RunID != "r_new" || rows[1].RunID != "r_mid" {
		t.Fatalf("第一页 = %+v total=%d", rows, total)
	}
	rows, total, err = ds.SearchDialogueChunks(ctx, "t_test", "w1", "", "", 2, 2)
	if err != nil {
		t.Fatal(err)
	}
	if total != 3 || len(rows) != 1 || rows[0].RunID != "r_old" {
		t.Fatalf("第二页 = %+v total=%d", rows, total)
	}
	rows, total, err = ds.SearchDialogueChunks(ctx, "t_test", "w1", "", "", 2, 4)
	if err != nil {
		t.Fatal(err)
	}
	if total != 3 || len(rows) != 0 {
		t.Fatalf("越界页 = %+v total=%d", rows, total)
	}
}

func TestDevDialogueRetrievalProjectAndChunks(t *testing.T) {
	ctx := context.Background()
	db, ds := openDialogueDB(t)
	wsID := "ws_probe"
	if err := db.WithContext(ctx).Create(&runengine.Workspace{ID: wsID, TenantID: testTenantID, UserID: testUserID, Name: "探测", CreatedAt: time.Now()}).Error; err != nil {
		t.Fatal(err)
	}
	otherUser := "u_other"
	if err := db.WithContext(ctx).Create(&runengine.Session{ID: "s_other", TenantID: testTenantID, UserID: otherUser, Visibility: "private", WorkspaceID: &wsID, Kind: "chat"}).Error; err != nil {
		t.Fatal(err)
	}
	h := newDevDialogueHandlers(t, db, ds, t.TempDir())
	w := dialogueAPICall(t, h, http.MethodGet, "/api/dev/dialogue-retrieval/project?workspaceId="+wsID, "")
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"layoutReady":false`) || !strings.Contains(w.Body.String(), `"needsMigration":false`) {
		t.Fatalf("项目端点 = %d %s", w.Code, w.Body.String())
	}
	w = dialogueAPICall(t, h, http.MethodGet, "/api/dev/dialogue-retrieval/chunks?workspaceId="+wsID+"&sessionId=s_other", "")
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"items":[]`) {
		t.Fatalf("chunks 端点 = %d %s", w.Code, w.Body.String())
	}
	w = dialogueAPICall(t, h, http.MethodGet, "/api/dev/dialogue-retrieval/chunks?workspaceId="+wsID+"&sessionId=s_missing", "")
	if w.Code != http.StatusNotFound || !strings.Contains(w.Body.String(), `"code":112001`) {
		t.Fatalf("未知会话 = %d %s", w.Code, w.Body.String())
	}
	w = dialogueAPICall(t, h, http.MethodGet, "/api/dev/dialogue-retrieval/chunks?workspaceId="+wsID+"&offset=-1", "")
	if w.Code != http.StatusBadRequest || w.Body.String() != `{"code":111002,"message":"offset 必须是非负整数","data":null}` {
		t.Fatalf("非法 offset = %d %s", w.Code, w.Body.String())
	}
	w = dialogueAPICall(t, h, http.MethodGet, "/api/dev/dialogue-retrieval/project?workspaceId=ws_missing", "")
	if w.Code != http.StatusNotFound || !strings.Contains(w.Body.String(), `"code":114001`) {
		t.Fatalf("未知项目 = %d %s", w.Code, w.Body.String())
	}
}