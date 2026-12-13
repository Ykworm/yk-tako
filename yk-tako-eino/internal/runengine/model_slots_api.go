// 本文件：模型格 HTTP 的行形状与错误映射薄封装。
//
// 七条 HTTP 端点已迁到 internal/modelhost；这里留契约字节形状（contract_test 与
// export_aliases 在用）以及 writeSlotError 委托。
package runengine

import (
	"github.com/Ykworm/yk-tako-mem/modelconfig"
	"github.com/gin-gonic/gin"
)

// maskedSecretValue 是密钥的掩码。客户端拿它回来 = 「保留旧密钥」。
const maskedSecretValue = "••••"

// modelSlotViewBody 是用户级一格读出来的形状（契约 §1）。
type modelSlotViewBody struct {
	Ref            string `json:"ref"`
	BaseURL        string `json:"baseUrl"`
	Protocol       string `json:"protocol"`
	ProviderID     string `json:"providerId,omitempty"`
	ReasoningLevel string `json:"reasoningLevel,omitempty"`
	KeyFP          string `json:"keyFP"`
	UpdatedAt      string `json:"updatedAt"`
}

// modelSlotViewsBody 是三格的视图（契约 §2）。
type modelSlotViewsBody struct {
	Agent         *modelSlotViewBody `json:"agent"`
	MemoryExtract *modelSlotViewBody `json:"memory.extract"`
	Embedding     *modelSlotViewBody `json:"embedding"`
}

func (b *modelSlotViewsBody) set(slot modelconfig.SlotName, view *modelSlotViewBody) {
	switch slot {
	case modelconfig.SlotAgent:
		b.Agent = view
	case modelconfig.SlotMemoryExtract:
		b.MemoryExtract = view
	case modelconfig.SlotEmbedding:
		b.Embedding = view
	}
}

// modelSlotEffectiveBody 是一格此刻生效的那一份（契约 §3）。
type modelSlotEffectiveBody struct {
	Slot           string `json:"slot"`
	Level          string `json:"level"`
	Ref            string `json:"ref"`
	BaseURL        string `json:"baseUrl"`
	Protocol       string `json:"protocol"`
	ProviderID     string `json:"providerId,omitempty"`
	ReasoningLevel string `json:"reasoningLevel,omitempty"`
	KeyFP          string `json:"keyFP"`
	Origin         string `json:"origin"`
}

// modelSlotEffectivesBody 是三格的生效视图（契约 §3）。
type modelSlotEffectivesBody struct {
	Agent         modelSlotEffectiveBody `json:"agent"`
	MemoryExtract modelSlotEffectiveBody `json:"memory.extract"`
	Embedding     modelSlotEffectiveBody `json:"embedding"`
}

func (b *modelSlotEffectivesBody) set(slot modelconfig.SlotName, view modelSlotEffectiveBody) {
	switch slot {
	case modelconfig.SlotAgent:
		b.Agent = view
	case modelconfig.SlotMemoryExtract:
		b.MemoryExtract = view
	case modelconfig.SlotEmbedding:
		b.Embedding = view
	}
}

// modelSlotWriteBody 是一格的写入体（契约 §4）。
type modelSlotWriteBody struct {
	Ref            string  `json:"ref"`
	BaseURL        string  `json:"baseUrl"`
	Protocol       string  `json:"protocol"`
	APIKey         *string `json:"apiKey"`
	ProviderID     string  `json:"providerId"`
	ReasoningLevel string  `json:"reasoningLevel"`
}

// writeSlotError 把模型配置这一侧的错误分类翻成业务码（121001–121009）。
func writeSlotError(c *gin.Context, err error) {
	if WriteSlotErrorAt != nil {
		WriteSlotErrorAt(c, err)
		return
	}
	InternalError(c, err)
}
