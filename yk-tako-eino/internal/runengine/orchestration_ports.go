// orchestration_ports.go —— 编排（消费侧）声明的最小接口（批次 3a · 内核边界）。
//
// 背景：编排 26 个生产文件今天把方法挂在 core 的 *Store / *Server / *Worker 上，并直接读写
// core 的未导出字段。搬进 internal/orchestration 之后，这些都不能跨包传
// （doc/104 §4.3 第 3 条：「不得把 *Store / *Server / *Worker 当跨包参数传」）。
// 所以由编排这一侧声明它要的最小接口，由 app 用 runengine 适配——doc/104 §3 整句：
// 「接口定义在消费侧。需要启动 run、读 runlog、发布事件的域声明自己的最小接口，
// 由 app 用 runengine 适配。不建立集中的 interfaces.go。」
//
// 本文件暂留 package runengine（批次 3a 不搬文件），3b 搬包时与 26 个文件一起移进
// internal/orchestration。
//
// **只声明，不实现、不调用**：3a 不改任何行为，接口现在没有任何实现者。
//
// ── 实测口径（2026-12-12，HEAD bc0746c，取数工具 tmp/runengine-结构重组/ports）──
//
// 编排通过选择器碰 core 三类型的方法，AST 全量统计是 29 个名字；逐个核对所在函数的接收者后，
// 4 个是同名误报，剔除后**真实调用 25 个方法 / 98 处**：
//
//	误报 4 个：box.run（box 的字段，不是 (*Worker).run）、f/out/in.Close()（文件与管道）、
//	          row.RunStatus 与 r.Question（结构体字段）、cmd.Run()（exec.Cmd）、
//	          ts.Run()（TaskScheduler 自己的方法）。
//
// 方案里记的是 13 个（只数了接收者写法为 s. 的那部分），漏掉了经 s.store / ts.store / s.worker
// 调用的 12 个：AbandonClaim、StopRun、ListQuestions、RuntimeConfigRecord、ClaimResume、
// EffectiveSubagentSpecs、ResolveRunAgent、TeamInstructionsFor、RunResume、Workspace、
// seedResume，以及 Worker.Run 的 2 处真实调用。
//
// 下面 10 条接口覆盖这 25 个方法中的 22 个。剩下 3 个**不进接口**：
//
//	· assembleRun 与 connectRunMCP —— 已经是 TaskScheduler 的函数字段（见文件末尾），保持
//	  「函数字段注入」就够；
//	· rejectUnmigratedWorkspace —— 只在两个 HTTP handler 里被调，handler 搬走时才需要跨包。
//
// 字段（15 个 / 191 处）与配置值不进接口——由 app 注入成编排自己的字段，清单见
// tmp/runengine-结构重组/批次3a-内核边界.md 第 1.3 节。
package runengine

import (
	"context"

	"time"

	"github.com/cloudwego/eino/components/tool"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

// OrchEvents 是编排要的事件发布口。
//
// 真身：core 的 *Store.PublishEvent（38 处）与 *Store.PublishTaskWake（19 处）。
// 事件名（eventAgentTasksChanged 等）由 core 的 events.go 持有——编排只发，不定义。
type OrchEvents interface {
	// PublishEvent 发一条租户事件（Redis 扇出）。
	PublishEvent(ctx context.Context, tenantID, typ, id string)
	// PublishTaskWake 唤醒某个 Task 的调度（tk:agent-task-wake）。
	PublishTaskWake(ctx context.Context, tenantID, kind, id string)
}

// OrchRunLive 是编排要的 run 存活标记口。
//
// 真身：core 的 *Store.RunliveStart（导出，2 处）与 *Store.runliveFinish（**未导出**，2 处）。
type OrchRunLive interface {
	// RunliveStart 登记一场 run 的存活 epoch 与起始载荷。
	RunliveStart(ctx context.Context, runID RunID, epoch int64, startJSON string) error
	// RunliveFinish 写 run 终态，返回受影响行数。
	// **跨包前必须先在 core 导出**：现名 (*Store).runliveFinish，签名与本条一致。
	RunliveFinish(ctx context.Context, runID RunID, terminalJSON string) (int, error)
}

// OrchTenantGate 是编排要的租户上限、存储预留与事务内互斥口。
//
// 真身：core 的 *Store.TenantQuota（1 处）、*Store.ReserveStorage（1 处）、
// *Store.lockTenantGate（**未导出**，3 处）。
type OrchTenantGate interface {
	// TenantQuota 现查该租户的四个上限。
	TenantQuota(ctx context.Context, tenantID string) (maxRuns, maxSub int, dailyTokens, maxStorage int64, err error)
	// ReserveStorage 预留存储额度，返回释放函数。
	ReserveStorage(ctx context.Context, tenantID string, adding, maxBytes int64, used func() int64) (func(), error)
	// LockTenant 在**同一个事务里**对该租户加互斥锁，挡住同租户并发写。
	// 它天然是「同一事务里」的口，符合方案 §4 第 4 条（跨域同一事务传 tx *gorm.DB）。
	// **跨包前必须先在 core 导出并改名**：现名 (*Store).lockTenantGate，
	// 签名 (tx *gorm.DB, tenantID string) error 与本条一致。
	LockTenant(tx *gorm.DB, tenantID string) error
}

// OrchWorkspaceResolver 是编排要的 workspace 解析口。
//
// 真身：core 的 *Store.RunWorkspace（3 处）与 *Store.VisibleWorkspace（1 处），均导出。
type OrchWorkspaceResolver interface {
	// RunWorkspace 取一场 run 绑定的 workspace 根。
	RunWorkspace(ctx context.Context, runID RunID) (string, error)
	// VisibleWorkspace 按租户与用户视界解析 workspace，不可见即报错。
	VisibleWorkspace(ctx context.Context, id, tenantID, userID string) (Workspace, error)
}

// OrchAgentCatalog 是编排要的子代理目录口。
//
// 真身：core 的 *Store 上四个导出方法，编排用它们校验计划里点名的子代理在该租户下是否生效、
// 解析 run 的主代理、读团队指令。
type OrchAgentCatalog interface {
	// ListEffectiveAgents 列该租户下生效的子代理（编排 1 处）。
	ListEffectiveAgents(ctx context.Context, tenantID, userID, kind string) ([]EffectiveAgent, error)
	// EffectiveSubagentSpecs 取生效子代理的规格（编排 1 处）。
	EffectiveSubagentSpecs(ctx context.Context, tenantID, userID string) ([]AgentSpec, error)
	// ResolveRunAgent 解析一个 agent 引用（编排 1 处）。
	ResolveRunAgent(ctx context.Context, tenantID, userID, id string) (EffectiveAgent, error)
	// TeamInstructionsFor 取团队指令段（编排 1 处）。
	TeamInstructionsFor(ctx context.Context) string
}

// OrchRunControl 是编排要的 run 停止与续跑认领口。
//
// 真身：core 的 *Store 上三个导出方法 + 一个未导出方法。
type OrchRunControl interface {
	// StopRun 停一场 run，返回状态与是否找到（编排 4 处）。
	StopRun(ctx context.Context, runID RunID) (status string, found bool, err error)
	// AbandonClaim 放弃一次续跑认领（编排 6 处）。
	AbandonClaim(ctx context.Context, runID RunID, epoch int64) error
	// ClaimResume 认领续跑，resumeMax 是该租户允许的续跑次数上限（编排 1 处）。
	ClaimResume(ctx context.Context, runID RunID, resumeMax int) (ResumeClaim, error)
	// SeedResume 把续跑的首帧写进重放种子（编排 1 处）。
	// **跨包前必须先在 core 导出**：现名 (*Store).seedResume，签名与本条一致。
	SeedResume(ctx context.Context, runID RunID, epoch int64, frameJSON string) error
}

// OrchQuestions 是编排要的问答读口。
//
// 真身：core 的 *Store.ListQuestions（导出，2 处）。编排用它列出某场 run 上待人回答的问题。
type OrchQuestions interface {
	ListQuestions(ctx context.Context, runID RunID, status string) ([]RunQuestion, error)
}

// OrchRuntimeConfig 是编排要的租户运行时配置口。
//
// 真身：core 的 *Store.RuntimeConfigRecord（导出，2 处）。
// 返回类型用导出别名 RuntimeConfig（= runtimeConfig）。
type OrchRuntimeConfig interface {
	RuntimeConfigRecord(ctx context.Context, tenantID string) (RuntimeConfig, string, error)
}

// OrchRunLauncher 是编排要的 run 启动与取消口。
//
// 真身：core 的 *Worker 上两个导出方法 + 一个字段读 + 两处需要 core 提供薄方法。
type OrchRunLauncher interface {
	// Run 起一场 run（编排 2 处真实调用；另有 ts.Run 与 cmd.Run 是误报）。
	Run(ctx context.Context, sessionID SessionID, runID RunID, epoch int64)
	// RunResume 带重放种子续跑（编排 1 处）。
	RunResume(ctx context.Context, sessionID SessionID, runID RunID, epoch int64, replay JournalReplay)
	// Workspace 取 worker 的工作区根（编排 1 处，现为读 (*Worker).workspace 字段）。
	Workspace() string
	// CancelRun 取消一场在跑的 run，返回注册表里是否找得到（编排 3 处）。
	// **需要 core 提供薄方法**：现行为读 (*Worker).runCancels 这个 sync.Map，
	// 取出 *runCancel 后调它的 cancel。
	CancelRun(runID RunID) bool
	// Tools 取 worker 的基础工具池（编排 2 处，现为读 (*Worker).tools 字段）。
	// **需要 core 提供薄方法**。编排 8 把工具就是在这个池子上 append 出来的。
	Tools() []tool.BaseTool
}

// OrchModelResolve 是编排要的模型解析口。
//
// 真身：core 的 (*TenantModels).ResolveAgent（导出，2 处）+ 编排把 *TenantModels 塞进
// TenantResolver.Models（1 处）+ 两处 nil 判空（模型面没配即回 111408）。
type OrchModelResolve interface {
	// ResolveAgent 与 (*TenantModels).ResolveAgent 同签名。
	ResolveAgent(ctx context.Context, tenantID, userID, explicitRef, tenantRef, configRaw string, secrets map[string]string) (TenantBuilt, string, error)
	// Models 返回能塞进 TenantResolver.Models 的值；nil = 模型面没配。
	Models() *TenantModels
}

// ─────────────────────────────────────────────────────────────────────────────
// 3a 查出的跨包阻碍（3b 动手前必须先解决）
//
// 与方案里记的 5 条相比，有两条被实测推翻、一条被缩小：
//
//   · 方案第 3 条说 assembleRun / connectRunMCP / rejectUnmigratedWorkspace 的签名带
//     core 私有类型 principal / assembleError，跨包够不着。**实测：这两个类型早就有导出
//     别名**——export_aliases.go:46-47 的 `Principal = principal`、`AssembleError =
//     assembleError`（沿用 auth.go 的导出别名块先例）。签名里真正没有别名的是
//     runtimeConfig 与 journalReplay（见 OrchRuntimeConfig / OrchRunLauncher）。
//   · **connectRunMCP 不需要跨包**：它只在 (*Server).assembleAgentTaskRun 内部被调，
//     而 assembleAgentTaskRun 已经被 Server.AttachTaskScheduler 注入成
//     TaskScheduler.assembleTask 函数字段（agent_task_scheduler.go:736）。assembleRun
//     同理，已是 TaskScheduler.assemble（:733）。这两个只要保持「函数字段注入」就够。
//   · rejectUnmigratedWorkspace 只在两个 HTTP handler 里被调（postAgentTask /
//     postAgentOrchestration），**只有 handler 跟着搬走时才需要跨包**。
//
// 仍然成立、需要 3b 先处理的：
//
// 1. 三个未导出的 *Store 方法：runliveFinish、lockTenantGate、seedResume —— 导出或薄转发。
// 2. 一个未导出的 *Server 方法：rejectUnmigratedWorkspace（handler 搬走才需要）。
// 3. 两个没有别名的未导出类型：runtimeConfig、journalReplay —— 照 export_aliases.go 加
//    `type RuntimeConfig = runtimeConfig` / `type JournalReplay = journalReplay`。
// 4. 十五个未导出字段（db 121 / workspaceRoot 17 / worker 15 / tasks 7 / models 5 /
//    flowCoordinationBuild 4 / flowCoordinationCreate 4 / runCancels 3 / leaseTTL 2 /
//    rdb 2 / taskInputTimeout 2 / tools 2 / archiveTTL 1 / resumeMax 1 / workspace 1）
//    —— 字段不能跨包传，由 app 把同一个 *gorm.DB / Redis 客户端 / 配置值交给编排自持。
// 5. 二十六个未导出的**共享包级函数**没有别名机制（Go 不支持函数 alias）：
//    26 个里 11 个属于批次 4–7 的域（沙箱 2、文件围栏 4、项目目录 2、技能 2、租户控制面 1），
//    3b 跨包会给它们加临时出口，批次 4–7 再搬一次。清单与归属见批次3a-内核边界.md 第 1.2 节。
// 6. 十六个编排测试文件额外要 10 个 core 符号（RunQuestion、Session、ErrQuestionExpired、
//    KeyEvents、AgentDefault、ErrWorkspaceBusy、OpenStore、RunModelMessage、autoMigrate、
//    sandboxAvailable）并直接读写 db（75 次）/ workspaceRoot（7 次）/ rdb（4 次）——
//    搬包后测试要跟着能编译。
// ─────────────────────────────────────────────────────────────────────────────


// ── 跨包注入点（批次 13 迁出）──────────────────────────────────────────────

// OrchestrationRouteRegistrar 是编排 HTTP 的注册口（约 24 条）。
type OrchestrationRouteRegistrar interface {
	RegisterOrchestration(r gin.IRoutes, authn gin.HandlerFunc, member gin.HandlerFunc)
}

// OrchestrationRoutes 由组合根赋值；nil = 未装配（RouterFor 不挂编排路由）。
var OrchestrationRoutes OrchestrationRouteRegistrar

// NewSubmitTaskResultToolAt 装配执行者交付工具；nil = 装配失败。
var NewSubmitTaskResultToolAt func(store *Store) (tool.BaseTool, error)

// AppendOrchPoolToolsAt 把编排根池工具（创建/改图/wait/bash 读写停）追加进 worker 池。
var AppendOrchPoolToolsAt func(store *Store, pool []tool.BaseTool) ([]tool.BaseTool, error)

// RunBashJobAt 是 bash 工具走后台命令登记的入口；nil = 回旧前台路径不可用。
var RunBashJobAt func(ctx context.Context, store *Store, workspace string, in BashIn) (string, error)

// TaskSchedulerHandle 是调度器跨包面（main / flow 测试用）。
type TaskSchedulerHandle interface {
	Start(ctx context.Context) func()
	AttachFlowReconcile(fn func(ctx context.Context) error)
	Run(ctx context.Context)
	RunOnce(ctx context.Context)
	ClaimNotification(ctx context.Context, notifID string) *CoordLaunch
	PendingNotificationIDs(ctx context.Context) []string
	DetectInterruptedTasks(ctx context.Context)
	SetAssemble(fn func(ctx context.Context, p Principal, agentID string) (*RunProfile, *AssembleError))
	SetAssembleTask(fn func(ctx context.Context, p Principal, taskID string) (*RunProfile, *AssembleError))
	SetInputTimeout(d time.Duration)
	SetProjectCleanup(fn func(ctx context.Context))
	SetArchiveTTL(d time.Duration)
}

// OpenTaskSchedulerAt 由组合根赋值：造域 TaskScheduler。
var OpenTaskSchedulerAt func(store *Store, launcher OrchRunLauncher, interval time.Duration) TaskSchedulerHandle
