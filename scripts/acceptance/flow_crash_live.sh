#!/usr/bin/env bash
# Flow v2 crash/recovery live acceptance. Requires an isolated engine and a real
# deterministic backend probe adapter; this script never simulates a crash.
# Run exactly one scheduler against its PG/Redis/workspace. The pre-Claim hook
# cannot identify a Flow yet; another scheduler can legitimately Claim the
# queued Flow while the launcher is paused. Test cross-replica Claim separately
# in flow_multireplica_live.sh.
#
# Probe adapter contract (TAKO_FLOW_CRASH_PROBE, executable):
#   arm --window WINDOW --target ROLE --output JSON
#       Blocks until the next matching Flow reaches WINDOW, then writes the
#       identity object and exits 0. Windows: launcher_before_release,
#       committed_before_release, released_before_exec, root_ready,
#       agent_running, host_running, driver_running, post_model_spool.
#       The *_running windows wait until call key b is running, then pause the
#       exact target (agent means B's agent); root_ready is before Host start.
#       ROLE is launcher|host|driver|agent|engine. JSON fields: role,pid,
#       processStart,pgid,executionId,ownerPid,ownerProcessStart,releasedAt,
#       rootCgroup,spoolPath. Empty executionId is valid before Claim commit.
#   assert-dead --identity JSON
#       Verifies PID+processStart no longer exists (not PID alone).
#   assert-alive --identity JSON
#       Verifies the exact process identity still exists.
#   assert-tree-empty --identity JSON
#       Independently enumerates the PGID (Darwin/Linux) or root cgroup (Linux)
#       and rejects every surviving non-zombie member.
#   abort --window WINDOW
#       Releases any armed pause and exits nonzero if it cannot prove release.
# The adapter must integrate with an opt-in engine test hook. It must pause
# before release bytes, after Claim commit, after release bytes but before exec,
# after root preparation, and at the named running process. Missing hooks are a
# red prerequisite, never a reason to skip a window.
set -euo pipefail
umask 077
SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
# shellcheck source=flow_v2_live_lib.sh
source "$SCRIPT_DIR/flow_v2_live_lib.sh"
fv_preflight
fv_crash_probe
fv_require_var TAKO_ENGINE_PID
fv_require_var TAKO_ENGINE_START
fv_require_var TAKO_ENGINE_BIN
fv_require_var TAKO_ENGINE_RESTART
fv_require_var TAKO_ENGINE_RESTART_PID_FILE
fv_require_var TAKO_FLOW_ROLE_ADMIN_DSN
fv_require_var TAKO_FLOW_ATTEST_HELPER
[ -x "$TAKO_FLOW_ATTEST_HELPER" ] || fv_die "TAKO_FLOW_ATTEST_HELPER must be executable"
[ "$(fv_process_start "$TAKO_ENGINE_PID")" = "$TAKO_ENGINE_START" ] || fv_die "TAKO_ENGINE_PID/start identity mismatch"
args=$(ps -o args= -p "$TAKO_ENGINE_PID")
case "$args" in *"$TAKO_ENGINE_BIN"*) ;; *) fv_die "TAKO_ENGINE_PID is not the approved engine binary";; esac

ARM_PID=''
ARM_START=''
ARM_ACTIVE=0
cleanup() {
  if [ "$ARM_ACTIVE" = 1 ]; then "$FV_CRASH_PROBE" abort --window "${ARM_WINDOW:-}" >/dev/null 2>&1 || true; fi
  [ -z "$ARM_PID" ] || fv_stop_owned "$ARM_PID" "$ARM_START" || true
  fv_cleanup_tmp
}
trap cleanup EXIT

fv_arm() { # window role output flow
  local window="$1" role="$2" output="$3" flow="$4"
  [ -n "$flow" ] || fv_fail 'crash arm requires an exact Flow identity'
  # Match probe _prepare_output: realpath(parent) + basename, so macOS
  # /var vs /private/var does not false-fail the arm-ready wait.
  output="$(cd "$(dirname "$output")" && pwd -P)/$(basename "$output")" || fv_fail "could not canonicalize arm output path"
  if [ "$ARM_ACTIVE" = 1 ]; then
    "$FV_CRASH_PROBE" abort --window "$ARM_WINDOW" >/dev/null 2>&1 || fv_fail "could not release previous probe window $ARM_WINDOW"
    ARM_ACTIVE=0
  fi
  ARM_WINDOW="$window"; ARM_OUTPUT="$output"; ARM_ACTIVE=1
  rm -f "$output"
  "$FV_CRASH_PROBE" arm --window "$window" --target "$role" --flow "$flow" --output "$output" >"$output.log" 2>&1 &
  ARM_PID=$!; ARM_START=$(fv_process_start "$ARM_PID")
  local deadline=$((SECONDS+10))
  while ! jq -e --arg output "$output" '.output==$output' "$TAKO_FLOW_CRASH_CONTROL/arm-ready.json" >/dev/null 2>&1; do
    if ! kill -0 "$ARM_PID" 2>/dev/null; then
      wait "$ARM_PID" || true
      fv_fail "crash probe exited before arming $window/$role; see $output.log"
    fi
    [ "$SECONDS" -lt "$deadline" ] || fv_fail "crash probe did not finish arming $window/$role"
    sleep 0.05
  done
}

fv_await_arm() { # role
  local role="$1" deadline=$((SECONDS+120))
  while [ ! -s "$ARM_OUTPUT" ]; do
    if ! kill -0 "$ARM_PID" 2>/dev/null; then
      wait "$ARM_PID" || true
      fv_fail "crash probe exited before $ARM_WINDOW was reached; see $ARM_OUTPUT.log"
    fi
    [ "$SECONDS" -lt "$deadline" ] || fv_fail "crash probe timeout at $ARM_WINDOW/$role"
    sleep 1
  done
  wait "$ARM_PID" || fv_fail "crash probe failed at $ARM_WINDOW/$role"
  ARM_PID=''; ARM_START=''
  jq -e --arg r "$role" '.role==$r and (.pid|type=="number") and (.pid>1) and
    (.processStart|type=="string" and length>0)' "$ARM_OUTPUT" >/dev/null || fv_fail "invalid probe identity at $ARM_WINDOW/$role"
  IDENTITY="$ARM_OUTPUT"
  fv_ok "probe reached $ARM_WINDOW/$role"
}
fv_kill() { # role
  local role pid start
  role=$(jq -r '.role' "$IDENTITY"); pid=$(jq -r '.pid' "$IDENTITY"); start=$(jq -r '.processStart' "$IDENTITY")
  [ "$role" = "$1" ] || fv_fail "probe returned $role, wanted $1"
  [ "$(fv_process_start "$pid")" = "$start" ] || fv_fail "refusing to kill reused/missing PID $pid"
  kill -9 "$pid"
  "$FV_CRASH_PROBE" assert-dead --identity "$IDENTITY" >/dev/null || fv_fail "$role process survived kill -9"
  fv_ok "kill -9 exact $role identity"
}
fv_assert_alive() {
  "$FV_CRASH_PROBE" assert-alive --identity "$IDENTITY" >/dev/null || fv_fail "$(jq -r .role "$IDENTITY") was not alive at required window"
  fv_ok "exact $(jq -r .role "$IDENTITY") identity alive"
}
fv_execution_count() { fv_sql "SELECT count(*) FROM flow_executions WHERE flow_id='$(fv_sql_literal "$1")'"; }
fv_crash_converged() { # flow expectCalls expectedExecutions [processIdentity]
  local flow="$1" calls="$2" executions="$3" identity="${4:-$IDENTITY}"
  fv_wait_status "$flow" waiting_user "$FV_TIMEOUT"
  "$FV_CRASH_PROBE" assert-tree-empty --identity "$identity" --timeout 60 >/dev/null || fv_fail "$flow process tree survived convergence"
  fv_ok "$flow complete process tree empty"
  fv_eq "$flow no new execution" "$executions" "$(fv_execution_count "$flow")"
  fv_wait_sql "SELECT count(*) FROM flow_executions WHERE flow_id='$(fv_sql_literal "$flow")' AND status='interrupted' AND finished_at IS NOT NULL" "$executions" 60 "$flow executions reconciled interrupted"
  if [ "$calls" -gt 0 ]; then
    fv_wait_sql "SELECT count(*) FROM flow_agent_calls WHERE flow_id='$(fv_sql_literal "$flow")' AND key='b' AND status='interrupted'" 1 60 "$flow B interrupted"
  fi
  fv_eq "$flow no continuation past crash" "$calls" "$(fv_sql "SELECT count(*) FROM flow_agent_calls WHERE flow_id='$(fv_sql_literal "$flow")'")"
  fv_eq "$flow no automatic retry execution" 0 "$(fv_sql "SELECT count(*) FROM flow_executions WHERE flow_id='$(fv_sql_literal "$flow")' AND attempt_no>1")"
  fv_eq "$flow every call had a storage reservation" "$calls" "$(fv_sql "SELECT count(*) FROM flow_call_reservations r JOIN flow_agent_calls c ON c.id=r.call_id WHERE c.flow_id='$(fv_sql_literal "$flow")'")"
  fv_wait_sql "SELECT count(*) FROM flow_call_reservations r JOIN flow_agent_calls c ON c.id=r.call_id WHERE c.flow_id='$(fv_sql_literal "$flow")' AND r.released_at IS NULL" 0 60 "$flow reservations released"
  fv_wait_sql "SELECT storage_reserved_bytes FROM flow_executions WHERE flow_id='$(fv_sql_literal "$flow")'" 0 60 "$flow execution reservation balance released"
  fv_eq "$flow no success notification" 0 "$(fv_sql "SELECT count(*) FROM agent_notifications WHERE kind='flow_finished' AND flow_id='$(fv_sql_literal "$flow")'")"
  fv_eq "$flow no Flow success notification" 0 "$(fv_sql "SELECT count(*) FROM flow_notifications WHERE kind='flow_succeeded' AND flow_id='$(fv_sql_literal "$flow")'")"
  fv_eq "$flow no published result" '' "$(fv_sql "SELECT coalesce(result_path,'') FROM flow_runs WHERE id='$(fv_sql_literal "$flow")'")"
}
fv_restart_engine() {
  # Caller supplies only a local start command; no deploy or broad process stop.
  ( eval "$TAKO_ENGINE_RESTART" ) || fv_fail "engine restart command failed"
  local deadline=$((SECONDS+120)) pid code
  while [ "$SECONDS" -lt "$deadline" ]; do
    [ -s "$TAKO_ENGINE_RESTART_PID_FILE" ] && pid=$(cat "$TAKO_ENGINE_RESTART_PID_FILE")
    code=$(curl -sS --max-time 3 -o /dev/null -w '%{http_code}' "$FV_BASE/api/sessions" 2>/dev/null || true)
    if [ -n "${pid:-}" ] && kill -0 "$pid" 2>/dev/null && [ "$code" = 401 ]; then
      TAKO_ENGINE_PID="$pid"; TAKO_ENGINE_START=$(fv_process_start "$pid")
      args=$(ps -o args= -p "$pid")
      case "$args" in *"$TAKO_ENGINE_BIN"*) fv_ok "same-host engine restart"; return 0;; esac
    fi
    sleep 1
  done
  fv_fail "restarted engine did not become ready"
}

fv_signup crash
# A completed template supplies an immutable script without leaving a live
# process behind when later scenarios deliberately kill the engine.
fv_create_flow abc
fv_wait_status "$FID" succeeded "$FV_TIMEOUT"
TEMPLATE="$FID"
SCRIPT=$(fv_sql "SELECT script FROM flow_runs WHERE id='$(fv_sql_literal "$TEMPLATE")'")

# 1. Launcher dies before Claim: no execution/business state may be invented.
# Stop the still-queued Flow while the exact launcher is paused; otherwise the
# next scheduler tick may legitimately Claim it with a new launcher after kill.
BEFORE_RELEASE=$(python3 -c 'import secrets;print("fv2_before_"+secrets.token_hex(8))')
fv_arm launcher_before_release launcher "$FV_TMP/before-release.json" "$BEFORE_RELEASE"
fv_clone_queued "$BEFORE_RELEASE" "$TEMPLATE" 'launcher-before-release' 'result = {"ok": True}'
fv_await_arm launcher
fv_auth_http POST "/api/flows/$BEFORE_RELEASE/stop" '{}'; fv_expect 200 0 'stop uncommitted Flow'
fv_kill launcher
fv_eq 'launcher-before-release has no committed execution' 0 "$(fv_execution_count "$BEFORE_RELEASE")"
fv_wait_status "$BEFORE_RELEASE" stopped 30

# 2. Claim committed but release bytes not sent: supervisor, not a new Driver,
# must converge the one interrupted attempt after exact launcher death.
COMMITTED=$(python3 -c 'import secrets;print("fv2_committed_"+secrets.token_hex(8))')
fv_arm committed_before_release launcher "$FV_TMP/committed.json" "$COMMITTED"
fv_clone_queued "$COMMITTED" "$TEMPLATE" 'committed-before-release' 'result = {"ok": True}'
fv_await_arm launcher
fv_kill launcher
fv_eq 'committed window has one execution' 1 "$(fv_execution_count "$COMMITTED")"
fv_eq 'committed window not released' '' "$(jq -r '.releasedAt // ""' "$IDENTITY")"
fv_crash_converged "$COMMITTED" 0 1

# 3. Release committed but no exec/root: empty root_cgroup must not make the
# orphan-clearance check skip PID/PGID verification.
RELEASED=$(python3 -c 'import secrets;print("fv2_released_"+secrets.token_hex(8))')
fv_arm released_before_exec launcher "$FV_TMP/released.json" "$RELEASED"
fv_clone_queued "$RELEASED" "$TEMPLATE" 'released-before-exec' 'result = {"ok": True}'
fv_await_arm launcher
fv_kill launcher
fv_eq 'released window has one execution' 1 "$(fv_execution_count "$RELEASED")"
[ -n "$(jq -r '.releasedAt // ""' "$IDENTITY")" ] || fv_fail 'release timestamp missing at released_before_exec'
fv_eq 'released window has no prepared root' '' "$(jq -r '.rootCgroup // ""' "$IDENTITY")"
fv_crash_converged "$RELEASED" 0 1

# 4. Owner engine dies in that same pre-exec window. The launcher must remain
# alive by exact identity until restart, when same-host startup reconciliation
# must clear that persisted process tree and converge PostgreSQL state.
OWNER_DEATH=$(python3 -c 'import secrets;print("fv2_owner_"+secrets.token_hex(8))')
fv_arm released_before_exec launcher "$FV_TMP/owner-death.json" "$OWNER_DEATH"
fv_clone_queued "$OWNER_DEATH" "$TEMPLATE" 'owner-death-before-exec' 'result = {"ok": True}'
fv_await_arm launcher
cp "$IDENTITY" "$FV_TMP/owner-launcher.json"
OWNER_JSON=$(jq -c --argjson pid "$TAKO_ENGINE_PID" --arg start "$TAKO_ENGINE_START" \
  '{role:"engine",flowId:.flowId,pid:$pid,processStart:$start}' "$IDENTITY")
printf '%s' "$OWNER_JSON" > "$FV_TMP/owner-engine.json"
IDENTITY="$FV_TMP/owner-engine.json"
fv_kill engine
IDENTITY="$FV_TMP/owner-launcher.json"
fv_assert_alive
fv_restart_engine
"$FV_CRASH_PROBE" assert-dead --identity "$FV_TMP/owner-launcher.json" --timeout 60 >/dev/null || fv_fail 'restart did not clear the exact pre-exec launcher'
fv_ok 'restart cleared exact pre-exec launcher'
fv_crash_converged "$OWNER_DEATH" 0 1

# Root preparation completed but no Host/agent has started. Driver death must
# converge the prepared execution without inventing a call.
ROOT_READY=$(python3 -c 'import secrets;print("fv2_root_"+secrets.token_hex(8))')
fv_arm root_ready driver "$FV_TMP/root-ready.json" "$ROOT_READY"
fv_clone_queued "$ROOT_READY" "$TEMPLATE" 'kill-driver-at-root-ready' 'result = {"ok": True}'
fv_await_arm driver
fv_kill driver
fv_crash_converged "$ROOT_READY" 0 1

# 5. Independent process deaths after root preparation. Every case leaves A's
# completed receipt, interrupts B, and never runs C or retries automatically.
for role in host driver agent; do
  FLOW=$(python3 -c 'import secrets;print("fv2_'"$role"'_"+secrets.token_hex(8))')
  fv_arm "${role}_running" "$role" "$FV_TMP/$role.json" "$FLOW"
  ROLE_SCRIPT=${SCRIPT//FLOW_V2_SCENARIO=abc/FLOW_V2_SCENARIO=crash}
  ROLE_SCRIPT=${ROLE_SCRIPT//FLOW_V2_CALL=B/FLOW_V2_CALL=B FLOW_V2_DELAY=300}
  fv_clone_queued "$FLOW" "$TEMPLATE" "kill-$role" "$ROLE_SCRIPT"
  fv_await_arm "$role"
  fv_kill "$role"
  fv_crash_converged "$FLOW" 2 1
  fv_eq "$role crash keeps A partial usage" 26 "$(fv_sql "SELECT coalesce(sum(input_tokens+output_tokens),0) FROM flow_agent_calls WHERE flow_id='$(fv_sql_literal "$FLOW")'")"
done

# An ordinary background command stays in B's process group. Killing B must
# clear that descendant too; checking only B's PID would miss this regression.
ORPHAN_FLOW=$(python3 -c 'import secrets;print("fv2_orphan_"+secrets.token_hex(8))')
ORPHAN_SCRIPT='a = agent("FLOW_V2_SCENARIO=orphan FLOW_V2_CALL=A", agent="researcher", key="a")
b = agent("FLOW_V2_SCENARIO=orphan FLOW_V2_CALL=B FLOW_V2_PROBE=orphan FLOW_V2_DELAY=300", agent="coder", key="b")
c = agent("FLOW_V2_SCENARIO=orphan FLOW_V2_CALL=C", agent="researcher", key="c")
result = {"a": a, "b": b, "c": c}'
fv_clone_queued "$ORPHAN_FLOW" "$TEMPLATE" 'kill-agent-with-background-child' "$ORPHAN_SCRIPT" '["researcher","coder"]'
ORPHAN_PID_FILE=''
deadline=$((SECONDS+120))
while [ "$SECONDS" -lt "$deadline" ]; do
  ORPHAN_PID_FILE=$(find "$PROJECT/runtime/flows/$ORPHAN_FLOW" -type f -name flow-v2-orphan.pid -print -quit 2>/dev/null || true)
  [ -n "$ORPHAN_PID_FILE" ] && [ -s "$ORPHAN_PID_FILE" ] && break
  sleep 0.2
done
[ -n "$ORPHAN_PID_FILE" ] && [ -s "$ORPHAN_PID_FILE" ] || fv_fail 'background child did not publish its PID'
ORPHAN_CHILD_PID=$(tr -d '[:space:]' < "$ORPHAN_PID_FILE")
case "$ORPHAN_CHILD_PID" in ''|*[!0-9]*) fv_fail 'background child PID is invalid';; esac
ORPHAN_AGENT_PID=$(fv_sql "SELECT pid FROM flow_agent_calls WHERE flow_id='$(fv_sql_literal "$ORPHAN_FLOW")' AND key='b'")
ORPHAN_AGENT_START=$(fv_sql "SELECT process_start FROM flow_agent_calls WHERE flow_id='$(fv_sql_literal "$ORPHAN_FLOW")' AND key='b'")
ORPHAN_PGID=$(fv_sql "SELECT pgid FROM flow_agent_calls WHERE flow_id='$(fv_sql_literal "$ORPHAN_FLOW")' AND key='b'")
ORPHAN_CGROUP=$(fv_sql "SELECT cgroup FROM flow_agent_calls WHERE flow_id='$(fv_sql_literal "$ORPHAN_FLOW")' AND key='b'")
[ "$(ps -o pgid= -p "$ORPHAN_CHILD_PID" | tr -d ' ')" = "$ORPHAN_PGID" ] || fv_fail 'background child is not in B process group'
ORPHAN_CHILD_START=$(fv_process_start "$ORPHAN_CHILD_PID")
jq -cn --arg flow "$ORPHAN_FLOW" --argjson pid "$ORPHAN_CHILD_PID" --arg start "$ORPHAN_CHILD_START" \
  --argjson pgid "$ORPHAN_PGID" --arg cgroup "$ORPHAN_CGROUP" \
  '{role:"agent",flowId:$flow,pid:$pid,processStart:$start,pgid:$pgid,rootCgroup:$cgroup}' > "$FV_TMP/orphan-child.json"
IDENTITY="$FV_TMP/orphan-child.json"; fv_assert_alive
jq -cn --arg flow "$ORPHAN_FLOW" --argjson pid "$ORPHAN_AGENT_PID" --arg start "$ORPHAN_AGENT_START" --argjson pgid "$ORPHAN_PGID" \
  '{role:"agent",flowId:$flow,pid:$pid,processStart:$start,pgid:$pgid}' > "$FV_TMP/orphan-agent.json"
IDENTITY="$FV_TMP/orphan-agent.json"; fv_kill agent
fv_crash_converged "$ORPHAN_FLOW" 2 1 "$FV_TMP/orphan-child.json"
"$FV_CRASH_PROBE" assert-dead --identity "$FV_TMP/orphan-child.json" --timeout 10 >/dev/null || fv_fail 'background child survived leader death'
fv_ok 'background child identity dead after leader death'

# Engine death after exec leaves an independently running Driver. The Driver's
# owner-loss check and same-host startup reconciliation must clear that exact
# process tree; no other host may take over the attempt.
POST_EXEC_ENGINE=$(python3 -c 'import secrets;print("fv2_engine_"+secrets.token_hex(8))')
fv_arm driver_running driver "$FV_TMP/post-exec-engine.json" "$POST_EXEC_ENGINE"
POST_EXEC_SCRIPT=${SCRIPT//FLOW_V2_SCENARIO=abc/FLOW_V2_SCENARIO=crash}
POST_EXEC_SCRIPT=${POST_EXEC_SCRIPT//FLOW_V2_CALL=B/FLOW_V2_CALL=B FLOW_V2_DELAY=300}
fv_clone_queued "$POST_EXEC_ENGINE" "$TEMPLATE" 'kill-engine-after-exec' "$POST_EXEC_SCRIPT"
fv_await_arm driver
cp "$IDENTITY" "$FV_TMP/post-exec-driver.json"
printf '%s' "$(jq -c --argjson pid "$TAKO_ENGINE_PID" --arg start "$TAKO_ENGINE_START" '{role:"engine",flowId:.flowId,pid:$pid,processStart:$start}' "$IDENTITY")" > "$FV_TMP/post-exec-owner.json"
IDENTITY="$FV_TMP/post-exec-owner.json"; fv_kill engine
IDENTITY="$FV_TMP/post-exec-driver.json"; fv_assert_alive
fv_restart_engine
fv_crash_converged "$POST_EXEC_ENGINE" 2 1

# 6a. Agent-only death leaves the engine alive. Local supervision must replay the
# signed spool before it recovers calls and completes the Driver instance.
LOCAL_SPOOL_DAILY_BEFORE=$(fv_sql "SELECT coalesce(sum(tokens),0) FROM tenant_usage_daily WHERE tenant_id='$(fv_sql_literal "$TEN")'")
LOCAL_SPOOL_FLOW=$(python3 -c 'import secrets;print("fv2_spool_local_"+secrets.token_hex(8))')
fv_arm post_model_spool agent "$FV_TMP/spool-local.json" "$LOCAL_SPOOL_FLOW"
LOCAL_SPOOL_SCRIPT=${SCRIPT//FLOW_V2_SCENARIO=abc/FLOW_V2_SCENARIO=spool}
LOCAL_SPOOL_SCRIPT=${LOCAL_SPOOL_SCRIPT//FLOW_V2_CALL=B/FLOW_V2_CALL=B FLOW_V2_DELAY=300}
LOCAL_SPOOL_SCRIPT=${LOCAL_SPOOL_SCRIPT//FLOW_V2_DELAY=300/FLOW_V2_DELAY=1}
fv_clone_queued "$LOCAL_SPOOL_FLOW" "$TEMPLATE" 'signed-spool-local-supervision' "$LOCAL_SPOOL_SCRIPT"
fv_await_arm agent
[ -f "$(jq -r '.spoolPath // empty' "$IDENTITY")" ] || fv_fail 'local spool probe did not expose a signed B spool file'
fv_kill agent
[ "$(fv_process_start "$TAKO_ENGINE_PID")" = "$TAKO_ENGINE_START" ] || fv_fail 'engine identity changed during agent-only crash'
fv_crash_converged "$LOCAL_SPOOL_FLOW" 2 1
fv_wait_sql "SELECT count(*) FROM flow_model_receipts r JOIN flow_agent_calls c ON c.id=r.call_id WHERE c.flow_id='$(fv_sql_literal "$LOCAL_SPOOL_FLOW")'" 2 120 'local supervision replayed signed receipts exactly once'
fv_eq 'local supervision recovered A+B usage is 52' 52 "$(fv_sql "SELECT coalesce(sum(input_tokens+output_tokens),0) FROM flow_agent_calls WHERE flow_id='$(fv_sql_literal "$LOCAL_SPOOL_FLOW")'")"
fv_wait_sql "SELECT coalesce(sum(tokens),0) FROM tenant_usage_daily WHERE tenant_id='$(fv_sql_literal "$TEN")'" "$((LOCAL_SPOOL_DAILY_BEFORE+52))" 60 'local supervision daily accounting increases by 52'

# 6b. The same spool loss during engine death is recovered by startup reconciliation.
SPOOL_DAILY_BEFORE=$(fv_sql "SELECT coalesce(sum(tokens),0) FROM tenant_usage_daily WHERE tenant_id='$(fv_sql_literal "$TEN")'")
SPOOL_FLOW=$(python3 -c 'import secrets;print("fv2_spool_"+secrets.token_hex(8))')
fv_arm post_model_spool agent "$FV_TMP/spool.json" "$SPOOL_FLOW"
SPOOL_SCRIPT=${SCRIPT//FLOW_V2_SCENARIO=abc/FLOW_V2_SCENARIO=spool}
SPOOL_SCRIPT=${SPOOL_SCRIPT//FLOW_V2_CALL=B/FLOW_V2_CALL=B FLOW_V2_DELAY=300}
SPOOL_SCRIPT=${SPOOL_SCRIPT//FLOW_V2_DELAY=300/FLOW_V2_DELAY=1}
fv_clone_queued "$SPOOL_FLOW" "$TEMPLATE" 'signed-spool-recovery' "$SPOOL_SCRIPT"
fv_await_arm agent
SPOOL_PATH=$(jq -r '.spoolPath // empty' "$IDENTITY")
[ -n "$SPOOL_PATH" ] && [ -f "$SPOOL_PATH" ] || fv_fail 'probe did not expose a real signed B spool file'
cp "$IDENTITY" "$FV_TMP/spool-agent.json"
fv_kill agent
printf '%s' "$(jq -c --argjson pid "$TAKO_ENGINE_PID" --arg start "$TAKO_ENGINE_START" '{role:"engine",flowId:.flowId,pid:$pid,processStart:$start}' "$IDENTITY")" > "$FV_TMP/spool-owner.json"
IDENTITY="$FV_TMP/spool-owner.json"; fv_kill engine
fv_restart_engine
fv_crash_converged "$SPOOL_FLOW" 2 1 "$FV_TMP/spool-agent.json"
fv_wait_sql "SELECT count(*) FROM flow_model_receipts r JOIN flow_agent_calls c ON c.id=r.call_id WHERE c.flow_id='$(fv_sql_literal "$SPOOL_FLOW")'" 2 120 'signed spool receipts recovered exactly once'
fv_eq 'recovered A+B usage is 52' 52 "$(fv_sql "SELECT coalesce(sum(input_tokens+output_tokens),0) FROM flow_agent_calls WHERE flow_id='$(fv_sql_literal "$SPOOL_FLOW")'")"
fv_eq 'A+B daily accounting increases by 52' "$((SPOOL_DAILY_BEFORE+52))" "$(fv_sql "SELECT coalesce(sum(tokens),0) FROM tenant_usage_daily WHERE tenant_id='$(fv_sql_literal "$TEN")'")"

# 7. A stale foreign-host heartbeat only marks unhealthy. It cannot prove that
# foreign PID/PGID/cgroup members are gone and must not converge business state.
FOREIGN=$(python3 -c 'import secrets;print("fv2_foreign_"+secrets.token_hex(8))')
INSTANCE="fdi_$(python3 -c 'import secrets;print(secrets.token_hex(12))')"
EXECUTION="fex_$(python3 -c 'import secrets;print(secrets.token_hex(12))')"
TEMPLATE_Q=$(fv_sql_literal "$TEMPLATE")
fv_clone_queued "$FOREIGN" "$TEMPLATE" 'foreign-host-stale-heartbeat' 'result = {"ok": True}'
fv_sql "BEGIN;
  UPDATE flow_runs SET status='stopping',stop_intent='recover' WHERE id='$(fv_sql_literal "$FOREIGN")';
  INSERT INTO flow_driver_instances(instance_id,binary_build_id,host_id,boot_id,pid,process_start,owner_pid,owner_process_start,state,last_heartbeat_at)
  VALUES('$(fv_sql_literal "$INSTANCE")','acceptance','foreign-$FOREIGN','foreign-boot',2147483647,'foreign-start',2147483647,'foreign-owner','active',now()-interval '1 hour');
  INSERT INTO flow_executions(id,flow_id,attempt_no,status,script,args_json,script_sha256,binary_build_id,driver_instance_id,driver_pid,driver_process_start,host_pgid,root_pids_json,last_heartbeat_at)
  SELECT '$(fv_sql_literal "$EXECUTION")',id,1,'running',script,args_json,(SELECT script_sha256 FROM flow_executions WHERE flow_id='$TEMPLATE_Q' ORDER BY attempt_no LIMIT 1),'acceptance','$(fv_sql_literal "$INSTANCE")',2147483647,'foreign-start',2147483647,jsonb_build_array(jsonb_build_object('role','driver','pid',2147483647,'pgid',2147483647,'processStart','foreign-start')),now()-interval '1 hour' FROM flow_runs WHERE id='$(fv_sql_literal "$FOREIGN")';
  UPDATE flow_runs SET last_execution_id='$(fv_sql_literal "$EXECUTION")' WHERE id='$(fv_sql_literal "$FOREIGN")';
COMMIT;" >/dev/null
sleep 20
fv_eq 'foreign stale heartbeat does not converge Flow' stopping "$(fv_field "$FOREIGN" status)"
fv_eq 'foreign stale heartbeat does not interrupt execution' running "$(fv_sql "SELECT status FROM flow_executions WHERE id='$(fv_sql_literal "$EXECUTION")'")"
fv_eq 'foreign stale heartbeat has no attestation' '' "$(fv_sql "SELECT coalesce(host_clearance_attested_by,'') FROM flow_executions WHERE id='$(fv_sql_literal "$EXECUTION")'")"
if "$TAKO_FLOW_ATTEST_HELPER" --execution "$EXECUTION" --host "foreign-$FOREIGN" --boot foreign-boot --pgid 2147483647 --confirm --reason 'acceptance isolated foreign fixture'; then
  :
else
  fv_fail "foreign-host clearance adapter failed (exit $?)"
fi
fv_wait_status "$FOREIGN" waiting_user 120
fv_eq 'foreign attestation recovers execution' interrupted "$(fv_sql "SELECT status FROM flow_executions WHERE id='$(fv_sql_literal "$EXECUTION")'")"
fv_eq 'foreign attestation clears stop intent' '' "$(fv_field "$FOREIGN" stop_intent)"
fv_eq 'foreign attestation completes instance' dead "$(fv_sql "SELECT state FROM flow_driver_instances WHERE instance_id='$(fv_sql_literal "$INSTANCE")'")"
fv_eq 'foreign attestation leaves no active calls' 0 "$(fv_sql "SELECT count(*) FROM flow_agent_calls WHERE execution_id='$(fv_sql_literal "$EXECUTION")' AND status IN ('queued','running')")"
fv_eq 'foreign attestation leaves no reserved bytes' 0 "$(fv_sql "SELECT storage_reserved_bytes FROM flow_executions WHERE id='$(fv_sql_literal "$EXECUTION")'")"
fv_eq 'foreign attestation creates one waiting notification' 1 "$(fv_sql "SELECT count(*) FROM flow_notifications WHERE flow_id='$(fv_sql_literal "$FOREIGN")' AND kind='flow_waiting' AND status='pending'")"

printf 'FLOW_V2_CRASH_STATIC_COMPLETE assertions=%s\n' "$FV_P"
