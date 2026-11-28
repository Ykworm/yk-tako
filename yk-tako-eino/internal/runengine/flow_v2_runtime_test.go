package runengine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/schema"
)

func TestFlowProcessIdentitySchemaMapping(t *testing.T) {
	for _, model := range []any{&FlowDriverInstance{}, &FlowExecution{}, &FlowAgentCall{}} {
		s, err := schema.Parse(model, &sync.Map{}, schema.NamingStrategy{})
		if err != nil {
			t.Fatal(err)
		}
		for field, column := range map[string]string{
			"InstanceID": "instance_id", "DriverInstanceID": "driver_instance_id",
			"PID": "pid", "OwnerPID": "owner_pid", "DriverPID": "driver_pid",
			"HostPID": "host_pid", "HostPGID": "host_pgid", "PGID": "pgid",
			"ProcessStart": "process_start", "DriverProcessStart": "driver_process_start",
			"OwnerProcessStart": "owner_process_start", "HostProcessStart": "host_process_start",
		} {
			f := s.LookUpField(field)
			if f == nil {
				continue
			}
			if f.DBName != column {
				t.Fatalf("%T.%s column = %s, want %s", model, field, f.DBName, column)
			}
		}
	}
}

type flowRuntimeTestSandbox struct{ err error }

func (s flowRuntimeTestSandbox) Preflight(context.Context) error { return s.err }

type flowRuntimeTestReconciler struct {
	mu      sync.Mutex
	calls   int
	request FlowRuntimeReconcileRequest
	err     error
}

func (r *flowRuntimeTestReconciler) ReconcileFlowRuntime(_ context.Context, req FlowRuntimeReconcileRequest) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls++
	r.request = req
	return r.err
}

type flowRuntimeTestStore struct {
	mu sync.Mutex

	events                []string
	claims                []FlowV2ClaimRequest
	claimQueue            []string
	emptyClaimNil         bool
	reportQueued          bool
	claimed               map[string]FlowV2Claim
	status                map[string]string
	running               map[string]int
	drivers               int64
	executions            int64
	max                   int
	drain                 *FlowDrainingBuild
	released              bool
	beginErr              error
	releaseErr            error
	terminalBeforeRelease bool
	terminalOnRelease     bool
	cleanupCalls          int
	cleanupErr            error
	cleanupNow            time.Time
	cleanupLimit          int
	contextCancellations  int
	replayErrs            []error
	onEvent               func(string)
	notify                chan string
}

func newFlowRuntimeTestStore() *flowRuntimeTestStore {
	return &flowRuntimeTestStore{
		claimed: make(map[string]FlowV2Claim), status: make(map[string]string), running: make(map[string]int), max: 8,
		notify: make(chan string, 64),
	}
}

func (s *flowRuntimeTestStore) event(name string) {
	s.mu.Lock()
	s.events = append(s.events, name)
	select {
	case s.notify <- name:
	default:
	}
	callback := s.onEvent
	s.mu.Unlock()
	if callback != nil {
		callback(name)
	}
}

func (s *flowRuntimeTestStore) snapshotEvents() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.events...)
}

func (s *flowRuntimeTestStore) HasQueuedFlowV2(_ context.Context) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.claimQueue) > 0 || s.reportQueued, nil
}

func (s *flowRuntimeTestStore) ClaimQueuedFlowV2(_ context.Context, req FlowV2ClaimRequest) (*FlowV2Claim, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.claims = append(s.claims, req)
	if s.drain != nil && s.drain.ReleasedAt == nil {
		return nil, ErrFlowV2Busy
	}
	if len(s.claimQueue) == 0 {
		if s.emptyClaimNil {
			return nil, nil
		}
		return nil, ErrFlowV2Busy
	}
	var tenant string
	quota := false
	for len(s.claimQueue) > 0 {
		candidate := s.claimQueue[0]
		s.claimQueue = s.claimQueue[1:]
		if s.running[candidate] >= s.max {
			quota = true
			continue
		}
		tenant = candidate
		break
	}
	if tenant == "" {
		if quota {
			return nil, ErrFlowV2Quota
		}
		return nil, ErrFlowV2Busy
	}
	id := fmt.Sprintf("fex_%s_%d", tenant, len(s.claimed)+1)
	pid, start := req.DriverPID, req.DriverProcessStart
	if pid == 0 {
		pid, start = 101, "start-101"
	}
	status := FlowExecutionRunning
	if s.terminalBeforeRelease {
		status = FlowExecutionSucceeded
	}
	claim := FlowV2Claim{
		Flow: FlowRun{ID: "flow_" + id, TenantID: tenant, Status: FlowStatusRunning},
		Execution: FlowExecution{ID: id, FlowID: "flow_" + id, Status: status,
			DriverLeaseEpoch: 1, DriverInstanceID: req.DriverInstanceID, DriverPID: &pid, DriverProcessStart: start},
		Instance: FlowDriverInstance{InstanceID: req.DriverInstanceID, PID: pid, ProcessStart: start, State: "active"},
	}
	s.claimed[id] = claim
	s.status[id] = status
	s.running[tenant]++
	s.drivers++
	s.executions++
	return &claim, nil
}

func (s *flowRuntimeTestStore) contextError(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		s.mu.Lock()
		s.contextCancellations++
		s.mu.Unlock()
		return err
	}
	return nil
}

func (s *flowRuntimeTestStore) RecordFlowDriverDeathV2(ctx context.Context, executionID, _ string) error {
	if err := s.contextError(ctx); err != nil {
		return err
	}
	s.event("death:" + executionID)
	return nil
}

func (s *flowRuntimeTestStore) AttestFlowExecutionClearanceV2(ctx context.Context, executionID, _, _ string) error {
	if err := s.contextError(ctx); err != nil {
		return err
	}
	s.event("attest:" + executionID)
	return nil
}

func (s *flowRuntimeTestStore) ReplayFlowRuntimeReceiptsV2(ctx context.Context, claim FlowV2Claim) error {
	if err := s.contextError(ctx); err != nil {
		return err
	}
	s.event("replay:" + claim.Execution.ID)
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.replayErrs) == 0 {
		return nil
	}
	err := s.replayErrs[0]
	s.replayErrs = s.replayErrs[1:]
	return err
}

func (s *flowRuntimeTestStore) ConvergeFlowV2(ctx context.Context, req FlowV2SupervisorRequest) (FlowRun, error) {
	if err := s.contextError(ctx); err != nil {
		return FlowRun{}, err
	}
	if !req.ProcessGroupsEmpty {
		return FlowRun{}, ErrFlowV2Clearance
	}
	s.event("converge:" + req.ExecutionID)
	s.mu.Lock()
	defer s.mu.Unlock()
	claim := s.claimed[req.ExecutionID]
	if s.status[req.ExecutionID] == FlowExecutionSucceeded {
		return claim.Flow, nil
	}
	if claim.Flow.TenantID != "" {
		s.running[claim.Flow.TenantID]--
	}
	s.executions--
	return claim.Flow, nil
}

func (s *flowRuntimeTestStore) MarkFlowRuntimeClearingV2(ctx context.Context, claim FlowV2Claim, _ string) error {
	if err := s.contextError(ctx); err != nil {
		return err
	}
	s.event("clearing:" + claim.Execution.ID)
	return nil
}

func (s *flowRuntimeTestStore) RecoverFlowRuntimeExecutionV2(ctx context.Context, claim FlowV2Claim, _ string) error {
	if err := s.contextError(ctx); err != nil {
		return err
	}
	s.event("recover:" + claim.Execution.ID)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.status[claim.Execution.ID] == FlowExecutionRunning {
		s.status[claim.Execution.ID] = FlowExecutionInterrupted
	}
	return nil
}

func (s *flowRuntimeTestStore) ReleaseFlowRuntimeDriverV2(_ context.Context, claim FlowV2Claim) error {
	s.event("release:" + claim.Execution.ID)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.terminalOnRelease {
		s.status[claim.Execution.ID] = FlowExecutionSucceeded
	}
	if s.status[claim.Execution.ID] != FlowExecutionRunning ||
		claim.Instance.PID != 101 || claim.Instance.ProcessStart != "start-101" {
		return ErrFlowRuntimeOwnership
	}
	return s.releaseErr
}

func (s *flowRuntimeTestStore) GetFlowRuntimeExecutionV2(ctx context.Context, executionID string) (FlowExecution, error) {
	if err := s.contextError(ctx); err != nil {
		return FlowExecution{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	claim, ok := s.claimed[executionID]
	if !ok {
		return FlowExecution{}, gorm.ErrRecordNotFound
	}
	execution := claim.Execution
	execution.Status = s.status[executionID]
	return execution, nil
}

func (s *flowRuntimeTestStore) CleanupDueFlowV2CallRoles(_ context.Context, now time.Time, limit int) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cleanupCalls++
	s.cleanupNow, s.cleanupLimit = now, limit
	return 0, s.cleanupErr
}

func (s *flowRuntimeTestStore) CompleteFlowRuntimeInstanceV2(ctx context.Context, executionID string) error {
	if err := s.contextError(ctx); err != nil {
		return err
	}
	s.event("complete:" + executionID)
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.claimed[executionID]; ok && s.drivers > 0 {
		s.drivers--
	}
	return nil
}

func (s *flowRuntimeTestStore) BeginFlowRuntimeDrainV2(_ context.Context, buildID string, now, forceAfter time.Time) (FlowDrainingBuild, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.beginErr != nil {
		return FlowDrainingBuild{}, s.beginErr
	}
	if s.drain == nil {
		s.drain = &FlowDrainingBuild{BinaryBuildID: buildID, RequestedAt: now, DrainAfter: now, ForceAfter: forceAfter}
	}
	return *s.drain, nil
}

func (s *flowRuntimeTestStore) FlowRuntimeBuildActivityV2(context.Context, string) (FlowRuntimeBuildActivity, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return FlowRuntimeBuildActivity{ActiveExecutions: s.executions, ActiveDrivers: s.drivers}, nil
}

func (s *flowRuntimeTestStore) ReleaseFlowRuntimeDrainV2(_ context.Context, buildID string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.drain == nil || s.drain.BinaryBuildID != buildID || s.executions != 0 || s.drivers != 0 {
		return false, nil
	}
	if s.drain.ReleasedAt != nil {
		return true, nil
	}
	now := time.Now()
	s.drain.ReleasedAt = &now
	s.released = true
	return true, nil
}

type flowRuntimeTestLauncher struct {
	process   *flowRuntimeTestProcess
	release   chan []byte
	aborted   chan struct{}
	abortOnce sync.Once
	starts    int
	bind      func(FlowV2Claim)
}

func (l *flowRuntimeTestLauncher) StartFlowDriverLauncher(context.Context, FlowProcessSpec) (FlowRuntimeLaunchedProcess, error) {
	l.starts++
	return FlowRuntimeLaunchedProcess{
		Process: l.process,
		Release: func(raw []byte) error { l.release <- raw; return nil },
		Abort:   func() { l.abortOnce.Do(func() { close(l.aborted) }) },
		Bind:    l.bind,
	}, nil
}

type flowRuntimeTestProcess struct {
	pid       int
	start     string
	wait      chan error
	waitOnce  sync.Once
	killOnce  sync.Once
	clearMu   sync.Mutex
	clearErrs []error
	clear     chan string
	killed    chan struct{}
}

func newFlowRuntimeTestProcess() *flowRuntimeTestProcess {
	return &flowRuntimeTestProcess{
		pid: 101, start: "start-101", wait: make(chan error, 1), clear: make(chan string, 32), killed: make(chan struct{}),
	}
}

func (p *flowRuntimeTestProcess) PID() int                          { return p.pid }
func (p *flowRuntimeTestProcess) PGID() int                         { return p.pid }
func (p *flowRuntimeTestProcess) ProcessStart() string              { return p.start }
func (p *flowRuntimeTestProcess) Resource() (map[string]any, error) { return map[string]any{}, nil }
func (p *flowRuntimeTestProcess) Wait() error                       { return <-p.wait }
func (p *flowRuntimeTestProcess) Clear() error {
	p.clearMu.Lock()
	var err error
	if len(p.clearErrs) > 0 {
		err = p.clearErrs[0]
		p.clearErrs = p.clearErrs[1:]
	}
	p.clearMu.Unlock()
	p.clear <- fmt.Sprintf("clear:%v", err)
	return err
}
func (p *flowRuntimeTestProcess) Kill() error {
	p.killOnce.Do(func() { close(p.killed) })
	return nil
}
func (p *flowRuntimeTestProcess) exit(err error) { p.waitOnce.Do(func() { p.wait <- err }) }

func flowRuntimeTestConfig() FlowRuntimeConfig {
	return FlowRuntimeConfig{
		BinaryBuildID: "build-test", Interval: -1, HostID: "host-test", BootID: "boot-test",
		OwnerPID: 42, OwnerProcessStart: "owner-start", WorkspaceRoot: "/tmp/flow-runtime-test",
		Sandbox: flowRuntimeTestSandbox{}, Now: time.Now,
		RoleAdminPreflight: func(context.Context, string) error { return nil },
	}
}

func newFlowRuntimeForTest(t *testing.T, store *flowRuntimeTestStore, factory FlowDriverFactory) (*FlowV2Runtime, FlowRuntimeConfig) {
	t.Helper()
	t.Setenv("TAKO_FLOW_ROLE_ADMIN_DSN", "postgres://role-admin/test")
	cfg := flowRuntimeTestConfig()
	cfg.Reconciler = &flowRuntimeTestReconciler{}
	r, err := NewFlowRuntime(store, nil, factory, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.Ready(); err != nil {
		t.Fatal(err)
	}
	return r, cfg
}

func waitForFlowRuntimeEvent(t *testing.T, ch <-chan string, want string) {
	t.Helper()
	deadline := time.NewTimer(3 * time.Second)
	defer deadline.Stop()
	for {
		select {
		case got := <-ch:
			if got == want {
				return
			}
		case <-deadline.C:
			t.Fatalf("timed out waiting for %q", want)
		}
	}
}

func TestFlowRuntimeReadyFailsClosed(t *testing.T) {
	t.Setenv("TAKO_FLOW_ROLE_ADMIN_DSN", "postgres://role-admin/test")
	factory := func(context.Context, FlowV2Claim, FlowProcessSpec) (FlowProcess, error) { return nil, nil }
	t.Run("unavailable build", func(t *testing.T) {
		cfg := flowRuntimeTestConfig()
		cfg.BinaryBuildID = "unavailable"
		r, err := NewFlowRuntime(newFlowRuntimeTestStore(), nil, factory, cfg)
		if err != nil {
			t.Fatal(err)
		}
		if err := r.Ready(); err == nil {
			t.Fatal("Ready accepted unavailable build id")
		}
	})
	t.Run("sandbox preflight", func(t *testing.T) {
		cfg := flowRuntimeTestConfig()
		cfg.Sandbox = flowRuntimeTestSandbox{err: errors.New("isolation probe failed")}
		r, err := NewFlowRuntime(newFlowRuntimeTestStore(), nil, factory, cfg)
		if err != nil {
			t.Fatal(err)
		}
		if err := r.Ready(); err == nil {
			t.Fatal("Ready accepted failed sandbox preflight")
		}
	})
	t.Run("role admin dsn", func(t *testing.T) {
		t.Setenv("TAKO_FLOW_ROLE_ADMIN_DSN", "")
		cfg := flowRuntimeTestConfig()
		r, err := NewFlowRuntime(newFlowRuntimeTestStore(), nil, factory, cfg)
		if err != nil {
			t.Fatal(err)
		}
		if err := r.Ready(); err == nil {
			t.Fatal("Ready accepted missing role-admin DSN")
		}
	})
	t.Run("missing reconciler", func(t *testing.T) {
		cfg := flowRuntimeTestConfig()
		r, err := NewFlowRuntime(newFlowRuntimeTestStore(), nil, factory, cfg)
		if err != nil {
			t.Fatal(err)
		}
		if err := r.Ready(); err == nil {
			t.Fatal("Ready accepted missing startup reconciliation")
		}
	})
}

func TestFlowRuntimeWakeOnlySchedulesAndStartDoesNotBlock(t *testing.T) {
	store := newFlowRuntimeTestStore()
	store.claimQueue = []string{"tenant-a"}
	process := newFlowRuntimeTestProcess()
	factoryCalls := make(chan FlowProcessSpec, 1)
	factory := func(_ context.Context, claim FlowV2Claim, spec FlowProcessSpec) (FlowProcess, error) {
		if spec.ExecutionID != claim.Execution.ID {
			t.Errorf("execution id = %q", spec.ExecutionID)
		}
		factoryCalls <- spec
		return process, nil
	}
	r, _ := newFlowRuntimeForTest(t, store, factory)
	r.clearTree = func(FlowExecution) error { return process.Clear() }
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	returned := make(chan func(), 1)
	go func() { returned <- r.Start(ctx) }()
	var stop func()
	select {
	case stop = <-returned:
	case <-time.After(time.Second):
		t.Fatal("Start blocked")
	}
	defer stop()
	r.Wake("flow-a")
	select {
	case spec := <-factoryCalls:
		if spec.Env["TAKO_INTERNAL_MODE"] != "flow-driver" || spec.Command == "" {
			t.Fatalf("invalid internal driver spec: %#v", spec)
		}
		for key := range spec.Env {
			if key == "HOME" || key == "TMPDIR" || key == "HTTP_PROXY" || key == "OPENAI_API_KEY" {
				t.Fatalf("ordinary environment leaked into driver: %s", key)
			}
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Wake did not schedule")
	}
	store.mu.Lock()
	claims := len(store.claims)
	store.mu.Unlock()
	if claims < 1 {
		t.Fatalf("Claim calls = %d, want at least 1", claims)
	}
	process.exit(nil)
	waitForFlowRuntimeEvent(t, process.clear, "clear:<nil>")
}

func TestFlowRuntimeLauncherClaimAndReleaseHandshake(t *testing.T) {
	store := newFlowRuntimeTestStore()
	store.claimQueue = []string{"tenant-a"}
	process := newFlowRuntimeTestProcess()
	launcher := &flowRuntimeTestLauncher{process: process, release: make(chan []byte, 1), aborted: make(chan struct{})}
	cfg := flowRuntimeTestConfig()
	cfg.Launcher = launcher
	cfg.Reconciler = &flowRuntimeTestReconciler{}
	t.Setenv("TAKO_FLOW_ROLE_ADMIN_DSN", "postgres://role-admin/test")
	r, err := NewFlowRuntime(store, nil, nil, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.Ready(); err != nil {
		t.Fatal(err)
	}
	r.schedule(context.Background())
	store.mu.Lock()
	req := store.claims[0]
	claim := store.claimed["fex_tenant-a_1"]
	store.mu.Unlock()
	if req.DriverPID != 101 || req.DriverProcessStart != "start-101" {
		t.Fatalf("Claim did not use launcher identity: %#v", req)
	}
	select {
	case raw := <-launcher.release:
		var startup flowRuntimeDriverStartup
		if err := json.Unmarshal(raw, &startup); err != nil || startup.SchemaVersion != 1 || startup.FlowID != claim.Flow.ID ||
			startup.ExecutionID != claim.Execution.ID || startup.AttemptID != claim.Execution.ID || startup.BinaryBuildID != "build-test" {
			t.Fatalf("invalid startup identity: %s (%v)", raw, err)
		}
	default:
		t.Fatal("launcher was not released")
	}
	events := store.snapshotEvents()
	if indexFlowRuntimeEvent(events, "release:") < 0 {
		t.Fatalf("Store released_at was not persisted: %v", events)
	}
	store.mu.Lock()
	store.status[claim.Execution.ID] = FlowExecutionSucceeded
	store.mu.Unlock()
	process.exit(nil)
	waitForFlowRuntimeEvent(t, store.notify, "complete:"+claim.Execution.ID)
}

func TestFlowRuntimeLauncherSupervisesClaimedControlFailure(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("Flow acceptance control supports Darwin and Linux")
	}
	clearFlowAcceptanceEnvironment(t)
	control := t.TempDir()
	if err := os.Chmod(control, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TAKO_FLOW_ACCEPTANCE", "1")
	t.Setenv(flowAcceptanceControlEnv, control)

	store := newFlowRuntimeTestStore()
	store.claimQueue = []string{"tenant-a"}
	process := newFlowRuntimeTestProcess()
	launcher := &flowRuntimeTestLauncher{
		process: process, release: make(chan []byte, 1), aborted: make(chan struct{}),
		bind: func(FlowV2Claim) {
			if err := os.Chmod(control, 0o755); err != nil {
				t.Errorf("break private control directory: %v", err)
			}
		},
	}
	cfg := flowRuntimeTestConfig()
	cfg.Launcher = launcher
	cfg.Reconciler = &flowRuntimeTestReconciler{}
	t.Setenv("TAKO_FLOW_ROLE_ADMIN_DSN", "postgres://role-admin/test")
	r, err := NewFlowRuntime(store, nil, nil, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.Ready(); err != nil {
		t.Fatal(err)
	}
	claim, err := r.claimWithLauncher(context.Background())
	if err != nil || claim == nil {
		t.Fatalf("claimed control failure did not enter supervision: claim=%#v err=%v", claim, err)
	}
	select {
	case <-launcher.aborted:
	default:
		t.Fatal("claimed launcher was not aborted after control failure")
	}
	select {
	case <-launcher.release:
		t.Fatal("claimed launcher was released after control failure")
	default:
	}
	if active := r.ActiveExecutions(); len(active) != 1 || active[0] != claim.Execution.ID {
		t.Fatalf("claimed launcher is not actively supervised: %v", active)
	}

	var killed bool
	r.killTree = func(FlowExecution, FlowDriverInstance) error {
		killed = true
		return nil
	}
	r.clearTree = func(FlowExecution) error { return nil }
	process.exit(errors.New("launcher aborted after control failure"))
	waitForFlowRuntimeEvent(t, store.notify, "complete:"+claim.Execution.ID)
	if !killed {
		t.Fatal("claimed control failure did not clear the persisted process tree")
	}
	events := store.snapshotEvents()
	for _, want := range []string{"death:", "attest:", "recover:", "converge:", "complete:"} {
		if !containsFlowRuntimeEvent(events, want) {
			t.Fatalf("missing %q after claimed control failure: %v", want, events)
		}
	}
	if active := r.ActiveExecutions(); len(active) != 0 {
		t.Fatalf("completed supervision remained active: %v", active)
	}
}

func TestFlowRuntimeLauncherAbortsWhenClaimFails(t *testing.T) {
	store := newFlowRuntimeTestStore()
	// HasQueued 为真才会起 launcher；Claim 时队列已空则回 Busy，须 Abort。
	store.reportQueued = true
	process := newFlowRuntimeTestProcess()
	launcher := &flowRuntimeTestLauncher{process: process, release: make(chan []byte, 1), aborted: make(chan struct{})}
	cfg := flowRuntimeTestConfig()
	cfg.Launcher = launcher
	cfg.Reconciler = &flowRuntimeTestReconciler{}
	t.Setenv("TAKO_FLOW_ROLE_ADMIN_DSN", "postgres://role-admin/test")
	r, err := NewFlowRuntime(store, nil, nil, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.Ready(); err != nil {
		t.Fatal(err)
	}
	r.schedule(context.Background())
	select {
	case <-launcher.aborted:
	default:
		t.Fatal("unclaimed launcher was not aborted")
	}
	if len(r.ActiveExecutions()) != 0 {
		t.Fatal("unclaimed launcher entered owned registry")
	}
}

func TestFlowRuntimeLauncherAbortsWhenReleaseRecordFails(t *testing.T) {
	store := newFlowRuntimeTestStore()
	store.claimQueue = []string{"tenant-a"}
	store.releaseErr = errors.New("release record failed")
	process := newFlowRuntimeTestProcess()
	launcher := &flowRuntimeTestLauncher{process: process, release: make(chan []byte, 1), aborted: make(chan struct{})}
	cfg := flowRuntimeTestConfig()
	cfg.Launcher = launcher
	cfg.Reconciler = &flowRuntimeTestReconciler{}
	t.Setenv("TAKO_FLOW_ROLE_ADMIN_DSN", "postgres://role-admin/test")
	r, err := NewFlowRuntime(store, nil, nil, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.Ready(); err != nil {
		t.Fatal(err)
	}
	r.schedule(context.Background())
	select {
	case <-launcher.aborted:
	default:
		t.Fatal("launcher was released after released_at persistence failed")
	}
	select {
	case <-launcher.release:
		t.Fatal("release byte was sent after released_at persistence failed")
	default:
	}
	if len(r.ActiveExecutions()) != 0 {
		t.Fatal("unreleased launcher entered owned registry")
	}
}

func TestFlowRuntimeOSLauncherAbortReclaimsBlockedProcess(t *testing.T) {
	launched, err := (flowRuntimeOSLauncher{}).StartFlowDriverLauncher(context.Background(), FlowProcessSpec{
		Command: os.Args[0], Env: map[string]string{"PATH": "/usr/bin:/bin", "TAKO_INTERNAL_MODE": flowRuntimeDriverMode},
	})
	if err != nil {
		t.Fatal(err)
	}
	launched.Abort()
	if err := launched.Process.Wait(); err == nil {
		t.Fatal("unreleased launcher exited successfully")
	}
	if err := launched.Process.Clear(); err != nil {
		t.Fatalf("aborted launcher process group is not clear: %v", err)
	}
}

func TestFlowRuntimeDriverProcessSignalRequiresCurrentIdentity(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("process-group signals support Darwin and Linux")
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
	process := &flowRuntimeDriverProcess{pid: child.Process.Pid, pgid: child.Process.Pid, start: "wrong-start"}
	if err := process.Kill(); !errors.Is(err, ErrFlowGroupNotClear) {
		t.Fatalf("mismatched Driver identity was killable: %v", err)
	}
	if err := syscall.Kill(child.Process.Pid, 0); err != nil {
		t.Fatalf("mismatched Driver identity group was signaled: %v", err)
	}
	process.start = start
	if err := process.Kill(); err != nil {
		t.Fatalf("current Driver identity was not killed: %v", err)
	}
	_ = child.Wait()
}

func TestFlowRuntimeAbnormalExitOrdersDeathClearanceAndConvergence(t *testing.T) {
	store := newFlowRuntimeTestStore()
	store.claimQueue = []string{"tenant-a"}
	process := newFlowRuntimeTestProcess()
	process.clearErrs = []error{ErrFlowV2Clearance, nil}
	factory := func(context.Context, FlowV2Claim, FlowProcessSpec) (FlowProcess, error) { return process, nil }
	r, _ := newFlowRuntimeForTest(t, store, factory)
	r.clearTree = func(FlowExecution) error { return process.Clear() }
	claim, err := r.claim(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	roster := `[{"pid":202,"pgid":202,"role":"host","processStart":"host-start"}]`
	store.mu.Lock()
	stored := store.claimed[claim.Execution.ID]
	stored.Execution.RootPIDsJSON = roster
	store.claimed[stored.Execution.ID] = stored
	store.mu.Unlock()
	var killedRoster string
	r.killTree = func(execution FlowExecution, instance FlowDriverInstance) error {
		killedRoster = execution.RootPIDsJSON
		if instance.InstanceID != stored.Instance.InstanceID {
			t.Errorf("kill used wrong Driver instance: %#v", instance)
		}
		return nil
	}
	if err := r.launch(context.Background(), *claim); err != nil {
		t.Fatal(err)
	}
	process.exit(errors.New("driver crashed"))
	waitForFlowRuntimeEvent(t, store.notify, "complete:"+claim.Execution.ID)
	events := store.snapshotEvents()
	joined := fmt.Sprint(events)
	for _, want := range []string{"death:", "clearing:", "attest:", "replay:", "recover:", "converge:", "complete:"} {
		if !containsFlowRuntimeEvent(events, want) {
			t.Fatalf("missing %q in %s", want, joined)
		}
	}
	if indexFlowRuntimeEvent(events, "attest:") < indexFlowRuntimeEvent(events, "clearing:") ||
		indexFlowRuntimeEvent(events, "replay:") < indexFlowRuntimeEvent(events, "attest:") ||
		indexFlowRuntimeEvent(events, "recover:") < indexFlowRuntimeEvent(events, "replay:") ||
		indexFlowRuntimeEvent(events, "converge:") < indexFlowRuntimeEvent(events, "recover:") {
		t.Fatalf("wrong supervision order: %s", joined)
	}
	if killedRoster != roster {
		t.Fatalf("abnormal exit killed outside the persisted process tree: %q", killedRoster)
	}
	select {
	case <-process.killed:
		t.Fatal("supervisor sent a blind group kill after Driver Wait")
	default:
	}
	store.mu.Lock()
	cancellations := store.contextCancellations
	store.mu.Unlock()
	if cancellations != 0 {
		t.Fatalf("supervision reused a canceled context %d times: %s", cancellations, joined)
	}
}

func TestFlowRuntimeReceiptReplayFailureRetriesBeforeConvergence(t *testing.T) {
	store := newFlowRuntimeTestStore()
	store.claimQueue = []string{"tenant-a"}
	store.replayErrs = []error{errors.New("forced receipt replay failure")}
	process := newFlowRuntimeTestProcess()
	factory := func(context.Context, FlowV2Claim, FlowProcessSpec) (FlowProcess, error) { return process, nil }
	r, _ := newFlowRuntimeForTest(t, store, factory)
	r.clearTree = func(FlowExecution) error { return nil }
	claim, err := r.claim(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if err := r.launch(context.Background(), *claim); err != nil {
		t.Fatal(err)
	}
	process.exit(errors.New("driver crashed"))
	waitForFlowRuntimeEvent(t, store.notify, "complete:"+claim.Execution.ID)
	events := store.snapshotEvents()
	replays := 0
	recoverAt, completeAt := -1, -1
	for i, event := range events {
		if strings.HasPrefix(event, "replay:") {
			replays++
		}
		if strings.HasPrefix(event, "recover:") && recoverAt < 0 {
			recoverAt = i
		}
		if strings.HasPrefix(event, "complete:") {
			completeAt = i
		}
	}
	if replays != 2 || recoverAt < 0 || completeAt < recoverAt {
		t.Fatalf("receipt replay failure did not retry before convergence: %v", events)
	}
}

func TestFlowRuntimeNormalExitClearsBeforeConvergence(t *testing.T) {
	store := newFlowRuntimeTestStore()
	store.claimQueue = []string{"tenant-a"}
	process := newFlowRuntimeTestProcess()
	factory := func(context.Context, FlowV2Claim, FlowProcessSpec) (FlowProcess, error) { return process, nil }
	r, _ := newFlowRuntimeForTest(t, store, factory)
	claim, err := r.claim(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	store.mu.Lock()
	store.status[claim.Execution.ID] = FlowExecutionSucceeded
	store.mu.Unlock()
	if err := r.launch(context.Background(), *claim); err != nil {
		t.Fatal(err)
	}
	process.exit(nil)
	waitForFlowRuntimeEvent(t, store.notify, "complete:"+claim.Execution.ID)
	events := store.snapshotEvents()
	if indexFlowRuntimeEvent(events, "converge:") < 0 || indexFlowRuntimeEvent(events, "complete:") < 0 {
		t.Fatalf("normal exit did not converge: %v", events)
	}
	for _, event := range events {
		if containsFlowRuntimeEvent([]string{event}, "death:") || containsFlowRuntimeEvent([]string{event}, "attest:") || containsFlowRuntimeEvent([]string{event}, "recover:") {
			t.Fatalf("normal exit used abnormal recovery: %v", events)
		}
	}
}

func TestFlowRuntimeSupervisorUsesPersistedProcessTree(t *testing.T) {
	store := newFlowRuntimeTestStore()
	store.claimQueue = []string{"tenant-a"}
	process := newFlowRuntimeTestProcess()
	process.clearErrs = []error{errors.New("Driver-only clearance must not be used")}
	factory := func(context.Context, FlowV2Claim, FlowProcessSpec) (FlowProcess, error) { return process, nil }
	r, _ := newFlowRuntimeForTest(t, store, factory)
	claim, err := r.claim(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	roster := `[{"pid":202,"pgid":202,"role":"host","processStart":"host-start"},{"pid":303,"pgid":303,"role":"call","processStart":"call-start"}]`
	store.mu.Lock()
	stored := store.claimed[claim.Execution.ID]
	stored.Execution.RootPIDsJSON = roster
	store.claimed[claim.Execution.ID] = stored
	store.mu.Unlock()
	var clearedRoster string
	r.clearTree = func(execution FlowExecution) error {
		clearedRoster = execution.RootPIDsJSON
		return nil
	}
	if err := r.launch(context.Background(), *claim); err != nil {
		t.Fatal(err)
	}
	process.exit(nil)
	waitForFlowRuntimeEvent(t, store.notify, "complete:"+claim.Execution.ID)
	if clearedRoster != roster {
		t.Fatalf("supervisor cleared the wrong process tree: %q", clearedRoster)
	}
}

func TestFlowRuntimeProcessAdmittedDuringDrainRemainsSupervised(t *testing.T) {
	store := newFlowRuntimeTestStore()
	store.claimQueue = []string{"tenant-a"}
	process := newFlowRuntimeTestProcess()
	factory := func(context.Context, FlowV2Claim, FlowProcessSpec) (FlowProcess, error) { return process, nil }
	r, _ := newFlowRuntimeForTest(t, store, factory)
	claim, err := r.claim(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	roster := `[{"pid":202,"pgid":202,"role":"host","processStart":"host-start"}]`
	store.mu.Lock()
	stored := store.claimed[claim.Execution.ID]
	stored.Execution.RootPIDsJSON = roster
	store.claimed[claim.Execution.ID] = stored
	store.mu.Unlock()
	r.mu.Lock()
	r.draining = true
	r.mu.Unlock()
	var killedRoster, clearedRoster string
	r.killTree = func(execution FlowExecution, instance FlowDriverInstance) error {
		killedRoster = execution.RootPIDsJSON
		if instance.InstanceID != claim.Instance.InstanceID {
			t.Fatalf("kill used wrong Driver instance: %#v", instance)
		}
		return process.Kill()
	}
	r.clearTree = func(execution FlowExecution) error {
		clearedRoster = execution.RootPIDsJSON
		return nil
	}
	if err := r.registerOwned(*claim, process); !errors.Is(err, ErrFlowRuntimeDraining) {
		t.Fatalf("register during drain = %v", err)
	}
	select {
	case <-process.killed:
	default:
		t.Fatal("process admitted during drain was not terminated")
	}
	if killedRoster != roster || len(r.ActiveExecutions()) != 1 {
		t.Fatalf("admitted process was not supervised with its tree: active=%d roster=%q", len(r.ActiveExecutions()), killedRoster)
	}
	for _, event := range store.snapshotEvents() {
		if containsFlowRuntimeEvent([]string{event}, "converge:") || containsFlowRuntimeEvent([]string{event}, "complete:") {
			t.Fatalf("converged before process exit and full-tree clearance: %v", event)
		}
	}
	process.exit(nil)
	waitForFlowRuntimeEvent(t, store.notify, "complete:"+claim.Execution.ID)
	if clearedRoster != roster || len(r.ActiveExecutions()) != 0 {
		t.Fatalf("supervisor did not clear and release the full tree: active=%d roster=%q", len(r.ActiveExecutions()), clearedRoster)
	}
}

func TestFlowRuntimeDrainDeadlineDoesNotFabricateClearance(t *testing.T) {
	store := newFlowRuntimeTestStore()
	store.claimQueue = []string{"tenant-a"}
	process := newFlowRuntimeTestProcess()
	process.clearErrs = []error{ErrFlowV2Clearance, ErrFlowV2Clearance, ErrFlowV2Clearance, ErrFlowV2Clearance, ErrFlowV2Clearance, ErrFlowV2Clearance, ErrFlowV2Clearance, nil}
	factory := func(context.Context, FlowV2Claim, FlowProcessSpec) (FlowProcess, error) { return process, nil }
	cfg := flowRuntimeTestConfig()
	cfg.DrainTimeout = 20 * time.Millisecond
	cfg.ForceGrace = 15 * time.Millisecond
	cfg.Reconciler = &flowRuntimeTestReconciler{}
	t.Setenv("TAKO_FLOW_ROLE_ADMIN_DSN", "postgres://role-admin/test")
	r, err := NewFlowRuntime(store, nil, factory, cfg)
	if err != nil {
		t.Fatal(err)
	}
	r.clearTree = func(FlowExecution) error { return process.Clear() }
	r.killTree = func(FlowExecution, FlowDriverInstance) error { return process.Kill() }
	if err := r.Ready(); err != nil {
		t.Fatal(err)
	}
	claim, err := r.claim(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if err := r.launch(context.Background(), *claim); err != nil {
		t.Fatal(err)
	}
	process.exit(errors.New("crashed"))
	report := r.Drain(context.Background())
	if report.Err == nil || !report.ForceAttempted || report.Released {
		t.Fatalf("untruthful drain report: %#v", report)
	}
	select {
	case <-process.killed:
	default:
		t.Fatal("drain deadline did not kill locally owned process")
	}
	for _, event := range store.snapshotEvents() {
		if containsFlowRuntimeEvent([]string{event}, "attest:") || containsFlowRuntimeEvent([]string{event}, "converge:") {
			t.Fatalf("converged without real clearance: %v", event)
		}
	}
	store.mu.Lock()
	draining := store.drain != nil && store.drain.ReleasedAt == nil
	store.mu.Unlock()
	if !draining {
		t.Fatal("failed drain released its PG row")
	}
	process.clearMu.Lock()
	process.clearErrs = []error{nil}
	process.clearMu.Unlock()
	waitForFlowRuntimeEvent(t, store.notify, "complete:"+claim.Execution.ID)
}

func TestFlowRuntimeDrainIdlePersistsAndRefusesClaims(t *testing.T) {
	store := newFlowRuntimeTestStore()
	factory := func(context.Context, FlowV2Claim, FlowProcessSpec) (FlowProcess, error) {
		t.Fatal("factory called while draining")
		return nil, nil
	}
	r, _ := newFlowRuntimeForTest(t, store, factory)
	report := r.Drain(context.Background())
	if report.Err != nil || !report.Released || !r.Draining() {
		t.Fatalf("idle drain failed: %#v", report)
	}
	store.claimQueue = []string{"tenant-a"}
	r.Wake("flow-a")
	if _, err := r.claim(context.Background()); !errors.Is(err, ErrFlowRuntimeDraining) {
		t.Fatalf("Claim after drain = %v", err)
	}
	store.mu.Lock()
	defer store.mu.Unlock()
	if len(store.claims) != 0 {
		t.Fatal("draining runtime called Store Claim")
	}
}

func TestFlowRuntimeTenantConcurrencyUsesClaimBoundary(t *testing.T) {
	store := newFlowRuntimeTestStore()
	store.max = 2
	store.claimQueue = []string{"tenant-a", "tenant-a", "tenant-a", "tenant-b"}
	processes := make([]*flowRuntimeTestProcess, 0, 5)
	factory := func(context.Context, FlowV2Claim, FlowProcessSpec) (FlowProcess, error) {
		p := newFlowRuntimeTestProcess()
		processes = append(processes, p)
		return p, nil
	}
	r, _ := newFlowRuntimeForTest(t, store, factory)
	r.schedule(context.Background())
	store.mu.Lock()
	runningA, runningB := store.running["tenant-a"], store.running["tenant-b"]
	max := store.claims[0].MaxTenantDrivers
	store.mu.Unlock()
	if runningA != 2 || runningB != 1 || max != flowRuntimeDefaultTenantLimit {
		t.Fatalf("tenant concurrency: a=%d b=%d configured=%d", runningA, runningB, max)
	}
	for _, process := range processes {
		process.exit(nil)
	}
}

func TestFlowRuntimeStartupReconcileReceivesLocalIdentity(t *testing.T) {
	store := newFlowRuntimeTestStore()
	reconciler := &flowRuntimeTestReconciler{}
	cfg := flowRuntimeTestConfig()
	cfg.Reconciler = reconciler
	t.Setenv("TAKO_FLOW_ROLE_ADMIN_DSN", "postgres://role-admin/test")
	r, err := NewFlowRuntime(store, nil, func(context.Context, FlowV2Claim, FlowProcessSpec) (FlowProcess, error) { return nil, nil }, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.ReconcileStartup(context.Background()); err != nil {
		t.Fatal(err)
	}
	reconciler.mu.Lock()
	defer reconciler.mu.Unlock()
	if reconciler.calls != 1 || reconciler.request.HostID != cfg.HostID || reconciler.request.BootID != cfg.BootID ||
		reconciler.request.OwnerPID != cfg.OwnerPID || reconciler.request.OwnerProcessStart != cfg.OwnerProcessStart {
		t.Fatalf("wrong reconcile request: %#v", reconciler.request)
	}
}

func TestFlowRuntimeRejectsMismatchedDriverIdentity(t *testing.T) {
	store := newFlowRuntimeTestStore()
	store.claimQueue = []string{"tenant-a"}
	process := newFlowRuntimeTestProcess()
	process.pid = 202
	process.start = "other-start"
	factory := func(context.Context, FlowV2Claim, FlowProcessSpec) (FlowProcess, error) { return process, nil }
	r, _ := newFlowRuntimeForTest(t, store, factory)
	claim, err := r.claim(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if err := r.launch(context.Background(), *claim); !errors.Is(err, ErrFlowRuntimeOwnership) {
		t.Fatalf("mismatched identity accepted: %v", err)
	}
	if len(r.ActiveExecutions()) != 0 {
		t.Fatal("foreign driver identity entered owned registry")
	}
	select {
	case <-process.killed:
	default:
		t.Fatal("newly launched mismatched process was not killed")
	}
}

func TestFlowRuntimeBootIdentityIsStable(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("supported Flow hosts are Linux and macOS")
	}
	first, err := flowRuntimeBootID()
	if err != nil || first == "" {
		t.Fatalf("boot identity unavailable: %q %v", first, err)
	}
	second, err := flowRuntimeBootID()
	if err != nil || second != first {
		t.Fatalf("boot identity changed: %q -> %q (%v)", first, second, err)
	}
}

func TestFlowRuntimeDriverStartupStrictContract(t *testing.T) {
	valid := `{"schemaVersion":1,"flowId":"flow_valid","executionId":"fex_valid","attemptId":"fex_valid","binaryBuildId":"build-valid"}`
	if got, err := ParseFlowRuntimeDriverStartup([]byte(valid)); err != nil || got.FlowID != "flow_valid" || got.ExecutionID != "fex_valid" {
		t.Fatalf("valid startup rejected: %#v %v", got, err)
	}
	if got, err := ReadFlowRuntimeDriverStartup(strings.NewReader(valid + "\n")); err != nil || got.BinaryBuildID != "build-valid" {
		t.Fatalf("stdin startup rejected: %#v %v", got, err)
	}
	invalid := map[string]string{
		"missing field":      `{"schemaVersion":1,"flowId":"flow_valid","executionId":"fex_valid","attemptId":"fex_valid"}`,
		"unknown field":      `{"schemaVersion":1,"flowId":"flow_valid","executionId":"fex_valid","attemptId":"fex_valid","binaryBuildId":"build-valid","extra":true}`,
		"case variant field": `{"schemaVersion":1,"FlowId":"flow_valid","executionId":"fex_valid","attemptId":"fex_valid","binaryBuildId":"build-valid"}`,
		"wrong type":         `{"schemaVersion":"1","flowId":"flow_valid","executionId":"fex_valid","attemptId":"fex_valid","binaryBuildId":"build-valid"}`,
		"null field":         `{"schemaVersion":1,"flowId":"flow_valid","executionId":"fex_valid","attemptId":"fex_valid","binaryBuildId":null}`,
		"duplicate field":    `{"schemaVersion":1,"flowId":"flow_valid","flowId":"flow_other","executionId":"fex_valid","attemptId":"fex_valid","binaryBuildId":"build-valid"}`,
		"trailing value":     valid + ` {}`,
		"trailing garbage":   valid + ` x`,
		"wrong schema":       strings.Replace(valid, `"schemaVersion":1`, `"schemaVersion":2`, 1),
		"attempt mismatch":   strings.Replace(valid, `"attemptId":"fex_valid"`, `"attemptId":"fex_other"`, 1),
		"unavailable build":  strings.Replace(valid, `"build-valid"`, `"unavailable"`, 1),
		"invalid flow id":    strings.Replace(valid, `"flow_valid"`, `"bad/id"`, 1),
		"non-object":         `[]`,
		"oversized":          valid + strings.Repeat(" ", flowRuntimeStartupMaxBytes),
	}
	for name, raw := range invalid {
		t.Run(name, func(t *testing.T) {
			if _, err := ParseFlowRuntimeDriverStartup([]byte(raw)); err == nil {
				t.Fatalf("invalid startup accepted: %s", raw)
			}
		})
	}
}

func TestFlowRuntimeLauncherWithoutQueuedFlowDoesNotStart(t *testing.T) {
	store := newFlowRuntimeTestStore()
	process := newFlowRuntimeTestProcess()
	launcher := &flowRuntimeTestLauncher{process: process, release: make(chan []byte, 1), aborted: make(chan struct{})}
	cfg := flowRuntimeTestConfig()
	cfg.Launcher, cfg.Reconciler = launcher, &flowRuntimeTestReconciler{}
	t.Setenv("TAKO_FLOW_ROLE_ADMIN_DSN", "postgres://role-admin/test")
	r, err := NewFlowRuntime(store, nil, nil, cfg)
	if err != nil || r.Ready() != nil {
		t.Fatalf("runtime setup failed: %v", err)
	}
	claim, err := r.claimWithLauncher(context.Background())
	if err != nil || claim != nil {
		t.Fatalf("empty queue claim = %#v, %v; want nil, nil", claim, err)
	}
	if launcher.starts != 0 {
		t.Fatal("empty queue started a blocked launcher")
	}
	if len(r.ActiveExecutions()) != 0 {
		t.Fatal("empty claim registered an owned execution")
	}
}

func TestFlowRuntimeLauncherReclaimsWhenQueueDrainsBeforeClaim(t *testing.T) {
	store := newFlowRuntimeTestStore()
	store.emptyClaimNil = true
	store.reportQueued = true
	process := newFlowRuntimeTestProcess()
	launcher := &flowRuntimeTestLauncher{process: process, release: make(chan []byte, 1), aborted: make(chan struct{})}
	cfg := flowRuntimeTestConfig()
	cfg.Launcher, cfg.Reconciler = launcher, &flowRuntimeTestReconciler{}
	t.Setenv("TAKO_FLOW_ROLE_ADMIN_DSN", "postgres://role-admin/test")
	r, err := NewFlowRuntime(store, nil, nil, cfg)
	if err != nil || r.Ready() != nil {
		t.Fatalf("runtime setup failed: %v", err)
	}
	claim, err := r.claimWithLauncher(context.Background())
	if err != nil || claim != nil {
		t.Fatalf("empty queue claim = %#v, %v; want nil, nil", claim, err)
	}
	select {
	case <-launcher.aborted:
	default:
		t.Fatal("blocked launcher was not reclaimed after empty claim")
	}
	if len(r.ActiveExecutions()) != 0 {
		t.Fatal("empty claim registered an owned execution")
	}
}

func TestFlowRuntimeLauncherConvergesTerminalExecutionWithoutStoreRelease(t *testing.T) {
	for _, race := range []bool{false, true} {
		t.Run(fmt.Sprintf("release-race-%v", race), func(t *testing.T) {
			store := newFlowRuntimeTestStore()
			store.claimQueue = []string{"tenant-a"}
			store.terminalBeforeRelease = !race
			store.terminalOnRelease = race
			process := newFlowRuntimeTestProcess()
			launcher := &flowRuntimeTestLauncher{process: process, release: make(chan []byte, 1), aborted: make(chan struct{})}
			cfg := flowRuntimeTestConfig()
			cfg.Launcher, cfg.Reconciler = launcher, &flowRuntimeTestReconciler{}
			t.Setenv("TAKO_FLOW_ROLE_ADMIN_DSN", "postgres://role-admin/test")
			r, err := NewFlowRuntime(store, nil, nil, cfg)
			if err != nil || r.Ready() != nil {
				t.Fatalf("runtime setup failed: %v", err)
			}
			if _, err := r.claimWithLauncher(context.Background()); err != nil {
				t.Fatal(err)
			}
			select {
			case <-launcher.aborted:
			default:
				t.Fatal("blocked launcher was not reclaimed after terminal execution")
			}
			select {
			case raw := <-launcher.release:
				t.Fatalf("terminal execution released a new Driver: %s", raw)
			default:
			}
			waitForFlowRuntimeEvent(t, process.clear, "clear:<nil>")
			waitForFlowRuntimeEvent(t, store.notify, "complete:fex_tenant-a_1")
			events := store.snapshotEvents()
			if indexFlowRuntimeEvent(events, "converge:") < 0 || indexFlowRuntimeEvent(events, "complete:") < 0 {
				t.Fatalf("terminal execution did not converge: %v", events)
			}
			if !race && indexFlowRuntimeEvent(events, "release:") >= 0 {
				t.Fatalf("called Store release for already-terminal execution: %v", events)
			}
			if len(r.ActiveExecutions()) != 0 {
				t.Fatal("terminal launcher remained in owned registry")
			}
		})
	}
}

func TestFlowRuntimeCallRoleCleanupFailureDoesNotStopScheduling(t *testing.T) {
	store := newFlowRuntimeTestStore()
	store.claimQueue = []string{"tenant-a"}
	store.cleanupErr = errors.New("role drop failed")
	process := newFlowRuntimeTestProcess()
	r, _ := newFlowRuntimeForTest(t, store, func(context.Context, FlowV2Claim, FlowProcessSpec) (FlowProcess, error) { return process, nil })
	now := time.Unix(123, 0)
	r.cleanupDueCallRoles(context.Background(), now)
	store.mu.Lock()
	calls, gotNow, limit := store.cleanupCalls, store.cleanupNow, store.cleanupLimit
	store.mu.Unlock()
	if calls != 1 || !gotNow.Equal(now) || limit != 100 {
		t.Fatalf("cleanup calls=%d now=%v limit=%d", calls, gotNow, limit)
	}
	r.schedule(context.Background())
	store.mu.Lock()
	claims := len(store.claims)
	store.mu.Unlock()
	if claims == 0 {
		t.Fatal("cleanup failure prevented scheduling")
	}
	process.exit(nil)
	waitForFlowRuntimeEvent(t, store.notify, "complete:fex_tenant-a_1")
}

type flowRuntimeReconcileTestBackend struct {
	claims    []FlowV2Claim
	events    []string
	replayErr error
	settleErr error
}

func (b *flowRuntimeReconcileTestBackend) List(context.Context, string) ([]FlowV2Claim, error) {
	return append([]FlowV2Claim(nil), b.claims...), nil
}
func (b *flowRuntimeReconcileTestBackend) Mark(_ context.Context, claim FlowV2Claim, state string) error {
	b.events = append(b.events, "mark:"+claim.Execution.ID+":"+state)
	return nil
}
func (b *flowRuntimeReconcileTestBackend) ReplayReceipts(_ context.Context, claim FlowV2Claim) error {
	b.events = append(b.events, "replay:"+claim.Execution.ID)
	return b.replayErr
}
func (b *flowRuntimeReconcileTestBackend) Settle(_ context.Context, claim FlowV2Claim, _ string) error {
	b.events = append(b.events, "settle:"+claim.Execution.ID)
	return b.settleErr
}

type flowRuntimeReconcileTestOS struct {
	starts   map[int32]string
	errs     map[int32]error
	clearErr error
	kills    int
}

func (o *flowRuntimeReconcileTestOS) ProcessStart(pid int32) (string, error) {
	if err := o.errs[pid]; err != nil {
		return "", err
	}
	start, ok := o.starts[pid]
	if !ok {
		return "", syscall.ESRCH
	}
	return start, nil
}
func (o *flowRuntimeReconcileTestOS) Kill(_ FlowExecution, instance FlowDriverInstance) error {
	o.kills++
	delete(o.starts, instance.PID)
	return nil
}
func (o *flowRuntimeReconcileTestOS) Clear(FlowExecution) error { return o.clearErr }

func flowRuntimeReconcileFixture(host, boot string) (FlowV2Claim, FlowRuntimeReconcileRequest) {
	pid := int32(101)
	return FlowV2Claim{
		Flow:      FlowRun{ID: "flow_test", TenantID: "tenant-a", WorkspaceID: "workspace-a", Status: FlowStatusRunning},
		Execution: FlowExecution{ID: "fex_test", FlowID: "flow_test", Status: FlowExecutionRunning, DriverPID: &pid, DriverProcessStart: "driver-start", DriverInstanceID: "fdi_test"},
		Instance:  FlowDriverInstance{InstanceID: "fdi_test", BinaryBuildID: "build-test", HostID: host, BootID: boot, PID: pid, ProcessStart: "driver-start", OwnerPID: 84, OwnerProcessStart: "owner-start"},
	}, FlowRuntimeReconcileRequest{BinaryBuildID: "build-test", HostID: "host-test", BootID: "boot-test", OwnerPID: 42, OwnerProcessStart: "owner-start"}
}

func TestFlowRuntimeReconcilerSafetyAndOrdering(t *testing.T) {
	t.Run("foreign host boot never reads or kills driver", func(t *testing.T) {
		claim, req := flowRuntimeReconcileFixture("other-host", "other-boot")
		backend := &flowRuntimeReconcileTestBackend{claims: []FlowV2Claim{claim}}
		os := &flowRuntimeReconcileTestOS{starts: map[int32]string{42: "owner-start", 101: "driver-start"}}
		r := &flowRuntimePGReconciler{backend: backend, os: os, grace: time.Second}
		if err := r.ReconcileFlowRuntime(context.Background(), req); err != nil {
			t.Fatal(err)
		}
		if os.kills != 0 || len(backend.events) != 0 {
			t.Fatalf("foreign execution touched: kills=%d events=%v", os.kills, backend.events)
		}
	})
	t.Run("live driver with live owner untouched", func(t *testing.T) {
		claim, req := flowRuntimeReconcileFixture("host-test", "boot-test")
		claim.Instance.OwnerPID = req.OwnerPID
		backend := &flowRuntimeReconcileTestBackend{claims: []FlowV2Claim{claim}}
		os := &flowRuntimeReconcileTestOS{starts: map[int32]string{42: "owner-start", 101: "driver-start"}}
		r := &flowRuntimePGReconciler{backend: backend, os: os, grace: time.Second}
		if err := r.ReconcileFlowRuntime(context.Background(), req); err != nil || os.kills != 0 || len(backend.events) != 0 {
			t.Fatalf("owned live execution touched: %v %d %v", err, os.kills, backend.events)
		}
	})
	t.Run("another live owner with live driver untouched", func(t *testing.T) {
		claim, req := flowRuntimeReconcileFixture("host-test", "boot-test")
		claim.Instance.OwnerPID = 84
		backend := &flowRuntimeReconcileTestBackend{claims: []FlowV2Claim{claim}}
		os := &flowRuntimeReconcileTestOS{starts: map[int32]string{42: "owner-start", 84: "owner-start", 101: "driver-start"}}
		r := &flowRuntimePGReconciler{backend: backend, os: os, grace: time.Second}
		if err := r.ReconcileFlowRuntime(context.Background(), req); err != nil || os.kills != 0 || len(backend.events) != 0 {
			t.Fatalf("another live owner's execution touched: %v %d %v", err, os.kills, backend.events)
		}
	})
	t.Run("another live owner with dead driver remains owner's responsibility", func(t *testing.T) {
		claim, req := flowRuntimeReconcileFixture("host-test", "boot-test")
		claim.Instance.OwnerPID = 84
		backend := &flowRuntimeReconcileTestBackend{claims: []FlowV2Claim{claim}}
		os := &flowRuntimeReconcileTestOS{starts: map[int32]string{42: "owner-start", 84: "owner-start"}}
		r := &flowRuntimePGReconciler{backend: backend, os: os, grace: time.Second}
		if err := r.ReconcileFlowRuntime(context.Background(), req); err != nil || os.kills != 0 || len(backend.events) != 0 {
			t.Fatalf("live owner's dead Driver was taken over: %v %d %v", err, os.kills, backend.events)
		}
	})
	t.Run("owner identity query failure fails closed", func(t *testing.T) {
		claim, req := flowRuntimeReconcileFixture("host-test", "boot-test")
		claim.Instance.OwnerPID = 84
		backend := &flowRuntimeReconcileTestBackend{claims: []FlowV2Claim{claim}}
		os := &flowRuntimeReconcileTestOS{starts: map[int32]string{42: "owner-start", 101: "driver-start"}, errs: map[int32]error{84: errors.New("identity unavailable")}}
		r := &flowRuntimePGReconciler{backend: backend, os: os, grace: time.Second}
		if err := r.ReconcileFlowRuntime(context.Background(), req); err == nil {
			t.Fatal("owner identity failure was ignored")
		}
		if os.kills != 0 || len(backend.events) != 0 {
			t.Fatalf("owner identity failure touched execution: %d %v", os.kills, backend.events)
		}
	})
	t.Run("live orphan killed before clearance replay and settlement", func(t *testing.T) {
		claim, req := flowRuntimeReconcileFixture("host-test", "boot-test")
		claim.Instance.OwnerProcessStart = "old-owner-start"
		backend := &flowRuntimeReconcileTestBackend{claims: []FlowV2Claim{claim}}
		os := &flowRuntimeReconcileTestOS{starts: map[int32]string{42: "owner-start", 101: "driver-start"}}
		r := &flowRuntimePGReconciler{backend: backend, os: os, grace: time.Second}
		if err := r.ReconcileFlowRuntime(context.Background(), req); err != nil {
			t.Fatal(err)
		}
		want := []string{"mark:fex_test:orphaned", "replay:fex_test", "settle:fex_test"}
		if strings.Join(backend.events, ",") != strings.Join(want, ",") || os.kills != 1 {
			t.Fatalf("wrong reconciliation order: kills=%d events=%v", os.kills, backend.events)
		}
	})
	t.Run("reused pid is not treated as original driver", func(t *testing.T) {
		claim, req := flowRuntimeReconcileFixture("host-test", "boot-test")
		claim.Instance.OwnerProcessStart = "old-owner-start"
		backend := &flowRuntimeReconcileTestBackend{claims: []FlowV2Claim{claim}}
		os := &flowRuntimeReconcileTestOS{starts: map[int32]string{42: "owner-start", 101: "different-start"}}
		r := &flowRuntimePGReconciler{backend: backend, os: os, grace: time.Second}
		if err := r.ReconcileFlowRuntime(context.Background(), req); err != nil {
			t.Fatal(err)
		}
		if len(backend.events) == 0 || backend.events[0] != "mark:fex_test:dead" {
			t.Fatalf("PID reuse was not classified dead: %v", backend.events)
		}
	})
	t.Run("occupied group blocks convergence", func(t *testing.T) {
		claim, req := flowRuntimeReconcileFixture("host-test", "boot-test")
		claim.Instance.OwnerProcessStart = "old-owner-start"
		backend := &flowRuntimeReconcileTestBackend{claims: []FlowV2Claim{claim}}
		os := &flowRuntimeReconcileTestOS{starts: map[int32]string{42: "owner-start"}, clearErr: ErrFlowGroupNotClear}
		r := &flowRuntimePGReconciler{backend: backend, os: os, grace: 35 * time.Millisecond}
		if err := r.ReconcileFlowRuntime(context.Background(), req); !errors.Is(err, ErrFlowGroupNotClear) {
			t.Fatalf("occupied group error = %v", err)
		}
		if strings.Contains(strings.Join(backend.events, ","), "settle:") {
			t.Fatalf("converged occupied group: %v", backend.events)
		}
	})
	t.Run("receipt replay failure blocks settlement", func(t *testing.T) {
		claim, req := flowRuntimeReconcileFixture("host-test", "boot-test")
		claim.Instance.OwnerProcessStart = "old-owner-start"
		backend := &flowRuntimeReconcileTestBackend{claims: []FlowV2Claim{claim}, replayErr: errors.New("corrupt spool")}
		os := &flowRuntimeReconcileTestOS{starts: map[int32]string{42: "owner-start"}}
		r := &flowRuntimePGReconciler{backend: backend, os: os, grace: time.Second}
		if err := r.ReconcileFlowRuntime(context.Background(), req); err == nil {
			t.Fatal("corrupt spool was ignored")
		}
		if strings.Contains(strings.Join(backend.events, ","), "settle:") {
			t.Fatalf("settled despite receipt failure: %v", backend.events)
		}
	})
}

func containsFlowRuntimeEvent(events []string, prefix string) bool {
	for _, event := range events {
		if len(event) >= len(prefix) && event[:len(prefix)] == prefix {
			return true
		}
	}
	return false
}

func indexFlowRuntimeEvent(events []string, prefix string) int {
	for i, event := range events {
		if containsFlowRuntimeEvent([]string{event}, prefix) {
			return i
		}
	}
	return -1
}
