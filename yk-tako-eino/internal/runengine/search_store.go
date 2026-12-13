package runengine

import (
	"context"
)

// searchRunlog 是 search_history 的读路径（词模式，只读 runlog_entries）：session 等值、
// run_id 排除本场（抢闸时入库的本场 user 行不能占名额）、role 在名单里、每个词一个 ILIKE
// 条件（全 AND）、seq 从新到旧取 limit 条。不建新索引（doc/21 §3.2：扫描量 = 本会话里本场
// 之前的行数，行数大到查询变慢再单独立项）。
func (s *Store) SearchRunlog(ctx context.Context, sessionID SessionID, excludeRunID RunID, roles, patterns []string, limit int) ([]RunlogEntry, error) {
	q := s.db.WithContext(ctx).Model(&RunlogEntry{}).
		Where("session_id = ? AND run_id <> ?", sessionID, excludeRunID).
		Where("role IN ?", roles)
	for _, p := range patterns {
		q = q.Where(`text ILIKE ? ESCAPE '\'`, p)
	}
	var rows []RunlogEntry
	if err := q.Order("seq DESC").Limit(limit).Find(&rows).Error; err != nil {
		return nil, err
	}
	return rows, nil
}

// runlogHasSeq 是窗口模式的前置存在性查询（§3-F 第三条 SQL）：本会话没有这个 seq 时
// 整段结果 = 「本会话没有 seq=N。」（planning L9），也就不必再查窗口。
func (s *Store) RunlogHasSeq(ctx context.Context, sessionID SessionID, seq int64) (bool, error) {
	var n int64
	if err := s.db.WithContext(ctx).Model(&RunlogEntry{}).
		Where("session_id = ? AND seq = ?", sessionID, seq).
		Count(&n).Error; err != nil {
		return false, err
	}
	return n > 0, nil
}

// searchRunlogWindow 是窗口模式的取数（§3-F 第二条 SQL）：本会话 seq 落在 [lo, hi] 的行、
// 按 seq 升序。**不排除本场 run**（doc/21 §3.3 字面）：调用方从上一笔结果拿到的 seq，
// 相邻的本场 user 行 / tool_call 行正是上下文。
func (s *Store) SearchRunlogWindow(ctx context.Context, sessionID SessionID, lo, hi int64) ([]RunlogEntry, error) {
	var rows []RunlogEntry
	if err := s.db.WithContext(ctx).Model(&RunlogEntry{}).
		Where("session_id = ? AND seq BETWEEN ? AND ?", sessionID, lo, hi).
		Order("seq ASC").Find(&rows).Error; err != nil {
		return nil, err
	}
	return rows, nil
}
