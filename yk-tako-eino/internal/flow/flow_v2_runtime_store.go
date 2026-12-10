package flow

// Flow Driver 的 PostgreSQL 适配层。Driver 只持有本接口，不接触 GORM；本层负责
// execution/lease 身份校验、整组受理、用量回执和补偿记账。Flow 终态仍只由 supervisor 写。

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"yk-tako-eino/internal/runengine"
)

// FlowDriverPGStoreConfig 是启动装配输入。ChildPGDSN 只作为连接模板，密码在受理
// 事务内生成，窄角色 DSN 只随本次调用的出生包返回，不落表、日志或 API。
type FlowDriverPGStoreConfig struct {
	WorkspaceRoot          string
	ChildPGDSN             string
	HeartbeatLeaseTTL      time.Duration
	CallStorageBytes       int64
	ExecutionStorageBytes  int64
	ProxySocket            string
	Now                    func() time.Time
	OwnerAlive             func(context.Context, FlowDriverInstance) bool
	FreezeAgent            func(context.Context, *gorm.DB, string, string, string) (string, string, error)
	WorkspaceAllocatedSize func(context.Context, string, string) (int64, error)
}

type flowDriverPGStore struct {
	*Store
	cfg FlowDriverPGStoreConfig
}

var _ FlowDriverStore = (*flowDriverPGStore)(nil)
var _ FlowReceiptIngester = (*flowDriverPGStore)(nil)

func NewFlowDriverPGStore(store *Store, cfg FlowDriverPGStoreConfig) (*flowDriverPGStore, error) {
	if store == nil || store.db == nil {
		return nil, errors.New("flow driver store is not configured")
	}
	if cfg.WorkspaceRoot == "" || !filepath.IsAbs(cfg.WorkspaceRoot) {
		return nil, errors.New("flow workspace root must be absolute")
	}
	if cfg.ChildPGDSN == "" {
		return nil, errors.New("flow child PostgreSQL DSN is required")
	}
	if _, err := flowChildRoleDSN(cfg.ChildPGDSN, "fc_preflight", "preflight-only"); err != nil {
		return nil, fmt.Errorf("invalid flow child PostgreSQL DSN: %w", err)
	}
	if cfg.HeartbeatLeaseTTL <= 0 {
		cfg.HeartbeatLeaseTTL = 30 * time.Second
	}
	if cfg.CallStorageBytes <= 0 {
		cfg.CallStorageBytes = FlowDefaultCallStorageBytes
	}
	if cfg.ExecutionStorageBytes <= 0 {
		cfg.ExecutionStorageBytes = FlowDefaultExecutionStorageBytes
	}
	if cfg.ExecutionStorageBytes < cfg.CallStorageBytes {
		return nil, errors.New("flow execution storage limit is below one call reservation")
	}
	if cfg.ProxySocket == "" {
		cfg.ProxySocket = "model.sock"
	}
	if filepath.Base(cfg.ProxySocket) != cfg.ProxySocket || cfg.ProxySocket == "." || cfg.ProxySocket == ".." {
		return nil, errors.New("flow proxy socket must be a filename")
	}
	if cfg.Now == nil {
		cfg.Now = flowV2Now
	}
	if cfg.OwnerAlive == nil {
		cfg.OwnerAlive = flowDriverOwnerAlive
	}
	if cfg.FreezeAgent == nil {
		cfg.FreezeAgent = freezeFlowDriverAgent
	}
	if cfg.WorkspaceAllocatedSize == nil {
		cfg.WorkspaceAllocatedSize = flowDriverWorkspaceAllocatedSize
	}
	return &flowDriverPGStore{Store: store, cfg: cfg}, nil
}

func (s *flowDriverPGStore) now() time.Time {
	if s.cfg.Now == nil {
		return flowV2Now().UTC()
	}
	return s.cfg.Now().UTC()
}

func (s *flowDriverPGStore) LoadExecution(ctx context.Context, executionID string) (FlowDriverExecution, error) {
	var row struct {
		FlowExecution
		TenantID    string `gorm:"column:tenant_id"`
		UserID      string `gorm:"column:user_id"`
		WorkspaceID string `gorm:"column:workspace_id"`
		AllowAgents string `gorm:"column:allow_agents"`
		StopIntent  string `gorm:"column:stop_intent"`
	}
	err := s.db.WithContext(ctx).Table("flow_executions AS e").
		Select("e.*,f.tenant_id,f.user_id,f.workspace_id,f.allow_agents,f.stop_intent").
		Joins("JOIN flow_runs f ON f.id=e.flow_id AND f.deleted_at IS NULL").
		Where("e.id=?", executionID).Scan(&row).Error
	if err != nil {
		return FlowDriverExecution{}, err
	}
	if row.ID == "" {
		return FlowDriverExecution{}, ErrFlowV2NotFound
	}
	var allow []string
	if err := json.Unmarshal([]byte(row.AllowAgents), &allow); err != nil {
		return FlowDriverExecution{}, fmt.Errorf("invalid frozen allowAgents: %w", err)
	}
	runtimePath := fmt.Sprintf("runtime/flows/%s/%s", row.FlowID, row.ID)
	projectRoot, err := runengine.WorkspaceDir(s.cfg.WorkspaceRoot, row.TenantID, row.WorkspaceID)
	if err != nil {
		return FlowDriverExecution{}, err
	}
	out := FlowDriverExecution{
		ID: row.ID, FlowID: row.FlowID, TenantID: row.TenantID, WorkspaceID: row.WorkspaceID,
		// execution 主键唯一且不可变，作为该次 attempt 的身份；attempt_no 用于展示。
		AttemptID: row.ID, BinaryBuildID: row.BinaryBuildID, DriverInstanceID: row.DriverInstanceID,
		DriverLeaseEpoch: row.DriverLeaseEpoch, Script: row.Script, ArgsJSON: json.RawMessage(row.ArgsJSON),
		ScriptSHA256: row.ScriptSHA256, WorkspaceRoot: projectRoot,
		ExecutionRoot: filepath.Join(projectRoot, filepath.FromSlash(runtimePath)), RuntimePath: runtimePath,
		AllowAgents: allow, StopIntent: row.StopIntent,
	}
	if err := validateFlowDriverExecution(out); err != nil {
		return FlowDriverExecution{}, err
	}
	return out, nil
}

func (s *flowDriverPGStore) RegisterUsageKey(ctx context.Context, driverInstanceID, keyID, secretHex string, expiresAt time.Time) error {
	if !flowV2SafeID.MatchString(keyID) || expiresAt.IsZero() {
		return errors.New("invalid usage key registration")
	}
	if _, err := flowV2DecodeUsageSecret(secretHex); err != nil {
		return err
	}
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var executions int64
		if err := tx.Model(&FlowExecution{}).Where("driver_instance_id=? AND status=?", driverInstanceID, FlowExecutionRunning).Count(&executions).Error; err != nil {
			return err
		}
		if executions != 1 {
			return errors.New("driver instance does not have exactly one running execution")
		}
		var e FlowExecution
		if err := tx.Where("driver_instance_id=? AND status=?", driverInstanceID, FlowExecutionRunning).First(&e).Error; err != nil {
			return err
		}
		var f FlowRun
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id=?", e.FlowID).First(&f).Error; err != nil {
			return err
		}
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("id=? AND flow_id=? AND driver_instance_id=? AND status=?", e.ID, f.ID, driverInstanceID, FlowExecutionRunning).First(&e).Error; err != nil {
			return err
		}
		var instance FlowDriverInstance
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("instance_id=? AND state='active'", driverInstanceID).First(&instance).Error; err != nil {
			return err
		}
		now := s.now()
		if !expiresAt.After(now) {
			return errors.New("usage key expiry must be in the future")
		}
		return tx.Create(&FlowModelUsageKey{KeyID: keyID, TenantID: f.TenantID, DriverInstanceID: driverInstanceID,
			SecretBytea: []byte(secretHex), CreatedAt: now, ExpiresAt: expiresAt.UTC()}).Error
	})
}

func (s *flowDriverPGStore) ExtendUsageKey(ctx context.Context, driverInstanceID, keyID string, expiresAt time.Time) error {
	if !flowV2SafeID.MatchString(keyID) || expiresAt.IsZero() {
		return errors.New("invalid usage key extension")
	}
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var e FlowExecution
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("driver_instance_id=? AND status=?", driverInstanceID, FlowExecutionRunning).First(&e).Error; err != nil {
			return err
		}
		var instance FlowDriverInstance
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("instance_id=? AND state='active'", driverInstanceID).First(&instance).Error; err != nil {
			return err
		}
		var key FlowModelUsageKey
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("key_id=? AND driver_instance_id=? AND revoked_at IS NULL", keyID, driverInstanceID).First(&key).Error; err != nil {
			return err
		}
		now := s.now()
		if !expiresAt.After(now) {
			return errors.New("usage key expiry must be in the future")
		}
		if !expiresAt.After(key.ExpiresAt) {
			return nil
		}
		return tx.Model(&FlowModelUsageKey{}).Where("key_id=? AND driver_instance_id=? AND revoked_at IS NULL", keyID, driverInstanceID).
			Update("expires_at", expiresAt.UTC()).Error
	})
}

func (s *flowDriverPGStore) DriverControl(ctx context.Context, executionID string) (FlowDriverControl, error) {
	var e FlowExecution
	if err := s.db.WithContext(ctx).Where("id=?", executionID).First(&e).Error; err != nil {
		return FlowDriverControl{}, err
	}
	var f FlowRun
	if err := s.db.WithContext(ctx).Where("id=?", e.FlowID).First(&f).Error; err != nil {
		return FlowDriverControl{}, err
	}
	var instance FlowDriverInstance
	if err := s.db.WithContext(ctx).Where("instance_id=?", e.DriverInstanceID).First(&instance).Error; err != nil {
		return FlowDriverControl{}, err
	}
	control := FlowDriverControl{StopIntent: f.StopIntent, OwnerAlive: s.cfg.OwnerAlive(ctx, instance)}
	if control.StopIntent != "" {
		control.KillAfter = s.now().Add(10 * time.Second)
	}
	return control, nil
}

func (s *flowDriverPGStore) Heartbeat(ctx context.Context, executionID string, epoch int64, resource map[string]any) error {
	var raw *string
	if resource != nil {
		body, err := json.Marshal(resource)
		if err != nil || len(body) > 8192 {
			return errors.New("invalid execution resource snapshot")
		}
		raw = optionalString(string(body))
	}
	changed, err := s.Store.HeartbeatFlowExecutionV2(ctx, executionID, epoch, s.now().Add(s.cfg.HeartbeatLeaseTTL), raw)
	if err == nil && !changed {
		return ErrFlowV2LeaseConflict
	}
	return err
}

func (s *flowDriverPGStore) RecordCallResource(ctx context.Context, executionID string, epoch int64, callID string, resource map[string]any) error {
	_, err := s.Store.RecordFlowCallResourceV2(ctx, executionID, epoch, callID, resource)
	return err
}

func (s *flowDriverPGStore) AcceptCallGroup(ctx context.Context, exec FlowDriverExecution, requests []FlowDriverCallRequest) ([]FlowDriverCall, error) {
	return s.acceptCallGroup(ctx, exec, requests, "", "")
}

func (s *flowDriverPGStore) RejectCallGroup(ctx context.Context, exec FlowDriverExecution, requests []FlowDriverCallRequest, code, message string) ([]FlowDriverCall, error) {
	if code == "" || message == "" || len(message) > 8192 {
		return nil, errors.New("invalid call group rejection")
	}
	return s.acceptCallGroup(ctx, exec, requests, code, message)
}

func (s *flowDriverPGStore) acceptCallGroup(ctx context.Context, exec FlowDriverExecution, requests []FlowDriverCallRequest, rejectCode, rejectMessage string) ([]FlowDriverCall, error) {
	if len(requests) == 0 || len(requests) > flowV2MaxConcurrentCalls {
		return nil, ErrFlowV2Quota
	}
	if err := validateFlowDriverExecution(exec); err != nil {
		return nil, err
	}
	specs := make([]FlowV2CallSpec, len(requests))
	modelRefs := make([]string, len(requests))
	for i, req := range requests {
		if req.Seq < 1 || len(requests) > 1 && req.Seq != requests[0].Seq+i || !runengine.ValidAgentName(req.Agent) || !flowV2AllowedAgent(exec.AllowAgents, req.Agent) || len(req.Prompt) == 0 || len([]byte(req.Prompt)) > flowMaxPromptBytes {
			return nil, errors.New("invalid call group request")
		}
		if len(req.Schema) > 0 {
			if _, err := compileFlowOutputSchema(req.Schema); err != nil {
				return nil, fmt.Errorf("invalid output schema: %w", err)
			}
		}
		id := newFlowV2ID("fc_")
		specs[i] = FlowV2CallSpec{ID: id, Key: req.Key, Label: req.Label, Phase: req.Phase, AgentName: req.Agent,
			Prompt: req.Prompt, OutputSchemaJSON: string(req.Schema), PGRoleName: flowCallRoleName(id), ReservedBytes: s.cfg.CallStorageBytes}
	}
	calls := make([]FlowAgentCall, 0, len(requests))
	birth := make([]FlowDriverCall, 0, len(requests))
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		f, e, err := s.lockDriverExecutionTx(tx, exec)
		if err != nil {
			return fmt.Errorf("accept: lock flow/execution: %w", err)
		}
		if rejectCode == "" && (f.Status != FlowStatusRunning || f.StopIntent != "") {
			return ErrFlowV2StateConflict
		}
		// root 在 depth=0 时就是本 Flow；depth≥1 时按链头重读。**dest 不能预填主键**：
		// gorm 的单行查询回调会把非零的目标主键自动追加为第二个谓词
		// （callbacks/query.go:49-51），`root := f` 会让链头回读变成
		// `WHERE id=链头 AND flow_runs.id=本Flow`——永不相等，0 行，record not found。
		// 只影响 depth≥1；所有恢复场景验收脚本都不发调用，从未踩过这行。
		var root FlowRun
		if f.RecoveryDepth > 0 {
			var loaded FlowRun
			if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id=?", f.RecoveryRoot).First(&loaded).Error; err != nil {
				return fmt.Errorf("accept: load recovery root %s (flow=%s depth=%d): %w", f.RecoveryRoot, f.ID, f.RecoveryDepth, err)
			}
			root = loaded
		} else {
			root = f
		}
		if rejectCode == "" {
			if err := tx.Exec(`SELECT pg_advisory_xact_lock(hashtextextended(?,0))`, "flow-tenant:"+f.TenantID).Error; err != nil {
				return err
			}
			var tenant struct {
				ID              string `gorm:"column:id"`
				DailyTokens     int64  `gorm:"column:daily_tokens"`
				MaxStorageBytes int64  `gorm:"column:max_storage_bytes"`
			}
			if err := tx.Raw(`SELECT id,daily_tokens,max_storage_bytes FROM tenants WHERE id=? FOR UPDATE`, f.TenantID).Scan(&tenant).Error; err != nil {
				return err
			}
			if tenant.ID == "" {
				return errors.New("flow tenant quota configuration is missing")
			}
			var used int64
			if err := tx.Raw(`SELECT coalesce(tokens,0) FROM tenant_usage_daily WHERE tenant_id=? AND day=?`, f.TenantID, s.now().Format("2006-01-02")).Scan(&used).Error; err != nil {
				return err
			}
			var active int64
			if err := tx.Model(&FlowAgentCall{}).Where("execution_id=? AND status IN (?,?)", e.ID, FlowCallRunning, FlowCallQueued).Count(&active).Error; err != nil {
				return err
			}
			if tenant.DailyTokens > 0 && used >= tenant.DailyTokens {
				rejectCode, rejectMessage = "token_quota", "call group rejected before process start"
			} else if active > int64(flowV2MaxConcurrentCalls-len(specs)) || root.ChainProcessCount > int64(flowMaxChainProcesses-len(specs)) || root.ChainProcessReserved > int64(flowMaxChainProcesses-len(specs))-root.ChainProcessCount {
				rejectCode, rejectMessage = "process_limit", "call group rejected before process start"
			}
			_ = tenant.MaxStorageBytes // tenant outstanding is checked by flow_tenant_storage_reserve below.
		}
		var total int64
		for _, spec := range specs {
			if spec.ReservedBytes <= 0 || spec.ReservedBytes > s.cfg.ExecutionStorageBytes || total > math.MaxInt64-spec.ReservedBytes {
				return errors.New("call storage reservation overflow")
			}
			total += spec.ReservedBytes
		}
		if rejectCode == "" && (e.StorageAllocatedBytes < 0 || e.StorageAllocatedBytes > s.cfg.ExecutionStorageBytes || total > s.cfg.ExecutionStorageBytes-e.StorageAllocatedBytes) {
			rejectCode, rejectMessage = "storage_limit", "execution storage reservation exceeds limit"
		}
		now := s.now()
		var seq int32
		if err := tx.Raw(`SELECT coalesce(max(call_seq),0) FROM flow_agent_calls WHERE execution_id=?`, e.ID).Scan(&seq).Error; err != nil {
			return err
		}
		if seq < 0 || requests[0].Seq != int(seq)+1 || int64(seq)+int64(len(requests)) > math.MaxInt32 {
			return errors.New("call group sequence does not follow the execution")
		}
		for i := range specs {
			spec := &specs[i]
			if rejectCode == "" {
				snapshot, modelRef, err := s.cfg.FreezeAgent(ctx, tx, f.TenantID, f.UserID, spec.AgentName)
				if err != nil {
					return err
				}
				if snapshot == "" || !json.Valid([]byte(snapshot)) {
					return errors.New("agent freeze returned an invalid snapshot")
				}
				spec.AgentSnapshotJSON, modelRefs[i] = snapshot, modelRef
			} else {
				spec.AgentSnapshotJSON = `{}`
			}
			call := FlowAgentCall{ID: spec.ID, ExecutionID: e.ID, FlowID: f.ID, TenantID: f.TenantID, CallSeq: seq + int32(i) + 1,
				Key: spec.Key, Label: spec.Label, Phase: spec.Phase, AgentName: spec.AgentName, Prompt: spec.Prompt,
				OutputSchemaJSON: optionalJSON(spec.OutputSchemaJSON), Status: FlowCallQueued, AgentSnapshotJSON: spec.AgentSnapshotJSON, CreatedAt: now, UpdatedAt: now}
			if rejectCode != "" {
				call.Status, call.ErrorCode, call.ErrorMessage, call.FinishedAt = FlowCallFailed, rejectCode, rejectMessage, &now
			} else {
				call.PGRoleName = spec.PGRoleName
				call.StorageReservationID = optionalString(newFlowV2ID("fr_"))
			}
			if err := tx.Create(&call).Error; err != nil {
				return err
			}
			calls = append(calls, call)
		}
		if rejectCode != "" {
			for _, call := range calls {
				payload, _ := json.Marshal(map[string]any{"status": call.Status, "errorCode": call.ErrorCode})
				eid, cid := e.ID, call.ID
				if err := appendFlowV2EventTx(tx, f, FlowEventCallFinished, call.Key+" "+call.Status, string(payload), &eid, &cid); err != nil {
					return err
				}
			}
			return nil
		}
		actualUsed, err := s.cfg.WorkspaceAllocatedSize(ctx, s.cfg.WorkspaceRoot, f.TenantID)
		if err != nil {
			return err
		}
		if actualUsed < 0 {
			return errors.New("workspace allocated size must be nonnegative")
		}
		if err := tx.Exec(`INSERT INTO tenant_storage(tenant_id,reserved) VALUES(?,0) ON CONFLICT(tenant_id) DO NOTHING`, f.TenantID).Error; err != nil {
			return err
		}
		var accounting struct {
			Reserved     int64 `gorm:"column:reserved"`
			Materialized int64 `gorm:"column:materialized"`
		}
		if err := tx.Raw(`SELECT reserved FROM tenant_storage WHERE tenant_id=? FOR UPDATE`, f.TenantID).Scan(&accounting.Reserved).Error; err != nil {
			return err
		}
		if err := tx.Raw(`SELECT coalesce(sum(materialized_bytes),0) FROM flow_call_reservations WHERE tenant_id=? AND released_at IS NULL`, f.TenantID).Scan(&accounting.Materialized).Error; err != nil {
			return err
		}
		outstanding := accounting.Reserved - accounting.Materialized
		if accounting.Reserved < 0 || accounting.Materialized < 0 || outstanding < 0 || actualUsed > math.MaxInt64-outstanding || actualUsed+outstanding > math.MaxInt64-total {
			return errors.New("flow storage accounting overflow or corruption")
		}
		ok, err := flow_tenant_storage_reserve(tx, specs[0].ID, total, actualUsed)
		if err != nil {
			return err
		}
		if !ok {
			for i := range calls {
				calls[i].Status, calls[i].ErrorCode, calls[i].StorageReservationID, calls[i].FinishedAt = FlowCallFailed, "storage_limit", nil, &now
				if err := tx.Model(&FlowAgentCall{}).Where("id=?", calls[i].ID).Updates(map[string]any{"status": FlowCallFailed,
					"error_code": "storage_limit", "error_message": "call group storage reservation exceeds tenant limit", "storage_reservation_id": nil, "finished_at": now, "updated_at": now}).Error; err != nil {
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
		// CREATE ROLE 在 PostgreSQL 中可回滚；与 call/reservation/配额同一事务提交。
		for i, spec := range specs {
			password, err := newFlowRolePassword()
			if err != nil {
				return err
			}
			if err := createFlowDriverCallRoleTx(ctx, tx, spec.ID, password); err != nil {
				return err
			}
			// 子代理 bootstrap 只认数据库里的工作区根绑定；漏绑会让每个 call 必然死于
			// "call workspace root is not bound"。exec.WorkspaceRoot 已在
			// lockDriverExecutionTx 校验等于规范项目根。
			if err := BindFlowV2CallWorkspaceRoot(ctx, tx, spec.ID, exec.WorkspaceRoot); err != nil {
				return err
			}
			dsn, err := flowChildRoleDSN(s.cfg.ChildPGDSN, spec.PGRoleName, password)
			if err != nil {
				return err
			}
			callRoot := filepath.Join(exec.ExecutionRoot, "calls", spec.ID)
			birth = append(birth, FlowDriverCall{ID: spec.ID, ExecutionID: e.ID, FlowID: f.ID, TenantID: f.TenantID,
				Seq: requests[i].Seq, AgentName: spec.AgentName, Prompt: spec.Prompt, Status: FlowCallQueued,
				ModelRef: modelRefs[i], OutputSchema: json.RawMessage(spec.OutputSchemaJSON), RoleDSN: dsn,
				CallRoot: callRoot, ProxySocket: filepath.Join(callRoot, s.cfg.ProxySocket)})
		}
		for _, spec := range specs {
			if err := tx.Create(&FlowReservation{ID: flowV2String(findCall(calls, spec.ID).StorageReservationID), CallID: spec.ID,
				TenantID: f.TenantID, ExecutionID: e.ID, ReservedBytes: spec.ReservedBytes, CreatedAt: now}).Error; err != nil {
				return err
			}
		}
		if err := tx.Model(&FlowExecution{}).Where("id=?", e.ID).Updates(map[string]any{"storage_reserved_bytes": gorm.Expr("storage_reserved_bytes+?", total),
			"storage_allocated_bytes": gorm.Expr("storage_allocated_bytes+?", total), "updated_at": now}).Error; err != nil {
			return err
		}
		res := tx.Model(&FlowRun{}).Where("id=? AND chain_process_reserved<=?", root.ID, flowMaxChainProcesses-len(specs)).
			UpdateColumn("chain_process_reserved", gorm.Expr("chain_process_reserved+?", len(specs)))
		if res.Error != nil || res.RowsAffected != 1 {
			return errors.New("flow process reservation accounting overflow")
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	out := make([]FlowDriverCall, 0, len(calls))
	for i, call := range calls {
		if i < len(birth) {
			out = append(out, birth[i])
		} else {
			out = append(out, flowDriverCallFromRow(call, exec, s.cfg.ProxySocket))
		}
	}
	return out, nil
}

func (s *flowDriverPGStore) lockDriverExecutionTx(tx *gorm.DB, exec FlowDriverExecution) (FlowRun, FlowExecution, error) {
	var f FlowRun
	if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id=? AND tenant_id=? AND workspace_id=? AND deleted_at IS NULL", exec.FlowID, exec.TenantID, exec.WorkspaceID).First(&f).Error; err != nil {
		return f, FlowExecution{}, err
	}
	var e FlowExecution
	if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id=? AND flow_id=? AND driver_lease_epoch=? AND status=?", exec.ID, f.ID, exec.DriverLeaseEpoch, FlowExecutionRunning).First(&e).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return f, e, ErrFlowV2LeaseConflict
		}
		return f, e, err
	}
	projectRoot, err := runengine.WorkspaceDir(s.cfg.WorkspaceRoot, f.TenantID, f.WorkspaceID)
	if err != nil {
		return f, e, err
	}
	runtimePath := fmt.Sprintf("runtime/flows/%s/%s", f.ID, e.ID)
	if e.BinaryBuildID != exec.BinaryBuildID || e.DriverInstanceID != exec.DriverInstanceID || e.ScriptSHA256 != exec.ScriptSHA256 || e.Script != exec.Script || e.ArgsJSON != string(exec.ArgsJSON) ||
		exec.AttemptID != e.ID || exec.WorkspaceRoot != projectRoot || exec.RuntimePath != runtimePath || exec.ExecutionRoot != filepath.Join(projectRoot, filepath.FromSlash(runtimePath)) {
		return f, e, ErrFlowV2LeaseConflict
	}
	var allowed []string
	if err := json.Unmarshal([]byte(f.AllowAgents), &allowed); err != nil || len(allowed) != len(exec.AllowAgents) {
		return f, e, ErrFlowV2LeaseConflict
	}
	for i := range allowed {
		if allowed[i] != exec.AllowAgents[i] {
			return f, e, ErrFlowV2LeaseConflict
		}
	}
	return f, e, nil
}

func (s *flowDriverPGStore) MarkCallRunning(ctx context.Context, executionID string, epoch int64, callID string) (bool, error) {
	started := false
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var e FlowExecution
		if err := tx.Where("id=?", executionID).First(&e).Error; err != nil {
			return err
		}
		f, e, err := lockFlowExecutionEpochTx(tx, e.FlowID, e.ID, epoch)
		if err != nil {
			return err
		}
		var c FlowAgentCall
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id=? AND execution_id=? AND status=?", callID, e.ID, FlowCallQueued).First(&c).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return nil
			}
			return err
		}
		if f.Status != FlowStatusRunning || f.StopIntent != "" || c.CancelRequestedAt != nil {
			return nil
		}
		now := s.now()
		if err := tx.Model(&FlowAgentCall{}).Where("id=?", c.ID).Updates(map[string]any{"status": FlowCallRunning, "started_at": now, "updated_at": now}).Error; err != nil {
			return err
		}
		eid, cid := e.ID, c.ID
		if err := appendFlowV2EventTx(tx, f, FlowEventCallStarted, c.Key+" started", `{}`, &eid, &cid); err != nil {
			return err
		}
		started = true
		return nil
	})
	return started, err
}

func (s *flowDriverPGStore) RecordCallStarted(ctx context.Context, executionID string, epoch int64, callID string, pid, pgid int, processStart, ticket string) error {
	if pid <= 0 || pgid <= 0 || int64(pid) > math.MaxInt32 || int64(pgid) > math.MaxInt32 || len(processStart) > 256 || ticket == "" {
		return errors.New("invalid process identity")
	}
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var e FlowExecution
		if err := tx.Where("id=?", executionID).First(&e).Error; err != nil {
			return err
		}
		var f FlowRun
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id=?", e.FlowID).First(&f).Error; err != nil {
			return err
		}
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id=? AND driver_lease_epoch=? AND status=?", e.ID, epoch, FlowExecutionRunning).First(&e).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return ErrFlowV2LeaseConflict
			}
			return err
		}
		var root FlowRun
		if f.RecoveryDepth > 0 {
			var loaded FlowRun
			if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id=?", f.RecoveryRoot).First(&loaded).Error; err != nil {
				return fmt.Errorf("record_call_started: load recovery root %s (flow=%s depth=%d): %w", f.RecoveryRoot, f.ID, f.RecoveryDepth, err)
			}
			root = loaded
		} else {
			root = f
		}
		var c FlowAgentCall
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id=? AND execution_id=? AND status=?", callID, e.ID, FlowCallRunning).First(&c).Error; err != nil {
			return fmt.Errorf("record_call_started: load call %s: %w", callID, err)
		}
		if !c.ProcessCounted && (f.Status != FlowStatusRunning || f.StopIntent != "" || c.CancelRequestedAt != nil) {
			return ErrFlowV2StateConflict
		}
		if c.ProcessCounted {
			if c.PID != nil && c.PGID != nil && *c.PID == int32(pid) && *c.PGID == int32(pgid) && c.ProcessStart == processStart {
				return nil
			}
			return ErrFlowV2StateConflict
		}
		if err := tx.Model(&FlowAgentCall{}).Where("id=?", c.ID).Updates(map[string]any{"process_counted": true, "pid": pid, "pgid": pgid, "process_start": processStart, "updated_at": s.now()}).Error; err != nil {
			return err
		}
		res := tx.Model(&FlowRun{}).Where("id=? AND chain_process_reserved>0", root.ID).Updates(map[string]any{
			"chain_process_reserved": gorm.Expr("chain_process_reserved-1"), "chain_process_count": gorm.Expr("chain_process_count+1")})
		if res.Error != nil || res.RowsAffected != 1 {
			return errors.New("flow process reservation accounting underflow")
		}
		// ticket 只供当前 Driver 的 proxy 绑定进程组；PG 不保存该能力凭证。
		return nil
	})
}

func (s *flowDriverPGStore) FailCallStart(ctx context.Context, executionID string, epoch int64, callID, code, message string) error {
	if code == "" || message == "" || len(message) > 8192 {
		return errors.New("invalid call start failure")
	}
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var e FlowExecution
		if err := tx.Where("id=?", executionID).First(&e).Error; err != nil {
			return err
		}
		f, e, err := lockFlowExecutionEpochTx(tx, e.FlowID, e.ID, epoch)
		if err != nil {
			return err
		}
		root, err := lockFlowRootTx(tx, f)
		if err != nil {
			return err
		}
		var c FlowAgentCall
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id=? AND execution_id=? AND process_counted=false AND status IN (?,?)", callID, e.ID, FlowCallQueued, FlowCallRunning).First(&c).Error; err != nil {
			return err
		}
		now := s.now()
		if err := tx.Model(&FlowAgentCall{}).Where("id=?", c.ID).Updates(map[string]any{"status": FlowCallInterrupted, "error_code": code, "error_message": message, "finished_at": now, "process_cleared_at": now, "role_cleanup_after": now, "updated_at": now}).Error; err != nil {
			return err
		}
		if err := releaseFlowCallReservationTx(tx, root, c, now); err != nil {
			return err
		}
		eid, cid := e.ID, c.ID
		return appendFlowV2EventTx(tx, f, FlowEventCallFinished, "process start failed", `{}`, &eid, &cid)
	})
}

func (s *flowDriverPGStore) CancelUnstartedCalls(ctx context.Context, executionID string, epoch int64, callIDs []string, reason string) error {
	if reason == "" || len(reason) > 8192 || len(callIDs) == 0 {
		return errors.New("invalid unstarted call cancellation")
	}
	if err := s.cancelUnstartedCalls(ctx, executionID, epoch, callIDs, reason); err != nil {
		return err
	}
	for _, callID := range callIDs {
		_ = s.CleanupCallRole(ctx, callID)
	}
	return nil
}

func (s *flowDriverPGStore) cancelUnstartedCalls(ctx context.Context, executionID string, epoch int64, callIDs []string, reason string) error {
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var e FlowExecution
		if err := tx.Where("id=?", executionID).First(&e).Error; err != nil {
			return err
		}
		f, e, err := lockFlowExecutionEpochTx(tx, e.FlowID, e.ID, epoch)
		if err != nil {
			return err
		}
		root, err := lockFlowRootTx(tx, f)
		if err != nil {
			return err
		}
		var calls []FlowAgentCall
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("execution_id=? AND id IN ? AND status=? AND process_counted=false", e.ID, callIDs, FlowCallQueued).Find(&calls).Error; err != nil {
			return err
		}
		now := s.now()
		for _, c := range calls {
			if err := tx.Model(&FlowAgentCall{}).Where("id=?", c.ID).Updates(map[string]any{"status": FlowCallCancelled, "cancel_reason": reason, "finished_at": now, "process_cleared_at": now, "role_cleanup_after": now, "updated_at": now}).Error; err != nil {
				return err
			}
			if err := releaseFlowCallReservationTx(tx, root, c, now); err != nil {
				return err
			}
			eid, cid := e.ID, c.ID
			if err := appendFlowV2EventTx(tx, f, FlowEventCallFinished, "queued call cancelled", `{}`, &eid, &cid); err != nil {
				return err
			}
		}
		return nil
	})
}

func (s *flowDriverPGStore) GetCall(ctx context.Context, callID string) (FlowDriverCall, error) {
	var c FlowAgentCall
	if err := s.db.WithContext(ctx).Where("id=?", callID).First(&c).Error; err != nil {
		return FlowDriverCall{}, err
	}
	var e FlowExecution
	if err := s.db.WithContext(ctx).Where("id=? AND flow_id=?", c.ExecutionID, c.FlowID).First(&e).Error; err != nil {
		return FlowDriverCall{}, err
	}
	var f FlowRun
	if err := s.db.WithContext(ctx).Where("id=? AND tenant_id=?", e.FlowID, c.TenantID).First(&f).Error; err != nil {
		return FlowDriverCall{}, err
	}
	projectRoot, err := runengine.WorkspaceDir(s.cfg.WorkspaceRoot, f.TenantID, f.WorkspaceID)
	if err != nil {
		return FlowDriverCall{}, err
	}
	runtimePath := fmt.Sprintf("runtime/flows/%s/%s", e.FlowID, e.ID)
	return flowDriverCallFromRow(c, FlowDriverExecution{ID: e.ID, FlowID: e.FlowID, WorkspaceRoot: projectRoot,
		RuntimePath: runtimePath, ExecutionRoot: filepath.Join(projectRoot, filepath.FromSlash(runtimePath))}, s.cfg.ProxySocket), nil
}

func (s *flowDriverPGStore) AuthorizeModelRound(ctx context.Context, executionID string, epoch int64, callID, model string) error {
	if !flowV2SafeID.MatchString(callID) || model == "" || strings.ContainsAny(model, "\r\n") || len(model) > 512 {
		return errors.New("invalid model identity")
	}
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var e FlowExecution
		if err := tx.Where("id=?", executionID).First(&e).Error; err != nil {
			return err
		}
		f, _, err := lockFlowExecutionEpochTx(tx, e.FlowID, e.ID, epoch)
		if err != nil {
			return err
		}
		var tenant struct {
			ID          string `gorm:"column:id"`
			DailyTokens int64  `gorm:"column:daily_tokens"`
		}
		if err := tx.Raw(`SELECT id,daily_tokens FROM tenants WHERE id=? FOR UPDATE`, f.TenantID).Scan(&tenant).Error; err != nil {
			return err
		}
		if tenant.ID == "" {
			return errors.New("flow tenant quota configuration is missing")
		}
		var call FlowAgentCall
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id=? AND execution_id=? AND status=?", callID, e.ID, FlowCallRunning).First(&call).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return ErrFlowV2StateConflict
			}
			return err
		}
		var snapshot struct {
			ModelRef string `gorm:"column:model_ref"`
		}
		if err := tx.Raw(`SELECT agent_snapshot_json->>'modelRef' AS model_ref FROM flow_agent_calls WHERE id=?`, call.ID).Scan(&snapshot).Error; err != nil {
			return err
		}
		if snapshot.ModelRef == "" || snapshot.ModelRef != model {
			return ErrFlowV2StateConflict
		}
		var used int64
		if err := tx.Raw(`SELECT coalesce(tokens,0) FROM tenant_usage_daily WHERE tenant_id=? AND day=?`, f.TenantID, s.now().Format("2006-01-02")).Scan(&used).Error; err != nil {
			return err
		}
		if tenant.DailyTokens > 0 && used >= tenant.DailyTokens {
			return ErrFlowV2Quota
		}
		return nil
	})
}

func (s *flowDriverPGStore) RejectCallResult(ctx context.Context, executionID string, epoch int64, callID, code, message string) error {
	if code == "" || message == "" || len(message) > 8192 {
		return errors.New("invalid call result rejection")
	}
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var e FlowExecution
		if err := tx.Where("id=?", executionID).First(&e).Error; err != nil {
			return err
		}
		f, e, err := lockFlowExecutionEpochTx(tx, e.FlowID, e.ID, epoch)
		if err != nil {
			return err
		}
		var c FlowAgentCall
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id=? AND execution_id=? AND status=?", callID, e.ID, FlowCallRunning).First(&c).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return ErrFlowV2StateConflict
			}
			return err
		}
		now := s.now()
		if err := tx.Model(&FlowAgentCall{}).Where("id=?", c.ID).Updates(map[string]any{"status": FlowCallInterrupted, "error_code": code, "error_message": message, "finished_at": now, "updated_at": now}).Error; err != nil {
			return err
		}
		eid, cid := e.ID, c.ID
		return appendFlowV2EventTx(tx, f, FlowEventCallFinished, "process result rejected", `{}`, &eid, &cid)
	})
}

func (s *flowDriverPGStore) AttestCallClearance(ctx context.Context, executionID, callID string) error {
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var e FlowExecution
		if err := tx.Where("id=?", executionID).First(&e).Error; err != nil {
			return err
		}
		var f FlowRun
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id=?", e.FlowID).First(&f).Error; err != nil {
			return err
		}
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id=?", e.ID).First(&e).Error; err != nil {
			return err
		}
		root, err := lockFlowRootTx(tx, f)
		if err != nil {
			return err
		}
		var c FlowAgentCall
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id=? AND execution_id=? AND flow_id=?", callID, e.ID, f.ID).First(&c).Error; err != nil {
			return err
		}
		if c.FinishedAt == nil || (c.Status != FlowCallSucceeded && c.Status != FlowCallFailed && c.Status != FlowCallInterrupted && c.Status != FlowCallCancelled) {
			return ErrFlowV2StateConflict
		}
		if c.ProcessClearedAt != nil {
			return nil
		}
		var reservation FlowReservation
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("call_id=?", c.ID).First(&reservation).Error; err != nil {
			return err
		}
		now := s.now()
		if reservation.ReleasedAt == nil {
			if err := releaseFlowCallReservationTx(tx, root, c, now); err != nil {
				return err
			}
		}
		if err := tx.Model(&FlowNetworkLease{}).Where("call_id=? AND released_at IS NULL", c.ID).Update("released_at", now).Error; err != nil {
			return err
		}
		return tx.Model(&FlowAgentCall{}).Where("id=?", c.ID).
			Updates(map[string]any{"process_cleared_at": now, "role_cleanup_after": now, "updated_at": now}).Error
	})
}

func (s *flowDriverPGStore) CleanupCallRole(ctx context.Context, callID string) error {
	return CleanupFlowV2CallRole(ctx, s.db, callID, s.now())
}

func (s *flowDriverPGStore) MarkFlowSettling(ctx context.Context, flowID, executionID string, epoch int64) error {
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		f, _, err := lockFlowExecutionEpochTx(tx, flowID, executionID, epoch)
		if err != nil {
			return err
		}
		if f.Status != FlowStatusRunning && f.Status != FlowStatusSettling && f.Status != FlowStatusStopping {
			return ErrFlowV2StateConflict
		}
		if f.Status == FlowStatusStopping {
			return nil
		}
		return tx.Model(&FlowRun{}).Where("id=? AND status IN ?", f.ID, []string{FlowStatusRunning, FlowStatusSettling}).
			Updates(map[string]any{"status": FlowStatusSettling, "updated_at": s.now()}).Error
	})
}

func (s *flowDriverPGStore) AppendFlowEvent(ctx context.Context, flowID, executionID, callID, kind, text string, payload map[string]any) error {
	if kind != "phase_changed" && kind != "log" {
		return errors.New("invalid driver event kind")
	}
	if len([]byte(text)) > FlowMaxEventSummaryBytes {
		return errors.New("flow event summary is too large")
	}
	if payload == nil {
		payload = map[string]any{}
	}
	body, err := json.Marshal(payload)
	if err != nil || len(body) > FlowMaxEventPayloadBytes {
		return errors.New("invalid flow event payload")
	}
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var f FlowRun
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id=?", flowID).First(&f).Error; err != nil {
			return fmt.Errorf("append_event: load flow %s: %w", flowID, err)
		}
		var e FlowExecution
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id=? AND flow_id=? AND status=?", executionID, flowID, FlowExecutionRunning).First(&e).Error; err != nil {
			return fmt.Errorf("append_event: load running execution %s (flow=%s): %w", executionID, flowID, err)
		}
		if callID != "" {
			var c FlowAgentCall
			if err := tx.Where("id=? AND execution_id=? AND flow_id=?", callID, e.ID, f.ID).First(&c).Error; err != nil {
				return err
			}
		}
		return appendFlowV2EventTx(tx, f, kind, text, string(body), &e.ID, optionalString(callID))
	})
}

func (s *flowDriverPGStore) FinishExecution(ctx context.Context, result FlowDriverExecutionResult) error {
	if result.FlowID == "" || result.DriverEpoch <= 0 {
		return errors.New("incomplete execution result identity")
	}
	var f FlowRun
	if err := s.db.WithContext(ctx).Where("id=?", result.FlowID).First(&f).Error; err != nil {
		return err
	}
	var e FlowExecution
	if err := s.db.WithContext(ctx).Where("id=? AND flow_id=?", result.ExecutionID, f.ID).First(&e).Error; err != nil {
		return err
	}
	projectRoot, err := runengine.WorkspaceDir(s.cfg.WorkspaceRoot, f.TenantID, f.WorkspaceID)
	if err != nil {
		return err
	}
	exec := FlowDriverExecution{WorkspaceRoot: projectRoot, RuntimePath: fmt.Sprintf("runtime/flows/%s/%s", e.FlowID, e.ID), ExecutionRoot: filepath.Join(projectRoot, "runtime", "flows", e.FlowID, e.ID)}
	if result.ResultPath == "" || result.ResultBytes < 1 || result.ResultBytes > FlowMaxResultBytes || !flowV2SHA256Pattern.MatchString(result.ResultSHA256) {
		return ErrFlowV2StateConflict
	}
	resultFile, err := resolveFlowRuntimePath(exec, result.ResultPath)
	if err != nil {
		return err
	}
	raw, err := os.ReadFile(resultFile)
	if err != nil {
		return err
	}
	if int64(len(raw)) != result.ResultBytes || flowV2SHA256Hex(raw) != result.ResultSHA256 {
		return ErrFlowV2StateConflict
	}
	if result.Status == FlowExecutionSucceeded {
		if result.FinalResult == nil || len(*result.FinalResult) == 0 || len(*result.FinalResult) > FlowMaxFinalBytes {
			return ErrFlowV2StateConflict
		}
		if _, err := flowV2DecodeJSONValue([]byte(*result.FinalResult), 0); err != nil {
			return ErrFlowV2StateConflict
		}
		wantPath := filepath.ToSlash(filepath.Join(exec.RuntimePath, "final.json"))
		if result.FinalResultPath != wantPath {
			return ErrFlowV2StateConflict
		}
		normalized, normalizedPath, normalizedBytes, err := normalizeFlowFinalResult(exec, result.FinalResultPath)
		if err != nil || normalized != *result.FinalResult || normalizedPath != wantPath || normalizedBytes != int64(len(*result.FinalResult)) {
			return ErrFlowV2StateConflict
		}
	}
	actualRuntimeBytes, err := flowDriverTreeSize(ctx, exec.ExecutionRoot)
	if err != nil {
		return err
	}
	if result.Status == FlowExecutionSucceeded && actualRuntimeBytes > s.cfg.ExecutionStorageBytes {
		result.Status = FlowExecutionInterrupted
		result.ErrorCode = "storage_limit"
		result.ErrorMessage = "execution runtime directory exceeds storage limit"
		result.FinalResult, result.FinalResultPath = nil, ""
	}
	final := ""
	if result.FinalResult != nil {
		final = *result.FinalResult
	}
	return s.Store.FinishFlowExecutionV2(ctx, FlowV2FinishExecutionRequest{ExecutionID: result.ExecutionID, Epoch: result.DriverEpoch,
		Status: result.Status, ResultPath: result.ResultPath, ResultSHA256: result.ResultSHA256, ResultBytes: result.ResultBytes,
		FinalResult: final, FinalResultPath: result.FinalResultPath, ErrorCode: result.ErrorCode, ErrorMessage: result.ErrorMessage})
}

func (s *flowDriverPGStore) IngestModelReceipt(ctx context.Context, keyID string, receipt FlowModelUsageReceipt, signature string, progress map[string]any) (result string, err error) {
	if err := ValidateFlowModelUsageReceipt(receipt); err != nil {
		return "", err
	}
	if receipt.InputTokens > math.MaxInt64-receipt.OutputTokens {
		return "", errors.New("receipt token total overflows int64")
	}
	payloadHash, err := FlowReceiptPayloadSHA256(receipt)
	if err != nil {
		return "", err
	}
	finished, _ := time.Parse(time.RFC3339Nano, receipt.FinishedAt)
	var progressBody []byte
	if progress != nil {
		progressBody, err = json.Marshal(progress)
		if err != nil || len(progressBody) > 8192 {
			return "", errors.New("invalid receipt progress")
		}
		if _, err := flowV2DecodeJSONValue(progressBody, 0); err != nil {
			return "", err
		}
	}
	err = s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var c FlowAgentCall
		if err := tx.Where("id=? AND tenant_id=?", receipt.CallID, receipt.TenantID).First(&c).Error; err != nil {
			return err
		}
		var f FlowRun
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id=?", c.FlowID).First(&f).Error; err != nil {
			return err
		}
		var e FlowExecution
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id=? AND flow_id=?", c.ExecutionID, c.FlowID).First(&e).Error; err != nil {
			return err
		}
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id=? AND execution_id=? AND flow_id=?", c.ID, e.ID, f.ID).First(&c).Error; err != nil {
			return err
		}
		var key FlowModelUsageKey
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("key_id=? AND tenant_id=? AND driver_instance_id=? AND revoked_at IS NULL AND created_at<=? AND expires_at>=?", keyID, c.TenantID, e.DriverInstanceID, finished, finished).First(&key).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return errors.New("usage key is not valid for this call and receipt")
			}
			return err
		}
		if err := VerifyFlowReceiptSignature(string(key.SecretBytea), receipt, signature); err != nil {
			return err
		}
		res := tx.Exec(`INSERT INTO flow_model_receipts(receipt_id,call_id,tenant_id,key_id,round_no,model,input_tokens,output_tokens,usage_present,payload_sha256,provider_request_id,finished_at)
			VALUES(?,?,?,?,?,?,?,?,?,?,?,?) ON CONFLICT DO NOTHING`, receipt.ReceiptID, c.ID, c.TenantID, keyID, receipt.RoundNo, receipt.Model,
			receipt.InputTokens, receipt.OutputTokens, receipt.UsagePresent, payloadHash, receipt.ProviderRequestID, finished)
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			var old FlowModelReceipt
			if err := tx.Where("receipt_id=?", receipt.ReceiptID).First(&old).Error; err != nil {
				return err
			}
			if old.CallID != c.ID || old.PayloadSHA256 != payloadHash {
				return errors.New("receipt id conflicts with existing bytes")
			}
			result = "duplicate"
			return nil
		}
		if err := tx.Exec(`INSERT INTO tenant_usage_daily(tenant_id,day,tokens) VALUES(?,?,?)
			ON CONFLICT(tenant_id,day) DO UPDATE SET tokens=tenant_usage_daily.tokens+EXCLUDED.tokens`, c.TenantID, finished.Format("2006-01-02"), receipt.InputTokens+receipt.OutputTokens).Error; err != nil {
			return err
		}
		if err := tx.Model(&FlowAgentCall{}).Where("id=?", c.ID).Updates(map[string]any{"model_rounds": gorm.Expr("greatest(model_rounds,?)", receipt.RoundNo),
			"input_tokens": gorm.Expr("input_tokens+?", receipt.InputTokens), "output_tokens": gorm.Expr("output_tokens+?", receipt.OutputTokens), "updated_at": s.now()}).Error; err != nil {
			return err
		}
		if len(progressBody) > 0 && string(progressBody) != "{}" {
			updates, err := flowReceiptProgressUpdates(progressBody)
			if err != nil {
				return err
			}
			if len(updates) > 0 {
				updates["updated_at"] = s.now()
				if err := tx.Model(&FlowAgentCall{}).Where("id=? AND status=?", c.ID, FlowCallRunning).Updates(updates).Error; err != nil {
					return err
				}
			}
		}
		result = "accepted"
		return nil
	})
	return result, err
}

func flowReceiptProgressUpdates(body []byte) (map[string]any, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(body, &fields); err != nil || fields == nil {
		return nil, errors.New("receipt progress must be an object")
	}
	out := map[string]any{}
	for key, raw := range fields {
		switch key {
		case "lastProgress", "activeCommand", "activeCommandOutputPath":
			var value string
			if err := json.Unmarshal(raw, &value); err != nil {
				return nil, errors.New("invalid receipt progress text")
			}
			limit := 4096
			column := "active_command"
			if key == "lastProgress" {
				limit = 2048
				column = "last_progress"
			} else if key == "activeCommandOutputPath" {
				column = "active_command_output_path"
			}
			if len([]byte(value)) > limit {
				return nil, errors.New("receipt progress text is too large")
			}
			out[column] = value
		case "activeCommandCount":
			var value int
			if err := json.Unmarshal(raw, &value); err != nil || value < 0 {
				return nil, errors.New("invalid active command count")
			}
			out["active_command_count"] = value
		case "activeCommandStartedAt":
			var value string
			if err := json.Unmarshal(raw, &value); err != nil {
				return nil, errors.New("invalid active command start time")
			}
			parsed, err := time.Parse(time.RFC3339Nano, value)
			if err != nil {
				return nil, errors.New("invalid active command start time")
			}
			out["active_command_started_at"] = parsed
		case "resource":
			if _, err := flowV2DecodeJSONValue(raw, 0); err != nil {
				return nil, errors.New("invalid resource snapshot")
			}
			out["resource_json"] = string(raw)
		}
	}
	return out, nil
}

func lockFlowExecutionEpochTx(tx *gorm.DB, flowID, executionID string, epoch int64) (FlowRun, FlowExecution, error) {
	var f FlowRun
	if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id=?", flowID).First(&f).Error; err != nil {
		return f, FlowExecution{}, err
	}
	var e FlowExecution
	if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id=? AND flow_id=? AND driver_lease_epoch=? AND status=?", executionID, flowID, epoch, FlowExecutionRunning).First(&e).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return f, e, ErrFlowV2LeaseConflict
		}
		return f, e, err
	}
	return f, e, nil
}

func lockFlowRootTx(tx *gorm.DB, f FlowRun) (FlowRun, error) {
	if f.RecoveryDepth == 0 {
		return f, nil
	}
	var root FlowRun
	if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id=?", f.RecoveryRoot).First(&root).Error; err != nil {
		return root, err
	}
	return root, nil
}

func releaseFlowCallReservationTx(tx *gorm.DB, root FlowRun, c FlowAgentCall, now time.Time) error {
	var reservation FlowReservation
	if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("call_id=?", c.ID).First(&reservation).Error; err != nil {
		return err
	}
	if reservation.ReleasedAt != nil {
		return nil
	}
	var tenant runengine.Tenant
	if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id=?", c.TenantID).First(&tenant).Error; err != nil {
		return err
	}
	var storage runengine.TenantStorage
	if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("tenant_id=?", c.TenantID).First(&storage).Error; err != nil {
		return err
	}
	released, err := flow_tenant_storage_release(tx, c.ID)
	if err != nil || !released {
		return err
	}
	if c.ProcessCounted {
		// chain_process_count 是历史累计值；进程退出不能把它减回去。
		return nil
	}
	res := tx.Model(&FlowRun{}).Where("id=? AND chain_process_reserved>0", root.ID).UpdateColumn("chain_process_reserved", gorm.Expr("chain_process_reserved-1"))
	if res.Error != nil || res.RowsAffected != 1 {
		return errors.New("flow process reservation accounting underflow")
	}
	return nil
}

func flowDriverCallFromRow(c FlowAgentCall, exec FlowDriverExecution, socket string) FlowDriverCall {
	var snapshot struct {
		ModelRef string `json:"modelRef"`
	}
	_ = json.Unmarshal([]byte(c.AgentSnapshotJSON), &snapshot)
	callRoot := filepath.Join(exec.ExecutionRoot, "calls", c.ID)
	out := FlowDriverCall{ID: c.ID, ExecutionID: c.ExecutionID, FlowID: c.FlowID, TenantID: c.TenantID, Seq: int(c.CallSeq),
		AgentName: c.AgentName, Prompt: c.Prompt, Status: c.Status, ErrorCode: c.ErrorCode, ErrorMessage: c.ErrorMessage,
		ResultPath: c.ResultPath, ResultSHA256: c.ResultSHA256, ResultBytes: c.ResultBytes, ModelRef: snapshot.ModelRef,
		CallRoot: callRoot, ProxySocket: filepath.Join(callRoot, socket)}
	if c.OutputSchemaJSON != nil {
		out.OutputSchema = json.RawMessage(*c.OutputSchemaJSON)
	}
	return out
}

func freezeFlowDriverAgent(ctx context.Context, tx *gorm.DB, tenantID, userID, name string) (string, string, error) {
	var defaults []runengine.AgentDefault
	if err := tx.WithContext(ctx).Where("kind IN ('agent','both') AND name=?", name).Find(&defaults).Error; err != nil {
		return "", "", err
	}
	var rows []runengine.TenantAgent
	if err := tx.WithContext(ctx).Where("tenant_id=? AND name=? AND kind IN ('agent','both') AND (visibility='tenant' OR created_by=?)", tenantID, name, userID).Find(&rows).Error; err != nil {
		return "", "", err
	}
	var row runengine.EffectiveAgent
	ok := len(rows) > 0
	if ok {
		row = runengine.EffectiveFromTenant(rows[0])
	}
	if !ok && len(defaults) > 0 {
		d := defaults[0]
		row = runengine.EffectiveAgent{ID: d.ID, DefaultID: d.ID, Source: "default", Name: d.Name, Description: d.Description,
			Spec: d.Spec, ModelRef: d.ModelRef, ToolPolicy: d.ToolPolicy, SkillPolicy: d.SkillPolicy, Visibility: "tenant", Kind: d.Kind}
	}
	if !ok && len(defaults) == 0 || row.Name != name || row.Kind != "agent" && row.Kind != "both" {
		return "", "", runengine.ErrAgentNotFound
	}
	snapshot := struct {
		V           int       `json:"v"`
		ID          string    `json:"id"`
		Source      string    `json:"source"`
		Name        string    `json:"name"`
		Description string    `json:"description"`
		Spec        runengine.AgentSpec `json:"spec"`
		ModelRef    string    `json:"modelRef"`
		ToolPolicy  string    `json:"toolPolicy"`
		SkillPolicy string    `json:"skillPolicy"`
	}{V: 1, ID: row.ID, Source: row.Source, Name: row.Name, Description: row.Description, Spec: runengine.SpecFromEffective(row),
		ModelRef: row.ModelRef, ToolPolicy: row.ToolPolicy, SkillPolicy: row.SkillPolicy}
	// EffectiveAgent 没有 gorm tag；显式构造保证冻结字节只含业务字段。
	raw, err := json.Marshal(snapshot)
	return string(raw), row.ModelRef, err
}

func newFlowRolePassword() (string, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(raw), nil
}

func flowChildRoleDSN(template, role, password string) (string, error) {
	u, err := url.Parse(template)
	if err != nil || u.Scheme != "postgres" && u.Scheme != "postgresql" || u.Host == "" {
		return "", errors.New("flow child PostgreSQL DSN must be a postgres URL")
	}
	u.User = url.UserPassword(role, password)
	return u.String(), nil
}

func flowDriverWorkspaceAllocatedSize(ctx context.Context, workspaceRoot, tenantID string) (int64, error) {
	return flowDriverTreeSize(ctx, runengine.TenantStorageRoot(workspaceRoot, tenantID))
}

func flowDriverTreeSize(ctx context.Context, root string) (int64, error) {
	var total int64
	err := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return nil
			}
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if entry.Type().IsRegular() {
			info, err := entry.Info()
			if err != nil {
				return err
			}
			if info.Size() < 0 || total > math.MaxInt64-info.Size() {
				return errors.New("workspace size overflow")
			}
			total += info.Size()
		}
		return nil
	})
	return total, err
}

func flowDriverOwnerAlive(ctx context.Context, instance FlowDriverInstance) bool {
	if instance.OwnerPID <= 0 || instance.OwnerProcessStart == "" || instance.State != "active" {
		return false
	}
	if err := syscall.Kill(int(instance.OwnerPID), 0); err != nil && !errors.Is(err, syscall.EPERM) {
		return false
	}
	var actual string
	if runtime.GOOS == "linux" {
		raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", instance.OwnerPID))
		if err != nil {
			return false
		}
		// comm 可能含空格和右括号，starttime 是最后一个 ')' 后的第 20 个字段。
		idx := strings.LastIndexByte(string(raw), ')')
		if idx < 0 {
			return false
		}
		fields := strings.Fields(string(raw[idx+1:]))
		if len(fields) < 20 {
			return false
		}
		actual = fields[19]
	} else {
		out, err := exec.CommandContext(ctx, "ps", "-p", strconv.Itoa(int(instance.OwnerPID)), "-o", "lstart=").Output()
		if err != nil {
			return false
		}
		actual = strings.Join(strings.Fields(string(out)), " ")
	}
	return actual == instance.OwnerProcessStart
}

func flowV2SHA256Hex(raw []byte) string {
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}
