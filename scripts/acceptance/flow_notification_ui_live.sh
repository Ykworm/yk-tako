#!/usr/bin/env bash
# Flow notification-center UI final review (doc/93 handoff §3.1).
# Complements flow_notifications_live.sh with the browser-only scenarios:
#   pagination → realtime badge → mobile 390px → viewer visibility → account/tenant switch.
# Requires the same isolated environment as the other flow_v2 suites (see
# doc/log/2026-11-27-92-Flow项目进程与用户触发恢复/handoff.md §4, 原 tmp/92-…): fake model on 8950, engine on
# 8943 (flow92-debug-10), Vite 5173 with /api proxied to 8943. Parameters via
# TAKO_BASE / TAKO_WEB_BASE / TAKO_PG_DSN / TAKO_WS_ROOT, same as the shared lib.
set -euo pipefail
source "$(dirname "${BASH_SOURCE[0]}")/flow_v2_live_lib.sh"
fv_preflight
fv_signup ui93
fv_need node
EVID="$FV_TMP/ui-evidence"
mkdir -p "$EVID"

run_ui() { # mode [extra runner args...]
  local m="$1"; shift
  fv_login
  local auth="$FV_TMP/ui-auth-$m.json"
  jq -cn --arg token "$TOK" --arg email "$FV_EMAIL" --arg password "$FV_PASSWORD" \
    --arg tenant "$TEN" --arg user "$FUID" --arg workspace "$WID" \
    '{token:$token,email:$email,password:$password,tenantId:$tenant,userId:$user,workspaceId:$workspace}' > "$auth"
  chmod 600 "$auth"
  node "$(dirname "${BASH_SOURCE[0]}")/flow_notification_ui_check.mjs" \
    --base "$FV_BASE" --web-base "${TAKO_WEB_BASE:-}" --mode "$m" \
    --auth-file "$auth" --evidence-dir "$EVID" "$@" 2>&1 | tee "$EVID/ui-$m.log"
  grep -q '^FAIL' "$EVID/ui-$m.log" && fv_fail "UI $m had FAIL lines; see $EVID/ui-$m.log"
  fv_ok "UI mode $m finished green"
}

printf '=== ui: cursor pagination past one page (server dataset, no real Flows yet) ===\n'
PAGE_TOTAL=223 PAGE_PENDING=215
TEN_L=$(fv_sql_literal "$TEN"); FUID_L=$(fv_sql_literal "$FUID"); WID_L=$(fv_sql_literal "$WID")
# Re-runs start clean: both child tables, notifications first (FK restrict).
fv_sql "DELETE FROM flow_notifications WHERE flow_id LIKE 'fl_uipg_%'"
fv_sql "DELETE FROM flow_runs WHERE id LIKE 'fl_uipg_%'"
fv_sql "INSERT INTO flow_runs(id,tenant_id,user_id,workspace_id,source_session_id,source_run_id,create_idempotency_key,goal,script,args_json,allow_agents,recovery_root,status,created_at,updated_at)
  SELECT 'fl_uipg_'||g,'$TEN_L','$FUID_L','$WID_L','sess_uipg_shell','run_uipg_shell','idem_uipg_'||g,'UI 分页造数 Flow '||g,'result = {\"ui93\": true}','[]'::jsonb,'[]'::jsonb,'fl_uipg_'||g,'stopped',now(),now()
  FROM generate_series(1,$PAGE_TOTAL) g"
fv_sql "INSERT INTO flow_notifications(id,tenant_id,user_id,workspace_id,flow_id,execution_id,kind,status,title,created_at,updated_at)
  SELECT 'fn_uipg_'||g,'$TEN_L','$FUID_L','$WID_L','fl_uipg_'||g,'fex_uipg_'||g,
    CASE WHEN g<=$PAGE_PENDING THEN 'flow_waiting' ELSE 'flow_succeeded' END,
    CASE WHEN g<=$PAGE_PENDING THEN 'pending' ELSE 'dismissed' END,
    'UI 分页造数通知 '||g, now(), now()-(g||' seconds')::interval
  FROM generate_series(1,$PAGE_TOTAL) g"
fv_eq 'pagination dataset rows inserted' "$PAGE_TOTAL" "$(fv_sql "SELECT count(*) FROM flow_notifications WHERE tenant_id='$TEN_L' AND user_id='$FUID_L' AND flow_id LIKE 'fl_uipg_%'")"
fv_eq 'pagination dataset pending count' "$PAGE_PENDING" "$(fv_sql "SELECT count(*) FROM flow_notifications WHERE tenant_id='$TEN_L' AND user_id='$FUID_L' AND flow_id LIKE 'fl_uipg_%' AND status='pending'")"
run_ui pagination --expect-items "$PAGE_TOTAL" --expect-pending "$PAGE_PENDING"
# Exact badge assertions later need a small pending count: remove the dataset
# (notifications first, then the shell Flows).
fv_sql "DELETE FROM flow_notifications WHERE flow_id LIKE 'fl_uipg_%'"
fv_sql "DELETE FROM flow_runs WHERE id LIKE 'fl_uipg_%'"
fv_eq 'pagination dataset cleaned' 0 "$(fv_sql "SELECT count(*) FROM flow_notifications WHERE flow_id LIKE 'fl_uipg_%'")"

printf '=== ui: one real waiting Flow for the interactive modes ===\n'
fv_create_flow waiting
REAL_FLOW="$FID"; REAL_SID="$SID"
fv_wait_notification "$REAL_FLOW" flow_waiting pending 30

printf '=== ui: real-time badge while the page stays open + reload restore ===\n'
run_ui realtime

printf '=== ui: mobile 390px walkthrough ===\n'
run_ui mobile --real-flow "$REAL_FLOW"

printf '=== ui: succeeded notification opens the source session and returns to a non-empty list ===\n'
fv_create_flow abc
SUCC_UI="$FID"; SUCC_UI_SID="$SID"
fv_wait_status "$SUCC_UI" succeeded "$FV_TIMEOUT"
fv_wait_notification "$SUCC_UI" flow_succeeded pending 30
SUCC_UI_GOAL=$(fv_field "$SUCC_UI" goal)
[ -n "$SUCC_UI_GOAL" ] || fv_fail 'succeeded Flow goal missing'
run_ui succeeded --succeeded-flow "$SUCC_UI" --succeeded-session "$SUCC_UI_SID" --succeeded-goal "$SUCC_UI_GOAL"

printf '=== ui: viewer sees no dismiss write path ===\n'
OWNER_TOK="$TOK" OWNER_TEN="$TEN" OWNER_FUID="$FUID" OWNER_WID="$WID"
OWNER_EMAIL="$FV_EMAIL" OWNER_PASSWORD="$FV_PASSWORD"
fv_signup ui93v
VIEWER_EMAIL="$FV_EMAIL" VIEWER_PASSWORD="$FV_PASSWORD" VIEWER_UID="$FUID"
fv_http POST /api/auth/login "{\"identifier\":\"$VIEWER_EMAIL\",\"password\":\"$VIEWER_PASSWORD\"}"
fv_expect 200 0 'viewer login'
VIEWER_TOK=$(jq -r '.data.accessToken // ""' "$FV_RESP")
VIEWER_REF=$(jq -r '.data.refreshToken // ""' "$FV_RESP")
[ -n "$VIEWER_TOK" ] && [ -n "$VIEWER_REF" ] || fv_fail 'viewer login omitted tokens'
TOK="$OWNER_TOK" FV_EMAIL="$OWNER_EMAIL" FV_PASSWORD="$OWNER_PASSWORD"
fv_auth_http POST "/api/tenants/$OWNER_TEN/members" "{\"email\":\"$VIEWER_EMAIL\",\"role\":\"viewer\"}"
fv_expect 201 0 'owner adds viewer member'
fv_http POST /api/auth/switch-tenant "{\"tenantId\":\"$OWNER_TEN\",\"refreshToken\":\"$VIEWER_REF\"}" "$FV_BASE" "$VIEWER_TOK"
fv_expect 200 0 'viewer switches into the owner tenant'
VIEWER_TOK=$(jq -r '.data.accessToken // ""' "$FV_RESP"); [ -n "$VIEWER_TOK" ] || fv_fail 'switch-tenant omitted accessToken'
# Workspaces are per (tenant, user) since doc/42 retired shared projects: the
# owner's workspace is invisible to the viewer (404). The viewer runs in their
# own project inside the owner tenant.
TOK="$VIEWER_TOK"
fv_auth_http GET /api/workspaces
fv_expect 200 0 'viewer lists own workspaces in the tenant'
VIEWER_WID=$(jq -r '.data.workspaces[0].id // ""' "$FV_RESP")
if [ -z "$VIEWER_WID" ]; then
  fv_auth_http POST /api/workspaces '{"name":"ui93-viewer-project"}'
  fv_expect 201 0 'viewer creates own project in the tenant'
  VIEWER_WID=$(jq -r '.data.workspace.id // ""' "$FV_RESP")
fi
[ -n "$VIEWER_WID" ] || fv_fail 'viewer workspace id missing'
fv_http POST /api/runs "{\"messageId\":\"fnui_v_$(date +%s)_$RANDOM\",\"text\":\"FLOW_V2_SCENARIO=waiting FNUI_VIEWER_$(date +%s)\",\"executionMode\":\"flow\",\"workspaceId\":\"$VIEWER_WID\"}" "$FV_BASE" "$VIEWER_TOK"
fv_expect 202 0 'viewer starts a waiting Flow in the owner tenant'
# The goal snapshot comes from the fake model, not the message text: pick the
# viewer's newest pending flow_waiting row (the viewer owns no other ones).
VIEWER_FLOW=$(fv_wait_sql_nonempty "SELECT flow_id FROM flow_notifications WHERE user_id='$VIEWER_UID' AND tenant_id='$OWNER_TEN' AND kind='flow_waiting' AND status='pending' ORDER BY updated_at DESC LIMIT 1" 120)
VIEWER_NID=$(fv_sql "SELECT id FROM flow_notifications WHERE flow_id='$VIEWER_FLOW' AND kind='flow_waiting' AND status='pending'")
TOK="$VIEWER_TOK"
fv_auth_http GET "/api/flows/$VIEWER_FLOW"
fv_expect 200 0 'viewer flow detail reachable'
fv_wait_status "$VIEWER_FLOW" waiting_user "$FV_TIMEOUT"
# Restore the owner identity wholesale before the remaining modes.
TOK="$OWNER_TOK" TEN="$OWNER_TEN" FUID="$OWNER_FUID" WID="$OWNER_WID"
FV_EMAIL="$OWNER_EMAIL" FV_PASSWORD="$OWNER_PASSWORD"
# Distinct filename: run_ui regenerates ui-auth-<mode>.json from the OWNER
# identity and would clobber a file with the mode's own name.
VIEWER_AUTH="$FV_TMP/ui-auth-viewer-creds.json"
jq -cn --arg token "$VIEWER_TOK" --arg email "$VIEWER_EMAIL" --arg password "$VIEWER_PASSWORD" \
  --arg tenant "$OWNER_TEN" --arg user "$VIEWER_UID" --arg workspace "$VIEWER_WID" \
  '{token:$token,email:$email,password:$password,tenantId:$tenant,userId:$user,workspaceId:$workspace}' > "$VIEWER_AUTH"
chmod 600 "$VIEWER_AUTH"
run_ui viewer --viewer-auth-file "$VIEWER_AUTH" --viewer-notification "$VIEWER_NID" --viewer-flow "$VIEWER_FLOW"

printf '=== ui: tenant switch and logout/login restore ===\n'
fv_auth_http POST /api/tenants "{\"name\":\"ui93-team-$(date +%s)\"}"
fv_expect 201 0 'owner creates a team tenant'
TEAM_TEN=$(jq -r '.data.tenant.id // ""' "$FV_RESP"); [ -n "$TEAM_TEN" ] || fv_fail 'team tenant id missing'
fv_auth_http GET /api/tenants
TENANT_NAME=$(jq -r --arg t "$OWNER_TEN" '[.data.tenants[]? | select(.id==$t)][0].name // ""' "$FV_RESP")
TEAM_NAME=$(jq -r --arg t "$TEAM_TEN" '[.data.tenants[]? | select(.id==$t)][0].name // ""' "$FV_RESP")
[ -n "$TENANT_NAME" ] && [ "$TENANT_NAME" != null ] || fv_fail 'tenant name lookup failed'
[ -n "$TEAM_NAME" ] && [ "$TEAM_NAME" != null ] || fv_fail 'team tenant name lookup failed'
run_ui switch --team-name "$TEAM_NAME" --tenant-name "$TENANT_NAME"

total=$FV_P
for f in "$EVID"/ui-*.log; do
  [ -e "$f" ] || continue
  n=$(grep -c '^PASS' "$f" || true)
  total=$((total + n))
done
printf 'FLOW_V2_NOTIFICATIONS_UI_PASS assertions=%s\n' "$total"
