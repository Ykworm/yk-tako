package runengine

import (
	"context"
	"io/fs"
	"time"

	"gorm.io/gorm"
)

// ReadMemoryViewer 从 ctx 取出身份。principal 只要放进 ctx 就算有，不要求 UserID 非空。
// 真身在记忆宿主域；未装配时走本文件内联实现（link 测 / 未接线）。
func ReadMemoryViewer(ctx context.Context) MemoryViewer {
	if ReadMemoryViewerAt != nil {
		return ReadMemoryViewerAt(ctx)
	}
	return readMemoryViewerLocal(ctx)
}

func readMemoryViewerLocal(ctx context.Context) MemoryViewer {
	var v MemoryViewer
	if p, ok := PrincipalPresentFromCtx(ctx); ok {
		v.HasPrincipal = true
		v.TenantID = p.TenantID
		v.UserID = p.UserID
	}
	sc := scopeFrom(ctx)
	v.Scope = sc.Scope
	v.ScopeTenant = sc.TenantID
	v.ScopeUser = sc.UserID
	v.ScopeActive = scopeActive(sc)
	if ref, ok := WorkspaceRefFromCtx(ctx); ok {
		v.WorkspacePresent = true
		v.WorkspaceID = ref.WorkspaceID
		v.WorkspaceTenant = ref.TenantID
		v.WorkspaceRootOK = ref.Root != ""
	}
	return v
}

// MemoryRunFrom 取出本场 run 的位置。没有 noteBox 时 ok=false。
func MemoryRunFrom(ctx context.Context) (runID RunID, sessionID SessionID, userSeq int64, ok bool) {
	if MemoryRunFromAt != nil {
		return MemoryRunFromAt(ctx)
	}
	box := NoteBoxFrom(ctx)
	if box == nil {
		return
	}
	return box.Run, box.session, box.userSeq, true
}

// MemoryEvidenceAt 查 runlog 里这句话的时间。
func MemoryEvidenceAt(ctx context.Context, db *gorm.DB, runID RunID, seq int64) (time.Time, bool, error) {
	if MemoryEvidenceAtAt != nil {
		return MemoryEvidenceAtAt(ctx, db, runID, seq)
	}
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

// MemoryRunlogWindow 取锚点前后 n 行。按 run_id + seq，不按 session。
func MemoryRunlogWindow(ctx context.Context, db *gorm.DB, runID RunID, seq int64, n int) ([]MemoryRunlogLine, error) {
	if MemoryRunlogWindowAt != nil {
		return MemoryRunlogWindowAt(ctx, db, runID, seq, n)
	}
	var entries []RunlogEntry
	err := db.WithContext(ctx).
		Where("run_id = ? AND seq BETWEEN ? AND ?", runID, seq-int64(n), seq+int64(n)).
		Order("seq").Find(&entries).Error
	if err != nil {
		return nil, err
	}
	return memoryRunlogLines(entries), nil
}

// MemoryRunlogTrajectory 取这场 run 的全部运行记录。
func MemoryRunlogTrajectory(ctx context.Context, db *gorm.DB, runID RunID) ([]MemoryRunlogLine, error) {
	if MemoryRunlogTrajectoryAt != nil {
		return MemoryRunlogTrajectoryAt(ctx, db, runID)
	}
	var entries []RunlogEntry
	if err := db.WithContext(ctx).Where("run_id = ?", runID).Order("seq").Find(&entries).Error; err != nil {
		return nil, err
	}
	return memoryRunlogLines(entries), nil
}

func memoryRunlogLines(entries []RunlogEntry) []MemoryRunlogLine {
	out := make([]MemoryRunlogLine, 0, len(entries))
	for _, en := range entries {
		out = append(out, MemoryRunlogLine{
			Role: en.Role, Content: en.Text, Agent: en.Agent, Seq: en.Seq, CreatedAt: en.CreatedAt,
		})
	}
	return out
}

// MemoryUserDir / MemoryProjectDir / MemoryLock / MemoryWriteAtomic 是 markdown 文件面。
func MemoryUserDir(root, tenantID, userID string) (string, error) {
	if MemoryUserDirAt != nil {
		return MemoryUserDirAt(root, tenantID, userID)
	}
	return userDir(root, tenantID, userID)
}

func MemoryProjectDir(root, tenantID, workspaceID string) (string, error) {
	if MemoryProjectDirAt != nil {
		return MemoryProjectDirAt(root, tenantID, workspaceID)
	}
	return projectMemoryDir(root, tenantID, workspaceID)
}

func MemoryLock(ctx context.Context, root string, keys ...string) (func(), error) {
	if MemoryLockAt != nil {
		return MemoryLockAt(ctx, root, keys...)
	}
	if len(keys) == 1 {
		return lockMemoryFile(ctx, root, keys[0])
	}
	if locker := fileLockerFrom(ctx); locker != nil {
		return locker.Lock(ctx, keys)
	}
	return lockPathsCtx(ctx, lockDirFor(ctx, root), keys)
}

func MemoryWriteAtomic(path string, data []byte, perm fs.FileMode) error {
	if MemoryWriteAtomicAt != nil {
		return MemoryWriteAtomicAt(path, data, perm)
	}
	return AtomicWriteFile(path, data, perm)
}
