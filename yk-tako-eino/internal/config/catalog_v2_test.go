package config

import (
	"encoding/json"
	"strings"
	"testing"
)

// 目录 v2（doc/111）：shape 校验、档位键 ⊆ values、五家必备字段。

func TestCatalogV2EmbeddedLoads(t *testing.T) {
	// 内嵌目录必须过加载器全部校验（mustPresets 已 panic 过一次，这里再显式跑一遍拿错误信息）。
	presets, err := loadPresets()
	if err != nil {
		t.Fatalf("内嵌目录没过加载器校验: %v", err)
	}
	if len(presets) != len(providerPresets) {
		t.Fatalf("两次加载数量不一致: %d vs %d", len(presets), len(providerPresets))
	}
}

func TestCatalogV2KindDefaultsToChat(t *testing.T) {
	presets, err := loadPresets()
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range presets {
		for _, m := range p.Models {
			switch m.Kind {
			case ModelKindChat, ModelKindEmbedding:
			default:
				t.Fatalf("%s/%s 的 kind 加载后应是 chat 或 embedding，实得 %q", p.ID, m.ID, m.Kind)
			}
		}
	}
	// 既有模型（v1 没写 kind）必须是 chat；追加的 embedding 条目必须是 embedding。
	chat, ok := ModelPresetByID("deepseek", "deepseek-flash")
	if !ok || chat.Kind != ModelKindChat {
		t.Fatalf("deepseek-flash 应为 chat: %+v", chat)
	}
	emb, ok := ModelPresetByID("openai", "text-embedding-3-small")
	if !ok || emb.Kind != ModelKindEmbedding {
		t.Fatalf("text-embedding-3-small 应为 embedding: %+v", emb)
	}
}

func TestCatalogV2ReasoningKeysSubsetOfValues(t *testing.T) {
	presets, err := loadPresets()
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range presets {
		for _, m := range p.Models {
			if m.Reasoning == nil {
				continue
			}
			for protocol, byLevel := range m.Reasoning.Patches {
				if protocol != string(ProtocolOpenAI) && protocol != string(ProtocolAnthropic) {
					t.Fatalf("%s/%s patches 协议 %s 越界", p.ID, m.ID, protocol)
				}
				for level, patch := range byLevel {
					found := false
					for _, v := range m.Reasoning.Values {
						if v == level {
							found = true
						}
					}
					if !found {
						t.Fatalf("%s/%s patches[%s] 键 %s 不在 values", p.ID, m.ID, protocol, level)
					}
					var obj map[string]any
					if err := json.Unmarshal(patch, &obj); err != nil || obj == nil {
						t.Fatalf("%s/%s patches[%s][%s] 不是 JSON 对象", p.ID, m.ID, protocol, level)
					}
				}
			}
		}
	}
}

func TestCatalogV2LoaderRejectsBadReasoning(t *testing.T) {
	// 档位键 ⊄ values → 拒。
	bad := `{"id":"m","name":"m","reasoning":{"values":["low"],"patches":{"openai":{"max":{"reasoning_effort":"max"}}}}}`
	var mp ModelPreset
	if err := json.Unmarshal([]byte(bad), &mp); err != nil {
		t.Fatal(err)
	}
	if err := validateModels("p", []ModelPreset{mp}); err == nil || !strings.Contains(err.Error(), "不在 values") {
		t.Fatalf("档位键越界应被拒: %v", err)
	}
	// 协议键越界 → 拒。
	bad2 := `{"id":"m","name":"m","reasoning":{"values":["low"],"patches":{"gemini":{"low":{}}}}}`
	var mp2 ModelPreset
	if err := json.Unmarshal([]byte(bad2), &mp2); err != nil {
		t.Fatal(err)
	}
	if err := validateModels("p", []ModelPreset{mp2}); err == nil || !strings.Contains(err.Error(), "协议") {
		t.Fatalf("协议键越界应被拒: %v", err)
	}
	// patch 不是对象 → 拒。
	bad3 := `{"id":"m","name":"m","reasoning":{"values":["low"],"patches":{"openai":{"low":[1]}}}}`
	var mp3 ModelPreset
	if err := json.Unmarshal([]byte(bad3), &mp3); err != nil {
		t.Fatal(err)
	}
	if err := validateModels("p", []ModelPreset{mp3}); err == nil || !strings.Contains(err.Error(), "JSON 对象") {
		t.Fatalf("patch 非对象应被拒: %v", err)
	}
	// kind 越界 → 拒。
	bad4 := `{"id":"m","name":"m","kind":"rerank"}`
	var mp4 ModelPreset
	if err := json.Unmarshal([]byte(bad4), &mp4); err != nil {
		t.Fatal(err)
	}
	if err := validateModels("p", []ModelPreset{mp4}); err == nil || !strings.Contains(err.Error(), "kind") {
		t.Fatalf("kind 越界应被拒: %v", err)
	}
}

// 五家有 key 目标供应商的必备字段（doc/111 M1：展示元数据 + apiKeyEnv 与验收底座映射同步）。
func TestCatalogV2TargetFamiliesHaveDisplayFields(t *testing.T) {
	want := map[string]struct {
		entry     EntryKind
		keyEnv    string
		verified  bool
	}{
		"deepseek":                {EntryStandard, "DEEPSEEK_API_KEY", true},
		"volcengine-cn-agentplan": {EntryAgentPlan, "VOLCES_API_KEY", true},
		"mimo":                    {EntryStandard, "MIMO_API_KEY", false},
		"mimo-tokenplan":          {EntryCodingPlan, "MIMO_API_KEY", true},
		"zhipu-cn":                {EntryStandard, "ZHIPU_API_KEY", false},
		"zhipu-intl":              {EntryStandard, "ZHIPU_API_KEY", false},
		"zhipu-cn-codingplan":     {EntryCodingPlan, "ZHIPU_API_KEY", false},
		"zhipu-intl-codingplan":   {EntryCodingPlan, "ZHIPU_API_KEY", false},
		"opencode-zen-openai":     {EntryRelay, "OPENCODE_API_KEY", false},
		"opencode-go-openai":      {EntryRelay, "OPENCODE_API_KEY", false},
	}
	for id, w := range want {
		p, ok := findPreset(id)
		if !ok {
			t.Fatalf("目录缺 %s", id)
		}
		if p.Group == "" || p.Logo == "" || p.KeyManagementURL == "" {
			t.Fatalf("%s 缺展示元数据: %+v", id, p)
		}
		if p.Entry != w.entry {
			t.Fatalf("%s entry 应 %s 实 %s", id, w.entry, p.Entry)
		}
		if p.APIKeyEnv != w.keyEnv {
			t.Fatalf("%s apiKeyEnv 应 %s 实 %s（验收底座映射同步）", id, w.keyEnv, p.APIKeyEnv)
		}
		if p.Verified != w.verified {
			t.Fatalf("%s verified 应 %v 实 %v", id, w.verified, p.Verified)
		}
	}
}

// deepseek 条目按 P3 实测（2026-12-09 /v1/models）：上下文窗、输出上限、档位值。
func TestCatalogV2DeepSeekMeasuredMetadata(t *testing.T) {
	flash, ok := ModelPresetByID("deepseek", "deepseek-flash")
	if !ok {
		t.Fatal("目录缺 deepseek-flash")
	}
	if flash.ContextWindow != 1048576 || flash.MaxOutputTokens != 393216 {
		t.Fatalf("deepseek-flash 窗/输出与实测不符: %+v", flash)
	}
	if flash.Capabilities == nil || !flash.Capabilities.Image || !flash.Capabilities.ToolCall {
		t.Fatalf("deepseek-flash 能力位与实测不符: %+v", flash.Capabilities)
	}
	if flash.Reasoning == nil {
		t.Fatal("deepseek-flash 缺 reasoning")
	}
	want := []string{"low", "high", "max"}
	if len(flash.Reasoning.Values) != len(want) {
		t.Fatalf("档位值数量不符: %v", flash.Reasoning.Values)
	}
	for i, v := range want {
		if flash.Reasoning.Values[i] != v {
			t.Fatalf("档位值第 %d 位应 %s 实 %s", i, v, flash.Reasoning.Values[i])
		}
	}
	var patch map[string]string
	if err := json.Unmarshal(flash.Reasoning.Patches["openai"]["low"], &patch); err != nil {
		t.Fatal(err)
	}
	if patch["reasoning_effort"] != "low" {
		t.Fatalf("low 档 patch 应 reasoning_effort=low: %v", patch)
	}
}

// 方舟 Agent Plan 条目按 P3 补测（2026-12-09 真 key）：glm-5.3-flash 的 reasoning_effort
// 四档被端点校验（bogus → 400）且推理 token 数单调（minimal 1 / low 8 / high 27 / max 106）。
func TestCatalogV2VolcengineMeasuredMetadata(t *testing.T) {
	p, ok := findPreset("volcengine-cn-agentplan")
	if !ok {
		t.Fatal("目录缺 volcengine-cn-agentplan")
	}
	if !p.Verified {
		t.Fatal("方舟 Agent Plan 已实测，verified 应为 true")
	}
	m, ok := ModelPresetByID("volcengine-cn-agentplan", "glm-5.3-flash")
	if !ok || m.Reasoning == nil {
		t.Fatal("glm-5.3-flash 缺 reasoning")
	}
	want := []string{"minimal", "low", "high", "max"}
	if len(m.Reasoning.Values) != len(want) {
		t.Fatalf("档位值数量不符: %v", m.Reasoning.Values)
	}
	for i, v := range want {
		if m.Reasoning.Values[i] != v {
			t.Fatalf("档位值第 %d 位应 %s 实 %s", i, v, m.Reasoning.Values[i])
		}
		var patch map[string]string
		if err := json.Unmarshal(m.Reasoning.Patches["openai"][v], &patch); err != nil {
			t.Fatal(err)
		}
		if patch["reasoning_effort"] != v {
			t.Fatalf("%s 档 patch 应 reasoning_effort=%s: %v", v, v, patch)
		}
	}
}

// MiMo Token Plan 条目按 P3 补测（2026-12-09 真 key，token-plan-cn 端点）：
// reasoning_effort 词表 none/low/medium/high（bogus → 400 两端点同），none 档推理关（completion 6 vs 51+）。
func TestCatalogV2MimoTokenPlanMeasuredMetadata(t *testing.T) {
	p, ok := findPreset("mimo-tokenplan")
	if !ok {
		t.Fatal("目录缺 mimo-tokenplan")
	}
	if !p.Verified {
		t.Fatal("mimo-tokenplan 已实测，verified 应为 true")
	}
	if p.APIKeyEnv != "MIMO_API_KEY" || p.Entry != EntryCodingPlan {
		t.Fatalf("mimo-tokenplan 的 keyEnv/entry 不对: %s %s", p.APIKeyEnv, p.Entry)
	}
	want := []string{"none", "low", "medium", "high"}
	for _, id := range []string{"mimo-v2.6-flash", "mimo-v2.6-pro", "mimo-v2.6-pro-ultraspeed"} {
		m, ok := ModelPresetByID("mimo-tokenplan", id)
		if !ok || m.Reasoning == nil {
			t.Fatalf("%s 缺 reasoning", id)
		}
		if len(m.Reasoning.Values) != len(want) {
			t.Fatalf("%s 档位值数量不符: %v", id, m.Reasoning.Values)
		}
		for i, v := range want {
			if m.Reasoning.Values[i] != v {
				t.Fatalf("%s 档位值第 %d 位应 %s 实 %s", id, i, v, m.Reasoning.Values[i])
			}
			var patch map[string]string
			if err := json.Unmarshal(m.Reasoning.Patches["openai"][v], &patch); err != nil {
				t.Fatal(err)
			}
			if patch["reasoning_effort"] != v {
				t.Fatalf("%s %s 档 patch 应 reasoning_effort=%s: %v", id, v, v, patch)
			}
		}
		// 无元数据字段（/v1/models 只有 id/object/owned_by）→ 窗/输出留空不发明。
		if m.ContextWindow != 0 || m.MaxOutputTokens != 0 {
			t.Fatalf("%s 的窗/输出应留空（端点无元数据）: %+v", id, m)
		}
	}
	// asr/tts 非 chat 模型不进目录。
	for _, m := range p.Models {
		if m.ID == "mimo-v2.5-asr" || m.ID == "mimo-v2.5-tts" {
			t.Fatalf("非 chat 模型不该进目录: %s", m.ID)
		}
	}
	// 标准版 mimo 条目不动：仍 verified:false（无标准版 key）。
	std, _ := findPreset("mimo")
	if std.Verified {
		t.Fatal("标准版 mimo 仍无标准 key，verified 应保持 false")
	}
}

func TestCatalogV2EmbeddingEntries(t *testing.T) {	for _, ref := range [][2]string{
		{"openai", "text-embedding-3-small"},
		{"openai", "text-embedding-3-large"},
		{"zhipu-cn", "embedding-3"},
		{"zhipu-intl", "embedding-3"},
		{"dashscope", "text-embedding-v4"},
	} {
		m, ok := ModelPresetByID(ref[0], ref[1])
		if !ok || m.Kind != ModelKindEmbedding {
			t.Fatalf("%s/%s 应为 embedding 条目: %+v ok=%v", ref[0], ref[1], m, ok)
		}
	}
	// 对话格过滤用的反面：这些厂商的首模型（exampleRef 取它）仍是 chat。
	for _, id := range []string{"openai", "zhipu-cn", "dashscope"} {
		p, _ := findPreset(id)
		if len(p.Models) == 0 || p.Models[0].Kind != ModelKindChat {
			t.Fatalf("%s 首模型应为 chat（追加 embedding 不许挤掉首模型）", id)
		}
	}
}