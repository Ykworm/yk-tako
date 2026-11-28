package runengine

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"yk-tako-eino/internal/flowhost"
)

type hostSession struct {
	root       string
	stdin      *io.PipeWriter
	stdout     *io.PipeReader
	frames     []map[string]any
	callFrames []flowhost.CallFrame
}

type callBehavior func(*hostSession, flowhost.CallFrame) error

func newHostSession(t *testing.T, script string, behavior callBehavior) (*hostSession, error) {
	t.Helper()
	root := t.TempDir()
	executionDir := filepath.Join(root, "runtime", "flows", "fl_test", "fe_test")
	if err := os.MkdirAll(filepath.Join(executionDir, "host", "tmp"), 0o700); err != nil {
		t.Fatal(err)
	}
	stdinR, stdinW := io.Pipe()
	stdoutR, stdoutW := io.Pipe()
	var stderr bytes.Buffer
	session := &hostSession{root: root, stdin: stdinW, stdout: stdoutR}
	execute := flowhost.ExecuteFrame{
		V: 1, Op: "execute", FlowID: "fl_test", ExecutionID: "fe_test", AttemptID: "fa_test",
		Script: script, Args: map[string]any{}, MaxConcurrentCalls: 8,
		AllowAgents: []string{"researcher"}, ProjectRoot: root,
	}
	done := make(chan error, 1)
	go func() {
		done <- RunFlowHost(stdinR, stdoutW, &stderr)
		_ = stdoutW.Close()
	}()
	encoder := json.NewEncoder(stdinW)
	if err := encoder.Encode(execute); err != nil {
		t.Fatal(err)
	}
	decoder := json.NewDecoder(bufio.NewReader(stdoutR))
	readFrame := func() (map[string]any, error) {
		var frame map[string]any
		err := decoder.Decode(&frame)
		if err == nil {
			session.frames = append(session.frames, frame)
		}
		return frame, err
	}
	ready, err := readFrame()
	if err != nil {
		_ = stdinW.Close()
		return nil, fmt.Errorf("read ready: %w (%s)", err, stderr.String())
	}
	if ready["op"] != "ready" {
		t.Fatalf("first frame = %#v, want ready", ready)
	}
	for {
		frame, err := readFrame()
		if err != nil {
			_ = stdinW.Close()
			select {
			case hostErr := <-done:
				return session, hostErr
			case <-time.After(2 * time.Second):
				t.Fatalf("host did not exit: %s", stderr.String())
			}
		}
		switch frame["op"] {
		case "call":
			var call flowhost.CallFrame
			raw, _ := json.Marshal(frame)
			if err := json.Unmarshal(raw, &call); err != nil {
				t.Fatal(err)
			}
			session.callFrames = append(session.callFrames, call)
			if behavior != nil {
				if err := behavior(session, call); err != nil {
					_ = stdinW.Close()
					return session, err
				}
			}
		case "settled":
			_ = stdinW.Close()
			select {
			case hostErr := <-done:
				return session, hostErr
			case <-time.After(2 * time.Second):
				t.Fatalf("host did not exit after settled: %s", stderr.String())
			}
		}
	}
}

func (s *hostSession) send(frame any) error {
	return json.NewEncoder(s.stdin).Encode(frame)
}

func (s *hostSession) result(seq int, callID, status string) error {
	path := ""
	if status == "succeeded" {
		path = fmt.Sprintf("runtime/flows/fl_test/fe_test/calls/%s/result.json", callID)
		dir := filepath.Join(s.root, "runtime", "flows", "fl_test", "fe_test", "calls", callID)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(dir, "result.json"), []byte(strconv.Quote(callID)), 0o600); err != nil {
			return err
		}
	}
	var wireError *flowhost.FlowError
	if status != "succeeded" {
		wireError = &flowhost.FlowError{Code: "model_failed", Message: "fake failure"}
	}
	return s.send(flowhost.CallResultFrame{
		V: 1, Op: "call_result", RequestID: currentCallRequest(s), CallID: callID,
		Seq: seq, Status: status, ResultPath: path, Value: json.RawMessage("null"), Error: wireError,
	})
}

func currentCallRequest(s *hostSession) string {
	if len(s.callFrames) == 0 {
		return ""
	}
	return s.callFrames[len(s.callFrames)-1].RequestID
}

func TestFlowHostABCStopsBeforeCAfterBFails(t *testing.T) {
	script := `
a = agent("prompt A", agent="researcher", key="a")
b = agent("prompt B", agent="researcher", key="b")
c = agent("prompt C", agent="researcher", key="c")
result = [a, b, c]
`
	session, err := newHostSession(t, script, func(s *hostSession, call flowhost.CallFrame) error {
		status := "succeeded"
		if call.Key == "b" {
			status = "failed"
		}
		return s.result(call.Seq, "fc_"+call.Key, status)
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(session.callFrames) != 2 {
		t.Fatalf("got %d call frames, want A and B only", len(session.callFrames))
	}
	if session.callFrames[0].Key != "a" || session.callFrames[1].Key != "b" {
		t.Fatalf("unexpected calls: %#v", session.callFrames)
	}
	if got := readJSONFile(t, filepath.Join(session.root, "runtime/flows/fl_test/fe_test/calls/fc_a/result.json")); got != `"fc_a"` {
		t.Fatalf("A result was not preserved: %s", got)
	}
	settled := lastFrame(t, session, "settled")
	if settled["status"] != "failed" || settled["resultPath"] != nil {
		t.Fatalf("unexpected settled frame: %#v", settled)
	}
	if _, err := os.Stat(filepath.Join(session.root, "runtime/flows/fl_test/fe_test/host/tmp/final.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("failed execution wrote final.json: %v", err)
	}
}

func TestFlowHostMapAgentAcceptsWholeGroupAndReturnsInputOrder(t *testing.T) {
	script := `
values = map_agent(["one", "two", "three"], agent="researcher", concurrency=3)
out = []
for v in values:
    out.append(v["value"])
result = out
`
	var group flowhost.CallFrame
	session, err := newHostSession(t, script, func(s *hostSession, call flowhost.CallFrame) error {
		group = call
		if len(call.Items) != 3 {
			t.Fatalf("map group has %d items, want 3", len(call.Items))
		}
		for i := 2; i >= 0; i-- {
			if err := s.send(flowhost.AcceptedFrame{V: 1, Op: "accepted", RequestID: call.RequestID, CallID: fmt.Sprintf("fc_%d", i+1), Seq: i + 1}); err != nil {
				return err
			}
		}
		for _, seq := range []int{3, 1, 2} {
			if err := s.result(seq, fmt.Sprintf("fc_%d", seq), "succeeded"); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(session.callFrames) != 1 || len(group.Items) != 3 || group.Concurrency != 3 {
		t.Fatalf("group was not sent atomically: %#v", session.callFrames)
	}
	final := readJSONFile(t, filepath.Join(session.root, "runtime/flows/fl_test/fe_test/host/tmp/final.json"))
	if final != `["fc_1","fc_2","fc_3"]` {
		t.Fatalf("map results not in input order: %s", final)
	}
}

func TestFlowHostAgentThenMapAgentKeepsExecutionSeq(t *testing.T) {
	script := `
plan = agent("plan", agent="researcher")
values = map_agent(["one", "two"], agent="researcher", concurrency=2)
result = {"plan": plan, "firstCallSeq": values[0]["callSeq"], "secondCallSeq": values[1]["callSeq"], "firstValue": values[0]["value"]}
`
	session, err := newHostSession(t, script, func(s *hostSession, call flowhost.CallFrame) error {
		if len(call.Items) == 0 {
			if call.Seq != 1 {
				t.Fatalf("direct call seq = %d, want 1", call.Seq)
			}
			if err := s.send(flowhost.AcceptedFrame{V: 1, Op: "accepted", RequestID: call.RequestID, CallID: "fc_plan", Seq: 1}); err != nil {
				return err
			}
			return s.result(1, "fc_plan", "succeeded")
		}
		if call.Seq != 2 || len(call.Items) != 2 || call.Items[0].Seq != 2 || call.Items[1].Seq != 3 {
			t.Fatalf("map group seq shape = %#v", call)
		}
		for i, item := range call.Items {
			callID := fmt.Sprintf("fc_map_%d", item.Seq)
			if err := s.send(flowhost.AcceptedFrame{V: 1, Op: "accepted", RequestID: call.RequestID, CallID: callID, Seq: item.Seq}); err != nil {
				return err
			}
			if err := s.result(item.Seq, callID, "succeeded"); err != nil {
				return err
			}
			_ = i
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(session.callFrames) != 2 {
		t.Fatalf("call frames = %d, want direct + map", len(session.callFrames))
	}
	final := readJSONFile(t, filepath.Join(session.root, "runtime/flows/fl_test/fe_test/host/tmp/final.json"))
	var got map[string]any
	if err := json.Unmarshal([]byte(final), &got); err != nil {
		t.Fatalf("final json: %v (%s)", err, final)
	}
	if got["firstCallSeq"] != float64(2) || got["secondCallSeq"] != float64(3) {
		t.Fatalf("callSeq identity lost: %s", final)
	}
	if got["firstValue"] != "fc_map_2" {
		t.Fatalf("map value not aligned: %s", final)
	}
}

func TestFlowHostMapFailureDoesNotExecuteLaterScript(t *testing.T) {
	script := `
values = map_agent(["one", "two"], agent="researcher")
agent("must not run", agent="researcher")
result = values
`
	session, err := newHostSession(t, script, func(s *hostSession, call flowhost.CallFrame) error {
		return s.result(2, "fc_two", "failed")
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(session.callFrames) != 1 {
		t.Fatalf("later script ran after group failure: %d calls", len(session.callFrames))
	}
	if lastFrame(t, session, "settled")["status"] != "failed" {
		t.Fatal("group failure did not settle failed")
	}
}

func TestFlowHostCancelAckAndNoFurtherCall(t *testing.T) {
	script := `
a = agent("first", agent="researcher")
agent("second", agent="researcher")
result = a
`
	session, err := newHostSession(t, script, func(s *hostSession, call flowhost.CallFrame) error {
		return s.send(flowhost.CancelFrame{V: 1, Op: "cancel", Reason: "user_stop"})
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(session.callFrames) != 1 {
		t.Fatalf("call after cancel: %d", len(session.callFrames))
	}
	acks := 0
	for _, frame := range session.frames {
		if frame["op"] == "cancel_ack" {
			acks++
		}
	}
	if acks != 1 {
		t.Fatalf("cancel_ack count = %d, want 1", acks)
	}
}

func TestFlowHostRejectsBadFramesWithoutSettled(t *testing.T) {
	tests := map[string]string{
		"bad json":        `{`,
		"unknown op":      `{"v":1,"op":"bogus"}`,
		"unknown version": `{"v":2,"op":"cancel","reason":"x"}`,
		"duplicate key":   `{"v":1,"op":"cancel","reason":"x","reason":"y"}`,
		"unknown field":   `{"v":1,"op":"cancel","reason":"x","extra":1}`,
		"value injected":  `{"v":1,"op":"call_result","requestId":"hr_1","callId":"fc_1","seq":1,"status":"failed","value":{"secret":1},"error":{"code":"x","message":"y"}}`,
	}
	for name, bad := range tests {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			_ = os.MkdirAll(filepath.Join(root, "runtime/flows/fl_test/fe_test"), 0o700)
			stdinR, stdinW := io.Pipe()
			stdoutR, stdoutW := io.Pipe()
			execute, _ := json.Marshal(flowhost.ExecuteFrame{
				V: 1, Op: "execute", FlowID: "fl_test", ExecutionID: "fe_test", AttemptID: "fa_test",
				Script: `agent("wait", agent="researcher")
result = None`, Args: map[string]any{}, MaxConcurrentCalls: 8,
				AllowAgents: []string{"researcher"}, ProjectRoot: root,
			})
			done := make(chan error, 1)
			var stderr bytes.Buffer
			go func() {
				done <- RunFlowHost(stdinR, stdoutW, &stderr)
				_ = stdoutW.Close()
			}()
			_, _ = stdinW.Write(append(execute, '\n'))
			reader := bufio.NewReader(stdoutR)
			line, err := reader.ReadBytes('\n')
			if err != nil || !bytes.Contains(line, []byte(`"op":"ready"`)) {
				t.Fatalf("ready = %q, %v: %s", line, err, stderr.String())
			}
			line, err = reader.ReadBytes('\n')
			if err != nil || !bytes.Contains(line, []byte(`"op":"call"`)) {
				t.Fatalf("call = %q, %v", line, err)
			}
			_, _ = io.WriteString(stdinW, bad+"\n")
			_ = stdinW.Close()
			select {
			case err := <-done:
				if err == nil {
					t.Fatal("bad frame did not fail Host")
				}
			case <-time.After(2 * time.Second):
				t.Fatal("Host ignored bad frame")
			}
			rest, _ := io.ReadAll(reader)
			if bytes.Contains(rest, []byte(`"op":"settled"`)) {
				t.Fatalf("protocol error emitted settled: %s", rest)
			}
		})
	}
}

func TestFlowHostRejectsOverlongLine(t *testing.T) {
	stdinR, stdinW := io.Pipe()
	_, stdoutW := io.Pipe()
	done := make(chan error, 1)
	go func() { done <- RunFlowHost(stdinR, stdoutW, io.Discard) }()
	_, _ = io.WriteString(stdinW, strings.Repeat("x", flowhost.MaxLineBytes+1)+"\n")
	_ = stdinW.Close()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("overlong line accepted")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("overlong line blocked Host")
	}
}

func TestFlowHostRejectsDuplicateCallResult(t *testing.T) {
	script := `values = map_agent(["one", "two"], agent="researcher")
result = values`
	root := t.TempDir()
	_ = os.MkdirAll(filepath.Join(root, "runtime/flows/fl_test/fe_test"), 0o700)
	stdinR, stdinW := io.Pipe()
	stdoutR, stdoutW := io.Pipe()
	done := make(chan error, 1)
	go func() { done <- RunFlowHost(stdinR, stdoutW, io.Discard) }()
	execute, _ := json.Marshal(flowhost.ExecuteFrame{V: 1, Op: "execute", FlowID: "fl_test", ExecutionID: "fe_test", AttemptID: "fa_test", Script: script, Args: map[string]any{}, MaxConcurrentCalls: 8, AllowAgents: []string{"researcher"}, ProjectRoot: root})
	_, _ = stdinW.Write(append(execute, '\n'))
	reader := bufio.NewReader(stdoutR)
	var callLine []byte
	_, _ = reader.ReadBytes('\n')
	callLine, _ = reader.ReadBytes('\n')
	var call flowhost.CallFrame
	_ = json.Unmarshal(callLine, &call)
	_ = os.MkdirAll(filepath.Join(root, "runtime/flows/fl_test/fe_test/calls/fc_one"), 0o700)
	_ = os.WriteFile(filepath.Join(root, "runtime/flows/fl_test/fe_test/calls/fc_one/result.json"), []byte(`"one"`), 0o600)
	result := flowhost.CallResultFrame{V: 1, Op: "call_result", RequestID: call.RequestID, CallID: "fc_one", Seq: 1, Status: "succeeded", ResultPath: "runtime/flows/fl_test/fe_test/calls/fc_one/result.json", Value: json.RawMessage("null")}
	line, _ := json.Marshal(result)
	_, _ = stdinW.Write(append(line, '\n'))
	_, _ = stdinW.Write(append(line, '\n'))
	_ = stdinW.Close()
	if err := <-done; err == nil {
		t.Fatal("duplicate call_result accepted")
	}
}

func TestFlowHostStrictFinalJSON(t *testing.T) {
	deep32 := strings.Repeat("[", 32) + "null" + strings.Repeat("]", 32)
	deep33 := strings.Repeat("[", 33) + "null" + strings.Repeat("]", 33)
	exactLimit := strings.Repeat("x", flowhost.MaxResultBytes)
	tests := []struct {
		name  string
		value string
		ok    bool
	}{
		{"json null", "null", true},
		{"plain report", "# Report\nfinished", true},
		{"empty", "", false},
		{"whitespace", " \n\t", false},
		{"duplicate key", `{"a":1,"a":2}`, false},
		{"trailing value", `{} {}`, false},
		{"trailing text", `{"a":1} trailing`, false},
		{"depth 32", deep32, true},
		{"depth 33", deep33, false},
		{"exact 256 KiB", exactLimit, true},
		{"over 256 KiB", exactLimit + "x", false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			script := "result = " + strconv.Quote(tc.value)
			session, err := newHostSession(t, script, nil)
			if err != nil {
				t.Fatal(err)
			}
			settled := lastFrame(t, session, "settled")
			if tc.ok {
				if settled["status"] != "succeeded" {
					t.Fatalf("valid final rejected: %#v", settled)
				}
				got := readJSONFile(t, filepath.Join(session.root, "runtime/flows/fl_test/fe_test/host/tmp/final.json"))
				if got != tc.value {
					t.Fatalf("final bytes changed: got %d bytes want %d", len(got), len(tc.value))
				}
			} else if settled["status"] != "failed" {
				t.Fatalf("invalid final accepted: %#v", settled)
			}
		})
	}
}

func TestFlowScriptStaticDialect(t *testing.T) {
	valid := []string{
		"result = None",
		"x = 1\nx = 2\nresult = x",
		"for x in range(3):\n    pass\nresult = x",
		// str 已准入：规划模型常按 Python 习惯写 str(n) 拼提示词。
		"result = str(1)",
		"if True:\n    result = None",
	}
	// A result inside a top-level conditional is deliberately not the one
	// direct assignment required by the contract.
	valid = valid[:4]
	for _, script := range valid {
		if err := flowhost.ValidateFlowScript(script); err != nil {
			t.Errorf("valid script rejected: %v\n%s", err, script)
		}
	}
	invalid := map[string]string{
		"while":              "while True:\n    pass\nresult = None",
		"load":               "load(\"x\", \"y\")\nresult = None",
		"recursion":          "def f():\n    return f()\nresult = f()",
		"indirect recursion": "def f():\n    return g()\ndef g():\n    return f()\nresult = f()",
		"missing result":     "x = 1",
		"double result":      "result = 1\nresult = 2",
		"nested result":      "if True:\n    result = 1",
		"tuple result":       "result, x = 1, 2",
		"extra universe":     "result = min(1, 2)",
		"file builtin":       "result = open(\"x\")",
	}
	for name, script := range invalid {
		t.Run(name, func(t *testing.T) {
			if err := flowhost.ValidateFlowScript(script); err == nil {
				t.Fatalf("invalid script accepted:\n%s", script)
			}
		})
	}
}

func TestFlowHostRejectsAgentAndSchemaBeforeCall(t *testing.T) {
	for name, script := range map[string]string{
		"agent not allowed": `agent("x", agent="coder")
result = None`,
		"unknown schema key": `agent("x", agent="researcher", outputSchema={"$ref":"#/x"})
result = None`,
		"schema type union": `agent("x", agent="researcher", outputSchema={"type":["string","null"]})
result = None`,
		"prompt too long": `agent("` + strings.Repeat("x", flowhost.MaxPromptBytes+1) + `", agent="researcher")
result = None`,
	} {
		t.Run(name, func(t *testing.T) {
			session, err := newHostSession(t, script, nil)
			if err != nil {
				t.Fatal(err)
			}
			if len(session.callFrames) != 0 {
				t.Fatal("invalid call reached Driver")
			}
			if lastFrame(t, session, "settled")["status"] != "failed" {
				t.Fatal("invalid call did not settle failed")
			}
		})
	}
}

// 规划模型曾写出 map_agent(..., label=…) 导致整场 script_error（2026-11-28）。
// 走完整宿主进程：单数参数不得派发 call，settled 文案须可操作。
func TestFlowHostMapAgentSingularLabelRejected(t *testing.T) {
	session, err := newHostSession(t, `
items = map_agent(["p1", "p2"], agent="researcher", label="调研")
result = items
`, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(session.callFrames) != 0 {
		t.Fatalf("singular label= reached Driver with %d call frames", len(session.callFrames))
	}
	settled := lastFrame(t, session, "settled")
	if settled["status"] != "failed" {
		t.Fatalf("settled=%#v, want failed", settled)
	}
	errObj, _ := settled["error"].(map[string]any)
	msg, _ := errObj["message"].(string)
	if !strings.Contains(msg, "map_agent has no singular label=/key=") {
		t.Fatalf("settled error message=%q, want actionable singular-label hint", msg)
	}
}

func TestFlowHostMapAgentLabelsListDispatches(t *testing.T) {
	var group flowhost.CallFrame
	session, err := newHostSession(t, `
items = map_agent(["p1", "p2"], agent="researcher", labels=["调研 A", "调研 B"], keys=["a", "b"])
result = items
`, func(s *hostSession, call flowhost.CallFrame) error {
		group = call
		for _, item := range call.Items {
			callID := fmt.Sprintf("fc_%d", item.Seq)
			if err := s.send(flowhost.AcceptedFrame{
				V: 1, Op: "accepted", RequestID: call.RequestID, Seq: item.Seq, CallID: callID,
			}); err != nil {
				return err
			}
			if err := s.result(item.Seq, callID, "succeeded"); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(session.callFrames) != 1 {
		t.Fatalf("call frames = %d, want 1 map_agent group", len(session.callFrames))
	}
	items := group.Items
	if len(items) != 2 || items[0].Label != "调研 A" || items[1].Label != "调研 B" ||
		items[0].Key != "a" || items[1].Key != "b" {
		t.Fatalf("items key/label = %#v", items)
	}
	if lastFrame(t, session, "settled")["status"] != "succeeded" {
		t.Fatalf("labels= path did not succeed: %#v", lastFrame(t, session, "settled"))
	}
}

func lastFrame(t *testing.T, session *hostSession, op string) map[string]any {
	t.Helper()
	for i := len(session.frames) - 1; i >= 0; i-- {
		if session.frames[i]["op"] == op {
			return session.frames[i]
		}
	}
	t.Fatalf("no %s frame in %#v", op, session.frames)
	return nil
}

func readJSONFile(t *testing.T, filename string) string {
	t.Helper()
	data, err := os.ReadFile(filename)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}
