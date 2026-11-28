#!/usr/bin/env bash
# 95-flow-net-hitl live acceptance (施工包 §7 活体 1–7 + API 面的 8).
# Required: TAKO_BASE TAKO_PG_DSN TAKO_WS_ROOT TAKO_FLOW_FAKE_BASE TAKO_FLOW_FAKE_KEY
# Engine model provider BaseURL must point at the fake model (flowfake).
# Never calls /api/dev/reset. Never touches 8901.
set -euo pipefail
source "$(dirname "${BASH_SOURCE[0]}")/flow_v2_live_lib.sh"
FV_KEEP_TMP=1
fv_preflight
EVIDENCE="${TAKO_FLOW_EVIDENCE_DIR:-$FV_TMP}"
mkdir -p "$EVIDENCE"
printf 'evidence=%s\n' "$EVIDENCE" | tee "$EVIDENCE/00-start.txt"

fv_create_flow_net() { # scenario networkMode; sets FID SID RID
  local scenario="$1" mode="$2" before after text body deadline code
  before=$(fv_flow_ids)
  text="FLOW_V2_SCENARIO=$scenario"
  body=$(jq -cn --arg t "$text" --arg w "$WID" --arg m "m_net_$(date +%s)_$RANDOM" --arg nm "$mode" \
    '{messageId:$m,text:$t,executionMode:"flow",workspaceId:$w,networkMode:$nm}')
  deadline=$((SECONDS+120))
  while :; do
    fv_auth_http POST /api/runs "$body"; code=$(fv_code)
    case "$FV_HTTP_CODE:$code" in 200:0|202:0) break;; esac
    [ "$code" = 112101 ] && [ "$SECONDS" -lt "$deadline" ] || fv_fail "create planning run HTTP $FV_HTTP_CODE code $code body=$(cat "$FV_RESP")"
    sleep 2
  done
  RID=$(jq -r '.data.runId // ""' "$FV_RESP"); SID=$(jq -r '.data.sessionId // ""' "$FV_RESP")
  [ -n "$RID" ] && [ -n "$SID" ] || fv_fail "planning run identity missing"
  deadline=$((SECONDS+$FV_TIMEOUT))
  while [ "$SECONDS" -lt "$deadline" ]; do
    after=$(fv_flow_ids)
    FID=$(printf '%s\n' "$after" | grep -vxF "$before" | head -1 || true)
    if [ -n "$FID" ]; then
      policy=$(fv_sql "SELECT net_policy FROM flow_runs WHERE id='$(fv_sql_literal "$FID")'")
      fv_eq "net_policy=$mode for $FID" "$mode" "$policy"
      fv_ok "start_flow created $FID ($scenario/$mode)"
      return 0
    fi
    sleep 1
  done
  fv_fail "start_flow did not create a Flow for $scenario after ${FV_TIMEOUT}s"
}

fv_wait_pending() { # sessionId timeout label → sets APPROVAL_ID
  local sid="$1" timeout="$2" label="$3" deadline=$((SECONDS+$2)) n id
  while [ "$SECONDS" -lt "$deadline" ]; do
    fv_auth_http GET "/api/flows/net-approval?sessionId=$sid"
    [ "$FV_HTTP_CODE" = 200 ] && [ "$(fv_code)" = 0 ] || fv_fail "$label: GET approval HTTP $FV_HTTP_CODE code $(fv_code)"
    n=$(jq '[.data.approvals[]? | select(.status=="pending")] | length' "$FV_RESP")
    if [ "$n" -ge 1 ]; then
      APPROVAL_ID=$(jq -r '[.data.approvals[]? | select(.status=="pending")][0].approvalId' "$FV_RESP")
      [ -n "$APPROVAL_ID" ] && [ "$APPROVAL_ID" != null ] || fv_fail "$label: empty approvalId"
      cp "$FV_RESP" "$EVIDENCE/pending-$label.json"
      fv_ok "$label: pending=$APPROVAL_ID"
      return 0
    fi
    sleep 1
  done
  fv_fail "$label: no pending approval after ${timeout}s"
}

fv_decide() { # approvalId allow|deny label
  local id="$1" decision="$2" label="$3" body want
  body=$(jq -cn --arg id "$id" --arg d "$decision" '{approvalId:$id,decision:$d}')
  fv_auth_http POST /api/flows/net-approval "$body"
  want=$( [ "$decision" = allow ] && echo approved || echo denied )
  fv_expect 200 0 "$label decision=$decision"
  fv_eq "$label status" "$want" "$(jq -r '.data.status' "$FV_RESP")"
  cp "$FV_RESP" "$EVIDENCE/decide-$label.json"
}

printf '=== contract: bad networkMode + approval envelope ===\n'
fv_signup nethitl
# bad networkMode before any Flow
body=$(jq -cn --arg t 'ping' --arg w "$WID" --arg m "m_badnet_$(date +%s)" \
  '{messageId:$m,text:$t,executionMode:"agent",workspaceId:$w,networkMode:"bogus"}')
fv_auth_http POST /api/runs "$body"
fv_expect 400 111006 'bogus networkMode → 111006'
cp "$FV_RESP" "$EVIDENCE/01-bad-networkMode.json"
# missing approval
body=$(jq -cn '{approvalId:"na_missing",decision:"allow"}')
fv_auth_http POST /api/flows/net-approval "$body"
fv_expect 404 120301 'missing approval → 120301'
cp "$FV_RESP" "$EVIDENCE/01-missing-approval.json"
# bad decision
# seed a pending via SQL so we can hit 120302 without waiting a Flow
SEED_ID="na_seed_$(date +%s)_$RANDOM"
fv_sql "INSERT INTO flow_net_approvals (id,tenant_id,session_id,flow_id,call_id,agent_name,policy,status,created_at)
  VALUES ('$(fv_sql_literal "$SEED_ID")','$(fv_sql_literal "$TEN")','s_seed','fl_seed','c_seed','researcher','autonomous','pending',now())" >/dev/null
body=$(jq -cn --arg id "$SEED_ID" '{approvalId:$id,decision:"maybe"}')
fv_auth_http POST /api/flows/net-approval "$body"
fv_expect 400 120302 'bad decision → 120302'
# decide once then conflict
body=$(jq -cn --arg id "$SEED_ID" '{approvalId:$id,decision:"deny"}')
fv_auth_http POST /api/flows/net-approval "$body"
fv_expect 200 0 'seed deny ok'
fv_auth_http POST /api/flows/net-approval "$body"
fv_expect 409 120303 'second decide → 120303'
cp "$FV_RESP" "$EVIDENCE/01-decided.json"

printf '=== live 4: full — no approval, search succeeds ===\n'
fv_create_flow_net netsearch full
FULL="$FID"; FULL_SID="$SID"
# Should reach succeeded without any pending approval
deadline=$((SECONDS+60))
while [ "$SECONDS" -lt "$deadline" ]; do
  pending=$(fv_sql "SELECT count(*) FROM flow_net_approvals WHERE session_id='$(fv_sql_literal "$FULL_SID")' AND status='pending'")
  [ "$pending" = 0 ] || fv_fail "full mode created pending approval"
  status=$(fv_sql "SELECT status FROM flow_runs WHERE id='$(fv_sql_literal "$FULL")'")
  case "$status" in
    succeeded) break ;;
    waiting_user|stopped|handed_off) fv_fail "full mode ended as $status" ;;
  esac
  sleep 1
done
fv_wait_status "$FULL" succeeded "$FV_TIMEOUT"
fv_eq 'full mode left zero approvals' 0 "$(fv_sql "SELECT count(*) FROM flow_net_approvals WHERE flow_id='$(fv_sql_literal "$FULL")'")"
fv_sql "SELECT id,status,net_policy FROM flow_runs WHERE id='$(fv_sql_literal "$FULL")'" > "$EVIDENCE/04-full.txt"

printf '=== live 1: autonomous allow ===\n'
fv_create_flow_net netsearch autonomous
A1="$FID"; A1_SID="$SID"
fv_wait_pending "$A1_SID" 90 'live1-pending'
fv_decide "$APPROVAL_ID" allow 'live1-allow'
fv_wait_status "$A1" succeeded "$FV_TIMEOUT"
fv_eq 'live1 approved row' approved "$(fv_sql "SELECT status FROM flow_net_approvals WHERE id='$(fv_sql_literal "$APPROVAL_ID")'")"
# call succeeded
fv_eq 'live1 call succeeded' 1 "$(fv_sql "SELECT count(*) FROM flow_agent_calls WHERE flow_id='$(fv_sql_literal "$A1")' AND status='succeeded'")"

printf '=== live 2: autonomous deny + session memory ===\n'
fv_create_flow_net netsearch autonomous
A2="$FID"; A2_SID="$SID"
fv_wait_pending "$A2_SID" 90 'live2-pending'
fv_decide "$APPROVAL_ID" deny 'live2-deny'
fv_wait_status "$A2" succeeded "$FV_TIMEOUT"
# Second flow in same session should NOT create a new pending (memory deny).
before_n=$(fv_sql "SELECT count(*) FROM flow_net_approvals WHERE session_id='$(fv_sql_literal "$A2_SID")'")
# Reuse same session: craft a second planning run with sessionId
before_flows=$(fv_flow_ids)
body=$(jq -cn --arg t 'FLOW_V2_SCENARIO=netsearch' --arg s "$A2_SID" --arg m "m_mem_$(date +%s)_$RANDOM" \
  '{messageId:$m,text:$t,executionMode:"flow",sessionId:$s,networkMode:"autonomous"}')
deadline=$((SECONDS+120))
while :; do
  fv_auth_http POST /api/runs "$body"; code=$(fv_code)
  case "$FV_HTTP_CODE:$code" in 200:0|202:0) break;; esac
  [ "$code" = 112101 ] && [ "$SECONDS" -lt "$deadline" ] || fv_fail "memory second run HTTP $FV_HTTP_CODE code $code"
  sleep 2
done
deadline=$((SECONDS+$FV_TIMEOUT))
A2B=''
while [ "$SECONDS" -lt "$deadline" ]; do
  after=$(fv_flow_ids)
  A2B=$(printf '%s\n' "$after" | grep -vxF "$before_flows" | head -1 || true)
  [ -n "$A2B" ] && break
  sleep 1
done
[ -n "$A2B" ] || fv_fail 'memory second flow missing'
fv_wait_status "$A2B" succeeded "$FV_TIMEOUT"
after_n=$(fv_sql "SELECT count(*) FROM flow_net_approvals WHERE session_id='$(fv_sql_literal "$A2_SID")'")
# No new pending; at most the original decided rows remain (deny memory reused).
pending2=$(fv_sql "SELECT count(*) FROM flow_net_approvals WHERE session_id='$(fv_sql_literal "$A2_SID")' AND status='pending'")
fv_eq 'live2 memory: no second pending' 0 "$pending2"
fv_ok "live2 memory approvals before=$before_n after=$after_n"

printf '=== live 3: ask_each — two sequential calls, two cards; deny one ===\n'
# Starlark a=agent(); b=agent() is sequential: only one pending exists at a time.
# Decide the first quickly so the second call can create its own card.
fv_create_flow_net netsearch2 ask_each
A3="$FID"; A3_SID="$SID"
fv_wait_pending "$A3_SID" 90 'live3-pending-a'
fv_decide "$APPROVAL_ID" allow 'live3-allow-a'
fv_wait_pending "$A3_SID" 90 'live3-pending-b'
fv_decide "$APPROVAL_ID" deny 'live3-deny-b'
fv_wait_status "$A3" succeeded "$FV_TIMEOUT"
fv_eq 'live3 one approved' 1 "$(fv_sql "SELECT count(*) FROM flow_net_approvals WHERE flow_id='$(fv_sql_literal "$A3")' AND status='approved'")"
fv_eq 'live3 one denied' 1 "$(fv_sql "SELECT count(*) FROM flow_net_approvals WHERE flow_id='$(fv_sql_literal "$A3")' AND status='denied'")"
fv_eq 'live3 two succeeded calls' 2 "$(fv_sql "SELECT count(*) FROM flow_agent_calls WHERE flow_id='$(fv_sql_literal "$A3")' AND status='succeeded'")"

printf '=== live 5: pending survives engine perspective via PG GET ===\n'
fv_create_flow_net netsearch autonomous
A5="$FID"; A5_SID="$SID"
fv_wait_pending "$A5_SID" 90 'live5-pending'
# Do not decide yet — GET must still return pending (PG truth).
fv_auth_http GET "/api/flows/net-approval?sessionId=$A5_SID"
fv_eq 'live5 still pending' pending "$(jq -r '[.data.approvals[]|select(.approvalId=="'"$APPROVAL_ID"'")][0].status' "$FV_RESP")"
cp "$FV_RESP" "$EVIDENCE/05-pending-persist.json"
# Optional hard restart if caller provided restart helpers.
if [ -n "${TAKO_ENGINE_PIDS:-}" ] && [ -n "${TAKO_ENGINE_RESTART:-}" ]; then
  for p in $TAKO_ENGINE_PIDS; do kill -9 "$p" 2>/dev/null || true; done
  sleep 2
  bash -c "$TAKO_ENGINE_RESTART"
  for i in $(seq 1 30); do
    code=$(curl -sS -o /dev/null -w '%{http_code}' "$FV_BASE/api/sessions" || true)
    case "$code" in 200|401|403) break;; esac
    sleep 1
  done
  fv_login
  fv_auth_http GET "/api/flows/net-approval?sessionId=$A5_SID"
  fv_eq 'live5 after restart still pending' pending "$(jq -r '[.data.approvals[]|select(.approvalId=="'"$APPROVAL_ID"'")][0].status' "$FV_RESP")"
  fv_ok 'live5 engine restart persistence'
else
  fv_ok 'live5 PG pending visible (restart helpers not provided; soft check)'
fi
fv_decide "$APPROVAL_ID" deny 'live5-cleanup'
fv_wait_status "$A5" succeeded "$FV_TIMEOUT" || true

printf '=== live 6: fenced JSON stripped ===\n'
fv_create_flow_net fence full
A6="$FID"
fv_wait_status "$A6" succeeded "$FV_TIMEOUT"
fv_eq 'live6 fence call succeeded' 1 "$(fv_sql "SELECT count(*) FROM flow_agent_calls WHERE flow_id='$(fv_sql_literal "$A6")' AND status='succeeded'")"

printf '=== live 7: response_format + tools compatibility (real DeepSeek if key present) ===\n'
RF_LOG="$EVIDENCE/07-response-format.json"
if [ -n "${DEEPSEEK_API_KEY:-}" ]; then
  RF_BASE="${DEEPSEEK_BASE_URL:-https://api.deepseek.com}"
  RF_BASE="${RF_BASE%/}"
  RF_MODEL="${DEEPSEEK_RF_MODEL:-deepseek-chat}"
  RF_BODY=$(jq -cn --arg m "$RF_MODEL" '{
    model:$m,
    messages:[
      {role:"system",content:"Return a JSON object with key ok=true. You may call tools."},
      {role:"user",content:"Say ok."}
    ],
    tools:[{type:"function",function:{name:"web_search",description:"search",
      parameters:{type:"object",properties:{query:{type:"string"}},required:["query"]}}}],
    response_format:{type:"json_object"},
    stream:false
  }')
  RF_CFG="$FV_TMP/curl-rf.$$"
  (umask 077; printf 'header = "Authorization: Bearer %s"\n' "$DEEPSEEK_API_KEY" > "$RF_CFG")
  set +e
  RF_HTTP=$(printf '%s' "$RF_BODY" | curl -sS --max-time 60 -o "$RF_LOG" -w '%{http_code}' \
    -X POST "$RF_BASE/v1/chat/completions" -H 'Content-Type: application/json' \
    --config "$RF_CFG" --data-binary @-)
  RF_CURL=$?
  set -e
  rm -f "$RF_CFG"
  printf '{"http":%s,"curl_exit":%s}\n' "${RF_HTTP:-0}" "$RF_CURL" > "$EVIDENCE/07-meta.json"
  if [ "$RF_CURL" -ne 0 ]; then
    fv_fail "live7 curl to DeepSeek failed exit=$RF_CURL (network/TLS). See $RF_LOG"
  fi
  if [ "$RF_HTTP" = 200 ]; then
    printf 'LIVE7_COMPAT: tools+response_format accepted HTTP 200\n' | tee "$EVIDENCE/07-conclusion.txt"
    fv_ok "live7 response_format+tools accepted by DeepSeek (HTTP 200)"
  else
    printf 'LIVE7_COMPAT: DeepSeek rejected tools+response_format HTTP %s — fallback path (last-round inject + fence strip) remains required\n' "$RF_HTTP" | tee "$EVIDENCE/07-conclusion.txt"
    fv_ok "live7 recorded rejection HTTP $RF_HTTP (fallback required)"
  fi
else
  printf 'LIVE7_SKIP: DEEPSEEK_API_KEY absent\n' | tee "$EVIDENCE/07-conclusion.txt"
  fv_fail 'live7 requires DEEPSEEK_API_KEY for real-interface conclusion'
fi

printf '=== live 8 (API): waiting_user abandon + recoveryOf start_flow path ===\n'
fv_create_flow waiting
W8="$FID"; W8_SID="$SID"
fv_wait_status "$W8" waiting_user "$FV_TIMEOUT"
# Abandon path (接手面板「放弃」)
fv_auth_http POST "/api/flows/$W8/abandon" '{}'
fv_expect 202 0 'live8 abandon accepted'
fv_wait_status "$W8" stopped 120
# Fresh waiting for recoveryOf path (接手 = 发指令 → start_flow recoveryOf)
fv_create_flow waiting
W8B="$FID"; W8B_SID="$SID"
fv_wait_status "$W8B" waiting_user "$FV_TIMEOUT"
fv_create_flow recovery "$W8B"
W8R="$FID"
fv_wait_status "$W8R" succeeded "$FV_TIMEOUT"
linked=$(fv_sql "SELECT coalesce(recovery_of,'') FROM flow_runs WHERE id='$(fv_sql_literal "$W8R")'")
fv_eq 'live8 recoveryOf linked' "$W8B" "$linked"
fv_ok 'live8 API abandon + recoveryOf paths green (browser panel is frontend wiring already landed)'

printf 'FLOW_NET_HITL_LIVE_PASS=%s FAIL=%s\n' "$FV_P" "$FV_F"
[ "$FV_F" = 0 ]
printf 'FLOW_NET_HITL_EVIDENCE=%s\n' "$EVIDENCE"
