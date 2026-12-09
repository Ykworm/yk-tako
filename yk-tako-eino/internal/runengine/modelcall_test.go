package runengine

// 本文件：模型调用日志（doc/109 第一包 M7）的宿主侧测试。
//
// 覆盖三件事：
//
//	① run 的每一次模型调用留一行（字段逐个对）；
//	② 记忆抽取那一路留一行（级别与指纹在包的时候给）；
//	③ 写失败**不影响调用方**（落库口返回错误时，模型调用照样成功）。

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/Ykworm/yk-tako-mem/calllog"
	"github.com/cloudwego/eino/components/model"
	"github.com/cloudwego/eino/schema"
	"gorm.io/gorm"
)

func init() {
	// 生产是 app 在 init 里指过来的（internal/app/calllog.go）。这里同样指一下，
	// 让引擎的迁移把模型调用日志那张表建出来（PG 与 durable 两种形态）。
	ApplyCallLogSchema = func(db *gorm.DB) error { return calllog.Migrate(db, "public") }
	ApplyDurableCallLogSchema = func(db *gorm.DB) error { return calllog.Migrate(db, "") }
}

// callChat 是模型替身：回一条带用量的消息。
type callChat struct {
	msg *schema.Message
	err error
}

func (c callChat) Generate(context.Context, []*schema.Message, ...model.Option) (*schema.Message, error) {
	if c.err != nil {
		return nil, c.err
	}
	return c.msg, nil
}

func (c callChat) Stream(context.Context, []*schema.Message, ...model.Option) (*schema.StreamReader[*schema.Message], error) {
	return nil, errors.New("这个替身不发流")
}

// sinkRecorder 记下交给落库口的每一行。
type sinkRecorder struct {
	mu    sync.Mutex
	recs  []calllog.Record
	fail  error
	calls int
}

func (s *sinkRecorder) sink(ctx context.Context, rec calllog.Record) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls++
	if s.fail != nil {
		return s.fail
	}
	s.recs = append(s.recs, rec)
	return nil
}

func (s *sinkRecorder) all() []calllog.Record {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]calllog.Record{}, s.recs...)
}

// withCallSink 把落库口指过去，测试结束还原。
func withCallSink(t *testing.T, rec *sinkRecorder) {
	t.Helper()
	old := ModelCallSink
	ModelCallSink = rec.sink
	t.Cleanup(func() { ModelCallSink = old })
}

func TestRunModelCallRecorded(t *testing.T) {
	rec := &sinkRecorder{}
	withCallSink(t, rec)

	msg := schema.AssistantMessage("答", nil)
	msg.ResponseMeta = &schema.ResponseMeta{Usage: &schema.TokenUsage{PromptTokens: 120, CompletionTokens: 30}}
	meta := agentCallMeta()
	meta.Level = calllog.LevelUser
	meta.KeyFP = "fp-user-1234"
	m := wrapChatModel(callChat{msg: msg}, "deepseek/deepseek-chat", meta)

	ctx := withPrincipal(context.Background(), principal{TenantID: "t1", UserID: "u1"})
	ctx = withNoteBox(ctx, newNoteBox("s1", "r1", 3))
	if _, err := m.Generate(ctx, []*schema.Message{{Role: schema.User, Content: "hi"}}); err != nil {
		t.Fatal(err)
	}

	all := rec.all()
	if len(all) != 1 {
		t.Fatalf("记了 %d 行, want 1", len(all))
	}
	got := all[0]
	if got.Purpose != calllog.PurposeAgent || got.Origin != calllog.OriginRun {
		t.Fatalf("用途/来源 = %q/%q", got.Purpose, got.Origin)
	}
	if got.Level != calllog.LevelUser || got.KeyFP != "fp-user-1234" {
		t.Fatalf("级别/指纹 = %q/%q", got.Level, got.KeyFP)
	}
	if got.TenantID != "t1" || got.UserID != "u1" {
		t.Fatalf("租户/用户 = %q/%q", got.TenantID, got.UserID)
	}
	if got.RunID != "r1" {
		t.Fatalf("run id = %q, want r1", got.RunID)
	}
	if got.Ref != "deepseek/deepseek-chat" {
		t.Fatalf("引用 = %q", got.Ref)
	}
	if got.PromptTokens != 120 || got.CompletionTokens != 30 || got.TotalTokens != 150 {
		t.Fatalf("token = %d/%d/%d", got.PromptTokens, got.CompletionTokens, got.TotalTokens)
	}
	if !got.OK || got.ErrCode != "" {
		t.Fatalf("成败 = %v / %q", got.OK, got.ErrCode)
	}
	if got.DurationMS < 0 {
		t.Fatalf("耗时 = %d", got.DurationMS)
	}
}

func TestRunModelCallFailureRecorded(t *testing.T) {
	rec := &sinkRecorder{}
	withCallSink(t, rec)

	meta := agentCallMeta()
	meta.Level = calllog.LevelOrg
	m := wrapChatModel(callChat{err: errors.New("boom, status code: 401 Unauthorized")}, "deepseek/deepseek-chat", meta)

	ctx := withPrincipal(context.Background(), principal{TenantID: "t1", UserID: "u1"})
	if _, err := m.Generate(ctx, []*schema.Message{{Role: schema.User, Content: "hi"}}); err == nil {
		t.Fatal("期望报错")
	}
	all := rec.all()
	if len(all) != 1 {
		t.Fatalf("记了 %d 行, want 1", len(all))
	}
	got := all[0]
	if got.OK {
		t.Fatal("失败那行却记成成功")
	}
	if got.ErrCode != "http_401" {
		t.Fatalf("失败原因 = %q, want http_401", got.ErrCode)
	}
	if got.TotalTokens != 0 {
		t.Fatalf("失败那行的 token = %d, want 0", got.TotalTokens)
	}
}

func TestModelCallSinkFailureDoesNotBreakCall(t *testing.T) {
	rec := &sinkRecorder{fail: errors.New("表不存在")}
	withCallSink(t, rec)

	msg := schema.AssistantMessage("答", nil)
	m := wrapChatModel(callChat{msg: msg}, "deepseek/deepseek-chat", agentCallMeta())
	ctx := withPrincipal(context.Background(), principal{TenantID: "t1", UserID: "u1"})
	out, err := m.Generate(ctx, []*schema.Message{{Role: schema.User, Content: "hi"}})
	if err != nil {
		t.Fatalf("落库失败不该让模型调用失败：%v", err)
	}
	if out == nil || out.Content != "答" {
		t.Fatalf("模型回复 = %+v", out)
	}
	if rec.calls != 1 {
		t.Fatalf("落库口被调了 %d 次, want 1", rec.calls)
	}
}

func TestExtractModelCallRecorded(t *testing.T) {
	rec := &sinkRecorder{}
	withCallSink(t, rec)

	// 抽取那一路：建客户端的那一处（planMemoryModel → buildPlan）把级别与指纹交给包装器。
	msg := schema.AssistantMessage("抽出来的", nil)
	msg.ResponseMeta = &schema.ResponseMeta{Usage: &schema.TokenUsage{PromptTokens: 7, CompletionTokens: 3}}
	src := &extractSource{chat: callChat{msg: msg}, keyFP: "fp-extract"}
	models := NewTenantModels(src, []string{"TAKO_MODEL=deepseek/deepseek-chat"}, "deepseek/deepseek-chat")
	meta := extractCallMeta()
	meta.Level = calllog.LevelUser
	meta.KeyFP = "fp-extract"
	meta.TenantID = "t1"
	meta.UserID = "u1"
	plan := modelPlan{
		Ref:      "deepseek/deepseek-chat",
		Env:      []string{"DEEPSEEK_API_KEY=org-key"},
		CacheKey: "t1\x00deepseek/deepseek-chat\x00v1",
		Call:     meta,
	}
	built, _, err := models.buildPlan(context.Background(), plan)
	if err != nil {
		t.Fatal(err)
	}
	if built.Chat == nil {
		t.Fatal("没建出客户端")
	}
	// 抽取那一路的调用**没有** ctx 里的 principal：身份从包里那一份来。
	if _, err := built.Chat.Generate(context.Background(), []*schema.Message{{Role: schema.User, Content: "抽"}}); err != nil {
		t.Fatal(err)
	}
	all := rec.all()
	if len(all) != 1 {
		t.Fatalf("记了 %d 行, want 1", len(all))
	}
	got := all[0]
	if got.Purpose != calllog.PurposeMemoryExtract {
		t.Fatalf("用途 = %q, want %q", got.Purpose, calllog.PurposeMemoryExtract)
	}
	if got.Origin != calllog.OriginMemoryJob {
		t.Fatalf("来源 = %q, want %q", got.Origin, calllog.OriginMemoryJob)
	}
	if got.Level != calllog.LevelUser {
		t.Fatalf("级别 = %q, want %q", got.Level, calllog.LevelUser)
	}
	if got.KeyFP != "fp-extract" {
		t.Fatalf("指纹 = %q, want fp-extract", got.KeyFP)
	}
	if got.TenantID != "t1" || got.UserID != "u1" {
		t.Fatalf("租户/用户 = %q/%q", got.TenantID, got.UserID)
	}
	if got.PromptTokens != 7 || got.CompletionTokens != 3 || got.TotalTokens != 10 {
		t.Fatalf("token = %d/%d/%d", got.PromptTokens, got.CompletionTokens, got.TotalTokens)
	}
	if !got.OK {
		t.Fatalf("成败 = %v", got.OK)
	}
}

// extractSource 是模型源替身：给一个能说话的客户端与一把密钥的指纹。
type extractSource struct {
	chat  model.BaseChatModel
	keyFP string
}

func (s *extractSource) Build(ctx context.Context, cacheKey, ref string, env []string, reasoningLevel, catalogRef string) (TenantBuilt, error) {
	return TenantBuilt{Chat: s.chat, Ref: ref, Provider: "deepseek", ModelID: "deepseek-chat", KeyFP: s.keyFP, ReasoningLevel: reasoningLevel}, nil
}

// TestExtractPlanCarriesLevelAndFingerprint 钉住抽取那一路的元数据：
// 级别与指纹在**建客户端的那一处**就填好了。
func TestExtractPlanCarriesLevelAndFingerprint(t *testing.T) {
	meta := extractCallMeta()
	meta.Level = calllog.LevelOrg
	meta.KeyFP = "fp-org"
	meta.TenantID = "t1"
	meta.UserID = "u1"
	plan := modelPlan{Ref: "deepseek/deepseek-chat", Call: meta}
	if plan.Call.Purpose != calllog.PurposeMemoryExtract {
		t.Fatalf("抽取那行的用途 = %q", plan.Call.Purpose)
	}
	if plan.Call.Origin != calllog.OriginMemoryJob {
		t.Fatalf("抽取那行的来源 = %q", plan.Call.Origin)
	}
	if plan.Call.Level != calllog.LevelOrg || plan.Call.KeyFP != "fp-org" {
		t.Fatalf("抽取那行的级别/指纹 = %q/%q", plan.Call.Level, plan.Call.KeyFP)
	}
}

func TestModelErrCodeClassification(t *testing.T) {
	cases := []struct {
		err  error
		want string
	}{
		{nil, ""},
		{errors.New("error, status code: 401, status: 401 Unauthorized"), "http_401"},
		{errors.New("status 429 too many requests"), "http_429"},
		{errors.New(`{"error":{"code":"invalid_api_key"}}`), "vendor_invalid_api_key"},
		{context.Canceled, "canceled"},
		{context.DeadlineExceeded, "timeout"},
		{errors.New("连接被重置"), ""},
	}
	for _, c := range cases {
		if got := modelErrCode(c.err); got != c.want {
			t.Fatalf("modelErrCode(%v) = %q, want %q", c.err, got, c.want)
		}
	}
}

func TestModelErrTextMasksSecret(t *testing.T) {
	key := "sk-live-abcdef0123456789"
	// 归不出短词时落的是原文片段：密钥必须被换成 ••••。
	got := modelErrText(errors.New("invalid api key: "+key), []string{key})
	if strings.Contains(got, key) {
		t.Fatalf("落库那一列还有密钥明文：%q", got)
	}
	if !strings.Contains(got, calllog.MaskedSecret) {
		t.Fatalf("落库那一列没有打码：%q", got)
	}
	if n := len([]rune(got)); n > calllog.MaxErrCodeLen {
		t.Fatalf("落库那一列 %d 个字符, want <= %d", n, calllog.MaxErrCodeLen)
	}
}

func TestApiKeyValuesOnlyPicksKeys(t *testing.T) {
	got := apiKeyValues([]string{
		"TAKO_MODEL=deepseek/deepseek-chat",
		"DEEPSEEK_API_KEY=org-key",
		"OTHER_API_KEY=other-key",
		"DEEPSEEK_BASE_URL=https://gw.example.com",
	})
	if len(got) != 2 || got[0] != "org-key" || got[1] != "other-key" {
		t.Fatalf("取出来的密钥 = %v", got)
	}
}

func TestModelCallMetaDefaultPurposes(t *testing.T) {
	if agentCallMeta().Purpose != calllog.PurposeAgent || agentCallMeta().Origin != calllog.OriginRun {
		t.Fatal("run 那一行的用途/来源不对")
	}
	if extractCallMeta().Purpose != calllog.PurposeMemoryExtract || extractCallMeta().Origin != calllog.OriginMemoryJob {
		t.Fatal("抽取那一行的用途/来源不对")
	}
}

// TestDurableHasModelCallLogsTable 钉住 durable 形态（-durable 那份 SQLite）也有这张表。
//
// 向量臂与 Redpanda 不在 durable 形态里，**调用日志要**（施工包 §8）。
func TestDurableHasModelCallLogsTable(t *testing.T) {
	dir := t.TempDir()
	state := filepath.Join(dir, "state", "tako.db")
	ws := filepath.Join(dir, "workspace")
	s := openDurableForTest(t, state, ws)
	var n int64
	if err := s.Postgres().Raw(
		`SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name = 'model_call_logs'`).Scan(&n).Error; err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatal("durable 的 SQLite 里没有 model_call_logs 这张表")
	}
}
