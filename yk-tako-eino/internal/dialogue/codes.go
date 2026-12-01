package dialogue

import "errors"

// 历史对话混合检索业务码（doc/84 §6.4）；仅此包定义 119001–119005。
const (
	CodeDialogueLexicalUnavailable   = 119001
	CodeDialogueVectorUnavailable    = 119002
	CodeDialogueEmbeddingUnavailable = 119003
	CodeDialogueDimensionMismatch    = 119004
	CodeDialogueRetrievalOff         = 119005
)

var (
	ErrDialogueLexicalUnavailable   = errors.New("历史对话词法索引不可用")
	ErrDialogueVectorUnavailable    = errors.New("历史对话向量索引不可用")
	ErrDialogueEmbeddingUnavailable = errors.New("历史对话向量生成服务不可用")
	ErrDialogueDimensionMismatch    = errors.New("向量模型或维度已变化，请重建对话索引")
	ErrDialogueRetrievalOff         = errors.New("当前未启用历史对话混合检索")
)