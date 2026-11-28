#!/usr/bin/env bash
# Flow notification-center live acceptance (doc/93 + construction package §16.2).
# Real browser navigation must not resolve/dismiss. Task/recovery/abandon must.
# Parameters and browser-runner interface are shared with flow_v2_live_lib.sh.
set -euo pipefail
source "$(dirname "${BASH_SOURCE[0]}")/flow_v2_live_lib.sh"
fv_preflight
fv_signup notifications

# A real PG observer checks the atomicity invariant continuously, not only after
# both writes finish. Each statement sees one committed snapshot.
WATCH_STOP="$FV_TMP/notification-watch.stop"; WATCH_BAD="$FV_TMP/notification-watch.bad"
(
  while [ ! -e "$WATCH_STOP" ]; do
    bad=$(fv_sql "SELECT count(*) FROM flow_runs f WHERE f.tenant_id='$(fv_sql_literal "$TEN")' AND (
      (f.status='waiting_user' AND NOT EXISTS (SELECT 1 FROM flow_notifications n WHERE n.flow_id=f.id AND n.kind='flow_waiting')) OR
      (f.status='succeeded' AND NOT EXISTS (SELECT 1 FROM flow_notifications n WHERE n.flow_id=f.id AND n.kind='flow_succeeded')))")
    [ "$bad" = 0 ] || printf '%s\n' "$bad" > "$WATCH_BAD"
    sleep 0.2
  done
) &
WATCH_PID=$!
watch_cleanup() {
  touch "$WATCH_STOP"
  if [ -n "$WATCH_PID" ]; then kill "$WATCH_PID" 2>/dev/null || true; wait "$WATCH_PID" 2>/dev/null || true; fi
  fv_cleanup_tmp
}
trap watch_cleanup EXIT

printf '=== notifications: waiting atomicity, reconnect dedup and double-click ===\n'
fv_create_flow waiting
WAIT="$FID"; WAIT_SID="$SID"
fv_wait_status "$WAIT" waiting_user "$FV_TIMEOUT"
fv_wait_notification "$WAIT" flow_waiting pending 30
fv_eq 'waiting row count is one' 1 "$(fv_sql "SELECT count(*) FROM flow_notifications WHERE flow_id='$WAIT' AND kind='flow_waiting'")"
fv_eq 'no succeeded row before Flow success' 0 "$(fv_sql "SELECT count(*) FROM flow_notifications WHERE flow_id='$WAIT' AND kind='flow_succeeded'")"
fv_notification "$WAIT" flow_waiting; WAIT_NID="$NID"
fv_eq 'notification title is the goal snapshot' "$(fv_field "$WAIT" goal)" "$NTITLE"
FIRST=$(fv_sql "SELECT id FROM flow_notifications WHERE flow_id='$WAIT' AND kind='flow_waiting'")
for i in 1 2 3; do
  fv_auth_http GET '/api/flow-notifications?limit=200'
  fv_eq "reconnect $i keeps one stable notification id" "$FIRST" "$(jq -r --arg f "$WAIT" '[.data.items[]? | select(.flowId==$f and .kind=="flow_waiting")] | .[0].notificationId' "$FV_RESP")"
done
fv_browser navigate "$WAIT" "$WAIT_SID"
fv_notification "$WAIT" flow_waiting
fv_eq 'navigation leaves notification pending' pending "$NSTATUS"
# Two real concurrent requests: both are idempotent successes and only one row exists.
dismiss_pids=()
for i in 1 2; do
  (trap - EXIT; fv_auth_http POST "/api/flow-notifications/$WAIT_NID/dismiss" '{}'; printf '%s %s\n' "$FV_HTTP_CODE" "$(fv_code)" > "$FV_TMP/dismiss.$i") &
  dismiss_pids+=("$!")
done
for pid in "${dismiss_pids[@]}"; do wait "$pid"; done
for i in 1 2; do read -r http code < "$FV_TMP/dismiss.$i"; fv_eq "double-click $i is idempotent 200" '200 0' "$http $code"; done
fv_eq 'double-click leaves one dismissed row' 1 "$(fv_sql "SELECT count(*) FROM flow_notifications WHERE id='$WAIT_NID' AND status='dismissed'")"
fv_auth_http POST "/api/flow-notifications/$WAIT_NID/dismiss" '{}'; fv_expect 200 0 'dismiss remains idempotent after reconnect'
fv_auth_http GET '/api/flow-notifications?limit=200'
fv_eq 'reconnect keeps notification dismissed' dismissed "$(jq -r --arg id "$WAIT_NID" '[.data.items[]? | select(.notificationId==$id)][0].status // "missing"' "$FV_RESP")"
fv_notification "$WAIT" flow_waiting; fv_eq 'dismissed notification stays dismissed' dismissed "$NSTATUS"
# A different waiting Flow is used for each resolution path below.

printf '=== notifications: Task handoff resolves in the same committed state ===\n'
fv_create_flow waiting
TASK_FLOW="$FID"; TASK_SID="$SID"
fv_wait_notification "$TASK_FLOW" flow_waiting pending 30
fv_browser navigate "$TASK_FLOW" "$TASK_SID"
fv_task_handoff "$TASK_SID" "$TASK_FLOW"
fv_wait_status "$TASK_FLOW" handed_off 180
fv_wait_notification "$TASK_FLOW" flow_waiting resolved 30
fv_eq 'exactly one Task points to source Flow' 1 "$(fv_sql "SELECT count(*) FROM run_tasks WHERE source_flow_id='$TASK_FLOW'")"
TASK_DB_ID=$(fv_sql "SELECT id FROM run_tasks WHERE source_flow_id='$TASK_FLOW'")
fv_eq 'resolved notification points to the committed Task' "$TASK_DB_ID" "$(fv_sql "SELECT task_id FROM flow_notifications WHERE flow_id='$TASK_FLOW' AND kind='flow_waiting'")"
fv_eq 'Task handoff does not publish old Flow' '' "$(fv_field "$TASK_FLOW" resultPath)"
fv_eq 'Task handoff creates no flow_finished' 0 "$(fv_sql "SELECT count(*) FROM agent_notifications WHERE kind='flow_finished' AND flow_id='$TASK_FLOW'")"

printf '=== notifications: recoveryOf resolves and links the new Flow ===\n'
fv_create_flow waiting
REC_FLOW="$FID"; REC_SID="$SID"
fv_wait_notification "$REC_FLOW" flow_waiting pending 30
fv_create_flow recovery "$REC_FLOW"
NEW_FLOW="$FID"
fv_wait_status "$REC_FLOW" handed_off 180
fv_wait_notification "$REC_FLOW" flow_waiting resolved 30
fv_eq 'old Flow points at recovery Flow' "$NEW_FLOW" "$(fv_field "$REC_FLOW" handoffFlowId)"
fv_eq 'notification points at recovery Flow' "$NEW_FLOW" "$(fv_sql "SELECT related_flow_id FROM flow_notifications WHERE flow_id='$REC_FLOW' AND kind='flow_waiting'")"
fv_eq 'recovery has independent execution identity' 1 "$(fv_sql "SELECT count(*) FROM flow_executions WHERE flow_id='$NEW_FLOW'")"

printf '=== notifications: abandon resolves without success ===\n'
fv_create_flow waiting
ABANDON="$FID"
fv_wait_notification "$ABANDON" flow_waiting pending 30
fv_auth_http POST "/api/flows/$ABANDON/abandon" '{}'; fv_expect 202 0 'abandon accepted'
fv_wait_status "$ABANDON" stopped 120
fv_wait_notification "$ABANDON" flow_waiting resolved 30
fv_notification "$ABANDON" flow_waiting
fv_eq 'abandon has no success notification' 0 "$(fv_sql "SELECT count(*) FROM flow_notifications WHERE flow_id='$ABANDON' AND kind='flow_succeeded'")"
fv_auth_http POST "/api/flow-notifications/$NID/dismiss" '{}'; fv_expect 409 120202 'resolved notification cannot be dismissed'

printf '=== notifications: success row is unique and atomic with terminal state ===\n'
fv_create_flow abc
SUCCESS="$FID"; SUCCESS_SID="$SID"
fv_wait_status "$SUCCESS" succeeded "$FV_TIMEOUT"
fv_wait_notification "$SUCCESS" flow_succeeded pending 30
fv_notification "$SUCCESS" flow_succeeded
fv_eq 'one success row per Flow' 1 "$(fv_sql "SELECT count(*) FROM flow_notifications WHERE flow_id='$SUCCESS' AND kind='flow_succeeded'")"
fv_eq 'success notification snapshots goal' "$(fv_field "$SUCCESS" goal)" "$NTITLE"
fv_eq 'no terminal Flow without its success row' 0 "$(fv_sql "SELECT count(*) FROM flow_runs f WHERE f.id='$SUCCESS' AND f.status='succeeded' AND NOT EXISTS (SELECT 1 FROM flow_notifications n WHERE n.flow_id=f.id AND n.kind='flow_succeeded')")"
SUCCESS_NID="$NID"
for i in 1 2 3; do
  fv_auth_http GET '/api/flow-notifications?limit=200'
  fv_eq "success reconnect $i does not duplicate" 1 "$(jq --arg f "$SUCCESS" '[.data.items[]? | select(.flowId==$f and .kind=="flow_succeeded")] | length' "$FV_RESP")"
done
fv_wait_sql "SELECT result_publish_status FROM flow_runs WHERE id='$SUCCESS'" published 180 'success result publication before browser'
fv_browser succeeded "$SUCCESS" "$SUCCESS_SID"
fv_notification "$SUCCESS" flow_succeeded; fv_eq 'success navigation does not dismiss' pending "$NSTATUS"
fv_auth_http POST "/api/flow-notifications/$SUCCESS_NID/dismiss" '{}'; fv_expect 200 0 'success notification dismiss'
fv_notification "$SUCCESS" flow_succeeded; fv_eq 'success notification dismissed once' dismissed "$NSTATUS"

printf '=== notifications: long goals keep full goal and bounded UTF-8 titles ===\n'
LONG_GOAL="$(python3 -c 'print("长目标" * 600, end="")')"
fv_clone_queued "fl_long_wait_$(date +%s)_$RANDOM" "$WAIT" "$LONG_GOAL" "$(fv_field "$WAIT" script)"
LONG_WAIT="$FID"
fv_wait_status "$LONG_WAIT" waiting_user "$FV_TIMEOUT"
fv_wait_notification "$LONG_WAIT" flow_waiting pending 30
fv_notification "$LONG_WAIT" flow_waiting
fv_eq 'long waiting Flow preserves complete goal' "$LONG_GOAL" "$(fv_field "$LONG_WAIT" goal)"
fv_eq 'long waiting title is bounded to 512 UTF-8 bytes' true "$(python3 -c 'import sys; s=sys.argv[1]; print(str(bool(s) and len(s.encode())<=512).lower())' "$NTITLE")"
fv_eq 'long waiting title ends at a rune boundary with ellipsis' true "$(python3 -c 'import sys; s=sys.argv[1]; print(str(s.endswith("…") and s.encode().decode()==s).lower())' "$NTITLE")"
fv_eq 'long waiting Flow has one pending notification' 1 "$(fv_sql "SELECT count(*) FROM flow_notifications WHERE flow_id='$LONG_WAIT' AND kind='flow_waiting' AND status='pending'")"

fv_clone_queued "fl_long_success_$(date +%s)_$RANDOM" "$SUCCESS" "$LONG_GOAL" "$(fv_field "$SUCCESS" script)"
LONG_SUCCESS="$FID"
fv_wait_status "$LONG_SUCCESS" succeeded "$FV_TIMEOUT"
fv_wait_notification "$LONG_SUCCESS" flow_succeeded pending 30
fv_notification "$LONG_SUCCESS" flow_succeeded
fv_eq 'long successful Flow preserves complete goal' "$LONG_GOAL" "$(fv_field "$LONG_SUCCESS" goal)"
fv_eq 'long success title is bounded to 512 UTF-8 bytes' true "$(python3 -c 'import sys; s=sys.argv[1]; print(str(bool(s) and len(s.encode())<=512).lower())' "$NTITLE")"
fv_eq 'long success title ends at a rune boundary with ellipsis' true "$(python3 -c 'import sys; s=sys.argv[1]; print(str(s.endswith("…") and s.encode().decode()==s).lower())' "$NTITLE")"
fv_eq 'long successful Flow has one pending notification' 1 "$(fv_sql "SELECT count(*) FROM flow_notifications WHERE flow_id='$LONG_SUCCESS' AND kind='flow_succeeded' AND status='pending'")"

touch "$WATCH_STOP"; wait "$WATCH_PID"; WATCH_PID=''
[ ! -s "$WATCH_BAD" ] || fv_fail "observed terminal Flow without its atomic notification row"
fv_ok 'continuous PG observer saw no notification/terminal-state gap'
printf 'FLOW_V2_NOTIFICATIONS_PASS assertions=%s\n' "$FV_P"
