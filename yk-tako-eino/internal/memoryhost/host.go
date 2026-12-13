// Package memoryhost 是记忆宿主域：给 third_party 记忆内核的宿主侧能力
// （身份快照、runlog 证据、markdown 文件面），以及评测/诊断 HTTP。
//
// 内核（internal/runengine）不 import 本包：经 memoryhost_ports 注入点由
// internal/app 装配。本包只用内核导出符号，不持有 *runengine.Store|Server|Worker。
package memoryhost

import (
	"context"
	"io/fs"
	"time"

	"gorm.io/gorm"

	"yk-tako-eino/internal/runengine"
)

// ReadMemoryViewer 从 ctx 取出身份。principal 只要放进 ctx 就算有，不要求 UserID 非空。
func ReadMemoryViewer(ctx context.Context) runengine.MemoryViewer {
	var v runengine.MemoryViewer
	if p, ok := runengine.PrincipalPresentFromCtx(ctx); ok {
		v.HasPrincipal = true
		v.TenantID = p.TenantID
		v.UserID = p.UserID
	}
	sc := runengine.ScopeFrom(ctx)
	v.Scope = sc.Scope
	v.ScopeTenant = sc.TenantID
	v.ScopeUser = sc.UserID
	v.ScopeActive = runengine.ScopeActive(sc)
	if ref, ok := runengine.WorkspaceRefFromCtx(ctx); ok {
		v.WorkspacePresent = true
		v.WorkspaceID = ref.WorkspaceID
		v.WorkspaceTenant = ref.TenantID
		v.WorkspaceRootOK = ref.Root != ""
	}
	return v
}

// MemoryRunFrom 取出本场 run 的位置。没有 noteBox 时 ok=false。
func MemoryRunFrom(ctx context.Context) (runID runengine.RunID, sessionID runengine.SessionID, userSeq int64, ok bool) {
	box := runengine.NoteBoxFrom(ctx)
	if box == nil {
		return
	}
	return box.Run, box.Session(), box.UserSeq(), true
}

// MemoryEvidenceAt 查 runlog 里这句话的时间。
func MemoryEvidenceAt(ctx context.Context, db *gorm.DB, runID runengine.RunID, seq int64) (time.Time, bool, error) {
	if runID == "" || seq <= 0 || db == nil {
		return time.Time{}, false, nil
	}
	var t time.Time
	err := db.WithContext(ctx).Raw(
		`SELECT created_at FROM runlog_entries WHERE run_id = ? AND seq = ? ORDER BY created_at LIMIT 1`,
		runID, seq).Scan(&t).Error
	if err != nil || t.IsZero() {
		return time.Time{}, false, err
	}
	return t, true, nil
}

// MemoryRunlogWindow 取锚点前后 n 行。
func MemoryRunlogWindow(ctx context.Context, db *gorm.DB, runID runengine.RunID, seq int64, n int) ([]runengine.MemoryRunlogLine, error) {
	var entries []runengine.RunlogEntry
	err := db.WithContext(ctx).
		Where("run_id = ? AND seq BETWEEN ? AND ?", runID, seq-int64(n), seq+int64(n)).
		Order("seq").Find(&entries).Error
	if err != nil {
		return nil, err
	}
	return runlogLines(entries), nil
}

// MemoryRunlogTrajectory 取这场 run 的全部运行记录。
func MemoryRunlogTrajectory(ctx context.Context, db *gorm.DB, runID runengine.RunID) ([]runengine.MemoryRunlogLine, error) {
	var entries []runengine.RunlogEntry
	if err := db.WithContext(ctx).Where("run_id = ?", runID).Order("seq").Find(&entries).Error; err != nil {
		return nil, err
	}
	return runlogLines(entries), nil
}

func runlogLines(entries []runengine.RunlogEntry) []runengine.MemoryRunlogLine {
	out := make([]runengine.MemoryRunlogLine, 0, len(entries))
	for _, en := range entries {
		out = append(out, runengine.MemoryRunlogLine{
			Role: en.Role, Content: en.Text, Agent: en.Agent, Seq: en.Seq, CreatedAt: en.CreatedAt,
		})
	}
	return out
}

// MemoryUserDir / MemoryProjectDir 是 markdown 文件面目录。
func MemoryUserDir(root, tenantID, userID string) (string, error) {
	return runengine.UserDir(root, tenantID, userID)
}

func MemoryProjectDir(root, tenantID, workspaceID string) (string, error) {
	return runengine.ProjectMemoryDir(root, tenantID, workspaceID)
}

// MemoryLock 取记忆文件写锁。
func MemoryLock(ctx context.Context, root string, keys ...string) (func(), error) {
	if len(keys) == 1 {
		return lockMemoryFile(ctx, root, keys[0])
	}
	if locker := runengine.FileLockerFrom(ctx); locker != nil {
		return locker.Lock(ctx, keys)
	}
	return runengine.LockPathsCtx(ctx, runengine.LockDirFor(ctx, root), keys)
}

// MemoryWriteAtomic 原子写记忆文件。
func MemoryWriteAtomic(path string, data []byte, perm fs.FileMode) error {
	return runengine.AtomicWriteFile(path, data, perm)
}
