package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/Ykworm/yk-tako-mem/calllog"
	"github.com/cloudwego/eino/components/model"
	"github.com/cloudwego/eino/components/tool"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"yk-tako-eino/internal/app"
	"yk-tako-eino/internal/config"
	"yk-tako-eino/internal/dialogue"
	"yk-tako-eino/internal/flow"
	"yk-tako-eino/internal/observability"
	"yk-tako-eino/internal/runengine"
)

// runliveTTL 是 run **正常结束**后 runlive 键的回收期限（19v6-03「生命周期」只写「设 TTL」未给数值；dev 取 300s）。
// 它不是正确性参数，只是回收参数：`done` 与 `gone` 收敛到同一条收口路径（planning §5 第 4 条）。
const runliveTTL = 300 * time.Second

// 闸租约（A7/A7-2；D1 落库后闸 = runs 活行）：抢闸的 INSERT 出生即带 lease_until（DB 时钟 now()+lease），
// tk:runlive / tk:runepoch 两键同笔出生、同租约（A7-2 的 Redis 半边）；worker watchdog 每 leaseRenew 续回。
// 进程死亡后没人续 → 活行按 lease 判死（读侧即回收、新 POST 清扫翻 error）、两键到点蒸发——同生同灭、会话自动解锁。
// 二者同为回收参数：30s/10s = 连续 3 次续约全失败才误放；默认值可被 .env 的 TAKO_LEASE_* 改（见 durationEnv）。
const (
	defaultLeaseTTL   = 30 * time.Second
	defaultLeaseRenew = 10 * time.Second
)

// defaultPGDSN 指向 dev 的独立 PG 实例（dev.sh 自举的一半；双 fail fast：PG 不在引擎起不来）。
const defaultPGDSN = "host=127.0.0.1 port=5433 dbname=tako sslmode=disable"

// modelRegistryResolver 把 config.ModelRegistry 适配成 runengine.ModelResolver（T3-1b）：
// 接口定义在消费侧（runengine 不 import config），适配收在 main——config 的 *ChatModel
// 摊平成 runengine.ModelInstance（协议名从强类型 ProtocolName 转字符串，跨过包边界即归一为原语）。
type modelRegistryResolver struct{ r *config.ModelRegistry }

func (a modelRegistryResolver) Get(ctx context.Context, ref string) (runengine.ModelInstance, error) {
	m, err := a.r.Get(ctx, ref)
	if err != nil {
		return runengine.ModelInstance{}, err
	}
	return runengine.ModelInstance{Chat: m.Chat, Ref: m.Ref, Protocol: string(m.Protocol)}, nil
}

func (a modelRegistryResolver) Build(ctx context.Context, cacheKey, ref string, env []string, reasoningLevel, catalogRef string) (runengine.TenantBuilt, error) {
	got, err := a.r.GetFor(ctx, cacheKey, ref, config.PairsToEnv(env), reasoningLevel, catalogRef)
	if err != nil {
		return runengine.TenantBuilt{}, err
	}
	return runengine.TenantBuilt{
		Chat: got.Model.Chat, Ref: got.Model.Ref, Protocol: string(got.Model.Protocol),
		Provider: got.Provider, ModelID: got.ModelID, KeyFP: got.KeyFP, Vision: got.Vision,
		ReasoningLevel: strings.TrimSpace(reasoningLevel),
	}, nil
}

func (a modelRegistryResolver) ResolveFlowRoute(env map[string]string, ref string) (flow.FlowResolvedModel, error) {
	resolved, err := config.ResolveFlowModelWithRef(config.Env(env), ref)
	if err != nil {
		return flow.FlowResolvedModel{}, err
	}
	return flow.FlowResolvedModel{
		Ref: resolved.Ref, ModelID: resolved.ModelID, Protocol: string(resolved.Provider.Protocol),
		BaseURL: resolved.Provider.BaseURL, APIKey: resolved.Provider.APIKey,
	}, nil
}

// defaultCompactWindow 是上下文压缩的窗口 token 数（C 系列；doc/12 §2：查不到就用 256000）。
// 触发阈值 limit = window − min(window/5, 16384)（三期重裁，19v6-09 §9）；0 = 关压缩（验收对照跑法）。
const defaultCompactWindow = 256000

// durationEnv 取 .env/进程环境里的时长变量（TAKO_LEASE_* 约定同 TAKO_MODEL；进程环境非空时 godotenv 不覆盖它），
// 未设置回落 fallback；设置了但解析失败 = 启动即退（fail fast 一贯式，.env 手误不静默吞掉）。
func durationEnv(key string, fallback time.Duration) time.Duration {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return fallback
	}
	d, err := time.ParseDuration(raw)
	if err != nil {
		log.Fatalf("%s=%q 不是合法时长（如 30s、10s）：%v", key, raw, err)
	}
	return d
}

// intEnv 取 .env/进程环境里的非负整数变量（C5-A7 的 TAKO_MODEL_MAX_OUTPUT 约定）：
// 未设置回落 fallback；非整数或负值 = 启动即退（fail fast 一贯式，仿 durationEnv）。
func intEnv(key string, fallback int) int {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return fallback
	}
	n, err := strconv.Atoi(raw)
	if err != nil {
		log.Fatalf("%s=%q 不是合法整数（正整数 tok；0 = 不顶）：%v", key, raw, err)
	}
	if n < 0 {
		log.Fatalf("%s=%d 不能为负（0 = 不顶）", key, n)
	}
	return n
}

// envOn 读长期记忆开关（doc/29 第 8 节／doc/65）：未设置或空 = on，字面 "off" 才关（大小写不敏感）。
// 用于 TAKO_MEMORY_EXTRACT／TAKO_MEMORY_RECALL／TAKO_MEMORY_POSTRUN／TAKO_RAG 等。
func envOn(key string) bool {
	return !strings.EqualFold(strings.TrimSpace(os.Getenv(key)), "off")
}

// envFlagOn 读「默认关」的开关：只有字面 on/true/1/yes 才开，没设置或别的值都是关。
// 与 envOn（默认开、字面 off 才关）相反——这一类开关不写就是不做那件事。
func envFlagOn(key string) bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(key))) {
	case "on", "true", "1", "yes":
		return true
	}
	return false
}

// engineListenPort 取监听地址的端口部分：最后一个冒号之后的数字串；
// 无冒号（如 "8901"）或冒号后非纯数字 = 解析不出，返回空串。
// dev 模式拿它给 Redpanda 消费组名拼后缀（本机同跑多个 dev 实例时各自成组）。
func engineListenPort(addr string) string {
	i := strings.LastIndex(addr, ":")
	if i < 0 {
		return ""
	}
	p := addr[i+1:]
	if p == "" {
		return ""
	}
	for _, r := range p {
		if r < '0' || r > '9' {
			return ""
		}
	}
	return p
}

func main() {
	// 内部模式必须先于 .env、普通 flags、模型配置和 PG/Redis 连接分流。内部进程
	// 只拿各自的最小环境；未知 mode 与坏启动身份都直接非零退出。
	if mode, selected := os.LookupEnv("TAKO_INTERNAL_MODE"); selected {
		_, err := runInternalMode(
			mode, os.Stdin, os.Stdout, os.Stderr, internalEnvironmentMap(os.Environ()), applyInternalEnvironment,
			func(ctx context.Context, startup flowDriverStartup) error {
				return runProductionFlowDriver(ctx, startup)
			},
			runFlowAgent,
		)
		if err != nil {
			log.Printf("internal mode %s failed: %v", mode, err)
			os.Exit(1)
		}
		return
	}
	// 先读 .env 再注册旗标：-lease-ttl/-lease-renew 的默认值取自 TAKO_LEASE_TTL/TAKO_LEASE_RENEW。
	// Open() 内那次调用照旧（godotenv 不覆盖已设变量、可重复调），这里只是把它提前一步。
	config.LoadDotEnv()
	observability.Setup(context.Background())

	engine := flag.String("engine", "127.0.0.1:8090", "listen address")
	durable := flag.Bool("durable", false, "sqlite state on this machine; do not dial Postgres or Redis")
	statePath := flag.String("state", "./durable-state/tako.db", "sqlite file for -durable; must not sit inside -workspace")
	batch := flag.Int("batch-window", 200, "per-batch limit for frames/log reads")
	dev := flag.Bool("dev", true, "register dev-only endpoints (reset)")
	bootstrapAdmin := flag.String("bootstrap-admin-email", os.Getenv("TAKO_BOOTSTRAP_ADMIN_EMAIL"), "existing user email to mark system admin at startup")
	redisAddr := flag.String("redis", "127.0.0.1:6390", "redis address holding the tk:runlive/tk:runepoch keys")
	pgDefault := strings.TrimSpace(os.Getenv("TAKO_PG_DSN"))
	if pgDefault == "" {
		pgDefault = defaultPGDSN
	}
	pgDSN := flag.String("pg", pgDefault, "postgres DSN (sessions/runs/run_model_messages/runlog_entries)")
	leaseTTL := flag.Duration("lease-ttl", durationEnv("TAKO_LEASE_TTL", defaultLeaseTTL), "gate lease TTL; watchdog keeps renewing it during generation (env TAKO_LEASE_TTL)")
	leaseRenew := flag.Duration("lease-renew", durationEnv("TAKO_LEASE_RENEW", defaultLeaseRenew), "watchdog renew interval (must be < lease-ttl; env TAKO_LEASE_RENEW)")
	compactWindow := flag.Int("compact-window", defaultCompactWindow, "context window in tokens for compaction; limit = window - min(window/5, 16384); 0 disables")
	resumeMax := flag.Int("resume-max", 3, "max resumes per run (doc/30); resumeCount = lease_epoch-1, resumable while below it")
	taskInterval := flag.Duration("task-interval", 30*time.Second, "persistent-task reconcile interval (doc/72 §9.2; event wakeups run the same round); <= 0 disables the loop")
	taskInputTimeout := flag.Duration("task-input-timeout", 24*time.Hour, "deadline for a persistent Task's ask_user question (doc/72 §7); 0 = unlimited, negative is a startup error")
	bashForegroundWait := flag.Duration("bash-foreground-wait", durationEnv("TAKO_BASH_FOREGROUND_WAIT", 30*time.Second), "how long the bash tool waits in the foreground before returning a job id (doc/82 §6; env TAKO_BASH_FOREGROUND_WAIT)")
	waitWindow := flag.Duration("wait-window", durationEnv("TAKO_WAIT_WINDOW", 30*time.Second), "shared wait window for wait_task and bash_output(wait=true) (doc/82 §6; env TAKO_WAIT_WINDOW)")
	jobLeaseTTL := flag.Duration("job-lease-ttl", durationEnv("TAKO_JOB_LEASE_TTL", 30*time.Second), "background-job owner lease TTL (doc/82 §7; env TAKO_JOB_LEASE_TTL)")
	jobLeaseRenew := flag.Duration("job-lease-renew", durationEnv("TAKO_JOB_LEASE_RENEW", 10*time.Second), "background-job lease renew interval (must be < job-lease-ttl; env TAKO_JOB_LEASE_RENEW)")
	jobReconcileInterval := flag.Duration("job-reconcile-interval", durationEnv("TAKO_JOB_RECONCILE_INTERVAL", 15*time.Second), "background-job reconcile interval (doc/82 §7); <= 0 disables the loop, stop/query endpoints stay available")
	archiveTTL := flag.Duration("archive-ttl", 168*time.Hour, "how long compacted transcripts and soft-deleted session archives stay before the sweeper removes them")
	agentsDir := flag.String("agents-dir", "agents", "directory of sub-agent specs (*.md + YAML frontmatter); scanned at each run start (relative to CWD)")
	workspace := flag.String("workspace", "./workspace", "workspace root for first-party file tools; created at startup, tools are confined to it")
	systemSkillsDir := flag.String("system-skills-dir", "", "system skills root (doc/52 §4.2); default <workspace>/system-skills; the app only reads it, the release pipeline writes it")
	subagentConcurrency := flag.Int("subagent-concurrency", 8, "max concurrent subagent delegations (process-wide semaphore; must be >= 1)")
	subagentReturnCap := flag.Int("subagent-return-cap", 51200, "max bytes of a subagent's return text handed back to the parent; excess is truncated with a notice (<=0 disables)")
	rebuildDialogue := flag.Bool("rebuild-dialogue", false, "clear dialogue_chunks at startup and let the indexer rebuild them from complete runs (requires TAKO_RAG=on)")
	rebuildDialogueRetrieval := flag.Bool("rebuild-dialogue-retrieval", false, "offline versioned rebuild of hybrid dialogue retrieval (doc/84 §6.4): build ES index & Milvus collection vN+1 from dialogue_chunks, verify counts+samples, switch pointer in one transaction; old version kept for manual rollback; requires TAKO_DIALOGUE_RETRIEVAL=hybrid env and stopped engine replicas")
	migrateTo := flag.String("memory-migrate-to", "", "offline memory mode migration: markdown|pipeline; stop all engine replicas first; does not start HTTP/worker/consumer (doc/65 §6.2)")
	// 默认取自 env（未设／空＝on，字面 off 才关）；旗标可覆盖，供评测「终问只答不写」：
	// -memory-extract=false 时 inrun／postrun 都不登记；POST /api/memory/remember 仍可同步抽。
	memoryExtract := flag.Bool("memory-extract", envOn("TAKO_MEMORY_EXTRACT"), "pipeline: register inrun/postrun extract jobs (env TAKO_MEMORY_EXTRACT; off disables both)")
	memoryPostrun := flag.Bool("memory-postrun", envOn("TAKO_MEMORY_POSTRUN"), "pipeline: register postrun on EndRun (env TAKO_MEMORY_POSTRUN; ignored when -memory-extract=false)")
	// 抽取模型的上下文窗（token）。0 = 没声明 → 按参考窗 65536 算预算（窗 × 占用率 0.5）。
	// 声明了才准：抽取输入按这个预算切段、候选按这个预算切块（施工包「抽取输入分批」§3）。
	memoryWindow := flag.Int("memory-window", 0, "context window in tokens for the memory extract model; budget = window * 0.5; 0 = use the 64k reference window")
	migrateProjectLayout := flag.Bool("migrate-project-layout", false, "offline project container layout migration: content/ + runtime/ split (doc/76 §8); stop all engine replicas first; does not start HTTP/worker/consumer")
	migrateProjectID := flag.String("migrate-project-id", "", "with -migrate-project-layout, migrate only this workspace id (default: every project, at most 32 per run)")
	flowMigrateV2 := flag.Bool("flow-migrate-v2", false, "offline Flow v2 schema migration; stop every engine replica first; does not load models or connect Redis")
	flowConfirmDiscard := flag.Bool(flow.FlowV2ConfirmDiscardFlag, false, "with -flow-migrate-v2, explicitly discard nonempty v1 Flow tables after dependency checks")
	flowAttestExecution := flag.String("flow-attest-host-cleared", "", "offline operator command: attest that this execution's foreign host process tree is empty")
	flowAttestHost := flag.String("host", "", "persisted host_id of the foreign Driver instance")
	flowAttestBoot := flag.String("boot", "", "persisted boot_id of the foreign Driver instance")
	flowAttestPGID := flag.Int("pgid", 0, "persisted process group of the foreign Driver")
	flowConfirmClearance := flag.Bool("confirm", false, "with -flow-attest-host-cleared, explicitly confirm deployment-level process-tree termination")
	flowClearanceReason := flag.String("reason", "", "audit reason for -flow-attest-host-cleared")
	// Flow v2 只暴露施工包 §14.1 的调度、资源与排空参数；没有 Node/QuickJS/runner 开关。
	flowInterval := flag.Duration("flow-interval", durationEnv("TAKO_FLOW_INTERVAL", 1*time.Second), "Flow v2 Claim polling interval; negative disables polling but keeps Wake available")
	flowLease := flag.Duration("flow-lease", durationEnv("TAKO_FLOW_LEASE", 30*time.Second), "Flow Driver health/drain reference lease; never an automatic takeover timer")
	flowHeartbeat := flag.Duration("flow-heartbeat", durationEnv("TAKO_FLOW_HEARTBEAT", 5*time.Second), "Flow Driver heartbeat/resource interval")
	flowMaxDrivers := flag.Int("flow-max-drivers", 8, "max concurrent Flow executions per tenant")
	flowDrainTimeout := flag.Duration("flow-drain-timeout", 10*time.Minute, "maximum same-build Flow drain interval on SIGTERM")
	flowStopGrace := flag.Duration("flow-stop-grace", 10*time.Second, "grace before a requested Flow stop kills its process group")
	flowCallStorage := flag.Int64("flow-call-storage-bytes", 32<<20, "storage reservation per Flow agent call")
	flowExecutionStorage := flag.Int64("flow-execution-storage-bytes", 256<<20, "total storage reservation per Flow execution")
	flowNetNSPrefix := flag.String("flow-netns-prefix", "10.253.0.0/16", "Linux Flow call network lease prefix")
	flag.Parse()

	// 批次 1：DDL hooks 由 app 组合根统一提供，cmd 校验非空后再交给 OpenStore / 离线迁移。
	hooks := app.MigrationHooks()
	if err := app.ValidateHooks(hooks); err != nil {
		log.Fatalf("migration hooks: %v", err)
	}

	// 离线 Flow schema 迁移与普通引擎装配完全分离：只连 PG，不加载模型、不连
	// Redis、不起 Worker/HTTP。非空 v1 数据必须由操作者显式确认丢弃。
	if *flowConfirmDiscard && !*flowMigrateV2 {
		fmt.Fprintf(os.Stderr, "-%s 只能和 -flow-migrate-v2 一起用\n", flow.FlowV2ConfirmDiscardFlag)
		flag.Usage()
		os.Exit(2)
	}
	if *flowAttestExecution != "" || *flowAttestHost != "" || *flowAttestBoot != "" || *flowAttestPGID != 0 || *flowConfirmClearance || *flowClearanceReason != "" {
		if *flowAttestExecution == "" || *flowAttestHost == "" || *flowAttestBoot == "" || *flowAttestPGID <= 1 || !*flowConfirmClearance || *flowClearanceReason == "" {
			log.Fatal("-flow-attest-host-cleared, -host, -boot, -pgid, -reason and -confirm must be supplied together")
		}
		wsAbs, err := filepath.Abs(*workspace)
		if err != nil {
			log.Fatalf("Flow operator workspace: %v", err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := flow.RunFlowV2HostClearanceCommand(ctx, *pgDSN, os.Getenv("TAKO_FLOW_ROLE_ADMIN_DSN"), wsAbs, *flowAttestExecution, *flowAttestHost, *flowAttestBoot, *flowAttestPGID, *flowClearanceReason, *flowConfirmClearance); err != nil {
			log.Fatalf("Flow host clearance: %v", err)
		}
		fmt.Printf("Flow execution %s Driver death and host clearance recorded\n", *flowAttestExecution)
		return
	}
	if *flowMigrateV2 {
		counts, err := runFlowV2Migration(context.Background(), *pgDSN, *flowConfirmDiscard)
		if err != nil {
			log.Fatalf("flow v2 migration: %v", err)
		}
		fmt.Printf("Flow v2 schema ready; discarded v1 rows: tenants=%d flows=%d steps=%d events=%d calls=%d notifications=%d\n",
			counts.TenantCount, counts.FlowCount, counts.StepCount, counts.EventCount, counts.CallCount, counts.NotifyCount)
		return
	}

	// 离线迁移项目容器布局（doc/76 §8）：与 memory-migrate-to 同一处置——不起 HTTP /
	// Worker / 消费者 / 定时器，只连 PG 与工作区。迁移全程持有项目级 advisory lock，
	// 但正确性前提仍是「没有旧代码的副本还在写这些容器」，所以要求先停引擎。
	if *migrateProjectID != "" && !*migrateProjectLayout {
		fmt.Fprintf(os.Stderr, "-migrate-project-id 只能和 -migrate-project-layout 一起用\n")
		flag.Usage()
		os.Exit(2)
	}
	if *migrateProjectLayout {
		wsAbs, err := filepath.Abs(*workspace)
		if err != nil {
			log.Fatalf("workspace %q 绝对化: %v", *workspace, err)
		}
		report, err := runengine.RunProjectLayoutMigration(context.Background(), *pgDSN, wsAbs, strings.TrimSpace(*migrateProjectID), app.MigrationHooks())
		if err != nil {
			log.Fatalf("project layout migration: %v", err)
		}
		for _, res := range report.Results {
			fmt.Printf("项目 %s（租户 %s）：%s，文件 %d，编排组 %d\n", res.WorkspaceID, res.TenantID, res.Status, res.Files, res.Orches)
			for _, w := range res.Warnings {
				fmt.Printf("  警告：%s\n", w)
			}
			if res.Err != nil {
				fmt.Printf("  错误：%v\n", res.Err)
			}
		}
		if report.Failed() {
			os.Exit(1)
		}
		return
	}

	// 离线互切形态（doc/65 §6.2）：不起 HTTP / Worker / 消费者 / 定时器，只连 PG 与工作区。
	// 放在所有引擎校验之前：lease/subagent/resume 这些参数与迁移无关，不该挡住迁移。
	if *migrateTo != "" {
		if *migrateTo != runengine.MemoryMigrateToMarkdown && *migrateTo != runengine.MemoryMigrateToPipeline {
			fmt.Fprintf(os.Stderr, "memory-migrate-to=%q 不是合法值（markdown|pipeline）\n", *migrateTo)
			flag.Usage()
			os.Exit(2)
		}
		wsAbs, err := filepath.Abs(*workspace)
		if err != nil {
			log.Fatalf("workspace %q 绝对化: %v", *workspace, err)
		}
		if err := runengine.RunMemoryModeMigration(context.Background(), *migrateTo, *pgDSN, wsAbs, hooks); err != nil {
			log.Fatalf("memory mode migration: %v", err)
		}
		return
	}

	// 版本化重建（doc/84 §6.4）：同一处置——不起 HTTP/Worker/消费者，只连 PG 与
	// 外部索引（ES/Milvus/embedding 口径全部来自环境变量）。重建期间指针不动，
	// 旧版本继续服务；正确性前提是「没有副本还在写 dialogue_chunks」（先停引擎），
	// 漏停导致的少量缺口重跑本命令即可收敛（幂等回放 + 计数门）。
	if *rebuildDialogueRetrieval {
		cfg, err := dialogue.LoadDialogueRebuildConfig()
		if err != nil {
			log.Fatalf("rebuild-dialogue-retrieval config: %v", err)
		}
		// DSN 空在拨号前拒绝（与原 RunDialogueRebuild 同一文案）。
		if strings.TrimSpace(*pgDSN) == "" {
			log.Fatalf("rebuild-dialogue-retrieval: PG DSN 为空（-pg）")
		}
		db, err := gorm.Open(postgres.Open(*pgDSN), &gorm.Config{
			TranslateError: true,
			Logger:         logger.Default.LogMode(logger.Warn),
		})
		if err != nil {
			log.Fatalf("rebuild-dialogue-retrieval pg open: %v", err)
		}
		sqlDB, err := db.DB()
		if err != nil {
			log.Fatalf("rebuild-dialogue-retrieval pg db: %v", err)
		}
		defer sqlDB.Close()
		if err := sqlDB.PingContext(context.Background()); err != nil {
			log.Fatalf("rebuild-dialogue-retrieval pg ping: %v", err)
		}
		if err := app.Migrate(context.Background(), db, hooks); err != nil {
			log.Fatalf("rebuild-dialogue-retrieval migrate: %v", err)
		}
		if err := dialogue.RunDialogueRebuild(context.Background(), db, cfg); err != nil {
			log.Fatalf("rebuild-dialogue-retrieval: %v", err)
		}
		return
	}

	// 必须 leaseRenew 严格小于 leaseTTL：
	//   ① renew >= ttl → 第一次 watchdog 触发前租约已过期 = 进程稳定地自己放闸，
	//      其他副本能抢同 session，并发写 runlog/model_messages 把帧序和历史写乱。
	//   ② renew == ttl 容错余量为 0，一次 ticker 抖动 / GC / 存储瞬断就踩线。
	//   默认 30s/10s 给 2 次漏续余量（连续 3 拍全丢才误放）。
	// .env 的 TAKO_LEASE_* 是新增的配置面，手误把两个值输反是常见坑，fail fast 起不来比跑起来自毁好。
	if *leaseRenew >= *leaseTTL {
		log.Fatalf("lease-renew %s ≥ lease-ttl %s：必须严格小于（默认 30s/10s = 2 次漏续余量）", *leaseRenew, *leaseTTL)
	}
	// 委派并发闸容量 0 = 信号量为空通道：每笔委派都永久等闸（直到 run ctx 取消）——同类手误，启动即退。
	if *subagentConcurrency < 1 {
		log.Fatalf("subagent-concurrency %d < 1：并发闸至少要 1 个位（0 = 所有委派永久等闸）", *subagentConcurrency)
	}
	// 续跑窗口 0 = 所有 run 都不可续（resumable 恒 false），留着只会让配置看起来开了、实际没开——
	// 手误与默认值混淆同款，启动即退（与上面的闸容量同一处置）。
	if *resumeMax < 1 {
		log.Fatalf("resume-max %d < 1：至少要 1 次续跑（0 = 崩溃后永远不可续）", *resumeMax)
	}
	if *archiveTTL <= 0 {
		log.Fatalf("archive-ttl %s 必须大于 0（默认 168h）", *archiveTTL)
	}
	// 负超时没有语义（不是「不限时」——那是 0）：手误写成 -1h 会让每个 Task 问题一落库就到期，
	// 表现为「刚问就被判超时」，启动即退比跑起来自毁好。
	if *taskInputTimeout < 0 {
		log.Fatalf("task-input-timeout %s < 0：不限制请写 0（负值没有语义）", *taskInputTimeout)
	}

	// 信号_ctx：SIGINT/SIGTERM 触发收尾（先停 hybrid 检索的后台工作，再收 HTTP）。
	ctx, stopSignals := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stopSignals()

	// fail fast：模型配置不可用 = 引擎起不来，不留半个只能 409 的进程（config 自己向 stderr 报原因）。
	opened := config.MustOpen(ctx)
	log.Printf("model %s (%s)", opened.Ref, opened.Protocol)

	// fail fast 同理：Redis 与 PG 任一不可达就不进监听——四个端点全要动存储（闸在 PG、临时态在 Redis），
	// 半死的进程只会给每个请求回 500。-durable 不拨这两处，状态在本机 SQLite。
	var store *runengine.Store
	var err error
	if *durable {
		email := strings.TrimSpace(os.Getenv("TAKO_DURABLE_EMAIL"))
		password := os.Getenv("TAKO_DURABLE_PASSWORD")
		if email == "" || password == "" {
			log.Fatal("durable: 没给 TAKO_DURABLE_EMAIL 或 TAKO_DURABLE_PASSWORD")
		}
		store, err = runengine.OpenDurableStore(*statePath, *workspace, runliveTTL, *leaseTTL)
		if err != nil {
			log.Fatal(err)
		}
		// 身份面要在播种之前装上：SeedDurableOperator 会 Signup。
		app.WireTenantIdentity(store)
		if err = store.SeedDurableOperator(ctx, email, password); err != nil {
			log.Fatalf("durable operator: %v", err)
		}
		// 聊天装配要读出厂子代理。规格来自 agents/*.md，不是租户密钥。
		if err = store.SeedAgentDefaults(ctx, *agentsDir); err != nil {
			log.Fatalf("agent defaults: %v", err)
		}
		log.Printf("durable state %s (postgres and redis are not dialed; runlive ttl %s, lease %s renew %s)", *statePath, runliveTTL, *leaseTTL, *leaseRenew)
	} else {
		store, err = app.OpenStore(ctx, *redisAddr, *pgDSN, runliveTTL, *leaseTTL, hooks)
		if err != nil {
			log.Fatal(err)
		}
		app.WireTenantIdentity(store)
		if err := store.SeedAgentDefaults(ctx, *agentsDir); err != nil {
			log.Fatalf("agent defaults: %v", err)
		}
		log.Printf("redis %s + pg %s (runlive ttl %s, lease %s renew %s)", *redisAddr, *pgDSN, runliveTTL, *leaseTTL, *leaseRenew)
		// tm 配置推送（tm 第二包 M6）：TAKO_TM_BASE_URL / TAKO_TM_SERVICE_SECRET
		// 都非空才启用；未配置 = nil，全包无操作（行为与今天逐字节一致）。
		runengine.InitTmPusher(store)
	}
	// 模型调用日志（doc/109 M7）：落库口指给引擎（run 的每一次模型调用、记忆抽取），
	// 记忆内核那一路（向量化）在 app/memory.go 里转接同一个口。
	// 保留 180 天：起一个每天一次的清理循环。
	callLogRT := app.ComposeCallLog(store, *durable)
	if callLogRT != nil {
		stopCallLog := callLogRT.StartPurgeLoop(ctx)
		_ = stopCallLog // 进程生命周期与 main 一致（log.Fatal 退出）
		log.Printf("model call log: 保留 %d 天，每天清一次", calllog.RetentionDays)
	}
	// 密钥缺失在这里退，不让后面的抽取循环先跑起来再被 Fatal 掐掉。
	auth, err := runengine.NewAuth(runengine.AuthIdentity, *dev)
	if err != nil {
		log.Fatalf("auth: %v", err)
	}
	if email := strings.TrimSpace(*bootstrapAdmin); email != "" {
		found, err := store.BootstrapSystemAdmin(ctx, strings.ToLower(email))
		if err != nil {
			log.Fatalf("bootstrap admin: %v", err)
		}
		if !found {
			log.Printf("bootstrap admin %s 不存在，跳过", email)
		} else {
			log.Printf("bootstrap admin %s", email)
		}
	}

	// 压缩计数器同走 fail fast（§10.3 第 10 条）：词表取不到就别起——超窗后才发现「压不动」更糟。
	// 首次获取从 openaipublic 拉词表并落盘缓存，之后启动即命中（缓存目录 TIKTOKEN_CACHE_DIR/系统临时目录）。
	var counter runengine.TokenCounter
	if *compactWindow > 0 {
		if counter, err = runengine.NewCl100kCounter(); err != nil {
			log.Fatalf("compact counter (cl100k): %v", err)
		}
	}
	// workspace（F1）：起点即绝对化——越界判定是纯字符串前缀检查（resolveInWorkspace），
	// 相对根会让检查结果依赖 CWD 的偶然值；启动 MkdirAll 保证根存在（工具只负责树内创建）。
	wsAbs, err := filepath.Abs(*workspace)
	if err != nil {
		log.Fatalf("workspace %q 绝对化: %v", *workspace, err)
	}
	if err := os.MkdirAll(wsAbs, 0o755); err != nil {
		log.Fatalf("workspace %q 创建: %v", wsAbs, err)
	}
	log.Printf("workspace %s", wsAbs)
	log.Printf("bash sandbox: %s", runengine.SandboxStatus())
	// 系统技能根（doc/52 §4.2）：默认 <workspace>/system-skills。
	// 旗标指到别处时用它（验收要给隔离实例指不同的根）。
	//
	// **根目录本身要建出来（可以是空的）**：rescan 读到「根不存在」按「这个归属下还没装
	// 技能」处理（视同空），但读到「根读失败」按「盘没挂上」处理、整次重扫中止。
	// 目录不存在与目录读不出来，在 unix 上是两件不同的事——前者是正常状态，后者是故障。
	sysSkills := strings.TrimSpace(*systemSkillsDir)
	if sysSkills == "" {
		sysSkills = filepath.Join(wsAbs, "system-skills")
	}
	sysSkillsAbs, err := filepath.Abs(sysSkills)
	if err != nil {
		log.Fatalf("system-skills-dir %q 绝对化: %v", sysSkills, err)
	}
	if err := os.MkdirAll(sysSkillsAbs, 0o755); err != nil {
		log.Fatalf("system-skills-dir %q 创建: %v", sysSkillsAbs, err)
	}
	log.Printf("system skills %s", sysSkillsAbs)
	if n, err := app.ClearSessionMedia(wsAbs); err != nil {
		log.Fatalf("清理会话旧媒体: %v", err)
	} else if n > 0 {
		log.Printf("清理了 %d 个会话 .media 目录", n)
	}
	if host, herr := os.Hostname(); herr == nil {
		marker := filepath.Join(wsAbs, ".tako-replica")
		prev, rerr := os.ReadFile(marker)
		if rerr != nil {
			_ = os.WriteFile(marker, []byte(host+"\n"), 0o644)
		} else if strings.TrimSpace(string(prev)) != host {
			log.Printf("workspace 警告: %s 上次由主机 %s 使用，本机是 %s。多副本必须把 -workspace 指到同一块共享盘，否则另一边读不到文件", wsAbs, strings.TrimSpace(string(prev)), host)
		}
	}

	// 长期记忆配置（doc/29 §8）：三个开关默认 on，值 "off" 才关；tenant 一期恒 default。
	// 配置写入 Store 后，EndRun（登记 job）、Worker（注入）、Server（预览）读同一份。
	//
	// 记忆**模式**（doc/65 §0 / §5）：实例级开关，pipeline（默认）或 markdown。
	// 非法值启动即退——「以为切了模式、其实没切」这种半状态不能活到线上。
	memRT, err := app.ComposeMemory(store, app.MemorySetup{
		ModeRaw:   os.Getenv("TAKO_MEMORY_MODE"),
		TenantID:  "default",
		Workspace: wsAbs,
		Extract:   *memoryExtract,
		Recall:    envOn("TAKO_MEMORY_RECALL"),
		Postrun:   *memoryPostrun,
		RAG:       envOn("TAKO_RAG"),
		Durable:   *durable,
		Window:    *memoryWindow,
	})
	if err != nil {
		log.Fatalf("TAKO_MEMORY_MODE: %v", err)
	}
	memCfg := memRT.Config()

	// 批次 1：对话检索侧由 app 组合根装配，注入 Store 的召回组合器与事务端口。
	// counter 可能为 nil（compact-window=0），但 embedding 分批需要计数器，这里兜底建一个。
	// -durable 不接外部检索，也不建 dialogue 的表。
	var dialogueStop func()
	var dialogueStore *dialogue.DialogueStore
	if !*durable {
		if counter == nil {
			if counter, err = runengine.NewCl100kCounter(); err != nil {
				log.Fatalf("dialogue counter (cl100k): %v", err)
			}
		}
		dialogueStore, err = app.ComposeDialogue(ctx, store.Postgres(), store, memCfg.TenantID, memCfg.Workspace, counter)
		if err != nil {
			log.Fatalf("dialogue composition: %v", err)
		}
	}

	// 线二的 pg_search 索引（doc/29 §5.4）：RAG 开且 preload/扩展缺失 = 启动即退；
	// RAG 关完全不碰扩展（建表由 OpenStore 的 AutoMigrate 照常完成）。
	if dialogueStore != nil {
		if err := dialogueStore.EnsureDialogueIndex(ctx); err != nil {
			log.Fatalf("dialogue index: %v", err)
		}
	}
	// 线二重建（doc/29 §11 D3）：显式清空派生副本，索引循环从 complete 的 runs 反查重建。
	// RAG 关时索引循环不启动——清空后没人重建，所以旗标与开关互斥，手误启动即退。
	if *rebuildDialogue {
		if !store.RAG() {
			log.Fatalf("rebuild-dialogue 需要 TAKO_RAG=on：索引循环未启动，清空后没人重建")
		}
		n, err := dialogueStore.ResetDialogueChunks(ctx)
		if err != nil {
			log.Fatalf("rebuild-dialogue: %v", err)
		}
		log.Printf("rebuild-dialogue: 清空 dialogue_chunks %d 行，等待索引循环重建", n)
	}
	log.Printf("memory: mode=%s extract=%v postrun=%v recall=%v rag=%v", memCfg.Mode, memCfg.Extract, memCfg.PostrunEnabled(), memCfg.Recall, store.RAG())

	// C5-A7：摘要预算上限的硬顶（正整数 tok；缺省/0 = 不顶；解析失败/负由 intEnv fail fast）。
	maxOutput := intEnv("TAKO_MODEL_MAX_OUTPUT", 0)

	// T3-1b：子代理 `model:` 写值档的模型客户端缓存（进程内懒加载，19v6-05 §4）——启动时为空，
	// 第一条用到某个 ref 的规格进来才建对应客户端；解析失败是逐条拒载（不 fail fast，
	// 与 TAKO_MODEL 的启动 fail fast 不同：主模型没有可降级对象，子代理规格有）。
	modelRegistry := config.NewModelRegistry(config.Environ())
	tenantModels := runengine.NewTenantModels(modelRegistryResolver{modelRegistry}, os.Environ(), opened.Ref)
	if *durable {
		tenantModels.UsePlatformKeys()
	}
	store.SetTenantModels(tenantModels)

	// 模型配置真源（doc/109 M4）：用户自己的三格 + 组织级两格。
	// 装配顺序在租户模型口之后——解析器要拿到底噪环境（平台环境）与组织配置。
	app.ComposeModelConfig(store, tenantModels, app.ModelConfigSetup{
		// 用户自填地址的出站校验：默认关（成员填的地址不许指向内网），
		// 实例开关 TAKO_MODEL_URL_ALLOW_PRIVATE=on 或 -dev 模式放开。
		AllowPrivate: envFlagOn("TAKO_MODEL_URL_ALLOW_PRIVATE") || *dev,
		// embedding 的实例默认（对话检索那套）只在 TAKO_MEMORY_VECTOR=on 时才有。
		InstanceEmbedding: envFlagOn("TAKO_MEMORY_VECTOR"),
	})

	// 开发期：.env／进程环境的 *_API_KEY 与主模型 ref（opened.Ref）同步进
	// TAKO_DEV_TEST_EMAIL 个人租户（配置页不好用时改 .env 再启动即可）。-dev 默认开；
	// 也可 TAKO_SYNC_ENV_SECRETS=on。同步失败只打日志，不挡启动。
	if !*durable && (*dev || envOn("TAKO_SYNC_ENV_SECRETS")) {
		if n, err := store.SyncEnvRuntimeFromDevEnv(ctx, opened.Ref); err != nil {
			log.Printf("env runtime sync: %v", err)
		} else if n == 0 {
			log.Printf("env runtime sync: unchanged (or no TAKO_DEV_TEST_EMAIL)")
		}
	}

	// 记忆层的存量迁移（doc/65 §6.1）：notes 表的数据搬进 memory_items 的 resident 层、
	// 旧 memory_items 行迁成 recall/workspace、旧列与旧表清掉。**可重入**——第二次启动
	// 整步跳过（每一步都以「输入还在不在」为闸），不会重复搬、不会把 teamInstructions 追加两遍。
	// 迁移失败 = 启动失败：带着半迁移的库继续跑，两种模式的记忆语义就是错的。
	if !*durable {
		if err := store.MigrateMemorySchema(ctx); err != nil {
			log.Fatalf("memory migrate: %v", err)
		}
	}

	// 记忆的视图与 BM25 索引（doc/65 §4.1/§4.4）：pipeline 且 Extract/Recall 任一开才需要；
	// pg_search 缺失启动即退。**与 dialogue 的索引检查分开执行**——记忆检查的错误文案
	// 不建议「设 TAKO_RAG=off」（TAKO_RAG 从此只控制 dialogue_chunks，施工包 §5.1）。
	if memCfg.Mode == runengine.MemoryModePipeline && (memCfg.Extract || memCfg.Recall) {
		if err := memRT.EnsureIndexes(ctx); err != nil {
			log.Fatalf("memory index: %v", err)
		}
	}

	// dev 模式的 Redpanda 消费组名追加引擎端口后缀（-dev && !-durable && 端口可解析）：
	// 本机同跑两个 dev 实例时各自成组，落在对方分区上的叫醒消息不会被拿自己的库查 job
	// 后按「任务不存在」误 ack。后缀为空（线上 / -durable / 端口解析不出）= 现组名、行为不变。
	queueGroupSuffix := ""
	if *dev && !*durable {
		if port := engineListenPort(*engine); port != "" {
			queueGroupSuffix = "-" + port
		}
	}

	// 记忆抽取的消费者与对账器（doc/65 §4.6）：pipeline 且 Extract=on 才起；
	// broker 不可达 / 认证失败 / topic 不存在 = 启动即退（fail fast）。
	// Extract=off 不要求 broker（没有登记方，任务侧本来就没有流量）。
	// markdown 模式两者都不碰（上面 ConfigureMemory 已把开关按关处理）。
	if memCfg.Mode == runengine.MemoryModePipeline && memCfg.Extract {
		// 抽取模型回退 = 实例主模型（opened.Chat）。带租户的任务走租户装配：组织格为空时
		// 也落到实例主模型加组织密钥——PG 模式下每条任务都带租户，正常路径到不了本闭包。
		// TAKO_MEMORY_MODEL 已删（2026-12-08 用户拍板；doc/109 §5.1）：它名义上是实例级
		// 抽取模型默认，实际上只在这条回退里被读，而回退只在任务不带租户、或没装配租户
		// 模型时才用到——留着是一个基本走不到的配置项。
		getModel := func(ctx context.Context) (model.BaseChatModel, error) {
			return opened.Chat, nil
		}
		stop, err := memRT.StartConsumer(ctx, getModel, counter, queueGroupSuffix)
		if err != nil {
			log.Fatalf("memory consumer: %v", err)
		}
		_ = stop // 进程生命周期与 main 一致（log.Fatal 退出）；显式停服路径归 API 层
	} else {
		memRT.SetExtractor(func(ctx context.Context) (model.BaseChatModel, error) {
			return opened.Chat, nil
		}, counter)
	}

	// 历史对话混合检索（doc/84）：hybrid 模式才启动——启动前真打外部（ES mapping/analyzer、
	// embedding 维度探针、Milvus collection 维度比对、Redpanda topic 元数据），任何一步失败
	// = 启动失败（fail fast，不静默降级）；pg_search 模式整个跳过、不碰外部。
	// 必须先于线二索引循环启动：StartDialogueRetrieval 返回后 hybrid 开关才置位，
	// 索引循环登记的 job 才有 relay 去投递。
	if dialogueStore != nil {
		dialogueStop, err = dialogueStore.StartDialogueRetrieval(ctx, queueGroupSuffix)
		if err != nil {
			log.Fatalf("dialogue retrieval: %v", err)
		}
		// 线二索引循环（doc/29 §5.2）：RAG 关时不启动；反查「complete 且未入 dialogue_chunks」，
		// 删行/漏写由下一轮自愈，不建 outbox。
		if store.RAG() {
			go dialogueStore.RunDialogueIndexer(ctx)
		}
	}

	// agent 装配（T1）失败也是启动错误：装配不出来 = 主循环跑不了，fail fast 一贯式。
	// T3：agentsDir 只是规格目录位置（装载是 run 起手扫盘、失败降级为 log）——目录不存在不算启动错误。
	mediaSend := envOn("TAKO_MEDIA_SEND")
	log.Printf("media: send=%v", mediaSend)
	// NewWorker 装配期就要技能工具与编排根池工具，而 Wire* 要等 *Server 造出来——先装这两个注入点
	// （WireSkills 后面还会用 *Server 的目录再走一遍同一条，值不变）。编排 Store 第一次打开
	// （AppendOrchPoolToolsAt 里）会把 workspaceRoot 缓存住，所以先把作业根注进 store；
	// NewServer 随后会再设同一个值（worker.Workspace() 就是 wsAbs）。
	store.SetWorkspaceRoot(wsAbs)
	app.WireSkillsTools(store, wsAbs, sysSkillsAbs)
	app.WireOrchestration(store, nil)
	worker, err := runengine.NewWorker(store, opened.Chat, runengine.TranslatorFor(string(opened.Protocol)), config.SystemPrompt(), wsAbs, *agentsDir, *leaseRenew, *compactWindow, opened.Ref, maxOutput, *subagentConcurrency, *subagentReturnCap, modelRegistryResolver{modelRegistry}, counter, mediaSend, *archiveTTL)
	if err != nil {
		log.Fatalf("agent 装配: %v", err)
	}
	worker.SetTenantModels(tenantModels)
	if *compactWindow > 0 {
		log.Printf("compact window %d tok (limit %d)", *compactWindow, runengine.CompactLimitFor(*compactWindow))
	} else {
		log.Printf("compact off (-compact-window 0)")
	}
	log.Printf("subagents: concurrency %d, return cap %d B", *subagentConcurrency, *subagentReturnCap)
	log.Printf("archive ttl %s", *archiveTTL)
	// 持久 Task 调度循环（doc/70 §8.1）：显式启动，不藏在路由注册里。每副本一个；
	// 正确性由 PG 行锁、条件更新与唯一索引承担。interval <= 0 只关**循环**，装配仍挂上：
	// 人工重试端点要借它的装配口真正启动一场恢复 run（doc/73 §4.2），循环关掉不该让它 500。
	srv := runengine.NewServer(store, *batch, *dev, worker, *resumeMax, auth, sysSkillsAbs)
	// 沙箱与工具根：围栏 / PATH / PII 在 app init 已装；这里装工具根 3 条路由与 dev PII 探针。
	app.WireSandbox(store, srv)
	// 技能域：目录 / 安装 / 预览 / 重扫 9 条 + 工具与恢复注入。
	app.WireSkills(store, srv)
	// 子代理域：档案列表 / 清扫过期判据；装载 handler 在 app init 已装。
	app.WireAgents(store, srv)
	// 记忆宿主：评测三 POST + 宿主 helpers（viewer/runlog/文件面）；init 已装 helpers。
	app.WireMemoryHost(store, srv)
	// MCP：连接 / 配置加载 / 工具中间件；init 已装注入点。
	app.WireMCP(store, srv)
	app.WireNettools(store, srv)
	// 模型宿主：7 条模型格路由 + 租户代配要的 ModelSlots / SlotPusher。
	slots, push := app.WireModelHost(store, srv)
	// 租户域 HTTP：密钥面 12 条 + 身份面 13 条。供应商读口与身份面在 WireTenantIdentity 已装。
	app.WireTenant(store, srv, slots, push)
	if dialogueStore != nil {
		app.WireDialogueHTTP(srv, store, dialogueStore)
	}
	srv.SetTaskInputTimeout(*taskInputTimeout)
	// 编排反向接缝 + HTTP/装配面（第 13 步；生产文件仍在 runengine，跨包见交接）。
	app.WireOrchestration(store, srv)
	// ts 提到外层：拆包第 1 拆后 flow 装配段（同在 !durable 下）要给它挂 flow 对账钩子。
	var ts runengine.TaskSchedulerHandle
	if !*durable {
		ts = runengine.NewTaskScheduler(store, worker, *taskInterval)
		srv.AttachTaskScheduler(ts)
		if *taskInterval > 0 {
			stopTask := ts.Start(ctx)
			_ = stopTask // 进程生命周期与 main 一致（log.Fatal 退出）
			log.Printf("task scheduler: interval %s, input timeout %s", *taskInterval, *taskInputTimeout)
		} else {
			log.Printf("task scheduler loop off (-task-interval <= 0; notification retry still works)")
		}
	} else {
		log.Printf("durable: task scheduler off")
	}
	// 后台命令的工程参数（施工包 §4/§5）：前台等待窗口、共用等待窗口与租约/对账时长都由旗标注入。
	// 必须在 worker 跑第一条 bash 之前生效——所以放在装配好的 worker 之后、真正服务之前。
	runengine.ConfigureBashJobs(*bashForegroundWait, *waitWindow, *jobLeaseTTL, *jobLeaseRenew, *jobReconcileInterval)
	// 后台命令对账/清理循环（doc/82 §7）：与 TaskScheduler 同形，每副本一个、显式启动。
	// interval <= 0 只关对账循环；停止与查询端点照常可用（它们不依赖这个循环）。
	if *durable {
		log.Printf("durable: job supervisor off")
	} else if *jobReconcileInterval > 0 {
		stopJobs := store.OrchAPIOf().StartJobSupervisor(ctx)
		_ = stopJobs
		log.Printf("job supervisor: reconcile %s, foreground wait %s, wait window %s", *jobReconcileInterval, *bashForegroundWait, *waitWindow)
	} else {
		log.Printf("job supervisor loop off (-job-reconcile-interval <= 0; stop/query endpoints still work)")
	}
	// Dynamic Workflow / Flow v2（doc/92 施工包 §11/§14）：真实 PG Store、进程
	// adapter、sandbox、build identity 与启动对账在监听前完成。任何依赖缺失都
	// fail closed，不能留下一个声称支持 Flow、实际只会积压 queued 行的 HTTP 进程。
	var flowRuntime *flow.FlowV2Runtime
	var cancelFlow context.CancelFunc
	var stopFlow func()
	var flowCtx context.Context
	if !*durable {
		flowBuildID, err := currentFlowBuildID()
		if err != nil {
			log.Fatalf("flow build identity: %v", err)
		}
		if configuredRoot := strings.TrimSpace(os.Getenv("TAKO_FLOW_WORKSPACE_ROOT")); configuredRoot != "" {
			configuredRoot, err = filepath.Abs(configuredRoot)
			if err != nil || filepath.Clean(configuredRoot) != filepath.Clean(wsAbs) {
				log.Fatalf("TAKO_FLOW_WORKSPACE_ROOT must match -workspace (%s)", wsAbs)
			}
		}
		// 拆包第 1 拆：flow 的 Store/Handlers 在此装配（SetFlowStopGrace 须在 NewStore
		// 动态读生效前对 core Store 调用；Attach* 把 flow 实现注入 core 的钩子）。
		store.SetFlowStopGrace(*flowStopGrace)
		flowStore := flow.NewStore(store)
		ts.AttachFlowReconcile(flowStore.ReconcilePendingResultPublish)
		flowRuntime, err = assembleFlowRuntime(flowStore, flowRuntimeOptions{
			Interval: *flowInterval, MaxDrivers: *flowMaxDrivers, Heartbeat: *flowHeartbeat,
			Lease: *flowLease, DrainTimeout: *flowDrainTimeout, StopGrace: *flowStopGrace,
			CallStorageBytes: *flowCallStorage, ExecutionStorageBytes: *flowExecutionStorage,
			NetNSPrefix: *flowNetNSPrefix, BinaryBuildID: flowBuildID, WorkspaceRoot: wsAbs,
			DriverEnv: flowDriverLaunchEnvironment(*pgDSN, flowBuildID, wsAbs, flowRuntimeOptions{
				Heartbeat: *flowHeartbeat, StopGrace: *flowStopGrace,
				CallStorageBytes: *flowCallStorage, ExecutionStorageBytes: *flowExecutionStorage,
				NetNSPrefix: *flowNetNSPrefix,
			}),
		})
		if err != nil {
			log.Fatalf("flow runtime assembly: %v", err)
		}
		if err := flowRuntime.Ready(); err != nil {
			log.Fatalf("flow runtime preflight: %v", err)
		}
		if err := flowRuntime.ReconcileStartup(ctx); err != nil {
			log.Fatalf("flow startup reconciliation: %v", err)
		}
		flowHandlers := flow.NewHandlers(flowStore, store, flowRuntime, tenantModels)
		srv.AttachFlowPlanning(flowHandlers.EnsureFlowRuntime, flowHandlers.AssembleFlowPlanningRun,
			flowStore.FlowRepairStartFlowReceipts, flow.WriteFlowErr)
		srv.AttachFlowMounts(flowHandlers.AssembleFlowMounts,
			func() (tool.BaseTool, error) { return flow.NewStartFlowTool(flowHandlers) },
			func() (tool.BaseTool, error) { return flow.NewReadFlowTool(flowHandlers) })
		srv.AttachFlowRoutes(flowHandlers.RegisterRoutes)
		srv.AttachFlowAcceptance(flow.FlowAcceptanceConfigured)
		// Flow 联网审批 SSE 旁路（95-flow-net-hitl）：Driver 是 PG-only，引擎轮询 pending
		// 行转 Redis 事件流，前端才能弹审批卡。终态收口器同形态并列：run 收场/行缺失的
		// pending 审批删行并补发 resolved(flow_ended)，前端掉卡。
		stopNetRelay := flowStore.RunFlowNetApprovalRelay(ctx)
		_ = stopNetRelay
		stopNetFinalizer := flowStore.RunFlowNetApprovalFinalizer(ctx)
		_ = stopNetFinalizer
		flowCtx, cancelFlow = context.WithCancel(context.Background())
	} else {
		log.Printf("durable: flow runtime off")
	}
	r := srv.RouterFor()
	// 优雅退出（doc/84 施工包 §6.2）：SIGINT/SIGTERM 先停 hybrid 检索后台（relay/两个消费者
	// 把手头的批处理完、写回 job 状态），再收 HTTP 监听。改用 http.Server 才有 Shutdown 可调。
	httpSrv := &http.Server{Addr: *engine, Handler: r}
	listener, err := net.Listen("tcp", *engine)
	if err != nil {
		if cancelFlow != nil {
			cancelFlow()
		}
		log.Fatalf("listen %s: %v", *engine, err)
	}
	// 监听成功后才开始 Claim；端口被占等启动失败不能留下已经拉起的 Driver。
	if flowRuntime != nil {
		stopFlow = flowRuntime.Start(flowCtx)
		log.Printf("flow runtime ready: interval=%s lease=%s maxDrivers=%d drain=%s stopGrace=%s",
			*flowInterval, *flowLease, *flowMaxDrivers, *flowDrainTimeout, *flowStopGrace)
	}
	listenErr := make(chan error, 1)
	go func() {
		if e := httpSrv.Serve(listener); e != nil && !errors.Is(e, http.ErrServerClosed) {
			listenErr <- e
		}
	}()
	log.Printf("engine listening on %s", *engine)
	select {
	case e := <-listenErr:
		// 监听失败（端口被占等）：立刻退出，别拖着后台循环空转。
		if dialogueStop != nil {
			dialogueStop()
		}
		if cancelFlow != nil {
			cancelFlow()
		}
		if stopFlow != nil {
			stopFlow()
		}
		log.Fatal(e)
	case <-ctx.Done():
		// 收到信号先异步启动 Drain，并等到 Claim 准入关闭，再停 HTTP。若先
		// Shutdown，排空开始前仍可能继续 Claim，旧 build 会拿到新任务。
		var drainReports <-chan flow.FlowDrainReport
		var claimStopped <-chan struct{}
		if flowRuntime != nil {
			drainReports, claimStopped = beginFlowDrain(flowRuntime, *flowDrainTimeout+2*(*flowStopGrace)+15*time.Second)
			<-claimStopped
		}
		if dialogueStop != nil {
			dialogueStop()
		}
		shutCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if e := httpSrv.Shutdown(shutCtx); e != nil {
			log.Printf("http shutdown: %v", e)
		}
		// Drain 超时不是清场证明：报告错误并保留 PG 排空行，绝不伪造 released。
		if drainReports != nil {
			report := <-drainReports
			if report.Err != nil {
				log.Printf("flow drain incomplete: %v (local=%d buildDrivers=%d buildExecutions=%d)",
					report.Err, len(report.RemainingLocal), report.RemainingBuild.ActiveDrivers, report.RemainingBuild.ActiveExecutions)
			} else {
				log.Printf("flow drain complete: build=%s released=%v", report.BuildID, report.Released)
			}
			cancelFlow()
			stopFlow()
		}
		log.Printf("engine stopped")
	}
}
