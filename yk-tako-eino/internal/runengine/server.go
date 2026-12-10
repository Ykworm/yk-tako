package runengine

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/oklog/ulid/v2"

	"github.com/cloudwego/eino/components/tool"
)

// Server 把存储层接到 v6 的 API 面上（19v6-01 §0 端点表）。
// w 是 frames / log 两个拉取端点共用的单批上限（19v6-01 §0「拉取一律有界」，-batch-window 传入）。
type Server struct {
	store        *Store
	dialogueHTTP DialogueHTTP
	w            int
	worker       *Worker
	// dev 是 -dev 开关（dev-only 端点的注册面）。从 NewRouter 的参数移到字段：
	// main 现在拿 *Server 本体（Task 调度装配口），RouterFor 里还要用它。
	dev bool
	// mediaRoot 是入口媒体落盘与 GET /api/media 的作业根（doc/32 A1/A4）——
	// 取自 worker 的 workspace（同一根、同一把牢笼）；单测直接构造 Server 时可单独给。
	mediaRoot string
	// mcpConfPath 是 mcp.json 的查找路径（引擎 cwd 相对）。字段只为单测可改指向临时文件；
	// 生产装配走 NewRouter 里的 defaultMcpConfPath。
	mcpConfPath string
	// mcp 连接缓存与互斥（mcp.go ensureMcpConn）；mcpConnect 可注入替身，单测不真拉子进程。
	mcpMu      sync.Mutex
	mcpConns   map[string]*mcpServerConn
	mcpConnect func(ctx context.Context, name string, sc McpServerConfig, root string) (*mcpServerConn, error)
	// resumeMax 是单场 run 的续跑上限（-resume-max，doc/30 A1）：GET /api/runs/{id} 的
	// resumable = interrupted && resumeCount < resumeMax。A1 只读侧用它，A4a 的 claim 同值裁决。
	resumeMax int
	// systemSkillsDir 是系统技能根（doc/52 §4.2）：默认 <workspace>/system-skills，
	// 部署时由发布流程同步到这块卷上，应用只读。A2 只用它做全量 rescan 的扫描范围；
	// 团队技能根由 -workspace 推导，不另设旗标。
	systemSkillsDir string
	// auth 是身份面。业务路由挂 RequireAuth；mcp/media/memory 在有归属模型前只放 system admin。
	auth *Auth
	// taskInputTimeout 是 Task 提问的截止时长（-task-input-timeout，doc/72 §7.1）：装配与
	// resume 都从这里注入执行身份盒；0 = 不限时。
	taskInputTimeout time.Duration
	// tasks 是持久 Task 调度器（AttachTaskScheduler 注入）：人工重新处理要复用它的
	// 协调装配口与启动函数（doc/73 §8.2）。未挂调度器时重试端点回内部错误。
	tasks *TaskScheduler
	// flow 族注入点（拆包第 1 拆；app 装配 flow 实现，M2 过渡期为 core 现有方法自挂）：
	// flowEnsureRuntime = Flow 创建前的平台沙箱预检；flowAssemblePlanningRun = Flow 规划 run
	// 的装配；flowRepairReceipts = 规划 run 恢复时的回执补写。
	flowEnsureRuntime        func() error
	flowAssemblePlanningRun  func(ctx context.Context, p Principal, agentID string) (*RunProfile, *AssembleError)
	flowRepairReceipts       func(ctx context.Context, runID RunID, epoch int64) (int, error)
	flowWriteErr             func(c *gin.Context, err error)
	// flowAssembleMounts/flowNewStartFlowTool/flowNewReadFlowTool = 普通 run 的 flow 工具
	// 与短目录挂载（doc/92 §2）；nil = 未装配 flow，按「本会话无 Flow」处理。
	flowAssembleMounts  func(ctx context.Context, p Principal, sourceSessionID SessionID) (FlowMounts, *AssembleError)
	flowNewStartFlowTool func() (tool.BaseTool, error)
	flowNewReadFlowTool  func() (tool.BaseTool, error)
	// flowRoutes/flowAcceptanceConfigured 是 flow 路由注册与验收配置探测（拆包第 1 拆
	// 注入点；app 装配 flow 实现）。nil = 未装配 flow：不注册 flow 路由、探针仅 -dev 可见。
	flowRoutes               func(r *gin.Engine, authn gin.HandlerFunc, member gin.HandlerFunc)
	flowAcceptanceConfigured func() bool
}

// AttachFlowPlanning 注入 flow 规划 run 的四件钩子（拆包第 1 拆注入点；组合根装配）。
// writeErr 是 flow 错误的信封映射（flow.WriteFlowErr），保证 postRuns 预检失败的
// 响应字节与 flow 路由内一致。
func (s *Server) AttachFlowPlanning(ensure func() error, assemble func(ctx context.Context, p Principal, agentID string) (*RunProfile, *AssembleError), repair func(ctx context.Context, runID RunID, epoch int64) (int, error), writeErr func(c *gin.Context, err error)) {
	s.flowEnsureRuntime = ensure
	s.flowAssemblePlanningRun = assemble
	s.flowRepairReceipts = repair
	s.flowWriteErr = writeErr
}

// AttachFlowMounts 注入普通 run 的 flow 挂载三件（拆包第 1 拆注入点；组合根装配）。
func (s *Server) AttachFlowMounts(mounts func(ctx context.Context, p Principal, sourceSessionID SessionID) (FlowMounts, *AssembleError), startTool func() (tool.BaseTool, error), readTool func() (tool.BaseTool, error)) {
	s.flowAssembleMounts = mounts
	s.flowNewStartFlowTool = startTool
	s.flowNewReadFlowTool = readTool
}

// AttachFlowRoutes 注入 flow 路由注册（拆包第 1 拆注入点；组合根装配 flow.RegisterRoutes）。
// RouterFor 在原位调用，路由顺序与拆包前一致。
func (s *Server) AttachFlowRoutes(fn func(r *gin.Engine, authn gin.HandlerFunc, member gin.HandlerFunc)) {
	s.flowRoutes = fn
}

// AttachFlowAcceptance 注入 flow 活体验收配置探测（拆包第 1 拆注入点；组合根装配）。
func (s *Server) AttachFlowAcceptance(fn func() bool) {
	s.flowAcceptanceConfigured = fn
}

// SetTaskInputTimeout 注入 Task 提问超时（main 在起调度器与 HTTP 之前调用）。
func (s *Server) SetTaskInputTimeout(d time.Duration) { s.taskInputTimeout = d }

// 访问日志脱敏（doc/49 A12）：EventSource 只能把 access token 放查询串，而默认的 gin 访问日志
// 原样打印整条 URL——日志一旦被采集/外送，凭证就跟着出去了。只打码这一个键，其余 query 照旧保留。
var accessTokenQuery = regexp.MustCompile(`access_token=[^&\s]+`)

func redactAccessToken(query string) string {
	return accessTokenQuery.ReplaceAllString(query, "access_token=***")
}

// accessLogLine 复刻 gin 默认访问日志的形状（gin v1.12 的 Path 已含查询串），只把 access_token 抹掉。
func accessLogLine(p gin.LogFormatterParams) string {
	return fmt.Sprintf("[GIN] %v | %3d | %13v | %15s | %-7s %#v\n%s",
		p.TimeStamp.Format("2006/01/02 - 15:04:05"),
		p.StatusCode,
		p.Latency,
		p.ClientIP,
		p.Method,
		redactAccessToken(p.Path),
		p.ErrorMessage,
	)
}

// NewServer 造 Server（路由面的装配产物）。main 需要拿到 *Server 本体：Task 调度循环的
// 两条装配口（AttachTaskScheduler）都挂在它上面。NewRouter 是「只引擎」的旧入口，包一层。
// worker 可为 nil（外部集成测试只挂路由、不起执行）：此时作业根回退到 Store 已注入的根。
func NewServer(store *Store, batchWindow int, dev bool, worker *Worker, resumeMax int, auth *Auth, systemSkillsDir string) *Server {
	root := ""
	if worker != nil {
		root = worker.Workspace()
		store.SetWorkspaceRoot(root)
	} else {
		root = store.WorkspaceRoot()
	}
	s := &Server{store: store, w: batchWindow, dev: dev, worker: worker, mediaRoot: root, mcpConfPath: defaultMcpConfPath, resumeMax: resumeMax, systemSkillsDir: systemSkillsDir, auth: auth}
	return s
}

// NewRouter 挂 v6 第一步的全部四个 API（19v6-01 §0）。整张面的心智模型就一条循环：
// **投一条消息，轮询看着回复一点点生成、定稿**。四个端点各管一段，两条游标别混：
//
//	eventOffset    —— run 内序号（1 起，start/delta/terminal 各占一个）。只挂在 frames 上。
//	                  定稿后 runlive 有 TTL，到期即失效 ⇒ 它不是历史地址。
//	runlogOffset   —— session 内全局序号（跨 run 单调，每条定稿记录占一个）。只挂在 log 上。
//	                  永久有效 ⇒ 双向合法：往前拨补新、往回拨翻旧。
//
// 客户端 reconcile（refresh / reconnect 同一条路径，19v6-02）：
//  1. GET /api/sessions/{id}      → {liveRunId, runlogOffset=高水位 H}
//  2. GET /api/sessions/{id}/log  → 游标取 max(0, H-窗口)（**不是 0**），分批拉定稿记录渲染
//  3. liveRunId 非空 → GET /api/runs/{runId}/frames 轮询，delta 按 eventOffset 追加成「正在生成」气泡
//     （web 前端自 2026-12 起这一步改挂 GET /api/runs/{runId}/stream 流，帧处理与收口一字未变；doc/31 §11）
//  4. 收口：frames 见 terminal / status:gone / liveRunId 变 "" 或变了 → 回第 2 步拉 log，
//     按 runId 把 assistant 全文**替换**半截气泡（三个信号互为冗余，不押注单一信号）
//
// 不变量：两个**对齐游标**各自只在自己的端点前进；往上滚翻旧历史用的是**临时翻页游标**，
// 拉完即弃，不回退对齐游标。两个拉取端点一律有界：单批上限 W（-batch-window，dev 默认 200）。
// 实时性：拉路由客户端轮询节奏决定（dev 建议 300–500ms）；另有第五个端点
// GET /api/runs/{runId}/stream（SSE 长连接，服务端主动推、每 15s 一行 `: ping` 心跳）是同一帧面的
// 第二种运输方式——「拉是正确性、流是优化」，收口对账仍以拉路为准（doc/31）。
func NewRouter(store *Store, batchWindow int, dev bool, worker *Worker, resumeMax int, auth *Auth, systemSkillsDir string) *gin.Engine {
	return NewServer(store, batchWindow, dev, worker, resumeMax, auth, systemSkillsDir).RouterFor()
}

// RouterFor 挂全部路由并返回引擎。路由注册从 NewRouter 拆出来，是为了让 main 先造 Server、
// 把装配口交给 Task 调度循环之后再起 HTTP。
func (s *Server) RouterFor() *gin.Engine {
	r := gin.New()
	r.Use(gin.LoggerWithFormatter(accessLogLine), gin.Recovery())
	// CSRF 补强（施工包 auth-cookie-session §3）：Cookie 会话上线后，不安全方法带
	// 异源 Origin 一律 403 111106；无 Origin 的 curl/原生 App 不受影响。
	r.Use(originGuard())
	sqlite := s.store != nil && SqliteDB(s.store.db)
	if !sqlite {
		r.POST("/api/auth/signup", s.auth.Signup)
	}
	r.POST("/api/auth/login", s.auth.Login)
	r.POST("/api/auth/refresh", s.auth.Refresh)
	r.POST("/api/auth/logout", s.auth.RequireAuth(), s.auth.Logout)
	r.GET("/api/auth/me", s.auth.RequireAuth(), s.auth.Me)
	// 换票端点（tm 第二包 M6）：给 tm 控制台免登录用（doc/109 §7.2）。
	r.POST("/api/auth/memory-token", s.auth.RequireAuth(), s.auth.MemoryToken)
	if !sqlite {
		r.POST("/api/auth/switch-tenant", s.auth.RequireAuth(), s.auth.SwitchTenant)
	}
	authn := s.auth.RequireAuth()
	sys := s.auth.RequireSystemAdmin()
	r.POST("/api/runs", traceIngress(), authn, s.postRuns)
	r.POST("/api/runs/:runId/stop", authn, s.stopRun)
	r.POST("/api/runs/:runId/resume", traceIngress(), authn, s.resumeRun)
	// Dynamic Workflow / Flow（doc/85；施工包 §5.3）：读面 authn + 来源会话可见性，
	// 写面 member（viewer 403 111203 由中间件回）。
	if !sqlite && s.flowRoutes != nil {
		s.flowRoutes(r, authn, s.auth.RequireTenantRole("member"))
	}
	r.GET("/api/runs/:runId", authn, s.getRunStatus)
	// 等人机器（doc/47）：挂起中的问题/方案行。列表按 run 可见性；答案端点按行找到 run 再判权。
	r.GET("/api/runs/:runId/questions", authn, s.listQuestions)
	r.POST("/api/questions/:id/answer", authn, s.answerQuestion)
	r.GET("/api/sessions", authn, s.listSessions)
	r.PATCH("/api/sessions/:id/visibility", authn, s.patchSessionVisibility)
	r.PATCH("/api/sessions/:id/icon", authn, s.patchSessionIcon)
	r.PATCH("/api/sessions/:id", authn, s.patchSessionWorkspace)
	r.GET("/api/sessions/:id", authn, s.getSession)
	r.DELETE("/api/sessions/:id", authn, s.deleteSession)
	r.GET("/api/sessions/:id/subagents", authn, s.getSessionSubagents)
	r.GET("/api/events", authn, s.getEvents)
	r.GET("/api/runs/:runId/frames", authn, s.getFrames)
	r.GET("/api/runs/:runId/stream", authn, s.getRunStream)
	// 技能加载记录（doc/52 B1）：本拍只证端点通（loads 恒空），B4 从 runlog 派生。
	r.GET("/api/runs/:runId/skills", authn, s.getRunSkills)
	// 对话页右侧工作区的两个只读读口（doc/78 §4）：改动文件从 runlog 派生，Todo 读 run_tasks。
	r.GET("/api/runs/:runId/changed-files", authn, s.getRunChangedFiles)
	r.GET("/api/runs/:runId/tasks", authn, s.getRunTasks)
	r.GET("/api/sessions/:id/log", authn, s.getSessionLog)
	r.GET("/api/mcp/servers", authn, sys, s.getMcpServers)
	r.GET("/api/media", authn, s.getMedia)
	r.GET("/api/memory/items", authn, s.getMemoryItems)
	r.GET("/api/memory/jobs", authn, s.getMemoryJobs)
	r.GET("/api/memory/dialogue", authn, s.getMemoryDialogue)
	r.GET("/api/memory/recall", authn, s.getMemoryRecall)
	r.POST("/api/memory/remember", authn, s.postMemoryRemember)
	r.POST("/api/memory/batch", authn, s.postMemoryBatch)
	r.POST("/api/memory/clear", authn, s.postMemoryClear)
	// 技能目录（doc/52 §6.1）。租户从 principal 取——端点没有 :tenantId 路径参数，
	// 租户只能来自 token，否则就是个越权面。列表/详情：租户内所有成员可读。
	r.GET("/api/skills", authn, s.getSkills)
	// 详情（doc/52 §6.1 A4）：名字按租户视界解析；查不到与「别人的技能」同回 404 116001。
	r.GET("/api/skills/:name", authn, s.getSkill)
	r.GET("/api/skills/:name/check", authn, s.getSkillCheck)
	r.PATCH("/api/skills/:name", authn, s.auth.RequireTenantRole("admin"), s.patchSkill)
	// 重扫（doc/52 §6.1）：同一个端点两条路——系统管理员走全量（系统根 + 所有租户根），
	// 租户 owner/admin 走本租户。系统管理员**不必**是某个租户的成员，所以这里不挂
	// RequireTenantRole（它会把运维账号挡在外面）；角色判定在 handler 里按身份分支。
	r.POST("/api/skills/rescan", authn, s.postSkillsRescan)
	// 来源预览（doc/52 §6.1 / §6.5 C2）：只解析不写盘，任何成员可用——
	// 它不产生任何持久状态，拦在读面只会让普通成员的「先看看要装什么」多一道门。
	r.POST("/api/skills/preview", authn, s.postSkillsPreview)
	// 安装 / 更新 / 删除（doc/52 §6.1 C1）：写面只给租户 owner/admin。
	// 系统技能只读——系统根由发布流程同步，租户装不上也删不掉（handler 回 116106）。
	r.POST("/api/skills/install", authn, s.auth.RequireTenantRole("admin"), s.postSkillsInstall)
	r.POST("/api/skills/:name/update", authn, s.auth.RequireTenantRole("admin"), s.postSkillUpdate)
	r.DELETE("/api/skills/:name", authn, s.auth.RequireTenantRole("admin"), s.postSkillDelete)
	// 工具写面（doc/52 §6.1、D36 F1）：工具根不进表，列表就是扫盘。
	// 所有成员可读；上传/删除只给 owner/admin（viewer 403 111203）。
	r.GET("/api/tools", authn, s.getTools)
	r.POST("/api/tools", authn, s.auth.RequireTenantRole("admin"), s.postTools)
	r.DELETE("/api/tools/:name", authn, s.auth.RequireTenantRole("admin"), s.deleteTool)
	r.POST("/api/tenants", authn, s.createTenant)
	r.POST("/api/workspaces", authn, s.postWorkspaces)
	r.GET("/api/workspaces", authn, s.listWorkspaces)
	// 项目目录里的文件清单（doc/48 B1）：agent 写出的文件落在项目目录，字节出口 GET /api/media
	// 今天就能读，缺的只有「列目录」这一半。
	r.GET("/api/workspaces/:id/files", authn, s.listWorkspaceFiles)
	r.PATCH("/api/workspaces/:id", authn, s.patchWorkspace)
	r.PATCH("/api/workspaces/:id/icon", authn, s.patchWorkspaceIcon)
	r.PATCH("/api/workspaces/:id/visibility", authn, s.patchWorkspaceVisibility)
	r.DELETE("/api/workspaces/:id", authn, s.deleteWorkspace)
	// 持久 Task 与编排（doc/70）：写面 member，读面 authn + store 层可见性 JOIN。
	// resume 在 agent_task_runner.go（要复用执行装配），runner 落地后注册。
	r.POST("/api/tasks", authn, s.auth.RequireTenantRole("member"), s.postAgentTask)
	r.POST("/api/orchestrations", authn, s.auth.RequireTenantRole("member"), s.postAgentOrchestration)
	r.GET("/api/tasks/:id", authn, s.getAgentTask)
	r.GET("/api/workspaces/:id/tasks", authn, s.listWorkspaceAgentTasks)
	r.GET("/api/orchestrations/:id", authn, s.getAgentOrchestration)
	// Task 提问与「需要我处理」聚合（doc/72 §4.5/§4.6）：读面只挂 authn，可见性在 store 层 JOIN。
	r.GET("/api/tasks/:id/questions", authn, s.listTaskQuestions)
	r.GET("/api/workspaces/:id/task-attention", authn, s.getTaskAttention)
	// 计划修订与继续（doc/72 §4.2–§4.4）：写面 member，读面 authn + 属主链。
	r.POST("/api/orchestrations/:id/revisions", authn, s.auth.RequireTenantRole("member"), s.postOrchestrationRevision)
	r.POST("/api/orchestrations/:id/continue", authn, s.auth.RequireTenantRole("member"), s.postOrchestrationContinue)
	r.GET("/api/orchestrations/:id/revisions", authn, s.getOrchestrationRevisions)
	r.POST("/api/tasks/:id/stop", authn, s.auth.RequireTenantRole("member"), s.stopAgentTask)
	r.POST("/api/orchestrations/:id/stop", authn, s.auth.RequireTenantRole("member"), s.stopAgentOrchestration)
	// 目标重规划与继任组（doc/75 §4）：写面 member，读面 authn + 属主链。
	r.POST("/api/orchestrations/:id/successors", traceIngress(), authn, s.auth.RequireTenantRole("member"), s.postOrchestrationSuccessor)
	r.GET("/api/orchestrations/:id/handoff", authn, s.getOrchestrationHandoff)
	// 路径账本（doc/82 §10.3）：只读投影，读面 authn + 属主链（跨租户/不可见 404 117002）。
	r.GET("/api/orchestrations/:id/journey", authn, s.getOrchestrationJourney)
	// 任务级恢复（doc/70 §10.1）：复用 ClaimResume / 账本重放 / Redis seed，装配口换执行者。
	r.POST("/api/tasks/:id/resume", traceIngress(), authn, s.resumeAgentTask)
	// 隔离结果产物与人工重新发布（doc/74 §4.4/§4.5）：产物读面 authn + 属主链，写面 member。
	r.GET("/api/tasks/:id/artifact", authn, s.getTaskArtifact)
	r.POST("/api/tasks/:id/retry-publication", traceIngress(), authn, s.auth.RequireTenantRole("member"), s.retryTaskPublication)
	// 协调通知的读面与人工重新处理（doc/73 §4.1/§4.2）：读面 authn + 属主链，写面 member。
	r.GET("/api/notifications/:id", authn, s.getAgentNotification)
	r.POST("/api/notifications/:id/retry", traceIngress(), authn, s.auth.RequireTenantRole("member"), s.retryAgentNotification)
	// 后台命令（doc/82 §6.3）：读面 authn + 属主链（不可见统一 404 117117）；
	// 停止是写面，挂 RequireTenantRole("member")（viewer 403 111203，中间件直接给）。
	r.GET("/api/workspaces/:id/jobs", authn, s.listWorkspaceJobs)
	r.GET("/api/jobs/:id", authn, s.getJob)
	r.GET("/api/jobs/:id/output", authn, s.getJobOutput)
	r.POST("/api/jobs/:id/stop", authn, s.auth.RequireTenantRole("member"), s.stopJob)
	r.GET("/api/tenants", authn, s.listTenants)
	r.GET("/api/me/invitations", authn, s.myInvitations)
	r.POST("/api/me/invitations/:id/accept", authn, s.acceptInvitation)
	r.POST("/api/me/invitations/:id/decline", authn, s.declineInvitation)
	// 模型配置面（doc/109 第一包 M4）：用户自己的三格。
	r.GET("/api/me/model-slots", authn, s.getMyModelSlots)
	r.GET("/api/me/model-slots/effective", authn, s.getMyEffectiveModelSlots)
	r.PUT("/api/me/model-slots/:slot", authn, s.putMyModelSlot)
	r.DELETE("/api/me/model-slots/:slot", authn, s.deleteMyModelSlot)
	// 模型供应商页（doc/111）：目录登录即可（只读无密钥）；配置是 admin。
	r.GET("/api/providers/catalog", authn, s.getProviderCatalog)
	r.GET("/api/invitations/:token", s.lookupInvitation)
	r.POST("/api/auth/register-by-invite", s.registerByInvite)
	ten := r.Group("/api/tenants/:id", authn, s.auth.PathTenantMatch())
	ten.GET("/members", s.auth.RequireTenantRole("viewer"), s.listMembers)
	ten.POST("/members", s.auth.RequireTenantRole("owner"), s.addMember)
	ten.PUT("/members/:user_id", s.auth.RequireTenantRole("owner"), s.updateMember)
	ten.DELETE("/members/:user_id", s.auth.RequireTenantRole("owner"), s.removeMember)
	// 管理员代配模型（doc/109 M4）：写进被代配那位**用户级**的表，updated_by 记管理员。
	ten.GET("/members/:user_id/model-slots/:slot", s.auth.RequireTenantRole("admin"), s.getMemberModelSlot)
	ten.PUT("/members/:user_id/model-slots/:slot", s.auth.RequireTenantRole("admin"), s.putMemberModelSlot)
	ten.DELETE("/members/:user_id/model-slots/:slot", s.auth.RequireTenantRole("admin"), s.deleteMemberModelSlot)
	ten.POST("/leave", s.auth.RequireTenantRole("viewer"), s.leaveTenant)
	ten.POST("/transfer-owner", s.auth.RequireTenantRole("owner"), s.transferOwner)
	ten.GET("/audit-log", s.auth.RequireTenantRole("admin"), s.tenantAudit)
	r.GET("/api/tenants/:id", authn, s.auth.PathTenantMatch(), s.auth.RequireTenantRole("viewer"), s.getTenant)
	r.PUT("/api/tenants/:id", authn, s.auth.PathTenantMatch(), s.auth.RequireTenantRole("owner"), s.putTenant)
	r.DELETE("/api/tenants/:id", authn, s.auth.PathTenantMatch(), s.auth.RequireTenantRole("owner"), s.deleteTenant)
	ten.GET("/agents", s.auth.RequireTenantRole("viewer"), s.listAgents)
	ten.POST("/agents", s.auth.RequireTenantRole("member"), s.createAgent)
	ten.POST("/agents/import", s.auth.RequireTenantRole("member"), s.importAgents)
	ten.PUT("/agents/:agent_id", s.auth.RequireTenantRole("member"), s.updateAgent)
	ten.DELETE("/agents/:agent_id", s.auth.RequireTenantRole("member"), s.deleteAgent)
	ten.GET("/usage", s.auth.RequireTenantRole("admin"), s.tenantUsage)
	ten.GET("/runtime-config", s.auth.RequireTenantRole("viewer"), s.getRuntimeConfig)
	ten.PUT("/runtime-config", s.auth.RequireTenantRole("admin"), s.putRuntimeConfig)
	// 租户供应商配置与网络工具（doc/111 M2/M5）：admin-only，密钥三态同槽位契约。
	ten.GET("/providers", s.auth.RequireTenantRole("admin"), s.listTenantProviders)
	ten.PUT("/providers/:providerId", s.auth.RequireTenantRole("admin"), s.putTenantProvider)
	ten.DELETE("/providers/:providerId", s.auth.RequireTenantRole("admin"), s.deleteTenantProvider)
	ten.GET("/web-tools", s.auth.RequireTenantRole("admin"), s.getWebTools)
	ten.PUT("/web-tools", s.auth.RequireTenantRole("admin"), s.putWebTools)
	// LLM 网关（doc/112）：连接配置、代配开 VK、keys 列表与用量对账，全 admin。
	ten.GET("/gateway", s.auth.RequireTenantRole("admin"), s.getGateway)
	ten.PUT("/gateway", s.auth.RequireTenantRole("admin"), s.putGateway)
	ten.POST("/members/:user_id/gateway-slot", s.auth.RequireTenantRole("admin"), s.postMemberGatewaySlot)
	ten.GET("/gateway/keys", s.auth.RequireTenantRole("admin"), s.listGatewayKeys)
	ten.PUT("/gateway/keys/:userId", s.auth.RequireTenantRole("admin"), s.putGatewayKey)
	ten.GET("/gateway/usage", s.auth.RequireTenantRole("admin"), s.getGatewayUsage)
	ten.GET("/model-resolve", s.auth.RequireTenantRole("viewer"), s.getModelResolve)
	ten.GET("/mcp-status", s.auth.RequireTenantRole("admin"), s.getMcpStatus)
	ten.POST("/invitations", s.auth.RequireTenantRole("owner"), s.createInvitation)
	ten.GET("/invitations", s.auth.RequireTenantRole("viewer"), s.listInvitations)
	ten.DELETE("/invitations/:inv_id", s.auth.RequireTenantRole("owner"), s.revokeInvitation)
	sysg := r.Group("/api/system/admin", authn, sys)
	sysg.GET("/tenants", s.listAdminTenants)
	sysg.GET("/users", s.listAdminUsers)
	sysg.POST("/users", s.createAdminUser)
	sysg.POST("/promote", s.promoteAdmin)
	sysg.POST("/revoke", s.revokeAdmin)
	sysg.GET("/audit-log", s.systemAudit)
	if s.dev {
		if !sqlite {
			r.DELETE("/api/dev/reset", s.devReset)
		}
		r.GET("/api/dev/runs/:runId/journal", s.devJournal)
		r.POST("/api/dev/memory", authn, s.postDevMemory)
		r.GET("/api/dev/memory-file", authn, s.getDevMemoryFile)
		r.GET("/api/dev/memory/items", authn, s.devMemoryItems)
		r.POST("/api/dev/memory/items/delete", authn, s.devMemoryItemsDelete)
		r.POST("/api/dev/workspace/file", authn, s.postDevFile)
		r.GET("/api/dev/workspace/file", authn, s.getDevFile)
		r.POST("/api/dev/workspace/bash", authn, s.postDevBash)
		r.POST("/api/dev/workspace/read", authn, s.postDevRead)
		r.POST("/api/dev/file-fingerprint", authn, s.devFileFingerprint)
		r.POST("/api/dev/file-lock-check", authn, s.devFileLockCheck)
		r.POST("/api/dev/pii-check", authn, s.devPiiCheck)
		r.POST("/api/dev/dialogue-retrieval/query", authn, s.devDialogueRetrievalQuery)
		r.GET("/api/dev/dialogue-retrieval/status", authn, s.devDialogueRetrievalStatus)
		r.GET("/api/dev/dialogue-retrieval/project", authn, s.devDialogueRetrievalProject)
		r.GET("/api/dev/dialogue-retrieval/chunks", authn, s.devDialogueRetrievalChunks)
		r.POST("/api/dev/question-check", authn, s.devQuestionCheck)
		r.POST("/api/dev/plan-gate-check", authn, s.devPlanGateCheck)
		r.POST("/api/dev/task-check", authn, s.devTaskCheck)
		r.POST("/api/dev/trace-check", authn, s.devTraceCheck)
		r.POST("/api/dev/clean-sweep", s.devCleanSweep)
	}
	// Flow 装配探针（活体验收用，doc/92 §5.1）：返回本会话下一场 run 实际会挂的
	// Flow 工具与指引，供 scripts/acceptance 机器断言。与上面 dev 块分开注册，
	// 验收实例拿到探针但不拿到 /api/dev/reset 等破坏性端点。
	if s.dev || (s.flowAcceptanceConfigured != nil && s.flowAcceptanceConfigured()) {
		r.GET("/api/dev/flow-mount", authn, s.devFlowMount)
	}
	return r
}

type postImage struct {
	MIME       string `json:"mime"`
	DataBase64 string `json:"dataBase64"`
	// Name 是用户上传时的原始文件名（A6，doc/32 §3 通信字段）——可省；服务端 sanitize 后
	// 进占位行 name= 列，盘名仍是内容寻址（sha16），名字只进对话不做盘名。
	Name string `json:"name,omitempty"`
}

type postRunsRequest struct {
	SessionID   SessionID   `json:"sessionId"`
	MessageID   string      `json:"messageId"`
	Text        string      `json:"text"`
	Images      []postImage `json:"images,omitempty"`
	AgentID     string      `json:"agentId,omitempty"`
	WorkspaceID string      `json:"workspaceId,omitempty"`
	// ExecutionMode 是用户显式选择的执行方式（施工包 §5.1）：缺省 agent；
	// 只认 agent|flow；runs.execution_mode 与 run 同事务写入，恢复从该列读。
	ExecutionMode string `json:"executionMode,omitempty"`
	// NetworkMode 是用户显式选择的联网策略（95-flow-net-hitl §4.1）：缺省 autonomous；
	// 只认 full|autonomous|ask_each。它是 run 级装配，start_flow 带进 flow_runs.net_policy。
	NetworkMode string `json:"networkMode,omitempty"`
}

// 字段序 = 19v6-01 §1 期望字节序：sessionId → runId → messageId。
type postRunsResponse struct {
	SessionID SessionID `json:"sessionId"`
	RunID     RunID     `json:"runId"`
	MessageID string    `json:"messageId"`
}

type sessionResponse struct {
	LiveRunID     RunID   `json:"liveRunId"`
	RunlogOffset  int     `json:"runlogOffset"`
	LastRunStatus string  `json:"lastRunStatus"` // doc/17 §4：最新一场 run 的终态，"" = 无 run；stopped 收口靠它
	LastRunID     RunID   `json:"lastRunId"`     // doc/30 A1：最新一场 run 的 id，"" = 无 run；崩溃后点开 /api/runs/{id}
	WorkspaceID   *string `json:"workspaceId"`   // doc/35 A4：挂着的项目；游离会话是 null
}

// 字段序 = doc/30 §8.4 契约字节序：runId → status → resumeCount。
type resumeResponse struct {
	RunID       RunID  `json:"runId"`
	Status      string `json:"status"`
	ResumeCount int    `json:"resumeCount"`
}

// 字段序 = doc/30 §5.1 契约字节序：runId → sessionId → status → resumeCount → resumable。
type runResponse struct {
	RunID       RunID     `json:"runId"`
	SessionID   SessionID `json:"sessionId"`
	Status      string    `json:"status"`
	ResumeCount int       `json:"resumeCount"`
	Resumable   bool      `json:"resumable"`
}

// 字段序 = 19v6-01 §2/§3 期望字节序。
type framesResponse struct {
	Frames     []Frame `json:"frames"`
	NextOffset int     `json:"nextOffset"`
	Status     string  `json:"status"`
}

type logResponse struct {
	Rows       []Row `json:"rows"`
	NextOffset int   `json:"nextOffset"`
}

// postRuns（19v6-01 §1）= 创建一场 run，语义上就是「投递一条用户消息并立刻开跑」。
//
// 请求体（四个字段，按情形发）：
//
//	{"sessionId":"s_01","messageId":"m_2","text":"...","images":[{"mime":"image/png","dataBase64":"..."}]}
//
//	sessionId  —— 可省。**不带 = 懒建会话**（服务端在投递事务内铸 s_<ULID>，客户端必须把
//	              返回的 sessionId 存下来，之后所有请求都带着它）；
//	            **带上 = 准入检查**：只认登记过的，未知一律 404，绝不隐式创建。
//	messageId  —— 客户端生成、投递前就有（绑本地气泡），不参与排序。超时重发就原样重投
//	              （同 messageId 同 text）；服务端**不按 messageId 去重**，幂等只在「闸」层面。
//	text       —— 消息正文。
//	images     —— 可省（doc/32 A1）。每项 {mime, dataBase64, name?}：name = 用户上传文件名
//	              （可省，A6 通信字段）；白名单与单文件 5MB / 单消息 4 张上限见 media.go。
//	              合法图落工作区目录 .media/（内容寻址，占位 path 带 workspaces/<wid>/），user 行 text = 正文 + 每图一行
//	              [media …] 占位（含 seq 全会话序号与 name）——对话里只有 path，没有字节。
//
// 响应（字段序即契约字节序：sessionId → runId → messageId）：
//
//	202 {"code":0,"message":"","data":{"sessionId":"s_01","runId":"r_01","messageId":"m_1"}}
//	400 {"code":111001,"message":"请求格式不对","data":null}   ← 请求体不是合法 JSON
//	400 {"code":111004,"message":"图片不符合要求","data":{"reason":…}}
//	                                       ← images 不合法（mime 白名单外 / base64 解不开 /
//	                                         超 5MB / 超 4 张），doc/32 A1；零痕迹可改后重投
//	404 {"code":112001,"message":"找不到这场会话","data":null}   ← 只可能出现在「带未知 sessionId」时
//	409 {"code":112101,"message":"这场会话正在跑，等它跑完再发","data":null}
//	                                       ← 该会话已有活 run；**什么都没写**，客户端本地排队、本轮收口后补投
//	413 {"code":113003,"message":"这条消息太长，裁剪后再发","data":{"limit":M,"tokens":N}}
//	                                     ← 单条消息超准入线（仅 compact 开启时；limit = compactLimitFor(window)，
//	                                       线 = limit/3）；抢闸前拒收，零痕迹，客户端裁剪后可原样重投
//	500 {"code":111901,"message":"服务暂时不可用，请再试一次","data":null}
//
// 服务端在**一笔原子写**里做完（D1 落库后 = 一笔 PG 事务持有跨 Redis 写，planning §8.4）：
// 抢闸（INSERT runs，部分唯一索引冲突即 409）+ runlog 追加 role:user 记录（占一个
// runlogOffset）+ 建 runlive:{runId} 并压 start 帧（eventOffset=1）+ 建 runepoch。
// 要么整笔成功（消息开跑），要么整笔回滚（409/500 同形「什么都没写」）；**没有「入队待调度」这种中间态**。
// POST 本身不返回任何生成内容——客户端拿 runId 去 §2 轮询观测。拿到 runId 就能直接拉
// frames，不必先查 session；§4 那个状态查询是给 reconnect / 新 tab 用的入口。
func (s *Server) postRuns(c *gin.Context) {
	ctx := c.Request.Context()
	p, ok := PrincipalFrom(c)
	if !ok {
		WriteEnvelope(c, http.StatusUnauthorized, codeMissingToken, "请先登录", nil)
		return
	}
	var req postRunsRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		WriteEnvelope(c, http.StatusBadRequest, codeBadJSON, "请求格式不对", nil)
		return
	}
	// executionMode 校验在会话准入之前（施工包 §5.1）：非法值 400 111002，零痕迹。
	executionMode, modeOK := ValidExecutionMode(strings.TrimSpace(req.ExecutionMode))
	if !modeOK {
		WriteEnvelope(c, http.StatusBadRequest, codeBadInput, "执行方式只支持 agent 或 flow", nil)
		return
	}
	// networkMode 校验同样在抢闸之前（95-flow-net-hitl §4.1）：非法值 400 111006，零痕迹。
	networkMode, netOK := ValidNetworkMode(strings.TrimSpace(req.NetworkMode))
	if !netOK {
		WriteEnvelope(c, http.StatusBadRequest, codeBadNetworkMode, "联网方式只支持 联网前确认、自主模式 或 完全访问", nil)
		return
	}
	// Flow 创建前必须通过当前平台沙箱与角色管理员预检；失败不留下永远 queued 的行。
	if executionMode == RunModeFlow {
		if s.flowEnsureRuntime == nil {
			// 与 flow.WriteFlowErr 的 errFlowRuntimeUnavailable 分支同字节。
			WriteEnvelope(c, http.StatusServiceUnavailable, 120105, "Flow 运行环境不可用", nil)
			return
		}
		if err := s.flowEnsureRuntime(); err != nil {
			s.flowWriteErr(c, err)
			return
		}
	}
	sessionID := req.SessionID
	// 项目预检在会话准入之前：请求里的 workspaceId 看不见则 114001，不铸会话、不建 run。
	// 已有会话即使带了合法的 workspaceId，AcquireRun 也不改 workspace_id。
	// 已经挂上的项目被收回时，AcquireRun 按会话行上的列再看一次，这一发也不建 run。
	workspaceID := strings.TrimSpace(req.WorkspaceID)
	if workspaceID == "" {
		// 形态收窄（2026-10-22，doc/42）：**不再有「游离会话」**——每场会话都挂一个项目，
		// 没指定就用该成员的默认项目（没有就当场建，doc/35 §0 第 6 条）。
		// 为什么必须挂：产出文件落项目目录、会话目录只放会话自己的档案（子代理 wire / .media）
		// → 删会话不再留孤儿文件（原来的孤儿是「产出留在会话目录里」造成的）。
		ws, werr := s.store.EnsureDefaultWorkspace(ctx, p.TenantID, p.UserID)
		if werr != nil {
			InternalError(c, werr)
			return
		}
		workspaceID = ws.ID
	}
	if _, err := s.store.VisibleWorkspace(ctx, workspaceID, p.TenantID, p.UserID); err != nil {
		if errors.Is(err, ErrWorkspaceNotFound) {
			WriteEnvelope(c, http.StatusNotFound, codeWorkspaceMissing, "找不到这个项目", nil)
			return
		}
		InternalError(c, err)
		return
	}
	// 归属预检在 AdmitText / 落盘之前：别人用超长 text 或坏图不能靠 413/400 探到会话是否存在。
	var bound Session
	if sessionID != "" {
		var kind accessKind
		var err error
		bound, kind, err = s.store.SessionAccess(ctx, sessionID, p)
		if err != nil {
			if errors.Is(err, ErrSessionNotFound) {
				WriteEnvelope(c, http.StatusNotFound, codeSessionMissing, "找不到这场会话", nil)
				return
			}
			InternalError(c, err)
			return
		}
		if kind != accessOwner {
			WriteEnvelope(c, http.StatusForbidden, codeNotOwner, "只有本人能修改", nil)
			return
		}
		// 存量游离会话归位（2026-10-22，doc/42）：改造前建的会话 workspace_id 为空 →
		// 它的产出仍落会话目录（删会话会留孤儿文件）。本场 run 把它挂到默认项目，之后
		// 产出就落项目目录了（会话目录只剩会话自己的档案）。
		if bound.WorkspaceID == nil || *bound.WorkspaceID == "" {
			if err := s.store.SetSessionWorkspace(ctx, sessionID, p, workspaceID); err != nil {
				log.Printf("attach default workspace %s: %v", sessionID, err)
			}
		}
	}
	// 本场要用的助手：请求里的 agentId 优先；没带就沿用会话上已经记下的。
	// 看不见的助手在抢闸前 404，不建 run。角色门槛只卡「这次新指定」，
	// 沿用旧绑定的后续消息不再重判 member。
	agentID := req.AgentID
	if agentID == "" {
		agentID = bound.AgentID
	}
	if req.AgentID != "" && roleRank(p.Role) < roleRank("member") {
		WriteEnvelope(c, http.StatusForbidden, codeForbidden, "没有权限做这件事", nil)
		return
	}
	// 装配按执行方式分流（施工包 §2.3）：flow 规划 run 用专用 Instruction 与
	// 只有 start_flow 的工具面；agent 沿用既有装配。
	var prof *RunProfile
	var aerr *assembleError
	if executionMode == RunModeFlow {
		prof, aerr = s.flowAssemblePlanningRun(ctx, p, agentID)
	} else {
		prof, aerr = s.assembleRun(ctx, p, agentID, SessionID(sessionID))
	}
	if aerr != nil {
		WriteEnvelope(c, aerr.Status, aerr.Code, aerr.Message, nil)
		return
	}
	handed := false
	defer func() {
		if !handed {
			prof.Close()
		}
	}()
	if s.overQuota(c, p) {
		return
	}
	// 会话 id 在落盘前定下来。占位 path 带 workspaces/<wid>/，GET /api/media 读同一条。
	// 已有会话不看这次请求里的 workspaceId：列为空就进默认工作区。新会话才用请求里的项目。
	// 这时还没抢闸。后面 400/413/409 可能在工作区目录里留下内容寻址文件，落库面仍是空的。
	sessionExists := sessionID != ""
	if sessionID == "" {
		var err error
		if sessionID, err = newSessionID(); err != nil {
			InternalError(c, err)
			return
		}
	}
	// doc/76 §6.3：存量未迁移项目在任何新 run 之前就拒绝，不等到 worker 里才报 workspace 错。
	checkWid := workspaceID
	if sessionExists {
		var err error
		if checkWid, err = s.store.SessionWorkspaceID(ctx, sessionID); err != nil {
			InternalError(c, err)
			return
		}
	}
	if s.rejectUnmigratedWorkspace(c, p, checkWid) {
		return
	}
	// 入口媒体（doc/32 A1）：先校验+落盘（400 同形 bad_media 带原因），再准入（A2 把 base64
	// 体折进 413 预算）——落盘在闸前，因为占位要进 user 行 text，而 user 行在 AcquireRun
	// 的原子写里定稿。409/500 时工作区目录里的 .media/ 可能多出文件：内容寻址幂等、无对话痕迹，
	// 「什么都没写」语义只对落库面承诺。
	// seq 起点（doc/32 A6）：数会话既有占位数 +1——user 行是唯一携带 seq 的行，同会话同时
	// 只有一个 run 在写（409 忙闸），计数无并发竞争；闸在 PG 不在进程，多副本下照成立。
	// 懒建会话（不带 sessionId）= 新会话，从 1 起。
	placeholders := ""
	if len(req.Images) > 0 {
		seqStart := 1
		if sessionID != "" {
			n, err := s.store.CountMediaPlaceholders(ctx, sessionID)
			if err != nil {
				InternalError(c, err)
				return
			}
			seqStart = n + 1
		}
		mediaDir, prefix, err := s.imageRoot(ctx, p, sessionID, workspaceID, sessionExists)
		if errors.Is(err, ErrWorkspaceNotFound) {
			WriteEnvelope(c, http.StatusNotFound, codeWorkspaceMissing, "找不到这个项目", nil)
			return
		}
		if errors.Is(err, errProjectLayoutUnmigrated) {
			writeLayoutUnmigrated(c)
			return
		}
		if err != nil {
			InternalError(c, err)
			return
		}
		_, _, _, maxBytes, qerr := s.store.TenantQuota(ctx, p.TenantID)
		if qerr != nil {
			InternalError(c, qerr)
			return
		}
		var quota func(int) (func(), error)
		if maxBytes > 0 {
			quota = func(n int) (func(), error) {
				return s.store.ReserveStorage(ctx, p.TenantID, int64(n), maxBytes, func() int64 {
					return directoryBytes(TenantStorageRoot(s.mediaRoot, p.TenantID))
				})
			}
		}
		ph, err := ingestImagesAt(mediaDir, req.Images, seqStart, prefix, quota)
		if errors.Is(err, errStorageQuota) {
			WriteEnvelope(c, http.StatusTooManyRequests, codeQuota, "这个工作区的额度用完了", nil)
			return
		}
		if err != nil {
			WriteEnvelope(c, http.StatusBadRequest, codeBadMedia, "图片不符合要求", gin.H{"reason": err.Error()})
			return
		}
		placeholders = ph
	}
	// 准入（C5-A1，tail 支）：单条消息超 limit/3 → 抢闸前拒收——不烧闸、不落 mh 行、零痕迹，
	// 客户端可裁剪重发（messageId 复用无妨：幂等只在闸层面，这里根本没到闸）。
	// 只数正文（doc/32 A2 翻案 2026-10-18）：图的门槛是 ingestImages 的硬上限（上面已过），
	// base64 不进 cl100k——文本管道下模型窗口里只有占位行，数字节既拒错人又跑不动。
	if limit, tokens, ok := s.worker.AdmitText(req.Text); !ok {
		// limit 与 tokens 进 data（客户端据此裁剪重发），message 只放人话（doc/40 §3 规则 3）。
		WriteEnvelope(c, http.StatusRequestEntityTooLarge, codeMessageTooLarge, "这条消息太长，裁剪后再发",
			gin.H{"limit": limit, "tokens": tokens})
		return
	}
	runID, err := NewRunID()
	if err != nil {
		InternalError(c, err)
		return
	}
	// user 行 text = 正文 + 每图一行占位（doc/32 纪律：对话里只有 path，没有字节）。
	userText := req.Text
	if placeholders != "" {
		userText = strings.TrimSpace(userText + "\n" + placeholders)
	}
	user := Row{RunID: runID, Role: "user", MessageID: req.MessageID, Text: userText}
	acquired, err := s.store.AcquireRun(ctx, sessionID, runID, user, p, workspaceID, executionMode)
	if errors.Is(err, ErrSessionNotFound) {
		WriteEnvelope(c, http.StatusNotFound, codeSessionMissing, "找不到这场会话", nil)
		return
	}
	if errors.Is(err, ErrSessionForbidden) {
		WriteEnvelope(c, http.StatusForbidden, codeNotOwner, "只有本人能修改", nil)
		return
	}
	if errors.Is(err, ErrWorkspaceNotFound) {
		WriteEnvelope(c, http.StatusNotFound, codeWorkspaceMissing, "找不到这个项目", nil)
		return
	}
	// 租户并发闸满了（doc/43）：同一租户同时在跑的场数到上限 → 429。
	// 字节与「日 token 配额用完」相同（同一个码、同一句文案）——把两者分开是
	// doc/42 §4.3 第 2 条的事，不同批做。
	if errors.Is(err, errTenantFull) {
		WriteEnvelope(c, http.StatusTooManyRequests, codeQuota, "这个工作区的额度用完了", nil)
		return
	}
	// doc/74 §9.1：项目正在发布隔离结果的短窗口内，同项目新 run 稍后再试。
	if errors.Is(err, errWorkspacePublishing) {
		WriteEnvelope(c, http.StatusConflict, codeWorkspacePublishing, "项目正在发布结果，请稍后再试", nil)
		return
	}
	// errProjectBusy（项目忙 409）已随项目闸退役（doc/42，2026-10-22）——同项目并发不再被拒。
	if err != nil {
		InternalError(c, err)
		return
	}
	if !acquired {
		WriteEnvelope(c, http.StatusConflict, codeSessionRunning, "这场会话正在跑，等它跑完再发", nil)
		return
	}
	// 抢闸成功才开 worker：POST 返回 202 时 run 已在生成，frames/log 立刻可拉（19v6-01 §1）。
	// Background 而非请求 ctx：run 的生命周期不属于这个请求，响应写完它还在跑。
	// POST 路径 = 出生执行者，令牌固定 1（doc/30 §7）；续跑路径（A4a）传 claim 返回值。
	if req.AgentID != "" {
		_ = s.store.db.WithContext(ctx).Exec(`UPDATE sessions SET agent_id = ? WHERE id = ?`, req.AgentID, sessionID).Error
	}
	bg := withRunProfile(withPrincipal(launchContext(c.Request.Context()), p), prof)
	// 联网策略是用户本次发送时点的选择（95-flow-net-hitl §4.1）：装配之后补在 profile 上，
	// start_flow 经 ctx 读它写进 flow_runs.net_policy。
	prof.NetworkMode = networkMode
	// Flow 规划 run 的身份盒：worker 的 MCP / 委派 handler 据它跳过装载，
	// 保证工具面确实只有 start_flow（施工包 §5.2）。
	if executionMode == RunModeFlow {
		bg = WithFlowPlanningBox(bg, &FlowPlanningRunBox{})
	}
	go s.worker.Run(bg, sessionID, runID, 1)
	handed = true
	WriteEnvelope(c, http.StatusAccepted, codeOK, "", postRunsResponse{SessionID: sessionID, RunID: runID, MessageID: req.MessageID})
}

// imageRoot 决定这批入口图在项目容器里写到哪，并给出占位 path 的前缀 workspaces/<wid>/。
// 物理落点是项目运行资源区的 runtime/media（doc/76 §6.1），占位里仍是 .media/，逐字不变。
// 已有会话只看会话行上的项目；新会话看这次请求的 workspaceId。两边都空就用默认工作区，没有这行就建。
// 解析出来的项目当前用户看不见时，返回 ErrWorkspaceNotFound，调用方回 114001，字节不落盘。
// 存量未迁移项目返回 errProjectLayoutUnmigrated（409 117116），也不落盘。
func (s *Server) imageRoot(ctx context.Context, p principal, sessionID SessionID, requestWorkspaceID string, sessionExists bool) (string, string, error) {
	wid := ""
	if sessionExists {
		var err error
		wid, err = s.store.SessionWorkspaceID(ctx, sessionID)
		if err != nil {
			return "", "", err
		}
	} else {
		wid = requestWorkspaceID
	}
	if wid == "" {
		ws, err := s.store.EnsureDefaultWorkspace(ctx, p.TenantID, p.UserID)
		if err != nil {
			return "", "", err
		}
		wid = ws.ID
	} else if _, err := s.store.VisibleWorkspace(ctx, wid, p.TenantID, p.UserID); err != nil {
		return "", "", err
	}
	_, runtimeDir, err := EnsureProjectLayout(s.mediaRoot, p.TenantID, wid)
	if err != nil {
		return "", "", err
	}
	return filepath.Join(runtimeDir, projectMediaDirName), "workspaces/" + wid + "/", nil
}

// writeLayoutUnmigrated 是旧目录布局的统一拒绝（doc/76 §6.3）：项目所有读写入口在显式迁移
// 之前都回这一句，不提供任何「看起来能读」的旁路。
func writeLayoutUnmigrated(c *gin.Context) {
	WriteEnvelope(c, http.StatusConflict, codeLayoutUnmigrated, "这个项目还需要迁移目录后才能使用", nil)
}

// rejectUnmigratedWorkspace 在写入口前挡存量布局；返回 true = 已写出响应。
// 空 wid / 未配置作业根 = 没有项目容器，不拦（纯会话与单测）。
func (s *Server) rejectUnmigratedWorkspace(c *gin.Context, p principal, wid string) bool {
	if wid == "" || s.mediaRoot == "" {
		return false
	}
	needs, err := projectLayoutNeedsMigration(s.mediaRoot, p.TenantID, wid)
	if err != nil {
		InternalError(c, err)
		return true
	}
	if needs {
		writeLayoutUnmigrated(c)
		return true
	}
	return false
}

// runView 是 run 端点的归属结果。written=true 表示 401/500 已经写出，调用方直接 return。
type runView struct {
	P       principal
	SID     SessionID
	Kind    accessKind
	Found   bool
	written bool
}

func (s *Server) viewRun(c *gin.Context, runID RunID) runView {
	p, ok := PrincipalFrom(c)
	if !ok {
		WriteEnvelope(c, http.StatusUnauthorized, codeMissingToken, "请先登录", nil)
		return runView{written: true}
	}
	sid, found, err := s.store.RunSession(c.Request.Context(), runID)
	if err != nil {
		InternalError(c, err)
		return runView{written: true}
	}
	if !found {
		return runView{P: p}
	}
	_, kind, err := s.store.SessionAccess(c.Request.Context(), sid, p)
	if errors.Is(err, ErrSessionNotFound) {
		return runView{P: p, SID: sid}
	}
	if err != nil {
		InternalError(c, err)
		return runView{written: true}
	}
	return runView{P: p, SID: sid, Kind: kind, Found: true}
}

func denyRunWrite(c *gin.Context, v runView) bool {
	if v.written {
		return true
	}
	if !v.Found || v.Kind == accessNone {
		WriteEnvelope(c, http.StatusNotFound, codeRunMissing, "找不到这次运行", nil)
		return true
	}
	if v.Kind != accessOwner {
		WriteEnvelope(c, http.StatusForbidden, codeNotOwner, "只有本人能修改", nil)
		return true
	}
	return false
}

func denyRunRead(c *gin.Context, v runView) bool {
	if v.written {
		return true
	}
	if !v.Found || v.Kind == accessNone {
		WriteEnvelope(c, http.StatusNotFound, codeRunMissing, "找不到这次运行", nil)
		return true
	}
	return false
}

// stopRun（doc/17 §4 手动停止）：POST /api/runs/{runId}/stop。
//
//	200 {"code":0,"message":"","data":{"status":"stopped"}}
//	404 {"code":112002,"message":"找不到这次运行","data":null}
//	500 {"code":111901,"message":"服务暂时不可用，请再试一次","data":null}
//
// 竞态裁决在条件 UPDATE（Store.StopRun）：1 行 = 停止赢过正常收尾，翻 stopped；0 行 = 已是
// 终态，读回现值原样返回；行不存在 = 404。赢了之后查 worker 的取消注册表：本进程在跑这场
// run 就立刻 cancel（秒级断流）；打到别的副本时由跑着那侧的 watchdog 在下一个续约 tick
// （dev 10s）看见续约 CAS 0 再 cancel——本端点不为此另做通知。terminal 帧由 worker 收尾侧压
// （EndRun stopped 分支），这里不压帧、不动 Redis。
func (s *Server) stopRun(c *gin.Context) {
	runID := RunID(c.Param("runId"))
	if denyRunWrite(c, s.viewRun(c, runID)) {
		return
	}
	status, found, err := s.store.StopRun(c.Request.Context(), runID)
	if err != nil {
		InternalError(c, err)
		return
	}
	if !found {
		WriteEnvelope(c, http.StatusNotFound, codeRunMissing, "找不到这次运行", nil)
		return
	}
	if status == "stopped" {
		// 用户停止永远最大：不看 epoch（doc/30 §7），注册表里是谁就 cancel 谁。
		if c, hit := s.worker.runCancels.Load(runID); hit {
			c.(*runCancel).cancel()
		}
	}
	WriteEnvelope(c, http.StatusOK, codeOK, "", gin.H{"status": status})
}

// resumeRun（doc/30 §8）= 崩溃后接管一场 run：POST /api/runs/{runId}/resume，无请求体。
//
//	202 {"code":0,"message":"","data":{"runId":"r_01","status":"running","resumeCount":1}}
//	404 {"code":112002,"message":"找不到这次运行","data":null}
//	409 {"code":112102,"message":"这场 run 已经定稿，没有可续的","data":null}   ← not_resumable
//	409 {"code":112103,"message":"这场 run 还活着，别抢","data":null}           ← run_alive
//	409 {"code":112104,"message":"续跑次数用完了，重新发一轮","data":null}       ← resume_exhausted
//	500 {"code":111901,"message":"服务暂时不可用，请再试一次","data":null}
//
// 顺序即正确性：claim（PG CAS，epoch+1，提交后才算接管）→ 重放账本 →
// 种 Redis 现场（令牌换代、runlive 重置为一条 resume 帧）→ 开 worker。
// claim 之后任何一步失败都 AbandonClaim 把租约改成过期：epoch 不回退（次数照样消耗），
// 但下一发立刻可接——不把会话卡在一个半接管状态里。
// 已删会话先经过 viewRun → SessionAccess。deleted_at 非空时 SessionAccess 回未找到，
// denyRunWrite 写成 404 run_not_found，ClaimResume 不会执行。
func (s *Server) resumeRun(c *gin.Context) {
	ctx := c.Request.Context()
	runID := RunID(c.Param("runId"))
	if denyRunWrite(c, s.viewRun(c, runID)) {
		return
	}
	// 协调 run 的身份必须在 ClaimResume 之前定下来（doc/73 §6.4）：通知当前 claim 指向这场
	// run 且仍 claimed 才是合法恢复；只是历史 attempt（通知已被人工新尝试接手）按既有 112102
	// 拒绝，不执行认领——旧交付不得借恢复复活。
	var coord *coordinationClaim
	if cc, cerr := s.store.CoordinationClaimForRun(ctx, runID); cerr != nil {
		InternalError(c, cerr)
		return
	} else if cc != nil {
		coord = cc
	} else if stale, serr := s.store.IsStaleCoordinationAttempt(ctx, runID); serr != nil {
		InternalError(c, serr)
		return
	} else if stale {
		WriteEnvelope(c, http.StatusConflict, codeNotResumable, "这场 run 已经定稿，没有可续的", nil)
		return
	}
	claim, err := s.store.ClaimResume(ctx, runID, s.resumeMax)
	switch {
	case errors.Is(err, errRunNotFound):
		WriteEnvelope(c, http.StatusNotFound, codeRunMissing, "找不到这次运行", nil)
		return
	case errors.Is(err, errNotResumable):
		WriteEnvelope(c, http.StatusConflict, codeNotResumable, "这场 run 已经定稿，没有可续的", nil)
		return
	case errors.Is(err, errRunAlive):
		// 租约仍有效 = 原执行者可能只是慢了一拍，抢会造出双执行者（doc/30 §8.2）。
		WriteEnvelope(c, http.StatusConflict, codeRunAlive, "这场 run 还活着，别抢", nil)
		return
	case errors.Is(err, errResumeExhausted):
		WriteEnvelope(c, http.StatusConflict, codeResumeExhausted, "续跑次数用完了，重新发一轮", nil)
		return
	case err != nil:
		InternalError(c, err)
		return
	}
	// Flow 规划 run 的回执补写（施工包 §5.2a）：ClaimResume 成功后、replayJournal 之前，
	// 按原 toolCallId 补 start_flow 的创建事实。失败按现有恢复补偿 AbandonClaim，不启动模型。
	if mode, merr := s.store.RunExecutionMode(ctx, runID); merr == nil && mode == RunModeFlow {
		if _, rerr := s.flowRepairReceipts(ctx, runID, claim.Epoch); rerr != nil {
			_ = s.store.AbandonClaim(context.WithoutCancel(ctx), runID, claim.Epoch)
			InternalError(c, rerr)
			return
		}
		// 补写后重新读取完整 journal 再 replayJournal（§5.2a 第 4 条）。
		var jerr error
		claim.Rows, jerr = s.store.JournalRows(ctx, runID)
		if jerr != nil {
			_ = s.store.AbandonClaim(context.WithoutCancel(ctx), runID, claim.Epoch)
			InternalError(c, jerr)
			return
		}
	}
	// 第三分支的现场：挂起中的问/方案行（doc/47 §3.3）。读失败同样放弃认领——
	// 拿不到行就无法判断「在等什么」，宁可让下一发立刻可接。
	questions, err := s.store.ListQuestions(ctx, runID, "")
	if err != nil {
		_ = s.store.AbandonClaim(context.WithoutCancel(ctx), runID, claim.Epoch)
		InternalError(c, err)
		return
	}
	replay, err := replayJournal(runID, claim.Rows, questions)
	if err != nil {
		_ = s.store.AbandonClaim(context.WithoutCancel(ctx), runID, claim.Epoch)
		InternalError(c, err)
		return
	}
	// 种子帧（doc/30 §8.3）：客户端原本轮询的 eventOffset 游标全部作废——runlive 被重置，
	// 第一条就是这条 resume 帧，正文 = 账本里已产出的 root assistant 拼接。
	// 续跑再追加 delta 后，定稿读 turn（账本重放 + 新枪），文本天然连续。
	frameJSON, err := json.Marshal(Frame{Kind: "resume", Text: replay.Seed})
	if err != nil {
		_ = s.store.AbandonClaim(context.WithoutCancel(ctx), runID, claim.Epoch)
		InternalError(c, err)
		return
	}
	if err := s.store.seedResume(ctx, runID, claim.Epoch, string(frameJSON)); err != nil {
		_ = s.store.AbandonClaim(context.WithoutCancel(ctx), runID, claim.Epoch)
		InternalError(c, err)
		return
	}
	// 协调 run 以来源会话的 mAgent 身份醒来（doc/73 §6.4）：附通知身份盒，并按 kind 重新裁剪
	// 工具面——崩溃恢复不得因为「走的是普通 resume」而拿回全权限池。装配失败同样 AbandonClaim。
	if coord != nil {
		p, ok := PrincipalFrom(c)
		if !ok {
			_ = s.store.AbandonClaim(context.WithoutCancel(ctx), runID, claim.Epoch)
			WriteEnvelope(c, http.StatusUnauthorized, codeMissingToken, "请先登录", nil)
			return
		}
		if s.worker == nil || s.worker.models == nil {
			_ = s.store.AbandonClaim(context.WithoutCancel(ctx), runID, claim.Epoch)
			InternalError(c, errors.New("tenant models not configured"))
			return
		}
		prof, aerr := s.assembleRun(ctx, p, coord.AgentID, claim.SessionID)
		if aerr != nil {
			_ = s.store.AbandonClaim(context.WithoutCancel(ctx), runID, claim.Epoch)
			WriteEnvelope(c, aerr.Status, aerr.Code, aerr.Message, nil)
			return
		}
		bg := launchContext(c.Request.Context())
		bg = withPrincipal(bg, p)
		bg = withCoordinationBox(bg, &coordinationBox{
			OrchestrationID: coord.OrchestrationID, NotificationID: coord.NotificationID,
			Kind: coord.Kind, Attempt: coord.Attempt,
		})
		prof.Tools = coordinationTools(bg, coord.Kind, prof.Tools)
		go s.worker.RunResume(withRunProfile(bg, prof), claim.SessionID, runID, claim.Epoch, replay)
		WriteEnvelope(c, http.StatusAccepted, codeOK, "", resumeResponse{RunID: runID, Status: "running", ResumeCount: int(claim.Epoch - 1)})
		return
	}
	// Task 执行 run 也要以执行者身份醒来（doc/70 §10.1）：普通装配会给它管理员的池子——
	// 旧 worker 不得借普通续跑拿回 delegate_task 等执行者没有的面。执行 session 与 Task 行
	// 同事务出生，按 session 反查即得；查到就换执行者装配，不走下面的普通分支。
	if t, found, terr := s.store.agentTaskByExecutionSession(ctx, claim.SessionID); terr != nil {
		_ = s.store.AbandonClaim(context.WithoutCancel(ctx), runID, claim.Epoch)
		InternalError(c, terr)
		return
	} else if found {
		p, _ := PrincipalFrom(c)
		prof, aerr := s.assembleAgentTaskRun(ctx, p, t.ID)
		if aerr != nil {
			_ = s.store.AbandonClaim(context.WithoutCancel(ctx), runID, claim.Epoch)
			WriteEnvelope(c, aerr.Status, aerr.Code, aerr.Message, nil)
			return
		}
		bg := withAgentTaskRunBox(launchContext(c.Request.Context()),
			&agentTaskRunBox{TaskID: t.ID, OrchestrationID: t.OrchestrationID,
				InputTimeout: s.taskInputTimeout})
		bg = withPrincipal(bg, p)
		go s.worker.RunResume(withRunProfile(bg, prof), claim.SessionID, runID, claim.Epoch, replay)
		WriteEnvelope(c, http.StatusAccepted, codeOK, "", resumeResponse{RunID: runID, Status: "running", ResumeCount: int(claim.Epoch - 1)})
		return
	}
	// 与 POST 同一条纪律：run 的生命周期不属于这个请求。
	// 续跑也要重新装配租户模型。装配失败就放弃这次认领，不拿进程里的平台密钥接着跑。
	// execution_mode=flow 的规划 run 走专用装配分支（施工包 §5.2：首次与 RunResume 同一
	// 分支，不得回默认主 Agent 装配），恢复程序也不自动再建 Flow。
	bg := launchContext(c.Request.Context())
	if p, ok := PrincipalFrom(c); ok {
		bg = withPrincipal(bg, p)
		if s.worker != nil && s.worker.models != nil {
			executionMode, merr := s.store.RunExecutionMode(ctx, runID)
			if merr != nil {
				_ = s.store.AbandonClaim(context.WithoutCancel(ctx), runID, claim.Epoch)
				InternalError(c, merr)
				return
			}
			if executionMode == RunModeFlow {
				prof, aerr := s.flowAssemblePlanningRun(ctx, p, "")
				if aerr != nil {
					_ = s.store.AbandonClaim(context.WithoutCancel(ctx), runID, claim.Epoch)
					WriteEnvelope(c, aerr.Status, aerr.Code, aerr.Message, nil)
					return
				}
				bg = withRunProfile(bg, prof)
				bg = WithFlowPlanningBox(bg, &FlowPlanningRunBox{})
				go s.worker.RunResume(bg, claim.SessionID, runID, claim.Epoch, replay)
				WriteEnvelope(c, http.StatusAccepted, codeOK, "", resumeResponse{RunID: runID, Status: "running", ResumeCount: int(claim.Epoch - 1)})
				return
			}
			agentID := ""
			if sess, _, serr := s.store.SessionAccess(ctx, claim.SessionID, p); serr == nil {
				agentID = sess.AgentID
			}
			prof, aerr := s.assembleRun(ctx, p, agentID, claim.SessionID)
			if aerr != nil {
				_ = s.store.AbandonClaim(context.WithoutCancel(ctx), runID, claim.Epoch)
				WriteEnvelope(c, aerr.Status, aerr.Code, aerr.Message, nil)
				return
			}
			bg = withRunProfile(bg, prof)
		}
	}
	go s.worker.RunResume(bg, claim.SessionID, runID, claim.Epoch, replay)
	WriteEnvelope(c, http.StatusAccepted, codeOK, "", resumeResponse{RunID: runID, Status: "running", ResumeCount: int(claim.Epoch - 1)})
}

// getSession（19v6-01 §4）= 会话状态查询，reconcile 的**第一步**（refresh / 新 tab 都从它进）。
//
//	GET /api/sessions/s_01
//	200 {"code":0,"message":"","data":{"liveRunId":"r_1","runlogOffset":1,…}}
//	                              ← 有 run 正在跑；runlog 已有 1 条（刚投递的 user 消息）
//	200 {"code":0,"message":"","data":{"liveRunId":"","runlogOffset":2,…}}
//	                              ← run 已结束；助手全文已进 runlog
//	404 {"code":112001,"message":"找不到这场会话","data":null}
//
// 两个字段各回答一个问题，客户端据此决定后面拉哪个端点：
//   - `liveRunId`：该会话当前的活 run（读闸），`""` = 会话闲着。**非空才需要去拉 §2 的 frames**；
//     它从非空变 `""`、或换成了另一个 runId，本身就是「该收口了」的触发信号之一。
//   - `runlogOffset`：`runlog:{sessionId}` 的**高水位**（LLEN）。两个用处——判断有没有新定稿
//     要补（本地对齐游标 < 高水位 就还得拉），以及给 §3 算初始窗口游标 `max(0, H - 窗口)`。
//
// 它**不返回任何生成内容**，也不参与投递：发消息后可以直接拿 runId 去轮询 frames，不必先过这里。
// 三个要素（登记 / 闸 / 高水位）由单条 SQL 子查询取一致快照（原 MULTI 的等价物）——
// 「读到活 run 却配了旧高水位」在这条语句里不可能出现。闸的判活即租约谓词
// `status='running' AND lease_until > now()`：租约已过的死行**读侧即回收**，不等清扫。
func (s *Server) getSession(c *gin.Context) {
	p, ok := PrincipalFrom(c)
	if !ok {
		WriteEnvelope(c, http.StatusUnauthorized, codeMissingToken, "请先登录", nil)
		return
	}
	sess, _, err := s.store.SessionAccess(c.Request.Context(), SessionID(c.Param("id")), p)
	if err != nil {
		if errors.Is(err, ErrSessionNotFound) {
			WriteEnvelope(c, http.StatusNotFound, codeSessionMissing, "找不到这场会话", nil)
			return
		}
		InternalError(c, err)
		return
	}
	liveRunID, runlogOffset, lastStatus, lastRunID, exists, err := s.store.SessionStatus(c.Request.Context(), SessionID(c.Param("id")), p)
	if err != nil {
		InternalError(c, err)
		return
	}
	if !exists {
		WriteEnvelope(c, http.StatusNotFound, codeSessionMissing, "找不到这场会话", nil)
		return
	}
	WriteEnvelope(c, http.StatusOK, codeOK, "", sessionResponse{
		LiveRunID: liveRunID, RunlogOffset: runlogOffset, LastRunStatus: lastStatus, LastRunID: lastRunID,
		WorkspaceID: sess.WorkspaceID,
	})
}

// getSessionSubagents 列出这场会话目录下的子代理档案。
// 权限与 getSession 同一道 SessionAccess。目录不存在时 subagents 是空数组。
//
//	GET /api/sessions/s_01/subagents
//	200 {"code":0,"message":"","data":{"subagents":[{"saId":"sa_…","agentName":"researcher","status":"complete","createdAt":"…","finishedAt":"…"}]}}
//	404 {"code":112001,"message":"找不到这场会话","data":null}
func (s *Server) getSessionSubagents(c *gin.Context) {
	p, ok := PrincipalFrom(c)
	if !ok {
		WriteEnvelope(c, http.StatusUnauthorized, codeMissingToken, "请先登录", nil)
		return
	}
	sid := SessionID(c.Param("id"))
	if _, _, err := s.store.SessionAccess(c.Request.Context(), sid, p); err != nil {
		if errors.Is(err, ErrSessionNotFound) {
			WriteEnvelope(c, http.StatusNotFound, codeSessionMissing, "找不到这场会话", nil)
			return
		}
		log.Printf("GET /api/sessions/%s/subagents: %v", sid, err)
		WriteEnvelope(c, http.StatusInternalServerError, codeInternal, "服务暂时不可用，请再试一次", nil)
		return
	}
	dir, err := sessionDir(s.mediaRoot, p.TenantID, sid)
	if err != nil {
		log.Printf("GET /api/sessions/%s/subagents: %v", sid, err)
		WriteEnvelope(c, http.StatusInternalServerError, codeInternal, "服务暂时不可用，请再试一次", nil)
		return
	}
	items, err := listSubagentWires(filepath.Join(dir, ".tako", "subagents"))
	if err != nil {
		log.Printf("GET /api/sessions/%s/subagents: %v", sid, err)
		WriteEnvelope(c, http.StatusInternalServerError, codeInternal, "服务暂时不可用，请再试一次", nil)
		return
	}
	WriteEnvelope(c, http.StatusOK, codeOK, "", struct {
		Subagents []subagentListItem `json:"subagents"`
	}{Subagents: items})
}

type sessionListItem struct {
	ID    SessionID `json:"id"`
	Title string    `json:"title"`
	// Icon：用户挑的 emoji 标记（icons.go 白名单），侧栏/项目页展示用；空串 = 没设。
	// 只进列表响应；GET /api/sessions/:id 详情响应不带它（验收用例钉死详情五键）。
	Icon        string    `json:"icon"`
	Visibility  string    `json:"visibility"`
	Owner       bool      `json:"owner"`
	CreatedAt   time.Time `json:"createdAt"`
	WorkspaceID *string   `json:"workspaceId"`
}

type sessionListData struct {
	Sessions []sessionListItem `json:"sessions"`
}

type visibilityRequest struct {
	Visibility string `json:"visibility"`
}

// listSessions 是新接口：默认只列本人的会话；?scope=tenant 列本租户里显式共享的会话。
// 创建者用 workspaceId 筛自己的项目时，结果含别人挂在上面的会话。详情和 log 仍按会话 visibility。
func (s *Server) listSessions(c *gin.Context) {
	p, ok := PrincipalFrom(c)
	if !ok {
		WriteEnvelope(c, http.StatusUnauthorized, codeMissingToken, "请先登录", nil)
		return
	}
	workspaceID := strings.TrimSpace(c.Query("workspaceId"))
	if workspaceID != "" {
		if _, err := s.store.VisibleWorkspace(c.Request.Context(), workspaceID, p.TenantID, p.UserID); err != nil {
			if errors.Is(err, ErrWorkspaceNotFound) {
				WriteEnvelope(c, http.StatusNotFound, codeWorkspaceMissing, "找不到这个项目", nil)
				return
			}
			log.Printf("%s %s: %v", c.Request.Method, c.Request.URL.Path, err)
			WriteEnvelope(c, http.StatusInternalServerError, codeInternal, "服务暂时不可用，请再试一次", nil)
			return
		}
	}
	rows, err := s.store.ListSessions(c.Request.Context(), p, c.Query("scope"), workspaceID)
	if err != nil {
		log.Printf("%s %s: %v", c.Request.Method, c.Request.URL.Path, err)
		WriteEnvelope(c, http.StatusInternalServerError, codeInternal, "服务暂时不可用，请再试一次", nil)
		return
	}
	items := make([]sessionListItem, 0, len(rows))
	for _, row := range rows {
		items = append(items, sessionListItem{
			ID: row.ID, Title: row.Title, Icon: row.Icon, Visibility: row.Visibility,
			Owner: row.UserID == p.UserID, CreatedAt: row.CreatedAt, WorkspaceID: row.WorkspaceID,
		})
	}
	WriteEnvelope(c, http.StatusOK, codeOK, "", sessionListData{Sessions: items})
}

type workspaceBindData struct {
	WorkspaceID *string `json:"workspaceId"`
}

// patchSessionWorkspace 把会话挂进项目，或用空串解绑。磁盘上已有的文件留在原地。
func (s *Server) patchSessionWorkspace(c *gin.Context) {
	p, ok := PrincipalFrom(c)
	if !ok {
		WriteEnvelope(c, http.StatusUnauthorized, codeMissingToken, "请先登录", nil)
		return
	}
	var req workspaceBindData
	if err := c.ShouldBindJSON(&req); err != nil || req.WorkspaceID == nil {
		WriteEnvelope(c, http.StatusBadRequest, codeBadJSON, "请求格式不对", nil)
		return
	}
	wid := strings.TrimSpace(*req.WorkspaceID)
	if wid != "" {
		if _, err := s.store.VisibleWorkspace(c.Request.Context(), wid, p.TenantID, p.UserID); err != nil {
			if errors.Is(err, ErrWorkspaceNotFound) {
				WriteEnvelope(c, http.StatusNotFound, codeWorkspaceMissing, "找不到这个项目", nil)
				return
			}
			log.Printf("PATCH /api/sessions/%s: %v", c.Param("id"), err)
			WriteEnvelope(c, http.StatusInternalServerError, codeInternal, "服务暂时不可用，请再试一次", nil)
			return
		}
	}
	err := s.store.SetSessionWorkspace(c.Request.Context(), SessionID(c.Param("id")), p, wid)
	switch {
	case errors.Is(err, ErrSessionNotFound):
		WriteEnvelope(c, http.StatusNotFound, codeSessionMissing, "找不到这场会话", nil)
	case errors.Is(err, ErrSessionForbidden):
		WriteEnvelope(c, http.StatusForbidden, codeNotOwner, "只有本人能修改", nil)
	case errors.Is(err, ErrWorkspaceNotFound):
		WriteEnvelope(c, http.StatusNotFound, codeWorkspaceMissing, "找不到这个项目", nil)
	case err != nil:
		log.Printf("PATCH /api/sessions/%s: %v", c.Param("id"), err)
		WriteEnvelope(c, http.StatusInternalServerError, codeInternal, "服务暂时不可用，请再试一次", nil)
	default:
		var out *string
		if wid != "" {
			out = &wid
		}
		WriteEnvelope(c, http.StatusOK, codeOK, "", workspaceBindData{WorkspaceID: out})
	}
}

// patchSessionVisibility 只有 owner 能把会话改成 private 或 tenant。
func (s *Server) patchSessionVisibility(c *gin.Context) {
	p, ok := PrincipalFrom(c)
	if !ok {
		WriteEnvelope(c, http.StatusUnauthorized, codeMissingToken, "请先登录", nil)
		return
	}
	var req visibilityRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		WriteEnvelope(c, http.StatusBadRequest, codeBadJSON, "请求格式不对", nil)
		return
	}
	err := s.store.SetSessionVisibility(c.Request.Context(), SessionID(c.Param("id")), p, req.Visibility)
	switch {
	case errors.Is(err, ErrBadVisibility):
		WriteEnvelope(c, http.StatusBadRequest, codeBadInput, "邮箱或密码不符合要求", nil)
	case errors.Is(err, ErrSessionNotFound):
		WriteEnvelope(c, http.StatusNotFound, codeSessionMissing, "找不到这场会话", nil)
	case errors.Is(err, ErrSessionForbidden):
		WriteEnvelope(c, http.StatusForbidden, codeNotOwner, "只有本人能修改", nil)
	case err != nil:
		log.Printf("%s %s: %v", c.Request.Method, c.Request.URL.Path, err)
		WriteEnvelope(c, http.StatusInternalServerError, codeInternal, "服务暂时不可用，请再试一次", nil)
	default:
		WriteEnvelope(c, http.StatusOK, codeOK, "", visibilityRequest{Visibility: req.Visibility})
	}
}

// patchSessionIcon 改/清 owner 自己会话的 emoji 标记（icons.go 白名单；空串 = 清除）。
// 权限与错误口径照 patchSessionVisibility：看不见 404，看得见非本人 403。
// 成功发 session_icon_changed（doc/46 §7）：别的标签页与别的人重拉会话列表。
func (s *Server) patchSessionIcon(c *gin.Context) {
	p, ok := PrincipalFrom(c)
	if !ok {
		WriteEnvelope(c, http.StatusUnauthorized, codeMissingToken, "请先登录", nil)
		return
	}
	var req iconData
	if err := c.ShouldBindJSON(&req); err != nil {
		WriteEnvelope(c, http.StatusBadRequest, codeBadJSON, "请求格式不对", nil)
		return
	}
	err := s.store.SetSessionIcon(c.Request.Context(), SessionID(c.Param("id")), p, req.Icon)
	switch {
	case errors.Is(err, ErrBadIcon):
		WriteEnvelope(c, http.StatusBadRequest, codeBadInput, "这个图标不在可选列表里", nil)
	case errors.Is(err, ErrSessionNotFound):
		WriteEnvelope(c, http.StatusNotFound, codeSessionMissing, "找不到这场会话", nil)
	case errors.Is(err, ErrSessionForbidden):
		WriteEnvelope(c, http.StatusForbidden, codeNotOwner, "只有本人能修改", nil)
	case err != nil:
		log.Printf("PATCH /api/sessions/%s/icon: %v", c.Param("id"), err)
		WriteEnvelope(c, http.StatusInternalServerError, codeInternal, "服务暂时不可用，请再试一次", nil)
	default:
		s.publishEvent(c.Request.Context(), p.TenantID, eventSessionIconChanged, c.Param("id"))
		WriteEnvelope(c, http.StatusOK, codeOK, "", iconData{Icon: req.Icon})
	}
}

// getRunStatus（doc/30 A1）= 单场 run 的对外状态，崩溃后「这场是死了还是还能续」的唯一读口。
//
//	GET /api/runs/r_01
//	200 {"code":0,"message":"","data":{"runId":"r_01","sessionId":"s_01","status":"running","resumeCount":0,"resumable":false}}
//	404 {"code":112002,"message":"找不到这次运行","data":null}
//
// status 五态里只有 interrupted 是派生值：runs.status 仍是 running、租约已过（PG now()），
// 读侧当场判「执行者已经不在了」，不等清扫（清扫只在下一发 POST 时发生）。
// resumeCount = lease_epoch - 1（每次 claim 续跑 +1）；resumable = interrupted && 次数未耗尽。
// 未知 run 与 session 端点同形回 404（这里与 frames 的 200 gone 不同：那个是 runlive TTL 的
// 生命周期，这里是 PG 行存在性——行在不在是确定的）。
func (s *Server) getRunStatus(c *gin.Context) {
	if denyRunRead(c, s.viewRun(c, RunID(c.Param("runId")))) {
		return
	}
	st, found, err := s.store.RunStatus(c.Request.Context(), RunID(c.Param("runId")), s.resumeMax)
	if err != nil {
		InternalError(c, err)
		return
	}
	if !found {
		WriteEnvelope(c, http.StatusNotFound, codeRunMissing, "找不到这次运行", nil)
		return
	}
	WriteEnvelope(c, http.StatusOK, codeOK, "", runResponse{
		RunID:       st.RunID,
		SessionID:   st.SessionID,
		Status:      st.Status,
		ResumeCount: st.ResumeCount,
		Resumable:   st.Resumable,
	})
}

// getFrames（19v6-01 §2）= 拉某场 run **正在生成**的帧序列。存储分两路、读法同一套：
// server 存 Redis LIST `tk:runlive:{runId}`，durable 存 SQLite 表 `durable_live_frames`，
// 都经 `Store.ReadFrames` 返回「offset > N 的升序帧 + 本批最大 offset」。
//
//	GET /api/runs/r_1/frames?eventOffset=0
//	200 {"code":0,"message":"","data":{
//	  "frames":[
//	    {"eventOffset":1,"kind":"start","messageId":"m_1"},
//	    {"eventOffset":2,"kind":"delta","text":"好的"},
//	    {"eventOffset":3,"kind":"delta","text":"，我来读"},
//	    {"eventOffset":4,"kind":"terminal","status":"complete"}
//	  ],"nextOffset":4,"status":"done"
//	}}
//
// 游标语义：`eventOffset=N` 返回该 run 内 offset **> N** 的帧，升序，单批最多 W 条；缺省、
// 非法、负数都当 0（= 从 start 起，新客户端能看到整段生成，超长回复分批拉完）。server 的实现是
// `LRANGE tk:runlive:{runId} N N+W-1`，**index+1 才是 eventOffset**；durable 是 `durable_live_frames`
// 上的有界 SELECT，语义相同。
// `nextOffset` = 本批最大 offset，**空批 = N**；被 W 截断时它就是本批末帧的 offset，
// 客户端直接拿它当下次游标续拉即补齐。
//
// 帧的 kind 词表以 19v6-01 §2 的当下清单为准（会随机制增长，本文不复制）；最基础的三个是
// `start`（带 messageId）、`delta`（text 是**增量片段**不是累计全文，客户端按 eventOffset 顺序
// **追加**进气泡；去重 = 「见过的 eventOffset 跳过」）、`terminal`（这场 run 的最后一个事件，
// 带终态 status：complete / error / stopped）。
//
// status 三态**只靠「runlive 键存在性 + 本批是否含 terminal」推出**，无额外状态字段：
//   - generating → 还没 terminal，按轮询间隔继续拉 nextOffset 之后；
//   - done       → 见 terminal，**收口**：回 log 端点按 runId 拿 assistant 全文替换半截气泡；
//   - gone       → runlive 键已过期删除，该 run 早已定稿，**转拉 log**。
//
// 未知 run **故意不返 404**：「从未存在」与「TTL 到期删除」不区分，都是 200 gone——
// 客户端两种情况的动作本来相同（转拉 log），区分它没有价值。
// getRunSkills = GET /api/runs/{runId}/skills（doc/52 §6.1）：这场 run 加载过哪些技能。
//
//	200 {"code":0,"message":"","data":{"runId":"r_…","loads":[{"toolCallId":"…","name":"demo","tool":"read_skill","agent":"","seq":7,"ok":true}]}}
//	404 {"code":112002,"message":"找不到这次运行","data":null}
//
// B4 起从 runlog 的 read_skill/use_skill/read_skill_file 行派生（store.SkillLoads）。
// 鉴权同 frames：按 run 的会话可见性判，看不见与不存在同字节。
func (s *Server) getRunSkills(c *gin.Context) {
	v := s.viewRun(c, RunID(c.Param("runId")))
	if v.written {
		return
	}
	if !v.Found || v.Kind == accessNone {
		WriteEnvelope(c, http.StatusNotFound, codeRunMissing, "找不到这次运行", nil)
		return
	}
	loads, err := s.store.SkillLoads(c.Request.Context(), RunID(c.Param("runId")))
	if err != nil {
		InternalError(c, err)
		return
	}
	WriteEnvelope(c, http.StatusOK, codeOK, "", runSkillsData{
		RunID: RunID(c.Param("runId")),
		Loads: loads,
	})
}

func (s *Server) getFrames(c *gin.Context) {
	from := queryOffset(c, "eventOffset")
	v := s.viewRun(c, RunID(c.Param("runId")))
	if v.written {
		return
	}
	if !v.Found || v.Kind == accessNone {
		WriteEnvelope(c, http.StatusOK, codeOK, "", framesResponse{Frames: []Frame{}, NextOffset: from, Status: "gone"})
		return
	}
	frames, next, exists, err := s.store.ReadFrames(c.Request.Context(), RunID(c.Param("runId")), from, s.w)
	if err != nil {
		InternalError(c, err)
		return
	}
	status := "generating"
	if !exists {
		status = "gone"
	} else {
		for _, f := range frames {
			if f.Kind == "terminal" {
				status = "done"
				break
			}
		}
	}
	WriteEnvelope(c, http.StatusOK, codeOK, "", framesResponse{Frames: frames, NextOffset: next, Status: status})
}

// sse 节奏两个常数（doc/31 §4/§5）：tail 是流 handler 读 runlive 的间隔（定时读共享 Redis
// ⇒ 任何副本可服务任何流，无进程内等待者）；heartbeat 是静默期注释帧的写出间隔（防 NAT/代理
// 掐闲连接——纯拉模式没有连接可掐，流模式没有它最长挂不过中间层的空闲超时）。
// 用 var 不用 const：单测调小验心跳，生产值不动。
var (
	sseTailInterval      = 150 * time.Millisecond
	sseHeartbeatInterval = 15 * time.Second
)

// getRunStream（doc/31 §4）= 第五个 API：同一帧面的第二种运输方式（text/event-stream）。
//
//	GET /api/runs/r_1/stream
//	id: 1
//	event: frame
//	data: {"eventOffset":1,"kind":"start","agent":"","model":"","messageId":"m_1"}
//
//	id: 2
//	event: frame
//	data: {"eventOffset":2,"kind":"delta","agent":"","model":"deepseek/deepseek-flash","text":"我查一下"}
//	…
//
// 与 frames 端点同真源（server 的 Redis LIST `tk:runlive:{runId}` / durable 的 SQLite `durable_live_frames`）、
// 同存储原语（ReadFrames）、同帧形状——data 行就是帧的
// JSON 原文，kind 全量原样透传（随 frames 契约走，含 doc/30 的 resume），流上没有新形状。拉是正确性、流是优化：
// 四 API 零改动，收口对账仍以拉路为准；流不承诺可靠送达（连接断 = 事件丢），续传把手是
// Last-Event-ID——每帧 `id:` 就是 eventOffset，重连带 `Last-Event-ID: N` 从 offset > N 继续，
// 不是流另认游标，是同一游标的第二种读法。
//
// 循环：读帧 → 逐帧写+flush → 见 terminal 关连接（run 结束 = 流的自然终点）；没 terminal →
// sleep tail 再读；整个静默期每 15s 写一行 `: ping` 注释帧（EventSource 自动忽略）。
// runlive 键不存在（含「从未存在」与 TTL 过期，与 frames 的 200 gone 同语义、故意不区分）→
// 一条 `event: gone`（无 data 行）后关闭。本端点不回 404；建流后服务端内部错 = 直接断流
// （SSE 协议没有错误语义，消费方凭「断了且没收到 terminal」知道该重连）。
// 单批上限 W 不限制整条流的总帧数：W 是拉路「防超长回复撑爆单次响应」的概念，流逐条推、无批；
// 但 handler 内部每次最多读 W 条——读满说明积压中，先推进游标再立即重读（不睡 tail，追平存量），
// 否则原地重读同一批、永远到不了 terminal。
func (s *Server) getRunStream(c *gin.Context) {
	runID := RunID(c.Param("runId"))
	v := s.viewRun(c, runID)
	if v.written {
		return
	}
	from := lastEventID(c.GetHeader("Last-Event-ID"))
	w := c.Writer
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	write := func(block string) bool {
		if _, err := w.WriteString(block); err != nil {
			return false // 客户端已断开，SSE 无错误语义，直接退出
		}
		w.Flush()
		return true
	}
	ctx := c.Request.Context()
	if !v.Found || v.Kind == accessNone {
		write("event: gone\n\n")
		return
	}
	lastWrite := time.Now()
	for {
		if time.Since(lastWrite) >= sseHeartbeatInterval {
			if !write(": ping\n\n") {
				return
			}
			lastWrite = time.Now()
		}
		frames, next, exists, err := s.store.ReadFrames(ctx, runID, from, s.w)
		if err != nil {
			return
		}
		if !exists {
			write("event: gone\n\n")
			return
		}
		for _, f := range frames {
			b, _ := json.Marshal(f)
			if !write(fmt.Sprintf("id: %d\nevent: frame\ndata: %s\n\n", f.EventOffset, b)) {
				return
			}
			lastWrite = time.Now()
			if f.Kind == "terminal" {
				return
			}
		}
		from = next
		// 「读满且非空」才不睡：w<=0 时 ReadFrames 走的是「只答存在性」的探测分支
		// （redisstore.go:154 / durable_live.go:65），永远返回空批——此时 len(frames)==s.w
		// 恒成立（0==0），照旧 continue 就是不睡的空转：每轮读 0 条、100% CPU。
		// 空批一律按 tail 睡（W>0 时「读满」必然非空，这条判据等价于原来的写法）。
		if s.w > 0 && len(frames) == s.w {
			continue
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(sseTailInterval):
		}
	}
}

// lastEventID 解析 SSE 续传游标：与 queryOffset 同一宽容度——缺省/非法/负数 = 0（全量重放）。
func lastEventID(h string) int {
	n, err := strconv.Atoi(strings.TrimSpace(h))
	if err != nil || n < 0 {
		return 0
	}
	return n
}

// getSessionLog（19v6-01 §3）= 拉 session 的**定稿历史**（PG `runlog_entries` 表）。
//
//	GET /api/sessions/s_01/log?runlogOffset=0
//	200 {"code":0,"message":"","data":{
//	  "rows":[
//	    {"runlogOffset":1,"runId":"r_1","role":"user","agent":"","model":"","messageId":"m_1","text":"读一下 doc/19"},
//	    {"runlogOffset":2,"runId":"r_1","role":"assistant","agent":"","model":"deepseek/deepseek-flash","text":"好的，我来读……"}
//	  ],"nextOffset":2
//	}}
//	404 {"code":112001,"message":"找不到这场会话","data":null}
//
// 游标语义：`runlogOffset` 是 **session 内全局序号**（跨 run 单调，每条定稿记录占一个，
// index+1 即 offset），跟 §2 那个 run 内的 eventOffset 是两个东西，别混。N 返回 offset **> N**
// 的记录，升序，单批最多 W 条；`nextOffset` = 本批最大 offset，空批 = N，被 W 截断时续拉即补齐。
//
// **初始游标不是 0，是 max(0, 高水位 - 窗口)**：高水位从 §4 拿。
// **为什么初始值不能是 0**：runlog 永久增长且无上限（compact 压的是 run_model_messages，不动
// runlog；它是历史真源，D1 已落 PG），「从 0 全量」在长会话下就是无界请求。
// 窗口多大由客户端定，服务端只用 W 兜底截断。offset 永久有效 ⇒ **往回拨翻更早的历史同样合法**
// （那是临时翻页游标，拉完渲染即可，别拿它回退本地的对齐游标）。
//
// 内容约定：**这里永远只有已定稿的 message**，没有半截——生成中的半截在 §2 的 frames 里。
// 所以 error 结局的残缺文本不进 runlog、也不另留痕（它只在 runlive 的 TTL 窗口内可见）。
// 每条记录带 `runId`：客户端就是按它把定稿的 assistant 全文对上「正在生成」气泡做**替换**（收口）。
// T3-2 起子代理的行也在列（工具动作行 + 各 agent 的终稿行）：`agent`/`model` 两列是溯源坐标
// （agent 空 = root；model 空 = 非模型产物——user 行两列皆空）。
func (s *Server) getSessionLog(c *gin.Context) {
	p, ok := PrincipalFrom(c)
	if !ok {
		WriteEnvelope(c, http.StatusUnauthorized, codeMissingToken, "请先登录", nil)
		return
	}
	from := queryOffset(c, "runlogOffset")
	if _, _, err := s.store.SessionAccess(c.Request.Context(), SessionID(c.Param("id")), p); err != nil {
		if errors.Is(err, ErrSessionNotFound) {
			WriteEnvelope(c, http.StatusNotFound, codeSessionMissing, "找不到这场会话", nil)
			return
		}
		InternalError(c, err)
		return
	}
	rows, next, exists, err := s.store.ReadLog(c.Request.Context(), SessionID(c.Param("id")), from, s.w)
	if err != nil {
		InternalError(c, err)
		return
	}
	if !exists {
		WriteEnvelope(c, http.StatusNotFound, codeSessionMissing, "找不到这场会话", nil)
		return
	}
	WriteEnvelope(c, http.StatusOK, codeOK, "", logResponse{Rows: rows, NextOffset: next})
}

// 字段序 = doc/29 §7.2 契约字节序（items 按 created_at DESC, id DESC）。
//
// **doc/65 §4.2 的新行结构**：kind/topic 两列已取消，观测口按新字段给。
// 字段集变了（旧 kind/topic 去掉，新增 layer/scope/state/quote/source）——
// doc/29 的端点节已标被取代；doc/40 的端点响应表已按新字段集更新。
type memoryItemResponse struct {
	ID              string    `json:"id"`
	Layer           string    `json:"layer"`
	Scope           string    `json:"scope"`
	State           string    `json:"state"`
	Content         string    `json:"content"`
	Quote           string    `json:"quote"`
	Source          string    `json:"source"`
	SourceSessionID SessionID `json:"sourceSessionId"`
	SourceRunID     RunID     `json:"sourceRunId"`
	SourceSeq       int64     `json:"sourceSeq"`
	CreatedAt       time.Time `json:"createdAt"`
	// EvidenceAt 是**证据时间**：这条原话被说出的时刻（不是 created_at 的提交时刻）。
	// 空值回 null——调用方据此知道「这行没有证据时间」，别拿 createdAt 冒充。
	EvidenceAt *time.Time `json:"evidenceAt"`
}

// getMemoryItems（doc/29 §7.2①）= 记忆列表（管理面 + 抽取验收口）。
// layer 空 = 两层都要；state 空 = 只回 active 且未过期，历史必须显式传 state；
// limit 默认 50、上限 200（钳制在 ListMemoryItems）。
// 信封（doc/40 A7-5）：200 {"code":0,"message":"","data":{"items":[…]}}。
//
// **响应字段集变了**（doc/65 §4.2）：旧 kind/topic 去掉，新增 layer/scope/state/quote/source。
// doc/29 的端点节已标被取代；doc/40 的端点响应表已按新字段集更新。
func (s *Server) getMemoryItems(c *gin.Context) {
	if ok, _ := s.memoryContext(c); !ok {
		return
	}
	if !s.memoryPipelineOnly(c) {
		return
	}
	state := c.Query("state")
	switch state {
	case "", MemoryStateActive, MemoryStateSuperseded, MemoryStateRemoved, MemoryStateArchived:
	default:
		WriteEnvelope(c, http.StatusBadRequest, codeBadInput, "state 只能是 active、superseded、removed 或 archived", nil)
		return
	}
	limit, _ := strconv.Atoi(c.Query("limit"))
	if s.store.memPorts.ListItems == nil {
		InternalError(c, errors.New("memory ports 未装配"))
		return
	}
	items, err := s.store.memPorts.ListItems(c.Request.Context(), c.Query("layer"), state, limit)
	if err != nil {
		InternalError(c, err)
		return
	}
	out := make([]memoryItemResponse, 0, len(items))
	for _, it := range items {
		// 证据时间按 **UTC** 回显：PG 读回来的 timestamptz 带的是**服务器时区**（本机 +08:00），
		// 直接回显同一个契约字节会随机器变（"…T00:32:00+08:00" vs "…T00:32:00Z"）。
		// UTC 是同一瞬间的稳定写法，也与召回块前缀日期的口径一致。
		var evidenceAt *time.Time
		if it.EvidenceAt != nil {
			u := it.EvidenceAt.UTC()
			evidenceAt = &u
		}
		out = append(out, memoryItemResponse{
			ID: it.ID, Layer: it.Layer, Scope: it.Scope, State: it.State,
			Content: it.Content, Quote: it.Quote, Source: it.Source,
			SourceSessionID: it.SourceSessionID, SourceRunID: it.SourceRunID,
			SourceSeq: it.SourceSeq, CreatedAt: it.CreatedAt,
			EvidenceAt: evidenceAt,
		})
	}
	WriteEnvelope(c, http.StatusOK, codeOK, "", gin.H{"items": out})
}

// memoryPipelineOnly 是 items/jobs/recall 三个 pipeline 观测口的模式守卫（doc/65 §6.5）：
// markdown 模式统一回 409/118001，不返回空数组假装文件里没有记忆。
// dialogue 观测口两种模式都保留，不过这道守卫。
func (s *Server) memoryPipelineOnly(c *gin.Context) bool {
	if s.store.memPorts.Markdown {
		WriteEnvelope(c, http.StatusConflict, codeMemoryMode, ErrMemoryModeUnsupported.Error(), nil)
		return false
	}
	return true
}

// 字段序 = doc/29 §7.2② 契约字节序。
//
// **响应字段集变了**（doc/65 §4.5 的新 memory_jobs）：新增 kind/targetLayer/leaseUntil/
// claimEpoch/nextAttemptAt。字段序由 TestContractMemoryObserveBytes 与
// expected.json 用例 37 钉住。
type memoryJobResponse struct {
	ID          string `json:"id"`
	RunID       RunID  `json:"runId"`
	Kind        string `json:"kind"`
	TargetLayer string `json:"targetLayer"`
	// TargetID 是向量任务的**目标**：embed 任务 = 记忆 id；reembed 任务 = 空间号。
	// 旧的三种任务不带这个键（omitempty）——它们的行字节不变。
	TargetID       string     `json:"targetId,omitempty"`
	Status        string     `json:"status"`
	Attempts      int        `json:"attempts"`
	ClaimEpoch    int64      `json:"claimEpoch"`
	LeaseUntil    *time.Time `json:"leaseUntil"`
	NextAttemptAt time.Time  `json:"nextAttemptAt"`
	LastError     string     `json:"lastError"`
	CreatedAt     time.Time  `json:"createdAt"`
	UpdatedAt     time.Time  `json:"updatedAt"`
}

// getMemoryJobs（doc/29 §7.2②）= 抽取任务状态（线一观测口）；runId 空 = 最近 20 条。
// 信封（doc/40 A7-5）：200 {"code":0,"message":"","data":{"jobs":[…]}}。
func (s *Server) getMemoryJobs(c *gin.Context) {
	if ok, _ := s.memoryContext(c); !ok {
		return
	}
	if !s.memoryPipelineOnly(c) {
		return
	}
	if s.store.memPorts.ListJobs == nil {
		InternalError(c, errors.New("memory ports 未装配"))
		return
	}
	jobs, err := s.store.memPorts.ListJobs(c.Request.Context(), RunID(c.Query("runId")))
	if err != nil {
		InternalError(c, err)
		return
	}
	out := make([]memoryJobResponse, 0, len(jobs))
	for _, j := range jobs {
		out = append(out, memoryJobResponse{
			ID: j.ID, RunID: j.RunID, Kind: j.Kind, TargetLayer: j.TargetLayer,
			TargetID: j.TargetID,
			Status:   j.Status, Attempts: j.Attempts, ClaimEpoch: j.ClaimEpoch,
			LeaseUntil: j.LeaseUntil, NextAttemptAt: j.NextAttemptAt,
			LastError: j.LastError, CreatedAt: j.CreatedAt, UpdatedAt: j.UpdatedAt,
		})
	}
	WriteEnvelope(c, http.StatusOK, codeOK, "", gin.H{"jobs": out})
}

func (s *Server) getMemoryDialogue(c *gin.Context) {
	if s.dialogueHTTP.GetMemoryDialogue != nil {
		s.dialogueHTTP.GetMemoryDialogue(c)
		return
	}
	InternalError(c, errors.New("dialogue handler 未注入"))
}

func (s *Server) devDialogueRetrievalQuery(c *gin.Context) {
	if s.dialogueHTTP.DevRetrievalQuery != nil {
		s.dialogueHTTP.DevRetrievalQuery(c)
		return
	}
	InternalError(c, errors.New("dialogue handler 未注入"))
}

func (s *Server) devDialogueRetrievalStatus(c *gin.Context) {
	if s.dialogueHTTP.DevRetrievalStatus != nil {
		s.dialogueHTTP.DevRetrievalStatus(c)
		return
	}
	InternalError(c, errors.New("dialogue handler 未注入"))
}

func (s *Server) devDialogueRetrievalProject(c *gin.Context) {
	if s.dialogueHTTP.DevRetrievalProject != nil {
		s.dialogueHTTP.DevRetrievalProject(c)
		return
	}
	InternalError(c, errors.New("dialogue handler 未注入"))
}

func (s *Server) devDialogueRetrievalChunks(c *gin.Context) {
	if s.dialogueHTTP.DevRetrievalChunks != nil {
		s.dialogueHTTP.DevRetrievalChunks(c)
		return
	}
	InternalError(c, errors.New("dialogue handler 未注入"))
}

// getMemoryRecall（doc/29 §7.2④）= 召回预览：与 Worker 的注入调用同一个 Store.Recall，
// 开关同一份——预览显示的就是模型实际会看到的东西。q 空 = 400。
// 信封（doc/40 A7-5）：200 {"code":0,"message":"","data":{block,memoryHits,dialogueHits,injectedRunes}}；
// q 空是 400 {"code":111001,"message":"请求格式不对","data":null}。
func (s *Server) getMemoryRecall(c *gin.Context) {
	if ok, _ := s.memoryContext(c); !ok {
		return
	}
	if !s.memoryPipelineOnly(c) {
		return
	}
	q := strings.TrimSpace(c.Query("q"))
	if q == "" {
		WriteEnvelope(c, http.StatusBadRequest, codeBadJSON, "请求格式不对", nil)
		return
	}
	res, err := s.store.Recall(c.Request.Context(), q)
	if err != nil {
		InternalError(c, err)
		return
	}
	WriteEnvelope(c, http.StatusOK, codeOK, "", gin.H{
		"block":         res.Block,
		"memoryHits":    res.MemoryHits,
		"dialogueHits":  res.DialogueHits,
		"injectedRunes": res.InjectedRunes,
	})
}

// getMedia（doc/32 A4）= 前端把占位行里的 path 换回字节流的唯一出口。
// 有登录身份时，path 必须是 workspaces/<wid>/...；先 Clean 再按清完的 wid 做 VisibleWorkspace。
// 没有身份时仍相对 mediaRoot（单测探针）：越界 400，缺文件 404。
// mime 按扩展名表（mediaMimeByExt，与 read_media_file 同表）；回流走 ServeContent（支持 Range）。
//
// **成功体是图片字节，不是 JSON —— 不套信封**（doc/40 §6）。套了就把 doc/32
// 「对话里只存 path、显示时才换回字节」推翻。只有错误分支换信封，且把旧的一个
// not_found 字符串拆成三种语义（doc/40 §4.3）：
//
//	200 <图片字节>（Content-Type 按扩展名）
//	400 {"code":111001,"message":"请求格式不对","data":{"reason":"缺 path"}}
//	400 {"code":111001,"message":"请求格式不对","data":{"reason":"路径越出 workspace"}}   ← 仅无身份的探针
//	404 {"code":114001,"message":"找不到这个项目","data":null}   ← 工作区看不见
//	404 {"code":114101,"message":"找不到这个文件","data":null}   ← 文件不存在／是目录
//	404 {"code":114102,"message":"媒体路径不对","data":null}   ← path 不是 workspaces/<wid>/… 格式
func (s *Server) getMedia(c *gin.Context) {
	p := c.Query("path")
	if p == "" {
		WriteEnvelope(c, http.StatusBadRequest, codeBadJSON, "请求格式不对", gin.H{"reason": "缺 path"})
		return
	}
	root := s.mediaRoot
	rel := p
	if who, ok := PrincipalFrom(c); ok && who.TenantID != "" {
		wid, inside, okPath := parseSessionMediaPath(p)
		if !okPath {
			WriteEnvelope(c, http.StatusNotFound, codeMediaPathBad, "媒体路径不对", nil)
			return
		}
		if _, err := s.store.VisibleWorkspace(c.Request.Context(), wid, who.TenantID, who.UserID); err != nil {
			if errors.Is(err, ErrWorkspaceNotFound) {
				WriteEnvelope(c, http.StatusNotFound, codeWorkspaceMissing, "找不到这个项目", nil)
				return
			}
			InternalError(c, err)
			return
		}
		needs, err := projectLayoutNeedsMigration(s.mediaRoot, who.TenantID, wid)
		if err != nil {
			InternalError(c, err)
			return
		}
		if needs {
			writeLayoutUnmigrated(c)
			return
		}
		contentDir, runtimeDir, err := EnsureProjectLayout(s.mediaRoot, who.TenantID, wid)
		if err != nil {
			InternalError(c, err)
			return
		}
		// 媒体占位路径逐字不变（workspaces/<wid>/.media/…），物理字节在 runtime/media；
		// runtime/…（Flow 结果等）读 runtime 树；其余项目内路径按 content 读（doc/98 第 1 节）。
		if relPath, ok := strings.CutPrefix(inside, mediaDirName+"/"); ok {
			root = filepath.Join(runtimeDir, projectMediaDirName)
			rel = relPath
		} else if relPath, ok := strings.CutPrefix(inside, projectRuntimeDirName+"/"); ok {
			root = runtimeDir
			rel = relPath
		} else if inside == projectRuntimeDirName {
			root = runtimeDir
			rel = "."
		} else {
			root = contentDir
			rel = inside
		}
	}
	full, err := resolveInWorkspace(root, rel)
	if err != nil {
		if _, ok := PrincipalFrom(c); ok {
			WriteEnvelope(c, http.StatusNotFound, codeMediaMissing, "找不到这个文件", nil)
			return
		}
		WriteEnvelope(c, http.StatusBadRequest, codeBadJSON, "请求格式不对", gin.H{"reason": "路径越出 workspace"})
		return
	}
	fi, err := os.Stat(full)
	if err != nil || fi.IsDir() {
		WriteEnvelope(c, http.StatusNotFound, codeMediaMissing, "找不到这个文件", nil)
		return
	}
	f, err := os.Open(full)
	if err != nil {
		InternalError(c, err)
		return
	}
	defer f.Close()
	mime := mediaMimeByExt[strings.ToLower(filepath.Ext(full))]
	if mime == "" {
		mime = "application/octet-stream"
	}
	c.Header("Content-Type", mime)
	http.ServeContent(c.Writer, c.Request, fi.Name(), fi.ModTime(), f)
}

// internal 是存储 / ID 生成故障的统一出口：客户端拿 500 信封，原因只进服务端日志。
// doc/40 A7-1：全局 500 出口换成信封——全仓 76 处调用都走这里，一改全场生效，
// 免得出现「某些端点已换信封、某些还是旧体」的半迁移状态。
func InternalError(c *gin.Context, err error) {
	log.Printf("%s %s: %v", c.Request.Method, c.Request.URL.Path, err)
	WriteEnvelope(c, http.StatusInternalServerError, codeInternal, "服务暂时不可用，请再试一次", nil)
}

// queryOffset 解析拉取游标：缺省 / 非法 / 负数一律视为 0（契约只规定缺省=0，不发明新错误码）。
func queryOffset(c *gin.Context, name string) int {
	n, err := strconv.Atoi(c.Query(name))
	if err != nil || n < 0 {
		return 0
	}
	return n
}

// 字段序 = doc/30 §10.4 契约字节序（rows 按 seq 升序，空串字段照出，方便 curl 逐字段断言）。
type journalRowResponse struct {
	Seq        int64  `json:"seq"`
	Epoch      int64  `json:"epoch"`
	Role       string `json:"role"`
	Model      string `json:"model"`
	Text       string `json:"text"`
	ToolCalls  string `json:"toolCalls"`
	ToolCallID string `json:"toolCallId"`
	ToolName   string `json:"toolName"`
	Args       string `json:"args"`
	Usage      string `json:"usage"`
}

type journalResponse struct {
	RunID RunID                `json:"runId"`
	Epoch int64                `json:"epoch"`
	Rows  []journalRowResponse `json:"rows"`
}

// devJournal 是账本的 dev 观测端点（doc/30 §10.4，长期 dev 工具、只在 -dev 注册）：
// 崩溃后 curl 一眼看到「模型说到哪、哪个工具可能跑过」。run 存在但账本已删（终态）= 200 rows:[]；
// 未知 run = 404。顶层 epoch 是 runs.lease_epoch 当前值，每行 epoch 是写它时的令牌。
// 信封（doc/40 A7-5）：200 {"code":0,"message":"","data":{runId,epoch,rows}}；
// 未知 run 是 404 {"code":112002,"message":"找不到这次运行","data":null}。
func (s *Server) devJournal(c *gin.Context) {
	epoch, rows, found, err := s.store.JournalView(c.Request.Context(), RunID(c.Param("runId")))
	if err != nil {
		InternalError(c, err)
		return
	}
	if !found {
		WriteEnvelope(c, http.StatusNotFound, codeRunMissing, "找不到这次运行", nil)
		return
	}
	resp := journalResponse{RunID: RunID(c.Param("runId")), Epoch: epoch, Rows: make([]journalRowResponse, 0, len(rows))}
	for _, r := range rows {
		resp.Rows = append(resp.Rows, journalRowResponse{
			Seq: r.Seq, Epoch: r.Epoch, Role: r.Role, Model: r.Model, Text: r.Text,
			ToolCalls: r.ToolCalls, ToolCallID: r.ToolCallID, ToolName: r.ToolName,
			Args: r.Args, Usage: r.Usage,
		})
	}
	WriteEnvelope(c, http.StatusOK, codeOK, "", resp)
}

// devReset 是 dev-only 全局归零（planning §4 脚手架表：长期 dev 工具，只在 dev 装配注册）。
// D1 后两半都清：PG 五表 TRUNCATE（M1 起含 notes）+ `tk:*` 键 UNLINK（runs 必须同清——它是闸的落点）。
func (s *Server) devReset(c *gin.Context) {
	deleted, err := s.store.Reset(c.Request.Context())
	if err != nil {
		InternalError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"deleted": deleted})
}

// newSessionID / NewRunID 生成 s_/r_ 前缀 + ULID。rand 失败返回 error（调用方回 500），不 panic。
func newSessionID() (SessionID, error) {
	id, err := ulid.New(ulid.Now(), rand.Reader)
	if err != nil {
		return "", err
	}
	return "s_" + SessionID(id.String()), nil
}

func NewRunID() (RunID, error) {
	id, err := ulid.New(ulid.Now(), rand.Reader)
	if err != nil {
		return "", err
	}
	return "r_" + RunID(id.String()), nil
}
