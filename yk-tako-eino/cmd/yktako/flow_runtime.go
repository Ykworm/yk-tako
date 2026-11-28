package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	goruntime "runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"yk-tako-eino/internal/config"
	"yk-tako-eino/internal/runengine"
)

// flowRuntimeOptions 对应施工包 §14.1；存储与进程对象由普通引擎的真实装配传入。
type flowRuntimeOptions struct {
	Interval              time.Duration
	MaxDrivers            int
	Heartbeat             time.Duration
	Lease                 time.Duration
	DrainTimeout          time.Duration
	StopGrace             time.Duration
	CallStorageBytes      int64
	ExecutionStorageBytes int64
	NetNSPrefix           string
	BinaryBuildID         string
	WorkspaceRoot         string
	BinaryPath            string
	CgroupRoot            string
	Network               runengine.FlowNetworkProvider
	DriverEnv             map[string]string
}

func (o flowRuntimeOptions) validate() error {
	if o.MaxDrivers < 1 {
		return errors.New("-flow-max-drivers must be at least 1")
	}
	if o.Heartbeat <= 0 {
		return errors.New("-flow-heartbeat must be greater than zero")
	}
	if o.Lease <= 0 {
		return errors.New("-flow-lease must be greater than zero")
	}
	if o.DrainTimeout <= 0 {
		return errors.New("-flow-drain-timeout must be greater than zero")
	}
	if o.StopGrace <= 0 {
		return errors.New("-flow-stop-grace must be greater than zero")
	}
	if o.CallStorageBytes <= 0 || o.ExecutionStorageBytes < o.CallStorageBytes {
		return errors.New("Flow execution storage limit must cover one call reservation")
	}
	if strings.TrimSpace(o.WorkspaceRoot) == "" || !filepath.IsAbs(o.WorkspaceRoot) {
		return errors.New("Flow workspace root must be an absolute path")
	}
	return nil
}

// currentFlowBuildID 与 Driver Claim 使用同一个发布身份：部署可指定 TAKO_BUILD_ID，
// 否则取当前可执行文件内容的 SHA-256。读文件失败必须报错，不能退化成 "unavailable"
// 后让不同二进制误归入同一个排空组。
func currentFlowBuildID() (string, error) {
	if configured := strings.TrimSpace(os.Getenv("TAKO_BUILD_ID")); configured != "" {
		for _, r := range configured {
			if r < 0x20 || r == 0x7f {
				return "", errors.New("TAKO_BUILD_ID must not contain control characters")
			}
		}
		return configured, nil
	}
	path, err := os.Executable()
	if err != nil {
		return "", fmt.Errorf("resolve Flow executable: %w", err)
	}
	file, err := os.Open(path)
	if err != nil {
		return "", fmt.Errorf("open Flow executable: %w", err)
	}
	defer file.Close()
	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		return "", fmt.Errorf("hash Flow executable: %w", err)
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}

type flowRuntimeAttacher interface {
	AttachFlowRuntime(runengine.FlowRuntime)
}

func assembleFlowRuntime(store *runengine.Store, opts flowRuntimeOptions) (*runengine.FlowV2Runtime, error) {
	if store == nil {
		return nil, errors.New("Flow runtime requires the engine PostgreSQL store")
	}
	if err := opts.validate(); err != nil {
		return nil, err
	}
	store.SetFlowStopGrace(opts.StopGrace)
	runtimeStore, ok := any(store).(runengine.FlowRuntimeStore)
	if !ok {
		return nil, errors.New("runengine.Store does not implement the Flow v2 runtime store contract")
	}
	sandbox := runengine.NewFlowSandbox()
	network := opts.Network
	if network == nil {
		var err error
		network, err = runengine.NewFlowNetworkProviderForStore(store, runengine.FlowNetworkOptions{
			NetNSPrefix: opts.NetNSPrefix,
		})
		if err != nil {
			return nil, fmt.Errorf("assemble Flow network provider: %w", err)
		}
	}
	processes, err := runengine.NewFlowProcessAdapter(store, sandbox, runengine.FlowProcessOptions{
		BinaryPath: opts.BinaryPath,
		CgroupRoot: opts.CgroupRoot,
		ClearGrace: opts.StopGrace,
		Network:    network,
	})
	if err != nil {
		return nil, fmt.Errorf("assemble Flow process adapter: %w", err)
	}
	reconciler, ok := any(store).(runengine.FlowRuntimeReconciler)
	if !ok {
		return nil, errors.New("runengine.Store does not provide the Flow v2 startup reconciler")
	}
	runtime, err := runengine.NewFlowRuntime(runtimeStore, processes, nil, runengine.FlowRuntimeConfig{
		BinaryBuildID:    opts.BinaryBuildID,
		Interval:         opts.Interval,
		LeaseTTL:         opts.Lease,
		MaxTenantDrivers: opts.MaxDrivers,
		DrainTimeout:     opts.DrainTimeout,
		ForceGrace:       opts.StopGrace,
		WorkspaceRoot:    opts.WorkspaceRoot,
		Sandbox:          sandbox,
		Reconciler:       reconciler,
		DriverEnv:        opts.DriverEnv,
	})
	if err != nil {
		return nil, fmt.Errorf("assemble Flow v2 runtime: %w", err)
	}
	return runtime, nil
}

func attachFlowRuntime(server *runengine.Server, runtime runengine.FlowRuntime) error {
	if server == nil || runtime == nil {
		return errors.New("Flow runtime and HTTP server are required")
	}
	attacher, ok := any(server).(flowRuntimeAttacher)
	if !ok {
		return errors.New("runengine.Server does not expose AttachFlowRuntime; HTTP cannot safely enable Flow")
	}
	attacher.AttachFlowRuntime(runtime)
	return nil
}

// flowDriverDependencies 是 flow-driver 模式的完整生产装配输入。它们必须来自
// 真实 PG/process/sandbox/model route 实现；任何一个缺失都不能用假对象顶替。
type flowDriverDependencies struct {
	Store     runengine.FlowDriverStore
	Hosts     runengine.FlowHostRunner
	Processes runengine.FlowProcessStarter
	Models    runengine.FlowModelResolver
	Proxies   runengine.FlowCallProxyFactory
	Close     func() error
	Heartbeat time.Duration
	StopGrace time.Duration
}

type flowDrainRuntime interface {
	Drain(context.Context) runengine.FlowDrainReport
	Draining() bool
}

// beginFlowDrain 先异步启动 Drain，并等它同步关闭 Claim 准入。main 只有在
// admitted 关闭后才停止 HTTP，避免信号后又接一批 queued Flow。
func beginFlowDrain(runtime flowDrainRuntime, timeout time.Duration) (<-chan runengine.FlowDrainReport, <-chan struct{}) {
	reports := make(chan runengine.FlowDrainReport, 1)
	admitted := make(chan struct{})
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		if runtime == nil {
			cancel()
			close(admitted)
			reports <- runengine.FlowDrainReport{}
			return
		}
		go func() {
			defer cancel()
			reports <- runtime.Drain(ctx)
		}()
		for !runtime.Draining() {
			goruntime.Gosched()
		}
		close(admitted)
	}()
	return reports, admitted
}

// flowDriverLaunchEnvironment 把普通引擎已经校验过的旗标值写成 Driver 的精确
// 出生包。平台 API Key 不进入该包；租户密钥只由 Driver 从 PG runtime config 解封。
func flowDriverLaunchEnvironment(pgDSN, buildID, workspaceRoot string, opts flowRuntimeOptions) map[string]string {
	out := runengine.FlowDriverBirthEnvironment(internalEnvironmentMap(os.Environ()))
	out["TAKO_PG_DSN"] = pgDSN
	out["TAKO_BUILD_ID"] = buildID
	out["TAKO_FLOW_ROLE_ADMIN_DSN"] = os.Getenv("TAKO_FLOW_ROLE_ADMIN_DSN")
	out["TAKO_FLOW_WORKSPACE_ROOT"] = workspaceRoot
	out["TAKO_FLOW_HEARTBEAT"] = opts.Heartbeat.String()
	out["TAKO_FLOW_STOP_GRACE"] = opts.StopGrace.String()
	out["TAKO_FLOW_CALL_STORAGE_BYTES"] = strconv.FormatInt(opts.CallStorageBytes, 10)
	out["TAKO_FLOW_EXECUTION_STORAGE_BYTES"] = strconv.FormatInt(opts.ExecutionStorageBytes, 10)
	out["TAKO_FLOW_NETNS_PREFIX"] = opts.NetNSPrefix
	return out
}

func productionFlowDriverDependencies(ctx context.Context) (flowDriverDependencies, error) {
	required := func(key string) string {
		return strings.TrimSpace(os.Getenv(key))
	}
	buildID := required("TAKO_BUILD_ID")
	pgDSN := required("TAKO_PG_DSN")
	adminDSN := required("TAKO_FLOW_ROLE_ADMIN_DSN")
	workspaceRoot := required("TAKO_FLOW_WORKSPACE_ROOT")
	if buildID == "" || pgDSN == "" || adminDSN == "" || workspaceRoot == "" {
		return flowDriverDependencies{}, errors.New("Flow Driver requires TAKO_BUILD_ID, TAKO_PG_DSN, TAKO_FLOW_ROLE_ADMIN_DSN and TAKO_FLOW_WORKSPACE_ROOT")
	}
	parseDuration := func(key string) (time.Duration, error) {
		value, err := time.ParseDuration(required(key))
		if err != nil || value <= 0 {
			return 0, fmt.Errorf("%s must be a positive duration", key)
		}
		return value, nil
	}
	parseBytes := func(key string) (int64, error) {
		value, err := strconv.ParseInt(required(key), 10, 64)
		if err != nil || value <= 0 {
			return 0, fmt.Errorf("%s must be a positive byte count", key)
		}
		return value, nil
	}
	heartbeat, err := parseDuration("TAKO_FLOW_HEARTBEAT")
	if err != nil {
		return flowDriverDependencies{}, err
	}
	stopGrace, err := parseDuration("TAKO_FLOW_STOP_GRACE")
	if err != nil {
		return flowDriverDependencies{}, err
	}
	callBytes, err := parseBytes("TAKO_FLOW_CALL_STORAGE_BYTES")
	if err != nil {
		return flowDriverDependencies{}, err
	}
	executionBytes, err := parseBytes("TAKO_FLOW_EXECUTION_STORAGE_BYTES")
	if err != nil || executionBytes < callBytes {
		return flowDriverDependencies{}, errors.New("TAKO_FLOW_EXECUTION_STORAGE_BYTES must cover one call reservation")
	}
	assembly, err := runengine.AssembleFlowDriver(ctx, runengine.FlowDriverAssemblyConfig{
		PGDSN: pgDSN, RoleAdminDSN: adminDSN, WorkspaceRoot: workspaceRoot,
		PlatformEnv: runengine.FlowDriverBirthEnvironment(internalEnvironmentMap(os.Environ())),
		ModelRoutes: modelRegistryResolver{r: config.NewModelRegistry(nil)},
		Heartbeat:   heartbeat, StopGrace: stopGrace, CallStorageBytes: callBytes,
		ExecutionStorageBytes: executionBytes, NetNSPrefix: os.Getenv("TAKO_FLOW_NETNS_PREFIX"),
	})
	if err != nil {
		return flowDriverDependencies{}, fmt.Errorf("assemble Flow Driver production dependencies: %w", err)
	}
	return flowDriverDependencies{
		Store: assembly.Store, Hosts: assembly.Hosts, Processes: assembly.Processes,
		Models: assembly.Models, Proxies: assembly.Proxies, Close: assembly.Close,
		Heartbeat: heartbeat, StopGrace: stopGrace,
	}, nil
}

func runProductionFlowDriver(ctx context.Context, startup flowDriverStartup) error {
	deps, err := productionFlowDriverDependencies(ctx)
	if err != nil {
		return err
	}
	if deps.Close != nil {
		defer deps.Close()
	}
	return runFlowDriver(ctx, startup, deps)
}

func runFlowDriver(ctx context.Context, startup flowDriverStartup, deps flowDriverDependencies) error {
	// startup 已由 runengine.ReadFlowRuntimeDriverStartup 严格解析；这里只校验
	// 生产依赖和 PG claim 身份，不维护第二套 parser。
	if deps.Store == nil || deps.Hosts == nil || deps.Processes == nil || deps.Models == nil || deps.Proxies == nil {
		return errors.New("flow-driver production dependencies are incomplete: PG-only store, Host runner, process adapter, model resolver and call proxy factory are required")
	}
	execution, err := deps.Store.LoadExecution(ctx, startup.ExecutionID)
	if err != nil {
		return fmt.Errorf("load claimed Flow execution: %w", err)
	}
	if execution.FlowID != startup.FlowID || execution.AttemptID != startup.AttemptID || execution.BinaryBuildID != startup.BinaryBuildID {
		return errors.New("Flow Driver startup identity does not match the PostgreSQL claim")
	}
	driver, err := runengine.NewFlowDriver(deps.Store, deps.Hosts, deps.Processes, deps.Models, deps.Proxies, runengine.FlowDriverConfig{
		HeartbeatInterval: deps.Heartbeat,
		StopGrace:         deps.StopGrace,
	})
	if err != nil {
		return fmt.Errorf("assemble Flow Driver: %w", err)
	}
	return driver.Run(ctx, startup.ExecutionID)
}

func runFlowAgent(ctx context.Context) error {
	return runengine.RunFlowAgent(ctx)
}

func signalContextForInternalMode() (context.Context, context.CancelFunc) {
	return signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
}

// runFlowV2Migration 只打开 PG，不加载普通模型配置、不连接 Redis，也不启动
// HTTP/Worker/消费者。迁移函数自身持有 advisory lock 与事务。
func runFlowV2Migration(ctx context.Context, pgDSN string, confirmDiscard bool) (runengine.FlowV2DiscardCounts, error) {
	if strings.TrimSpace(pgDSN) == "" {
		return runengine.FlowV2DiscardCounts{}, errors.New("Flow v2 migration requires -pg")
	}
	db, err := gorm.Open(postgres.Open(pgDSN), &gorm.Config{TranslateError: true})
	if err != nil {
		return runengine.FlowV2DiscardCounts{}, fmt.Errorf("open PostgreSQL for Flow v2 migration: %w", err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		return runengine.FlowV2DiscardCounts{}, fmt.Errorf("get PostgreSQL connection for Flow v2 migration: %w", err)
	}
	defer sqlDB.Close()
	if err := sqlDB.PingContext(ctx); err != nil {
		return runengine.FlowV2DiscardCounts{}, fmt.Errorf("ping PostgreSQL for Flow v2 migration: %w", err)
	}
	counts, err := runengine.MigrateFlowV2Schema(ctx, db, confirmDiscard)
	if err != nil {
		return counts, fmt.Errorf("migrate Flow v2 schema: %w", err)
	}
	return counts, nil
}
