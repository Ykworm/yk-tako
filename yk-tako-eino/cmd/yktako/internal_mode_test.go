package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"yk-tako-eino/internal/runengine"
)

const validDriverStartup = `{"schemaVersion":1,"flowId":"fl_test","executionId":"fe_test","attemptId":"fe_test","binaryBuildId":"build_test"}`

func TestDecodeFlowDriverStartupStrict(t *testing.T) {
	tests := []struct {
		name  string
		input string
	}{
		{"empty", ``},
		{"array", `[]`},
		{"missing flow", `{"schemaVersion":1,"executionId":"fe","attemptId":"fe","binaryBuildId":"b"}`},
		{"missing execution", `{"schemaVersion":1,"flowId":"fl","attemptId":"fe","binaryBuildId":"b"}`},
		{"missing attempt", `{"schemaVersion":1,"flowId":"fl","executionId":"fe","binaryBuildId":"b"}`},
		{"missing build", `{"schemaVersion":1,"flowId":"fl","executionId":"fe","attemptId":"fe"}`},
		{"missing version", `{"flowId":"fl","executionId":"fe","attemptId":"fe","binaryBuildId":"b"}`},
		{"wrong version", `{"schemaVersion":2,"flowId":"fl","executionId":"fe","attemptId":"fe","binaryBuildId":"b"}`},
		{"fractional version", `{"schemaVersion":1.0,"flowId":"fl","executionId":"fe","attemptId":"fe","binaryBuildId":"b"}`},
		{"string version", `{"schemaVersion":"1","flowId":"fl","executionId":"fe","attemptId":"fe","binaryBuildId":"b"}`},
		{"null field", `{"schemaVersion":1,"flowId":null,"executionId":"fe","attemptId":"fe","binaryBuildId":"b"}`},
		{"blank field", `{"schemaVersion":1,"flowId":" ","executionId":"fe","attemptId":"fe","binaryBuildId":"b"}`},
		{"control character", `{"schemaVersion":1,"flowId":"fl\nx","executionId":"fe","attemptId":"fe","binaryBuildId":"b"}`},
		{"escaped NUL", `{"schemaVersion":1,"flowId":"fl\u0000x","executionId":"fe","attemptId":"fe","binaryBuildId":"b"}`},
		{"duplicate", `{"schemaVersion":1,"flowId":"fl","flowId":"fl2","executionId":"fe","attemptId":"fe","binaryBuildId":"b"}`},
		{"unknown", `{"schemaVersion":1,"flowId":"fl","executionId":"fe","attemptId":"fe","binaryBuildId":"b","modelKey":"secret"}`},
		{"trailing object", validDriverStartup + `{}`},
		{"trailing junk", validDriverStartup + `x`},
		{"attempt differs", `{"schemaVersion":1,"flowId":"fl","executionId":"fe","attemptId":"fe2","binaryBuildId":"b"}`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := decodeFlowDriverStartup(strings.NewReader(tc.input)); err == nil {
				t.Fatalf("expected rejection for %s", tc.input)
			}
		})
	}

	got, err := decodeFlowDriverStartup(strings.NewReader(" \n" + validDriverStartup + "\n\t"))
	if err != nil {
		t.Fatal(err)
	}
	want := flowDriverStartup{SchemaVersion: 1, FlowID: "fl_test", ExecutionID: "fe_test", AttemptID: "fe_test", BinaryBuildID: "build_test"}
	if got != want {
		t.Fatalf("startup = %#v, want %#v", got, want)
	}
}

func TestDecodeFlowDriverStartupBoundsAndUTF8(t *testing.T) {
	if _, err := decodeFlowDriverStartup(bytes.NewReader([]byte{0xff, 0xfe})); err == nil {
		t.Fatal("expected invalid UTF-8 rejection")
	}
	input := validDriverStartup + strings.Repeat(" ", maxFlowDriverStartup)
	if _, err := decodeFlowDriverStartup(strings.NewReader(input)); err == nil {
		t.Fatal("expected oversized startup rejection")
	}
}

func TestMinimalInternalEnvironment(t *testing.T) {
	source := map[string]string{
		"PATH": "/attacker", "LANG": "zh_CN", "LC_ALL": "zh_CN",
		"TAKO_INTERNAL_MODE": "wrong", "TAKO_BUILD_ID": "build",
		"TAKO_FLOW_ROLE_ADMIN_DSN": "postgres://role-admin/db",
		"TAKO_FLOW_WORKSPACE_ROOT": "/workspace", "TAKO_FLOW_CALL_ID": "fc_1",
		"TAKO_FLOW_RELAY_PORT": "1234", "TAKO_MODEL": "provider/model",
		"OPENAI_API_KEY": "secret", "TAKO_PG_DSN": "postgres://ordinary",
		"REDIS_URL": "redis://ordinary", "HOME": "/home/ordinary", "TMPDIR": "/tmp/ordinary",
	}
	tests := []struct {
		mode string
		want map[string]string
	}{
		{flowHostMode, map[string]string{"PATH": "/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin", "LANG": "C.UTF-8", "LC_ALL": "C.UTF-8", "TAKO_INTERNAL_MODE": flowHostMode}},
		{flowDriverMode, map[string]string{"PATH": "/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin", "LANG": "C.UTF-8", "LC_ALL": "C.UTF-8", "TAKO_INTERNAL_MODE": flowDriverMode, "TAKO_BUILD_ID": "build", "TAKO_FLOW_ROLE_ADMIN_DSN": "postgres://role-admin/db", "TAKO_FLOW_WORKSPACE_ROOT": "/workspace", "TAKO_MODEL": "provider/model", "TAKO_PG_DSN": "postgres://ordinary"}},
		{flowAgentMode, map[string]string{"PATH": "/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin", "LANG": "C.UTF-8", "LC_ALL": "C.UTF-8", "TAKO_INTERNAL_MODE": flowAgentMode, "HOME": "/home/ordinary", "TMPDIR": "/tmp/ordinary", "TAKO_FLOW_CALL_ID": "fc_1", "TAKO_FLOW_RELAY_PORT": "1234", "TAKO_FLOW_WORKSPACE_ROOT": "/workspace"}},
	}
	for _, tc := range tests {
		t.Run(tc.mode, func(t *testing.T) {
			got, err := minimalInternalEnvironment(tc.mode, source)
			if err != nil {
				t.Fatal(err)
			}
			if len(got) != len(tc.want) {
				t.Fatalf("environment = %#v, want %#v", got, tc.want)
			}
			for key, value := range tc.want {
				if got[key] != value {
					t.Fatalf("%s = %q, want %q", key, got[key], value)
				}
			}
		})
	}
	if _, err := minimalInternalEnvironment("unknown", source); err == nil {
		t.Fatal("expected unknown mode rejection")
	}
	bad := map[string]string{"TAKO_FLOW_WORKSPACE_ROOT": "/workspace\nINJECT=1"}
	if _, err := minimalInternalEnvironment(flowDriverMode, bad); err == nil {
		t.Fatal("expected newline rejection")
	}
}

func TestRunInternalModeValidationPrecedesEnvironmentApply(t *testing.T) {
	applied := false
	ran := false
	apply := func(map[string]string) error { applied = true; return nil }
	driver := func(context.Context, flowDriverStartup) error { ran = true; return nil }
	agent := func(context.Context) error { ran = true; return nil }

	handled, err := runInternalMode("unknown", strings.NewReader(validDriverStartup), io.Discard, io.Discard, nil, apply, driver, agent)
	if !handled || err == nil || applied || ran {
		t.Fatalf("unknown mode: handled=%v err=%v applied=%v ran=%v", handled, err, applied, ran)
	}
	handled, err = runInternalMode(flowDriverMode, strings.NewReader(`{}`), io.Discard, io.Discard, nil, apply, driver, agent)
	if !handled || err == nil || applied || ran {
		t.Fatalf("bad startup: handled=%v err=%v applied=%v ran=%v", handled, err, applied, ran)
	}

	var captured map[string]string
	var startup flowDriverStartup
	handled, err = runInternalMode(flowDriverMode, strings.NewReader(validDriverStartup), io.Discard, io.Discard,
		map[string]string{"TAKO_FLOW_ROLE_ADMIN_DSN": "postgres://role-admin/db", "OPENAI_API_KEY": "secret"},
		func(env map[string]string) error { captured = env; return nil },
		func(_ context.Context, got flowDriverStartup) error { startup = got; ran = true; return nil }, agent)
	if !handled || err != nil || !ran || startup.ExecutionID != "fe_test" {
		t.Fatalf("driver dispatch: handled=%v err=%v ran=%v startup=%#v", handled, err, ran, startup)
	}
	if _, exists := captured["OPENAI_API_KEY"]; exists {
		t.Fatal("ordinary model key leaked into Driver environment")
	}
}

func TestRunInternalModeHostExecutesStarlarkWithoutOrdinaryEnvironment(t *testing.T) {
	project := t.TempDir()
	executionRoot := filepath.Join(project, "runtime", "flows", "fl_host", "fe_host")
	if err := os.MkdirAll(executionRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	frame, err := json.Marshal(map[string]any{
		"v": 1, "op": "execute", "flowId": "fl_host", "executionId": "fe_host", "attemptId": "fe_host",
		"script": `result = {"ok": True}`, "args": map[string]any{}, "maxConcurrentCalls": 1,
		"allowAgents": []string{}, "projectRoot": project,
	})
	if err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	handled, err := runInternalMode(flowHostMode, bytes.NewReader(append(frame, '\n')), &stdout, &stderr,
		map[string]string{"TAKO_MODEL": "must-not-load", "OPENAI_API_KEY": "secret"},
		func(env map[string]string) error {
			if _, exists := env["TAKO_MODEL"]; exists {
				t.Fatal("ordinary model configuration leaked into Host")
			}
			return nil
		}, nil, nil)
	if !handled || err != nil {
		t.Fatalf("host dispatch: handled=%v err=%v stderr=%s", handled, err, stderr.String())
	}
	if !strings.Contains(stdout.String(), `"op":"ready"`) || !strings.Contains(stdout.String(), `"status":"succeeded"`) {
		t.Fatalf("unexpected Host frames: %s", stdout.String())
	}
	// 现行设计（doc/92）：Host 只写 staging（<executionRoot>/host/tmp/final.json），
	// final.json 由 Driver 校验后发布——本测试不起 Driver，断言 staging 内容。
	final, err := os.ReadFile(filepath.Join(executionRoot, "host", "tmp", "final.json"))
	if err != nil {
		t.Fatal(err)
	}
	if string(final) != `{"ok":true}` {
		t.Fatalf("final result = %s", final)
	}
}

func TestInternalEnvironmentMap(t *testing.T) {
	got := internalEnvironmentMap([]string{"A=1", "B=x=y", "BROKEN", "=empty"})
	if got["A"] != "1" || got["B"] != "x=y" || len(got) != 2 {
		t.Fatalf("environment map = %#v", got)
	}
}

func TestCurrentFlowBuildID(t *testing.T) {
	t.Setenv("TAKO_BUILD_ID", "release-2026-11-26")
	got, err := currentFlowBuildID()
	if err != nil || got != "release-2026-11-26" {
		t.Fatalf("configured build id = %q, err=%v", got, err)
	}
	t.Setenv("TAKO_BUILD_ID", "")
	got, err = currentFlowBuildID()
	if err != nil || len(got) != 64 {
		t.Fatalf("executable build id = %q, err=%v", got, err)
	}
	t.Setenv("TAKO_BUILD_ID", "bad\nbuild")
	if _, err := currentFlowBuildID(); err == nil {
		t.Fatal("expected control-character build id rejection")
	}
}

func TestMainInternalModePrecedesDotEnvAndFlags(t *testing.T) {
	if os.Getenv("TAKO_TEST_INTERNAL_HELPER") == "1" {
		os.Args = append(os.Args, "-unknown-ordinary-flag")
		main()
		return
	}
	if os.Getenv("TAKO_TEST_MIGRATION_HELPER") == "1" {
		os.Args = append(os.Args, "-flow-migrate-v2", "-pg=")
		main()
		return
	}
	tests := []struct {
		name, mode, stdin, want string
	}{
		{"unknown", "not-a-mode", "", "unknown TAKO_INTERNAL_MODE"},
		{"driver bad JSON", flowDriverMode, `{}`, "startup fields"},
		{"driver missing production dependencies", flowDriverMode, validDriverStartup, "Flow Driver requires"},
		{"agent missing birth package", flowAgentMode, "", "missing birth environment"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cmd := exec.Command(os.Args[0], "-test.run=^TestMainInternalModePrecedesDotEnvAndFlags$")
			cmd.Env = append(os.Environ(), "TAKO_TEST_INTERNAL_HELPER=1", "TAKO_INTERNAL_MODE="+tc.mode, "TAKO_DEV_TEST_PASSWORD=must-not-load")
			cmd.Stdin = strings.NewReader(tc.stdin)
			output, err := cmd.CombinedOutput()
			if err == nil {
				t.Fatalf("expected nonzero exit, output=%s", output)
			}
			if !strings.Contains(string(output), tc.want) {
				t.Fatalf("output %q does not contain %q", output, tc.want)
			}
			if strings.Contains(string(output), "unknown-ordinary-flag") || strings.Contains(string(output), "must-not-load") {
				t.Fatalf("internal mode reached ordinary flag/env handling: %s", output)
			}
		})
	}
}

func TestFlowV2MigrationFlagRunsBeforeOrdinaryAssembly(t *testing.T) {
	cmd := exec.Command(os.Args[0], "-test.run=^TestMainInternalModePrecedesDotEnvAndFlags$")
	for _, entry := range os.Environ() {
		if !strings.HasPrefix(entry, "TAKO_INTERNAL_MODE=") {
			cmd.Env = append(cmd.Env, entry)
		}
	}
	cmd.Env = append(cmd.Env, "TAKO_TEST_MIGRATION_HELPER=1")
	cmd.Stdin = strings.NewReader("")
	output, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("expected missing -pg failure, output=%s", output)
	}
	if !strings.Contains(string(output), "Flow v2 migration requires -pg") {
		t.Fatalf("offline migration did not reach its PG-only entry: %s", output)
	}
	if strings.Contains(string(output), "model ") || strings.Contains(string(output), "redis ") {
		t.Fatalf("offline migration reached ordinary engine assembly: %s", output)
	}
}

func TestRunFlowDriverRejectsIncompleteProductionDependencies(t *testing.T) {
	startup, err := decodeFlowDriverStartup(strings.NewReader(validDriverStartup))
	if err != nil {
		t.Fatal(err)
	}
	if err := runFlowDriver(context.Background(), startup, flowDriverDependencies{}); err == nil {
		t.Fatal("expected incomplete dependency rejection")
	}
	for _, key := range []string{
		"TAKO_FLOW_CALL_ID", "TAKO_FLOW_EXECUTION_ID", "TAKO_FLOW_BOOTSTRAP_DSN",
		"TAKO_FLOW_WORKSPACE_ROOT", "TAKO_FLOW_CALL_ROOT", "TAKO_FLOW_PROXY_SOCKET",
		"TAKO_FLOW_AGENT_NAME", "TAKO_FLOW_CALL_TICKET",
	} {
		t.Setenv(key, "")
	}
	if err := runFlowAgent(context.Background()); err == nil || !strings.Contains(err.Error(), "missing birth environment") {
		t.Fatalf("expected missing birth package rejection, got %v", err)
	}
}

type testDriverStore struct {
	runengine.FlowDriverStore
	execution runengine.FlowDriverExecution
	err       error
}

func (s *testDriverStore) LoadExecution(context.Context, string) (runengine.FlowDriverExecution, error) {
	return s.execution, s.err
}

type testFlowModelResolver struct{}

func (*testFlowModelResolver) Resolve(context.Context, runengine.FlowDriverCall) (runengine.FlowModelRouteConfig, error) {
	return runengine.FlowModelRouteConfig{}, nil
}

func TestRunFlowDriverBindsStartupToPostgresClaim(t *testing.T) {
	startup, err := decodeFlowDriverStartup(strings.NewReader(validDriverStartup))
	if err != nil {
		t.Fatal(err)
	}
	deps := flowDriverDependencies{
		Store: &testDriverStore{execution: runengine.FlowDriverExecution{
			FlowID: "fl_other", AttemptID: startup.AttemptID, BinaryBuildID: startup.BinaryBuildID,
		}},
		Hosts: (*runengine.FlowProcessAdapter)(nil).HostRunner(), Processes: (*runengine.FlowProcessAdapter)(nil),
		Models:  &testFlowModelResolver{},
		Proxies: func(runengine.FlowModelRouteConfig) (runengine.FlowCallProxy, error) { return nil, nil },
	}
	if err := runFlowDriver(context.Background(), startup, deps); err == nil || !strings.Contains(err.Error(), "does not match") {
		t.Fatalf("expected claim identity mismatch, got %v", err)
	}
}

func TestFlowRuntimeOptionsValidation(t *testing.T) {
	valid := flowRuntimeOptions{MaxDrivers: 1, Heartbeat: 5 * time.Second, Lease: 30 * time.Second, DrainTimeout: 10 * time.Minute, StopGrace: 10 * time.Second, CallStorageBytes: 32 << 20, ExecutionStorageBytes: 256 << 20, WorkspaceRoot: "/workspace", NetNSPrefix: "10.253.0.0/16"}
	if err := valid.validate(); err != nil {
		t.Fatal(err)
	}
	for name, mutate := range map[string]func(*flowRuntimeOptions){
		"max drivers": func(o *flowRuntimeOptions) { o.MaxDrivers = 0 },
		"heartbeat":   func(o *flowRuntimeOptions) { o.Heartbeat = 0 },
		"lease":       func(o *flowRuntimeOptions) { o.Lease = 0 },
		"drain":       func(o *flowRuntimeOptions) { o.DrainTimeout = 0 },
		"grace":       func(o *flowRuntimeOptions) { o.StopGrace = 0 },
		"storage":     func(o *flowRuntimeOptions) { o.ExecutionStorageBytes = o.CallStorageBytes - 1 },
		"workspace":   func(o *flowRuntimeOptions) { o.WorkspaceRoot = "relative" },
	} {
		t.Run(name, func(t *testing.T) {
			got := valid
			mutate(&got)
			if err := got.validate(); err == nil {
				t.Fatal("expected validation error")
			}
		})
	}
}

func TestFlowV2MigrationRequiresPostgresDSN(t *testing.T) {
	if _, err := runFlowV2Migration(context.Background(), " ", false); err == nil {
		t.Fatal("expected missing DSN rejection")
	}
}

type testFlowRuntime struct{}

func (*testFlowRuntime) Ready() error                 { return nil }
func (*testFlowRuntime) Start(context.Context) func() { return func() {} }
func (*testFlowRuntime) Wake(string)                  {}

func TestAttachFlowRuntimeRejectsMissingInputs(t *testing.T) {
	if err := attachFlowRuntime(nil, nil); err == nil {
		t.Fatal("expected nil attachment rejection")
	}
	if err := attachFlowRuntime(&runengine.Server{}, nil); err == nil {
		t.Fatal("expected nil runtime rejection")
	}
}

func TestAttachFlowRuntime(t *testing.T) {
	server := &runengine.Server{}
	if err := attachFlowRuntime(server, &testFlowRuntime{}); err != nil {
		t.Fatalf("attach Flow runtime: %v", err)
	}
}
