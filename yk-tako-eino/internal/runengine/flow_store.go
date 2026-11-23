// flow_store.go — Flow 四表的迁移、可见性与读写方法（施工包 §6）。
//
// 纪律（AGENTS.md「闸放数据库不放进程」）：driver 租约 = flow_runs 行上的 CAS；
// 事件序号 = 锁 flow 行事务内的 MAX(event_seq)+1；accepted step 不可原地改写；
// 旧 epoch 的写一律条件更新挡住。本文件只做存储事实，编排逻辑在 flow_service.go。
package runengine

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"time"

	"gorm.io/gorm"
)

// Flow 存储层哨兵（HTTP 层按 errors.Is 映射字节，不在 handler 重拼字符串）。
var (
	errFlowNotFound      = errors.New("flow_not_found")
	errFlowCallNotFound  = errors.New("flow_call_not_found")
	errFlowStateConflict = errors.New("flow_state_conflict")
	errFlowBadCursor     = errors.New("flow_bad_cursor")
	errFlowCreateUsed    = errors.New("flow_create_key_used")
	errFlowIncidentStale = errors.New("flow_incident_stale")
	errFlowRepublishState = errors.New("flow_republish_state")
)

// migrateFlowSchema 是 Flow 的升级预置与约束（幂等；在 withStartupDDLLock 的事务里跑）。
// 存量表加列 + 四张新表 + 词表 CHECK + 部分唯一索引，全部 IF NOT EXISTS / 幂等形状。
func migrateFlowSchema(db *gorm.DB) error {
	ddls := []string{
		// runs.execution_mode（施工包 §6.1）：存量默认 agent。'dag' 模式已删除（2026-11-22）：
		// 历史行若为 'dag' 先归到 'agent'（两者的工具装配本就相同），再收紧 CHECK 到 agent|flow。
		// 改已有约束只能先 DROP 再 ADD——IF NOT EXISTS 的旧写法留不住新定义。
		`ALTER TABLE runs ADD COLUMN IF NOT EXISTS execution_mode text NOT NULL DEFAULT 'agent'`,
		`UPDATE runs SET execution_mode = 'agent' WHERE execution_mode = 'dag'`,
		`ALTER TABLE runs DROP CONSTRAINT IF EXISTS runs_execution_mode_check`,
		`ALTER TABLE runs ADD CONSTRAINT runs_execution_mode_check
		  CHECK (execution_mode IN ('agent','flow')) NOT VALID`,
		`ALTER TABLE runs VALIDATE CONSTRAINT runs_execution_mode_check`,
		// agent_notifications.flow_id（施工包 §6.1）：仅 flow_finished 使用。
		`ALTER TABLE agent_notifications ADD COLUMN IF NOT EXISTS flow_id text`,
		`CREATE INDEX IF NOT EXISTS agent_notifications_flow_id ON agent_notifications(flow_id)`,
		// flow_runs 结果发布三列（doc/89 §2.1/§4.1）：succeeded 终态事务置 pending，
		// 发布器驱动 publishing → published/blocked；result_path 存相对 content 根的逻辑路径。
		`ALTER TABLE flow_runs ADD COLUMN IF NOT EXISTS result_path text NOT NULL DEFAULT ''`,
		`ALTER TABLE flow_runs ADD COLUMN IF NOT EXISTS result_publish_status text NOT NULL DEFAULT ''`,
		`ALTER TABLE flow_runs ADD COLUMN IF NOT EXISTS result_publish_error text NOT NULL DEFAULT ''`,
		// flow_runs（施工包 §6.2）。
		`CREATE TABLE IF NOT EXISTS flow_runs (
		  id text PRIMARY KEY,
		  tenant_id text NOT NULL,
		  user_id text NOT NULL,
		  workspace_id text NOT NULL,
		  source_kind text NOT NULL DEFAULT 'flow_slash' CHECK (source_kind = 'flow_slash'),
		  source_session_id text NOT NULL,
		  source_run_id text NOT NULL,
		  create_idempotency_key text NOT NULL,
		  goal text NOT NULL,
		  status text NOT NULL DEFAULT 'queued' CHECK (status IN
		    ('queued','running','pausing','paused','stopping','stopped','needs_review','failed','succeeded')),
		  script text NOT NULL,
		  args_json text NOT NULL,
		  current_phase text NOT NULL DEFAULT '',
		  allow_agents text NOT NULL,
		  agent_snapshot_json text NOT NULL,
		  driver_lease_epoch bigint NOT NULL DEFAULT 0,
		  driver_lease_until timestamptz,
		  driver_owner text NOT NULL DEFAULT '',
		  last_heartbeat_at timestamptz,
		  final_result text,
		  error_code text NOT NULL DEFAULT '',
		  error_message text NOT NULL DEFAULT '',
		  created_at timestamptz NOT NULL DEFAULT now(),
		  started_at timestamptz,
		  finished_at timestamptz,
		  updated_at timestamptz NOT NULL DEFAULT now(),
		  deleted_at timestamptz,
		  result_path text NOT NULL DEFAULT '',
		  result_publish_status text NOT NULL DEFAULT '',
		  result_publish_error text NOT NULL DEFAULT ''
		)`,
		`CREATE UNIQUE INDEX IF NOT EXISTS flow_runs_create_idem
		  ON flow_runs (source_run_id, create_idempotency_key)`,
		`CREATE INDEX IF NOT EXISTS flow_runs_workspace_list
		  ON flow_runs(workspace_id, created_at, id) WHERE deleted_at IS NULL`,
		`CREATE INDEX IF NOT EXISTS flow_runs_driver_claim
		  ON flow_runs(status, driver_lease_until) WHERE deleted_at IS NULL`,
		`CREATE INDEX IF NOT EXISTS flow_runs_source_session ON flow_runs(source_session_id)`,
		// flow_steps（施工包 §6.3）：一个 Flow 同时至多一条 evaluating（部分唯一索引）；
		// accepted 行必须齐 agent_input/state/pending_count/accepted_at。
		`CREATE TABLE IF NOT EXISTS flow_steps (
		  flow_id text NOT NULL REFERENCES flow_runs(id) ON DELETE CASCADE,
		  step_seq bigint NOT NULL,
		  status text NOT NULL CHECK (status IN ('evaluating','accepted')),
		  agent_output_json text NOT NULL,
		  agent_input_json text,
		  state text,
		  value text,
		  error text,
		  pending_count integer,
		  created_at timestamptz NOT NULL DEFAULT now(),
		  accepted_at timestamptz,
		  PRIMARY KEY (flow_id, step_seq),
		  CHECK (status <> 'accepted' OR
		    (agent_input_json IS NOT NULL AND state IS NOT NULL AND pending_count IS NOT NULL AND accepted_at IS NOT NULL))
		)`,
		`CREATE UNIQUE INDEX IF NOT EXISTS flow_steps_one_evaluating
		  ON flow_steps(flow_id) WHERE status = 'evaluating'`,
		// flow_agent_calls（施工包 §6.4）。
		`CREATE TABLE IF NOT EXISTS flow_agent_calls (
		  id text PRIMARY KEY,
		  flow_id text NOT NULL REFERENCES flow_runs(id) ON DELETE CASCADE,
		  call_seq bigint NOT NULL,
		  node_key text,
		  phase text NOT NULL DEFAULT '',
		  agent_name text NOT NULL,
		  prompt text NOT NULL,
		  options_json text NOT NULL,
		  status text NOT NULL DEFAULT 'queued' CHECK (status IN
		    ('queued','running','succeeded','failed','outcome_unknown','cancelled')),
		  execution_session_id text,
		  current_run_id text,
		  created_step_seq bigint NOT NULL,
		  settled_step_seq bigint,
		  result text,
		  result_revision integer NOT NULL DEFAULT 0,
		  error_code text NOT NULL DEFAULT '',
		  error_message text NOT NULL DEFAULT '',
		  incident_json text,
		  incident_version integer NOT NULL DEFAULT 0,
		  stop_requested boolean NOT NULL DEFAULT false,
		  created_at timestamptz NOT NULL DEFAULT now(),
		  started_at timestamptz,
		  finished_at timestamptz,
		  updated_at timestamptz NOT NULL DEFAULT now(),
		  UNIQUE (flow_id, call_seq)
		)`,
		`CREATE UNIQUE INDEX IF NOT EXISTS flow_agent_calls_key_once
		  ON flow_agent_calls(flow_id, node_key) WHERE node_key IS NOT NULL`,
		`CREATE UNIQUE INDEX IF NOT EXISTS flow_agent_calls_session_once
		  ON flow_agent_calls(execution_session_id) WHERE execution_session_id IS NOT NULL`,
		`CREATE UNIQUE INDEX IF NOT EXISTS flow_agent_calls_run_once
		  ON flow_agent_calls(current_run_id) WHERE current_run_id IS NOT NULL`,
		`CREATE INDEX IF NOT EXISTS flow_agent_calls_ready
		  ON flow_agent_calls(flow_id, finished_at, call_seq)
		  WHERE status IN ('succeeded','failed') AND settled_step_seq IS NULL`,
		// flow_events（施工包 §6.5）。
		`CREATE TABLE IF NOT EXISTS flow_events (
		  id bigserial PRIMARY KEY,
		  flow_id text NOT NULL REFERENCES flow_runs(id) ON DELETE CASCADE,
		  event_seq bigint NOT NULL,
		  kind text NOT NULL CHECK (kind IN
		    ('phase','log','step_accepted','agent_requested','agent_running','agent_result',
		     'replayed','resumed','agent_run_continued','incident_opened','incident_resolved','failed','stopped')),
		  call_seq bigint,
		  step_seq bigint,
		  text text NOT NULL DEFAULT '',
		  payload_json text NOT NULL DEFAULT '{}',
		  created_at timestamptz NOT NULL DEFAULT now(),
		  UNIQUE (flow_id, event_seq)
		)`,
		`CREATE INDEX IF NOT EXISTS flow_events_page ON flow_events(flow_id, event_seq)`,
	}
	for _, ddl := range ddls {
		if err := db.Exec(ddl).Error; err != nil {
			return fmt.Errorf("flow 迁移: %w", err)
		}
	}
	return nil
}

// flowVisible 读一行 Flow 并判可见性（施工包 §5.3）：登录且对来源会话有可见性
// （owner 或 tenant-visible），不存在/跨租户/不可见/已删除统一 errFlowNotFound（不泄露存在性）。
func (s *Store) flowVisible(ctx context.Context, p principal, flowID string) (FlowRun, error) {
	var rows []FlowRun
	err := s.db.WithContext(ctx).Raw(`
SELECT f.* FROM flow_runs f
 WHERE f.id = ? AND f.tenant_id = ? AND f.deleted_at IS NULL
   AND (f.user_id = ? OR EXISTS (
         SELECT 1 FROM sessions s2
          WHERE s2.id = f.source_session_id AND s2.deleted_at IS NULL
            AND (s2.user_id = ? OR (s2.visibility = 'tenant'))))`,
		flowID, p.TenantID, p.UserID, p.UserID).Scan(&rows).Error
	if err != nil {
		return FlowRun{}, err
	}
	if len(rows) == 0 {
		return FlowRun{}, errFlowNotFound
	}
	return rows[0], nil
}

// flowDerivedStatus 读侧派生状态：需要 driver 的业务状态 + 租约过期 = interrupted。
func flowDerivedStatus(f FlowRun) string {
	if flowActiveStatuses(f.Status) {
		if f.DriverLeaseUntil == nil || !f.DriverLeaseUntil.After(time.Now()) {
			return flowDerivedInterrupted
		}
	}
	return f.Status
}

// flowHealth 读侧派生：runner 超 15 秒无心跳而租约仍有效 = unresponsive。
func flowHealth(f FlowRun) string {
	if f.Status == flowStatusRunning && f.DriverLeaseUntil != nil && f.DriverLeaseUntil.After(time.Now()) {
		if f.LastHeartbeatAt == nil || time.Since(*f.LastHeartbeatAt) > flowUnresponsiveAfter {
			return "unresponsive"
		}
	}
	return "normal"
}

// ---- 游标（施工包 §5.4/§5.5）：base64url 无填充 JSON ----

type flowListCursor struct {
	CreatedAt   time.Time `json:"createdAt"`
	ID          string    `json:"id"`
	WorkspaceID string    `json:"workspaceId"`
	SessionID   string    `json:"sessionId"`
}

type flowStepsCursor struct {
	FlowID  string `json:"flowId"`
	StepSeq int64  `json:"stepSeq"`
}

type flowHistoryCursor struct {
	FlowID   string `json:"flowId"`
	EventSeq int64  `json:"eventSeq"`
}

func encodeFlowCursor(v any) string {
	b, _ := json.Marshal(v)
	return base64.RawURLEncoding.EncodeToString(b)
}

func decodeFlowCursor(raw string, v any) error {
	b, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil {
		return errFlowBadCursor
	}
	if err := json.Unmarshal(b, v); err != nil {
		return errFlowBadCursor
	}
	return nil
}

// ListFlows 项目 Flow 列表（施工包 §5.4）：默认 limit=20、最大 100；游标与过滤条件
// 不一致 / 格式错误 / 字段不完整 → errFlowBadCursor（400 120101）。
// 项目不可见 = ErrWorkspaceNotFound（404 114001）；sessionId 只是过滤（不存在 = 空数组）。
func (s *Store) ListFlows(ctx context.Context, p principal, workspaceID, sessionID, cursor string, limit int) ([]FlowRun, string, error) {
	if _, err := s.VisibleWorkspace(ctx, workspaceID, p.TenantID, p.UserID); err != nil {
		return nil, "", err
	}
	if limit <= 0 {
		limit = 20
	}
	if limit > 100 {
		limit = 100
	}
	fetch := limit + 1
	args := []any{p.TenantID, workspaceID}
	where := `f.tenant_id = ? AND f.workspace_id = ? AND f.deleted_at IS NULL`
	if sessionID != "" {
		where += ` AND f.source_session_id = ?`
		args = append(args, sessionID)
	}
	if cursor != "" {
		var c flowListCursor
		if err := decodeFlowCursor(cursor, &c); err != nil {
			return nil, "", err
		}
		// 游标必须与过滤条件一致（workspaceId 对齐路径；sessionId 对齐过滤）。
		if c.WorkspaceID != workspaceID || c.SessionID != sessionID || c.ID == "" || c.CreatedAt.IsZero() {
			return nil, "", errFlowBadCursor
		}
		where += ` AND (f.created_at, f.id) > (?, ?)`
		args = append(args, c.CreatedAt, c.ID)
	}
	args = append(args, fetch)
	var rows []FlowRun
	if err := s.db.WithContext(ctx).Raw(
		`SELECT f.* FROM flow_runs f WHERE `+where+` ORDER BY f.created_at, f.id LIMIT ?`,
		args...).Scan(&rows).Error; err != nil {
		return nil, "", err
	}
	next := ""
	if len(rows) > limit {
		rows = rows[:limit]
		last := rows[len(rows)-1]
		next = encodeFlowCursor(flowListCursor{
			CreatedAt: last.CreatedAt, ID: last.ID,
			WorkspaceID: workspaceID, SessionID: sessionID,
		})
	}
	return rows, next, nil
}

// flowCountsFor 统计一个 Flow 的调用计数（counts.attention = 有 pending 项的 call 数，
// 不是工具项数——施工包 §5.4）。
func (s *Store) flowCountsFor(ctx context.Context, flowID string) (flowCounts, error) {
	var out flowCounts
	err := s.db.WithContext(ctx).Raw(`
SELECT COUNT(*) AS total,
       COALESCE(SUM(CASE WHEN status = 'queued' THEN 1 ELSE 0 END), 0) AS queued,
       COALESCE(SUM(CASE WHEN status IN ('running','outcome_unknown') THEN 1 ELSE 0 END), 0) AS running,
       COALESCE(SUM(CASE WHEN status = 'succeeded' THEN 1 ELSE 0 END), 0) AS succeeded,
       COALESCE(SUM(CASE WHEN status = 'failed' THEN 1 ELSE 0 END), 0) AS failed
  FROM flow_agent_calls WHERE flow_id = ?`, flowID).Scan(&out).Error
	if err != nil {
		return out, err
	}
	// attention = 有 pending 项的 call 数（Go 解析；LIKE 会被 args/evidence 里的字面量骗）。
	var rows []struct {
		IncidentJSON *string
	}
	if err := s.db.WithContext(ctx).Raw(
		`SELECT incident_json FROM flow_agent_calls WHERE flow_id = ?`, flowID).Scan(&rows).Error; err != nil {
		return out, err
	}
	for _, r := range rows {
		set, ok, perr := parseIncidentSet(r.IncidentJSON)
		if perr != nil {
			return out, perr
		}
		if !ok {
			continue
		}
		for _, it := range set.Items {
			if it.Status == "pending" {
				out.Attention++
				break
			}
		}
	}
	return out, nil
}

// GetFlowDetail 详情（施工包 §5.4）。agent_snapshot_json 不透出。
func (s *Store) GetFlowDetail(ctx context.Context, p principal, flowID string) (flowDetail, error) {
	f, err := s.flowVisible(ctx, p, flowID)
	if err != nil {
		return flowDetail{}, err
	}
	var calls []FlowAgentCall
	if err := s.db.WithContext(ctx).
		Where("flow_id = ?", flowID).Order("call_seq").Find(&calls).Error; err != nil {
		return flowDetail{}, err
	}
	views := make([]flowCallView, 0, len(calls))
	for _, c := range calls {
		v, err := flowCallViewOf(c)
		if err != nil {
			return flowDetail{}, err
		}
		views = append(views, v)
	}
	counts, err := s.flowCountsFor(ctx, flowID)
	if err != nil {
		return flowDetail{}, err
	}
	_ = counts // counts 进列表；详情不重复承载（页面由 calls[] 自行汇总）
	var allow []string
	if err := json.Unmarshal([]byte(f.AllowAgents), &allow); err != nil {
		return flowDetail{}, err
	}
	var argsRaw json.RawMessage
	if f.ArgsJSON != "" {
		argsRaw = json.RawMessage(f.ArgsJSON)
	} else {
		argsRaw = json.RawMessage("null")
	}
	detail := flowDetail{
		FlowID: f.ID, WorkspaceID: f.WorkspaceID,
		SourceSessionID: f.SourceSessionID, SourceRunID: f.SourceRunID,
		Goal: f.Goal, Status: flowDerivedStatus(f), Health: flowHealth(f),
		CurrentPhase: f.CurrentPhase, Script: f.Script,
		Args: argsRaw, AllowAgents: allow, Calls: views,
		DriverEpoch: f.DriverLeaseEpoch, LastHeartbeatAt: f.LastHeartbeatAt,
		CreatedAt: f.CreatedAt, StartedAt: f.StartedAt,
		FinishedAt: f.FinishedAt, UpdatedAt: f.UpdatedAt,
		ResultPath: f.ResultPath, ResultPublishStatus: f.ResultPublishStatus,
		ResultPublishError: f.ResultPublishError,
	}
	if f.FinalResult != nil {
		detail.HasResult = true
		detail.Result = json.RawMessage(*f.FinalResult)
	}
	if f.ErrorCode != "" {
		detail.Error = &flowErrorView{Code: f.ErrorCode, Message: f.ErrorMessage}
	}
	return detail, nil
}

func flowCallViewOf(c FlowAgentCall) (flowCallView, error) {
	v := flowCallView{
		CallID: c.ID, CallSeq: c.CallSeq, Phase: c.Phase,
		Agent: c.AgentName, Prompt: c.Prompt, Status: c.Status,
		CreatedAt: c.CreatedAt, StartedAt: c.StartedAt, FinishedAt: c.FinishedAt,
	}
	var opt struct {
		Key          string          `json:"key"`
		Label        string          `json:"label"`
		OutputSchema json.RawMessage `json:"outputSchema"`
	}
	if err := json.Unmarshal([]byte(c.OptionsJSON), &opt); err != nil {
		return v, err
	}
	v.Key = opt.Key
	v.Label = opt.Label
	v.OutputSchema = opt.OutputSchema
	if c.CurrentRunID != nil {
		v.RunID = *c.CurrentRunID
	}
	if c.Result != nil {
		v.HasResult = true
		v.Result = json.RawMessage(*c.Result)
	}
	if c.ErrorCode != "" {
		v.Error = &flowErrorView{Code: c.ErrorCode, Message: c.ErrorMessage}
	}
	if c.IncidentJSON != nil && *c.IncidentJSON != "" {
		var set incidentSet
		if err := json.Unmarshal([]byte(*c.IncidentJSON), &set); err != nil {
			return v, err
		}
		items := make([]flowIncidentItemView, 0, len(set.Items))
		pending := 0
		for _, it := range set.Items {
			if it.Status == "pending" {
				pending++
			}
			items = append(items, flowIncidentItemView{
				IncidentID: it.IncidentID, Status: it.Status, RunID: it.RunID,
				JournalSeq: it.JournalSeq, ToolCallID: it.ToolCallID, ToolName: it.ToolName,
				Args: it.Args, Decision: it.Decision, Verification: it.Verification,
				Evidence: it.Evidence,
			})
		}
		v.Incident = &flowIncident{Version: c.IncidentVersion, PendingCount: pending, Items: items}
	}
	return v, nil
}

// ListFlowSteps 步分页（施工包 §5.5）：默认 20、最大 100；evaluating 行的
// agentInput/state/value/error/pendingCount/acceptedAt 为 null；accepted 的空 agentInput 是 []。
func (s *Store) ListFlowSteps(ctx context.Context, p principal, flowID, cursor string, limit int) ([]flowStepView, string, error) {
	if _, err := s.flowVisible(ctx, p, flowID); err != nil {
		return nil, "", err
	}
	if limit <= 0 {
		limit = 20
	}
	if limit > 100 {
		limit = 100
	}
	where := `flow_id = ?`
	args := []any{flowID}
	if cursor != "" {
		var c flowStepsCursor
		if err := decodeFlowCursor(cursor, &c); err != nil {
			return nil, "", err
		}
		if c.FlowID != flowID {
			return nil, "", errFlowBadCursor
		}
		where += ` AND step_seq > ?`
		args = append(args, c.StepSeq)
	}
	var rows []FlowStep
	if err := s.db.WithContext(ctx).
		Where(where, args...).Order("step_seq").Limit(limit + 1).Find(&rows).Error; err != nil {
		return nil, "", err
	}
	next := ""
	if len(rows) > limit {
		rows = rows[:limit]
		next = encodeFlowCursor(flowStepsCursor{FlowID: flowID, StepSeq: rows[len(rows)-1].StepSeq})
	}
	views := make([]flowStepView, 0, len(rows))
	for _, r := range rows {
		v := flowStepView{
			StepSeq: r.StepSeq, Status: r.Status,
			AgentOutput: json.RawMessage(r.AgentOutputJSON),
			CreatedAt:   r.CreatedAt, AcceptedAt: r.AcceptedAt,
		}
		if r.Status == "accepted" {
			if r.AgentInputJSON != nil && *r.AgentInputJSON != "" {
				v.AgentInput = json.RawMessage(*r.AgentInputJSON)
			} else {
				v.AgentInput = json.RawMessage("[]")
			}
			v.State = r.State
			if r.Value != nil {
				v.Value = json.RawMessage(*r.Value)
			}
			if r.Error != nil {
				v.Error = json.RawMessage(*r.Error)
			}
			v.PendingCount = r.PendingCount
		}
		views = append(views, v)
	}
	return views, next, nil
}

// ListFlowHistory 历史分页（施工包 §5.5）：默认 50、最大 200；payload 必须是合法 JSON 值。
func (s *Store) ListFlowHistory(ctx context.Context, p principal, flowID, cursor string, limit int) ([]flowEventView, string, error) {
	if _, err := s.flowVisible(ctx, p, flowID); err != nil {
		return nil, "", err
	}
	if limit <= 0 {
		limit = 50
	}
	if limit > 200 {
		limit = 200
	}
	where := `flow_id = ?`
	args := []any{flowID}
	if cursor != "" {
		var c flowHistoryCursor
		if err := decodeFlowCursor(cursor, &c); err != nil {
			return nil, "", err
		}
		if c.FlowID != flowID {
			return nil, "", errFlowBadCursor
		}
		where += ` AND event_seq > ?`
		args = append(args, c.EventSeq)
	}
	var rows []FlowEvent
	if err := s.db.WithContext(ctx).
		Where(where, args...).Order("event_seq").Limit(limit + 1).Find(&rows).Error; err != nil {
		return nil, "", err
	}
	next := ""
	if len(rows) > limit {
		rows = rows[:limit]
		next = encodeFlowCursor(flowHistoryCursor{FlowID: flowID, EventSeq: rows[len(rows)-1].EventSeq})
	}
	views := make([]flowEventView, 0, len(rows))
	for _, r := range rows {
		views = append(views, flowEventView{
			EventSeq: r.EventSeq, Kind: r.Kind, CallSeq: r.CallSeq, StepSeq: r.StepSeq,
			Text: r.Text, Payload: json.RawMessage(r.PayloadJSON), CreatedAt: r.CreatedAt,
		})
	}
	return views, next, nil
}

// appendFlowEventTx 在锁 flow 行的事务内分配 event_seq 并追加（施工包 §6.5：
// 不接受进程内计数作为多副本真源）。payloadText 必须已是合法 JSON。
func appendFlowEventTx(tx *gorm.DB, flowID, kind string, callSeq, stepSeq *int64, text, payloadJSON string) error {
	var seq int64
	if err := tx.Raw(
		`SELECT COALESCE(MAX(event_seq), 0) + 1 FROM flow_events WHERE flow_id = ?`,
		flowID).Scan(&seq).Error; err != nil {
		return err
	}
	if payloadJSON == "" {
		payloadJSON = "{}"
	}
	return tx.Exec(
		`INSERT INTO flow_events (flow_id, event_seq, kind, call_seq, step_seq, text, payload_json, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, now())`,
		flowID, seq, kind, callSeq, stepSeq, text, payloadJSON).Error
}

// lockFlowRowTx 锁 flow_runs 行（FOR UPDATE）。所有状态迁移与事件分配共用这道锁序：
// Flow → call → execution session → run（施工包 §9.2a）。
func lockFlowRowTx(tx *gorm.DB, flowID string) (FlowRun, error) {
	var rows []FlowRun
	if err := tx.Raw(`SELECT * FROM flow_runs WHERE id = ? FOR UPDATE`, flowID).Scan(&rows).Error; err != nil {
		return FlowRun{}, err
	}
	if len(rows) == 0 {
		return FlowRun{}, errFlowNotFound
	}
	return rows[0], nil
}

// PauseFlow 暂停（施工包 §5.6）：running/queued → 202 pausing；已是 pausing/paused → 200 当前态；
// 其他状态 → errFlowStateConflict。
func (s *Store) PauseFlow(ctx context.Context, p principal, flowID string) (string, bool, error) {
	var out string
	changed := false
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		f, err := s.flowVisibleTx(tx, p, flowID)
		if err != nil {
			return err
		}
		switch f.Status {
		case flowStatusRunning, flowStatusQueued:
			if err := tx.Exec(
				`UPDATE flow_runs SET status = 'pausing', updated_at = now() WHERE id = ? AND status IN ('running','queued')`,
				flowID).Error; err != nil {
				return err
			}
			out = flowStatusPausing
			changed = true
			return appendFlowEventTx(tx, flowID, flowEventStopped, nil, nil, "用户请求暂停", `{"reason":"pause_requested"}`)
		case flowStatusPausing, flowStatusPaused:
			out = flowDerivedStatus(f)
			return nil
		default:
			return errFlowStateConflict
		}
	})
	return out, changed, err
}

// flowFinishPausing 把 pausing 收口为 paused（施工包 §7.1：runner 退出后进入 paused）。
// 两条路径：driver 退出前自报（要求 epoch 匹配，旧代写 0 行）；对账兜底（queued 无 driver
// 的 pausing，或 driver 已死的 pausing——租约过期且 epoch 不再前进）。
// 写 paused 的同时让租约过期（paused 不持有有效 driver 租约），并写一条可解释事件。
func (s *Store) flowFinishPausing(ctx context.Context, flowID string, epoch int64) (bool, error) {
	wrote := false
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		f, err := lockFlowRowTx(tx, flowID)
		if err != nil {
			return err
		}
		if f.Status != flowStatusPausing {
			return nil
		}
		// driver 自报必须带自己的 epoch；对账兜底（epoch==0）要求租约已过期。
		if epoch > 0 {
			if f.DriverLeaseEpoch != epoch {
				return nil // 旧代：0 行
			}
		} else {
			if f.DriverLeaseUntil != nil && f.DriverLeaseUntil.After(time.Now()) {
				return nil // 还有有效 driver 在收尾，等它自己报
			}
		}
		res := tx.Exec(
			`UPDATE flow_runs SET status = 'paused', driver_lease_until = now() - interval '1 second',
			    driver_owner = '', updated_at = now()
			  WHERE id = ? AND status = 'pausing'`, flowID)
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return nil
		}
		wrote = true
		return appendFlowEventTx(tx, flowID, flowEventStopped, nil, nil,
			"暂停完成（runner 已退出，历史与在途结果保留）", `{"reason":"paused"}`)
	})
	if err == nil && wrote {
		s.PublishEvent(ctx, "", eventFlowsChanged, flowID)
	}
	return wrote, err
}

// ReconcilePausingFlows 对账收口 pausing（施工包 §7.1）：queued 转来的 pausing 没有 driver，
// 只能由调度落 paused；running 转来但 driver 已死（租约过期）同样兜底。有效租约在的
// pausing 留给 driver 自己收尾（它会在退出 runner 后写 paused）。
func (s *Store) ReconcilePausingFlows(ctx context.Context) error {
	var flows []FlowRun
	if err := s.db.WithContext(ctx).Raw(
		`SELECT * FROM flow_runs WHERE status = 'pausing' AND deleted_at IS NULL
		   AND (driver_lease_until IS NULL OR driver_lease_until < now())`).Scan(&flows).Error; err != nil {
		return err
	}
	for _, f := range flows {
		if _, err := s.flowFinishPausing(ctx, f.ID, 0); err != nil {
			log.Printf("flow pausing reconcile %s: %v", f.ID, err)
		}
	}
	return nil
}

// ReconcilePendingResultPublish 补发 Flow 结果发布（doc/89 §2.1/§4.4）：succeeded 且
// pending 的逐条发布（每轮 LIMIT 16）；publishing 残留（driver 死在发布中途，updated_at
// 超过 2 倍租约）回置 pending 后同批处理。blocked 永不自动重放（doc/74 §9.3 语义：
// 失败可能是权限/磁盘类，盲目重试只会刷屏，等详情页显式 republish）。
func (s *Store) ReconcilePendingResultPublish(ctx context.Context) error {
	stale := 2 * s.leaseTTL
	if err := s.db.WithContext(ctx).Exec(
		`UPDATE flow_runs SET result_publish_status = 'pending', updated_at = now()
		  WHERE result_publish_status = 'publishing' AND updated_at < now() - make_interval(secs => ?)`,
		stale.Seconds()).Error; err != nil {
		return err
	}
	var flows []FlowRun
	if err := s.db.WithContext(ctx).Raw(
		`SELECT id, tenant_id FROM flow_runs
		  WHERE status = 'succeeded' AND result_publish_status = 'pending' AND deleted_at IS NULL
		  ORDER BY updated_at LIMIT 16`).Scan(&flows).Error; err != nil {
		return err
	}
	for _, f := range flows {
		changed, _, err := s.publishFlowResult(ctx, f.ID)
		if err != nil {
			// blocked：原因已由 publishFlowResult 落库并记日志，继续下一条。
			continue
		}
		if changed {
			s.PublishEvent(ctx, f.TenantID, eventFlowsChanged, f.ID)
		}
	}
	return nil
}

// RepublishFlow 把 blocked 的结果发布回置 pending（doc/89 §2.4），由下一轮 reconcile
// 领走实际发布。其他状态（published/publishing/pending/空）回 errFlowRepublishState
// （HTTP 400 120106）——重复点击或状态错乱不制造新的发布任务。
func (s *Store) RepublishFlow(ctx context.Context, p principal, flowID string) (string, error) {
	var out string
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		f, err := s.flowVisibleTx(tx, p, flowID)
		if err != nil {
			return err
		}
		if f.ResultPublishStatus != flowPublishBlocked {
			return errFlowRepublishState
		}
		res := tx.Exec(
			`UPDATE flow_runs SET result_publish_status = 'pending', result_publish_error = '', updated_at = now()
			  WHERE id = ? AND result_publish_status = 'blocked'`, flowID)
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return errFlowRepublishState // 并发已改态，按不可重发回
		}
		out = flowPublishPending
		return nil
	})
	return out, err
}

// StopFlow 停止（施工包 §5.6/§9.3）：活跃/待审/暂停/派生中断 → stopping；stopping/stopped 幂等回当前态。
func (s *Store) StopFlow(ctx context.Context, p principal, flowID string) (string, bool, error) {
	var out string
	changed := false
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		f, err := s.flowVisibleTx(tx, p, flowID)
		if err != nil {
			return err
		}
		switch f.Status {
		case flowStatusQueued, flowStatusRunning, flowStatusPausing, flowStatusPaused, flowStatusNeedsReview:
			if err := tx.Exec(
				`UPDATE flow_runs SET status = 'stopping', updated_at = now() WHERE id = ? AND status IN
				   ('queued','running','pausing','paused','needs_review')`,
				flowID).Error; err != nil {
				return err
			}
			// 活跃/未知 call 置 stop_requested（施工包 §6.4：queued 未开始 call 不置，
			// 保留给显式 resume）。
			if err := tx.Exec(
				`UPDATE flow_agent_calls SET stop_requested = true, updated_at = now()
				  WHERE flow_id = ? AND status IN ('running','outcome_unknown')`,
				flowID).Error; err != nil {
				return err
			}
			out = flowStatusStopping
			changed = true
			return appendFlowEventTx(tx, flowID, flowEventStopped, nil, nil, "用户请求停止", "{}")
		case flowStatusStopping, flowStatusStopped:
			out = flowStatusStopping
			if f.Status == flowStatusStopped {
				out = flowStatusStopped
			}
			return nil
		default:
			return errFlowStateConflict
		}
	})
	return out, changed, err
}

// flowVisibleTx 在既有事务里做可见性判定（锁序：先锁 flow 行再判权）。
func (s *Store) flowVisibleTx(tx *gorm.DB, p principal, flowID string) (FlowRun, error) {
	var rows []FlowRun
	if err := tx.Raw(`
SELECT f.* FROM flow_runs f
 WHERE f.id = ? AND f.tenant_id = ? AND f.deleted_at IS NULL
   AND (f.user_id = ? OR EXISTS (
         SELECT 1 FROM sessions s2
          WHERE s2.id = f.source_session_id AND s2.deleted_at IS NULL
            AND (s2.user_id = ? OR (s2.visibility = 'tenant'))))
 FOR UPDATE OF f`,
		flowID, p.TenantID, p.UserID, p.UserID).Scan(&rows).Error; err != nil {
		return FlowRun{}, err
	}
	if len(rows) == 0 {
		return FlowRun{}, errFlowNotFound
	}
	return rows[0], nil
}

// ResumeFlow 显式继续（施工包 §5.6）：paused/stopped 及非 stopping 的派生 interrupted，
// 全 Flow 无 pending incident → queued；有 pending → errFlowStateConflict（409 120103）；
// stopping 的派生 interrupted → stopping（只继续清理）；queued/running 重复请求回当前态。
func (s *Store) ResumeFlow(ctx context.Context, p principal, flowID string) (string, bool, error) {
	var out string
	changed := false
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		f, err := s.flowVisibleTx(tx, p, flowID)
		if err != nil {
			return err
		}
		status := f.Status
		if flowActiveStatuses(status) && (f.DriverLeaseUntil == nil || !f.DriverLeaseUntil.After(time.Now())) {
			status = flowDerivedInterrupted
		}
		switch status {
		case flowStatusQueued, flowStatusRunning:
			out = status
			return nil
		case flowStatusStopping:
			// stopping（含其派生）：只继续清理，不放行工作（施工包 §5.6）。
			out = flowStatusStopping
			return nil
		case flowStatusPausing:
			// 施工包 §5.6：pausing 不是可 resume 的稳定态——driver 正在退出清理，
			// resume 必须等它落 paused（或用户 stop）。直接改 queued 不换 epoch 会让
			// 旧 driver 与新的 queued 并存。
			return errFlowStateConflict
		case flowStatusPaused, flowStatusStopped, flowDerivedInterrupted:
			if status == flowStatusPaused || status == flowStatusStopped || status == flowDerivedInterrupted {
				pending, perr := s.flowPendingIncidentCount(ctx, tx, flowID)
				if perr != nil {
					return perr
				}
				if pending > 0 {
					return errFlowStateConflict
				}
				if err := tx.Exec(
					`UPDATE flow_runs SET status = 'queued', updated_at = now() WHERE id = ?`,
					flowID).Error; err != nil {
					return err
				}
				out = flowStatusQueued
				changed = true
				return appendFlowEventTx(tx, flowID, flowEventResumed, nil, nil, "用户显式继续", "{}")
			}
			// stopping（含派生）：只继续清理，不放行工作。
			out = flowStatusStopping
			return nil
		default:
			return errFlowStateConflict
		}
	})
	return out, changed, err
}

// ClaimQueuedFlow 领取（施工包 §7.3）：调度器只自动领取 queued；每租户最多 maxDrivers 个
// 有效 driver（按 PG 有效租约计数，超过留 queued）。领取 = epoch+1 + 续租约 + queued→running。
// 返回 claimed=false 表示没领到（满了或被别人抢了）。
func (s *Store) ClaimQueuedFlow(ctx context.Context, owner string, leaseTTL time.Duration, maxDrivers int) (FlowRun, bool, error) {
	var claimed FlowRun
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// 候选按 created_at 排；行锁串行化多副本竞争。
		var rows []FlowRun
		if err := tx.Raw(
			`SELECT * FROM flow_runs WHERE status = 'queued' AND deleted_at IS NULL
			  ORDER BY created_at, id LIMIT 8 FOR UPDATE SKIP LOCKED`).Scan(&rows).Error; err != nil {
			return err
		}
		if len(rows) == 0 {
			return nil
		}
		f := rows[0]
		// 每租户有效 driver 上限：数本租户「状态需要 driver 且租约仍有效」的 Flow（不含本行）。
		var live int64
		if err := tx.Raw(
			`SELECT COUNT(*) FROM flow_runs
			  WHERE tenant_id = ? AND status IN ('running','pausing','stopping')
			    AND driver_lease_until > now() AND id <> ?`,
			f.TenantID, f.ID).Scan(&live).Error; err != nil {
			return err
		}
		if int(live) >= maxDrivers {
			return nil
		}
		res := tx.Exec(
			`UPDATE flow_runs SET status = 'running', driver_lease_epoch = driver_lease_epoch + 1,
			   driver_lease_until = now() + make_interval(secs => ?), driver_owner = ?,
			   started_at = COALESCE(started_at, now()), updated_at = now()
			 WHERE id = ? AND status = 'queued'`,
			leaseTTL.Seconds(), owner, f.ID)
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return nil
		}
		claimed = f
		claimed.Status = flowStatusRunning
		claimed.DriverLeaseEpoch++
		return nil
	})
	if err != nil {
		return FlowRun{}, false, err
	}
	if claimed.ID == "" {
		return FlowRun{}, false, nil
	}
	return claimed, true, nil
}

// RenewFlowLease driver 续约 CAS（施工包 §7.1）：0 行 = 租约已不属于本 driver（被接管/停止）。
func (s *Store) RenewFlowLease(ctx context.Context, flowID string, epoch int64, owner string, leaseTTL time.Duration) (bool, error) {
	res := s.db.WithContext(ctx).Exec(
		`UPDATE flow_runs SET driver_lease_until = now() + make_interval(secs => ?), updated_at = now()
		  WHERE id = ? AND driver_lease_epoch = ? AND driver_owner = ?
		    AND status IN ('running','pausing','stopping')`,
		leaseTTL.Seconds(), flowID, epoch, owner)
	if res.Error != nil {
		return false, res.Error
	}
	return res.RowsAffected == 1, nil
}

// TouchFlowHeartbeat 更新心跳（只改行，不写 events——施工包 §6.5）。
func (s *Store) TouchFlowHeartbeat(ctx context.Context, flowID string, epoch int64) {
	_ = s.db.WithContext(ctx).Exec(
		`UPDATE flow_runs SET last_heartbeat_at = now()
		  WHERE id = ? AND driver_lease_epoch = ?`, flowID, epoch).Error
}

// RunExecutionMode 读一场 run 的 execution_mode（恢复装配按持久模式分流）。
func (s *Store) RunExecutionMode(ctx context.Context, runID RunID) (string, error) {
	var rows []struct {
		ExecutionMode string
	}
	err := s.db.WithContext(ctx).Raw(
		`SELECT COALESCE(execution_mode, 'agent') AS execution_mode FROM runs WHERE id = ?`,
		runID).Scan(&rows).Error
	if err != nil || len(rows) == 0 {
		return "", err
	}
	return rows[0].ExecutionMode, nil
}

// newFlowID / newFlowCallID 生成 fl_/fc_ 前缀 ULID。
func newFlowID() (string, error)  { return newRowID("fl_") }
func newFlowCallID() (string, error) { return newRowID("fc_") }
