package flow

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

//go:embed flow_v2_schema.sql
var flowV2SchemaSQL string

//go:embed flow_v2_role.sql
var flowV2RoleSQL string

// FlowV2SQL 是迁移执行用的完整字节序，便于隔离库验收与审查。
func FlowV2SQL() string { return flowV2SchemaSQL + "\n" + flowV2RoleSQL }

const (
	FlowV2ConfirmDiscardFlag = "confirm-discard-v1-flows"
	FlowV2SchemaVersion      = 1
)

type FlowV2SchemaState string

const (
	FlowV2SchemaAbsent  FlowV2SchemaState = "absent"
	FlowV2SchemaV1      FlowV2SchemaState = "v1"
	FlowV2SchemaV2      FlowV2SchemaState = "v2"
	FlowV2SchemaInvalid FlowV2SchemaState = "invalid"
)

type FlowV2DiscardCounts struct {
	TenantCount int64 `json:"tenantCount"`
	FlowCount   int64 `json:"flowCount"`
	StepCount   int64 `json:"stepCount"`
	EventCount  int64 `json:"eventCount"`
	CallCount   int64 `json:"callCount"`
	NotifyCount int64 `json:"notificationCount"`
}

type FlowV2Dependency struct {
	Kind       string
	SchemaName string
	ObjectName string
}

var (
	ErrFlowV2V1NeedsOfflineMigration = errors.New("flow v1 schema exists: run the offline migration; ordinary startup will not alter Flow data")
	ErrFlowV2SchemaInvalid           = errors.New("flow schema is incomplete or mixed v1/v2")
	ErrFlowV2DiscardNotConfirmed     = errors.New("nonempty v1 Flow tables require -" + FlowV2ConfirmDiscardFlag)
	ErrFlowV2ExternalDependency      = errors.New("flow v1 tables have dependencies outside the recognized Flow tables")
)

// FlowV2ChildFunctions 是唯一可授予某个 call 角色的函数白名单。
var FlowV2ChildFunctions = []string{
	"flow_bootstrap()",
	"flow_check_cancel(text)",
	"flow_record_model_receipt(text,jsonb,jsonb,text)",
	"flow_record_call_event(text,text,text,jsonb)",
	"flow_file_lock(text,text)",
	"flow_file_unlock(text,text)",
	"flow_consume_call_storage(text,bigint)",
	"flow_materialize_call_storage(text,bigint)",
	"flow_complete_call(text,text,text,text,bigint,text,text)",
	"flow_heartbeat(text,text,integer,text)",
}

// 离线迁移与普通启动共用同一把 DB advisory lock，跨副本互斥。
func flowV2DDLLockKey() int64 { return 0x666c6f775f7632 }

func flowV2TableExistsTx(tx *gorm.DB, name string) (bool, error) {
	var exists bool
	err := tx.Raw(`SELECT EXISTS (
	  SELECT 1 FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid=c.relnamespace
	  WHERE n.nspname='public' AND c.relname=? AND c.relkind IN ('r','p'))`, name).Scan(&exists).Error
	return exists, err
}

// InspectFlowV2Schema 只读分类，不迁移、不修复。
func InspectFlowV2Schema(ctx context.Context, db *gorm.DB) (FlowV2SchemaState, error) {
	tx := db.WithContext(ctx)
	runs, err := flowV2TableExistsTx(tx, "flow_runs")
	if err != nil {
		return FlowV2SchemaInvalid, err
	}
	executions, err := flowV2TableExistsTx(tx, "flow_executions")
	if err != nil {
		return FlowV2SchemaInvalid, err
	}
	steps, err := flowV2TableExistsTx(tx, "flow_steps")
	if err != nil {
		return FlowV2SchemaInvalid, err
	}
	if !runs && !executions {
		if steps {
			return FlowV2SchemaInvalid, nil
		}
		return FlowV2SchemaAbsent, nil
	}
	if executions && !steps {
		if err := validateFlowV2SchemaTx(tx); err != nil {
			return FlowV2SchemaInvalid, err
		}
		return FlowV2SchemaV2, nil
	}
	return FlowV2SchemaV1, nil
}

var flowV2RequiredTables = []string{
	"flow_runs", "flow_executions", "flow_agent_calls", "flow_call_reservations",
	"flow_model_receipts", "flow_model_usage_keys", "flow_events", "flow_driver_instances",
	"flow_draining_builds", "flow_network_leases", "flow_notifications",
	// flow_net_approvals 不在必含清单里：它是 95-flow-net-hitl 增量迁移的产物
	// （flowV2NetPolicyMigrationSQL，V2 判定通过后补建），放进来会让所有存量 v2 库
	// 被判成 Invalid，增量迁移永远跑不到它要迁的库上。
}

var flowV2RequiredColumns = map[string][]string{
	"flow_runs": {"id", "tenant_id", "user_id", "workspace_id", "source_session_id", "source_run_id",
		"create_idempotency_key", "goal", "status", "current_phase", "script", "args_json", "allow_agents",
		"recovery_of", "recovery_root", "recovery_depth", "handoff_flow_id", "chain_process_count",
		"chain_process_reserved", "stop_intent", "final_result", "final_result_path", "result_path",
		"publication_epoch", "result_publish_status", "result_publish_error", "error_code", "error_message",
		"settle_error_code", "settle_error_message", "last_execution_id", "deleted_at", "created_at", "updated_at",
		"started_at", "finished_at"},
	"flow_executions": {"id", "flow_id", "attempt_no", "status", "execution_kind", "script", "args_json",
		"script_sha256", "binary_build_id", "driver_instance_id", "driver_pid", "driver_process_start", "host_pid",
		"host_pgid", "host_process_start", "driver_lease_epoch", "driver_lease_until", "last_heartbeat_at",
		"driver_death_reported_at", "driver_death_reported_by", "host_clearance_attested_at",
		"host_clearance_attested_by", "host_clearance_reason", "root_cgroup", "driver_cgroup", "host_cgroup",
		"root_pids_json", "resource_json", "storage_reserved_bytes", "storage_allocated_bytes", "result_path",
		"result_sha256", "result_bytes", "created_at", "updated_at", "started_at", "finished_at", "error_code", "error_message"},
	"flow_agent_calls": {"id", "execution_id", "flow_id", "tenant_id", "call_seq", "key", "label", "phase",
		"agent_name", "prompt", "output_schema_json", "status", "pid", "pgid", "process_start", "cgroup",
		"network_namespace", "pg_role_name", "agent_snapshot_json", "process_counted", "db_network_subnet",
		"pg_relay_port", "model_rounds", "input_tokens", "output_tokens", "storage_used_bytes", "last_progress",
		"active_command_count", "active_command", "active_command_started_at", "active_command_output_path",
		"resource_json", "result_path", "result_sha256", "error_code", "error_message", "result_bytes",
		"cancel_requested_at", "cancel_reason", "kill_after", "storage_reservation_id", "process_cleared_at",
		"role_cleanup_after", "role_dropped_at", "created_at", "updated_at", "started_at", "finished_at"},
	"flow_call_reservations": {"id", "call_id", "tenant_id", "execution_id", "reserved_bytes", "materialized_bytes", "released_at", "created_at"},
	"flow_model_receipts":    {"receipt_id", "call_id", "tenant_id", "key_id", "round_no", "model", "input_tokens", "output_tokens", "usage_present", "payload_sha256", "provider_request_id", "finished_at"},
	"flow_model_usage_keys":  {"key_id", "tenant_id", "driver_instance_id", "secret_bytea", "created_at", "expires_at", "revoked_at"},
	"flow_events":            {"id", "flow_id", "execution_id", "call_id", "event_seq", "kind", "text", "payload", "created_at"},
	"flow_driver_instances":  {"instance_id", "binary_build_id", "host_id", "boot_id", "pid", "process_start", "owner_pid", "owner_process_start", "state", "started_at", "last_heartbeat_at", "ended_at", "released_at"},
	"flow_draining_builds":   {"binary_build_id", "requested_at", "drain_after", "force_after", "released_at"},
	"flow_network_leases":    {"call_id", "subnet", "created_at", "released_at"},
	"flow_notifications":     {"id", "tenant_id", "user_id", "workspace_id", "flow_id", "related_flow_id", "task_id", "execution_id", "kind", "status", "title", "created_at", "updated_at", "resolved_at"},
}

var flowV2RequiredFunctions = []string{
	"flow_bootstrap", "flow_check_cancel", "flow_record_model_receipt", "flow_record_call_event",
	"flow_file_lock", "flow_file_unlock", "flow_consume_call_storage", "flow_materialize_call_storage",
	"flow_complete_call", "flow_heartbeat", "flow_ingest_model_receipt",
}

func validateFlowV2SchemaTx(tx *gorm.DB) error {
	for _, table := range flowV2RequiredTables {
		var count int64
		if err := tx.Raw(`SELECT count(*) FROM information_schema.columns WHERE table_schema='public' AND table_name=?`, table).Scan(&count).Error; err != nil {
			return err
		}
		if count == 0 {
			return fmt.Errorf("%w: missing table %s", ErrFlowV2SchemaInvalid, table)
		}
		var columns []string
		if err := tx.Raw(`SELECT column_name FROM information_schema.columns WHERE table_schema='public' AND table_name=?`, table).Scan(&columns).Error; err != nil {
			return err
		}
		present := make(map[string]bool, len(columns))
		for _, c := range columns {
			present[c] = true
		}
		for _, required := range flowV2RequiredColumns[table] {
			if !present[required] {
				return fmt.Errorf("%w: missing %s.%s", ErrFlowV2SchemaInvalid, table, required)
			}
		}
	}
	var missing []string
	if err := tx.Raw(`SELECT p.proname FROM unnest(string_to_array(?, ',')) p(proname)
	  WHERE NOT EXISTS (SELECT 1 FROM pg_proc x JOIN pg_namespace n ON n.oid=x.pronamespace
	    WHERE n.nspname='flow_private' AND x.proname=p.proname)`, strings.Join(flowV2RequiredFunctions, ",")).Scan(&missing).Error; err != nil {
		return err
	}
	if len(missing) > 0 {
		return fmt.Errorf("%w: missing functions %s", ErrFlowV2SchemaInvalid, strings.Join(missing, ","))
	}
	return nil
}

func lockFlowV2RoleCatalogTx(tx *gorm.DB) error {
	// PostgreSQL role ACL changes touch cluster-wide catalog tuples even for different roles.
	return tx.Exec(`SELECT pg_advisory_xact_lock(hashtextextended(?,0))`, "flow-v2-role-catalog").Error
}

func restrictFlowV2DatabaseDefaults(tx *gorm.DB) error {
	var database, databaseOwner string
	if err := tx.Raw(`SELECT d.datname, pg_get_userbyid(d.datdba) FROM pg_catalog.pg_database AS d
	  WHERE d.datname = current_database()`).Row().Scan(&database, &databaseOwner); err != nil {
		return err
	}
	quotedDatabase := `"` + strings.ReplaceAll(database, `"`, `""`) + `"`
	quotedOwner := `"` + strings.ReplaceAll(databaseOwner, `"`, `""`) + `"`
	if err := tx.Exec(`REVOKE CREATE, TEMPORARY ON DATABASE ` + quotedDatabase + ` FROM PUBLIC`).Error; err != nil {
		return err
	}
	// 只收回 PUBLIC 默认权；其他角色已经显式拿到的 CREATE/TEMPORARY 不动。还给真正的
	// database owner，而不是当前执行迁移的 admin，避免 admin 与 owner 不是同一角色时误授。
	return tx.Exec(`GRANT CREATE, TEMPORARY ON DATABASE ` + quotedDatabase + ` TO ` + quotedOwner).Error
}

// BindFlowV2CallWorkspaceRoot 把 Driver 已从受信配置算出的项目绝对根绑定到 call。
// Driver 必须在受理 call 的同一事务内调用；子角色及其 custom GUC 无权写入或改写此绑定。
func BindFlowV2CallWorkspaceRoot(ctx context.Context, db *gorm.DB, callID, workspaceRoot string) error {
	if !validFlowCallID(callID) || !strings.HasPrefix(workspaceRoot, "/") {
		return errors.New("invalid Flow call workspace root input")
	}
	return db.WithContext(ctx).Exec(`SELECT flow_private.flow_bind_call_workspace_root(?,?)`, callID, workspaceRoot).Error
}

// PreflightFlowV2RoleAdmin 用真实 catalog 权限检查 admin DSN，不试建角色、不改对象。
// 入口在 Flow schema 就绪后调用；CREATEROLE 与 database/schema/object owner 可以分开，
// 但执行本仓迁移的角色必须同时满足这里列出的条件。
func PreflightFlowV2RoleAdmin(ctx context.Context, db *gorm.DB) error {
	tx := db.WithContext(ctx)
	var canCreateRole, ownsDatabase, ownsPublicSchema, ownsPrivateSchema bool
	if err := tx.Raw(`SELECT r.rolsuper OR r.rolcreaterole,
	  r.rolsuper OR pg_get_userbyid(d.datdba) = current_user,
	  r.rolsuper OR pg_has_role(current_user, p.nspowner, 'MEMBER'),
	  r.rolsuper OR pg_has_role(current_user, f.nspowner, 'MEMBER')
	  FROM pg_catalog.pg_roles AS r
	  CROSS JOIN pg_catalog.pg_database AS d
	  CROSS JOIN pg_catalog.pg_namespace AS p
	  CROSS JOIN pg_catalog.pg_namespace AS f
	  WHERE r.rolname=current_user AND d.datname=current_database()
	    AND p.nspname='public' AND f.nspname='flow_private'`).Row().Scan(
		&canCreateRole, &ownsDatabase, &ownsPublicSchema, &ownsPrivateSchema); err != nil {
		return fmt.Errorf("flow v2 role admin preflight: %w", err)
	}
	var missing []string
	if !canCreateRole {
		missing = append(missing, "CREATEROLE")
	}
	if !ownsDatabase {
		missing = append(missing, "database ownership (required to revoke PUBLIC CREATE/TEMPORARY)")
	}
	if !ownsPublicSchema {
		missing = append(missing, "public schema ownership")
	}
	if !ownsPrivateSchema {
		missing = append(missing, "flow_private schema ownership")
	}
	tables := append([]string{}, flowV2RequiredTables...)
	tables = append(tables, "flow_call_workspace_roots")
	for _, table := range tables {
		schema := "public"
		if table == "flow_call_workspace_roots" {
			schema = "flow_private"
		}
		var owned bool
		if err := tx.Raw(`SELECT r.rolsuper OR pg_has_role(current_user,c.relowner,'MEMBER')
		  FROM pg_catalog.pg_roles AS r CROSS JOIN pg_catalog.pg_class AS c
		  JOIN pg_catalog.pg_namespace AS n ON n.oid=c.relnamespace
		  WHERE r.rolname=current_user AND n.nspname=? AND c.relname=?`, schema, table).Scan(&owned).Error; err != nil {
			return fmt.Errorf("flow v2 role admin preflight: %w", err)
		}
		if !owned {
			missing = append(missing, schema+"."+table+" ownership")
		}
	}
	for _, table := range []string{"tenant_storage", "tenant_usage_daily"} {
		exists, err := flowV2TableExistsTx(tx, table)
		if err != nil {
			return fmt.Errorf("flow v2 role admin preflight: %w", err)
		}
		if !exists {
			continue
		}
		var owned bool
		if err := tx.Raw(`SELECT r.rolsuper OR pg_has_role(current_user,c.relowner,'MEMBER')
		  FROM pg_catalog.pg_roles AS r CROSS JOIN pg_catalog.pg_class AS c
		  JOIN pg_catalog.pg_namespace AS n ON n.oid=c.relnamespace
		  WHERE r.rolname=current_user AND n.nspname='public' AND c.relname=?`, table).Scan(&owned).Error; err != nil {
			return fmt.Errorf("flow v2 role admin preflight: %w", err)
		}
		if !owned {
			missing = append(missing, "public."+table+" ownership")
		}
	}
	functions := append([]string{}, flowV2RequiredFunctions...)
	functions = append(functions, "flow_bind_call_workspace_root", "flow_call_workspace_root", "flow_validate_path",
		"flow_next_event_seq", "flow_release_storage", "flow_lock_path", "flow_hmac_sha256", "flow_authorized_call")
	for _, function := range functions {
		var owned bool
		if err := tx.Raw(`SELECT r.rolsuper OR pg_has_role(current_user,p.proowner,'MEMBER')
		  FROM pg_catalog.pg_roles AS r CROSS JOIN pg_catalog.pg_proc AS p
		  JOIN pg_catalog.pg_namespace AS n ON n.oid=p.pronamespace
		  WHERE r.rolname=current_user AND n.nspname='flow_private' AND p.proname=?`, function).Scan(&owned).Error; err != nil {
			return fmt.Errorf("flow v2 role admin preflight: %w", err)
		}
		if !owned {
			missing = append(missing, "flow_private."+function+" ownership")
		}
	}
	for _, function := range flowV2AdvisoryFunctions {
		var publicExecute bool
		if err := tx.Raw(`SELECT EXISTS (
		  SELECT 1 FROM pg_catalog.pg_proc AS p
		  CROSS JOIN LATERAL pg_catalog.aclexplode(coalesce(p.proacl,pg_catalog.acldefault('f',p.proowner))) AS a
		  WHERE p.oid = ?::pg_catalog.regprocedure AND a.grantee=0 AND a.privilege_type='EXECUTE')`,
			"pg_catalog."+function).Scan(&publicExecute).Error; err != nil {
			return fmt.Errorf("flow v2 role admin preflight: %w", err)
		}
		if publicExecute {
			missing = append(missing, "PUBLIC EXECUTE revoked on pg_catalog."+function)
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("flow v2 role admin preflight: missing %s", strings.Join(missing, ", "))
	}
	return nil
}

var flowV2AdvisoryFunctions = []string{
	"pg_advisory_lock(bigint)", "pg_advisory_lock(integer,integer)",
	"pg_advisory_xact_lock(bigint)", "pg_advisory_xact_lock(integer,integer)",
	"pg_advisory_xact_lock_shared(bigint)", "pg_advisory_xact_lock_shared(integer,integer)",
	"pg_advisory_unlock(bigint)", "pg_advisory_unlock(integer,integer)",
	"pg_advisory_unlock_shared(bigint)", "pg_advisory_unlock_shared(integer,integer)",
	"pg_try_advisory_lock(bigint)", "pg_try_advisory_lock(integer,integer)",
	"pg_try_advisory_xact_lock(bigint)", "pg_try_advisory_xact_lock(integer,integer)",
	"pg_try_advisory_xact_lock_shared(bigint)", "pg_try_advisory_xact_lock_shared(integer,integer)",
}

func restrictFlowV2CallRolePrivilegesTx(tx *gorm.DB, role string) error {
	quotedRole := `"` + strings.ReplaceAll(role, `"`, `""`) + `"`
	var database string
	if err := tx.Raw(`SELECT current_database()`).Scan(&database).Error; err != nil {
		return err
	}
	quotedDatabase := `"` + strings.ReplaceAll(database, `"`, `""`) + `"`
	for _, statement := range []string{
		`REVOKE ALL PRIVILEGES ON DATABASE ` + quotedDatabase + ` FROM ` + quotedRole,
		`REVOKE CREATE, TEMPORARY ON DATABASE ` + quotedDatabase + ` FROM ` + quotedRole,
		`REVOKE ALL ON SCHEMA public FROM ` + quotedRole,
		`REVOKE ALL ON ALL TABLES IN SCHEMA public FROM ` + quotedRole,
		`REVOKE ALL ON ALL SEQUENCES IN SCHEMA public FROM ` + quotedRole,
	} {
		if err := tx.Exec(statement).Error; err != nil {
			return err
		}
	}
	for _, function := range flowV2AdvisoryFunctions {
		if err := tx.Exec(`REVOKE EXECUTE ON FUNCTION pg_catalog.` + function + ` FROM ` + quotedRole).Error; err != nil {
			return err
		}
	}
	if err := tx.Exec(`GRANT USAGE ON SCHEMA flow_private TO ` + quotedRole).Error; err != nil {
		return err
	}
	for _, function := range FlowV2ChildFunctions {
		if err := tx.Exec(`GRANT EXECUTE ON FUNCTION flow_private.` + function + ` TO ` + quotedRole).Error; err != nil {
			return err
		}
	}
	return nil
}

func hardenFlowV2CallRolesTx(tx *gorm.DB) error {
	var roles []string
	if err := tx.Raw(`SELECT DISTINCT c.pg_role_name FROM public.flow_agent_calls AS c
	  JOIN pg_catalog.pg_roles AS r ON r.rolname=c.pg_role_name
	  WHERE c.pg_role_name<>''`).Scan(&roles).Error; err != nil {
		return err
	}
	for _, role := range roles {
		if err := restrictFlowV2CallRolePrivilegesTx(tx, role); err != nil {
			return fmt.Errorf("harden Flow call role %s: %w", role, err)
		}
	}
	return nil
}

const flowV2CallExecutionConstraintMigrationSQL = `DO $$
BEGIN
  IF EXISTS (
    SELECT 1 FROM pg_constraint
    WHERE conrelid = 'flow_agent_calls'::regclass
      AND conname = 'flow_agent_calls_exec_flow_unique'
  ) THEN
    ALTER TABLE flow_agent_calls DROP CONSTRAINT flow_agent_calls_execution_fk;
    ALTER TABLE flow_agent_calls DROP CONSTRAINT flow_agent_calls_exec_flow_unique;
    ALTER TABLE flow_agent_calls
      ADD CONSTRAINT flow_agent_calls_execution_fk FOREIGN KEY (execution_id)
      REFERENCES flow_executions(id) ON DELETE RESTRICT;
  END IF;
END
$$;`

// flowV2NetPolicyMigrationSQL 是 95-flow-net-hitl 的纯增量迁移（普通启动可执行）：
// flow_runs 加 net_policy 列（存量行落默认 autonomous）、补 CHECK；flow_net_approvals 建表
// 与部分唯一索引。全部 IF NOT EXISTS，幂等可重放；只加列加表，不改任何既有列。
const flowV2NetPolicyMigrationSQL = `ALTER TABLE flow_runs ADD COLUMN IF NOT EXISTS net_policy text NOT NULL DEFAULT 'autonomous';
DO $$
BEGIN
  IF NOT EXISTS (SELECT 1 FROM pg_constraint WHERE conname = 'flow_runs_net_policy_ck'
    AND conrelid = 'public.flow_runs'::regclass) THEN
    ALTER TABLE flow_runs ADD CONSTRAINT flow_runs_net_policy_ck CHECK (net_policy IN ('full','autonomous','ask_each'));
  END IF;
END $$;
CREATE TABLE IF NOT EXISTS flow_net_approvals (
  id text PRIMARY KEY,
  tenant_id text NOT NULL,
  session_id text NOT NULL,
  flow_id text NOT NULL,
  call_id text NOT NULL,
  agent_name text NOT NULL DEFAULT '',
  policy text NOT NULL,
  status text NOT NULL DEFAULT 'pending',
  created_at timestamptz NOT NULL DEFAULT now(),
  decided_at timestamptz,
  CONSTRAINT flow_net_approvals_policy_ck CHECK (policy IN ('autonomous','ask_each')),
  CONSTRAINT flow_net_approvals_status_ck CHECK (status IN ('pending','approved','denied')),
  CONSTRAINT flow_net_approvals_decided_ck CHECK ((status = 'pending') = (decided_at IS NULL))
);
CREATE UNIQUE INDEX IF NOT EXISTS flow_net_approvals_pending_unique
  ON flow_net_approvals(session_id, call_id) WHERE status = 'pending';
CREATE INDEX IF NOT EXISTS flow_net_approvals_session_idx
  ON flow_net_approvals(tenant_id, session_id, status, created_at);`

// EnsureFlowV2Schema 是普通启动入口。空库可直建；发现 v1/不完整 schema 一律拒绝，不删数据。
// flowSchemaLockKey 是 flow schema 启动期变更的跨副本互斥键（"flow_ddl"）：
// 拆包第 1 拆 D-G 的新增安全网——原实现里 handoff 迁移蹭 core 启动 DDL 锁的事务，
// 上移到 flow.MigrateSchema 后自带同形 advisory lock。
const flowSchemaLockKey int64 = 0x666c6f775f64646c

// MigrateSchema 建/升 flow 族 schema（拆包第 1 拆 D-G：组合根在 core 迁移完成后调用）。
// 顺序与拆包前一致：先在事务 advisory lock 内补 Task↔Flow 横切字段，再 Ensure v2 schema。
func MigrateSchema(ctx context.Context, db *gorm.DB) error {
	if err := db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Exec(`SELECT pg_advisory_xact_lock(?)`, flowSchemaLockKey).Error; err != nil {
			return err
		}
		return migrateFlowHandoffSchema(tx)
	}); err != nil {
		return err
	}
	return EnsureFlowV2Schema(ctx, db)
}

func EnsureFlowV2Schema(ctx context.Context, db *gorm.DB) error {
	return db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Exec(`SELECT pg_advisory_xact_lock(?)`, flowV2DDLLockKey()).Error; err != nil {
			return err
		}
		if err := lockFlowV2RoleCatalogTx(tx); err != nil {
			return err
		}
		if err := restrictFlowV2DatabaseDefaults(tx); err != nil {
			return err
		}
		state, err := InspectFlowV2Schema(ctx, tx)
		if err != nil {
			return err
		}
		switch state {
		case FlowV2SchemaAbsent:
			if err := tx.Exec(FlowV2SQL()).Error; err != nil {
				return fmt.Errorf("create flow v2 schema: %w", err)
			}
			return nil
		case FlowV2SchemaV2:
			if err := tx.Exec(flowV2CallExecutionConstraintMigrationSQL).Error; err != nil {
				return fmt.Errorf("migrate flow call execution constraint: %w", err)
			}
			// 95-flow-net-hitl：net_policy 列与 flow_net_approvals 表是纯增量迁移，
			// 普通启动即可执行；存量行落默认 autonomous。
			if err := tx.Exec(flowV2NetPolicyMigrationSQL).Error; err != nil {
				return fmt.Errorf("migrate flow net policy: %w", err)
			}
			// role.sql 全是可重放的安全加固。旧库也要补回 PUBLIC 表权限收回、可信根绑定表，
			// 并收紧已经存在的 call 角色；不能只有空库首次迁移才得到这次安全修复。
			if err := tx.Exec(flowV2RoleSQL).Error; err != nil {
				return fmt.Errorf("harden flow v2 role schema: %w", err)
			}
			return hardenFlowV2CallRolesTx(tx)
		case FlowV2SchemaV1:
			return ErrFlowV2V1NeedsOfflineMigration
		default:
			return ErrFlowV2SchemaInvalid
		}
	})
}

// flowV2Dependencies 找视图、外部外键和外部关系依赖。索引/序列是表自有对象，不算外部依赖。
func flowV2Dependencies(tx *gorm.DB, tables []string) ([]FlowV2Dependency, error) {
	var out []FlowV2Dependency
	err := tx.Raw(`WITH old_tables(name) AS (SELECT unnest(string_to_array(?, ','))::text), refs AS (
	  SELECT c.oid, c.relname FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace
	  JOIN old_tables t ON t.name=c.relname WHERE n.nspname='public' AND c.relkind IN ('r','p'))
	SELECT 'relation' AS kind, n.nspname AS schema_name, c.relname AS object_name FROM refs r
	  JOIN pg_depend d ON d.refclassid='pg_class'::regclass AND d.refobjid=r.oid AND d.classid='pg_class'::regclass
	  JOIN pg_class c ON c.oid=d.objid JOIN pg_namespace n ON n.oid=c.relnamespace
	  WHERE c.oid<>r.oid AND c.relkind NOT IN ('i','S','t')
	UNION SELECT 'view' AS kind, vn.nspname AS schema_name, v.relname AS object_name FROM refs r
	  JOIN pg_rewrite rw ON rw.ev_class=r.oid
	  JOIN pg_class v ON v.oid=rw.ev_class JOIN pg_namespace vn ON vn.oid=v.relnamespace
	UNION SELECT 'foreign_key' AS kind, n.nspname AS schema_name, c.relname AS object_name FROM refs r
	  JOIN pg_constraint k ON k.confrelid=r.oid AND k.contype='f'
	  JOIN pg_class c ON c.oid=k.conrelid JOIN pg_namespace n ON n.oid=c.relnamespace
	  WHERE c.oid<>r.oid`, strings.Join(tables, ",")).Scan(&out).Error
	return out, err
}

func flowV2DiscardCounts(tx *gorm.DB) (FlowV2DiscardCounts, error) {
	var out FlowV2DiscardCounts
	queries := []struct {
		dst *int64
		sql string
	}{
		{&out.FlowCount, `SELECT count(*) FROM flow_runs`},
		{&out.StepCount, `SELECT count(*) FROM flow_steps`},
		{&out.EventCount, `SELECT count(*) FROM flow_events`},
		{&out.CallCount, `SELECT count(*) FROM flow_agent_calls`},
	}
	for _, q := range queries {
		exists, err := flowV2TableExistsTx(tx, strings.TrimSpace(strings.Split(q.sql, "FROM ")[1]))
		if err != nil {
			return out, err
		}
		if exists {
			if err := tx.Raw(q.sql).Scan(q.dst).Error; err != nil {
				return out, err
			}
		}
	}
	if exists, _ := flowV2TableExistsTx(tx, "flow_runs"); exists {
		if err := tx.Raw(`SELECT count(DISTINCT tenant_id) FROM flow_runs`).Scan(&out.TenantCount).Error; err != nil {
			return out, err
		}
	}
	if exists, _ := flowV2TableExistsTx(tx, "flow_notifications"); exists {
		if err := tx.Raw(`SELECT count(*) FROM flow_notifications`).Scan(&out.NotifyCount).Error; err != nil {
			return out, err
		}
	}
	return out, nil
}

// MigrateFlowV2Schema 是离线迁移入口。依赖检查、统计输出、丢弃、建表、补列在同一事务；
// 任何失败回滚。空 v1 表直迁；非空必须显式 confirmDiscard。
func MigrateFlowV2Schema(ctx context.Context, db *gorm.DB, confirmDiscard bool) (FlowV2DiscardCounts, error) {
	var counts FlowV2DiscardCounts
	err := db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Exec(`SELECT pg_advisory_xact_lock(?)`, flowV2DDLLockKey()).Error; err != nil {
			return err
		}
		if err := lockFlowV2RoleCatalogTx(tx); err != nil {
			return err
		}
		if err := restrictFlowV2DatabaseDefaults(tx); err != nil {
			return err
		}
		state, err := InspectFlowV2Schema(ctx, tx)
		if err != nil {
			return err
		}
		switch state {
		case FlowV2SchemaAbsent, FlowV2SchemaV2:
			if state == FlowV2SchemaAbsent {
				if err := tx.Exec(FlowV2SQL()).Error; err != nil {
					return err
				}
				if err := addRunTaskFlowSourceTx(tx); err != nil {
					return err
				}
			}
			return nil
		case FlowV2SchemaV1:
			// 继续走离线迁移。
		default:
			return ErrFlowV2SchemaInvalid
		}
		var oldTables []string
		for _, name := range []string{"flow_steps", "flow_events", "flow_agent_calls", "flow_runs", "flow_notifications"} {
			exists, err := flowV2TableExistsTx(tx, name)
			if err != nil {
				return err
			}
			if exists {
				oldTables = append(oldTables, name)
			}
		}
		deps, err := flowV2Dependencies(tx, oldTables)
		if err != nil {
			return err
		}
		if len(deps) > 0 {
			return fmt.Errorf("%w: %v", ErrFlowV2ExternalDependency, deps)
		}
		counts, err = flowV2DiscardCounts(tx)
		if err != nil {
			return err
		}
		log.Printf("Flow v1 offline migration will discard: tenants=%d flows=%d steps=%d events=%d calls=%d notifications=%d",
			counts.TenantCount, counts.FlowCount, counts.StepCount, counts.EventCount, counts.CallCount, counts.NotifyCount)
		nonempty := counts.FlowCount+counts.StepCount+counts.EventCount+counts.CallCount+counts.NotifyCount > 0
		if nonempty && !confirmDiscard {
			return ErrFlowV2DiscardNotConfirmed
		}
		// 按外键逆序 DROP RESTRICT；已证明没有外部依赖，因此绝不需要 CASCADE。
		for _, name := range []string{"flow_notifications", "flow_events", "flow_steps", "flow_agent_calls", "flow_runs"} {
			found := false
			for _, old := range oldTables {
				if old == name {
					found = true
					break
				}
			}
			if !found {
				continue
			}
			if err := tx.Exec("DROP TABLE public." + name + " RESTRICT").Error; err != nil {
				return fmt.Errorf("drop %s: %w", name, err)
			}
		}
		if err := tx.Exec(FlowV2SQL()).Error; err != nil {
			return err
		}
		return addRunTaskFlowSourceTx(tx)
	})
	return counts, err
}

func addRunTaskFlowSourceTx(tx *gorm.DB) error {
	exists, err := flowV2TableExistsTx(tx, "run_tasks")
	if err != nil || !exists {
		return err
	}
	if err := tx.Exec(`ALTER TABLE public.run_tasks ADD COLUMN IF NOT EXISTS source_flow_id text NULL`).Error; err != nil {
		return err
	}
	if err := tx.Exec(`CREATE INDEX IF NOT EXISTS run_tasks_source_flow_idx ON public.run_tasks(tenant_id, source_flow_id)`).Error; err != nil {
		return err
	}
	return tx.Exec(`CREATE UNIQUE INDEX IF NOT EXISTS run_tasks_source_flow_once ON public.run_tasks(source_flow_id) WHERE source_flow_id IS NOT NULL`).Error
}

// CreateFlowV2CallRole 只建每 call 的 LOGIN 角色并授窄函数。密码由 Driver 内存传给宿主，
// 绝不入 Flow 表。表 DML、序列、临时表、建表和 advisory-lock 权限一律不授。
func CreateFlowV2CallRole(ctx context.Context, admin *gorm.DB, callID, password string) error {
	if !validFlowCallID(callID) || password == "" {
		return errors.New("invalid Flow call role input")
	}
	return admin.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		return createFlowDriverCallRoleTx(ctx, tx, callID, password)
	})
}

func createFlowDriverCallRoleTx(ctx context.Context, tx *gorm.DB, callID, password string) error {
	if !validFlowCallID(callID) || password == "" {
		return errors.New("invalid Flow call role input")
	}
	role := flowCallRoleName(callID)
	tx = tx.WithContext(ctx)
	if err := lockFlowV2RoleCatalogTx(tx); err != nil {
		return err
	}
	if err := restrictFlowV2DatabaseDefaults(tx); err != nil {
		return err
	}
	passwordLiteral := `E'` + strings.NewReplacer(`\`, `\\`, `'`, `''`).Replace(password) + `'`
	if err := tx.Exec(`CREATE ROLE "` + role + `" LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS NOINHERIT CONNECTION LIMIT 3 PASSWORD ` + passwordLiteral).Error; err != nil {
		return err
	}
	return restrictFlowV2CallRolePrivilegesTx(tx, role)
}

func DropFlowV2CallRole(ctx context.Context, admin *gorm.DB, callID string) error {
	if err := DisableFlowV2CallRole(ctx, admin, callID); err != nil {
		return err
	}
	return admin.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		return dropFlowV2CallRoleTx(tx, callID)
	})
}

func DisableFlowV2CallRole(ctx context.Context, admin *gorm.DB, callID string) error {
	if !validFlowCallID(callID) {
		return errors.New("invalid Flow call id")
	}
	role := flowCallRoleName(callID)
	return admin.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := lockFlowV2RoleCatalogTx(tx); err != nil {
			return err
		}
		var exists bool
		if err := tx.Raw(`SELECT EXISTS(SELECT 1 FROM pg_roles WHERE rolname=?)`, role).Scan(&exists).Error; err != nil {
			return err
		}
		if !exists {
			return nil
		}
		var database string
		if err := tx.Raw(`SELECT current_database()`).Scan(&database).Error; err != nil {
			return err
		}
		quotedDatabase := `"` + strings.ReplaceAll(database, `"`, `""`) + `"`
		if err := tx.Exec(`ALTER ROLE "` + role + `" NOLOGIN`).Error; err != nil {
			return err
		}
		if err := tx.Exec(`SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE usename=? AND pid<>pg_backend_pid()`, role).Error; err != nil {
			return err
		}
		if err := tx.Exec(`REVOKE ALL PRIVILEGES ON DATABASE ` + quotedDatabase + ` FROM "` + role + `"`).Error; err != nil {
			return err
		}
		if err := tx.Exec(`REVOKE CREATE, TEMPORARY ON DATABASE ` + quotedDatabase + ` FROM "` + role + `"`).Error; err != nil {
			return err
		}
		if err := tx.Exec(`REVOKE ALL PRIVILEGES ON SCHEMA public FROM "` + role + `"`).Error; err != nil {
			return err
		}
		if err := tx.Exec(`REVOKE ALL PRIVILEGES ON SCHEMA flow_private FROM "` + role + `"`).Error; err != nil {
			return err
		}
		return tx.Exec(`REVOKE ALL ON ALL FUNCTIONS IN SCHEMA flow_private FROM "` + role + `"`).Error
	})
}

func dropFlowV2CallRoleTx(tx *gorm.DB, callID string) error {
	if err := lockFlowV2RoleCatalogTx(tx); err != nil {
		return err
	}
	if !validFlowCallID(callID) {
		return errors.New("invalid Flow call id")
	}
	role := flowCallRoleName(callID)
	var exists bool
	if err := tx.Raw(`SELECT EXISTS(SELECT 1 FROM pg_roles WHERE rolname=?)`, role).Scan(&exists).Error; err != nil {
		return err
	}
	if !exists {
		return nil
	}
	return tx.Exec(`DROP ROLE "` + role + `"`).Error
}

func cleanupFlowV2CallRoleTx(tx *gorm.DB, call FlowAgentCall, now time.Time) error {
	if call.RoleDroppedAt != nil {
		return nil
	}
	if call.ProcessClearedAt == nil || call.PGRoleName == "" || call.Status == FlowCallQueued || call.Status == FlowCallRunning {
		return ErrFlowV2StateConflict
	}
	if err := dropFlowV2CallRoleTx(tx, call.ID); err != nil {
		return err
	}
	return tx.Model(&FlowAgentCall{}).Where("id=? AND role_dropped_at IS NULL", call.ID).
		Update("role_dropped_at", now).Error
}

func CleanupFlowV2CallRole(ctx context.Context, admin *gorm.DB, callID string, now time.Time) error {
	eligible := false
	err := admin.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var call FlowAgentCall
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id=?", callID).First(&call).Error; err != nil {
			return err
		}
		if call.RoleCleanupAfter != nil && call.RoleCleanupAfter.After(now) {
			return nil
		}
		eligible = call.ProcessClearedAt != nil && call.PGRoleName != "" && call.Status != FlowCallQueued && call.Status != FlowCallRunning
		if !eligible {
			return ErrFlowV2StateConflict
		}
		return nil
	})
	if err != nil || !eligible {
		return err
	}
	if err := DisableFlowV2CallRole(ctx, admin, callID); err != nil {
		if updateErr := admin.WithContext(ctx).Model(&FlowAgentCall{}).Where("id=? AND role_dropped_at IS NULL", callID).
			Update("role_cleanup_after", now.Add(5*time.Minute)).Error; updateErr != nil {
			return errors.Join(err, updateErr)
		}
		return err
	}
	err = admin.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var call FlowAgentCall
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id=?", callID).First(&call).Error; err != nil {
			return err
		}
		return cleanupFlowV2CallRoleTx(tx, call, now)
	})
	if err != nil {
		if updateErr := admin.WithContext(ctx).Model(&FlowAgentCall{}).Where("id=? AND role_dropped_at IS NULL", callID).
			Update("role_cleanup_after", now.Add(5*time.Minute)).Error; updateErr != nil {
			return errors.Join(err, updateErr)
		}
	}
	return err
}

func CleanupDueFlowV2CallRoles(ctx context.Context, admin *gorm.DB, now time.Time, limit int) (int, error) {
	if limit <= 0 || limit > 1000 {
		return 0, errors.New("invalid Flow role cleanup limit")
	}
	var calls []FlowAgentCall
	if err := admin.WithContext(ctx).
		Clauses(clause.Locking{Strength: "UPDATE", Options: "SKIP LOCKED"}).
		Where(`process_cleared_at IS NOT NULL AND role_dropped_at IS NULL AND role_cleanup_after<=? AND pg_role_name<>''`, now).
		Order("role_cleanup_after,id").Limit(limit).Find(&calls).Error; err != nil {
		return 0, err
	}
	cleaned := 0
	var errs []error
	for _, call := range calls {
		err := admin.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			var current FlowAgentCall
			if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id=?", call.ID).First(&current).Error; err != nil {
				return err
			}
			if current.RoleDroppedAt != nil {
				return nil
			}
			if current.ProcessClearedAt == nil || current.PGRoleName == "" || current.Status == FlowCallQueued || current.Status == FlowCallRunning {
				return ErrFlowV2StateConflict
			}
			return nil
		})
		if err == nil {
			err = DisableFlowV2CallRole(ctx, admin, call.ID)
		}
		if err == nil {
			err = admin.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
				var current FlowAgentCall
				if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id=?", call.ID).First(&current).Error; err != nil {
					return err
				}
				return cleanupFlowV2CallRoleTx(tx, current, now)
			})
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("cleanup Flow call role %s: %w", call.ID, err))
			if updateErr := admin.WithContext(ctx).Model(&FlowAgentCall{}).
				Where("id=? AND role_dropped_at IS NULL", call.ID).
				Update("role_cleanup_after", now.Add(5*time.Minute)).Error; updateErr != nil {
				errs = append(errs, updateErr)
			}
			continue
		}
		cleaned++
	}
	return cleaned, errors.Join(errs...)
}
