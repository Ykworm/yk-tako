package config

import "testing"

// MIMO_API_KEY 被 mimo 与 mimo-tokenplan 两个目录条目共享（同 zhipu/volcengine 的多变体共 key 形状）：
// 实例 env 解析不许串——各拿各的 baseURL，厂商级 MIMO_BASE_URL 变量被 siblings 规则忽略。
func TestMimoTokenPlanSiblingResolve(t *testing.T) {
	env := Env{"MIMO_API_KEY": "tp-test"}
	tp, err := ResolveModelWithRef(env, "mimo-tokenplan/mimo-v2.6-flash")
	if err != nil {
		t.Fatal(err)
	}
	if tp.Provider.ID != "mimo-tokenplan" || tp.Provider.BaseURL != "https://token-plan-cn.xiaomimimo.com/v1" {
		t.Fatalf("tokenplan 解析串了: %s %s", tp.Provider.ID, tp.Provider.BaseURL)
	}
	if tp.Provider.APIKey != "tp-test" {
		t.Fatalf("key 没带上: %q", tp.Provider.APIKey)
	}
	std, err := ResolveModelWithRef(env, "mimo/mimo-v2.5")
	if err != nil {
		t.Fatal(err)
	}
	if std.Provider.ID != "mimo" || std.Provider.BaseURL != "https://api.xiaomimimo.com/v1" {
		t.Fatalf("标准版解析串了: %s %s", std.Provider.ID, std.Provider.BaseURL)
	}
	// siblings>1：厂商级 MIMO_BASE_URL 变量被忽略（resolve.go:60 的既有规则），两个条目各用各的目录默认。
	env2 := Env{"MIMO_API_KEY": "tp-test", "MIMO_BASE_URL": "https://should-be-ignored.example/v1"}
	tp2, err := ResolveModelWithRef(env2, "mimo-tokenplan/mimo-v2.6-flash")
	if err != nil {
		t.Fatal(err)
	}
	if tp2.Provider.BaseURL != "https://token-plan-cn.xiaomimimo.com/v1" {
		t.Fatalf("siblings 规则失效，MIMO_BASE_URL 串进了 tokenplan: %s", tp2.Provider.BaseURL)
	}
	// 档位表随解析带出（mimo-tokenplan 的模型有 reasoning）。
	if tp.Reasoning == nil || len(tp.Reasoning.Values) != 4 || tp.Reasoning.Values[0] != "none" {
		t.Fatalf("tokenplan 档位表不对: %+v", tp.Reasoning)
	}
}
