package flow

// FlowRuntime 只负责普通引擎副本内的调度与进程监督。PG 是 Claim、清场证明和
// Flow 收敛的真源；本文件从不用心跳推测死亡，也不枚举其他副本的进程。

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"yk-tako-eino/internal/flowdriver"
	"yk-tako-eino/internal/runengine"
)

const (
	flowRuntimeDefaultInterval     = time.Second
	flowRuntimeDefaultTenantLimit  = 8
	flowRuntimeDefaultDrainTimeout = 10 * time.Minute
	flowRuntimeDefaultLease        = 30 * time.Second
	flowRuntimeForceGrace          = 10 * time.Second
	flowRuntimeRetryInterval       = time.Second
	flowRuntimeOperationTimeout    = 30 * time.Second
	flowRuntimeCallCleanupInterval = 5 * time.Minute
	flowRuntimeStartupMaxBytes     = 64 << 10
)

var (
	ErrFlowRuntimeNotReady  = errors.New("flow runtime is not ready")
	ErrFlowRuntimeDraining  = errors.New("flow binary build is draining")
	ErrFlowRuntimeOwnership = errors.New("flow driver identity does not match its claim")
)

// FlowRuntimeStore 是 supervisor 使用的最小存储面。实现必须保证 Claim 的租户
// 统计在 PG 事务内完成；终态写入和通知必须同事务提交。
type FlowRuntimeStore interface {
	ClaimQueuedFlowV2(context.Context, FlowV2ClaimRequest) (*FlowV2Claim, error)
	HasQueuedFlowV2(context.Context) (bool, error)
	RecordFlowDriverDeathV2(context.Context, string, string) error
	AttestFlowExecutionClearanceV2(context.Context, string, string, string) error
	ReplayFlowRuntimeReceiptsV2(context.Context, FlowV2Claim) error
	ConvergeFlowV2(context.Context, FlowV2SupervisorRequest) (FlowRun, error)
	MarkFlowRuntimeClearingV2(context.Context, FlowV2Claim, string) error
	RecoverFlowRuntimeExecutionV2(context.Context, FlowV2Claim, string) error
	CompleteFlowRuntimeInstanceV2(context.Context, string) error
	ReleaseFlowRuntimeDriverV2(context.Context, FlowV2Claim) error
	GetFlowRuntimeExecutionV2(context.Context, string) (FlowExecution, error)
	BeginFlowRuntimeDrainV2(context.Context, string, time.Time, time.Time) (FlowDrainingBuild, error)
	FlowRuntimeBuildActivityV2(context.Context, string) (FlowRuntimeBuildActivity, error)
	ReleaseFlowRuntimeDrainV2(context.Context, string) (bool, error)
}

// 角色清理是终态 call 的独立重试队列。它失败不能阻断新 Flow 的 Claim。
type flowRuntimeCallRoleCleaner interface {
	CleanupDueFlowV2CallRoles(context.Context, time.Time, int) (int, error)
}

type flowRuntimeStoppingReconciler interface {
	ReconcileStoppingFlowsV2(context.Context, int) (int, error)
}

// FlowRuntimeBuildActivity 同时统计 execution 与未结束 instance。只看本副本的
// active map 不能证明整个 build 已空，也不能据此释放排空行。
type FlowRuntimeBuildActivity struct {
	ActiveExecutions int64
	ActiveDrivers    int64
}

func (a FlowRuntimeBuildActivity) Empty() bool {
	return a.ActiveExecutions == 0 && a.ActiveDrivers == 0
}

// FlowRuntimeReconcileRequest 把本机身份交给启动对账实现。实现只能处理能用
// host/boot、PID+processStart、owner 身份和执行根证据证明属于本机的执行；
// 异机实例只能标记不健康，不能杀进程或写 Flow 终态。
type FlowRuntimeReconcileRequest struct {
	BinaryBuildID     string
	HostID            string
	BootID            string
	OwnerPID          int32
	OwnerProcessStart string
}

// FlowRuntimeReconciler 由进程/存储装配层提供。它承担 OS 身份核验、孤儿进程
// 清理、usage spool 补账和存量 execution 收尾；没有这些能力时 Ready 拒绝启动。
type FlowRuntimeReconciler interface {
	ReconcileFlowRuntime(context.Context, FlowRuntimeReconcileRequest) error
}

type FlowRuntimeSandbox interface {
	Preflight(context.Context) error
}

// FlowDriverFactory 接收已 Claim 的不可变快照和最小启动规格，返回本副本持有
// 的进程句柄。实现必须使用同二进制 internal mode，不能继承普通引擎环境。
type FlowDriverFactory func(context.Context, FlowV2Claim, FlowProcessSpec) (FlowProcess, error)

// FlowRuntimeLauncher 在 Claim 前启动阻塞式同二进制 launcher。Release 只能写
// 释放字节，调用方必须先让 Store 提交 execution/instance 与 released_at；Abort
// 关闭 pipe 并回收未释放 launcher。这样不会出现 Claim 已提交但身份未登记的空窗。
type FlowRuntimeLauncher interface {
	StartFlowDriverLauncher(context.Context, FlowProcessSpec) (FlowRuntimeLaunchedProcess, error)
}

type FlowRuntimeLaunchedProcess struct {
	Process FlowProcess
	Release func([]byte) error
	Abort   func()
	// Bind 把已提交的 execution 身份交给进程句柄，使 Clear/Kill 能读取持久化
	// 的 root cgroup 或 PID 名册。Claim 前启动的 launcher 没有执行身份，不能省。
	Bind func(FlowV2Claim)
}

type FlowRuntimeConfig struct {
	BinaryBuildID      string
	Interval           time.Duration // 负数关闭定时 Claim；Wake 仍可唤醒
	LeaseTTL           time.Duration
	MaxTenantDrivers   int
	DrainTimeout       time.Duration
	ForceGrace         time.Duration
	HostID             string
	BootID             string
	OwnerPID           int32
	OwnerProcessStart  string
	WorkspaceRoot      string
	DriverDir          string
	DriverEnv          map[string]string
	Sandbox            FlowRuntimeSandbox
	Launcher           FlowRuntimeLauncher
	Reconciler         FlowRuntimeReconciler
	RoleAdminPreflight func(context.Context, string) error
	Now                func() time.Time
}

// FlowDrainReport 区分“已排空”和“期限已到但仍有清场阻塞”。后者保留 PG 排空
// 行，绝不把超时、上下文取消或 Kill 错误当作清场证明。
type FlowDrainReport struct {
	BuildID        string
	Draining       bool
	Released       bool
	ForceAttempted bool
	DrainAfter     time.Time
	ForceAfter     time.Time
	RemainingLocal []string
	RemainingBuild FlowRuntimeBuildActivity
	Err            error
}

type flowRuntimeOwned struct {
	claim   FlowV2Claim
	process FlowProcess
}

// FlowV2Runtime 实现 FlowRuntime。Start 只启动 goroutine；Wake 只投递信号，
// Claim 与 Driver 启动永远发生在唯一调度 goroutine 中。
type FlowV2Runtime struct {
	store      FlowRuntimeStore
	starter    FlowProcessStarter
	factory    FlowDriverFactory
	launcher   FlowRuntimeLauncher
	reconciler FlowRuntimeReconciler
	sandbox    FlowRuntimeSandbox
	config     FlowRuntimeConfig
	roleDSN    string
	now        func() time.Time
	clearTree  func(FlowExecution) error
	killTree   func(FlowExecution, FlowDriverInstance) error

	ready atomic.Bool
	start sync.Once
	stop  sync.Once
	wake  chan struct{}
	quit  chan struct{}
	done  chan struct{}

	mu       sync.Mutex
	active   map[string]*flowRuntimeOwned
	draining bool
	started  bool
	stopped  bool

	drainMu sync.Mutex
}

var _ FlowRuntime = (*FlowV2Runtime)(nil)

func NewFlowRuntime(store FlowRuntimeStore, starter FlowProcessStarter, factory FlowDriverFactory, config FlowRuntimeConfig) (*FlowV2Runtime, error) {
	if store == nil {
		return nil, errors.New("flow runtime store is required")
	}
	if starter == nil && factory == nil && config.Launcher == nil {
		return nil, errors.New("flow runtime process starter, launcher, or driver factory is required")
	}
	if strings.TrimSpace(config.BinaryBuildID) == "" {
		config.BinaryBuildID = currentFlowBuildID()
	}
	config.BinaryBuildID = strings.TrimSpace(config.BinaryBuildID)
	if config.Interval == 0 {
		config.Interval = flowRuntimeDefaultInterval
	}
	if config.LeaseTTL <= 0 {
		config.LeaseTTL = flowRuntimeDefaultLease
	}
	if config.MaxTenantDrivers <= 0 {
		config.MaxTenantDrivers = flowRuntimeDefaultTenantLimit
	}
	if config.DrainTimeout <= 0 {
		config.DrainTimeout = flowRuntimeDefaultDrainTimeout
	}
	if config.ForceGrace <= 0 {
		config.ForceGrace = flowRuntimeForceGrace
	}
	if config.Now == nil {
		config.Now = time.Now
	}
	if config.Sandbox == nil {
		config.Sandbox = NewFlowSandbox()
	}
	if config.HostID == "" {
		host, err := os.Hostname()
		if err != nil || strings.TrimSpace(host) == "" {
			return nil, errors.New("flow runtime host id is unavailable")
		}
		config.HostID = host
	}
	if config.BootID == "" {
		boot, err := flowRuntimeBootID()
		if err != nil {
			return nil, fmt.Errorf("flow runtime boot id is unavailable: %w", err)
		}
		config.BootID = boot
	}
	if config.OwnerPID <= 0 || int64(config.OwnerPID) > int64(^uint32(0)>>1) {
		config.OwnerPID = int32(os.Getpid())
	}
	if config.OwnerProcessStart == "" {
		start, err := flowRuntimeProcessStart(config.OwnerPID)
		if err != nil {
			return nil, fmt.Errorf("flow runtime owner process start is unavailable: %w", err)
		}
		config.OwnerProcessStart = start
	}
	if config.WorkspaceRoot == "" {
		root, err := os.Getwd()
		if err != nil {
			return nil, fmt.Errorf("flow runtime workspace root is unavailable: %w", err)
		}
		config.WorkspaceRoot = root
	}
	absRoot, err := filepath.Abs(config.WorkspaceRoot)
	if err != nil {
		return nil, fmt.Errorf("flow runtime workspace root: %w", err)
	}
	config.WorkspaceRoot = absRoot
	config.DriverEnv = sanitizeFlowDriverEnvironment(config.DriverEnv)
	launcher := config.Launcher
	if launcher == nil {
		if candidate, ok := starter.(FlowRuntimeLauncher); ok {
			launcher = candidate
		} else {
			launcher = flowRuntimeOSLauncher{}
		}
	}
	if factory != nil && launcher != nil {
		// 显式 factory 是 Claim 后回调，用于测试或已实现握手的装配面；它与
		// Claim 前 launcher 是两种互斥路径，不能同时运行。
		launcher = nil
	}
	return &FlowV2Runtime{
		store: store, starter: starter, factory: factory, launcher: launcher, reconciler: config.Reconciler,
		sandbox: config.Sandbox, config: config, now: config.Now,
		clearTree: (flowRuntimeReconcileOSImpl{}).Clear,
		killTree:  (flowRuntimeReconcileOSImpl{}).Kill,
		wake:      make(chan struct{}, 1), quit: make(chan struct{}), done: make(chan struct{}),
		active: make(map[string]*flowRuntimeOwned),
	}, nil
}

func (r *FlowV2Runtime) Ready() error {
	if r == nil || r.store == nil || (r.factory == nil && r.launcher == nil) || r.sandbox == nil {
		return ErrFlowRuntimeNotReady
	}
	if r.config.BinaryBuildID == "" || r.config.BinaryBuildID == "unavailable" {
		return fmt.Errorf("%w: binary build id is unavailable", ErrFlowRuntimeNotReady)
	}
	if r.reconciler == nil {
		return fmt.Errorf("%w: startup reconciler is not configured", ErrFlowRuntimeNotReady)
	}
	r.roleDSN = strings.TrimSpace(os.Getenv("TAKO_FLOW_ROLE_ADMIN_DSN"))
	if r.roleDSN == "" {
		return fmt.Errorf("%w: TAKO_FLOW_ROLE_ADMIN_DSN is required", ErrFlowRuntimeNotReady)
	}
	preflight := r.config.RoleAdminPreflight
	if preflight == nil {
		preflight = PreflightFlowRoleAdminDSN
	}
	preflightCtx, preflightCancel := context.WithTimeout(context.Background(), flowRuntimeOperationTimeout)
	defer preflightCancel()
	if err := preflight(preflightCtx, r.roleDSN); err != nil {
		return fmt.Errorf("%w: role admin preflight: %v", ErrFlowRuntimeNotReady, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), flowRuntimeOperationTimeout)
	defer cancel()
	if err := r.sandbox.Preflight(ctx); err != nil {
		return fmt.Errorf("%w: sandbox preflight: %w", ErrFlowRuntimeNotReady, err)
	}
	r.config.DriverEnv = sanitizeFlowDriverEnvironment(r.config.DriverEnv)
	for key, value := range r.config.DriverEnv {
		if strings.ContainsRune(value, '\x00') {
			return fmt.Errorf("%w: invalid driver environment value for %s", ErrFlowRuntimeNotReady, key)
		}
	}
	if r.config.DriverDir != "" && !filepath.IsAbs(r.config.DriverDir) {
		return fmt.Errorf("%w: driver directory must be absolute", ErrFlowRuntimeNotReady)
	}
	r.ready.Store(true)
	return nil
}

func (r *FlowV2Runtime) Start(ctx context.Context) func() {
	if r == nil {
		return func() {}
	}
	r.start.Do(func() {
		r.mu.Lock()
		r.started = true
		r.mu.Unlock()
		go r.run(ctx)
	})
	return func() {
		r.stop.Do(func() {
			r.mu.Lock()
			r.stopped = true
			close(r.quit)
			r.mu.Unlock()
		})
		<-r.done
	}
}

func (r *FlowV2Runtime) Wake(flowID string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	stopped := r.stopped
	r.mu.Unlock()
	if stopped {
		return
	}
	select {
	case r.wake <- struct{}{}:
	default:
	}
}

func (r *FlowV2Runtime) run(ctx context.Context) {
	defer close(r.done)
	if !r.ready.Load() {
		log.Printf("flow runtime refused to schedule: Ready has not succeeded")
		return
	}
	if err := r.ReconcileStartup(ctx); err != nil {
		log.Printf("flow runtime startup reconciliation failed; scheduling disabled: %v", err)
		return
	}
	var ticker *time.Ticker
	var tick <-chan time.Time
	if r.config.Interval > 0 {
		ticker = time.NewTicker(r.config.Interval)
		defer ticker.Stop()
		tick = ticker.C
	}
	cleanupTicker := time.NewTicker(flowRuntimeCallCleanupInterval)
	defer cleanupTicker.Stop()
	stoppingTicker := time.NewTicker(time.Minute)
	defer stoppingTicker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-r.quit:
			return
		case <-tick:
		case <-r.wake:
		case now := <-cleanupTicker.C:
			r.cleanupDueCallRoles(ctx, now)
			continue
		case <-stoppingTicker.C:
			r.reconcileStoppingFlows(ctx)
			continue
		}
		if r.isDraining() {
			continue
		}
		r.schedule(ctx)
	}
}

func (r *FlowV2Runtime) cleanupDueCallRoles(ctx context.Context, now time.Time) {
	cleaner, ok := r.store.(flowRuntimeCallRoleCleaner)
	if !ok {
		return
	}
	opCtx, cancel := context.WithTimeout(ctx, flowRuntimeOperationTimeout)
	defer cancel()
	if _, err := cleaner.CleanupDueFlowV2CallRoles(opCtx, now, 100); err != nil {
		log.Printf("flow terminal call role cleanup failed; scheduling continues: %v", err)
	}
}

// CleanupDueFlowV2CallRoles 使用引擎持有的管理连接重试已清场终态 call 的角色删除。
// 单条失败由 schema 层继续处理其他 call；这里只记录，不把维护任务升级成调度故障。
func (s *Store) CleanupDueFlowV2CallRoles(ctx context.Context, now time.Time, limit int) (int, error) {
	if s == nil || s.db == nil {
		return 0, errors.New("flow role cleanup database is unavailable")
	}
	return CleanupDueFlowV2CallRoles(ctx, s.db, now, limit)
}

func (r *FlowV2Runtime) reconcileStoppingFlows(ctx context.Context) {
	reconciler, ok := r.store.(flowRuntimeStoppingReconciler)
	if !ok {
		return
	}
	opCtx, cancel := context.WithTimeout(ctx, flowRuntimeOperationTimeout)
	defer cancel()
	if _, err := reconciler.ReconcileStoppingFlowsV2(opCtx, 100); err != nil {
		log.Printf("flow stopping reconciliation failed; scheduling continues: %v", err)
	}
}

func (s *Store) ReconcileStoppingFlowsV2(ctx context.Context, limit int) (int, error) {
	if s == nil || s.db == nil {
		return 0, errors.New("flow stopping reconciliation database is unavailable")
	}
	if limit <= 0 {
		limit = 100
	}
	var rows []struct {
		ExecutionID string
		AttestedBy  string
	}
	if err := s.db.WithContext(ctx).Raw(`SELECT e.id AS execution_id, e.host_clearance_attested_by AS attested_by
		FROM flow_runs f JOIN flow_executions e ON e.id=f.last_execution_id
		WHERE f.status=? AND e.status IN (?,?,?,?) AND e.host_clearance_attested_at IS NOT NULL
		ORDER BY f.updated_at,f.id LIMIT ?`, FlowStatusStopping, FlowExecutionSucceeded, FlowExecutionFailed,
		FlowExecutionInterrupted, FlowExecutionStopped, limit).Scan(&rows).Error; err != nil {
		return 0, err
	}
	var failures []error
	converged := 0
	for _, row := range rows {
		if _, err := s.ConvergeFlowV2(ctx, FlowV2SupervisorRequest{
			ExecutionID: row.ExecutionID, ProcessGroupsEmpty: true, AttestedBy: row.AttestedBy,
		}); err != nil {
			failures = append(failures, fmt.Errorf("execution %s: %w", row.ExecutionID, err))
			continue
		}
		converged++
	}
	recovered, err := s.reconcileAttestedFlowExecutionsV2(ctx, limit)
	converged += recovered
	return converged, errors.Join(append(failures, err)...)
}

func (s *Store) reconcileAttestedFlowExecutionsV2(ctx context.Context, limit int) (int, error) {
	if limit <= 0 {
		limit = 100
	}
	var ids []string
	if err := s.db.WithContext(ctx).Raw(`SELECT e.id
		FROM flow_driver_instances i JOIN flow_executions e ON e.driver_instance_id=i.instance_id
		JOIN flow_runs f ON f.id=e.flow_id
		WHERE i.ended_at IS NULL AND e.driver_death_reported_at IS NOT NULL
		  AND e.host_clearance_attested_at IS NOT NULL
		ORDER BY e.updated_at,e.id LIMIT ?`, limit).Scan(&ids).Error; err != nil {
		return 0, err
	}
	var failures []error
	recovered := 0
	for _, id := range ids {
		recoveredOne, err := s.reconcileAttestedFlowExecutionV2(ctx, id)
		if err != nil {
			failures = append(failures, fmt.Errorf("execution %s: %w", id, err))
			continue
		}
		if recoveredOne {
			recovered++
		}
	}
	return recovered, errors.Join(failures...)
}

func (s *Store) reconcileAttestedFlowExecutionV2(ctx context.Context, executionID string) (bool, error) {
	recovered := false
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		claim, ok, err := s.lockAttestedFlowExecutionV2(ctx, tx, executionID)
		if err != nil || !ok {
			return err
		}
		backend := flowRuntimeStoreReconcileBackend{store: s}
		if err := backend.ReplayReceipts(ctx, claim); err != nil {
			return fmt.Errorf("replay Flow receipt spool: %w", err)
		}
		if !flowExecutionTerminal(claim.Execution.Status) {
			if err := s.RecoverFlowRuntimeExecutionV2(ctx, claim, "foreign_host_clearance_attested"); err != nil {
				return err
			}
		}
		if _, err := s.ConvergeFlowV2(ctx, FlowV2SupervisorRequest{
			ExecutionID: executionID, ProcessGroupsEmpty: true, AttestedBy: claim.Execution.HostClearanceAttestedBy,
		}); err != nil {
			return err
		}
		if err := s.CompleteFlowRuntimeInstanceV2(ctx, executionID); err != nil {
			return err
		}
		recovered = true
		return nil
	})
	return recovered, err
}

func (s *Store) lockAttestedFlowExecutionV2(ctx context.Context, tx *gorm.DB, executionID string) (FlowV2Claim, bool, error) {
	if err := tx.WithContext(ctx).Exec(`SELECT pg_advisory_xact_lock(hashtext(?))`, "flow-attested-recovery:"+executionID).Error; err != nil {
		return FlowV2Claim{}, false, err
	}
	var execution FlowExecution
	if err := tx.WithContext(ctx).Where("id=?", executionID).First(&execution).Error; err != nil {
		return FlowV2Claim{}, false, err
	}
	var instance FlowDriverInstance
	if err := tx.WithContext(ctx).Where("instance_id=?", execution.DriverInstanceID).First(&instance).Error; err != nil {
		return FlowV2Claim{}, false, err
	}
	if instance.EndedAt != nil || execution.DriverDeathReportedAt == nil ||
		execution.HostClearanceAttestedAt == nil || strings.TrimSpace(execution.DriverDeathReportedBy) == "" ||
		strings.TrimSpace(execution.HostClearanceAttestedBy) == "" || strings.TrimSpace(execution.HostClearanceReason) == "" {
		return FlowV2Claim{}, false, nil
	}
	pgid, err := persistedFlowDriverPGID(execution, instance)
	if err != nil {
		return FlowV2Claim{}, false, err
	}
	if err := validateFlowHostClearanceIdentity(execution, instance, instance.HostID, instance.BootID, pgid); err != nil {
		return FlowV2Claim{}, false, err
	}
	var flow FlowRun
	if err := tx.WithContext(ctx).Where("id=? AND last_execution_id=?", execution.FlowID, execution.ID).First(&flow).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return FlowV2Claim{}, false, nil
		}
		return FlowV2Claim{}, false, err
	}
	return FlowV2Claim{Flow: flow, Execution: execution, Instance: instance}, true, nil
}

func persistedFlowDriverPGID(execution FlowExecution, instance FlowDriverInstance) (int, error) {
	roster, err := flowRuntimeRoster(execution.RootPIDsJSON)
	if err != nil {
		return 0, err
	}
	for _, process := range roster {
		if process.Role == "driver" && process.PID == int(instance.PID) && process.ProcessStart == instance.ProcessStart {
			return process.PGID, nil
		}
	}
	if execution.RootCgroup != "" {
		return int(instance.PID), nil
	}
	return 0, errors.New("persisted Flow roster has no Driver process group")
}

func (r *FlowV2Runtime) isDraining() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.draining
}

func (r *FlowV2Runtime) schedule(ctx context.Context) {
	for i := 0; i < 64; i++ {
		if ctx.Err() != nil || r.isDraining() {
			return
		}
		var claim *FlowV2Claim
		var err error
		if r.launcher != nil {
			claim, err = r.claimWithLauncher(ctx)
		} else {
			claim, err = r.claim(ctx)
		}
		if err != nil {
			if !errors.Is(err, ErrFlowV2Busy) && !errors.Is(err, ErrFlowV2Quota) && !errors.Is(err, ErrFlowRuntimeDraining) && ctx.Err() == nil {
				log.Printf("flow claim failed: %v", err)
			}
			return
		}
		if claim == nil {
			return
		}
		if r.launcher != nil {
			continue
		}
		if err := r.launch(ctx, *claim); err != nil {
			log.Printf("flow driver launch failed for execution %s: %v", claim.Execution.ID, err)
			// Claim 已提交但没有本副本进程句柄。只能留下 stopping/recover，交给
			// 带 OS 证据的启动对账；绝不能 Converge 或伪造清场。
			opCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), flowRuntimeOperationTimeout)
			markErr := r.store.MarkFlowRuntimeClearingV2(opCtx, *claim, "driver_launch_failed:"+sanitizeFlowRuntimeError(err))
			cancel()
			if markErr != nil {
				log.Printf("flow execution %s remains running after launch failure: %v", claim.Execution.ID, markErr)
			}
			return
		}
	}
}

func (r *FlowV2Runtime) claim(ctx context.Context) (*FlowV2Claim, error) {
	return r.claimWith(ctx, nil)
}

func (r *FlowV2Runtime) claimWith(ctx context.Context, process FlowProcess) (*FlowV2Claim, error) {
	if r.isDraining() {
		return nil, ErrFlowRuntimeDraining
	}
	req := FlowV2ClaimRequest{
		BinaryBuildID: r.config.BinaryBuildID, DriverInstanceID: newFlowV2ID("fdi_"),
		HostID: r.config.HostID, BootID: r.config.BootID,
		OwnerPID: r.config.OwnerPID, OwnerProcessStart: r.config.OwnerProcessStart,
		LeaseTTL: r.config.LeaseTTL, MaxTenantDrivers: r.config.MaxTenantDrivers,
	}
	if process != nil {
		req.DriverPID = int32(process.PID())
		req.DriverProcessStart = process.ProcessStart()
	}
	return r.store.ClaimQueuedFlowV2(ctx, req)
}

func (r *FlowV2Runtime) claimWithLauncher(ctx context.Context) (*FlowV2Claim, error) {
	if r.isDraining() {
		return nil, ErrFlowRuntimeDraining
	}
	queued, err := r.store.HasQueuedFlowV2(ctx)
	if err != nil {
		return nil, err
	}
	if !queued {
		return nil, nil
	}
	spec := FlowProcessSpec{Dir: r.config.DriverDir, Env: r.driverEnvironment()}
	if path, err := os.Executable(); err == nil {
		spec.Command = path
	}
	launched, err := r.launcher.StartFlowDriverLauncher(ctx, spec)
	if err != nil {
		return nil, err
	}
	if launched.Process == nil || launched.Release == nil || launched.Abort == nil {
		if launched.Process != nil {
			_ = launched.Process.Kill()
		}
		return nil, errors.New("flow driver launcher returned an incomplete handle")
	}
	process := launched.Process
	if err := pauseFlowAcceptanceWindow("launcher_before_release", flowAcceptanceProcessIdentity("launcher", process, FlowDriverExecution{})); err != nil {
		launched.Abort()
		return nil, err
	}
	if process.PID() <= 0 || process.ProcessStart() == "" || int64(process.PID()) > int64(^uint32(0)>>1) {
		launched.Abort()
		return nil, errors.New("flow driver launcher returned an invalid identity")
	}
	claim, err := r.claimWith(ctx, process)
	if err != nil {
		launched.Abort()
		return nil, err
	}
	if claim == nil {
		launched.Abort()
		return nil, nil
	}
	if int32(process.PID()) != claim.Instance.PID || process.ProcessStart() != claim.Instance.ProcessStart {
		launched.Abort()
		return nil, fmt.Errorf("%w: claimed pid=%d start=%q, launched pid=%d start=%q",
			ErrFlowRuntimeOwnership, claim.Instance.PID, claim.Instance.ProcessStart, process.PID(), process.ProcessStart())
	}
	if launched.Bind != nil {
		launched.Bind(*claim)
	}
	if err := pauseFlowAcceptanceWindow("committed_before_release", flowAcceptanceProcessIdentity("launcher", process, FlowDriverExecution{FlowID: claim.Flow.ID, ID: claim.Execution.ID})); err != nil {
		if !errors.Is(err, errFlowAcceptanceProcessExited) {
			// Claim 已提交。探针/控制通道的任何错误都必须回收 launcher，并继续
			// 由本副本按持久身份清场和收敛，不能留下 running Flow 等下次重启。
			launched.Abort()
		}
		if registerErr := r.registerOwned(*claim, process); registerErr != nil {
			return nil, registerErr
		}
		return claim, nil
	}
	startup, _ := json.Marshal(flowRuntimeDriverStartup{
		SchemaVersion: 1, FlowID: claim.Flow.ID, ExecutionID: claim.Execution.ID,
		AttemptID: claim.Execution.ID, BinaryBuildID: r.config.BinaryBuildID,
	})
	opCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), flowRuntimeOperationTimeout)
	terminal, err := r.releaseFlowRuntimeDriver(opCtx, *claim)
	cancel()
	if err != nil {
		launched.Abort()
		markCtx, markCancel := context.WithTimeout(context.WithoutCancel(ctx), flowRuntimeOperationTimeout)
		_ = r.store.MarkFlowRuntimeClearingV2(markCtx, *claim, "driver_release_record_failed")
		markCancel()
		return nil, err
	}
	if terminal {
		// Driver 可能已由另一条已验收路径落终态。此时 Store 的 running 前置条件
		// 故意拒绝 release；runtime 不伪造 released_at，而是回收阻塞 launcher，
		// 清场后直接收敛已持久化终态，最后结束 instance。
		launched.Abort()
		if err := process.Clear(); err != nil {
			return nil, fmt.Errorf("terminal driver launcher is not clear: %w", err)
		}
		convergeCtx, convergeCancel := context.WithTimeout(context.WithoutCancel(ctx), flowRuntimeOperationTimeout)
		defer convergeCancel()
		if _, err := r.store.ConvergeFlowV2(convergeCtx, FlowV2SupervisorRequest{
			ExecutionID: claim.Execution.ID, ProcessGroupsEmpty: true, AttestedBy: r.supervisorID(),
		}); err != nil {
			return nil, err
		}
		if err := r.store.CompleteFlowRuntimeInstanceV2(convergeCtx, claim.Execution.ID); err != nil {
			return nil, err
		}
		return claim, nil
	}
	if err := launched.Release(startup); err != nil {
		// released_at 已提交而释放字节失败：launcher 会退出，必须按本副本
		// owned Driver 监督并走死亡/清场/收敛，不能只留下 running。
		if err := r.registerOwned(*claim, process); err != nil {
			return nil, err
		}
		return claim, nil
	}
	if err := r.registerOwned(*claim, process); err != nil {
		return nil, err
	}
	return claim, nil
}

func flowExecutionTerminal(status string) bool {
	switch status {
	case FlowExecutionSucceeded, FlowExecutionFailed, FlowExecutionInterrupted, FlowExecutionStopped:
		return true
	default:
		return false
	}
}

func (r *FlowV2Runtime) releaseFlowRuntimeDriver(ctx context.Context, claim FlowV2Claim) (terminal bool, err error) {
	execution, err := r.store.GetFlowRuntimeExecutionV2(ctx, claim.Execution.ID)
	if err != nil {
		return false, err
	}
	if execution.ID != claim.Execution.ID || execution.FlowID != claim.Execution.FlowID ||
		execution.DriverInstanceID != claim.Instance.InstanceID || execution.DriverPID == nil ||
		*execution.DriverPID != claim.Instance.PID || execution.DriverProcessStart != claim.Instance.ProcessStart {
		return false, ErrFlowRuntimeOwnership
	}
	if flowExecutionTerminal(execution.Status) {
		return true, nil
	}
	if err := r.store.ReleaseFlowRuntimeDriverV2(ctx, claim); err != nil {
		// Release 与 Driver 终态写入之间仍可能竞争。只在重新读取后确认同一
		// PID+start 的 execution 已终态时走收敛；其他错误一律拒绝释放。
		if errors.Is(err, ErrFlowRuntimeOwnership) {
			current, readErr := r.store.GetFlowRuntimeExecutionV2(ctx, claim.Execution.ID)
			if readErr == nil && current.ID == execution.ID && current.FlowID == execution.FlowID &&
				current.DriverInstanceID == execution.DriverInstanceID && current.DriverPID != nil &&
				*current.DriverPID == *execution.DriverPID && current.DriverProcessStart == execution.DriverProcessStart &&
				flowExecutionTerminal(current.Status) {
				return true, nil
			}
		}
		return false, err
	}
	return false, nil
}

func (r *FlowV2Runtime) launch(ctx context.Context, claim FlowV2Claim) error {
	spec := FlowProcessSpec{
		ExecutionID: claim.Execution.ID,
		Dir:         r.config.DriverDir,
		Env:         r.driverEnvironment(),
	}
	if path, err := os.Executable(); err == nil {
		spec.Command = path
	}
	process, err := r.factory(ctx, claim, spec)
	if err != nil {
		if process != nil {
			_ = process.Kill()
			_ = process.Clear()
		}
		return err
	}
	if process == nil {
		return errors.New("flow driver factory returned a nil process")
	}
	if process.PID() <= 0 || process.ProcessStart() == "" ||
		int32(process.PID()) != claim.Instance.PID || process.ProcessStart() != claim.Instance.ProcessStart {
		// 这个进程是本工厂刚创建的，可以终止；但身份与 Claim 不一致时不能登记为
		// 本副本 owned，也不能用错误的 PID 去清场。
		_ = process.Kill()
		_ = process.Clear()
		return fmt.Errorf("%w: claimed pid=%d start=%q, launched pid=%d start=%q",
			ErrFlowRuntimeOwnership, claim.Instance.PID, claim.Instance.ProcessStart, process.PID(), process.ProcessStart())
	}
	return r.registerOwned(claim, process)
}

func (r *FlowV2Runtime) registerOwned(claim FlowV2Claim, process FlowProcess) error {
	r.mu.Lock()
	if _, exists := r.active[claim.Execution.ID]; exists {
		r.mu.Unlock()
		_ = process.Kill()
		_ = process.Clear()
		return errors.New("duplicate owned flow execution")
	}
	r.active[claim.Execution.ID] = &flowRuntimeOwned{claim: claim, process: process}
	if r.stopped || r.draining {
		r.mu.Unlock()
		go r.supervise(context.WithoutCancel(context.Background()), claim.Execution.ID, process)
		opCtx, cancel := context.WithTimeout(context.WithoutCancel(context.Background()), flowRuntimeOperationTimeout)
		defer cancel()
		execution, err := r.store.GetFlowRuntimeExecutionV2(opCtx, claim.Execution.ID)
		if err == nil {
			err = r.killTree(execution, claim.Instance)
		}
		if err != nil {
			_ = process.Kill()
			return errors.Join(ErrFlowRuntimeDraining, fmt.Errorf("terminate Driver admitted during drain: %w", err))
		}
		return ErrFlowRuntimeDraining
	}
	r.mu.Unlock()
	go r.supervise(context.WithoutCancel(context.Background()), claim.Execution.ID, process)
	return nil
}

func (r *FlowV2Runtime) driverEnvironment() map[string]string {
	env := map[string]string{
		"PATH": "/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin", "LANG": "C.UTF-8", "LC_ALL": "C.UTF-8",
		"TAKO_INTERNAL_MODE": "flow-driver", "TAKO_BUILD_ID": r.config.BinaryBuildID,
		"TAKO_FLOW_ROLE_ADMIN_DSN": r.roleDSN,
	}
	if r.config.WorkspaceRoot != "" {
		env["TAKO_FLOW_WORKSPACE_ROOT"] = r.config.WorkspaceRoot
	}
	for key, value := range r.config.DriverEnv {
		env[key] = value
	}
	// 安全身份和实际预检凭据不允许被额外 env 覆盖。
	env["TAKO_INTERNAL_MODE"] = flowRuntimeDriverMode
	env["TAKO_BUILD_ID"] = r.config.BinaryBuildID
	env["TAKO_FLOW_ROLE_ADMIN_DSN"] = r.roleDSN
	if r.config.OwnerPID > 0 {
		env["TAKO_FLOW_CRASH_OWNER_PID"] = strconv.FormatInt(int64(r.config.OwnerPID), 10)
	}
	if r.config.OwnerProcessStart != "" {
		env["TAKO_FLOW_CRASH_OWNER_START"] = r.config.OwnerProcessStart
	}
	return env
}

func sanitizeFlowDriverEnvironment(input map[string]string) map[string]string {
	out := FlowDriverBirthEnvironment(input)
	for key, value := range input {
		switch strings.ToUpper(key) {
		case "TAKO_FLOW_ROLE_ADMIN_DSN", "TAKO_FLOW_WORKSPACE_ROOT", "TAKO_BUILD_ID",
			"TAKO_FLOW_CRASH_OWNER_PID", "TAKO_FLOW_CRASH_OWNER_START":
			out[strings.ToUpper(key)] = value
		}
	}
	return out
}

func (r *FlowV2Runtime) supervise(ctx context.Context, executionID string, process FlowProcess) {
	waitErr := process.Wait()
	abnormal := waitErr != nil
	cleared := false
	deathRecorded := false
	var lastErr error
	for {
		if ctx.Err() != nil {
			r.finishOwned(executionID)
			return
		}
		opCtx, cancel := context.WithTimeout(ctx, flowRuntimeOperationTimeout)
		if abnormal && !deathRecorded {
			lastErr = r.store.RecordFlowDriverDeathV2(opCtx, executionID, r.supervisorID())
			if lastErr == nil {
				deathRecorded = true
			}
			if lastErr != nil {
				cancel()
				if !r.retrySupervision(ctx, executionID, &lastErr) {
					return
				}
				continue
			}
		}
		if !cleared {
			execution, readErr := r.store.GetFlowRuntimeExecutionV2(opCtx, executionID)
			if readErr != nil {
				lastErr = readErr
			} else {
				if abnormal {
					// Driver 已 Wait/reap，不能再按旧 PGID 盲发组信号。只允许存储中
					// 持久的 root cgroup 与 PID+start 名册决定清理对象。
					lastErr = r.killTree(execution, r.ownedClaim(executionID).Instance)
				} else {
					lastErr = nil
				}
				if lastErr == nil {
					lastErr = r.clearTree(execution)
				}
			}
			if lastErr == nil {
				cleared = true
			} else {
				markErr := r.store.MarkFlowRuntimeClearingV2(opCtx, r.ownedClaim(executionID), "process_tree_not_clear")
				cancel()
				if markErr != nil {
					log.Printf("flow execution %s clearing state failed: %v", executionID, markErr)
				}
				if !r.retrySupervision(ctx, executionID, &lastErr) {
					return
				}
				continue
			}
		}
		if abnormal {
			// 清场成功后才允许补 interrupted/stopped 与 reservation；死亡报告、
			// clearance、收敛是三个独立事实，不能合并成一次“猜测成功”。
			lastErr = r.store.AttestFlowExecutionClearanceV2(opCtx, executionID, r.supervisorID(), "local_driver_wait_and_process_tree_clear")
			if lastErr == nil {
				lastErr = r.store.ReplayFlowRuntimeReceiptsV2(opCtx, r.ownedClaim(executionID))
			}
			if lastErr == nil {
				lastErr = r.store.RecoverFlowRuntimeExecutionV2(opCtx, r.ownedClaim(executionID), "driver_exited_abnormally")
			}
		}
		if lastErr == nil {
			_, lastErr = r.store.ConvergeFlowV2(opCtx, FlowV2SupervisorRequest{
				ExecutionID: executionID, ProcessGroupsEmpty: true, AttestedBy: r.supervisorID(),
			})
		}
		if lastErr == nil {
			lastErr = r.store.CompleteFlowRuntimeInstanceV2(opCtx, executionID)
		}
		cancel()
		if lastErr == nil {
			r.finishOwned(executionID)
			return
		}
		if !r.retrySupervision(ctx, executionID, &lastErr) {
			return
		}
	}
}

func (r *FlowV2Runtime) retrySupervision(ctx context.Context, executionID string, lastErr *error) bool {
	select {
	case <-ctx.Done():
		log.Printf("flow supervision stopped before execution %s converged: %v", executionID, *lastErr)
		r.finishOwned(executionID)
		return false
	case <-time.After(flowRuntimeRetryInterval):
		return true
	}
}

func (r *FlowV2Runtime) ownedClaim(executionID string) FlowV2Claim {
	r.mu.Lock()
	defer r.mu.Unlock()
	if owned := r.active[executionID]; owned != nil {
		return owned.claim
	}
	return FlowV2Claim{Execution: FlowExecution{ID: executionID}}
}

func (r *FlowV2Runtime) finishOwned(executionID string) {
	r.mu.Lock()
	delete(r.active, executionID)
	r.mu.Unlock()
	select {
	case r.wake <- struct{}{}:
	default:
	}
}

func (r *FlowV2Runtime) supervisorID() string {
	return fmt.Sprintf("%s/%s/%d/%s", r.config.HostID, r.config.BootID, r.config.OwnerPID, r.config.BinaryBuildID)
}

func (r *FlowV2Runtime) localExecutions() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]string, 0, len(r.active))
	for id := range r.active {
		out = append(out, id)
	}
	return out
}

// Drain 是显式发版排空入口。先同步关闭本副本 Claim 准入，再持久化 build 排空
// 行；持久化失败也不重新开放 Claim。只有 PG 证明整个 build 无 execution/driver
// 才释放排空行。期限到达只 Kill 本副本进程并如实报告，不伪造 clearance。
func (r *FlowV2Runtime) Drain(ctx context.Context) FlowDrainReport {
	// 即使已有另一个 Drain 持有 drainMu，本次调用也先关闭 Claim 准入；信号
	// 处理端可以据此确认“停止接新 Flow”已经生效，再关闭 HTTP。
	r.mu.Lock()
	r.draining = true
	r.mu.Unlock()
	r.drainMu.Lock()
	defer r.drainMu.Unlock()
	report := FlowDrainReport{BuildID: r.config.BinaryBuildID, Draining: true}
	now := r.now()
	drain, err := r.store.BeginFlowRuntimeDrainV2(ctx, r.config.BinaryBuildID, now, now.Add(r.config.DrainTimeout))
	report.Err = err
	if err != nil {
		report.RemainingLocal = r.localExecutions()
		return report
	}
	report.DrainAfter, report.ForceAfter = drain.DrainAfter, drain.ForceAfter
	timer := time.NewTimer(time.Until(drain.ForceAfter))
	defer timer.Stop()
	ticker := time.NewTicker(flowRuntimeRetryInterval)
	defer ticker.Stop()
	forceStarted := false
	forceKilled := false
	for {
		activity, activityErr := r.store.FlowRuntimeBuildActivityV2(ctx, r.config.BinaryBuildID)
		if activityErr != nil {
			report.Err = activityErr
		} else {
			report.RemainingBuild = activity
			if len(r.localExecutions()) == 0 && activity.Empty() {
				var released bool
				released, report.Err = r.store.ReleaseFlowRuntimeDrainV2(ctx, r.config.BinaryBuildID)
				report.Released = released
				if report.Err == nil {
					report.Draining = !released
					return report
				}
			}
		}
		if !forceStarted && !r.now().Before(drain.ForceAfter) {
			forceStarted = true
			report.ForceAttempted = true
			r.terminateOwned()
		}
		if forceStarted && !forceKilled && !r.now().Before(drain.ForceAfter.Add(r.config.ForceGrace)) {
			forceKilled = true
			r.killOwned()
		}
		if forceKilled && r.now().After(drain.ForceAfter.Add(r.config.ForceGrace+flowRuntimeRetryInterval)) {
			report.RemainingLocal = r.localExecutions()
			if report.Err == nil {
				report.Err = fmt.Errorf("flow drain deadline reached with %d local and %d build drivers still active",
					len(report.RemainingLocal), report.RemainingBuild.ActiveDrivers)
			}
			return report
		}
		select {
		case <-ctx.Done():
			report.RemainingLocal = r.localExecutions()
			if report.Err == nil {
				report.Err = ctx.Err()
			}
			return report
		case <-timer.C:
			// 下一轮立即执行 force 分支。
		case <-ticker.C:
		}
	}
}

func (r *FlowV2Runtime) terminateOwned() {
	r.mu.Lock()
	processes := make([]FlowProcess, 0, len(r.active))
	for _, owned := range r.active {
		processes = append(processes, owned.process)
	}
	r.mu.Unlock()
	for _, process := range processes {
		if terminator, ok := process.(interface{ Terminate() error }); ok {
			if err := terminator.Terminate(); err != nil {
				log.Printf("flow drain group terminate failed for pid %d: %v", process.PID(), err)
			}
		} else if err := process.Kill(); err != nil {
			log.Printf("flow drain group kill failed for pid %d: %v", process.PID(), err)
		}
	}
}

func (r *FlowV2Runtime) killOwned() {
	r.mu.Lock()
	processes := make([]FlowProcess, 0, len(r.active))
	for _, owned := range r.active {
		processes = append(processes, owned.process)
	}
	r.mu.Unlock()
	for _, process := range processes {
		if err := process.Kill(); err != nil {
			log.Printf("flow drain group kill failed for pid %d: %v", process.PID(), err)
		}
	}
}

// ReconcileStartup 可在 Start 前单独调用，也可由 Start 的 goroutine 调用。
// 它不直接杀进程；证据核验与清理必须由注入的 reconciler 完成。
func (r *FlowV2Runtime) ReconcileStartup(ctx context.Context) error {
	if r == nil || r.reconciler == nil {
		return fmt.Errorf("%w: startup reconciler is not configured", ErrFlowRuntimeNotReady)
	}
	return r.reconciler.ReconcileFlowRuntime(ctx, FlowRuntimeReconcileRequest{
		BinaryBuildID: r.config.BinaryBuildID, HostID: r.config.HostID, BootID: r.config.BootID,
		OwnerPID: r.config.OwnerPID, OwnerProcessStart: r.config.OwnerProcessStart,
	})
}

func (r *FlowV2Runtime) ActiveExecutions() []string { return r.localExecutions() }
func (r *FlowV2Runtime) Draining() bool             { return r.isDraining() }

// --- Claim-before-release Driver launcher --------------------------------------

const (
	flowRuntimeDriverLauncherArg  = "--tako-flow-driver-launch"
	flowRuntimeDriverLauncherMode = "flow-driver-launcher"
	flowRuntimeDriverMode         = "flow-driver"
)

type flowRuntimeDriverStartup struct {
	SchemaVersion int    `json:"schemaVersion"`
	FlowID        string `json:"flowId"`
	ExecutionID   string `json:"executionId"`
	AttemptID     string `json:"attemptId"`
	BinaryBuildID string `json:"binaryBuildId"`
}

// FlowRuntimeDriverStartup 是 launcher 与 flow-driver 共用的不可变启动身份。
type FlowRuntimeDriverStartup = flowRuntimeDriverStartup

// ParseFlowRuntimeDriverStartup 是启动 JSON 的唯一严格解析入口。除了限制大小，
// flowV2DecodeStrictObject 还拒绝重复键、未知字段、null、错误类型、尾随值和过深嵌套；
// 下面的业务校验补齐 encoding/json 无法区分的“缺字段”和零值。
func ParseFlowRuntimeDriverStartup(raw []byte) (FlowRuntimeDriverStartup, error) {
	var startup FlowRuntimeDriverStartup
	if len(raw) == 0 || len(raw) > flowRuntimeStartupMaxBytes {
		return startup, errors.New("invalid Flow Driver startup size")
	}
	if err := flowV2DecodeStrictObject(raw, &startup); err != nil {
		return FlowRuntimeDriverStartup{}, fmt.Errorf("invalid Flow Driver startup identity: %w", err)
	}
	// encoding/json 的字段匹配不区分大小写；启动身份不允许这种别名，必须五键
	// 原样出现且一个不多、一个不少。
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil || len(fields) != 5 {
		return FlowRuntimeDriverStartup{}, errors.New("invalid Flow Driver startup fields")
	}
	for _, name := range []string{"schemaVersion", "flowId", "executionId", "attemptId", "binaryBuildId"} {
		if _, ok := fields[name]; !ok {
			return FlowRuntimeDriverStartup{}, fmt.Errorf("missing Flow Driver startup field %s", name)
		}
	}
	if startup.SchemaVersion != 1 ||
		!flowV2IDPattern.MatchString(startup.FlowID) || !flowV2IDPattern.MatchString(startup.ExecutionID) ||
		startup.AttemptID == "" || startup.AttemptID != startup.ExecutionID ||
		strings.TrimSpace(startup.BinaryBuildID) == "" || startup.BinaryBuildID == "unavailable" ||
		strings.TrimSpace(startup.BinaryBuildID) != startup.BinaryBuildID {
		return FlowRuntimeDriverStartup{}, errors.New("invalid Flow Driver startup identity")
	}
	return startup, nil
}

// ReadFlowRuntimeDriverStartup 供内部入口从 stdin/pipe 消费同一契约；超限字节会
// 被读出来并明确拒绝，不能截断后把合法前缀误当成完整输入。
func ReadFlowRuntimeDriverStartup(r io.Reader) (FlowRuntimeDriverStartup, error) {
	if r == nil {
		return FlowRuntimeDriverStartup{}, errors.New("missing Flow Driver startup input")
	}
	raw, err := io.ReadAll(io.LimitReader(r, flowRuntimeStartupMaxBytes+1))
	if err != nil {
		return FlowRuntimeDriverStartup{}, fmt.Errorf("read Flow Driver startup: %w", err)
	}
	return ParseFlowRuntimeDriverStartup(raw)
}

type flowRuntimeOSLauncher struct{}

func (flowRuntimeOSLauncher) StartFlowDriverLauncher(ctx context.Context, spec FlowProcessSpec) (FlowRuntimeLaunchedProcess, error) {
	if err := ctx.Err(); err != nil {
		return FlowRuntimeLaunchedProcess{}, err
	}
	if spec.Command == "" {
		path, err := os.Executable()
		if err != nil {
			return FlowRuntimeLaunchedProcess{}, err
		}
		spec.Command = path
	}
	releaseR, releaseW, err := os.Pipe()
	if err != nil {
		return FlowRuntimeLaunchedProcess{}, err
	}
	stdinR, stdinW, err := os.Pipe()
	if err != nil {
		_ = releaseR.Close()
		_ = releaseW.Close()
		return FlowRuntimeLaunchedProcess{}, err
	}
	launcherEnv := map[string]string{
		"PATH": "/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin", "LANG": "C.UTF-8", "LC_ALL": "C.UTF-8",
		"TAKO_INTERNAL_MODE": flowRuntimeDriverLauncherMode,
	}
	for key, value := range sanitizeFlowDriverEnvironment(spec.Env) {
		launcherEnv[key] = value
	}
	launcherEnv["TAKO_INTERNAL_MODE"] = flowRuntimeDriverLauncherMode
	finalEnv := flowRuntimeSortedEnvironment(launcherEnv)
	attr := &syscall.SysProcAttr{}
	if runtime.GOOS == "darwin" {
		attr.Setsid = true
	} else {
		attr.Setpgid = true
	}
	cmd := exec.Command(spec.Command, flowRuntimeDriverLauncherArg)
	cmd.Dir = spec.Dir
	cmd.Env = finalEnv
	cmd.SysProcAttr = attr
	cmd.ExtraFiles = []*os.File{releaseR, stdinR} // fd 3 = release，fd 4 = startup stdin。
	// launcher 不读 stdin；启动 JSON 只经 fd 4 交给 exec 后的 Driver。
	// Driver 启动期的诊断不继承普通引擎的 stdout/stderr，也不接收普通 env。
	cmd.Stdout = nil
	cmd.Stderr = nil
	if err := cmd.Start(); err != nil {
		_ = releaseR.Close()
		_ = releaseW.Close()
		_ = stdinR.Close()
		_ = stdinW.Close()
		return FlowRuntimeLaunchedProcess{}, err
	}
	_ = releaseR.Close()
	_ = stdinR.Close()
	pid := cmd.Process.Pid
	pgid, err := flowdriver.ProcessGroupID(pid)
	if err != nil {
		_ = releaseW.Close()
		_ = stdinW.Close()
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return FlowRuntimeLaunchedProcess{}, err
	}
	start, err := flowRuntimeProcessStart(int32(pid))
	if err != nil {
		_ = releaseW.Close()
		_ = stdinW.Close()
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return FlowRuntimeLaunchedProcess{}, err
	}
	process := &flowRuntimeDriverProcess{cmd: cmd, pid: pid, pgid: pgid, start: start, waitDone: make(chan struct{})}
	var abortOnce sync.Once
	abort := func() {
		abortOnce.Do(func() {
			_ = stdinW.Close()
			_ = releaseW.Close() // EOF 让未释放 launcher 自行失败退出。
			_ = process.Kill()
			done := make(chan struct{})
			go func() { _ = process.Wait(); close(done) }()
			select {
			case <-done:
			case <-time.After(2 * time.Second):
			}
			_ = process.Clear()
		})
	}
	var releaseOnce sync.Once
	release := func(startup []byte) error {
		var releaseErr error
		releaseOnce.Do(func() {
			if _, err := ParseFlowRuntimeDriverStartup(startup); err != nil {
				releaseErr = err
				return
			}
			if _, err = stdinW.Write(startup); err != nil {
				releaseErr = err
				return
			}
			if err = stdinW.Close(); err != nil {
				releaseErr = err
				return
			}
			if _, err = releaseW.Write([]byte{1}); err != nil {
				releaseErr = err
				return
			}
			releaseErr = releaseW.Close()
		})
		return releaseErr
	}
	return FlowRuntimeLaunchedProcess{Process: process, Release: release, Abort: abort}, nil
}

type flowRuntimeDriverProcess struct {
	cmd      *exec.Cmd
	pid      int
	pgid     int
	start    string
	waitDone chan struct{}
	waitOnce sync.Once
	waitErr  error
}

func (p *flowRuntimeDriverProcess) PID() int             { return p.pid }
func (p *flowRuntimeDriverProcess) PGID() int            { return p.pgid }
func (p *flowRuntimeDriverProcess) ProcessStart() string { return p.start }
func (p *flowRuntimeDriverProcess) Resource() (map[string]any, error) {
	return map[string]any{"sampledAt": time.Now().UTC().Format(time.RFC3339Nano)}, nil
}
func (p *flowRuntimeDriverProcess) Wait() error {
	p.waitOnce.Do(func() { p.waitErr = p.cmd.Wait(); close(p.waitDone) })
	return p.waitErr
}
func (p *flowRuntimeDriverProcess) Terminate() error {
	return p.signalCurrent(syscall.SIGTERM)
}

func (p *flowRuntimeDriverProcess) Kill() error {
	return p.signalCurrent(syscall.SIGKILL)
}

func (p *flowRuntimeDriverProcess) signalCurrent(signal syscall.Signal) error {
	if p.pgid <= 0 || p.pgid == syscall.Getpgrp() {
		return errors.New("unsafe Flow Driver process group")
	}
	start, err := flowProcessStart(p.pid)
	if err != nil {
		if errors.Is(err, syscall.ESRCH) {
			return fmt.Errorf("%w: Driver process identity exited", ErrFlowGroupNotClear)
		}
		return err
	}
	if start != p.start {
		return fmt.Errorf("%w: Driver process identity changed", ErrFlowGroupNotClear)
	}
	err = syscall.Kill(-p.pgid, signal)
	if errors.Is(err, syscall.ESRCH) {
		return fmt.Errorf("%w: Driver process group is not clear", ErrFlowGroupNotClear)
	}
	return err
}
func (p *flowRuntimeDriverProcess) Clear() error {
	members, err := flowRuntimeProcessGroupMembers(p.pgid)
	if err != nil {
		return err
	}
	if len(members) != 0 {
		return fmt.Errorf("%w: pgid=%d members=%d", ErrFlowGroupNotClear, p.pgid, len(members))
	}
	return nil
}

func flowRuntimeProcessGroupMembers(pgid int) ([]int, error) {
	if pgid <= 0 {
		return nil, errors.New("invalid Flow process group")
	}
	var out []int
	if runtime.GOOS == "linux" {
		entries, err := os.ReadDir("/proc")
		if err != nil {
			return nil, err
		}
		for _, entry := range entries {
			pid, err := strconv.Atoi(entry.Name())
			if err != nil {
				continue
			}
			raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			if err != nil {
				return nil, err
			}
			idx := strings.LastIndexByte(string(raw), ')')
			if idx < 0 {
				return nil, errors.New("invalid /proc stat while checking Flow process group")
			}
			fields := strings.Fields(string(raw[idx+1:]))
			if len(fields) < 3 {
				return nil, errors.New("short /proc stat while checking Flow process group")
			}
			state := fields[0]
			if state == "Z" || state == "X" {
				continue
			}
			actual, err := strconv.Atoi(fields[2])
			if err != nil {
				return nil, err
			}
			if actual == pgid {
				out = append(out, pid)
			}
		}
		return out, nil
	}
	if runtime.GOOS == "darwin" {
		raw, err := exec.Command("ps", "-axo", "pid=,pgid=,stat=").Output()
		if err != nil {
			return nil, err
		}
		for _, line := range strings.Split(string(raw), "\n") {
			fields := strings.Fields(line)
			if len(fields) != 3 {
				continue
			}
			pid, err1 := strconv.Atoi(fields[0])
			group, err2 := strconv.Atoi(fields[1])
			if err1 != nil || err2 != nil {
				return nil, errors.New("invalid ps output while checking Flow process group")
			}
			if strings.HasPrefix(fields[2], "Z") || strings.HasPrefix(fields[2], "X") {
				continue
			}
			if group == pgid {
				out = append(out, pid)
			}
		}
		return out, nil
	}
	return nil, errors.New("unsupported Flow process platform")
}

func flowRuntimeSortedEnvironment(env map[string]string) []string {
	keys := make([]string, 0, len(env))
	for key := range env {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	out := make([]string, 0, len(keys))
	for _, key := range keys {
		out = append(out, key+"="+env[key])
	}
	return out
}

func init() {
	if len(os.Args) != 2 || os.Args[1] != flowRuntimeDriverLauncherArg || os.Getenv("TAKO_INTERNAL_MODE") != flowRuntimeDriverLauncherMode {
		return
	}
	if err := runFlowRuntimeDriverLauncher(); err != nil {
		os.Exit(1)
	}
	os.Exit(0)
}

func runFlowRuntimeDriverLauncher() error {
	release := os.NewFile(3, "flow-driver-release")
	if release == nil {
		return errors.New("missing Flow Driver release pipe")
	}
	defer release.Close()
	var token [1]byte
	if _, err := io.ReadFull(release, token[:]); err != nil || token[0] != 1 {
		return errors.New("Flow Driver was not released after Claim")
	}
	_ = release.Close()
	startup := os.NewFile(4, "flow-driver-startup")
	if startup == nil {
		return errors.New("missing Flow Driver startup pipe")
	}
	defer startup.Close()
	startupRaw, err := io.ReadAll(io.LimitReader(startup, flowRuntimeStartupMaxBytes+1))
	if err != nil || len(startupRaw) > flowRuntimeStartupMaxBytes {
		return errors.New("invalid Flow Driver startup size")
	}
	identity, err := ParseFlowRuntimeDriverStartup(startupRaw)
	if err != nil {
		return err
	}
	stdinR, stdinW, err := os.Pipe()
	if err != nil {
		return err
	}
	defer stdinR.Close()
	if err := unix.Dup2(int(stdinR.Fd()), int(os.Stdin.Fd())); err != nil {
		_ = stdinW.Close()
		return errors.New("hand off Flow Driver startup pipe failed")
	}
	restored := make(chan error, 1)
	go func() {
		restored <- writeFlowAll(stdinW, startupRaw)
		_ = stdinW.Close()
	}()
	launcherIdentity := flowAcceptanceProcessIdentity("launcher", &flowAcceptanceSelfProcess{}, FlowDriverExecution{FlowID: identity.FlowID, ID: identity.ExecutionID})
	launcherIdentity.ReleasedAt = flowAcceptanceTime()
	if err := pauseFlowAcceptanceWindow("released_before_exec", launcherIdentity); err != nil {
		_ = stdinW.Close()
		return err
	}
	if err := <-restored; err != nil {
		return errors.New("restore Flow Driver startup pipe failed")
	}
	path, err := os.Executable()
	if err != nil {
		return err
	}
	env := append([]string(nil), os.Environ()...)
	for i := range env {
		if strings.HasPrefix(env[i], "TAKO_INTERNAL_MODE=") {
			env[i] = "TAKO_INTERNAL_MODE=" + flowRuntimeDriverMode
		}
	}
	return syscall.Exec(path, []string{path}, env)
}

// --- Startup reconciliation ----------------------------------------------------

// flowRuntimeReconcileOS 把可杀性隔离在核心判定之外，便于确定性测试“身份不匹配
// 绝不发信号”和“组未空绝不收敛”。生产实现只接受本 host/boot 的持久化身份。
type flowRuntimeReconcileOS interface {
	ProcessStart(int32) (string, error)
	Kill(FlowExecution, FlowDriverInstance) error
	Clear(FlowExecution) error
}

type flowRuntimeReconcileBackend interface {
	List(context.Context, string) ([]FlowV2Claim, error)
	Mark(context.Context, FlowV2Claim, string) error
	ReplayReceipts(context.Context, FlowV2Claim) error
	Settle(context.Context, FlowV2Claim, string) error
}

type flowRuntimePGReconciler struct {
	backend flowRuntimeReconcileBackend
	os      flowRuntimeReconcileOS
	grace   time.Duration
}

func (s *Store) ReconcileFlowRuntime(ctx context.Context, req FlowRuntimeReconcileRequest) error {
	if s == nil || s.db == nil {
		return errors.New("flow runtime reconciliation database is unavailable")
	}
	return (&flowRuntimePGReconciler{
		backend: flowRuntimeStoreReconcileBackend{store: s}, os: flowRuntimeReconcileOSImpl{}, grace: flowRuntimeForceGrace,
	}).ReconcileFlowRuntime(ctx, req)
}

func (r *flowRuntimePGReconciler) ReconcileFlowRuntime(ctx context.Context, req FlowRuntimeReconcileRequest) error {
	if r == nil || r.backend == nil || r.os == nil || ctx == nil {
		return errors.New("flow runtime reconciler is not configured")
	}
	if strings.TrimSpace(req.BinaryBuildID) == "" || req.BinaryBuildID == "unavailable" ||
		strings.TrimSpace(req.HostID) == "" || strings.TrimSpace(req.BootID) == "" ||
		req.OwnerPID <= 0 || strings.TrimSpace(req.OwnerProcessStart) == "" {
		return errors.New("incomplete local Flow runtime reconciliation identity")
	}
	ownerStart, err := r.os.ProcessStart(req.OwnerPID)
	if err != nil || ownerStart != req.OwnerProcessStart {
		return fmt.Errorf("flow runtime owner identity cannot be verified: %v", err)
	}
	claims, err := r.backend.List(ctx, req.BinaryBuildID)
	if err != nil {
		return err
	}
	var failures []error
	for _, claim := range claims {
		if err := r.reconcileOne(ctx, req, claim); err != nil {
			failures = append(failures, fmt.Errorf("execution %s: %w", claim.Execution.ID, err))
		}
	}
	return errors.Join(failures...)
}

func (r *flowRuntimePGReconciler) reconcileOne(ctx context.Context, req FlowRuntimeReconcileRequest, claim FlowV2Claim) error {
	instance := claim.Instance
	// 异机记录只能留给那台机器自己对账。这里连 PID 都不读取，避免把别机的
	// PID 复用成本机进程后误杀，也不能据此写本机 Flow 终态。
	if instance.HostID != req.HostID || instance.BootID != req.BootID {
		log.Printf("flow runtime leaves foreign execution %s untouched (host/boot mismatch)", claim.Execution.ID)
		return nil
	}
	if instance.PID <= 0 || instance.ProcessStart == "" {
		return errors.New("persisted Driver identity is incomplete")
	}
	ownerAlive := instance.OwnerPID == req.OwnerPID && instance.OwnerProcessStart == req.OwnerProcessStart
	if !ownerAlive {
		if instance.OwnerPID <= 0 || instance.OwnerProcessStart == "" {
			return errors.New("persisted owner identity is incomplete")
		}
		ownerStart, ownerErr := r.os.ProcessStart(instance.OwnerPID)
		ownerAlive = ownerErr == nil && ownerStart == instance.OwnerProcessStart
		if ownerErr != nil && !errors.Is(ownerErr, syscall.ESRCH) && !errors.Is(ownerErr, os.ErrNotExist) {
			return fmt.Errorf("verify owner PID+processStart: %w", ownerErr)
		}
	}
	// A live owner remains responsible for its execution, even when its Driver
	// has already died. Another same-host replica must not take over that work.
	if ownerAlive {
		return nil
	}
	driverStart, driverErr := r.os.ProcessStart(instance.PID)
	driverAlive := driverErr == nil && driverStart == instance.ProcessStart
	if driverErr != nil && !errors.Is(driverErr, syscall.ESRCH) && !errors.Is(driverErr, os.ErrNotExist) {
		return fmt.Errorf("verify Driver PID+processStart: %w", driverErr)
	}
	state := "dead"
	if driverAlive {
		state = "orphaned"
	}
	if err := r.backend.Mark(ctx, claim, state); err != nil {
		return err
	}
	// 对活 orphan，即使 root cgroup/名册看起来为空，也必须先终止已核实的
	// Driver 本体并确认同一 PID+start 消失。Kill 返回成功不是消失证明。
	if err := r.os.Kill(claim.Execution, instance); err != nil {
		return fmt.Errorf("clear local orphan process tree: %w", err)
	}
	if driverAlive {
		if err := r.waitDriverGone(ctx, instance); err != nil {
			return err
		}
	}
	if err := r.waitClear(ctx, claim.Execution); err != nil {
		return err
	}
	// 先补 spool 用量，再把仍 running 的 execution 收成 interrupted/stopped。
	// 损坏 spool、验签失败或 PG 失败都会在这里返回，Flow 不会提前终结。
	if err := r.backend.ReplayReceipts(ctx, claim); err != nil {
		return fmt.Errorf("replay Flow receipt spool: %w", err)
	}
	supervisorID := fmt.Sprintf("%s/%s/%d/%s", req.HostID, req.BootID, req.OwnerPID, req.BinaryBuildID)
	return r.backend.Settle(ctx, claim, supervisorID)
}

func (r *flowRuntimePGReconciler) waitDriverGone(ctx context.Context, instance FlowDriverInstance) error {
	grace := r.grace
	if grace <= 0 {
		grace = flowRuntimeForceGrace
	}
	deadline := time.NewTimer(grace)
	defer deadline.Stop()
	ticker := time.NewTicker(25 * time.Millisecond)
	defer ticker.Stop()
	for {
		start, err := r.os.ProcessStart(instance.PID)
		if errors.Is(err, syscall.ESRCH) || errors.Is(err, os.ErrNotExist) || (err == nil && start != instance.ProcessStart) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("verify orphan disappearance: %w", err)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-deadline.C:
			return errors.New("orphan Driver PID+processStart did not disappear")
		case <-ticker.C:
		}
	}
}

func (r *flowRuntimePGReconciler) waitClear(ctx context.Context, execution FlowExecution) error {
	grace := r.grace
	if grace <= 0 {
		grace = flowRuntimeForceGrace
	}
	deadline := time.NewTimer(grace)
	defer deadline.Stop()
	ticker := time.NewTicker(25 * time.Millisecond)
	defer ticker.Stop()
	for {
		err := r.os.Clear(execution)
		if err == nil {
			return nil
		}
		if !errors.Is(err, ErrFlowGroupNotClear) {
			return fmt.Errorf("verify process group/cgroup clearance: %w", err)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-deadline.C:
			return fmt.Errorf("%w: stale Driver tree remains occupied", ErrFlowGroupNotClear)
		case <-ticker.C:
		}
	}
}

type flowRuntimeStoreReconcileBackend struct{ store *Store }

func (b flowRuntimeStoreReconcileBackend) List(ctx context.Context, _ string) ([]FlowV2Claim, error) {
	var instances []FlowDriverInstance
	// 启动对账覆盖所有未结束实例，不能只扫当前 build。异机/异 boot 的记录由
	// reconcileOne 在读取 PID 前跳过，不读、不杀、也不写终态。
	if err := b.store.db.WithContext(ctx).Where("ended_at IS NULL").Order("started_at,instance_id").Find(&instances).Error; err != nil {
		return nil, err
	}
	out := make([]FlowV2Claim, 0, len(instances))
	for _, instance := range instances {
		var execution FlowExecution
		if err := b.store.db.WithContext(ctx).Where("driver_instance_id=? AND status<>?", instance.InstanceID, FlowExecutionQueued).First(&execution).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				continue
			}
			return nil, err
		}
		var flow FlowRun
		if err := b.store.db.WithContext(ctx).Where("id=?", execution.FlowID).First(&flow).Error; err != nil {
			return nil, err
		}
		out = append(out, FlowV2Claim{Flow: flow, Execution: execution, Instance: instance})
	}
	return out, nil
}

func (b flowRuntimeStoreReconcileBackend) Mark(ctx context.Context, claim FlowV2Claim, state string) error {
	res := b.store.db.WithContext(ctx).Model(&FlowDriverInstance{}).Where("instance_id=? AND ended_at IS NULL", claim.Instance.InstanceID).Update("state", state)
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected != 1 {
		return ErrFlowV2StateConflict
	}
	return b.store.MarkFlowRuntimeClearingV2(ctx, claim, "startup_reconciliation_"+state)
}

func (s *Store) ReplayFlowRuntimeReceiptsV2(ctx context.Context, claim FlowV2Claim) error {
	return flowRuntimeStoreReconcileBackend{store: s}.ReplayReceipts(ctx, claim)
}

func (b flowRuntimeStoreReconcileBackend) ReplayReceipts(ctx context.Context, claim FlowV2Claim) error {
	projectRoot, err := runengine.WorkspaceDir(b.store.core.WorkspaceRoot(), claim.Flow.TenantID, claim.Flow.WorkspaceID)
	if err != nil {
		return err
	}
	root := filepath.Join(projectRoot, "runtime", "flows", claim.Flow.ID, claim.Execution.ID)
	items, err := ReadFlowReceiptSpool(root)
	if err != nil {
		return err
	}
	if len(items) == 0 {
		return nil
	}
	var keys []FlowModelUsageKey
	if err := b.store.db.WithContext(ctx).Where("driver_instance_id=? AND revoked_at IS NULL", claim.Instance.InstanceID).Order("created_at,key_id").Find(&keys).Error; err != nil {
		return err
	}
	return ReplayFlowReceiptSpoolKeys(ctx, root, keys, &flowDriverPGStore{Store: b.store})
}

func (b flowRuntimeStoreReconcileBackend) Settle(ctx context.Context, claim FlowV2Claim, supervisorID string) error {
	execution, err := b.store.GetFlowRuntimeExecutionV2(ctx, claim.Execution.ID)
	if err != nil {
		return err
	}
	if !flowExecutionTerminal(execution.Status) {
		if err := b.store.RecordFlowDriverDeathV2(ctx, execution.ID, supervisorID); err != nil {
			return err
		}
		if err := b.store.AttestFlowExecutionClearanceV2(ctx, execution.ID, supervisorID, "startup_reconciliation_process_tree_clear"); err != nil {
			return err
		}
		if err := b.store.RecoverFlowRuntimeExecutionV2(ctx, claim, "driver_missing_at_startup"); err != nil {
			return err
		}
	}
	if _, err := b.store.ConvergeFlowV2(ctx, FlowV2SupervisorRequest{
		ExecutionID: execution.ID, ProcessGroupsEmpty: true, AttestedBy: supervisorID,
	}); err != nil {
		return err
	}
	return b.store.CompleteFlowRuntimeInstanceV2(ctx, execution.ID)
}

func (s *Store) GetFlowRuntimeExecutionV2(ctx context.Context, executionID string) (FlowExecution, error) {
	var execution FlowExecution
	if s == nil || s.db == nil || executionID == "" {
		return execution, errors.New("invalid Flow runtime execution lookup")
	}
	err := s.db.WithContext(ctx).Where("id=?", executionID).First(&execution).Error
	return execution, err
}

type flowRuntimeReconcileOSImpl struct{}

func (flowRuntimeReconcileOSImpl) ProcessStart(pid int32) (string, error) {
	return flowProcessStart(int(pid))
}

func (flowRuntimeReconcileOSImpl) Kill(execution FlowExecution, instance FlowDriverInstance) error {
	platform := flowOSProcessPlatform{cgroupRoot: "/sys/fs/cgroup"}
	leader := FlowProcessIdentity{Role: "driver", PID: int(instance.PID), PGID: int(instance.PID), ProcessStart: instance.ProcessStart}
	if runtime.GOOS == "linux" && execution.RootCgroup != "" {
		if _, err := os.Stat(execution.RootCgroup); errors.Is(err, os.ErrNotExist) {
			return nil // cgroup 已不存在时没有可杀对象；Clear 仍会独立核验空树。
		}
		if execution.DriverCgroup != "" {
			pids, err := readFlowCgroupPIDs(execution.DriverCgroup)
			if err != nil {
				return err
			}
			if flowContainsInt(pids, int(instance.PID)) {
				start, err := flowProcessStart(int(instance.PID))
				if err != nil || start != instance.ProcessStart {
					return ErrFlowRuntimeOwnership
				}
			}
		}
		return platform.Kill(FlowProcessLeaf{Cgroup: execution.RootCgroup}, leader)
	}
	roster, err := flowRuntimeRoster(execution.RootPIDsJSON)
	if err != nil {
		return err
	}
	if len(roster) == 0 {
		roster = []FlowProcessIdentity{leader}
	}
	seen := make(map[int]bool)
	for _, identity := range roster {
		if identity.PGID <= 0 || identity.PGID == syscall.Getpgrp() || seen[identity.PGID] {
			continue
		}
		seen[identity.PGID] = true
		if err := platform.Kill(FlowProcessLeaf{PGID: identity.PGID}, identity); err != nil {
			return err
		}
	}
	return nil
}

func (flowRuntimeReconcileOSImpl) Clear(execution FlowExecution) error {
	if runtime.GOOS == "linux" && execution.RootCgroup != "" {
		empty, err := flowRuntimeCgroupTreeEmpty(execution.RootCgroup)
		if err != nil {
			return err
		}
		if !empty {
			return ErrFlowGroupNotClear
		}
		return nil
	}
	roster, err := flowRuntimeRoster(execution.RootPIDsJSON)
	if err != nil {
		return err
	}
	if len(roster) == 0 && execution.DriverPID != nil {
		roster = append(roster, FlowProcessIdentity{PID: int(*execution.DriverPID), PGID: int(*execution.DriverPID), ProcessStart: execution.DriverProcessStart})
	}
	seen := make(map[int]bool)
	for _, identity := range roster {
		if identity.PGID <= 0 || seen[identity.PGID] {
			continue
		}
		seen[identity.PGID] = true
		members, err := flowRuntimeProcessGroupMembers(identity.PGID)
		if err != nil {
			return err
		}
		if len(members) != 0 {
			return ErrFlowGroupNotClear
		}
	}
	return nil
}

func flowRuntimeRoster(raw string) ([]FlowProcessIdentity, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || trimmed == "[]" {
		return nil, nil
	}
	if trimmed == "null" {
		return nil, errors.New("persisted Flow process roster is null")
	}
	var roster []FlowProcessIdentity
	if err := flowV2DecodeStrictObject([]byte(raw), &roster); err != nil {
		return nil, fmt.Errorf("invalid persisted Flow process roster: %w", err)
	}
	return roster, nil
}

func flowContainsInt(values []int, want int) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

func flowRuntimeCgroupTreeEmpty(root string) (bool, error) {
	populated, err := flowCgroupTreeHasProcesses(root)
	return !populated, err
}

// --- Store supervisor helpers -------------------------------------------------
// 这些方法只写 supervisor 事实，不写 Flow succeeded/stopped/waiting_user；后者
// 统一经 ConvergeFlowV2 的同事务通知路径。锁序固定 Flow → execution → call →
// reservation → tenant/storage，禁止先锁 execution 再回头锁 Flow。

func (s *Store) MarkFlowRuntimeClearingV2(ctx context.Context, claim FlowV2Claim, reason string) error {
	if s == nil || claim.Execution.ID == "" {
		return errors.New("invalid flow runtime clearing request")
	}
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var flow FlowRun
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id=?", claim.Execution.FlowID).First(&flow).Error; err != nil {
			return err
		}
		var execution FlowExecution
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id=?", claim.Execution.ID).First(&execution).Error; err != nil {
			return err
		}
		now := flowV2Now()
		updates := map[string]any{"updated_at": now}
		if flow.Status != FlowStatusSucceeded && flow.Status != FlowStatusStopped && flow.Status != FlowStatusWaitingUser && flow.Status != FlowStatusHandedOff {
			updates["status"] = FlowStatusStopping
			if flow.StopIntent == "" {
				updates["stop_intent"] = FlowStopRecover
			}
		}
		if err := tx.Model(&FlowRun{}).Where("id=?", flow.ID).Updates(updates).Error; err != nil {
			return err
		}
		if err := tx.Model(&FlowDriverInstance{}).Where("instance_id=?", execution.DriverInstanceID).Updates(map[string]any{"state": "draining"}).Error; err != nil {
			return err
		}
		eid := execution.ID
		return appendFlowV2EventTx(tx, flow, FlowEventStopRequested, "supervisor waiting for process clearance", `{}`, &eid, nil)
	})
}

func (s *Store) RecoverFlowRuntimeExecutionV2(ctx context.Context, claim FlowV2Claim, reason string) error {
	if s == nil || claim.Execution.ID == "" || reason == "" {
		return errors.New("invalid flow runtime recovery request")
	}
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		flow, execution, err := lockFlowExecutionEpochTx(tx, claim.Execution.FlowID, claim.Execution.ID, claim.Execution.DriverLeaseEpoch)
		if errors.Is(err, ErrFlowV2LeaseConflict) {
			// Driver 可能已正常落终态；保持原终态，绝不覆盖 succeeded/failed。
			var current FlowExecution
			if err := tx.Where("id=?", claim.Execution.ID).First(&current).Error; err != nil {
				return err
			}
			if current.Status != FlowExecutionRunning && current.Status != FlowExecutionQueued {
				return nil
			}
			return err
		}
		if err != nil {
			return err
		}
		root, err := lockFlowRootTx(tx, flow)
		if err != nil {
			return err
		}
		now := flowV2Now()
		var calls []FlowAgentCall
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("execution_id=? AND status IN (?,?)", execution.ID, FlowCallQueued, FlowCallRunning).Order("call_seq").Find(&calls).Error; err != nil {
			return err
		}
		for i := range calls {
			call := calls[i]
			if err := tx.Model(&FlowAgentCall{}).Where("id=? AND status IN (?,?)", call.ID, FlowCallQueued, FlowCallRunning).Updates(map[string]any{
				"status": FlowCallInterrupted, "cancel_reason": reason, "finished_at": now, "updated_at": now,
			}).Error; err != nil {
				return err
			}
			call.Status = FlowCallInterrupted
			if err := releaseFlowCallReservationTx(tx, root, call, now); err != nil {
				return err
			}
			cid := call.ID
			if err := appendFlowV2EventTx(tx, flow, FlowEventCallFinished, "process cleared; call interrupted", `{}`, &execution.ID, &cid); err != nil {
				return err
			}
		}
		status := FlowExecutionInterrupted
		if flow.StopIntent == FlowStopAbandon {
			status = FlowExecutionStopped
		}
		if err := tx.Model(&FlowExecution{}).Where("id=? AND status=?", execution.ID, FlowExecutionRunning).Updates(map[string]any{
			"status": status, "error_code": "driver_exited_abnormally", "error_message": reason,
			"finished_at": now, "updated_at": now,
		}).Error; err != nil {
			return err
		}
		eid := execution.ID
		return appendFlowV2EventTx(tx, flow, FlowEventExecutionFinished, "supervisor recovered execution after clearance", `{}`, &eid, nil)
	})
}

func (s *Store) ReleaseFlowRuntimeDriverV2(ctx context.Context, claim FlowV2Claim) error {
	if s == nil || claim.Execution.ID == "" || claim.Instance.PID <= 0 || claim.Instance.ProcessStart == "" {
		return errors.New("invalid Flow Driver release request")
	}
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var flow FlowRun
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id=?", claim.Execution.FlowID).First(&flow).Error; err != nil {
			return err
		}
		var execution FlowExecution
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id=? AND driver_instance_id=?", claim.Execution.ID, claim.Instance.InstanceID).First(&execution).Error; err != nil {
			return err
		}
		if execution.DriverPID == nil || *execution.DriverPID != claim.Instance.PID || execution.DriverProcessStart != claim.Instance.ProcessStart || execution.Status != FlowExecutionRunning {
			return ErrFlowRuntimeOwnership
		}
		now := flowV2Now()
		res := tx.Model(&FlowDriverInstance{}).Where("instance_id=? AND pid=? AND process_start=? AND released_at IS NULL", claim.Instance.InstanceID, claim.Instance.PID, claim.Instance.ProcessStart).Updates(map[string]any{"released_at": now})
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected != 1 {
			return ErrFlowV2StateConflict
		}
		eid := execution.ID
		return appendFlowV2EventTx(tx, flow, FlowEventExecutionStarted, "driver launcher released", `{}`, &eid, nil)
	})
}

func (s *Store) CompleteFlowRuntimeInstanceV2(ctx context.Context, executionID string) error {
	if s == nil || executionID == "" {
		return errors.New("invalid flow runtime instance completion")
	}
	now := flowV2Now()
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var execution FlowExecution
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id=?", executionID).First(&execution).Error; err != nil {
			return err
		}
		if execution.Status == FlowExecutionRunning || execution.Status == FlowExecutionQueued {
			return ErrFlowV2StateConflict
		}
		return tx.Model(&FlowDriverInstance{}).Where("instance_id=?", execution.DriverInstanceID).Updates(map[string]any{
			"state": "dead", "ended_at": now, "released_at": now,
		}).Error
	})
}

func (s *Store) BeginFlowRuntimeDrainV2(ctx context.Context, buildID string, now, forceAfter time.Time) (FlowDrainingBuild, error) {
	if s == nil || buildID == "" || buildID == "unavailable" || forceAfter.IsZero() {
		return FlowDrainingBuild{}, errors.New("invalid flow runtime drain request")
	}
	var out FlowDrainingBuild
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// 重复/并发命令不延长 force_after。唯一键冲突时读取已提交的原期限。
		candidate := FlowDrainingBuild{BinaryBuildID: buildID, RequestedAt: now, DrainAfter: now, ForceAfter: forceAfter}
		res := tx.Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "binary_build_id"}}, DoNothing: true}).Create(&candidate)
		if res.Error != nil {
			return res.Error
		}
		return tx.Where("binary_build_id=?", buildID).First(&out).Error
	})
	return out, err
}

func (s *Store) FlowRuntimeBuildActivityV2(ctx context.Context, buildID string) (FlowRuntimeBuildActivity, error) {
	var out FlowRuntimeBuildActivity
	if s == nil || buildID == "" {
		return out, errors.New("invalid flow runtime build")
	}
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Model(&FlowExecution{}).Where("binary_build_id=? AND status IN (?,?)", buildID, FlowExecutionQueued, FlowExecutionRunning).Count(&out.ActiveExecutions).Error; err != nil {
			return err
		}
		return tx.Model(&FlowDriverInstance{}).Where("binary_build_id=? AND ended_at IS NULL", buildID).Count(&out.ActiveDrivers).Error
	})
	return out, err
}

func (s *Store) ReleaseFlowRuntimeDrainV2(ctx context.Context, buildID string) (bool, error) {
	if s == nil || buildID == "" {
		return false, errors.New("invalid flow runtime build")
	}
	var released bool
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var drain FlowDrainingBuild
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("binary_build_id=?", buildID).First(&drain).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return nil
			}
			return err
		}
		var executions, drivers int64
		if err := tx.Model(&FlowExecution{}).Where("binary_build_id=? AND status IN (?,?)", buildID, FlowExecutionQueued, FlowExecutionRunning).Count(&executions).Error; err != nil {
			return err
		}
		if err := tx.Model(&FlowDriverInstance{}).Where("binary_build_id=? AND ended_at IS NULL", buildID).Count(&drivers).Error; err != nil {
			return err
		}
		if executions != 0 || drivers != 0 {
			return nil
		}
		if drain.ReleasedAt != nil {
			released = true
			return nil
		}
		now := flowV2Now()
		if err := tx.Model(&FlowDrainingBuild{}).Where("binary_build_id=? AND released_at IS NULL", buildID).Updates(map[string]any{"released_at": now}).Error; err != nil {
			return err
		}
		released = true
		return nil
	})
	return released, err
}

// --- Local identity -----------------------------------------------------------

func flowRuntimeBootID() (string, error) {
	if runtime.GOOS == "linux" {
		raw, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
		return strings.TrimSpace(string(raw)), err
	}
	if runtime.GOOS == "darwin" {
		raw, err := os.ReadFile("/var/run/com.apple.boot.boottime")
		if err == nil {
			return fmt.Sprintf("%x", sha256.Sum256(raw)), nil
		}
		raw, err = exec.Command("/usr/sbin/sysctl", "-n", "kern.boottime").Output()
		if err == nil && len(strings.TrimSpace(string(raw))) > 0 {
			return fmt.Sprintf("%x", sha256.Sum256(raw)), nil
		}
	}
	return "", errors.New("unsupported platform or boot identity unavailable")
}

func flowRuntimeProcessStart(pid int32) (string, error) {
	if runtime.GOOS == "linux" {
		raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
		if err != nil {
			return "", err
		}
		idx := strings.LastIndexByte(string(raw), ')')
		if idx < 0 {
			return "", errors.New("invalid /proc stat")
		}
		fields := strings.Fields(string(raw[idx+1:]))
		if len(fields) < 20 {
			return "", errors.New("short /proc stat")
		}
		return fields[19], nil
	}
	if runtime.GOOS == "darwin" {
		// 与 flow_v2_runtime_store.go 的 owner 校验保持同一身份格式。
		out, err := exec.Command("ps", "-p", strconv.Itoa(int(pid)), "-o", "lstart=").Output()
		return strings.Join(strings.Fields(string(out)), " "), err
	}
	return "", errors.New("unsupported platform")
}

func sanitizeFlowRuntimeError(err error) string {
	if err == nil {
		return ""
	}
	msg := err.Error()
	if len(msg) > 512 {
		msg = msg[:512]
	}
	return strings.ReplaceAll(strings.ReplaceAll(msg, "\n", " "), "\r", " ")
}
