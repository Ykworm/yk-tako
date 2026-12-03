package dialogue

import (
	"encoding/json"
	"errors"
	"testing"

	"yk-tako-eino/internal/httpapi"
	"yk-tako-eino/internal/runengine"
)

func mustDialogueJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestContractDialogueStatusBytes(t *testing.T) {
	data := dialogueStatusData{
		Mode: DialogueModeHybrid,
		Pointer: &dialogueStatusPointer{
			IndexVersion: 1, EsIndex: "tako_dialogue_eval_20261120165322", MilvusCollection: "tako_dialogue_eval_20261120165322",
		},
		Lexical:  &dialogueStatusLexical{Kind: "elasticsearch", Index: "tako_dialogue_eval_20261120165322", Healthy: true},
		Vector:   &dialogueStatusVector{Kind: "milvus", Collection: "tako_dialogue_eval_20261120165322", Healthy: true, EmbeddingModel: "qwen3.7-text-embedding", Dimensions: 1024},
		Coverage: dialogueStatusCoverage{OldestPendingAt: nil},
	}
	got := mustDialogueJSON(t, httpapi.Envelope{Code: runengine.CodeOK, Message: "", Data: data})
	const wantHybrid = `{"code":0,"message":"","data":{"mode":"hybrid","pointer":{"indexVersion":1,"esIndex":"tako_dialogue_eval_20261120165322","milvusCollection":"tako_dialogue_eval_20261120165322"},"lexical":{"kind":"elasticsearch","index":"tako_dialogue_eval_20261120165322","healthy":true},"vector":{"kind":"milvus","collection":"tako_dialogue_eval_20261120165322","healthy":true,"embeddingModel":"qwen3.7-text-embedding","dimensions":1024},"coverage":{"pending":0,"running":0,"retry":0,"failed":0,"oldestPendingAt":null,"consumerLag":0}}}`
	if got != wantHybrid {
		t.Fatalf("status hybrid = %s\nwant %s", got, wantHybrid)
	}
	data = dialogueStatusData{Mode: DialogueModePGSearch}
	got = mustDialogueJSON(t, httpapi.Envelope{Code: runengine.CodeOK, Message: "", Data: data})
	const wantPG = `{"code":0,"message":"","data":{"mode":"pg_search","coverage":{"pending":0,"running":0,"retry":0,"failed":0,"oldestPendingAt":null,"consumerLag":0}}}`
	if got != wantPG {
		t.Fatalf("status pg_search = %s\nwant %s", got, wantPG)
	}
}

func TestContractDialogueQueryBytes(t *testing.T) {
	data := dialogueQueryData{
		Mode: DialogueModeHybrid, QueryMode: DialogueQueryModeSearch, Binding: "ready",
		Lexical: []dialogueQueryArmItem{},
		Vector:  []dialogueQueryArmItem{},
		Merged:  []dialogueQueryMergedItem{},
	}
	got := mustDialogueJSON(t, httpapi.Envelope{Code: runengine.CodeOK, Message: "", Data: data})
	const wantEmpty = `{"code":0,"message":"","data":{"mode":"hybrid","queryMode":"search","binding":"ready","lexical":[],"vector":[],"merged":[]}}`
	if got != wantEmpty {
		t.Fatalf("query empty = %s\nwant %s", got, wantEmpty)
	}
	// 浏览形状（2026-12-03 起 query 空 = browse）：键序 mode→queryMode→binding→…，与 search 同构。
	data.QueryMode = DialogueQueryModeBrowse
	got = mustDialogueJSON(t, httpapi.Envelope{Code: runengine.CodeOK, Message: "", Data: data})
	const wantBrowse = `{"code":0,"message":"","data":{"mode":"hybrid","queryMode":"browse","binding":"ready","lexical":[],"vector":[],"merged":[]}}`
	if got != wantBrowse {
		t.Fatalf("query browse = %s\nwant %s", got, wantBrowse)
	}
	for _, g := range []struct {
		code    int
		message string
		want    string
	}{
		{CodeDialogueRetrievalOff, ErrDialogueRetrievalOff.Error(), `{"code":119005,"message":"当前未启用历史对话混合检索","data":null}`},
		{runengine.CodeBadJSON, "请求格式不对", `{"code":111001,"message":"请求格式不对","data":null}`},
		// 2026-12-03 起 query 空 = 浏览不再 400；111002 只剩 limit 非法这一种。
		{runengine.CodeBadInput, "limit 必须是 1–20 的整数", `{"code":111002,"message":"limit 必须是 1–20 的整数","data":null}`},
	} {
		got = mustDialogueJSON(t, httpapi.Envelope{Code: g.code, Message: g.message, Data: nil})
		if got != g.want {
			t.Fatalf("guard %d = %s\nwant %s", g.code, got, g.want)
		}
	}
	for _, a := range []struct {
		code int
		err  error
		want string
	}{
		{CodeDialogueLexicalUnavailable, ErrDialogueLexicalUnavailable, `{"code":119001,"message":"历史对话词法索引不可用","data":null}`},
		{CodeDialogueVectorUnavailable, ErrDialogueVectorUnavailable, `{"code":119002,"message":"历史对话向量索引不可用","data":null}`},
		{CodeDialogueEmbeddingUnavailable, ErrDialogueEmbeddingUnavailable, `{"code":119003,"message":"历史对话向量生成服务不可用","data":null}`},
		{CodeDialogueDimensionMismatch, ErrDialogueDimensionMismatch, `{"code":119004,"message":"向量模型或维度已变化，请重建对话索引","data":null}`},
	} {
		got = mustDialogueJSON(t, httpapi.Envelope{Code: a.code, Message: a.err.Error(), Data: nil})
		if got != a.want {
			t.Fatalf("arm %d = %s\nwant %s", a.code, got, a.want)
		}
	}
	_ = errors.New
}