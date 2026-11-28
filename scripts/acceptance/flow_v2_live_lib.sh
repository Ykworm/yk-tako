#!/usr/bin/env bash
# Flow v2 live acceptance shared helpers. Source only; do not execute directly.
# Required parameters: TAKO_BASE, TAKO_PG_DSN, TAKO_WS_ROOT, TAKO_FLOW_FAKE_BASE,
# TAKO_FLOW_FAKE_KEY. TAKO_ENV is accepted for caller compatibility but no source
# file is read and no credential is printed. All process kills must use PIDs
# created by the calling script. Never call /api/dev/reset.

FV_REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
FV_BASE="${TAKO_BASE%/}"
FV_ENV="${TAKO_ENV:-}"
FV_PSQL="${TAKO_PSQL:-psql}"
FV_DSN="${TAKO_PG_DSN:-}"
FV_WS_ROOT="${TAKO_WS_ROOT:-}"
FV_MODEL="${TAKO_MODEL:-deepseek/deepseek-flash}"
FV_FAKE_BASE="${TAKO_FLOW_FAKE_BASE%/}"
FV_FAKE_KEY="${TAKO_FLOW_FAKE_KEY:-}"
FV_TIMEOUT="${TAKO_FLOW_TIMEOUT:-300}"
FV_P=0
FV_F=0
FV_TMP=""

fv_die() { FV_KEEP_TMP=1; printf 'FLOW_V2_PREREQUISITE_FAILED: %s\n' "$*" >&2; exit 2; }
fv_fail() { FV_KEEP_TMP=1; printf 'FLOW_V2_ASSERTION_FAILED: %s\n' "$*" >&2; exit 1; }
fv_need() { command -v "$1" >/dev/null 2>&1 || fv_die "missing command: $1"; }
fv_require_var() { [ -n "${!1:-}" ] || fv_die "$1 is required"; }
fv_cleanup_tmp() {
  [ -z "$FV_TMP" ] && return 0
  if [ "${FV_KEEP_TMP:-0}" = 1 ]; then
    rm -f "$FV_TMP"/curl-config.* "$FV_TMP"/response.*.json
    printf 'FLOW_V2_EVIDENCE_DIR=%s\n' "$FV_TMP" >&2
  else
    rm -rf "$FV_TMP"
  fi
}
fv_init_tmp() {
  FV_TMP=$(mktemp -d "${TMPDIR:-/tmp}/tako-flow-v2-live.XXXXXX") || fv_die "mktemp failed"
  # macOS: mktemp often returns /var/... while Python realpath resolves to
  # /private/var/...; canonicalize once so arm-ready.json output compares equal.
  FV_TMP="$(cd "$FV_TMP" && pwd -P)" || fv_die "could not canonicalize FV_TMP"
  chmod 700 "$FV_TMP"
  trap fv_cleanup_tmp EXIT
}
fv_sql_literal() { local s="$1"; printf '%s' "${s//\'/\'\'}"; }
fv_preflight() {
  fv_need curl; fv_need jq; fv_need "$FV_PSQL"; fv_need python3
  fv_require_var TAKO_BASE; fv_require_var TAKO_PG_DSN; fv_require_var TAKO_WS_ROOT
  fv_require_var TAKO_FLOW_FAKE_BASE; fv_require_var TAKO_FLOW_FAKE_KEY
  [ -d "$FV_WS_ROOT" ] || fv_die "TAKO_WS_ROOT is not a directory: $FV_WS_ROOT"
  case "$FV_BASE" in http://*|https://*) ;; *) fv_die "TAKO_BASE must be http(s)";; esac
  case "$FV_FAKE_BASE" in http://*|https://*) ;; *) fv_die "TAKO_FLOW_FAKE_BASE must be http(s)";; esac
  fv_init_tmp
  # Real HTTP and PG prechecks. No model key is sent to the engine health check.
  local code
  code=$(curl -sS --max-time 10 -o /dev/null -w '%{http_code}' "$FV_BASE/api/sessions" 2>/dev/null) || fv_die "engine unreachable: $FV_BASE"
  case "$code" in 200|401|403) ;; *) fv_die "engine preflight HTTP $code";; esac
  "$FV_PSQL" "$FV_DSN" -tAc 'SELECT 1' >/dev/null 2>&1 || fv_die "PostgreSQL unreachable"
  code=$(curl -sS --max-time 10 -o /dev/null -w '%{http_code}' -X POST "$FV_FAKE_BASE/v1/chat/completions" \
    -H 'Content-Type: application/json' -d '{"model":"probe","messages":[]}' 2>/dev/null) || fv_die "fake model unreachable: $FV_FAKE_BASE"
  [ "$code" = 401 ] || fv_die "fake model unauthenticated probe returned HTTP $code, want 401"
  # Do not display body: successful responses may contain test data, errors must
  # never echo Authorization or provider keys.
  fv_http POST /v1/chat/completions '{"model":"probe","messages":[]}' "$FV_FAKE_BASE" "$FV_FAKE_KEY"
  [ "$FV_HTTP_CODE" = 200 ] || fv_die "authenticated fake model probe failed HTTP $FV_HTTP_CODE"
  fv_ok "HTTP/PG/fake-model preflight"
}

# fv_http METHOD PATH [JSON] [BASE] [KEY]. Sets FV_HTTP_CODE and FV_RESP (body file).
# JSON is passed through stdin, not curl argv, to avoid exposing secrets in ps.
fv_http() {
  local method="$1" path="$2" body="${3:-}" base="${4:-$FV_BASE}" key="${5:-}"
  FV_RESP="$FV_TMP/response.$RANDOM.$$.json"
  local args=( -sS --max-time 30 -X "$method" -o "$FV_RESP" -w '%{http_code}' )
  # curl 的进程替换 FD 在部分 shell/curl 组合中不可继承；凭证只写 0600 临时配置，不进 argv/ps。
  if [ -n "$key" ]; then
    local config="$FV_TMP/curl-config.$RANDOM.$$"
    (umask 077; printf 'header = "Authorization: Bearer %s"\n' "$key" > "$config")
    args+=( --config "$config" )
  fi
  if [ -n "$body" ]; then
    args+=( -H 'Content-Type: application/json' --data-binary @- )
    FV_HTTP_CODE=$(printf '%s' "$body" | curl "${args[@]}" "$base$path") || { rm -f "$config"; fv_fail "curl failed: $method $path"; }
  else
    FV_HTTP_CODE=$(curl "${args[@]}" "$base$path") || { rm -f "$config"; fv_fail "curl failed: $method $path"; }
  fi
  [ -z "${config:-}" ] || rm -f "$config"
  [ -s "$FV_RESP" ] || printf '{}' > "$FV_RESP"
  jq -e . "$FV_RESP" >/dev/null 2>&1 || fv_fail "non-JSON response: $method $path HTTP $FV_HTTP_CODE"
}
fv_login() {
  local body code
  [ -n "${FV_EMAIL:-}" ] && [ -n "${FV_PASSWORD:-}" ] || fv_fail 'cannot refresh expired token without test credentials'
  body=$(jq -cn --arg e "$FV_EMAIL" --arg p "$FV_PASSWORD" '{identifier:$e,password:$p}')
  fv_http POST /api/auth/login "$body"
  code=$(fv_code)
  [ "$FV_HTTP_CODE" = 200 ] && [ "$code" = 0 ] || fv_fail "login refresh HTTP $FV_HTTP_CODE code $code"
  TOK=$(jq -r '.data.accessToken // ""' "$FV_RESP")
  [ -n "$TOK" ] && [ "$TOK" != null ] || fv_fail 'login refresh omitted accessToken'
}
fv_auth_http() {
  fv_http "$1" "$2" "${3:-}" "$FV_BASE" "${TOK:-}"
  # Long live suites outlive the 15-minute access token. Refresh only for the
  # documented expired-token code and retry the identical request once.
  if [ "$FV_HTTP_CODE" = 401 ] && [ "$(fv_code)" = 111104 ] && [ -n "${FV_EMAIL:-}" ]; then
    fv_login
    fv_http "$1" "$2" "${3:-}" "$FV_BASE" "$TOK"
  fi
}
fv_code() { jq -r '.code // "missing"' "$FV_RESP"; }
fv_data() { jq -c '.data' "$FV_RESP"; }
fv_expect() { # expected HTTP, expected business code, label
  [ "$FV_HTTP_CODE" = "$1" ] || fv_fail "$3: HTTP $FV_HTTP_CODE (want $1)"
  [ "$(fv_code)" = "$2" ] || fv_fail "$3: code $(fv_code) (want $2)"
  fv_ok "$3"
}
fv_ok() { FV_P=$((FV_P+1)); printf 'PASS %s\n' "$1"; }
fv_eq() { [ "$2" = "$3" ] && fv_ok "$1" || fv_fail "$1: expected [$2] actual [$3]"; }
fv_sql() { "$FV_PSQL" "$FV_DSN" -v ON_ERROR_STOP=1 -tAc "$1"; }
fv_sql_raw() { "$FV_PSQL" "$FV_DSN" -v ON_ERROR_STOP=1 -tAc "$1"; }
fv_wait_sql() { # SQL expected timeout label
  local deadline=$((SECONDS+$3)) value
  while [ "$SECONDS" -lt "$deadline" ]; do
    value=$(fv_sql "$1")
    [ "$value" = "$2" ] && { fv_ok "$4"; return 0; }
    sleep 1
  done
  fv_fail "$4: expected [$2], last [$value] after ${3}s"
}
fv_wait_sql_nonempty() {
  local deadline=$((SECONDS+$2)) value
  while [ "$SECONDS" -lt "$deadline" ]; do
    value=$(fv_sql "$1"); [ -n "$value" ] && { printf '%s' "$value"; return 0; }; sleep 1
  done
  fv_fail "SQL did not return a value after ${2}s: $1"
}
fv_wait_status() { # flow expected timeout
  local id="$1" want="$2" timeout="$3" deadline=$((SECONDS+$3)) value
  while [ "$SECONDS" -lt "$deadline" ]; do
    fv_auth_http GET "/api/flows/$id"
    [ "$FV_HTTP_CODE" = 200 ] || fv_fail "detail $id HTTP $FV_HTTP_CODE"
    value=$(jq -r '.data.status // ""' "$FV_RESP")
    [ "$value" = "$want" ] && { fv_ok "$id status=$want"; return 0; }
    case "$value" in stopped|handed_off|succeeded) fv_fail "$id reached $value while waiting for $want";; esac
    sleep 1
  done
  fv_fail "$id status timeout: expected $want, last $value"
}
fv_detail() { fv_auth_http GET "/api/flows/$1"; [ "$FV_HTTP_CODE" = 200 ] || fv_fail "GET Flow $1 HTTP $FV_HTTP_CODE"; }
fv_field() { fv_detail "$1"; jq -r ".data.$2 // \"\"" "$FV_RESP"; }

fv_signup() { # prefix; sets TOK/TEN/FUID, creates workspace WID and project layout
  local prefix="$1" email pw body code
  email="fv2_${prefix}_$(date +%s)_${RANDOM}@tako.test"
  pw="$(python3 -c 'import secrets;print(secrets.token_urlsafe(24))')"
  body=$(jq -cn --arg e "$email" --arg p "$pw" '{email:$e,password:$p}')
  fv_http POST /api/auth/signup "$body"
  code=$(fv_code); [ "$FV_HTTP_CODE" = 201 ] && [ "$code" = 0 ] || fv_fail "signup HTTP $FV_HTTP_CODE code $code"
  TOK=$(jq -r '.data.accessToken // ""' "$FV_RESP")
  TEN=$(jq -r '.data.tenant.id // ""' "$FV_RESP")
  FUID=$(jq -r '.data.user.id // ""' "$FV_RESP")
  [ -n "$TOK" ] && [ "$TOK" != null ] && [ -n "$TEN" ] || fv_fail "signup omitted identity"
  FV_EMAIL="$email"; FV_PASSWORD="$pw"
  body=$(jq -cn --arg n "flow-v2-$prefix-$(date +%s)" '{name:$n}')
  fv_auth_http POST /api/workspaces "$body"; fv_expect 201 0 "create workspace"
  WID=$(jq -r '.data.workspace.id // ""' "$FV_RESP"); [ -n "$WID" ] || fv_fail "workspace id missing"
  PROJECT="$FV_WS_ROOT/tenants/$TEN/workspaces/$WID"
  mkdir -p "$PROJECT/content" "$PROJECT/runtime" || fv_fail "create project directories"
  [ -f "$PROJECT/layout.json" ] || printf '{"formatVersion":1}\n' > "$PROJECT/layout.json"
  # Provider base URL is an engine-process setting. This script cannot change a
  # running engine; a deterministic response from the created Flow proves wiring.
  local provider="${FV_MODEL%%/*}" token
  token=$(printf '%s' "$provider" | tr '[:lower:]-' '[:upper:]_')
  # Construct with the provider's real API-key environment name.
  body=$(jq -cn --arg model "$FV_MODEL" --arg env "${token}_API_KEY" --arg custom_env "TAKO_PROVIDER_${token}_API_KEY" --arg key "$FV_FAKE_KEY" \
    '{modelRef:$model,mcpServers:{},secrets:({($env):$key,($custom_env):$key}),sandbox:{network:false}}')
  fv_auth_http PUT "/api/tenants/$TEN/runtime-config" "$body"; fv_expect 200 0 "configure deterministic model"
  fv_ok "registered isolated tenant $TEN"
}
fv_flow_ids() { fv_auth_http GET "/api/workspaces/$WID/flows?limit=200"; jq -r '.data.flows[]?.flowId // empty' "$FV_RESP"; }
fv_create_flow() { # scenario [recoveryOf] [extra prompt marker]; sets FID SID RID
  local scenario="$1" recovery="${2:-}" extra="${3:-}" before after text deadline code recovery_session=''
  before=$(fv_flow_ids)
  text="FLOW_V2_SCENARIO=$scenario $extra"
  if [ -n "$recovery" ]; then
    text="$text FLOW_V2_RECOVERY_OF=$recovery"
    recovery_session=$(fv_sql "SELECT source_session_id FROM flow_runs WHERE id='$(fv_sql_literal "$recovery")'")
    [ -n "$recovery_session" ] || fv_fail "recovery source session missing for $recovery"
  fi
  body=$(jq -cn --arg t "$text" --arg w "$WID" --arg s "$recovery_session" --arg m "m_fv2_$(date +%s)_$RANDOM" \
    '{messageId:$m,text:$t,executionMode:(if $t|contains("FLOW_V2_RECOVERY_OF=") then "agent" else "flow" end)} + (if $s!="" then {sessionId:$s} else {workspaceId:$w} end)')
  deadline=$((SECONDS+120))
  while :; do
    fv_auth_http POST /api/runs "$body"; code=$(fv_code)
    case "$FV_HTTP_CODE:$code" in 200:0|202:0) break;; esac
    [ "$code" = 112101 ] && [ "$SECONDS" -lt "$deadline" ] || fv_fail "create planning run HTTP $FV_HTTP_CODE code $code"
    sleep 2
  done
  RID=$(jq -r '.data.runId // ""' "$FV_RESP"); SID=$(jq -r '.data.sessionId // ""' "$FV_RESP")
  [ -n "$RID" ] && [ "$RID" != null ] && [ -n "$SID" ] || fv_fail "planning run identity missing"
  deadline=$((SECONDS+$FV_TIMEOUT))
  while [ "$SECONDS" -lt "$deadline" ]; do
    after=$(fv_flow_ids)
    FID=$(printf '%s\n' "$after" | grep -vxF "$before" | head -1 || true)
    [ -n "$FID" ] && { fv_ok "start_flow created $FID ($scenario)"; return 0; }
    sleep 1
  done
  fv_fail "start_flow did not create a Flow for $scenario after ${FV_TIMEOUT}s"
}
fv_task_handoff() { # sourceSession sourceFlow; normal parent run uses real TaskCreate
  local session="$1" flow="$2" body code deadline=$((SECONDS+120))
  body=$(jq -cn --arg t "FLOW_V2_TASK_OF=$flow" --arg s "$session" --arg m "m_fv2_task_$(date +%s)_$RANDOM" \
    '{messageId:$m,text:$t,sessionId:$s}')
  while :; do
    fv_auth_http POST /api/runs "$body"; code=$(fv_code)
    case "$FV_HTTP_CODE:$code" in 200:0|202:0) break;; esac
    [ "$code" = 112101 ] && [ "$SECONDS" -lt "$deadline" ] || fv_fail "Task handoff run HTTP $FV_HTTP_CODE code $code"
    sleep 2
  done
  RID=$(jq -r '.data.runId' "$FV_RESP")
}
fv_notification() { # flow kind; sets NID NSTATUS NTITLE
  fv_auth_http GET '/api/flow-notifications?limit=200'
  [ "$FV_HTTP_CODE" = 200 ] || fv_fail "notification list HTTP $FV_HTTP_CODE"
  local row
  row=$(jq -c --arg f "$1" --arg k "$2" '[.data.items[]? | select(.flowId==$f and .kind==$k)] | last // empty' "$FV_RESP")
  [ -n "$row" ] || fv_fail "notification missing flow=$1 kind=$2"
  NID=$(jq -r '.notificationId' <<<"$row"); NSTATUS=$(jq -r '.status' <<<"$row"); NTITLE=$(jq -r '.title' <<<"$row")
}
fv_wait_notification() {
  local deadline=$((SECONDS+$4)) status
  while [ "$SECONDS" -lt "$deadline" ]; do
    fv_auth_http GET '/api/flow-notifications?limit=200'
    status=$(jq -r --arg f "$1" --arg k "$2" '[.data.items[]? | select(.flowId==$f and .kind==$k)] | last.status // empty' "$FV_RESP")
    [ "$status" = "$3" ] && { fv_ok "notification $1/$2=$3"; return 0; }
    sleep 1
  done
  fv_fail "notification $1/$2 timeout: expected $3 last ${status:-missing}"
}
fv_clone_queued() { # newID templateFlowID goal script [allowAgentsJSON]; direct PG fixture, real scheduler consumes it
  local id="$1" template="$2" goal="$3" script="$4" allow_agents="${5:-}" qid qgoal qscript qallow
  qid=$(fv_sql_literal "$id"); qgoal=$(fv_sql_literal "$goal"); qscript=$(fv_sql_literal "$script"); qallow=$(fv_sql_literal "$allow_agents")
  fv_sql "INSERT INTO flow_runs (id,tenant_id,user_id,workspace_id,source_session_id,source_run_id,create_idempotency_key,goal,status,script,args_json,allow_agents,recovery_root,created_at,updated_at)
    SELECT '$qid',tenant_id,user_id,workspace_id,source_session_id,'r_$qid','k_$qid','$qgoal','queued','$qscript',args_json,coalesce(nullif('$qallow','')::jsonb,allow_agents),'$qid',now(),now()
    FROM flow_runs WHERE id='$(fv_sql_literal "$template")'" >/dev/null || fv_fail "seed queued Flow $id"
  FID="$id"
}
fv_project_path() { printf '%s/tenants/%s/workspaces/%s' "$FV_WS_ROOT" "$TEN" "$WID"; }
fv_browser() { # mode flow session; required executable interface documented in scripts
  local runner="${TAKO_BROWSER_RUNNER:-}" mode="$1" flow="$2" session="$3"
  [ -n "$runner" ] || fv_die "TAKO_BROWSER_RUNNER is required for real browser checks (no silent skip)"
  [ -x "$runner" ] || fv_die "TAKO_BROWSER_RUNNER is not executable: $runner"
  fv_login
  local auth="$FV_TMP/browser-auth.json"
  jq -cn --arg token "$TOK" --arg email "$FV_EMAIL" --arg password "$FV_PASSWORD" \
    --arg tenant "$TEN" --arg user "$FUID" --arg workspace "$WID" \
    '{token:$token,email:$email,password:$password,tenantId:$tenant,userId:$user,workspaceId:$workspace}' > "$auth"
  chmod 600 "$auth"
  local evidence_dir="${TAKO_FLOW_EVIDENCE_DIR:-$FV_TMP}"
  mkdir -p "$evidence_dir"
  "$runner" --base "$FV_BASE" --web-base "${TAKO_WEB_BASE:-}" --flow "$flow" --session "$session" --mode "$mode" --auth-file "$auth" \
    >"$evidence_dir/browser-$mode.log" 2>&1 || { cp "$evidence_dir/browser-$mode.log" "$evidence_dir/browser-$mode-failure.log"; fv_fail "browser $mode failed; see $evidence_dir/browser-$mode-failure.log"; }
  fv_ok "real browser $mode"
}
fv_crash_probe() { # required backend test adapter; missing seam must be red, not skipped
  local helper="${TAKO_FLOW_CRASH_PROBE:-}"
  [ -n "$helper" ] && [ -x "$helper" ] || fv_die "TAKO_FLOW_CRASH_PROBE executable is required for deterministic launcher windows"
  FV_CRASH_PROBE="$helper"
}
fv_process_start() {
  local pid="$1"
  if [ -r "/proc/$pid/stat" ]; then
    # comm may contain spaces/parentheses; field 22 follows the final ') '.
    python3 -c 'import sys; s=open(sys.argv[1]).read(); print(s[s.rfind(") ")+2:].split()[19])' "/proc/$pid/stat"
  else
    ps -o lstart= -p "$pid" | tr -s ' ' | sed 's/^ //;s/ $//'
  fi
}
fv_stop_owned() { # only PIDs this script started; never broad pkill
  local pid="$1" start="$2" now
  [ -n "$pid" ] && [ "$pid" -gt 1 ] || fv_fail "refusing unsafe PID '$pid'"
  now=$(fv_process_start "$pid" 2>/dev/null || true)
  [ "$now" = "$start" ] || return 0
  kill -TERM "$pid" 2>/dev/null || true
}
