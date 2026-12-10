package flow

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"yk-tako-eino/internal/runengine"
)

// v2 错误供 HTTP 层映射 404/409/429；不沿用 v1 的 incident/step 错误。
var (
	ErrFlowV2NotFound      = errors.New("flow not found")
	ErrFlowV2CursorInvalid = errors.New("invalid flow cursor")
	ErrFlowV2StateConflict = errors.New("flow state conflict")
	ErrFlowV2Busy          = errors.New("flow workspace or tenant is busy")
	ErrFlowV2Quota         = errors.New("flow quota exceeded")
	ErrFlowV2ProcessLimit  = errors.New("flow process limit exceeded")
	ErrFlowV2LeaseConflict = errors.New("flow driver lease conflict")
	ErrFlowV2Clearance     = errors.New("flow process groups are not empty")
)

const (
	FlowEventStreamFlowsChanged         = "flows_changed"
	FlowEventStreamNotificationsChanged = "flow_notifications_changed"
)

var (
	flowV2IDPattern     = regexp.MustCompile(`^[A-Za-z0-9_-]{1,96}$`)
	flowV2SHA256Pattern = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

func validFlowCallID(id string) bool { return flowV2IDPattern.MatchString(id) }
func flowCallRoleName(callID string) string {
	return "fc_" + strings.ToLower(strings.ReplaceAll(callID, "-", "_"))
}
func newFlowV2ID(prefix string) string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	return prefix + hex.EncodeToString(b[:])
}
func flowV2Now() time.Time    { return time.Now().UTC() }
func flowV2Ptr[T any](v T) *T { return &v }

func encodeFlowV2Cursor(v any) string {
	b, _ := json.Marshal(v)
	return base64.RawURLEncoding.EncodeToString(b)
}
func decodeFlowV2Cursor(raw string, v any) error {
	if raw == "" {
		return nil
	}
	b, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil || len(b) > 4096 {
		return ErrFlowV2CursorInvalid
	}
	if err := json.Unmarshal(b, v); err != nil {
		return ErrFlowV2CursorInvalid
	}
	return nil
}

type FlowV2ListQuery struct {
	TenantID    string
	UserID      string
	WorkspaceID string
	SessionID   string
	Status      string
	Cursor      string
	Limit       int
}

func flowVisibleV2Tx(tx *gorm.DB, p runengine.Principal, flowID string, lock bool) (FlowRun, error) {
	var f FlowRun
	q := tx.Where("tenant_id=? AND user_id=? AND id=? AND deleted_at IS NULL", p.TenantID, p.UserID, flowID)
	if lock {
		q = q.Clauses(clause.Locking{Strength: "UPDATE"})
	}
	if err := q.First(&f).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return f, ErrFlowV2NotFound
		}
		return f, err
	}
	return f, nil
}

// lockFlowExecutionV2Tx 先用无锁读取定位 Flow，再按全局顺序锁 Flow → execution。
// execution 主键不可变，因此定位读取不会成为加锁顺序的一部分；真正写入前两条锁都会重新取得。
func lockFlowExecutionV2Tx(tx *gorm.DB, executionID string) (FlowRun, FlowExecution, error) {
	var ref FlowExecution
	if err := tx.Where("id=?", executionID).First(&ref).Error; err != nil {
		return FlowRun{}, FlowExecution{}, err
	}
	var f FlowRun
	if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id=?", ref.FlowID).First(&f).Error; err != nil {
		return FlowRun{}, FlowExecution{}, err
	}
	var e FlowExecution
	if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id=? AND flow_id=?", ref.ID, f.ID).First(&e).Error; err != nil {
		return FlowRun{}, FlowExecution{}, err
	}
	return f, e, nil
}

func (s *Store) GetVisibleFlowV2(ctx context.Context, p runengine.Principal, flowID string) (FlowRun, error) {
	var f FlowRun
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var err error
		f, err = flowVisibleV2Tx(tx, p, flowID, false)
		return err
	})
	return f, err
}

func flowV2NextEventTx(tx *gorm.DB, flowID string) (int64, error) {
	var seq int64
	err := tx.Raw(`SELECT coalesce(max(event_seq),0)+1 FROM flow_events WHERE flow_id=?`, flowID).Scan(&seq).Error
	return seq, err
}
func appendFlowV2EventTx(tx *gorm.DB, f FlowRun, kind, text, payload string, executionID, callID *string) error {
	seq, err := flowV2NextEventTx(tx, f.ID)
	if err != nil {
		return err
	}
	if payload == "" {
		payload = "{}"
	}
	return tx.Exec(`INSERT INTO flow_events(flow_id,execution_id,call_id,event_seq,kind,text,payload)
	  VALUES(?,?,?,?,?,?,?::jsonb)`, f.ID, executionID, callID, seq, kind, text, payload).Error
}

type flowV2RecoveryCount struct {
	Count    int64
	Reserved int64
}

func flowV2RecoveryCounts(tx *gorm.DB, flows []FlowRun) (map[string]flowV2RecoveryCount, error) {
	roots := make([]string, 0, len(flows))
	seen := make(map[string]bool, len(flows))
	for _, f := range flows {
		root := f.RecoveryRoot
		if root == "" {
			root = f.ID
		}
		if !seen[root] {
			seen[root] = true
			roots = append(roots, root)
		}
	}
	out := make(map[string]flowV2RecoveryCount, len(roots))
	if len(roots) == 0 {
		return out, nil
	}
	var rows []struct {
		ID                   string
		ChainProcessCount    int64
		ChainProcessReserved int64
	}
	if err := tx.Raw(`SELECT id,chain_process_count,chain_process_reserved FROM flow_runs WHERE id IN ?`, roots).Scan(&rows).Error; err != nil {
		return nil, err
	}
	for _, row := range rows {
		out[row.ID] = flowV2RecoveryCount{Count: row.ChainProcessCount, Reserved: row.ChainProcessReserved}
	}
	return out, nil
}

// ListFlowsV2 返回跨全部 execution 聚合的 call counts 与严格键集分页。
func (s *Store) ListFlowsV2(ctx context.Context, q FlowV2ListQuery) (runengine.FlowListData, error) {
	out := runengine.FlowListData{Flows: []runengine.FlowListItem{}}
	limit := q.Limit
	if limit <= 0 {
		limit = 50
	}
	if limit > 200 {
		limit = 200
	}
	type cursor struct {
		CreatedAt time.Time `json:"at"`
		ID        string    `json:"id"`
	}
	var cur cursor
	if err := decodeFlowV2Cursor(q.Cursor, &cur); err != nil {
		return out, err
	}
	if q.Cursor != "" && (cur.ID == "" || cur.CreatedAt.IsZero()) {
		return out, ErrFlowV2CursorInvalid
	}
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		db := tx.Model(&FlowRun{}).Where("tenant_id=? AND user_id=? AND deleted_at IS NULL", q.TenantID, q.UserID)
		if q.WorkspaceID != "" {
			db = db.Where("workspace_id=?", q.WorkspaceID)
		}
		if q.SessionID != "" {
			db = db.Where("source_session_id=?", q.SessionID)
		}
		if q.Status != "" {
			db = db.Where("status=?", q.Status)
		}
		if q.Cursor != "" {
			db = db.Where("(created_at,id) < (?,?)", cur.CreatedAt, cur.ID)
		}
		var flows []FlowRun
		if err := db.Order("created_at DESC,id DESC").Limit(limit + 1).Find(&flows).Error; err != nil {
			return err
		}
		hasMore := len(flows) > limit
		if hasMore {
			flows = flows[:limit]
		}
		if len(flows) == 0 {
			return nil
		}
		ids := make([]string, 0, len(flows))
		for _, f := range flows {
			ids = append(ids, f.ID)
		}
		type row struct {
			FlowID string
			Status string
			N      int64
		}
		var rows []row
		if err := tx.Raw(`SELECT flow_id,status,count(*) n FROM flow_agent_calls WHERE flow_id IN ? GROUP BY flow_id,status`, ids).Scan(&rows).Error; err != nil {
			return err
		}
		counts := make(map[string]runengine.FlowCounts, len(flows))
		for _, r := range rows {
			c := counts[r.FlowID]
			c.Total++
			switch r.Status {
			case FlowCallQueued:
				c.Queued++
			case FlowCallRunning:
				c.Running++
			case FlowCallSucceeded:
				c.Succeeded++
			case FlowCallFailed:
				c.Failed++
			case FlowCallInterrupted:
				c.Interrupted++
			case FlowCallCancelled:
				c.Cancelled++
			}
			counts[r.FlowID] = c
		}
		recoveryCounts, err := flowV2RecoveryCounts(tx, flows)
		if err != nil {
			return err
		}
		for _, f := range flows {
			c := counts[f.ID]
			root := f.RecoveryRoot
			if root == "" {
				root = f.ID
			}
			recovery, ok := recoveryCounts[root]
			if !ok {
				return fmt.Errorf("flow recovery root %s is missing", root)
			}
			if f.Status == FlowStatusWaitingUser {
				c.Attention = 1
			}
			out.Flows = append(out.Flows, runengine.FlowListItem{FlowID: f.ID, Goal: f.Goal, Status: f.Status, CurrentPhase: f.CurrentPhase, Counts: c,
				SourceSessionID: f.SourceSessionID, SourceRunID: f.SourceRunID, RecoveryOf: flowV2String(f.RecoveryOf), RecoveryDepth: f.RecoveryDepth,
				ChainProcessCount: recovery.Count, ResultPath: f.ResultPath, ResultPublishStatus: f.ResultPublishStatus, CreatedAt: f.CreatedAt, UpdatedAt: f.UpdatedAt})
		}
		if hasMore {
			last := flows[len(flows)-1]
			out.NextCursor = encodeFlowV2Cursor(cursor{CreatedAt: last.CreatedAt, ID: last.ID})
		}
		return nil
	})
	return out, err
}

func flowV2String(v *string) string {
	if v == nil {
		return ""
	}
	return *v
}
func flowV2Raw(v *string) json.RawMessage {
	if v == nil {
		return nil
	}
	return json.RawMessage(*v)
}
func flowV2Error(code, message string) *runengine.FlowErrorView {
	if code == "" && message == "" {
		return nil
	}
	return &runengine.FlowErrorView{Code: code, Message: message}
}
func flowV2Resource(raw *string) *runengine.FlowResourceView {
	if raw == nil || *raw == "" || *raw == "null" {
		return nil
	}
	var r runengine.FlowResourceView
	if json.Unmarshal([]byte(*raw), &r) != nil {
		return nil
	}
	return &r
}
func flowV2ExecutionHealth(e FlowExecution, now time.Time) string {
	if e.Status == FlowExecutionQueued || e.Status == FlowExecutionSucceeded || e.Status == FlowExecutionFailed ||
		e.Status == FlowExecutionInterrupted || e.Status == FlowExecutionStopped {
		return FlowHealthNormal
	}
	if e.LastHeartbeatAt == nil || now.Sub(*e.LastHeartbeatAt) > FlowUnresponsiveAfter {
		return FlowHealthUnresponsive
	}
	return FlowHealthNormal
}

// GetFlowDetailV2 严格按 §12.3 投影；result 用 RawMessage 保留 null 与键序。
func (s *Store) GetFlowDetailV2(ctx context.Context, p runengine.Principal, flowID string) (runengine.FlowDetail, error) {
	var out runengine.FlowDetail
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		f, err := flowVisibleV2Tx(tx, p, flowID, false)
		if err != nil {
			return err
		}
		recoveryCounts, err := flowV2RecoveryCounts(tx, []FlowRun{f})
		if err != nil {
			return err
		}
		recoveryRoot := f.RecoveryRoot
		if recoveryRoot == "" {
			recoveryRoot = f.ID
		}
		recovery, ok := recoveryCounts[recoveryRoot]
		if !ok {
			return fmt.Errorf("flow recovery root %s is missing", recoveryRoot)
		}
		var allow []string
		if err := json.Unmarshal([]byte(f.AllowAgents), &allow); err != nil {
			return fmt.Errorf("flow allow_agents: %w", err)
		}
		var calls []struct {
			FlowAgentCall
			AttemptNo int32 `gorm:"column:attempt_no"`
		}
		if err := tx.Table("flow_agent_calls AS c").Select("c.*,e.attempt_no").Joins("JOIN flow_executions e ON e.id=c.execution_id AND e.flow_id=c.flow_id").
			Where("c.flow_id=?", f.ID).Order("e.attempt_no DESC,c.call_seq ASC").Scan(&calls).Error; err != nil {
			return err
		}
		var executions []FlowExecution
		if err := tx.Where("flow_id=?", f.ID).Order("attempt_no DESC").Find(&executions).Error; err != nil {
			return err
		}
		linked := []string{}
		var sourceColumn int64
		if err := tx.Raw(`SELECT count(*) FROM information_schema.columns WHERE table_schema='public' AND table_name='run_tasks' AND column_name='source_flow_id'`).Scan(&sourceColumn).Error; err != nil {
			return err
		}
		if sourceColumn > 0 {
			if err := tx.Raw(`SELECT id FROM run_tasks WHERE source_flow_id=? ORDER BY created_at,id`, f.ID).Scan(&linked).Error; err != nil {
				return err
			}
		}
		out = runengine.FlowDetail{FlowID: f.ID, WorkspaceID: f.WorkspaceID, SourceSessionID: f.SourceSessionID, SourceRunID: f.SourceRunID,
			Goal: f.Goal, Status: f.Status, CurrentPhase: f.CurrentPhase, Script: f.Script, Args: flowV2Raw(&f.ArgsJSON), AllowAgents: allow,
			StopIntent: f.StopIntent, Calls: []runengine.FlowCallView{}, Executions: []runengine.FlowExecutionView{}, RecoveryOf: flowV2String(f.RecoveryOf),
			RecoveryDepth: f.RecoveryDepth, ChainProcessCount: recovery.Count, ChainProcessReserved: recovery.Reserved,
			LinkedTaskIDs: linked, HandoffFlowID: flowV2String(f.HandoffFlowID), CreatedAt: f.CreatedAt, StartedAt: f.StartedAt,
			FinishedAt: f.FinishedAt, UpdatedAt: f.UpdatedAt, ResultPath: f.ResultPath, ResultPublishStatus: f.ResultPublishStatus,
			ResultPublishError: f.ResultPublishError, Error: flowV2Error(f.ErrorCode, f.ErrorMessage), SettleError: flowV2Error(f.SettleErrorCode, f.SettleErrorMessage)}
		now := flowV2Now()
		for _, e := range executions {
			if e.LastHeartbeatAt != nil && (out.LastHeartbeatAt == nil || e.LastHeartbeatAt.After(*out.LastHeartbeatAt)) {
				out.LastHeartbeatAt = e.LastHeartbeatAt
			}
			out.Executions = append(out.Executions, runengine.FlowExecutionView{ExecutionID: e.ID, AttemptNo: e.AttemptNo, Status: e.Status, BinaryBuildID: e.BinaryBuildID,
				DriverInstanceID: e.DriverInstanceID, Health: flowV2ExecutionHealth(e, now), Resource: flowV2Resource(e.ResourceJSON), Error: flowV2Error(e.ErrorCode, e.ErrorMessage),
				StartedAt: e.StartedAt, FinishedAt: e.FinishedAt})
		}
		out.Health = FlowHealth(f.Status, out.LastHeartbeatAt, now)
		for _, c := range calls {
			out.Calls = append(out.Calls, runengine.FlowCallView{CallID: c.ID, CallSeq: c.CallSeq, ExecutionID: c.ExecutionID, AttemptNo: c.AttemptNo,
				Key: c.Key, Label: c.Label, Phase: c.Phase, Agent: c.AgentName, Prompt: c.Prompt, OutputSchema: flowV2Raw(c.OutputSchemaJSON), Status: c.Status,
				ModelRounds: c.ModelRounds, InputTokens: c.InputTokens, OutputTokens: c.OutputTokens, LastProgress: c.LastProgress, ActiveCommand: c.ActiveCommand,
				ActiveCommandCount: c.ActiveCommandCount, ActiveCommandStartedAt: c.ActiveCommandStartedAt, ActiveCommandOutputPath: c.ActiveCommandOutputPath,
				Resource: flowV2Resource(c.ResourceJSON), ResultPath: c.ResultPath, Error: flowV2Error(c.ErrorCode, c.ErrorMessage), CreatedAt: c.CreatedAt, StartedAt: c.StartedAt, FinishedAt: c.FinishedAt})
		}
		if f.Status == FlowStatusSucceeded && f.FinalResult != nil {
			out.HasResult = true
			out.Result = json.RawMessage(*f.FinalResult)
		} else {
			out.Result = nil
		}
		return nil
	})
	return out, err
}

type FlowV2HistoryQuery struct {
	TenantID, UserID, WorkspaceID, Cursor string
	Limit                                 int
}

func (s *Store) ListFlowHistoryV2(ctx context.Context, p runengine.Principal, flowID string, q FlowV2HistoryQuery) (runengine.FlowHistoryData, error) {
	out := runengine.FlowHistoryData{Events: []runengine.FlowEventView{}}
	limit := q.Limit
	if limit <= 0 {
		limit = 50
	}
	if limit > 200 {
		limit = 200
	}
	var cur struct {
		Seq int64 `json:"seq"`
	}
	if err := decodeFlowV2Cursor(q.Cursor, &cur); err != nil {
		return out, err
	}
	if q.Cursor != "" && cur.Seq <= 0 {
		return out, ErrFlowV2CursorInvalid
	}
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if _, err := flowVisibleV2Tx(tx, p, flowID, false); err != nil {
			return err
		}
		db := tx.Model(&FlowEvent{}).Where("flow_id=?", flowID)
		if q.Cursor != "" {
			db = db.Where("event_seq<?", cur.Seq)
		}
		var rows []FlowEvent
		if err := db.Order("event_seq DESC").Limit(limit + 1).Find(&rows).Error; err != nil {
			return err
		}
		more := len(rows) > limit
		if more {
			rows = rows[:limit]
		}
		for _, r := range rows {
			out.Events = append(out.Events, runengine.FlowEventView{EventSeq: r.EventSeq, Kind: r.Kind, ExecutionID: flowV2String(r.ExecutionID),
				CallID: flowV2String(r.CallID), Text: r.Text, Payload: json.RawMessage(r.Payload), CreatedAt: r.CreatedAt})
		}
		if more {
			out.NextCursor = encodeFlowV2Cursor(struct {
				Seq int64 `json:"seq"`
			}{Seq: rows[len(rows)-1].EventSeq})
		}
		return nil
	})
	return out, err
}

func flowV2MarkCancellationTx(tx *gorm.DB, f FlowRun, now time.Time, grace time.Duration) error {
	if grace <= 0 {
		grace = 10 * time.Second
	}
	return tx.Model(&FlowAgentCall{}).Where("flow_id=? AND status IN (?,?)", f.ID, FlowCallQueued, FlowCallRunning).
		Updates(map[string]any{"cancel_requested_at": now, "cancel_reason": f.StopIntent, "kill_after": now.Add(grace), "updated_at": now}).Error
}

func (s *Store) stopGrace() time.Duration {
	if s != nil && s.core != nil && s.core.FlowStopGrace() > 0 {
		return s.core.FlowStopGrace()
	}
	return 10 * time.Second
}

func (s *Store) StopFlowV2(ctx context.Context, p runengine.Principal, flowID string) (runengine.FlowControlData, error) {
	var out runengine.FlowControlData
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		f, err := flowVisibleV2Tx(tx, p, flowID, true)
		if err != nil {
			return err
		}
		if f.Status == FlowStatusStopping || f.Status == FlowStatusStopped {
			out = runengine.FlowControlData{FlowID: f.ID, Status: f.Status}
			return nil
		}
		if f.Status != FlowStatusQueued && f.Status != FlowStatusRunning && f.Status != FlowStatusSettling {
			return ErrFlowV2StateConflict
		}
		now := flowV2Now()
		out.AcceptedNow = true
		payload := `{"stopIntent":"recover"}`
		if f.Status == FlowStatusQueued {
			if err := tx.Model(&FlowRun{}).Where("id=?", f.ID).Updates(map[string]any{"status": FlowStatusStopped, "stop_intent": "",
				"final_result": nil, "final_result_path": "", "finished_at": now, "updated_at": now}).Error; err != nil {
				return err
			}
			f.Status = FlowStatusStopped
		} else {
			if err := tx.Model(&FlowRun{}).Where("id=?", f.ID).Updates(map[string]any{"status": FlowStatusStopping, "stop_intent": FlowStopRecover,
				"final_result": nil, "final_result_path": "", "updated_at": now}).Error; err != nil {
				return err
			}
			f.StopIntent = FlowStopRecover
			if err := flowV2MarkCancellationTx(tx, f, now, s.stopGrace()); err != nil {
				return err
			}
			f.Status = FlowStatusStopping
		}
		if err := appendFlowV2EventTx(tx, f, FlowEventStopRequested, "user requested stop", payload, nil, nil); err != nil {
			return err
		}
		out = runengine.FlowControlData{FlowID: f.ID, Status: f.Status, AcceptedNow: out.AcceptedNow}
		return nil
	})
	if err == nil && s != nil {
		s.core.PublishEvent(context.WithoutCancel(ctx), p.TenantID, FlowEventStreamFlowsChanged, flowID)
	}
	return out, err
}

func (s *Store) AbandonFlowV2(ctx context.Context, p runengine.Principal, flowID string) (runengine.FlowControlData, error) {
	var out runengine.FlowControlData
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		f, err := flowVisibleV2Tx(tx, p, flowID, true)
		if err != nil {
			return err
		}
		if f.Status != FlowStatusWaitingUser {
			return ErrFlowV2StateConflict
		}
		now := flowV2Now()
		f.Status = FlowStatusStopping
		if err := tx.Model(&FlowRun{}).Where("id=?", f.ID).Updates(map[string]any{"status": f.Status, "stop_intent": FlowStopAbandon, "final_result": nil,
			"final_result_path": "", "updated_at": now}).Error; err != nil {
			return err
		}
		if err := flowV2MarkCancellationTx(tx, f, now, s.stopGrace()); err != nil {
			return err
		}
		if err := tx.Model(&FlowNotification{}).Where("flow_id=? AND kind=? AND status=?", f.ID, FlowNotificationWaiting, FlowNotificationPending).
			Updates(map[string]any{"status": FlowNotificationResolved, "resolved_at": now, "updated_at": now}).Error; err != nil {
			return err
		}
		if err := appendFlowV2EventTx(tx, f, FlowEventAbandonRequested, "user abandoned recovery", `{"stopIntent":"abandon"}`, nil, nil); err != nil {
			return err
		}
		out = runengine.FlowControlData{FlowID: f.ID, Status: f.Status}
		return nil
	})
	if err == nil && s != nil {
		s.core.PublishEvent(context.WithoutCancel(ctx), p.TenantID, FlowEventStreamFlowsChanged, flowID)
		s.core.PublishEvent(context.WithoutCancel(ctx), p.TenantID, FlowEventStreamNotificationsChanged, flowID)
	}
	return out, err
}

// Claim 前调用方必须已完成阻塞 launcher 握手；本方法只负责 DB 领取与 running 投影。
type FlowV2ClaimRequest struct {
	BinaryBuildID, DriverInstanceID, HostID, BootID string
	DriverPID, OwnerPID                             int32
	DriverProcessStart, OwnerProcessStart           string
	LeaseTTL                                        time.Duration
	MaxTenantDrivers                                int
}
type FlowV2Claim struct {
	Flow      FlowRun
	Execution FlowExecution
	Instance  FlowDriverInstance
}

func (s *Store) HasQueuedFlowV2(ctx context.Context) (bool, error) {
	var queued bool
	if err := s.db.WithContext(ctx).Raw(`SELECT EXISTS (
		SELECT 1 FROM flow_runs WHERE status=? AND deleted_at IS NULL
	)`, FlowStatusQueued).Scan(&queued).Error; err != nil {
		return false, err
	}
	return queued, nil
}

func (s *Store) ClaimQueuedFlowV2(ctx context.Context, req FlowV2ClaimRequest) (*FlowV2Claim, error) {
	if req.LeaseTTL <= 0 {
		req.LeaseTTL = 30 * time.Second
	}
	if req.MaxTenantDrivers <= 0 {
		req.MaxTenantDrivers = 64
	}
	var claim *FlowV2Claim
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// 候选只做无锁定位。写事务必须按 workspace → publication advisory → Flow
		// 的顺序重新加锁，不能在候选读取时先锁 Flow。
		var lastCreated time.Time
		var lastID string
		for {
			candidates := tx.Where("status=? AND deleted_at IS NULL", FlowStatusQueued)
			if !lastCreated.IsZero() {
				candidates = candidates.Where("(created_at > ? OR (created_at = ? AND id > ?))", lastCreated, lastCreated, lastID)
			}
			var batch []FlowRun
			if err := candidates.Order("created_at,id").Limit(64).Find(&batch).Error; err != nil {
				return err
			}
			if len(batch) == 0 {
				return nil
			}
			for _, candidate := range batch {
				lastCreated, lastID = candidate.CreatedAt, candidate.ID
				if err := runengine.TryLockWorkspacePublicationTx(tx, candidate.WorkspaceID); err != nil {
					if errors.Is(err, runengine.ErrWorkspacePublishing) || errors.Is(err, gorm.ErrRecordNotFound) {
						continue
					}
					return err
				}
				var ws runengine.Workspace
				if err := tx.Where("id=?", candidate.WorkspaceID).First(&ws).Error; err != nil {
					return err
				}
				if ws.PublicationOrchestrationID != "" {
					continue
				}
				// 候选在无锁读取后可能已被 Claim、停止、删除或发布准入改变；
				// 这里重新锁 Flow 并复核完整领取条件。
				var f FlowRun
				err := tx.Clauses(clause.Locking{Strength: "UPDATE", Options: "SKIP LOCKED"}).
					Where("id=? AND tenant_id=? AND user_id=? AND workspace_id=? AND status=? AND deleted_at IS NULL AND result_publish_status=''",
						candidate.ID, candidate.TenantID, candidate.UserID, candidate.WorkspaceID, FlowStatusQueued).First(&f).Error
				if errors.Is(err, gorm.ErrRecordNotFound) {
					continue
				}
				if err != nil {
					return err
				}
				var drain int64
				if err := tx.Raw(`SELECT count(*) FROM flow_draining_builds WHERE binary_build_id=? AND released_at IS NULL`, req.BinaryBuildID).Scan(&drain).Error; err != nil {
					return err
				}
				if drain > 0 {
					return ErrFlowV2Busy
				}
				tenantKey := "flow-tenant:" + f.TenantID
				if err := tx.Exec(`SELECT pg_advisory_xact_lock(hashtextextended(?,0))`, tenantKey).Error; err != nil {
					return err
				}
				var active int64
				if err := tx.Raw(`SELECT count(*) FROM flow_executions WHERE status=? AND flow_id IN (SELECT id FROM flow_runs WHERE tenant_id=?)`, FlowExecutionRunning, f.TenantID).Scan(&active).Error; err != nil {
					return err
				}
				if active >= int64(req.MaxTenantDrivers) {
					continue
				}
				var attempt int32
				if err := tx.Raw(`SELECT coalesce(max(attempt_no),0)+1 FROM flow_executions WHERE flow_id=?`, f.ID).Scan(&attempt).Error; err != nil {
					return err
				}
				now := flowV2Now()
				exec := FlowExecution{ID: newFlowV2ID("fex_"), FlowID: f.ID, AttemptNo: attempt, Status: FlowExecutionRunning, Script: f.Script, ArgsJSON: f.ArgsJSON,
					ScriptSHA256: fmt.Sprintf("%x", sha256.Sum256([]byte(f.Script))), BinaryBuildID: req.BinaryBuildID, DriverInstanceID: req.DriverInstanceID,
					DriverPID: flowV2Ptr(req.DriverPID), DriverProcessStart: req.DriverProcessStart, DriverLeaseEpoch: 1, DriverLeaseUntil: flowV2Ptr(now.Add(req.LeaseTTL)),
					LastHeartbeatAt: flowV2Ptr(now), RootPIDsJSON: "[]", StartedAt: flowV2Ptr(now), CreatedAt: now, UpdatedAt: now}
				inst := FlowDriverInstance{InstanceID: req.DriverInstanceID, BinaryBuildID: req.BinaryBuildID, HostID: req.HostID, BootID: req.BootID, PID: req.DriverPID,
					ProcessStart: req.DriverProcessStart, OwnerPID: req.OwnerPID, OwnerProcessStart: req.OwnerProcessStart, State: "active", StartedAt: flowV2Ptr(now), LastHeartbeatAt: flowV2Ptr(now)}
				// 显式列名避免 GORM 将 PID 字段映射成 p_id；数据库契约使用 pid/owner_pid。
				if err := tx.Table("flow_driver_instances").Create(map[string]any{
					"instance_id": inst.InstanceID, "binary_build_id": inst.BinaryBuildID, "host_id": inst.HostID, "boot_id": inst.BootID,
					"pid": inst.PID, "process_start": inst.ProcessStart, "owner_pid": inst.OwnerPID, "owner_process_start": inst.OwnerProcessStart,
					"state": inst.State, "started_at": inst.StartedAt, "last_heartbeat_at": inst.LastHeartbeatAt,
					"ended_at": inst.EndedAt, "released_at": inst.ReleasedAt,
				}).Error; err != nil {
					return err
				}
				// 显式列名避免 GORM 将 DriverPID 映射成 driver_p_id；数据库契约是 driver_pid。
				if err := tx.Table("flow_executions").Create(map[string]any{
					"id": exec.ID, "flow_id": exec.FlowID, "attempt_no": exec.AttemptNo, "status": exec.Status,
					"script": exec.Script, "args_json": exec.ArgsJSON, "script_sha256": exec.ScriptSHA256,
					"binary_build_id": exec.BinaryBuildID, "driver_instance_id": exec.DriverInstanceID,
					"driver_pid": exec.DriverPID, "driver_process_start": exec.DriverProcessStart,
					"driver_lease_epoch": exec.DriverLeaseEpoch, "driver_lease_until": exec.DriverLeaseUntil,
					"last_heartbeat_at": exec.LastHeartbeatAt, "root_pids_json": exec.RootPIDsJSON,
					"started_at": exec.StartedAt, "created_at": exec.CreatedAt, "updated_at": exec.UpdatedAt,
				}).Error; err != nil {
					return err
				}
				if err := tx.Model(&FlowRun{}).Where("id=? AND status=?", f.ID, FlowStatusQueued).Updates(map[string]any{"status": FlowStatusRunning, "last_execution_id": exec.ID,
					"started_at": coalesceTime(f.StartedAt, now), "updated_at": now}).Error; err != nil {
					return err
				}
				eid := exec.ID
				if err := appendFlowV2EventTx(tx, f, FlowEventExecutionStarted, "execution claimed", `{}`, &eid, nil); err != nil {
					return err
				}
				f.Status = FlowStatusRunning
				f.LastExecutionID = &eid
				claim = &FlowV2Claim{Flow: f, Execution: exec, Instance: inst}
				return nil
			}
		}
	})
	return claim, err
}
func coalesceTime(v *time.Time, fallback time.Time) *time.Time {
	if v != nil {
		return v
	}
	return &fallback
}

type FlowExecutionPatch struct {
	DriverPID, HostPID, HostPGID                                                                           *int32
	DriverProcessStart, HostProcessStart, RootCgroup, DriverCgroup, HostCgroup, RootPIDsJSON, ResourceJSON *string
}

func (s *Store) UpdateFlowExecutionV2(ctx context.Context, executionID string, epoch int64, patch FlowExecutionPatch) (bool, error) {
	changed := false
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		_, e, err := lockFlowExecutionV2Tx(tx, executionID)
		if err != nil {
			return err
		}
		if e.DriverLeaseEpoch != epoch || e.Status != FlowExecutionRunning {
			return ErrFlowV2LeaseConflict
		}
		values := map[string]any{"updated_at": flowV2Now()}
		if patch.DriverPID != nil {
			values["driver_pid"] = *patch.DriverPID
		}
		if patch.HostPID != nil {
			values["host_pid"] = *patch.HostPID
		}
		if patch.HostPGID != nil {
			values["host_pgid"] = *patch.HostPGID
		}
		if patch.DriverProcessStart != nil {
			values["driver_process_start"] = *patch.DriverProcessStart
		}
		if patch.HostProcessStart != nil {
			values["host_process_start"] = *patch.HostProcessStart
		}
		if patch.RootCgroup != nil {
			values["root_cgroup"] = *patch.RootCgroup
		}
		if patch.DriverCgroup != nil {
			values["driver_cgroup"] = *patch.DriverCgroup
		}
		if patch.HostCgroup != nil {
			values["host_cgroup"] = *patch.HostCgroup
		}
		if patch.RootPIDsJSON != nil {
			values["root_pids_json"] = *patch.RootPIDsJSON
		}
		if patch.ResourceJSON != nil {
			values["resource_json"] = *patch.ResourceJSON
		}
		if err := tx.Model(&FlowExecution{}).Where("id=? AND driver_lease_epoch=? AND status=?", executionID, epoch, FlowExecutionRunning).Updates(values).Error; err != nil {
			return err
		}
		changed = true
		return nil
	})
	return changed, err
}
func (s *Store) HeartbeatFlowExecutionV2(ctx context.Context, executionID string, epoch int64, leaseUntil time.Time, resource *string) (bool, error) {
	changed := false
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if _, _, err := lockFlowExecutionV2Tx(tx, executionID); err != nil {
			return err
		}
		now := flowV2Now()
		values := map[string]any{"last_heartbeat_at": now, "driver_lease_until": leaseUntil, "updated_at": now}
		if resource != nil {
			values["resource_json"] = *resource
		}
		res := tx.Model(&FlowExecution{}).Where("id=? AND driver_lease_epoch=? AND status=? AND driver_lease_until>?", executionID, epoch, FlowExecutionRunning, now).Updates(values)
		if res.Error != nil {
			return res.Error
		}
		changed = res.RowsAffected > 0
		return nil
	})
	return changed, err
}

func (s *Store) RecordFlowCallResourceV2(ctx context.Context, executionID string, epoch int64, callID string, resource map[string]any) (bool, error) {
	raw, err := json.Marshal(resource)
	if err != nil || len(raw) == 0 || len(raw) > 8192 {
		return false, errors.New("invalid call resource snapshot")
	}
	changed := false
	err = s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		_, execution, err := lockFlowExecutionV2Tx(tx, executionID)
		if err != nil {
			return err
		}
		if execution.DriverLeaseEpoch != epoch || execution.Status != FlowExecutionRunning {
			return ErrFlowV2LeaseConflict
		}
		result := tx.Model(&FlowAgentCall{}).Where("id=? AND execution_id=? AND status=?", callID, executionID, FlowV2CallRunning).
			Updates(map[string]any{"resource_json": string(raw), "updated_at": flowV2Now()})
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected > 0 {
			changed = true
			return nil
		}
		var call FlowAgentCall
		if err := tx.Select("status").Where("id=? AND execution_id=?", callID, executionID).First(&call).Error; err != nil {
			return err
		}
		if call.Status == FlowV2CallRunning {
			return errors.New("running Flow call resource snapshot was not recorded")
		}
		return nil
	})
	return changed, err
}

// MarkFlowSettlingV2 只改 Flow 投影；execution 仍是 running，直到 Driver 提交终态。
func (s *Store) MarkFlowSettlingV2(ctx context.Context, executionID string, epoch int64) error {
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		f, e, err := lockFlowExecutionV2Tx(tx, executionID)
		if err != nil {
			return err
		}
		if e.DriverLeaseEpoch != epoch || e.Status != FlowExecutionRunning {
			return ErrFlowV2LeaseConflict
		}
		if f.Status == FlowStatusStopping {
			return nil
		}
		return tx.Model(&FlowRun{}).Where("id=? AND status=?", e.FlowID, FlowStatusRunning).
			Updates(map[string]any{"status": FlowStatusSettling, "updated_at": flowV2Now()}).Error
	})
}

type FlowV2FinishExecutionRequest struct {
	ExecutionID                                                            string
	Epoch                                                                  int64
	Status, ResultPath, ResultSHA256, FinalResult, ErrorCode, ErrorMessage string
	FinalResultPath                                                        string
	ResultBytes                                                            int64
}

func (s *Store) FinishFlowExecutionV2(ctx context.Context, r FlowV2FinishExecutionRequest) error {
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		f, e, err := lockFlowExecutionV2Tx(tx, r.ExecutionID)
		if err != nil {
			return err
		}
		if e.DriverLeaseEpoch != r.Epoch || e.Status != FlowExecutionRunning {
			return ErrFlowV2LeaseConflict
		}
		if f.Status != FlowStatusRunning && f.Status != FlowStatusSettling && f.Status != FlowStatusStopping {
			return ErrFlowV2StateConflict
		}
		if f.Status == FlowStatusStopping && r.Status == FlowExecutionSucceeded {
			return ErrFlowV2StateConflict
		}
		var nonterminal int64
		if err := tx.Model(&FlowAgentCall{}).Where("execution_id=? AND status IN (?,?)", e.ID, FlowCallQueued, FlowCallRunning).Count(&nonterminal).Error; err != nil {
			return err
		}
		if nonterminal > 0 {
			return ErrFlowV2StateConflict
		}
		now := flowV2Now()
		values := map[string]any{"status": r.Status, "finished_at": now, "error_code": r.ErrorCode, "error_message": r.ErrorMessage, "updated_at": now}
		if r.Status == FlowExecutionSucceeded {
			if r.ResultBytes < 1 || r.ResultBytes > FlowMaxResultBytes || !flowV2SHA256Pattern.MatchString(r.ResultSHA256) || r.ResultPath == "" || r.FinalResult == "" || !json.Valid([]byte(r.FinalResult)) {
				return ErrFlowV2StateConflict
			}
			var failed int64
			if err := tx.Model(&FlowAgentCall{}).Where("execution_id=? AND status<>?", e.ID, FlowCallSucceeded).Count(&failed).Error; err != nil {
				return err
			}
			if failed > 0 {
				return ErrFlowV2StateConflict
			}
			values["result_path"] = r.ResultPath
			values["result_sha256"] = r.ResultSHA256
			values["result_bytes"] = r.ResultBytes
		} else if r.Status != FlowExecutionFailed && r.Status != FlowExecutionInterrupted && r.Status != FlowExecutionStopped {
			return ErrFlowV2StateConflict
		}
		if err := tx.Model(&FlowExecution{}).Where("id=? AND driver_lease_epoch=? AND status=?", e.ID, r.Epoch, FlowExecutionRunning).Updates(values).Error; err != nil {
			return err
		}
		if r.Status == FlowExecutionSucceeded {
			// final_result 是 Flow 收敛的业务正文，result_* 是 execution 的结果文件元数据。
			// 两者必须与 execution 终态同笔提交，否则 ConvergeFlowV2 会把成功误判为待用户恢复。
			if err := tx.Model(&FlowRun{}).Where("id=?", f.ID).Updates(map[string]any{
				"final_result": r.FinalResult, "final_result_path": r.FinalResultPath, "updated_at": now,
			}).Error; err != nil {
				return err
			}
		}
		payload, _ := json.Marshal(map[string]any{"status": r.Status, "errorCode": r.ErrorCode, "errorMessage": r.ErrorMessage})
		eid := e.ID
		if err := appendFlowV2EventTx(tx, f, FlowEventExecutionFinished, "execution finished", string(payload), &eid, nil); err != nil {
			return err
		}
		return tx.Model(&FlowRun{}).Where("id=?", f.ID).Update("updated_at", now).Error
	})
}

// flow_tenant_storage_reserve/release 要求调用方已按 Flow→execution→call/reservation→tenant 加锁。
func flow_tenant_storage_reserve(tx *gorm.DB, callID string, adding int64, actualUsed int64) (bool, error) {
	if adding <= 0 {
		return false, nil
	}
	var c FlowAgentCall
	if err := tx.Where("id=?", callID).First(&c).Error; err != nil {
		return false, fmt.Errorf("storage_reserve: load call %s: %w", callID, err)
	}
	var maxBytes int64
	if err := tx.Raw(`SELECT max_storage_bytes FROM tenants WHERE id=? FOR UPDATE`, c.TenantID).Scan(&maxBytes).Error; err != nil {
		return false, err
	}
	if err := tx.Exec(`INSERT INTO tenant_storage(tenant_id,reserved) VALUES(?,0) ON CONFLICT(tenant_id) DO NOTHING`, c.TenantID).Error; err != nil {
		return false, err
	}
	var reserved int64
	if err := tx.Raw(`SELECT reserved FROM tenant_storage WHERE tenant_id=? FOR UPDATE`, c.TenantID).Scan(&reserved).Error; err != nil {
		return false, err
	}
	if maxBytes <= 0 {
		if err := tx.Model(&runengine.TenantStorage{}).Where("tenant_id=?", c.TenantID).UpdateColumn("reserved", gorm.Expr("reserved+?", adding)).Error; err != nil {
			return false, err
		}
		return true, nil
	}
	var materialized int64
	if err := tx.Raw(`SELECT coalesce(sum(materialized_bytes),0) FROM flow_call_reservations WHERE tenant_id=? AND released_at IS NULL`, c.TenantID).Scan(&materialized).Error; err != nil {
		return false, err
	}
	if materialized > reserved {
		return false, fmt.Errorf("flow storage accounting: materialized %d > reserved %d", materialized, reserved)
	}
	if actualUsed < 0 {
		return false, errors.New("actualUsed must be nonnegative")
	}
	if actualUsed+(reserved-materialized)+adding > maxBytes {
		return false, nil
	}
	if err := tx.Model(&runengine.TenantStorage{}).Where("tenant_id=?", c.TenantID).UpdateColumn("reserved", gorm.Expr("reserved+?", adding)).Error; err != nil {
		return false, err
	}
	return true, nil
}
func flow_tenant_storage_release(tx *gorm.DB, callID string) (bool, error) {
	var r FlowReservation
	if err := tx.Where("call_id=?", callID).First(&r).Error; err != nil {
		return false, err
	}
	if r.ReleasedAt != nil {
		return false, nil
	}
	res := tx.Model(&FlowReservation{}).Where("call_id=? AND released_at IS NULL", callID).Update("released_at", flowV2Now())
	if res.Error != nil {
		return false, res.Error
	}
	if res.RowsAffected == 0 {
		return false, nil
	}
	res = tx.Model(&FlowExecution{}).Where("id=? AND storage_reserved_bytes>=?", r.ExecutionID, r.ReservedBytes).UpdateColumn("storage_reserved_bytes", gorm.Expr("storage_reserved_bytes-?", r.ReservedBytes))
	if res.Error != nil {
		return false, res.Error
	}
	if res.RowsAffected == 0 {
		return false, errors.New("execution storage accounting underflow")
	}
	res = tx.Model(&runengine.TenantStorage{}).Where("tenant_id=? AND reserved>=?", r.TenantID, r.ReservedBytes).UpdateColumn("reserved", gorm.Expr("reserved-?", r.ReservedBytes))
	if res.Error != nil {
		return false, res.Error
	}
	if res.RowsAffected == 0 {
		return false, errors.New("tenant storage accounting underflow")
	}
	return true, nil
}

type FlowV2CallSpec struct {
	ID, Key, Label, Phase, AgentName, Prompt, OutputSchemaJSON, AgentSnapshotJSON, PGRoleName string
	ReservedBytes                                                                             int64
}
type FlowV2CallGroupRequest struct {
	ExecutionID string
	Epoch       int64
	Specs       []FlowV2CallSpec
	ActualUsed  func() int64
}

// 组内任一 call 超配额/存储/进程上限，整组落 failed；已成功受理的组才创建 reservation。
func (s *Store) CreateFlowCallGroupV2(ctx context.Context, r FlowV2CallGroupRequest) ([]FlowAgentCall, error) {
	if len(r.Specs) == 0 || len(r.Specs) > FlowMaxConcurrentCalls {
		return nil, ErrFlowV2Quota
	}
	calls := []FlowAgentCall{}
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		f, e, err := lockFlowExecutionV2Tx(tx, r.ExecutionID)
		if err != nil {
			return err
		}
		if e.DriverLeaseEpoch != r.Epoch || e.Status != FlowExecutionRunning {
			return ErrFlowV2LeaseConflict
		}
		tenantKey := runengine.PgLockKey(f.TenantID, "flow-driver-capacity")
		if err := tx.Exec(`SELECT pg_advisory_xact_lock(hashtextextended(?,0))`, tenantKey).Error; err != nil {
			return err
		}
		var maxTokens int64
		if err := tx.Raw(`SELECT daily_tokens FROM tenants WHERE id=? FOR UPDATE`, f.TenantID).Scan(&maxTokens).Error; err != nil {
			return err
		}
		var usedTokens int64
		if err := tx.Raw(`SELECT coalesce(tokens,0) FROM tenant_usage_daily WHERE tenant_id=? AND day=?`, f.TenantID, flowV2Now().Format("2006-01-02")).Scan(&usedTokens).Error; err != nil {
			return err
		}
		var seq int32
		if err := tx.Raw(`SELECT coalesce(max(call_seq),-1)+1 FROM flow_agent_calls WHERE execution_id=?`, e.ID).Scan(&seq).Error; err != nil {
			return err
		}
		var processCount int64
		if err := tx.Raw(`SELECT count(*) FROM flow_agent_calls WHERE execution_id=? AND status IN (?,?)`, e.ID, FlowCallRunning, FlowCallQueued).Scan(&processCount).Error; err != nil {
			return err
		}
		failure := ""
		if processCount+int64(len(r.Specs)) > FlowMaxConcurrentCalls {
			failure = "process_limit"
		}
		if maxTokens > 0 && usedTokens >= maxTokens {
			failure = "token_quota"
		}
		if failure == "" && f.RecoveryDepth == 0 && f.ChainProcessCount+f.ChainProcessReserved+int64(len(r.Specs)) > FlowMaxRecoveryProcesses {
			failure = "process_limit"
		}
		total := int64(0)
		seen := map[string]bool{}
		now := flowV2Now()
		for i := range r.Specs {
			spec := &r.Specs[i]
			if spec.ID == "" {
				spec.ID = newFlowV2ID("fc_")
			}
			if seen[spec.ID] {
				return errors.New("duplicate call id in group")
			}
			seen[spec.ID] = true
			if !validFlowCallID(spec.ID) || spec.AgentName == "" || len([]byte(spec.Prompt)) > FlowMaxPromptBytes || !json.Valid([]byte(spec.AgentSnapshotJSON)) {
				return errors.New("invalid call group spec")
			}
			if spec.ReservedBytes <= 0 {
				spec.ReservedBytes = FlowDefaultCallStorageBytes
			}
			total += spec.ReservedBytes
			status := FlowCallQueued
			if failure != "" {
				status = FlowCallFailed
			}
			reservationID := ""
			if failure == "" {
				reservationID = newFlowV2ID("fr_")
			}
			call := FlowAgentCall{ID: spec.ID, ExecutionID: e.ID, FlowID: f.ID, TenantID: f.TenantID, CallSeq: seq + int32(i), Key: spec.Key, Label: spec.Label, Phase: spec.Phase,
				AgentName: spec.AgentName, Prompt: spec.Prompt, OutputSchemaJSON: optionalJSON(spec.OutputSchemaJSON), Status: status, PGRoleName: spec.PGRoleName,
				AgentSnapshotJSON: spec.AgentSnapshotJSON, StorageReservationID: optionalString(reservationID), CreatedAt: now, UpdatedAt: now}
			if failure != "" {
				call.ErrorCode = failure
				call.ErrorMessage = "call group rejected before process start"
				call.FinishedAt = &now
			}
			if err := tx.Create(&call).Error; err != nil {
				return err
			}
			calls = append(calls, call)
		}
		if failure != "" {
			for _, call := range calls {
				payload, _ := json.Marshal(map[string]any{"status": call.Status, "errorCode": call.ErrorCode})
				eid := e.ID
				cid := call.ID
				if err := appendFlowV2EventTx(tx, f, FlowEventCallFinished, call.Key+" "+call.Status, string(payload), &eid, &cid); err != nil {
					return err
				}
			}
			return nil
		}
		if r.ActualUsed == nil {
			return errors.New("call group storage check requires ActualUsed")
		}
		ok, storageErr := flow_tenant_storage_reserve(tx, r.Specs[0].ID, total, r.ActualUsed())
		if storageErr != nil {
			return storageErr
		}
		if !ok {
			// 存储不足时整组落 failed；尚未创建 reservation，也没有增加 root/execution/tenant 预留。
			for i := range calls {
				calls[i].Status = FlowCallFailed
				calls[i].ErrorCode = "storage_limit"
				calls[i].ErrorMessage = "call group storage reservation exceeds tenant limit"
				calls[i].StorageReservationID = nil
				calls[i].FinishedAt = &now
				if err := tx.Model(&FlowAgentCall{}).Where("id=?", calls[i].ID).Updates(map[string]any{
					"status": FlowCallFailed, "error_code": calls[i].ErrorCode, "error_message": calls[i].ErrorMessage,
					"storage_reservation_id": nil, "finished_at": now, "updated_at": now,
				}).Error; err != nil {
					return err
				}
				payload, _ := json.Marshal(map[string]any{"status": FlowCallFailed, "errorCode": "storage_limit"})
				eid, cid := e.ID, calls[i].ID
				if err := appendFlowV2EventTx(tx, f, FlowEventCallFinished, calls[i].Key+" failed", string(payload), &eid, &cid); err != nil {
					return err
				}
			}
			return nil
		}
		for _, spec := range r.Specs {
			r := FlowReservation{ID: flowV2String(findCall(calls, spec.ID).StorageReservationID), CallID: spec.ID, TenantID: f.TenantID, ExecutionID: e.ID, ReservedBytes: spec.ReservedBytes, CreatedAt: now}
			if err := tx.Create(&r).Error; err != nil {
				return err
			}
		}
		if err := tx.Model(&FlowExecution{}).Where("id=?", e.ID).Updates(map[string]any{"storage_reserved_bytes": gorm.Expr("storage_reserved_bytes+?", total), "updated_at": now}).Error; err != nil {
			return err
		}
		if f.RecoveryDepth == 0 {
			if err := tx.Model(&FlowRun{}).Where("id=?", f.ID).UpdateColumn("chain_process_reserved", gorm.Expr("chain_process_reserved+?", len(r.Specs))).Error; err != nil {
				return err
			}
		}
		return nil
	})
	return calls, err
}
func optionalJSON(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}
func optionalString(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}
func findCall(calls []FlowAgentCall, id string) *FlowAgentCall {
	for i := range calls {
		if calls[i].ID == id {
			return &calls[i]
		}
	}
	panic("call missing")
}

func (s *Store) StartFlowCallV2(ctx context.Context, executionID string, epoch int64, callID string) (FlowAgentCall, error) {
	var out FlowAgentCall
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		f, e, err := lockFlowExecutionV2Tx(tx, executionID)
		if err != nil {
			return err
		}
		if e.DriverLeaseEpoch != epoch || e.Status != FlowExecutionRunning {
			return ErrFlowV2LeaseConflict
		}
		var c FlowAgentCall
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id=? AND execution_id=?", callID, e.ID).First(&c).Error; err != nil {
			return err
		}
		if c.Status != FlowCallQueued {
			return ErrFlowV2StateConflict
		}
		now := flowV2Now()
		if err := tx.Model(&FlowAgentCall{}).Where("id=?", c.ID).Updates(map[string]any{"status": FlowCallRunning, "started_at": now, "updated_at": now}).Error; err != nil {
			return err
		}
		eid := e.ID
		if err := appendFlowV2EventTx(tx, f, FlowEventCallStarted, c.Key+" started", `{}`, &eid, &c.ID); err != nil {
			return err
		}
		out = c
		out.Status = FlowCallRunning
		out.StartedAt = &now
		return nil
	})
	return out, err
}

type FlowV2CallProcess struct {
	PID, PGID                                      int32
	ProcessStart, Cgroup, NetworkNamespace, Subnet string
	RelayPort                                      int32
}

func (s *Store) ConfirmFlowCallStartedV2(ctx context.Context, executionID string, epoch int64, callID string, p FlowV2CallProcess) error {
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		f, e, err := lockFlowExecutionV2Tx(tx, executionID)
		if err != nil {
			return err
		}
		if e.DriverLeaseEpoch != epoch {
			return ErrFlowV2LeaseConflict
		}
		var c FlowAgentCall
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id=? AND execution_id=? AND status=?", callID, e.ID, FlowCallRunning).First(&c).Error; err != nil {
			return err
		}
		if c.ProcessCounted {
			return ErrFlowV2StateConflict
		}
		if p.PID <= 0 || p.PGID <= 0 || p.ProcessStart == "" {
			return errors.New("invalid process identity")
		}
		if err := tx.Model(&FlowAgentCall{}).Where("id=?", c.ID).Updates(map[string]any{"process_counted": true, "pid": p.PID, "pgid": p.PGID, "process_start": p.ProcessStart,
			"cgroup": p.Cgroup, "network_namespace": p.NetworkNamespace, "db_network_subnet": p.Subnet, "pg_relay_port": p.RelayPort, "updated_at": flowV2Now()}).Error; err != nil {
			return err
		}
		if f.RecoveryDepth == 0 {
			if err := tx.Model(&FlowRun{}).Where("id=? AND chain_process_reserved>0", f.ID).Updates(map[string]any{"chain_process_reserved": gorm.Expr("chain_process_reserved-1"), "chain_process_count": gorm.Expr("chain_process_count+1")}).Error; err != nil {
				return err
			}
		}
		var lease FlowNetworkLease
		err = tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("call_id=?", c.ID).First(&lease).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			if p.Subnet == "" {
				return nil
			}
			return tx.Create(&FlowNetworkLease{CallID: c.ID, Subnet: p.Subnet, CreatedAt: flowV2Ptr(flowV2Now())}).Error
		}
		if err != nil {
			return err
		}
		if lease.ReleasedAt != nil || (p.Subnet != "" && lease.Subnet != p.Subnet) {
			return ErrFlowV2StateConflict
		}
		return nil
	})
}

func (s *Store) FailFlowCallStartV2(ctx context.Context, executionID string, epoch int64, callID, code, message string) error {
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		f, e, err := lockFlowExecutionV2Tx(tx, executionID)
		if err != nil {
			return err
		}
		if e.DriverLeaseEpoch != epoch {
			return ErrFlowV2LeaseConflict
		}
		var c FlowAgentCall
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id=? AND execution_id=? AND process_counted=false", callID, e.ID).First(&c).Error; err != nil {
			return err
		}
		if c.Status != FlowCallQueued && c.Status != FlowCallRunning {
			return ErrFlowV2StateConflict
		}
		now := flowV2Now()
		if err := tx.Model(&FlowAgentCall{}).Where("id=?", c.ID).Updates(map[string]any{"status": FlowCallInterrupted, "error_code": code, "error_message": message, "finished_at": now, "updated_at": now}).Error; err != nil {
			return err
		}
		if _, err := flow_tenant_storage_release(tx, c.ID); err != nil {
			return err
		}
		if f.RecoveryDepth == 0 {
			if err := tx.Model(&FlowRun{}).Where("id=? AND chain_process_reserved>0", f.ID).UpdateColumn("chain_process_reserved", gorm.Expr("chain_process_reserved-1")).Error; err != nil {
				return err
			}
		}
		eid, cid := e.ID, c.ID
		return appendFlowV2EventTx(tx, f, FlowEventCallFinished, "process start failed", `{}`, &eid, &cid)
	})
}

// 仅进程启动失败或从未 counted 的 queued call 可立即取消；已 counted 的补偿必须等组空证明。
func (s *Store) CancelQueuedFlowCallsV2(ctx context.Context, executionID string, epoch int64) error {
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		f, e, err := lockFlowExecutionV2Tx(tx, executionID)
		if err != nil {
			return err
		}
		if e.DriverLeaseEpoch != epoch || e.Status != FlowExecutionRunning {
			return ErrFlowV2LeaseConflict
		}
		var calls []FlowAgentCall
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("execution_id=? AND status=? AND process_counted=false", e.ID, FlowCallQueued).Find(&calls).Error; err != nil {
			return err
		}
		now := flowV2Now()
		for _, c := range calls {
			if err := tx.Model(&FlowAgentCall{}).Where("id=?", c.ID).Updates(map[string]any{"status": FlowCallCancelled, "cancel_reason": "upstream_failed", "finished_at": now, "updated_at": now}).Error; err != nil {
				return err
			}
			if _, err := flow_tenant_storage_release(tx, c.ID); err != nil {
				return err
			}
			if f.RecoveryDepth == 0 {
				if err := tx.Model(&FlowRun{}).Where("id=? AND chain_process_reserved>0", f.ID).UpdateColumn("chain_process_reserved", gorm.Expr("chain_process_reserved-1")).Error; err != nil {
					return err
				}
			}
			eid, cid := e.ID, c.ID
			if err := appendFlowV2EventTx(tx, f, FlowEventCallFinished, "queued call cancelled", `{}`, &eid, &cid); err != nil {
				return err
			}
		}
		return nil
	})
}

// CompensateFlowCallV2 由 supervisor 在确认进程组为空后调用；不负责证明组空。
func (s *Store) CompensateFlowCallV2(ctx context.Context, executionID, callID, status, reason string) error {
	if status != FlowCallInterrupted && status != FlowCallCancelled {
		return ErrFlowV2StateConflict
	}
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		f, e, err := lockFlowExecutionV2Tx(tx, executionID)
		if err != nil {
			return err
		}
		var c FlowAgentCall
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id=? AND execution_id=?", callID, e.ID).First(&c).Error; err != nil {
			return err
		}
		if c.Status != FlowCallRunning && c.Status != FlowCallQueued {
			return ErrFlowV2StateConflict
		}
		now := flowV2Now()
		if err := tx.Model(&FlowAgentCall{}).Where("id=?", c.ID).Updates(map[string]any{"status": status, "cancel_reason": reason, "finished_at": now, "updated_at": now}).Error; err != nil {
			return err
		}
		if _, err := flow_tenant_storage_release(tx, c.ID); err != nil {
			return err
		}
		// chain_process_count 是历史累计真实进程数，退出不能递减；只有尚未 counted 的调用才释放预留。
		if f.RecoveryDepth == 0 && !c.ProcessCounted {
			if err := tx.Model(&FlowRun{}).Where("id=? AND chain_process_reserved>0", f.ID).UpdateColumn("chain_process_reserved", gorm.Expr("chain_process_reserved-1")).Error; err != nil {
				return err
			}
		}
		eid, cid := e.ID, c.ID
		return appendFlowV2EventTx(tx, f, FlowEventCallFinished, "process cleared; call compensated", `{}`, &eid, &cid)
	})
}

type FlowV2NotificationQuery struct {
	TenantID, UserID, WorkspaceID, Status, Cursor string
	Limit                                         int
}

func (s *Store) ListFlowNotificationsV2(ctx context.Context, q FlowV2NotificationQuery) (runengine.FlowNotificationListData, error) {
	out := runengine.FlowNotificationListData{Items: []runengine.FlowNotificationDTO{}}
	limit := q.Limit
	if limit <= 0 {
		limit = 50
	}
	if limit > 200 {
		limit = 200
	}
	var cur struct {
		At time.Time `json:"at"`
		ID string    `json:"id"`
	}
	if err := decodeFlowV2Cursor(q.Cursor, &cur); err != nil {
		return out, err
	}
	if q.Cursor != "" && (cur.ID == "" || cur.At.IsZero()) {
		return out, ErrFlowV2CursorInvalid
	}
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		db := tx.Table("flow_notifications AS n").
			Where("n.tenant_id=? AND n.user_id=? AND EXISTS (SELECT 1 FROM workspaces w WHERE w.id=n.workspace_id AND w.tenant_id=n.tenant_id AND w.user_id=n.user_id)", q.TenantID, q.UserID)
		if q.WorkspaceID != "" {
			db = db.Where("n.workspace_id=?", q.WorkspaceID)
		}
		if q.Status != "" {
			db = db.Where("status=?", q.Status)
		}
		if q.Cursor != "" {
			db = db.Where("(updated_at,id)<(?,?)", cur.At, cur.ID)
		}
		var rows []FlowNotification
		if err := db.Order("updated_at DESC,id DESC").Limit(limit + 1).Find(&rows).Error; err != nil {
			return err
		}
		more := len(rows) > limit
		if more {
			rows = rows[:limit]
		}
		for _, r := range rows {
			out.Items = append(out.Items, runengine.FlowNotificationDTO{NotificationID: r.ID, FlowID: r.FlowID, RelatedFlowID: flowV2String(r.RelatedFlowID), TaskID: flowV2String(r.TaskID), Kind: r.Kind, Status: r.Status, ExecutionID: r.ExecutionID, Title: r.Title, CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt, ResolvedAt: r.ResolvedAt})
		}
		if more {
			last := rows[len(rows)-1]
			out.NextCursor = encodeFlowV2Cursor(struct {
				At time.Time `json:"at"`
				ID string    `json:"id"`
			}{At: last.UpdatedAt, ID: last.ID})
		}
		return tx.Table("flow_notifications AS n").
			Where("n.tenant_id=? AND n.user_id=? AND n.status=? AND EXISTS (SELECT 1 FROM workspaces w WHERE w.id=n.workspace_id AND w.tenant_id=n.tenant_id AND w.user_id=n.user_id)", q.TenantID, q.UserID, FlowNotificationPending).
			Count(&out.PendingCount).Error
	})
	return out, err
}
func (s *Store) DismissFlowNotificationV2(ctx context.Context, p runengine.Principal, notificationID string) (runengine.FlowNotificationDTO, error) {
	var out runengine.FlowNotificationDTO
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var n FlowNotification
		if err := tx.Table("flow_notifications AS n").Select("n.*").Joins("JOIN flow_runs f ON f.id=n.flow_id").
			Joins("JOIN workspaces w ON w.id=f.workspace_id AND w.tenant_id=f.tenant_id AND w.user_id=f.user_id").
			Clauses(clause.Locking{Strength: "UPDATE", Table: clause.Table{Name: "n"}}).
			Where("n.id=? AND n.tenant_id=? AND n.user_id=?", notificationID, p.TenantID, p.UserID).First(&n).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return ErrFlowV2NotFound
			}
			return err
		}
		if n.Status == FlowNotificationResolved {
			return ErrFlowV2StateConflict
		}
		if n.Status == FlowNotificationPending {
			if err := tx.Model(&FlowNotification{}).Where("id=?", n.ID).Updates(map[string]any{"status": FlowNotificationDismissed, "updated_at": flowV2Now()}).Error; err != nil {
				return err
			}
			n.Status = FlowNotificationDismissed
		}
		out = runengine.FlowNotificationDTO{NotificationID: n.ID, FlowID: n.FlowID, RelatedFlowID: flowV2String(n.RelatedFlowID), TaskID: flowV2String(n.TaskID), Kind: n.Kind, Status: n.Status, ExecutionID: n.ExecutionID, Title: n.Title, CreatedAt: n.CreatedAt, UpdatedAt: n.UpdatedAt, ResolvedAt: n.ResolvedAt}
		return nil
	})
	return out, err
}

// flow_notifications.title 上限 512 字节（schema check）；goal 允许到 8192。
// 列表只需要目标快照，写入前按 UTF-8 码点边界截断，不改 flow_runs.goal。
const (
	flowNotificationTitleMaxBytes = 512
	flowNotificationTitleEllipsis = "…" // U+2026，3 字节
)

func flowNotificationTitle(goal string) string {
	if goal == "" {
		return "?"
	}
	if len(goal) <= flowNotificationTitleMaxBytes {
		return goal
	}
	budget := flowNotificationTitleMaxBytes - len(flowNotificationTitleEllipsis)
	kept := budget
	for kept > 0 && !utf8.RuneStart(goal[kept]) {
		kept--
	}
	if kept == 0 {
		return flowNotificationTitleEllipsis
	}
	return goal[:kept] + flowNotificationTitleEllipsis
}

func upsertFlowWaitingNotificationTx(tx *gorm.DB, f FlowRun, executionID, title string) error {
	now := flowV2Now()
	id := newFlowV2ID("fn_")
	title = flowNotificationTitle(title)
	return tx.Exec(`INSERT INTO flow_notifications(id,tenant_id,user_id,workspace_id,flow_id,execution_id,kind,status,title,created_at,updated_at)
	  VALUES(?,?,?,?,?,?,'flow_waiting','pending',?,?,?)
	  ON CONFLICT(flow_id) WHERE kind='flow_waiting' AND status='pending'
	  DO UPDATE SET execution_id=EXCLUDED.execution_id,title=EXCLUDED.title,updated_at=EXCLUDED.updated_at`, id, f.TenantID, f.UserID, f.WorkspaceID, f.ID, executionID, title, now, now).Error
}
func resolveFlowWaitingNotificationTx(tx *gorm.DB, flowID, executionID string, relatedFlowID, taskID *string, now time.Time) error {
	return tx.Model(&FlowNotification{}).Where("flow_id=? AND kind=? AND status=?", flowID, FlowNotificationWaiting, FlowNotificationPending).
		Updates(map[string]any{"status": FlowNotificationResolved, "related_flow_id": relatedFlowID, "task_id": taskID, "execution_id": executionID, "resolved_at": now, "updated_at": now}).Error
}

// Tx 辅助要求调用方已锁定 Flow；与 Task 创建/关联同一个事务。
func HandoffFlowToTaskV2Tx(tx *gorm.DB, p runengine.Principal, flowID, taskID string) error {
	f, err := flowVisibleV2Tx(tx, p, flowID, true)
	if err != nil {
		return err
	}
	if f.Status != FlowStatusWaitingUser {
		return ErrFlowV2StateConflict
	}
	var task struct {
		ID, TenantID string
		SessionID    runengine.SessionID
	}
	if err := tx.Raw(`SELECT id,tenant_id,session_id FROM run_tasks WHERE id=? FOR UPDATE`, taskID).Scan(&task).Error; err != nil {
		return err
	}
	if task.ID == "" || task.TenantID != f.TenantID || task.SessionID != f.SourceSessionID {
		return ErrFlowV2StateConflict
	}
	var linked int64
	if err := tx.Raw(`SELECT count(*) FROM run_tasks WHERE source_flow_id=?`, f.ID).Scan(&linked).Error; err != nil {
		return err
	}
	if linked > 0 {
		return ErrFlowV2StateConflict
	}
	now := flowV2Now()
	if err := tx.Exec(`UPDATE run_tasks SET source_flow_id=?,updated_at=? WHERE id=?`, f.ID, now, taskID).Error; err != nil {
		return err
	}
	if err := tx.Model(&FlowRun{}).Where("id=?", f.ID).Updates(map[string]any{"status": FlowStatusHandedOff, "finished_at": now, "updated_at": now}).Error; err != nil {
		return err
	}
	if err := resolveFlowWaitingNotificationTx(tx, f.ID, lastExecutionID(f), nil, &taskID, now); err != nil {
		return err
	}
	f.Status = FlowStatusHandedOff
	return appendFlowV2EventTx(tx, f, FlowEventHandedOff, "handed off to task", fmt.Sprintf(`{"taskId":%q}`, taskID), nil, nil)
}
func lastExecutionID(f FlowRun) string { return flowV2String(f.LastExecutionID) }

func HandoffFlowToRecoveryV2Tx(tx *gorm.DB, p runengine.Principal, oldFlowID string, newFlow *FlowRun) error {
	if newFlow == nil {
		return errors.New("new recovery flow is required")
	}
	old, err := flowVisibleV2Tx(tx, p, oldFlowID, true)
	if err != nil {
		return err
	}
	if old.Status != FlowStatusWaitingUser || newFlow.TenantID != old.TenantID || newFlow.UserID != old.UserID || newFlow.SourceSessionID != old.SourceSessionID || newFlow.RecoveryOf == nil || *newFlow.RecoveryOf != old.ID {
		return ErrFlowV2StateConflict
	}
	var root FlowRun
	if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id=?", old.RecoveryRoot).First(&root).Error; err != nil {
		return err
	}
	if old.RecoveryDepth >= FlowMaxRecoveryDepth || root.ChainProcessCount+root.ChainProcessReserved >= FlowMaxRecoveryProcesses {
		return ErrFlowV2Quota
	}
	now := flowV2Now()
	if err := tx.Model(&FlowRun{}).Where("id=?", old.ID).Updates(map[string]any{"status": FlowStatusHandedOff, "stop_intent": "", "handoff_flow_id": newFlow.ID, "finished_at": now, "updated_at": now}).Error; err != nil {
		return err
	}
	newID := newFlow.ID
	if err := resolveFlowWaitingNotificationTx(tx, old.ID, lastExecutionID(old), &newID, nil, now); err != nil {
		return err
	}
	old.Status = FlowStatusHandedOff
	return appendFlowV2EventTx(tx, old, FlowEventHandedOff, "handed off to recovery", fmt.Sprintf(`{"relatedFlowId":%q}`, newID), nil, nil)
}

type FlowV2SupervisorRequest struct {
	ExecutionID        string
	ProcessGroupsEmpty bool
	AttestedBy         string
}

// ConvergeFlowV2 只在 supervisor 自行确认组空后写 Flow 终态/等待态。Driver 不得调用。
func (s *Store) ConvergeFlowV2(ctx context.Context, r FlowV2SupervisorRequest) (FlowRun, error) {
	var out FlowRun
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if !r.ProcessGroupsEmpty {
			return ErrFlowV2Clearance
		}
		f, e, err := lockFlowExecutionV2Tx(tx, r.ExecutionID)
		if err != nil {
			return err
		}
		if f.Status == FlowStatusSucceeded || f.Status == FlowStatusStopped || f.Status == FlowStatusWaitingUser || f.Status == FlowStatusHandedOff {
			if f.StopIntent != "" {
				if err := tx.Model(&FlowRun{}).Where("id=?", f.ID).UpdateColumn("stop_intent", "").Error; err != nil {
					return err
				}
			}
			out = f
			return nil
		}
		if e.Status == FlowExecutionRunning || e.Status == FlowExecutionQueued {
			return ErrFlowV2StateConflict
		}
		now := flowV2Now()
		values := map[string]any{"finished_at": now, "updated_at": now, "stop_intent": ""}
		eid := e.ID
		if f.Status == FlowStatusStopping {
			if f.StopIntent == FlowStopAbandon {
				values["status"] = FlowStatusStopped
			} else {
				values["status"] = FlowStatusWaitingUser
			}
		} else if e.Status == FlowExecutionSucceeded && f.FinalResult != nil {
			values["status"] = FlowStatusSucceeded
			values["result_path"] = e.ResultPath
			values["result_publish_status"] = FlowPublishPending
			nid := newFlowV2ID("an_")
			flowPtr := f.ID
			if err := tx.Exec(`INSERT INTO agent_notifications(id,tenant_id,task_id,flow_id,receiver_session_id,kind,dedup_key,status,created_at,updated_at)
			  VALUES(?,?,'',?,?, 'flow_finished',?,'pending',?,?) ON CONFLICT(dedup_key) DO NOTHING`, nid, f.TenantID, &flowPtr, f.SourceSessionID, "flow_finished:"+f.ID, now, now).Error; err != nil {
				return err
			}
			if err := tx.Exec(`INSERT INTO flow_notifications(id,tenant_id,user_id,workspace_id,flow_id,execution_id,kind,status,title,created_at,updated_at)
			  VALUES(?,?,?,?,?,?,'flow_succeeded','pending',?,?,?)
			  ON CONFLICT(flow_id,kind) WHERE kind='flow_succeeded' DO NOTHING`, newFlowV2ID("fn_"), f.TenantID, f.UserID, f.WorkspaceID, f.ID, e.ID, flowNotificationTitle(f.Goal), now, now).Error; err != nil {
				return err
			}
		} else {
			values["status"] = FlowStatusWaitingUser
			values["settle_error_code"] = e.ErrorCode
			values["settle_error_message"] = e.ErrorMessage
		}
		if err := tx.Model(&FlowRun{}).Where("id=?", f.ID).Updates(values).Error; err != nil {
			return err
		}
		if e.HostClearanceAttestedAt == nil {
			if err := tx.Model(&FlowExecution{}).Where("id=?", e.ID).Updates(map[string]any{"host_clearance_attested_at": now, "host_clearance_attested_by": r.AttestedBy, "host_clearance_reason": "process_groups_empty"}).Error; err != nil {
				return err
			}
		}
		if values["status"] == FlowStatusWaitingUser {
			if err := upsertFlowWaitingNotificationTx(tx, f, e.ID, f.Goal); err != nil {
				return err
			}
		}
		if err := appendFlowV2EventTx(tx, f, FlowEventHostClearanceAttested, "process groups empty", `{}`, &eid, nil); err != nil {
			return err
		}
		if err := tx.Where("id=?", f.ID).First(&out).Error; err != nil {
			return err
		}
		return nil
	})
	if err == nil && s != nil {
		s.core.PublishEvent(context.WithoutCancel(ctx), out.TenantID, FlowEventStreamFlowsChanged, out.ID)
		s.core.PublishEvent(context.WithoutCancel(ctx), out.TenantID, FlowEventStreamNotificationsChanged, out.ID)
	}
	return out, err
}

// 崩溃报告与主机 clearance 是两个事实，分别落列；任一事实都不自行推进 Flow 状态。
func (s *Store) RecordFlowDriverDeathV2(ctx context.Context, executionID, reportedBy string) error {
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		f, e, err := lockFlowExecutionV2Tx(tx, executionID)
		if err != nil {
			return err
		}
		now := flowV2Now()
		if err := tx.Model(&FlowExecution{}).Where("id=?", e.ID).Updates(map[string]any{"driver_death_reported_at": now, "driver_death_reported_by": reportedBy, "updated_at": now}).Error; err != nil {
			return err
		}
		eid := e.ID
		return appendFlowV2EventTx(tx, f, FlowEventDriverDeadReported, "driver death reported", `{}`, &eid, nil)
	})
}
func (s *Store) AttestFlowExecutionClearanceV2(ctx context.Context, executionID, attestedBy, reason string) error {
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		f, e, err := lockFlowExecutionV2Tx(tx, executionID)
		if err != nil {
			return err
		}
		now := flowV2Now()
		if err := tx.Model(&FlowExecution{}).Where("id=?", e.ID).Updates(map[string]any{"host_clearance_attested_at": now, "host_clearance_attested_by": attestedBy, "host_clearance_reason": reason}).Error; err != nil {
			return err
		}
		eid := e.ID
		return appendFlowV2EventTx(tx, f, FlowEventHostClearanceAttested, reason, `{}`, &eid, nil)
	})
}

// GetFlowCallGroupV2 返回同 execution 的冻结 call 组，Driver 重启校验用它核对已落库字节。
func (s *Store) GetFlowCallGroupV2(ctx context.Context, executionID string) ([]FlowAgentCall, error) {
	var calls []FlowAgentCall
	err := s.db.WithContext(ctx).Where("execution_id=?", executionID).Order("call_seq").Find(&calls).Error
	return calls, err
}

// 让调用方无需依赖 map 遍历顺序；返回副本按 call_seq 排序。
func SortFlowCallsV2(calls []FlowAgentCall) []FlowAgentCall {
	out := append([]FlowAgentCall(nil), calls...)
	sort.Slice(out, func(i, j int) bool { return out[i].CallSeq < out[j].CallSeq })
	return out
}
