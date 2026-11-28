#!/usr/bin/env bash
# Flow v2 multi-replica live acceptance. Both engines must be isolated processes
# sharing the explicit PG, Redis and workspace volume. The only process stopped
# is the exact replica B PID supplied by the caller for the startup regression.
set -euo pipefail
SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
# shellcheck source=flow_v2_live_lib.sh
source "$SCRIPT_DIR/flow_v2_live_lib.sh"
fv_preflight
fv_require_var TAKO_BASE_B
fv_require_var TAKO_PG_DSN_B
fv_require_var TAKO_WS_ROOT_B
fv_require_var TAKO_REDIS_ADDR_A
fv_require_var TAKO_REDIS_ADDR_B
fv_require_var TAKO_FLOW_BUILD_ID_A
fv_require_var TAKO_FLOW_BUILD_ID_B
fv_require_var TAKO_FLOW_MAX_DRIVERS_A
fv_require_var TAKO_FLOW_MAX_DRIVERS_B
fv_require_var TAKO_ENGINE_PID_A
fv_require_var TAKO_ENGINE_PID_B
fv_require_var TAKO_ENGINE_START_B
fv_require_var TAKO_ENGINE_BIN
fv_require_var TAKO_ENGINE_RESTART_B
fv_require_var TAKO_ENGINE_RESTART_PID_FILE_B
case "$TAKO_FLOW_MAX_DRIVERS_A" in ''|*[!0-9]*) fv_die 'TAKO_FLOW_MAX_DRIVERS_A must be an integer';; esac
[ "$TAKO_FLOW_MAX_DRIVERS_A" -ge 1 ] && [ "$TAKO_FLOW_MAX_DRIVERS_A" -le 16 ] || fv_die 'driver cap must be 1..16 for bounded acceptance'
fv_eq 'engines use the same PG DSN' "$TAKO_PG_DSN" "$TAKO_PG_DSN_B"
fv_eq 'engines use the same workspace root' "$TAKO_WS_ROOT" "$TAKO_WS_ROOT_B"
fv_eq 'engines use the same Redis address' "$TAKO_REDIS_ADDR_A" "$TAKO_REDIS_ADDR_B"
fv_eq 'engines use the same binary build' "$TAKO_FLOW_BUILD_ID_A" "$TAKO_FLOW_BUILD_ID_B"
[ "$TAKO_FLOW_MAX_DRIVERS_A" = "$TAKO_FLOW_MAX_DRIVERS_B" ] || fv_die 'both replicas must expose the same tested tenant driver cap'
[ "$TAKO_ENGINE_PID_A" != "$TAKO_ENGINE_PID_B" ] || fv_die 'two distinct engine PIDs are required'
for pid in "$TAKO_ENGINE_PID_A" "$TAKO_ENGINE_PID_B"; do kill -0 "$pid" 2>/dev/null || fv_die "engine PID $pid is not alive"; done
[ "$(fv_process_start "$TAKO_ENGINE_PID_B")" = "$TAKO_ENGINE_START_B" ] || fv_die "engine B PID/start identity mismatch"
for pid in "$TAKO_ENGINE_PID_A" "$TAKO_ENGINE_PID_B"; do
  args=$(ps -o args= -p "$pid")
  case "$args" in *"$TAKO_ENGINE_BIN"*) ;; *) fv_die "engine PID $pid is not the approved binary";; esac
done
fv_need redis-cli
[ "$(redis-cli -u "$TAKO_REDIS_ADDR_A" PING)" = PONG ] || fv_die 'Redis A is unreachable'
[ "$(redis-cli -u "$TAKO_REDIS_ADDR_B" PING)" = PONG ] || fv_die 'Redis B is unreachable'
BASE_B="${TAKO_BASE_B%/}"
code=$(curl -sS --max-time 10 -o /dev/null -w '%{http_code}' "$BASE_B/api/sessions") || fv_die 'engine B unreachable'
[ "$code" = 401 ] || fv_die "engine B unauthenticated sessions returned HTTP $code"
"$FV_PSQL" "$TAKO_PG_DSN_B" -tAc 'SELECT 1' >/dev/null || fv_die 'engine B PG is unreachable'
fv_ok 'two-engine HTTP/PG/Redis/workspace/build preflight'
LOCK_PID=''; FLOCK_PID=''
cleanup() {
  [ -z "$LOCK_PID" ] || wait "$LOCK_PID" 2>/dev/null || true
  [ -z "$FLOCK_PID" ] || wait "$FLOCK_PID" 2>/dev/null || true
  fv_cleanup_tmp
}
trap cleanup EXIT

# A real model-driven Flow supplies a valid immutable script for scheduler-only
# contention fixtures. Each fixture is then claimed by the actual Claim loop.
fv_signup replica
fv_create_flow abc
fv_wait_status "$FID" succeeded "$FV_TIMEOUT"
TEMPLATE="$FID"
SCRIPT=$(fv_sql "SELECT script FROM flow_runs WHERE id='$(fv_sql_literal "$TEMPLATE")'")
CAP="$TAKO_FLOW_MAX_DRIVERS_A"
BATCH_PREFIX="fv2_$(date +%s)_$RANDOM"

fv_seed_batch() { # prefix count script; prints IDs and creates queued rows
  local prefix="$1" count="$2" script="$3" i id
  : > "$FV_TMP/$prefix.ids"
  for i in $(seq 1 "$count"); do
    id="${prefix}_$(python3 -c 'import secrets;print(secrets.token_hex(8))')"
    fv_clone_queued "$id" "$TEMPLATE" "$prefix" "$script"
    printf '%s\n' "$id" >> "$FV_TMP/$prefix.ids"
  done
}
fv_stop_ids() { # file
  local id code
  while IFS= read -r id; do
    [ -n "$id" ] || continue
    fv_auth_http POST "/api/flows/$id/stop" '{}'
    code=$(fv_code)
    case "$FV_HTTP_CODE:$code" in 200:0|202:0) ;; *) fv_fail "stop $id HTTP $FV_HTTP_CODE code $code";; esac
  done < "$1"
}
fv_wait_all_stopped() { # file timeout
  local id deadline=$((SECONDS+$2)) pending
  while [ "$SECONDS" -lt "$deadline" ]; do
    pending=0
    while IFS= read -r id; do
      [ -n "$id" ] || continue
      [ "$(fv_sql "SELECT count(*) FROM flow_runs f LEFT JOIN flow_executions e ON e.id=f.last_execution_id WHERE f.id='$(fv_sql_literal "$id")' AND f.stop_intent='' AND ((e.id IS NULL AND f.status='stopped') OR (e.id IS NOT NULL AND f.status='waiting_user'))")" = 1 ] || pending=$((pending+1))
    done < "$1"
    [ "$pending" = 0 ] && { fv_ok "all $(wc -l < "$1" | tr -d ' ') fixture Flows converged after stop"; return 0; }
    sleep 1
  done
  fv_fail "$pending fixture Flows did not converge after stop"
}

fv_stop_engine_b() {
  local pid="$TAKO_ENGINE_PID_B" start="$TAKO_ENGINE_START_B" deadline=$((SECONDS+30)) now state
  [ "$(fv_process_start "$pid")" = "$start" ] || fv_fail 'refusing to stop reused engine B identity'
  fv_stop_owned "$pid" "$start"
  while [ "$SECONDS" -lt "$deadline" ]; do
    now=$(fv_process_start "$pid" 2>/dev/null || true)
    state=$(ps -o stat= -p "$pid" 2>/dev/null | tr -d ' ' || true)
    if [ "$now" = "$start" ] && [[ "$state" != Z* ]]; then
      sleep 0.2
    else
      fv_ok 'stopped exact engine B identity'; return 0
    fi
  done
  fv_fail 'engine B did not stop after SIGTERM'
}
fv_restart_engine_b() {
  ( eval "$TAKO_ENGINE_RESTART_B" ) || fv_fail 'engine B restart command failed'
  local deadline=$((SECONDS+120)) pid='' code args
  while [ "$SECONDS" -lt "$deadline" ]; do
    [ -s "$TAKO_ENGINE_RESTART_PID_FILE_B" ] && pid=$(cat "$TAKO_ENGINE_RESTART_PID_FILE_B")
    code=$(curl -sS --max-time 3 -o /dev/null -w '%{http_code}' "$BASE_B/api/sessions" 2>/dev/null || true)
    if [ -n "$pid" ] && kill -0 "$pid" 2>/dev/null && [ "$code" = 401 ]; then
      args=$(ps -o args= -p "$pid")
      case "$args" in
        *"$TAKO_ENGINE_BIN"*)
          TAKO_ENGINE_PID_B="$pid"; TAKO_ENGINE_START_B=$(fv_process_start "$pid")
          fv_ok 'restarted exact engine B identity'; return 0
          ;;
      esac
    fi
    sleep 0.5
  done
  fv_fail 'restarted engine B did not become ready'
}

# Simultaneously queued rows are contended by both replicas. A Flow can have
# only one attempt even when both supervisors scan it in the same interval.
fv_seed_batch "${BATCH_PREFIX}_claim" 12 'result = {"claimed": True}'
while IFS= read -r id; do fv_wait_status "$id" succeeded 180; done < "$FV_TMP/${BATCH_PREFIX}_claim.ids"
fv_eq 'contended batch has exactly one execution per Flow' 12 "$(fv_sql "SELECT count(*) FROM (SELECT flow_id FROM flow_executions WHERE flow_id LIKE '${BATCH_PREFIX}_claim_%' GROUP BY flow_id HAVING count(*)=1) q")"
fv_eq 'contended batch has no duplicate attempts' 0 "$(fv_sql "SELECT count(*) FROM flow_executions WHERE flow_id LIKE '${BATCH_PREFIX}_claim_%' AND attempt_no<>1")"
fv_eq 'all claimed Drivers belong to the two tested owners' 0 "$(fv_sql "SELECT count(*) FROM flow_driver_instances i JOIN flow_executions e ON e.driver_instance_id=i.instance_id WHERE e.flow_id LIKE '${BATCH_PREFIX}_claim_%' AND i.owner_pid NOT IN ($TAKO_ENGINE_PID_A,$TAKO_ENGINE_PID_B)")"
fv_eq 'all claimed Drivers use the tested build' 0 "$(fv_sql "SELECT count(*) FROM flow_executions WHERE flow_id LIKE '${BATCH_PREFIX}_claim_%' AND binary_build_id<>'$(fv_sql_literal "$TAKO_FLOW_BUILD_ID_A")'")"

# Replica A owns a live Flow. Restarting same-host replica B must verify A's
# persisted owner identity and leave A's Driver and execution untouched.
fv_stop_engine_b
fv_create_flow crash
OWNER_FLOW="$FID"
fv_wait_sql "SELECT count(*) FROM flow_executions e JOIN flow_driver_instances i ON i.instance_id=e.driver_instance_id WHERE e.flow_id='$(fv_sql_literal "$OWNER_FLOW")' AND e.status='running' AND i.owner_pid=$TAKO_ENGINE_PID_A" 1 120 'replica A owns live Flow before B restart'
OWNER_EXECUTION=$(fv_sql "SELECT id FROM flow_executions WHERE flow_id='$(fv_sql_literal "$OWNER_FLOW")'")
OWNER_INSTANCE=$(fv_sql "SELECT driver_instance_id FROM flow_executions WHERE id='$(fv_sql_literal "$OWNER_EXECUTION")'")
OWNER_DRIVER_PID=$(fv_sql "SELECT pid FROM flow_driver_instances WHERE instance_id='$(fv_sql_literal "$OWNER_INSTANCE")'")
OWNER_DRIVER_START=$(fv_sql "SELECT process_start FROM flow_driver_instances WHERE instance_id='$(fv_sql_literal "$OWNER_INSTANCE")'")
[ "$(fv_process_start "$OWNER_DRIVER_PID")" = "$OWNER_DRIVER_START" ] || fv_fail 'replica A Driver identity was not live before B restart'
fv_restart_engine_b
sleep 5
fv_eq 'B startup preserves A-owned Flow status' running "$(fv_field "$OWNER_FLOW" status)"
fv_eq 'B startup preserves A-owned execution identity' "$OWNER_EXECUTION" "$(fv_sql "SELECT last_execution_id FROM flow_runs WHERE id='$(fv_sql_literal "$OWNER_FLOW")'")"
fv_eq 'B startup creates no takeover execution' 1 "$(fv_sql "SELECT count(*) FROM flow_executions WHERE flow_id='$(fv_sql_literal "$OWNER_FLOW")'")"
fv_eq 'B startup preserves A Driver PID' "$OWNER_DRIVER_PID" "$(fv_sql "SELECT pid FROM flow_driver_instances WHERE instance_id='$(fv_sql_literal "$OWNER_INSTANCE")'")"
fv_eq 'B startup leaves exact A Driver alive' "$OWNER_DRIVER_START" "$(fv_process_start "$OWNER_DRIVER_PID")"
fv_auth_http POST "/api/flows/$OWNER_FLOW/stop" '{}'
case "$FV_HTTP_CODE:$(fv_code)" in 200:0|202:0) fv_ok 'stop A-owned Flow after B startup regression';; *) fv_fail "stop A-owned Flow HTTP $FV_HTTP_CODE code $(fv_code)";; esac
printf '%s\n' "$OWNER_FLOW" > "$FV_TMP/owner-flow.ids"
fv_wait_all_stopped "$FV_TMP/owner-flow.ids" "$FV_TIMEOUT"

# The tenant cap is enforced across replicas, not per process. cap+2 held Flows
# leave real Drivers running; excess rows must remain queued with no execution.
HOLD_SCRIPT=${SCRIPT//FLOW_V2_SCENARIO=abc/FLOW_V2_SCENARIO=crash}
HOLD_SCRIPT=${HOLD_SCRIPT//FLOW_V2_CALL=B/FLOW_V2_CALL=B FLOW_V2_DELAY=300}
fv_seed_batch "${BATCH_PREFIX}_quota" "$((CAP+2))" "$HOLD_SCRIPT"
fv_wait_sql "SELECT count(*) FROM flow_executions e JOIN flow_runs f ON f.id=e.flow_id WHERE f.tenant_id='$(fv_sql_literal "$TEN")' AND f.id LIKE '${BATCH_PREFIX}_quota_%' AND e.status='running'" "$CAP" 180 'cross-replica tenant driver cap reached'
fv_eq 'quota excess remains queued' 2 "$(fv_sql "SELECT count(*) FROM flow_runs WHERE id LIKE '${BATCH_PREFIX}_quota_%' AND status='queued'")"
fv_eq 'quota creates exactly cap executions' "$CAP" "$(fv_sql "SELECT count(*) FROM flow_executions WHERE flow_id LIKE '${BATCH_PREFIX}_quota_%'")"
fv_stop_ids "$FV_TMP/${BATCH_PREFIX}_quota.ids"
fv_wait_all_stopped "$FV_TMP/${BATCH_PREFIX}_quota.ids" "$FV_TIMEOUT"
fv_eq 'stopped quota Flows leave no stop intent' 0 "$(fv_sql "SELECT count(*) FROM flow_runs WHERE id LIKE '${BATCH_PREFIX}_quota_%' AND stop_intent<>''")"
fv_eq 'stopped quota Flows leave no active calls' 0 "$(fv_sql "SELECT count(*) FROM flow_agent_calls c JOIN flow_runs f ON f.id=c.flow_id WHERE f.id LIKE '${BATCH_PREFIX}_quota_%' AND c.status IN ('queued','running')")"
fv_eq 'stopped quota Flows release call storage' 0 "$(fv_sql "SELECT count(*) FROM flow_call_reservations r JOIN flow_agent_calls c ON c.id=r.call_id JOIN flow_runs f ON f.id=c.flow_id WHERE f.id LIKE '${BATCH_PREFIX}_quota_%' AND r.released_at IS NULL")"

# Target tenant lock is flow-tenant:<tenant>. Holding it must block Claim on
# both replicas. This deliberately detects a process-local or differently keyed
# implementation rather than accepting eventual execution as success.
LOCK_KEY="flow-tenant:$TEN"
LOCK_MARKER="flow_tenant_lock_${BATCH_PREFIX}"
"$FV_PSQL" "$TAKO_PG_DSN_B" -tAc "SELECT pg_advisory_xact_lock(hashtextextended('$(fv_sql_literal "$LOCK_KEY")',0)); SELECT pg_sleep(12); /* $LOCK_MARKER */" >"$FV_TMP/tenant-lock.log" 2>&1 &
LOCK_PID=$!
for _ in $(seq 1 30); do
  held=$("$FV_PSQL" "$TAKO_PG_DSN_B" -tAc "SELECT count(*) FROM pg_locks l JOIN pg_stat_activity a ON a.pid=l.pid WHERE l.locktype='advisory' AND l.granted AND a.query LIKE '%$LOCK_MARKER%'")
  [ "$held" = 1 ] && break
  kill -0 "$LOCK_PID" 2>/dev/null || fv_fail 'tenant advisory lock holder exited before acquiring the lock'
  sleep 1
done
[ "${held:-0}" = 1 ] || fv_fail 'target tenant advisory lock was not acquired'
fv_seed_batch fv2_tenantlock 1 'result = {"locked": True}'
TENANT_LOCK_FLOW=$(head -1 "$FV_TMP/fv2_tenantlock.ids")
sleep 5
kill -0 "$LOCK_PID" 2>/dev/null || fv_fail 'tenant advisory lock ended before the blocking assertion'
fv_eq 'target tenant advisory lock blocks both Claim loops' 0 "$(fv_sql "SELECT count(*) FROM flow_executions WHERE flow_id='$(fv_sql_literal "$TENANT_LOCK_FLOW")'")"
wait "$LOCK_PID"; LOCK_PID=''
fv_wait_status "$TENANT_LOCK_FLOW" succeeded 120

# A draining build rejects new Claim while it is registered, then permits the
# same queued row after release. No process is stopped to create this state.
fv_sql "INSERT INTO flow_draining_builds(binary_build_id,requested_at,drain_after,force_after) VALUES('$(fv_sql_literal "$TAKO_FLOW_BUILD_ID_A")',now(),now()+interval '1 hour',now()+interval '2 hours') ON CONFLICT(binary_build_id) DO UPDATE SET released_at=NULL,requested_at=now(),drain_after=now()+interval '1 hour',force_after=now()+interval '2 hours'" >/dev/null
fv_seed_batch fv2_drain 1 'result = {"drained": True}'
DRAIN_FLOW=$(head -1 "$FV_TMP/fv2_drain.ids")
sleep 8
fv_eq 'draining build blocks Claim' 0 "$(fv_sql "SELECT count(*) FROM flow_executions WHERE flow_id='$(fv_sql_literal "$DRAIN_FLOW")'")"
fv_sql "UPDATE flow_draining_builds SET released_at=now() WHERE binary_build_id='$(fv_sql_literal "$TAKO_FLOW_BUILD_ID_A")'" >/dev/null
fv_wait_status "$DRAIN_FLOW" succeeded 120

# Publish/delete use the same workspace advisory lock and shared-runtime flock.
# Hold both, call delete through replica B, and require a prompt conflict. A
# blocking call, successful deletion, or generic 500 is a failed contract.
body=$(jq -cn --arg n "fv2-delete-$(date +%s)" '{name:$n}')
fv_auth_http POST /api/workspaces "$body"; fv_expect 201 0 'create delete-lock workspace'
DELETE_WID=$(jq -r '.data.workspace.id' "$FV_RESP")
DELETE_PROJECT="$FV_WS_ROOT/tenants/$TEN/workspaces/$DELETE_WID"
mkdir -p "$DELETE_PROJECT/runtime"
PUB_KEY="workspace-pub:$DELETE_WID"
PUB_MARKER="flow_publish_lock_${BATCH_PREFIX}"
"$FV_PSQL" "$TAKO_PG_DSN_B" -tAc "SELECT pg_advisory_xact_lock(hashtextextended('$(fv_sql_literal "$PUB_KEY")',0)); SELECT pg_sleep(12); /* $PUB_MARKER */" >"$FV_TMP/publish-lock.log" 2>&1 &
LOCK_PID=$!
python3 - "$DELETE_PROJECT/runtime/workspace-publish.lock" 25 "$FV_TMP/flock.ready" <<'PY' &
import fcntl, pathlib, sys, time
path = pathlib.Path(sys.argv[1])
with path.open('a+b') as handle:
    fcntl.flock(handle, fcntl.LOCK_EX)
    pathlib.Path(sys.argv[3]).write_text('ready\n')
    time.sleep(float(sys.argv[2]))
PY
FLOCK_PID=$!
held=0
for _ in $(seq 1 30); do
  held=$("$FV_PSQL" "$TAKO_PG_DSN_B" -tAc "SELECT count(*) FROM pg_locks l JOIN pg_stat_activity a ON a.pid=l.pid WHERE l.locktype='advisory' AND l.granted AND a.query LIKE '%$PUB_MARKER%'")
  [ "$held" = 1 ] && break
  kill -0 "$LOCK_PID" 2>/dev/null || fv_fail 'workspace publication lock holder exited before acquiring the lock'
  sleep 1
done
[ "${held:-0}" = 1 ] || fv_fail 'workspace publication advisory lock was not acquired'
for _ in $(seq 1 30); do [ -s "$FV_TMP/flock.ready" ] && break; sleep 1; done
[ -s "$FV_TMP/flock.ready" ] || fv_fail 'shared workspace flock was not acquired'
fv_http DELETE "/api/workspaces/$DELETE_WID" '' "$BASE_B" "$TOK"
fv_expect 409 117113 'publish/delete lock rejects deletion without waiting'
[ "$(ps -p "$LOCK_PID" -o stat= | tr -d ' ')" != Z ] || fv_fail 'delete waited for publication lock instead of failing promptly'
wait "$LOCK_PID"; LOCK_PID=''
kill -0 "$FLOCK_PID" 2>/dev/null || fv_fail 'flock probe ended before its independent assertion'
fv_http DELETE "/api/workspaces/$DELETE_WID" '' "$BASE_B" "$TOK"
fv_expect 409 117113 'shared runtime flock independently blocks deletion'
wait "$FLOCK_PID"; FLOCK_PID=''
fv_auth_http DELETE "/api/workspaces/$DELETE_WID"; fv_expect 200 0 'delete succeeds after both locks release'

# A heartbeat from a foreign host is evidence of staleness, not evidence that
# foreign processes are dead. Both replicas must leave the business row alone.
FOREIGN="fv2_mr_foreign_$(python3 -c 'import secrets;print(secrets.token_hex(8))')"
INSTANCE="fdi_$(python3 -c 'import secrets;print(secrets.token_hex(12))')"
EXECUTION="fex_$(python3 -c 'import secrets;print(secrets.token_hex(12))')"
TEMPLATE_Q=$(fv_sql_literal "$TEMPLATE")
FOREIGN_Q=$(fv_sql_literal "$FOREIGN")
INSTANCE_Q=$(fv_sql_literal "$INSTANCE")
EXECUTION_Q=$(fv_sql_literal "$EXECUTION")
fv_sql "BEGIN;
 INSERT INTO flow_runs (id,tenant_id,user_id,workspace_id,source_session_id,source_run_id,create_idempotency_key,goal,status,stop_intent,script,args_json,allow_agents,recovery_root,created_at,updated_at)
 SELECT '$FOREIGN_Q',tenant_id,user_id,workspace_id,source_session_id,'r_$FOREIGN_Q','k_$FOREIGN_Q','foreign-heartbeat','stopping','recover',script,args_json,allow_agents,'$FOREIGN_Q',now(),now()
 FROM flow_runs WHERE id='$TEMPLATE_Q';
 INSERT INTO flow_driver_instances(instance_id,binary_build_id,host_id,boot_id,pid,process_start,owner_pid,owner_process_start,state,last_heartbeat_at)
 VALUES('$(fv_sql_literal "$INSTANCE")','$(fv_sql_literal "$TAKO_FLOW_BUILD_ID_A")','foreign-$FOREIGN','foreign-boot',2147483647,'foreign-start',2147483647,'foreign-owner','active',now()-interval '1 hour');
 INSERT INTO flow_executions(id,flow_id,attempt_no,status,script,args_json,script_sha256,binary_build_id,driver_instance_id,driver_pid,driver_process_start,host_pgid,root_pids_json,last_heartbeat_at)
 SELECT '$(fv_sql_literal "$EXECUTION")',id,1,'running',script,args_json,(SELECT script_sha256 FROM flow_executions WHERE flow_id='$TEMPLATE_Q' ORDER BY attempt_no LIMIT 1),'$(fv_sql_literal "$TAKO_FLOW_BUILD_ID_A")','$(fv_sql_literal "$INSTANCE")',2147483647,'foreign-start',2147483647,jsonb_build_array(jsonb_build_object('role','driver','pid',2147483647,'pgid',2147483647,'processStart','foreign-start')),now()-interval '1 hour' FROM flow_runs WHERE id='$(fv_sql_literal "$FOREIGN")';
 UPDATE flow_runs SET last_execution_id='$(fv_sql_literal "$EXECUTION")' WHERE id='$(fv_sql_literal "$FOREIGN")';
 COMMIT;" >/dev/null
sleep 20
fv_eq 'both replicas preserve foreign stopping Flow' stopping "$(fv_field "$FOREIGN" status)"
fv_eq 'both replicas preserve foreign running execution' running "$(fv_sql "SELECT status FROM flow_executions WHERE id='$(fv_sql_literal "$EXECUTION")'")"
# Clean only this script's synthetic rows; no real process has this identity.
fv_sql "BEGIN;
 DELETE FROM flow_events WHERE flow_id='$(fv_sql_literal "$FOREIGN")' OR execution_id='$(fv_sql_literal "$EXECUTION")';
 DELETE FROM flow_executions WHERE id='$(fv_sql_literal "$EXECUTION")';
 DELETE FROM flow_driver_instances WHERE instance_id='$(fv_sql_literal "$INSTANCE")';
 DELETE FROM flow_runs WHERE id='$(fv_sql_literal "$FOREIGN")';
 COMMIT;" >/dev/null
printf 'FLOW_V2_MULTIREPLICA_COMPLETE assertions=%s\n' "$FV_P"
