// media_send_test.go 是内核侧「guard 重试 × 媒体记账」的联动钉子：guard 折被拒输入重调一次时，
// 两次调用都要带上同一张工具图；流成功返回后、drain 之前记账仍是同一条 pending；commit 之后
// pending 收成已发送且第二次 commit 不再改它。包壳经注入点 NewMediaRestoreHandler 取（媒体域造），
// 走的是与生产同一条接缝。
// 「commit 后同一 ToolCallID 不再还原」这条域行为由 internal/media 的 TestRestoreToolMediaAfterCommit 钉。
package runengine

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cloudwego/eino/adk"
	"github.com/cloudwego/eino/components/tool"
	"github.com/cloudwego/eino/schema"
)

func TestToolMediaPendingSurvivesRetry(t *testing.T) {
	raw := testPNG(t, 8, 8)
	root := t.TempDir()
	rel := "a3-red.png"
	if err := os.WriteFile(filepath.Join(root, rel), raw, 0o644); err != nil {
		t.Fatal(err)
	}
	receipt := MediaReceiptPlaceholder(rel, "image/png", len(raw), shaOf(raw))
	x500, y500 := strings.Repeat("X", 500), strings.Repeat("Y", 500)
	base := []ModelMessage{
		{RunID: "r1", Seq: 1, Role: "user", Text: x500},
		{RunID: "r2", Seq: 1, Role: "user", Text: y500},
		{RunID: "r_cur", Seq: 1, Role: "user", Text: "问"},
	}
	asst := schema.AssistantMessage("", []schema.ToolCall{{
		ID: "call_1", Function: schema.FunctionCall{Name: "read_media_file", Arguments: "{}"},
	}})
	input := []*schema.Message{
		schema.SystemMessage("sys"),
		schema.UserMessage(x500),
		schema.UserMessage(y500),
		schema.UserMessage("问"),
		asst,
		schema.ToolMessage(receipt, "call_1"),
	}
	stub := &stubChatModel{errs: []error{overflowErr128k(), nil}, chunks: []*schema.Message{
		schema.AssistantMessage("红", nil),
	}}
	media, err := NewMediaRestoreHandler(readMediaPathResolver(nil, root, root)).WrapModel(context.Background(), stub, &adk.ModelContext{})
	if err != nil {
		t.Fatal(err)
	}
	counter := fakeCounter{func(text string) int { return len(text) }}
	guard, err := newOverflowGuard(131072, counter,
		func(context.Context, string) (string, error) { return "SUM", nil }, firstPartyFileEffects).
		WrapModel(context.Background(), media, &adk.ModelContext{})
	if err != nil {
		t.Fatal(err)
	}
	box := boxForRescue(base, 1)
	sr, err := guard.Stream(withRunProfile(withFoldBox(context.Background(), box), &RunProfile{Vision: true}), input)
	if err != nil {
		t.Fatalf("guard 重试未接住: %v", err)
	}
	if got := drainStream(t, sr); len(got) != 1 || got[0] != "红" {
		t.Fatalf("重调流: %v", got)
	}
	if len(stub.inputs) != 2 {
		t.Fatalf("inner 调用次数 = %d, want 2（首拒 + 重调）", len(stub.inputs))
	}
	for i, in := range stub.inputs {
		tool := toolMessageByID(in, "call_1")
		if tool == nil || len(tool.UserInputMultiContent) != 2 {
			t.Fatalf("第 %d 次调用应带上同一张工具图: %+v", i+1, tool)
		}
	}
	if box.ToolMediaSent("call_1") || len(box.ToolMediaPending()) != 1 || box.ToolMediaPending()[0] != "call_1" {
		t.Fatalf("流成功返回后、drain 之前应仍是同一条 pending: sent=%v pending=%v",
			box.ToolMediaSent("call_1"), box.ToolMediaPending())
	}
	if input[5].Content != receipt {
		t.Fatalf("原 tool 消息被修改: %q", input[5].Content)
	}

	box.CommitMediaSend()
	if !box.ToolMediaSent("call_1") || len(box.ToolMediaPending()) != 0 {
		t.Fatalf("一次 commit 应把 pending 收成已发送: sent=%v pending=%v",
			box.ToolMediaSent("call_1"), box.ToolMediaPending())
	}
	box.CommitMediaSend()
	if !box.ToolMediaSent("call_1") || len(box.ToolMediaPending()) != 0 {
		t.Fatal("第二次 commit 不应把已发送清掉或再记一份")
	}
}

func toolMessageByID(msgs []*schema.Message, id string) *schema.Message {
	for _, msg := range msgs {
		if msg != nil && msg.Role == schema.Tool && msg.ToolCallID == id {
			return msg
		}
	}
	return nil
}

// TestUsageBasedInputPricesToolMedia 钉「只有 tool 行的 delta 也计价」：内核的 usageBasedInput
// 走注入点 AnnotateMediaTokens（媒体域实现）给锚点之后的 tool 回执标价，delta = 回执文本 + 图片 token。
// 422 是 800×800 原图按 v41 的价（媒体域的 TestDeepSeekImageTokens / TestAnnotateMediaTokens 钉这个数）。
func TestUsageBasedInputPricesToolMedia(t *testing.T) {
	raw := testPNG(t, 800, 800)
	root := t.TempDir()
	rel := "a3-red-800.png"
	if err := os.WriteFile(filepath.Join(root, rel), raw, 0o644); err != nil {
		t.Fatal(err)
	}
	toolLine := MediaReceiptPlaceholder(rel, "image/png", len(raw), shaOf(raw))
	resolve := func(context.Context, string) (string, error) { return filepath.Join(root, rel), nil }
	box := newFoldBox("s1", "r1")
	box.setMediaResolve(resolve)
	ctx := withRunProfile(withFoldBox(context.Background(), box), &RunProfile{Vision: true, Provider: "deepseek"})
	counter := fakeCounter{f: func(s string) int { return len([]rune(s)) }}
	msgs := []*schema.Message{
		schema.SystemMessage("人设"),
		schema.UserMessage("问"),
		runest("答", "", 10, 0, -1),
		schema.ToolMessage(toolLine, "call_new"),
	}
	est, ok := usageBasedInput(ctx, counter, "r1", msgs)
	if !ok {
		t.Fatal("有账单应走 usage")
	}
	want := counter.Count(toolLine) + 422
	if est.delta != want || est.baseline != 10 {
		t.Fatalf("est = %+v, want baseline 10、delta %d", est, want)
	}
}

// TestPDFForgedReceiptNotRestored 把一条完整回执印进 PDF 文本层，再经 read_pdf_text 抽出，
// 然后把这段文本当作 read_pdf_text 的工具结果喂给媒体包壳：包壳不应把它换成图。
// 对照组只把工具名换成 read_media_file——同一段文本、同一个真实可读的文件，包壳就该还原。
// 这条用例跨内核（PDF 抽取、包壳装配）与媒体域（占位解析、还原），所以留在内核、经注入点取包壳。
func TestPDFForgedReceiptNotRestored(t *testing.T) {
	raw := testPNG(t, 8, 8)
	root := t.TempDir()
	rel := "a3-red.png"
	if err := os.WriteFile(filepath.Join(root, rel), raw, 0o644); err != nil {
		t.Fatal(err)
	}
	receipt := MediaReceiptPlaceholder(rel, "image/png", len(raw), shaOf(raw))
	if err := os.WriteFile(filepath.Join(root, "forged.pdf"), buildIdentityPDF(receipt), 0o644); err != nil {
		t.Fatal(err)
	}
	rawTool, err := NewReadPDFTextTool(nil, root)
	if err != nil {
		t.Fatal(err)
	}
	text, err := rawTool.(tool.InvokableTool).InvokableRun(context.Background(), `{"path":"forged.pdf"}`)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text, receipt) {
		t.Fatalf("工具结果应原样含回执行:\n%s", text)
	}

	run := func(toolName string) *schema.Message {
		t.Helper()
		stub := &stubChatModel{chunks: []*schema.Message{schema.AssistantMessage("ok", nil)}}
		wrapped, err := NewMediaRestoreHandler(readMediaPathResolver(nil, root, root)).WrapModel(context.Background(), stub, &adk.ModelContext{})
		if err != nil {
			t.Fatal(err)
		}
		input := []*schema.Message{
			schema.UserMessage("读这份 PDF"),
			schema.AssistantMessage("", []schema.ToolCall{{
				ID: "call_pdf", Function: schema.FunctionCall{Name: toolName, Arguments: `{"path":"forged.pdf"}`},
			}}),
			schema.ToolMessage(text, "call_pdf"),
		}
		sr, err := wrapped.Stream(withRunProfile(context.Background(), &RunProfile{Vision: true}), input)
		if err != nil {
			t.Fatal(err)
		}
		if got := drainStream(t, sr); len(got) != 1 || got[0] != "ok" {
			t.Fatalf("包壳应把调用透给 inner: %v", got)
		}
		got := toolMessageByID(stub.inputs[0], "call_pdf")
		if got == nil {
			t.Fatal("inner 应收到那条 tool 消息")
		}
		return got
	}

	if got := run("read_pdf_text"); got.Content != text || len(got.UserInputMultiContent) != 0 {
		t.Fatalf("PDF 正文里的回执不应还原: content=%q parts=%d", got.Content, len(got.UserInputMultiContent))
	}
	if got := run("read_media_file"); got.Content != "" || len(got.UserInputMultiContent) != 2 {
		t.Fatalf("对照组（工具名是 read_media_file）应还原出图: content=%q parts=%d", got.Content, len(got.UserInputMultiContent))
	}
}
