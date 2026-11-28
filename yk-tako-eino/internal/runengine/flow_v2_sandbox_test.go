package runengine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestFlowLinuxBwrapArgsFailClosedMountBoundaries(t *testing.T) {
	cfg := flowLauncherConfig{
		Platform: "linux", Kind: "call", ProjectRoot: "/srv/project",
		ContentRoot: "/srv/project/content", RuntimeRoot: "/srv/project/runtime/flows",
		CallRoot: "/srv/project/runtime/flows/e/c", HomeRoot: "/srv/project/runtime/flows/e/c/home",
		TmpRoot: "/srv/project/runtime/flows/e/c/tmp", ControlRoot: "/srv/project/.control",
		AgentPath: "/opt/tako/agent", ToolRoots: []string{"/opt/tenant-tools"},
	}
	args := linuxBwrapArgs(cfg)
	joined := strings.Join(args, "\n")
	for _, forbidden := range []string{"--unshare-net", "/srv/project/.control", "/srv/project/.env", "/var/run/docker.sock"} {
		if strings.Contains(joined, forbidden) {
			t.Fatalf("Linux launch contains forbidden argument/path %q: %q", forbidden, args)
		}
	}
	for _, required := range []string{
		"--unshare-mnt", "--unshare-pid", "--ro-bind\n/srv/project/runtime/flows\n/srv/project/runtime/flows",
		"--bind\n/srv/project/runtime/flows/e/c\n/srv/project/runtime/flows/e/c",
		"--bind\n/srv/project/content\n/srv/project/content", "--ro-bind\n/opt/tenant-tools\n/opt/tenant-tools",
	} {
		if !strings.Contains(joined, required) {
			t.Fatalf("Linux launch lacks %q: %q", required, args)
		}
	}

	cfg.Kind = "host"
	cfg.CallRoot = "/srv/project/runtime/flows/e/host"
	cfg.HomeRoot = "/srv/project/runtime/flows/e/host/home"
	cfg.TmpRoot = "/srv/project/runtime/flows/e/host/tmp"
	cfg.ProxyRoot = "/tmp/tako-flow-proxy-501/abcdef0123456789"
	cfg.ProxySocketPath = cfg.ProxyRoot + "/model.sock"
	hostArgs := strings.Join(linuxBwrapArgs(cfg), "\n")
	if strings.Contains(hostArgs, "--bind-file") || strings.Contains(hostArgs, "/srv/project/runtime/flows/e/final.json") {
		t.Fatalf("Host launch exposes the Driver-owned final file: %q", hostArgs)
	}
	if !strings.Contains(hostArgs, "--bind\n"+cfg.TmpRoot+"\n"+cfg.TmpRoot) {
		t.Fatalf("Host launch lacks its private result staging directory: %q", hostArgs)
	}
	if strings.Contains(hostArgs, "--bind\n"+cfg.CallRoot+"\n"+cfg.CallRoot) {
		t.Fatalf("Host writable root exposes the whole call directory: %q", hostArgs)
	}
	if strings.Contains(hostArgs, cfg.ProxyRoot) {
		t.Fatalf("Host launch must not expose the model proxy: %q", hostArgs)
	}

	cfg.Kind = "call"
	callArgs := strings.Join(linuxBwrapArgs(cfg), "\n")
	if !strings.Contains(callArgs, "--ro-bind\n"+cfg.ProxyRoot+"\n"+cfg.ProxyRoot) {
		t.Fatalf("call launch lacks the read-only model proxy alias bind: %q", callArgs)
	}
}

func TestFlowDarwinProfileDenyDefaultAndSingleRelay(t *testing.T) {
	cfg := flowLauncherConfig{
		Platform: "darwin", Kind: "call", ContentRoot: "/tmp/project/content",
		RuntimeRoot: "/tmp/project/runtime/flows", CallRoot: "/tmp/project/runtime/flows/e/c",
		HomeRoot: "/tmp/project/runtime/flows/e/c/home", TmpRoot: "/tmp/project/runtime/flows/e/c/tmp",
		ControlRoot: "/tmp/project/.control", AgentPath: "/opt/tako/agent", RelayPort: 43210,
	}
	profile, err := darwinFlowProfile(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(profile, "(deny default)") {
		t.Fatalf("profile is not deny-default: %s", profile)
	}
	if !strings.Contains(profile, `(allow file-read* (literal "/"))`) {
		t.Fatalf("profile lacks seatbelt root traversal permission: %s", profile)
	}
	if strings.Count(profile, "network-outbound") != 1 || !strings.Contains(profile, `localhost:43210`) {
		t.Fatalf("call profile must allow exactly one relay: %s", profile)
	}
	for _, forbidden := range []string{"(allow default)", "(allow network*)", cfg.ControlRoot, "/tmp/project/.env"} {
		if strings.Contains(profile, forbidden) {
			t.Fatalf("profile contains forbidden capability/path %q: %s", forbidden, profile)
		}
	}
	cfg.Kind = "host"
	cfg.CallRoot = "/tmp/project/runtime/flows/e/host"
	cfg.HomeRoot = "/tmp/project/runtime/flows/e/host/home"
	cfg.TmpRoot = "/tmp/project/runtime/flows/e/host/tmp"
	hostProfile, err := darwinFlowProfile(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(hostProfile, "network-outbound") {
		t.Fatalf("Host profile must deny all networking: %s", hostProfile)
	}
	if !strings.Contains(hostProfile, `(allow file-write* (subpath "`+canonicalSeatbeltPath(cfg.TmpRoot)+`"))`) {
		t.Fatalf("Host profile lacks its private result staging directory: %s", hostProfile)
	}
	if strings.Contains(hostProfile, canonicalSeatbeltPath("/tmp/project/runtime/flows/e/final.json")) {
		t.Fatalf("Host profile exposes the Driver-owned final file: %s", hostProfile)
	}
	if strings.Contains(hostProfile, `(allow file-write* (subpath "`+cfg.CallRoot+`"))`) {
		t.Fatalf("Host profile makes the whole call writable: %s", hostProfile)
	}

	cfg.Kind = "call"
	cfg.ProxyRoot = "/private/tmp/tako-flow-proxy-501/abcdef0123456789"
	cfg.ProxySocketPath = cfg.ProxyRoot + "/model.sock"
	callProfile, err := darwinFlowProfile(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(callProfile, `(allow file-read* (subpath "`+cfg.ProxyRoot+`"))`) {
		t.Fatalf("call profile lacks the model proxy alias read grant: %s", callProfile)
	}
	if !strings.Contains(callProfile, `(allow network-outbound (remote unix-socket (literal "`+cfg.ProxySocketPath+`")))`) {
		t.Fatalf("call profile lacks the model proxy socket connect grant: %s", callProfile)
	}
	if strings.Count(callProfile, "network-outbound") != 2 {
		t.Fatalf("call profile must allow exactly the relay and the model socket: %s", callProfile)
	}
}

func TestFlowLaunchBuildersRequireIsolation(t *testing.T) {
	root := newFlowSandboxTree(t)
	s := &flowSandbox{platform: "linux", executables: map[string]string{"bwrap": "/usr/bin/bwrap", "nsenter": "/usr/bin/nsenter"}}
	_, err := s.BuildCallLaunch(context.Background(), FlowCallLaunchSpec{
		ProjectRoot: root, ContentRoot: filepath.Join(root, "content"), RuntimeRoot: filepath.Join(root, "runtime", "flows"),
		CallRoot: filepath.Join(root, "runtime", "flows", "e", "c"), HomeRoot: filepath.Join(root, "runtime", "flows", "e", "c", "home"),
		TmpRoot: filepath.Join(root, "runtime", "flows", "e", "c", "tmp"), ControlRoot: filepath.Join(root, ".control"),
		AgentPath: os.Args[0], RelayHost: "127.0.0.1", RelayPort: 12345,
	})
	if err == nil || !strings.Contains(err.Error(), "host networking is not a fallback") {
		t.Fatalf("missing Linux netns must fail closed, got %v", err)
	}

	_, err = s.BuildCallLaunch(context.Background(), FlowCallLaunchSpec{
		ProjectRoot: root, ContentRoot: filepath.Join(root, "content"), RuntimeRoot: filepath.Join(root, "runtime", "flows"),
		CallRoot: filepath.Join(root, "runtime", "flows", "e", "c"), HomeRoot: filepath.Join(root, "runtime", "flows", "e", "c", "home"),
		TmpRoot: filepath.Join(root, "runtime", "flows", "e", "c", "tmp"), ControlRoot: filepath.Join(root, ".control"),
		AgentPath: os.Args[0], RelayHost: "127.0.0.1", RelayPort: 12345, NetworkNamespace: "tfn12345678",
	})
	if err == nil || !strings.Contains(err.Error(), "cgroup") {
		t.Fatalf("missing Linux cgroup must fail closed, got %v", err)
	}
}

func TestFlowDarwinProcessHandshakeExecutesSandboxedHost(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("macOS seatbelt process handshake")
	}
	root := newFlowSandboxTree(t)
	s := &flowSandbox{platform: "darwin", executables: map[string]string{"sandbox-exec": "/usr/bin/sandbox-exec"}}
	finalPath := filepath.Join(root, "runtime", "flows", "e", "final.json")
	launch, err := s.BuildHostLaunch(context.Background(), FlowHostLaunchSpec{
		ProjectRoot: root, ContentRoot: filepath.Join(root, "content"), RuntimeRoot: filepath.Join(root, "runtime", "flows"),
		HostRoot: filepath.Join(root, "runtime", "flows", "e", "host"), HomeRoot: filepath.Join(root, "runtime", "flows", "e", "host", "home"),
		TmpRoot: filepath.Join(root, "runtime", "flows", "e", "host", "tmp"), ControlRoot: filepath.Join(root, ".control"),
		HostBinary: "/usr/bin/true", FinalPath: finalPath,
	})
	if err != nil {
		t.Fatal(err)
	}
	wire, err := json.Marshal(flowLaunchWire{Path: launch.Path, Args: launch.Args, Env: launch.Env, Dir: launch.Dir, Kind: launch.Kind})
	if err != nil {
		t.Fatal(err)
	}
	configR, configW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer configR.Close()
	defer configW.Close()
	if _, err := configW.Write(append(wire, '\n')); err != nil {
		t.Fatal(err)
	}
	if err := configW.Close(); err != nil {
		t.Fatal(err)
	}
	identityR, identityW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer identityR.Close()
	defer identityW.Close()
	ticketR, ticketW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer ticketR.Close()
	if err := ticketW.Close(); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(os.Args[0], flowProcessHandshakeArg)
	cmd.Dir = launch.Dir
	cmd.Env = append(append([]string(nil), launch.Env...), "TAKO_INTERNAL_MODE="+flowProcessHandshakeMode)
	cmd.SysProcAttr = launch.SysProcAttr
	cmd.ExtraFiles = []*os.File{configR, identityW, ticketR}
	var output bytes.Buffer
	cmd.Stdout, cmd.Stderr = &output, &output
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	_ = configR.Close()
	_ = identityW.Close()
	_ = ticketR.Close()
	err = cmd.Wait()
	if err != nil {
		t.Fatalf("execute process-handshake sandbox launch: %v; output=%q", err, output.Bytes())
	}
	identity, err := io.ReadAll(identityR)
	if err != nil || len(identity) == 0 {
		t.Fatalf("missing wrapper identity: %q, %v", identity, err)
	}
}

func TestFlowDarwinBuildHostHasSessionAndNoNetwork(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("macOS seatbelt launcher")
	}
	root := newFlowSandboxTree(t)
	s := &flowSandbox{platform: "darwin", executables: map[string]string{"sandbox-exec": "/usr/bin/sandbox-exec"}}
	finalPath := filepath.Join(root, "runtime", "flows", "e", "final.json")
	launch, err := s.BuildHostLaunch(context.Background(), FlowHostLaunchSpec{
		ProjectRoot: root, ContentRoot: filepath.Join(root, "content"), RuntimeRoot: filepath.Join(root, "runtime", "flows"),
		HostRoot: filepath.Join(root, "runtime", "flows", "e", "host"), HomeRoot: filepath.Join(root, "runtime", "flows", "e", "host", "home"),
		TmpRoot: filepath.Join(root, "runtime", "flows", "e", "host", "tmp"), ControlRoot: filepath.Join(root, ".control"),
		HostBinary: "/usr/bin/true", FinalPath: finalPath,
	})
	if err != nil {
		t.Fatal(err)
	}
	if launch.SysProcAttr == nil || !launch.SysProcAttr.Setsid {
		t.Fatal("macOS launcher must request a new session/PGID")
	}
	if _, err := os.Stat(finalPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("Host launcher created the Driver-owned final file: %v", err)
	}
	cfg, err := decodeFlowLauncherConfig(launch.Args[1])
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(cfg.Profile, "network-outbound") || !strings.Contains(cfg.Profile, "(deny default)") {
		t.Fatalf("unsafe Host profile: %s", cfg.Profile)
	}
	cmd := exec.Command(launch.Path, launch.Args...)
	cmd.Dir = launch.Dir
	cmd.Env = launch.Env
	cmd.SysProcAttr = launch.SysProcAttr
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("execute sandboxed Host launch: %v; output=%q; profileBytes=%d", err, output, len(cfg.Profile))
	}
}

func TestFlowSandboxPreflightLinuxFakeRunnerAndCleanup(t *testing.T) {
	for _, failNft := range []bool{false, true} {
		t.Run(map[bool]string{false: "success", true: "nft_failure"}[failNft], func(t *testing.T) {
			root := t.TempDir()
			cgroupRoot := filepath.Join(root, "cgroup")
			if err := os.MkdirAll(cgroupRoot, 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(cgroupRoot, "cgroup.controllers"), []byte("memory pids cpu"), 0600); err != nil {
				t.Fatal(err)
			}
			runner := &fakeFlowRunner{failContains: map[bool]string{true: "nft", false: ""}[failNft]}
			s := &flowSandbox{platform: "linux", runner: runner, cgroupRoot: cgroupRoot, executables: map[string]string{
				"bwrap": "/fake/bwrap", "nsenter": "/fake/nsenter", "ip": "/fake/ip", "nft": "/fake/nft",
			}, listenTCP: func(network, _ string) (net.Listener, error) {
				return net.Listen(network, "127.0.0.1:0")
			}}
			err := s.Preflight(context.Background())
			if failNft {
				if !errors.Is(err, ErrFlowSandboxUnavailable) {
					t.Fatalf("nft failure must reject Flow startup, got %v", err)
				}
			} else if err != nil {
				t.Fatal(err)
			}
			joined := strings.Join(runner.commands, "\n")
			for _, required := range []string{"netns add", "link add", "policy drop", "link delete", "netns delete"} {
				if !strings.Contains(joined, required) {
					t.Fatalf("preflight did not exercise/clean %q: %s", required, joined)
				}
			}
			if strings.Contains(joined, "--unshare-net") {
				t.Fatalf("preflight must join the prepared netns, not create another: %s", joined)
			}
			if !failNft {
				if !strings.Contains(joined, flowSandboxLaunchArg) {
					t.Fatalf("preflight did not exercise the real launcher: %s", joined)
				}
				if len(runner.launchConfig) != 1 || runner.launchConfig[0].NetworkNamespace == "" || runner.launchConfig[0].CgroupPath == "" {
					t.Fatalf("real launcher probe must include netns and cgroup: %+v", runner.launchConfig)
				}
			}
			entries, readErr := os.ReadDir(cgroupRoot)
			if readErr != nil || len(entries) != 1 || entries[0].Name() != "cgroup.controllers" {
				t.Fatalf("preflight cgroup leaked: entries=%v err=%v", entries, readErr)
			}
		})
	}
}

func TestFlowSandboxPreflightDarwinFakeFailureIsUnsupported(t *testing.T) {
	runner := &fakeFlowRunner{failContains: "sandbox-exec"}
	s := &flowSandbox{platform: "darwin", runner: runner, executables: map[string]string{"sandbox-exec": "/fake/sandbox-exec"}}
	err := s.Preflight(context.Background())
	if !errors.Is(err, ErrFlowSandboxUnsupported) {
		t.Fatalf("failed deny-default probe must return unsupported, got %v", err)
	}
	if len(runner.commands) != 1 || !strings.Contains(runner.commands[0], "/fake/sandbox-exec") {
		t.Fatalf("failed seatbelt probe must not fall back to another launcher: %v", runner.commands)
	}
}

func TestFlowDarwinPreflightRealProbeDialsModelProxySocket(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("real macOS seatbelt preflight probe")
	}
	s := &flowSandbox{platform: "darwin", executables: map[string]string{"sandbox-exec": "/usr/bin/sandbox-exec"}}
	if err := s.Preflight(context.Background()); err != nil {
		t.Fatalf("sandboxed preflight with model proxy socket failed: %v", err)
	}
}

func TestFlowSandboxUnsupportedPlatform(t *testing.T) {
	s := &flowSandbox{platform: "windows"}
	if err := s.Preflight(context.Background()); !errors.Is(err, ErrFlowSandboxUnsupported) {
		t.Fatalf("unsupported platform error = %v", err)
	}
}

func TestFlowLauncherRejectsUnsafeDarwinHostProfile(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("launcher platform dispatch is exercised on macOS")
	}
	cfg := flowLauncherConfig{Platform: "darwin", Kind: "host", AgentPath: "/bin/echo", Profile: "(version 1)(deny default)(allow network-outbound)"}
	if err := runFlowSandboxLauncher(cfg); err == nil || !strings.Contains(err.Error(), "deny all networking") {
		t.Fatalf("unsafe Host profile accepted: %v", err)
	}
}

func TestFlowSandboxEnvironmentAndPathValidation(t *testing.T) {
	for _, env := range []string{"LD_PRELOAD=/tmp/x.so", "DYLD_INSERT_LIBRARIES=/tmp/x.dylib", "OPENAI_API_KEY=secret", "HOME=/host/home", "TMPDIR=/host/tmp"} {
		if err := validateFlowEnvironment([]string{env}); err == nil {
			t.Fatalf("unsafe environment accepted: %s", env)
		}
	}
	root := newFlowSandboxTree(t)
	outside := t.TempDir()
	link := filepath.Join(root, "escape")
	if err := os.Symlink(outside, link); err != nil {
		t.Fatal(err)
	}
	if _, err := canonicalFlowLaunchPaths(root, link, filepath.Join(root, "runtime", "flows"), filepath.Join(root, "runtime", "flows", "e", "c"), filepath.Join(root, "runtime", "flows", "e", "c", "home"), filepath.Join(root, "runtime", "flows", "e", "c", "tmp"), filepath.Join(root, ".control")); err == nil {
		t.Fatal("symlinked content outside project was accepted")
	}
}

func TestFlowPIDListed(t *testing.T) {
	if !flowPIDListed("12\n34\n56\n", 34) || flowPIDListed("12\n134\n", 34) {
		t.Fatal("cgroup membership must match a complete PID line")
	}
}

func newFlowSandboxTree(t *testing.T) string {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{"content", "runtime/flows/e/c/home", "runtime/flows/e/c/tmp", "runtime/flows/e/host/home", "runtime/flows/e/host/tmp", ".control"} {
		if err := os.MkdirAll(filepath.Join(root, filepath.FromSlash(dir)), 0700); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

type fakeFlowRunner struct {
	commands     []string
	launchConfig []flowLauncherConfig
	failContains string
}

func (r *fakeFlowRunner) Run(_ context.Context, path string, args []string, stdin io.Reader) ([]byte, error) {
	command := path + " " + strings.Join(args, " ")
	if stdin != nil {
		data, _ := io.ReadAll(stdin)
		command += " stdin=" + string(data)
	}
	r.commands = append(r.commands, command)
	if len(args) == 2 && args[0] == flowSandboxLaunchArg {
		if cfg, err := decodeFlowLauncherConfig(args[1]); err == nil {
			r.launchConfig = append(r.launchConfig, cfg)
		}
	}
	if r.failContains != "" && strings.Contains(command, r.failContains) {
		return []byte("injected isolation failure"), errors.New("injected isolation failure")
	}
	if strings.Contains(command, flowSandboxLaunchArg) || strings.Contains(command, flowSandboxProbeArg) {
		return []byte(flowProbeOK + "\n"), nil
	}
	return nil, nil
}

func TestFlowSandboxProbeRequiresExplicitPrivateAcceptance(t *testing.T) {
	t.Setenv("TAKO_FLOW_ACCEPTANCE", "")
	t.Setenv(flowAcceptanceControlEnv, "")
	secret, err := flowSandboxProbeTicketSecret()
	if err != nil || secret != "" {
		t.Fatalf("production probe must be disabled: secret=%q err=%v", secret, err)
	}
	control := t.TempDir()
	if err := os.Chmod(control, 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TAKO_FLOW_ACCEPTANCE", "1")
	t.Setenv(flowAcceptanceControlEnv, control)
	secret, err = flowSandboxProbeTicketSecret()
	if err != nil || len(secret) != 64 {
		t.Fatalf("acceptance probe secret: len=%d err=%v", len(secret), err)
	}
	if err := publishFlowSandboxProbeKey("fc_probe_test", secret); err != nil {
		t.Fatal(err)
	}
	keyPath := filepath.Join(control, "probe-fc_probe_test.key")
	raw, err := os.ReadFile(keyPath)
	if err != nil || string(raw) != secret+"\n" {
		t.Fatalf("probe key contents mismatch: err=%v", err)
	}
	info, err := os.Stat(keyPath)
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("probe key must be private: mode=%v err=%v", info.Mode().Perm(), err)
	}
	if err := os.Chmod(control, 0755); err != nil {
		t.Fatal(err)
	}
	if _, err := flowSandboxProbeTicketSecret(); err == nil {
		t.Fatal("non-private acceptance control must fail closed")
	}
}

func TestFlowSandboxProbeSignatureBindsEvidence(t *testing.T) {
	secret := strings.Repeat("a1", 32)
	payload := []byte(`{"completed":true,"peerPid":123}`)
	signature := flowSandboxProbeSignature(secret, payload)
	got, err := flowSandboxProbeKey(secret, payload)
	if err != nil || got != signature || len(signature) != 64 {
		t.Fatalf("signature mismatch: got=%q err=%v", got, err)
	}
	other, err := flowSandboxProbeKey(secret, []byte(`{"completed":false,"peerPid":123}`))
	if err != nil || other == signature {
		t.Fatalf("signature did not bind evidence: got=%q err=%v", other, err)
	}
	if _, err := flowSandboxProbeKey("short", payload); err == nil {
		t.Fatal("invalid probe secret must fail")
	}
}
