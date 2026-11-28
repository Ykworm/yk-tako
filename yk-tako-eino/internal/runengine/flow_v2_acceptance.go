package runengine

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"syscall"
	"time"
)

const (
	flowAcceptanceControlEnv = "TAKO_FLOW_CRASH_CONTROL"
	flowAcceptanceWindowEnv  = "TAKO_FLOW_CRASH_WINDOW"
	flowAcceptanceTargetEnv  = "TAKO_FLOW_CRASH_TARGET"
)

type flowAcceptanceArm struct {
	Window string `json:"window"`
	Target string `json:"target"`
	FlowID string `json:"flowId"`
	Output string `json:"output"`
	Nonce  string `json:"nonce"`
}

type flowAcceptanceIdentity struct {
	Role              string `json:"role"`
	FlowID            string `json:"flowId"`
	PID               int    `json:"pid"`
	ProcessStart      string `json:"processStart"`
	PGID              int    `json:"pgid"`
	ExecutionID       string `json:"executionId"`
	OwnerPID          int    `json:"ownerPid"`
	OwnerProcessStart string `json:"ownerProcessStart"`
	ReleasedAt        string `json:"releasedAt"`
	RootCgroup        string `json:"rootCgroup"`
	SpoolPath         string `json:"spoolPath"`
	Nonce             string `json:"nonce"`
}

func flowAcceptanceConfigured() bool {
	return os.Getenv("TAKO_FLOW_ACCEPTANCE") != "" || os.Getenv(flowAcceptanceControlEnv) != "" || os.Getenv(flowAcceptanceWindowEnv) != "" || os.Getenv(flowAcceptanceTargetEnv) != ""
}

func flowAcceptanceOwner() (int, string) {
	pid, _ := strconv.Atoi(os.Getenv("TAKO_FLOW_CRASH_OWNER_PID"))
	return pid, os.Getenv("TAKO_FLOW_CRASH_OWNER_START")
}

func pauseFlowAcceptanceWindow(window string, identity flowAcceptanceIdentity) error {
	if !flowAcceptanceConfigured() {
		return nil
	}
	control, arm, err := flowAcceptanceArmForWindow(window, identity)
	if err != nil {
		if errors.Is(err, errFlowAcceptanceWindowInactive) {
			return nil
		}
		return err
	}
	identity.OwnerPID, identity.OwnerProcessStart = flowAcceptanceOwner()
	identity.Nonce = arm.Nonce
	if identity.PID > 0 && identity.PID != os.Getpid() {
		if identity.PID <= 1 || identity.ProcessStart == "" {
			return errors.New("invalid Flow acceptance process identity")
		}
		currentStart, err := flowProcessStart(identity.PID)
		if err != nil || currentStart != identity.ProcessStart {
			return errors.New("Flow acceptance process identity is no longer current")
		}
		if err := publishFlowAcceptanceIdentity(control, arm.Output, identity); err != nil {
			return err
		}
		if err := syscall.Kill(identity.PID, syscall.SIGSTOP); err != nil {
			return fmt.Errorf("pause Flow acceptance process: %w", err)
		}
		ticker := time.NewTicker(25 * time.Millisecond)
		defer ticker.Stop()
		for {
			released, err := flowAcceptanceProcessReleased(control, arm.Nonce)
			if err != nil {
				return err
			}
			if released {
				return nil
			}
			if _, err := flowProcessStart(identity.PID); err != nil {
				return errFlowAcceptanceProcessExited
			}
			<-ticker.C
		}
	}
	identity.PID = os.Getpid()
	identity.PGID = syscall.Getpgrp()
	identity.ProcessStart, err = flowProcessStart(identity.PID)
	if err != nil {
		return fmt.Errorf("identify paused Flow process: %w", err)
	}
	if err := publishFlowAcceptanceIdentity(control, arm.Output, identity); err != nil {
		return err
	}
	if err := syscall.Kill(os.Getpid(), syscall.SIGSTOP); err != nil {
		return fmt.Errorf("pause Flow acceptance process: %w", err)
	}
	ticker := time.NewTicker(25 * time.Millisecond)
	defer ticker.Stop()
	for {
		released, err := flowAcceptanceProcessReleased(control, arm.Nonce)
		if err != nil {
			return err
		}
		if released {
			return nil
		}
		<-ticker.C
	}
}

func flowAcceptanceArmForWindow(window string, identity flowAcceptanceIdentity) (string, flowAcceptanceArm, error) {
	target := identity.Role
	if configuredWindow := os.Getenv(flowAcceptanceWindowEnv); configuredWindow != "" && configuredWindow != window {
		return "", flowAcceptanceArm{}, errFlowAcceptanceWindowInactive
	}
	if configuredTarget := os.Getenv(flowAcceptanceTargetEnv); configuredTarget != "" && configuredTarget != identity.Role {
		return "", flowAcceptanceArm{}, errFlowAcceptanceWindowInactive
	}
	if os.Getenv("TAKO_FLOW_ACCEPTANCE") != "1" {
		return "", flowAcceptanceArm{}, errors.New("Flow acceptance pause requires explicit TAKO_FLOW_ACCEPTANCE=1")
	}
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		return "", flowAcceptanceArm{}, errors.New("Flow acceptance pause is unsupported on this platform")
	}
	control := os.Getenv(flowAcceptanceControlEnv)
	if control == "" || !filepath.IsAbs(control) || identity.Role == "" {
		return "", flowAcceptanceArm{}, errors.New("Flow acceptance window requires an absolute private control directory and target")
	}
	control, err := filepath.EvalSymlinks(control)
	if err != nil {
		return "", flowAcceptanceArm{}, fmt.Errorf("resolve Flow acceptance control directory: %w", err)
	}
	info, err := os.Lstat(control)
	if err != nil || !info.IsDir() || info.Mode().Perm() != 0o700 {
		return "", flowAcceptanceArm{}, errors.New("Flow acceptance control directory must be a private 0700 directory")
	}
	if stat, ok := info.Sys().(*syscall.Stat_t); !ok || stat.Uid != uint32(os.Getuid()) {
		return "", flowAcceptanceArm{}, errors.New("Flow acceptance control directory has the wrong owner")
	}
	raw, err := os.ReadFile(filepath.Join(control, "armed.json"))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", flowAcceptanceArm{}, errFlowAcceptanceWindowInactive
		}
		return "", flowAcceptanceArm{}, fmt.Errorf("read Flow acceptance arm: %w", err)
	}
	var arm flowAcceptanceArm
	if err := flowV2DecodeStrictObject(raw, &arm); err != nil {
		return "", flowAcceptanceArm{}, errors.New("invalid Flow acceptance arm")
	}
	if arm.Window != window || arm.Target != target || target == "" {
		return "", flowAcceptanceArm{}, errFlowAcceptanceWindowInactive
	}
	if !flowV2SafeID.MatchString(arm.FlowID) || window != "launcher_before_release" && (identity.FlowID == "" || arm.FlowID != identity.FlowID) ||
		arm.Output == "" || !filepath.IsAbs(arm.Output) || arm.Nonce == "" {
		return "", flowAcceptanceArm{}, errors.New("invalid Flow acceptance arm")
	}
	return control, arm, nil
}

var (
	errFlowAcceptanceWindowInactive = errors.New("Flow acceptance window is inactive")
	errFlowAcceptanceProcessExited  = errors.New("Flow acceptance process exited")
)

func publishFlowAcceptanceIdentity(control, output string, identity flowAcceptanceIdentity) error {
	encoded, err := json.Marshal(identity)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(control, ".identity-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(append(encoded, '\n')); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp.Name(), output); err != nil {
		return fmt.Errorf("publish Flow acceptance identity: %w", err)
	}
	return nil
}

// The proxy stops the real agent after spooling and waits runnably for abort;
// ingestion remains blocked until that exact agent is released or dies.
func pauseFlowAgentAcceptanceWindow(window string, identity flowAcceptanceIdentity) error {
	if !flowAcceptanceConfigured() {
		return nil
	}
	control, arm, err := flowAcceptanceArmForWindow(window, identity)
	if err != nil {
		if errors.Is(err, errFlowAcceptanceWindowInactive) {
			return nil
		}
		return err
	}
	if identity.PID <= 1 || identity.ProcessStart == "" {
		return errors.New("invalid Flow agent acceptance identity")
	}
	currentStart, err := flowProcessStart(identity.PID)
	if err != nil || currentStart != identity.ProcessStart {
		return errors.New("Flow agent acceptance identity is no longer current")
	}
	identity.OwnerPID, identity.OwnerProcessStart = flowAcceptanceOwner()
	identity.Nonce = arm.Nonce
	if err := publishFlowAcceptanceIdentity(control, arm.Output, identity); err != nil {
		return err
	}
	if err := syscall.Kill(identity.PID, syscall.SIGSTOP); err != nil {
		return fmt.Errorf("pause Flow acceptance agent: %w", err)
	}
	ticker := time.NewTicker(25 * time.Millisecond)
	defer ticker.Stop()
	for {
		released, err := flowAcceptanceProcessReleased(control, arm.Nonce)
		if err != nil {
			return err
		}
		if released {
			return nil
		}
		if _, err := flowProcessStart(identity.PID); err != nil {
			return errors.New("Flow acceptance agent exited before abort")
		}
		<-ticker.C
	}
}

func flowAcceptanceProcessReleased(control, nonce string) (bool, error) {
	raw, err := os.ReadFile(filepath.Join(control, "release-"+nonce+".json"))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, fmt.Errorf("read Flow acceptance release: %w", err)
	}
	var release struct {
		Nonce string `json:"nonce"`
	}
	if err := flowV2DecodeStrictObject(raw, &release); err != nil || release.Nonce != nonce {
		return false, errors.New("invalid Flow acceptance release")
	}
	return true, nil
}

func flowAcceptanceSpoolPath(executionRoot, callID string, round int, receipt FlowModelUsageReceipt) string {
	return filepath.Join(executionRoot, flowV2ReceiptDir, fmt.Sprintf("%s-%02d-%s.json", callID, round, receipt.ReceiptID))
}

func validateFlowAcceptanceEnvironment(env map[string]string) error {
	for _, key := range []string{flowAcceptanceControlEnv, flowAcceptanceWindowEnv, flowAcceptanceTargetEnv, "TAKO_FLOW_CRASH_OWNER_PID", "TAKO_FLOW_CRASH_OWNER_START"} {
		if _, exists := env[key]; exists {
			return fmt.Errorf("Flow acceptance variable %s is forbidden in child environment", key)
		}
	}
	return nil
}

func flowAcceptanceExecutionIdentity(exec FlowDriverExecution) flowAcceptanceIdentity {
	return flowAcceptanceIdentity{FlowID: exec.FlowID, ExecutionID: exec.ID}
}

type flowAcceptanceProcessIdentitySource interface {
	PID() int
	PGID() int
	ProcessStart() string
}

func flowAcceptanceProcessIdentity(role string, process flowAcceptanceProcessIdentitySource, exec FlowDriverExecution) flowAcceptanceIdentity {
	identity := flowAcceptanceExecutionIdentity(exec)
	identity.Role, identity.PID, identity.PGID, identity.ProcessStart = role, process.PID(), process.PGID(), process.ProcessStart()
	return identity
}

func flowAcceptanceTime() string { return time.Now().UTC().Format(time.RFC3339Nano) }

type flowAcceptanceSelfProcess struct{}

func (*flowAcceptanceSelfProcess) PID() int  { return os.Getpid() }
func (*flowAcceptanceSelfProcess) PGID() int { return syscall.Getpgrp() }
func (*flowAcceptanceSelfProcess) ProcessStart() string {
	start, _ := flowProcessStart(os.Getpid())
	return start
}
