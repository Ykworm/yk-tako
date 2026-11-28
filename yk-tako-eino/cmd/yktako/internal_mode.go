package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"

	"yk-tako-eino/internal/runengine"
)

const (
	flowDriverMode = "flow-driver"
	flowHostMode   = "flow-host"
	flowAgentMode  = "flow-agent"

	maxFlowDriverStartup = 64 << 10
)

// flowDriverStartup 与 launcher 共用 runengine 的类型和严格 parser，避免同一份
// 启动身份在两个包里各自实现后产生校验差异。
type flowDriverStartup = runengine.FlowRuntimeDriverStartup

func decodeFlowDriverStartup(r io.Reader) (flowDriverStartup, error) {
	return runengine.ReadFlowRuntimeDriverStartup(r)
}

// minimalInternalEnvironment 不复制 os.Environ。PATH/LANG/LC_ALL 固定，普通引擎
// 的模型密钥与 Redis 连接不会进入内部进程；Driver 只保留业务 PG、模型目录和
// Flow 配置。Agent 只保留 Driver 明确交给它的出生行李；Host 连这些也不保留。
func minimalInternalEnvironment(mode string, source map[string]string) (map[string]string, error) {
	out := map[string]string{
		"PATH": "/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin",
		"LANG": "C.UTF-8", "LC_ALL": "C.UTF-8",
		"TAKO_INTERNAL_MODE": mode,
	}
	switch mode {
	case flowHostMode:
		return out, nil
	case flowDriverMode:
		for key, value := range runengine.FlowDriverBirthEnvironment(source) {
			out[key] = value
		}
		for _, key := range []string{"TAKO_BUILD_ID", "TAKO_FLOW_ROLE_ADMIN_DSN", "TAKO_FLOW_WORKSPACE_ROOT"} {
			if value := source[key]; value != "" {
				out[key] = value
			}
		}
	case flowAgentMode:
		// 与 FlowProcessAdapter/Driver 的出生包逐项对齐；不能按 TAKO_FLOW_ 前缀
		// 放宽，否则手动启动的 Agent 可能把角色管理员 DSN 也带进沙箱。
		for _, key := range []string{
			"HOME", "TMPDIR", "TAKO_FLOW_CALL_ID", "TAKO_FLOW_EXECUTION_ID",
			"TAKO_FLOW_BOOTSTRAP_DSN", "TAKO_FLOW_WORKSPACE_ROOT", "TAKO_FLOW_CALL_ROOT",
			"TAKO_FLOW_PROXY_SOCKET", "TAKO_FLOW_AGENT_NAME", "TAKO_FLOW_CALL_TICKET",
			"TAKO_FLOW_RELAY_PORT",
		} {
			if value := source[key]; value != "" {
				out[key] = value
			}
		}
	default:
		return nil, fmt.Errorf("unknown TAKO_INTERNAL_MODE %q", mode)
	}
	for key, value := range out {
		if strings.ContainsRune(value, '\x00') || strings.ContainsRune(value, '\n') || strings.ContainsRune(value, '\r') {
			return nil, fmt.Errorf("invalid newline or NUL in internal environment variable %s", key)
		}
	}
	return out, nil
}

func internalEnvironmentMap(environ []string) map[string]string {
	out := make(map[string]string, len(environ))
	for _, entry := range environ {
		key, value, ok := strings.Cut(entry, "=")
		if ok && key != "" {
			out[key] = value
		}
	}
	return out
}

func applyInternalEnvironment(env map[string]string) error {
	os.Clearenv()
	keys := make([]string, 0, len(env))
	for key := range env {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		if err := os.Setenv(key, env[key]); err != nil {
			return fmt.Errorf("set internal environment variable %s: %w", key, err)
		}
	}
	return nil
}

// runInternalMode 只被 main 在 LoadDotEnv、flag.Parse、模型配置和存储连接之前
// 调用。handled 表示调用者确实选择了内部模式；该模式的一切错误都直接交给 main
// 非零退出，不能回落到普通引擎。
func runInternalMode(
	mode string,
	stdin io.Reader, stdout, stderr io.Writer,
	source map[string]string,
	apply func(map[string]string) error,
	driver func(context.Context, flowDriverStartup) error,
	agent func(context.Context) error,
) (bool, error) {
	switch mode {
	case flowDriverMode, flowHostMode, flowAgentMode:
	default:
		return true, fmt.Errorf("unknown TAKO_INTERNAL_MODE %q", mode)
	}
	env, err := minimalInternalEnvironment(mode, source)
	if err != nil {
		return true, err
	}
	var startup flowDriverStartup
	if mode == flowDriverMode {
		startup, err = decodeFlowDriverStartup(stdin)
		if err != nil {
			return true, err
		}
	}
	if err := apply(env); err != nil {
		return true, err
	}
	ctx, stop := signalContextForInternalMode()
	defer stop()
	switch mode {
	case flowHostMode:
		err = runengine.RunFlowHost(stdin, stdout, stderr)
	case flowDriverMode:
		err = driver(ctx, startup)
	case flowAgentMode:
		err = agent(ctx)
	}
	return true, err
}
