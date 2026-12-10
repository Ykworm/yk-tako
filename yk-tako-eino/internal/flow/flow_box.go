// flow_box.go — Flow 进程监督辅助（施工包 §2.3/§11.1a）；ctx 身份盒已挪 core 的 run_box.go。
package flow

import (
	"os/exec"
	"strconv"
	"strings"
	"syscall"
)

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
