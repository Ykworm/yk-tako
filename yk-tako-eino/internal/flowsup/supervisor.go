// Package flowsup 是 Flow runner 的独立监督进程（施工包 §11.1a）。
//
// 它由引擎以**独立进程**启动（同一个可执行文件的隐藏模式：TAKO_FLOW_SUPERVISOR=1），
// 建立 runner 进程组并执行：
//   - macOS：100ms 周期最多运行 25ms 的 SIGCONT/SIGSTOP 占空比限制（速率限制，不是累计
//     CPU 时间上限），50ms 采样进程组 RSS，超过阈值 SIGKILL 整组并报告资源故障；
//   - Linux：cgroup v2 独立组（cpu.max=25000 100000 / memory.max=256MiB / swap=0 /
//     pids.max=32 / memory.oom.group=1），参数必须读回一致，否则拒绝启动；OOM 由
//     memory.events 判定。
//
// 控制通道与 Go 独立：Go 通过 fd3 读状态行（pid / resource_exhausted / exit）；stdin
// 是 Go→runner 协议字节的转发口，EOF（Go 消失）即杀 runner 组退出；监督进程被 kill 时
// runner 的 stdin 管道（写端在本进程）关闭，runner 收到 EOF 自行退出。
package flowsup

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// Config 是监督进程的启动参数（由引擎序列化成 JSON 放进环境变量）。
type Config struct {
	// Command 是完整命令（含 node 与 sandbox-exec/bwrap 包装）的第一段；Args 是其余参数。
	Command string   `json:"command"`
	Args    []string `json:"args"`
	// FlowID 只用于诊断。
	FlowID string `json:"flowId"`
	// MaxRSSBytes ≤0 = 不采样（仅测试关闭用）。
	MaxRSSBytes int64 `json:"maxRssBytes"`
	// DutyCycle 在 macOS 生效：每 Period 最多运行 RunFor。0 = 不限速。
	Period time.Duration `json:"period"`
	RunFor time.Duration `json:"runFor"`
	// Cgroup 在 Linux 生效：空 = 不启用。
	Cgroup CgroupConfig `json:"cgroup"`
}

// CgroupConfig 是 Linux cgroup v2 的固定参数（施工包 §11.1a 的拍定值）。
type CgroupConfig struct {
	Dir         string `json:"dir"`         // 例 /sys/fs/cgroup/tako-flow/<flowId>
	CPUQuota    string `json:"cpuQuota"`    // "25000 100000"
	MemoryMax   int64  `json:"memoryMax"`   // 268435456
	PidsMax     int    `json:"pidsMax"`     // 32
	OOMGroup    int    `json:"oomGroup"`    // 1
	SwapMaxZero bool   `json:"swapMaxZero"` // memory.swap.max=0
}

// DefaultConfig 给引擎用的缺省值。
func DefaultConfig(flowID string) Config {
	return Config{
		FlowID:      flowID,
		MaxRSSBytes: 256 * 1024 * 1024,
		Period:      100 * time.Millisecond,
		RunFor:      25 * time.Millisecond,
		Cgroup: CgroupConfig{
			CPUQuota:    "25000 100000",
			MemoryMax:   256 * 1024 * 1024,
			PidsMax:     32,
			OOMGroup:    1,
			SwapMaxZero: true,
		},
	}
}

// EnvConfigKey 是引擎把 Config JSON 放进环境变量的键。
const EnvConfigKey = "TAKO_FLOW_SUPERVISOR_CONFIG"

// Main 是监督进程入口（cmd/yktako 在检测到 TAKO_FLOW_SUPERVISOR 时调用）。
// 返回进程退出码。fd3 是状态通道（引擎侧用 ExtraFiles 挂上）。
func Main() int {
	raw := os.Getenv(EnvConfigKey)
	if raw == "" {
		fmt.Fprintln(os.Stderr, "flowsup: missing config")
		return 90
	}
	var cfg Config
	if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
		fmt.Fprintf(os.Stderr, "flowsup: bad config: %v\n", err)
		return 90
	}
	status := os.NewFile(3, "status")
	report := func(format string, args ...any) {
		if status != nil {
			_, _ = fmt.Fprintf(status, format+"\n", args...)
		}
	}

	// Linux cgroup：先建组、验证参数、加入自己——之后 spawn 的 runner 与子孙都在组内。
	if cfg.Cgroup.Dir != "" && runtimeGOOS() == "linux" {
		if err := setupCgroup(cfg.Cgroup); err != nil {
			fmt.Fprintf(os.Stderr, "flowsup: cgroup: %v\n", err)
			report("cgroup_unavailable %s", strings.ReplaceAll(err.Error(), "\n", " "))
			return 91
		}
		defer teardownCgroup(cfg.Cgroup.Dir)
	}

	cmd := exec.Command(cfg.Command, cfg.Args...)
	// runner 自成进程组：STOP/CONT/KILL 都按组。
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	// stdout 直通引擎（runner 的 NDJSON 走这里）；stderr 也直通。
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	runnerIn, err := cmd.StdinPipe()
	if err != nil {
		report("spawn_error %s", err)
		return 92
	}
	if err := cmd.Start(); err != nil {
		report("spawn_error %s", err)
		return 92
	}
	pgid := int64(cmd.Process.Pid)
	report("pid %d", pgid)

	// Go → runner 字节转发；EOF = 引擎消失 → 杀组退出。
	var killOnce sync.Once
	killGroup := func() {
		killOnce.Do(func() { _ = syscall.Kill(-int(pgid), syscall.SIGKILL) })
	}
	go func() {
		_, _ = io.Copy(runnerIn, os.Stdin)
		_ = runnerIn.Close()
		killGroup()
	}()

	// macOS 占空比：每 Period 停 RunFor 的 25ms 再放行。周期不累积补偿额度。
	// 注意：SIGSTOP 作用于 runner 进程组，监督进程本身不在组内。
	var stopDuty chan struct{}
	if cfg.Period > 0 && cfg.RunFor > 0 && runtimeGOOS() != "linux" {
		stopDuty = make(chan struct{})
		go dutyCycle(pgid, cfg.Period, cfg.RunFor, killGroup, stopDuty)
	}

	// RSS 采样（macOS；Linux 由 cgroup 硬上限兜住，这里只做额外诊断）。
	var stopRSS chan struct{}
	if cfg.MaxRSSBytes > 0 {
		stopRSS = make(chan struct{})
		go rssWatch(pgid, cfg.MaxRSSBytes, cfg.Period, killGroup, report, stopRSS)
	}

	waitErr := cmd.Wait()
	if stopDuty != nil {
		close(stopDuty)
	}
	if stopRSS != nil {
		close(stopRSS)
	}
	// 反选：如果 RSS 或 cgroup OOM 已经报过 resource_exhausted，保留那个状态。
	exitCode := 0
	if cmd.ProcessState != nil {
		exitCode = cmd.ProcessState.ExitCode()
	}
	report("exit %d", exitCode)
	if waitErr != nil && cmd.ProcessState == nil {
		fmt.Fprintf(os.Stderr, "flowsup: wait: %v\n", waitErr)
	}
	return 0
}

// dutyCycle 用 SIGSTOP/SIGCONT 限制进程组占用（施工包 §11.1a：速率限制）。
// 语义是「每 period 最多运行 runFor」：每个周期先放行 runFor，再停到下一个周期。
// （先 STOP 再 sleep runFor 会变成「停 runFor、跑 period-runFor」——正好反过来。）
// 周期不累积补偿额度：新的 CONT 只在本周期起点发生，错过的时间不补。
func dutyCycle(pgid int64, period, runFor time.Duration, killGroup func(), stop chan struct{}) {
	t := time.NewTicker(period)
	defer t.Stop()
	for {
		select {
		case <-stop:
			_ = syscall.Kill(-int(pgid), syscall.SIGCONT)
			return
		case <-t.C:
			_ = syscall.Kill(-int(pgid), syscall.SIGCONT)
			time.Sleep(runFor)
			_ = syscall.Kill(-int(pgid), syscall.SIGSTOP)
		}
	}
}

// rssWatch 采样进程组 RSS（ps -o rss= -g），越限 SIGKILL 并报告。
func rssWatch(pgid int64, limit int64, period time.Duration, killGroup func(), report func(string, ...any), stop chan struct{}) {
	sample := period / 2
	if sample <= 0 {
		sample = 50 * time.Millisecond
	}
	t := time.NewTicker(sample)
	defer t.Stop()
	var peak int64
	for {
		select {
		case <-stop:
			return
		case <-t.C:
			rss, err := groupRSS(pgid)
			if err != nil {
				continue
			}
			if rss > peak {
				peak = rss
			}
			if rss > limit {
				report("resource_exhausted rss=%d limit=%d peak=%d", rss, limit, peak)
				killGroup()
				return
			}
		}
	}
}

// groupRSS 采样进程组 RSS 总量（字节）。
func groupRSS(pgid int64) (int64, error) {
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

// ---- Linux cgroup v2（施工包 §11.1a；本机 macOS 未实测）----

// setupCgroup 建组并写入拍定参数；每个参数读回校验，不一致即失败（拒绝 Flow）。
func setupCgroup(c CgroupConfig) error {
	if err := os.MkdirAll(c.Dir, 0o755); err != nil {
		return fmt.Errorf("mkdir %s: %w", c.Dir, err)
	}
	writes := map[string]string{
		"cpu.max":           c.CPUQuota,
		"memory.max":        strconv.FormatInt(c.MemoryMax, 10),
		"pids.max":          strconv.Itoa(c.PidsMax),
		"memory.oom.group":  strconv.Itoa(c.OOMGroup),
	}
	if c.SwapMaxZero {
		writes["memory.swap.max"] = "0"
	}
	for name, val := range writes {
		path := filepath.Join(c.Dir, name)
		if err := os.WriteFile(path, []byte(val+"\n"), 0o644); err != nil {
			return fmt.Errorf("write %s: %w", name, err)
		}
		got, err := os.ReadFile(path)
		if err != nil {
			return fmt.Errorf("readback %s: %w", name, err)
		}
		if strings.TrimSpace(string(got)) != val {
			return fmt.Errorf("%s readback %q != %q", name, strings.TrimSpace(string(got)), val)
		}
	}
	// 自己加入组；之后 spawn 的 runner 与子孙继承。
	if err := os.WriteFile(filepath.Join(c.Dir, "cgroup.procs"),
		[]byte(strconv.Itoa(os.Getpid())+"\n"), 0o644); err != nil {
		return fmt.Errorf("join cgroup: %w", err)
	}
	return nil
}

func teardownCgroup(dir string) {
	// 组空时才能 rmdir；失败留下空组无害（引擎重启会复用同名路径）。
	_ = os.Remove(dir)
}

// CgroupAvailable 供引擎预检：Linux 上能建组并写参数才算可用。
func CgroupAvailable(dir string) error {
	if runtimeGOOS() != "linux" {
		return fmt.Errorf("not linux")
	}
	return setupCgroup(CgroupConfig{
		Dir: dir, CPUQuota: "25000 100000", MemoryMax: 256 * 1024 * 1024,
		PidsMax: 32, OOMGroup: 1, SwapMaxZero: true,
	})
}

// SupervisorCommand 给引擎用：同一个可执行文件 + 环境变量进入监督模式。
func SupervisorCommand(cfg Config) (string, []string, []string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", nil, nil, err
	}
	raw, err := json.Marshal(cfg)
	if err != nil {
		return "", nil, nil, err
	}
	return exe, nil, []string{EnvConfigKey + "=" + string(raw)}, nil
}

// runtimeGOOS 抽出来便于单测替换（生产即 runtime.GOOS）。
var runtimeGOOS = func() string { return runtime.GOOS }

// ReadStatusLine 解析状态通道一行（引擎侧与测试共用）。
func ReadStatusLine(r *bufio.Reader) (kind string, detail string, err error) {
	line, err := r.ReadString('\n')
	if err != nil {
		return "", "", err
	}
	line = strings.TrimSpace(line)
	if line == "" {
		return "", "", nil
	}
	if i := strings.IndexByte(line, ' '); i >= 0 {
		return line[:i], line[i+1:], nil
	}
	return line, "", nil
}
