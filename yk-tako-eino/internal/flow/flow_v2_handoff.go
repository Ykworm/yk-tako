package flow

// flow_v2_handoff.go 是 doc/92 的 Task/recovery/republish 横切入口。Flow v2 的模型与
// Claim/状态机由 flow_v2_store.go 负责；本文件只依赖 flow_runs/flow_executions/
// flow_notifications/run_tasks 的契约列，不把 v1 step/incident 状态带进接手链。

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"yk-tako-eino/internal/runengine"
)

const (
	flowMaxRecoveryDepth  = 8
	flowMaxChainProcesses = 64
)

var (
	errFlowTaskSourceInvalid = errors.New("task source flow is not waiting_user in this session")
	errFlowTaskAlreadyLinked = errors.New("flow already has a task")
	errRecoveryDepthLimit    = errors.New("这条恢复链已经达到上限")
	errRecoveryProcessLimit  = errors.New("这条恢复链已经达到进程上限")
)

type flowRecoveryExistingError struct{ id string }

func (e flowRecoveryExistingError) Error() string {
	return "flow recovery create already exists: " + e.id
}

func flowJSONTextEqual(a, b string) bool {
	av, _, aerr := parseStrictJSONText(a, flowMaxJSONDepth)
	bv, _, berr := parseStrictJSONText(b, flowMaxJSONDepth)
	if aerr != nil || berr != nil {
		return a == b
	}
	return flowJSONEqual(av, bv)
}

func recoveryFlowMatches(f FlowRun, tenantID, userID, sessionID, recoveryOf string, in FlowRecoveryInput) bool {
	return f.TenantID == tenantID && f.UserID == userID && f.SourceSessionID == runengine.SessionID(sessionID) &&
		f.SourceRunID == in.SourceRunID && f.CreateIdempotencyKey == in.CreateIdempotencyKey &&
		f.RecoveryOf != nil && *f.RecoveryOf == recoveryOf && f.Goal == in.Goal && f.Script == in.Script &&
		f.CurrentPhase == in.CurrentPhase && flowJSONTextEqual(f.ArgsJSON, in.ArgsJSON) &&
		flowJSONTextEqual(f.AllowAgents, in.AllowAgents)
}

// migrateFlowHandoffSchema 只补 Task↔Flow 横切字段。Flow 表、约束与词表由
// flow_v2_schema.sql 唯一创建，禁止在这里用 AutoMigrate 或 ALTER 竞争 v2 DDL。
func migrateFlowHandoffSchema(db *gorm.DB) error {
	ddls := []string{
		`ALTER TABLE run_tasks ADD COLUMN IF NOT EXISTS source_flow_id text`,
		`CREATE INDEX IF NOT EXISTS run_tasks_source_flow ON run_tasks(tenant_id, source_flow_id)`,
		`CREATE UNIQUE INDEX IF NOT EXISTS run_tasks_source_flow_once ON run_tasks(source_flow_id) WHERE source_flow_id IS NOT NULL`,
	}
	for _, ddl := range ddls {
		if err := db.Exec(ddl).Error; err != nil {
			return fmt.Errorf("flow handoff migration: %w", err)
		}
	}
	return nil
}

// PrepareTaskFlowHandoffTx 校验并锁定接手现场。返回后调用方必须在同一事务创建 Task，
// 再调 ResolveFlowWaitingTx 写 task_id；任何一步失败都整笔回滚。
func (s *Store) PrepareTaskFlowHandoffTx(tx *gorm.DB, tenantID string, runID, sessionID, flowID string) (string, error) {
	var run struct {
		ID      string
		UserID  string
		Session string `gorm:"column:session_id"`
	}
	if err := tx.Raw(`SELECT r.id, s.user_id, r.session_id FROM runs r
	 JOIN sessions s ON s.id = r.session_id AND s.deleted_at IS NULL
	 WHERE r.id = ? AND r.session_id = ? AND s.tenant_id = ?`, runID, sessionID, tenantID).Scan(&run).Error; err != nil {
		return "", err
	}
	if run.ID == "" || run.UserID == "" {
		return "", errFlowTaskSourceInvalid
	}
	var f struct {
		ID          string
		WorkspaceID string `gorm:"column:workspace_id"`
	}
	if err := tx.Raw(`SELECT id, workspace_id FROM flow_runs WHERE id = ? AND tenant_id = ? AND user_id = ?
	 AND source_session_id = ? AND deleted_at IS NULL`, flowID, tenantID, run.UserID, sessionID).Scan(&f).Error; err != nil {
		return "", err
	}
	if f.ID == "" {
		return "", errFlowTaskSourceInvalid
	}
	// workspace 行 → advisory → Flow；先锁 workspace，避免与 Claim/发布/删除反序。
	res := tx.Exec(`SELECT id FROM workspaces WHERE id = ? FOR UPDATE`, f.WorkspaceID)
	if res.Error != nil || res.RowsAffected == 0 {
		if res.Error != nil {
			return "", res.Error
		}
		return "", errFlowTaskSourceInvalid
	}
	if err := runengine.LockWorkspacePublicationTx(tx, f.WorkspaceID); err != nil {
		return "", err
	}
	var status string
	if err := tx.Raw(`SELECT status FROM flow_runs WHERE id = ? FOR UPDATE`, flowID).Scan(&status).Error; err != nil {
		return "", err
	}
	if status != "waiting_user" {
		if status == "handed_off" {
			return "", errFlowTaskAlreadyLinked
		}
		return "", errFlowTaskSourceInvalid
	}
	var linked int64
	if err := tx.Raw(`SELECT COUNT(*) FROM run_tasks WHERE source_flow_id = ?`, flowID).Scan(&linked).Error; err != nil {
		return "", err
	}
	if linked > 0 {
		return "", errFlowTaskAlreadyLinked
	}
	// 当前 run 必须仍属于这条父会话；放在 workspace/Flow 锁后，与新 run 准入同序。
	res = tx.Exec(`SELECT r.id FROM runs r JOIN sessions s ON s.id = r.session_id AND s.deleted_at IS NULL
	 WHERE r.id = ? AND r.session_id = ? AND s.tenant_id = ? AND s.user_id = ? FOR UPDATE OF r`, runID, sessionID, tenantID, run.UserID)
	if res.Error != nil || res.RowsAffected == 0 {
		if res.Error != nil {
			return "", res.Error
		}
		return "", errFlowTaskSourceInvalid
	}
	now := time.Now().UTC()
	if err := tx.Model(&FlowRun{}).Where("id = ? AND status = 'waiting_user'", flowID).
		Updates(map[string]any{"status": "handed_off", "stop_intent": "", "finished_at": now, "updated_at": now}).Error; err != nil {
		return "", err
	}
	return flowID, appendFlowHandoffEventTx(tx, flowID, "", "", "handed_off", "已由 Task 接手", map[string]any{"taskSource": true})
}

func (s *Store) ResolveFlowWaitingTx(tx *gorm.DB, flowID, taskID, relatedFlowID string) error {
	now := time.Now().UTC()
	updates := map[string]any{"status": "resolved", "resolved_at": now, "updated_at": now}
	if taskID != "" {
		updates["task_id"] = taskID
	}
	if relatedFlowID != "" {
		updates["related_flow_id"] = relatedFlowID
	}
	return tx.Model(&FlowNotification{}).
		Where("flow_id = ? AND kind = 'flow_waiting' AND status = 'pending'", flowID).
		Updates(updates).Error
}

func appendFlowHandoffEventTx(tx *gorm.DB, flowID, executionID, callID, kind, text string, payload map[string]any) error {
	var seq int64
	if err := tx.Raw(`SELECT COALESCE(MAX(event_seq), 0) + 1 FROM flow_events WHERE flow_id = ?`, flowID).Scan(&seq).Error; err != nil {
		return err
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	return tx.Exec(`INSERT INTO flow_events (flow_id, execution_id, call_id, event_seq, kind, text, payload, created_at)
	 VALUES (?, ?, ?, ?, ?, ?, ?::jsonb, now())`, flowID, runengine.Nullable(executionID), runengine.Nullable(callID), seq, kind, text, body).Error
}

// FlowRecoveryInput 是恢复脚本的不可变创建参数；不从旧 Flow 继承脚本、allowAgents 或预算。
type FlowRecoveryInput struct {
	SourceRunID          runengine.RunID
	CreateIdempotencyKey string
	Goal                 string
	Script               string
	ArgsJSON             string
	AllowAgents          string
	CurrentPhase         string
}

// CreateRecoveryFlow 在同一个事务创建 queued 新 Flow、旧 Flow handed_off、写 handoff_flow_id
// 并销 waiting 通知。调用方负责创建幂等冲突到 120102 的映射与发版排空检查。
func (s *Store) CreateRecoveryFlow(ctx context.Context, tenantID, userID string, sessionID runengine.SessionID, recoveryOf string, in FlowRecoveryInput) (string, error) {
	id, err := runengine.NewRowID("fl_")
	if err != nil {
		return "", err
	}
	err = s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		err := s.createRecoveryFlowTx(tx, tenantID, userID, string(sessionID), recoveryOf, id, in)
		var existing flowRecoveryExistingError
		if errors.As(err, &existing) {
			id = existing.id
			return nil
		}
		return err
	})
	if runengine.IsUniqueViolation(err) {
		// 两个并发同键请求：唯一索引决定一个赢家；输家在提交后按原内容复核并返回赢家。
		var existing FlowRun
		lookupErr := s.db.WithContext(ctx).Where(`source_run_id = ? AND create_idempotency_key = ? AND tenant_id = ?
		 AND user_id = ? AND source_session_id = ? AND deleted_at IS NULL`,
			in.SourceRunID, in.CreateIdempotencyKey, tenantID, userID, sessionID).Take(&existing).Error
		if lookupErr == nil && recoveryFlowMatches(existing, tenantID, userID, string(sessionID), recoveryOf, in) {
			return existing.ID, nil
		}
		if lookupErr == nil {
			return "", errFlowCreateUsed
		}
		return "", lookupErr
	}
	return id, err
}

func (s *Store) createRecoveryFlowTx(tx *gorm.DB, tenantID, userID, sessionID, recoveryOf, newFlowID string, in FlowRecoveryInput) error {
	if recoveryOf == "" || in.SourceRunID == "" || in.CreateIdempotencyKey == "" {
		return errFlowTaskSourceInvalid
	}
	// 当前处理 run 必须属于同一 tenant/user/session；它不是旧 Flow 的 source_run_id，
	// 用户回到父会话后可能开启了一轮新的主 Agent run。
	var sourceRun struct{ ID string }
	if err := tx.Raw(`SELECT r.id FROM runs r JOIN sessions s ON s.id = r.session_id AND s.deleted_at IS NULL
	 WHERE r.id = ? AND r.session_id = ? AND s.tenant_id = ? AND s.user_id = ?`,
		in.SourceRunID, sessionID, tenantID, userID).Scan(&sourceRun).Error; err != nil {
		return err
	}
	if sourceRun.ID == "" {
		return errFlowTaskSourceInvalid
	}
	// 同键同内容返回已创建 Flow；同键不同内容走 120102 的存储哨兵，不再碰旧现场。
	var existing FlowRun
	err := tx.Where(`source_run_id = ? AND create_idempotency_key = ? AND tenant_id = ? AND user_id = ?
	 AND source_session_id = ? AND deleted_at IS NULL`, in.SourceRunID, in.CreateIdempotencyKey, tenantID, userID, sessionID).Take(&existing).Error
	if err == nil {
		if !recoveryFlowMatches(existing, tenantID, userID, sessionID, recoveryOf, in) {
			return errFlowCreateUsed
		}
		return flowRecoveryExistingError{id: existing.ID}
	}
	if !errors.Is(err, gorm.ErrRecordNotFound) {
		return err
	}
	var old struct {
		ID            string
		WorkspaceID   string `gorm:"column:workspace_id"`
		RecoveryRoot  string `gorm:"column:recovery_root"`
		RecoveryDepth int    `gorm:"column:recovery_depth"`
	}
	if err := tx.Raw(`SELECT id, workspace_id, recovery_root, recovery_depth FROM flow_runs
	 WHERE id = ? AND tenant_id = ? AND user_id = ? AND source_session_id = ? AND deleted_at IS NULL`,
		recoveryOf, tenantID, userID, sessionID).Scan(&old).Error; err != nil {
		return err
	}
	if old.ID == "" {
		return errFlowTaskSourceInvalid
	}
	res := tx.Exec(`SELECT id FROM workspaces WHERE id = ? FOR UPDATE`, old.WorkspaceID)
	if res.Error != nil || res.RowsAffected == 0 {
		if res.Error != nil {
			return res.Error
		}
		return errFlowTaskSourceInvalid
	}
	if err := runengine.LockWorkspacePublicationTx(tx, old.WorkspaceID); err != nil {
		return err
	}
	if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Table("flow_runs").Where("id = ?", recoveryOf).Take(&old).Error; err != nil {
		return err
	}
	if old.RecoveryDepth >= flowMaxRecoveryDepth {
		return errRecoveryDepthLimit
	}
	root := old.RecoveryRoot
	if root == "" {
		root = old.ID
	}
	var counts struct {
		Count    int64 `gorm:"column:chain_process_count"`
		Reserved int64 `gorm:"column:chain_process_reserved"`
	}
	if err := tx.Raw(`SELECT chain_process_count, chain_process_reserved FROM flow_runs WHERE id = ? FOR UPDATE`, root).Scan(&counts).Error; err != nil {
		return err
	}
	if counts.Count+counts.Reserved >= flowMaxChainProcesses {
		return errRecoveryProcessLimit
	}
	var status string
	if err := tx.Raw(`SELECT status FROM flow_runs WHERE id = ?`, recoveryOf).Scan(&status).Error; err != nil {
		return err
	}
	if status != "waiting_user" {
		return errFlowTaskSourceInvalid
	}
	now := time.Now().UTC()
	row := map[string]any{
		"id": newFlowID, "tenant_id": tenantID, "user_id": userID, "workspace_id": old.WorkspaceID,
		"source_session_id": sessionID, "source_run_id": in.SourceRunID, "create_idempotency_key": in.CreateIdempotencyKey,
		"goal": in.Goal, "status": "queued", "script": in.Script, "args_json": in.ArgsJSON, "allow_agents": in.AllowAgents,
		"current_phase": in.CurrentPhase, "recovery_of": recoveryOf, "recovery_root": root,
		"recovery_depth": old.RecoveryDepth + 1, "stop_intent": "", "publication_epoch": 0,
		"created_at": now, "updated_at": now,
	}
	// v1 表有 agent_snapshot_json 且无默认值；v2 表删除该列。按真实列形状补值，
	// 不让这个过渡桥要求调用方知道底层是哪一代 schema。
	if has, err := flowHasColumnTx(tx, "flow_runs", "agent_snapshot_json"); err != nil {
		return err
	} else if has {
		row["agent_snapshot_json"] = "{}"
	}
	if err := tx.Table("flow_runs").Create(row).Error; err != nil {
		return err
	}
	res = tx.Table("flow_runs").Where("id = ? AND status = 'waiting_user'", recoveryOf).
		Updates(map[string]any{"status": "handed_off", "handoff_flow_id": newFlowID, "stop_intent": "", "finished_at": now, "updated_at": now})
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return errFlowTaskSourceInvalid
	}
	if err := appendFlowHandoffEventTx(tx, recoveryOf, "", "", "handed_off", "已由新 Flow 接手", map[string]any{"handoffFlowId": newFlowID}); err != nil {
		return err
	}
	return s.ResolveFlowWaitingTx(tx, recoveryOf, "", newFlowID)
}

func flowHasColumnTx(tx *gorm.DB, table, column string) (bool, error) {
	var exists bool
	err := tx.Raw(`SELECT EXISTS (SELECT 1 FROM information_schema.columns
	 WHERE table_schema = current_schema() AND table_name = ? AND column_name = ?)`, table, column).Scan(&exists).Error
	return exists, err
}

// RepublishFlowWithPublicationLock 是 doc/92 §13.1 的 republish 事务。仅 blocked 可重置；
// workspace 行 NOWAIT → advisory try → flock try → Flow 行。它保留现有 RepublishFlow 的
// 返回形状，供 flow_api.go 切换到本入口；旧入口在 v2 改造前不要与新入口并用。
func (s *Store) RepublishFlowWithPublicationLock(ctx context.Context, p runengine.Principal, flowID string) (string, error) {
	visible, err := s.GetVisibleFlowV2(ctx, p, flowID)
	if err != nil {
		return "", err
	}
	var out string
	var unlock func()
	err = s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := runengine.TryLockWorkspacePublicationTx(tx, visible.WorkspaceID); err != nil {
			return err
		}
		path, err := runengine.WorkspacePublicationLockPath(s.core.WorkspaceRoot(), visible.TenantID, visible.WorkspaceID)
		if err != nil {
			return err
		}
		unlock, err = runengine.LockWorkspacePublicationFile(path)
		if err != nil {
			return err
		}
		f, err := flowVisibleV2Tx(tx, p, flowID, true)
		if err != nil {
			return err
		}
		if f.ResultPublishStatus != flowPublishBlocked {
			return errFlowRepublishState
		}
		var ws runengine.Workspace
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id = ?", f.WorkspaceID).Take(&ws).Error; err != nil {
			return err
		}
		var epoch int64
		if err := tx.Raw(`SELECT publication_epoch FROM flow_runs WHERE id = ?`, flowID).Scan(&epoch).Error; err != nil {
			return err
		}
		if ws.PublicationOrchestrationID == "flow:"+flowID && ws.PublicationEpoch == epoch {
			if err := runengine.ClearPublicationMarkTx(tx, ws.ID, ws.PublicationOrchestrationID, epoch); err != nil {
				return err
			}
		}
		res := tx.Model(&FlowRun{}).Where("id = ? AND result_publish_status = 'blocked'", flowID).
			Updates(map[string]any{"result_publish_status": flowPublishPending, "publication_epoch": 0, "result_publish_error": "", "updated_at": runengine.NowUTC()})
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return errFlowRepublishState
		}
		out = flowPublishPending
		return nil
	})
	if unlock != nil {
		defer unlock()
	}
	return out, err
}

// DropTrackedFlowRolesTx 在 dev Reset truncate 前删除仍被 call 行跟踪的 fc_ 角色。
func DropTrackedFlowRolesTx(tx *gorm.DB) error {
	var exists bool
	if err := tx.Raw(`SELECT to_regclass('flow_agent_calls') IS NOT NULL`).Scan(&exists).Error; err != nil || !exists {
		return err
	}
	// Accept call 先写 call 表再取角色目录锁；Reset 必须同序，避免目录锁→表锁反等。
	if err := tx.Exec(`LOCK TABLE flow_agent_calls IN ACCESS EXCLUSIVE MODE`).Error; err != nil {
		return err
	}
	if err := lockFlowV2RoleCatalogTx(tx); err != nil {
		return err
	}
	var hasRole bool
	if err := tx.Raw(`SELECT EXISTS (SELECT 1 FROM information_schema.columns
	 WHERE table_schema = 'public' AND table_name = 'flow_agent_calls' AND column_name = 'pg_role_name')`).Scan(&hasRole).Error; err != nil {
		return err
	}
	if !hasRole {
		return nil
	}
	var roles []string
	if err := tx.Raw(`SELECT r.rolname FROM pg_roles r WHERE r.rolname LIKE 'fc_%'
	 AND EXISTS (SELECT 1 FROM flow_agent_calls c WHERE c.pg_role_name = r.rolname)`).Scan(&roles).Error; err != nil {
		return err
	}
	if len(roles) == 0 {
		return nil
	}
	var database string
	if err := tx.Raw(`SELECT current_database()`).Scan(&database).Error; err != nil {
		return err
	}
	for _, role := range roles {
		if strings.ContainsAny(role, "\x00\r\n") {
			return fmt.Errorf("invalid flow role name")
		}
		quoted := `"` + strings.ReplaceAll(role, `"`, `""`) + `"`
		if err := tx.Exec(`SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE usename = ?`, role).Error; err != nil {
			return err
		}
		if err := tx.Exec(`REVOKE CONNECT ON DATABASE ` + `"` + strings.ReplaceAll(database, `"`, `""`) + `"` + ` FROM ` + quoted).Error; err != nil {
			return err
		}
		if err := tx.Exec(`REVOKE ALL ON SCHEMA flow_private FROM ` + quoted).Error; err != nil {
			return err
		}
		if err := tx.Exec(`REVOKE ALL ON ALL FUNCTIONS IN SCHEMA flow_private FROM ` + quoted).Error; err != nil {
			return err
		}
		if err := tx.Exec(`DROP ROLE ` + quoted).Error; err != nil {
			return err
		}
	}
	return nil
}
