package flow

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cloudwego/eino/components/model"
	"github.com/cloudwego/eino/schema"

	"yk-tako-eino/internal/runengine"
)

type flowAgentFakeStore struct {
	mu          sync.Mutex
	bootstrap   json.RawMessage
	cancel      bool
	cancelCalls int
	completions []flowAgentCompletion
	consumed    []int64
	material    []int64
	receipts    []FlowModelUsageReceipt
	locked      []string
	consumeErr  error
	materialErr error
}

func (s *flowAgentFakeStore) Bootstrap(context.Context) (json.RawMessage, error) {
	return s.bootstrap, nil
}
func (s *flowAgentFakeStore) CheckCancel(context.Context) (bool, string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cancelCalls++
	return s.cancel, "test cancellation", nil
}
func (s *flowAgentFakeStore) Complete(_ context.Context, in flowAgentCompletion) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.completions = append(s.completions, in)
	return nil
}
func (s *flowAgentFakeStore) RecordReceipt(_ context.Context, r FlowModelUsageReceipt, _ string, _ map[string]any) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.receipts = append(s.receipts, r)
	return nil
}
func (s *flowAgentFakeStore) RecordEvent(context.Context, string, string, map[string]any) error {
	return nil
}
func (s *flowAgentFakeStore) Heartbeat(context.Context, string, int, string) error { return nil }
func (s *flowAgentFakeStore) ConsumeStorage(_ context.Context, n int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.consumed = append(s.consumed, n)
	return s.consumeErr
}
func (s *flowAgentFakeStore) MaterializeStorage(_ context.Context, n int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.material = append(s.material, n)
	return s.materialErr
}
func (s *flowAgentFakeStore) LockFile(_ context.Context, path string) (func(), error) {
	s.mu.Lock()
	s.locked = append(s.locked, path)
	s.mu.Unlock()
	return func() {}, nil
}

type flowAgentFakeModel struct {
	mu        sync.Mutex
	content   string
	err       error
	tools     []*schema.ToolInfo
	generated int
}

func (m *flowAgentFakeModel) Generate(context.Context, []*schema.Message, ...model.Option) (*schema.Message, error) {
	m.mu.Lock()
	m.generated++
	m.mu.Unlock()
	if m.err != nil {
		return nil, m.err
	}
	return &schema.Message{Role: schema.Assistant, Content: m.content}, nil
}
func (m *flowAgentFakeModel) Stream(ctx context.Context, in []*schema.Message, opts ...model.Option) (*schema.StreamReader[*schema.Message], error) {
	msg, err := m.Generate(ctx, in, opts...)
	if err != nil {
		return nil, err
	}
	return schema.StreamReaderFromArray([]*schema.Message{msg}), nil
}
func (m *flowAgentFakeModel) WithTools(tools []*schema.ToolInfo) (model.ToolCallingChatModel, error) {
	m.mu.Lock()
	m.tools = append([]*schema.ToolInfo(nil), tools...)
	m.mu.Unlock()
	return m, nil
}
func (m *flowAgentFakeModel) BindTools(tools []*schema.ToolInfo) error {
	m.mu.Lock()
	m.tools = append([]*schema.ToolInfo(nil), tools...)
	m.mu.Unlock()
	return nil
}
func (*flowAgentFakeModel) GetType() string { return "FlowAgentFake" }

func flowAgentTestFixture(t *testing.T) (flowAgentEnv, flowAgentBootstrap, *flowAgentFakeStore) {
	t.Helper()
	root := t.TempDir()
	callRoot := filepath.Join(root, "runtime", "flows", "fl_test", "fx_test", "calls", "fc_test")
	identity, _ := json.Marshal(FlowTicketIdentity{TenantID: "t_test", CallID: "fc_test", ExecutionID: "fx_test", PGID: 123, Nonce: "nonce"})
	env := flowAgentEnv{CallID: "fc_test", ExecutionID: "fx_test", RoleDSN: "postgres://secret@localhost/db",
		WorkspaceRoot: root, CallRoot: callRoot, ProxySocket: filepath.Join(callRoot, "model.sock"),
		AgentName: "coder", Ticket: "v1." + base64.RawURLEncoding.EncodeToString(identity) + ".signature"}
	allow := []string{"read_file", "write_file", "edit_file", "get_time", "bash"}
	frozen := flowAgentFrozenAgent{V: 1, ID: "agent_test", Source: "default", Name: env.AgentName,
		Spec:     runengine.AgentSpec{Name: env.AgentName, Description: "test", Tools: &allow, Model: "test/model", Prompt: "test instruction"},
		ModelRef: "test/model", Protocol: "openai"}
	frozenRaw, err := json.Marshal(frozen)
	if err != nil {
		t.Fatal(err)
	}
	boot := flowAgentBootstrap{TenantID: "t_test", FlowID: "fl_test", ExecutionID: env.ExecutionID, CallID: env.CallID,
		CallSeq: 1, Key: "work", Phase: "work", AgentName: env.AgentName, WorkspaceRoot: root,
		ContentRoot: filepath.Join(root, "content"), CallRoot: callRoot, AgentSnapshot: frozenRaw,
		OutputSchema: json.RawMessage(`{"type":"object","required":["ok"],"properties":{"ok":{"type":"boolean"}}}`),
		Prompt:       "do the work", ModelRounds: 3, ReservedBytes: 1 << 20, ScriptSHA256: strings.Repeat("a", 64),
		FlowStatus: FlowStatusRunning, ExecutionStatus: FlowExecutionRunning}
	raw, err := json.Marshal(boot)
	if err != nil {
		t.Fatal(err)
	}
	return env, boot, &flowAgentFakeStore{bootstrap: raw}
}

func flowAgentTestFactory(chat model.ToolCallingChatModel) flowAgentModelFactory {
	return func(context.Context, flowAgentBootstrap, flowAgentFrozenAgent, flowAgentEnv, flowAgentStore) (model.ToolCallingChatModel, error) {
		return chat, nil
	}
}

func TestFlowAgentBirthEnvironmentRequired(t *testing.T) {
	_, err := readFlowAgentEnv([]string{"TAKO_FLOW_CALL_ID=fc_test"})
	if err == nil || !strings.Contains(err.Error(), "missing birth environment") {
		t.Fatalf("missing identity must fail before connecting: %v", err)
	}
	env, _, _ := flowAgentTestFixture(t)
	values := []string{"TAKO_FLOW_CALL_ID=" + env.CallID, "TAKO_FLOW_EXECUTION_ID=" + env.ExecutionID,
		"TAKO_FLOW_BOOTSTRAP_DSN=" + env.RoleDSN, "TAKO_FLOW_WORKSPACE_ROOT=" + env.WorkspaceRoot,
		"TAKO_FLOW_CALL_ROOT=" + env.CallRoot, "TAKO_FLOW_PROXY_SOCKET=" + env.ProxySocket,
		"TAKO_FLOW_AGENT_NAME=" + env.AgentName, flowCallTicketEnv + "=" + env.Ticket}
	got, err := readFlowAgentEnv(values)
	if err != nil || got.Ticket != env.Ticket {
		t.Fatalf("read birth environment: %v", err)
	}
	values[len(values)-1] = flowCallTicketEnv + "=invalid"
	if _, err = readFlowAgentEnv(values); err == nil || strings.Contains(err.Error(), env.Ticket) {
		t.Fatalf("ticket format error must not echo ticket: %v", err)
	}
}

func TestFlowAgentRejectsBootstrapIdentityMismatch(t *testing.T) {
	env, boot, store := flowAgentTestFixture(t)
	boot.CallID = "fc_other"
	raw, _ := json.Marshal(boot)
	store.bootstrap = raw
	err := runFlowAgent(context.Background(), env, store, flowAgentTestFactory(&flowAgentFakeModel{content: `{"ok":true}`}))
	if err == nil || !strings.Contains(err.Error(), "identity") {
		t.Fatalf("identity mismatch: %v", err)
	}
	if len(store.completions) != 0 {
		t.Fatal("unverified bootstrap must not write a terminal state")
	}
}

func TestFlowAgentRejectsTicketIdentityMismatch(t *testing.T) {
	env, _, store := flowAgentTestFixture(t)
	identity, _ := json.Marshal(FlowTicketIdentity{TenantID: "t_other", CallID: env.CallID, ExecutionID: env.ExecutionID, PGID: 123, Nonce: "nonce"})
	env.Ticket = "v1." + base64.RawURLEncoding.EncodeToString(identity) + ".signature"
	chat := &flowAgentFakeModel{content: `{"ok":true}`}
	err := runFlowAgent(context.Background(), env, store, flowAgentTestFactory(chat))
	if err == nil || !strings.Contains(err.Error(), "ticket identity") {
		t.Fatalf("ticket/bootstrap mismatch: %v", err)
	}
	if chat.generated != 0 || len(store.completions) != 0 {
		t.Fatal("unverified ticket reached the model or wrote a terminal state")
	}
}

func TestFlowAgentRejectsNonCanonicalCallRoot(t *testing.T) {
	env, boot, store := flowAgentTestFixture(t)
	env.CallRoot = filepath.Join(env.WorkspaceRoot, "runtime", "flows", boot.FlowID, boot.ExecutionID, "calls", "other")
	boot.CallRoot = env.CallRoot
	raw, _ := json.Marshal(boot)
	store.bootstrap = raw
	err := runFlowAgent(context.Background(), env, store, flowAgentTestFactory(&flowAgentFakeModel{content: `{"ok":true}`}))
	if err == nil || !strings.Contains(err.Error(), "call root is not canonical") {
		t.Fatalf("noncanonical call root: %v", err)
	}
	if len(store.completions) != 0 {
		t.Fatal("noncanonical call root wrote a terminal state")
	}
}

func TestFlowAgentRequiresFrozenProtocol(t *testing.T) {
	env, boot, store := flowAgentTestFixture(t)
	var frozen flowAgentFrozenAgent
	if err := json.Unmarshal(boot.AgentSnapshot, &frozen); err != nil {
		t.Fatal(err)
	}
	frozen.Protocol = ""
	raw, _ := json.Marshal(frozen)
	boot.AgentSnapshot = raw
	bootstrap, _ := json.Marshal(boot)
	store.bootstrap = bootstrap
	err := runFlowAgent(context.Background(), env, store, flowAgentTestFactory(&flowAgentFakeModel{content: `{"ok":true}`}))
	if err == nil || !strings.Contains(err.Error(), "protocol") {
		t.Fatalf("missing protocol must not be guessed: %v", err)
	}
}

func TestFlowAgentToolPoolBoundary(t *testing.T) {
	env, boot, store := flowAgentTestFixture(t)
	frozen, err := boot.validate(env)
	if err != nil {
		t.Fatal(err)
	}
	pool, err := flowAgentToolPool(context.Background(), boot, frozen, env, store)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{"read_file": true, "write_file": true, "edit_file": true, "get_time": true, "bash": true}
	if len(pool) != len(want) {
		t.Fatalf("got %d tools, want %d", len(pool), len(want))
	}
	forbidden := map[string]bool{"memory": true, "skills": true, "mcp": true, "bash_output": true, "stop_bash": true, "start_flow": true, "delegate_task": true}
	for _, item := range pool {
		info, infoErr := item.Info(context.Background())
		if infoErr != nil || !want[info.Name] || forbidden[info.Name] {
			t.Fatalf("unexpected tool %q: %v", info.Name, infoErr)
		}
	}
	withHostTools := []string{"read_file", "write_file", "edit_file", "get_time", "bash", "bash_output", "stop_bash"}
	frozen.Spec.Tools = &withHostTools
	pool, err = flowAgentToolPool(context.Background(), boot, frozen, env, store)
	if err != nil {
		t.Fatal(err)
	}
	if len(pool) != len(want) {
		t.Fatalf("host-only tools changed Flow pool size: got %d want %d", len(pool), len(want))
	}
	// web_search 已在 Flow 基座（95-flow-net-hitl）；显式白名单选它应当成功。
	netOnly := []string{"web_search", "web_fetch"}
	frozen.Spec.Tools = &netOnly
	pool, err = flowAgentToolPool(context.Background(), boot, frozen, env, store)
	if err != nil || len(pool) != 2 {
		t.Fatalf("Flow base must expose web_search/web_fetch: err=%v len=%d", err, len(pool))
	}
	unknown := []string{"not_a_real_tool"}
	frozen.Spec.Tools = &unknown
	if _, err = flowAgentToolPool(context.Background(), boot, frozen, env, store); err == nil {
		t.Fatal("a policy must not add a tool outside the Flow base")
	}
}

func TestStripJSONFence(t *testing.T) {
	cases := []struct {
		in   string
		want string
		ok   bool
	}{
		{`{"ok":true}`, "", false},
		{"```json\n{\"ok\":true}\n```", `{"ok":true}`, true},
		{"```\n{\"ok\":true}\n```", `{"ok":true}`, true},
		{"```json\nnot json\n```", "", false},
		{"  ```JSON\n{\"a\":1}\n```  ", `{"a":1}`, true},
	}
	for _, c := range cases {
		got, ok := stripJSONFence([]byte(c.in))
		if ok != c.ok || (ok && string(got) != c.want) {
			t.Fatalf("stripJSONFence(%q) = %q,%v want %q,%v", c.in, got, ok, c.want, c.ok)
		}
	}
}

func TestFlowAgentRejectsNonJSONWithRawSideFile(t *testing.T) {
	env, _, store := flowAgentTestFixture(t)
	chat := &flowAgentFakeModel{content: "这里不是 JSON，只是一段说明。"}
	err := runFlowAgent(context.Background(), env, store, flowAgentTestFactory(chat))
	if err == nil || !errors.Is(err, errFlowAgentResultNotJSON) {
		t.Fatalf("want result_not_json wrap, got %v", err)
	}
	if len(store.completions) != 1 || store.completions[0].Status != "failed" || store.completions[0].ErrorCode != "result_not_json" {
		t.Fatalf("completion = %+v", store.completions)
	}
	raw, readErr := os.ReadFile(filepath.Join(env.CallRoot, flowAgentFinalRawName))
	if readErr != nil || !strings.Contains(string(raw), "不是 JSON") {
		t.Fatalf("final.raw.txt missing or wrong: %q err=%v", raw, readErr)
	}
	if _, statErr := os.Stat(filepath.Join(env.CallRoot, flowAgentResultName)); !os.IsNotExist(statErr) {
		t.Fatal("invalid JSON must not write result.json")
	}
}

func TestFlowAgentStripsJSONFenceBeforeSchema(t *testing.T) {
	env, _, store := flowAgentTestFixture(t)
	chat := &flowAgentFakeModel{content: "```json\n{\"ok\":true}\n```"}
	if err := runFlowAgent(context.Background(), env, store, flowAgentTestFactory(chat)); err != nil {
		t.Fatal(err)
	}
	if len(store.completions) != 1 || store.completions[0].Status != "succeeded" {
		t.Fatalf("fenced JSON must succeed after strip: %+v", store.completions)
	}
	raw, err := os.ReadFile(filepath.Join(env.CallRoot, flowAgentResultName))
	if err != nil || string(raw) != `{"ok":true}` {
		t.Fatalf("result must be stripped JSON, got %q err=%v", raw, err)
	}
}

func TestFlowAgentResultPathAndCompletion(t *testing.T) {
	env, _, store := flowAgentTestFixture(t)
	chat := &flowAgentFakeModel{content: `{"ok":true}`}
	if err := runFlowAgent(context.Background(), env, store, flowAgentTestFactory(chat)); err != nil {
		t.Fatal(err)
	}
	if len(store.completions) != 1 {
		t.Fatalf("completions = %d, want 1", len(store.completions))
	}
	completion := store.completions[0]
	wantPath := "runtime/flows/fl_test/fx_test/calls/fc_test/result.json"
	if completion.Status != "succeeded" || completion.ResultPath != wantPath || completion.ResultBytes != int64(len(`{"ok":true}`)) {
		t.Fatalf("unexpected completion: %+v", completion)
	}
	sum := sha256.Sum256([]byte(`{"ok":true}`))
	if completion.ResultSHA256 != hex.EncodeToString(sum[:]) {
		t.Fatalf("wrong result hash: %+v", completion)
	}
	raw, err := os.ReadFile(filepath.Join(env.CallRoot, flowAgentResultName))
	if err != nil || string(raw) != `{"ok":true}` {
		t.Fatalf("result bytes = %q, err = %v", raw, err)
	}
	if store.cancelCalls < 1 || len(store.consumed) == 0 || len(store.material) == 0 {
		t.Fatalf("cancel/storage chain missing: cancel=%d consume=%v material=%v", store.cancelCalls, store.consumed, store.material)
	}
}

func TestFlowAgentResultQuotaFailureDoesNotWrite(t *testing.T) {
	env, _, store := flowAgentTestFixture(t)
	store.consumeErr = errors.New("quota exhausted")
	err := runFlowAgent(context.Background(), env, store, flowAgentTestFactory(&flowAgentFakeModel{content: `{"ok":true}`}))
	if err == nil {
		t.Fatal("quota exhaustion must fail the call")
	}
	if _, statErr := os.Stat(filepath.Join(env.CallRoot, flowAgentResultName)); !os.IsNotExist(statErr) {
		t.Fatalf("result was written before quota admission: %v", statErr)
	}
	if len(store.completions) != 1 || store.completions[0].Status != "failed" {
		t.Fatalf("quota failure was not finalized: %+v", store.completions)
	}
}

func TestFlowAgentBashForegroundSpillAndMinimalEnvironment(t *testing.T) {
	env, boot, store := flowAgentTestFixture(t)
	if err := os.MkdirAll(env.CallRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	wantRoot, err := filepath.EvalSymlinks(env.CallRoot)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv(flowCallTicketEnv, "ticket-must-not-leak")
	t.Setenv("TAKO_FLOW_BOOTSTRAP_DSN", "dsn-must-not-leak")
	ctx := runengine.WithNoteBox(context.Background(), runengine.NewNoteBox("", runengine.RunID(env.CallID), 0))
	command := `test "$(pwd -P)" = ` + strconv.Quote(wantRoot) + ` || exit 8; printf 'stdout-bytes'; printf 'stderr-bytes' >&2; if [ "${TAKO_FLOW_CALL_TICKET+x}" = x ] || [ "${TAKO_FLOW_BOOTSTRAP_DSN+x}" = x ]; then exit 9; fi`
	out, err := runFlowAgentBash(ctx, boot, store, command)
	if err != nil || !strings.Contains(out, "退出码：0") {
		t.Fatalf("foreground bash: %q, %v", out, err)
	}
	dir := filepath.Join(env.CallRoot, ".tako", "bash", env.CallID)
	for name, want := range map[string]string{"1.out": "stdout-bytes", "1.err": "stderr-bytes"} {
		raw, readErr := os.ReadFile(filepath.Join(dir, name))
		if readErr != nil || string(raw) != want {
			t.Fatalf("%s = %q, %v; want %q", name, raw, readErr, want)
		}
	}
	var consumed int64
	for _, n := range store.consumed {
		consumed += n
	}
	if consumed != int64(len("stdout-bytes")+len("stderr-bytes")) || len(store.material) != 1 || store.material[0] != consumed {
		t.Fatalf("bash storage chain: consumed=%v material=%v", store.consumed, store.material)
	}
}

func TestFlowAgentFailedCompletionAndCancellation(t *testing.T) {
	env, _, store := flowAgentTestFixture(t)
	store.cancel = true
	chat := &flowAgentFakeModel{content: `{"ok":true}`}
	if err := runFlowAgent(context.Background(), env, store, flowAgentTestFactory(chat)); err == nil {
		t.Fatal("cancelled call must fail")
	}
	if chat.generated != 0 {
		t.Fatal("cancelled call reached the model")
	}
	if len(store.completions) != 1 || store.completions[0].Status != "failed" || store.completions[0].ErrorCode == "" || store.completions[0].ErrorMessage == "" {
		t.Fatalf("missing failed completion: %+v", store.completions)
	}
	if strings.Contains(store.completions[0].ErrorMessage, env.RoleDSN) || strings.Contains(store.completions[0].ErrorMessage, env.Ticket) {
		t.Fatal("terminal error leaked birth secrets")
	}
}

type flowAgentRoundTripperFunc func(*http.Request) (*http.Response, error)

func (f flowAgentRoundTripperFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestFlowAgentHTTPTransportReceiptAndStreamUsage(t *testing.T) {
	store := &flowAgentFakeStore{}
	receipt, err := NewFlowModelUsageReceipt("t_test", "fc_test", "model", 1, 7, 3, true, "request", time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	encoded := base64.RawURLEncoding.EncodeToString(mustFlowAgentJSON(t, receipt))
	var captured map[string]any
	transport := &flowAgentHTTPTransport{protocol: "openai", tenantID: "t_test", callID: "fc_test", model: "model", ticket: "v1.secret.signature", store: store}
	transport.base = flowAgentRoundTripperFunc(func(req *http.Request) (*http.Response, error) {
		if req.Header.Get("Authorization") != "Bearer v1.secret.signature" {
			t.Fatal("ticket not sent as bearer authorization")
		}
		if err := json.NewDecoder(req.Body).Decode(&captured); err != nil {
			t.Fatal(err)
		}
		return &http.Response{StatusCode: 200, Header: make(http.Header), Trailer: http.Header{
			"X-Tako-Flow-Receipt": []string{encoded}, "X-Tako-Flow-Receipt-Signature": []string{"signature"},
		}, Body: io.NopCloser(strings.NewReader(`data: {}\n\ndata: [DONE]\n\n`))}, nil
	})
	req, _ := http.NewRequestWithContext(context.Background(), http.MethodPost, "http://localhost/v1/chat/completions", strings.NewReader(`{"model":"model","stream":true}`))
	resp, err := transport.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadAll(resp.Body); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	options, _ := captured["stream_options"].(map[string]any)
	if options["include_usage"] != true {
		t.Fatalf("stream usage not requested: %#v", captured)
	}
	if len(store.receipts) != 1 || store.receipts[0].ReceiptID != receipt.ReceiptID {
		t.Fatalf("receipt not retried after EOF: %+v", store.receipts)
	}
}

func mustFlowAgentJSON(t *testing.T, value any) []byte {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestFlowAgentFakeModelErrorDoesNotLeakSecrets(t *testing.T) {
	env, _, store := flowAgentTestFixture(t)
	chat := &flowAgentFakeModel{err: errors.New("401 Unauthorized: provider saw " + env.Ticket + " " + env.RoleDSN)}
	err := runFlowAgent(context.Background(), env, store, flowAgentTestFactory(chat))
	if err == nil || strings.Contains(err.Error(), env.Ticket) || strings.Contains(err.Error(), env.RoleDSN) {
		t.Fatalf("unsafe model error: %v", err)
	}
	if !strings.Contains(err.Error(), "401 Unauthorized") || !strings.Contains(err.Error(), "[redacted]") {
		t.Fatalf("public failure lost provider reason: %v", err)
	}
	if len(store.completions) != 1 || store.completions[0].Status != "failed" || store.completions[0].ErrorCode != "agent_failed" {
		t.Fatalf("model failure was not finalized: %+v", store.completions)
	}
	got := store.completions[0].ErrorMessage
	if strings.Contains(got, env.Ticket) || strings.Contains(got, env.RoleDSN) {
		t.Fatalf("terminal error leaked birth secrets: %q", got)
	}
	if !strings.Contains(got, "401 Unauthorized") || !strings.Contains(got, "[redacted]") {
		t.Fatalf("terminal error_message missing public reason: %q", got)
	}
}
