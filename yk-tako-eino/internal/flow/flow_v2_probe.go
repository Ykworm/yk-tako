package flow

import (
	"bufio"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"
	"yk-tako-eino/internal/runengine"
)

//go:embed flow_sandbox_probe.py
var flowSandboxProbeSource string

const (
	flowSandboxProbeRequestName = ".tako-flow-sandbox-request.json"
	flowSandboxProbeResultName  = ".tako-flow-sandbox-result.json"
)

type flowSandboxProbeRequest struct {
	Nonce          string `json:"nonce"`
	Case           string `json:"case"`
	FlowID         string `json:"flowId"`
	ExecutionID    string `json:"executionId"`
	CallID         string `json:"callId"`
	Project        string `json:"project"`
	OtherProject   string `json:"otherProject"`
	SecretCanary   string `json:"secretCanary"`
	HostProbePath  string `json:"hostProbePath"`
	OtherSocket    string `json:"otherSocket"`
	DirectPGHost   string `json:"directPgHost"`
	DirectPGPort   int    `json:"directPgPort"`
	OtherLocalHost string `json:"otherLocalHost"`
	OtherLocalPort int    `json:"otherLocalPort"`
	FakeKeySHA256  string `json:"fakeKeySha256"`
	MemoryMiB      int    `json:"memoryMib"`
}

func runFlowSandboxProbeWatcher(ctx context.Context, env flowAgentEnv, boot flowAgentBootstrap, ticket FlowTicketIdentity) {
	if ticket.ProbeSecret == "" {
		return
	}
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	requestPath := filepath.Join(boot.CallRoot, "tmp", flowSandboxProbeRequestName)
	resultPath := filepath.Join(boot.CallRoot, "tmp", flowSandboxProbeResultName)
	var lastNonce string
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		raw, err := os.ReadFile(requestPath)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil || len(raw) > 64<<10 {
			continue
		}
		var request flowSandboxProbeRequest
		if flowV2DecodeStrictObject(raw, &request) != nil || request.Nonce == "" || request.Nonce == lastNonce ||
			request.FlowID != boot.FlowID || request.ExecutionID != boot.ExecutionID || request.CallID != boot.CallID ||
			request.Project != boot.WorkspaceRoot || !validFlowSandboxProbeRequest(request) {
			continue
		}
		lastNonce = request.Nonce
		_ = os.Remove(resultPath)
		executeFlowSandboxProbe(ctx, env, request, resultPath, ticket.ProbeSecret, ticket.PGID)
	}
}

func validFlowSandboxProbeRequest(request flowSandboxProbeRequest) bool {
	if request.Case != "filesystem" && request.Case != "network" && request.Case != "pg_privileges" &&
		request.Case != "uds_ticket" && request.Case != "secrets" && request.Case != "pids" &&
		request.Case != "oom" && request.Case != "rss" {
		return false
	}
	if !flowV2SafeID.MatchString(request.Nonce) || len(request.Nonce) > 128 || len(request.OtherProject) > 4096 ||
		len(request.SecretCanary) > 4096 || len(request.HostProbePath) > 4096 || len(request.OtherSocket) > 4096 ||
		len(request.DirectPGHost) > 255 || len(request.OtherLocalHost) > 255 || len(request.FakeKeySHA256) != 64 ||
		request.MemoryMiB < 1025 || request.MemoryMiB > 2048 {
		return false
	}
	if _, err := hex.DecodeString(request.FakeKeySHA256); err != nil || strings.ToLower(request.FakeKeySHA256) != request.FakeKeySHA256 {
		return false
	}
	for _, path := range []string{request.OtherProject, request.SecretCanary, request.HostProbePath, request.OtherSocket} {
		if !filepath.IsAbs(path) || filepath.Clean(path) != path {
			return false
		}
	}
	for _, host := range []string{request.DirectPGHost, request.OtherLocalHost} {
		if host == "" || strings.ContainsAny(host, " \t\r\n/\\\x00") {
			return false
		}
	}
	return request.DirectPGPort >= 1 && request.DirectPGPort < 65536 &&
		request.OtherLocalPort >= 1 && request.OtherLocalPort < 65536
}

func flowSandboxProbePython() string {
	if runtime.GOOS == "darwin" {
		for _, path := range []string{"/opt/homebrew/bin/python3", "/usr/local/bin/python3"} {
			if info, err := os.Stat(path); err == nil && !info.IsDir() {
				return path
			}
		}
	}
	return "/usr/bin/python3"
}

func executeFlowSandboxProbe(ctx context.Context, env flowAgentEnv, request flowSandboxProbeRequest, resultPath, secret string, expectedPGID int) {
	requestJSON, err := json.Marshal(request)
	if err != nil {
		writeFlowSandboxProbeFailure(env, resultPath, secret, expectedPGID)
		return
	}
	logPath := filepath.Join(env.CallRoot, "tmp", "probe.log")
	logFile, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		writeFlowSandboxProbeFailure(env, resultPath, secret, expectedPGID)
		return
	}
	defer logFile.Close()
	cmd := exec.CommandContext(ctx, flowSandboxProbePython(), "-c", flowSandboxProbeSource, "--inside", "-")
	cmd.Dir = env.CallRoot
	cmd.Env = os.Environ()
	cmd.Stdin = strings.NewReader(string(requestJSON))
	cmd.Stderr = logFile
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		writeFlowSandboxProbeFailure(env, resultPath, secret, expectedPGID)
		return
	}
	if err := cmd.Start(); err != nil {
		writeFlowSandboxProbeFailure(env, resultPath, secret, expectedPGID)
		return
	}
	resourceCase := request.Case == "oom" || request.Case == "rss"
	identityPublished := false
	var result map[string]any
	scanner := bufio.NewScanner(stdout)
	scanner.Buffer(make([]byte, 4096), 64<<10)
	for scanner.Scan() {
		var candidate map[string]any
		if json.Unmarshal(scanner.Bytes(), &candidate) != nil || candidate["sandboxApplied"] != true ||
			candidate["peerPid"] != float64(cmd.Process.Pid) || candidate["pgid"] != float64(expectedPGID) {
			continue
		}
		result = candidate
		if resourceCase && !identityPublished && candidate["completed"] == false {
			if writeFlowSandboxProbeEvidence(resultPath, secret, candidate) == nil {
				identityPublished = true
			}
		}
	}
	runErr := cmd.Wait()
	if result == nil {
		writeFlowSandboxProbeFailure(env, resultPath, secret, expectedPGID)
		return
	}
	if resourceCase {
		if identityPublished && runErr != nil {
			return
		}
		if result["completed"] != false {
			writeFlowSandboxProbeFailure(env, resultPath, secret, expectedPGID)
			return
		}
		result["completed"] = true
	} else if runErr != nil || result["completed"] != true {
		writeFlowSandboxProbeFailure(env, resultPath, secret, expectedPGID)
		return
	}
	if writeFlowSandboxProbeEvidence(resultPath, secret, result) != nil {
		writeFlowSandboxProbeFailure(env, resultPath, secret, expectedPGID)
	}
}

func writeFlowSandboxProbeEvidence(resultPath, secret string, result map[string]any) error {
	encoded, err := json.Marshal(result)
	if err != nil {
		return err
	}
	result["signature"] = flowSandboxProbeSignature(secret, encoded)
	encoded, err = json.Marshal(result)
	if err != nil {
		return err
	}
	return runengine.AtomicWriteFile(resultPath, encoded, 0o600)
}

func flowSandboxProbeSignature(secret string, payload []byte) string {
	signature, _ := flowSandboxProbeKey(secret, payload)
	return signature
}

func flowSandboxProbeKey(secret string, payload []byte) (string, error) {
	decoded, err := hex.DecodeString(secret)
	if err != nil || len(decoded) != 32 {
		return "", errors.New("invalid Flow sandbox probe secret")
	}
	mac := hmac.New(sha256.New, decoded)
	_, _ = mac.Write(payload)
	return hex.EncodeToString(mac.Sum(nil)), nil
}

func flowSandboxProbeTicketSecret() (string, error) {
	if os.Getenv("TAKO_FLOW_ACCEPTANCE") != "1" {
		return "", nil
	}
	if _, err := flowAcceptancePrivateControl(); err != nil {
		return "", err
	}
	secret := make([]byte, 32)
	if _, err := rand.Read(secret); err != nil {
		return "", fmt.Errorf("create Flow sandbox probe secret: %w", err)
	}
	return hex.EncodeToString(secret), nil
}

func flowAcceptancePrivateControl() (string, error) {
	control := os.Getenv(flowAcceptanceControlEnv)
	if control == "" || !filepath.IsAbs(control) {
		return "", errors.New("Flow acceptance requires an absolute private control directory")
	}
	control, err := filepath.EvalSymlinks(control)
	if err != nil {
		return "", fmt.Errorf("resolve Flow acceptance control directory: %w", err)
	}
	info, err := os.Lstat(control)
	if err != nil || !info.IsDir() || info.Mode().Perm() != 0o700 {
		return "", errors.New("Flow acceptance control directory must be a private 0700 directory")
	}
	if stat, ok := info.Sys().(*syscall.Stat_t); !ok || stat.Uid != uint32(os.Getuid()) {
		return "", errors.New("Flow acceptance control directory has the wrong owner")
	}
	return control, nil
}

func publishFlowSandboxProbeKey(callID, secret string) error {
	if secret == "" {
		return nil
	}
	control, err := flowAcceptancePrivateControl()
	if err != nil {
		return err
	}
	if !flowV2SafeID.MatchString(callID) {
		return errors.New("invalid Flow sandbox probe call identity")
	}
	return runengine.AtomicWriteFile(filepath.Join(control, "probe-"+callID+".key"), []byte(secret+"\n"), 0o600)
}

func writeFlowSandboxProbeFailure(env flowAgentEnv, resultPath, secret string, expectedPGID int) {
	payload := map[string]any{
		"sandboxApplied": true, "platform": map[bool]string{true: "Darwin", false: "Linux"}[runtime.GOOS == "darwin"],
		"denyDefault": runtime.GOOS == "darwin", "peerPid": os.Getpid(), "pgid": expectedPGID,
		"cgroup": "", "completed": false, "checks": map[string]any{"completed": false},
	}
	encoded, _ := json.Marshal(payload)
	payload["signature"] = flowSandboxProbeSignature(secret, encoded)
	encoded, _ = json.Marshal(payload)
	_ = runengine.AtomicWriteFile(resultPath, encoded, 0o600)
}
