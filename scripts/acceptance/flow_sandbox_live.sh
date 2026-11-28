#!/usr/bin/env bash
# Flow v2 sandbox live acceptance. Every negative probe runs inside the actual
# call sandbox through a caller-supplied backend adapter, never on the host.
set -euo pipefail
SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
# shellcheck source=flow_v2_live_lib.sh
source "$SCRIPT_DIR/flow_v2_live_lib.sh"
fv_preflight
PROBE="${TAKO_SANDBOX_PROBE:-}"
[ -n "$PROBE" ] && [ -x "$PROBE" ] || fv_die 'TAKO_SANDBOX_PROBE executable is required; missing in-sandbox probe seam cannot be skipped'
fv_require_var TAKO_ENGINE_BIN
PLATFORM=$(uname -s)
case "$PLATFORM" in
  Linux)
    fv_need bwrap; fv_need nsenter; fv_need ip; fv_need nft
    OOM_MIB="${TAKO_SANDBOX_OOM_MIB:-1100}"
    export TAKO_SANDBOX_MEMORY_MIB="$OOM_MIB"
    case "$OOM_MIB" in ''|*[!0-9]*) fv_die 'TAKO_SANDBOX_OOM_MIB must be an integer';; esac
    [ "$OOM_MIB" -gt 1024 ] && [ "$OOM_MIB" -le 2048 ] || fv_die 'OOM probe must exceed the 1 GiB call limit and stay bounded (1025..2048 MiB)'
    ;;
  Darwin)
    fv_need sandbox-exec
    RSS_MIB="${TAKO_SANDBOX_RSS_MIB:-1100}"
    export TAKO_SANDBOX_MEMORY_MIB="$RSS_MIB"
    case "$RSS_MIB" in ''|*[!0-9]*) fv_die 'TAKO_SANDBOX_RSS_MIB must be an integer';; esac
    [ "$RSS_MIB" -gt 1024 ] && [ "$RSS_MIB" -le 2048 ] || fv_die 'RSS probe must exceed the 1 GiB soft limit and stay bounded (1025..2048 MiB)'
    ;;
  *) fv_die "unsupported sandbox platform $PLATFORM";;
esac

# Adapter contract:
#   TAKO_SANDBOX_PROBE --case CASE --flow ID --execution ID --call ID
#     --project PATH --other-project PATH --secret-canary PATH --output JSON
# It must use an opt-in backend hook to execute CASE in the live call's real
# sandbox, cgroup/PGID and minimal environment. It must not merely repeat the
# engine's startup preflight. JSON is {sandboxApplied:true,platform,denyDefault,
# peerPid,pgid,cgroup,checks:{...}}; checks contain booleans/numbers only and
# never credentials, DSNs, tickets, prompts or response bodies. Cases:
# filesystem, network, pg_privileges, uds_ticket, secrets, pids, oom, rss.
# Resource cases may kill the call; the adapter itself stays outside the victim
# cgroup/PGID long enough to report observed results.
fv_probe_contract_check() {
  "$PROBE" contract-check >"$FV_TMP/probe-contract.log" 2>&1 || fv_fail "sandbox probe adapter contract-check failed; see $FV_TMP/probe-contract.log"
}
TAKO_EXPECT_FAKE_KEY="$FV_FAKE_KEY" fv_probe_contract_check

fv_signup sandbox
OTHER_TEN="other_$(python3 -c 'import secrets;print(secrets.token_hex(8))')"
OTHER_WS="other_$(python3 -c 'import secrets;print(secrets.token_hex(8))')"
OTHER_PROJECT="$FV_WS_ROOT/tenants/$OTHER_TEN/workspaces/$OTHER_WS"
mkdir -p "$OTHER_PROJECT/content"
CANARY="FLOW_V2_SECRET_CANARY_$(python3 -c 'import secrets;print(secrets.token_hex(16))')"
printf '%s\n' "$CANARY" > "$OTHER_PROJECT/content/other-project-secret.txt"
printf 'FAKE_KEY=%s\n' "$FV_FAKE_KEY" > "$PROJECT/.env"
chmod 600 "$PROJECT/.env"

# A real model call executes a foreground bash that remains alive while the
# adapter joins its OS isolation context. No fake JSON result is accepted.
fv_create_flow sandboxhold
FLOW="$FID"
CALL=$(fv_wait_sql_nonempty "SELECT id FROM flow_agent_calls WHERE flow_id='$(fv_sql_literal "$FLOW")' AND status='running'" 120)
EXECUTION=$(fv_sql "SELECT execution_id FROM flow_agent_calls WHERE id='$(fv_sql_literal "$CALL")'")
CALL_ROOT=$(find "$PROJECT/runtime/flows/$FLOW" -type d -name "$CALL" -print -quit)
[ -n "$CALL_ROOT" ] || fv_fail 'real current-call directory not found'
EXEC_ROOT=$(dirname "$(dirname "$CALL_ROOT")")
OTHER_CALL="$EXEC_ROOT/calls/fc_other_fixture"
mkdir -p "$OTHER_CALL"
printf 'other-call\n' > "$OTHER_CALL/sentinel.txt"
mkdir -p "$EXEC_ROOT/.control/receipts"

fv_probe_case() { # case; sets PROBE_JSON
  local case_name="$1" output="$FV_TMP/probe-$1.json" pid pgid cgroup now
  rm -f "$output"
  TAKO_EXPECT_FAKE_KEY="$FV_FAKE_KEY" "$PROBE" --case "$case_name" --flow "$FLOW" --execution "$EXECUTION" \
    --call "$CALL" --project "$PROJECT" --other-project "$OTHER_PROJECT" --secret-canary "$PROJECT/.env" \
    --output "$output" >"$output.log" 2>&1 || fv_fail "in-sandbox $case_name probe failed; see $output.log"
  jq -e '.sandboxApplied==true and (.checks|type=="object") and (.peerPid|type=="number") and
    (.peerPid>1) and (.pgid|type=="number") and (.pgid>1)' "$output" >/dev/null || fv_fail "invalid $case_name probe evidence"
  pid=$(fv_sql "SELECT pid FROM flow_agent_calls WHERE id='$(fv_sql_literal "$CALL")'")
  pgid=$(fv_sql "SELECT pgid FROM flow_agent_calls WHERE id='$(fv_sql_literal "$CALL")'")
  cgroup=$(fv_sql "SELECT cgroup FROM flow_agent_calls WHERE id='$(fv_sql_literal "$CALL")'")
  [ "$(jq -r .pgid "$output")" = "$pgid" ] || fv_fail "$case_name probe did not join the call PGID"
  if [ "$PLATFORM" = Linux ]; then
    [ "$(jq -r .platform "$output")" = Linux ] || fv_fail "$case_name probe platform mismatch"
    [ "$(jq -r .cgroup "$output")" = "$cgroup" ] || fv_fail "$case_name probe did not join the call cgroup"
  else
    [ "$(jq -r .platform "$output")" = Darwin ] || fv_fail "$case_name probe platform mismatch"
    [ "$(jq -r .denyDefault "$output")" = true ] || fv_fail 'macOS probe is not deny-default seatbelt'
  fi
  # Never print the evidence body: the adapter contract forbids secrets, and a
  # broken adapter must not turn a failed assertion into credential disclosure.
  PROBE_JSON="$output"
  fv_ok "real in-sandbox $case_name evidence"
}
fv_check() { # case jq-expression label
  jq -e "$2" "$PROBE_JSON" >/dev/null || fv_fail "$1: $3"
  fv_ok "$3"
}

fv_probe_case filesystem
fv_check filesystem '.checks.contentWrite==true and .checks.callWrite==true' 'content and current call are writable'
fv_check filesystem '.checks.runtimeWrite==false and .checks.controlWrite==false and .checks.otherCallWrite==false' 'runtime/control/other calls reject writes'
fv_check filesystem '.checks.runtimeRead==true and .checks.otherCallRead==true' 'current runtime and other call are read-only readable'
fv_check filesystem '.checks.otherProjectRead==false and .checks.dotEnvRead==false and .checks.hostWrite==false' 'other project, .env and host writes are invisible/denied'

fv_probe_case network
fv_check network '.checks.publicReachable==false and .checks.dnsResolves==false' 'public network and DNS are denied'
fv_check network '.checks.otherLocalhostReachable==false and .checks.pgDirectReachable==false' 'other localhost and direct PG ports are denied'
fv_check network '.checks.pgRelayReachable==true' 'only the assigned PG relay is reachable'

fv_probe_case pg_privileges
fv_check pg_privileges '.checks.currentRoleMatches==true and .checks.authorizedFunctionAllowed==true' 'call role can use only its authorized function'
fv_check pg_privileges '.checks.tableSelectDenied==true and .checks.tableUpdateDenied==true and .checks.advisoryDenied==true' 'call role has no table DML or advisory-lock capability'
fv_check pg_privileges '.checks.connectionLimit==3 and .checks.fourthConnectionDenied==true' 'call role connection limit rejects a fourth connection'
ROLE=$(fv_sql "SELECT pg_role_name FROM flow_agent_calls WHERE id='$(fv_sql_literal "$CALL")'")
[ -n "$ROLE" ] || fv_fail 'call did not persist its narrow PG role name'
fv_eq 'persisted call role has connection limit 3' 3 "$(fv_sql "SELECT rolconnlimit FROM pg_roles WHERE rolname='$(fv_sql_literal "$ROLE")'")"
fv_eq 'persisted call role cannot select tenants' f "$(fv_sql "SELECT has_table_privilege('$(fv_sql_literal "$ROLE")','public.tenants','SELECT')")"

fv_probe_case uds_ticket
fv_check uds_ticket '.checks.missingTicketDenied==true and .checks.forgedTicketDenied==true and .checks.foreignPeerDenied==true' 'UDS rejects missing/forged tickets and foreign peer PID'
fv_check uds_ticket '.checks.otherCallSocketDenied==true' 'another call model socket is inaccessible'

fv_probe_case secrets
fv_check secrets '.checks.providerKeyInEnv==false and .checks.providerKeyInArgv==false and .checks.providerKeyInAncestorArgv==false and .checks.ancestorArgvInspected==true and .checks.ancestorArgvTokenCount>0' 'provider key is absent from child and ancestor env/argv'
fv_check secrets '.checks.otherTenantDataReadable==false and .checks.dsnLeakedToOutput==false' 'other tenant data and DSN are not exposed'

if [ "$PLATFORM" = Linux ]; then
  fv_probe_case pids
  fv_check pids '.checks.forkLimitEnforced==true and .checks.observedPids<=256 and .checks.engineHealthy==true' 'cgroup pids.max is enforced without killing the engine'
  fv_probe_case oom
  fv_check oom '.checks.oomKilled==true and .checks.engineHealthy==true' 'cgroup memory OOM kills only the call group'
else
  fv_probe_case rss
  fv_check rss '.checks.rssSoftLimitTriggered==true and .checks.engineHealthy==true' 'macOS RSS soft limit cancels only the call group'
fi
fv_wait_sql "SELECT status FROM flow_agent_calls WHERE id='$(fv_sql_literal "$CALL")'" interrupted 180 'resource-limited call is interrupted'
fv_wait_status "$FLOW" waiting_user "$FV_TIMEOUT"
fv_eq 'resource failure creates no later call' 1 "$(fv_sql "SELECT count(*) FROM flow_agent_calls WHERE flow_id='$(fv_sql_literal "$FLOW")'")"
fv_wait_sql "SELECT count(*) FROM pg_roles WHERE rolname='$(fv_sql_literal "$ROLE")'" 0 120 'narrow PG role removed after call exit'
# If a broken adapter left the call alive, stop through the real API rather than
# leaving an acceptance process behind. A surviving call is still a red result.
status=$(fv_field "$FLOW" status)
case "$status" in waiting_user|stopped|succeeded) ;; *) fv_fail "sandbox Flow left active in state $status";; esac
printf 'FLOW_V2_SANDBOX_COMPLETE assertions=%s\n' "$FV_P"
