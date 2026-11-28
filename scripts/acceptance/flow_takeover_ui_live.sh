#!/usr/bin/env bash
# Flow takeover → recovery-round UI final review (doc/95 §8, 施工包 §9 浏览器终审).
# Complements flow_takeover_recovery_live.sh with the browser-only assertions:
# 「接手处理」按钮消失、种子恰一条、问卡 pending 时重复点/通知入口不重发、新文案。
# Same isolated environment contract as the other flow_v2 suites (fake model +
# engine + Vite with /api proxied to the engine). Parameters via TAKO_BASE /
# TAKO_WEB_BASE / TAKO_PG_DSN / TAKO_WS_ROOT, same as the shared lib.
set -euo pipefail
source "$(dirname "${BASH_SOURCE[0]}")/flow_v2_live_lib.sh"
fv_preflight
fv_signup tkui
fv_need node
EVIDENCE="${TAKO_FLOW_EVIDENCE_DIR:-$FV_TMP}/ui-evidence"
mkdir -p "$EVIDENCE"

printf '=== ui: one real waiting Flow for the takeover walkthrough ===\n'
fv_create_flow waiting
REAL_FLOW="$FID"; REAL_SID="$SID"
fv_wait_status "$REAL_FLOW" waiting_user "$FV_TIMEOUT"
fv_wait_notification "$REAL_FLOW" flow_waiting pending 30

fv_login
auth="$FV_TMP/ui-auth-takeover.json"
jq -cn --arg token "$TOK" --arg email "$FV_EMAIL" --arg password "$FV_PASSWORD" \
  --arg tenant "$TEN" --arg user "$FUID" --arg workspace "$WID" \
  '{token:$token,email:$email,password:$password,tenantId:$tenant,userId:$user,workspaceId:$workspace}' > "$auth"
chmod 600 "$auth"
node "$(dirname "${BASH_SOURCE[0]}")/flow_takeover_ui_check.mjs" \
  --base "$FV_BASE" --web-base "${TAKO_WEB_BASE:-}" \
  --flow "$REAL_FLOW" --session "$REAL_SID" \
  --auth-file "$auth" --evidence-dir "$EVIDENCE" 2>&1 | tee "$EVIDENCE/ui-takeover.log"
grep -q '^FAIL' "$EVIDENCE/ui-takeover.log" && fv_fail 'takeover UI had FAIL lines; see log'
fv_ok 'takeover UI finished green'
printf 'FLOW_TAKEOVER_UI_LIVE_PASS assertions=%s\n' "$FV_P"
