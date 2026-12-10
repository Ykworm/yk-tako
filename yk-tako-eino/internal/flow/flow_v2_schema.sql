-- Flow v2 显式 schema。禁止用 AutoMigrate 代替。
-- 真源：doc/92 §5/§6/§10/§13，doc/93 §4。
CREATE SCHEMA IF NOT EXISTS flow_private;

CREATE TABLE IF NOT EXISTS flow_runs (
  id text PRIMARY KEY,
  tenant_id text NOT NULL,
  user_id text NOT NULL,
  workspace_id text NOT NULL,
  source_session_id text NOT NULL,
  source_run_id text NOT NULL,
  create_idempotency_key text NOT NULL,
  goal text NOT NULL,
  status text NOT NULL DEFAULT 'queued',
  -- net_policy 是这条 Flow 的联网策略（95-flow-net-hitl）：full=完全访问，autonomous=自主模式
  -- （session 级首审记忆），ask_each=每个 call 首次出网都审。Driver 与 call 出站代理从本列读。
  net_policy text NOT NULL DEFAULT 'autonomous',
  current_phase text NOT NULL DEFAULT '',
  script text NOT NULL,
  args_json jsonb NOT NULL,
  allow_agents jsonb NOT NULL,
  recovery_of text REFERENCES flow_runs(id) ON DELETE RESTRICT,
  recovery_root text NOT NULL,
  recovery_depth smallint NOT NULL DEFAULT 0,
  handoff_flow_id text REFERENCES flow_runs(id) ON DELETE RESTRICT,
  chain_process_count bigint NOT NULL DEFAULT 0,
  chain_process_reserved bigint NOT NULL DEFAULT 0,
  stop_intent text NOT NULL DEFAULT '',
  final_result text,
  final_result_path text NOT NULL DEFAULT '',
  result_path text NOT NULL DEFAULT '',
  publication_epoch bigint NOT NULL DEFAULT 0,
  result_publish_status text NOT NULL DEFAULT '',
  result_publish_error text NOT NULL DEFAULT '',
  error_code text NOT NULL DEFAULT '',
  error_message text NOT NULL DEFAULT '',
  settle_error_code text NOT NULL DEFAULT '',
  settle_error_message text NOT NULL DEFAULT '',
  last_execution_id text,
  deleted_at timestamptz,
  created_at timestamptz NOT NULL,
  updated_at timestamptz NOT NULL,
  started_at timestamptz,
  finished_at timestamptz,
  CONSTRAINT flow_runs_status_ck CHECK (status IN
    ('queued','running','settling','waiting_user','handed_off','succeeded','stopping','stopped')),
  CONSTRAINT flow_runs_stop_intent_ck CHECK (stop_intent IN ('','recover','abandon')),
  CONSTRAINT flow_runs_publish_ck CHECK (result_publish_status IN ('','pending','publishing','published','blocked')),
  CONSTRAINT flow_runs_depth_ck CHECK (recovery_depth BETWEEN 0 AND 8),
  CONSTRAINT flow_runs_process_count_ck CHECK (chain_process_count >= 0 AND chain_process_reserved >= 0
    AND chain_process_count + chain_process_reserved <= 64),
  CONSTRAINT flow_runs_script_ck CHECK (octet_length(script) BETWEEN 1 AND 65536),
  CONSTRAINT flow_runs_args_ck CHECK (octet_length(args_json::text) <= 65536),
  CONSTRAINT flow_runs_allow_agents_ck CHECK (jsonb_typeof(allow_agents) = 'array'),
  CONSTRAINT flow_runs_final_result_ck CHECK (final_result IS NULL OR octet_length(final_result) <= 262144),
  CONSTRAINT flow_runs_net_policy_ck CHECK (net_policy IN ('full','autonomous','ask_each')),
  CONSTRAINT flow_runs_create_unique UNIQUE (source_run_id, create_idempotency_key)
);
CREATE UNIQUE INDEX IF NOT EXISTS flow_runs_id_root_unique ON flow_runs(id) WHERE recovery_depth = 0;
CREATE INDEX IF NOT EXISTS flow_runs_list_idx ON flow_runs(status, deleted_at, created_at, id);
CREATE INDEX IF NOT EXISTS flow_runs_workspace_idx ON flow_runs(tenant_id, workspace_id, deleted_at, status);
CREATE INDEX IF NOT EXISTS flow_runs_source_session_idx ON flow_runs(source_session_id, updated_at);
CREATE INDEX IF NOT EXISTS flow_runs_recovery_root_idx ON flow_runs(recovery_root);
CREATE INDEX IF NOT EXISTS flow_runs_tenant_idx ON flow_runs(tenant_id, id);
CREATE UNIQUE INDEX IF NOT EXISTS flow_runs_notification_scope_unique ON flow_runs(tenant_id, user_id, workspace_id, id);

CREATE TABLE IF NOT EXISTS flow_executions (
  id text PRIMARY KEY,
  flow_id text NOT NULL REFERENCES flow_runs(id) ON DELETE RESTRICT,
  attempt_no integer NOT NULL,
  status text NOT NULL,
  execution_kind text NOT NULL DEFAULT 'script',
  script text NOT NULL,
  args_json jsonb NOT NULL,
  script_sha256 text NOT NULL,
  binary_build_id text NOT NULL DEFAULT '',
  driver_instance_id text NOT NULL DEFAULT '',
  driver_pid integer,
  driver_process_start text NOT NULL DEFAULT '',
  host_pid integer,
  host_pgid integer,
  host_process_start text NOT NULL DEFAULT '',
  driver_lease_epoch bigint NOT NULL DEFAULT 1,
  driver_lease_until timestamptz,
  last_heartbeat_at timestamptz,
  driver_death_reported_at timestamptz,
  driver_death_reported_by text NOT NULL DEFAULT '',
  host_clearance_attested_at timestamptz,
  host_clearance_attested_by text NOT NULL DEFAULT '',
  host_clearance_reason text NOT NULL DEFAULT '',
  root_cgroup text NOT NULL DEFAULT '',
  driver_cgroup text NOT NULL DEFAULT '',
  host_cgroup text NOT NULL DEFAULT '',
  root_pids_json jsonb NOT NULL DEFAULT '[]'::jsonb,
  resource_json jsonb,
  started_at timestamptz,
  finished_at timestamptz,
  error_code text NOT NULL DEFAULT '',
  error_message text NOT NULL DEFAULT '',
  storage_reserved_bytes bigint NOT NULL DEFAULT 0,
  storage_allocated_bytes bigint NOT NULL DEFAULT 0,
  result_path text NOT NULL DEFAULT '',
  result_sha256 text NOT NULL DEFAULT '',
  result_bytes bigint NOT NULL DEFAULT 0,
  created_at timestamptz NOT NULL DEFAULT now(),
  updated_at timestamptz NOT NULL DEFAULT now(),
  CONSTRAINT flow_executions_flow_attempt_unique UNIQUE (flow_id, attempt_no),
  CONSTRAINT flow_executions_id_flow_unique UNIQUE (id, flow_id),
  CONSTRAINT flow_executions_status_ck CHECK (status IN
    ('queued','running','succeeded','failed','interrupted','stopped')),
  CONSTRAINT flow_executions_kind_ck CHECK (execution_kind = 'script'),
  CONSTRAINT flow_executions_attempt_ck CHECK (attempt_no > 0),
  CONSTRAINT flow_executions_script_ck CHECK (octet_length(script) BETWEEN 1 AND 65536),
  CONSTRAINT flow_executions_args_ck CHECK (octet_length(args_json::text) <= 65536),
  CONSTRAINT flow_executions_sha_ck CHECK (script_sha256 ~ '^[0-9a-f]{64}$'),
  CONSTRAINT flow_executions_pids_ck CHECK (jsonb_typeof(root_pids_json) = 'array'),
  CONSTRAINT flow_executions_storage_ck CHECK (storage_reserved_bytes >= 0 AND storage_allocated_bytes >= 0),
  CONSTRAINT flow_executions_result_ck CHECK (result_bytes BETWEEN 0 AND 262144
    AND (result_sha256 = '' OR result_sha256 ~ '^[0-9a-f]{64}$'))
);
CREATE INDEX IF NOT EXISTS flow_executions_flow_status_idx ON flow_executions(flow_id, status);
CREATE UNIQUE INDEX IF NOT EXISTS flow_runs_tenant_id_unique ON flow_runs(tenant_id, id);
CREATE INDEX IF NOT EXISTS flow_executions_instance_idx ON flow_executions(driver_instance_id, status);

CREATE TABLE IF NOT EXISTS flow_agent_calls (
  id text PRIMARY KEY,
  execution_id text NOT NULL,
  flow_id text NOT NULL,
  tenant_id text NOT NULL,
  call_seq integer NOT NULL,
  key text NOT NULL DEFAULT '',
  label text NOT NULL DEFAULT '',
  phase text NOT NULL DEFAULT '',
  agent_name text NOT NULL DEFAULT '',
  prompt text NOT NULL DEFAULT '',
  output_schema_json jsonb,
  status text NOT NULL,
  pid integer,
  pgid integer,
  process_start text NOT NULL DEFAULT '',
  cgroup text NOT NULL DEFAULT '',
  network_namespace text NOT NULL DEFAULT '',
  pg_role_name text NOT NULL DEFAULT '',
  agent_snapshot_json jsonb NOT NULL,
  process_counted boolean NOT NULL DEFAULT false,
  db_network_subnet text NOT NULL DEFAULT '',
  pg_relay_port integer NOT NULL DEFAULT 0,
  model_rounds integer NOT NULL DEFAULT 0,
  input_tokens bigint NOT NULL DEFAULT 0,
  output_tokens bigint NOT NULL DEFAULT 0,
  storage_used_bytes bigint NOT NULL DEFAULT 0,
  last_progress text NOT NULL DEFAULT '',
  active_command_count integer NOT NULL DEFAULT 0,
  active_command text NOT NULL DEFAULT '',
  active_command_started_at timestamptz,
  active_command_output_path text NOT NULL DEFAULT '',
  resource_json jsonb,
  result_path text NOT NULL DEFAULT '',
  result_sha256 text NOT NULL DEFAULT '',
  error_code text NOT NULL DEFAULT '',
  error_message text NOT NULL DEFAULT '',
  result_bytes bigint NOT NULL DEFAULT 0,
  cancel_requested_at timestamptz,
  cancel_reason text NOT NULL DEFAULT '',
  kill_after timestamptz,
  storage_reservation_id text,
  process_cleared_at timestamptz,
  role_cleanup_after timestamptz,
  role_dropped_at timestamptz,
  created_at timestamptz NOT NULL DEFAULT now(),
  updated_at timestamptz NOT NULL DEFAULT now(),
  started_at timestamptz,
  finished_at timestamptz,
  CONSTRAINT flow_agent_calls_exec_seq_unique UNIQUE (execution_id, call_seq),
  CONSTRAINT flow_agent_calls_id_flow_unique UNIQUE (id, flow_id),
  CONSTRAINT flow_agent_calls_execution_fk FOREIGN KEY (execution_id)
    REFERENCES flow_executions(id) ON DELETE RESTRICT,
  CONSTRAINT flow_agent_calls_tenant_fk FOREIGN KEY (tenant_id, flow_id)
    REFERENCES flow_runs(tenant_id, id) ON DELETE RESTRICT,
  CONSTRAINT flow_agent_calls_status_ck CHECK (status IN
    ('queued','running','succeeded','failed','interrupted','cancelled')),
  CONSTRAINT flow_agent_calls_seq_ck CHECK (call_seq >= 0),
  CONSTRAINT flow_agent_calls_prompt_ck CHECK (octet_length(prompt) <= 32768),
  CONSTRAINT flow_agent_calls_rounds_ck CHECK (model_rounds BETWEEN 0 AND 50),
  CONSTRAINT flow_agent_calls_tokens_ck CHECK (input_tokens >= 0 AND output_tokens >= 0),
  CONSTRAINT flow_agent_calls_storage_ck CHECK (storage_used_bytes >= 0),
  CONSTRAINT flow_agent_calls_active_ck CHECK (active_command_count >= 0 AND pg_relay_port BETWEEN 0 AND 65535),
  CONSTRAINT flow_agent_calls_result_ck CHECK (result_bytes BETWEEN 0 AND 262144
    AND (result_sha256 = '' OR result_sha256 ~ '^[0-9a-f]{64}$')),
  CONSTRAINT flow_agent_calls_role_ck CHECK (pg_role_name = '' OR pg_role_name ~ '^fc_[a-z0-9_]+$'),
  CONSTRAINT flow_agent_calls_role_cleanup_ck CHECK (role_dropped_at IS NULL OR process_cleared_at IS NOT NULL)
);
DO $$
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
$$;
CREATE INDEX IF NOT EXISTS flow_agent_calls_flow_created_idx ON flow_agent_calls(flow_id, created_at);
CREATE INDEX IF NOT EXISTS flow_agent_calls_tenant_status_idx ON flow_agent_calls(tenant_id, status);
CREATE UNIQUE INDEX IF NOT EXISTS flow_agent_calls_role_unique ON flow_agent_calls(pg_role_name) WHERE pg_role_name <> '';

CREATE UNIQUE INDEX IF NOT EXISTS flow_agent_calls_exec_id_unique ON flow_agent_calls(execution_id, id);
CREATE INDEX IF NOT EXISTS flow_agent_calls_role_cleanup_idx ON flow_agent_calls(role_cleanup_after)
  WHERE role_dropped_at IS NULL AND process_cleared_at IS NOT NULL AND pg_role_name <> '';

CREATE TABLE IF NOT EXISTS flow_call_reservations (
  id text PRIMARY KEY,
  call_id text NOT NULL UNIQUE REFERENCES flow_agent_calls(id) ON DELETE RESTRICT,
  tenant_id text NOT NULL,
  execution_id text NOT NULL,
  reserved_bytes bigint NOT NULL,
  materialized_bytes bigint NOT NULL DEFAULT 0,
  released_at timestamptz,
  created_at timestamptz NOT NULL DEFAULT now(),
  CONSTRAINT flow_call_reservations_amount_ck CHECK (reserved_bytes > 0 AND materialized_bytes >= 0
    AND materialized_bytes <= reserved_bytes),
  CONSTRAINT flow_call_reservations_execution_fk FOREIGN KEY (execution_id, call_id)
    REFERENCES flow_agent_calls(execution_id, id) ON DELETE RESTRICT
);
CREATE INDEX IF NOT EXISTS flow_call_reservations_open_idx ON flow_call_reservations(tenant_id, released_at)
  WHERE released_at IS NULL;

CREATE TABLE IF NOT EXISTS flow_model_usage_keys (
  key_id text PRIMARY KEY,
  tenant_id text NOT NULL,
  driver_instance_id text NOT NULL,
  secret_bytea bytea NOT NULL,
  created_at timestamptz NOT NULL,
  expires_at timestamptz NOT NULL,
  revoked_at timestamptz,
  CONSTRAINT flow_model_usage_keys_expiry_ck CHECK (expires_at > created_at),
  CONSTRAINT flow_model_usage_keys_secret_ck CHECK (octet_length(secret_bytea) = 64)
);
CREATE INDEX IF NOT EXISTS flow_model_usage_keys_driver_idx ON flow_model_usage_keys(driver_instance_id, tenant_id);

CREATE TABLE IF NOT EXISTS flow_model_receipts (
  receipt_id text PRIMARY KEY,
  call_id text NOT NULL REFERENCES flow_agent_calls(id) ON DELETE RESTRICT,
  tenant_id text NOT NULL,
  key_id text NOT NULL REFERENCES flow_model_usage_keys(key_id) ON DELETE RESTRICT,
  round_no integer NOT NULL,
  model text NOT NULL,
  input_tokens bigint NOT NULL,
  output_tokens bigint NOT NULL,
  usage_present boolean NOT NULL,
  payload_sha256 text NOT NULL,
  provider_request_id text NOT NULL DEFAULT '',
  finished_at timestamptz NOT NULL,
  created_at timestamptz NOT NULL DEFAULT now(),
  CONSTRAINT flow_model_receipts_call_round_unique UNIQUE (call_id, round_no),
  CONSTRAINT flow_model_receipts_call_receipt_unique UNIQUE (call_id, receipt_id),
  CONSTRAINT flow_model_receipts_round_ck CHECK (round_no BETWEEN 1 AND 50),
  CONSTRAINT flow_model_receipts_tokens_ck CHECK (input_tokens >= 0 AND output_tokens >= 0),
  CONSTRAINT flow_model_receipts_sha_ck CHECK (payload_sha256 ~ '^[0-9a-f]{64}$')
);
CREATE INDEX IF NOT EXISTS flow_model_receipts_tenant_idx ON flow_model_receipts(tenant_id, finished_at);

CREATE TABLE IF NOT EXISTS flow_events (
  id bigserial PRIMARY KEY,
  flow_id text NOT NULL REFERENCES flow_runs(id) ON DELETE RESTRICT,
  execution_id text,
  call_id text,
  event_seq bigint NOT NULL,
  kind text NOT NULL,
  text text NOT NULL DEFAULT '',
  payload jsonb NOT NULL DEFAULT '{}'::jsonb,
  created_at timestamptz NOT NULL DEFAULT now(),
  CONSTRAINT flow_events_flow_seq_unique UNIQUE (flow_id, event_seq),
  CONSTRAINT flow_events_kind_ck CHECK (kind IN
    ('flow_created','execution_started','execution_finished','call_started','call_finished','call_progress',
     'call_tool','phase_changed','log','stop_requested','abandon_requested','handed_off','driver_dead_reported',
     'host_clearance_attested','result_publish_started','result_published','result_publish_blocked')),
  CONSTRAINT flow_events_summary_ck CHECK (octet_length(text) <= 2048),
  CONSTRAINT flow_events_payload_ck CHECK (jsonb_typeof(payload) = 'object' AND octet_length(payload::text) <= 8192),
  CONSTRAINT flow_events_ref_shape_ck CHECK ((execution_id IS NULL AND call_id IS NULL) OR execution_id IS NOT NULL),
  CONSTRAINT flow_events_execution_fk FOREIGN KEY (execution_id, flow_id)
    REFERENCES flow_executions(id, flow_id) ON DELETE RESTRICT,
  CONSTRAINT flow_events_call_fk FOREIGN KEY (call_id, flow_id)
    REFERENCES flow_agent_calls(id, flow_id) ON DELETE RESTRICT
);
CREATE INDEX IF NOT EXISTS flow_events_flow_time_idx ON flow_events(flow_id, event_seq DESC);

CREATE TABLE IF NOT EXISTS flow_driver_instances (
  instance_id text PRIMARY KEY,
  binary_build_id text NOT NULL,
  host_id text NOT NULL,
  boot_id text NOT NULL,
  pid integer NOT NULL,
  process_start text NOT NULL,
  owner_pid integer NOT NULL,
  owner_process_start text NOT NULL,
  state text NOT NULL,
  started_at timestamptz,
  last_heartbeat_at timestamptz,
  ended_at timestamptz,
  released_at timestamptz
);
CREATE INDEX IF NOT EXISTS flow_driver_instances_build_idx ON flow_driver_instances(binary_build_id, state);
DO $guard$
BEGIN
  IF NOT EXISTS (SELECT 1 FROM pg_constraint WHERE conname = 'flow_driver_instances_state_ck'
    AND conrelid = 'public.flow_driver_instances'::regclass) THEN
    ALTER TABLE public.flow_driver_instances ADD CONSTRAINT flow_driver_instances_state_ck
      CHECK (state IN ('active','draining','orphaned','dead'));
  END IF;
END $guard$;

CREATE TABLE IF NOT EXISTS flow_draining_builds (
  binary_build_id text PRIMARY KEY,
  requested_at timestamptz NOT NULL,
  drain_after timestamptz NOT NULL,
  force_after timestamptz NOT NULL,
  released_at timestamptz
);

CREATE TABLE IF NOT EXISTS flow_network_leases (
  call_id text PRIMARY KEY REFERENCES flow_agent_calls(id) ON DELETE RESTRICT,
  subnet text NOT NULL,
  created_at timestamptz,
  released_at timestamptz
);
ALTER TABLE flow_network_leases DROP CONSTRAINT IF EXISTS flow_network_leases_subnet_key;
CREATE UNIQUE INDEX IF NOT EXISTS flow_network_leases_active_subnet_key
  ON flow_network_leases(subnet) WHERE released_at IS NULL;
CREATE INDEX IF NOT EXISTS flow_network_leases_open_idx ON flow_network_leases(released_at) WHERE released_at IS NULL;

CREATE TABLE IF NOT EXISTS flow_notifications (
  id text PRIMARY KEY,
  tenant_id text NOT NULL,
  user_id text NOT NULL,
  workspace_id text NOT NULL,
  flow_id text NOT NULL REFERENCES flow_runs(id) ON DELETE RESTRICT,
  related_flow_id text REFERENCES flow_runs(id) ON DELETE RESTRICT,
  task_id text,
  execution_id text NOT NULL DEFAULT '',
  kind text NOT NULL,
  status text NOT NULL,
  title text NOT NULL,
  created_at timestamptz NOT NULL DEFAULT now(),
  updated_at timestamptz NOT NULL DEFAULT now(),
  resolved_at timestamptz,
  CONSTRAINT flow_notifications_scope_fk FOREIGN KEY (tenant_id, user_id, workspace_id, flow_id)
    REFERENCES flow_runs(tenant_id, user_id, workspace_id, id) ON DELETE RESTRICT,
  CONSTRAINT flow_notifications_kind_ck CHECK (kind IN ('flow_waiting','flow_succeeded')),
  CONSTRAINT flow_notifications_status_ck CHECK (status IN ('pending','resolved','dismissed')),
  CONSTRAINT flow_notifications_title_ck CHECK (octet_length(title) BETWEEN 1 AND 512)
);
CREATE UNIQUE INDEX IF NOT EXISTS flow_notifications_waiting_pending_unique ON flow_notifications(flow_id)
  WHERE kind = 'flow_waiting' AND status = 'pending';
CREATE UNIQUE INDEX IF NOT EXISTS flow_notifications_succeeded_unique ON flow_notifications(flow_id, kind)
  WHERE kind = 'flow_succeeded';
CREATE INDEX IF NOT EXISTS flow_notifications_user_status_idx ON flow_notifications(user_id, status, created_at);
CREATE INDEX IF NOT EXISTS flow_notifications_tenant_idx ON flow_notifications(tenant_id, updated_at DESC);

-- Flow 联网审批（95-flow-net-hitl §4.3）：挂起中的出站审批落 PG——引擎重启/页面刷新不丢。
-- autonomous 档是 session 级一条（call_id 取首个发起者，并发合并靠 advisory lock + 先查后插）；
-- ask_each 档每个 call 一条，不写 session 记忆。部分唯一索引保证同 session 同 call 同时最多一个 pending。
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
  ON flow_net_approvals(tenant_id, session_id, status, created_at);

-- recovery_root 与计数只在根 Flow 上写；触发器让这条不变量不依赖调用方自觉。
CREATE OR REPLACE FUNCTION public.flow_runs_chain_guard() RETURNS trigger
LANGUAGE plpgsql SET search_path = pg_catalog AS $$
BEGIN
  IF NEW.recovery_depth = 0 THEN
    IF NEW.recovery_root <> NEW.id OR NEW.recovery_of IS NOT NULL THEN
      RAISE EXCEPTION 'root flow must reference itself and have no recovery_of' USING ERRCODE = '23514';
    END IF;
  ELSE
    IF NEW.recovery_root = NEW.id OR NEW.recovery_of IS NULL THEN
      RAISE EXCEPTION 'recovery flow must reference its parent and a different root' USING ERRCODE = '23514';
    END IF;
    IF NEW.chain_process_count <> 0 OR NEW.chain_process_reserved <> 0 THEN
      RAISE EXCEPTION 'chain process counters are root-only' USING ERRCODE = '23514';
    END IF;
  END IF;
  RETURN NEW;
END $$;
DROP TRIGGER IF EXISTS flow_runs_chain_guard ON flow_runs;
CREATE TRIGGER flow_runs_chain_guard BEFORE INSERT OR UPDATE OF recovery_root, recovery_depth, recovery_of,
  chain_process_count, chain_process_reserved ON flow_runs FOR EACH ROW EXECUTE FUNCTION public.flow_runs_chain_guard();
