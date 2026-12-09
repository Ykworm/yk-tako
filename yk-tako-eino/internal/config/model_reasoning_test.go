// 本文件：档位渲染的快闸（doc/111 M4）——同输入不同档位 → 请求体字节不同。
// 真建客户端、真发请求到本地抓包服务器，断言线上字节（不是断言配置结构）。
package config

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cloudwego/eino/schema"
)

// capture 起一台抓包服务器：记下每个请求的方法/路径/正文，回一份固定的聊天应答。
func capture(t *testing.T, reply string) (*httptest.Server, *[]string) {
	t.Helper()
	var bodies []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		bodies = append(bodies, fmt.Sprintf("%s %s\n%s", r.Method, r.URL.Path, string(raw)))
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(reply))
	}))
	t.Cleanup(srv.Close)
	return srv, &bodies
}

const openaiChatReply = `{"id":"chatcmpl-x","object":"chat.completion","created":1,"model":"m","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`

const claudeChatReply = `{"id":"msg_x","type":"message","role":"assistant","model":"m","content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn","usage":{"input_tokens":1,"output_tokens":1}}`

// reasoningFixture 造一份带档位表的解析结果（deepseek 实测形状：low/high/max + openai patch）。
func reasoningFixture(baseURL string, protocol ProtocolName) ResolvedModel {
	return ResolvedModel{
		Ref:     "deepseek/deepseek-flash",
		ModelID: "deepseek-flash",
		Provider: ResolvedProvider{
			ID: "deepseek", Name: "DeepSeek", Protocol: protocol,
			BaseURL: baseURL, APIKey: "k",
		},
		Reasoning: &ReasoningSpec{
			Values: []string{"low", "high", "max"},
			Patches: map[string]map[string]json.RawMessage{
				"openai": {
					"low":  json.RawMessage(`{"reasoning_effort":"low"}`),
					"high": json.RawMessage(`{"reasoning_effort":"high"}`),
					"max":  json.RawMessage(`{"reasoning_effort":"max","thinking":{"type":"enabled","budget_tokens":4096}}`),
				},
				"anthropic": {
					"low":  json.RawMessage(`{"thinking":{"type":"enabled","budget_tokens":2048}}`),
					"high": json.RawMessage(`{"thinking":{"type":"enabled","budget_tokens":8192}}`),
					"max":  json.RawMessage(`{"thinking":{"type":"adaptive"}}`),
				},
			},
		},
	}
}

func askOnce(t *testing.T, resolved ResolvedModel) {
	t.Helper()
	chat, err := build(context.Background(), resolved)
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	if _, err := chat.Generate(context.Background(), []*schema.Message{{Role: schema.User, Content: "hi"}}); err != nil {
		t.Fatalf("generate: %v", err)
	}
}

func lastBody(t *testing.T, bodies *[]string) string {
	t.Helper()
	if len(*bodies) == 0 {
		t.Fatal("抓包服务器一个请求都没收到")
	}
	return (*bodies)[len(*bodies)-1]
}

func TestReasoningPatchOpenAIWire(t *testing.T) {
	srv, bodies := capture(t, openaiChatReply)

	// 对照：不调档位 → 请求体没有 reasoning_effort 键。
	askOnce(t, reasoningFixture(srv.URL+"/v1", ProtocolOpenAI))
	if body := lastBody(t, bodies); strings.Contains(body, "reasoning_effort") {
		t.Fatalf("不调档位不该带 reasoning_effort: %s", body)
	}

	// low → "reasoning_effort":"low"。
	r := reasoningFixture(srv.URL+"/v1", ProtocolOpenAI)
	r.ReasoningLevel = "low"
	askOnce(t, r)
	if body := lastBody(t, bodies); !strings.Contains(body, `"reasoning_effort":"low"`) {
		t.Fatalf("low 档请求体不对: %s", body)
	}

	// high → "reasoning_effort":"high"（同输入不同档位 → 字节不同）。
	r.ReasoningLevel = "high"
	askOnce(t, r)
	if body := lastBody(t, bodies); !strings.Contains(body, `"reasoning_effort":"high"`) {
		t.Fatalf("high 档请求体不对: %s", body)
	}

	// max → patch 里的其余顶层键合入（thinking 经 ExtraFields 上线）。
	r.ReasoningLevel = "max"
	askOnce(t, r)
	body := lastBody(t, bodies)
	if !strings.Contains(body, `"reasoning_effort":"max"`) || !strings.Contains(body, `"budget_tokens":4096`) {
		t.Fatalf("max 档请求体不对（patch 其余键应经 ExtraFields 合入）: %s", body)
	}
}

func TestReasoningPatchAnthropicWire(t *testing.T) {
	srv, bodies := capture(t, claudeChatReply)

	// 对照：不调档位 → 请求体没有 thinking 键。
	askOnce(t, reasoningFixture(srv.URL, ProtocolAnthropic))
	if body := lastBody(t, bodies); strings.Contains(body, `"thinking"`) {
		t.Fatalf("不调档位不该带 thinking: %s", body)
	}

	// low → thinking enabled 2048。
	r := reasoningFixture(srv.URL, ProtocolAnthropic)
	r.ReasoningLevel = "low"
	askOnce(t, r)
	body := lastBody(t, bodies)
	if !strings.Contains(body, `"type":"enabled"`) || !strings.Contains(body, `"budget_tokens":2048`) {
		t.Fatalf("low 档请求体不对: %s", body)
	}

	// high → budget 8192（同输入不同档位 → 字节不同）。
	r.ReasoningLevel = "high"
	askOnce(t, r)
	if body := lastBody(t, bodies); !strings.Contains(body, `"budget_tokens":8192`) {
		t.Fatalf("high 档请求体不对: %s", body)
	}

	// max → adaptive（无 budget_tokens）。
	r.ReasoningLevel = "max"
	askOnce(t, r)
	body = lastBody(t, bodies)
	if !strings.Contains(body, `"type":"adaptive"`) || strings.Contains(body, "budget_tokens") {
		t.Fatalf("max 档请求体不对: %s", body)
	}
}

func TestReasoningPatchBadThinkingFailsBuild(t *testing.T) {
	r := reasoningFixture("http://127.0.0.1:1", ProtocolAnthropic)
	r.Reasoning = &ReasoningSpec{
		Values: []string{"low"},
		Patches: map[string]map[string]json.RawMessage{
			"anthropic": {"low": json.RawMessage(`{"thinking":{"type":"enabled"}}`)}, // 缺 budget_tokens
		},
	}
	r.ReasoningLevel = "low"
	if _, err := build(context.Background(), r); err == nil || !strings.Contains(err.Error(), "budget_tokens") {
		t.Fatalf("坏 patch 应 fail fast: %v", err)
	}
}

// TestReasoningLevelThreadedThroughRegistry 钉住链路：GetFor 带档位 → 线上字节带档位；
// 同 ref 不同档位给不同缓存键（调用方职责，这里用两个键各建一次）。
func TestReasoningLevelThreadedThroughRegistry(t *testing.T) {
	srv, bodies := capture(t, openaiChatReply)
	reg := NewModelRegistry(Env{})
	env := Env{"DEEPSEEK_API_KEY": "k", "DEEPSEEK_BASE_URL": srv.URL + "/v1"}

	if _, err := reg.GetFor(context.Background(), "k1", "deepseek/deepseek-flash", env, "low", ""); err != nil {
		t.Fatalf("GetFor low: %v", err)
	}
	chat, err := reg.GetFor(context.Background(), "k2", "deepseek/deepseek-flash", env, "max", "")
	if err != nil {
		t.Fatalf("GetFor max: %v", err)
	}
	// deepseek-flash 在目录里有档位表（P3 实测）；max 档 patch 只有 reasoning_effort。
	if _, err := chat.Model.Chat.Generate(context.Background(), []*schema.Message{{Role: schema.User, Content: "hi"}}); err != nil {
		t.Fatalf("generate: %v", err)
	}
	body := lastBody(t, bodies)
	if !strings.Contains(body, `"reasoning_effort":"max"`) {
		t.Fatalf("档位没随 GetFor 上线: %s", body)
	}
}