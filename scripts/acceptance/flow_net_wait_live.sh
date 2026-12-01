#!/usr/bin/env bash
# flow_net_wait_live.sh — Flow 联网审批「一个提示一直等」改造活体（doc/95 §4.5 修订；
# 施工包 §10.6–10.8）。三个场景：
#
#   长挂（§10.6）：autonomous Flow 的 web_search 审批没人点 → 挂起 >3 分钟不被任何
#       一层掐断（GET list 一直 pending、run 一直 running、call 一直挂着），点 allow
#       → 挂起的请求放行（call 离开 running 真出站）、审批行 approved、GET 无 pending（卡消失）；
#   终态收口（§10.7）：造 pending + SQL 把 flow_runs 置 succeeded → 收口器删行 +
#       SSE resolved(flow_ended)（载荷逐字）；
#   迟到点击（§10.8）：收口后的行上 POST 决定 → 404 120301（红字路径保留）。
#
# 本脚本自己起停 fake 模型与隔离引擎（kill 只打自己起的 PID）：独立 PG 库（TAKO_PG_DSN，
# 须指向空库）、独立 Redis db、独立 workspace。不碰开发库 tako，不调 /api/dev/reset。
#
# 用法（本机无 docker，PG 沿 dev.sh 的 5433 实例；psql 不在 PATH 时给 TAKO_PSQL）：
#   LC_ALL=C TAKO_PG_DSN="host=127.0.0.1 port=5433 dbname=tako_netwait sslmode=disable" \
#   TAKO_PSQL="$HOME/dev/ykcode/learn-golang/otel-ch-native/bin/postgres/bin/psql" \
#     bash scripts/acceptance/flow_net_wait_live.sh
# 参数化：TAKO_PG_DSN（必填）、TAKO_PSQL、TAKO_ENGINE_PORT（默认 8958）、
#   TAKO_FAKE_PORT（默认 8959）、TAKO_REDIS_URL（默认 redis://127.0.0.1:6390/12）、
#   TAKO_FLOW_WAIT_SECONDS（长挂观察窗，默认 190，须 >180）。
set -uo pipefail
export LC_ALL=C

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
EINO="$ROOT/yk-tako-eino"
LIB="$ROOT/scripts/acceptance/flow_v2_live_lib.sh"
FAKE="$ROOT/scripts/acceptance/flow_v2_fake_model.py"
PSQL="${TAKO_PSQL:-psql}"
DSN="${TAKO_PG_DSN:-}"
if [ -z "$DSN" ]; then
  echo "TAKO_PG_DSN 必填（指向一个空的隔离 PG 库，别拿开发库当靶子）" >&2
  exit 2
fi
"$PSQL" "$DSN" -tAc 'SELECT 1' >/dev/null 2>&1 || { echo "TAKO_PG_DSN 连不上：$DSN" >&2; exit 2; }

ENGINE_PORT="${TAKO_ENGINE_PORT:-8958}"
FAKE_PORT="${TAKO_FAKE_PORT:-8959}"
REDIS_URL="${TAKO_REDIS_URL:-redis://127.0.0.1:6390/12}"
WAIT_SECONDS="${TAKO_FLOW_WAIT_SECONDS:-190}"
FAKE_KEY="fake-netwait-$(date +%s)"
BASE="http://127.0.0.1:$ENGINE_PORT"
FAKE_BASE="http://127.0.0.1:$FAKE_PORT"

if lsof -tiTCP:"$ENGINE_PORT" -sTCP:LISTEN >/dev/null 2>&1; then
  echo "端口 $ENGINE_PORT 已被占用；换 TAKO_ENGINE_PORT（不杀别人的进程）" >&2; exit 2
fi
if lsof -tiTCP:"$FAKE_PORT" -sTCP:LISTEN >/dev/null 2>&1; then
  echo "端口 $FAKE_PORT 已被占用；换 TAKO_FAKE_PORT（不杀别人的进程）" >&2; exit 2
fi

SCRATCH=$(mktemp -d "${TMPDIR:-/tmp}/tako-net-wait.XXXXXX")
EVIDENCE="$SCRATCH/evidence"
mkdir -p "$EVIDENCE"
BIN="$SCRATCH/yktako"
WS="$SCRATCH/workspace"
ELOG="$SCRATCH/engine.log"
FLOG="$SCRATCH/fake.log"
PID_ENGINE=""; PID_FAKE=""; PID_SSE=""
FAILS=0; PASSES=0
ok()   { PASSES=$((PASSES+1)); printf 'PASS %s\n' "$*"; }
no()   { FAILS=$((FAILS+1)); printf 'FAIL %s\n' "$*" >&2; }
eq_or_no() { [ "$2" = "$3" ] && ok "$1" || no "$1（got [$2] want [$3]）"; }

cleanup() {
  set +u
  local ec=$?
  echo ""
  echo "===== 清理（只停本脚本起的进程）====="
  for pid in "$PID_SSE" "$PID_ENGINE" "$PID_FAKE"; do
    if [ -n "$pid" ] && kill -0 "$pid" 2>/dev/null; then
      kill -TERM "$pid" 2>/dev/null
      for _ in $(seq 40); do kill -0 "$pid" 2>/dev/null || break; sleep 0.25; done
      kill -9 "$pid" 2>/dev/null
    fi
  done
  if [ "$ec" = 0 ] && [ "${FAILS:-0}" = 0 ]; then
    rm -rf "$SCRATCH"
    echo "  scratch 已删（全绿）：$SCRATCH"
  else
    echo "  有失败（exit=$ec），证据保留在：$EVIDENCE（scratch：$SCRATCH；engine.log=$SCRATCH/engine.log）"
  fi
}
trap cleanup EXIT

GO="${TAKO_GO:-go}"
if ! command -v "$GO" >/dev/null 2>&1; then
  GO="$HOME/sdk/go1.27.0/bin/go"
  [ -x "$GO" ] || { echo "找不到 go（用 TAKO_GO 指定）" >&2; exit 2; }
fi

echo "===== 前置：pg_search + 构建 ====="
"$PSQL" "$DSN" -c 'CREATE EXTENSION IF NOT EXISTS pg_search CASCADE;' >/dev/null 2>&1 \
  || { echo "pg_search 扩展装不上（库要能装 pg_search，见 scripts/acceptance/README.md）" >&2; exit 2; }
(cd "$EINO" && "$GO" build -o "$BIN" ./cmd/yktako) || { echo "构建失败" >&2; exit 2; }

echo "===== 起 fake 模型（:$FAKE_PORT）与隔离引擎（:$ENGINE_PORT）====="
# fake 模型启动时就要读密钥（environment only，不进 argv）。
export TAKO_FLOW_FAKE_KEY="$FAKE_KEY"
python3 "$FAKE" --host 127.0.0.1 --port "$FAKE_PORT" >>"$FLOG" 2>&1 &
PID_FAKE=$!
code=""
for _ in $(seq 30); do
  code=$(curl -sS -m 1 -o /dev/null -w '%{http_code}' -X POST "$FAKE_BASE/v1/chat/completions" \
    -H 'Content-Type: application/json' -d '{"model":"probe","messages":[]}' 2>/dev/null || true)
  [ "$code" = "401" ] && break
  sleep 0.5
done
[ "$code" = "401" ] || { echo "fake 模型 15s 没就绪，日志：$FLOG" >&2; tail -20 "$FLOG" >&2; exit 2; }

(
  cd "$EINO" || exit 1
  export TAKO_MEMORY_MODE=markdown
  # 引擎进程环境把 deepseek 的 BaseURL 指到 fake（Driver 冻结模型 ref deepseek/deepseek-flash）。
  export TAKO_PROVIDER_DEEPSEEK_BASE_URL="$FAKE_BASE"
  # Flow 运行时的 owner 身份/角色管理员 DSN 必须指向**同一个隔离库**（.env 里的值指向
  # 开发库 tako，隔离引擎不能沿用——否则 call 的 operator clearance 打错库，call 起不来）。
  export TAKO_FLOW_ROLE_ADMIN_DSN="$DSN"
  export TAKO_JWT_SECRET="${TAKO_JWT_SECRET:-dev-only-jwt-secret-change-me-32bytes}"
  export TAKO_DATA_KEY="${TAKO_DATA_KEY:-data-key-aaaaaaaaaaaaaaaaaaaaaaaa32}"
  exec "$BIN" -engine "127.0.0.1:$ENGINE_PORT" -pg "$DSN" -redis "$REDIS_URL" -workspace "$WS"
) >>"$ELOG" 2>&1 &
PID_ENGINE=$!
for _ in $(seq 60); do
  curl -sS -m 1 -o /dev/null "$BASE/api/auth/login" 2>/dev/null && break
  if ! kill -0 "$PID_ENGINE" 2>/dev/null; then
    echo "引擎启动即退，日志：$ELOG" >&2; tail -20 "$ELOG" >&2; exit 2
  fi
  sleep 0.5
done
curl -sS -m 1 -o /dev/null "$BASE/api/auth/login" 2>/dev/null || { echo "引擎 30s 没起来，日志：$ELOG" >&2; exit 2; }
echo "  引擎 ready（pid=$PID_ENGINE）"

# 复用 Flow v2 活体底座（注册/租户配密/SQL/HTTP 帮手）。lib 只读这五个变量；
# fv_preflight 里的 fv_init_tmp 会重挂 EXIT trap，之后必须把本脚本的 cleanup 挂回去。
export TAKO_BASE="$BASE"
export TAKO_PG_DSN="$DSN"
export TAKO_PSQL="$PSQL"
export TAKO_WS_ROOT="$WS"
export TAKO_FLOW_FAKE_BASE="$FAKE_BASE"
export TAKO_FLOW_FAKE_KEY="$FAKE_KEY"
mkdir -p "$WS"
# shellcheck disable=SC1090
source "$LIB"
fv_preflight
trap cleanup EXIT
fv_signup netwait
printf 'evidence=%s\n' "$EVIDENCE" | tee "$EVIDENCE/00-start.txt"

# --- 场景帮手（与 flow_net_hitl_live.sh 同形）------------------------------------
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

# fv_flow_call_status <flowId> → 该 Flow 第一条 call 的状态（queued/running/succeeded/…）
fv_flow_call_status() {
  fv_sql "SELECT coalesce((SELECT status FROM flow_agent_calls WHERE flow_id='$(fv_sql_literal "$1")' ORDER BY created_at LIMIT 1),'')"
}

echo ""
echo "===== 场景 A：长挂 >${WAIT_SECONDS}s 不被掐断，allow 后放行（§10.6）====="
fv_create_flow_net netsearch autonomous
AID="$FID"; ASID="$SID"
fv_wait_pending "$ASID" 150 'A-pending'
APPROVAL_A="$APPROVAL_ID"
START=$(date +%s)
# 观察窗：每 10s 验一次「行还 pending、run 还 running、call 还挂起」——期间没有任何
# 一层（沙箱／出站客户端 Timeout=0／代理 http.Server 无读写超时／门控）掐断这个挂起。
while :; do
  NOW=$(date +%s); ELAPSED=$((NOW-START))
  pending=$(fv_sql "SELECT count(*) FROM flow_net_approvals WHERE id='$(fv_sql_literal "$APPROVAL_A")' AND status='pending'")
  runstatus=$(fv_sql "SELECT status FROM flow_runs WHERE id='$(fv_sql_literal "$AID")'")
  callstatus=$(fv_flow_call_status "$AID")
  if [ "$pending" != "1" ] || [ "$runstatus" != "running" ] || { [ "$callstatus" != "running" ] && [ "$callstatus" != "queued" ]; }; then
    fv_auth_http GET "/api/flows/net-approval?sessionId=$ASID"; cp "$FV_RESP" "$EVIDENCE/A-broke.json"
    no "A: 挂起在第 ${ELAPSED}s 被改变（pending=$pending run=$runstatus call=$callstatus）"
    break
  fi
  fv_auth_http GET "/api/flows/net-approval?sessionId=$ASID"
  [ "$FV_HTTP_CODE" = 200 ] && [ "$(fv_code)" = 0 ] || no "A: GET list HTTP $FV_HTTP_CODE code $(fv_code)"
  n=$(jq '[.data.approvals[]? | select(.status=="pending")] | length' "$FV_RESP")
  [ "$n" = 1 ] || no "A: GET list pending=$n（want 1）"
  if [ "$ELAPSED" -ge "$WAIT_SECONDS" ]; then
    ok "A: 挂起 ${ELAPSED}s（>${WAIT_SECONDS}s）行仍 pending、run 仍 running、GET list 仍一张卡"
    printf 'A hang elapsed=%ss pending=1 run=running call=%s\n' "$ELAPSED" "$callstatus" | tee "$EVIDENCE/A-hang.txt"
    break
  fi
  sleep 10
done
# allow → 挂起的请求放行：call 必须离开挂起（web_search 真出站），行翻 approved。
fv_decide "$APPROVAL_A" allow 'A-allow'
deadline=$((SECONDS+90)); CALL_END=""
while [ "$SECONDS" -lt "$deadline" ]; do
  callstatus=$(fv_flow_call_status "$AID")
  case "$callstatus" in
    succeeded|failed|cancelled|interrupted) CALL_END="$callstatus"; break;;
  esac
  sleep 1
done
[ -n "$CALL_END" ] || no "A: allow 后 90s call 仍未收场（挂起没被放行）"
row=$(fv_sql "SELECT status FROM flow_net_approvals WHERE id='$(fv_sql_literal "$APPROVAL_A")'")
eq_or_no "A: 审批行翻 approved" "approved" "$row"
case "$CALL_END" in
  succeeded) ok "A: 放行后 call succeeded（出站真执行）" ;;
  failed)    ok "A: 放行后 call 收场（failed=上游搜索失败，非拒绝——放行已发生）" ;;
  *) no "A: call 终态异常：$CALL_END" ;;
esac
fv_auth_http GET "/api/flows/net-approval?sessionId=$ASID"
n=$(jq '[.data.approvals[]? | select(.status=="pending")] | length' "$FV_RESP")
eq_or_no "A: 决定后 GET list 无 pending（卡消失）" "0" "$n"
cp "$FV_RESP" "$EVIDENCE/A-after-allow.json"
echo "--- A: 决定响应字节 ---"; cat "$EVIDENCE/decide-A-allow.json"
echo "--- A: allow 后 GET list 字节 ---"; cat "$EVIDENCE/A-after-allow.json"

echo ""
echo "===== 场景 B：终态收口（§10.7）====="
fv_create_flow_net netsearch autonomous
BID="$FID"; BSID="$SID"
fv_wait_pending "$BSID" 150 'B-pending'
APPROVAL_B="$APPROVAL_ID"
# 先挂一条 SSE 读协程（从「只推新事件」游标起），再 SQL 把 run 置 succeeded。
# 收口器拍间隔与 relay 同拍（500ms），给 15s 收敛窗。
SSE_OUT="$EVIDENCE/B-sse.txt"
curl -sS -N --max-time 90 -H "Authorization: Bearer $TOK" "$BASE/api/events?last_event_id=%24" >"$SSE_OUT" 2>/dev/null &
PID_SSE=$!
sleep 1
fv_sql "UPDATE flow_runs SET status='succeeded', finished_at=now(), updated_at=now() WHERE id='$(fv_sql_literal "$BID")'" >/dev/null
deadline=$((SECONDS+15)); GONE=""
while [ "$SECONDS" -lt "$deadline" ]; do
  n=$(fv_sql "SELECT count(*) FROM flow_net_approvals WHERE id='$(fv_sql_literal "$APPROVAL_B")' AND status='pending'")
  if [ "$n" = "0" ]; then GONE=1; break; fi
  sleep 1
done
[ -n "$GONE" ] && ok "B: run 置 succeeded 后 pending 行被收口器删除" || no "B: 15s 内 pending 行未被收口"
# 等 SSE 帧落文件（最多 20s），然后收掉读协程。注意：SSE data 里的载荷 JSON 是转义字节
# （\"decision\\":\\"flow_ended\\"），断言要匹配未转义的取值串而不是带引号的整体。
deadline=$((SECONDS+20))
while [ "$SECONDS" -lt "$deadline" ] && ! grep -q 'flow_ended' "$SSE_OUT" 2>/dev/null; do
  sleep 1
done
kill "$PID_SSE" 2>/dev/null || true
wait "$PID_SSE" 2>/dev/null || true
PID_SSE=""
if grep -q 'flow_net_approval_resolved' "$SSE_OUT" && grep -q 'flow_ended' "$SSE_OUT"; then
  ok "B: SSE 流里出现 resolved(flow_ended)"
  echo "--- B: SSE resolved(flow_ended) 帧原文 ---"
  grep 'flow_net_approval_resolved' "$SSE_OUT" | head -2 | tee "$EVIDENCE/B-sse-frames.txt"
else
  no "B: SSE 流里没有 flow_ended 载荷"
  cp "$SSE_OUT" "$EVIDENCE/B-sse-missing.txt"
fi
rows=$(fv_sql "SELECT count(*) FROM flow_net_approvals WHERE id='$(fv_sql_literal "$APPROVAL_B")'")
eq_or_no "B: 行已物理删除（不是翻状态）" "0" "$rows"

echo ""
echo "===== 场景 C：迟到点击 → 404 120301（§10.8）====="
body=$(jq -cn --arg id "$APPROVAL_B" '{approvalId:$id,decision:"allow"}')
fv_auth_http POST /api/flows/net-approval "$body"
eq_or_no "C: 收口后 POST 决定 → HTTP 404" "404" "$FV_HTTP_CODE"
eq_or_no "C: 业务码 120301" "120301" "$(fv_code)"
eq_or_no "C: 文案（红字路径保留）" "找不到这条联网审批" "$(jq -r '.message' "$FV_RESP")"
cp "$FV_RESP" "$EVIDENCE/C-late-click.json"
echo "--- C: 迟到点击响应字节（信封 code→message→data 序）---"
cat "$EVIDENCE/C-late-click.json"

echo ""
printf 'FLOW_NET_WAIT_LIVE_PASS=%s FAIL=%s\n' "$PASSES" "$FAILS"
printf 'FLOW_NET_WAIT_EVIDENCE=%s\n' "$EVIDENCE"
[ "$FAILS" = 0 ]
