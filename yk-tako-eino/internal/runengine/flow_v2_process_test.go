package runengine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

type flowTestStore struct {
	mu      sync.Mutex
	patches []FlowExecutionPatch
}

func (s *flowTestStore) UpdateFlowExecutionV2(_ context.Context, executionID string, epoch int64, patch FlowExecutionPatch) (bool, error) {
	if executionID == "" || epoch <= 0 {
		return false, errors.New("invalid identity")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	copyPatch := patch
	if patch.DriverPID != nil {
		value := *patch.DriverPID
		copyPatch.DriverPID = &value
	}
	if patch.HostPID != nil {
		value := *patch.HostPID
		copyPatch.HostPID = &value
	}
	if patch.HostPGID != nil {
		value := *patch.HostPGID
		copyPatch.HostPGID = &value
	}
	stringsCopy := func(value *string) *string {
		if value == nil {
			return nil
		}
		copyValue := *value
		return &copyValue
	}
	copyPatch.DriverProcessStart = stringsCopy(patch.DriverProcessStart)
	copyPatch.HostProcessStart = stringsCopy(patch.HostProcessStart)
	copyPatch.RootCgroup = stringsCopy(patch.RootCgroup)
	copyPatch.DriverCgroup = stringsCopy(patch.DriverCgroup)
	copyPatch.HostCgroup = stringsCopy(patch.HostCgroup)
	copyPatch.RootPIDsJSON = stringsCopy(patch.RootPIDsJSON)
	copyPatch.ResourceJSON = stringsCopy(patch.ResourceJSON)
	s.patches = append(s.patches, copyPatch)
	return true, nil
}

func (s *flowTestStore) last() FlowExecutionPatch {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.patches[len(s.patches)-1]
}

type flowTestCallStore struct {
	mu     sync.Mutex
	calls  int
	ticket string
}

func (s *flowTestCallStore) RecordCallStarted(_ context.Context, _, _, _ string, _, _ int, _, ticket string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls++
	s.ticket = ticket
	return nil
}

type flowTestNetwork struct {
	hostReleased int
	callReleased int
	releaseErr   error
}

func (n *flowTestNetwork) PrepareHost(context.Context, FlowDriverExecution) (FlowNetwork, error) {
	return FlowNetwork{}, nil
}

func (n *flowTestNetwork) PrepareCall(context.Context, FlowDriverExecution, FlowProcessSpec) (FlowNetwork, error) {
	return FlowNetwork{RelayHost: "127.0.0.1", RelayPort: 43123}, nil
}

func (n *flowTestNetwork) ReleaseHost(context.Context, FlowDriverExecution, FlowNetwork) error {
	n.hostReleased++
	return nil
}

func (n *flowTestNetwork) ReleaseCall(context.Context, FlowDriverExecution, FlowProcessSpec, FlowNetwork) error {
	n.callReleased++
	return n.releaseErr
}

type flowTestSandbox struct {
	platform  string
	callPath  string
	hostPath  string
	preflight error
	buildErr  error
	callSpecs []FlowCallLaunchSpec
	hostSpecs []FlowHostLaunchSpec
}

func (s *flowTestSandbox) Platform() string { return s.platform }

func (s *flowTestSandbox) Preflight(context.Context) error { return s.preflight }

func (s *flowTestSandbox) BuildCallLaunch(_ context.Context, in FlowCallLaunchSpec) (FlowLaunchSpec, error) {
	s.callSpecs = append(s.callSpecs, in)
	if s.buildErr != nil {
		return FlowLaunchSpec{}, s.buildErr
	}
	return FlowLaunchSpec{
		Path: s.callPath, Dir: in.CallRoot, Kind: "call", SysProcAttr: &syscall.SysProcAttr{Setsid: true},
		Env: []string{"PATH=/usr/bin:/bin", "HOME=" + in.HomeRoot, "TMPDIR=" + in.TmpRoot, "LANG=C.UTF-8"},
	}, nil
}

func (s *flowTestSandbox) BuildHostLaunch(_ context.Context, in FlowHostLaunchSpec) (FlowLaunchSpec, error) {
	s.hostSpecs = append(s.hostSpecs, in)
	if s.buildErr != nil {
		return FlowLaunchSpec{}, s.buildErr
	}
	return FlowLaunchSpec{
		Path: s.hostPath, Dir: in.HostRoot, Kind: "host", SysProcAttr: &syscall.SysProcAttr{Setsid: true},
		Env: []string{"PATH=/usr/bin:/bin", "HOME=" + in.HomeRoot, "TMPDIR=" + in.TmpRoot, "LANG=C.UTF-8"},
	}, nil
}

type flowTestPlatform struct {
	stuck bool
}

func (p *flowTestPlatform) Name() string { return runtime.GOOS }

func (p *flowTestPlatform) PrepareExecution(context.Context, FlowDriverExecution, string) (FlowExecutionPlatform, error) {
	return FlowExecutionPlatform{}, nil
}

func (p *flowTestPlatform) PrepareLeaf(context.Context, FlowExecutionPlatform, string, string) (FlowProcessLeaf, error) {
	return FlowProcessLeaf{}, nil
}

func (p *flowTestPlatform) ProcessStart(pid int) (string, error) { return flowProcessStart(pid) }

func (p *flowTestPlatform) Members(leaf FlowProcessLeaf) ([]FlowProcessIdentity, error) {
	if p.stuck {
		return []FlowProcessIdentity{{PID: 1, PGID: leaf.PGID, ProcessStart: "stuck"}}, nil
	}
	return flowProcessGroupMembers(leaf.PGID)
}

func (p *flowTestPlatform) Kill(leaf FlowProcessLeaf, leader FlowProcessIdentity) error {
	if p.stuck {
		return nil
	}
	members, err := flowProcessGroupMembers(leaf.PGID)
	if err != nil || len(members) == 0 {
		return err
	}
	for _, member := range members {
		if member.PID == leader.PID && member.ProcessStart != leader.ProcessStart {
			return errors.New("process identity changed")
		}
	}
	if err := syscall.Kill(-leaf.PGID, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
		return err
	}
	return nil
}

func (p *flowTestPlatform) Release(FlowProcessLeaf) error { return nil }

type flowTestFixture struct {
	adapter  *FlowProcessAdapter
	store    *flowTestStore
	network  *flowTestNetwork
	sandbox  *flowTestSandbox
	exec     FlowDriverExecution
	callRoot string
}

func newFlowTestFixture(t *testing.T, callScript, hostScript string) *flowTestFixture {
	t.Helper()
	project := t.TempDir()
	if err := os.Mkdir(filepath.Join(project, "content"), 0o700); err != nil {
		t.Fatal(err)
	}
	scriptDir := t.TempDir()
	callPath := writeFlowTestScript(t, scriptDir, "agent.sh", callScript)
	hostPath := writeFlowTestScript(t, scriptDir, "host.sh", hostScript)
	execution := FlowDriverExecution{
		ID: "fx_process_test", FlowID: "flow_process_test", AttemptID: "fx_process_test", TenantID: "tenant_test", WorkspaceID: "workspace_test",
		DriverLeaseEpoch: 1, WorkspaceRoot: project, RuntimePath: "runtime/flows/flow_process_test/fx_process_test",
		ExecutionRoot: filepath.Join(project, "runtime", "flows", "flow_process_test", "fx_process_test"),
	}
	store := &flowTestStore{}
	network := &flowTestNetwork{}
	sandbox := &flowTestSandbox{platform: runtime.GOOS, callPath: callPath, hostPath: hostPath}
	options := FlowProcessOptions{BinaryPath: os.Args[0], Network: network, ClearGrace: 100 * time.Millisecond, HandshakeTimeout: 3 * time.Second, ControlTimeout: 3 * time.Second}
	if runtime.GOOS == "darwin" {
		// Exercise the real macOS backend, not a mock, for process groups.
		options.Platform = &flowOSProcessPlatform{}
	} else {
		options.Platform = &flowTestPlatform{}
	}
	adapter, err := NewFlowProcessAdapter(store, sandbox, options)
	if err != nil {
		t.Fatal(err)
	}
	if err := adapter.PrepareExecution(context.Background(), execution); err != nil {
		t.Fatal(err)
	}
	callRoot := filepath.Join(execution.ExecutionRoot, "calls", "fc_process_test")
	for _, dir := range []string{callRoot, filepath.Join(callRoot, "home"), filepath.Join(callRoot, "tmp")} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	return &flowTestFixture{adapter: adapter, store: store, network: network, sandbox: sandbox, exec: execution, callRoot: callRoot}
}

func writeFlowTestScript(t *testing.T, dir, name, body string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte("#!/bin/sh\nset -eu\n"+body+"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}

func (f *flowTestFixture) startCall(t *testing.T, ticket func(int) (string, error)) FlowProcess {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(f.callRoot, "home"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(f.callRoot, "tmp"), 0o700); err != nil {
		t.Fatal(err)
	}
	process, err := f.adapter.Start(context.Background(), FlowProcessSpec{
		Command: "researcher", AgentName: "researcher", ExecutionID: f.exec.ID, CallID: "fc_process_test", Dir: f.callRoot,
		Env: map[string]string{
			"PATH": "/usr/bin:/bin", "LANG": "C.UTF-8", "LC_ALL": "C.UTF-8", "HOME": filepath.Join(f.callRoot, "home"), "TMPDIR": filepath.Join(f.callRoot, "tmp"),
			"TAKO_FLOW_CALL_ID": "fc_process_test", "TAKO_FLOW_EXECUTION_ID": f.exec.ID, "TAKO_FLOW_BOOTSTRAP_DSN": "dsn-secret-for-test",
			"TAKO_FLOW_CALL_ROOT": f.callRoot, "TAKO_FLOW_AGENT_NAME": "researcher",
			"TAKO_FLOW_PROXY_SOCKET": filepath.Join(f.exec.WorkspaceRoot, ".tako", "flow-proxy", "proxy.sock"),
			"TAKO_FLOW_PROXY_ROOT":   filepath.Join(f.exec.WorkspaceRoot, ".tako", "flow-proxy"),
		},
		Ticket: ticket,
	})
	if err != nil {
		t.Fatal(err)
	}
	return process
}

func TestFlowProcessPrepareExecutionAndPrivateTicketEnvironment(t *testing.T) {
	f := newFlowTestFixture(t, `
if [ "$TAKO_INTERNAL_MODE" != "flow-agent" ]; then exit 31; fi
if [ "$TAKO_FLOW_CALL_TICKET" != "ticket-secret-for-test" ]; then exit 32; fi
if [ "$TAKO_FLOW_BOOTSTRAP_DSN" != "dsn-secret-for-test" ]; then exit 33; fi
if [ "$TAKO_FLOW_AGENT_NAME" != "researcher" ]; then exit 34; fi
printf '%s\n' "$TAKO_INTERNAL_MODE" "$TAKO_FLOW_CALL_TICKET" "$TAKO_FLOW_BOOTSTRAP_DSN" > "$TAKO_FLOW_CALL_ROOT/observed"
`, "exit 0")
	for _, path := range []string{
		filepath.Join(f.exec.ExecutionRoot, ".control", "receipts"), filepath.Join(f.exec.ExecutionRoot, ".driver", "home"),
		filepath.Join(f.exec.ExecutionRoot, "host", "tmp"), filepath.Join(f.exec.ExecutionRoot, "calls"),
	} {
		if info, err := os.Stat(path); err != nil || !info.IsDir() {
			t.Fatalf("execution directory missing: %s", filepath.Base(path))
		}
	}
	patch := f.store.last()
	if patch.RootPIDsJSON == nil || !strings.Contains(*patch.RootPIDsJSON, `"role":"driver"`) {
		t.Fatal("Driver root roster was not persisted")
	}
	if runtime.GOOS == "darwin" && (patch.RootCgroup == nil || *patch.RootCgroup != "") {
		t.Fatal("macOS must not claim a cgroup")
	}
	var pgid int
	process := f.startCall(t, func(actual int) (string, error) {
		pgid = actual
		return "ticket-secret-for-test", nil
	})
	if pgid <= 0 || process.PGID() != pgid || process.ProcessStart() == "" {
		t.Fatal("ticket was not issued against the real process group")
	}
	if err := process.Wait(); err != nil {
		t.Fatal(err)
	}
	if err := process.Clear(); err != nil {
		t.Fatal(err)
	}
	observed, err := os.ReadFile(filepath.Join(f.callRoot, "observed"))
	if err != nil || string(observed) != "flow-agent\nticket-secret-for-test\ndsn-secret-for-test\n" {
		t.Fatal("final child environment was not delivered privately")
	}
	if len(f.sandbox.callSpecs) != 1 || len(f.sandbox.callSpecs[0].Env) != 0 {
		t.Fatal("secret-bearing environment entered the sandbox launch specification")
	}
	proxyRoot := filepath.Join(f.exec.WorkspaceRoot, ".tako", "flow-proxy")
	if f.sandbox.callSpecs[0].ProxyRoot != proxyRoot || f.sandbox.callSpecs[0].ProxySocketPath != filepath.Join(proxyRoot, "proxy.sock") {
		t.Fatal("model proxy alias was not exposed to the child sandbox")
	}
	if slices.Contains(f.sandbox.callSpecs[0].ToolRoots, proxyRoot) {
		t.Fatal("model proxy root must not be canonicalized as a tool root")
	}
	if _, exists := os.LookupEnv(flowCallTicketEnv); exists {
		t.Fatal("ticket leaked into the parent environment")
	}
	if f.network.callReleased != 1 {
		t.Fatal("call network was not released after mechanical clearance")
	}
}

func TestFlowProcessStartFailuresDoNotLeashOrLeakSecrets(t *testing.T) {
	t.Run("sandbox", func(t *testing.T) {
		f := newFlowTestFixture(t, "exit 0", "exit 0")
		f.sandbox.buildErr = errors.New("dsn-secret-for-test must not appear")
		_, err := f.adapter.Start(context.Background(), FlowProcessSpec{
			Command: "researcher", AgentName: "researcher", ExecutionID: f.exec.ID, CallID: "fc_process_test", Dir: f.callRoot,
			Env: map[string]string{"TAKO_FLOW_BOOTSTRAP_DSN": "dsn-secret-for-test"}, Ticket: func(int) (string, error) { return "ticket", nil },
		})
		if err == nil || strings.Contains(err.Error(), "dsn-secret-for-test") {
			t.Fatal("sandbox start failure was missing or leaked a secret")
		}
	})
	t.Run("release failure", func(t *testing.T) {
		f := newFlowTestFixture(t, "exit 0", "exit 0")
		releaseErr := errors.New("network release failed")
		f.network.releaseErr = releaseErr
		f.sandbox.buildErr = errors.New("sandbox build failed")
		_, err := f.adapter.Start(context.Background(), FlowProcessSpec{
			Command: "researcher", AgentName: "researcher", ExecutionID: f.exec.ID, CallID: "fc_process_test", Dir: f.callRoot,
			Env: map[string]string{"TAKO_FLOW_BOOTSTRAP_DSN": "dsn-secret-for-test"}, Ticket: func(int) (string, error) { return "ticket", nil },
		})
		if !errors.Is(err, releaseErr) {
			t.Fatalf("start error did not retain release failure: %v", err)
		}
		if f.network.callReleased != 1 {
			t.Fatal("failed launch did not attempt network release")
		}
	})
	t.Run("ticket", func(t *testing.T) {
		f := newFlowTestFixture(t, "exit 0", "exit 0")
		process, err := f.adapter.Start(context.Background(), FlowProcessSpec{
			Command: "researcher", AgentName: "researcher", ExecutionID: f.exec.ID, CallID: "fc_process_test", Dir: f.callRoot,
			Env: map[string]string{"TAKO_FLOW_BOOTSTRAP_DSN": "dsn-secret-for-test"}, Ticket: func(int) (string, error) { return "", errors.New("ticket-secret-for-test") },
		})
		if err == nil || process != nil || strings.Contains(err.Error(), "ticket-secret-for-test") {
			t.Fatal("ticket start failure was missing, returned a process, or leaked a secret")
		}
		if f.network.callReleased != 1 {
			t.Fatal("failed ticket launch did not release its network")
		}
	})
	t.Run("executable", func(t *testing.T) {
		f := newFlowTestFixture(t, "exit 0", "exit 0")
		f.sandbox.callPath = filepath.Join(t.TempDir(), "missing")
		_, err := f.adapter.Start(context.Background(), FlowProcessSpec{
			Command: "researcher", AgentName: "researcher", ExecutionID: f.exec.ID, CallID: "fc_process_test", Dir: f.callRoot,
			Env: map[string]string{}, Ticket: func(int) (string, error) { return "ticket", nil },
		})
		if err == nil {
			t.Fatal("missing launch executable unexpectedly started")
		}
	})
}

func TestFlowProcessGroupMemberParsingExcludesDeadProcesses(t *testing.T) {
	start := "Fri Nov 27 03:00:00 2026"
	for _, state := range []string{"S", "R+", "I", "T"} {
		pid, group, _, gotStart, ok := parseFlowProcessGroupMember(strings.Fields("123 123 " + state + " " + start))
		if !ok || pid != 123 || group != 123 || gotStart != start {
			t.Fatalf("live process %s was rejected: %d %d %q %v", state, pid, group, gotStart, ok)
		}
	}
	for _, state := range []string{"Z", "Z+", "X"} {
		if _, _, _, _, ok := parseFlowProcessGroupMember(strings.Fields("123 123 " + state + " " + start)); ok {
			t.Fatalf("dead process %s was treated as a live group member", state)
		}
	}
}

func TestFlowProcessPlatformKillReachesDescendantOnlyCgroup(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("Linux cgroup.kill semantics")
	}
	root := t.TempDir()
	execution := filepath.Join(root, "execution")
	descendant := filepath.Join(execution, "driver", "host")
	if err := os.MkdirAll(descendant, 0o700); err != nil {
		t.Fatal(err)
	}
	for path, pids := range map[string]string{execution: "", descendant: "4242\n"} {
		if err := os.WriteFile(filepath.Join(path, "cgroup.procs"), []byte(pids), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	platform := &flowOSProcessPlatform{cgroupRoot: root}
	if err := platform.Kill(FlowProcessLeaf{Cgroup: execution}, FlowProcessIdentity{PID: 4243, ProcessStart: "gone"}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(execution, "cgroup.kill")); err != nil {
		t.Fatalf("descendant-only cgroup was not killed: %v", err)
	}
}

func TestFlowProcessPlatformKillRefusesGroupWithoutLiveLeader(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("macOS process-group identity regression")
	}
	child := exec.Command("sleep", "30")
	child.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = child.Process.Kill()
		_ = child.Wait()
	}()
	start, err := flowProcessStart(child.Process.Pid)
	if err != nil {
		t.Fatal(err)
	}
	platform := &flowOSProcessPlatform{}
	for _, leader := range []FlowProcessIdentity{
		{PID: child.Process.Pid, PGID: child.Process.Pid, ProcessStart: "wrong-start"},
		{PID: child.Process.Pid + 1000000, PGID: child.Process.Pid, ProcessStart: start},
	} {
		err := platform.Kill(FlowProcessLeaf{PGID: child.Process.Pid}, leader)
		if !errors.Is(err, ErrFlowGroupNotClear) {
			t.Fatalf("group without a live identity-matched leader was killable: %v", err)
		}
		if err := syscall.Kill(child.Process.Pid, 0); err != nil {
			t.Fatalf("unrelated live group was signaled: %v", err)
		}
	}
}

func TestFlowProcessPlatformKillClearsOrphanedDescendants(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("macOS orphaned process-group clearance")
	}
	leaderCmd := exec.Command("sleep", "60")
	leaderCmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := leaderCmd.Start(); err != nil {
		t.Fatal(err)
	}
	leaderPID := leaderCmd.Process.Pid
	leaderStart, err := flowProcessStart(leaderPID)
	if err != nil {
		t.Fatal(err)
	}
	childCmd := exec.Command("sleep", "60")
	childCmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pgid: leaderPID}
	if err := childCmd.Start(); err != nil {
		_ = leaderCmd.Process.Kill()
		_ = leaderCmd.Wait()
		t.Fatal(err)
	}
	childPID := childCmd.Process.Pid
	defer func() {
		_ = syscall.Kill(childPID, syscall.SIGKILL)
		_ = childCmd.Wait()
		_ = syscall.Kill(leaderPID, syscall.SIGKILL)
		_ = leaderCmd.Wait()
	}()

	if err := leaderCmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = leaderCmd.Wait()
	deadline := time.Now().Add(2 * time.Second)
	for {
		members, err := flowProcessGroupMembers(leaderPID)
		if err != nil {
			t.Fatal(err)
		}
		leaderGone := true
		childAlive := false
		for _, m := range members {
			if m.PID == leaderPID {
				leaderGone = false
			}
			if m.PID == childPID {
				childAlive = true
			}
		}
		if leaderGone && childAlive {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("orphaned descendant not ready: leaderGone=%v childAlive=%v members=%v", leaderGone, childAlive, members)
		}
		time.Sleep(10 * time.Millisecond)
	}

	platform := &flowOSProcessPlatform{}
	if err := platform.Kill(FlowProcessLeaf{PGID: leaderPID}, FlowProcessIdentity{
		PID: leaderPID, PGID: leaderPID, ProcessStart: leaderStart,
	}); err != nil {
		t.Fatalf("orphaned descendant kill failed: %v", err)
	}
	deadline = time.Now().Add(2 * time.Second)
	for {
		// Kill(pid,0) stays nil on zombies until Wait; flowProcessStart treats Z as gone.
		if _, err := flowProcessStart(childPID); errors.Is(err, syscall.ESRCH) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("orphaned descendant survived group clearance")
		}
		time.Sleep(10 * time.Millisecond)
	}
	members, err := flowProcessGroupMembers(leaderPID)
	if err != nil {
		t.Fatal(err)
	}
	if len(members) != 0 {
		t.Fatalf("process group still has live members after orphan clearance: %+v", members)
	}
}

func TestFlowProcessClearWaitsAndReportsUnemptyGroup(t *testing.T) {
	f := newFlowTestFixture(t, "exit 0", "exit 0")
	process := f.startCall(t, func(int) (string, error) { return "ticket", nil })
	if err := process.Wait(); err != nil {
		t.Fatal(err)
	}
	real := process.(*flowOSProcess)
	real.adapter.platform = &flowTestPlatform{stuck: true}
	if err := process.Clear(); !errors.Is(err, ErrFlowGroupNotClear) {
		t.Fatalf("Clear must report a mechanically unempty group, got %v", err)
	}
}

func TestFlowProcessKillClearsBackgroundChild(t *testing.T) {
	f := newFlowTestFixture(t, `
sleep 30 &
child=$!
printf '%s\n' "$child" > "$TAKO_FLOW_CALL_ROOT/child"
wait "$child"
`, "exit 0")
	process := f.startCall(t, func(int) (string, error) { return "ticket", nil })
	childPath := filepath.Join(f.callRoot, "child")
	deadline := time.Now().Add(3 * time.Second)
	for {
		if _, err := os.Stat(childPath); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("background child did not start")
		}
		time.Sleep(10 * time.Millisecond)
	}
	raw, err := os.ReadFile(childPath)
	if err != nil {
		t.Fatal(err)
	}
	var child int
	if _, err := fmt.Sscan(string(raw), &child); err != nil || child <= 0 {
		t.Fatal("invalid child pid")
	}
	if err := process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = process.Wait()
	if err := process.Clear(); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Kill(child, 0); err == nil {
		t.Fatal("background child survived mechanical group clearance")
	}
}

func TestFlowHostRunnerFramesPipesAndStderr(t *testing.T) {
	f := newFlowTestFixture(t, "exit 0", `
IFS= read -r execute
printf '%s\n' '{"v":1,"op":"ready","pid":123,"scriptSha256":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}'
printf '%s\n' '{"v":1,"op":"settled","requestId":"hr_1","status":"succeeded","resultPath":"runtime/flows/flow_process_test/fx_process_test/final.json","error":null}'
printf '%s\n' 'host-stderr-marker' >&2
`)
	host, err := f.adapter.HostRunner().Start(context.Background(), FlowHostExecute{
		V: 1, Op: "execute", FlowID: f.exec.FlowID, ExecutionID: f.exec.ID, AttemptID: f.exec.AttemptID,
		Script: "result = 1", Args: map[string]any{}, MaxConcurrentCalls: 8, ProjectRoot: f.exec.WorkspaceRoot,
	})
	if err != nil {
		t.Fatal(err)
	}
	ready := waitFlowHostFrame(t, host)
	if _, ok := ready.(*FlowReadyFrame); !ok {
		t.Fatalf("expected ready frame, got %T", ready)
	}
	settled := waitFlowHostFrame(t, host)
	if _, ok := settled.(*FlowSettledFrame); !ok {
		t.Fatalf("expected settled frame, got %T", settled)
	}
	if err := host.Wait(); err != nil {
		t.Fatal(err)
	}
	if err := host.Clear(); err != nil {
		t.Fatal(err)
	}
	logData, err := os.ReadFile(filepath.Join(f.exec.ExecutionRoot, "host.log"))
	if err != nil || !strings.Contains(string(logData), "host-stderr-marker") {
		t.Fatal("Host stderr was not written to the execution root")
	}
	if len(f.sandbox.hostSpecs) != 1 || len(f.sandbox.hostSpecs[0].Env) != 0 {
		t.Fatal("Host environment entered the sandbox launch specification")
	}
	if f.network.hostReleased != 1 {
		t.Fatal("Host network was not released")
	}
}

func TestFlowHostRunnerCancelAndKillClear(t *testing.T) {
	t.Run("cancel", func(t *testing.T) {
		f := newFlowTestFixture(t, "exit 0", `
IFS= read -r execute
printf '%s\n' '{"v":1,"op":"ready","pid":123,"scriptSha256":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}'
IFS= read -r cancel
printf '%s\n' '{"v":1,"op":"cancel_ack","requestId":"hr_1"}'
printf '%s\n' '{"v":1,"op":"settled","requestId":"hr_1","status":"failed","error":{"code":"cancelled","message":"cancelled"}}'
`)
		host, err := f.adapter.HostRunner().Start(context.Background(), FlowHostExecute{
			V: 1, Op: "execute", FlowID: f.exec.FlowID, ExecutionID: f.exec.ID, AttemptID: f.exec.AttemptID,
			Script: "result = 1", Args: map[string]any{}, MaxConcurrentCalls: 8, ProjectRoot: f.exec.WorkspaceRoot,
		})
		if err != nil {
			t.Fatal(err)
		}
		_ = waitFlowHostFrame(t, host)
		if err := host.Cancel("user_stop"); err != nil {
			t.Fatal(err)
		}
		if _, ok := waitFlowHostFrame(t, host).(*FlowCancelAckFrame); !ok {
			t.Fatal("missing cancel acknowledgement")
		}
		if _, ok := waitFlowHostFrame(t, host).(*FlowSettledFrame); !ok {
			t.Fatal("missing settled frame after cancel")
		}
		if err := host.Wait(); err != nil {
			t.Fatal(err)
		}
		if err := host.Clear(); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("kill", func(t *testing.T) {
		f := newFlowTestFixture(t, "exit 0", "sleep 30")
		host, err := f.adapter.HostRunner().Start(context.Background(), FlowHostExecute{
			V: 1, Op: "execute", FlowID: f.exec.FlowID, ExecutionID: f.exec.ID, AttemptID: f.exec.AttemptID,
			Script: "result = 1", Args: map[string]any{}, MaxConcurrentCalls: 8, ProjectRoot: f.exec.WorkspaceRoot,
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := host.Kill(); err != nil {
			t.Fatal(err)
		}
		_ = host.Wait()
		if err := host.Clear(); err != nil {
			t.Fatal(err)
		}
	})
}

func waitFlowHostFrame(t *testing.T, host FlowHostProcess) any {
	t.Helper()
	select {
	case frame, ok := <-host.Frames():
		if !ok {
			t.Fatal("Host frame channel closed unexpectedly")
		}
		return frame
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for Host frame")
		return nil
	}
}

func TestFlowProcessHostFrameDecoderStrict(t *testing.T) {
	valid := []string{
		`{"v":1,"op":"ready","pid":123,"scriptSha256":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}`,
		`{"v":1,"op":"phase","requestId":"hr_1","name":"plan"}`,
		`{"v":1,"op":"log","requestId":"hr_1","text":"hello"}`,
		`{"v":1,"op":"call","requestId":"hr_1","seq":1,"agent":"researcher","prompt":"hello","concurrency":1}`,
		`{"v":1,"op":"call","requestId":"hr_2","seq":2,"agent":"researcher","concurrency":4,"schema":{},"items":[{"seq":2,"prompt":"a","key":"","label":"","schema":{}},{"seq":3,"prompt":"b","key":"","label":"","schema":{}},{"seq":4,"prompt":"c","key":"","label":"","schema":{}}]}`,
		`{"v":1,"op":"settled","requestId":"hr_1","status":"succeeded","resultPath":"final.json","error":null}`,
		`{"v":1,"op":"cancel_ack","requestId":"hr_1"}`,
	}
	for _, raw := range valid {
		if _, err := DecodeFlowHostOutputFrame([]byte(raw)); err != nil {
			t.Fatalf("valid frame rejected: %s: %v", raw, err)
		}
	}
	invalid := []string{
		`{"v":1,"op":"ready","pid":1,"pid":2,"scriptSha256":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}`,
		`{"v":1,"op":"ready","pid":1,"scriptSha256":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","unknown":true}`,
		`{"v":1,"op":"ready","pid":1,"scriptSha256":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"} {}`,
		`{"v":1,"op":"mystery"}`,
		`{"v":2,"op":"cancel_ack","requestId":"hr_1"}`,
		// 组内从 1 重数、与 frame.Seq=2 不一致——「先 agent 再 map_agent」的旧错误形状
		`{"v":1,"op":"call","requestId":"hr_2","seq":2,"agent":"researcher","concurrency":2,"items":[{"seq":1,"prompt":"a","key":"","label":"","schema":{}},{"seq":2,"prompt":"b","key":"","label":"","schema":{}}]}`,
		strings.Repeat("[", FlowHostMaxJSONDepth+2) + "0" + strings.Repeat("]", FlowHostMaxJSONDepth+2),
		string([]byte{0xff, 0xfe}),
		`{"v":1,"op":"log","requestId":"hr_1","text":"` + strings.Repeat("x", FlowHostMaxLineBytes) + `"}`,
	}
	for _, raw := range invalid {
		if _, err := DecodeFlowHostOutputFrame([]byte(raw)); err == nil {
			t.Fatalf("invalid frame accepted: %.80s", raw)
		}
	}
}

func TestFlowProcessSandboxProbe(t *testing.T) {
	if os.Getenv("TAKO_RUN_FLOW_SANDBOX_PROBE") != "1" {
		t.Skip("set TAKO_RUN_FLOW_SANDBOX_PROBE=1 to run the real platform sandbox probe")
	}
	if runtime.GOOS != "darwin" {
		t.Skip("real probe is only run on this macOS host")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	if err := PreflightFlowSandbox(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestFlowProcessOutputFrameRoundTrip(t *testing.T) {
	frame := &FlowCancelFrame{V: 1, Op: "cancel", Reason: "user_stop"}
	raw, err := json.Marshal(frame)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := DecodeFlowHostFrame(raw)
	if err != nil {
		t.Fatal(err)
	}
	cancel, ok := decoded.(*FlowCancelFrame)
	if !ok || cancel.Reason != "user_stop" {
		t.Fatal("Driver-to-Host frame round trip changed the contract")
	}
}
