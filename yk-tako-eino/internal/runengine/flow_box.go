// flow_box.go — Flow run 的 ctx 身份盒与进程监督辅助（施工包 §2.3/§5.2/§11.1a）。
package runengine

import (
	"context"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
)

// flowPlanningRunBox 标记这是一场 executionMode=flow 的规划 run：工具面只有 start_flow，
// worker 的委派/MCP/技能装载 handler 据它跳过（施工包 §5.2「后置 middleware 不得覆盖」）。
type flowPlanningRunBox struct{}

type flowPlanningRunBoxKey struct{}

func withFlowPlanningBox(ctx context.Context, b *flowPlanningRunBox) context.Context {
	return context.WithValue(ctx, flowPlanningRunBoxKey{}, b)
}

func flowPlanningRunBoxFrom(ctx context.Context) *flowPlanningRunBox {
	b, _ := ctx.Value(flowPlanningRunBoxKey{}).(*flowPlanningRunBox)
	return b
}

// killSignalGroup 对整组发信号（SIGSTOP/SIGCONT 等）。
func killSignalGroup(pgid int64, sig syscall.Signal) error {
	if pgid <= 0 {
		return nil
	}
	return syscall.Kill(-int(pgid), sig)
}

const (
	syscallSIGSTOP = syscall.SIGSTOP
	syscallSIGCONT = syscall.SIGCONT
)

// flowProcessRSS 采样一个进程组的 RSS 总量（字节）。macOS 走 proc_pid_rusage 的等价读法：
// ps -o rss= -g <pgid>（KB 单位）。这是采样式检测，不是内核硬上限（施工包 §11.1a）。
func flowProcessRSS(pgid int64) (int64, error) {
	out, err := exec.Command("ps", "-o", "rss=", "-g", strconv.FormatInt(pgid, 10)).Output()
	if err != nil {
		return 0, err
	}
	var total int64
	for _, line := range strings.Split(string(out), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		kb, err := strconv.ParseInt(line, 10, 64)
		if err != nil {
			continue
		}
		total += kb * 1024
	}
	return total, nil
}
