package config

import (
	"context"
	"strings"
	"testing"

	"github.com/cloudwego/eino/schema"
)

// 网关格形状（doc/112 D4）：ref 目录正典 + baseUrl 网关 → 解析走自定义 token（u<hash>），
// 目录元数据（档位表）按 catalogRef（正典 ref）补——不然档位经网关丢失（活体场 1 实踩）。
func TestCatalogRefPopulatesReasoningForCustomTag(t *testing.T) {
	srv, bodies := capture(t, openaiChatReply)
	reg := NewModelRegistry(Env{})
	env := Env{
		"TAKO_PROVIDER_UBADF7402B45A_API_KEY":  "k",
		"TAKO_PROVIDER_UBADF7402B45A_BASE_URL": srv.URL + "/v1",
		"TAKO_PROVIDER_UBADF7402B45A_PROTOCOL": "openai",
	}
	// 不传 catalogRef：自定义 token 没有目录条目 → 档位表 nil（缺口实证：请求体不带档）。
	got, err := reg.GetFor(context.Background(), "k1", "ubadf7402b45a/deepseek-flash", env, "low", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := got.Model.Chat.Generate(context.Background(), []*schema.Message{{Role: schema.User, Content: "hi"}}); err != nil {
		t.Fatal(err)
	}
	if body := lastBody(t, bodies); strings.Contains(body, "reasoning_effort") {
		t.Fatalf("不传 catalogRef 时不该有档位（缺口形状）: %s", body)
	}
	// 传 catalogRef=deepseek/deepseek-flash：档位表按正典补上，请求体带 reasoning_effort=low。
	chat, err := reg.GetFor(context.Background(), "k2", "ubadf7402b45a/deepseek-flash", env, "low", "deepseek/deepseek-flash")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := chat.Model.Chat.Generate(context.Background(), []*schema.Message{{Role: schema.User, Content: "hi"}}); err != nil {
		t.Fatal(err)
	}
	if body := lastBody(t, bodies); !strings.Contains(body, `"reasoning_effort":"low"`) {
		t.Fatalf("catalogRef 补上后请求体应带 low 档: %s", body)
	}
}
