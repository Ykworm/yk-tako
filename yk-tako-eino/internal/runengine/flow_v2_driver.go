package runengine

// 独立 Flow Driver。持久模型由存储适配层转换为这里的快照；Driver 不依赖具体 GORM
// Store，也没有写 Flow 终态的方法。PG 是业务真源，进程句柄只活在当前 Driver 内。

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	jsonschema "github.com/google/jsonschema-go/jsonschema"
	"yk-tako-eino/internal/flowhost"
)

const (
	FlowV2CallQueued      = "queued"
	FlowV2CallRunning     = "running"
	FlowV2CallSucceeded   = "succeeded"
	FlowV2CallFailed      = "failed"
	FlowV2CallInterrupted = "interrupted"
	FlowV2CallCancelled   = "cancelled"

	flowV2MaxConcurrentCalls = 8
	flowV2MaxPromptBytes     = 32 << 10
	flowV2MaxResultBytes     = 256 << 10
)

var (
	ErrFlowDriverOrphaned = errors.New("flow driver owner is gone")
	ErrFlowGroupNotClear  = errors.New("flow process group is not clear")
)

// FlowDriverExecution 是 Claim 后不可变执行快照。FlowRun/FlowExecution/FlowAgentCall
// 的持久模型由其他施工面维护，适配器在本包外完成转换。
type FlowDriverExecution struct {
	ID               string
	FlowID           string
	TenantID         string
	WorkspaceID      string
	AttemptID        string
	BinaryBuildID    string
	DriverInstanceID string
	DriverLeaseEpoch int64
	Script           string
	ArgsJSON         json.RawMessage
	ScriptSHA256     string
	WorkspaceRoot    string
	ExecutionRoot    string
	RuntimePath      string // runtime/flows/<flow>/<execution>
	AllowAgents      []string
	StopIntent       string
}

type FlowDriverControl struct {
	StopIntent string
	KillAfter  time.Time
	OwnerAlive bool
}

type FlowDriverCallRequest struct {
	Seq    int
	Agent  string
	Prompt string
	Key    string
	Label  string
	Phase  string
	Schema json.RawMessage
}

type FlowDriverCall struct {
	ID           string
	ExecutionID  string
	FlowID       string
	TenantID     string
	Seq          int
	AgentName    string
	Prompt       string
	Status       string
	ErrorCode    string
	ErrorMessage string
	ResultPath   string
	ResultSHA256 string
	ResultBytes  int64
	ModelRef     string
	OutputSchema json.RawMessage
	RoleDSN      string // 窄 PG role；只进出生 env，不入日志/API
	CallRoot     string
	ProxySocket  string
}

// FlowDriverStore 的每个写方法都必须带 execution/lease epoch 条件。AcceptCallGroup
// 必须一笔事务完成整组 call、reservation、根链 reserved 与日额度/存储检查；失败不留下半组。
type FlowRuntime interface {
	Ready() error
	Start(context.Context) func()
	Wake(string)
}

const (
	flowUsageKeyTTL         = 7 * 24 * time.Hour
	flowUsageKeyRenewBefore = 24 * time.Hour
)

type FlowDriverStore interface {
	FlowReceiptIngester
	LoadExecution(context.Context, string) (FlowDriverExecution, error)
	RegisterUsageKey(context.Context, string, string, string, time.Time) error
	// ExtendUsageKey 把仍有效的 usage key 的 expires_at 往后推；长任务续期，不换密钥。
	ExtendUsageKey(context.Context, string, string, time.Time) error
	DriverControl(context.Context, string) (FlowDriverControl, error)
	Heartbeat(context.Context, string, int64, map[string]any) error
	RecordCallResource(context.Context, string, int64, string, map[string]any) error
	AcceptCallGroup(context.Context, FlowDriverExecution, []FlowDriverCallRequest) ([]FlowDriverCall, error)
	RejectCallGroup(context.Context, FlowDriverExecution, []FlowDriverCallRequest, string, string) ([]FlowDriverCall, error)
	MarkCallRunning(context.Context, string, int64, string) (bool, error)
	RecordCallStarted(context.Context, string, int64, string, int, int, string, string) error
	FailCallStart(context.Context, string, int64, string, string, string) error
	CancelUnstartedCalls(context.Context, string, int64, []string, string) error
	GetCall(context.Context, string) (FlowDriverCall, error)
	// AuthorizeModelRound 在每次转发前由 PG 校验 call/lease 仍有效且日额度可扣。
	AuthorizeModelRound(context.Context, string, int64, string, string) error
	// RejectCallResult 只允许 Driver 将非 cancelled/interrupted 的运行结果条件改为 interrupted。
	RejectCallResult(context.Context, string, int64, string, string, string) error
	// AttestCallClearance 记录调用进程组已清空；中断调用此时才释放预留。
	AttestCallClearance(context.Context, string, string) error
	CleanupCallRole(context.Context, string) error
	MarkFlowSettling(context.Context, string, string, int64) error
	AppendFlowEvent(context.Context, string, string, string, string, string, map[string]any) error
	FinishExecution(context.Context, FlowDriverExecutionResult) error
}

type FlowDriverExecutionResult struct {
	ExecutionID     string
	FlowID          string
	DriverEpoch     int64
	Status          string // succeeded/failed/interrupted/stopped
	ErrorCode       string
	ErrorMessage    string
	FinalResult     *string
	FinalResultPath string
	ResultPath      string
	ResultSHA256    string
	ResultBytes     int64
}

// FlowProcess 的 Clear 是机械组空检查，不是“发过 kill”就算成功。
type FlowProcess interface {
	PID() int
	PGID() int
	ProcessStart() string
	Resource() (map[string]any, error)
	Wait() error
	Clear() error
	Kill() error
}

type FlowProcessSpec struct {
	Command     string
	Args        []string
	Dir         string
	Env         map[string]string
	ExecutionID string
	CallID      string
	AgentName   string
	// Ticket 在 fork 后、exec 前以真实 PGID 调用；返回值只加入子进程 env。
	Ticket func(pgid int) (string, error)
}

type FlowProcessStarter interface {
	// PrepareExecution 必须先持久化执行根 cgroup/PGID 名册，再允许任何宿主/call 出生。
	PrepareExecution(context.Context, FlowDriverExecution) error
	Start(context.Context, FlowProcessSpec) (FlowProcess, error)
}

// FlowHostExecute/FlowHostProcess 是其他施工面提供的 canonical flowhost 协议消费面。
// 宿主只能经帧请求 call，不能直接 fork 子代理。
type FlowHostExecute = FlowExecuteFrame

type FlowHostProcess interface {
	Frames() <-chan any
	Send(any) error
	Wait() error
	Cancel(string) error
	Kill() error
	Clear() error
}

// RunFlowHost 是脚本宿主消费接口；宿主只能经帧请求 call，不能直接 fork 子代理。
type FlowHostRunner interface {
	Start(context.Context, FlowHostExecute) (FlowHostProcess, error)
}

type FlowModelResolver interface {
	Resolve(context.Context, FlowDriverCall) (FlowModelRouteConfig, error)
}

type FlowDriverConfig struct {
	HeartbeatInterval time.Duration
	ResourceInterval  time.Duration
	StopGrace         time.Duration
	Now               func() time.Time
}

type FlowDriver struct {
	store     FlowDriverStore
	hosts     FlowHostRunner
	processes FlowProcessStarter
	models    FlowModelResolver
	proxies   FlowCallProxyFactory
	config    FlowDriverConfig
}

func NewFlowDriver(store FlowDriverStore, hosts FlowHostRunner, processes FlowProcessStarter, models FlowModelResolver, proxies FlowCallProxyFactory, config FlowDriverConfig) (*FlowDriver, error) {
	if store == nil || hosts == nil || processes == nil || models == nil || proxies == nil {
		return nil, errors.New("flow driver dependencies are incomplete")
	}
	if config.HeartbeatInterval <= 0 {
		config.HeartbeatInterval = 5 * time.Second
	}
	if config.ResourceInterval <= 0 {
		config.ResourceInterval = time.Second
	}
	if config.StopGrace <= 0 {
		config.StopGrace = 10 * time.Second
	}
	if config.Now == nil {
		config.Now = time.Now
	}
	return &FlowDriver{store: store, hosts: hosts, processes: processes, models: models, proxies: proxies, config: config}, nil
}

type flowV2CallRuntime struct {
	call              FlowDriverCall
	process           FlowProcess
	proxy             FlowCallProxy
	group             *flowV2CallGroup
	started           bool
	done              bool
	err               error
	resourceExhausted atomic.Bool
}

type flowV2CallGroup struct {
	requestID string
	seq       int
	calls     []FlowDriverCall
	next      int
	limit     int
	results   map[string]FlowDriverCall
	failed    bool
}

type flowV2DriverState struct {
	driver          *FlowDriver
	ctx             context.Context
	exec            FlowDriverExecution
	usageKey        *FlowHMACReceiptSigner
	usageKeyExpires time.Time
	host            FlowHostProcess
	calls           map[string]*flowV2CallRuntime
	groups          []*flowV2CallGroup
	active          int
	nextSeq         int
	failure         *FlowHostError
	settling        bool
	stopIntent      string
	killAfter       time.Time
	interrupted     bool
	settled         *FlowSettledFrame
	hostDone        chan struct{}
	hostWaitErr     error
	doneCalls       chan *flowV2CallRuntime
	terminalErr     error
	receiptReplayMu sync.Mutex // 同 execution 内串行按 call 重放 spool，避免抢同一行锁
}

func (d *FlowDriver) Run(ctx context.Context, executionID string) error {
	exec, err := d.store.LoadExecution(ctx, executionID)
	if err != nil {
		return err
	}
	if err := validateFlowDriverExecution(exec); err != nil {
		return err
	}
	key, err := NewFlowHMACReceiptSigner("mk_" + flowV2RandomID())
	if err != nil {
		return err
	}
	keyExpires := d.config.Now().Add(flowUsageKeyTTL)
	if err := d.store.RegisterUsageKey(ctx, exec.DriverInstanceID, key.KeyID(), key.SecretHex, keyExpires); err != nil {
		return err
	}
	if err := d.processes.PrepareExecution(ctx, exec); err != nil {
		return fmt.Errorf("prepare execution root: %w", err)
	}
	if err := pauseFlowAcceptanceWindow("root_ready", flowAcceptanceProcessIdentity("driver", &flowAcceptanceSelfProcess{}, exec)); err != nil {
		return err
	}
	state := &flowV2DriverState{
		driver: d, ctx: ctx, exec: exec, usageKey: key, usageKeyExpires: keyExpires,
		calls:      make(map[string]*flowV2CallRuntime),
		stopIntent: exec.StopIntent, hostDone: make(chan struct{}), doneCalls: make(chan *flowV2CallRuntime, flowV2MaxConcurrentCalls),
	}
	if err := state.startHost(); err != nil {
		return err
	}
	defer state.closeProxies()
	if err := state.loop(); err != nil {
		return err
	}
	return state.finish()
}

func validateFlowDriverExecution(exec FlowDriverExecution) error {
	if exec.ID == "" || exec.FlowID == "" || exec.TenantID == "" || exec.AttemptID == "" || exec.BinaryBuildID == "" || exec.DriverInstanceID == "" || exec.DriverLeaseEpoch <= 0 {
		return errors.New("incomplete execution identity")
	}
	if len(exec.Script) > 64<<10 || len(exec.ArgsJSON) > 64<<10 || exec.ScriptSHA256 == "" {
		return errors.New("invalid frozen script")
	}
	sum := sha256.Sum256([]byte(exec.Script))
	if hex.EncodeToString(sum[:]) != exec.ScriptSHA256 {
		return errors.New("script hash mismatch")
	}
	if _, err := flowV2DecodeJSONValue(exec.ArgsJSON, 0); err != nil {
		return fmt.Errorf("invalid args: %w", err)
	}
	if exec.WorkspaceRoot == "" || exec.ExecutionRoot == "" || !filepath.IsAbs(exec.ExecutionRoot) {
		return errors.New("invalid execution roots")
	}
	if filepath.Clean(exec.ExecutionRoot) != filepath.Join(exec.WorkspaceRoot, filepath.FromSlash(exec.RuntimePath)) || !strings.HasPrefix(filepath.ToSlash(exec.RuntimePath), "runtime/flows/") {
		return errors.New("invalid execution roots")
	}
	if err := os.MkdirAll(exec.ExecutionRoot, 0o700); err != nil {
		return err
	}
	return nil
}

func flowV2RandomID() string {
	raw := make([]byte, 16)
	if _, err := rand.Read(raw); err != nil {
		return fmt.Sprintf("%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(raw)
}

func (s *flowV2DriverState) startHost() error {
	var args map[string]any
	if len(s.exec.ArgsJSON) > 0 {
		if err := json.Unmarshal(s.exec.ArgsJSON, &args); err != nil {
			return fmt.Errorf("decode flow args: %w", err)
		}
	}
	host, err := s.driver.hosts.Start(s.ctx, FlowHostExecute{
		V: 1, Op: "execute", FlowID: s.exec.FlowID, ExecutionID: s.exec.ID, AttemptID: s.exec.AttemptID,
		Script: s.exec.Script, Args: args, MaxConcurrentCalls: flowV2MaxConcurrentCalls,
		AllowAgents: s.exec.AllowAgents, ProjectRoot: s.exec.WorkspaceRoot,
	})
	if err != nil {
		return err
	}
	s.host = host
	go func() {
		s.hostWaitErr = host.Wait()
		close(s.hostDone)
	}()
	return nil
}

func (s *flowV2DriverState) loop() error {
	ticker := time.NewTicker(s.driver.config.HeartbeatInterval)
	defer ticker.Stop()
	resourceInterval := s.driver.config.ResourceInterval
	if resourceInterval <= 0 {
		resourceInterval = s.driver.config.HeartbeatInterval
	}
	resourceTicker := time.NewTicker(resourceInterval)
	defer resourceTicker.Stop()
	contextDone := s.ctx.Done()
	frames := s.host.Frames()
	hostDone := s.hostDone
	for {
		if s.hostDone == nil && s.active == 0 && len(s.groups) == 0 {
			// 已有业务失败／终态时交给 finish() 落库；若这里直接 return terminalErr，
			// Run 会跳过 finish，监督器只能贴空壳 driver_exited_abnormally。
			if s.failure != nil || s.settled != nil || s.stopIntent != "" || s.interrupted {
				return nil
			}
			if s.terminalErr != nil {
				return s.terminalErr
			}
			return nil
		}
		select {
		case <-hostDone:
			hostDone = nil
			s.hostDone = nil
			s.drainBufferedHostFrames(&frames)
			s.handleHostExit()
		case frame, ok := <-frames:
			if !ok {
				frames = nil
				// Wait 才是退出证据；通道关闭只表示没有后续帧。
				continue
			}
			if err := s.handleFrame(frame); err != nil {
				s.fail("host_protocol", err.Error())
				_ = s.driver.store.AppendFlowEvent(s.ctx, s.exec.FlowID, s.exec.ID, "", "driver_error", "host frame rejected", map[string]any{"code": "host_protocol", "message": err.Error()})
				if s.active == 0 && len(s.groups) == 0 {
					if killErr := s.host.Kill(); killErr != nil {
						s.terminalErr = errors.Join(s.terminalErr, fmt.Errorf("kill host after frame rejection: %w", killErr))
					}
				}
			}
		case rt := <-s.doneCalls:
			s.completeCall(rt)
		case <-ticker.C:
			if err := s.tick(); err != nil && !errors.Is(err, ErrFlowDriverOrphaned) {
				return err
			}
		case <-resourceTicker.C:
			if err := s.sampleResources(); err != nil && !errors.Is(err, ErrFlowDriverOrphaned) {
				return err
			}
		case <-contextDone:
			contextDone = nil
			// 正常发版由 PG 排空意图控制；Context 取消表示父进程要求结束，不能继续烧额度。
			if s.terminalErr == nil {
				s.terminalErr = ErrFlowDriverOrphaned
			}
			s.fail("driver_down", "driver context cancelled")
			s.cancelPending("driver_down")
			s.killAll()
			_ = s.host.Kill()
		}
	}
}

// drainBufferedHostFrames 收掉 host 退出后仍压在 frames 缓冲里的帧。调用前提是
// host.Wait() 已返回：帧泵此刻必然已把全部帧推进缓冲并关闭通道，收完缓冲自然
// 结束，不会阻塞。不先收的话，select 在 hostDone 与就绪帧之间随机挑选，缓冲里
// 的 settled 帧会被漏读，host 已写出的执行结果被误报成 host_protocol
// （2026-11-28 两次线上实例）。host 已退出，这里不再补 Kill；被拒帧的失败语义
// 与主循环保持一致。
func (s *flowV2DriverState) drainBufferedHostFrames(frames *<-chan any) {
	for *frames != nil {
		frame, ok := <-*frames
		if !ok {
			*frames = nil
			return
		}
		if err := s.handleFrame(frame); err != nil {
			s.fail("host_protocol", err.Error())
			_ = s.driver.store.AppendFlowEvent(s.ctx, s.exec.FlowID, s.exec.ID, "", "driver_error", "host frame rejected", map[string]any{"code": "host_protocol", "message": err.Error()})
		}
	}
}

func (s *flowV2DriverState) handleHostExit() {
	if s.hostWaitErr != nil {
		s.killAll()
		s.fail("host_protocol", s.hostWaitErr.Error())
	}
	if s.failure == nil && s.settled == nil {
		s.fail("host_protocol", "host exited without a settled frame")
	}
}

func (s *flowV2DriverState) tick() error {
	control, err := s.driver.store.DriverControl(s.ctx, s.exec.ID)
	if err != nil {
		return err
	}
	if !control.OwnerAlive {
		if s.terminalErr == nil {
			s.terminalErr = ErrFlowDriverOrphaned
		}
		s.fail("driver_down", "driver owner is gone")
		s.cancelPending("driver_down")
		s.killAll()
		_ = s.host.Kill()
		return ErrFlowDriverOrphaned
	}
	if err := s.driver.store.Heartbeat(s.ctx, s.exec.ID, s.exec.DriverLeaseEpoch, map[string]any{"activeCalls": s.active}); err != nil {
		return err
	}
	if err := s.renewUsageKeyIfNeeded(); err != nil {
		return err
	}
	if control.StopIntent != "" && control.StopIntent != s.stopIntent {
		s.stopIntent = control.StopIntent
		s.killAfter = control.KillAfter
		if s.killAfter.IsZero() {
			s.killAfter = s.driver.config.Now().Add(s.driver.config.StopGrace)
		}
		if err := s.host.Cancel("user_stop"); err != nil {
			s.terminalErr = errors.Join(s.terminalErr, fmt.Errorf("send host cancel: %w", err))
		}
		s.cancelPending("user_stop")
	}
	if s.stopIntent != "" && !s.driver.config.Now().Before(s.killAfter) {
		s.killAll()
	}
	return nil
}

func (s *flowV2DriverState) renewUsageKeyIfNeeded() error {
	if s.usageKey == nil || s.usageKeyExpires.IsZero() {
		return nil
	}
	now := s.driver.config.Now()
	if s.usageKeyExpires.Sub(now) > flowUsageKeyRenewBefore {
		return nil
	}
	next := now.Add(flowUsageKeyTTL)
	if !next.After(s.usageKeyExpires) {
		return nil
	}
	if err := s.driver.store.ExtendUsageKey(s.ctx, s.exec.DriverInstanceID, s.usageKey.KeyID(), next); err != nil {
		return fmt.Errorf("extend usage key: %w", err)
	}
	s.usageKeyExpires = next
	return nil
}

func (s *flowV2DriverState) sampleResources() error {
	aggregate := map[string]any{"memoryBytes": int64(0), "pids": int64(0), "cpuUsageUsec": int64(0), "activeCalls": 0}
	add := func(snapshot map[string]any) {
		for _, key := range []string{"memoryBytes", "pids", "cpuUsageUsec"} {
			if value, ok := snapshot[key].(int64); ok {
				aggregate[key] = aggregate[key].(int64) + value
			}
		}
	}
	for _, rt := range s.calls {
		if !rt.started || rt.done {
			continue
		}
		snapshot, err := rt.process.Resource()
		if err != nil {
			_ = s.driver.store.AppendFlowEvent(s.ctx, s.exec.FlowID, s.exec.ID, rt.call.ID, "resource_sample_error", "call resource snapshot unavailable", nil)
			continue
		}
		add(snapshot)
		aggregate["activeCalls"] = aggregate["activeCalls"].(int) + 1
		if err := s.driver.store.RecordCallResource(s.ctx, s.exec.ID, s.exec.DriverLeaseEpoch, rt.call.ID, snapshot); err != nil {
			return err
		}
		if flowResourceExceeded(snapshot) && !rt.resourceExhausted.Swap(true) {
			rejectErr := s.driver.store.RejectCallResult(s.ctx, s.exec.ID, s.exec.DriverLeaseEpoch, rt.call.ID,
				"resource_exhausted", "call process group exceeded its memory limit")
			if err := rt.process.Kill(); err != nil {
				return errors.Join(rejectErr, err, fmt.Errorf("kill resource-limited call %s: %w", rt.call.ID, err))
			}
			if rejectErr != nil {
				return rejectErr
			}
		}
	}
	if host, ok := s.host.(interface {
		Resource() (map[string]any, error)
	}); ok && s.hostDone != nil {
		snapshot, err := host.Resource()
		if err != nil {
			_ = s.driver.store.AppendFlowEvent(s.ctx, s.exec.FlowID, s.exec.ID, "", "resource_sample_error", "host resource snapshot unavailable", nil)
		} else {
			add(snapshot)
			if flowResourceExceeded(snapshot) {
				s.fail("resource_exhausted", "script host exceeded its memory limit")
				if err := s.host.Kill(); err != nil {
					return err
				}
			}
		}
	}
	executionResource, err := flowExecutionResource(aggregate)
	if err != nil {
		_ = s.driver.store.AppendFlowEvent(s.ctx, s.exec.FlowID, s.exec.ID, "", "resource_sample_error", "execution resource snapshot unavailable", nil)
	} else {
		executionResource["activeCalls"] = aggregate["activeCalls"]
		aggregate = executionResource
	}
	aggregate["sampledAt"] = s.driver.config.Now().UTC().Format(time.RFC3339Nano)
	return s.driver.store.Heartbeat(s.ctx, s.exec.ID, s.exec.DriverLeaseEpoch, aggregate)
}

func (s *flowV2DriverState) handleFrame(frame any) error {
	switch f := frame.(type) {
	case *FlowReadyFrame:
		if f.V != 1 || f.PID <= 0 || f.ScriptSHA256 != s.exec.ScriptSHA256 {
			return errors.New("invalid host ready frame")
		}
		return nil
	case *FlowPhaseFrame:
		if f.V != 1 || f.RequestID == "" || f.Name == "" || len(f.Name) > 256 {
			return errors.New("invalid phase frame")
		}
		return s.driver.store.AppendFlowEvent(s.ctx, s.exec.FlowID, s.exec.ID, "", "phase_changed", f.Name, map[string]any{"requestId": f.RequestID})
	case *FlowLogFrame:
		if f.V != 1 || f.RequestID == "" || len(f.Text) > 8192 {
			return errors.New("invalid log frame")
		}
		return s.driver.store.AppendFlowEvent(s.ctx, s.exec.FlowID, s.exec.ID, "", "log", f.Text, map[string]any{"requestId": f.RequestID})
	case *FlowCallFrame:
		return s.acceptFrame(f)
	case *FlowSettledFrame:
		if s.settled != nil {
			return errors.New("duplicate settled frame")
		}
		if f.V != 1 || f.RequestID == "" || f.Status != "succeeded" && f.Status != "failed" {
			return errors.New("invalid settled frame")
		}
		if f.Status == "failed" && (f.Error == nil || f.Error.Code == "" || f.ResultPath != "") {
			return errors.New("invalid settled failure")
		}
		if f.Status == "succeeded" && (f.Error != nil || f.ResultPath == "") {
			return errors.New("invalid settled success")
		}
		copy := *f
		s.settled = &copy
		if f.Status == "failed" {
			s.fail(f.Error.Code, f.Error.Message)
		}
	case *FlowCancelAckFrame:
		return s.driver.store.AppendFlowEvent(s.ctx, s.exec.FlowID, s.exec.ID, "", "log", "host acknowledged cancel", map[string]any{"requestId": f.RequestID})
	default:
		return fmt.Errorf("unexpected host frame %T", frame)
	}
	return nil
}

func (s *flowV2DriverState) acceptFrame(frame *FlowCallFrame) error {
	if s.failure != nil || s.stopIntent != "" || s.settling {
		return errors.New("no new calls after failure, stop, or settling")
	}
	if frame.RequestID == "" || frame.Seq <= s.nextSeq || frame.Concurrency < 1 || frame.Concurrency > flowV2MaxConcurrentCalls {
		return errors.New("invalid call frame")
	}
	requests := make([]FlowDriverCallRequest, 0, len(frame.Items)+1)
	if len(frame.Items) == 0 {
		if frame.Seq < 1 || len(frame.Prompt) == 0 || len(frame.Prompt) > flowV2MaxPromptBytes {
			return errors.New("invalid direct call")
		}
		frame.Concurrency = 1
		requests = append(requests, FlowDriverCallRequest{Seq: frame.Seq, Agent: frame.Agent, Prompt: frame.Prompt, Key: frame.Key, Label: frame.Label, Schema: frame.Schema})
	} else {
		if len(frame.Items) > flowV2MaxConcurrentCalls || frame.Prompt != "" {
			return errors.New("invalid call group")
		}
		for i, item := range frame.Items {
			if item.Seq != frame.Seq+i || len(item.Prompt) == 0 || len(item.Prompt) > flowV2MaxPromptBytes {
				return errors.New("invalid call group item")
			}
			requests = append(requests, FlowDriverCallRequest{Seq: item.Seq, Agent: frame.Agent, Prompt: item.Prompt, Key: item.Key, Label: item.Label, Schema: item.Schema})
		}
	}
	if len(requests) == 0 || s.active+len(requests) > flowV2MaxConcurrentCalls {
		return errors.New("call group exceeds concurrency")
	}
	if !flowV2AllowedAgent(s.exec.AllowAgents, frame.Agent) {
		return errors.New("agent is not allowed")
	}
	var calls []FlowDriverCall
	var err error
	if len(frame.Schema) > 0 {
		if _, schemaErr := compileFlowOutputSchema(frame.Schema); schemaErr != nil {
			s.fail("output_schema_invalid", schemaErr.Error())
			calls, err = s.driver.store.RejectCallGroup(s.ctx, s.exec, requests, "output_schema_invalid", schemaErr.Error())
		} else {
			calls, err = s.driver.store.AcceptCallGroup(s.ctx, s.exec, requests)
		}
	} else {
		calls, err = s.driver.store.AcceptCallGroup(s.ctx, s.exec, requests)
	}
	if err != nil {
		return err
	}
	if len(calls) != len(requests) {
		return errors.New("store returned a partial call group")
	}
	s.nextSeq = requests[len(requests)-1].Seq
	group := &flowV2CallGroup{requestID: frame.RequestID, seq: frame.Seq, calls: calls, limit: frame.Concurrency, results: make(map[string]FlowDriverCall)}
	s.groups = append(s.groups, group)
	for i := range calls {
		rt := &flowV2CallRuntime{call: calls[i], group: group}
		s.calls[calls[i].ID] = rt
		if err := s.host.Send(&FlowAcceptedFrame{V: 1, Op: "accepted", RequestID: group.requestID, CallID: calls[i].ID, Seq: calls[i].Seq}); err != nil {
			s.terminalErr = errors.Join(s.terminalErr, fmt.Errorf("acknowledge call group: %w", err))
			s.fail("driver_down", err.Error())
			return err
		}
		if calls[i].Status != FlowV2CallQueued {
			group.results[calls[i].ID] = calls[i]
			if calls[i].Status != FlowV2CallSucceeded {
				group.failed = true
			}
		}
	}
	if group.failed {
		for _, call := range calls {
			if call.Status != FlowV2CallSucceeded && call.ErrorCode != "" {
				s.fail(call.ErrorCode, call.ErrorMessage)
				break
			}
		}
		s.cancelGroupPending(group, "upstream_failure")
		s.maybeCompleteGroup(group)
		return nil
	}
	s.startGroup(group)
	return nil
}

func (s *flowV2DriverState) startGroup(group *flowV2CallGroup) {
	for s.active < group.limit && group.next < len(group.calls) && !group.failed && s.failure == nil && s.stopIntent == "" && !s.settling {
		rt := s.calls[group.calls[group.next].ID]
		group.next++
		if !s.startCall(rt) {
			group.failed = true
			if !rt.started {
				group.results[rt.call.ID] = rt.call
			}
			s.cancelGroupPending(group, "upstream_failure")
		}
	}
	s.maybeCompleteGroup(group)
}

func (s *flowV2DriverState) startCall(rt *flowV2CallRuntime) bool {
	ok, err := s.driver.store.MarkCallRunning(s.ctx, s.exec.ID, s.exec.DriverLeaseEpoch, rt.call.ID)
	if err != nil || !ok {
		if err == nil {
			err = errors.New("call is no longer startable")
		}
		rt.call.Status, rt.call.ErrorCode, rt.call.ErrorMessage = FlowV2CallCancelled, "cancelled", err.Error()
		s.fail("cancelled", err.Error())
		if cancelErr := s.driver.store.CancelUnstartedCalls(s.ctx, s.exec.ID, s.exec.DriverLeaseEpoch, []string{rt.call.ID}, "cancelled"); cancelErr != nil {
			s.terminalErr = errors.Join(s.terminalErr, fmt.Errorf("cancel unstarted call: %w", cancelErr))
		}
		return false
	}
	if rt.call.RoleDSN == "" || rt.call.CallRoot == "" || rt.call.ProxySocket == "" {
		s.failCallStart(rt, "agent_unavailable", "incomplete call birth bundle")
		return false
	}
	cleanCallRoot := filepath.Clean(rt.call.CallRoot)
	rel, err := filepath.Rel(filepath.Join(s.exec.ExecutionRoot, "calls"), cleanCallRoot)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		s.failCallStart(rt, "agent_unavailable", "invalid call root")
		return false
	}
	if err := os.MkdirAll(filepath.Join(cleanCallRoot, "home"), 0o700); err != nil {
		s.failCallStart(rt, "agent_unavailable", err.Error())
		return false
	}
	if err := os.MkdirAll(filepath.Join(cleanCallRoot, "tmp"), 0o700); err != nil {
		s.failCallStart(rt, "agent_unavailable", err.Error())
		return false
	}
	route, err := s.driver.models.Resolve(s.ctx, rt.call)
	if err != nil {
		s.failCallStart(rt, "agent_unavailable", err.Error())
		return false
	}
	issuer, err := NewFlowTicketIssuer()
	if err != nil {
		s.failCallStart(rt, "agent_unavailable", err.Error())
		return false
	}
	route.TenantID, route.CallID, route.ExecutionID = s.exec.TenantID, rt.call.ID, s.exec.ID
	route.ReceiptSigner, route.ReceiptIngester, route.ExecutionRoot = s.usageKey, s.driver.store, s.exec.ExecutionRoot
	// Driver 按安全设计不继承引擎的 stdout/stderr；代理报错不接事件面就永远无证据可查。
	route.OnError = func(err error) {
		_ = s.driver.store.AppendFlowEvent(s.ctx, s.exec.FlowID, s.exec.ID, rt.call.ID, "log", "proxy: "+err.Error(), nil)
	}
	route.OnReceiptSpooled = func(receipt FlowModelUsageReceipt) error {
		if rt.call.Seq != 2 {
			return nil
		}
		identity := flowAcceptanceProcessIdentity("agent", rt.process, s.exec)
		identity.SpoolPath = flowAcceptanceSpoolPath(s.exec.ExecutionRoot, rt.call.ID, receipt.RoundNo, receipt)
		return pauseFlowAgentAcceptanceWindow("post_model_spool", identity)
	}
	route.CallRoot = cleanCallRoot
	route.ProxyAliasRoot, err = flowProxyAliasRoot()
	if err != nil {
		s.failCallStart(rt, "agent_unavailable", err.Error())
		return false
	}
	route.AuthorizeRound = func(ctx context.Context, _ string) error {
		return s.driver.store.AuthorizeModelRound(ctx, s.exec.ID, s.exec.DriverLeaseEpoch, rt.call.ID, rt.call.ModelRef)
	}
	proxy, err := s.driver.proxies(route)
	if err != nil {
		s.failCallStart(rt, "agent_unavailable", err.Error())
		return false
	}
	rt.proxy = proxy
	rt.call.CallRoot = cleanCallRoot
	rt.call.ProxySocket = proxy.Path()
	env := map[string]string{
		"PATH": "/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin", "LANG": "C.UTF-8", "LC_ALL": "C.UTF-8",
		"HOME": filepath.Join(rt.call.CallRoot, "home"), "TMPDIR": filepath.Join(rt.call.CallRoot, "tmp"),
		"TAKO_FLOW_CALL_ID": rt.call.ID, "TAKO_FLOW_EXECUTION_ID": s.exec.ID,
		"TAKO_FLOW_BOOTSTRAP_DSN": rt.call.RoleDSN, "TAKO_FLOW_WORKSPACE_ROOT": s.exec.WorkspaceRoot,
		"TAKO_FLOW_CALL_ROOT": rt.call.CallRoot, "TAKO_FLOW_PROXY_SOCKET": rt.call.ProxySocket,
		"TAKO_FLOW_PROXY_ROOT": filepath.Dir(rt.call.ProxySocket),
		"TAKO_FLOW_AGENT_NAME": rt.call.AgentName,
	}
	var ticket string
	probeSecret, err := flowSandboxProbeTicketSecret()
	if err == nil {
		err = publishFlowSandboxProbeKey(rt.call.ID, probeSecret)
	}
	process, err := s.driver.processes.Start(s.ctx, FlowProcessSpec{
		Command: rt.call.AgentName, Dir: rt.call.CallRoot, Env: env,
		ExecutionID: s.exec.ID, CallID: rt.call.ID, AgentName: rt.call.AgentName,
		Ticket: func(pgid int) (string, error) {
			identity := FlowTicketIdentity{TenantID: s.exec.TenantID, CallID: rt.call.ID, ExecutionID: s.exec.ID, PGID: pgid, Nonce: flowV2RandomID(), ProbeSecret: probeSecret}
			ticket, err = issuer.Issue(identity)
			if err != nil {
				return "", err
			}
			if err := proxy.BindProcessGroup(pgid); err != nil {
				return "", err
			}
			return ticket, nil
		},
	})
	if err != nil {
		_ = proxy.Revoke()
		_ = proxy.Close()
		s.failCallStart(rt, "agent_unavailable", err.Error())
		return false
	}
	rt.process, rt.started, rt.call.Status = process, true, FlowV2CallRunning
	s.active++
	// 只有 Start() 成功后才转 reserved->count，并记录真实 PID/start 身份。
	if err := s.driver.store.RecordCallStarted(s.ctx, s.exec.ID, s.exec.DriverLeaseEpoch, rt.call.ID, process.PID(), process.PGID(), process.ProcessStart(), ticket); err != nil {
		s.fail("driver_down", err.Error())
		_ = process.Kill()
	}
	go s.waitCall(rt)
	if rt.call.Seq == 2 {
		for _, window := range []string{"agent_running", "driver_running", "host_running"} {
			role := strings.TrimSuffix(window, "_running")
			var target flowAcceptanceProcessIdentitySource = rt.process
			if role == "host" {
				host, ok := s.host.(flowAcceptanceProcessIdentitySource)
				if !ok {
					s.fail("acceptance_hook", "Flow Host does not expose process identity")
					_ = rt.process.Kill()
					return false
				}
				target = host
			} else if role == "driver" {
				target = &flowAcceptanceSelfProcess{}
			}
			if err := pauseFlowAcceptanceWindow(window, flowAcceptanceProcessIdentity(role, target, s.exec)); err != nil {
				s.fail("acceptance_hook", err.Error())
				switch role {
				case "agent":
					_ = rt.process.Kill()
				case "host":
					_ = s.host.Kill()
				}
				return false
			}
		}
	}
	return true
}

func (s *flowV2DriverState) failCallStart(rt *flowV2CallRuntime, code, message string) {
	rt.call.Status, rt.call.ErrorCode, rt.call.ErrorMessage = FlowV2CallFailed, code, message
	if err := s.driver.store.FailCallStart(s.ctx, s.exec.ID, s.exec.DriverLeaseEpoch, rt.call.ID, code, message); err != nil {
		s.terminalErr = errors.Join(s.terminalErr, fmt.Errorf("fail call start: %w", err))
	} else {
		cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(s.ctx), 5*time.Second)
		_ = s.driver.store.CleanupCallRole(cleanupCtx, rt.call.ID)
		cancel()
	}
	s.fail(code, message)
}

func (s *flowV2DriverState) waitCall(rt *flowV2CallRuntime) {
	// Wait 不吃收尾预算：进程退出后再起 cleanupCtx（doc/98 第 0 节）。
	waitErr := rt.process.Wait()
	if snapshot, resourceErr := rt.process.Resource(); resourceErr == nil {
		if kills, ok := snapshot["oomKills"].(int64); ok && kills > 0 {
			rt.resourceExhausted.Store(true)
		}
	}
	_ = rt.proxy.Revoke()
	if err := rt.process.Clear(); err != nil {
		rt.err = errors.Join(rt.err, err)
		s.doneCalls <- rt
		return
	}
	// 清理不能随 Driver 的取消上下文一起失效；只做已启动进程的收尾，不重启、不续跑。
	cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(s.ctx), 30*time.Second)
	defer cancel()
	if waitErr != nil {
		if s.usageKey == nil {
			rt.err = errors.Join(rt.err, errors.New("flow usage key is unavailable for receipt replay"))
		} else {
			s.receiptReplayMu.Lock()
			replayErr := ReplayFlowReceiptSpoolForCall(cleanupCtx, s.exec.ExecutionRoot, rt.call.ID, s.usageKey.KeyID(), s.usageKey.SecretHex, s.driver.store)
			s.receiptReplayMu.Unlock()
			if replayErr != nil {
				// 不提前 return：仍要读 call 行业务终态，避免 Replay 失败盖掉 agent_failed。
				rt.err = errors.Join(rt.err, fmt.Errorf("cleanup replay: %w", replayErr))
				_ = s.driver.store.AppendFlowEvent(cleanupCtx, s.exec.FlowID, s.exec.ID, rt.call.ID, "cleanup_warning", "receipt spool replay failed", map[string]any{"error": replayErr.Error()})
			}
		}
	}
	call, err := s.driver.store.GetCall(cleanupCtx, rt.call.ID)
	if err != nil {
		rt.err = errors.Join(rt.err, fmt.Errorf("cleanup get_call: %w", err))
		s.doneCalls <- rt
		return
	}
	if waitErr != nil && call.Status != FlowV2CallInterrupted && call.Status != FlowV2CallCancelled {
		// 子代理已自写 failed/succeeded 时不要用「进程非 0 退出」覆盖业务终态。
		if call.Status == FlowV2CallRunning {
			code, message := "agent_error", "agent process was terminated before a clean exit"
			if rt.resourceExhausted.Load() {
				code, message = "resource_exhausted", "call process group exceeded its memory limit"
			}
			if err := s.driver.store.RejectCallResult(cleanupCtx, s.exec.ID, s.exec.DriverLeaseEpoch, rt.call.ID, code, message); err != nil {
				rt.err = errors.Join(rt.err, fmt.Errorf("cleanup reject: %w", err))
			}
			call, _ = s.driver.store.GetCall(cleanupCtx, rt.call.ID)
		}
	} else if waitErr == nil && call.Status == FlowV2CallRunning {
		if err := s.driver.store.RejectCallResult(cleanupCtx, s.exec.ID, s.exec.DriverLeaseEpoch, rt.call.ID, "result_missing", "agent exited without a business result"); err != nil {
			rt.err = errors.Join(rt.err, fmt.Errorf("cleanup reject: %w", err))
		}
		call, _ = s.driver.store.GetCall(cleanupCtx, rt.call.ID)
	} else if waitErr == nil && call.Status == FlowV2CallSucceeded {
		if err := validateFlowCallResult(s.exec, call); err != nil {
			if rejectErr := s.driver.store.RejectCallResult(cleanupCtx, s.exec.ID, s.exec.DriverLeaseEpoch, rt.call.ID, "result_invalid", err.Error()); rejectErr != nil {
				rt.err = errors.Join(rt.err, fmt.Errorf("cleanup reject: %w", rejectErr))
			}
			call, _ = s.driver.store.GetCall(cleanupCtx, rt.call.ID)
		}
	}
	rt.call = call
	if err := s.driver.store.AttestCallClearance(cleanupCtx, s.exec.ID, rt.call.ID); err != nil {
		rt.err = errors.Join(rt.err, fmt.Errorf("cleanup attest: %w", err))
	} else {
		_ = s.driver.store.CleanupCallRole(cleanupCtx, rt.call.ID)
	}
	s.doneCalls <- rt
}

func (s *flowV2DriverState) completeCall(rt *flowV2CallRuntime) {
	rt.done = true
	s.active--
	rt.group.results[rt.call.ID] = rt.call
	if rt.call.Status == FlowV2CallInterrupted {
		s.interrupted = true
	}
	businessFailed := rt.call.Status != FlowV2CallSucceeded
	if businessFailed {
		rt.group.failed = true
		code, message := rt.call.ErrorCode, rt.call.ErrorMessage
		if code == "" {
			code, message = "agent_error", "call did not succeed"
		}
		s.fail(code, message)
		s.cancelGroupPending(rt.group, "upstream_failure")
	}
	if rt.err != nil {
		s.terminalErr = errors.Join(s.terminalErr, rt.err)
		// 已有业务失败时，收尾错误只留 terminalErr／事件，不盖成 driver_down（doc/98 第 2 节）。
		if !businessFailed {
			s.fail("driver_down", rt.err.Error())
		}
	}
	s.startGroup(rt.group)
}

func (s *flowV2DriverState) cancelGroupPending(group *flowV2CallGroup, reason string) {
	var ids []string
	for group.next < len(group.calls) {
		call := group.calls[group.next]
		ids = append(ids, call.ID)
		rt := s.calls[call.ID]
		rt.done = true
		rt.call.Status = FlowV2CallCancelled
		group.results[call.ID] = rt.call
		group.next++
	}
	if len(ids) > 0 {
		if err := s.driver.store.CancelUnstartedCalls(s.ctx, s.exec.ID, s.exec.DriverLeaseEpoch, ids, reason); err != nil {
			s.terminalErr = errors.Join(s.terminalErr, fmt.Errorf("cancel queued calls: %w", err))
		}
	}
}

func (s *flowV2DriverState) cancelPending(reason string) {
	groups := append([]*flowV2CallGroup(nil), s.groups...)
	for _, group := range groups {
		s.cancelGroupPending(group, reason)
	}
	for _, group := range groups {
		s.maybeCompleteGroup(group)
	}
}

func (s *flowV2DriverState) maybeCompleteGroup(group *flowV2CallGroup) {
	if group.next < len(group.calls) {
		return
	}
	for _, call := range group.calls {
		if _, ok := group.results[call.ID]; !ok {
			return
		}
	}
	for i, candidate := range s.groups {
		if candidate == group {
			s.groups = append(s.groups[:i], s.groups[i+1:]...)
			break
		}
	}
	// Host 按输入位置逐枪消费结果；一组只发一个汇总帧会被它判为协议错误。
	for _, call := range group.calls {
		result := group.results[call.ID]
		frame := &FlowCallResultFrame{
			V: 1, Op: "call_result", RequestID: group.requestID, CallID: call.ID,
			Seq: call.Seq, Value: json.RawMessage("null"),
		}
		if result.Status == FlowV2CallSucceeded {
			frame.Status = FlowV2CallSucceeded
			frame.ResultPath = result.ResultPath
		} else {
			frame.Status = FlowV2CallFailed
			code, message := result.ErrorCode, result.ErrorMessage
			if code == "" {
				code, message = "upstream_failure", "调用组未全部成功"
			}
			frame.Error = &FlowHostError{Code: code, Message: message}
		}
		if err := s.host.Send(frame); err != nil {
			s.terminalErr = errors.Join(s.terminalErr, fmt.Errorf("send call result: %w", err))
			s.fail("driver_down", err.Error())
			return
		}
	}
}

func (s *flowV2DriverState) fail(code, message string) {
	if s.failure != nil {
		return
	}
	if code == "" {
		code = "agent_error"
	}
	if message == "" {
		message = code
	}
	s.failure = &FlowHostError{Code: code, Message: message}
	if !s.settling {
		s.settling = true
		if err := s.driver.store.MarkFlowSettling(s.ctx, s.exec.FlowID, s.exec.ID, s.exec.DriverLeaseEpoch); err != nil {
			s.terminalErr = errors.Join(s.terminalErr, fmt.Errorf("mark settling: %w", err))
			s.failure.Message += "; settling update failed"
		}
	}
	if s.host != nil {
		if err := s.host.Cancel(code); err != nil {
			s.terminalErr = errors.Join(s.terminalErr, fmt.Errorf("cancel host after failure: %w", err))
		}
	}
	s.cancelPending("upstream_failure")
}

func (s *flowV2DriverState) killAll() {
	for _, rt := range s.calls {
		if rt.started && !rt.done {
			if err := rt.process.Kill(); err != nil {
				s.terminalErr = errors.Join(s.terminalErr, fmt.Errorf("kill call %s: %w", rt.call.ID, err))
			}
		}
	}
}

func (s *flowV2DriverState) closeProxies() {
	for _, rt := range s.calls {
		if rt.proxy != nil {
			_ = rt.proxy.Revoke()
			_ = rt.proxy.Close()
		}
	}
}

func (s *flowV2DriverState) finish() error {
	if s.hostDone != nil {
		return errors.New("host has not exited")
	}
	if err := s.host.Clear(); err != nil {
		return err
	}
	for _, rt := range s.calls {
		if rt.started && !rt.done {
			return errors.New("call has not finished")
		}
	}
	status, code, message := "failed", "host_protocol", "host did not complete successfully"
	if s.interrupted {
		status, code, message = FlowV2CallInterrupted, "driver_down", "execution was interrupted"
	}
	if s.stopIntent != "" && !s.interrupted {
		status, code, message = "stopped", "cancelled", "execution was stopped"
	}
	var final *string
	var finalPath, resultPath string
	if s.failure == nil && s.stopIntent == "" && s.settled != nil && s.settled.Status == "succeeded" {
		for _, rt := range s.calls {
			call, err := s.driver.store.GetCall(s.ctx, rt.call.ID)
			if err != nil {
				s.terminalErr = errors.Join(s.terminalErr, err)
				s.fail("driver_down", err.Error())
				break
			}
			if call.Status != FlowV2CallSucceeded {
				s.fail("result_missing", "not all calls succeeded")
				break
			}
		}
	}
	if s.failure == nil && s.stopIntent == "" && s.settled != nil && s.settled.Status == "succeeded" {
		canonicalPath := filepath.ToSlash(filepath.Join(s.exec.RuntimePath, "final.json"))
		if s.settled.ResultPath != canonicalPath {
			s.fail("result_invalid", "settled path is not the execution final path")
		} else {
			stagingPath := filepath.Join(s.exec.RuntimePath, "host", "tmp", "final.json")
			normalized, _, _, err := normalizeFlowFinalResult(s.exec, stagingPath)
			if err != nil {
				s.fail("result_invalid", err.Error())
			} else if executionRoot, resolveErr := filepath.EvalSymlinks(s.exec.ExecutionRoot); resolveErr != nil {
				s.fail("result_invalid", resolveErr.Error())
			} else if writeErr := atomicWriteFlowFile(filepath.Join(executionRoot, "final.json"), []byte(normalized)); writeErr != nil {
				s.fail("result_write_failed", writeErr.Error())
			} else {
				final, finalPath = &normalized, canonicalPath
			}
		}
	}
	if final != nil {
		status = "succeeded"
		code, message = "", ""
	} else if s.failure != nil {
		code, message = s.failure.Code, s.failure.Message
		if s.interrupted {
			status = FlowV2CallInterrupted
		}
	}
	resultPath = filepath.ToSlash(filepath.Join(s.exec.RuntimePath, "result.md"))
	if err := writeFlowResultMarkdown(s.exec, s.calls, status, code, message, finalPath); err != nil {
		return err
	}
	resultFile, err := resolveFlowRuntimePath(s.exec, resultPath)
	if err != nil {
		return err
	}
	raw, err := os.ReadFile(resultFile)
	if err != nil {
		return err
	}
	sum := sha256.Sum256(raw)
	return s.driver.store.FinishExecution(s.ctx, FlowDriverExecutionResult{
		ExecutionID: s.exec.ID, FlowID: s.exec.FlowID, DriverEpoch: s.exec.DriverLeaseEpoch,
		Status: status, ErrorCode: code, ErrorMessage: message, FinalResult: final,
		FinalResultPath: finalPath, ResultPath: resultPath, ResultSHA256: hex.EncodeToString(sum[:]), ResultBytes: int64(len(raw)),
	})
}

func flowV2AllowedAgent(allowed []string, name string) bool {
	if name == "" {
		return false
	}
	for _, candidate := range allowed {
		if candidate == name {
			return true
		}
	}
	return false
}

func validateFlowCallResult(exec FlowDriverExecution, call FlowDriverCall) error {
	if call.ResultPath == "" || call.ResultSHA256 == "" || call.ResultBytes < 1 || call.ResultBytes > flowV2MaxResultBytes {
		return errors.New("missing or invalid result metadata")
	}
	path, err := resolveFlowRuntimePath(exec, call.ResultPath)
	if err != nil {
		return err
	}
	callRoot, err := filepath.EvalSymlinks(call.CallRoot)
	if err != nil {
		return err
	}
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		return fmt.Errorf("result missing: %w", err)
	}
	rel, err := filepath.Rel(callRoot, real)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return errors.New("result escapes call root")
	}
	info, err := os.Stat(real)
	if err != nil || !info.Mode().IsRegular() || info.Size() != call.ResultBytes {
		return errors.New("result file size mismatch")
	}
	raw, err := os.ReadFile(real)
	if err != nil {
		return err
	}
	sum := sha256.Sum256(raw)
	if hex.EncodeToString(sum[:]) != call.ResultSHA256 {
		return errors.New("result hash mismatch")
	}
	if len(call.Schema()) > 0 {
		schema, err := compileFlowOutputSchema(call.Schema())
		if err != nil {
			return err
		}
		value, err := flowV2DecodeJSONValue(raw, 0)
		if err != nil {
			return err
		}
		if err := schema.Validate(value); err != nil {
			return fmt.Errorf("result does not match schema: %w", err)
		}
	}
	return nil
}

func (c FlowDriverCall) Schema() json.RawMessage { return c.OutputSchema }

func resolveFlowRuntimePath(exec FlowDriverExecution, path string) (string, error) {
	if path == "" || filepath.IsAbs(path) {
		return "", errors.New("runtime path must be relative")
	}
	clean := filepath.Clean(filepath.FromSlash(path))
	if clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
		return "", errors.New("runtime path escapes project")
	}
	if strings.HasPrefix(clean, "runtime"+string(filepath.Separator)+"flows"+string(filepath.Separator)) {
		path = filepath.Join(exec.WorkspaceRoot, clean)
	} else {
		path = filepath.Join(exec.ExecutionRoot, clean)
	}
	root, _ := filepath.EvalSymlinks(exec.ExecutionRoot)
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", err
	}
	rel, err := filepath.Rel(root, real)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", errors.New("runtime path escapes execution")
	}
	return real, nil
}

func normalizeFlowFinalResult(exec FlowDriverExecution, path string) (string, string, int64, error) {
	real, err := resolveFlowRuntimePath(exec, path)
	if err != nil {
		return "", "", 0, err
	}
	if filepath.Base(real) != "final.json" {
		return "", "", 0, errors.New("settled path is not final.json")
	}
	raw, err := os.ReadFile(real)
	if err != nil {
		return "", "", 0, err
	}
	if len(raw) > flowV2MaxResultBytes {
		return "", "", 0, errors.New("final result exceeds 256 KiB")
	}
	if len(strings.TrimSpace(string(raw))) == 0 {
		return "", "", 0, errors.New("empty final result")
	}
	normalized := raw
	if _, err := flowV2DecodeJSONValue(raw, 0); err != nil {
		var syntaxErr *json.SyntaxError
		if !errors.As(err, &syntaxErr) || !utf8.Valid(raw) {
			return "", "", 0, fmt.Errorf("invalid final JSON: %w", err)
		}
		normalized, err = json.Marshal(struct {
			ReportMD string `json:"report_md"`
		}{ReportMD: string(raw)})
		if err != nil {
			return "", "", 0, err
		}
	}
	if len(normalized) > flowV2MaxResultBytes {
		return "", "", 0, errors.New("normalized final result exceeds 256 KiB")
	}
	return string(normalized), filepath.ToSlash(filepath.Join(exec.RuntimePath, "final.json")), int64(len(normalized)), nil
}

func writeFlowResultMarkdown(exec FlowDriverExecution, calls map[string]*flowV2CallRuntime, status, code, message, finalPath string) error {
	var rows []*flowV2CallRuntime
	for _, rt := range calls {
		rows = append(rows, rt)
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].call.Seq < rows[j].call.Seq })
	var b strings.Builder
	fmt.Fprintf(&b, "# Flow execution %s\n\nStatus: %s\n\n", exec.ID, status)
	if code != "" {
		fmt.Fprintf(&b, "Error: %s: %s\n\n", code, message)
	}
	if finalPath != "" {
		fmt.Fprintf(&b, "Final result: %s\n\n", finalPath)
	}
	for _, rt := range rows {
		call := rt.call
		fmt.Fprintf(&b, "- %s (%s): %s", call.ID, call.AgentName, call.Status)
		if call.ResultPath != "" {
			fmt.Fprintf(&b, " — %s", call.ResultPath)
		}
		if call.ErrorCode != "" {
			fmt.Fprintf(&b, " — %s: %s", call.ErrorCode, call.ErrorMessage)
		}
		b.WriteByte('\n')
	}
	if status != "succeeded" {
		b.WriteString("\n后续脚本未执行。\n")
	}
	return atomicWriteFlowFile(filepath.Join(exec.ExecutionRoot, "result.md"), []byte(b.String()))
}

func atomicWriteFlowFile(path string, raw []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return flowhost.AtomicWriteFile(path, raw, 0o600)
}

// compileFlowOutputSchema 复用 Host 的同一份有界子集真源，避免 Driver 与脚本侧准入分叉。
func compileFlowOutputSchema(raw json.RawMessage) (*jsonschema.Resolved, error) {
	return flowhost.CompileFlowOutputSchema(raw)
}
