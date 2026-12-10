package flow

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5/pgconn"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"yk-tako-eino/internal/runengine"
)

func seedFlowStoreRun(t *testing.T, s *Store, ws runengine.Workspace, sid runengine.SessionID, rid runengine.RunID, status string) FlowRun {
	t.Helper()
	now := flowV2Now()
	f := FlowRun{
		ID: newFlowV2ID("fl_"), TenantID: ws.TenantID, UserID: ws.UserID, WorkspaceID: ws.ID,
		SourceSessionID: sid, SourceRunID: rid, CreateIdempotencyKey: newFlowV2ID("create_"),
		Goal: "flow store lock regression", Status: status, Script: "result = {}", ArgsJSON: "{}", AllowAgents: "[]",
		RecoveryRoot: newFlowV2ID("unused_"), CreatedAt: now, UpdatedAt: now,
	}
	f.RecoveryRoot = f.ID
	if err := s.db.Create(&f).Error; err != nil {
		t.Fatal(err)
	}
	return f
}

func seedFlowStoreExecution(t *testing.T, s *Store, f FlowRun) (FlowExecution, FlowAgentCall) {
	t.Helper()
	now := flowV2Now()
	leaseUntil := now.Add(time.Minute)
	e := FlowExecution{
		ID: newFlowV2ID("fex_"), FlowID: f.ID, AttemptNo: 1, Status: FlowExecutionRunning,
		Script: f.Script, ArgsJSON: f.ArgsJSON, ScriptSHA256: flowV2SHA256Hex([]byte(f.Script)),
		BinaryBuildID: "build_test", DriverInstanceID: newFlowV2ID("fdi_"), DriverLeaseEpoch: 1,
		DriverLeaseUntil: &leaseUntil, LastHeartbeatAt: &now, RootPIDsJSON: "[]", StartedAt: &now, CreatedAt: now, UpdatedAt: now,
	}
	if err := s.db.Table("flow_executions").Create(map[string]any{
		"id": e.ID, "flow_id": e.FlowID, "attempt_no": e.AttemptNo, "status": e.Status,
		"script": e.Script, "args_json": e.ArgsJSON, "script_sha256": e.ScriptSHA256,
		"binary_build_id": e.BinaryBuildID, "driver_instance_id": e.DriverInstanceID,
		"driver_lease_epoch": e.DriverLeaseEpoch, "driver_lease_until": e.DriverLeaseUntil,
		"last_heartbeat_at": e.LastHeartbeatAt, "root_pids_json": e.RootPIDsJSON,
		"started_at": e.StartedAt, "created_at": e.CreatedAt, "updated_at": e.UpdatedAt,
	}).Error; err != nil {
		t.Fatal(err)
	}
	reservationID := newFlowV2ID("fr_")
	c := FlowAgentCall{
		ID: newFlowV2ID("fc_"), ExecutionID: e.ID, FlowID: f.ID, TenantID: f.TenantID, CallSeq: 1,
		AgentName: "coder", Prompt: "test", Status: FlowCallQueued, AgentSnapshotJSON: "{}",
		StorageReservationID: &reservationID, CreatedAt: now, UpdatedAt: now,
	}
	if err := s.db.Table("flow_agent_calls").Create(map[string]any{
		"id": c.ID, "execution_id": c.ExecutionID, "flow_id": c.FlowID, "tenant_id": c.TenantID,
		"call_seq": c.CallSeq, "agent_name": c.AgentName, "prompt": c.Prompt, "status": c.Status,
		"agent_snapshot_json": c.AgentSnapshotJSON, "storage_reservation_id": c.StorageReservationID,
		"created_at": c.CreatedAt, "updated_at": c.UpdatedAt,
	}).Error; err != nil {
		t.Fatal(err)
	}
	return e, c
}

func waitForFlowStoreLock(t *testing.T, s *Store, relation string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		var waiting int64
		if err := s.db.Raw(`SELECT count(*) FROM pg_stat_activity
		 WHERE datname=current_database() AND pid<>pg_backend_pid()
		   AND wait_event_type='Lock' AND query LIKE ?`, "%"+relation+"%").Scan(&waiting).Error; err != nil {
			t.Fatal(err)
		}
		if waiting > 0 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("transaction did not reach a lock wait on %s", relation)
}

func requirePGNowaitLock(t *testing.T, err error) {
	t.Helper()
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "55P03" {
		t.Fatalf("NOWAIT lock error = %v, want PostgreSQL 55P03", err)
	}
}

func TestFlowV2StoreWritesLockFlowBeforeExecution(t *testing.T) {
	s := newTestStore(t, testLease, testTTL)
	ws, sid, rid := crosscutWorkspace(t, s, "store-lock-order")
	tests := []struct {
		name string
		run  func(context.Context, string, string) error
	}{
		{"update execution", func(ctx context.Context, executionID, _ string) error {
			_, err := s.UpdateFlowExecutionV2(ctx, executionID, 1, FlowExecutionPatch{})
			return err
		}},
		{"heartbeat execution", func(ctx context.Context, executionID, _ string) error {
			_, err := s.HeartbeatFlowExecutionV2(ctx, executionID, 1, flowV2Now().Add(time.Minute), nil)
			return err
		}},
		{"mark settling", func(ctx context.Context, executionID, _ string) error {
			return s.MarkFlowSettlingV2(ctx, executionID, 1)
		}},
		{"finish execution", func(ctx context.Context, executionID, _ string) error {
			return s.FinishFlowExecutionV2(ctx, FlowV2FinishExecutionRequest{ExecutionID: executionID, Epoch: 1, Status: FlowExecutionFailed})
		}},
		{"create call group", func(ctx context.Context, executionID, _ string) error {
			_, err := s.CreateFlowCallGroupV2(ctx, FlowV2CallGroupRequest{ExecutionID: executionID, Epoch: 1,
				Specs:      []FlowV2CallSpec{{ID: newFlowV2ID("fc_"), AgentName: "coder", Prompt: "test", AgentSnapshotJSON: "{}"}},
				ActualUsed: func() int64 { return 0 }})
			return err
		}},
		{"start call", func(ctx context.Context, executionID, callID string) error {
			_, err := s.StartFlowCallV2(ctx, executionID, 1, callID)
			return err
		}},
		{"confirm call started", func(ctx context.Context, executionID, callID string) error {
			return s.ConfirmFlowCallStartedV2(ctx, executionID, 1, callID, FlowV2CallProcess{PID: 101, PGID: 101, ProcessStart: "start"})
		}},
		{"fail call start", func(ctx context.Context, executionID, callID string) error {
			return s.FailFlowCallStartV2(ctx, executionID, 1, callID, "start_failed", "start failed")
		}},
		{"cancel queued calls", func(ctx context.Context, executionID, _ string) error {
			return s.CancelQueuedFlowCallsV2(ctx, executionID, 1)
		}},
		{"compensate call", func(ctx context.Context, executionID, callID string) error {
			return s.CompensateFlowCallV2(ctx, executionID, callID, FlowCallInterrupted, "cleared")
		}},
		{"converge flow", func(ctx context.Context, executionID, _ string) error {
			_, err := s.ConvergeFlowV2(ctx, FlowV2SupervisorRequest{ExecutionID: executionID, ProcessGroupsEmpty: true, AttestedBy: "test"})
			return err
		}},
		{"record driver death", func(ctx context.Context, executionID, _ string) error {
			return s.RecordFlowDriverDeathV2(ctx, executionID, "test")
		}},
		{"attest clearance", func(ctx context.Context, executionID, _ string) error {
			return s.AttestFlowExecutionClearanceV2(ctx, executionID, "test", "cleared")
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := seedFlowStoreRun(t, s, ws, sid, rid, FlowStatusRunning)
			f.ChainProcessReserved = 1
			if err := s.db.Model(&FlowRun{}).Where("id=?", f.ID).UpdateColumn("chain_process_reserved", 1).Error; err != nil {
				t.Fatal(err)
			}
			e, c := seedFlowStoreExecution(t, s, f)
			reservation := FlowReservation{ID: flowV2String(c.StorageReservationID), CallID: c.ID, TenantID: f.TenantID,
				ExecutionID: e.ID, ReservedBytes: FlowDefaultCallStorageBytes, CreatedAt: flowV2Now()}
			if err := s.db.Create(&reservation).Error; err != nil {
				t.Fatal(err)
			}
			if err := s.db.Model(&FlowExecution{}).Where("id=?", e.ID).UpdateColumn("storage_reserved_bytes", reservation.ReservedBytes).Error; err != nil {
				t.Fatal(err)
			}
			if err := s.db.Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "tenant_id"}}, DoNothing: true}).
				Create(&runengine.TenantStorage{TenantID: f.TenantID, Reserved: reservation.ReservedBytes}).Error; err != nil {
				t.Fatal(err)
			}

			blocker := s.db.Begin()
			defer blocker.Rollback()
			if err := blocker.Exec(`SELECT id FROM flow_executions WHERE id=? FOR UPDATE`, e.ID).Error; err != nil {
				blocker.Rollback()
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			done := make(chan error, 1)
			go func() { done <- tt.run(ctx, e.ID, c.ID) }()
			waitForFlowStoreLock(t, s, "flow_executions")

			// 正确顺序下，写事务已持 Flow 锁并等待 execution；反序实现会在这里成功。
			err := s.db.Exec(`SELECT id FROM flow_runs WHERE id=? FOR UPDATE NOWAIT`, f.ID).Error
			requirePGNowaitLock(t, err)
			if err := blocker.Rollback().Error; err != nil {
				t.Fatal(err)
			}
			select {
			case <-done:
			case <-ctx.Done():
				t.Fatal("write transaction remained blocked after execution lock was released")
			}
		})
	}
}

func TestStoppingFlowAcceptsDriverSettlingAndFinish(t *testing.T) {
	s := newTestStore(t, testLease, testTTL)
	ws, sid, rid := crosscutWorkspace(t, s, "stopping-driver-finish")
	f := seedFlowStoreRun(t, s, ws, sid, rid, FlowStatusStopping)
	if err := s.db.Model(&FlowRun{}).Where("id=?", f.ID).Updates(map[string]any{"stop_intent": FlowStopRecover}).Error; err != nil {
		t.Fatal(err)
	}
	e, c := seedFlowStoreExecution(t, s, f)
	if err := s.db.Where("id=?", c.ID).Delete(&FlowAgentCall{}).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.MarkFlowSettlingV2(context.Background(), e.ID, 1); err != nil {
		t.Fatalf("MarkFlowSettlingV2 after user stop: %v", err)
	}
	runtimeStore := &flowDriverPGStore{Store: s}
	if err := runtimeStore.MarkFlowSettling(context.Background(), f.ID, e.ID, 1); err != nil {
		t.Fatalf("Driver MarkFlowSettling after user stop: %v", err)
	}
	if err := s.FinishFlowExecutionV2(context.Background(), FlowV2FinishExecutionRequest{ExecutionID: e.ID, Epoch: 1, Status: FlowExecutionSucceeded}); !errors.Is(err, ErrFlowV2StateConflict) {
		t.Fatalf("successful finish while stopping err = %v, want state conflict", err)
	}
	if err := s.FinishFlowExecutionV2(context.Background(), FlowV2FinishExecutionRequest{ExecutionID: e.ID, Epoch: 1, Status: FlowExecutionStopped}); err != nil {
		t.Fatalf("FinishFlowExecutionV2 after user stop: %v", err)
	}
	var got FlowExecution
	if err := s.db.Where("id=?", e.ID).Take(&got).Error; err != nil {
		t.Fatal(err)
	}
	if got.Status != FlowExecutionStopped || got.FinishedAt == nil {
		t.Fatalf("stopped execution = %#v", got)
	}
	var flow FlowRun
	if err := s.db.Where("id=?", f.ID).Take(&flow).Error; err != nil {
		t.Fatal(err)
	}
	if flow.Status != FlowStatusStopping || flow.StopIntent != FlowStopRecover {
		t.Fatalf("Driver finish changed Flow convergence ownership: %#v", flow)
	}
	if err := s.FinishFlowExecutionV2(context.Background(), FlowV2FinishExecutionRequest{ExecutionID: e.ID, Epoch: 1, Status: FlowExecutionSucceeded}); !errors.Is(err, ErrFlowV2LeaseConflict) {
		t.Fatalf("second finish err = %v, want lease conflict", err)
	}
}

func TestClaimQueuedFlowV2LocksWorkspaceBeforeFlow(t *testing.T) {
	s := newTestStore(t, testLease, testTTL)
	ws, sid, rid := crosscutWorkspace(t, s, "claim-lock-order")
	f := seedFlowStoreRun(t, s, ws, sid, rid, FlowStatusQueued)
	req := FlowV2ClaimRequest{BinaryBuildID: "build_test", DriverInstanceID: newFlowV2ID("fdi_"),
		HostID: "host", BootID: "boot", DriverPID: 101, OwnerPID: 102, DriverProcessStart: "driver-start", OwnerProcessStart: "owner-start"}

	var trace []string
	record := func(tx *gorm.DB) { trace = append(trace, tx.Statement.SQL.String()) }
	const callbackName = "test:flow_store_claim_trace"
	if err := s.db.Callback().Query().After("gorm:query").Register(callbackName, record); err != nil {
		t.Fatal(err)
	}
	defer s.db.Callback().Query().Remove(callbackName)
	if err := s.db.Callback().Raw().After("gorm:raw").Register(callbackName, record); err != nil {
		t.Fatal(err)
	}
	defer s.db.Callback().Raw().Remove(callbackName)
	if err := s.db.Callback().Row().After("gorm:row").Register(callbackName, record); err != nil {
		t.Fatal(err)
	}
	defer s.db.Callback().Row().Remove(callbackName)

	blocker := s.db.Begin()
	defer blocker.Rollback()
	if err := blocker.Exec(`SELECT id FROM flow_runs WHERE id=? FOR UPDATE`, f.ID).Error; err != nil {
		blocker.Rollback()
		t.Fatal(err)
	}
	claim, err := s.ClaimQueuedFlowV2(context.Background(), req)
	if err != nil || claim != nil {
		blocker.Rollback()
		t.Fatalf("Claim with locked candidate = %#v, err %v; want nil, nil", claim, err)
	}
	if err := blocker.Rollback().Error; err != nil {
		t.Fatal(err)
	}
	indexOf := func(fragments ...string) int {
		for i, sql := range trace {
			matched := true
			for _, fragment := range fragments {
				matched = matched && strings.Contains(sql, fragment)
			}
			if matched {
				return i
			}
		}
		return -1
	}
	workspaceLock := indexOf("workspaces", "FOR UPDATE NOWAIT")
	publicationLock := indexOf("pg_try_advisory_xact_lock", "workspace-pub:")
	flowLock := indexOf(`FROM "flow_runs"`, "FOR UPDATE SKIP LOCKED")
	if workspaceLock < 0 || publicationLock < 0 || flowLock < 0 || !(workspaceLock < publicationLock && publicationLock < flowLock) {
		t.Fatalf("Claim SQL lock order = workspace %d, publication %d, flow %d; trace:\n%s", workspaceLock, publicationLock, flowLock, strings.Join(trace, "\n"))
	}

	claim, err = s.ClaimQueuedFlowV2(context.Background(), req)
	if err != nil || claim == nil {
		t.Fatalf("Claim after releasing candidate = %#v, err %v", claim, err)
	}
	if claim.Flow.ID != f.ID || claim.Execution.FlowID != f.ID {
		t.Fatalf("Claim returned the wrong flow: %#v", claim)
	}
}

func TestClaimQueuedFlowV2UsesTenantAdvisoryContract(t *testing.T) {
	s := newTestStore(t, testLease, testTTL)
	ws, sid, rid := crosscutWorkspace(t, s, "claim-tenant-lock")
	f := seedFlowStoreRun(t, s, ws, sid, rid, FlowStatusQueued)
	blocker := s.db.Begin()
	defer blocker.Rollback()
	if err := blocker.Exec(`SELECT pg_advisory_xact_lock(hashtextextended(?,0))`, "flow-tenant:"+f.TenantID).Error; err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	type result struct {
		claim *FlowV2Claim
		err   error
	}
	done := make(chan result, 1)
	go func() {
		claim, err := s.ClaimQueuedFlowV2(ctx, FlowV2ClaimRequest{
			BinaryBuildID: "build_test", DriverInstanceID: newFlowV2ID("fdi_"),
			HostID: "host", BootID: "boot", DriverPID: 101, OwnerPID: 102,
			DriverProcessStart: "driver-start", OwnerProcessStart: "owner-start",
		})
		done <- result{claim: claim, err: err}
	}()
	select {
	case got := <-done:
		t.Fatalf("Claim returned while contract tenant lock was held: claim=%#v err=%v", got.claim, got.err)
	case <-time.After(200 * time.Millisecond):
	}
	var executions int64
	if err := s.db.Model(&FlowExecution{}).Where("flow_id=?", f.ID).Count(&executions).Error; err != nil {
		t.Fatal(err)
	}
	if executions != 0 {
		t.Fatalf("blocked Claim created %d executions", executions)
	}
	if err := blocker.Rollback().Error; err != nil {
		t.Fatal(err)
	}
	got := <-done
	if got.err != nil || got.claim == nil || got.claim.Flow.ID != f.ID {
		t.Fatalf("Claim after tenant lock release: claim=%#v err=%v", got.claim, got.err)
	}
}

func TestClaimQueuedFlowV2RechecksCandidateAndPublicationLock(t *testing.T) {
	s := newTestStore(t, testLease, testTTL)
	ws, sid, rid := crosscutWorkspace(t, s, "claim-recheck")
	req := FlowV2ClaimRequest{BinaryBuildID: "build_test", DriverInstanceID: newFlowV2ID("fdi_"),
		HostID: "host", BootID: "boot", DriverPID: 101, OwnerPID: 102, DriverProcessStart: "driver-start", OwnerProcessStart: "owner-start"}
	claim := func(t *testing.T) *FlowV2Claim {
		t.Helper()
		got, err := s.ClaimQueuedFlowV2(context.Background(), req)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	assertNotClaimed := func(t *testing.T, f FlowRun) {
		t.Helper()
		var executions int64
		if err := s.db.Model(&FlowExecution{}).Where("flow_id=?", f.ID).Count(&executions).Error; err != nil {
			t.Fatal(err)
		}
		if executions != 0 {
			t.Fatalf("ineligible candidate %s gained %d executions", f.ID, executions)
		}
		// 每个子用例只保留一个候选，避免后续 Claim 领走上一个用例遗留的 queued Flow。
		if err := s.db.Model(&FlowRun{}).Where("id=?", f.ID).UpdateColumn("deleted_at", flowV2Now()).Error; err != nil {
			t.Fatal(err)
		}
	}

	t.Run("shared publication advisory lock", func(t *testing.T) {
		f := seedFlowStoreRun(t, s, ws, sid, rid, FlowStatusQueued)
		tx := s.db.Begin()
		if err := tx.Exec(`SELECT pg_advisory_xact_lock(hashtextextended('workspace-pub:' || ?, 0))`, ws.ID).Error; err != nil {
			tx.Rollback()
			t.Fatal(err)
		}
		if got := claim(t); got != nil {
			tx.Rollback()
			t.Fatalf("Claim ignored shared publication advisory lock: %#v", got)
		}
		if err := tx.Rollback().Error; err != nil {
			t.Fatal(err)
		}
		assertNotClaimed(t, f)
	})

	t.Run("workspace publication mark", func(t *testing.T) {
		f := seedFlowStoreRun(t, s, ws, sid, rid, FlowStatusQueued)
		if err := s.db.Model(&runengine.Workspace{}).Where("id=?", ws.ID).UpdateColumn("publication_orchestration_id", "flow:other").Error; err != nil {
			t.Fatal(err)
		}
		defer s.db.Model(&runengine.Workspace{}).Where("id=?", ws.ID).UpdateColumn("publication_orchestration_id", "")
		if got := claim(t); got != nil {
			t.Fatalf("Claim ignored workspace publication mark: %#v", got)
		}
		assertNotClaimed(t, f)
	})

	for _, tc := range []struct {
		name   string
		mutate func(*gorm.DB, string) error
	}{
		{"deleted", func(db *gorm.DB, id string) error {
			return db.Model(&FlowRun{}).Where("id=?", id).UpdateColumn("deleted_at", flowV2Now()).Error
		}},
		{"no longer queued", func(db *gorm.DB, id string) error {
			return db.Model(&FlowRun{}).Where("id=?", id).UpdateColumn("status", FlowStatusRunning).Error
		}},
		{"publication pending", func(db *gorm.DB, id string) error {
			return db.Model(&FlowRun{}).Where("id=?", id).UpdateColumn("result_publish_status", FlowPublishPending).Error
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := seedFlowStoreRun(t, s, ws, sid, rid, FlowStatusQueued)
			if err := tc.mutate(s.db, f.ID); err != nil {
				t.Fatal(err)
			}
			if got := claim(t); got != nil {
				t.Fatalf("Claim accepted changed candidate: %#v", got)
			}
			assertNotClaimed(t, f)
		})
	}
}

func TestFlowV2StopAcceptanceAndConvergence(t *testing.T) {
	s := newTestStore(t, testLease, testTTL)
	ws, sid, rid := crosscutWorkspace(t, s, "stop-acceptance")
	p := runengine.Principal{TenantID: ws.TenantID, UserID: ws.UserID}

	t.Run("queued stop is terminal and clears intent", func(t *testing.T) {
		f := seedFlowStoreRun(t, s, ws, sid, rid, FlowStatusQueued)
		out, err := s.StopFlowV2(context.Background(), p, f.ID)
		if err != nil {
			t.Fatal(err)
		}
		if out.Status != FlowStatusStopped || !out.AcceptedNow {
			t.Fatalf("first queued stop = %#v", out)
		}
		var got FlowRun
		if err := s.db.Where("id=?", f.ID).Take(&got).Error; err != nil {
			t.Fatal(err)
		}
		if got.StopIntent != "" || got.FinishedAt == nil {
			t.Fatalf("queued terminal row retained stop state: %#v", got)
		}
		again, err := s.StopFlowV2(context.Background(), p, f.ID)
		if err != nil || again.AcceptedNow || again.Status != FlowStatusStopped {
			t.Fatalf("repeat queued stop = %#v, err %v", again, err)
		}
	})

	t.Run("running stop is accepted once and converges to waiting", func(t *testing.T) {
		s.core.SetFlowStopGrace(10 * time.Second)
		f := seedFlowStoreRun(t, s, ws, sid, rid, FlowStatusRunning)
		e, c := seedFlowStoreExecution(t, s, f)
		before := flowV2Now()
		out, err := s.StopFlowV2(context.Background(), p, f.ID)
		if err != nil {
			t.Fatal(err)
		}
		if out.Status != FlowStatusStopping || !out.AcceptedNow {
			t.Fatalf("first running stop = %#v", out)
		}
		var call FlowAgentCall
		if err := s.db.Where("id=?", c.ID).Take(&call).Error; err != nil {
			t.Fatal(err)
		}
		if call.CancelRequestedAt == nil || call.KillAfter == nil || call.KillAfter.Sub(*call.CancelRequestedAt) != 10*time.Second {
			t.Fatalf("stop grace was not applied: %#v", call)
		}
		again, err := s.StopFlowV2(context.Background(), p, f.ID)
		if err != nil || again.AcceptedNow || again.Status != FlowStatusStopping {
			t.Fatalf("repeat running stop = %#v, err %v", again, err)
		}
		if err := s.db.Model(&FlowExecution{}).Where("id=?", e.ID).Updates(map[string]any{
			"status": FlowExecutionInterrupted, "finished_at": before,
		}).Error; err != nil {
			t.Fatal(err)
		}
		converged, err := s.ConvergeFlowV2(context.Background(), FlowV2SupervisorRequest{
			ExecutionID: e.ID, ProcessGroupsEmpty: true, AttestedBy: "test",
		})
		if err != nil {
			t.Fatal(err)
		}
		if converged.Status != FlowStatusWaitingUser || converged.StopIntent != "" {
			t.Fatalf("stop convergence = %#v", converged)
		}
	})
}

func TestFlowV2AbandonReconcilesFromPersistedClearance(t *testing.T) {
	s := newTestStore(t, testLease, testTTL)
	ws, sid, rid := crosscutWorkspace(t, s, "abandon-reconcile")
	p := runengine.Principal{TenantID: ws.TenantID, UserID: ws.UserID}
	f := seedFlowStoreRun(t, s, ws, sid, rid, FlowStatusWaitingUser)
	e, _ := seedFlowStoreExecution(t, s, f)
	attested := flowV2Now()
	if err := s.db.Model(&FlowExecution{}).Where("id=?", e.ID).Updates(map[string]any{
		"status": FlowExecutionFailed, "finished_at": attested,
		"host_clearance_attested_at": attested, "host_clearance_attested_by": "prior-supervisor",
		"host_clearance_reason": "process_groups_empty",
	}).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.db.Model(&FlowRun{}).Where("id=?", f.ID).UpdateColumn("last_execution_id", e.ID).Error; err != nil {
		t.Fatal(err)
	}
	out, err := s.AbandonFlowV2(context.Background(), p, f.ID)
	if err != nil || out.Status != FlowStatusStopping {
		t.Fatalf("abandon = %#v, err %v", out, err)
	}
	count, err := s.ReconcileStoppingFlowsV2(context.Background(), 100)
	if err != nil || count < 1 {
		t.Fatalf("stopping reconciliation count=%d err=%v", count, err)
	}
	var got FlowRun
	if err := s.db.Where("id=?", f.ID).Take(&got).Error; err != nil {
		t.Fatal(err)
	}
	if got.Status != FlowStatusStopped || got.StopIntent != "" {
		t.Fatalf("abandoned flow did not converge cleanly: %#v", got)
	}
}

func TestFlowV2ConvergenceSnapshotsGoalInNotifications(t *testing.T) {
	s := newTestStore(t, testLease, testTTL)
	for _, tc := range []struct {
		name            string
		executionStatus string
		flowStatus      string
		kind            string
		goal            string
		wantTitle       string
	}{
		{name: "waiting", executionStatus: FlowExecutionFailed, flowStatus: FlowStatusWaitingUser, kind: FlowNotificationWaiting,
			goal: "notification goal waiting", wantTitle: "notification goal waiting"},
		{name: "succeeded", executionStatus: FlowExecutionSucceeded, flowStatus: FlowStatusSucceeded, kind: FlowNotificationSucceeded,
			goal: "notification goal succeeded", wantTitle: "notification goal succeeded"},
		// 201 个汉字 = 603 字节 < goal 上限 8192，但超过 title 512；截断后状态仍须收敛。
		{name: "waiting-long-goal", executionStatus: FlowExecutionFailed, flowStatus: FlowStatusWaitingUser, kind: FlowNotificationWaiting,
			goal: strings.Repeat("测", 201), wantTitle: flowNotificationTitle(strings.Repeat("测", 201))},
		{name: "succeeded-long-goal", executionStatus: FlowExecutionSucceeded, flowStatus: FlowStatusSucceeded, kind: FlowNotificationSucceeded,
			goal: strings.Repeat("测", 201), wantTitle: flowNotificationTitle(strings.Repeat("测", 201))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ws, sid, rid := crosscutWorkspace(t, s, "notification-title-"+tc.name)
			f := seedFlowStoreRun(t, s, ws, sid, rid, FlowStatusRunning)
			if err := s.db.Model(&FlowRun{}).Where("id = ?", f.ID).Update("goal", tc.goal).Error; err != nil {
				t.Fatal(err)
			}
			e, _ := seedFlowStoreExecution(t, s, f)
			now := flowV2Now()
			if err := s.db.Model(&FlowExecution{}).Where("id = ?", e.ID).Updates(map[string]any{
				"status": tc.executionStatus, "finished_at": now, "result_path": "result.md",
			}).Error; err != nil {
				t.Fatal(err)
			}
			if tc.executionStatus == FlowExecutionSucceeded {
				final := `{"report_md":"done"}`
				if err := s.db.Model(&FlowRun{}).Where("id = ?", f.ID).Update("final_result", final).Error; err != nil {
					t.Fatal(err)
				}
			}
			out, err := s.ConvergeFlowV2(context.Background(), FlowV2SupervisorRequest{
				ExecutionID: e.ID, ProcessGroupsEmpty: true, AttestedBy: "test",
			})
			if err != nil || out.Status != tc.flowStatus {
				t.Fatalf("convergence = %#v, err %v", out, err)
			}
			var notice FlowNotification
			if err := s.db.Where("flow_id = ? AND kind = ?", f.ID, tc.kind).Take(&notice).Error; err != nil {
				t.Fatal(err)
			}
			if notice.Title != tc.wantTitle {
				t.Fatalf("notification title = %q (%d bytes), want %q (%d bytes)",
					notice.Title, len(notice.Title), tc.wantTitle, len(tc.wantTitle))
			}
			if len(notice.Title) == 0 || len(notice.Title) > flowNotificationTitleMaxBytes {
				t.Fatalf("notification title length %d outside 1..%d", len(notice.Title), flowNotificationTitleMaxBytes)
			}
			var stored FlowRun
			if err := s.db.Where("id = ?", f.ID).Take(&stored).Error; err != nil {
				t.Fatal(err)
			}
			if stored.Goal != tc.goal {
				t.Fatalf("flow_runs.goal was mutated: got %d bytes want %d", len(stored.Goal), len(tc.goal))
			}
		})
	}
}

func TestFlowV2ConvergenceNotificationFailureRollsBackFlowState(t *testing.T) {
	s := newTestStore(t, testLease, testTTL)
	for _, tc := range []struct {
		name            string
		executionStatus string
		flowStatus      string
		kind            string
	}{
		{name: "waiting", executionStatus: FlowExecutionFailed, flowStatus: FlowStatusWaitingUser, kind: FlowNotificationWaiting},
		{name: "succeeded", executionStatus: FlowExecutionSucceeded, flowStatus: FlowStatusSucceeded, kind: FlowNotificationSucceeded},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ws, sid, rid := crosscutWorkspace(t, s, "notification-rollback-"+tc.name)
			f := seedFlowStoreRun(t, s, ws, sid, rid, FlowStatusRunning)
			goal := "rollback-" + f.ID
			if err := s.db.Model(&FlowRun{}).Where("id = ?", f.ID).Update("goal", goal).Error; err != nil {
				t.Fatal(err)
			}
			e, _ := seedFlowStoreExecution(t, s, f)
			now := flowV2Now()
			if err := s.db.Model(&FlowExecution{}).Where("id = ?", e.ID).Updates(map[string]any{
				"status": tc.executionStatus, "finished_at": now, "result_path": "result.md",
			}).Error; err != nil {
				t.Fatal(err)
			}
			if tc.executionStatus == FlowExecutionSucceeded {
				if err := s.db.Model(&FlowRun{}).Where("id = ?", f.ID).Update("final_result", `{"report_md":"done"}`).Error; err != nil {
					t.Fatal(err)
				}
			}
			if err := s.db.Exec(`CREATE OR REPLACE FUNCTION flow_test_reject_notification() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
  IF NEW.title = '` + goal + `' THEN RAISE EXCEPTION 'forced notification failure'; END IF;
  RETURN NEW;
END $$`).Error; err != nil {
				t.Fatal(err)
			}
			defer s.db.Exec(`DROP FUNCTION IF EXISTS flow_test_reject_notification()`)
			if err := s.db.Exec(`CREATE TRIGGER flow_test_reject_notification BEFORE INSERT ON flow_notifications
FOR EACH ROW EXECUTE FUNCTION flow_test_reject_notification()`).Error; err != nil {
				t.Fatal(err)
			}

			_, err := s.ConvergeFlowV2(context.Background(), FlowV2SupervisorRequest{
				ExecutionID: e.ID, ProcessGroupsEmpty: true, AttestedBy: "test",
			})
			if err == nil || !strings.Contains(err.Error(), "forced notification failure") {
				t.Fatalf("convergence error = %v", err)
			}
			var stored FlowRun
			if err := s.db.Where("id = ?", f.ID).Take(&stored).Error; err != nil {
				t.Fatal(err)
			}
			if stored.Status != FlowStatusRunning || stored.StopIntent != "" || stored.ResultPath != "" {
				t.Fatalf("Flow state committed despite notification failure: %#v", stored)
			}
			var notices int64
			if err := s.db.Model(&FlowNotification{}).Where("flow_id = ? AND kind = ?", f.ID, tc.kind).Count(&notices).Error; err != nil {
				t.Fatal(err)
			}
			if notices != 0 {
				t.Fatalf("notification committed despite failed transaction: %d", notices)
			}

			if err := s.db.Exec(`DROP TRIGGER flow_test_reject_notification ON flow_notifications`).Error; err != nil {
				t.Fatal(err)
			}
			out, err := s.ConvergeFlowV2(context.Background(), FlowV2SupervisorRequest{
				ExecutionID: e.ID, ProcessGroupsEmpty: true, AttestedBy: "test",
			})
			if err != nil || out.Status != tc.flowStatus {
				t.Fatalf("convergence after removing trigger = %#v, err %v", out, err)
			}
		})
	}
}

func TestFlowNotificationTitleUTF8Boundary(t *testing.T) {
	short := "短目标"
	if got := flowNotificationTitle(short); got != short {
		t.Fatalf("short title mutated: %q", got)
	}
	// 170*3=510，再加一个汉字会超过 512；截断须落在码点边界并带省略号。
	goal := strings.Repeat("测", 171)
	got := flowNotificationTitle(goal)
	if len(got) > flowNotificationTitleMaxBytes {
		t.Fatalf("truncated title %d bytes exceeds max", len(got))
	}
	if !strings.HasSuffix(got, flowNotificationTitleEllipsis) {
		t.Fatalf("truncated title missing ellipsis: %q", got)
	}
	if !utf8.ValidString(got) {
		t.Fatal("truncated title is not valid UTF-8")
	}
	body := strings.TrimSuffix(got, flowNotificationTitleEllipsis)
	if body == "" || strings.ContainsRune(body, utf8.RuneError) {
		t.Fatalf("truncated body broken: %q", body)
	}
	if len(goal) <= flowNotificationTitleMaxBytes {
		t.Fatalf("test goal too short: %d", len(goal))
	}
}

func TestFlowV2ClaimSkipsFullTenant(t *testing.T) {
	s := newTestStore(t, testLease, testTTL)
	ws, sid, rid := crosscutWorkspace(t, s, "claim-full-tenant")
	f := seedFlowStoreRun(t, s, ws, sid, rid, FlowStatusRunning)
	seedFlowStoreExecution(t, s, f)
	for i := 0; i < 9; i++ {
		seedFlowStoreRun(t, s, ws, sid, rid, FlowStatusQueued)
	}
	otherTenant := newFlowV2ID("t_")
	if err := s.db.Create(&runengine.Tenant{ID: otherTenant, Kind: "personal", Name: "claim-other", Status: "active", Plan: "free",
		CreatedBy: ws.UserID, MaxConcurrentRuns: 8}).Error; err != nil {
		t.Fatal(err)
	}
	otherWS, err := s.core.CreateWorkspace(context.Background(), otherTenant, ws.UserID, "claim-other-tenant")
	if err != nil {
		t.Fatal(err)
	}
	otherSID, otherRID := runengine.SessionID(newFlowV2ID("ses_")), runengine.RunID(newFlowV2ID("run_"))
	other := seedFlowStoreRun(t, s, otherWS, otherSID, otherRID, FlowStatusQueued)
	req := FlowV2ClaimRequest{BinaryBuildID: "build_test", DriverInstanceID: newFlowV2ID("fdi_"),
		HostID: "host", BootID: "boot", DriverPID: 101, OwnerPID: 102,
		DriverProcessStart: "driver-start", OwnerProcessStart: "owner-start", MaxTenantDrivers: 1}
	claim, err := s.ClaimQueuedFlowV2(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if claim == nil || claim.Flow.ID != other.ID {
		t.Fatalf("full tenant blocked later eligible tenant: %#v, err %v", claim, err)
	}
}

func TestFlowV2ConfirmAdoptsAllocatedNetworkLease(t *testing.T) {
	s := newTestStore(t, testLease, testTTL)
	ws, sid, rid := crosscutWorkspace(t, s, "confirm-network-lease")
	f := seedFlowStoreRun(t, s, ws, sid, rid, FlowStatusRunning)
	e, c := seedFlowStoreExecution(t, s, f)
	if _, err := s.StartFlowCallV2(context.Background(), e.ID, 1, c.ID); err != nil {
		t.Fatal(err)
	}
	lease := FlowNetworkLease{CallID: c.ID, Subnet: "10.253.0.0/30", CreatedAt: flowV2Ptr(flowV2Now())}
	if err := s.db.Create(&lease).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.ConfirmFlowCallStartedV2(context.Background(), e.ID, 1, c.ID, FlowV2CallProcess{
		PID: 101, PGID: 101, ProcessStart: "start", Subnet: lease.Subnet,
	}); err != nil {
		t.Fatal(err)
	}
	var count int64
	if err := s.db.Model(&FlowNetworkLease{}).Where("call_id=?", c.ID).Count(&count).Error; err != nil || count != 1 {
		t.Fatalf("network lease rows = %d, err %v", count, err)
	}
}

func TestFlowV2ListSessionFilterAndRecoveryRootCounts(t *testing.T) {
	s := newTestStore(t, testLease, testTTL)
	ws, sid, rid := crosscutWorkspace(t, s, "list-recovery-count")
	root := seedFlowStoreRun(t, s, ws, sid, rid, FlowStatusWaitingUser)
	if err := s.db.Model(&FlowRun{}).Where("id=?", root.ID).Updates(map[string]any{
		"chain_process_count": 7, "chain_process_reserved": 2,
	}).Error; err != nil {
		t.Fatal(err)
	}
	child := seedFlowStoreRun(t, s, ws, sid, rid, FlowStatusWaitingUser)
	if err := s.db.Model(&FlowRun{}).Where("id=?", child.ID).Updates(map[string]any{
		"recovery_root": root.ID, "recovery_of": root.ID, "recovery_depth": 1,
	}).Error; err != nil {
		t.Fatal(err)
	}
	out, err := s.ListFlowsV2(context.Background(), FlowV2ListQuery{
		TenantID: ws.TenantID, UserID: ws.UserID, WorkspaceID: ws.ID, SessionID: string(sid), Limit: 50,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Flows) != 2 {
		t.Fatalf("session-filtered flows = %d, want 2", len(out.Flows))
	}
	for _, item := range out.Flows {
		if item.ChainProcessCount != 7 {
			t.Fatalf("flow %s recovery count = %d, want root count 7", item.FlowID, item.ChainProcessCount)
		}
	}
	detail, err := s.GetFlowDetailV2(context.Background(), runengine.Principal{TenantID: ws.TenantID, UserID: ws.UserID}, child.ID)
	if err != nil {
		t.Fatal(err)
	}
	if detail.ChainProcessCount != 7 || detail.ChainProcessReserved != 2 {
		t.Fatalf("child detail counters = %#v", detail)
	}
}

func TestCompensateFlowCallV2KeepsHistoricalProcessCount(t *testing.T) {
	for _, tc := range []struct {
		name            string
		counted         bool
		count, reserved int64
	}{
		{name: "counted process keeps historical count", counted: true, count: 2, reserved: 0},
		{name: "unstarted call releases only reservation", counted: false, count: 0, reserved: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newTestStore(t, testLease, testTTL)
			ws, sid, rid := crosscutWorkspace(t, s, "compensate-count")
			f := seedFlowStoreRun(t, s, ws, sid, rid, FlowStatusRunning)
			if err := s.db.Model(&FlowRun{}).Where("id=?", f.ID).Updates(map[string]any{
				"chain_process_count": tc.count, "chain_process_reserved": tc.reserved,
			}).Error; err != nil {
				t.Fatal(err)
			}
			e, c := seedFlowStoreExecution(t, s, f)
			status := FlowCallQueued
			if tc.counted {
				status = FlowCallRunning
			}
			if err := s.db.Model(&FlowAgentCall{}).Where("id=?", c.ID).Updates(map[string]any{
				"status": status, "process_counted": tc.counted,
			}).Error; err != nil {
				t.Fatal(err)
			}
			reservation := FlowReservation{ID: flowV2String(c.StorageReservationID), CallID: c.ID, TenantID: f.TenantID,
				ExecutionID: e.ID, ReservedBytes: FlowDefaultCallStorageBytes, CreatedAt: flowV2Now()}
			if err := s.db.Create(&reservation).Error; err != nil {
				t.Fatal(err)
			}
			if err := s.db.Model(&FlowExecution{}).Where("id=?", e.ID).UpdateColumn("storage_reserved_bytes", reservation.ReservedBytes).Error; err != nil {
				t.Fatal(err)
			}
			if err := s.db.Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "tenant_id"}}, DoNothing: true}).
				Create(&runengine.TenantStorage{TenantID: f.TenantID, Reserved: reservation.ReservedBytes}).Error; err != nil {
				t.Fatal(err)
			}
			if err := s.CompensateFlowCallV2(context.Background(), e.ID, c.ID, FlowCallInterrupted, "process group cleared"); err != nil {
				t.Fatal(err)
			}
			var got FlowRun
			if err := s.db.Where("id=?", f.ID).Take(&got).Error; err != nil {
				t.Fatal(err)
			}
			if got.ChainProcessCount != tc.count || got.ChainProcessReserved != 0 {
				t.Fatalf("chain counters after compensation = count %d, reserved %d; want %d, 0", got.ChainProcessCount, got.ChainProcessReserved, tc.count)
			}
			var released FlowReservation
			if err := s.db.Where("call_id=?", c.ID).Take(&released).Error; err != nil || released.ReleasedAt == nil {
				t.Fatalf("reservation was not released: %#v, err %v", released, err)
			}
			var storage runengine.TenantStorage
			if err := s.db.Where("tenant_id=?", f.TenantID).Take(&storage).Error; err != nil || storage.Reserved != 0 {
				t.Fatalf("tenant storage reserved = %d, err %v; want 0", storage.Reserved, err)
			}
		})
	}
}
