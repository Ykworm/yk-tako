// Package config 把 TAKO_MODEL 和厂商目录解析成 Eino ChatModel：本文件读内嵌的
// provider-catalog.json，resolve.go 解析环境变量，model.go 建客户端。
//
// 本文件：厂商目录的加载与查询。纯数据，不碰 Eino。
//
// 目录 v2（doc/111）：条目在 v1（id/name/protocol/baseURL/apiKeyEnv/models）之上扩展示与
// 元数据——供应商级 group/logo/keyManagementUrl/entry/verified；模型级 kind/contextWindow/
// maxOutputTokens/capabilities/reasoning。加载器只做形状校验，**unknown 不标错**：
// 保底字段缺了就是零值，不影响解析链。
package config

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"slices"
)

//go:embed provider-catalog.json
var catalogJSON []byte

// ProtocolName 只有两种。openai 覆盖所有 OpenAI 兼容接口；anthropic 走 Anthropic 自己的接口。
type ProtocolName string

const (
	ProtocolOpenAI    ProtocolName = "openai"
	ProtocolAnthropic ProtocolName = "anthropic"
)

// ModelKind 是模型条目种类：chat（缺省）或 embedding。级联下拉按它过滤——
// embedding 格只列 embedding 模型，对话格不列 embedding 模型。
type ModelKind string

const (
	ModelKindChat      ModelKind = "chat"
	ModelKindEmbedding ModelKind = "embedding"
)

// EntryKind 是供应商条目的售卖形态标签（展示用）：standard / coding-plan / agent-plan / relay。
// 空串 = 未分类（保底字段，不算错）。
type EntryKind string

const (
	EntryStandard    EntryKind = "standard"
	EntryCodingPlan  EntryKind = "coding-plan"
	EntryAgentPlan   EntryKind = "agent-plan"
	EntryRelay       EntryKind = "relay"
)

// ModelCapabilities 是模型能力元数据（展示与预警用；不改折叠链口径）。
type ModelCapabilities struct {
	Image           bool `json:"image,omitempty"`
	Video           bool `json:"video,omitempty"`
	PDF             bool `json:"pdf,omitempty"`
	ToolCall        bool `json:"toolCall,omitempty"`
	JSONSchema      bool `json:"jsonSchema,omitempty"`
	NativeWebSearch bool `json:"nativeWebSearch,omitempty"`
}

// ReasoningSpec 是一个模型的思考档位表（doc/111 §7.3）：values 是可选档位；
// patches 按协议给「档位 → 请求体顶层 patch」的显式 JSON——不引表达式引擎。
// patch 键必须 ⊆ values、协议键 ⊆ {openai, anthropic}（加载器校验）。
type ReasoningSpec struct {
	Values  []string                            `json:"values"`
	Patches map[string]map[string]json.RawMessage `json:"patches,omitempty"`
}

// ModelPreset 是目录里的一条模型条目。
// Vision 缺省 false：JSON 没写 vision 的模型不收图。发送侧只在它为 true 时才把占位还原成 image part。
// Kind 缺省 chat。ContextWindow/MaxOutputTokens 为 0 = 未知（不标错、不预警）。
type ModelPreset struct {
	ID              string             `json:"id"`
	Name            string             `json:"name"`
	Vision          bool               `json:"vision"`
	Kind            ModelKind          `json:"kind,omitempty"`
	ContextWindow   int                `json:"contextWindow,omitempty"`
	MaxOutputTokens int                `json:"maxOutputTokens,omitempty"`
	Capabilities    *ModelCapabilities `json:"capabilities,omitempty"`
	Reasoning       *ReasoningSpec     `json:"reasoning,omitempty"`
}

// ProviderPreset 是目录里的一家厂商：协议、默认 baseURL、密钥环境变量名、可选模型，
// 以及 v2 的展示元数据（group/logo/keyManagementUrl/entry/verified）。
// Verified=false 表示这家还没真 key 实测过（条目按公开资料填）；实测过的标 true。
type ProviderPreset struct {
	ID               string
	Name             string
	Protocol         ProtocolName
	BaseURL          string
	APIKeyEnv        string
	Models           []ModelPreset
	Group            string
	Logo             string
	KeyManagementURL string
	Entry            EntryKind
	Verified         bool
}

// catalogItem 是 provider-catalog.json 的原始条目，Protocol 这时还是字符串。
type catalogItem struct {
	ID               string        `json:"id"`
	Name             string        `json:"name"`
	Protocol         string        `json:"protocol"`
	BaseURL          string        `json:"baseURL"`
	APIKeyEnv        string        `json:"apiKeyEnv"`
	Models           []ModelPreset `json:"models"`
	Group            string        `json:"group,omitempty"`
	Logo             string        `json:"logo,omitempty"`
	KeyManagementURL string        `json:"keyManagementUrl,omitempty"`
	Entry            string        `json:"entry,omitempty"`
	Verified         bool          `json:"verified,omitempty"`
}

// loadPresets 把内嵌的 JSON 目录解成预设，协议名在这里校验。
func loadPresets() ([]ProviderPreset, error) {
	var items []catalogItem
	if err := json.Unmarshal(catalogJSON, &items); err != nil {
		return nil, fmt.Errorf("解析厂商目录: %w", err)
	}
	presets := make([]ProviderPreset, 0, len(items))
	for _, item := range items {
		protocol, err := asProtocol(item.Protocol, item.ID)
		if err != nil {
			return nil, err
		}
		entry, err := asEntry(item.Entry, item.ID)
		if err != nil {
			return nil, err
		}
		if err := validateModels(item.ID, item.Models); err != nil {
			return nil, err
		}
		presets = append(presets, ProviderPreset{
			ID:               item.ID,
			Name:             item.Name,
			Protocol:         protocol,
			BaseURL:          item.BaseURL,
			APIKeyEnv:        item.APIKeyEnv,
			Models:           item.Models,
			Group:            item.Group,
			Logo:             item.Logo,
			KeyManagementURL: item.KeyManagementURL,
			Entry:            entry,
			Verified:         item.Verified,
		})
	}
	return presets, nil
}

// asProtocol 校验协议名，只认 openai 和 anthropic。
func asProtocol(value, id string) (ProtocolName, error) {
	switch ProtocolName(value) {
	case ProtocolOpenAI, ProtocolAnthropic:
		return ProtocolName(value), nil
	default:
		return "", fmt.Errorf("厂商 %s 的协议 %s 不支持", id, value)
	}
}

// asEntry 校验售卖形态标签：空（未分类）或四个枚举之一。
func asEntry(value, id string) (EntryKind, error) {
	switch EntryKind(value) {
	case "", EntryStandard, EntryCodingPlan, EntryAgentPlan, EntryRelay:
		return EntryKind(value), nil
	default:
		return "", fmt.Errorf("厂商 %s 的 entry %s 不支持", id, value)
	}
}

// validateModels 校验一个厂商的模型条目：kind 词表、档位 patches 的键 ⊆ values、
// 协议键 ⊆ {openai, anthropic}、patch 必须是 JSON 对象。
func validateModels(providerID string, models []ModelPreset) error {
	for i := range models {
		m := &models[i]
		if m.ID == "" {
			return fmt.Errorf("厂商 %s 有一条模型缺 id", providerID)
		}
		switch m.Kind {
		case "":
			m.Kind = ModelKindChat
		case ModelKindChat, ModelKindEmbedding:
		default:
			return fmt.Errorf("厂商 %s 模型 %s 的 kind %s 不支持", providerID, m.ID, m.Kind)
		}
		if m.Reasoning == nil {
			continue
		}
		if err := validateReasoning(providerID, m.ID, m.Reasoning); err != nil {
			return err
		}
	}
	return nil
}

// validateReasoning 校验档位表（doc/111 §7.3 的形状约束）。
func validateReasoning(providerID, modelID string, r *ReasoningSpec) error {
	if len(r.Values) == 0 {
		return fmt.Errorf("厂商 %s 模型 %s 的 reasoning.values 是空的", providerID, modelID)
	}
	seen := map[string]bool{}
	for _, v := range r.Values {
		if v == "" || seen[v] {
			return fmt.Errorf("厂商 %s 模型 %s 的 reasoning.values 有空值或重复：%s", providerID, modelID, v)
		}
		seen[v] = true
	}
	for protocol, byLevel := range r.Patches {
		if ProtocolName(protocol) != ProtocolOpenAI && ProtocolName(protocol) != ProtocolAnthropic {
			return fmt.Errorf("厂商 %s 模型 %s 的 reasoning.patches 协议 %s 不支持", providerID, modelID, protocol)
		}
		for level, patch := range byLevel {
			if !slices.Contains(r.Values, level) {
				return fmt.Errorf("厂商 %s 模型 %s 的 reasoning.patches[%s] 键 %s 不在 values 里", providerID, modelID, protocol, level)
			}
			var obj map[string]any
			if err := json.Unmarshal(patch, &obj); err != nil || obj == nil {
				return fmt.Errorf("厂商 %s 模型 %s 的 reasoning.patches[%s][%s] 不是 JSON 对象", providerID, modelID, protocol, level)
			}
		}
	}
	return nil
}

// providerPresets 是进程启动时加载一次的厂商目录，之后只读。
var providerPresets = mustPresets()

// mustPresets 启动时加载目录；目录坏了直接 panic，不留到运行期。
func mustPresets() []ProviderPreset {
	presets, err := loadPresets()
	if err != nil {
		panic(err)
	}
	return presets
}

// findPreset 按 id 找厂商预设。
func findPreset(id string) (ProviderPreset, bool) {
	for _, preset := range providerPresets {
		if preset.ID == id {
			return preset, true
		}
	}
	return ProviderPreset{}, false
}

// Catalog 返回整份厂商目录（v2 全字段）。只读：调用方不许改返回值。
func Catalog() []ProviderPreset { return providerPresets }

// ModelPresetByID 在目录里找「厂商 + 模型」那一条。找不到 → ok=false。
func ModelPresetByID(providerID, modelID string) (ModelPreset, bool) {
	preset, ok := findPreset(providerID)
	if !ok {
		return ModelPreset{}, false
	}
	for _, m := range preset.Models {
		if m.ID == modelID {
			return m, true
		}
	}
	return ModelPreset{}, false
}