package runengine

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"

	"yk-tako-eino/internal/flowdriver"
	"yk-tako-eino/internal/flowhost"
)

const (
	flowProcessHandshakeArg   = "--tako-flow-process-handshake"
	flowProcessHandshakeMode  = "flow-process-handshake"
	flowAgentMode             = "flow-agent"
	flowHostMode              = "flow-host"
	flowCallTicketEnv         = "TAKO_FLOW_CALL_TICKET"
	flowProcessConfigMaxBytes = 512 << 10
	flowProcessTicketMaxBytes = 64 << 10
	flowHostFrameQueueMax     = 1024
)

// FlowExecutionStore is the existing execution patch surface. Implementations
// must update by execution id and lease epoch; the adapter never writes SQL.
type FlowExecutionStore interface {
	UpdateFlowExecutionV2(context.Context, string, int64, FlowExecutionPatch) (bool, error)
}

// FlowCallStore is the existing idempotent call-start recorder. The Driver also
// calls RecordCallStarted; supplying it here is safe because that method accepts
// the same PID/PGID/processStart identity twice.
type FlowCallStore interface {
	RecordCallStarted(context.Context, string, int64, string, int, int, string, string) error
}

// FlowNetwork is the network identity allocated before a process is started.
// Namespace is mandatory on Linux. RelayHost/RelayPort are mandatory for calls.
type FlowNetwork struct {
	Namespace string
	RelayHost string
	RelayPort int
	ToolRoots []string
	Subnet    string
}

// FlowNetworkProvider allocates and releases isolated network resources. The
// default provider creates loopback-only Host namespaces on Linux and refuses
// to start Linux agent calls without a provider for Veth/nft/relay allocation.
type FlowNetworkProvider interface {
	PrepareHost(context.Context, FlowDriverExecution) (FlowNetwork, error)
	PrepareCall(context.Context, FlowDriverExecution, FlowProcessSpec) (FlowNetwork, error)
	ReleaseHost(context.Context, FlowDriverExecution, FlowNetwork) error
	ReleaseCall(context.Context, FlowDriverExecution, FlowProcessSpec, FlowNetwork) error
}

// FlowProcessIdentity is the PID-reuse check stored in the execution roster.
type FlowProcessIdentity struct {
	Role         string `json:"role"`
	PID          int    `json:"pid"`
	PGID         int    `json:"pgid"`
	ProcessStart string `json:"processStart"`
	Cgroup       string `json:"cgroup,omitempty"`
}

// FlowProcessLeaf identifies one macOS process group or one Linux cgroup leaf.
type FlowProcessLeaf struct {
	Cgroup string
	PGID   int
}

// FlowExecutionPlatform is the durable execution-level process identity.
type FlowExecutionPlatform struct {
	RootCgroup   string
	DriverCgroup string
}

// FlowProcessPlatform is injectable so tests can exercise the process adapter
// without requiring cgroup delegation. Production uses the built-in backend.
type FlowProcessPlatform interface {
	Name() string
	PrepareExecution(context.Context, FlowDriverExecution, string) (FlowExecutionPlatform, error)
	PrepareLeaf(context.Context, FlowExecutionPlatform, string, string) (FlowProcessLeaf, error)
	ProcessStart(int) (string, error)
	Members(FlowProcessLeaf) ([]FlowProcessIdentity, error)
	Kill(FlowProcessLeaf, FlowProcessIdentity) error
	Release(FlowProcessLeaf) error
}

// FlowProcessOptions configures the real process adapter. Zero values select
// the current executable, platform defaults, a 5-second clear grace, and
// 10-second handshake/control deadlines.
type FlowProcessOptions struct {
	BinaryPath       string
	CgroupRoot       string
	ClearGrace       time.Duration
	HandshakeTimeout time.Duration
	ControlTimeout   time.Duration
	Network          FlowNetworkProvider
	CallStore        FlowCallStore
	Platform         FlowProcessPlatform
}

// FlowProcessAdapter implements FlowProcessStarter. HostRunner returns the
// matching FlowHostRunner; Go cannot overload Start for the two interfaces.
type FlowProcessAdapter struct {
	store    FlowExecutionStore
	sandbox  FlowSandbox
	options  FlowProcessOptions
	binary   string
	platform FlowProcessPlatform
	network  FlowNetworkProvider

	mu         sync.Mutex
	executions map[string]*flowPreparedExecution
}

type flowPreparedExecution struct {
	snapshot      FlowDriverExecution
	platform      FlowExecutionPlatform
	executionRoot string
	projectRoot   string
	contentRoot   string
	runtimeRoot   string
	controlRoot   string
	roster        []FlowProcessIdentity
}

// FlowHostRunnerAdapter launches Host processes against the same prepared
// execution state as FlowProcessAdapter.
type FlowHostRunnerAdapter struct {
	adapter *FlowProcessAdapter
}

var (
	_ FlowProcessStarter = (*FlowProcessAdapter)(nil)
	_ FlowHostRunner     = (*FlowHostRunnerAdapter)(nil)
)

// HostRunner returns the Host runner sharing this adapter's execution state.
func (a *FlowProcessAdapter) HostRunner() FlowHostRunner {
	return &FlowHostRunnerAdapter{adapter: a}
}

// NewFlowProcessAdapter constructs the process starter and Host runner. It does
// not run the sandbox probe; PrepareExecution performs that admission check
// before creating an execution or persisting its process roster.
func NewFlowProcessAdapter(store FlowExecutionStore, sandbox FlowSandbox, options FlowProcessOptions) (*FlowProcessAdapter, error) {
	if store == nil || sandbox == nil {
		return nil, errors.New("flow process store and sandbox are required")
	}
	binary := options.BinaryPath
	if binary == "" {
		var err error
		binary, err = os.Executable()
		if err != nil {
			return nil, errors.New("resolve Flow executable failed")
		}
	}
	binary, err := filepath.Abs(binary)
	if err != nil {
		return nil, errors.New("resolve Flow executable failed")
	}
	binary, err = filepath.EvalSymlinks(binary)
	if err != nil {
		return nil, errors.New("resolve Flow executable failed")
	}
	info, err := os.Stat(binary)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0111 == 0 {
		return nil, errors.New("Flow executable is not an executable regular file")
	}
	if options.ClearGrace <= 0 {
		options.ClearGrace = 5 * time.Second
	}
	if options.HandshakeTimeout <= 0 {
		options.HandshakeTimeout = 10 * time.Second
	}
	if options.ControlTimeout <= 0 {
		options.ControlTimeout = 10 * time.Second
	}
	if options.CgroupRoot == "" {
		options.CgroupRoot = "/sys/fs/cgroup"
	}
	platform := options.Platform
	if platform == nil {
		platform = &flowOSProcessPlatform{cgroupRoot: options.CgroupRoot}
	}
	network := options.Network
	if network == nil {
		network = defaultFlowNetworkProvider{}
	}
	if platform.Name() != runtime.GOOS || sandbox.Platform() != runtime.GOOS {
		return nil, errors.New("Flow process platform and sandbox platform must match the running OS")
	}
	return &FlowProcessAdapter{
		store: store, sandbox: sandbox, options: options, binary: binary,
		platform: platform, network: network, executions: make(map[string]*flowPreparedExecution),
	}, nil
}

// PrepareExecution creates every execution directory, establishes the
// execution/driver process group or cgroup, then persists the root roster.
func (a *FlowProcessAdapter) PrepareExecution(ctx context.Context, execution FlowDriverExecution) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if !flowV2IDPattern.MatchString(execution.ID) || !flowV2IDPattern.MatchString(execution.FlowID) || execution.AttemptID != execution.ID || execution.DriverLeaseEpoch <= 0 {
		return errors.New("invalid Flow execution identity")
	}
	if execution.WorkspaceRoot == "" || execution.ExecutionRoot == "" || execution.RuntimePath == "" {
		return errors.New("incomplete Flow execution paths")
	}
	a.mu.Lock()
	if existing, ok := a.executions[execution.ID]; ok {
		a.mu.Unlock()
		if existing.snapshot.WorkspaceRoot != execution.WorkspaceRoot || existing.snapshot.ExecutionRoot != execution.ExecutionRoot || existing.snapshot.DriverLeaseEpoch != execution.DriverLeaseEpoch {
			return ErrFlowV2LeaseConflict
		}
		return nil
	}
	a.mu.Unlock()

	if err := a.sandbox.Preflight(ctx); err != nil {
		return safeFlowSandboxError("Flow sandbox preflight", err)
	}
	projectRoot, err := filepath.EvalSymlinks(execution.WorkspaceRoot)
	if err != nil {
		return errors.New("resolve Flow project root failed")
	}
	expectedRuntime := filepath.Join("runtime", "flows", execution.FlowID, execution.ID)
	if filepath.Clean(filepath.FromSlash(execution.RuntimePath)) != expectedRuntime {
		return errors.New("Flow runtime path does not match execution identity")
	}
	expectedRoot := filepath.Join(projectRoot, expectedRuntime)
	if err := createFlowDirectory(filepath.Dir(expectedRoot), projectRoot); err != nil {
		return errors.New("create Flow execution parent failed")
	}
	root, err := filepath.EvalSymlinks(filepath.Dir(expectedRoot))
	if err != nil {
		return errors.New("resolve Flow execution parent failed")
	}
	expectedRoot = filepath.Join(root, filepath.Base(expectedRoot))
	providedRoot, err := canonicalFlowPath(execution.ExecutionRoot)
	if err != nil || providedRoot != expectedRoot {
		return errors.New("Flow execution root does not match execution identity")
	}
	contentRoot := filepath.Join(projectRoot, "content")
	info, err := os.Stat(contentRoot)
	if err != nil || !info.IsDir() {
		return errors.New("Flow project content root is unavailable")
	}
	contentRoot, err = filepath.EvalSymlinks(contentRoot)
	if err != nil || !flowPathWithin(projectRoot, contentRoot) {
		return errors.New("Flow project content root escapes project root")
	}
	runtimeRoot := filepath.Join(projectRoot, "runtime", "flows")
	controlRoot := filepath.Join(projectRoot, ".control")
	dirs := []string{
		expectedRoot,
		filepath.Join(expectedRoot, ".control", "receipts"),
		filepath.Join(expectedRoot, ".driver", "home"),
		filepath.Join(expectedRoot, ".driver", "tmp"),
		filepath.Join(expectedRoot, "host", "home"),
		filepath.Join(expectedRoot, "host", "tmp"),
		filepath.Join(expectedRoot, "calls"),
		runtimeRoot,
		controlRoot,
	}
	for _, dir := range dirs {
		root := projectRoot
		if dir != expectedRoot && flowPathWithin(expectedRoot, dir) {
			root = expectedRoot
		}
		if err := createFlowDirectory(dir, root); err != nil {
			return fmt.Errorf("create Flow execution directory %s failed", filepath.Base(dir))
		}
	}
	platformState, err := a.platform.PrepareExecution(ctx, execution, expectedRoot)
	if err != nil {
		return errors.New("prepare Flow execution process group failed")
	}
	start, err := a.platform.ProcessStart(os.Getpid())
	if err != nil {
		return errors.New("read Flow Driver process identity failed")
	}
	pgid, err := flowdriver.ProcessGroupID(os.Getpid())
	if err != nil || pgid <= 0 {
		return errors.New("read Flow Driver process group failed")
	}
	prepared := &flowPreparedExecution{
		snapshot: execution, platform: platformState, executionRoot: expectedRoot,
		projectRoot: projectRoot, contentRoot: contentRoot, runtimeRoot: runtimeRoot, controlRoot: controlRoot,
		roster: []FlowProcessIdentity{{Role: "driver", PID: os.Getpid(), PGID: pgid, ProcessStart: start, Cgroup: platformState.DriverCgroup}},
	}
	pid := int32(os.Getpid())
	patch := FlowExecutionPatch{
		DriverPID: &pid, DriverProcessStart: flowStringPtr(start),
		RootCgroup: flowStringPtr(platformState.RootCgroup), DriverCgroup: flowStringPtr(platformState.DriverCgroup),
	}
	if err := a.persistRosterLocked(ctx, prepared, patch); err != nil {
		return err
	}
	a.mu.Lock()
	if existing, ok := a.executions[execution.ID]; ok {
		a.mu.Unlock()
		if existing.snapshot.DriverLeaseEpoch != execution.DriverLeaseEpoch || existing.executionRoot != expectedRoot {
			return ErrFlowV2LeaseConflict
		}
		return nil
	}
	a.executions[execution.ID] = prepared
	a.mu.Unlock()
	return nil
}

// Start launches one agent through flow-agent mode and the sandbox launch spec.
// The ticket is issued only after the forked wrapper reports its real PGID.
func (a *FlowProcessAdapter) Start(ctx context.Context, spec FlowProcessSpec) (FlowProcess, error) {
	prepared, err := a.prepared(spec.ExecutionID)
	if err != nil {
		return nil, err
	}
	if !flowV2IDPattern.MatchString(spec.CallID) || spec.AgentName == "" || spec.Command == "" || spec.Dir == "" {
		return nil, errors.New("invalid Flow agent process specification")
	}
	if spec.Ticket == nil {
		return nil, errors.New("Flow agent ticket issuer is required")
	}
	callRoot := filepath.Join(prepared.executionRoot, "calls", spec.CallID)
	callRoot, err = filepath.EvalSymlinks(callRoot)
	providedCallRoot, err := canonicalFlowPath(spec.Dir)
	if err != nil || providedCallRoot != callRoot || !flowPathWithin(prepared.executionRoot, callRoot) {
		return nil, errors.New("Flow agent working directory is not its call root")
	}
	for _, dir := range []string{filepath.Join(callRoot, "home"), filepath.Join(callRoot, "tmp")} {
		if err := createFlowDirectory(dir, callRoot); err != nil {
			return nil, errors.New("create Flow agent directory failed")
		}
	}
	network, err := a.network.PrepareCall(ctx, prepared.snapshot, spec)
	if err != nil {
		return nil, errors.New("allocate isolated Flow agent network failed; host networking is not a fallback")
	}
	leaf, err := a.platform.PrepareLeaf(ctx, prepared.platform, "call", spec.CallID)
	if err != nil {
		return nil, errors.Join(errors.New("prepare Flow agent process group failed"),
			a.network.ReleaseCall(context.WithoutCancel(ctx), prepared.snapshot, spec, network))
	}
	releaseCall := func(cause error) error {
		return errors.Join(cause, a.platform.Release(leaf),
			a.network.ReleaseCall(context.WithoutCancel(ctx), prepared.snapshot, spec, network))
	}
	env := make(map[string]string, len(spec.Env)+1)
	for key, value := range spec.Env {
		if key == "" || strings.ContainsAny(key, "=\x00") || strings.ContainsRune(value, '\x00') {
			return nil, releaseCall(errors.New("invalid Flow agent environment"))
		}
		env[key] = value
	}
	if err := validateFlowProcessEnvironment(env); err != nil {
		return nil, releaseCall(err)
	}
	env["TAKO_INTERNAL_MODE"] = flowAgentMode
	env["TAKO_FLOW_RELAY_PORT"] = strconv.Itoa(network.RelayPort)
	toolRoots := append([]string(nil), network.ToolRoots...)
	launch, err := a.sandbox.BuildCallLaunch(ctx, FlowCallLaunchSpec{
		ProjectRoot: prepared.projectRoot, ContentRoot: prepared.contentRoot, RuntimeRoot: prepared.runtimeRoot,
		CallRoot: callRoot, HomeRoot: filepath.Join(callRoot, "home"), TmpRoot: filepath.Join(callRoot, "tmp"), ControlRoot: prepared.controlRoot,
		AgentPath: a.binary, Args: append([]string(nil), spec.Args...), ToolRoots: toolRoots,
		ProxyRoot: spec.Env["TAKO_FLOW_PROXY_ROOT"], ProxySocketPath: spec.Env["TAKO_FLOW_PROXY_SOCKET"],
		NetworkNamespace: network.Namespace, CgroupPath: leaf.Cgroup, RelayHost: network.RelayHost, RelayPort: network.RelayPort,
		// Env is deliberately empty here. Secrets are merged into the final child
		// environment by the private handshake, never into sandbox argv/config.
	})
	if err != nil {
		return nil, releaseCall(safeFlowSandboxError("build Flow agent sandbox launch", err))
	}
	if launch.Kind != "call" {
		return nil, releaseCall(errors.New("Flow agent sandbox returned the wrong launch kind"))
	}
	stderr, err := openFlowPrivateLog(filepath.Join(callRoot, "agent.log"))
	if err != nil {
		return nil, releaseCall(errors.New("open Flow agent stderr log failed"))
	}
	process, err := a.startLaunch(ctx, launch, spec.Ticket, env, nil, nil, stderr)
	_ = stderr.Close()
	if err != nil {
		return nil, releaseCall(err)
	}
	leaf.PGID = process.PGID()
	process.leaf = leaf
	process.network = network
	process.callSpec = spec
	process.prepared = prepared
	process.adapter = a
	actualPGID, err := flowdriver.ProcessGroupID(process.PID())
	if err != nil || actualPGID != process.PGID() {
		_ = process.killAndClear()
		return nil, errors.New("Flow agent process group identity verification failed")
	}
	identity := FlowProcessIdentity{Role: "call:" + spec.CallID, PID: process.PID(), PGID: process.PGID(), ProcessStart: process.ProcessStart(), Cgroup: leaf.Cgroup}
	a.mu.Lock()
	prepared.roster = appendFlowRoster(prepared.roster, identity)
	err = a.persistRosterLocked(ctx, prepared, FlowExecutionPatch{})
	a.mu.Unlock()
	if err != nil {
		_ = process.killAndClear()
		return nil, err
	}
	// This is last: once RecordCallStarted succeeds, Start has no remaining
	// fallible step. The Driver's subsequent identical RecordCallStarted is
	// idempotent and does not double-count the reservation.
	if a.options.CallStore != nil {
		if err := a.options.CallStore.RecordCallStarted(ctx, prepared.snapshot.ID, prepared.snapshot.DriverLeaseEpoch, spec.CallID, process.PID(), process.PGID(), process.ProcessStart(), process.ticket); err != nil {
			_ = process.killAndClear()
			return nil, errors.New("record Flow agent process identity failed")
		}
	}
	return process, nil
}

// Start launches the same binary in flow-host mode over anonymous stdin/stdout
// pipes. stderr is a private file at the execution root.
func (r *FlowHostRunnerAdapter) Start(ctx context.Context, execute FlowHostExecute) (FlowHostProcess, error) {
	return r.adapter.startHost(ctx, execute)
}

func (a *FlowProcessAdapter) startHost(ctx context.Context, execute FlowHostExecute) (FlowHostProcess, error) {
	prepared, err := a.prepared(execute.ExecutionID)
	if err != nil {
		return nil, err
	}
	raw, err := json.Marshal(execute)
	if err != nil {
		return nil, errors.New("encode Flow host execute frame failed")
	}
	decoded, err := DecodeFlowHostFrame(raw)
	if err != nil {
		return nil, errors.New("invalid Flow host execute frame")
	}
	execute = *decoded.(*FlowExecuteFrame)
	providedProjectRoot, err := canonicalFlowPath(execute.ProjectRoot)
	if err != nil || execute.ProjectRoot == "" || providedProjectRoot != prepared.projectRoot {
		return nil, errors.New("Flow host project root does not match prepared execution")
	}
	network, err := a.network.PrepareHost(ctx, prepared.snapshot)
	if err != nil {
		return nil, errors.New("allocate isolated Flow host network failed; host networking is not a fallback")
	}
	leaf, err := a.platform.PrepareLeaf(ctx, prepared.platform, "host", execute.ExecutionID)
	if err != nil {
		_ = a.network.ReleaseHost(context.WithoutCancel(ctx), prepared.snapshot, network)
		return nil, errors.New("prepare Flow host process group failed")
	}
	hostRoot := filepath.Join(prepared.executionRoot, "host")
	launch, err := a.sandbox.BuildHostLaunch(ctx, FlowHostLaunchSpec{
		ProjectRoot: prepared.projectRoot, ContentRoot: prepared.contentRoot, RuntimeRoot: prepared.runtimeRoot,
		HostRoot: hostRoot, HomeRoot: filepath.Join(hostRoot, "home"), TmpRoot: filepath.Join(hostRoot, "tmp"), ControlRoot: prepared.controlRoot,
		HostBinary: a.binary, ToolRoots: append([]string(nil), network.ToolRoots...), NetworkNamespace: network.Namespace,
		CgroupPath: leaf.Cgroup, FinalPath: filepath.Join(prepared.executionRoot, "final.json"),
	})
	if err != nil {
		_ = a.platform.Release(leaf)
		_ = a.network.ReleaseHost(context.WithoutCancel(ctx), prepared.snapshot, network)
		return nil, safeFlowSandboxError("build Flow host sandbox launch", err)
	}
	if launch.Kind != "host" {
		_ = a.platform.Release(leaf)
		_ = a.network.ReleaseHost(context.WithoutCancel(ctx), prepared.snapshot, network)
		return nil, errors.New("Flow host sandbox returned the wrong launch kind")
	}
	logPath := filepath.Join(prepared.executionRoot, "host.log")
	if info, statErr := os.Lstat(logPath); statErr == nil && info.Mode()&os.ModeSymlink != 0 {
		_ = a.platform.Release(leaf)
		_ = a.network.ReleaseHost(context.WithoutCancel(ctx), prepared.snapshot, network)
		return nil, errors.New("Flow host log path must not be a symlink")
	}
	stderr, err := openFlowPrivateLog(logPath)
	if err != nil {
		_ = a.platform.Release(leaf)
		_ = a.network.ReleaseHost(context.WithoutCancel(ctx), prepared.snapshot, network)
		return nil, errors.New("open Flow host stderr log failed")
	}
	stdinR, stdinW, err := os.Pipe()
	if err != nil {
		_ = stderr.Close()
		_ = a.platform.Release(leaf)
		_ = a.network.ReleaseHost(context.WithoutCancel(ctx), prepared.snapshot, network)
		return nil, errors.New("create Flow host stdin pipe failed")
	}
	stdoutR, stdoutW, err := os.Pipe()
	if err != nil {
		_ = stdinR.Close()
		_ = stdinW.Close()
		_ = stderr.Close()
		_ = a.platform.Release(leaf)
		_ = a.network.ReleaseHost(context.WithoutCancel(ctx), prepared.snapshot, network)
		return nil, errors.New("create Flow host stdout pipe failed")
	}
	env := map[string]string{
		"PATH": "/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin", "LANG": "C.UTF-8", "LC_ALL": "C.UTF-8",
		"TAKO_INTERNAL_MODE": flowHostMode,
	}
	process, err := a.startLaunch(ctx, launch, nil, env, stdinR, stdoutW, stderr)
	_ = stdinR.Close()
	_ = stdoutW.Close()
	_ = stderr.Close()
	if err != nil {
		_ = stdinW.Close()
		_ = stdoutR.Close()
		_ = a.platform.Release(leaf)
		_ = a.network.ReleaseHost(context.WithoutCancel(ctx), prepared.snapshot, network)
		return nil, err
	}
	leaf.PGID = process.PGID()
	process.leaf = leaf
	process.network = network
	process.prepared = prepared
	process.adapter = a
	process.host = true
	host := newFlowHostProcess(process, stdinW, stdoutR, a.options.ControlTimeout)
	pid, pgid := int32(process.PID()), int32(process.PGID())
	a.mu.Lock()
	prepared.roster = appendFlowRoster(prepared.roster, FlowProcessIdentity{Role: "host", PID: process.PID(), PGID: process.PGID(), ProcessStart: process.ProcessStart(), Cgroup: leaf.Cgroup})
	err = a.persistRosterLocked(ctx, prepared, FlowExecutionPatch{HostPID: &pid, HostPGID: &pgid, HostProcessStart: flowStringPtr(process.ProcessStart()), HostCgroup: flowStringPtr(leaf.Cgroup)})
	a.mu.Unlock()
	if err != nil {
		_ = host.Kill()
		_ = host.Wait()
		_ = host.Clear()
		return nil, err
	}
	if err := host.Send(&execute); err != nil {
		_ = host.Kill()
		_ = host.Wait()
		_ = host.Clear()
		return nil, errors.New("send Flow host execute frame failed")
	}
	return host, nil
}

func (a *FlowProcessAdapter) prepared(executionID string) (*flowPreparedExecution, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	prepared := a.executions[executionID]
	if prepared == nil {
		return nil, errors.New("Flow execution was not prepared")
	}
	return prepared, nil
}

func (a *FlowProcessAdapter) persistRosterLocked(ctx context.Context, prepared *flowPreparedExecution, patch FlowExecutionPatch) error {
	raw, err := json.Marshal(prepared.roster)
	if err != nil {
		return errors.New("encode Flow process roster failed")
	}
	patch.RootPIDsJSON = flowStringPtr(string(raw))
	if patch.RootCgroup == nil {
		patch.RootCgroup = flowStringPtr(prepared.platform.RootCgroup)
	}
	if patch.DriverCgroup == nil {
		patch.DriverCgroup = flowStringPtr(prepared.platform.DriverCgroup)
	}
	changed, err := a.store.UpdateFlowExecutionV2(ctx, prepared.snapshot.ID, prepared.snapshot.DriverLeaseEpoch, patch)
	if err != nil {
		return errors.New("persist Flow process roster failed")
	}
	if !changed {
		return ErrFlowV2LeaseConflict
	}
	return nil
}

func flowStringPtr(value string) *string { return &value }

func canonicalFlowPath(path string) (string, error) {
	if path == "" || !filepath.IsAbs(path) {
		return "", errors.New("path must be absolute")
	}
	path = filepath.Clean(path)
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		return resolved, nil
	}
	parent, err := filepath.EvalSymlinks(filepath.Dir(path))
	if err != nil {
		return "", err
	}
	return filepath.Join(parent, filepath.Base(path)), nil
}

func createFlowDirectory(path, root string) error {
	path = filepath.Clean(path)
	root = filepath.Clean(root)
	if !filepath.IsAbs(path) || !filepath.IsAbs(root) || !flowPathWithin(root, path) || path == root {
		return errors.New("directory escapes Flow root")
	}
	info, err := os.Stat(root)
	if err != nil || !info.IsDir() {
		return errors.New("Flow root directory is unavailable")
	}
	relative, err := filepath.Rel(root, path)
	if err != nil {
		return err
	}
	current := root
	for _, component := range strings.Split(relative, string(filepath.Separator)) {
		current = filepath.Join(current, component)
		info, err := os.Lstat(current)
		if errors.Is(err, os.ErrNotExist) {
			if err := os.Mkdir(current, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
				return err
			}
			info, err = os.Lstat(current)
		}
		if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return errors.New("Flow directory path contains a symlink or non-directory")
		}
	}
	return nil
}

func appendFlowRoster(roster []FlowProcessIdentity, identity FlowProcessIdentity) []FlowProcessIdentity {
	for i := range roster {
		if roster[i].Role == identity.Role {
			roster[i] = identity
			return roster
		}
	}
	return append(roster, identity)
}

func removeFlowRoster(roster []FlowProcessIdentity, role string) []FlowProcessIdentity {
	out := roster[:0]
	for _, identity := range roster {
		if identity.Role != role {
			out = append(out, identity)
		}
	}
	return out
}

type flowLaunchWire struct {
	Path string   `json:"path"`
	Args []string `json:"args"`
	Env  []string `json:"env"`
	Dir  string   `json:"dir"`
	Kind string   `json:"kind"`
}

type flowProcessHandshakeIdentity struct {
	PID  int `json:"pid"`
	PGID int `json:"pgid"`
}

type flowOSProcess struct {
	adapter  *FlowProcessAdapter
	prepared *flowPreparedExecution
	cmd      *exec.Cmd
	pid      int
	pgid     int
	start    string
	ticket   string
	leaf     FlowProcessLeaf
	network  FlowNetwork
	callSpec FlowProcessSpec
	host     bool

	waitOnce sync.Once
	waitErr  error
	waitDone chan struct{}
	killMu   sync.Mutex
}

var _ FlowProcess = (*flowOSProcess)(nil)

func (p *flowOSProcess) PID() int             { return p.pid }
func (p *flowOSProcess) PGID() int            { return p.pgid }
func (p *flowOSProcess) ProcessStart() string { return p.start }

func (p *flowOSProcess) Resource() (map[string]any, error) {
	limit := flowCallMemoryLimit
	if p.host {
		limit = flowHostMemoryLimit
	}
	return flowProcessResource(p.pgid, p.leaf.Cgroup, limit)
}

func (p *flowOSProcess) Wait() error {
	p.waitOnce.Do(func() {
		p.waitErr = p.cmd.Wait()
		close(p.waitDone)
	})
	return p.waitErr
}

func (p *flowOSProcess) Kill() error {
	p.killMu.Lock()
	defer p.killMu.Unlock()
	identity := FlowProcessIdentity{Role: "process", PID: p.pid, PGID: p.pgid, ProcessStart: p.start}
	if err := p.adapter.platform.Kill(p.leaf, identity); err != nil {
		if errors.Is(err, ErrFlowGroupNotClear) {
			return err
		}
		return errors.New("kill Flow process group failed")
	}
	return nil
}

// Clear mechanically verifies that the process group/cgroup is empty. If it is
// not, Clear kills it and waits up to ClearGrace; sending a signal is never
// treated as proof of clearance.
func (p *flowOSProcess) Clear() error {
	members, err := p.adapter.platform.Members(p.leaf)
	if err != nil {
		return errors.New("inspect Flow process group failed")
	}
	if len(members) > 0 {
		if err := p.Kill(); err != nil {
			return err
		}
		deadline := time.NewTimer(p.adapter.options.ClearGrace)
		ticker := time.NewTicker(10 * time.Millisecond)
		defer deadline.Stop()
		defer ticker.Stop()
		for len(members) > 0 {
			select {
			case <-deadline.C:
				return ErrFlowGroupNotClear
			case <-ticker.C:
				members, err = p.adapter.platform.Members(p.leaf)
				if err != nil {
					return errors.New("inspect Flow process group failed")
				}
			}
		}
	}
	var releaseErr error
	if err := p.adapter.platform.Release(p.leaf); err != nil {
		releaseErr = errors.New("release Flow process group failed")
	}
	if p.host {
		if err := p.adapter.network.ReleaseHost(context.Background(), p.prepared.snapshot, p.network); err != nil {
			releaseErr = errors.Join(releaseErr, errors.New("release Flow host network failed"))
		}
	} else {
		if err := p.adapter.network.ReleaseCall(context.Background(), p.prepared.snapshot, p.callSpec, p.network); err != nil {
			releaseErr = errors.Join(releaseErr, errors.New("release Flow agent network failed"))
		}
	}
	role := "call:" + p.callSpec.CallID
	if p.host {
		role = "host"
	}
	p.adapter.mu.Lock()
	p.prepared.roster = removeFlowRoster(p.prepared.roster, role)
	patch := FlowExecutionPatch{}
	if p.host {
		patch.HostProcessStart = flowStringPtr("")
		patch.HostCgroup = flowStringPtr("")
	}
	persistErr := p.adapter.persistRosterLocked(context.Background(), p.prepared, patch)
	p.adapter.mu.Unlock()
	if releaseErr != nil {
		return errors.New("release Flow process network or group failed")
	}
	if persistErr != nil {
		return persistErr
	}
	return nil
}

func (p *flowOSProcess) killAndClear() error {
	killErr := p.Kill()
	waitErr := p.Wait()
	clearErr := p.Clear()
	return errors.Join(killErr, waitErr, clearErr)
}

func (a *FlowProcessAdapter) startLaunch(ctx context.Context, spec FlowLaunchSpec, ticket func(int) (string, error), extraEnv map[string]string, stdin io.Reader, stdout io.Writer, stderr io.Writer) (*flowOSProcess, error) {
	if spec.Kind != "call" && spec.Kind != "host" {
		return nil, errors.New("invalid Flow launch kind")
	}
	if spec.Path == "" || !filepath.IsAbs(spec.Path) || spec.Dir == "" || !filepath.IsAbs(spec.Dir) {
		return nil, errors.New("invalid Flow launch path")
	}
	info, err := os.Stat(spec.Path)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0111 == 0 {
		return nil, errors.New("Flow launch executable is unavailable")
	}
	if info, err := os.Stat(spec.Dir); err != nil || !info.IsDir() {
		return nil, errors.New("Flow launch working directory is unavailable")
	}
	baseEnv, err := flowEnvironmentMap(spec.Env)
	if err != nil {
		return nil, errors.New("invalid Flow launch environment")
	}
	mergedEnv := make(map[string]string, len(extraEnv))
	for key, value := range extraEnv {
		if key == "" || strings.ContainsAny(key, "=\x00") || strings.ContainsRune(value, '\x00') {
			return nil, errors.New("invalid Flow child environment")
		}
		mergedEnv[key] = value
	}
	if err := validateFlowProcessEnvironment(mergedEnv); err != nil {
		return nil, err
	}
	wire := flowLaunchWire{Path: spec.Path, Args: append([]string(nil), spec.Args...), Env: mergeFlowEnvironment(baseEnv, mergedEnv), Dir: spec.Dir, Kind: spec.Kind}
	config, err := json.Marshal(wire)
	if err != nil || len(config) > flowProcessConfigMaxBytes {
		return nil, errors.New("encode Flow launch configuration failed")
	}
	configR, configW, err := os.Pipe()
	if err != nil {
		return nil, errors.New("create Flow launch configuration pipe failed")
	}
	identityR, identityW, err := os.Pipe()
	if err != nil {
		_ = configR.Close()
		_ = configW.Close()
		return nil, errors.New("create Flow process identity pipe failed")
	}
	ticketR, ticketW, err := os.Pipe()
	if err != nil {
		_ = configR.Close()
		_ = configW.Close()
		_ = identityR.Close()
		_ = identityW.Close()
		return nil, errors.New("create Flow ticket pipe failed")
	}
	attr := &syscall.SysProcAttr{}
	if spec.SysProcAttr != nil {
		*attr = *spec.SysProcAttr
	}
	if !attr.Setsid {
		if a.platform.Name() == "darwin" {
			attr.Setsid = true
		} else {
			attr.Setpgid = true
		}
	}
	cmd := exec.Command(a.binary, flowProcessHandshakeArg)
	cmd.Dir = spec.Dir
	cmd.Env = []string{
		"PATH=/usr/bin:/bin:/usr/sbin:/sbin", "LANG=C.UTF-8", "LC_ALL=C.UTF-8",
		"TAKO_INTERNAL_MODE=" + flowProcessHandshakeMode,
	}
	cmd.SysProcAttr = attr
	cmd.ExtraFiles = []*os.File{configR, identityW, ticketR}
	cmd.Stdin = stdin
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	if err := cmd.Start(); err != nil {
		_ = configR.Close()
		_ = configW.Close()
		_ = identityR.Close()
		_ = identityW.Close()
		_ = ticketR.Close()
		_ = ticketW.Close()
		return nil, errors.New("start Flow process wrapper failed")
	}
	_ = configR.Close()
	_ = identityW.Close()
	_ = ticketR.Close()
	process := &flowOSProcess{adapter: a, cmd: cmd, pid: cmd.Process.Pid, waitDone: make(chan struct{})}
	fail := func(message string) (*flowOSProcess, error) {
		_ = configW.Close()
		_ = identityR.Close()
		_ = ticketW.Close()
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return nil, errors.New(message)
	}
	configResult := make(chan error, 1)
	go func() {
		configResult <- writeFlowAll(configW, config)
		_ = configW.Close()
	}()
	select {
	case err := <-configResult:
		if err != nil {
			return fail("write Flow launch configuration failed")
		}
	case <-ctx.Done():
		return fail("Flow process launch cancelled")
	case <-time.After(a.options.HandshakeTimeout):
		return fail("Flow process launch handshake timed out")
	}
	identity, err := readFlowHandshakeIdentity(ctx, identityR, a.options.HandshakeTimeout)
	_ = identityR.Close()
	if err != nil || identity.PID != process.pid || identity.PGID <= 0 {
		return fail("Flow process identity handshake failed")
	}
	actualPGID, err := flowdriver.ProcessGroupID(process.pid)
	if err != nil || actualPGID != identity.PGID {
		return fail("Flow process group handshake failed")
	}
	process.pgid = identity.PGID
	process.start, err = a.platform.ProcessStart(process.pid)
	if err != nil {
		return fail("read Flow process start identity failed")
	}
	ticketValue := ""
	if spec.Kind == "call" {
		if ticket == nil {
			return fail("Flow agent ticket issuer is required")
		}
		ticketValue, err = ticket(process.pgid)
		if err != nil || ticketValue == "" || len(ticketValue) > flowProcessTicketMaxBytes || strings.ContainsAny(ticketValue, "\r\n\x00") {
			return fail("issue Flow agent ticket failed")
		}
		process.ticket = ticketValue
	}
	if err := writeFlowLineContext(ctx, ticketW, ticketValue, a.options.HandshakeTimeout); err != nil {
		return fail("send Flow agent ticket failed")
	}
	_ = ticketW.Close()
	if err := ctx.Err(); err != nil {
		return fail("Flow process launch cancelled")
	}
	return process, nil
}

func writeFlowAll(w io.Writer, data []byte) error {
	for len(data) > 0 {
		n, err := w.Write(data)
		if err != nil {
			return err
		}
		if n <= 0 {
			return io.ErrShortWrite
		}
		data = data[n:]
	}
	return nil
}

func readFlowHandshakeIdentity(ctx context.Context, r io.Reader, timeout time.Duration) (flowProcessHandshakeIdentity, error) {
	type result struct {
		value flowProcessHandshakeIdentity
		err   error
	}
	ch := make(chan result, 1)
	go func() {
		line, err := flowReadLimitedLine(r, 4096)
		if err != nil {
			ch <- result{err: err}
			return
		}
		var value flowProcessHandshakeIdentity
		err = flowV2DecodeStrictObject(line, &value)
		ch <- result{value: value, err: err}
	}()
	select {
	case out := <-ch:
		return out.value, out.err
	case <-ctx.Done():
		return flowProcessHandshakeIdentity{}, ctx.Err()
	case <-time.After(timeout):
		return flowProcessHandshakeIdentity{}, context.DeadlineExceeded
	}
}

func flowReadLimitedLine(r io.Reader, limit int) ([]byte, error) {
	reader := bufio.NewReader(io.LimitReader(r, int64(limit+1)))
	line, err := reader.ReadBytes('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	line = bytes.TrimSuffix(line, []byte{'\n'})
	line = bytes.TrimSuffix(line, []byte{'\r'})
	if len(line) > limit {
		return nil, errors.New("line exceeds limit")
	}
	return line, nil
}

func writeFlowLineContext(ctx context.Context, w io.Writer, value string, timeout time.Duration) error {
	if strings.ContainsAny(value, "\r\n\x00") || len(value) > flowProcessTicketMaxBytes {
		return errors.New("invalid handshake value")
	}
	ch := make(chan error, 1)
	go func() { ch <- writeFlowAll(w, []byte(value+"\n")) }()
	select {
	case err := <-ch:
		return err
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(timeout):
		return context.DeadlineExceeded
	}
}

func init() {
	if len(os.Args) != 2 || os.Args[1] != flowProcessHandshakeArg || os.Getenv("TAKO_INTERNAL_MODE") != flowProcessHandshakeMode {
		return
	}
	if err := runFlowProcessHandshake(); err != nil {
		_, _ = fmt.Fprintln(os.Stderr, "flow process launcher failed")
		os.Exit(1)
	}
	os.Exit(0)
}

func runFlowProcessHandshake() error {
	configFile := os.NewFile(3, "flow-launch-config")
	identityFile := os.NewFile(4, "flow-process-identity")
	ticketFile := os.NewFile(5, "flow-process-ticket")
	if configFile == nil || identityFile == nil || ticketFile == nil {
		return errors.New("missing handshake descriptors")
	}
	defer configFile.Close()
	defer identityFile.Close()
	defer ticketFile.Close()
	raw, err := io.ReadAll(io.LimitReader(configFile, flowProcessConfigMaxBytes+1))
	if err != nil || len(raw) > flowProcessConfigMaxBytes {
		return errors.New("invalid launch configuration")
	}
	var wire flowLaunchWire
	if err := flowV2DecodeStrictObject(raw, &wire); err != nil {
		return errors.New("invalid launch configuration")
	}
	if wire.Kind != "call" && wire.Kind != "host" {
		return errors.New("invalid launch kind")
	}
	identity := flowProcessHandshakeIdentity{PID: os.Getpid(), PGID: syscall.Getpgrp()}
	identityRaw, _ := json.Marshal(identity)
	if err := writeFlowAll(identityFile, append(identityRaw, '\n')); err != nil {
		return errors.New("write process identity failed")
	}
	ticketLine, err := flowReadLimitedLine(ticketFile, flowProcessTicketMaxBytes)
	if err != nil {
		return errors.New("read process ticket failed")
	}
	ticket := string(ticketLine)
	if wire.Kind == "call" && ticket == "" {
		return errors.New("missing agent ticket")
	}
	if wire.Kind == "host" && ticket != "" {
		return errors.New("unexpected host ticket")
	}
	baseEnv, err := flowEnvironmentMap(wire.Env)
	if err != nil {
		return errors.New("invalid launch environment")
	}
	extra := make(map[string]string, len(baseEnv)+1)
	for key, value := range baseEnv {
		extra[key] = value
	}
	if ticket != "" {
		extra[flowCallTicketEnv] = ticket
	}
	if err := validateFlowProcessEnvironment(extra); err != nil {
		return err
	}
	if err := validateFlowAcceptanceEnvironment(extra); err != nil {
		return err
	}
	args := append([]string(nil), wire.Args...)
	finalEnv := mergeFlowEnvironment(baseEnv, extra)
	if len(args) == 2 && args[0] == flowSandboxLaunchArg {
		cfg, err := decodeFlowLauncherConfig(args[1])
		if err != nil || cfg.Kind != wire.Kind || cfg.Platform != runtime.GOOS || cfg.Probe || cfg.AgentPath == "" {
			return errors.New("invalid sandbox launch configuration")
		}
		// Never re-encode the final environment into argv. The original config
		// was built with an empty Env; secrets and the ticket exist only in the
		// private pipe and the final exec environment.
		switch cfg.Platform {
		case "linux":
			if cfg.NetworkNamespace == "" || cfg.CgroupPath == "" {
				return errors.New("network namespace and cgroup are mandatory")
			}
			if err := enterFlowCgroup(cfg.CgroupPath); err != nil {
				return err
			}
			// Keep the wrapper's real host PGID across bwrap so the ticket issued
			// before exec matches the UDS peer PID. Linux clearance still uses the
			// cgroup, not this PGID.
			launcherArgs := linuxBwrapArgs(cfg)
			bwrapArgs := make([]string, 0, len(launcherArgs))
			for _, arg := range launcherArgs {
				if arg != "--new-session" {
					bwrapArgs = append(bwrapArgs, arg)
				}
			}
			args = append([]string{cfg.NsenterPath, "--net=" + linuxNetnsPath(cfg.NetworkNamespace), "--", cfg.BwrapPath}, bwrapArgs...)
			wire.Path = cfg.NsenterPath
		case "darwin":
			if !strings.Contains(cfg.Profile, "(deny default)") {
				return errors.New("seatbelt profile is not deny-default")
			}
			if cfg.Kind == "host" && strings.Contains(cfg.Profile, "network-outbound") {
				return errors.New("Host profile must deny all networking")
			}
			if err := ensureFlowSession(); err != nil {
				return err
			}
			args = append([]string{cfg.SandboxExecPath, "-p", cfg.Profile, cfg.AgentPath}, cfg.Args...)
			wire.Path = cfg.SandboxExecPath
		default:
			return ErrFlowSandboxUnsupported
		}
	}
	_ = configFile.Close()
	_ = identityFile.Close()
	_ = ticketFile.Close()
	return syscall.Exec(wire.Path, args, finalEnv)
}

func flowEnvironmentMap(entries []string) (map[string]string, error) {
	out := make(map[string]string, len(entries))
	for _, entry := range entries {
		name, value, ok := strings.Cut(entry, "=")
		if !ok || name == "" || strings.ContainsAny(name, "\x00=") || strings.ContainsRune(value, '\x00') {
			return nil, errors.New("invalid Flow process environment entry")
		}
		out[name] = value
	}
	return out, nil
}

func mergeFlowEnvironment(base map[string]string, extra map[string]string) []string {
	merged := make(map[string]string, len(base)+len(extra))
	for key, value := range base {
		merged[key] = value
	}
	for key, value := range extra {
		merged[key] = value
	}
	return flowSortedEnvironment(merged)
}

func flowSortedEnvironment(env map[string]string) []string {
	keys := make([]string, 0, len(env))
	for key := range env {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	out := make([]string, 0, len(keys))
	for _, key := range keys {
		out = append(out, key+"="+env[key])
	}
	return out
}

func validateFlowProcessEnvironment(env map[string]string) error {
	for name := range env {
		upper := strings.ToUpper(name)
		if strings.HasPrefix(upper, "LD_") || strings.HasPrefix(upper, "DYLD_") || upper == "TAKO_FLOW_SANDBOX_LAUNCHER" || strings.HasSuffix(upper, "_API_KEY") || strings.HasSuffix(upper, "_SECRET") || strings.HasSuffix(upper, "_PASSWORD") || (strings.HasSuffix(upper, "_TOKEN") && upper != flowCallTicketEnv) {
			return fmt.Errorf("environment variable %s is not allowed in a Flow child", name)
		}
		switch upper {
		case "HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "NO_PROXY", "NODE_OPTIONS", "PYTHONPATH", "GIT_CONFIG":
			return fmt.Errorf("environment variable %s is not allowed in a Flow child", name)
		}
	}
	return nil
}

func safeFlowSandboxError(operation string, err error) error {
	var sandboxErr *FlowSandboxError
	if errors.As(err, &sandboxErr) {
		return err
	}
	return errors.New(operation + " failed")
}

func openFlowPrivateLog(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
}

// DecodeFlowHostOutputFrame strictly decodes one Host-to-Driver frame. It
// rejects duplicate/unknown fields, trailing values, invalid UTF-8, excessive
// nesting, oversized lines, and unknown frame kinds.
func DecodeFlowHostOutputFrame(line []byte) (any, error) {
	if len(line) > FlowHostMaxLineBytes || !utf8.Valid(line) {
		return nil, errors.New("invalid Flow host output frame")
	}
	if _, err := flowV2DecodeJSONValue(line, 0); err != nil {
		return nil, errors.New("invalid Flow host output frame")
	}
	var head struct {
		V  int    `json:"v"`
		Op string `json:"op"`
	}
	if err := json.Unmarshal(line, &head); err != nil || head.V != FlowProtocolVersion {
		return nil, errors.New("invalid Flow host output frame")
	}
	var dst any
	switch head.Op {
	case flowhost.OpReady:
		dst = &FlowReadyFrame{}
	case flowhost.OpPhase:
		dst = &FlowPhaseFrame{}
	case flowhost.OpLog:
		dst = &FlowLogFrame{}
	case flowhost.OpCall:
		dst = &FlowCallFrame{}
	case flowhost.OpSettled:
		dst = &FlowSettledFrame{}
	case flowhost.OpCancelAck:
		dst = &FlowCancelAckFrame{}
	default:
		return nil, errors.New("unknown Flow host output frame")
	}
	if err := flowV2DecodeStrictObject(line, dst); err != nil {
		return nil, errors.New("invalid Flow host output frame")
	}
	if err := validateFlowHostOutputFrame(dst); err != nil {
		return nil, err
	}
	return dst, nil
}

func validateFlowHostOutputFrame(frame any) error {
	switch f := frame.(type) {
	case *FlowReadyFrame:
		if f.PID <= 0 || !flowV2SHA256Pattern.MatchString(f.ScriptSHA256) {
			return errors.New("invalid Flow host ready frame")
		}
	case *FlowPhaseFrame:
		if f.RequestID == "" || f.Name == "" || len(f.Name) > 256 {
			return errors.New("invalid Flow host phase frame")
		}
	case *FlowLogFrame:
		if f.RequestID == "" || len(f.Text) > 8192 {
			return errors.New("invalid Flow host log frame")
		}
	case *FlowCallFrame:
		if f.RequestID == "" || f.Seq < 1 || f.Concurrency < 1 || f.Concurrency > flowV2MaxConcurrentCalls {
			return errors.New("invalid Flow host call frame")
		}
		if len(f.Items) == 0 {
			if f.Agent == "" || len(f.Prompt) == 0 || len(f.Prompt) > flowV2MaxPromptBytes {
				return errors.New("invalid Flow host direct call")
			}
		} else {
			if len(f.Items) > flowV2MaxConcurrentCalls || f.Agent == "" || f.Prompt != "" {
				return errors.New("invalid Flow host call group")
			}
			seen := make(map[int]bool, len(f.Items))
			for i, item := range f.Items {
				// 组内序号是 execution 连续号：与 Host 生成、acceptFrame 一致，必须是 frame.Seq+i，
				// 不能从 1 重数——否则「先 agent 再 map_agent」会被误杀。
				if item.Seq != f.Seq+i || seen[item.Seq] || len(item.Prompt) == 0 || len(item.Prompt) > flowV2MaxPromptBytes {
					return errors.New("invalid Flow host call group item")
				}
				seen[item.Seq] = true
			}
		}
	case *FlowSettledFrame:
		if f.RequestID == "" {
			return errors.New("invalid Flow host settled frame")
		}
		switch f.Status {
		case "succeeded":
			if f.ResultPath == "" || f.Error != nil {
				return errors.New("invalid Flow host settled success")
			}
		case "failed":
			if f.ResultPath != "" || f.Error == nil || f.Error.Code == "" || f.Error.Message == "" {
				return errors.New("invalid Flow host settled failure")
			}
		default:
			return errors.New("invalid Flow host settled status")
		}
	case *FlowCancelAckFrame:
		if f.RequestID == "" {
			return errors.New("invalid Flow host cancel acknowledgement")
		}
	default:
		return errors.New("unknown Flow host output frame")
	}
	return nil
}

type flowHostProcess struct {
	process        *flowOSProcess
	stdin          io.WriteCloser
	frames         chan any
	framesDone     chan struct{}
	sendMu         sync.Mutex
	controlTimeout time.Duration
	protocolErr    error
	errMu          sync.Mutex
}

var _ FlowHostProcess = (*flowHostProcess)(nil)

func newFlowHostProcess(process *flowOSProcess, stdin io.WriteCloser, stdout io.Reader, controlTimeout time.Duration) *flowHostProcess {
	host := &flowHostProcess{process: process, stdin: stdin, frames: make(chan any, 64), framesDone: make(chan struct{}), controlTimeout: controlTimeout}
	go host.pumpFrames(stdout)
	return host
}

func (h *flowHostProcess) Frames() <-chan any { return h.frames }

func (h *flowHostProcess) Send(frame any) error {
	raw, err := json.Marshal(frame)
	if err != nil {
		return errors.New("encode Flow host frame failed")
	}
	decoded, err := DecodeFlowHostFrame(raw)
	if err != nil {
		return errors.New("invalid outgoing Flow host frame")
	}
	h.sendMu.Lock()
	defer h.sendMu.Unlock()
	if deadline, ok := h.stdin.(interface{ SetWriteDeadline(time.Time) error }); ok {
		_ = deadline.SetWriteDeadline(time.Now().Add(h.controlTimeout))
		defer deadline.SetWriteDeadline(time.Time{})
	}
	if err := WriteFlowHostFrame(h.stdin, decoded); err != nil {
		return errors.New("write Flow host frame failed")
	}
	return nil
}

func (h *flowHostProcess) Wait() error {
	waitErr := h.process.Wait()
	<-h.framesDone
	h.errMu.Lock()
	protocolErr := h.protocolErr
	h.errMu.Unlock()
	if protocolErr != nil {
		return errors.Join(waitErr, protocolErr)
	}
	return waitErr
}

func (h *flowHostProcess) Cancel(reason string) error {
	if reason == "" || len(reason) > 256 || strings.ContainsAny(reason, "\r\n\x00") {
		return errors.New("invalid Flow host cancel reason")
	}
	return h.Send(&FlowCancelFrame{V: FlowProtocolVersion, Op: flowhost.OpCancel, Reason: reason})
}

func (h *flowHostProcess) Kill() error                       { return h.process.Kill() }
func (h *flowHostProcess) Clear() error                      { return h.process.Clear() }
func (h *flowHostProcess) PID() int                          { return h.process.PID() }
func (h *flowHostProcess) PGID() int                         { return h.process.PGID() }
func (h *flowHostProcess) ProcessStart() string              { return h.process.ProcessStart() }
func (h *flowHostProcess) Resource() (map[string]any, error) { return h.process.Resource() }

func (h *flowHostProcess) pumpFrames(stdout io.Reader) {
	defer close(h.framesDone)
	defer close(h.frames)
	input := make(chan any, 64)
	go func() {
		defer close(input)
		scanner := FlowHostFrameScanner(stdout)
		for scanner.Scan() {
			frame, err := DecodeFlowHostOutputFrame(scanner.Bytes())
			if err != nil {
				input <- err
				return
			}
			input <- frame
		}
		if err := scanner.Err(); err != nil {
			input <- errors.New("read Flow host frame failed")
		}
	}()
	queue := make([]any, 0, 64)
	for input != nil || len(queue) > 0 {
		var output chan any
		var next any
		if len(queue) > 0 {
			output = h.frames
			next = queue[0]
		}
		select {
		case frame, ok := <-input:
			if !ok {
				input = nil
				continue
			}
			if err, ok := frame.(error); ok {
				h.errMu.Lock()
				h.protocolErr = err
				h.errMu.Unlock()
				_ = h.Kill()
				input = nil
				continue
			}
			if len(queue) >= flowHostFrameQueueMax {
				h.errMu.Lock()
				h.protocolErr = errors.New("Flow host output queue exceeded its limit")
				h.errMu.Unlock()
				_ = h.Kill()
				input = nil
				continue
			}
			queue = append(queue, frame)
		case output <- next:
			queue = queue[1:]
		}
	}
}

type flowOSProcessPlatform struct {
	cgroupRoot string
}

func (p *flowOSProcessPlatform) Name() string { return runtime.GOOS }

func (p *flowOSProcessPlatform) PrepareExecution(_ context.Context, execution FlowDriverExecution, _ string) (FlowExecutionPlatform, error) {
	if runtime.GOOS != "linux" {
		return FlowExecutionPlatform{}, nil
	}
	root, err := filepath.EvalSymlinks(p.cgroupRoot)
	if err != nil {
		return FlowExecutionPlatform{}, errors.New("resolve cgroup root failed")
	}
	rootPath := filepath.Join(root, execution.ID)
	if err := os.MkdirAll(rootPath, 0o700); err != nil {
		return FlowExecutionPlatform{}, errors.New("create execution cgroup failed")
	}
	if err := enableFlowCgroupControllers(rootPath); err != nil {
		return FlowExecutionPlatform{}, err
	}
	if err := configureFlowCgroup(rootPath, "9728M", "2240", "max 100000"); err != nil {
		return FlowExecutionPlatform{}, err
	}
	procs, err := readFlowCgroupPIDs(rootPath)
	if err != nil {
		return FlowExecutionPlatform{}, err
	}
	if len(procs) != 0 {
		return FlowExecutionPlatform{}, errors.New("execution cgroup root is not empty")
	}
	driverPath := filepath.Join(rootPath, "driver")
	if err := os.MkdirAll(driverPath, 0o700); err != nil {
		return FlowExecutionPlatform{}, errors.New("create Driver cgroup failed")
	}
	if err := configureFlowCgroup(driverPath, "512M", "128", "max 100000"); err != nil {
		return FlowExecutionPlatform{}, err
	}
	if err := os.WriteFile(filepath.Join(driverPath, "cgroup.procs"), []byte(strconv.Itoa(os.Getpid())), 0o600); err != nil {
		return FlowExecutionPlatform{}, errors.New("move Driver into cgroup failed")
	}
	pids, err := readFlowCgroupPIDs(driverPath)
	if err != nil || !flowPIDListed(strings.Join(flowIntStrings(pids), " "), os.Getpid()) {
		return FlowExecutionPlatform{}, errors.New("Driver cgroup membership verification failed")
	}
	return FlowExecutionPlatform{RootCgroup: rootPath, DriverCgroup: driverPath}, nil
}

func (p *flowOSProcessPlatform) PrepareLeaf(_ context.Context, execution FlowExecutionPlatform, kind, id string) (FlowProcessLeaf, error) {
	if runtime.GOOS != "linux" {
		return FlowProcessLeaf{}, nil
	}
	if execution.RootCgroup == "" || (kind != "call" && kind != "host") || !flowV2IDPattern.MatchString(id) {
		return FlowProcessLeaf{}, errors.New("invalid cgroup leaf specification")
	}
	path := filepath.Join(execution.RootCgroup, kind, id)
	if kind == "host" {
		path = filepath.Join(execution.RootCgroup, "host")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return FlowProcessLeaf{}, errors.New("create cgroup leaf parent failed")
	}
	if err := os.Mkdir(path, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
		return FlowProcessLeaf{}, errors.New("create cgroup leaf failed")
	}
	existing, err := readFlowCgroupPIDs(path)
	if err != nil || len(existing) != 0 {
		return FlowProcessLeaf{}, errors.New("cgroup leaf is not empty")
	}
	memory, pids, cpu := "1024M", "256", "100000 100000"
	if kind == "host" {
		memory, pids, cpu = "256M", "32", "25000 100000"
	}
	if err := configureFlowCgroup(path, memory, pids, cpu); err != nil {
		return FlowProcessLeaf{}, err
	}
	return FlowProcessLeaf{Cgroup: path}, nil
}

func (p *flowOSProcessPlatform) ProcessStart(pid int) (string, error) { return flowProcessStart(pid) }

func (p *flowOSProcessPlatform) Members(leaf FlowProcessLeaf) ([]FlowProcessIdentity, error) {
	if runtime.GOOS == "linux" {
		pids, err := readFlowCgroupPIDs(leaf.Cgroup)
		if err != nil {
			return nil, err
		}
		out := make([]FlowProcessIdentity, 0, len(pids))
		for _, pid := range pids {
			start, err := flowProcessStart(pid)
			if errors.Is(err, syscall.ESRCH) {
				continue
			}
			if err != nil {
				return nil, err
			}
			out = append(out, FlowProcessIdentity{PID: pid, ProcessStart: start, Cgroup: leaf.Cgroup})
		}
		return out, nil
	}
	return flowProcessGroupMembers(leaf.PGID)
}

func (p *flowOSProcessPlatform) Kill(leaf FlowProcessLeaf, leader FlowProcessIdentity) error {
	if runtime.GOOS == "linux" {
		if leaf.Cgroup == "" {
			return errors.New("missing cgroup identity")
		}
		root, err := filepath.EvalSymlinks(p.cgroupRoot)
		if err != nil {
			return errors.New("resolve cgroup root failed")
		}
		path, err := filepath.EvalSymlinks(leaf.Cgroup)
		if err != nil || !flowPathWithin(root, path) || path == root {
			return errors.New("cgroup escapes configured root")
		}
		pids, err := readFlowCgroupPIDs(path)
		if err != nil {
			return err
		}
		for _, pid := range pids {
			if pid == leader.PID {
				start, err := flowProcessStart(pid)
				if err != nil || start != leader.ProcessStart {
					return errors.New("process identity changed before cgroup kill")
				}
			}
		}
		if len(pids) == 0 {
			populated, err := flowCgroupTreeHasProcesses(path)
			if err != nil {
				return err
			}
			if !populated {
				return nil
			}
		}
		if err := os.WriteFile(filepath.Join(path, "cgroup.kill"), []byte("1"), 0o600); err != nil {
			return errors.New("write cgroup.kill failed")
		}
		return nil
	}
	members, err := flowProcessGroupMembers(leaf.PGID)
	if err != nil {
		return err
	}
	if len(members) == 0 {
		return nil
	}
	leaderAlive := false
	for _, member := range members {
		if member.PID == leader.PID {
			leaderAlive = member.ProcessStart == leader.ProcessStart
		}
	}
	if leaderAlive {
		if err := syscall.Kill(-leaf.PGID, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
			return errors.New("kill process group failed")
		}
		return nil
	}
	// Leader is gone but the group still has members (ordinary `cmd &` /
	// grandchildren). A fully vacated PGID can be reused by a new
	// setpgid(0,0) leader (PID == PGID, different start); refuse that.
	// Our call groups always create leader PID == PGID, so a mismatched
	// leader PID is also refuse-closed. When those checks pass, the live
	// members still belong to the continuous group and kill(-pgid) is safe.
	if leader.PID != leaf.PGID {
		return ErrFlowGroupNotClear
	}
	for _, member := range members {
		if member.PID == leaf.PGID && member.ProcessStart != leader.ProcessStart {
			return ErrFlowGroupNotClear
		}
	}
	if err := syscall.Kill(-leaf.PGID, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
		return fmt.Errorf("kill orphaned process group failed: %w", err)
	}
	return nil
}

func (p *flowOSProcessPlatform) Release(leaf FlowProcessLeaf) error {
	if runtime.GOOS != "linux" {
		return nil
	}
	pids, err := readFlowCgroupPIDs(leaf.Cgroup)
	if err != nil {
		return err
	}
	if len(pids) != 0 {
		return ErrFlowGroupNotClear
	}
	if err := os.Remove(leaf.Cgroup); err != nil && !errors.Is(err, os.ErrNotExist) {
		return errors.New("remove empty cgroup leaf failed")
	}
	return nil
}

func enableFlowCgroupControllers(path string) error {
	data, err := os.ReadFile(filepath.Join(path, "cgroup.controllers"))
	if err != nil {
		return errors.New("read cgroup controllers failed")
	}
	controllers := strings.Fields(string(data))
	for _, required := range []string{"memory", "pids", "cpu"} {
		if !flowContainsString(controllers, required) {
			return errors.New("required cgroup controller is not delegated")
		}
	}
	if err := os.WriteFile(filepath.Join(path, "cgroup.subtree_control"), []byte("+memory +pids +cpu"), 0o600); err != nil {
		return errors.New("enable cgroup controllers failed")
	}
	data, err = os.ReadFile(filepath.Join(path, "cgroup.subtree_control"))
	if err != nil {
		return errors.New("verify cgroup controllers failed")
	}
	for _, required := range []string{"memory", "pids", "cpu"} {
		if !flowContainsString(strings.Fields(string(data)), required) {
			return errors.New("cgroup controller verification failed")
		}
	}
	return nil
}

func configureFlowCgroup(path, memory, pids, cpu string) error {
	values := map[string]string{"memory.max": memory, "pids.max": pids, "cpu.max": cpu, "memory.swap.max": "0", "memory.oom.group": "1"}
	for name, want := range values {
		file := filepath.Join(path, name)
		if err := os.WriteFile(file, []byte(want), 0o600); err != nil {
			return fmt.Errorf("write cgroup %s failed", name)
		}
		got, err := os.ReadFile(file)
		if err != nil || strings.TrimSpace(string(got)) != want {
			return fmt.Errorf("verify cgroup %s failed", name)
		}
	}
	return nil
}

func readFlowCgroupPIDs(path string) ([]int, error) {
	data, err := os.ReadFile(filepath.Join(path, "cgroup.procs"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, errors.New("read cgroup.procs failed")
	}
	out := make([]int, 0)
	for _, field := range strings.Fields(string(data)) {
		pid, err := strconv.Atoi(field)
		if err != nil || pid <= 0 {
			return nil, errors.New("invalid cgroup.procs entry")
		}
		out = append(out, pid)
	}
	return out, nil
}

func flowCgroupTreeHasProcesses(root string) (bool, error) {
	if root == "" {
		return false, errors.New("missing execution root cgroup")
	}
	populated := false
	err := filepath.WalkDir(root, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			if errors.Is(walkErr, os.ErrNotExist) {
				return nil
			}
			return walkErr
		}
		if !entry.IsDir() {
			return nil
		}
		pids, err := readFlowCgroupPIDs(path)
		if err != nil {
			return err
		}
		if len(pids) != 0 {
			populated = true
		}
		return nil
	})
	return populated, err
}

func flowIntStrings(values []int) []string {
	out := make([]string, len(values))
	for i, value := range values {
		out[i] = strconv.Itoa(value)
	}
	return out
}

func flowContainsString(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

func flowProcessStart(pid int) (string, error) {
	if pid <= 0 {
		return "", syscall.ESRCH
	}
	// 僵尸保留 PID 与启动时间，但已不能执行；身份查询须将其视为已退出。
	if runtime.GOOS == "linux" {
		data, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "stat"))
		if errors.Is(err, os.ErrNotExist) {
			return "", syscall.ESRCH
		}
		if err != nil {
			return "", err
		}
		text := string(data)
		end := strings.LastIndexByte(text, ')')
		if end < 0 {
			return "", errors.New("invalid process stat")
		}
		fields := strings.Fields(text[end+1:])
		if len(fields) <= 19 {
			return "", errors.New("invalid process stat")
		}
		if fields[0] == "Z" || fields[0] == "X" {
			return "", syscall.ESRCH
		}
		return fields[19], nil
	}
	out, err := exec.Command("ps", "-o", "lstart=", "-p", strconv.Itoa(pid)).Output()
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) && exitErr.ExitCode() == 1 {
			return "", syscall.ESRCH
		}
		return "", err
	}
	// ps 的 lstart 在「日期 < 10」时用空格补位（"Dec  1"）。身份串必须与
	// flowRuntimeProcessStart（启动时捕获）和 flow_v2_runtime_store.go 的 owner 校验
	// 同一格式——三处统一折叠空白；不折叠的话单数日期当天捕获≠校验，引擎起不来
	// （2026-12-01 实红：flow startup reconciliation owner identity cannot be verified）。
	start := strings.Join(strings.Fields(string(out)), " ")
	if start == "" {
		return "", syscall.ESRCH
	}
	state, err := exec.Command("ps", "-o", "stat=", "-p", strconv.Itoa(pid)).Output()
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) && exitErr.ExitCode() == 1 {
			return "", syscall.ESRCH
		}
		return "", err
	}
	stateText := strings.TrimSpace(string(state))
	if strings.HasPrefix(stateText, "Z") || strings.HasPrefix(stateText, "X") {
		return "", syscall.ESRCH
	}
	return start, nil
}

func flowProcessGroupMembers(pgid int) ([]FlowProcessIdentity, error) {
	if pgid <= 0 {
		return nil, nil
	}
	args := []string{"-eo", "pid=,pgid=,stat=,lstart="}
	if runtime.GOOS == "darwin" {
		args = []string{"-axo", "pid=,pgid=,stat=,lstart="}
	}
	out, err := exec.Command("ps", args...).Output()
	if err != nil {
		return nil, errors.New("list process groups failed")
	}
	var members []FlowProcessIdentity
	for _, line := range strings.Split(string(out), "\n") {
		pid, group, _, start, ok := parseFlowProcessGroupMember(strings.Fields(line))
		if !ok || group != pgid {
			continue
		}
		members = append(members, FlowProcessIdentity{PID: pid, PGID: group, ProcessStart: start})
	}
	return members, nil
}

func parseFlowProcessGroupMember(fields []string) (int, int, string, string, bool) {
	if len(fields) < 8 {
		return 0, 0, "", "", false
	}
	pid, err1 := strconv.Atoi(fields[0])
	group, err2 := strconv.Atoi(fields[1])
	state := fields[2]
	// 僵尸已停止执行且保留 PID，不能运行代码或持有文件描述符；PID 1 回收前不算活成员。
	if err1 != nil || err2 != nil || pid <= 0 || group <= 0 || strings.HasPrefix(state, "Z") || strings.HasPrefix(state, "X") {
		return 0, 0, "", "", false
	}
	return pid, group, state, strings.Join(fields[3:], " "), true
}

type defaultFlowNetworkProvider struct{}

func (defaultFlowNetworkProvider) PrepareHost(_ context.Context, execution FlowDriverExecution) (FlowNetwork, error) {
	if runtime.GOOS != "linux" {
		return FlowNetwork{}, nil
	}
	name := "tfn" + flowNetworkHash(execution.ID)[:16]
	if out, err := exec.Command("ip", "netns", "add", name).CombinedOutput(); err != nil {
		_ = out
		return FlowNetwork{}, errors.New("create Host network namespace failed")
	}
	if err := exec.Command("ip", "netns", "exec", name, "ip", "link", "set", "lo", "up").Run(); err != nil {
		_ = exec.Command("ip", "netns", "delete", name).Run()
		return FlowNetwork{}, errors.New("configure Host loopback failed")
	}
	return FlowNetwork{Namespace: name}, nil
}

func (defaultFlowNetworkProvider) PrepareCall(_ context.Context, _ FlowDriverExecution, spec FlowProcessSpec) (FlowNetwork, error) {
	if runtime.GOOS == "linux" {
		return FlowNetwork{}, errors.New("Linux agent network provider is required")
	}
	port, err := strconv.Atoi(spec.Env["TAKO_FLOW_RELAY_PORT"])
	if err != nil || port < 1 || port > 65535 {
		return FlowNetwork{}, errors.New("call relay port is required")
	}
	return FlowNetwork{RelayHost: "127.0.0.1", RelayPort: port}, nil
}

func (defaultFlowNetworkProvider) ReleaseHost(_ context.Context, execution FlowDriverExecution, network FlowNetwork) error {
	if runtime.GOOS != "linux" || network.Namespace == "" {
		return nil
	}
	if err := exec.Command("ip", "netns", "delete", network.Namespace).Run(); err != nil {
		return errors.New("delete Host network namespace failed")
	}
	return nil
}

func (defaultFlowNetworkProvider) ReleaseCall(context.Context, FlowDriverExecution, FlowProcessSpec, FlowNetwork) error {
	return nil
}

func flowNetworkHash(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:])
}
