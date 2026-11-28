package runengine

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

type rejectedCallDriverStore struct {
	FlowDriverStore
	exec    FlowDriverExecution
	result  FlowDriverExecutionResult
	settled bool
	events  []map[string]any
}

func (s *rejectedCallDriverStore) AcceptCallGroup(context.Context, FlowDriverExecution, []FlowDriverCallRequest) ([]FlowDriverCall, error) {
	return nil, errors.New("call admission failed before persistence")
}

func (s *rejectedCallDriverStore) MarkFlowSettling(context.Context, string, string, int64) error {
	s.settled = true
	return nil
}

func (s *rejectedCallDriverStore) AppendFlowEvent(_ context.Context, _, _, _, kind, _ string, payload map[string]any) error {
	if kind == "driver_error" {
		s.events = append(s.events, payload)
	}
	return nil
}

func (s *rejectedCallDriverStore) FinishExecution(_ context.Context, result FlowDriverExecutionResult) error {
	s.result = result
	return nil
}

type rejectingCallHost struct {
	frames   chan any
	killed   chan struct{}
	killOnce sync.Once
	cancels  int
	sendErr  error
	sent     []any
}

func (h *rejectingCallHost) Frames() <-chan any { return h.frames }
func (h *rejectingCallHost) Send(frame any) error {
	h.sent = append(h.sent, frame)
	return h.sendErr
}
func (h *rejectingCallHost) Cancel(string) error {
	h.cancels++
	return h.Kill()
}
func (h *rejectingCallHost) Kill() error {
	// 与真实 flowHostProcess.pumpFrames 一致：Wait 返回后 frames 已关闭。
	// drainBufferedHostFrames 靠通道关闭结束；不关就会在读完缓冲后永久阻塞。
	h.killOnce.Do(func() {
		close(h.killed)
		if h.frames != nil {
			close(h.frames)
		}
	})
	return nil
}
func (h *rejectingCallHost) Clear() error { return nil }
func (h *rejectingCallHost) Wait() error {
	<-h.killed
	return errors.New("host killed after call rejection")
}

type stoppedBeforeCallStartStore struct {
	FlowDriverStore
	cancelled        bool
	cancelledReasons []string
}

func (*stoppedBeforeCallStartStore) MarkCallRunning(context.Context, string, int64, string) (bool, error) {
	return false, nil
}

func (s *stoppedBeforeCallStartStore) CancelUnstartedCalls(_ context.Context, _ string, _ int64, _ []string, reason string) error {
	s.cancelled = true
	s.cancelledReasons = append(s.cancelledReasons, reason)
	return nil
}

func (*stoppedBeforeCallStartStore) MarkFlowSettling(context.Context, string, string, int64) error {
	return nil
}

func TestFlowDriverStopBeforeCallStartCompletesGroup(t *testing.T) {
	store := &stoppedBeforeCallStartStore{}
	host := &rejectingCallHost{killed: make(chan struct{})}
	call := FlowDriverCall{ID: "fc_stopped", Seq: 1, Status: FlowV2CallQueued}
	group := &flowV2CallGroup{
		requestID: "hr_stop", calls: []FlowDriverCall{call}, limit: 1,
		results: make(map[string]FlowDriverCall),
	}
	state := &flowV2DriverState{
		driver: &FlowDriver{store: store, config: FlowDriverConfig{Now: time.Now}},
		ctx:    context.Background(), exec: FlowDriverExecution{ID: "fe_stop", FlowID: "fl_stop", DriverLeaseEpoch: 1},
		host: host, calls: map[string]*flowV2CallRuntime{call.ID: {call: call, group: group}},
		groups: []*flowV2CallGroup{group},
	}
	state.startGroup(group)
	if !store.cancelled {
		t.Fatal("unstarted call was not cancelled")
	}
	if len(state.groups) != 0 {
		t.Fatal("cancelled call remained in the Driver wait set")
	}
	if len(host.sent) != 1 {
		t.Fatalf("Host received %d call results, want 1", len(host.sent))
	}
	result, ok := host.sent[0].(*FlowCallResultFrame)
	if !ok || result.CallID != call.ID || result.Status != "failed" {
		t.Fatalf("cancelled call result=%#v", host.sent[0])
	}
}

func TestFlowDriverSuccessfulCallKeepsQueuedGroupItem(t *testing.T) {
	store := &stoppedBeforeCallStartStore{}
	host := &rejectingCallHost{killed: make(chan struct{})}
	first := FlowDriverCall{ID: "fc_first", Seq: 1, Status: FlowV2CallSucceeded, ResultPath: "first.json"}
	second := FlowDriverCall{ID: "fc_second", Seq: 2, Status: FlowV2CallQueued}
	group := &flowV2CallGroup{
		requestID: "hr_serial", calls: []FlowDriverCall{first, second}, limit: 1, next: 1,
		results: make(map[string]FlowDriverCall),
	}
	state := &flowV2DriverState{
		driver: &FlowDriver{store: store}, ctx: context.Background(), active: 2,
		exec: FlowDriverExecution{ID: "fe_serial", FlowID: "fl_serial", DriverLeaseEpoch: 1},
		host: host, groups: []*flowV2CallGroup{group},
		calls: map[string]*flowV2CallRuntime{
			first.ID:  {call: first, group: group, started: true},
			second.ID: {call: second, group: group},
		},
	}
	state.completeCall(state.calls[first.ID])
	if store.cancelled || group.next != 1 || state.calls[second.ID].call.Status != FlowV2CallQueued {
		t.Fatalf("successful call cancelled queued sibling: reasons=%v next=%d status=%s", store.cancelledReasons, group.next, state.calls[second.ID].call.Status)
	}
	if len(state.groups) != 1 || len(host.sent) != 0 {
		t.Fatalf("incomplete group left wait set early: groups=%d frames=%d", len(state.groups), len(host.sent))
	}
}

func TestFlowDriverStopCompletesAcceptedButUnstartedGroup(t *testing.T) {
	store := &stoppedBeforeCallStartStore{}
	host := &rejectingCallHost{killed: make(chan struct{})}
	activeCall := FlowDriverCall{ID: "fc_active", Seq: 1, Status: FlowV2CallRunning}
	activeGroup := &flowV2CallGroup{requestID: "hr_active", calls: []FlowDriverCall{activeCall}, limit: 1, next: 1, results: make(map[string]FlowDriverCall)}
	queuedCall := FlowDriverCall{ID: "fc_queued", Seq: 2, Status: FlowV2CallQueued}
	queuedGroup := &flowV2CallGroup{requestID: "hr_queued", calls: []FlowDriverCall{queuedCall}, limit: 1, results: make(map[string]FlowDriverCall)}
	state := &flowV2DriverState{
		driver: &FlowDriver{store: store}, ctx: context.Background(), active: 1, host: host,
		calls: map[string]*flowV2CallRuntime{
			activeCall.ID: {call: activeCall, group: activeGroup, started: true},
			queuedCall.ID: {call: queuedCall, group: queuedGroup},
		},
		groups: []*flowV2CallGroup{activeGroup, queuedGroup},
	}
	state.cancelPending("user_stop")
	if len(state.groups) != 1 || state.groups[0] != activeGroup {
		t.Fatalf("Driver wait set after stop = %#v, want only the active group", state.groups)
	}
	if state.active != 1 {
		t.Fatalf("active calls after stop = %d, want 1", state.active)
	}
	if len(host.sent) != 1 {
		t.Fatalf("Host received %d call results, want 1 for the unstarted group", len(host.sent))
	}
	result, ok := host.sent[0].(*FlowCallResultFrame)
	if !ok || result.CallID != queuedCall.ID || result.Status != "failed" {
		t.Fatalf("cancelled call result=%#v", host.sent[0])
	}
	activeGroup.results[activeCall.ID] = activeCall
	state.active--
	state.maybeCompleteGroup(activeGroup)
	if len(state.groups) != 0 {
		t.Fatalf("Driver wait set after active completion = %#v, want empty", state.groups)
	}
	if len(host.sent) != 2 {
		t.Fatalf("Host received %d call results, want one per group", len(host.sent))
	}
}

type flowCallClearanceStore struct {
	FlowDriverStore
	call       FlowDriverCall
	events     []string
	rejectCode string
	ingest     *flowV2ReceiptIngesterFake
}

func (s *flowCallClearanceStore) IngestModelReceipt(ctx context.Context, keyID string, receipt FlowModelUsageReceipt, signature string, meta map[string]any) (string, error) {
	s.events = append(s.events, "ingest")
	return s.ingest.IngestModelReceipt(ctx, keyID, receipt, signature, meta)
}

func (s *flowCallClearanceStore) GetCall(context.Context, string) (FlowDriverCall, error) {
	s.events = append(s.events, "get")
	return s.call, nil
}

func (s *flowCallClearanceStore) RejectCallResult(_ context.Context, _ string, _ int64, _, code, message string) error {
	s.events = append(s.events, "reject:"+code)
	s.rejectCode = code
	s.call.Status = FlowV2CallFailed
	s.call.ErrorCode = code
	s.call.ErrorMessage = message
	return nil
}

func (s *flowCallClearanceStore) AttestCallClearance(context.Context, string, string) error {
	s.events = append(s.events, "attest")
	return nil
}

func (s *flowCallClearanceStore) CleanupCallRole(context.Context, string) error {
	s.events = append(s.events, "cleanup")
	return nil
}

func (s *flowCallClearanceStore) AppendFlowEvent(context.Context, string, string, string, string, string, map[string]any) error {
	s.events = append(s.events, "event")
	return nil
}

func (s *flowCallClearanceStore) MarkFlowSettling(context.Context, string, string, int64) error {
	s.events = append(s.events, "settling")
	return nil
}

func (s *flowCallClearanceStore) CancelUnstartedCalls(context.Context, string, int64, []string, string) error {
	return nil
}

type flowCallClearanceProcess struct {
	events  []string
	clear   func() error
	waitErr error
}

func (*flowCallClearanceProcess) PID() int                          { return 101 }
func (*flowCallClearanceProcess) PGID() int                         { return 101 }
func (*flowCallClearanceProcess) ProcessStart() string              { return "start" }
func (*flowCallClearanceProcess) Resource() (map[string]any, error) { return nil, nil }
func (p *flowCallClearanceProcess) Wait() error                     { return p.waitErr }
func (p *flowCallClearanceProcess) Clear() error {
	p.events = append(p.events, "clear")
	return p.clear()
}
func (*flowCallClearanceProcess) Kill() error { return nil }

type flowCallClearanceProxy struct {
	FlowCallProxy
	events []string
}

func (p *flowCallClearanceProxy) Revoke() error {
	p.events = append(p.events, "revoke")
	return nil
}

func TestFlowDriverValidatesResultOnlyAfterProcessTreeClearance(t *testing.T) {
	root := t.TempDir()
	original := []byte(`{"ok":true}`)
	if err := os.WriteFile(filepath.Join(root, "result.json"), original, 0o600); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(original)
	store := &flowCallClearanceStore{call: FlowDriverCall{
		ID: "fc_clear", Status: FlowV2CallSucceeded, ResultPath: "result.json",
		ResultSHA256: hex.EncodeToString(sum[:]), ResultBytes: int64(len(original)), CallRoot: root,
	}}
	process := &flowCallClearanceProcess{clear: func() error {
		return os.WriteFile(filepath.Join(root, "result.json"), []byte(`{"no":true}`), 0o600)
	}}
	proxy := &flowCallClearanceProxy{}
	state := &flowV2DriverState{
		driver: &FlowDriver{store: store}, ctx: context.Background(),
		exec:      FlowDriverExecution{ID: "fe_clear", FlowID: "fl_clear", DriverLeaseEpoch: 1, WorkspaceRoot: filepath.Dir(root), ExecutionRoot: root},
		doneCalls: make(chan *flowV2CallRuntime, 1),
	}
	rt := &flowV2CallRuntime{call: store.call, process: process, proxy: proxy}
	state.waitCall(rt)
	got := <-state.doneCalls
	if got.call.Status != FlowV2CallFailed || store.rejectCode != "result_invalid" {
		t.Fatalf("post-clearance result mutation was accepted: %#v", got.call)
	}
	joined := strings.Join(store.events, ",")
	if joined != "get,reject:result_invalid,get,attest,cleanup" {
		t.Fatalf("call settlement order = %s", joined)
	}
	if strings.Join(process.events, ",") != "clear" || strings.Join(proxy.events, ",") != "revoke" {
		t.Fatalf("process/proxy settlement order: process=%v proxy=%v", process.events, proxy.events)
	}
}

func TestFlowDriverReplayFailureDoesNotMaskAgentFailed(t *testing.T) {
	root := t.TempDir()
	// 损坏的 spool：Replay 必败，但 call 行已是 agent_failed。
	dir := filepath.Join(root, flowV2ReceiptDir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "fc_mask-01-mr_bad.json"), []byte(`{not-json`), 0o600); err != nil {
		t.Fatal(err)
	}
	signer, err := NewFlowHMACReceiptSigner("mk_mask")
	if err != nil {
		t.Fatal(err)
	}
	call := FlowDriverCall{ID: "fc_mask", Status: FlowV2CallFailed, ErrorCode: "agent_failed", ErrorMessage: "model boom"}
	store := &flowCallClearanceStore{call: call}
	host := &rejectingCallHost{killed: make(chan struct{})}
	group := &flowV2CallGroup{
		requestID: "hr_mask", calls: []FlowDriverCall{call}, limit: 1, next: 1,
		results: map[string]FlowDriverCall{},
	}
	process := &flowCallClearanceProcess{waitErr: errors.New("exit 1"), clear: func() error { return nil }}
	state := &flowV2DriverState{
		driver: &FlowDriver{store: store}, ctx: context.Background(), active: 1,
		exec:      FlowDriverExecution{ID: "fe_mask", FlowID: "fl_mask", DriverLeaseEpoch: 1, ExecutionRoot: root},
		usageKey:  signer, host: host, groups: []*flowV2CallGroup{group},
		calls:     map[string]*flowV2CallRuntime{},
		doneCalls: make(chan *flowV2CallRuntime, 1),
	}
	rt := &flowV2CallRuntime{
		call: call, process: process, proxy: &flowCallClearanceProxy{}, group: group, started: true,
	}
	state.calls[call.ID] = rt
	state.waitCall(rt)
	got := <-state.doneCalls
	if got.err == nil || !strings.Contains(got.err.Error(), "cleanup replay") {
		t.Fatalf("expected cleanup replay error, got %v", got.err)
	}
	if got.call.ErrorCode != "agent_failed" {
		t.Fatalf("business error overwritten: %+v", got.call)
	}
	state.completeCall(got)
	if state.failure == nil || state.failure.Code != "agent_failed" {
		t.Fatalf("completeCall must keep agent_failed, got %+v", state.failure)
	}
}

func TestFlowDriverReplaysReceiptsAfterAbnormalCallClearance(t *testing.T) {
	root := t.TempDir()
	signer, err := NewFlowHMACReceiptSigner("mk_replay")
	if err != nil {
		t.Fatal(err)
	}
	receipt, err := NewFlowModelUsageReceipt("tenant", "fc_replay", "model", 1, 17, 9, true, "request", time.Date(2026, 11, 27, 1, 2, 3, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	signature, err := signer.Sign(receipt)
	if err != nil {
		t.Fatal(err)
	}
	if err := SpoolFlowReceipt(root, receipt.CallID, receipt.RoundNo, receipt, signature, signer.KeyID()); err != nil {
		t.Fatal(err)
	}
	ingest := &flowV2ReceiptIngesterFake{}
	store := &flowCallClearanceStore{
		call:   FlowDriverCall{ID: receipt.CallID, Status: FlowV2CallRunning},
		ingest: ingest,
	}
	process := &flowCallClearanceProcess{waitErr: errors.New("killed"), clear: func() error { return nil }}
	proxy := &flowCallClearanceProxy{}
	state := &flowV2DriverState{
		driver: &FlowDriver{store: store}, ctx: context.Background(),
		exec:      FlowDriverExecution{ID: "fe_replay", FlowID: "fl_replay", DriverLeaseEpoch: 1, ExecutionRoot: root},
		usageKey:  signer,
		doneCalls: make(chan *flowV2CallRuntime, 1),
	}
	rt := &flowV2CallRuntime{call: store.call, process: process, proxy: proxy}
	state.waitCall(rt)
	got := <-state.doneCalls
	if got.err != nil || got.call.Status != FlowV2CallFailed || store.rejectCode != "agent_error" {
		t.Fatalf("abnormal call settlement = %#v, err=%v", got.call, got.err)
	}
	if ingest.calls != 1 || ingest.receipt.ReceiptID != receipt.ReceiptID {
		t.Fatalf("receipt replay = %+v", ingest)
	}
	if joined := strings.Join(store.events, ","); joined != "ingest,get,reject:agent_error,get,attest,cleanup" {
		t.Fatalf("call settlement order = %s", joined)
	}
	if strings.Join(process.events, ",") != "clear" || strings.Join(proxy.events, ",") != "revoke" {
		t.Fatalf("process/proxy settlement order: process=%v proxy=%v", process.events, proxy.events)
	}
}

type flowResourceTestStore struct {
	FlowDriverStore
	heartbeats []map[string]any
	resources  map[string]map[string]any
	rejected   []string
}

func (s *flowResourceTestStore) Heartbeat(_ context.Context, _ string, _ int64, resource map[string]any) error {
	s.heartbeats = append(s.heartbeats, resource)
	return nil
}

func (s *flowResourceTestStore) RecordCallResource(_ context.Context, _ string, _ int64, callID string, resource map[string]any) error {
	if s.resources == nil {
		s.resources = make(map[string]map[string]any)
	}
	s.resources[callID] = resource
	return nil
}

func (s *flowResourceTestStore) RejectCallResult(_ context.Context, _ string, _ int64, callID, code, _ string) error {
	if code != "resource_exhausted" {
		return errors.New("unexpected resource rejection code")
	}
	s.rejected = append(s.rejected, callID)
	return nil
}

func (s *flowResourceTestStore) AppendFlowEvent(context.Context, string, string, string, string, string, map[string]any) error {
	return nil
}

type flowResourceTestProcess struct {
	snapshot map[string]any
	kills    int
}

func (*flowResourceTestProcess) PID() int                            { return 101 }
func (*flowResourceTestProcess) PGID() int                           { return 101 }
func (*flowResourceTestProcess) ProcessStart() string                { return "start" }
func (p *flowResourceTestProcess) Resource() (map[string]any, error) { return p.snapshot, nil }
func (*flowResourceTestProcess) Wait() error                         { return nil }
func (*flowResourceTestProcess) Clear() error                        { return nil }
func (p *flowResourceTestProcess) Kill() error                       { p.kills++; return nil }

func TestFlowDriverResourceSamplingKillsOnlyOverLimitCall(t *testing.T) {
	store := &flowResourceTestStore{}
	over := &flowResourceTestProcess{snapshot: map[string]any{
		"memoryBytes": flowCallMemoryLimit + 1, "memoryMaxBytes": flowCallMemoryLimit,
		"pids": int64(2), "cpuUsageUsec": int64(3),
	}}
	sibling := &flowResourceTestProcess{snapshot: map[string]any{
		"memoryBytes": int64(4), "memoryMaxBytes": flowCallMemoryLimit,
		"pids": int64(1), "cpuUsageUsec": int64(5),
	}}
	state := &flowV2DriverState{
		driver: &FlowDriver{store: store, config: FlowDriverConfig{Now: time.Now}},
		ctx:    context.Background(), exec: FlowDriverExecution{ID: "fe_resource", FlowID: "fl_resource", DriverLeaseEpoch: 1},
		calls: map[string]*flowV2CallRuntime{
			"over":    {call: FlowDriverCall{ID: "over"}, process: over, started: true},
			"sibling": {call: FlowDriverCall{ID: "sibling"}, process: sibling, started: true},
		},
	}
	if err := state.sampleResources(); err != nil {
		t.Fatal(err)
	}
	if over.kills != 1 || sibling.kills != 0 {
		t.Fatalf("resource kills: over=%d sibling=%d", over.kills, sibling.kills)
	}
	if len(store.rejected) != 1 || store.rejected[0] != "over" {
		t.Fatalf("resource rejections=%v", store.rejected)
	}
	if len(store.resources) != 2 || len(store.heartbeats) != 1 {
		t.Fatalf("resource persistence: calls=%d heartbeats=%d", len(store.resources), len(store.heartbeats))
	}
	if store.heartbeats[0]["activeCalls"] != 2 {
		t.Fatalf("execution activeCalls=%v", store.heartbeats[0]["activeCalls"])
	}
}

func TestFlowDriverAbnormalHostExitKillsActiveCalls(t *testing.T) {
	store := &rejectedCallDriverStore{}
	host := &rejectingCallHost{killed: make(chan struct{})}
	active := &flowResourceTestProcess{}
	completed := &flowResourceTestProcess{}
	state := &flowV2DriverState{
		driver: &FlowDriver{store: store}, ctx: context.Background(), host: host,
		hostWaitErr: errors.New("host killed"),
		calls: map[string]*flowV2CallRuntime{
			"active":    {call: FlowDriverCall{ID: "active"}, process: active, started: true},
			"completed": {call: FlowDriverCall{ID: "completed"}, process: completed, started: true, done: true},
		},
	}
	state.handleHostExit()
	if active.kills != 1 || completed.kills != 0 {
		t.Fatalf("abnormal host exit kills: active=%d completed=%d", active.kills, completed.kills)
	}
	if !store.settled || state.failure == nil || state.failure.Code != "host_protocol" {
		t.Fatalf("abnormal host exit was not settled: settled=%v failure=%+v", store.settled, state.failure)
	}
}

func TestFlowDriverCompletedGroupLeavesWaitSetWhenHostSendFails(t *testing.T) {
	store := &rejectedCallDriverStore{exec: FlowDriverExecution{ID: "fe_test", FlowID: "fl_test", DriverLeaseEpoch: 1}}
	host := &rejectingCallHost{killed: make(chan struct{}), sendErr: errors.New("host pipe closed")}
	call := FlowDriverCall{ID: "fc_test", Seq: 1}
	group := &flowV2CallGroup{
		requestID: "hr_1",
		calls:     []FlowDriverCall{call},
		next:      1,
		results:   map[string]FlowDriverCall{call.ID: {ID: call.ID, Status: FlowV2CallSucceeded, ResultPath: "result.json"}},
	}
	state := &flowV2DriverState{
		driver: &FlowDriver{store: store}, ctx: context.Background(), exec: store.exec,
		host: host, calls: make(map[string]*flowV2CallRuntime), groups: []*flowV2CallGroup{group},
	}
	state.maybeCompleteGroup(group)
	if len(state.groups) != 0 {
		t.Fatal("completed group remained in the Driver wait set")
	}
	if state.failure == nil || state.failure.Code != "driver_down" || state.terminalErr == nil {
		t.Fatalf("delivery failure was not preserved: failure=%+v err=%v", state.failure, state.terminalErr)
	}
}

func TestFlowDriverSuccessPublishesMarkdownAndFinalJSON(t *testing.T) {
	root := t.TempDir()
	exec := FlowDriverExecution{
		ID: "fe_success", FlowID: "fl_success", TenantID: "tenant", WorkspaceID: "ws", AttemptID: "fe_success",
		BinaryBuildID: "build", DriverInstanceID: "driver", DriverLeaseEpoch: 1,
		Script: `final = {"ok": True}`, ArgsJSON: json.RawMessage(`{}`),
		WorkspaceRoot: root, ExecutionRoot: filepath.Join(root, "runtime", "flows", "fl_success", "fe_success"),
		RuntimePath: "runtime/flows/fl_success/fe_success",
	}
	sum := sha256.Sum256([]byte(exec.Script))
	exec.ScriptSHA256 = hex.EncodeToString(sum[:])
	if err := os.MkdirAll(exec.ExecutionRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	stagingDir := filepath.Join(exec.ExecutionRoot, "host", "tmp")
	if err := os.MkdirAll(stagingDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stagingDir, "final.json"), []byte(`{"ok":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	store := &rejectedCallDriverStore{exec: exec}
	state := &flowV2DriverState{
		driver: &FlowDriver{store: store}, ctx: context.Background(), exec: exec,
		host: &rejectingCallHost{killed: make(chan struct{})}, calls: make(map[string]*flowV2CallRuntime),
		settled: &FlowSettledFrame{V: 1, Op: "settled", RequestID: "hr_success", Status: "succeeded", ResultPath: "runtime/flows/fl_success/fe_success/final.json"},
	}
	if err := state.finish(); err != nil {
		t.Fatal(err)
	}
	if store.result.Status != "succeeded" || store.result.FinalResult == nil || store.result.FinalResultPath != "runtime/flows/fl_success/fe_success/final.json" || store.result.ResultPath != "runtime/flows/fl_success/fe_success/result.md" {
		t.Fatalf("successful publication=%+v", store.result)
	}
	published, err := os.ReadFile(filepath.Join(exec.ExecutionRoot, "final.json"))
	if err != nil {
		t.Fatal(err)
	}
	if string(published) != `{"ok":true}` {
		t.Fatalf("published final.json=%s", published)
	}
	markdown, err := os.ReadFile(filepath.Join(exec.ExecutionRoot, "result.md"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(markdown), "Status: succeeded") || !strings.Contains(string(markdown), "Final result: runtime/flows/fl_success/fe_success/final.json") {
		t.Fatalf("result.md=%s", markdown)
	}
}

func TestFlowDriverRejectsUnpublishedOrEscapingFinalResult(t *testing.T) {
	for _, tc := range []struct {
		name          string
		staging       string
		settledPath   string
		linkStaging   bool
		wantErrorCode string
	}{
		{name: "missing staging", wantErrorCode: "result_invalid"},
		{name: "unexpected settled path", staging: `{"ok":true}`, settledPath: "runtime/flows/fl_success/fe_success/other.json", wantErrorCode: "result_invalid"},
		{name: "duplicate JSON key", staging: `{"ok":true,"ok":false}`, wantErrorCode: "result_invalid"},
		{name: "staging symlink escape", staging: `{"ok":true}`, linkStaging: true, wantErrorCode: "result_invalid"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			exec := FlowDriverExecution{
				ID: "fe_success", FlowID: "fl_success", TenantID: "tenant", WorkspaceID: "ws", AttemptID: "fe_success",
				BinaryBuildID: "build", DriverInstanceID: "driver", DriverLeaseEpoch: 1,
				Script: `result = {"ok": True}`, ArgsJSON: json.RawMessage(`{}`),
				WorkspaceRoot: root, ExecutionRoot: filepath.Join(root, "runtime", "flows", "fl_success", "fe_success"),
				RuntimePath: "runtime/flows/fl_success/fe_success",
			}
			sum := sha256.Sum256([]byte(exec.Script))
			exec.ScriptSHA256 = hex.EncodeToString(sum[:])
			stagingDir := filepath.Join(exec.ExecutionRoot, "host", "tmp")
			if err := os.MkdirAll(stagingDir, 0o700); err != nil {
				t.Fatal(err)
			}
			stagingPath := filepath.Join(stagingDir, "final.json")
			if tc.linkStaging {
				outside := filepath.Join(root, "outside.json")
				if err := os.WriteFile(outside, []byte(tc.staging), 0o600); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(outside, stagingPath); err != nil {
					t.Fatal(err)
				}
			} else if tc.staging != "" {
				if err := os.WriteFile(stagingPath, []byte(tc.staging), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			settledPath := tc.settledPath
			if settledPath == "" {
				settledPath = "runtime/flows/fl_success/fe_success/final.json"
			}
			store := &rejectedCallDriverStore{exec: exec}
			state := &flowV2DriverState{
				driver: &FlowDriver{store: store}, ctx: context.Background(), exec: exec,
				host: &rejectingCallHost{killed: make(chan struct{})}, calls: make(map[string]*flowV2CallRuntime),
				settled: &FlowSettledFrame{V: 1, Op: "settled", RequestID: "hr_success", Status: "succeeded", ResultPath: settledPath},
			}
			if err := state.finish(); err != nil {
				t.Fatal(err)
			}
			if store.result.Status != "failed" || store.result.ErrorCode != tc.wantErrorCode || store.result.FinalResult != nil || store.result.FinalResultPath != "" {
				t.Fatalf("invalid result publication=%+v", store.result)
			}
			if _, err := os.Stat(filepath.Join(exec.ExecutionRoot, "final.json")); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("invalid result published final.json: %v", err)
			}
		})
	}
}

func TestFlowDriverRejectsCallWhileSettling(t *testing.T) {
	state := &flowV2DriverState{settling: true}
	err := state.acceptFrame(&FlowCallFrame{V: 1, RequestID: "hr_settling", Seq: 1, Agent: "coder", Prompt: "hello", Concurrency: 1})
	if err == nil || err.Error() != "no new calls after failure, stop, or settling" {
		t.Fatalf("settling call frame error=%v", err)
	}
}

func TestFlowDriverRejectedCallConvergesWithoutCallResult(t *testing.T) {
	root := t.TempDir()
	script := `result = agent("hello", agent="researcher")`
	sum := sha256.Sum256([]byte(script))
	exec := FlowDriverExecution{
		ID: "fe_test", FlowID: "fl_test", TenantID: "tenant", WorkspaceID: "ws", AttemptID: "fe_test",
		BinaryBuildID: "build", DriverInstanceID: "driver", DriverLeaseEpoch: 1,
		Script: script, ArgsJSON: json.RawMessage(`{}`), ScriptSHA256: hex.EncodeToString(sum[:]),
		WorkspaceRoot: root, ExecutionRoot: filepath.Join(root, "runtime", "flows", "fl_test", "fe_test"),
		RuntimePath: "runtime/flows/fl_test/fe_test", AllowAgents: []string{"researcher"},
	}
	store := &rejectedCallDriverStore{exec: exec}
	host := &rejectingCallHost{frames: make(chan any, 2), killed: make(chan struct{})}
	host.frames <- &FlowReadyFrame{V: 1, PID: 1, ScriptSHA256: exec.ScriptSHA256}
	host.frames <- &FlowCallFrame{V: 1, RequestID: "hr_1", Seq: 1, Agent: "researcher", Prompt: "hello", Concurrency: 1}
	hostDone := make(chan struct{})
	state := &flowV2DriverState{
		driver: &FlowDriver{store: store, config: FlowDriverConfig{HeartbeatInterval: time.Hour, Now: time.Now}},
		ctx:    context.Background(), exec: exec, host: host, calls: make(map[string]*flowV2CallRuntime),
		hostDone: hostDone, doneCalls: make(chan *flowV2CallRuntime, 1),
	}
	go func() {
		state.hostWaitErr = host.Wait()
		close(hostDone)
	}()
	if err := state.loop(); err != nil {
		t.Fatal(err)
	}
	if err := state.finish(); err != nil {
		t.Fatal(err)
	}
	if !store.settled || host.cancels != 1 {
		t.Fatalf("settled=%v host cancels=%d", store.settled, host.cancels)
	}
	if len(store.events) != 1 || store.events[0]["message"] != "call admission failed before persistence" {
		t.Fatalf("missing durable rejection evidence: %#v", store.events)
	}
	if store.result.Status != "failed" || store.result.ErrorCode != "host_protocol" {
		t.Fatalf("execution did not converge: %#v", store.result)
	}
}

// settledExitHost 模拟一个已干净退出的 host：Wait 返回 nil（退出码 0）。按
// flowhost 的退出不变量，退出码 0 意味着 settled 帧已写出；在进程侧它必然已
// 被帧泵推进 frames 缓冲——测试直接把帧预先压进缓冲来复刻这一保证。
type settledExitHost struct {
	frames chan any
	sent   []any
}

func (h *settledExitHost) Frames() <-chan any   { return h.frames }
func (h *settledExitHost) Send(frame any) error { h.sent = append(h.sent, frame); return nil }
func (h *settledExitHost) Wait() error          { return nil }
func (h *settledExitHost) Cancel(string) error  { return nil }
func (h *settledExitHost) Kill() error          { return nil }
func (h *settledExitHost) Clear() error         { return nil }

// 回归：host 干净退出时 settled 帧还压在 frames 缓冲里，select 若先挑中
// hostDone，修前的实现会把缓冲里的 settled 漏读成「host exited without a
// settled frame」，把一次成功执行误报成 host_protocol。修后必须先收完缓冲。
func TestFlowDriverDrainsBufferedSettledBeforeExitVerdict(t *testing.T) {
	root := t.TempDir()
	exec := FlowDriverExecution{
		ID: "fe_drain", FlowID: "fl_drain", TenantID: "tenant", WorkspaceID: "ws", AttemptID: "fe_drain",
		BinaryBuildID: "build", DriverInstanceID: "driver", DriverLeaseEpoch: 1,
		Script: `result = {"ok": True}`, ArgsJSON: json.RawMessage(`{}`),
		WorkspaceRoot: root, ExecutionRoot: filepath.Join(root, "runtime", "flows", "fl_drain", "fe_drain"),
		RuntimePath: "runtime/flows/fl_drain/fe_drain",
	}
	sum := sha256.Sum256([]byte(exec.Script))
	exec.ScriptSHA256 = hex.EncodeToString(sum[:])
	stagingDir := filepath.Join(exec.ExecutionRoot, "host", "tmp")
	if err := os.MkdirAll(stagingDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stagingDir, "final.json"), []byte(`{"ok":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	store := &rejectedCallDriverStore{exec: exec}
	host := &settledExitHost{frames: make(chan any, 4)}
	host.frames <- &FlowLogFrame{V: 1, RequestID: "hr_1", Text: "动态轮1：最终采纳主题"}
	host.frames <- &FlowSettledFrame{V: 1, Op: "settled", RequestID: "hr_1", Status: "succeeded", ResultPath: "runtime/flows/fl_drain/fe_drain/final.json"}
	hostDone := make(chan struct{})
	state := &flowV2DriverState{
		driver: &FlowDriver{store: store, config: FlowDriverConfig{HeartbeatInterval: time.Hour, Now: time.Now}},
		ctx:    context.Background(), exec: exec, host: host, calls: make(map[string]*flowV2CallRuntime),
		hostDone: hostDone, doneCalls: make(chan *flowV2CallRuntime, 1),
	}
	go func() {
		state.hostWaitErr = host.Wait()
		// 与真实帧泵一致：Wait 返回后关闭 frames，否则 drainBufferedHostFrames 会挂死。
		close(host.frames)
		close(hostDone)
	}()
	if err := state.loop(); err != nil {
		t.Fatal(err)
	}
	if err := state.finish(); err != nil {
		t.Fatal(err)
	}
	if state.failure != nil {
		t.Fatalf("buffered settled frame was not drained before the exit verdict: %+v", state.failure)
	}
	if store.result.Status != "succeeded" || store.result.ErrorCode != "" || store.result.FinalResultPath != "runtime/flows/fl_drain/fe_drain/final.json" {
		t.Fatalf("execution result=%#v", store.result)
	}
}

// 兜底不失效：host 退出码 0、缓冲里确实没有任何帧（真协议违规）时，
// 仍必须落 host_protocol 失败。
func TestFlowDriverSilentHostExitStillFails(t *testing.T) {
	root := t.TempDir()
	exec := FlowDriverExecution{
		ID: "fe_silent", FlowID: "fl_silent", TenantID: "tenant", WorkspaceID: "ws", AttemptID: "fe_silent",
		BinaryBuildID: "build", DriverInstanceID: "driver", DriverLeaseEpoch: 1,
		Script: `result = {"ok": True}`, ArgsJSON: json.RawMessage(`{}`),
		WorkspaceRoot: root, ExecutionRoot: filepath.Join(root, "runtime", "flows", "fl_silent", "fe_silent"),
		RuntimePath: "runtime/flows/fl_silent/fe_silent",
	}
	sum := sha256.Sum256([]byte(exec.Script))
	exec.ScriptSHA256 = hex.EncodeToString(sum[:])
	if err := os.MkdirAll(exec.ExecutionRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	store := &rejectedCallDriverStore{exec: exec}
	host := &settledExitHost{frames: make(chan any, 1)}
	close(host.frames)
	hostDone := make(chan struct{})
	state := &flowV2DriverState{
		driver: &FlowDriver{store: store, config: FlowDriverConfig{HeartbeatInterval: time.Hour, Now: time.Now}},
		ctx:    context.Background(), exec: exec, host: host, calls: make(map[string]*flowV2CallRuntime),
		hostDone: hostDone, doneCalls: make(chan *flowV2CallRuntime, 1),
	}
	go func() {
		state.hostWaitErr = host.Wait()
		close(hostDone)
	}()
	if err := state.loop(); err != nil {
		t.Fatal(err)
	}
	if err := state.finish(); err != nil {
		t.Fatal(err)
	}
	if state.failure == nil || state.failure.Code != "host_protocol" || state.failure.Message != "host exited without a settled frame" {
		t.Fatalf("silent host exit failure=%+v", state.failure)
	}
	if store.result.Status != "failed" || store.result.ErrorCode != "host_protocol" {
		t.Fatalf("execution result=%#v", store.result)
	}
}
