package runengine

import (
	"context"
	"strings"
	"unicode/utf8"

	"yk-tako-eino/internal/observability"

	"go.opentelemetry.io/otel/attribute"
)

// RecallComposer 把 memory 查询与 dialogue 查询拼成 RecallResult。
// 主循环注入与 GET /api/memory/recall 预览共用同一个 Composer，保证字节一致。
type RecallComposer struct {
	memoryQuery   func(ctx context.Context, query string) (block string, hits int, err error)
	dialogueQuery func(ctx context.Context, query string) (block string, hits int, err error)
}

// NewRecallComposer 造一个空 Composer；app 随后调用 SetMemoryQuery / SetDialogueQuery。
func NewRecallComposer() *RecallComposer {
	return &RecallComposer{}
}

// SetMemoryQuery 注入 memory 半边查询（本批仍由 runengine 适配）。
func (c *RecallComposer) SetMemoryQuery(f func(ctx context.Context, query string) (block string, hits int, err error)) {
	c.memoryQuery = f
}

// SetDialogueQuery 注入 dialogue 半边查询；RAG 关时不注入，Composer 直接跳过 dialogue。
func (c *RecallComposer) SetDialogueQuery(f func(ctx context.Context, query string) (block string, hits int, err error)) {
	c.dialogueQuery = f
}

// Compose 按现有规则组合：memory 失败立即返回；dialogue 失败返回错误；
// 两边都空则 Block=""；memory 块在前、dialogue 块在后，中间 "\n\n"。
func (c *RecallComposer) Compose(ctx context.Context, query string) (res RecallResult, err error) {
	var blocks []string
	if c.memoryQuery != nil && strings.TrimSpace(query) != "" {
		block, hits, merr := c.memoryQuery(ctx, query)
		if merr != nil {
			return res, merr
		}
		if hits > 0 {
			res.MemoryHits = hits
			blocks = append(blocks, block)
		}
	}
	if c.dialogueQuery != nil && strings.TrimSpace(query) != "" {
		block, hits, derr := c.dialogueQuery(ctx, query)
		if derr != nil {
			return res, derr
		}
		if hits > 0 {
			res.DialogueHits = hits
			blocks = append(blocks, block)
		}
	}
	res.Block = strings.Join(blocks, "\n\n")
	res.InjectedRunes = utf8.RuneCountInString(res.Block)
	return res, nil
}

// ComposeWithSpan 在 Compose 外包 OTel span，供 Store.Recall / Worker.recallBlock 共用。
func (c *RecallComposer) ComposeWithSpan(ctx context.Context, query string) (res RecallResult, err error) {
	ctx, span := startStep(ctx, "tako.step.recall")
	defer func() {
		span.SetAttributes(
			attribute.Int("memory_hits", res.MemoryHits),
			attribute.Int("dialogue_hits", res.DialogueHits),
			attribute.Int("injected_runes", res.InjectedRunes),
		)
		var in any
		if observability.CaptureContent() && query != "" {
			in = map[string]any{"query": query}
		}
		out := map[string]any{
			"memoryHits":    res.MemoryHits,
			"dialogueHits":  res.DialogueHits,
			"injectedRunes": res.InjectedRunes,
		}
		// 真产物默认随 span 上传（2026-12-03 用户拍板）：召回这步的产出就是注入块
		// 本身，只有计数没法回答「这步注入了什么」。受内容开关控制——NO_CONTENT
		// 回退纯计数摘要；64KiB 属性截断照旧（SetObservationIO 内部 capJSON）。
		if observability.CaptureContent() && res.Block != "" {
			out["injectedBlock"] = res.Block
		}
		observability.SetObservationIO(span, in, out)
		finishSpan(span, err)
	}()
	return c.Compose(ctx, query)
}
