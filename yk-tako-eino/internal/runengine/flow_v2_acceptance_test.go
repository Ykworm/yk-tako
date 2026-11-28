package runengine

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func clearFlowAcceptanceEnvironment(t *testing.T) {
	t.Helper()
	for _, key := range []string{
		"TAKO_FLOW_ACCEPTANCE", flowAcceptanceControlEnv, flowAcceptanceWindowEnv,
		flowAcceptanceTargetEnv, "TAKO_FLOW_CRASH_OWNER_PID", "TAKO_FLOW_CRASH_OWNER_START",
	} {
		t.Setenv(key, "")
	}
}

func TestFlowAcceptanceWindowInactiveWithoutConfiguration(t *testing.T) {
	clearFlowAcceptanceEnvironment(t)
	if err := pauseFlowAcceptanceWindow("root_ready", flowAcceptanceIdentity{Role: "driver"}); err != nil {
		t.Fatalf("unconfigured acceptance window must be inactive: %v", err)
	}
	if err := pauseFlowAgentAcceptanceWindow("post_model_spool", flowAcceptanceIdentity{Role: "agent"}); err != nil {
		t.Fatalf("unconfigured agent acceptance window must be inactive: %v", err)
	}
}

func TestFlowAcceptanceWindowInactiveWhenConfiguredButUnarmed(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("process acceptance hooks support Darwin and Linux")
	}
	clearFlowAcceptanceEnvironment(t)
	control := t.TempDir()
	if err := os.Chmod(control, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TAKO_FLOW_ACCEPTANCE", "1")
	t.Setenv(flowAcceptanceControlEnv, control)
	t.Setenv(flowAcceptanceWindowEnv, "root_ready")
	t.Setenv(flowAcceptanceTargetEnv, "driver")
	if err := pauseFlowAcceptanceWindow("root_ready", flowAcceptanceIdentity{Role: "driver"}); err != nil {
		t.Fatalf("configured window without an arm must be inactive: %v", err)
	}
}

func TestFlowAcceptanceWindowRequiresExplicitOptIn(t *testing.T) {
	clearFlowAcceptanceEnvironment(t)
	t.Setenv(flowAcceptanceWindowEnv, "root_ready")
	err := pauseFlowAcceptanceWindow("root_ready", flowAcceptanceIdentity{Role: "driver"})
	if err == nil || !strings.Contains(err.Error(), "TAKO_FLOW_ACCEPTANCE=1") {
		t.Fatalf("expected explicit opt-in failure, got %v", err)
	}
}

func TestFlowAcceptanceLauncherWaitsForExactRelease(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("process acceptance hooks support Darwin and Linux")
	}
	for _, release := range []bool{false, true} {
		name := "killed"
		if release {
			name = "released"
		}
		t.Run(name, func(t *testing.T) {
			clearFlowAcceptanceEnvironment(t)
			control := t.TempDir()
			if err := os.Chmod(control, 0o700); err != nil {
				t.Fatal(err)
			}
			child := exec.Command("sleep", "30")
			if err := child.Start(); err != nil {
				t.Fatal(err)
			}
			start, err := flowProcessStart(child.Process.Pid)
			if err != nil {
				_ = child.Process.Kill()
				_ = child.Wait()
				t.Fatal(err)
			}
			defer func() {
				_ = child.Process.Kill()
				_ = child.Wait()
			}()
			output := filepath.Join(control, "identity.json")
			arm := flowAcceptanceArm{Window: "launcher_before_release", Target: "launcher", FlowID: "fl_target", Output: output, Nonce: "0123456789abcdef0123456789abcdef"}
			encoded, err := json.Marshal(arm)
			if err != nil {
				t.Fatal(err)
			}
			armPath := filepath.Join(control, "armed.json")
			if err := os.WriteFile(armPath, encoded, 0o600); err != nil {
				t.Fatal(err)
			}
			t.Setenv("TAKO_FLOW_ACCEPTANCE", "1")
			t.Setenv(flowAcceptanceControlEnv, control)
			done := make(chan error, 1)
			go func() {
				done <- pauseFlowAcceptanceWindow("launcher_before_release", flowAcceptanceIdentity{
					Role: "launcher", FlowID: "", PID: child.Process.Pid, PGID: child.Process.Pid, ProcessStart: start,
				})
			}()
			waitForFile(t, output)
			var identity flowAcceptanceIdentity
			raw, err := os.ReadFile(output)
			if err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(raw, &identity); err != nil {
				t.Fatal(err)
			}
			if identity.PID != child.Process.Pid || identity.PID == os.Getpid() || identity.ProcessStart != start {
				t.Fatalf("launcher window published the wrong process: %#v", identity)
			}
			waitForFlowAcceptanceStopped(t, child.Process.Pid)
			if err := os.Remove(armPath); err != nil {
				t.Fatal(err)
			}
			select {
			case err := <-done:
				t.Fatalf("identity acknowledgement released the launcher before an exact outcome: %v", err)
			case <-time.After(150 * time.Millisecond):
			}
			if release {
				if err := syscall.Kill(child.Process.Pid, syscall.SIGCONT); err != nil {
					t.Fatal(err)
				}
				marker := []byte(`{"nonce":"` + arm.Nonce + `"}`)
				if err := os.WriteFile(filepath.Join(control, "release-"+arm.Nonce+".json"), marker, 0o600); err != nil {
					t.Fatal(err)
				}
			} else if err := child.Process.Kill(); err != nil {
				t.Fatal(err)
			}
			select {
			case err := <-done:
				if release && err != nil {
					t.Fatalf("released launcher did not continue: %v", err)
				}
				if !release && !errors.Is(err, errFlowAcceptanceProcessExited) {
					t.Fatalf("killed launcher did not report exact process exit: %v", err)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("launcher acceptance window did not observe the exact outcome")
			}
		})
	}
}

func TestFlowAcceptanceSelfProcessWaitsForExactRelease(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("process acceptance hooks support Darwin and Linux")
	}
	clearFlowAcceptanceEnvironment(t)
	control := t.TempDir()
	if err := os.Chmod(control, 0o700); err != nil {
		t.Fatal(err)
	}
	output := filepath.Join(control, "identity.json")
	nonce := "0123456789abcdef0123456789abcdef"
	arm := flowAcceptanceArm{Window: "root_ready", Target: "driver", FlowID: "fl_target", Output: output, Nonce: nonce}
	encoded, err := json.Marshal(arm)
	if err != nil {
		t.Fatal(err)
	}
	armPath := filepath.Join(control, "armed.json")
	if err := os.WriteFile(armPath, encoded, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TAKO_FLOW_ACCEPTANCE", "1")
	t.Setenv(flowAcceptanceControlEnv, control)
	t.Setenv(flowAcceptanceWindowEnv, "root_ready")
	t.Setenv(flowAcceptanceTargetEnv, "driver")
	cmd := exec.Command(os.Args[0], "-test.run=^TestFlowAcceptanceSelfHelperProcess$")
	cmd.Env = append(os.Environ(), "TAKO_FLOW_ACCEPTANCE_HELPER=1")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	waited := false
	defer func() {
		_ = cmd.Process.Kill()
		if !waited {
			<-done
		}
	}()
	waitForFile(t, output)
	var identity flowAcceptanceIdentity
	raw, err := os.ReadFile(output)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &identity); err != nil {
		t.Fatal(err)
	}
	if identity.PID != cmd.Process.Pid || identity.ProcessStart == "" || identity.Nonce != nonce {
		t.Fatalf("self acceptance window published the wrong identity: %#v", identity)
	}
	waitForFlowAcceptanceStopped(t, cmd.Process.Pid)
	if err := os.Remove(armPath); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Kill(cmd.Process.Pid, syscall.SIGCONT); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		waited = true
		t.Fatalf("self acceptance window resumed before an exact release: %v", err)
	case <-time.After(150 * time.Millisecond):
	}
	marker := []byte(`{"nonce":"` + nonce + `"}`)
	if err := os.WriteFile(filepath.Join(control, "release-"+nonce+".json"), marker, 0o600); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		waited = true
		if err != nil {
			t.Fatalf("released self acceptance window did not finish: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("self acceptance window did not observe exact release")
	}
}

func TestFlowAcceptanceSelfHelperProcess(t *testing.T) {
	if os.Getenv("TAKO_FLOW_ACCEPTANCE_HELPER") != "1" {
		return
	}
	if err := pauseFlowAcceptanceWindow("root_ready", flowAcceptanceIdentity{Role: "driver", FlowID: "fl_target"}); err != nil {
		t.Fatal(err)
	}
}

func waitForFlowAcceptanceStopped(t *testing.T, pid int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		out, err := exec.Command("ps", "-o", "stat=", "-p", strconv.Itoa(pid)).Output()
		if err == nil && strings.HasPrefix(strings.TrimSpace(string(out)), "T") {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("process %d did not stop", pid)
}

func TestFlowAcceptanceEnvironmentNeverReachesChildren(t *testing.T) {
	for _, key := range []string{
		flowAcceptanceControlEnv, flowAcceptanceWindowEnv, flowAcceptanceTargetEnv,
		"TAKO_FLOW_CRASH_OWNER_PID", "TAKO_FLOW_CRASH_OWNER_START",
	} {
		if err := validateFlowAcceptanceEnvironment(map[string]string{key: "1"}); err == nil {
			t.Fatalf("child environment accepted %s", key)
		}
	}
	if err := validateFlowAcceptanceEnvironment(map[string]string{"PATH": "/usr/bin:/bin"}); err != nil {
		t.Fatalf("ordinary child environment rejected: %v", err)
	}
}

func TestFlowDriverLauncherPreservesOwnerIdentity(t *testing.T) {
	env := sanitizeFlowDriverEnvironment(map[string]string{
		"TAKO_FLOW_CRASH_OWNER_PID":   "123",
		"TAKO_FLOW_CRASH_OWNER_START": "owner-start",
		"TAKO_PROVIDER_DEMO_API_KEY":  "must-not-cross",
	})
	if env["TAKO_FLOW_CRASH_OWNER_PID"] != "123" || env["TAKO_FLOW_CRASH_OWNER_START"] != "owner-start" {
		t.Fatalf("launcher owner identity was stripped: %#v", env)
	}
	if _, exists := env["TAKO_PROVIDER_DEMO_API_KEY"]; exists {
		t.Fatal("ordinary provider key crossed the Driver birth boundary")
	}
}

func TestFlowAcceptanceArmRejectsUnknownFields(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("process acceptance hooks support Darwin and Linux")
	}
	clearFlowAcceptanceEnvironment(t)
	control := t.TempDir()
	if err := os.Chmod(control, 0o700); err != nil {
		t.Fatal(err)
	}
	output := filepath.Join(control, "identity.json")
	raw := `{"window":"root_ready","target":"driver","output":` + mustJSONString(t, output) + `,"nonce":"0123456789abcdef0123456789abcdef","unexpected":true}`
	if err := os.WriteFile(filepath.Join(control, "armed.json"), []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TAKO_FLOW_ACCEPTANCE", "1")
	t.Setenv(flowAcceptanceControlEnv, control)
	t.Setenv(flowAcceptanceWindowEnv, "root_ready")
	t.Setenv(flowAcceptanceTargetEnv, "driver")
	if err := pauseFlowAcceptanceWindow("root_ready", flowAcceptanceIdentity{Role: "driver"}); err == nil {
		t.Fatal("acceptance arm with an unknown field was accepted")
	}
}

func TestFlowAcceptanceArmUsesControlRequestWithoutStaticWindow(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("process acceptance hooks support Darwin and Linux")
	}
	clearFlowAcceptanceEnvironment(t)
	control := t.TempDir()
	if err := os.Chmod(control, 0o700); err != nil {
		t.Fatal(err)
	}
	arm := flowAcceptanceArm{Window: "root_ready", Target: "driver", FlowID: "fl_target", Output: filepath.Join(control, "identity.json"), Nonce: "0123456789abcdef0123456789abcdef"}
	encoded, err := json.Marshal(arm)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(control, "armed.json"), encoded, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TAKO_FLOW_ACCEPTANCE", "1")
	t.Setenv(flowAcceptanceControlEnv, control)
	selected, _, err := flowAcceptanceArmForWindow("root_ready", flowAcceptanceIdentity{Role: "driver", FlowID: "fl_target"})
	resolvedControl, resolveErr := filepath.EvalSymlinks(control)
	if resolveErr != nil {
		t.Fatal(resolveErr)
	}
	if err != nil || selected != resolvedControl || arm.FlowID != "fl_target" {
		t.Fatalf("dynamic control request was not selected: control=%q arm=%#v err=%v", selected, arm, err)
	}
	if _, _, err := flowAcceptanceArmForWindow("host_running", flowAcceptanceIdentity{Role: "host", FlowID: "fl_target"}); !errors.Is(err, errFlowAcceptanceWindowInactive) {
		t.Fatalf("another window consumed the active arm: %v", err)
	}
}

func TestFlowAcceptanceArmRejectsAnotherFlow(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("process acceptance hooks support Darwin and Linux")
	}
	clearFlowAcceptanceEnvironment(t)
	control := t.TempDir()
	if err := os.Chmod(control, 0o700); err != nil {
		t.Fatal(err)
	}
	arm := flowAcceptanceArm{Window: "root_ready", Target: "driver", FlowID: "fl_target", Output: filepath.Join(control, "identity.json"), Nonce: "0123456789abcdef0123456789abcdef"}
	encoded, err := json.Marshal(arm)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(control, "armed.json"), encoded, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TAKO_FLOW_ACCEPTANCE", "1")
	t.Setenv(flowAcceptanceControlEnv, control)
	t.Setenv(flowAcceptanceWindowEnv, "root_ready")
	t.Setenv(flowAcceptanceTargetEnv, "driver")
	if _, _, err := flowAcceptanceArmForWindow("root_ready", flowAcceptanceIdentity{Role: "driver", FlowID: "fl_other"}); err == nil {
		t.Fatal("another Flow was allowed to hit the armed crash window")
	}
}

func TestFlowHostClearanceRequiresPersistedIdentity(t *testing.T) {
	pid := int32(123)
	execution := FlowExecution{
		DriverInstanceID: "fdi_test", DriverPID: &pid, DriverProcessStart: "driver-start",
		RootPIDsJSON: `[{"role":"driver","pid":123,"pgid":456,"processStart":"driver-start"}]`,
	}
	instance := FlowDriverInstance{InstanceID: "fdi_test", HostID: "host-a", BootID: "boot-a", PID: pid, ProcessStart: "driver-start"}
	if err := validateFlowHostClearanceIdentity(execution, instance, "host-a", "boot-a", 456); err != nil {
		t.Fatalf("matching persisted identity rejected: %v", err)
	}
	for _, tc := range []struct {
		name, host, boot string
		pgid             int
	}{
		{name: "host", host: "host-b", boot: "boot-a", pgid: 456},
		{name: "boot", host: "host-a", boot: "boot-b", pgid: 456},
		{name: "pgid", host: "host-a", boot: "boot-a", pgid: 789},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := validateFlowHostClearanceIdentity(execution, instance, tc.host, tc.boot, tc.pgid); err == nil {
				t.Fatal("mismatched operator identity was accepted")
			}
		})
	}
}

func TestFlowAgentAcceptanceWindowPausesExactProcess(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("process acceptance hooks support Darwin and Linux")
	}
	clearFlowAcceptanceEnvironment(t)
	control := t.TempDir()
	if err := os.Chmod(control, 0o700); err != nil {
		t.Fatal(err)
	}
	child := exec.Command("sleep", "30")
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	start, err := flowProcessStart(child.Process.Pid)
	if err != nil {
		_ = child.Process.Kill()
		_ = child.Wait()
		t.Fatal(err)
	}
	defer func() {
		_ = child.Process.Kill()
		_ = child.Wait()
	}()
	output := filepath.Join(control, "identity.json")
	nonce := "0123456789abcdef0123456789abcdef"
	arm := flowAcceptanceArm{Window: "post_model_spool", Target: "agent", FlowID: "fl_target", Output: output, Nonce: nonce}
	encoded, err := json.Marshal(arm)
	if err != nil {
		t.Fatal(err)
	}
	armPath := filepath.Join(control, "armed.json")
	if err := os.WriteFile(armPath, encoded, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TAKO_FLOW_ACCEPTANCE", "1")
	t.Setenv(flowAcceptanceControlEnv, control)
	t.Setenv(flowAcceptanceWindowEnv, "post_model_spool")
	t.Setenv(flowAcceptanceTargetEnv, "agent")
	done := make(chan error, 1)
	go func() {
		done <- pauseFlowAgentAcceptanceWindow("post_model_spool", flowAcceptanceIdentity{
			Role: "agent", FlowID: "fl_target", PID: child.Process.Pid, PGID: child.Process.Pid, ProcessStart: start,
		})
	}()
	defer func() {
		_ = os.Remove(armPath)
		_ = syscall.Kill(child.Process.Pid, syscall.SIGCONT)
	}()
	waitForFile(t, output)
	var identity flowAcceptanceIdentity
	raw, err := os.ReadFile(output)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &identity); err != nil {
		t.Fatal(err)
	}
	if identity.Role != "agent" || identity.PID != child.Process.Pid || identity.ProcessStart != start || identity.Nonce != nonce {
		t.Fatalf("wrong paused identity: %#v", identity)
	}
	state, err := exec.Command("ps", "-o", "stat=", "-p", strconv.Itoa(child.Process.Pid)).Output()
	if err != nil {
		t.Fatal(err)
	}
	if stateText := strings.TrimSpace(string(state)); stateText == "" || stateText[0] != 'T' {
		t.Fatalf("agent was not stopped: %q", stateText)
	}
	if err := os.Remove(armPath); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Kill(child.Process.Pid, syscall.SIGCONT); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		t.Fatalf("agent acceptance window resumed before an exact release: %v", err)
	case <-time.After(150 * time.Millisecond):
	}
	marker := []byte(`{"nonce":"` + nonce + `"}`)
	if err := os.WriteFile(filepath.Join(control, "release-"+nonce+".json"), marker, 0o600); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("agent acceptance window did not finish after exact release: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("agent acceptance window did not observe exact release")
	}
}

func mustJSONString(t *testing.T, value string) string {
	t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return string(encoded)
}

func waitForFile(t *testing.T, path string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(path); err == nil {
			return
		} else if !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", path)
}
