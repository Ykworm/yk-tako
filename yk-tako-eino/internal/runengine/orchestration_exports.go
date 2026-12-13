package runengine

import (
	"context"
	"os/exec"
	"time"

	"github.com/cloudwego/eino/components/tool"
	"github.com/gin-gonic/gin"
	"go.opentelemetry.io/otel/trace"
	"gorm.io/gorm"
)

// orchestration_exports.go — 编排跨包前必须抬的内核出口（批次 13）。
// 原名不 rename；域经导出名调用。行数闸胶水豁免。

// ── *Store 三方法：ports 已声明，此处抬升 ──────────────────────────────────

// RunliveFinish 写 run 终态，返回受影响行数（原 runliveFinish）。
func (s *Store) RunliveFinish(ctx context.Context, runID RunID, terminalJSON string) (int, error) {
	return s.runliveFinish(ctx, runID, terminalJSON)
}

// LockTenant 在同一事务里对该租户加互斥锁（原 lockTenantGate）。
func (s *Store) LockTenant(tx *gorm.DB, tenantID string) error {
	return s.lockTenantGate(tx, tenantID)
}

// SeedResume 把续跑首帧写进重放种子（原 seedResume）。
func (s *Store) SeedResume(ctx context.Context, runID RunID, epoch int64, frameJSON string) error {
	return s.seedResume(ctx, runID, epoch, frameJSON)
}

// ── *Worker 薄方法（OrchRunLauncher）──────────────────────────────────────

// CancelRun 取消一场在跑的 run；注册表里没有则 false。
func (w *Worker) CancelRun(runID RunID) bool {
	if w == nil {
		return false
	}
	if v, ok := w.runCancels.Load(runID); ok {
		if rc, ok := v.(*runCancel); ok && rc != nil && rc.cancel != nil {
			rc.cancel()
			return true
		}
	}
	return false
}

// Tools 取 worker 的基础工具池。
func (w *Worker) Tools() []tool.BaseTool {
	if w == nil {
		return nil
	}
	return w.tools
}

// Models 取租户模型面；nil = 未配。
func (w *Worker) Models() *TenantModels {
	if w == nil {
		return nil
	}
	return w.models
}

// RejectUnmigratedWorkspace 在写入口前挡存量布局；true = 已写出响应。
func (s *Server) RejectUnmigratedWorkspace(c *gin.Context, p Principal, wid string) bool {
	return s.rejectUnmigratedWorkspace(c, p, wid)
}

// ── 类型别名 ──────────────────────────────────────────────────────────────

type (
	JournalReplay      = journalReplay
	TaskBox      = taskBox
	BashIn       = bashIn
	RunCancel    = runCancel
	QuestionView = questionView
)

// ── 业务码 / 事件名（编排端点用；码值仍在 auth.go / events.go）────────────

const (
	CodeArtifactInvalid         = codeArtifactInvalid
	CodeHandoffMissing          = codeHandoffMissing
	CodeJobMissing              = codeJobMissing
	CodeJobNotStoppable         = codeJobNotStoppable
	CodeNotRevisable            = codeNotRevisable
	CodeNotifMissing            = codeNotifMissing
	CodeNotifNotRetryable       = codeNotifNotRetryable
	CodeOrchFinished            = codeOrchFinished
	CodeOrchMissing             = codeOrchMissing
	CodePlanConflict            = codePlanConflict
	CodePlanInvalid             = codePlanInvalid
	CodeRevisionConflict        = codeRevisionConflict
	CodeRevisionStale           = codeRevisionStale
	CodeSuccessorInvalid        = codeSuccessorInvalid
	CodeSuccessorNotAllowed     = codeSuccessorNotAllowed
	CodeTaskFinished            = codeTaskFinished
	CodeTaskMissing             = codeTaskMissing
	CodeTaskNotRepublishable    = codeTaskNotRepublishable
	CodeTaskNotResumable        = codeTaskNotResumable
	CodeWorkspaceConfigInvalid  = codeWorkspaceConfigInvalid
	CodeLayoutUnmigrated        = codeLayoutUnmigrated
	CodeRunAlive                = codeRunAlive
	CodeSessionRunning           = codeSessionRunning
	EventAgentOrchestrationsChanged = eventAgentOrchestrationsChanged
	EventBackgroundJobsChanged      = eventBackgroundJobsChanged
	EventAgentTasksChanged          = eventAgentTasksChanged
	KeyTaskWake                     = keyTaskWake
	JobStderrFileName      = jobStderrFileName
	JobStdoutFileName      = jobStdoutFileName
	QuestionStatusAnswered = questionStatusAnswered
	QuestionStatusPending  = questionStatusPending
	QuestionStatusStale    = questionStatusStale
)

var (
	ErrNotResumable            = errNotResumable
	ErrResumeExhausted         = errResumeExhausted
	ErrRunAlive                = errRunAlive
	ErrRunNotFound             = errRunNotFound
	ErrProjectLayoutUnmigrated = errProjectLayoutUnmigrated
)

// ── 包级函数薄封装（Go 无函数别名）────────────────────────────────────────

func WithPrincipal(ctx context.Context, p Principal) context.Context {
	return withPrincipal(ctx, p)
}

func CloseMCP(conns []*McpServerConn) { closeMCP(conns) }

func TaskBoxFrom(ctx context.Context) *TaskBox { return taskBoxFrom(ctx) }

func StartBash(ctx context.Context, workspace, command string, timeout time.Duration, requireSandbox bool) (*exec.Cmd, func(), bool, context.Context, error) {
	return startBash(ctx, workspace, command, timeout, requireSandbox)
}

func GitSandboxEnv() []string { return gitSandboxEnv() }

func SyncDir(dir string) { syncDir(dir) }

func ProjectRuntimeDir(root, tenantID, workspaceID string) (string, error) {
	return projectRuntimeDir(root, tenantID, workspaceID)
}

func NewBashSpill(ctx context.Context, workspace string) *BashSpill {
	return newBashSpill(ctx, workspace)
}

func NewJobSpill(ctx context.Context, workspace, jobID string) *BashSpill {
	return newJobSpill(ctx, workspace, jobID)
}

func SweepBashSpills(ctx context.Context, workspace string, now time.Time) {
	sweepBashSpills(ctx, workspace, now)
}

func JobOutputRelPaths(ctx context.Context, workspace, jobID string) (stdout, stderr string) {
	return jobOutputRelPaths(ctx, workspace, jobID)
}

func ReplayJournal(runID RunID, rows []RunJournal, questions []RunQuestion) (JournalReplay, error) {
	return replayJournal(runID, rows, questions)
}

func NewSessionID() (SessionID, error) { return newSessionID() }

func ExpireDeadSessionRunsTx(tx *gorm.DB, sessionID SessionID) error {
	return expireDeadSessionRunsTx(tx, sessionID)
}

func StartStep(ctx context.Context, name string) (context.Context, trace.Span) {
	return startStep(ctx, name)
}

func FinishSpan(span trace.Span, err error) { finishSpan(span, err) }

func LaunchContext(reqCtx context.Context) context.Context { return launchContext(reqCtx) }

func SweepOwner() (string, error) { return sweepOwner() }

// TaskBox 字段访问（域不能读未导出字段）。
func (b *TaskBox) Session() SessionID {
	if b == nil {
		return ""
	}
	return b.session
}
func (b *TaskBox) Run() RunID {
	if b == nil {
		return ""
	}
	return b.run
}

// JobTerminal 报告后台命令状态是否终态。
func JobTerminal(status string) bool { return jobTerminal(status) }

// SetFileName 设定 TailCollector 落盘文件名（job 固定 stdout.out/stderr.out）。
func (c *TailCollector) SetFileName(name string) {
	if c != nil {
		c.fileName = name
	}
}

// SetName 设定 BashSpill 文件名基础（验证证据等）。
func (s *BashSpill) SetName(name string) {
	if s != nil {
		s.name = name
	}
}

// GetWorker 给组合根装配编排 HTTP 面。
func (s *Server) GetWorker() *Worker {
	if s == nil {
		return nil
	}
	return s.worker
}

// GetTaskInputTimeout / GetResumeMax 给组合根注入编排 HTTP 超时。
func (s *Server) GetTaskInputTimeout() time.Duration {
	if s == nil {
		return 0
	}
	return s.taskInputTimeout
}
func (s *Server) GetResumeMax() int {
	if s == nil {
		return 0
	}
	return s.resumeMax
}

// TraceIngress 是编排写入口的 trace 中间件（原 traceIngress）。
func TraceIngress() gin.HandlerFunc { return traceIngress() }

// NowUTC 是编排落库用的 UTC 时钟。
func NowUTC() time.Time { return time.Now().UTC() }
