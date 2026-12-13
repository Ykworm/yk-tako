package runengine

// orch_kernel_hooks.go — 内核仍调用的编排符号。

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"time"
	"github.com/cloudwego/eino/components/tool"
	"github.com/jackc/pgx/v5/pgconn"
	"gorm.io/gorm"
)

const (
	taskSubmitToolName = "submit_task_result"
	TaskSubmitToolName = taskSubmitToolName
)

type agentTaskRunBox struct {
	TaskID          string
	OrchestrationID string
	// SourceRunID 是创建这件编排的来源 run（trace 对读用）；产品 API 手工创建为空串。
	SourceRunID string
	// InputTimeout 是 Task 提问的截止时长（-task-input-timeout）：>0 时 openWaitRow 落 expires_at，
	// 0 表示不限时。装配与 resume 两条路都从这里注入，保证启动与恢复看到同一个值。
	InputTimeout time.Duration
	// doc/74：隔离执行的工作区信息，领取时由 prepareTaskWork 填好。
	// WorkRoot 非空 = worker 用它顶掉原项目目录作为工具根（执行者不直接碰原项目）。
	WorkRoot string
	// RuntimeRoot 是该组的运行资源区：bash/fetch/搜索全文写这里，不写进 content。
	RuntimeRoot       string
	ExtraWriteRoots   []string
	WorkspaceMode     string
	WorkspaceProvider string
	ConflictCount     int
}

type agentTaskRunBoxKey struct{}

func withAgentTaskRunBox(ctx context.Context, b *agentTaskRunBox) context.Context {
	return context.WithValue(ctx, agentTaskRunBoxKey{}, b)
}

func agentTaskRunBoxFrom(ctx context.Context) *agentTaskRunBox {
	b, _ := ctx.Value(agentTaskRunBoxKey{}).(*agentTaskRunBox)
	return b
}

func HasAgentTaskRunBox(ctx context.Context) bool { return agentTaskRunBoxFrom(ctx) != nil }

type coordinationBox struct {
	OrchestrationID string
	NotificationID  string
	Kind            string
	// Attempt 是这次通知的第几次处理（doc/73 §6.3）：首次认领为 1，崩溃 resume 不变，
	// 只有人工「重新处理」才 +1。trace 与日志用它区分同一通知的不同 run。
	Attempt int
}

type coordinationBoxKey struct{}

func withCoordinationBox(ctx context.Context, b *coordinationBox) context.Context {
	return context.WithValue(ctx, coordinationBoxKey{}, b)
}

func coordinationBoxFrom(ctx context.Context) *coordinationBox {
	b, _ := ctx.Value(coordinationBoxKey{}).(*coordinationBox)
	return b
}

func coordinationTools(ctx context.Context, kind string, in []tool.BaseTool) []tool.BaseTool {
	if kind == NotifKindPlanReviewRequired {
		return keepPlanReviewTools(ctx, in)
	}
	return keepDeliveryReadOnlyTools(ctx, in)
}

var planReviewToolNames = map[string]bool{
	"read_text_file": true, "read_file": true, "read_pdf_text": true, "read_media_file": true,
	"list_directory": true, "directory_tree": true, "get_file_info": true, "search_files": true,
	"search_history":       true,
	"revise_orchestration": true, "continue_orchestration": true,
	"create_successor_orchestration": true,
}

func keepPlanReviewTools(ctx context.Context, in []tool.BaseTool) []tool.BaseTool {
	kept := make([]tool.BaseTool, 0, len(in))
	for _, t := range in {
		info, err := t.Info(ctx)
		if err != nil {
			continue // 拿不到名 = 不在名单里
		}
		if planReviewToolNames[info.Name] {
			kept = append(kept, t)
		}
	}
	return kept
}

var deliveryReadOnlyToolNames = map[string]bool{
	"read_text_file": true, "read_file": true, "read_pdf_text": true, "read_media_file": true,
	"list_directory": true, "directory_tree": true, "get_file_info": true, "search_files": true,
}

func keepDeliveryReadOnlyTools(ctx context.Context, in []tool.BaseTool) []tool.BaseTool {
	kept := make([]tool.BaseTool, 0, len(in))
	for _, t := range in {
		info, err := t.Info(ctx)
		if err != nil {
			continue
		}
		if deliveryReadOnlyToolNames[info.Name] {
			kept = append(kept, t)
		}
	}
	return kept
}

func TryLockWorkspacePublicationTx(tx *gorm.DB, workspaceID string) error {
	res := tx.Exec(`SELECT id FROM workspaces WHERE id = ? FOR UPDATE NOWAIT`, workspaceID)
	if res.Error != nil {
		if isPGLockNotAvailable(res.Error) {
			return errWorkspacePublishing
		}
		return res.Error
	}
	if res.RowsAffected == 0 {
		return gorm.ErrRecordNotFound
	}
	var ok bool
	if err := tx.Raw(`SELECT pg_try_advisory_xact_lock(hashtextextended('workspace-pub:' || ?, 0))`, workspaceID).Scan(&ok).Error; err != nil {
		return err
	}
	if !ok {
		return errWorkspacePublishing
	}
	return nil
}

func WorkspacePublicationLockPath(root, tenantID, workspaceID string) (string, error) {
	container, err := projectContainerDir(root, tenantID, workspaceID)
	if err != nil {
		return "", err
	}
	return filepath.Join(container, projectRuntimeDirName, "workspace-publish.lock"), nil
}

func LockWorkspacePublicationFile(path string) (func(), error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EAGAIN) {
			return nil, errWorkspacePublishing
		}
		return nil, err
	}
	var released bool
	return func() {
		if released {
			return
		}
		released = true
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		_ = f.Close()
	}, nil
}

func isPGLockNotAvailable(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && (pgErr.Code == "55P03" || pgErr.Code == "40P01")
}


const executionModePrompt = `## 执行方式
先判断工作怎样完成，再选工具。不要为了显得有计划而创建执行单元。
1. 当前上下文能完成：直接做。
2. 需要独立上下文，且下一步就依赖结果：调用同步子代理，等它返回。
3. 工作能离开当前 run、需要持久身份、后台推进或恢复：使用持久 Task。
   拿到 taskId 后，先做不依赖它的工作；需要结果时用 wait_task；
   没有别的工作可结束本轮，等待持久通知。
4. 多件工作共享一个最终交付，且依赖已经确认：创建编排组。
   只连真实结果依赖；最终节点由 finalTaskId 指向。
5. 图执行中发现新工作：最终节点尚未开始时，读取最新 planRevision 后修订；
   已交付或目标整体失效时，走继任组，不重写历史。
6. 命令可能超过前台等待窗口：bash 启动后拿命令号；
   继续独立工作；需要结果时用 bash_output 读取或等待，必要时 stop_bash 停止。
7. shared 组不要并行写同一工作根；需要并行修改时使用 isolated 工作现场。
不要：为了画出复杂图而增加节点；把文件写入冲突伪装成结果依赖；
预先编造尚未确认的未来节点；用提示词代替权限、隔离或执行权。`

func checkWorkspacePublicationTx(tx *gorm.DB, workspaceID string) error {
	if err := LockWorkspacePublicationTx(tx, workspaceID); err != nil {
		return err
	}
	var mark string
	if err := tx.Raw(`SELECT publication_orchestration_id FROM workspaces WHERE id = ?`, workspaceID).
		Scan(&mark).Error; err != nil {
		return err
	}
	if mark != "" {
		return errWorkspacePublishing
	}
	live, err := CountLiveFlowWritersTx(tx, workspaceID)
	if err != nil {
		return err
	}
	if live > 0 {
		return errWorkspacePublishing
	}
	return nil
}

func LockWorkspacePublicationTx(tx *gorm.DB, workspaceID string) error {
	if SqliteDB(tx) {
		return nil
	}
	return tx.Exec(`SELECT pg_advisory_xact_lock(hashtextextended('workspace-pub:' || ?, 0))`, workspaceID).Error
}

func CountLiveFlowWritersTx(tx *gorm.DB, workspaceID string) (int64, error) {
	if SqliteDB(tx) {
		return 0, nil
	}
	var live int64
	err := tx.Raw(`SELECT COUNT(*) FROM flow_runs f
	 WHERE f.workspace_id = ? AND f.deleted_at IS NULL
	   AND (f.status IN ('queued','running','settling','stopping')
	        OR EXISTS (SELECT 1 FROM flow_executions e
	                    WHERE e.flow_id = f.id AND e.status = 'running'))`, workspaceID).Scan(&live).Error
	return live, err
}

func HasCoordinationBox(ctx context.Context) bool { return coordinationBoxFrom(ctx) != nil }

// NotificationJob 取一条 bash 通知指向的命令行。
func NotificationJob(tx *gorm.DB, n AgentNotification) (BackgroundJob, error) {
	if n.BackgroundJobID == nil || *n.BackgroundJobID == "" {
		return BackgroundJob{}, fmt.Errorf("bash 通知 %s 缺少命令号", n.ID)
	}
	var j BackgroundJob
	if err := tx.Where("id = ?", *n.BackgroundJobID).Take(&j).Error; err != nil {
		return BackgroundJob{}, err
	}
	return j, nil
}

// GroupToolNames 取一个编排组执行者用过的工具名。
func GroupToolNames(tx *gorm.DB, orchID string) ([]string, error) {
	var names []string
	err := tx.Raw(`
SELECT DISTINCT btrim(split_part(e.text, '(', 1)) AS name
  FROM agent_tasks t
  JOIN runs r ON r.session_id = t.execution_session_id
  JOIN runlog_entries e ON e.run_id = r.id AND e.role = 'tool_call' AND e.agent IS NULL
 WHERE t.orchestration_id = ? AND btrim(e.text) <> ''
 ORDER BY name LIMIT 40`, orchID).Scan(&names).Error
	return names, err
}

// TruncatePlain 按 rune 截断，不加任何标记。
func TruncatePlain(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max])
}

func utf8Len(s string) int { return len([]rune(s)) }

// ClearPublicationMarkTx 清项目上的发布标记（幂等条件更新）。
func ClearPublicationMarkTx(tx *gorm.DB, workspaceID, orchID string, epoch int64) error {
	return tx.Model(&Workspace{}).
		Where("id = ? AND publication_orchestration_id = ? AND publication_epoch = ?", workspaceID, orchID, epoch).
		Updates(map[string]any{"publication_orchestration_id": "", "publication_epoch": 0}).Error
}
