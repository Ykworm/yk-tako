#!/usr/bin/env bash
# Flow v2 lifecycle live acceptance (construction package §16.2).
# Target: real start_flow -> A/B/C -> publication -> existing flow_finished/file_ref;
# stop, waiting->abandon, retired endpoints, pagination and tenant invisibility.
# Required: TAKO_BASE/TAKO_ENV/TAKO_PG_DSN/TAKO_WS_ROOT/TAKO_FLOW_FAKE_BASE/
# TAKO_FLOW_FAKE_KEY/TAKO_BROWSER_RUNNER. The engine must route FV_MODEL's provider
# BaseURL to the fake model. Browser runner interface: executable receiving
# --base --web-base --flow --session --mode --auth-file (mode 0600 JSON).
set -euo pipefail
source "$(dirname "${BASH_SOURCE[0]}")/flow_v2_live_lib.sh"
fv_preflight
printf '=== lifecycle: A -> B -> C, publication and parent delivery ===\n'
fv_signup lifecycle
fv_create_flow abc
ABC="$FID"; ABC_SID="$SID"
fv_wait_status "$ABC" succeeded "$FV_TIMEOUT"
fv_wait_sql "SELECT result_publish_status FROM flow_runs WHERE id='$ABC'" published 120 'final result publication'
fv_detail "$ABC"
fv_eq 'three successful calls' 3 "$(jq '[.data.calls[]? | select(.status=="succeeded")] | length' "$FV_RESP")"
fv_eq 'A/B/C keys persisted in order' '["a","b","c"]' "$(jq -c '[.data.calls[]?.key] | sort' "$FV_RESP")"
fv_eq 'final result is visible only after convergence' true "$(jq '.data.hasResult' "$FV_RESP")"
RESULT_PATH=$(jq -r '.data.resultPath // ""' "$FV_RESP")
[ -n "$RESULT_PATH" ] || fv_fail 'published resultPath is empty'
PUBLISHED="$PROJECT/content/$RESULT_PATH"
[ -s "$PUBLISHED" ] || fv_fail "published file missing: $PUBLISHED"
grep -qF "$ABC" "$PUBLISHED" || fv_fail 'published file does not identify its Flow'
fv_ok "published artifact $RESULT_PATH"
# Existing coordination notification is separate from flow_notifications.
fv_wait_sql "SELECT count(*) FROM agent_notifications WHERE kind='flow_finished' AND flow_id='$ABC'" 1 120 'one existing flow_finished notification'
fv_wait_sql "SELECT status FROM agent_notifications WHERE kind='flow_finished' AND flow_id='$ABC'" consumed 300 'flow_finished consumed once'
DELIVERIES=$(fv_sql "SELECT count(*) FROM agent_notification_attempts a JOIN agent_notifications n ON n.id=a.notification_id WHERE n.kind='flow_finished' AND n.flow_id='$ABC'")
[ "$DELIVERIES" -ge 1 ] || fv_fail 'flow_finished has no delivery attempt'
fv_ok "flow_finished delivery attempts=$DELIVERIES"
deadline=$((SECONDS+300)); FILE_REF=''
while [ "$SECONDS" -lt "$deadline" ]; do
  fv_auth_http GET "/api/sessions/$ABC_SID/log?runlogOffset=0"
  FILE_REF=$(jq -r --arg p "$RESULT_PATH" '
    [.data.rows[]? | select(.role=="file_ref") | .text | fromjson?
     | select((.status? == "pending") or (.path? == $p and (.title? | type) == "string"))]
    | if length == 1 then (if .[0].status? == "pending" then "pending" else "published" end) else "" end
  ' "$FV_RESP" 2>/dev/null || true)
  [ -n "$FILE_REF" ] && break
  sleep 2
done
case "$FILE_REF" in
  pending|published) fv_ok "parent session file_ref is valid ($FILE_REF publication race)" ;;
  *) fv_fail 'parent session file_ref is missing or has invalid bytes' ;;
esac
fv_browser succeeded "$ABC" "$ABC_SID"

printf '=== lifecycle: serial map_agent keeps queued siblings ===\n'
fv_create_flow serialmap
SERIAL="$FID"
fv_wait_status "$SERIAL" succeeded "$FV_TIMEOUT"
fv_detail "$SERIAL"
fv_eq 'serial map_agent executes every item' 3 "$(jq '[.data.calls[]? | select(.status=="succeeded")] | length' "$FV_RESP")"
fv_eq 'serial map_agent preserves input order' '["A","B","C"]' "$(jq -c '[.data.calls[]?] | sort_by(.seq) | map(.prompt | split("FLOW_V2_CALL=")[1] | .[0:1])' "$FV_RESP")"
fv_eq 'serial map_agent has no cancelled sibling' 0 "$(jq '[.data.calls[]? | select(.status=="cancelled")] | length' "$FV_RESP")"

printf '=== lifecycle: failure has no automatic continuation ===\n'
fv_create_flow waiting
WAITING="$FID"; WAITING_SID="$SID"
fv_wait_status "$WAITING" waiting_user "$FV_TIMEOUT"
fv_wait_sql "SELECT count(*) FROM flow_agent_calls WHERE flow_id='$WAITING' AND key='a' AND status='succeeded'" 1 30 'A completed before B failed'
fv_wait_sql "SELECT count(*) FROM flow_agent_calls WHERE flow_id='$WAITING' AND key='b' AND status='failed'" 1 30 'B is explicit business failure'
fv_eq 'C never receives a call row' 0 "$(fv_sql "SELECT count(*) FROM flow_agent_calls WHERE flow_id='$WAITING' AND key='c'")"
fv_eq 'one execution only; no automatic recovery' 1 "$(fv_sql "SELECT count(*) FROM flow_executions WHERE flow_id='$WAITING'")"
fv_eq 'failure has no final publication' '' "$(fv_field "$WAITING" resultPath)"
fv_eq 'failure creates no flow_finished' 0 "$(fv_sql "SELECT count(*) FROM agent_notifications WHERE kind='flow_finished' AND flow_id='$WAITING'")"
fv_eq 'waiting failure starts no automatic coordination run' 1 "$(fv_sql "SELECT count(*) FROM runs WHERE session_id='$(fv_sql_literal "$WAITING_SID")'")"
fv_notification "$WAITING" flow_waiting
fv_eq 'waiting notification title snapshots goal' "$(fv_field "$WAITING" goal)" "$NTITLE"
fv_eq 'waiting notification pending' pending "$NSTATUS"
fv_browser waiting "$WAITING" "$WAITING_SID"

printf '=== lifecycle: abandon resolves waiting without success ===\n'
fv_auth_http POST "/api/flows/$WAITING/abandon" '{}'; fv_expect 202 0 'abandon accepted'
fv_wait_status "$WAITING" stopped 120
fv_wait_notification "$WAITING" flow_waiting resolved 30
fv_eq 'abandon leaves no result' '' "$(fv_field "$WAITING" resultPath)"
fv_eq 'abandon creates no success notification' 0 "$(fv_sql "SELECT count(*) FROM flow_notifications WHERE flow_id='$WAITING' AND kind='flow_succeeded'")"

printf '=== lifecycle: running and queued stop ===\n'
fv_create_flow hold
HOLD="$FID"
fv_wait_sql "SELECT count(*) FROM flow_agent_calls WHERE flow_id='$HOLD' AND key='b' AND status='running'" 1 180 'held B is really running'
fv_auth_http POST "/api/flows/$HOLD/stop" '{}'; fv_expect 202 0 'running stop accepted'
fv_wait_status "$HOLD" waiting_user 180
fv_eq 'terminal stop clears stop_intent' '' "$(fv_field "$HOLD" stopIntent)"
fv_wait_sql "SELECT count(*) FROM flow_agent_calls WHERE flow_id='$HOLD' AND status IN ('running','queued')" 0 60 'no live/queued calls after stop'
fv_clone_queued "fl_qstop_$(date +%s)_$RANDOM" "$ABC" 'queued stop fixture' 'result = {"queued": true}'
QUEUED_STOP="$FID"
fv_auth_http POST "/api/flows/$QUEUED_STOP/stop" '{}'; fv_expect 200 0 'queued stop converges synchronously'
fv_eq 'queued stop response is stopped' stopped "$(jq -r '.data.status' "$FV_RESP")"
fv_eq 'queued stop creates no execution' 0 "$(fv_sql "SELECT count(*) FROM flow_executions WHERE flow_id='$QUEUED_STOP'")"
fv_eq 'queued terminal stop clears intent' '' "$(fv_field "$QUEUED_STOP" stopIntent)"

printf '=== lifecycle: retired v1 operations and visibility ===\n'
for path in steps; do
  fv_auth_http GET "/api/flows/$ABC/$path"; fv_expect 410 120204 "retired GET $path"
done
for op in pause resume continue; do
  fv_auth_http POST "/api/flows/$ABC/$op" '{}'; fv_expect 410 120204 "retired POST $op"
done
fv_detail "$ABC"
CALL_ID=$(jq -r '.data.calls[0].callId' "$FV_RESP")
fv_auth_http POST "/api/flows/$ABC/calls/$CALL_ID/resolve" '{}'; fv_expect 410 120204 'retired call resolve'
# Pagination counts must equal PG, including an invalid cursor negative.
cursor=''; total=0; pages=0
while :; do
  fv_auth_http GET "/api/workspaces/$WID/flows?limit=1${cursor:+&cursor=$cursor}"; fv_expect 200 0 'Flow list page'
  n=$(jq '.data.flows | length' "$FV_RESP"); total=$((total+n)); cursor=$(jq -r '.data.nextCursor // ""' "$FV_RESP")
  pages=$((pages+1)); [ -z "$cursor" ] && break; [ "$pages" -lt 100 ] || fv_fail 'Flow list cursor did not converge'
done
fv_eq 'Flow list pagination equals PG' "$(fv_sql "SELECT count(*) FROM flow_runs WHERE workspace_id='$WID' AND deleted_at IS NULL")" "$total"
fv_auth_http GET "/api/flows/$ABC/history?limit=1&cursor=not-a-cursor"; fv_expect 400 120101 'invalid history cursor'
# Save primary identity before the helper intentionally switches tenants.
MAIN_TOK="$TOK"; MAIN_TEN="$TEN"; MAIN_FUID="$FUID"; MAIN_WID="$WID"; MAIN_PROJECT="$PROJECT"
MAIN_EMAIL="$FV_EMAIL"; MAIN_PASSWORD="$FV_PASSWORD"
fv_signup stranger
fv_auth_http GET "/api/flows/$ABC"; fv_expect 404 120001 'cross-tenant Flow detail invisible'
fv_auth_http GET "/api/flows/$ABC/history"; fv_expect 404 120001 'cross-tenant history invisible'
fv_auth_http GET "/api/workspaces/$MAIN_WID/flows"; fv_expect 404 114001 'cross-tenant list invisible'
TOK="$MAIN_TOK"; TEN="$MAIN_TEN"; FUID="$MAIN_FUID"; WID="$MAIN_WID"; PROJECT="$MAIN_PROJECT"
FV_EMAIL="$MAIN_EMAIL"; FV_PASSWORD="$MAIN_PASSWORD"
printf 'FLOW_V2_LIFECYCLE_PASS assertions=%s\n' "$FV_P"
