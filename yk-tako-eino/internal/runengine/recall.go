// 本文件是两线共用的召回出口（doc/29 §6 / doc/65 §4.4）：块渲染。
// 注入（Worker.run）与预览端点（GET /api/memory/recall）调同一个 Store.Recall——
// 预览显示的就是模型实际会看到的东西（开关也同一份）。
//
// 线一在 C3 起走 **BM25**（memory_search.go 的 bm25MemoryRows）：query 整句交给
// pg_search（chinese_lindera 分词在扩展内做），Go 侧零切词；排序 = score、证据时间、id。
// 旧实现（Go 切词 + ILIKE + 命中词数排序）已退役。
package runengine

import (
	"context"
)

// RecallResult 是两线召回的合并产物：Block 就是追加到本轮 user 消息末尾的原文。
type RecallResult struct {
	Block         string
	MemoryHits    int
	DialogueHits  int
	InjectedRunes int
}

// SetRecallComposer 注入召回组合器（app 在启动时装配）。
func (s *Store) SetRecallComposer(c *RecallComposer) {
	s.recallComposer = c
}

// Recall 是注入与预览的唯一实现（doc/29 §6）。
// 组合器由 app 注入 memory 与 dialogue 两个查询函数；未注入时返回空结果（供不依赖召回的单测）。
func (s *Store) Recall(ctx context.Context, query string) (res RecallResult, err error) {
	if s.recallComposer == nil {
		return RecallResult{}, nil
	}
	return s.recallComposer.ComposeWithSpan(ctx, query)
}
