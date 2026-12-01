package runengine

// 施工包 10.2：预览与注入共用同一 RecallComposer。

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

func TestRecallPreviewAndInjectShareComposer(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t, testLease, testTTL)
	s.ConfigureMemory(MemoryConfig{
		TenantID: "default", Workspace: "/tmp/ws-test",
		Extract: true, Recall: true, RAG: true, Mode: MemoryModePipeline,
	})

	const memBlock = "<memory-context>\n- 固定记忆\n</memory-context>"
	const dlgBlock = "<dialogue-context>\n- 固定对话\n</dialogue-context>"

	var memCalls, dlgCalls int
	comp := NewRecallComposer()
	comp.SetMemoryQuery(func(context.Context, string) (string, int, error) {
		memCalls++
		return memBlock, 1, nil
	})
	comp.SetDialogueQuery(func(context.Context, string) (string, int, error) {
		dlgCalls++
		return dlgBlock, 1, nil
	})
	s.SetRecallComposer(comp)

	wantBlock := memBlock + "\n\n" + dlgBlock
	res, err := s.Recall(ctx, "固定查询")
	if err != nil {
		t.Fatal(err)
	}
	if res.Block != wantBlock || res.MemoryHits != 1 || res.DialogueHits != 1 {
		t.Fatalf("Store.Recall = %+v, want block 两段", res)
	}

	// HTTP 预览走同一 Store.Recall。
	gin.SetMode(gin.TestMode)
	srv := &Server{store: s}
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodGet, "/api/memory/recall?q=固定查询", nil)
	c.Set("tako.principal", principal{TenantID: testOwner.TenantID, UserID: testOwner.UserID, Role: "owner"})
	srv.getMemoryRecall(c)
	if w.Code != http.StatusOK {
		t.Fatalf("预览 HTTP = %d %s", w.Code, w.Body.String())
	}
	var env struct {
		Code int `json:"code"`
		Data struct {
			Block        string `json:"block"`
			DialogueHits int    `json:"dialogueHits"`
		} `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil {
		t.Fatal(err)
	}
	if env.Code != 0 || env.Data.Block != wantBlock || env.Data.DialogueHits != 1 {
		t.Fatalf("预览信封 = %+v", env)
	}
	if !strings.HasPrefix(env.Data.Block, "<memory-context>") || !strings.Contains(env.Data.Block, "<dialogue-context>") {
		t.Fatalf("预览块顺序/内容不对:\n%s", env.Data.Block)
	}

	// Worker 注入路径。
	wk := &Worker{store: s}
	sid, rid := SessionID("s_rc"), RunID("r_rc")
	block := wk.recallBlock(ctx, sid, rid, "固定查询")
	if block != wantBlock {
		t.Fatalf("recallBlock = %q, want %q", block, wantBlock)
	}
	history := []ModelMessage{{RunID: rid, Seq: 1, Role: "user", Text: "固定查询"}}
	got := wk.recallIntoCurrentInput(ctx, sid, rid, history)
	wantUser := "固定查询\n\n" + wantBlock
	if len(got) != 1 || got[0].Text != wantUser {
		t.Fatalf("recallIntoCurrentInput = %q, want %q", got[0].Text, wantUser)
	}

	if memCalls < 2 || dlgCalls < 2 {
		t.Fatalf("调用次数过少: mem=%d dlg=%d（Recall+recallBlock 各应触达两半）", memCalls, dlgCalls)
	}

	// 查询失败：注入空串；预览 500/111901。
	memCalls, dlgCalls = 0, 0
	boom := errors.New("查询失败")
	comp2 := NewRecallComposer()
	comp2.SetMemoryQuery(func(context.Context, string) (string, int, error) {
		memCalls++
		return "", 0, boom
	})
	comp2.SetDialogueQuery(func(context.Context, string) (string, int, error) {
		dlgCalls++
		return dlgBlock, 1, nil
	})
	s.SetRecallComposer(comp2)

	if block := wk.recallBlock(ctx, sid, rid, "x"); block != "" {
		t.Fatalf("失败时应空块, got %q", block)
	}
	w2 := httptest.NewRecorder()
	c2, _ := gin.CreateTestContext(w2)
	c2.Request = httptest.NewRequest(http.MethodGet, "/api/memory/recall?q=x", nil)
	c2.Set("tako.principal", principal{TenantID: testOwner.TenantID, UserID: testOwner.UserID, Role: "owner"})
	srv.getMemoryRecall(c2)
	if w2.Code != http.StatusInternalServerError {
		t.Fatalf("预览失败 HTTP = %d, want 500", w2.Code)
	}
	var envErr struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	}
	if err := json.Unmarshal(w2.Body.Bytes(), &envErr); err != nil {
		t.Fatal(err)
	}
	if envErr.Code != codeInternal {
		t.Fatalf("预览 code = %d, want %d", envErr.Code, codeInternal)
	}
	if memCalls != 2 {
		t.Fatalf("失败路径 mem 调用 = %d, want 2（recallBlock + 预览各一次）", memCalls)
	}
}