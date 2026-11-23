package runengine

import (
	"strings"
	"testing"
)

// 快闸：不需要 PG/Redis 的 Flow 纯函数测试（施工包 §13.2 对齐）。
// schema 编译/拒绝分支 + canonical compare + NDJSON 帧 — Go 侧的确定性测试。

func TestFlowSchemaCompileOk(t *testing.T) {
	s, err := compileFlowSchema(`{"type":"object","required":["files"],"properties":{"files":{"type":"array","items":{"type":"string"}}}}`)
	if err != nil || s == nil {
		t.Fatalf("compile ok: %v", err)
	}
}

func TestFlowSchemaRejectUnsupported(t *testing.T) {
	for _, raw := range []string{
		`{"type":"string","format":"email"}`,
		`{"type":"string","pattern":"^a"}`,
		`{"type":"string","$ref":"#/x"}`,
		`{"type":"string","allOf":[{"type":"string"}]}`,
		`{"type":"string","customKey":1}`,
	} {
		if _, err := compileFlowSchema(raw); err == nil {
			t.Errorf("should reject %s", raw)
		}
	}
}

func TestFlowSchemaRejectDupKeys(t *testing.T) {
	if _, err := compileFlowSchema(`{"type":"string","type":"number"}`); err == nil {
		t.Fatal("should reject duplicate keys")
	}
}

func TestFlowValidateOk(t *testing.T) {
	s, _ := compileFlowSchema(`{"type":"object","required":["files"],"properties":{"files":{"type":"array","items":{"type":"string"}}}}`)
	if s == nil {
		t.Fatal("schema nil")
	}
	if err := validateFlowSchemaValue(s, map[string]any{"files": []any{"a", "b"}}, 0); err != nil {
		t.Fatalf("validate ok: %v", err)
	}
	if err := validateFlowSchemaValue(s, map[string]any{"files": "not-array"}, 0); err == nil {
		t.Fatal("should reject wrong type")
	}
	if err := validateFlowSchemaValue(s, map[string]any{"other": 1}, 0); err == nil {
		t.Fatal("should reject missing required")
	}
}

func TestFlowCanonicalEqual(t *testing.T) {
	// []map[string]any vs []any (the bug that caused replay_mismatch)
	a := []map[string]any{{"callSeq": float64(1), "kind": "agent"}}
	var b []any = []any{map[string]any{"callSeq": float64(1), "kind": "agent"}}
	if !flowCanonicalEqual(a, b) {
		t.Fatal("canonical equal should handle []map vs []any")
	}
	// Key order difference
	if !flowCanonicalEqual(map[string]any{"a": 1, "b": 2}, map[string]any{"b": 2, "a": 1}) {
		t.Fatal("key order should not matter")
	}
	// Array order matters
	if flowCanonicalEqual([]any{1, 2}, []any{2, 1}) {
		t.Fatal("array order matters")
	}
}

func TestParseStrictJSON(t *testing.T) {
	// 空白前后允许
	v, kind, err := parseStrictJSONText("  {\"a\":1}  ", 32)
	if err != nil || kind != "" || v == nil {
		t.Fatalf("ok: %v %v %v", v, kind, err)
	}
	// 第二个 JSON 值拒绝
	if _, _, err := parseStrictJSONText(`{"a":1} trailing`, 32); err == nil {
		t.Fatal("should reject trailing")
	}
	// NaN 拒绝
	if _, _, err := parseStrictJSONText(`NaN`, 32); err == nil {
		t.Fatal("should reject NaN")
	}
	// 代码围栏拒绝
	if _, _, err := parseStrictJSONText("```json\n{\"a\":1}\n```", 32); err == nil {
		t.Fatal("should reject code fence")
	}
}

func TestFlowStartFlowValidation(t *testing.T) {
	// 允许
	if r := validateStartFlowArgs(startFlowArgs{Goal: "x", Script: "return 1;", AllowAgents: []string{"researcher"}}); r != "" {
		t.Fatalf("ok rejected: %s", r)
	}
	// goal 空
	if r := validateStartFlowArgs(startFlowArgs{Script: "return 1;", AllowAgents: []string{"r"}}); r == "" {
		t.Fatal("should reject empty goal")
	}
	// allowAgents 空
	if r := validateStartFlowArgs(startFlowArgs{Goal: "x", Script: "s", AllowAgents: nil}); r == "" {
		t.Fatal("should reject empty allowAgents")
	}
	// 重复名字
	if r := validateStartFlowArgs(startFlowArgs{Goal: "x", Script: "s", AllowAgents: []string{"r", "r"}}); r == "" {
		t.Fatal("should reject dup agents")
	}
}

// 施工包 §9.1：outputSchema 存在时，子 Agent 的系统指令末尾必须带上 schema 与
// “严格 JSON、不要代码围栏”的硬约束。回归 fl_01M7YS89A78JXPG6RHZ75D9273：
// researcher 返回 ```json 围栏，说明只靠脚本 prompt 的“只输出 JSON”不够。
func TestFlowInstructionWithOutputSchema(t *testing.T) {
	opts := `{"agent":"researcher","outputSchema":{"type":"object","required":["summary"],"properties":{"summary":{"type":"string"}}}}`
	got := flowInstructionWithOutputSchema("基础指令", opts)
	if !strings.HasPrefix(got, "基础指令") {
		t.Fatalf("must keep original instruction, got %q", got)
	}
	for _, want := range []string{"不要使用 Markdown 代码围栏", "```json", `"summary"`, "JSON Schema:"} {
		if !strings.Contains(got, want) {
			t.Fatalf("instruction missing %q: %s", want, got)
		}
	}
	// 没有 schema / outputSchema=null / options 非法：原样返回，不改变无 schema 行为。
	for _, raw := range []string{``, `{}`, `{"outputSchema":null}`, `not-json`} {
		if got := flowInstructionWithOutputSchema("基础指令", raw); got != "基础指令" {
			t.Fatalf("options %q must not change instruction, got %q", raw, got)
		}
	}
}
