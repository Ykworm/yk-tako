package runengine

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"
)

// 内部 git 命令的时长上限与输出上限（doc/74 §10.6：内部 Git/文件操作也有超时与输出上限）。
const (
	gitTimeout   = 3 * time.Minute
	gitOutputCap = 64 * 1024
)

// ── git 命令执行口 ──────────────────────────────────────────────────────────
// gitBuffer 是带上限的输出缓冲（超出截断，避免大输出撑爆内存/日志）。
type gitBuffer struct {
	buf       bytes.Buffer
	cap       int
	truncated bool
}

func (b *gitBuffer) Write(p []byte) (int, error) {
	if b.buf.Len() < b.cap {
		remain := b.cap - b.buf.Len()
		if len(p) > remain {
			b.buf.Write(p[:remain])
			b.truncated = true
		} else {
			b.buf.Write(p)
		}
	} else {
		b.truncated = true
	}
	return len(p), nil
}
func (b *gitBuffer) String() string {
	s := strings.TrimSpace(b.buf.String())
	if b.truncated {
		s += "…（输出已截断）"
	}
	return s
}

// gitEnv 造受控环境：剥掉进程里可能泄漏的 GIT_*（GIT_DIR/GIT_WORK_TREE 会覆盖我们的显式
// --git-dir），屏蔽系统与全局配置（避免用户 alias/hooks/proxy 干扰），关掉凭据交互。
func gitEnv() []string {
	var env []string
	for _, kv := range os.Environ() {
		if strings.HasPrefix(kv, "GIT_") {
			continue
		}
		env = append(env, kv)
	}
	return append(env,
		"GIT_TERMINAL_PROMPT=0",
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_OPTIONAL_LOCKS=0",
	)
}

// runGit 在 dir（cwd，空=当前）执行固定参数的 git 命令，返回 stdout 与错误。
// 统一关掉 hooks（core.hooksPath=/dev/null）——发布 fast-forward 不该触发产品仓库的 post-merge。
// 错误带截断后的 stderr 供排查；不把整段敏感 stderr 直接当业务 message（引擎侧再净化）。
func runGit(ctx context.Context, dir string, args ...string) (string, error) {
	cctx, cancel := context.WithTimeout(ctx, gitTimeout)
	defer cancel()
	full := append([]string{"-c", "core.hooksPath=/dev/null", "-c", "advice.detachedHead=false"}, args...)
	cmd := exec.CommandContext(cctx, "git", full...)
	if dir != "" {
		cmd.Dir = dir
	}
	cmd.Env = gitEnv()
	var out, errb gitBuffer
	out.cap, errb.cap = gitOutputCap, gitOutputCap
	cmd.Stdout, cmd.Stderr = &out, &errb
	err := cmd.Run()
	if cctx.Err() == context.DeadlineExceeded {
		return out.String(), fmt.Errorf("git 命令超时（%s）：%s", gitTimeout, strings.Join(args, " "))
	}
	if err != nil {
		return out.String(), fmt.Errorf("git %s 失败：%w；%s", args[0], err, errb.String())
	}
	return out.String(), nil
}

// RunGit 执行固定参数的 git 命令（项目迁移等域用）。
func RunGit(ctx context.Context, dir string, args ...string) (string, error) {
	return runGit(ctx, dir, args...)
}
