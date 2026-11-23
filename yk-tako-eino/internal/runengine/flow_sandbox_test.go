package runengine

// Flow runner 的 seatbelt 围栏实测（施工包 §11.1；P0-5）。
// 需要 macOS 的 sandbox-exec；其他平台跳过并说明。
// 断言：runner 目录可读；引擎仓库（源码/.env）、项目作业根、HOME 敏感子树不可读；
// 宿主目录不可写；TMPDIR 可写。

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestFlowSandboxReadDeny(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("seatbelt 只在 macOS")
	}
	sb, serr := exec.LookPath("sandbox-exec")
	if serr != nil {
		t.Skip("没有 sandbox-exec")
	}
	// 造一个假的仓库 + runner + workspace 目录树。
	// 必须放在 /tmp 下（不在 os.TempDir() 的 /var/folders 里）——profile 把 TMPDIR 整棵
	// 放行读写了，夹具放在那儿会被那条 allow 覆盖，测不到 deny。
	root, err := os.MkdirTemp("/tmp", "flow-sandbox-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	runnerDir := filepath.Join(root, "repo", "yk-tako-eino", "flow-runner")
	engineDir := filepath.Dir(runnerDir)
	wsDir := filepath.Join(root, "workspace")
	for _, d := range []string{runnerDir, filepath.Join(wsDir, "tenants", "t1")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	write := func(p, s string) {
		if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(runnerDir, "runner.mjs"), "// runner")
	write(filepath.Join(engineDir, ".env"), "DEEPSEEK_API_KEY=secret")
	write(filepath.Join(engineDir, "mcp.json"), "{}")
	write(filepath.Join(wsDir, "tenants", "t1", "secret.txt"), "tenant data")

	flowRunnerPath = filepath.Join(runnerDir, "runner.mjs")
	flowWorkspaceRoot = wsDir
	// 引擎根由 engineRepoRoot() 从 flowRunnerPath 推：<repo>/yk-tako-eino/flow-runner/runner.mjs
	// 本夹具的 <repo> 就是 root/repo，与 `dir/../..` 对上。
	profile := flowRunnerSeatbeltProfile(flowRunnerPath, "/usr/bin/true")

	run := func(path string) (bool, string) {
		cmd := exec.Command(sb, "-p", profile, "/bin/cat", path)
		out, err := cmd.CombinedOutput()
		return err == nil, string(out)
	}

	// runner 自己可读
	if ok, out := run(filepath.Join(runnerDir, "runner.mjs")); !ok {
		t.Fatalf("runner should be readable: %s", out)
	}
	// 仓库 .env / mcp.json 不可读
	if ok, _ := run(filepath.Join(engineDir, ".env")); ok {
		t.Fatal(".env must be denied")
	}
	if ok, _ := run(filepath.Join(engineDir, "mcp.json")); ok {
		t.Fatal("mcp.json must be denied")
	}
	// 项目作业根不可读
	if ok, _ := run(filepath.Join(wsDir, "tenants", "t1", "secret.txt")); ok {
		t.Fatal("workspace data must be denied")
	}
	// HOME 敏感子树不可读（用真实 HOME 下的 .ssh，若存在）
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		if _, statErr := os.Stat(filepath.Join(home, ".ssh")); statErr == nil {
			if ok, _ := run(filepath.Join(home, ".ssh")); ok {
				t.Fatal("HOME/.ssh must be denied")
			}
		}
	}

	// 写：宿主目录不可写，TMPDIR 可写
	hostTarget := filepath.Join(engineDir, "should-not-write.txt")
	cmd := exec.Command(sb, "-p", profile, "/bin/sh", "-c", "echo x > "+hostTarget)
	if err := cmd.Run(); err == nil {
		t.Fatal("write into engine repo must be denied")
	}
	tmpTarget := filepath.Join(os.TempDir(), "flow-sandbox-probe.txt")
	cmd = exec.Command(sb, "-p", profile, "/bin/sh", "-c", "echo ok > "+tmpTarget)
	if err := cmd.Run(); err != nil {
		t.Fatalf("TMPDIR write should be allowed: %v", err)
	}
	_ = os.Remove(tmpTarget)

	// 网络：node 读 https 会被拒（用 /usr/bin/nc 探测 80 端口拒绝更快）
	nc, nerr := exec.LookPath("nc")
	if nerr == nil {
		cmd = exec.Command(sb, "-p", profile, nc, "-z", "-w", "1", "1.1.1.1", "80")
		if err := cmd.Run(); err == nil {
			t.Fatal("network outbound must be denied")
		}
	} else if strings.TrimSpace(nc) == "" {
		t.Log("nc 不在 PATH，网络探针跳过")
	}
}
