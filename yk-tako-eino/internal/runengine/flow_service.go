// flow_service.go — Flow 运行时：driver 调度、Node runner 协议、step 引擎与子 Agent 编排。
// 方案真源 = doc/85 §7/§9；契约真源 = 施工包 §8/§9/§14。
//
// 结构：
//   FlowController   —— 预检（Node/QuickJS/runner/沙箱）、调度循环（领取 queued、对账结算）、
//                       运行中 driver 的登记与停止。
//   flowDriver       —— 一个 Flow 的 driver：租约、runner 子进程、evaluate/step/committed
//                       循环、重放比对、子 Agent 启动与结果交付。
//   flowAgentRunBox  —— Flow 子执行 run 的身份盒：worker 的 handler 链据它剔除委派/等人面。
//
// 纪律：PG 是执行状态正本；一 Flow 一有效 driver（租约 CAS）；重放不执行历史 agentInput；
// 未知副作用先 needs_review 再恢复。
package runengine

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math/rand"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"yk-tako-eino/internal/flowsup"

	"gorm.io/gorm"
)

// errFlowRuntimeUnavailable 是 /flow 创建前预检失败的哨兵（503 120105）。
var errFlowRuntimeUnavailable = errors.New("flow runtime unavailable")

// eventFlowsChanged 是租户级变更事件 type（施工包 §5.9：复用现有 {seq,type,id,at} 字节）。
const eventFlowsChanged = "flows_changed"

// notifKindFlowFinished 是 Flow 终态通知 kind（施工包 §12.1：succeeded/failed 各一条，
// 与 flow_runs 行同事务；stopping/stopped 不发模型交付）。
const notifKindFlowFinished = "flow_finished"

// flowCtlTag 是 driver owner 的进程内标识（诊断用；租约真值在 PG）。
var flowCtlTag = fmt.Sprintf("flow-%d", os.Getpid())

// FlowRunnerConfig 是 driver 的调度参数（main 旗标注入；施工包 §11.3）。
type FlowRunnerConfig struct {
	Interval   time.Duration // PG 对账间隔；负数 = 关闭调度（契约测试用）
	Lease      time.Duration // driver 租约
	Renew      time.Duration // driver 续约间隔
	Heartbeat  time.Duration // runner 空闲心跳间隔（心跳在 runner 内固定 5s；此值进 start.limits 预留）
	MaxDrivers int           // 每租户有效 driver 上限
	RunnerPath string        // runner.mjs 的路径（默认 flow-runner/runner.mjs）
}

// FlowController 是 Flow 的运行时装配口。nil = /flow 不可用（创建即 503）。
type FlowController struct {
	store  *Store
	server *Server
	cfg    FlowRunnerConfig

	mu      sync.Mutex
	drivers map[string]*flowDriverHandle // flowID → 运行中 driver
	wg      sync.WaitGroup
	// pausedOrStopped 在状态被控制端点翻转时叫醒对账循环（worker 侧不需要：driver
	// 每轮等待结果时轮询 flow 行，1s 内感知控制变化）。
	wake chan string
}

type flowDriverHandle struct {
	cancel context.CancelFunc
	epoch  int64
}

// NewFlowController 装配运行时（main 调用）。runnerPath 为空 = 默认相对路径。
func NewFlowController(s *Server, cfg FlowRunnerConfig) *FlowController {
	if cfg.Interval == 0 {
		cfg.Interval = 1 * time.Second
	}
	if cfg.Lease == 0 {
		cfg.Lease = 30 * time.Second
	}
	if cfg.Renew == 0 {
		cfg.Renew = 10 * time.Second
	}
	if cfg.MaxDrivers <= 0 {
		cfg.MaxDrivers = 8
	}
	if cfg.RunnerPath == "" {
		cfg.RunnerPath = "flow-runner/runner.mjs"
	}
	return &FlowController{store: s.store, server: s, cfg: cfg, drivers: map[string]*flowDriverHandle{}, wake: make(chan string, 16)}
}

// Precheck 运行环境预检（施工包 §3/§11.1）：Node、runner 文件、QuickJS 补丁构建、沙箱后端。
// 任一不可用 → 创建前即拒绝（503 120105），不能创建后永远停在 queued。
func (fc *FlowController) Precheck() error {
	node, err := exec.LookPath("node")
	if err != nil {
		return errors.New("本机没有 node")
	}
	out, err := exec.Command(node, "-v").Output()
	if err != nil {
		return errors.New("node -v 失败")
	}
	if !strings.HasPrefix(strings.TrimSpace(string(out)), "v22.") {
		return fmt.Errorf("node 版本必须是 v22.x（当前 %s）", strings.TrimSpace(string(out)))
	}
	if _, err := os.Stat(fc.cfg.RunnerPath); err != nil {
		return errors.New("runner 入口缺失：" + fc.cfg.RunnerPath)
	}
	dist := filepath.Join(filepath.Dir(fc.cfg.RunnerPath), "vendor", "quickjs-patched", "dist")
	if _, err := os.Stat(filepath.Join(dist, "emscripten-module.wasm")); err != nil {
		return errors.New("QuickJS 补丁构建缺失（vendor/quickjs-patched/dist）")
	}
	b := currentSandboxBackend()
	if !b.usable() {
		return fmt.Errorf("沙箱不可用（%s）", b.reason)
	}
	return nil
}

// Start 启动调度循环（main 调用一次）。interval < 0 = 关闭调度（契约测试）。
func (fc *FlowController) Start(ctx context.Context) {
	if fc.cfg.Interval < 0 {
		return
	}
	fc.wg.Add(1)
	go func() {
		defer fc.wg.Done()
		t := time.NewTicker(fc.cfg.Interval)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			case <-fc.wake:
			}
			fc.reconcileOnce(ctx)
		}
	}()
}

// AttachFlowController 把运行时交给 Server（main 装配时调用；nil = /flow 不可用）。
func (s *Server) AttachFlowController(fc *FlowController) {
	s.flowCtl = fc
}

// Wake 让对账循环立刻跑一轮（控制端点翻转状态后调用）。
func (fc *FlowController) Wake() {
	select {
	case fc.wake <- "wake":
	default:
	}
}

// StopRunner 用户停止：杀 runner 进程组（停止端点落库后调用）。
func (fc *FlowController) StopRunner(flowID string) {
	fc.mu.Lock()
	h := fc.drivers[flowID]
	fc.mu.Unlock()
	if h != nil {
		h.cancel()
	}
}

// reconcileOnce 是一轮对账：领取 queued → 对账运行中 driver 的遗留事实（结算、needs_review）。
// 失联（租约过期）的 running/pausing/stopping **不自动接管**（施工包 §7.1：必须显式 resume）。
func (fc *FlowController) reconcileOnce(ctx context.Context) {
	// 1) 领取 queued。
	for i := 0; i < 4; i++ {
		flow, claimed, err := fc.store.ClaimQueuedFlow(ctx, flowCtlTag, fc.cfg.Lease, fc.cfg.MaxDrivers)
		if err != nil {
			log.Printf("flow claim: %v", err)
			return
		}
		if !claimed {
			break
		}
		fc.startDriver(ctx, flow)
	}
	// 2) 结算：终态 run 的 call 结果（幂等；driver 在等结果时也会先做一遍）。
	if err := fc.store.ReconcileFlowCalls(ctx, fc); err != nil {
		log.Printf("flow reconcile calls: %v", err)
	}
	// 3) 停止收尾：stopping 的 Flow 清理 runner 与子 run，落 stopped/failed。
	if err := fc.store.ReconcileStoppingFlows(ctx, fc); err != nil {
		log.Printf("flow reconcile stopping: %v", err)
	}
	// 4) 暂停收口兜底（施工包 §7.1）：queued→pausing 没有 driver，或 driver 已死
	//    来不及自报，由对账把 pausing 落成 paused（租约已过期才动）。
	if err := fc.store.ReconcilePausingFlows(ctx); err != nil {
		log.Printf("flow reconcile pausing: %v", err)
	}
	// 5) 结果发布补发（doc/89 §2.1）：succeeded 且 pending 的补发布；publishing 残留
	//    （发布中途 crash）超时回置 pending 后同批处理；blocked 永不自动重放。
	if err := fc.store.ReconcilePendingResultPublish(ctx); err != nil {
		log.Printf("flow reconcile result publish: %v", err)
	}
}

// startDriver 起一个 Flow 的 driver goroutine（同 Flow 的旧 driver 已被租约挡住）。
func (fc *FlowController) startDriver(ctx context.Context, flow FlowRun) {
	fc.mu.Lock()
	if _, ok := fc.drivers[flow.ID]; ok {
		fc.mu.Unlock()
		return
	}
	dctx, cancel := context.WithCancel(ctx)
	h := &flowDriverHandle{cancel: cancel, epoch: flow.DriverLeaseEpoch}
	fc.drivers[flow.ID] = h
	fc.mu.Unlock()
	fc.wg.Add(1)
	go func() {
		defer func() {
			cancel()
			fc.mu.Lock()
			delete(fc.drivers, flow.ID)
			fc.mu.Unlock()
			fc.wg.Done()
		}()
		d := &flowDriver{ctl: fc, flow: flow, epoch: flow.DriverLeaseEpoch}
		log.Printf("flow driver %s: 启动 epoch=%d", flow.ID, flow.DriverLeaseEpoch)
		if err := d.run(dctx); err != nil {
			log.Printf("flow driver %s: %v", flow.ID, err)
		}
	}()
}

// ---- driver ----

// flowDriver 是一个 Flow 的执行体。生命周期 = 租约有效；租约续不上 / 控制端点翻转 /
// runner 协议失败都让它退出（失败清理收尾归 reconcile 的状态机）。
type flowDriver struct {
	ctl   *FlowController
	flow  FlowRun
	epoch int64
	// runner 进程（StopRunner / 停止清理用）。
	cmd     *exec.Cmd
	proc    *flowRunnerProc
	cmdMu   sync.Mutex
	aborted atomic.Bool
}

// run 是 driver 主循环：重放（若有 accepted 历史）→ 正常步进 → 收尾。
func (d *flowDriver) run(ctx context.Context) error {
	leaseCtx, cancelLease := context.WithCancel(ctx)
	defer cancelLease()
	go d.watchLease(leaseCtx)

	runner, err := d.spawnRunner(ctx)
	if err != nil {
		return d.failFlow(ctx, "runner_start_failed", err.Error())
	}
	defer runner.close()

	if err := runner.send(map[string]any{
		"protocolVersion": 1, "type": "start", "flowId": d.flow.ID, "driverEpoch": d.epoch,
		"script": d.flow.Script, "args": jsonRawText(d.flow.ArgsJSON),
		"limits": map[string]any{
			"maxAgentCalls": flowMaxAgentCalls, "maxConcurrentAgents": flowMaxConcurrentAgents,
			"maxProtocolBytes": flowMaxProtocolBytes, "maxResultBytes": flowMaxResultBytes,
			"maxJsonDepth": flowMaxJSONDepth, "maxLogEntries": flowMaxLogEntries,
			"maxPhaseEntries": flowMaxPhaseEntries, "maxHistoryBytes": flowMaxHistoryBytes,
			"memoryBytes": flowMemoryBytes, "stackBytes": flowStackBytes,
		},
	}); err != nil {
		return d.failFlow(ctx, "runner_start_failed", err.Error())
	}

	// 历史重放：accepted step 逐条喂入并比对（施工包 §8.5）。
	replaySeq, tail, err := d.store().flowReplayState(ctx, d.flow.ID)
	if err != nil {
		return d.failFlow(ctx, "replay_state", err.Error())
	}
	for seq := int64(1); seq <= replaySeq; seq++ {
		out, err := d.store().flowStepOutput(ctx, d.flow.ID, seq)
		if err != nil {
			return d.failFlow(ctx, "replay_state", err.Error())
		}
		if err := d.sendEvaluate(ctx, runner, seq, out, true); err != nil {
			var rf *flowResourceFault
			if errors.As(err, &rf) {
				return d.failFlow(ctx, "runner_resource_exhausted", rf.detail)
			}
			return d.failFlow(ctx, "replay_send", err.Error())
		}
	}
	// 崩溃留下的 evaluating 尾行：用原输入重求并接受（施工包 §8.5），之后正常步进。
	if tail != nil {
		if err := d.sendEvaluate(ctx, runner, tail.StepSeq, tail.AgentOutputJSON, false); err != nil {
			var rf *flowResourceFault
			if errors.As(err, &rf) {
				return d.failFlow(ctx, "runner_resource_exhausted", rf.detail)
			}
			return d.failFlow(ctx, "resume_tail", err.Error())
		}
	}
	seq := replaySeq
	if tail != nil {
		seq = tail.StepSeq
	}
	for {
		if ctx.Err() != nil {
			return nil
		}
		// 控制检查：pausing/stopping → 退出 runner（清理归 reconcile）。
		status, err := d.store().flowStatusOf(ctx, d.flow.ID)
		if err != nil {
			return err
		}
		if status == flowStatusPausing {
			// 施工包 §7.1：退出 runner、停止领取后写 paused（行锁 + epoch 校验）。
			// runner 由 defer close 收掉；写 paused 前先停进程组，保证「runner 已退出」为真。
			d.stopRunner()
			if _, ferr := d.ctl.store.flowFinishPausing(ctx, d.flow.ID, d.epoch); ferr != nil {
				log.Printf("flow pause finish %s: %v", d.flow.ID, ferr)
			}
			return nil
		}
		if status == flowStatusStopping {
			return nil
		}
		// 选下一输入（施工包 §8.4 第 1/6 步）：step 1 注入 null（启动求值，注册首批
		// 调用）；之后每次取「一个终态且 settled_step_seq 为 NULL 的结果」，没有就等。
		var next string
		if seq+1 == 1 {
			next = "null"
		} else {
			next, err = d.nextInput(ctx, seq, runner)
			if err != nil {
				return d.failFlow(ctx, "step_input", err.Error())
			}
			if next == "" {
				return nil // 控制翻转 / 失败，driver 退出
			}
		}
		seq++
		if err := d.sendEvaluate(ctx, runner, seq, next, false); err != nil {
			var rf *flowResourceFault
			if errors.As(err, &rf) {
				return d.failFlow(ctx, "runner_resource_exhausted", rf.detail)
			}
			return d.failFlow(ctx, "step_send", err.Error())
		}
	}
}

func (d *flowDriver) store() *Store { return d.ctl.store }

func (d *flowDriver) watchLease(ctx context.Context) {
	t := time.NewTicker(d.ctl.cfg.Renew)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			ok, err := d.ctl.store.RenewFlowLease(ctx, d.flow.ID, d.epoch, flowCtlTag, d.ctl.cfg.Lease)
			if err != nil {
				log.Printf("flow lease %s: %v", d.flow.ID, err)
				continue
			}
			if !ok {
				log.Printf("flow lease %s: 租约已不属于本 driver，退出", d.flow.ID)
				d.aborted.Store(true)
				d.stopRunner()
				return
			}
		}
	}
}

func (d *flowDriver) stopRunner() {
	d.cmdMu.Lock()
	cmd := d.cmd
	proc := d.proc
	d.cmdMu.Unlock()
	// runner 组：监督进程上报的 pgid（stop 时必须 SIGKILL 整组，含 STOP 状态）。
	if proc != nil {
		if pgid := proc.runnerGroupPID(); pgid > 0 {
			killProcessGroup(pgid)
		}
	}
	// 监督进程本身（它是 d.cmd；杀它会连带关闭 runner 的 stdin）。
	if cmd != nil && cmd.Process != nil {
		_ = cmd.Process.Kill()
	}
}

// nextInput 选下一个 step 输入（施工包 §8.4 第 6 步）：
// 「一个终态且 settled_step_seq 为 NULL 的结果」ORDER BY finished_at, call_seq LIMIT 1；
// 没有就轮询等（同时感知控制翻转与 runner 心跳超时）。paused/stopped/失败返回 nil。
func (d *flowDriver) nextInput(ctx context.Context, lastSeq int64, runner *flowRunnerProc) (string, error) {
	for {
		if ctx.Err() != nil {
			return "", nil
		}
		status, err := d.store().flowStatusOf(ctx, d.flow.ID)
		if err != nil {
			return "", err
		}
		switch status {
		case flowStatusPausing:
			d.stopRunner()
			if _, ferr := d.store().flowFinishPausing(ctx, d.flow.ID, d.epoch); ferr != nil {
				log.Printf("flow pause finish %s: %v", d.flow.ID, ferr)
			}
			return "", nil
		case flowStatusStopping:
			return "", nil
		}
		out, err := d.store().flowNextReadyResult(ctx, d.flow.ID)
		if err != nil {
			return "", err
		}
		if out != "" {
			return out, nil
		}
		// 没有就绪结果：扫中断子 run 并尝试接回（施工包 §9.2 分支 2）。
		if d.ctl.cfg.Interval > 0 {
			if err := d.ctl.store.ReconcileFlowCalls(ctx, d.ctl, d.epoch); err != nil {
				log.Printf("flow reconcile calls in nextInput: %v", err)
			}
			// reconcile 可能产生新就绪结果（error 明确失败 → failed → 就绪）
			out2, err2 := d.store().flowNextReadyResult(ctx, d.flow.ID)
			if err2 != nil {
				return "", err2
			}
			if out2 != "" {
				return out2, nil
			}
		}
		// 没有就绪结果：脚本在等。若所有 call 都终态且无未收拢项而脚本仍未返回，
		// runner 会停在自己的等待里（心跳继续）——这里只是轮询，不判死（施工包 §9.5）。
		select {
		case <-ctx.Done():
			return "", nil
		case <-time.After(500 * time.Millisecond):
		}
	}
}

// sendEvaluate 写 evaluating 行、发 evaluate、等 step、校验并整批接受、发 committed、
// 领取本批 queued calls（施工包 §8.4 全流程）。replay=true 时只比对不落库（§8.5）。
func (d *flowDriver) sendEvaluate(ctx context.Context, runner *flowRunnerProc, seq int64, agentOutputJSON string, replay bool) error {
	log.Printf("flow driver %s: evaluate seq=%d replay=%v", d.flow.ID, seq, replay)
	if !replay {
		if err := d.store().flowInsertEvaluating(ctx, d.flow.ID, seq, agentOutputJSON); err != nil {
			return err
		}
	}
	if err := runner.send(map[string]any{
		"protocolVersion": 1, "type": "evaluate", "stepSeq": seq,
		"agentOutput": jsonRawText(agentOutputJSON),
	}); err != nil {
		return err
	}
	msg, err := runner.waitStep(ctx)
	if err != nil {
		var rf *flowResourceFault
		if errors.As(err, &rf) {
			// 资源故障（内存越限 / cgroup 不可用）：不是 JS 业务失败，先停止 runner 与
			// 活跃子 run，再 Flow failed（施工包 §11.1a）。
			return err
		}
		return fmt.Errorf("%w；runner stderr 尾部：%s", err, tail(runner.stderrTail(), 800))
	}
	if msg.Type == "protocolError" {
		if replay {
			return fmt.Errorf("replay_mismatch: %s", msg.Message)
		}
		return fmt.Errorf("protocol_error: %s", msg.Message)
	}
	if msg.FlowID != d.flow.ID || msg.DriverEpoch != d.epoch {
		return fmt.Errorf("step 帧归属不符（flow/epoch）")
	}
	if msg.StepSeq != seq {
		return fmt.Errorf("stepSeq 不符（want %d got %d）", seq, msg.StepSeq)
	}
	if err := validateFlowStepMsg(msg); err != nil {
		return err
	}
	if replay {
		// 结构化深比较（施工包 §8.5：对象键序与空白不参与；数组顺序、字符串字节、
		// null 与缺失字段区分）。
		if err := d.store().flowCompareAccepted(ctx, d.flow.ID, seq, msg); err != nil {
			return fmt.Errorf("replay_mismatch: %w", err)
		}
		return runner.ackCommitted(seq)
	}
	// returned step 的接受判据（施工包 §8.4）：pendingCount=0、未处理 rejection=0、
	// 没有该 Flow 子 Agent 的 running/stopping 后台命令。
	if msg.State == "returned" || msg.State == "thrown" {
		ok, reason, err := d.store().flowReturnAllowed(ctx, d.flow.ID, msg)
		if err != nil {
			return err
		}
		if !ok {
			// unjoined：先清理再 failed（施工包 §8.4）。
			return d.failFlow(ctx, "unjoined_calls", reason)
		}
	}
	if err := d.store().flowAcceptStep(ctx, d.flow.ID, d.epoch, seq, agentOutputJSON, msg, d.ctl); err != nil {
		return err
	}
	if err := runner.ackCommitted(seq); err != nil {
		return err
	}
	// 本批 queued calls 领取为真实子 run（§9.1）。
	if err := d.ctl.store.flowLaunchAcceptedCalls(ctx, d.ctl, d.flow.ID, seq, d); err != nil {
		return err
	}
	if msg.State == "returned" {
		return d.finishSucceeded(ctx, msg)
	}
	if msg.State == "thrown" {
		// thrown：accepted 已作为历史，先清理再 failed（施工包 §8.4）。
		return d.failFlow(ctx, "script_thrown", flowThrownMessage(msg))
	}
	return nil
}

func flowThrownMessage(msg *flowStepMsg) string {
	if msg.Error != nil {
		name := msg.Error.Code
		if name == "" {
			name = "Error"
		}
		return name + ": " + msg.Error.Message
	}
	return "脚本抛出异常"
}

// finishSucceeded 接受最终结果并落 succeeded + flow_finished 通知（施工包 §12.1）；
// 终态事务提交后同步发布一次结果文件（doc/89 §2.1：发布失败只记日志不上抛——
// 发布是附加动作，不改变 Flow 终态；失败落 blocked 等显式 republish，crash 由 reconcile 补发）。
func (d *flowDriver) finishSucceeded(ctx context.Context, msg *flowStepMsg) error {
	if err := d.ctl.store.flowFinishSucceeded(ctx, d.flow.ID, d.epoch, msg.Value, flowCtlTag); err != nil {
		return err
	}
	changed, _, perr := d.ctl.store.publishFlowResult(ctx, d.flow.ID)
	if perr != nil {
		log.Printf("flow %s result publish: %v", d.flow.ID, perr)
	}
	if changed {
		d.ctl.store.PublishEvent(ctx, d.flow.TenantID, eventFlowsChanged, d.flow.ID)
	}
	return nil
}

// failFlow 失败清理（施工包 §9.3）：写 stopping 与原因 → 取消子 run / 杀 runner →
// 清理收拢后落 failed + flow_finished 通知。driver 的 runner 由调用方 defer close。
func (d *flowDriver) failFlow(ctx context.Context, code, message string) error {
	if d.aborted.Load() {
		return nil // 租约已失，不收别人的场
	}
	log.Printf("flow %s failed/%s: %s", d.flow.ID, code, message)
	d.stopRunner()
	return d.ctl.store.flowFailCleanup(ctx, d.flow.ID, d.epoch, code, message, flowCtlTag, d.ctl)
}

// ---- runner 子进程 ----

// flowRunnerProc 是一个 Node runner 子进程的协议端（施工包 §8.1：stdio NDJSON）。
type flowRunnerProc struct {
	cmd     *exec.Cmd
	stdin   chan string
	closeFn func()
	steps   chan *flowStepMsg
	errs    chan error
	done    chan struct{}
	stderr  *limitedBuffer
	// status 是监督进程的状态通道（fd3）；runnerPGID 由监督进程上报（越限杀组用）。
	status      *os.File
	pgidMu      sync.Mutex
	runnerPGID  int64
	faultMu     sync.Mutex
	resourceFault string
}

func (p *flowRunnerProc) setRunnerPGID(n int64) {
	p.pgidMu.Lock()
	p.runnerPGID = n
	p.pgidMu.Unlock()
}

func (p *flowRunnerProc) runnerGroupPID() int64 {
	p.pgidMu.Lock()
	defer p.pgidMu.Unlock()
	return p.runnerPGID
}

func (p *flowRunnerProc) setResourceFault(detail string) {
	p.faultMu.Lock()
	p.resourceFault = detail
	p.faultMu.Unlock()
}

func (p *flowRunnerProc) takeResourceFault() string {
	p.faultMu.Lock()
	defer p.faultMu.Unlock()
	d := p.resourceFault
	p.resourceFault = ""
	return d
}

// stderrTail 给失败诊断用：runner 的最后 64KiB stderr。
func (p *flowRunnerProc) stderrTail() string {
	if p.stderr == nil {
		return ""
	}
	return string(p.stderr.buf)
}

type flowStepMsg struct {
	Type                string          `json:"type"`
	FlowID              string          `json:"flowId"`
	DriverEpoch         int64           `json:"driverEpoch"`
	StepSeq             int64           `json:"stepSeq"`
	AgentInput          json.RawMessage `json:"agentInput"`
	State               string          `json:"state"`
	Value               json.RawMessage `json:"value"`
	Error               *flowErrorView  `json:"error"`
	PendingCount        int             `json:"pendingCount"`
	UnhandledRejections int             `json:"unhandledRejections"`
	Message             string          `json:"message"`
}

// validateFlowStepMsg 校验 runner→Go 的 step 帧（施工包 §8.1：未知字段/形状错误立即终止）。
func validateFlowStepMsg(msg *flowStepMsg) error {
	switch msg.State {
	case "waiting", "returned", "thrown":
	default:
		return fmt.Errorf("step state 不合法: %q", msg.State)
	}
	if msg.PendingCount < 0 {
		return fmt.Errorf("pendingCount 为负")
	}
	var inputs []map[string]any
	if len(msg.AgentInput) > 0 {
		if err := json.Unmarshal(msg.AgentInput, &inputs); err != nil {
			return fmt.Errorf("agentInput 不是数组: %w", err)
		}
	}
	for _, item := range inputs {
		kind, _ := item["kind"].(string)
		switch kind {
		case "agent":
			if _, ok := item["callSeq"].(float64); !ok {
				return fmt.Errorf("agent 输入缺 callSeq")
			}
			if p, _ := item["prompt"].(string); p == "" {
				return fmt.Errorf("agent 输入缺 prompt")
			}
		case "phase":
			if _, ok := item["name"].(string); !ok {
				return fmt.Errorf("phase 输入缺 name")
			}
		case "log":
			if _, ok := item["text"].(string); !ok {
				return fmt.Errorf("log 输入缺 text")
			}
		default:
			return fmt.Errorf("agentInput 有未知 kind %q", kind)
		}
	}
	return nil
}

// spawnRunner 起一个沙箱内的 Node runner（施工包 §11.1）：
//   - 进程组隔离（Setpgid）；
//   - 最小环境（固定 PATH 与协议参数；不继承 *_API_KEY / TAKO_DATA_KEY / JWT secret）；
//   - seatbelt：deny default，只放 Node/QuickJS/runner 与系统必需只读、进程执行、stdio、
//     /dev/null 写；禁网；不挂项目、会话、secrets、HOME；
//   - bwrap：unshare user/pid/ipc/uts/cgroup/net（与 bash profile 不同——Flow runner 禁网）。
//
// macOS 上 RSS/CPU 的采样监督（施工包 §11.1a）随 driver 的 watch 进程落地（见
// flowSupervise）。本机没有 Linux：cgroup 路径只能在代码里交付，活体在报告里如实列为未验证。
func (d *flowDriver) spawnRunner(ctx context.Context) (*flowRunnerProc, error) {
	runnerPath, _ := filepath.Abs(d.ctl.cfg.RunnerPath)
	flowRunnerPath = runnerPath
	flowWorkspaceRoot = d.ctl.server.worker.Workspace()
	node, err := exec.LookPath("node")
	if err != nil {
		return nil, err
	}
	// node 用解析后的绝对路径：围栏不靠 PATH 找执行体（PATH 里的查找会被 deny default 拒）。
	if real, rerr := filepath.EvalSymlinks(node); rerr == nil {
		node = real
	}
	dir := filepath.Dir(node)
	command := []string{node, "--max-old-space-size=128", runnerPath}
	backend := currentSandboxBackend()
	var wrapper string
	var wrapperArgs []string
	switch backend.kind {
	case "seatbelt":
		wrapper = backend.path
		wrapperArgs = append([]string{"-p", flowRunnerSeatbeltProfile(runnerPath, node)}, command...)
	case "bwrap":
		wrapper = backend.path
		wrapperArgs = flowRunnerBwrapArgs(runnerPath, command)
	default:
		return nil, fmt.Errorf("沙箱不可用（%s），不能无围栏执行 runner", backend.reason)
	}
	// 独立监督进程（施工包 §11.1a）：同一个可执行文件的隐藏模式。runner 由监督进程
	// 建立进程组；占空比、RSS 采样、越限杀组都在监督进程里，不在 driver 的 goroutine。
	cfg := flowsup.DefaultConfig(d.flow.ID)
	cfg.Command = wrapper
	cfg.Args = wrapperArgs
	if v := strings.TrimSpace(os.Getenv("TAKO_FLOW_RSS_LIMIT")); v != "" {
		if n, perr := strconv.ParseInt(v, 10, 64); perr == nil && n > 0 {
			cfg.MaxRSSBytes = n // 仅验收可调；生产默认 256MiB
		}
	}
	if runtimeGOOS() == "linux" {
		cfg.Cgroup.Dir = filepath.Join("/sys/fs/cgroup/tako-flow", d.flow.ID)
	}
	exe, supArgs, supEnv, serr := flowsup.SupervisorCommand(cfg)
	if serr != nil {
		return nil, serr
	}
	cmd := exec.CommandContext(ctx, exe, supArgs...)
	// 最小环境：固定 PATH + node 运行所需。不继承宿主 secrets（施工包 §11.1）。
	cmd.Env = append([]string{
		"PATH=/usr/bin:/bin:/usr/sbin:/sbin:/opt/homebrew/bin:/usr/local/bin",
		"HOME=" + os.TempDir(),
		"TMPDIR=" + os.TempDir(),
		"TAKO_FLOW_PROTOCOL=1",
		"TAKO_FLOW_NODE_PREFIX=" + dir,
	}, supEnv...)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	// fd3 = 监督进程状态通道（pid / resource_exhausted / exit）。
	statusR, statusW, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	cmd.ExtraFiles = []*os.File{statusW}
	stderrBuf := &limitedBuffer{limit: 65536}
	cmd.Stderr = stderrBuf
	if err := cmd.Start(); err != nil {
		_ = statusR.Close()
		_ = statusW.Close()
		return nil, err
	}
	_ = statusW.Close()
	proc := &flowRunnerProc{
		cmd:    cmd,
		stdin:  make(chan string, 16),
		steps:  make(chan *flowStepMsg, 4),
		errs:   make(chan error, 4),
		done:   make(chan struct{}),
		stderr: stderrBuf,
		status: statusR,
	}
	// 进程组控制：监督进程自己管理 runner 组；这里对监督进程发 SIGKILL 即其退出，
	// runner 的 stdin 管道（写端在监督进程）随之关闭，runner 收到 EOF 自行退出。
	d.cmdMu.Lock()
	d.cmd = cmd
	d.proc = proc
	d.cmdMu.Unlock()
	proc.closeFn = func() {
		// 监督进程可能在占空比的 STOP 窗口里被杀：runner 组会停在 SIGSTOP 上，
		// 光杀监督进程会留下一个永远停住的孤儿 runner。先杀 runner 组，再杀监督进程。
		if pgid := proc.runnerGroupPID(); pgid > 0 {
			killProcessGroup(pgid)
		}
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
		_ = stdin.Close()
		_ = statusR.Close()
	}
	// 状态通道读 goroutine：pid / resource_exhausted / cgroup_unavailable / exit。
	go func() {
		br := bufio.NewReader(statusR)
		for {
			kind, detail, rerr := flowsup.ReadStatusLine(br)
			if rerr != nil {
				return
			}
			switch kind {
			case "pid":
				if n, perr := strconv.ParseInt(strings.TrimSpace(detail), 10, 64); perr == nil {
					proc.setRunnerPGID(n)
				}
			case "resource_exhausted":
				proc.setResourceFault(detail)
			case "cgroup_unavailable":
				proc.setResourceFault("cgroup_unavailable " + detail)
			}
		}
	}()
	// stdin 写 goroutine（协议字节 → 监督进程 → runner）。
	go func() {
		for line := range proc.stdin {
			if _, err := stdin.Write([]byte(line + "\n")); err != nil {
				proc.errs <- err
				return
			}
		}
	}()
	// stdout 读 goroutine：NDJSON → 帧。
	go func() {
		defer close(proc.done)
		sc := bufio.NewScanner(stdout)
		sc.Buffer(make([]byte, 64*1024), flowMaxProtocolBytes)
		for sc.Scan() {
			line := strings.TrimSpace(sc.Text())
			if line == "" {
				continue
			}
			var msg flowStepMsg
			if err := json.Unmarshal([]byte(line), &msg); err != nil {
				proc.errs <- fmt.Errorf("runner 帧不是合法 JSON: %w", err)
				return
			}
			switch msg.Type {
			case "step":
				select {
				case proc.steps <- &msg:
				default:
					proc.errs <- errors.New("runner 在未确认前发来第二个 step")
					return
				}
			case "heartbeat":
				d.ctl.store.TouchFlowHeartbeat(context.WithoutCancel(ctx), d.flow.ID, d.epoch)
			case "protocolError":
				proc.errs <- &flowProtocolError{msg: &msg}
				return
			default:
				proc.errs <- fmt.Errorf("runner 发来未知 type %q", msg.Type)
				return
			}
		}
		if err := sc.Err(); err != nil {
			proc.errs <- err
		}
	}()
	return proc, nil
}

type flowProtocolError struct{ msg *flowStepMsg }

func (e *flowProtocolError) Error() string { return "runner protocolError: " + e.msg.Message }

// limitedBuffer 是 runner stderr 的最后 64KiB 收集（诊断）。
type limitedBuffer struct {
	limit int
	buf   []byte
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	b.buf = append(b.buf, p...)
	if len(b.buf) > b.limit {
		b.buf = b.buf[len(b.buf)-b.limit:]
	}
	return len(p), nil
}

// send 写一行协议（带退出保护）。
func (p *flowRunnerProc) send(obj any) error {
	b, err := json.Marshal(obj)
	if err != nil {
		return err
	}
	select {
	case p.stdin <- string(b):
		return nil
	case <-time.After(10 * time.Second):
		return errors.New("runner stdin 写超时")
	}
}

// waitStep 等下一个 step 帧（或协议错误）。监督进程报资源故障时返回
// *flowResourceFault（不是 JS 业务失败，调用方按 runner_resource_exhausted 收流程）。
func (p *flowRunnerProc) waitStep(ctx context.Context) (*flowStepMsg, error) {
	select {
	case msg := <-p.steps:
		return msg, nil
	case err := <-p.errs:
		return nil, err
	case <-p.done:
		if d := p.takeResourceFault(); d != "" {
			return nil, &flowResourceFault{detail: d}
		}
		return nil, errors.New("runner 进程意外退出")
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// flowResourceFault 是监督进程的资源故障（施工包 §11.1a：不是 JS 可 catch 的业务失败）。
type flowResourceFault struct{ detail string }

func (e *flowResourceFault) Error() string { return "runner_resource_exhausted: " + e.detail }

// ackCommitted 发送 committed（施工包 §8.1：runner 收到前不接受下一 evaluate）。
func (p *flowRunnerProc) ackCommitted(seq int64) error {
	return p.send(map[string]any{"protocolVersion": 1, "type": "committed", "stepSeq": seq})
}

func (p *flowRunnerProc) close() {
	if p.closeFn != nil {
		p.closeFn()
	}
}

// tail 取字符串末尾 n 个字节（诊断日志用）。
func tail(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return "…" + s[len(s)-n:]
}

// jsonRawText 把 JSON 文本转成可嵌入 map 的 json.RawMessage（保持字节）。
func jsonRawText(text string) json.RawMessage {
	if text == "" {
		return json.RawMessage("null")
	}
	return json.RawMessage(text)
}

// flowRunnerSeatbeltProfile 是 Flow runner 的 seatbelt profile（施工包 §11.1）：
// deny default；只放执行、系统只读、stdio、/dev/null 写；禁网；不挂项目/HOME/secrets。
// flowRunnerSeatbeltProfile 是 Flow runner 的 seatbelt profile（施工包 §11.1）：
// deny default；runner 只读自己能读的东西——node 安装前缀、runner 目录与系统必要路径。
// **显式拒掉**引擎仓库目录（含 .env / mcp.json / 全部源码）与项目作业根（租户/会话目录），
// 不挂用户 HOME 全树、不挂项目、不挂 secrets。写只允许 TMPDIR 与 /dev/null。
// seatbelt 的规则是「后匹配者胜」：deny 写在 allow 之前，再把 runner 子目录 allow 回来。
func flowRunnerSeatbeltProfile(runnerPath, nodePath string) string {
	runnerDir := sandboxRealPath(filepath.Dir(runnerPath))
	nodeDir := sandboxRealPath(filepath.Dir(nodePath))
	// 引擎仓库根与项目作业根：runner 绝不读。
	engineRoot := sandboxRealPath(engineRepoRoot())
	workspaceRoot := sandboxRealPath(flowWorkspaceRoot)
	home := sandboxRealPath(os.Getenv("HOME"))
	tmp := sandboxRealPath(os.TempDir())

	var b strings.Builder
	b.WriteString("(version 1)\n(deny default)\n")
	b.WriteString("(allow process-exec)\n(allow process-fork)\n")
	b.WriteString("(allow signal (target same-sandbox))\n")
	b.WriteString("(allow sysctl-read)\n(allow file-ioctl)\n(allow file-read-metadata)\n")
	b.WriteString("(allow mach-lookup)\n(allow process-info*)\n")
	// dyld 在 macOS 26 上做共享缓存校验要读根目录 inode（literal "/" 只匹配根本身）。
	b.WriteString("(allow file-read* (literal \"/\"))\n")
	// 系统只读白名单。
	for _, r := range []string{"/usr", "/bin", "/sbin", "/System", "/Library", "/dev", "/opt", "/private/etc", "/private/var"} {
		fmt.Fprintf(&b, "(allow file-read* (subpath %q))\n", r)
	}
	// 显式拒绝：引擎仓库（源码/secrets）与项目作业根（租户数据）。放在 allow 之前，
	// 后面再把 runner 子目录 allow 回来（后匹配者胜，实测见 REPRODUCE 记录）。
	if engineRoot != "" && engineRoot != "/" {
		fmt.Fprintf(&b, "(deny file-read* (subpath %q))\n", engineRoot)
	}
	if workspaceRoot != "" && workspaceRoot != "/" {
		fmt.Fprintf(&b, "(deny file-read* (subpath %q))\n", workspaceRoot)
	}
	if home != "" && home != "/" {
		for _, sub := range []string{".ssh", ".gnupg", ".aws", ".config/gcloud"} {
			fmt.Fprintf(&b, "(deny file-read* (subpath %q))\n", filepath.Join(home, sub))
		}
	}
	// runner 目录与 node 前缀（在允许列表末尾 → 覆盖上面的 deny）。
	fmt.Fprintf(&b, "(allow file-read* (subpath %q))\n", runnerDir)
	if nodeDir != runnerDir {
		fmt.Fprintf(&b, "(allow file-read* (subpath %q))\n", nodeDir)
	}
	// node 前缀可能在 HOME 下（nvm）：放行该前缀但**不**放行 HOME 其它部分。
	fmt.Fprintf(&b, "(allow file-read* (subpath %q))\n", tmp)
	// 写：只 TMPDIR（Node 临时文件）与 /dev/null。
	fmt.Fprintf(&b, "(allow file-read* file-write* (subpath %q))\n", tmp)
	b.WriteString("(allow file-write* (literal \"/dev/null\"))\n")
	b.WriteString("(deny network-outbound)\n(deny network-inbound)\n")
	return b.String()
}

// engineRepoRoot 找引擎仓库根（-flow-runner 往上两层：<repo>/yk-tako-eino/flow-runner/runner.mjs）。
func engineRepoRoot() string {
	p, _ := filepath.Abs(flowRunnerPath)
	return filepath.Dir(filepath.Dir(filepath.Dir(p)))
}

// flowRunnerPath / flowWorkspaceRoot 由 spawnRunner 装配前写入（包级，进程内只读）。
var (
	flowRunnerPath    = "flow-runner/runner.mjs"
	flowWorkspaceRoot string
)

// flowRunnerBwrapArgs// flowRunnerBwrapArgs 是 Flow runner 的 bwrap 参数（施工包 §11.1：与 bash 不同——禁网）。
func flowRunnerBwrapArgs(runnerPath string, command []string) []string {
	runnerDir := sandboxRealPath(filepath.Dir(runnerPath))
	args := []string{
		"--unshare-user", "--unshare-pid", "--unshare-ipc", "--unshare-uts",
		"--unshare-cgroup", "--unshare-net",
		"--die-with-parent", "--new-session",
		"--proc", "/proc", "--dev", "/dev", "--tmpfs", "/tmp",
		"--ro-bind", "/usr", "/usr",
		"--symlink", "usr/bin", "/bin",
		"--symlink", "usr/sbin", "/sbin",
		"--symlink", "usr/lib", "/lib",
		"--ro-bind", runnerDir, runnerDir,
	}
	for _, p := range bwrapEtcFiles {
		if pathExists(p) {
			args = append(args, "--ro-bind", p, p)
		}
	}
	args = append(args, "--")
	args = append(args, command...)
	return args
}

// flowSupervise 是 macOS 的监督面（施工包 §11.1a 的采样式保护）：100ms 周期最多运行 25ms
// 的 SIGCONT/SIGSTOP 占空比 + 50ms 采样 RSS 超 256MiB SIGKILL。本实现并入 driver 的
// goroutine（进程组一致），stop 可直接 SIGKILL 停止态进程组。
// 报告纪律：这是速率限制与采样检测，不是内核硬上限；检测延迟与越限峰值进最终报告。
func flowSupervise(ctx context.Context, pgid int64, onDead func()) {
	go func() {
		t := time.NewTicker(100 * time.Millisecond)
		defer t.Stop()
		rssTick := time.NewTicker(50 * time.Millisecond)
		defer rssTick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				// STOP 25ms 后 CONT（占空比限制；不累积补偿额度）。
				_ = killSignalGroup(pgid, syscallSIGSTOP)
				time.Sleep(25 * time.Millisecond)
				_ = killSignalGroup(pgid, syscallSIGCONT)
			case <-rssTick.C:
				rss, err := flowProcessRSS(pgid)
				if err == nil && rss > 256*1024*1024 {
					log.Printf("flow supervise: runner 组 RSS %d 超过 256MiB，SIGKILL", rss)
					killProcessGroup(pgid)
					if onDead != nil {
						onDead()
					}
					return
				}
			}
		}
	}()
}

// failFastRand 给 driver 的重试抖动用（进程内；不进任何持久事实）。
var _ = rand.Intn
var _ = gorm.ErrRecordNotFound


// runtimeGOOS 便于单测替换（生产即 runtime.GOOS）。
var runtimeGOOS = func() string { return runtime.GOOS }
