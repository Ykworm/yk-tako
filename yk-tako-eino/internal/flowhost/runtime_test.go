package flowhost

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"go.starlark.net/starlark"
)

func TestCallSequencesSpanDirectAndGroupCalls(t *testing.T) {
	projectRoot := t.TempDir()
	reader, writer := io.Pipe()
	defer reader.Close()
	defer writer.Close()
	rt := &hostRuntime{
		execute:     ExecuteFrame{FlowID: "fl_test", ExecutionID: "fex_test", AllowAgents: []string{"researcher"}, MaxConcurrentCalls: 8},
		projectRoot: projectRoot,
		out:         writer,
		inputs:      make(chan inputEvent, 16),
		done:        make(chan struct{}),
		pending:     make(map[string]*pendingCall),
		seenResults: make(map[string]bool),
	}
	decoder := json.NewDecoder(reader)

	runCall := func(call func() (starlark.Value, error), wantSeq int, values ...string) starlark.Value {
		t.Helper()
		type result struct {
			value starlark.Value
			err   error
		}
		finished := make(chan result, 1)
		go func() {
			value, err := call()
			finished <- result{value: value, err: err}
		}()
		var frame CallFrame
		if err := decoder.Decode(&frame); err != nil {
			t.Fatalf("decode call frame: %v", err)
		}
		if frame.Seq != wantSeq {
			t.Fatalf("call seq = %d, want %d", frame.Seq, wantSeq)
		}
		callRoot := filepath.Join(projectRoot, "runtime", "flows", "fl_test", "fex_test", "calls")
		for i, value := range values {
			seq := frame.Seq + i
			callID := "fc_" + string(rune('a'+seq-1))
			resultPath := "runtime/flows/fl_test/fex_test/calls/" + callID + "/result.json"
			dir := filepath.Join(callRoot, callID)
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			raw := []byte(value)
			if err := os.WriteFile(filepath.Join(dir, "result.json"), raw, 0o600); err != nil {
				t.Fatal(err)
			}
			rt.inputs <- inputEvent{frame: &AcceptedFrame{RequestID: frame.RequestID, Seq: seq, CallID: callID}}
			rt.inputs <- inputEvent{frame: &CallResultFrame{RequestID: frame.RequestID, Seq: seq, CallID: callID, Status: "succeeded", ResultPath: resultPath, Value: raw}}
		}
		got := <-finished
		if got.err != nil {
			t.Fatalf("call failed: %v", got.err)
		}
		return got.value
	}

	direct := func(prompt string) func() (starlark.Value, error) {
		return func() (starlark.Value, error) {
			return rt.agentBuiltin(nil, starlark.NewBuiltin("agent", rt.agentBuiltin), starlark.Tuple{starlark.String(prompt), starlark.String("researcher")}, nil)
		}
	}
	if got := runCall(direct("first"), 1, `"A"`); got.String() != `"A"` {
		t.Fatalf("first result = %s", got.String())
	}
	if got := runCall(direct("second"), 2, `"B"`); got.String() != `"B"` {
		t.Fatalf("second result = %s", got.String())
	}
	got := runCall(func() (starlark.Value, error) {
		prompts := starlark.NewList([]starlark.Value{starlark.String("third"), starlark.String("fourth")})
		return rt.mapAgentBuiltin(nil, starlark.NewBuiltin("map_agent", rt.mapAgentBuiltin), starlark.Tuple{prompts, starlark.String("researcher")}, nil)
	}, 3, `"C"`, `"D"`)
	list, ok := got.(*starlark.List)
	if !ok || list.Len() != 2 {
		t.Fatalf("group result = %s", got.String())
	}
	for i, wantValue := range []string{`"C"`, `"D"`} {
		dict, ok := list.Index(i).(starlark.IterableMapping)
		if !ok {
			t.Fatalf("group item %d is %T, want dict", i, list.Index(i))
		}
		callSeq, found, err := dict.Get(starlark.String("callSeq"))
		if err != nil || !found {
			t.Fatalf("group item %d missing callSeq: %v", i, err)
		}
		if gotSeq, _ := starlark.AsInt32(callSeq); gotSeq != 3+i {
			t.Fatalf("group item %d callSeq = %v, want %d", i, callSeq, 3+i)
		}
		callID, found, err := dict.Get(starlark.String("callId"))
		if err != nil || !found || callID.String() == `""` {
			t.Fatalf("group item %d missing callId: %v %v", i, callID, err)
		}
		value, found, err := dict.Get(starlark.String("value"))
		if err != nil || !found || value.String() != wantValue {
			t.Fatalf("group item %d value = %v, want %s", i, value, wantValue)
		}
	}
}

// TestMapAgentLabelForms 钉住 map_agent 两种合法标注写法与单数 label= 的拒绝行为。
// 背景：规划模型曾按 agent() 的签名泛化出 map_agent(..., label=…)（2026-11-28 script_error），
// 合法写法只有 labels=/keys= 等长列表与逐项字典两种，此处逐一验证 CallItem 落位。
func TestMapAgentLabelForms(t *testing.T) {
	projectRoot := t.TempDir()
	reader, writer := io.Pipe()
	defer reader.Close()
	defer writer.Close()
	rt := &hostRuntime{
		execute:     ExecuteFrame{FlowID: "fl_test", ExecutionID: "fex_test", AllowAgents: []string{"researcher"}, MaxConcurrentCalls: 8},
		projectRoot: projectRoot,
		out:         writer,
		inputs:      make(chan inputEvent, 16),
		done:        make(chan struct{}),
		pending:     make(map[string]*pendingCall),
		seenResults: make(map[string]bool),
	}
	decoder := json.NewDecoder(reader)

	type result struct {
		value starlark.Value
		err   error
	}
	runGroup := func(prompts starlark.Value, kwargs []starlark.Tuple) CallFrame {
		t.Helper()
		finished := make(chan result, 1)
		go func() {
			value, err := rt.mapAgentBuiltin(nil, starlark.NewBuiltin("map_agent", rt.mapAgentBuiltin),
				starlark.Tuple{prompts, starlark.String("researcher")}, kwargs)
			finished <- result{value: value, err: err}
		}()
		var frame CallFrame
		if err := decoder.Decode(&frame); err != nil {
			t.Fatalf("decode call frame: %v", err)
		}
		for i := range frame.Items {
			seq := frame.Seq + i
			callID := "fc_" + string(rune('a'+seq-1))
			resultPath := "runtime/flows/fl_test/fex_test/calls/" + callID + "/result.json"
			dir := filepath.Join(projectRoot, "runtime", "flows", "fl_test", "fex_test", "calls", callID)
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			raw := []byte(`"ok"`)
			if err := os.WriteFile(filepath.Join(dir, "result.json"), raw, 0o600); err != nil {
				t.Fatal(err)
			}
			rt.inputs <- inputEvent{frame: &AcceptedFrame{RequestID: frame.RequestID, Seq: seq, CallID: callID}}
			rt.inputs <- inputEvent{frame: &CallResultFrame{RequestID: frame.RequestID, Seq: seq, CallID: callID, Status: "succeeded", ResultPath: resultPath, Value: raw}}
		}
		got := <-finished
		if got.err != nil {
			t.Fatalf("map_agent failed: %v", got.err)
		}
		return frame
	}
	assertItem := func(frame CallFrame, i int, wantKey, wantLabel string) {
		t.Helper()
		if frame.Items[i].Key != wantKey {
			t.Fatalf("item %d key = %q, want %q", i, frame.Items[i].Key, wantKey)
		}
		if frame.Items[i].Label != wantLabel {
			t.Fatalf("item %d label = %q, want %q", i, frame.Items[i].Label, wantLabel)
		}
	}

	// 写法一：labels=/keys= 等长列表。
	labels := starlark.NewList([]starlark.Value{starlark.String("调研 A"), starlark.String("调研 B")})
	keys := starlark.NewList([]starlark.Value{starlark.String("research-a"), starlark.String("research-b")})
	prompts := starlark.NewList([]starlark.Value{starlark.String("p1"), starlark.String("p2")})
	frame := runGroup(prompts, []starlark.Tuple{
		{starlark.String("labels"), labels}, {starlark.String("keys"), keys},
	})
	if len(frame.Items) != 2 {
		t.Fatalf("frame items = %d, want 2", len(frame.Items))
	}
	assertItem(frame, 0, "research-a", "调研 A")
	assertItem(frame, 1, "research-b", "调研 B")

	// 写法二：逐项字典，字段只允许 prompt/key/label/schema。
	dictPrompts := starlark.NewList([]starlark.Value{
		newPromptDict(t, "d1", "fix-a", "修复 A"),
		newPromptDict(t, "d2", "fix-b", "修复 B"),
	})
	frame = runGroup(dictPrompts, nil)
	assertItem(frame, 0, "fix-a", "修复 A")
	assertItem(frame, 1, "fix-b", "修复 B")

	// 负面：单数 label= 必须在派发前拒绝，并给出可操作文案（勿只回 Starlark 原错）。
	if _, err := rt.mapAgentBuiltin(nil, starlark.NewBuiltin("map_agent", rt.mapAgentBuiltin),
		starlark.Tuple{prompts, starlark.String("researcher")},
		[]starlark.Tuple{{starlark.String("label"), starlark.String("调研 A")}}); err == nil ||
		!strings.Contains(err.Error(), "map_agent has no singular label=/key=") {
		t.Fatalf("singular label= error = %v, want actionable invalid_call", err)
	}
	if _, err := rt.mapAgentBuiltin(nil, starlark.NewBuiltin("map_agent", rt.mapAgentBuiltin),
		starlark.Tuple{prompts, starlark.String("researcher")},
		[]starlark.Tuple{{starlark.String("key"), starlark.String("k")}}); err == nil ||
		!strings.Contains(err.Error(), "map_agent has no singular label=/key=") {
		t.Fatalf("singular key= error = %v, want actionable invalid_call", err)
	}
}

func newPromptDict(t *testing.T, prompt, key, label string) *starlark.Dict {
	t.Helper()
	d := starlark.NewDict(3)
	for name, value := range map[string]string{"prompt": prompt, "key": key, "label": label} {
		if err := d.SetKey(starlark.String(name), starlark.String(value)); err != nil {
			t.Fatalf("set %s: %v", name, err)
		}
	}
	return d
}
