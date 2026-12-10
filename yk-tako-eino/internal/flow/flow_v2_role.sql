-- Flow child / Driver 窄权限函数。与 flow_v2_schema.sql 由 Go embed 拼接。
-- 所有函数 SECURITY DEFINER 且 SET search_path=pg_catalog；每张业务表写 public.。
-- 身份条件同时包含 session_user = pg_role_name 与调用者显式给出的 call_id。
-- workspace 绝对根只能由 migration owner 通过 flow_bind_call_workspace_root 写入；
-- 子角色会话里的 tako.flow.workspace_root 不是信任源，文件路径与锁键一律不读它。
REVOKE ALL ON SCHEMA flow_private FROM PUBLIC;

-- PostgreSQL 只有 PUBLIC 授权时，单独 REVOKE 某个 role 不能形成拒绝：该 role 仍会从
-- PUBLIC 继承。因此先收回整族 advisory lock 的默认执行权，再只给 Flow 白名单 definer
-- 函数放行；definer 函数以 owner 身份执行，不受这次 PUBLIC 收回影响。
REVOKE EXECUTE ON FUNCTION pg_catalog.pg_advisory_lock(bigint),
  pg_catalog.pg_advisory_lock(integer,integer),
  pg_catalog.pg_advisory_xact_lock(bigint), pg_catalog.pg_advisory_xact_lock(integer,integer),
  pg_catalog.pg_advisory_xact_lock_shared(bigint), pg_catalog.pg_advisory_xact_lock_shared(integer,integer),
  pg_catalog.pg_advisory_unlock(bigint), pg_catalog.pg_advisory_unlock(integer,integer),
  pg_catalog.pg_advisory_unlock_shared(bigint), pg_catalog.pg_advisory_unlock_shared(integer,integer),
  pg_catalog.pg_try_advisory_lock(bigint), pg_catalog.pg_try_advisory_lock(integer,integer),
  pg_catalog.pg_try_advisory_xact_lock(bigint), pg_catalog.pg_try_advisory_xact_lock(integer,integer),
  pg_catalog.pg_try_advisory_xact_lock_shared(bigint), pg_catalog.pg_try_advisory_xact_lock_shared(integer,integer)
  FROM PUBLIC;

-- Driver 受理 call 时绑定一次绝对 workspace 根。之后不可改写，避免子角色先用伪造根
-- 完成首次绑定。表本身不授 PUBLIC，child 只能经白名单函数间接读取自己的根。
CREATE TABLE IF NOT EXISTS flow_private.flow_call_workspace_roots(
  call_id text PRIMARY KEY REFERENCES public.flow_agent_calls(id) ON DELETE CASCADE,
  tenant_id text NOT NULL,
  workspace_id text NOT NULL,
  workspace_root text NOT NULL,
  bound_at timestamptz NOT NULL DEFAULT now()
);
REVOKE ALL ON TABLE flow_private.flow_call_workspace_roots FROM PUBLIC;

DROP FUNCTION IF EXISTS flow_private.flow_bind_call_workspace_root(text,text);
CREATE OR REPLACE FUNCTION flow_private.flow_bind_call_workspace_root(p_call_id text, p_workspace_root text)
RETURNS void LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog AS $$
DECLARE
  c public.flow_agent_calls; f public.flow_runs; owner_name text; existing text;
  expected_suffix text;
BEGIN
  SELECT pg_get_userbyid(relowner) INTO owner_name FROM pg_catalog.pg_class
    WHERE oid = 'flow_private.flow_call_workspace_roots'::regclass;
  IF owner_name IS NULL OR NOT pg_has_role(session_user, owner_name, 'MEMBER') THEN
    RAISE EXCEPTION 'only the Flow schema owner may bind a call workspace root' USING ERRCODE = '42501';
  END IF;
  SELECT * INTO c FROM public.flow_agent_calls WHERE id = p_call_id;
  IF c.id IS NULL THEN RAISE EXCEPTION 'call not found' USING ERRCODE = '23503'; END IF;
  SELECT * INTO f FROM public.flow_runs WHERE id = c.flow_id AND tenant_id = c.tenant_id;
  IF f.id IS NULL THEN RAISE EXCEPTION 'call flow or tenant is inconsistent' USING ERRCODE = '23503'; END IF;
  IF c.tenant_id !~ '^[A-Za-z0-9_-]+$' OR f.workspace_id !~ '^[A-Za-z0-9_-]+$'
    OR c.flow_id !~ '^[A-Za-z0-9_-]+$' OR c.execution_id !~ '^[A-Za-z0-9_-]+$'
    OR c.id !~ '^[A-Za-z0-9_-]+$' THEN
    RAISE EXCEPTION 'call path identity contains unsafe characters' USING ERRCODE = '22023';
  END IF;
  expected_suffix := '/tenants/' || c.tenant_id || '/workspaces/' || f.workspace_id;
  IF p_workspace_root IS NULL OR p_workspace_root NOT LIKE '/%' OR p_workspace_root LIKE '%/'
    OR position(chr(92) in p_workspace_root) > 0
    OR right(p_workspace_root, length(expected_suffix)) <> expected_suffix
    OR EXISTS (SELECT 1 FROM unnest(string_to_array(trim(both '/' from p_workspace_root), '/')) AS part
      WHERE part IN ('', '.', '..')) THEN
    RAISE EXCEPTION 'workspace root is not the canonical project root for this call' USING ERRCODE = '22023';
  END IF;
  SELECT r.workspace_root INTO existing FROM flow_private.flow_call_workspace_roots AS r
    WHERE r.call_id = p_call_id;
  IF existing IS NOT NULL THEN
    IF existing <> p_workspace_root THEN
      RAISE EXCEPTION 'call workspace root is already bound to different bytes' USING ERRCODE = '23505';
    END IF;
    RETURN;
  END IF;
  INSERT INTO flow_private.flow_call_workspace_roots(call_id,tenant_id,workspace_id,workspace_root)
    VALUES(p_call_id,c.tenant_id,f.workspace_id,p_workspace_root);
END $$;
REVOKE ALL ON FUNCTION flow_private.flow_bind_call_workspace_root(text,text) FROM PUBLIC;

-- SQL 语言函数里参数名与列名同名时列名静默获胜（不报 42702）：参数叫 call_id 会被
-- WHERE r.call_id = call_id 改写成 r.call_id = c.call_id 恒真，返回任意绑定行。
-- 参数一律 p_ 前缀，与 flow_bind_call_workspace_root 同规。
DROP FUNCTION IF EXISTS flow_private.flow_call_workspace_root(text);
CREATE OR REPLACE FUNCTION flow_private.flow_call_workspace_root(p_call_id text)
RETURNS text LANGUAGE sql STABLE SECURITY DEFINER SET search_path = pg_catalog AS $$
  SELECT r.workspace_root FROM flow_private.flow_call_workspace_roots AS r
  JOIN public.flow_agent_calls AS c ON c.id = r.call_id
  JOIN public.flow_runs AS f ON f.id = c.flow_id
  WHERE r.call_id = p_call_id AND r.tenant_id = c.tenant_id AND f.tenant_id = c.tenant_id
    AND r.workspace_id = f.workspace_id
$$;
REVOKE ALL ON FUNCTION flow_private.flow_call_workspace_root(text) FROM PUBLIC;

REVOKE ALL ON TABLE public.flow_runs, public.flow_executions, public.flow_agent_calls,
  public.flow_call_reservations, public.flow_model_receipts, public.flow_model_usage_keys,
  public.flow_events, public.flow_driver_instances, public.flow_draining_builds,
  public.flow_network_leases, public.flow_notifications FROM PUBLIC;
DO $tables$
BEGIN
  IF to_regclass('public.tenant_storage') IS NOT NULL THEN
    EXECUTE 'REVOKE ALL ON TABLE public.tenant_storage FROM PUBLIC';
  END IF;
  IF to_regclass('public.tenant_usage_daily') IS NOT NULL THEN
    EXECUTE 'REVOKE ALL ON TABLE public.tenant_usage_daily FROM PUBLIC';
  END IF;
END $tables$;

CREATE OR REPLACE FUNCTION flow_private.flow_hmac_sha256(key bytea, message text) RETURNS bytea
LANGUAGE plpgsql IMMUTABLE STRICT SET search_path = pg_catalog AS $$
DECLARE
  block bytea := decode(repeat('00', 64), 'hex');
  inner_pad bytea := decode(repeat('36', 64), 'hex');
  outer_pad bytea := decode(repeat('5c', 64), 'hex');
  i integer;
BEGIN
  IF octet_length(key) > 64 THEN
    key := sha256(key);
  END IF;
  key := key || substr(block, octet_length(key) + 1);
  FOR i IN 0..63 LOOP
    inner_pad := set_byte(inner_pad, i, get_byte(inner_pad, i) # get_byte(key, i));
    outer_pad := set_byte(outer_pad, i, get_byte(outer_pad, i) # get_byte(key, i));
  END LOOP;
  RETURN sha256(outer_pad || sha256(inner_pad || convert_to(message, 'UTF8')));
END $$;
REVOKE ALL ON FUNCTION flow_private.flow_hmac_sha256(bytea,text) FROM PUBLIC;

CREATE OR REPLACE FUNCTION flow_private.flow_authorized_call(call_id text)
RETURNS public.flow_agent_calls LANGUAGE sql STABLE SECURITY DEFINER
SET search_path = pg_catalog AS $$
  SELECT c.* FROM public.flow_agent_calls AS c
  WHERE c.id = call_id AND c.pg_role_name = session_user
$$;
REVOKE ALL ON FUNCTION flow_private.flow_authorized_call(text) FROM PUBLIC;

-- SQL 做词法边界检查；调用它的 Go/OS 层必须先把宿主机路径 Abs+Clean 并证明
-- realpath 仍在边界内。SQL 不声称能代替 realpath 对抗符号链接。
CREATE OR REPLACE FUNCTION flow_private.flow_validate_path(c public.flow_agent_calls, candidate text)
RETURNS text LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = pg_catalog AS $$
DECLARE
  workspace_root text := flow_private.flow_call_workspace_root(c.id);
  content_root text;
  call_root text;
  relative text := candidate;
BEGIN
  IF workspace_root IS NULL THEN
    RAISE EXCEPTION 'call workspace root is not bound' USING ERRCODE = '42501';
  END IF;
  content_root := workspace_root || '/content';
  call_root := workspace_root || '/runtime/flows/' || c.flow_id || '/' ||
    c.execution_id || '/calls/' || c.id;
  IF candidate IS NULL OR candidate = '' OR candidate LIKE '%/'
    OR position(chr(92) in candidate) > 0
    OR EXISTS (SELECT 1 FROM unnest(string_to_array(trim(both '/' from candidate), '/')) AS part
      WHERE part IN ('', '.', '..')) THEN
    RAISE EXCEPTION 'path is not canonical' USING ERRCODE = '22023';
  END IF;
  IF candidate LIKE '/%' THEN
    IF candidate <> content_root AND NOT starts_with(candidate, content_root || '/')
      AND candidate <> call_root AND NOT starts_with(candidate, call_root || '/') THEN
      RAISE EXCEPTION 'path is outside the call writable set' USING ERRCODE = '42501';
    END IF;
    relative := substr(candidate, length(workspace_root) + 2);
  ELSE
    IF relative <> 'content' AND NOT starts_with(relative, 'content/')
      AND relative <> 'runtime/flows/' || c.flow_id || '/' || c.execution_id || '/calls/' || c.id
      AND NOT starts_with(relative, 'runtime/flows/' || c.flow_id || '/' || c.execution_id || '/calls/' || c.id || '/') THEN
      RAISE EXCEPTION 'path is outside the call writable set' USING ERRCODE = '42501';
    END IF;
  END IF;
  RETURN relative;
END $$;
REVOKE ALL ON FUNCTION flow_private.flow_validate_path(public.flow_agent_calls, text) FROM PUBLIC;

DROP FUNCTION IF EXISTS flow_private.flow_next_event_seq(text);
CREATE OR REPLACE FUNCTION flow_private.flow_next_event_seq(p_flow_id text) RETURNS bigint
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog AS $$
DECLARE next_seq bigint;
BEGIN
  PERFORM 1 FROM public.flow_runs WHERE id = p_flow_id FOR UPDATE;
  IF NOT FOUND THEN RAISE EXCEPTION 'flow not found' USING ERRCODE = '23503'; END IF;
  SELECT coalesce(max(event_seq), 0) + 1 INTO next_seq FROM public.flow_events WHERE flow_id = p_flow_id;
  RETURN next_seq;
END $$;
REVOKE ALL ON FUNCTION flow_private.flow_next_event_seq(text) FROM PUBLIC;

CREATE OR REPLACE FUNCTION flow_private.flow_bootstrap() RETURNS jsonb
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = pg_catalog AS $$
DECLARE c public.flow_agent_calls; e public.flow_executions; f public.flow_runs;
  workspace_root text;
BEGIN
  c := flow_private.flow_authorized_call(current_setting('tako.flow.call_id', true));
  IF c.id IS NULL THEN RAISE EXCEPTION 'call authorization failed' USING ERRCODE = '42501'; END IF;
  SELECT * INTO e FROM public.flow_executions WHERE id = c.execution_id AND flow_id = c.flow_id;
  SELECT * INTO f FROM public.flow_runs WHERE id = c.flow_id AND tenant_id = c.tenant_id;
  workspace_root := flow_private.flow_call_workspace_root(c.id);
  IF workspace_root IS NULL THEN RAISE EXCEPTION 'call workspace root is not bound' USING ERRCODE = '42501'; END IF;
  RETURN jsonb_build_object(
    'tenantId', c.tenant_id, 'flowId', c.flow_id, 'executionId', c.execution_id,
    'callId', c.id, 'callSeq', c.call_seq, 'key', c.key, 'agentName', c.agent_name,
    'phase', c.phase, 'agentSnapshot', c.agent_snapshot_json,
    'outputSchema', c.output_schema_json, 'prompt', c.prompt,
    'modelRounds', c.model_rounds, 'workspaceRoot', workspace_root,
    'contentRoot', workspace_root || '/content',
    'callRoot', workspace_root || '/runtime/flows/' || c.flow_id || '/' || c.execution_id || '/calls/' || c.id,
    'reservedBytes', (SELECT reserved_bytes FROM public.flow_call_reservations WHERE call_id = c.id),
    'scriptSHA256', e.script_sha256, 'flowStatus', f.status, 'executionStatus', e.status);
END $$;
REVOKE ALL ON FUNCTION flow_private.flow_bootstrap() FROM PUBLIC;

CREATE OR REPLACE FUNCTION flow_private.flow_check_cancel(call_id text) RETURNS jsonb
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = pg_catalog AS $$
DECLARE c public.flow_agent_calls;
BEGIN
  c := flow_private.flow_authorized_call(call_id);
  IF c.id IS NULL THEN RAISE EXCEPTION 'call authorization failed' USING ERRCODE = '42501'; END IF;
  RETURN jsonb_build_object('cancel', coalesce(c.cancel_requested_at IS NOT NULL,
    c.status IN ('failed','interrupted','cancelled')), 'reason', c.cancel_reason);
END $$;
REVOKE ALL ON FUNCTION flow_private.flow_check_cancel(text) FROM PUBLIC;

DROP FUNCTION IF EXISTS flow_private.flow_ingest_model_receipt(text,text,jsonb,text,jsonb);
CREATE OR REPLACE FUNCTION flow_private.flow_ingest_model_receipt(
  p_call_id text, p_key_id text, receipt jsonb, signature text, progress jsonb) RETURNS text
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog AS $$
DECLARE
  c public.flow_agent_calls; e public.flow_executions; k public.flow_model_usage_keys;
  r_id text; r_tenant text; r_call text; v_round_no integer; r_model text;
  in_tokens bigint; out_tokens bigint; usage_present boolean; provider text; finished_text text;
  finished timestamptz; canonical text; expected text; payload_hash text; old public.flow_model_receipts;
  current_day text := to_char(now() AT TIME ZONE 'UTC', 'YYYY-MM-DD');
BEGIN
  c := flow_private.flow_authorized_call(p_call_id);
  IF c.id IS NULL THEN RAISE EXCEPTION 'call authorization failed' USING ERRCODE = '42501'; END IF;
  PERFORM 1 FROM public.flow_runs WHERE id = c.flow_id FOR UPDATE;
  SELECT * INTO e FROM public.flow_executions WHERE id = c.execution_id AND flow_id = c.flow_id FOR UPDATE;
  SELECT * INTO c FROM public.flow_agent_calls WHERE id = p_call_id AND flow_id = c.flow_id FOR UPDATE;
  -- jsonb_object_length 不是 PG 内置函数；先验 object 类型，再数键。
  IF receipt IS NULL OR jsonb_typeof(receipt) <> 'object' THEN
    RAISE EXCEPTION 'receipt must contain exactly ten business fields' USING ERRCODE = '22023';
  END IF;
  IF (SELECT count(*) FROM jsonb_object_keys(receipt)) <> 10
    OR NOT (receipt ?& ARRAY['receiptId','tenantId','callId','roundNo','model','inputTokens',
      'outputTokens','usagePresent','providerRequestId','finishedAt']) THEN
    RAISE EXCEPTION 'receipt must contain exactly ten business fields' USING ERRCODE = '22023';
  END IF;
  IF jsonb_typeof(receipt->'roundNo') <> 'number' OR jsonb_typeof(receipt->'inputTokens') <> 'number'
    OR jsonb_typeof(receipt->'outputTokens') <> 'number'
    OR jsonb_typeof(receipt->'usagePresent') <> 'boolean' THEN
    RAISE EXCEPTION 'receipt field type is invalid' USING ERRCODE = '22023';
  END IF;
  r_id := receipt->>'receiptId'; r_tenant := receipt->>'tenantId'; r_call := receipt->>'callId';
  v_round_no := (receipt->>'roundNo')::integer; r_model := receipt->>'model';
  in_tokens := (receipt->>'inputTokens')::bigint; out_tokens := (receipt->>'outputTokens')::bigint;
  usage_present := (receipt->>'usagePresent')::boolean; provider := receipt->>'providerRequestId';
  finished_text := receipt->>'finishedAt'; finished := (finished_text)::timestamptz;
  IF r_id = '' OR r_model = '' OR v_round_no NOT BETWEEN 1 AND 50 OR in_tokens < 0 OR out_tokens < 0
    OR r_tenant <> c.tenant_id OR r_call <> c.id
    OR (receipt->>'roundNo') <> v_round_no::text
    OR (receipt->>'inputTokens') <> in_tokens::text
    OR (receipt->>'outputTokens') <> out_tokens::text
    OR finished_text !~ '^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}(\.[0-9]{1,9})?Z$'
    OR (receipt->>'usagePresent') NOT IN ('true','false') THEN
    RAISE EXCEPTION 'receipt business field is invalid' USING ERRCODE = '22023';
  END IF;
  IF position(E'\n' in r_id || r_tenant || r_call || r_model || provider || finished_text) > 0 THEN
    RAISE EXCEPTION 'signed field contains newline' USING ERRCODE = '22023';
  END IF;
  canonical := r_id || E'\n' || r_tenant || E'\n' || r_call || E'\n' || v_round_no::text || E'\n' ||
    r_model || E'\n' || in_tokens::text || E'\n' || out_tokens::text || E'\n' ||
    (receipt->>'usagePresent') || E'\n' || provider || E'\n' || finished_text;
  payload_hash := encode(sha256(convert_to(canonical, 'UTF8')), 'hex');
  SELECT * INTO k FROM public.flow_model_usage_keys WHERE key_id = p_key_id AND tenant_id = c.tenant_id
    AND driver_instance_id = e.driver_instance_id AND revoked_at IS NULL
    AND created_at <= finished AND finished <= expires_at;
  IF k.key_id IS NULL THEN RAISE EXCEPTION 'usage key is not valid for this call and receipt' USING ERRCODE = '42501'; END IF;
  -- bytea 不支持正则算子；密钥按契约存 hex 文本的 ASCII 字节，经 convert_from 校验内容。
  -- HMAC 使用 hex decode 后的 32 字节，与 Go signer 的 SecretHex 解码保持一致。
  IF convert_from(k.secret_bytea, 'UTF8') !~ '^[0-9a-f]{64}$' OR signature IS NULL THEN
    RAISE EXCEPTION 'invalid usage signing material' USING ERRCODE = '22023';
  END IF;
  expected := encode(flow_private.flow_hmac_sha256(decode(convert_from(k.secret_bytea, 'UTF8'), 'hex'), canonical), 'base64');
  IF signature <> expected THEN RAISE EXCEPTION 'usage receipt signature mismatch' USING ERRCODE = '42501'; END IF;
  SELECT * INTO old FROM public.flow_model_receipts WHERE receipt_id = r_id;
  IF old.receipt_id IS NOT NULL THEN
    IF old.call_id <> c.id OR old.payload_sha256 <> payload_hash THEN
      RAISE EXCEPTION 'receipt id conflicts with existing bytes' USING ERRCODE = '23505';
    END IF;
    RETURN 'duplicate';
  END IF;
  IF EXISTS (SELECT 1 FROM public.flow_model_receipts WHERE call_id = c.id AND round_no = v_round_no) THEN
    RAISE EXCEPTION 'model round already has a different receipt' USING ERRCODE = '23505';
  END IF;
  INSERT INTO public.flow_model_receipts(receipt_id, call_id, tenant_id, key_id, round_no, model,
    input_tokens, output_tokens, usage_present, payload_sha256, provider_request_id, finished_at)
    VALUES(r_id,c.id,c.tenant_id,p_key_id,v_round_no,r_model,in_tokens,out_tokens,usage_present,payload_hash,provider,finished);
  PERFORM 1 FROM public.tenant_storage WHERE tenant_id = c.tenant_id; -- tenant locks below follow call/execution locks.
  PERFORM 1 FROM public.flow_runs WHERE id = c.flow_id FOR UPDATE;
  PERFORM 1 FROM public.tenant_storage WHERE tenant_id = c.tenant_id FOR UPDATE;
  INSERT INTO public.tenant_usage_daily(tenant_id, day, tokens)
    VALUES(c.tenant_id,current_day,in_tokens+out_tokens)
    ON CONFLICT (tenant_id,day) DO UPDATE SET tokens = public.tenant_usage_daily.tokens + EXCLUDED.tokens;
  UPDATE public.flow_agent_calls SET model_rounds = greatest(model_rounds,v_round_no),
    input_tokens = input_tokens + in_tokens, output_tokens = output_tokens + out_tokens,
    updated_at = now() WHERE id = c.id;
  IF progress IS NOT NULL THEN
    IF jsonb_typeof(progress) <> 'object' OR octet_length(progress::text) > 8192
      OR coalesce((progress->>'activeCommandCount')::integer < 0,false) THEN
      RAISE EXCEPTION 'invalid progress' USING ERRCODE = '22023';
    END IF;
    IF c.status = 'running' THEN
      UPDATE public.flow_agent_calls SET
        last_progress = coalesce(progress->>'lastProgress',last_progress),
        active_command_count = coalesce((progress->>'activeCommandCount')::integer,active_command_count),
        active_command = coalesce(progress->>'activeCommand',active_command),
        active_command_started_at = CASE WHEN progress ? 'activeCommandStartedAt'
          THEN (progress->>'activeCommandStartedAt')::timestamptz ELSE active_command_started_at END,
        active_command_output_path = coalesce(progress->>'activeCommandOutputPath',active_command_output_path),
        resource_json = coalesce(progress->'resource',resource_json), updated_at = now()
        WHERE id = c.id AND status = 'running';
    END IF;
  END IF;
  RETURN 'accepted';
END $$;
REVOKE ALL ON FUNCTION flow_private.flow_ingest_model_receipt(text,text,jsonb,text,jsonb) FROM PUBLIC;

DROP FUNCTION IF EXISTS flow_private.flow_record_model_receipt(text,jsonb,jsonb,text);
CREATE OR REPLACE FUNCTION flow_private.flow_record_model_receipt(
  p_call_id text, receipt jsonb, progress jsonb, signature text) RETURNS text
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog AS $$
DECLARE c public.flow_agent_calls; e public.flow_executions; selected_key text;
BEGIN
  c := flow_private.flow_authorized_call(p_call_id);
  IF c.id IS NULL THEN RAISE EXCEPTION 'call authorization failed' USING ERRCODE = '42501'; END IF;
  SELECT * INTO e FROM public.flow_executions WHERE id = c.execution_id AND flow_id = c.flow_id;
  SELECT key_id INTO selected_key FROM public.flow_model_usage_keys
    WHERE tenant_id = c.tenant_id AND driver_instance_id = e.driver_instance_id AND revoked_at IS NULL
      AND expires_at > now() ORDER BY created_at DESC, key_id LIMIT 1;
  IF selected_key IS NULL THEN RAISE EXCEPTION 'no active usage key' USING ERRCODE = '42501'; END IF;
  RETURN flow_private.flow_ingest_model_receipt(p_call_id,selected_key,receipt,signature,progress);
END $$;
REVOKE ALL ON FUNCTION flow_private.flow_record_model_receipt(text,jsonb,jsonb,text) FROM PUBLIC;

DROP FUNCTION IF EXISTS flow_private.flow_record_call_event(text,text,text,jsonb);
CREATE OR REPLACE FUNCTION flow_private.flow_record_call_event(
  p_call_id text, kind text, summary text, payload jsonb) RETURNS bigint
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog AS $$
DECLARE c public.flow_agent_calls; seq bigint;
BEGIN
  c := flow_private.flow_authorized_call(p_call_id);
  IF c.id IS NULL THEN RAISE EXCEPTION 'call authorization failed' USING ERRCODE = '42501'; END IF;
  IF kind NOT IN ('call_progress','call_tool') OR summary IS NULL OR octet_length(summary) > 2048
    OR payload IS NULL OR jsonb_typeof(payload) <> 'object' OR octet_length(payload::text) > 8192 THEN
    RAISE EXCEPTION 'invalid call event' USING ERRCODE = '22023';
  END IF;
  PERFORM 1 FROM public.flow_runs WHERE id = c.flow_id FOR UPDATE;
  SELECT * INTO c FROM public.flow_agent_calls WHERE id = p_call_id FOR UPDATE;
  IF (SELECT count(*) FROM public.flow_events WHERE call_id = p_call_id) >= 1000 THEN
    RAISE EXCEPTION 'call event limit reached' USING ERRCODE = '54000';
  END IF;
  seq := flow_private.flow_next_event_seq(c.flow_id);
  INSERT INTO public.flow_events(flow_id,execution_id,call_id,event_seq,kind,text,payload)
    VALUES(c.flow_id,c.execution_id,c.id,seq,kind,summary,payload);
  RETURN seq;
END $$;
REVOKE ALL ON FUNCTION flow_private.flow_record_call_event(text,text,text,jsonb) FROM PUBLIC;

DROP FUNCTION IF EXISTS flow_private.flow_lock_path(text,text);
CREATE OR REPLACE FUNCTION flow_private.flow_lock_path(p_call_id text, candidate text) RETURNS text
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog AS $$
DECLARE c public.flow_agent_calls; relative text; absolute text; tenant text; lock_key text; workspace_root text;
BEGIN
  c := flow_private.flow_authorized_call(p_call_id);
  IF c.id IS NULL THEN RAISE EXCEPTION 'call authorization failed' USING ERRCODE = '42501'; END IF;
  relative := flow_private.flow_validate_path(c,candidate);
  workspace_root := flow_private.flow_call_workspace_root(c.id);
  tenant := c.tenant_id;
  absolute := workspace_root || '/' || relative;
  lock_key := length(tenant)::text || ':' || tenant || '|' || absolute;
  IF NOT pg_try_advisory_lock(hashtextextended(lock_key,0)) THEN RETURN NULL; END IF;
  RETURN lock_key;
END $$;
REVOKE ALL ON FUNCTION flow_private.flow_lock_path(text,text) FROM PUBLIC;

DROP FUNCTION IF EXISTS flow_private.flow_file_lock(text,text);
CREATE OR REPLACE FUNCTION flow_private.flow_file_lock(p_call_id text, path text) RETURNS boolean
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog AS $$
BEGIN
  RETURN flow_private.flow_lock_path(p_call_id,path) IS NOT NULL;
END $$;
REVOKE ALL ON FUNCTION flow_private.flow_file_lock(text,text) FROM PUBLIC;

DROP FUNCTION IF EXISTS flow_private.flow_file_unlock(text,text);
CREATE OR REPLACE FUNCTION flow_private.flow_file_unlock(p_call_id text, path text) RETURNS boolean
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog AS $$
DECLARE c public.flow_agent_calls; relative text; absolute text; tenant text; lock_key text; workspace_root text;
BEGIN
  c := flow_private.flow_authorized_call(p_call_id);
  IF c.id IS NULL THEN RAISE EXCEPTION 'call authorization failed' USING ERRCODE = '42501'; END IF;
  relative := flow_private.flow_validate_path(c,path);
  workspace_root := flow_private.flow_call_workspace_root(c.id);
  tenant := c.tenant_id; absolute := workspace_root || '/' || relative;
  lock_key := length(tenant)::text || ':' || tenant || '|' || absolute;
  RETURN pg_advisory_unlock(hashtextextended(lock_key,0));
END $$;
REVOKE ALL ON FUNCTION flow_private.flow_file_unlock(text,text) FROM PUBLIC;

DROP FUNCTION IF EXISTS flow_private.flow_consume_call_storage(text,bigint);
CREATE OR REPLACE FUNCTION flow_private.flow_consume_call_storage(p_call_id text, adding bigint) RETURNS boolean
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog AS $$
DECLARE c public.flow_agent_calls; e public.flow_executions; r public.flow_call_reservations;
BEGIN
  c := flow_private.flow_authorized_call(p_call_id);
  IF c.id IS NULL THEN RAISE EXCEPTION 'call authorization failed' USING ERRCODE = '42501'; END IF;
  IF adding IS NULL OR adding < 0 THEN RAISE EXCEPTION 'adding must be nonnegative' USING ERRCODE = '22023'; END IF;
  PERFORM 1 FROM public.flow_runs WHERE id = c.flow_id FOR UPDATE;
  SELECT * INTO e FROM public.flow_executions WHERE id = c.execution_id FOR UPDATE;
  SELECT * INTO c FROM public.flow_agent_calls WHERE id = p_call_id FOR UPDATE;
  SELECT * INTO r FROM public.flow_call_reservations WHERE call_id = p_call_id FOR UPDATE;
  IF r.call_id IS NULL OR r.released_at IS NOT NULL OR c.storage_used_bytes + adding > r.reserved_bytes THEN RETURN false; END IF;
  UPDATE public.flow_agent_calls SET storage_used_bytes = storage_used_bytes + adding, updated_at = now() WHERE id = p_call_id;
  RETURN true;
END $$;
REVOKE ALL ON FUNCTION flow_private.flow_consume_call_storage(text,bigint) FROM PUBLIC;

DROP FUNCTION IF EXISTS flow_private.flow_materialize_call_storage(text,bigint);
CREATE OR REPLACE FUNCTION flow_private.flow_materialize_call_storage(p_call_id text, bytes bigint) RETURNS boolean
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog AS $$
DECLARE c public.flow_agent_calls; e public.flow_executions; r public.flow_call_reservations; amount bigint;
BEGIN
  c := flow_private.flow_authorized_call(p_call_id);
  IF c.id IS NULL THEN RAISE EXCEPTION 'call authorization failed' USING ERRCODE = '42501'; END IF;
  IF bytes IS NULL OR bytes < 0 THEN RAISE EXCEPTION 'bytes must be nonnegative' USING ERRCODE = '22023'; END IF;
  PERFORM 1 FROM public.flow_runs WHERE id = c.flow_id FOR UPDATE;
  SELECT * INTO e FROM public.flow_executions WHERE id = c.execution_id FOR UPDATE;
  SELECT * INTO c FROM public.flow_agent_calls WHERE id = p_call_id FOR UPDATE;
  SELECT * INTO r FROM public.flow_call_reservations WHERE call_id = p_call_id FOR UPDATE;
  IF r.call_id IS NULL OR r.released_at IS NOT NULL THEN RAISE EXCEPTION 'reservation is not open' USING ERRCODE = '23503'; END IF;
  amount := least(bytes, r.reserved_bytes - r.materialized_bytes);
  UPDATE public.flow_call_reservations SET materialized_bytes = materialized_bytes + amount WHERE call_id = p_call_id;
  RETURN amount = bytes;
END $$;
REVOKE ALL ON FUNCTION flow_private.flow_materialize_call_storage(text,bigint) FROM PUBLIC;

DROP FUNCTION IF EXISTS flow_private.flow_release_storage(text);
CREATE OR REPLACE FUNCTION flow_private.flow_release_storage(p_call_id text) RETURNS boolean
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog AS $$
DECLARE r public.flow_call_reservations; c public.flow_agent_calls; affected integer;
BEGIN
  SELECT * INTO c FROM public.flow_agent_calls WHERE id = p_call_id FOR UPDATE;
  IF c.id IS NULL THEN RAISE EXCEPTION 'call not found' USING ERRCODE = '23503'; END IF;
  SELECT * INTO r FROM public.flow_call_reservations WHERE call_id = p_call_id FOR UPDATE;
  IF r.call_id IS NULL OR r.released_at IS NOT NULL THEN RETURN false; END IF;
  UPDATE public.flow_call_reservations SET released_at = now() WHERE call_id = p_call_id AND released_at IS NULL;
  GET DIAGNOSTICS affected = ROW_COUNT;
  IF affected = 0 THEN RETURN false; END IF;
  UPDATE public.flow_executions SET storage_reserved_bytes = storage_reserved_bytes - r.reserved_bytes,
    updated_at = now() WHERE id = r.execution_id;
  UPDATE public.tenant_storage SET reserved = reserved - r.reserved_bytes WHERE tenant_id = r.tenant_id;
  IF NOT FOUND THEN RAISE EXCEPTION 'tenant storage accounting missing' USING ERRCODE = '23503'; END IF;
  RETURN true;
END $$;
REVOKE ALL ON FUNCTION flow_private.flow_release_storage(text) FROM PUBLIC;

CREATE OR REPLACE FUNCTION flow_private.flow_complete_call(
  p_call_id text, p_status text, p_result_path text, p_result_sha256 text, p_result_bytes bigint,
  p_error_code text, p_error_message text) RETURNS jsonb
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog AS $$
DECLARE c public.flow_agent_calls; e public.flow_executions; relative_path text; seq bigint;
BEGIN
  c := flow_private.flow_authorized_call(p_call_id);
  IF c.id IS NULL THEN RAISE EXCEPTION 'call authorization failed' USING ERRCODE = '42501'; END IF;
  IF p_status NOT IN ('succeeded','failed') THEN RAISE EXCEPTION 'invalid terminal call status' USING ERRCODE = '22023'; END IF;
  PERFORM 1 FROM public.flow_runs WHERE id = c.flow_id FOR UPDATE;
  SELECT * INTO e FROM public.flow_executions WHERE id = c.execution_id FOR UPDATE;
  SELECT * INTO c FROM public.flow_agent_calls WHERE id = p_call_id FOR UPDATE;
  IF c.status IN ('succeeded','failed') THEN
    IF (c.status = p_status)
      AND (p_status = 'failed' OR (c.result_path = p_result_path AND c.result_sha256 = p_result_sha256 AND c.result_bytes = p_result_bytes))
      AND (p_status = 'succeeded' OR (c.error_code = p_error_code AND c.error_message = p_error_message)) THEN
      RETURN to_jsonb(c);
    END IF;
    RAISE EXCEPTION 'terminal call bytes conflict' USING ERRCODE = '23505';
  END IF;
  IF c.status <> 'running' THEN RAISE EXCEPTION 'only running call can complete' USING ERRCODE = '55000'; END IF;
  IF p_status = 'succeeded' THEN
    relative_path := flow_private.flow_validate_path(c,p_result_path);
    IF NOT starts_with(relative_path,'runtime/flows/' || c.flow_id || '/' || c.execution_id || '/calls/' || c.id || '/')
      OR p_result_sha256 IS NULL OR p_result_sha256 !~ '^[0-9a-f]{64}$'
      OR p_result_bytes IS NULL OR p_result_bytes NOT BETWEEN 1 AND 262144
      OR c.storage_used_bytes + p_result_bytes > coalesce((SELECT reserved_bytes FROM public.flow_call_reservations WHERE call_id=c.id),0) THEN
      RAISE EXCEPTION 'invalid call result' USING ERRCODE = '22023';
    END IF;
  ELSIF coalesce(p_error_code,'') = '' OR coalesce(p_error_message,'') = '' OR octet_length(p_error_message) > 8192 THEN
    RAISE EXCEPTION 'failed call requires error code and message' USING ERRCODE = '22023';
  END IF;
  seq := flow_private.flow_next_event_seq(c.flow_id);
  UPDATE public.flow_agent_calls SET status = p_status, result_path = coalesce(p_result_path,''),
    result_sha256 = coalesce(p_result_sha256,''), result_bytes = coalesce(p_result_bytes,0),
    error_code = coalesce(p_error_code,''), error_message = coalesce(p_error_message,''),
    finished_at = now(), updated_at = now() WHERE id = p_call_id;
  INSERT INTO public.flow_events(flow_id,execution_id,call_id,event_seq,kind,text,payload)
    VALUES(c.flow_id,c.execution_id,c.id,seq,'call_finished',c.key || ' ' || p_status,
      jsonb_build_object('status',p_status,'resultPath',coalesce(p_result_path,''),'resultSHA256',coalesce(p_result_sha256,''),
        'resultBytes',coalesce(p_result_bytes,0),'errorCode',coalesce(p_error_code,''),'errorMessage',coalesce(p_error_message,'')));
  PERFORM flow_private.flow_release_storage(p_call_id);
  RETURN (SELECT to_jsonb(x) FROM public.flow_agent_calls x WHERE id = p_call_id);
END $$;
REVOKE ALL ON FUNCTION flow_private.flow_complete_call(text,text,text,text,bigint,text,text) FROM PUBLIC;

DROP FUNCTION IF EXISTS flow_private.flow_heartbeat(text,text,integer,text);
CREATE OR REPLACE FUNCTION flow_private.flow_heartbeat(
  p_call_id text, p_last_progress text, p_active_command_count integer, p_active_command text) RETURNS boolean
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog AS $$
DECLARE c public.flow_agent_calls;
BEGIN
  c := flow_private.flow_authorized_call(p_call_id);
  IF c.id IS NULL THEN RAISE EXCEPTION 'call authorization failed' USING ERRCODE = '42501'; END IF;
  IF octet_length(p_last_progress) > 2048 OR p_active_command_count IS NULL OR p_active_command_count < 0
    OR octet_length(p_active_command) > 4096 THEN RAISE EXCEPTION 'invalid heartbeat' USING ERRCODE = '22023'; END IF;
  UPDATE public.flow_agent_calls SET last_progress=p_last_progress, active_command_count=p_active_command_count,
    active_command=p_active_command, updated_at=now() WHERE id=p_call_id
    AND status NOT IN ('succeeded','failed','interrupted','cancelled');
  RETURN FOUND;
END $$;
REVOKE ALL ON FUNCTION flow_private.flow_heartbeat(text,text,integer,text) FROM PUBLIC;

REVOKE ALL ON FUNCTION public.flow_runs_chain_guard() FROM PUBLIC;
