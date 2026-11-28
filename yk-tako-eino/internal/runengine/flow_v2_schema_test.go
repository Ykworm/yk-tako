//go:build flowv2isolated

package runengine

// 本文件用 flowv2isolated 构建标签单独检验 v2 施工面，避开尚未重写的 v1 消费者。
// 正常包测试也应在 v1 重写完成后运行；这些 stub 只存在于本测试文件的隔离编译中。

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/stdlib"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

// 正常包已提供 SessionID、principal、Workspace、TenantStorage、Store 与 pgLockKey；
// 这里只保留 Flow v2 自己的真实 PG 验收。

func TestFlowV2EmbeddedSQLContract(t *testing.T) {
	sql := FlowV2SQL()
	t.Logf("embedded SQL bytes=%d prefix=%q", len(sql), sql[:min(len(sql), 120)])
	for _, want := range []string{"CREATE TABLE IF NOT EXISTS flow_runs",
		"jsonb", "flow_model_receipts", "flow_notifications", "SECURITY DEFINER", "SET search_path = pg_catalog",
		"session_user = pg_role_name", "flow_ingest_model_receipt", "flow_complete_call", "flow_file_unlock",
		"chain_process_count + chain_process_reserved <= 64", "flow_notifications_waiting_pending_unique",
		"flow_bind_call_workspace_root", "flow_call_workspace_roots"} {
		if !strings.Contains(sql, want) {
			t.Errorf("embedded SQL missing %q", want)
		}
	}
	for _, old := range []string{"pgcrypto", "flow_steps", "outcome_unknown", "driver_owner",
		"current_setting('tako.flow.workspace_root'"} {
		if strings.Contains(sql, old) {
			t.Errorf("embedded SQL retains v1 token %q", old)
		}
	}
	if strings.Contains(sql, "db.AutoMigrate(") {
		t.Fatal("Flow v2 must use explicit SQL")
	}
}

func TestFlowV2SchemaMigratesCallExecutionConstraint(t *testing.T) {
	admin := flowV2TestAdmin(t)
	db := flowV2TestDatabase(t, admin)
	if err := db.Exec(FlowV2SQL()).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Exec(`
		ALTER TABLE flow_agent_calls DROP CONSTRAINT flow_agent_calls_execution_fk;
		ALTER TABLE flow_agent_calls ADD CONSTRAINT flow_agent_calls_exec_flow_unique UNIQUE (execution_id, flow_id);
		ALTER TABLE flow_agent_calls ADD CONSTRAINT flow_agent_calls_execution_fk
			FOREIGN KEY (execution_id, flow_id) REFERENCES flow_executions(id, flow_id) ON DELETE RESTRICT;
	`).Error; err != nil {
		t.Fatal(err)
	}
	if err := EnsureFlowV2Schema(context.Background(), db); err != nil {
		t.Fatal(err)
	}
	if err := EnsureFlowV2Schema(context.Background(), db); err != nil {
		t.Fatalf("migration is not replay-safe: %v", err)
	}
	var definition string
	if err := db.Raw(`SELECT pg_get_constraintdef(oid) FROM pg_constraint
		WHERE conrelid='flow_agent_calls'::regclass AND conname='flow_agent_calls_execution_fk'`).Scan(&definition).Error; err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(definition, "FOREIGN KEY (execution_id) REFERENCES flow_executions(id)") {
		t.Fatalf("wrong migrated execution constraint: %s", definition)
	}
	var oldConstraint int64
	if err := db.Raw(`SELECT count(*) FROM pg_constraint WHERE conrelid='flow_agent_calls'::regclass
		AND conname='flow_agent_calls_exec_flow_unique'`).Scan(&oldConstraint).Error; err != nil {
		t.Fatal(err)
	}
	if oldConstraint != 0 {
		t.Fatal("one-call-per-execution constraint survived migration")
	}
}

func TestFlowV2HealthAndCursor(t *testing.T) {
	now := time.Now()
	old := now.Add(-16 * time.Second)
	if got := FlowHealth(FlowStatusRunning, &old, now); got != FlowHealthUnresponsive {
		t.Fatalf("health=%s", got)
	}
	if got := FlowHealth(FlowStatusStopping, &old, now); got != FlowHealthCleaning {
		t.Fatalf("stopping health=%s", got)
	}
	var cur struct {
		Seq int64 `json:"seq"`
	}
	if err := decodeFlowV2Cursor(encodeFlowV2Cursor(struct {
		Seq int64 `json:"seq"`
	}{Seq: 42}), &cur); err != nil || cur.Seq != 42 {
		t.Fatalf("cursor: %+v %v", cur, err)
	}
	if err := decodeFlowV2Cursor("not base64!", &cur); !errors.Is(err, ErrFlowV2CursorInvalid) {
		t.Fatalf("bad cursor error=%v", err)
	}
}

func flowV2TestAdmin(t *testing.T) *gorm.DB {
	t.Helper()
	dsn := os.Getenv("TAKO_FLOW_V2_TEST_ADMIN_DSN")
	if dsn == "" {
		t.Skip("set TAKO_FLOW_V2_TEST_ADMIN_DSN to an isolated PostgreSQL admin database")
	}
	db, err := gorm.Open(postgres.Open(dsn), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	return db
}
func flowV2TestDatabase(t *testing.T, admin *gorm.DB) *gorm.DB {
	t.Helper()
	cfg, err := pgx.ParseConfig(os.Getenv("TAKO_FLOW_V2_TEST_ADMIN_DSN"))
	if err != nil {
		t.Fatal(err)
	}
	name := "tako_flow_v2_test_" + hex.EncodeToString(randomBytes(t, 6))
	conn, err := pgx.ConnectConfig(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = conn.Exec(context.Background(), `CREATE DATABASE "`+name+`" TEMPLATE template0`); err != nil {
		_ = conn.Close(context.Background())
		t.Fatal(err)
	}
	_ = conn.Close(context.Background())
	cfg.Database = name
	// pgx v5 的 Config.ConnString 会缓存 ParseConfig 的原始串，改 Database 字段不会
	// 改写它。必须用 OpenDB 直接交出修改后的 Config，否则测试会误连 admin 库。
	sqlDB := stdlib.OpenDB(*cfg)
	db, err := gorm.Open(postgres.New(postgres.Config{Conn: sqlDB}), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		sqlDB, _ := db.DB()
		if sqlDB != nil {
			_ = sqlDB.Close()
		}
		a, _ := admin.DB()
		ac, err := a.Conn(context.Background())
		if err == nil {
			_, _ = ac.ExecContext(context.Background(), `SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname=$1 AND pid<>pg_backend_pid()`, name)
			_, _ = ac.ExecContext(context.Background(), `DROP DATABASE IF EXISTS "`+name+`"`)
			_ = ac.Close()
		}
	})
	return db
}
func randomBytes(t *testing.T, n int) []byte {
	t.Helper()
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return b
}

func assertFlowV2SQLState(t *testing.T, err error, code string) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected PostgreSQL SQLSTATE %s", code)
	}
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != code {
		t.Fatalf("PostgreSQL error=%v, want SQLSTATE %s", err, code)
	}
}

// flowV2SingleJSON 读一个只返回单列 jsonb 的调用：GORM 会把它扫成挂在列名下的 string，
// 在这里统一解包成对象。
func flowV2SingleJSON(t *testing.T, q *gorm.DB, sql string, args ...any) map[string]any {
	t.Helper()
	var row map[string]any
	if err := q.Raw(sql, args...).Scan(&row).Error; err != nil {
		t.Fatal(err)
	}
	if len(row) != 1 {
		t.Fatalf("expected a single jsonb column, got %d: %v", len(row), row)
	}
	var payload string
	for _, v := range row {
		s, ok := v.(string)
		if !ok {
			t.Fatalf("jsonb column type %T", v)
		}
		payload = s
	}
	var out map[string]any
	if err := json.Unmarshal([]byte(payload), &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func openFlowV2ChildDB(t *testing.T, db *gorm.DB, role, password string) *gorm.DB {
	t.Helper()
	cfg, err := pgx.ParseConfig(os.Getenv("TAKO_FLOW_V2_TEST_ADMIN_DSN"))
	if err != nil {
		t.Fatal(err)
	}
	var database string
	if err := db.Raw(`SELECT current_database()`).Scan(&database).Error; err != nil {
		t.Fatal(err)
	}
	cfg.Database = database
	cfg.User, cfg.Password = role, password
	sqlDB := stdlib.OpenDB(*cfg)
	child, err := gorm.Open(postgres.New(postgres.Config{Conn: sqlDB}), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	childSQL, err := child.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = childSQL.Close() })
	return child
}

func setFlowV2ChildSession(t *testing.T, child *gorm.DB, callID, workspaceRoot string) {
	t.Helper()
	if err := child.Exec(`SELECT set_config('tako.flow.call_id',$1,false),set_config('tako.flow.workspace_root',$2,false)`, callID, workspaceRoot).Error; err != nil {
		t.Fatal(err)
	}
}

func TestFlowV2MigrationEmptyAndV1Guard(t *testing.T) {
	admin := flowV2TestAdmin(t)
	db := flowV2TestDatabase(t, admin)
	if err := EnsureFlowV2Schema(context.Background(), db); err != nil {
		t.Fatal(err)
	}
	state, err := InspectFlowV2Schema(context.Background(), db)
	if err != nil || state != FlowV2SchemaV2 {
		t.Fatalf("state=%s err=%v", state, err)
	}
	if err := EnsureFlowV2Schema(context.Background(), db); err != nil {
		t.Fatalf("idempotent ensure: %v", err)
	}
	if err := db.Exec(`CREATE TABLE flow_steps(id text PRIMARY KEY)`).Error; err != nil {
		t.Fatal(err)
	}
	state, err = InspectFlowV2Schema(context.Background(), db)
	if err != nil || state != FlowV2SchemaV1 {
		t.Fatalf("mixed state=%s err=%v", state, err)
	}
	if err := EnsureFlowV2Schema(context.Background(), db); !errors.Is(err, ErrFlowV2V1NeedsOfflineMigration) {
		t.Fatalf("ordinary startup error=%v", err)
	}
}

func TestFlowV2V1DiscardConfirmationIsAtomic(t *testing.T) {
	admin := flowV2TestAdmin(t)
	db := flowV2TestDatabase(t, admin)
	for _, sql := range []string{`CREATE TABLE flow_runs(id text PRIMARY KEY,tenant_id text,source_run_id text,create_idempotency_key text)`,
		`CREATE TABLE flow_steps(id text PRIMARY KEY,flow_id text)`, `CREATE TABLE flow_events(id bigserial PRIMARY KEY,flow_id text)`,
		`CREATE TABLE flow_agent_calls(id text PRIMARY KEY,flow_id text)`, `CREATE TABLE flow_notifications(id text PRIMARY KEY,flow_id text)`} {
		if err := db.Exec(sql).Error; err != nil {
			t.Fatal(err)
		}
	}
	// 先播种 v1 数据再迁移：护栏只在 v1 非空时拒绝 confirm=false；已迁到 v2 后再调是无害空操作。
	if err := db.Exec(`INSERT INTO flow_runs(id,tenant_id) VALUES('f1','t1')`).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := MigrateFlowV2Schema(context.Background(), db, false); !errors.Is(err, ErrFlowV2DiscardNotConfirmed) {
		t.Fatalf("discard guard=%v", err)
	}
	var n int64
	if err := db.Raw(`SELECT count(*) FROM flow_runs`).Scan(&n).Error; err != nil || n != 1 {
		t.Fatalf("guard changed data: n=%d err=%v", n, err)
	}
	if _, err := MigrateFlowV2Schema(context.Background(), db, true); err != nil {
		t.Fatal(err)
	}
	state, err := InspectFlowV2Schema(context.Background(), db)
	if err != nil || state != FlowV2SchemaV2 {
		t.Fatalf("state=%s err=%v", state, err)
	}
}

func TestFlowV2ExternalDependencyRejected(t *testing.T) {
	admin := flowV2TestAdmin(t)
	db := flowV2TestDatabase(t, admin)
	for _, sql := range []string{`CREATE TABLE flow_runs(id text PRIMARY KEY,tenant_id text,source_run_id text,create_idempotency_key text)`,
		`CREATE TABLE flow_steps(id text PRIMARY KEY,flow_id text)`, `CREATE TABLE flow_events(id bigserial PRIMARY KEY,flow_id text)`,
		`CREATE TABLE flow_agent_calls(id text PRIMARY KEY,flow_id text)`, `CREATE TABLE external_flow_ref(flow_id text REFERENCES flow_runs(id))`,
		`CREATE VIEW external_flow_view AS SELECT * FROM flow_runs`} {
		if err := db.Exec(sql).Error; err != nil {
			t.Fatal(err)
		}
	}
	if _, err := MigrateFlowV2Schema(context.Background(), db, true); !errors.Is(err, ErrFlowV2ExternalDependency) {
		t.Fatalf("dependency guard=%v", err)
	}
	var n int64
	if err := db.Raw(`SELECT count(*) FROM flow_runs`).Scan(&n).Error; err != nil || n != 0 {
		t.Fatalf("rollback failed n=%d err=%v", n, err)
	}
}

func TestFlowV2NarrowRoleUsageAndCompletion(t *testing.T) {
	admin := flowV2TestAdmin(t)
	db := flowV2TestDatabase(t, admin)
	ctx := context.Background()
	if err := EnsureFlowV2Schema(ctx, db); err != nil {
		t.Fatal(err)
	}
	for _, sql := range []string{
		`CREATE TABLE tenants(id text PRIMARY KEY,max_storage_bytes bigint NOT NULL DEFAULT 0,daily_tokens bigint NOT NULL DEFAULT 0)`,
		`CREATE TABLE tenant_storage(tenant_id text PRIMARY KEY,reserved bigint NOT NULL DEFAULT 0)`,
		`CREATE TABLE tenant_usage_daily(tenant_id text,day text,tokens bigint NOT NULL,PRIMARY KEY(tenant_id,day))`} {
		if err := db.Exec(sql).Error; err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now().UTC()
	f := FlowRun{ID: "f_test", TenantID: "t1", UserID: "u1", WorkspaceID: "w1", SourceSessionID: "s1", SourceRunID: "r1", CreateIdempotencyKey: "create", Goal: "g", Status: FlowStatusRunning, Script: "x", ArgsJSON: "{}", AllowAgents: "[]", RecoveryRoot: "f_test", CreatedAt: now, UpdatedAt: now}
	if err := db.Create(&f).Error; err != nil {
		t.Fatal(err)
	}
	e := FlowExecution{ID: "e_test", FlowID: f.ID, AttemptNo: 1, Status: FlowExecutionRunning, Script: "x", ArgsJSON: "{}", ScriptSHA256: strings.Repeat("a", 64), RootPIDsJSON: "[]", StartedAt: &now, CreatedAt: now, UpdatedAt: now}
	if err := db.Create(&e).Error; err != nil {
		t.Fatal(err)
	}
	callID := "call_test"
	c := FlowAgentCall{ID: callID, ExecutionID: e.ID, FlowID: f.ID, TenantID: f.TenantID, Status: FlowCallRunning, AgentSnapshotJSON: "{}", PGRoleName: flowCallRoleName(callID), CreatedAt: now, UpdatedAt: now}
	if err := db.Create(&c).Error; err != nil {
		t.Fatal(err)
	}
	r := FlowReservation{ID: "res_test", CallID: c.ID, TenantID: f.TenantID, ExecutionID: e.ID, ReservedBytes: 1024, CreatedAt: now}
	if err := db.Create(&r).Error; err != nil {
		t.Fatal(err)
	}
	// 与出生事务一致：建预留必须同步累加执行的预留/占用字节，否则 release 时 CHECK 会把负数拦下。
	if err := db.Exec(`UPDATE flow_executions SET storage_reserved_bytes=storage_reserved_bytes+1024, storage_allocated_bytes=storage_allocated_bytes+1024 WHERE id='e_test'`).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Exec(`INSERT INTO tenant_storage VALUES('t1',1024)`).Error; err != nil {
		t.Fatal(err)
	}
	signer, err := NewFlowHMACReceiptSigner("key_test")
	if err != nil {
		t.Fatal(err)
	}
	// 库内保留 64 字符 hex 文本；Go signer 与 SQL 验签都必须先解码成 32 字节密钥。
	key := FlowModelUsageKey{KeyID: signer.KeyID(), TenantID: f.TenantID, DriverInstanceID: "driver_test", SecretBytea: []byte(signer.SecretHex), CreatedAt: now.Add(-time.Minute), ExpiresAt: now.Add(time.Hour)}
	if err := db.Create(&key).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&e).Update("driver_instance_id", key.DriverInstanceID).Error; err != nil {
		t.Fatal(err)
	}
	password := base64.RawURLEncoding.EncodeToString(randomBytes(t, 24))
	// 角色本身是集群全局的，但 restrict 的 REVOKE/GRANT 落在 current_database()。
	// 子代理连的是本测试库，建删必须走 db，否则 GRANT 授到 admin 库、子代理必然 42501。
	if err := CreateFlowV2CallRole(ctx, db, c.ID, password); err != nil {
		t.Fatal(err)
	}
	defer DropFlowV2CallRole(ctx, db, c.ID)
	workspaceRoot := "/workspace/tenants/t1/workspaces/w1"
	child := openFlowV2ChildDB(t, db, c.PGRoleName, password)
	// 子角色可改 GUC，但 bootstrap、路径边界与锁键必须只认数据库绑定根。
	setFlowV2ChildSession(t, child, c.ID, "/tmp/forged")
	assertFlowV2SQLState(t, child.Exec(`SELECT flow_private.flow_bootstrap()`).Error, "42501")
	assertFlowV2SQLState(t, child.Exec(`SELECT flow_private.flow_file_lock($1,'content/a.txt')`, c.ID).Error, "42501")
	if err := BindFlowV2CallWorkspaceRoot(ctx, db, c.ID, workspaceRoot); err != nil {
		t.Fatal(err)
	}
	if err := BindFlowV2CallWorkspaceRoot(ctx, db, c.ID, workspaceRoot); err != nil {
		t.Fatalf("idempotent root bind: %v", err)
	}
	for _, badRoot := range []string{"/tmp/forged", "/workspace/tenants/t1/workspaces/w2", workspaceRoot + "/", "/workspace/tenants/t1/workspaces/../w1"} {
		assertFlowV2SQLState(t, BindFlowV2CallWorkspaceRoot(ctx, db, c.ID, badRoot), "22023")
	}
	assertFlowV2SQLState(t, BindFlowV2CallWorkspaceRoot(ctx, db, c.ID, "/other/tenants/t1/workspaces/w1"), "23505")
	var row map[string]any
	if err := child.Raw(`SELECT flow_private.flow_bootstrap()`).Scan(&row).Error; err != nil {
		t.Fatal(err)
	}
	// 单列 jsonb 会被 GORM 扫成挂在列名下的 string，先取列值再解。
	payload, ok := row["flow_bootstrap"].(string)
	if !ok {
		t.Fatalf("bootstrap column type %T", row["flow_bootstrap"])
	}
	var bootstrap map[string]any
	if err := json.Unmarshal([]byte(payload), &bootstrap); err != nil {
		t.Fatal(err)
	}
	if bootstrap["callId"] != c.ID || bootstrap["workspaceRoot"] != workspaceRoot ||
		bootstrap["contentRoot"] != workspaceRoot+"/content" ||
		bootstrap["callRoot"] != workspaceRoot+"/runtime/flows/f_test/e_test/calls/call_test" {
		t.Fatalf("bootstrap=%v", bootstrap)
	}
	for _, statement := range []string{
		`SELECT * FROM public.flow_runs`,
		`INSERT INTO public.flow_runs DEFAULT VALUES`,
		`UPDATE public.flow_runs SET goal='x' WHERE false`,
		`DELETE FROM public.flow_runs WHERE false`,
		`SELECT * FROM public.flow_model_usage_keys`,
		`SELECT * FROM flow_private.flow_call_workspace_roots`,
	} {
		assertFlowV2SQLState(t, child.Exec(statement).Error, "42501")
	}
	for _, statement := range []string{
		`CREATE SCHEMA child_rejected`,
		`CREATE TABLE public.child_rejected(id integer)`,
		`CREATE VIEW public.child_rejected_view AS SELECT 1`,
		`CREATE FUNCTION public.child_rejected_fn() RETURNS integer LANGUAGE sql AS 'SELECT 1'`,
		`CREATE TEMP TABLE child_rejected_temp(id integer)`,
	} {
		assertFlowV2SQLState(t, child.Exec(statement).Error, "42501")
	}
	if err := db.Exec(`CREATE SEQUENCE flow_v2_child_sequence`).Error; err != nil {
		t.Fatal(err)
	}
	assertFlowV2SQLState(t, child.Exec(`SELECT nextval('flow_v2_child_sequence')`).Error, "42501")
	for _, function := range flowV2AdvisoryFunctions {
		var allowed bool
		if err := child.Raw(`SELECT has_function_privilege(current_user, ?, 'EXECUTE')`, "pg_catalog."+function).Scan(&allowed).Error; err != nil {
			t.Fatal(err)
		}
		if allowed {
			t.Fatalf("child role unexpectedly may execute %s", function)
		}
	}
	for _, statement := range []string{
		`SELECT pg_advisory_lock(1)`,
		`SELECT pg_try_advisory_lock(1)`,
		`SELECT pg_try_advisory_lock(1,2)`,
		`SELECT pg_try_advisory_xact_lock(1)`,
		`SELECT pg_try_advisory_xact_lock_shared(1,2)`,
		`SELECT pg_advisory_unlock(1)`,
	} {
		// 这些语句若意外获得权限，阻塞式 lock/unlock 会挂住测试；因此先由上面的
		// has_function_privilege 对完整函数族断言，再实际执行非阻塞/解锁变体。
		if strings.Contains(statement, "pg_advisory_lock(1)") {
			continue
		}
		assertFlowV2SQLState(t, child.Exec(statement).Error, "42501")
	}
	assertFlowV2SQLState(t, child.Exec(`SELECT flow_private.flow_bind_call_workspace_root($1,$2)`, c.ID, "/tmp/forged").Error, "42501")
	for _, badPath := range []string{
		"/tmp/forged/content/a.txt",
		"/workspace/tenants/t1/workspaces/w2/content/a.txt",
		"runtime/flows/f_test/e_test/calls/neighbor/result.json",
		"content/../escape.txt",
		"content//a.txt",
		"content/",
	} {
		err := child.Exec(`SELECT flow_private.flow_file_lock($1,$2)`, c.ID, badPath).Error
		want := "42501"
		if strings.Contains(badPath, "..") || strings.Contains(badPath, "//") || strings.HasSuffix(badPath, "/") {
			want = "22023"
		}
		assertFlowV2SQLState(t, err, want)
	}
	var locked bool
	if err := child.Raw(`SELECT flow_private.flow_file_lock($1,$2)`, c.ID, workspaceRoot+"/content/a.txt").Scan(&locked).Error; err != nil || !locked {
		t.Fatalf("absolute lock=%v err=%v", locked, err)
	}
	if err := child.Raw(`SELECT flow_private.flow_file_unlock($1,$2)`, c.ID, "content/a.txt").Scan(&locked).Error; err != nil || !locked {
		t.Fatalf("unlock=%v err=%v", locked, err)
	}
	if err := child.Raw(`SELECT flow_private.flow_file_lock($1,'content/a.txt')`, c.ID).Scan(&locked).Error; err != nil || !locked {
		t.Fatalf("lock=%v err=%v", locked, err)
	}
	if err := child.Raw(`SELECT flow_private.flow_file_unlock($1,'content/a.txt')`, c.ID).Scan(&locked).Error; err != nil || !locked {
		t.Fatalf("unlock=%v err=%v", locked, err)
	}
	if err := child.Raw(`SELECT flow_private.flow_consume_call_storage($1,10)`, c.ID).Scan(&locked).Error; err != nil || !locked {
		t.Fatalf("consume=%v err=%v", locked, err)
	}
	// 直接使用生产 Go signer 生成回执与签名，由真实子代理角色调用 SQL 验签。
	// 这能抓住 SQL 把 hex 文本的 64 个 ASCII 字节误当作 HMAC 密钥的回归。
	receipt, err := NewFlowModelUsageReceipt(f.TenantID, c.ID, "m", 1, 7, 5, true, "p1", now)
	if err != nil {
		t.Fatal(err)
	}
	sig, err := signer.Sign(receipt)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(receipt)
	if err != nil {
		t.Fatal(err)
	}
	var result string
	if err := child.Raw(`SELECT flow_private.flow_record_model_receipt($1,$2::jsonb,NULL::jsonb,$3)`, c.ID, string(raw), sig).Scan(&result).Error; err != nil || result != "accepted" {
		t.Fatalf("Go-signed receipt=%q err=%v", result, err)
	}
	tamperedSig := []byte(sig)
	tamperedSig[0] ^= 1
	assertFlowV2SQLState(t, child.Exec(`SELECT flow_private.flow_record_model_receipt($1,$2::jsonb,NULL::jsonb,$3)`,
		c.ID, string(raw), base64.StdEncoding.EncodeToString(tamperedSig)).Error, "42501")
	if err := child.Raw(`SELECT flow_private.flow_record_model_receipt($1,$2::jsonb,NULL::jsonb,$3)`, c.ID, string(raw), sig).Scan(&result).Error; err != nil || result != "duplicate" {
		t.Fatalf("duplicate=%q err=%v", result, err)
	}
	var tokens int64
	if err := db.Raw(`SELECT tokens FROM tenant_usage_daily WHERE tenant_id='t1'`).Scan(&tokens).Error; err != nil || tokens != 12 {
		t.Fatalf("usage=%d err=%v", tokens, err)
	}
	// 单列 jsonb 经 GORM 扫成挂在列名下的 string；统一在此解包。
	completed := flowV2SingleJSON(t, child, `SELECT flow_private.flow_complete_call($1,'succeeded',$2,$3,10,'','')`, c.ID, "runtime/flows/f_test/e_test/calls/call_test/result.json", strings.Repeat("b", 64))
	if completed["status"] != FlowCallSucceeded {
		t.Fatalf("complete=%v", completed)
	}
	idempotent := flowV2SingleJSON(t, child, `SELECT flow_private.flow_complete_call($1,'succeeded',$2,$3,10,'','')`, c.ID, "runtime/flows/f_test/e_test/calls/call_test/result.json", strings.Repeat("b", 64))
	if idempotent["status"] != FlowCallSucceeded {
		t.Fatalf("idempotent complete=%v err=%v", idempotent, child.Error)
	}
	assertFlowV2SQLState(t, child.Exec(`SELECT flow_private.flow_complete_call($1,'failed',$2,$3,10,'conflict','changed')`, c.ID, "runtime/flows/f_test/e_test/calls/call_test/result.json", strings.Repeat("b", 64)).Error, "23505")
	var reserved int64
	if err := db.Raw(`SELECT reserved FROM tenant_storage WHERE tenant_id='t1'`).Scan(&reserved).Error; err != nil || reserved != 0 {
		t.Fatalf("release reserved=%d err=%v", reserved, err)
	}
	var beating bool
	if err := child.Raw(`SELECT flow_private.flow_heartbeat($1,'late',0,'')`, c.ID).Scan(&beating).Error; err != nil || beating {
		t.Fatalf("terminal heartbeat=%v err=%v", beating, err)
	}

	failedID := "call_failed"
	failed := FlowAgentCall{ID: failedID, ExecutionID: e.ID, FlowID: f.ID, TenantID: f.TenantID, Status: FlowCallRunning, CallSeq: 2,
		AgentSnapshotJSON: "{}", PGRoleName: flowCallRoleName(failedID), CreatedAt: now, UpdatedAt: now}
	if err := db.Create(&failed).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&FlowReservation{ID: "res_failed", CallID: failed.ID, TenantID: f.TenantID, ExecutionID: e.ID,
		ReservedBytes: 1024, CreatedAt: now}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Exec(`UPDATE flow_executions SET storage_reserved_bytes=storage_reserved_bytes+1024, storage_allocated_bytes=storage_allocated_bytes+1024 WHERE id='e_test'`).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Exec(`UPDATE tenant_storage SET reserved=1024 WHERE tenant_id='t1'`).Error; err != nil {
		t.Fatal(err)
	}
	failedPassword := base64.RawURLEncoding.EncodeToString(randomBytes(t, 24))
	if err := CreateFlowV2CallRole(ctx, db, failedID, failedPassword); err != nil {
		t.Fatal(err)
	}
	defer DropFlowV2CallRole(ctx, db, failedID)
	if err := BindFlowV2CallWorkspaceRoot(ctx, db, failedID, workspaceRoot); err != nil {
		t.Fatal(err)
	}
	failedChild := openFlowV2ChildDB(t, db, failed.PGRoleName, failedPassword)
	setFlowV2ChildSession(t, failedChild, failedID, "/tmp/forged")
	for i := 0; i < 2; i++ {
		completion := flowV2SingleJSON(t, failedChild, `SELECT flow_private.flow_complete_call($1,'failed','','',0,'agent_failed','synthetic failure')`, failedID)
		if completion["status"] != FlowCallFailed {
			t.Fatalf("failed complete[%d]=%v", i, completion)
		}
	}
	if err := db.Raw(`SELECT reserved FROM tenant_storage WHERE tenant_id='t1'`).Scan(&reserved).Error; err != nil || reserved != 0 {
		t.Fatalf("failed release reserved=%d err=%v", reserved, err)
	}
}

func TestFlowV2DatabaseDefaultsAndAdminPreflight(t *testing.T) {
	admin := flowV2TestAdmin(t)
	db := flowV2TestDatabase(t, admin)
	ctx := context.Background()
	var database string
	if err := db.Raw(`SELECT current_database()`).Scan(&database).Error; err != nil {
		t.Fatal(err)
	}
	quotedDatabase := `"` + strings.ReplaceAll(database, `"`, `""`) + `"`
	// 角色是集群全局的；上一轮测试中途失败会留下同名角色挡住 CREATE ROLE。先清残留。
	for _, leftover := range []string{"flow_v2_explicit_peer", "flow_v2_public_default", "flow_v2_preflight_limited"} {
		if err := db.Exec(`DROP ROLE IF EXISTS ` + leftover).Error; err != nil {
			t.Fatalf("drop leftover role %s: %v", leftover, err)
		}
	}
	// Explicit grants are not PUBLIC defaults: Ensure must leave this role untouched.
	if err := db.Exec(`CREATE ROLE flow_v2_explicit_peer LOGIN PASSWORD 'peer-password'`).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Exec(`GRANT CREATE, TEMPORARY ON DATABASE ` + quotedDatabase + ` TO flow_v2_explicit_peer`).Error; err != nil {
		t.Fatal(err)
	}
	if err := EnsureFlowV2Schema(ctx, db); err != nil {
		t.Fatal(err)
	}
	if err := PreflightFlowV2RoleAdmin(ctx, db); err != nil {
		t.Fatalf("owner preflight: %v", err)
	}
	var explicitCreate, explicitTemp, publicCreate, publicTemp bool
	if err := db.Raw(`SELECT has_database_privilege('flow_v2_explicit_peer',current_database(),'CREATE'),
	  has_database_privilege('flow_v2_explicit_peer',current_database(),'TEMPORARY')`).Row().Scan(&explicitCreate, &explicitTemp); err != nil || !explicitCreate || !explicitTemp {
		t.Fatalf("explicit peer privileges create=%v temp=%v err=%v", explicitCreate, explicitTemp, err)
	}
	if err := db.Exec(`CREATE ROLE flow_v2_public_default LOGIN PASSWORD 'default-password'`).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Exec(`GRANT CONNECT ON DATABASE ` + quotedDatabase + ` TO flow_v2_public_default`).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Raw(`SELECT has_database_privilege('flow_v2_public_default',current_database(),'CREATE'),
	  has_database_privilege('flow_v2_public_default',current_database(),'TEMPORARY')`).Row().Scan(&publicCreate, &publicTemp); err != nil || publicCreate || publicTemp {
		t.Fatalf("PUBLIC defaults create=%v temp=%v err=%v", publicCreate, publicTemp, err)
	}
	publicChild := openFlowV2ChildDB(t, db, "flow_v2_public_default", "default-password")
	assertFlowV2SQLState(t, publicChild.Exec(`CREATE TEMP TABLE public_default_rejected(id integer)`).Error, "42501")
	if err := db.Exec(`CREATE ROLE flow_v2_preflight_limited LOGIN CREATEROLE PASSWORD 'limited-password'`).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Exec(`GRANT CONNECT ON DATABASE ` + quotedDatabase + ` TO flow_v2_preflight_limited`).Error; err != nil {
		t.Fatal(err)
	}
	limited := openFlowV2ChildDB(t, db, "flow_v2_preflight_limited", "limited-password")
	if err := PreflightFlowV2RoleAdmin(ctx, limited); err == nil || !strings.Contains(err.Error(), "database ownership") {
		t.Fatalf("limited admin preflight error=%v", err)
	}
	for _, child := range []*gorm.DB{publicChild, limited} {
		childSQL, err := child.DB()
		if err != nil {
			t.Fatal(err)
		}
		if err := childSQL.Close(); err != nil {
			t.Fatal(err)
		}
	}
	for _, role := range []string{"flow_v2_explicit_peer", "flow_v2_public_default", "flow_v2_preflight_limited"} {
		// 上面 GRANT 出去的库级 ACL 会挡 DROP ROLE，先收回再删。
		if err := db.Exec(`REVOKE ALL PRIVILEGES ON DATABASE ` + quotedDatabase + ` FROM ` + role).Error; err != nil {
			t.Fatal(err)
		}
		if err := db.Exec(`DROP ROLE ` + role).Error; err != nil {
			t.Fatal(err)
		}
	}
}

func TestFlowV2CallRoleConnectionLimit(t *testing.T) {
	admin := flowV2TestAdmin(t)
	db := flowV2TestDatabase(t, admin)
	ctx := context.Background()
	if err := EnsureFlowV2Schema(ctx, db); err != nil {
		t.Fatal(err)
	}
	callID := "call_connection_limit"
	password := base64.RawURLEncoding.EncodeToString(randomBytes(t, 24)) + `'\suffix`
	if err := CreateFlowV2CallRole(ctx, db, callID, password); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := DropFlowV2CallRole(ctx, db, callID); err != nil {
			t.Errorf("drop Flow call role: %v", err)
		}
	})
	cfg, err := pgx.ParseConfig(os.Getenv("TAKO_FLOW_V2_TEST_ADMIN_DSN"))
	if err != nil {
		t.Fatal(err)
	}
	var database string
	if err := db.Raw(`SELECT current_database()`).Scan(&database).Error; err != nil {
		t.Fatal(err)
	}
	cfg.Database = database
	cfg.User, cfg.Password = flowCallRoleName(callID), password
	var connections []*pgx.Conn
	defer func() {
		for _, connection := range connections {
			_ = connection.Close(context.Background())
		}
	}()
	for i := 0; i < 3; i++ {
		connection, err := pgx.ConnectConfig(ctx, cfg)
		if err != nil {
			t.Fatalf("connection %d: %v", i+1, err)
		}
		connections = append(connections, connection)
		if _, err := connection.Exec(ctx, `SELECT 1`); err != nil {
			t.Fatal(err)
		}
	}
	_, err = pgx.ConnectConfig(ctx, cfg)
	assertFlowV2SQLState(t, err, "53300")
}

func TestFlowV2CallRoleCatalogOperationsSerialize(t *testing.T) {
	admin := flowV2TestAdmin(t)
	db := flowV2TestDatabase(t, admin)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	if err := EnsureFlowV2Schema(ctx, db); err != nil {
		t.Fatal(err)
	}
	const workers = 8
	for i := 0; i < workers; i++ {
		callID := fmt.Sprintf("call_catalog_old_%d", i)
		if err := CreateFlowV2CallRole(ctx, db, callID, "catalog-test-password"); err != nil {
			t.Fatal(err)
		}
	}
	start := make(chan struct{})
	errs := make(chan error, workers*2)
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-start
			errs <- CreateFlowV2CallRole(ctx, db, fmt.Sprintf("call_catalog_new_%d", i), "catalog-test-password")
		}()
		go func() {
			defer wg.Done()
			<-start
			callID := fmt.Sprintf("call_catalog_old_%d", i)
			if err := DisableFlowV2CallRole(ctx, db, callID); err != nil {
				errs <- err
				return
			}
			errs <- DropFlowV2CallRole(ctx, db, callID)
		}()
	}
	close(start)
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Errorf("concurrent role catalog operation: %v", err)
		}
	}
	if t.Failed() {
		return
	}
	for i := 0; i < workers; i++ {
		for _, callID := range []string{fmt.Sprintf("call_catalog_old_%d", i), fmt.Sprintf("call_catalog_new_%d", i)} {
			role := flowCallRoleName(callID)
			var exists bool
			if err := db.Raw(`SELECT EXISTS(SELECT 1 FROM pg_roles WHERE rolname=?)`, role).Scan(&exists).Error; err != nil {
				t.Fatal(err)
			}
			want := strings.HasPrefix(callID, "call_catalog_new_")
			if exists != want {
				t.Errorf("role %s exists=%v want %v", role, exists, want)
			}
			if err := DropFlowV2CallRole(ctx, db, callID); err != nil {
				t.Errorf("drop role %s: %v", role, err)
			}
		}
	}
}

func TestFlowV2CallRoleCleanupRequiresClearanceAndRetries(t *testing.T) {
	admin := flowV2TestAdmin(t)
	db := flowV2TestDatabase(t, admin)
	ctx := context.Background()
	if err := EnsureFlowV2Schema(ctx, db); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	f := FlowRun{ID: "f_cleanup", TenantID: "t_cleanup", UserID: "u1", WorkspaceID: "w1", SourceSessionID: "s1", SourceRunID: "r1", CreateIdempotencyKey: "create", Goal: "g", Status: FlowStatusRunning, Script: "x", ArgsJSON: "{}", AllowAgents: "[]", RecoveryRoot: "f_cleanup", CreatedAt: now, UpdatedAt: now}
	if err := db.Create(&f).Error; err != nil {
		t.Fatal(err)
	}
	e := FlowExecution{ID: "e_cleanup", FlowID: f.ID, AttemptNo: 1, Status: FlowExecutionRunning, Script: "x", ArgsJSON: "{}", ScriptSHA256: strings.Repeat("a", 64), RootPIDsJSON: "[]", CreatedAt: now, UpdatedAt: now}
	if err := db.Create(&e).Error; err != nil {
		t.Fatal(err)
	}
	callID := "call_cleanup"
	c := FlowAgentCall{ID: callID, ExecutionID: e.ID, FlowID: f.ID, TenantID: f.TenantID, Status: FlowCallRunning, AgentSnapshotJSON: "{}", PGRoleName: flowCallRoleName(callID), CreatedAt: now, UpdatedAt: now}
	if err := db.Create(&c).Error; err != nil {
		t.Fatal(err)
	}
	password := base64.RawURLEncoding.EncodeToString(randomBytes(t, 24))
	if err := CreateFlowV2CallRole(ctx, db, callID, password); err != nil {
		t.Fatal(err)
	}
	defer DropFlowV2CallRole(ctx, db, callID)
	if err := CleanupFlowV2CallRole(ctx, db, callID, now); !errors.Is(err, ErrFlowV2StateConflict) {
		t.Fatalf("active role cleanup error=%v", err)
	}
	child := openFlowV2ChildDB(t, db, c.PGRoleName, password)
	cfg, err := pgx.ParseConfig(os.Getenv("TAKO_FLOW_V2_TEST_ADMIN_DSN"))
	if err != nil {
		t.Fatal(err)
	}
	var database string
	if err := db.Raw(`SELECT current_database()`).Scan(&database).Error; err != nil {
		t.Fatal(err)
	}
	cfg.Database = database
	cfg.User, cfg.Password = c.PGRoleName, password
	if err := child.Exec(`CREATE SCHEMA cleanup_rejected`).Error; err == nil {
		t.Fatal("child role unexpectedly retained CREATE privilege")
	}
	if err := child.Exec(`CREATE TEMP TABLE cleanup_rejected_temp(id integer)`).Error; err == nil {
		t.Fatal("child role unexpectedly retained TEMPORARY privilege")
	}
	if err := db.Exec(`CREATE SCHEMA cleanup_owned AUTHORIZATION "` + c.PGRoleName + `"`).Error; err != nil {
		t.Fatal(err)
	}
	finished := now.Add(time.Second)
	if err := db.Model(&FlowAgentCall{}).Where("id=?", callID).Updates(map[string]any{
		"status": FlowCallSucceeded, "finished_at": finished, "process_cleared_at": finished, "role_cleanup_after": now.Add(5 * time.Minute),
	}).Error; err != nil {
		t.Fatal(err)
	}
	if err := CleanupFlowV2CallRole(ctx, db, callID, now.Add(4*time.Minute)); err != nil {
		t.Fatal(err)
	}
	var roleExists bool
	if err := db.Raw(`SELECT EXISTS(SELECT 1 FROM pg_roles WHERE rolname=?)`, c.PGRoleName).Scan(&roleExists).Error; err != nil || !roleExists {
		t.Fatalf("role removed before retry time: exists=%v err=%v", roleExists, err)
	}
	attempt := now.Add(5 * time.Minute)
	if err := CleanupFlowV2CallRole(ctx, db, callID, attempt); err == nil {
		t.Fatal("cleanup unexpectedly succeeded while role still owned a schema")
	}
	var after time.Time
	if err := db.Raw(`SELECT role_cleanup_after FROM flow_agent_calls WHERE id=?`, callID).Scan(&after).Error; err != nil || !after.Equal(attempt.Add(5*time.Minute)) {
		t.Fatalf("retry=%s err=%v", after, err)
	}
	var sessions int
	if err := db.Raw(`SELECT count(*) FROM pg_stat_activity WHERE usename=?`, c.PGRoleName).Scan(&sessions).Error; err != nil || sessions != 0 {
		t.Fatalf("residual sessions=%d err=%v", sessions, err)
	}
	reconnect, reconnectErr := pgx.ConnectConfig(ctx, cfg)
	if reconnectErr == nil {
		_ = reconnect.Close(ctx)
		t.Fatal("disabled child role unexpectedly accepted a new connection")
	}
	if err := db.Exec(`DROP SCHEMA cleanup_owned`).Error; err != nil {
		t.Fatal(err)
	}
	if err := CleanupFlowV2CallRole(ctx, db, callID, attempt.Add(5*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if err := db.Raw(`SELECT EXISTS(SELECT 1 FROM pg_roles WHERE rolname=?)`, c.PGRoleName).Scan(&roleExists).Error; err != nil || roleExists {
		t.Fatalf("role remains after cleanup: exists=%v err=%v", roleExists, err)
	}
}

func TestFlowV2AcceptCallGroupBindsWorkspaceRootAndBootsChildRole(t *testing.T) {
	admin := flowV2TestAdmin(t)
	db := flowV2TestDatabase(t, admin)
	ctx := context.Background()
	if err := EnsureFlowV2Schema(ctx, db); err != nil {
		t.Fatal(err)
	}
	for _, sql := range []string{
		`CREATE TABLE tenants(id text PRIMARY KEY,max_storage_bytes bigint NOT NULL DEFAULT 0,daily_tokens bigint NOT NULL DEFAULT 0)`,
		`CREATE TABLE tenant_storage(tenant_id text PRIMARY KEY,reserved bigint NOT NULL DEFAULT 0)`,
		`CREATE TABLE tenant_usage_daily(tenant_id text,day text,tokens bigint NOT NULL,PRIMARY KEY(tenant_id,day))`} {
		if err := db.Exec(sql).Error; err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Exec(`INSERT INTO tenants(id,max_storage_bytes,daily_tokens) VALUES('t1',1073741824,0)`).Error; err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	f := FlowRun{ID: "f_test", TenantID: "t1", UserID: "u1", WorkspaceID: "w1", SourceSessionID: "s1", SourceRunID: "r1", CreateIdempotencyKey: "create", Goal: "g", Status: FlowStatusRunning, Script: "x", ArgsJSON: "{}", AllowAgents: `["coder"]`, RecoveryRoot: "f_test", CreatedAt: now, UpdatedAt: now}
	if err := db.Create(&f).Error; err != nil {
		t.Fatal(err)
	}
	workspaceRoot := filepath.Join(t.TempDir(), "tenants", "t1", "workspaces", "w1")
	flowRoot := strings.TrimSuffix(workspaceRoot, filepath.Join("tenants", "t1", "workspaces", "w1"))
	scriptHash := sha256.Sum256([]byte("x"))
	e := FlowExecution{ID: "e_test", FlowID: f.ID, AttemptNo: 1, Status: FlowExecutionRunning, Script: "x", ArgsJSON: "{}", ScriptSHA256: hex.EncodeToString(scriptHash[:]), BinaryBuildID: "build_test", DriverInstanceID: "driver_test", RootPIDsJSON: "[]", StartedAt: &now, CreatedAt: now, UpdatedAt: now}
	if err := db.Create(&e).Error; err != nil {
		t.Fatal(err)
	}
	var dbName string
	if err := db.Raw(`SELECT current_database()`).Scan(&dbName).Error; err != nil {
		t.Fatal(err)
	}
	adminCfg, err := pgx.ParseConfig(os.Getenv("TAKO_FLOW_V2_TEST_ADMIN_DSN"))
	if err != nil {
		t.Fatal(err)
	}
	childDSN := fmt.Sprintf("postgres://flowchild@%s:%d/%s?sslmode=disable", adminCfg.Host, adminCfg.Port, dbName)
	store, err := NewFlowDriverPGStore(&Store{db: db}, FlowDriverPGStoreConfig{
		WorkspaceRoot: flowRoot, ChildPGDSN: childDSN,
		FreezeAgent: func(context.Context, *gorm.DB, string, string, string) (string, string, error) {
			return `{"agent":"coder"}`, "m_test", nil
		},
		WorkspaceAllocatedSize: func(context.Context, string, string) (int64, error) { return 0, nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	exec := FlowDriverExecution{ID: e.ID, FlowID: f.ID, TenantID: f.TenantID, WorkspaceID: f.WorkspaceID,
		AttemptID: e.ID, BinaryBuildID: e.BinaryBuildID, DriverInstanceID: e.DriverInstanceID, DriverLeaseEpoch: e.DriverLeaseEpoch,
		Script: e.Script, ArgsJSON: json.RawMessage(e.ArgsJSON), ScriptSHA256: e.ScriptSHA256,
		WorkspaceRoot: workspaceRoot, RuntimePath: "runtime/flows/f_test/e_test",
		ExecutionRoot: filepath.Join(workspaceRoot, "runtime", "flows", "f_test", "e_test"),
		AllowAgents:   []string{"coder"}}
	calls, err := store.AcceptCallGroup(ctx, exec, []FlowDriverCallRequest{{Seq: 1, Agent: "coder", Key: "a", Prompt: "p"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(calls) != 1 || calls[0].Status != FlowCallQueued {
		t.Fatalf("calls=%+v", calls)
	}
	call := calls[0]
	var bound string
	if err := db.Raw(`SELECT flow_private.flow_call_workspace_root(?)`, call.ID).Scan(&bound).Error; err != nil {
		t.Fatal(err)
	}
	if bound != workspaceRoot {
		t.Fatalf("accepted call is not bound to the workspace root: got %q want %q", bound, workspaceRoot)
	}
	var roleExists bool
	if err := db.Raw(`SELECT EXISTS(SELECT 1 FROM pg_roles WHERE rolname=(SELECT pg_role_name FROM flow_agent_calls WHERE id=?))`, call.ID).Scan(&roleExists).Error; err != nil || !roleExists {
		t.Fatalf("call role missing: exists=%v err=%v", roleExists, err)
	}
	child, err := gorm.Open(postgres.Open(call.RoleDSN), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		sqlDB, _ := child.DB()
		if sqlDB != nil {
			_ = sqlDB.Close()
		}
		_ = DropFlowV2CallRole(ctx, db, call.ID)
	})
	if err := child.Exec(`SELECT set_config('tako.flow.call_id',$1,false)`, call.ID).Error; err != nil {
		t.Fatal(err)
	}
	// 单列 jsonb 经 GORM Scan 进 map 时嵌在列名下，直接 Scan []byte 会报 driver.Value 转换错。
	var row map[string]any
	if err := child.Raw(`SELECT flow_private.flow_bootstrap()`).Scan(&row).Error; err != nil {
		t.Fatalf("child bootstrap failed: %v", err)
	}
	// 单列 jsonb 会被 GORM 扫成挂在列名下的 string，先取列值再解。
	payload, ok := row["flow_bootstrap"].(string)
	if !ok {
		t.Fatalf("bootstrap column type %T", row["flow_bootstrap"])
	}
	var bootstrap map[string]any
	if err := json.Unmarshal([]byte(payload), &bootstrap); err != nil {
		t.Fatal(err)
	}
	if bootstrap["callId"] != call.ID || bootstrap["workspaceRoot"] != workspaceRoot {
		t.Fatalf("bootstrap=%v", bootstrap)
	}
	pending, err := store.AcceptCallGroup(ctx, exec, []FlowDriverCallRequest{{Seq: 2, Agent: "coder", Key: "b", Prompt: "p"}})
	if err != nil || len(pending) != 1 {
		t.Fatalf("pending call admission: calls=%+v err=%v", pending, err)
	}
	t.Cleanup(func() { _ = DropFlowV2CallRole(ctx, db, pending[0].ID) })
	if err := db.Model(&FlowAgentCall{}).Where("id=?", pending[0].ID).Update("cancel_requested_at", now).Error; err != nil {
		t.Fatal(err)
	}
	started, err := store.MarkCallRunning(ctx, e.ID, e.DriverLeaseEpoch, pending[0].ID)
	if err != nil || started {
		t.Fatalf("cancelled queued call was startable: started=%v err=%v", started, err)
	}
	started, err = store.MarkCallRunning(ctx, e.ID, e.DriverLeaseEpoch, call.ID)
	if err != nil || !started {
		t.Fatalf("queued call did not start: started=%v err=%v", started, err)
	}
	if err := db.Model(&FlowAgentCall{}).Where("id=?", call.ID).Update("cancel_requested_at", now).Error; err != nil {
		t.Fatal(err)
	}
	started, err = store.MarkCallRunning(ctx, e.ID, e.DriverLeaseEpoch, call.ID)
	if err != nil || started {
		t.Fatalf("running call was startable after cancellation: started=%v err=%v", started, err)
	}
	if err := store.RecordCallStarted(ctx, e.ID, e.DriverLeaseEpoch, call.ID, 4242, 4242, "start", "ticket"); !errors.Is(err, ErrFlowV2StateConflict) {
		t.Fatalf("cancelled process start error=%v", err)
	}
	var counted bool
	if err := db.Raw(`SELECT process_counted FROM flow_agent_calls WHERE id=?`, call.ID).Scan(&counted).Error; err != nil || counted {
		t.Fatalf("cancelled process was counted: counted=%v err=%v", counted, err)
	}
	if err := db.Model(&FlowRun{}).Where("id=?", f.ID).Updates(map[string]any{"status": FlowStatusStopping, "stop_intent": FlowStopRecover}).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := store.AcceptCallGroup(ctx, exec, []FlowDriverCallRequest{{Seq: 3, Agent: "coder", Key: "c", Prompt: "p"}}); !errors.Is(err, ErrFlowV2StateConflict) {
		t.Fatalf("stopping Flow accepted a new call: %v", err)
	}
}

func TestFlowV2CallWorkspaceRootResolvesPerCall(t *testing.T) {
	admin := flowV2TestAdmin(t)
	db := flowV2TestDatabase(t, admin)
	if err := EnsureFlowV2Schema(context.Background(), db); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	// 回归：flow_call_workspace_root 是 SQL 语言函数，参数名与列名同名时列名静默获胜，
	// 实参被忽略、WHERE 恒真、多行结果取第一行——第二个 call 会拿到第一个 call 的 root。
	// 两份绑定必须各回各的 root。
	binding := func(callID, root string) {
		t.Helper()
		if err := db.Exec(`SELECT flow_private.flow_bind_call_workspace_root($1,$2)`, callID, root).Error; err != nil {
			t.Fatal(err)
		}
	}
	rootOf := func(callID string) string {
		t.Helper()
		var bound string
		if err := db.Raw(`SELECT flow_private.flow_call_workspace_root(?)`, callID).Scan(&bound).Error; err != nil {
			t.Fatal(err)
		}
		return bound
	}
	var calls []struct {
		callID, flowID, workspaceID, root string
	}
	for i, suffix := range []string{"a", "b"} {
		f := FlowRun{ID: "f_root_" + suffix, TenantID: "t1", UserID: "u1", WorkspaceID: "w_root_" + suffix,
			SourceSessionID: SessionID("s" + suffix), SourceRunID: RunID("r" + suffix), CreateIdempotencyKey: "create_root_" + suffix,
			Goal: "g", Status: FlowStatusRunning, Script: "x", ArgsJSON: "{}", AllowAgents: `["coder"]`,
			RecoveryRoot: "f_root_" + suffix, CreatedAt: now, UpdatedAt: now}
		if err := db.Create(&f).Error; err != nil {
			t.Fatal(err)
		}
		scriptHash := sha256.Sum256([]byte("x"))
		e := FlowExecution{ID: "e_root_" + suffix, FlowID: f.ID, AttemptNo: 1, Status: FlowExecutionRunning,
			Script: "x", ArgsJSON: "{}", ScriptSHA256: hex.EncodeToString(scriptHash[:]), BinaryBuildID: "build_root_" + suffix,
			DriverInstanceID: "driver_root_" + suffix, RootPIDsJSON: "[]", StartedAt: &now, CreatedAt: now, UpdatedAt: now}
		if err := db.Create(&e).Error; err != nil {
			t.Fatal(err)
		}
		c := FlowAgentCall{ID: "fc_root_" + suffix, ExecutionID: e.ID, FlowID: f.ID, TenantID: f.TenantID,
			CallSeq: int32(i + 1), Status: FlowCallQueued, AgentSnapshotJSON: "{}", CreatedAt: now, UpdatedAt: now}
		if err := db.Create(&c).Error; err != nil {
			t.Fatal(err)
		}
		calls = append(calls, struct {
			callID, flowID, workspaceID, root string
		}{c.ID, f.ID, f.WorkspaceID, filepath.Join(t.TempDir(), "tenants", "t1", "workspaces", f.WorkspaceID)})
	}
	for _, c := range calls {
		binding(c.callID, c.root)
	}
	for _, c := range calls {
		if got := rootOf(c.callID); got != c.root {
			t.Fatalf("call %s resolved workspace root %q, want its own %q", c.callID, got, c.root)
		}
	}
	if rootOf(calls[0].callID) == rootOf(calls[1].callID) {
		t.Fatalf("distinct bindings collapsed to one root")
	}
}

func ExampleFlowHealth() {
	fmt.Println(FlowHealth(FlowStatusSucceeded, nil, time.Now())) // Output: normal
}
