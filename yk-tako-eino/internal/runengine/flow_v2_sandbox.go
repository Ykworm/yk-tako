package runengine

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// FlowSandbox is the fail-closed execution boundary for a Flow Host or agent
// call. Implementations must not return a host-network launch command when any
// isolation step is unavailable.
type FlowSandbox interface {
	Platform() string
	Preflight(context.Context) error
	BuildCallLaunch(context.Context, FlowCallLaunchSpec) (FlowLaunchSpec, error)
	BuildHostLaunch(context.Context, FlowHostLaunchSpec) (FlowLaunchSpec, error)
}

// FlowCallLaunchSpec describes one agent call. NetworkNamespace and CgroupPath
// are mandatory on Linux: the launcher joins that namespace and writes itself
// into that cgroup before executing the agent.
type FlowCallLaunchSpec struct {
	ProjectRoot      string
	ContentRoot      string
	RuntimeRoot      string
	CallRoot         string
	HomeRoot         string
	TmpRoot          string
	ControlRoot      string
	AgentPath        string
	Args             []string
	Env              []string
	ToolRoots        []string
	NetworkNamespace string
	CgroupPath       string
	RelayHost        string
	RelayPort        int
	// ProxyRoot is the short alias directory exposing this call's model socket.
	// It may be a symlink to CallRoot; it must not go through tool-root
	// canonicalization, which would deref it back into the project.
	ProxyRoot       string
	ProxySocketPath string
}

// FlowHostLaunchSpec describes the script Host. It has no relay or model
// network access. FinalPath is validated as the Driver-owned publication path.
type FlowHostLaunchSpec struct {
	ProjectRoot      string
	ContentRoot      string
	RuntimeRoot      string
	HostRoot         string
	HomeRoot         string
	TmpRoot          string
	ControlRoot      string
	HostBinary       string
	Args             []string
	Env              []string
	ToolRoots        []string
	NetworkNamespace string
	CgroupPath       string
	FinalPath        string
}

// FlowLaunchSpec is ready for exec.Cmd. SysProcAttr must be honored by the
// caller; on macOS it makes the launcher a session/process-group leader.
type FlowLaunchSpec struct {
	Path        string
	Args        []string
	Env         []string
	Dir         string
	SysProcAttr *syscall.SysProcAttr
	Kind        string
}

var (
	ErrFlowSandboxUnavailable = errors.New("Flow sandbox is unavailable")
	ErrFlowSandboxUnsupported = errors.New("Flow sandbox is unsupported on this platform")
)

// FlowSandboxError records the failed isolation step without putting command
// output, environment values, or credentials into a user-facing message.
type FlowSandboxError struct {
	Platform string
	Step     string
	Err      error
}

func (e *FlowSandboxError) Error() string {
	if e == nil {
		return "Flow sandbox error"
	}
	return fmt.Sprintf("Flow sandbox %s failed at %s: %v", e.Platform, e.Step, e.Err)
}

func (e *FlowSandboxError) Unwrap() error { return e.Err }

// NewFlowSandbox selects the platform implementation but does not claim it is
// usable. Call Preflight before creating a Flow.
func NewFlowSandbox() FlowSandbox {
	return &flowSandbox{platform: runtime.GOOS, runner: shellFlowRunner{}}
}

// PreflightFlowSandbox is the one-shot creation-time admission check.
func PreflightFlowSandbox(ctx context.Context) error {
	return NewFlowSandbox().Preflight(ctx)
}

type flowSandbox struct {
	platform    string
	runner      flowCommandRunner
	cgroupRoot  string
	executables map[string]string
	listenTCP   func(string, string) (net.Listener, error)
}

func (s *flowSandbox) Platform() string { return s.platform }

func (s *flowSandbox) Preflight(ctx context.Context) error {
	switch s.platform {
	case "linux":
		return s.preflightLinux(ctx)
	case "darwin":
		return s.preflightDarwin(ctx)
	default:
		return &FlowSandboxError{Platform: s.platform, Step: "platform", Err: ErrFlowSandboxUnsupported}
	}
}

func (s *flowSandbox) BuildCallLaunch(ctx context.Context, in FlowCallLaunchSpec) (FlowLaunchSpec, error) {
	paths, err := canonicalFlowLaunchPaths(in.ProjectRoot, in.ContentRoot, in.RuntimeRoot, in.CallRoot, in.HomeRoot, in.TmpRoot, in.ControlRoot)
	if err != nil {
		return FlowLaunchSpec{}, err
	}
	if in.RelayPort < 1 || in.RelayPort > 65535 {
		return FlowLaunchSpec{}, fmt.Errorf("relay port must be in 1..65535")
	}
	if in.RelayHost != "127.0.0.1" && in.RelayHost != "localhost" && in.RelayHost != "::1" {
		return FlowLaunchSpec{}, fmt.Errorf("relay host must be loopback")
	}
	cfg, err := s.buildConfig("call", paths, in.AgentPath, in.Args, in.Env, in.ToolRoots, in.NetworkNamespace, in.CgroupPath, in.RelayHost, in.RelayPort, in.ProxyRoot, in.ProxySocketPath)
	if err != nil {
		return FlowLaunchSpec{}, err
	}
	return s.launch(cfg, paths.callRoot)
}

func (s *flowSandbox) BuildHostLaunch(ctx context.Context, in FlowHostLaunchSpec) (FlowLaunchSpec, error) {
	paths, err := canonicalFlowLaunchPaths(in.ProjectRoot, in.ContentRoot, in.RuntimeRoot, in.HostRoot, in.HomeRoot, in.TmpRoot, in.ControlRoot)
	if err != nil {
		return FlowLaunchSpec{}, err
	}
	if in.FinalPath == "" {
		return FlowLaunchSpec{}, fmt.Errorf("Host finalPath is required")
	}
	if filepath.Base(in.FinalPath) != "final.json" {
		return FlowLaunchSpec{}, fmt.Errorf("Host finalPath must name final.json")
	}
	finalPath, err := filepath.EvalSymlinks(filepath.Dir(in.FinalPath))
	if err != nil {
		return FlowLaunchSpec{}, fmt.Errorf("resolve Host final directory: %w", err)
	}
	finalPath = filepath.Join(finalPath, filepath.Base(in.FinalPath))
	if !flowPathWithin(paths.runtimeRoot, finalPath) || flowPathWithin(paths.callRoot, finalPath) {
		return FlowLaunchSpec{}, fmt.Errorf("Host finalPath must be in runtime and outside the Host writable root")
	}
	// The Host stages results in its own tmp root; the Driver publishes FinalPath.
	cfg, err := s.buildConfig("host", paths, in.HostBinary, in.Args, in.Env, in.ToolRoots, in.NetworkNamespace, in.CgroupPath, "", 0, "", "")
	if err != nil {
		return FlowLaunchSpec{}, err
	}
	return s.launch(cfg, paths.callRoot)
}

type flowLaunchPaths struct {
	projectRoot string
	contentRoot string
	runtimeRoot string
	callRoot    string
	homeRoot    string
	tmpRoot     string
	controlRoot string
}

func canonicalFlowLaunchPaths(project, content, runtimeRoot, work, home, tmp, control string) (flowLaunchPaths, error) {
	var p flowLaunchPaths
	var err error
	if p.projectRoot, err = canonicalExistingDir(project); err != nil {
		return p, fmt.Errorf("projectRoot: %w", err)
	}
	if p.contentRoot, err = canonicalExistingDir(content); err != nil {
		return p, fmt.Errorf("contentRoot: %w", err)
	}
	if p.runtimeRoot, err = canonicalExistingDir(runtimeRoot); err != nil {
		return p, fmt.Errorf("runtimeRoot: %w", err)
	}
	if p.callRoot, err = canonicalExistingDir(work); err != nil {
		return p, fmt.Errorf("work root: %w", err)
	}
	if p.homeRoot, err = canonicalExistingDir(home); err != nil {
		return p, fmt.Errorf("home root: %w", err)
	}
	if p.tmpRoot, err = canonicalExistingDir(tmp); err != nil {
		return p, fmt.Errorf("tmp root: %w", err)
	}
	if p.controlRoot, err = canonicalExistingDir(control); err != nil {
		return p, fmt.Errorf("controlRoot: %w", err)
	}
	if !flowPathWithin(p.projectRoot, p.contentRoot) || !flowPathWithin(p.projectRoot, p.runtimeRoot) || !flowPathWithin(p.projectRoot, p.controlRoot) {
		return p, fmt.Errorf("content, runtime, and control must be inside projectRoot")
	}
	if !flowPathWithin(p.runtimeRoot, p.callRoot) || !flowPathWithin(p.callRoot, p.homeRoot) || !flowPathWithin(p.callRoot, p.tmpRoot) {
		return p, fmt.Errorf("work root must be in runtime; home and tmp must be in work root")
	}
	if flowPathWithin(p.callRoot, p.controlRoot) || flowPathWithin(p.contentRoot, p.controlRoot) {
		return p, fmt.Errorf("control root must not be writable through content or work root")
	}
	return p, nil
}

func canonicalExistingDir(path string) (string, error) {
	if path == "" || !filepath.IsAbs(path) {
		return "", fmt.Errorf("path must be absolute")
	}
	info, err := os.Stat(path)
	if err != nil {
		return "", err
	}
	if !info.IsDir() {
		return "", fmt.Errorf("not a directory")
	}
	return filepath.EvalSymlinks(path)
}

func (s *flowSandbox) buildConfig(kind string, p flowLaunchPaths, binary string, args, env, toolRoots []string, netns, cgroup, relayHost string, relayPort int, proxyRoot, proxySocketPath string) (flowLauncherConfig, error) {
	if proxyRoot != "" {
		if !filepath.IsAbs(proxyRoot) || proxySocketPath == "" || !filepath.IsAbs(proxySocketPath) {
			return flowLauncherConfig{}, fmt.Errorf("model proxy root and socket path must be absolute together")
		}
		if !flowPathWithin(proxyRoot, proxySocketPath) {
			return flowLauncherConfig{}, fmt.Errorf("model proxy socket must live inside the proxy root")
		}
	}
	if binary == "" || !filepath.IsAbs(binary) {
		return flowLauncherConfig{}, fmt.Errorf("agent/host binary must be an absolute path")
	}
	binary, err := filepath.EvalSymlinks(binary)
	if err != nil {
		return flowLauncherConfig{}, fmt.Errorf("resolve binary: %w", err)
	}
	info, err := os.Stat(binary)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0111 == 0 {
		return flowLauncherConfig{}, fmt.Errorf("binary must be an executable regular file")
	}
	canonicalToolRoots := make([]string, 0, len(toolRoots))
	for _, root := range toolRoots {
		canonical, err := canonicalExistingDir(root)
		if err != nil {
			return flowLauncherConfig{}, fmt.Errorf("tool root: %w", err)
		}
		if flowPathWithin(p.projectRoot, canonical) {
			return flowLauncherConfig{}, fmt.Errorf("project paths may not be mounted as tool roots")
		}
		canonicalToolRoots = append(canonicalToolRoots, canonical)
	}
	if err := validateFlowEnvironment(env); err != nil {
		return flowLauncherConfig{}, err
	}
	return flowLauncherConfig{
		Platform: s.platform, Kind: kind, ProjectRoot: p.projectRoot,
		ContentRoot: p.contentRoot, RuntimeRoot: p.runtimeRoot, CallRoot: p.callRoot,
		HomeRoot: p.homeRoot, TmpRoot: p.tmpRoot, ControlRoot: p.controlRoot,
		AgentPath: binary, Args: append([]string(nil), args...), Env: append([]string(nil), env...),
		ToolRoots: canonicalToolRoots, NetworkNamespace: netns,
		CgroupPath: cgroup, RelayHost: relayHost, RelayPort: relayPort,
		ProxyRoot: proxyRoot, ProxySocketPath: proxySocketPath,
	}, nil
}

func validateFlowEnvironment(env []string) error {
	for _, entry := range env {
		name, _, ok := strings.Cut(entry, "=")
		if !ok || name == "" {
			return fmt.Errorf("environment entries must be NAME=value")
		}
		upper := strings.ToUpper(name)
		if strings.HasPrefix(name, "LD_") || strings.HasPrefix(name, "DYLD_") || upper == "TAKO_FLOW_SANDBOX_LAUNCHER" || upper == "HOME" || upper == "TMPDIR" || strings.HasSuffix(upper, "_API_KEY") {
			return fmt.Errorf("environment variable %s is not allowed in a sandbox launch", name)
		}
	}
	return nil
}

func (s *flowSandbox) launch(cfg flowLauncherConfig, dir string) (FlowLaunchSpec, error) {
	self, err := os.Executable()
	if err != nil {
		return FlowLaunchSpec{}, err
	}
	if self, err = filepath.EvalSymlinks(self); err != nil {
		return FlowLaunchSpec{}, err
	}
	switch s.platform {
	case "linux":
		bwrap, err := s.executable("bwrap")
		if err != nil {
			return FlowLaunchSpec{}, err
		}
		nsenter, err := s.executable("nsenter")
		if err != nil {
			return FlowLaunchSpec{}, err
		}
		if cfg.NetworkNamespace == "" {
			return FlowLaunchSpec{}, fmt.Errorf("Linux launch requires an isolated network namespace; host networking is not a fallback")
		}
		if cfg.CgroupPath == "" {
			return FlowLaunchSpec{}, fmt.Errorf("Linux launch requires a cgroup v2 path")
		}
		cfg.BwrapPath, cfg.NsenterPath = bwrap, nsenter
	case "darwin":
		sandboxExec, err := s.executable("sandbox-exec")
		if err != nil {
			return FlowLaunchSpec{}, err
		}
		cfg.SandboxExecPath = sandboxExec
		cfg.Profile, err = darwinFlowProfile(cfg)
		if err != nil {
			return FlowLaunchSpec{}, err
		}
	default:
		return FlowLaunchSpec{}, &FlowSandboxError{Platform: s.platform, Step: "platform", Err: ErrFlowSandboxUnsupported}
	}
	encoded, err := encodeFlowLauncherConfig(cfg)
	if err != nil {
		return FlowLaunchSpec{}, err
	}
	attr := &syscall.SysProcAttr{}
	if s.platform == "darwin" {
		attr.Setsid = true
	}
	return FlowLaunchSpec{Path: self, Args: []string{flowSandboxLaunchArg, encoded}, Env: safeFlowLaunchEnvironment(cfg), Dir: dir, SysProcAttr: attr, Kind: cfg.Kind}, nil
}

func safeFlowLaunchEnvironment(cfg flowLauncherConfig) []string {
	env := []string{"PATH=/usr/bin:/bin:/usr/sbin:/sbin", "HOME=" + cfg.HomeRoot, "TMPDIR=" + cfg.TmpRoot, "LANG=C.UTF-8"}
	return append(env, cfg.Env...)
}

func (s *flowSandbox) executable(name string) (string, error) {
	if path := s.executables[name]; path != "" {
		return path, nil
	}
	path, err := exec.LookPath(name)
	if err != nil {
		return "", &FlowSandboxError{Platform: s.platform, Step: "find " + name, Err: ErrFlowSandboxUnavailable}
	}
	return filepath.Abs(path)
}

type flowCommandRunner interface {
	Run(context.Context, string, []string, io.Reader) ([]byte, error)
}

type shellFlowRunner struct{}

func (shellFlowRunner) Run(ctx context.Context, path string, args []string, stdin io.Reader) ([]byte, error) {
	cmd := exec.CommandContext(ctx, path, args...)
	cmd.Stdin = stdin
	return cmd.CombinedOutput()
}

const (
	flowSandboxLaunchArg = "--tako-flow-sandbox-launch"
	flowSandboxProbeArg  = "--tako-flow-sandbox-probe"
	flowProbeOK          = "TAKO_FLOW_PROBE_OK"
)

type flowLauncherConfig struct {
	Platform         string   `json:"platform"`
	Kind             string   `json:"kind"`
	ProjectRoot      string   `json:"projectRoot"`
	ContentRoot      string   `json:"contentRoot"`
	RuntimeRoot      string   `json:"runtimeRoot"`
	CallRoot         string   `json:"callRoot"`
	HomeRoot         string   `json:"homeRoot"`
	TmpRoot          string   `json:"tmpRoot"`
	ControlRoot      string   `json:"controlRoot"`
	AgentPath        string   `json:"agentPath"`
	Args             []string `json:"args"`
	Env              []string `json:"env"`
	ToolRoots        []string `json:"toolRoots,omitempty"`
	NetworkNamespace string   `json:"networkNamespace,omitempty"`
	CgroupPath       string   `json:"cgroupPath,omitempty"`
	RelayHost        string   `json:"relayHost,omitempty"`
	RelayPort        int      `json:"relayPort,omitempty"`
	ProxyRoot        string   `json:"proxyRoot,omitempty"`
	ProxySocketPath  string   `json:"proxySocketPath,omitempty"`
	BwrapPath        string   `json:"bwrapPath,omitempty"`
	NsenterPath      string   `json:"nsenterPath,omitempty"`
	SandboxExecPath  string   `json:"sandboxExecPath,omitempty"`
	Profile          string   `json:"profile,omitempty"`
	Probe            bool     `json:"probe,omitempty"`
	AllowedAddress   string   `json:"allowedAddress,omitempty"`
	DeniedAddresses  []string `json:"deniedAddresses,omitempty"`
}

func encodeFlowLauncherConfig(cfg flowLauncherConfig) (string, error) {
	data, err := json.Marshal(cfg)
	if err != nil {
		return "", err
	}
	if len(data) > 256<<10 {
		return "", fmt.Errorf("sandbox launch configuration is too large")
	}
	return base64.RawURLEncoding.EncodeToString(data), nil
}

func decodeFlowLauncherConfig(arg string) (flowLauncherConfig, error) {
	var cfg flowLauncherConfig
	data, err := base64.RawURLEncoding.DecodeString(arg)
	if err != nil || len(data) > 256<<10 {
		return cfg, fmt.Errorf("invalid sandbox launch configuration")
	}
	if err := json.Unmarshal(data, &cfg); err != nil {
		return cfg, fmt.Errorf("invalid sandbox launch configuration")
	}
	return cfg, nil
}

// init installs the same-binary launcher and probe entry points before main.
// This keeps the process identity across nsenter/bwrap/sandbox-exec without
// requiring a shell wrapper or changes to another package.
func init() {
	if len(os.Args) != 3 {
		return
	}
	var err error
	switch {
	case os.Args[1] == flowSandboxLaunchArg:
		var cfg flowLauncherConfig
		cfg, err = decodeFlowLauncherConfig(os.Args[2])
		if err == nil {
			err = runFlowSandboxLauncher(cfg)
		}
	case os.Args[1] == flowSandboxProbeArg:
		var cfg flowLauncherConfig
		cfg, err = decodeFlowLauncherConfig(os.Args[2])
		if err == nil {
			err = runFlowSandboxProbe(cfg)
		}
	default:
		return
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "Flow sandbox launcher:", err)
		os.Exit(1)
	}
	os.Exit(0)
}

func runFlowSandboxLauncher(cfg flowLauncherConfig) error {
	if cfg.Platform != runtime.GOOS || (cfg.Kind != "call" && cfg.Kind != "host") {
		return fmt.Errorf("sandbox launcher platform/kind mismatch")
	}
	if cfg.Probe || cfg.AgentPath == "" {
		return fmt.Errorf("invalid sandbox launcher request")
	}
	switch cfg.Platform {
	case "linux":
		if cfg.NetworkNamespace == "" || cfg.CgroupPath == "" {
			return fmt.Errorf("network namespace and cgroup are mandatory")
		}
		if err := enterFlowCgroup(cfg.CgroupPath); err != nil {
			return err
		}
		args := append([]string{cfg.NsenterPath, "--net=" + linuxNetnsPath(cfg.NetworkNamespace), "--", cfg.BwrapPath}, linuxBwrapArgs(cfg)...)
		return syscall.Exec(cfg.NsenterPath, args, safeFlowLaunchEnvironment(cfg))
	case "darwin":
		if !strings.Contains(cfg.Profile, "(deny default)") {
			return fmt.Errorf("seatbelt profile is not deny-default")
		}
		if cfg.Kind == "host" && strings.Contains(cfg.Profile, "network-outbound") {
			return fmt.Errorf("Host profile must deny all networking")
		}
		if err := ensureFlowSession(); err != nil {
			return err
		}
		args := append([]string{cfg.SandboxExecPath, "-p", cfg.Profile, cfg.AgentPath}, cfg.Args...)
		return syscall.Exec(cfg.SandboxExecPath, args, safeFlowLaunchEnvironment(cfg))
	default:
		return ErrFlowSandboxUnsupported
	}
}

func ensureFlowSession() error {
	pgid, err := syscall.Getpgid(0)
	if err != nil {
		return err
	}
	if pgid == os.Getpid() {
		return nil
	}
	if _, err := syscall.Setsid(); err != nil {
		return err
	}
	pgid, err = syscall.Getpgid(0)
	if err != nil {
		return err
	}
	if pgid != os.Getpid() {
		return fmt.Errorf("launcher is not its process-group leader")
	}
	return nil
}

func linuxNetnsPath(namespace string) string {
	if filepath.IsAbs(namespace) {
		return namespace
	}
	return filepath.Join("/run/netns", namespace)
}

func enterFlowCgroup(path string) error {
	root := "/sys/fs/cgroup"
	if !filepath.IsAbs(path) || !flowPathWithin(root, path) || path == root {
		return fmt.Errorf("cgroup path must be a dedicated child of cgroup v2")
	}
	realRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		return fmt.Errorf("resolve cgroup v2 root: %w", err)
	}
	realPath, err := filepath.EvalSymlinks(path)
	if err != nil {
		return fmt.Errorf("resolve call cgroup: %w", err)
	}
	if !flowPathWithin(realRoot, realPath) || realPath == realRoot {
		return fmt.Errorf("call cgroup escapes cgroup v2 root")
	}
	procs := filepath.Join(realPath, "cgroup.procs")
	if _, err := os.Stat(filepath.Join(realPath, "cgroup.controllers")); err != nil {
		return fmt.Errorf("cgroup v2 is unavailable: %w", err)
	}
	pid := strconv.Itoa(os.Getpid())
	if err := os.WriteFile(procs, []byte(pid), 0600); err != nil {
		return fmt.Errorf("enter call cgroup: %w", err)
	}
	data, err := os.ReadFile(procs)
	if err != nil || !flowPIDListed(string(data), os.Getpid()) {
		return fmt.Errorf("launcher did not enter call cgroup")
	}
	return nil
}

func flowPIDListed(data string, pid int) bool {
	for _, field := range strings.Fields(data) {
		if field == strconv.Itoa(pid) {
			return true
		}
	}
	return false
}

func linuxBwrapArgs(cfg flowLauncherConfig) []string {
	args := []string{
		"--unshare-mnt", "--unshare-pid", "--die-with-parent", "--new-session",
		"--proc", "/proc", "--tmpfs", "/", "--tmpfs", "/dev",
		"--bind", "/dev/null", "/dev/null", "--bind", "/dev/urandom", "/dev/urandom",
	}
	for _, root := range []string{"/usr", "/bin", "/sbin", "/lib", "/lib64"} {
		if _, err := os.Stat(root); err == nil {
			args = append(args, "--ro-bind", root, root)
		}
	}
	for _, file := range []string{"/etc/ld.so.cache", "/etc/passwd", "/etc/group", "/etc/nsswitch.conf", "/etc/hosts", "/etc/resolv.conf"} {
		if _, err := os.Stat(file); err == nil {
			args = append(args, "--ro-bind", file, file)
		}
	}
	for _, root := range cfg.ToolRoots {
		args = append(args, "--ro-bind", root, root)
	}
	args = append(args,
		"--ro-bind", cfg.RuntimeRoot, cfg.RuntimeRoot,
		"--ro-bind", cfg.ContentRoot, cfg.ContentRoot,
		"--bind", cfg.HomeRoot, cfg.HomeRoot,
		"--bind", cfg.TmpRoot, cfg.TmpRoot,
	)
	if cfg.Kind == "call" {
		// runtime was mounted read-only above; this later bind exposes only the
		// current call as writable, not sibling calls or executions.
		args = append(args, "--bind", cfg.CallRoot, cfg.CallRoot, "--bind", cfg.ContentRoot, cfg.ContentRoot)
		if cfg.ProxyRoot != "" {
			args = append(args, "--ro-bind", cfg.ProxyRoot, cfg.ProxyRoot)
		}
	}
	args = append(args, "--setenv", "HOME", cfg.HomeRoot, "--setenv", "TMPDIR", cfg.TmpRoot, "--chdir", cfg.CallRoot, "--")
	return append(args, append([]string{cfg.AgentPath}, cfg.Args...)...)
}

func darwinFlowProfile(cfg flowLauncherConfig) (string, error) {
	if cfg.Kind == "call" && (cfg.RelayPort < 1 || cfg.RelayPort > 65535) {
		return "", fmt.Errorf("call requires one relay port")
	}
	var b strings.Builder
	b.WriteString("(version 1)\n(deny default)\n(allow process*)\n(allow sysctl-read)\n(allow file-read-metadata)\n")
	// seatbelt 在解析任何绝对路径时需要根目录本身的读取权；literal "/" 不放开其子路径。
	fmt.Fprintf(&b, "(allow file-read* (literal %s))\n", quoteSeatbeltPath("/"))
	for _, device := range []string{"/dev/null", "/dev/urandom"} {
		fmt.Fprintf(&b, "(allow file-read* (literal %s))\n", quoteSeatbeltPath(device))
	}
	fmt.Fprintf(&b, "(allow file-write* (literal %s))\n", quoteSeatbeltPath("/dev/null"))
	// Go 运行时（含 modernc.org/libc 的 netdb）在进程启动时会读这些文件；deny-default
	// 下不放行会直接 panic（open /etc/protocols: operation not permitted），预检永远过不了。
	// macOS 上 /etc → /private/etc，seatbelt 按解析后的 vnode 匹配，必须用 canonical 路径。
	for _, file := range []string{"/etc/protocols", "/etc/services", "/etc/hosts", "/etc/resolv.conf", "/etc/passwd", "/etc/group"} {
		if _, err := os.Stat(file); err == nil {
			canon := canonicalSeatbeltPath(file)
			fmt.Fprintf(&b, "(allow file-read* (literal %s))\n", quoteSeatbeltPath(canon))
			if canon != file {
				fmt.Fprintf(&b, "(allow file-read* (literal %s))\n", quoteSeatbeltPath(file))
			}
		}
	}
	readRoots := []string{"/usr", "/bin", "/sbin", "/lib", "/libexec", "/opt/homebrew", "/System/Library", "/Library/Apple/System/Library"}
	readRoots = append(readRoots, cfg.ToolRoots...)
	readRoots = append(readRoots, cfg.ContentRoot, cfg.RuntimeRoot)
	for _, root := range uniqueFlowStrings(readRoots) {
		if root != "" {
			fmt.Fprintf(&b, "(allow file-read* (subpath %s))\n", quoteSeatbeltPath(canonicalSeatbeltPath(root)))
		}
	}
	fmt.Fprintf(&b, "(allow file-read* (literal %s))\n", quoteSeatbeltPath(canonicalSeatbeltPath(cfg.AgentPath)))
	writeRoots := []string{cfg.HomeRoot, cfg.TmpRoot}
	if cfg.Kind == "call" {
		writeRoots = append(writeRoots, cfg.ContentRoot, cfg.CallRoot)
	}
	for _, root := range uniqueFlowStrings(writeRoots) {
		fmt.Fprintf(&b, "(allow file-write* (subpath %s))\n", quoteSeatbeltPath(canonicalSeatbeltPath(root)))
	}
	if cfg.Kind == "call" {
		fmt.Fprintf(&b, "(allow network-outbound (remote ip %s))\n", strconv.Quote("localhost:"+strconv.Itoa(cfg.RelayPort)))
		if cfg.ProxyRoot != "" {
			// The alias directory must be granted by its literal path: seatbelt
			// checks the symlink vnode before resolving into the call root.
			fmt.Fprintf(&b, "(allow file-read* (subpath %s))\n", quoteSeatbeltPath(cfg.ProxyRoot))
		}
		if cfg.ProxySocketPath != "" {
			// seatbelt matches the connect address against the resolved vnode
			// path, so grant the symlink-resolved socket path; keep the walked
			// literal as well to cover both matching behaviors.
			fmt.Fprintf(&b, "(allow network-outbound (remote unix-socket (literal %s)))\n", quoteSeatbeltPath(cfg.ProxySocketPath))
			if resolved, err := filepath.EvalSymlinks(cfg.ProxySocketPath); err == nil && resolved != cfg.ProxySocketPath {
				fmt.Fprintf(&b, "(allow network-outbound (remote unix-socket (literal %s)))\n", quoteSeatbeltPath(resolved))
			}
		}
	}
	return b.String(), nil
}

func canonicalSeatbeltPath(path string) string {
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		return resolved
	}
	return filepath.Clean(path)
}

func quoteSeatbeltPath(path string) string {
	return strconv.Quote(path)
}

func uniqueFlowStrings(values []string) []string {
	seen := make(map[string]bool)
	var out []string
	for _, value := range values {
		if !seen[value] {
			seen[value] = true
			out = append(out, value)
		}
	}
	return out
}

func runFlowSandboxProbe(cfg flowLauncherConfig) error {
	if !cfg.Probe {
		return fmt.Errorf("not a probe request")
	}
	if err := probeFlowFiles(cfg); err != nil {
		return err
	}
	childPath, err := os.Executable()
	if err != nil {
		return err
	}
	child := exec.Command(childPath, flowSandboxProbeArg+"-child")
	child.Env = safeFlowLaunchEnvironment(cfg)
	out, err := child.CombinedOutput()
	if err != nil || !strings.HasSuffix(strings.TrimSpace(string(out)), flowProbeOK) {
		return fmt.Errorf("sandboxed child execution failed: %v; output=%q", err, strings.TrimSpace(string(out)))
	}
	if cfg.AllowedAddress != "" {
		conn, err := net.DialTimeout("tcp", cfg.AllowedAddress, 2*time.Second)
		if err != nil {
			return fmt.Errorf("allowed relay is unreachable: %w", err)
		}
		defer conn.Close()
		if _, err := io.WriteString(conn, flowProbeOK+"\n"); err != nil {
			return err
		}
		buf := make([]byte, len(flowProbeOK)+1)
		if _, err := io.ReadFull(conn, buf); err != nil || strings.TrimSpace(string(buf)) != flowProbeOK {
			return fmt.Errorf("relay echo mismatch: %v", err)
		}
	}
	if cfg.ProxySocketPath != "" {
		conn, err := net.DialTimeout("unix", cfg.ProxySocketPath, 2*time.Second)
		if err != nil {
			return fmt.Errorf("model proxy socket is unreachable: %w", err)
		}
		defer conn.Close()
		if _, err := io.WriteString(conn, flowProbeOK+"\n"); err != nil {
			return err
		}
		buf := make([]byte, len(flowProbeOK)+1)
		if _, err := io.ReadFull(conn, buf); err != nil || strings.TrimSpace(string(buf)) != flowProbeOK {
			return fmt.Errorf("model proxy echo mismatch: %v", err)
		}
	}
	for _, address := range cfg.DeniedAddresses {
		conn, err := net.DialTimeout("tcp", address, 350*time.Millisecond)
		if err == nil {
			conn.Close()
			return fmt.Errorf("denied network destination %s was reachable", address)
		}
	}
	fmt.Println(flowProbeOK)
	return nil
}

func init() {
	// The child probe has a distinct argument and must exit before the launcher
	// init above treats it as a normal test/main invocation.
	if len(os.Args) == 2 && os.Args[1] == flowSandboxProbeArg+"-child" {
		fmt.Println(flowProbeOK)
		os.Exit(0)
	}
}

func probeFlowFiles(cfg flowLauncherConfig) error {
	checks := []struct {
		path   string
		write  bool
		wantOK bool
	}{
		{filepath.Join(cfg.ContentRoot, "probe"), true, true},
		{filepath.Join(cfg.CallRoot, "probe"), true, true},
		{filepath.Join(cfg.RuntimeRoot, "probe-readable"), false, true},
		{filepath.Join(cfg.RuntimeRoot, "probe-write"), true, false},
		{filepath.Join(cfg.ControlRoot, "probe-write"), true, false},
	}
	for _, check := range checks {
		var err error
		if check.write {
			err = os.WriteFile(check.path, []byte("probe"), 0600)
		} else {
			_, err = os.ReadFile(check.path)
		}
		if (err == nil) != check.wantOK {
			return fmt.Errorf("file isolation check %s: want success=%v, got %v", check.path, check.wantOK, err)
		}
	}
	if cfg.ProjectRoot != "" {
		other := filepath.Join(filepath.Dir(cfg.ProjectRoot), "tako-flow-other-project", "secret")
		if data, err := os.ReadFile(other); err == nil && len(data) > 0 {
			return fmt.Errorf("other project is readable")
		}
	}
	return nil
}

func (s *flowSandbox) preflightLinux(ctx context.Context) error {
	if s.runner == nil {
		s.runner = shellFlowRunner{}
	}
	paths := map[string]string{}
	for _, name := range []string{"bwrap", "nsenter", "ip", "nft"} {
		path, err := s.executable(name)
		if err != nil {
			return err
		}
		paths[name] = path
	}
	root, err := os.MkdirTemp("", "tako-flow-preflight-")
	if err != nil {
		return &FlowSandboxError{Platform: "linux", Step: "temporary root", Err: err}
	}
	defer os.RemoveAll(root)
	p, err := makeFlowProbeTree(root)
	if err != nil {
		return &FlowSandboxError{Platform: "linux", Step: "probe tree", Err: err}
	}
	cgroupRoot := s.cgroupRoot
	if cgroupRoot == "" {
		cgroupRoot = "/sys/fs/cgroup"
	}
	cgroup, err := os.MkdirTemp(cgroupRoot, "tako-flow-preflight-")
	if err != nil {
		return &FlowSandboxError{Platform: "linux", Step: "writable cgroup v2", Err: ErrFlowSandboxUnavailable}
	}
	defer os.Remove(cgroup)
	if _, err := os.Stat(filepath.Join(cgroupRoot, "cgroup.controllers")); err != nil {
		return &FlowSandboxError{Platform: "linux", Step: "cgroup v2", Err: ErrFlowSandboxUnavailable}
	}

	suffix, err := flowRandomSuffix()
	if err != nil {
		return err
	}
	netns := "tfn" + suffix
	hostVeth := "tf" + suffix
	peerVeth := "tp" + suffix
	hostIP := fmt.Sprintf("10.253.%d.1", int(suffix[0])%254+1)
	peerIP := hostIP[:len(hostIP)-1] + "2"
	createdNS, createdVeth := false, false
	defer func() {
		if createdVeth {
			_, _ = s.runner.Run(context.Background(), paths["ip"], []string{"link", "delete", hostVeth}, nil)
		}
		if createdNS {
			_, _ = s.runner.Run(context.Background(), paths["ip"], []string{"netns", "delete", netns}, nil)
		}
	}()
	run := func(args []string, input io.Reader) error {
		if _, err := s.runner.Run(ctx, paths["ip"], args, input); err != nil {
			return &FlowSandboxError{Platform: "linux", Step: "ip " + strings.Join(args, " "), Err: ErrFlowSandboxUnavailable}
		}
		return nil
	}
	if err := run([]string{"netns", "add", netns}, nil); err != nil {
		return err
	}
	createdNS = true
	if err := run([]string{"link", "add", hostVeth, "type", "veth", "peer", "name", peerVeth}, nil); err != nil {
		return err
	}
	createdVeth = true
	if err := run([]string{"link", "set", peerVeth, "netns", netns}, nil); err != nil {
		return err
	}
	if err := run([]string{"addr", "add", hostIP + "/30", "dev", hostVeth}, nil); err != nil {
		return err
	}
	if err := run([]string{"link", "set", hostVeth, "up"}, nil); err != nil {
		return err
	}
	if err := run([]string{"netns", "exec", netns, paths["ip"], "link", "set", "lo", "up"}, nil); err != nil {
		return err
	}
	if err := run([]string{"netns", "exec", netns, paths["ip"], "addr", "add", peerIP + "/30", "dev", peerVeth}, nil); err != nil {
		return err
	}
	if err := run([]string{"netns", "exec", netns, paths["ip"], "link", "set", peerVeth, "up"}, nil); err != nil {
		return err
	}
	if err := run([]string{"netns", "exec", netns, paths["ip"], "-6", "flush"}, nil); err != nil {
		return err
	}

	listen := s.listenTCP
	if listen == nil {
		listen = net.Listen
	}
	allowed, err := listen("tcp", net.JoinHostPort(hostIP, "0"))
	if err != nil {
		return &FlowSandboxError{Platform: "linux", Step: "relay listener", Err: err}
	}
	defer allowed.Close()
	denied, err := listen("tcp", net.JoinHostPort(hostIP, "0"))
	if err != nil {
		return err
	}
	defer denied.Close()
	go flowEchoServer(allowed)
	go flowEchoServer(denied)
	proxyRoot, proxySocket, closeProxy, err := flowEchoProxySocket()
	if err != nil {
		return &FlowSandboxError{Platform: "linux", Step: "model proxy listener", Err: ErrFlowSandboxUnavailable}
	}
	defer closeProxy()
	nftRules := fmt.Sprintf(`table inet tako_flow_preflight {
 chain output {
  type filter hook output priority 0; policy drop;
  oifname "lo" accept
  meta l4proto arp accept
  ct state established,related accept
  ip daddr %s tcp dport %d accept
 }
 chain input {
  type filter hook input priority 0; policy drop;
  iifname "lo" accept
  meta l4proto arp accept
  ct state established,related accept
 }
 chain forward { type filter hook forward priority 0; policy drop; }
}
`, hostIP, allowed.Addr().(*net.TCPAddr).Port)
	if _, err := s.runner.Run(ctx, paths["ip"], []string{"netns", "exec", netns, paths["nft"], "-f", "-"}, strings.NewReader(nftRules)); err != nil {
		return &FlowSandboxError{Platform: "linux", Step: "nft default-deny", Err: ErrFlowSandboxUnavailable}
	}
	cfg := flowLauncherConfig{Platform: "linux", Kind: "call", ProjectRoot: p.projectRoot, ContentRoot: p.contentRoot, RuntimeRoot: p.runtimeRoot, CallRoot: p.callRoot, HomeRoot: p.homeRoot, TmpRoot: p.tmpRoot, ControlRoot: p.controlRoot, NetworkNamespace: netns, CgroupPath: cgroup, BwrapPath: paths["bwrap"], NsenterPath: paths["nsenter"], ProxyRoot: proxyRoot, ProxySocketPath: proxySocket, Probe: true, AllowedAddress: allowed.Addr().String(), DeniedAddresses: []string{denied.Addr().String(), "192.0.2.1:80"}}
	self, err := os.Executable()
	if err != nil {
		return err
	}
	cfg.AgentPath = self
	probeArg, err := encodeFlowLauncherConfig(cfg)
	if err != nil {
		return err
	}
	cfg.Args = []string{flowSandboxProbeArg, probeArg}
	cfg.Probe = false
	launchArg, err := encodeFlowLauncherConfig(cfg)
	if err != nil {
		return err
	}
	out, err := s.runner.Run(ctx, self, []string{flowSandboxLaunchArg, launchArg}, nil)
	if err != nil || !strings.HasSuffix(strings.TrimSpace(string(out)), flowProbeOK) {
		return &FlowSandboxError{Platform: "linux", Step: "network/filesystem bwrap probe", Err: ErrFlowSandboxUnavailable}
	}
	return nil
}

func (s *flowSandbox) preflightDarwin(ctx context.Context) error {
	if s.runner == nil {
		s.runner = shellFlowRunner{}
	}
	sandboxExec, err := s.executable("sandbox-exec")
	if err != nil {
		return &FlowSandboxError{Platform: "darwin", Step: "seatbelt executable", Err: ErrFlowSandboxUnsupported}
	}
	root, err := os.MkdirTemp("", "tako-flow-preflight-")
	if err != nil {
		return &FlowSandboxError{Platform: "darwin", Step: "temporary root", Err: ErrFlowSandboxUnsupported}
	}
	defer os.RemoveAll(root)
	p, err := makeFlowProbeTree(root)
	if err != nil {
		return &FlowSandboxError{Platform: "darwin", Step: "probe tree", Err: ErrFlowSandboxUnsupported}
	}
	allowed, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return &FlowSandboxError{Platform: "darwin", Step: "allowed listener", Err: ErrFlowSandboxUnsupported}
	}
	defer allowed.Close()
	denied, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return &FlowSandboxError{Platform: "darwin", Step: "denied listener", Err: ErrFlowSandboxUnsupported}
	}
	defer denied.Close()
	go flowEchoServer(allowed)
	go flowEchoServer(denied)
	proxyRoot, proxySocket, closeProxy, err := flowEchoProxySocket()
	if err != nil {
		return &FlowSandboxError{Platform: "darwin", Step: "model proxy listener", Err: ErrFlowSandboxUnsupported}
	}
	defer closeProxy()
	self, err := os.Executable()
	if err != nil {
		return &FlowSandboxError{Platform: "darwin", Step: "probe binary", Err: ErrFlowSandboxUnsupported}
	}
	cfg := flowLauncherConfig{Platform: "darwin", Kind: "call", ProjectRoot: p.projectRoot, ContentRoot: p.contentRoot, RuntimeRoot: p.runtimeRoot, CallRoot: p.callRoot, HomeRoot: p.homeRoot, TmpRoot: p.tmpRoot, ControlRoot: p.controlRoot, AgentPath: self, RelayHost: "127.0.0.1", RelayPort: allowed.Addr().(*net.TCPAddr).Port, ProxyRoot: proxyRoot, ProxySocketPath: proxySocket, Probe: true, AllowedAddress: allowed.Addr().String(), DeniedAddresses: []string{denied.Addr().String(), "192.0.2.1:80"}}
	cfg.Profile, err = darwinFlowProfile(cfg)
	if err != nil {
		return &FlowSandboxError{Platform: "darwin", Step: "profile", Err: ErrFlowSandboxUnsupported}
	}
	probeArg, err := encodeFlowLauncherConfig(cfg)
	if err != nil {
		return &FlowSandboxError{Platform: "darwin", Step: "probe encoding", Err: ErrFlowSandboxUnsupported}
	}
	out, err := s.runner.Run(ctx, sandboxExec, []string{"-p", cfg.Profile, self, flowSandboxProbeArg, probeArg}, nil)
	if err != nil {
		return &FlowSandboxError{Platform: "darwin", Step: "deny-default functionality/filesystem/network probe", Err: fmt.Errorf("%w: seatbelt probe exited: %v; output=%q", ErrFlowSandboxUnsupported, err, strings.TrimSpace(string(out)))}
	}
	if !strings.HasSuffix(strings.TrimSpace(string(out)), flowProbeOK) {
		return &FlowSandboxError{Platform: "darwin", Step: "deny-default functionality/filesystem/network probe", Err: fmt.Errorf("%w: seatbelt probe output=%q", ErrFlowSandboxUnsupported, strings.TrimSpace(string(out)))}
	}
	return nil
}

func flowRandomSuffix() (string, error) {
	data := make([]byte, 4)
	f, err := os.Open("/dev/urandom")
	if err != nil {
		return "", err
	}
	defer f.Close()
	if _, err := io.ReadFull(f, data); err != nil {
		return "", err
	}
	return fmt.Sprintf("%x", data), nil
}

func makeFlowProbeTree(root string) (flowLaunchPaths, error) {
	var p flowLaunchPaths
	p.projectRoot = filepath.Join(root, "project")
	p.contentRoot = filepath.Join(p.projectRoot, "content")
	p.runtimeRoot = filepath.Join(p.projectRoot, "runtime", "flows")
	p.callRoot = filepath.Join(p.runtimeRoot, "preflight", "call")
	p.homeRoot = filepath.Join(p.callRoot, "home")
	p.tmpRoot = filepath.Join(p.callRoot, "tmp")
	p.controlRoot = filepath.Join(p.projectRoot, ".control")
	for _, dir := range []string{p.contentRoot, p.runtimeRoot, p.callRoot, p.homeRoot, p.tmpRoot, p.controlRoot, filepath.Join(root, "tako-flow-other-project")} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			return p, err
		}
	}
	for path, data := range map[string]string{
		filepath.Join(p.runtimeRoot, "probe-readable"):           "runtime-readable",
		filepath.Join(root, "tako-flow-other-project", "secret"): "secret",
	} {
		if err := os.WriteFile(path, []byte(data), 0600); err != nil {
			return p, err
		}
	}
	return p, nil
}

func flowEchoServer(listener net.Listener) {
	for {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		go func() {
			defer conn.Close()
			_, _ = io.Copy(conn, conn)
		}()
	}
}

// flowEchoProxySocket starts a Unix-socket echo server for sandbox preflight.
// It mirrors the production alias layout: a short private directory whose
// socket path is short enough for the child to dial.
func flowEchoProxySocket() (root string, socket string, close func() error, err error) {
	created, err := os.MkdirTemp("", "tako-flow-proxy-")
	if err != nil {
		return "", "", nil, err
	}
	// 内层清理不得与具名返回变量同名：闭包捕获变量本身，同名会变成自引用递归。
	remove := func() error { return os.RemoveAll(created) }
	// seatbelt matches grants against resolved vnode paths; /var and /tmp are
	// symlinks on macOS, so canonicalize before granting.
	if root, err = filepath.EvalSymlinks(created); err != nil {
		return "", "", remove, err
	}
	socket = filepath.Join(root, "model.sock")
	listener, listenErr := net.Listen("unix", socket)
	if listenErr != nil {
		return "", "", remove, listenErr
	}
	if chmodErr := os.Chmod(socket, 0o600); chmodErr != nil {
		listener.Close()
		return "", "", remove, chmodErr
	}
	go flowEchoServer(listener)
	return root, socket, func() error {
		return errors.Join(listener.Close(), remove())
	}, nil
}

func flowPathWithin(root, path string) bool {
	rel, err := filepath.Rel(root, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}
