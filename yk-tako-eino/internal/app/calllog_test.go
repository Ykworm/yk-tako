package app_test

// 模型调用日志（doc/109 M7）在组合根这一侧的测试：
//
//	① 落库口把一行写进 model_call_logs（字段逐个对）；
//	② 写失败（表不存在）**不影响调用方**——模型调用照样成功。

import (
	"context"
	"errors"
	"testing"

	"github.com/Ykworm/yk-tako-mem/calllog"
	"github.com/cloudwego/eino/components/model"
	"github.com/cloudwego/eino/schema"

	"yk-tako-eino/internal/app"
	"yk-tako-eino/internal/runengine"
)

// chatStub 是模型替身：回一句固定的话。
type chatStub struct{}

func (chatStub) Generate(context.Context, []*schema.Message, ...model.Option) (*schema.Message, error) {
	return schema.AssistantMessage("答", nil), nil
}

func (chatStub) Stream(context.Context, []*schema.Message, ...model.Option) (*schema.StreamReader[*schema.Message], error) {
	return nil, errors.New("这个替身不发流")
}

func TestCallLogSinkWritesRow(t *testing.T) {
	store, dsn := openAppStore(t)
	rt := app.ComposeCallLog(store, false)
	if rt == nil {
		t.Fatal("模型调用日志没装配上")
	}
	rec := calllog.Record{
		TenantID:         "t1",
		UserID:           "u1",
		Purpose:          calllog.PurposeAgent,
		Origin:           calllog.OriginRun,
		Ref:              "deepseek/deepseek-chat",
		KeyFP:            "fp-1234",
		Level:            calllog.LevelUser,
		RunID:            "r1",
		PromptTokens:     11,
		CompletionTokens: 7,
		DurationMS:       321,
		OK:               true,
	}
	if err := rt.Sink(context.Background(), rec); err != nil {
		t.Fatal(err)
	}
	db := openVerifyDB(t, dsn)
	// doc/109 后 model_call_logs 在 tm schema（组合根 memorySchema）：核对查询要跟产品写同一张表。
	var rows []calllog.Record
	if err := db.Table("tm.model_call_logs").Where("tenant_id = ? AND run_id = ?", "t1", "r1").Find(&rows).Error; err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 {
		t.Fatalf("表里 %d 行, want 1", len(rows))
	}
	got := rows[0]
	if got.Purpose != calllog.PurposeAgent || got.Origin != calllog.OriginRun {
		t.Fatalf("用途/来源 = %q/%q", got.Purpose, got.Origin)
	}
	if got.Level != calllog.LevelUser || got.KeyFP != "fp-1234" {
		t.Fatalf("级别/指纹 = %q/%q", got.Level, got.KeyFP)
	}
	if got.UserID != "u1" || got.Ref != "deepseek/deepseek-chat" {
		t.Fatalf("用户/引用 = %q/%q", got.UserID, got.Ref)
	}
	if got.PromptTokens != 11 || got.CompletionTokens != 7 || got.TotalTokens != 18 {
		t.Fatalf("token = %d/%d/%d", got.PromptTokens, got.CompletionTokens, got.TotalTokens)
	}
	if got.DurationMS != 321 || !got.OK || got.ErrCode != "" {
		t.Fatalf("耗时与成败 = %d %v %q", got.DurationMS, got.OK, got.ErrCode)
	}
	if got.ID == "" {
		t.Fatal("主键是空的")
	}
}

func TestCallLogSinkFailureDoesNotBreakModelCall(t *testing.T) {
	store, dsn := openAppStore(t)
	rt := app.ComposeCallLog(store, false)
	if rt == nil {
		t.Fatal("模型调用日志没装配上")
	}
	// 把表删掉：写入一定会失败。doc/109 后产品表在 tm schema——删 public 同名表测不到失败路径。
	db := openVerifyDB(t, dsn)
	if err := db.Exec(`DROP TABLE IF EXISTS tm.model_call_logs`).Error; err != nil {
		t.Fatal(err)
	}
	// 引擎那一侧的落库口已经被指过来了（ComposeCallLog 装的）。
	if runengine.ModelCallSink == nil {
		t.Fatal("引擎那一侧的落库口没指过来")
	}
	// 模型调用照样成功——写日志失败只打一条日志。
	m := runengine.WrapChatModel(chatStub{}, "deepseek/deepseek-chat")
	out, err := m.Generate(context.Background(), []*schema.Message{{Role: schema.User, Content: "hi"}})
	if err != nil {
		t.Fatalf("写日志失败不该让模型调用失败：%v", err)
	}
	if out == nil || out.Content != "答" {
		t.Fatalf("模型回复 = %+v", out)
	}
}
