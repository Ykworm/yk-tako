package flow

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"gorm.io/gorm/clause"

	"yk-tako-eino/internal/runengine"
)

func TestFlowDriverPGStoreDefaultsClockForReceiptReplay(t *testing.T) {
	store := &flowDriverPGStore{}
	before := time.Now().UTC()
	got := store.now()
	if got.Before(before) || got.Location() != time.UTC {
		t.Fatalf("default clock = %v, want current UTC", got)
	}
}

type attestedFlowFixture struct {
	flow        FlowRun
	execution   FlowExecution
	call        FlowAgentCall
	reservation FlowReservation
}

func seedAttestedFlowFixture(t *testing.T, s *Store, ws runengine.Workspace, sid runengine.SessionID, rid runengine.RunID) attestedFlowFixture {
	t.Helper()
	f := seedFlowStoreRun(t, s, ws, sid, rid, FlowStatusStopping)
	f.StopIntent = FlowStopRecover
	f.ChainProcessReserved = 1
	if err := s.db.Model(&FlowRun{}).Where("id=?", f.ID).Updates(map[string]any{
		"stop_intent": FlowStopRecover, "chain_process_reserved": 1,
	}).Error; err != nil {
		t.Fatal(err)
	}
	e, c := seedFlowStoreExecution(t, s, f)
	pid := int32(2147483647)
	e.DriverPID = &pid
	e.DriverProcessStart = "foreign-start"
	e.RootPIDsJSON = `[{"role":"driver","pid":2147483647,"pgid":2147483647,"processStart":"foreign-start"}]`
	now := flowV2Now()
	if err := s.db.Model(&FlowExecution{}).Where("id=?", e.ID).Updates(map[string]any{
		"driver_pid": pid, "driver_process_start": e.DriverProcessStart, "root_pids_json": e.RootPIDsJSON,
		"driver_death_reported_at": now, "driver_death_reported_by": "operator:test",
		"host_clearance_attested_at": now, "host_clearance_attested_by": "operator:test",
		"host_clearance_reason": "foreign tree confirmed empty",
	}).Error; err != nil {
		t.Fatal(err)
	}
	instance := FlowDriverInstance{
		InstanceID: e.DriverInstanceID, BinaryBuildID: e.BinaryBuildID, HostID: "foreign-host", BootID: "foreign-boot",
		PID: pid, ProcessStart: e.DriverProcessStart, OwnerPID: pid, OwnerProcessStart: "foreign-owner",
		State: "active", StartedAt: &now, LastHeartbeatAt: &now,
	}
	if err := s.db.Create(&instance).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.db.Model(&FlowRun{}).Where("id=?", f.ID).UpdateColumn("last_execution_id", e.ID).Error; err != nil {
		t.Fatal(err)
	}
	reservation := FlowReservation{ID: flowV2String(c.StorageReservationID), CallID: c.ID, TenantID: f.TenantID,
		ExecutionID: e.ID, ReservedBytes: FlowDefaultCallStorageBytes, CreatedAt: now}
	if err := s.db.Create(&reservation).Error; err != nil {
		t.Fatal(err)
	}
	tenant := runengine.Tenant{ID: f.TenantID, Kind: "personal", Name: "flow recovery test", Status: "active", Plan: "free", CreatedBy: f.UserID, CreatedAt: now}
	if err := s.db.Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "id"}}, DoNothing: true}).Create(&tenant).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.db.Model(&FlowExecution{}).Where("id=?", e.ID).UpdateColumn("storage_reserved_bytes", reservation.ReservedBytes).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.db.Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "tenant_id"}}, DoNothing: true}).
		Create(&runengine.TenantStorage{TenantID: f.TenantID, Reserved: reservation.ReservedBytes}).Error; err != nil {
		t.Fatal(err)
	}
	return attestedFlowFixture{flow: f, execution: e, call: c, reservation: reservation}
}

func TestReconcileAttestedForeignExecutionRequiresBothProofs(t *testing.T) {
	s := newTestStore(t, testLease, testTTL)
	ws, sid, rid := crosscutWorkspace(t, s, "attested-foreign-proofs")
	missingDeath := seedAttestedFlowFixture(t, s, ws, sid, rid)
	if err := s.db.Model(&FlowExecution{}).Where("id=?", missingDeath.execution.ID).UpdateColumn("driver_death_reported_at", nil).Error; err != nil {
		t.Fatal(err)
	}
	missingClearance := seedAttestedFlowFixture(t, s, ws, sid, rid)
	if err := s.db.Model(&FlowExecution{}).Where("id=?", missingClearance.execution.ID).Updates(map[string]any{
		"host_clearance_attested_at": nil, "host_clearance_attested_by": "", "host_clearance_reason": "",
	}).Error; err != nil {
		t.Fatal(err)
	}
	count, err := s.ReconcileStoppingFlowsV2(context.Background(), 100)
	if err != nil || count != 0 {
		t.Fatalf("reconciliation without both proofs: count=%d err=%v", count, err)
	}
	for _, id := range []string{missingDeath.flow.ID, missingClearance.flow.ID} {
		var status string
		if err := s.db.Model(&FlowRun{}).Where("id=?", id).Select("status").Scan(&status).Error; err != nil {
			t.Fatal(err)
		}
		if status != FlowStatusStopping {
			t.Fatalf("flow %s status = %s, want stopping", id, status)
		}
	}
}

func TestReconcileAttestedForeignExecutionRecoversInOrder(t *testing.T) {
	s := newTestStore(t, testLease, testTTL)
	ws, sid, rid := crosscutWorkspace(t, s, "attested-foreign-recovery")
	fixture := seedAttestedFlowFixture(t, s, ws, sid, rid)
	count, err := s.ReconcileStoppingFlowsV2(context.Background(), 100)
	if err != nil || count != 1 {
		t.Fatalf("reconciliation count=%d err=%v", count, err)
	}
	var flow FlowRun
	if err := s.db.Where("id=?", fixture.flow.ID).First(&flow).Error; err != nil {
		t.Fatal(err)
	}
	if flow.Status != FlowStatusWaitingUser || flow.StopIntent != "" {
		t.Fatalf("flow after recovery = %#v", flow)
	}
	var execution FlowExecution
	if err := s.db.Where("id=?", fixture.execution.ID).First(&execution).Error; err != nil {
		t.Fatal(err)
	}
	if execution.Status != FlowExecutionInterrupted || execution.StorageReservedBytes != 0 ||
		execution.HostClearanceAttestedBy != "operator:test" || execution.HostClearanceReason != "foreign tree confirmed empty" {
		t.Fatalf("execution after recovery = %#v", execution)
	}
	var call FlowAgentCall
	if err := s.db.Where("id=?", fixture.call.ID).First(&call).Error; err != nil {
		t.Fatal(err)
	}
	if call.Status != FlowCallInterrupted {
		t.Fatalf("call status = %s, want interrupted", call.Status)
	}
	var reservation FlowReservation
	if err := s.db.Where("id=?", fixture.reservation.ID).First(&reservation).Error; err != nil {
		t.Fatal(err)
	}
	if reservation.ReleasedAt == nil {
		t.Fatal("call storage reservation was not released")
	}
	var instance FlowDriverInstance
	if err := s.db.Where("instance_id=?", fixture.execution.DriverInstanceID).First(&instance).Error; err != nil {
		t.Fatal(err)
	}
	if instance.State != "dead" || instance.EndedAt == nil {
		t.Fatalf("instance was not completed: %#v", instance)
	}
	var notifications int64
	if err := s.db.Table("flow_notifications").Where("flow_id=? AND kind='flow_waiting' AND status='pending'", flow.ID).Count(&notifications).Error; err != nil {
		t.Fatal(err)
	}
	if notifications != 1 {
		t.Fatalf("waiting notifications = %d, want 1", notifications)
	}
}

func TestReconcileAttestedForeignExecutionFailsClosed(t *testing.T) {
	s := newTestStore(t, testLease, testTTL)
	ws, sid, rid := crosscutWorkspace(t, s, "attested-foreign-invalid")
	invalid := seedAttestedFlowFixture(t, s, ws, sid, rid)
	if err := s.db.Model(&FlowDriverInstance{}).Where("instance_id=?", invalid.execution.DriverInstanceID).UpdateColumn("pid", 2147483646).Error; err != nil {
		t.Fatal(err)
	}
	corrupt := seedAttestedFlowFixture(t, s, ws, sid, rid)
	projectRoot, err := runengine.WorkspaceDir(s.core.WorkspaceRoot(), corrupt.flow.TenantID, corrupt.flow.WorkspaceID)
	if err != nil {
		t.Fatal(err)
	}
	spool := filepath.Join(projectRoot, "runtime", "flows", corrupt.flow.ID, corrupt.execution.ID, flowV2ReceiptDir)
	if err := os.MkdirAll(spool, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(spool, "broken.json"), []byte(`{"broken":`), 0o600); err != nil {
		t.Fatal(err)
	}
	count, err := s.ReconcileStoppingFlowsV2(context.Background(), 100)
	if err == nil || count != 0 {
		t.Fatalf("invalid identity/corrupt spool: count=%d err=%v", count, err)
	}
	for _, id := range []string{invalid.flow.ID, corrupt.flow.ID} {
		var status string
		if err := s.db.Model(&FlowRun{}).Where("id=?", id).Select("status").Scan(&status).Error; err != nil {
			t.Fatal(err)
		}
		if status != FlowStatusStopping {
			t.Fatalf("flow %s advanced to %s", id, status)
		}
	}
}

func TestReconcileAttestedForeignExecutionSerializesReplicas(t *testing.T) {
	s := newTestStore(t, testLease, testTTL)
	ws, sid, rid := crosscutWorkspace(t, s, "attested-foreign-concurrent")
	fixture := seedAttestedFlowFixture(t, s, ws, sid, rid)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	results := make(chan int, 2)
	errs := make(chan error, 2)
	for range 2 {
		go func() {
			count, err := s.ReconcileStoppingFlowsV2(ctx, 100)
			results <- count
			errs <- err
		}()
	}
	total := 0
	for range 2 {
		total += <-results
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
	}
	if total != 1 {
		t.Fatalf("replicas recovered %d executions, want 1", total)
	}
	var finished int64
	if err := s.db.Table("flow_events").Where("flow_id=? AND kind='execution_finished'", fixture.flow.ID).Count(&finished).Error; err != nil {
		t.Fatal(err)
	}
	if finished != 1 {
		t.Fatalf("execution_finished events = %d, want 1", finished)
	}
}

func TestFlowChildRoleDSNReplacesOnlyCredentials(t *testing.T) {
	cfg, err := pgx.ParseConfig("postgres://admin:admin-secret@127.0.0.1:5433/tako?sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}
	dsn, err := flowChildRoleDSN(cfg.ConnString(), "fc_test", "call-secret")
	if err != nil {
		t.Fatal(err)
	}
	child, err := pgx.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	if child.User != "fc_test" || child.Password != "call-secret" || child.Host != cfg.Host || child.Port != cfg.Port || child.Database != cfg.Database {
		t.Fatalf("child DSN changed routing or retained admin credentials: %#v", child)
	}
	if strings.Contains(dsn, "admin-secret") {
		t.Fatal("child DSN retained the admin password")
	}
}

func TestFlowDriverWorkspaceAllocatedSizeIsTenantScoped(t *testing.T) {
	root := t.TempDir()
	write := func(name, body string) {
		t.Helper()
		path := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("tenants/a/workspaces/one/content/a.txt", "1234")
	write("tenants/a/workspaces/two/content/b.txt", "567")
	write("tenants/b/workspaces/one/content/c.txt", "not counted")
	got, err := flowDriverWorkspaceAllocatedSize(context.Background(), root, "a")
	if err != nil {
		t.Fatal(err)
	}
	if got != 7 {
		t.Fatalf("allocated size = %d, want 7", got)
	}
}

func TestFlowReceiptProgressUpdates(t *testing.T) {
	updates, err := flowReceiptProgressUpdates([]byte(`{"lastProgress":"read files","activeCommandCount":2,"activeCommand":"go test","activeCommandStartedAt":"2026-11-23T01:02:03Z","activeCommandOutputPath":"out.log","resource":{"rssBytes":12},"roundNo":3}`))
	if err != nil {
		t.Fatal(err)
	}
	if updates["last_progress"] != "read files" || updates["active_command_count"] != 2 || updates["active_command_output_path"] != "out.log" {
		t.Fatalf("unexpected progress updates: %#v", updates)
	}
	if _, ok := updates["roundNo"]; ok {
		t.Fatal("roundNo must not be written as progress")
	}
	if got := updates["active_command_started_at"]; got != time.Date(2026, 11, 23, 1, 2, 3, 0, time.UTC) {
		t.Fatalf("unexpected command start time: %v", got)
	}
	for _, body := range []string{
		`null`, `[]`, `{"activeCommandCount":-1}`, `{"activeCommandCount":1.5}`,
		`{"activeCommandStartedAt":"yesterday"}`, `{"lastProgress":42}`,
	} {
		if _, err := flowReceiptProgressUpdates([]byte(body)); err == nil {
			t.Errorf("progress %s was accepted", body)
		}
	}
}

func TestFlowDriverOwnerAliveRejectsIncompleteIdentity(t *testing.T) {
	if flowDriverOwnerAlive(context.Background(), FlowDriverInstance{OwnerPID: int32(os.Getpid()), State: "active"}) {
		t.Fatal("owner without process-start identity was considered alive")
	}
}

func TestFlowDriverFinishExecutionKeepsFinalAndMarkdownMetadataSeparate(t *testing.T) {
	store := newTestStore(t, testLease, testTTL)
	ws, sid, rid := crosscutWorkspace(t, store, "driver-result-metadata")
	flow := seedFlowStoreRun(t, store, ws, sid, rid, FlowStatusRunning)
	execution, call := seedFlowStoreExecution(t, store, flow)
	if err := store.db.Model(&FlowAgentCall{}).Where("id=?", call.ID).Update("status", FlowCallSucceeded).Error; err != nil {
		t.Fatal(err)
	}
	projectRoot, err := runengine.WorkspaceDir(store.core.WorkspaceRoot(), ws.TenantID, ws.ID)
	if err != nil {
		t.Fatal(err)
	}
	executionRoot := filepath.Join(projectRoot, "runtime", "flows", flow.ID, execution.ID)
	if err := os.MkdirAll(executionRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	final := `{"report_md":"done"}`
	markdown := "# Flow result\n\nThis report is deliberately longer than final.json.\n"
	finalPath := "runtime/flows/" + flow.ID + "/" + execution.ID + "/final.json"
	resultPath := "runtime/flows/" + flow.ID + "/" + execution.ID + "/result.md"
	for path, body := range map[string]string{finalPath: final, resultPath: markdown} {
		if err := os.WriteFile(filepath.Join(projectRoot, filepath.FromSlash(path)), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	driver, err := NewFlowDriverPGStore(store, FlowDriverPGStoreConfig{
		WorkspaceRoot: store.core.WorkspaceRoot(),
		ChildPGDSN:    "postgres://yuweikang@127.0.0.1:5433/postgres?sslmode=disable",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := driver.FinishExecution(context.Background(), FlowDriverExecutionResult{
		ExecutionID: execution.ID, FlowID: flow.ID, DriverEpoch: execution.DriverLeaseEpoch,
		Status: FlowExecutionSucceeded, FinalResult: &final, FinalResultPath: finalPath,
		ResultPath: resultPath, ResultSHA256: flowV2SHA256Hex([]byte(markdown)), ResultBytes: int64(len(markdown)),
	}); err != nil {
		t.Fatalf("finish rejected independent final.json and result.md metadata: %v", err)
	}
	var stored FlowExecution
	if err := store.db.First(&stored, "id=?", execution.ID).Error; err != nil {
		t.Fatal(err)
	}
	if stored.Status != FlowExecutionSucceeded || stored.ResultPath != resultPath || stored.ResultBytes != int64(len(markdown)) {
		t.Fatalf("unexpected execution result metadata: %#v", stored)
	}
	var storedFlow FlowRun
	if err := store.db.First(&storedFlow, "id=?", flow.ID).Error; err != nil {
		t.Fatal(err)
	}
	if storedFlow.FinalResult == nil || *storedFlow.FinalResult != final || storedFlow.FinalResultPath != finalPath {
		t.Fatalf("unexpected Flow final metadata: %#v", storedFlow)
	}
}

func TestFlowDriverExtendUsageKeyAllowsReceiptPastOriginalExpiry(t *testing.T) {
	s := newTestStore(t, testLease, testTTL)
	ws, sid, rid := crosscutWorkspace(t, s, "usage-key-extend")
	f := seedFlowStoreRun(t, s, ws, sid, rid, FlowStatusRunning)
	e, _ := seedFlowStoreExecution(t, s, f)
	now := flowV2Now()
	instance := FlowDriverInstance{
		InstanceID: e.DriverInstanceID, BinaryBuildID: e.BinaryBuildID, HostID: "host", BootID: "boot",
		PID: 101, ProcessStart: "driver-start", OwnerPID: 102, OwnerProcessStart: "owner-start",
		State: "active", StartedAt: &now, LastHeartbeatAt: &now,
	}
	if err := s.db.Create(&instance).Error; err != nil {
		t.Fatal(err)
	}
	driver := &flowDriverPGStore{Store: s}
	signer, err := NewFlowHMACReceiptSigner("mk_extend")
	if err != nil {
		t.Fatal(err)
	}
	originalExpiry := now.Add(2 * time.Hour)
	if err := driver.RegisterUsageKey(context.Background(), e.DriverInstanceID, signer.KeyID(), signer.SecretHex, originalExpiry); err != nil {
		t.Fatal(err)
	}
	extended := now.Add(10 * 24 * time.Hour)
	if err := driver.ExtendUsageKey(context.Background(), e.DriverInstanceID, signer.KeyID(), extended); err != nil {
		t.Fatal(err)
	}
	var key FlowModelUsageKey
	if err := s.db.Where("key_id=?", signer.KeyID()).First(&key).Error; err != nil {
		t.Fatal(err)
	}
	if !key.ExpiresAt.Equal(extended.UTC()) {
		t.Fatalf("expires_at = %v, want %v", key.ExpiresAt, extended.UTC())
	}
	// finished after the original expiry but before the extended window must still verify.
	finished := originalExpiry.Add(time.Hour)
	if !(key.CreatedAt.Before(finished) || key.CreatedAt.Equal(finished)) || finished.After(key.ExpiresAt) {
		t.Fatalf("extended key window does not cover finished=%v created=%v expires=%v", finished, key.CreatedAt, key.ExpiresAt)
	}
}

func TestFlowDriverRenewUsageKeyIfNeeded(t *testing.T) {
	now := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
	store := &renewUsageKeyTestStore{}
	state := &flowV2DriverState{
		driver: &FlowDriver{store: store, config: FlowDriverConfig{Now: func() time.Time { return now }}},
		exec:   FlowDriverExecution{DriverInstanceID: "fdi_renew"},
		usageKey: &FlowHMACReceiptSigner{ID: "mk_renew"},
		usageKeyExpires: now.Add(flowUsageKeyRenewBefore / 2),
	}
	if err := state.renewUsageKeyIfNeeded(); err != nil {
		t.Fatal(err)
	}
	if store.calls != 1 || store.keyID != "mk_renew" || store.instanceID != "fdi_renew" {
		t.Fatalf("extend not called: %+v", store)
	}
	want := now.Add(flowUsageKeyTTL)
	if !state.usageKeyExpires.Equal(want) || !store.expires.Equal(want) {
		t.Fatalf("expires = %v store=%v want %v", state.usageKeyExpires, store.expires, want)
	}
	store.calls = 0
	state.usageKeyExpires = now.Add(flowUsageKeyRenewBefore + time.Hour)
	if err := state.renewUsageKeyIfNeeded(); err != nil {
		t.Fatal(err)
	}
	if store.calls != 0 {
		t.Fatal("renewed key outside renew window")
	}
}

type renewUsageKeyTestStore struct {
	FlowDriverStore
	calls      int
	instanceID string
	keyID      string
	expires    time.Time
}

func (s *renewUsageKeyTestStore) ExtendUsageKey(_ context.Context, instanceID, keyID string, expiresAt time.Time) error {
	s.calls++
	s.instanceID, s.keyID, s.expires = instanceID, keyID, expiresAt
	return nil
}
