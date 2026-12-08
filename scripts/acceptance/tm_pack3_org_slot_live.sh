#!/usr/bin/env bash
# tm_pack3_org_slot_live.sh —— 组织两格落表与即时推送活体（doc/109 §5.4；施工包 M9 / T3）。
#
# 验证完整端到端链路（真起 yktako + tm + 隔离 PG + 一次性 Redis）：
#   1. 改前：tm_org_slots 无 embedding 行，tm 生效视图为空；
#   2. 改一格（PUT /api/tenants/:id/runtime-config 写 org/embed-v1）→
#      org_model_slot_settings 真源落行（version=1），**不等对账** tm_org_slots 立刻变
#      （ref=org/embed-v1, version=1, deleted=false），tm config-overview 生效视图立刻见；
#   3. 再改一格（org/embed-v2）→ 副本立刻变为 v2；
#   4. 改回旧模型（org/embed-v1）→ 副本立刻跟着回（version=3）；
#   5. 批量（/platform/batch）与对账（/platform/reconcile）重放同一组织格 → 不产生重复行（count=1）；
#   6. 清空组织格（embedding: null）→ 真源删行，副本立刻软删（deleted=true），生效视图回空。
#
# 参数（全部走环境变量）：
#   TAKO_BASE / TM_BASE / TAKO_PG_DSN / TAKO_PSQL / TAKO_ENV / TAKO_WS_ROOT / TM_REDIS_PORT
set -euo pipefail
export LC_ALL=C

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
TS="$(date +%s)"
TAKO_BASE="${TAKO_BASE:-http://127.0.0.1:8971}"
TM_BASE="${TM_BASE:-http://127.0.0.1:8972}"
REDIS_PORT="${TM_REDIS_PORT:-8973}"
FAKE_PORT="${TM_FAKE_PORT:-8974}"
FAKE_KEY="fake-orgslot-${TS}-${RANDOM}"
TAKO_PG_DSN="${TAKO_PG_DSN:-host=127.0.0.1 port=5433 dbname=tako_live_tm3_orgslot sslmode=disable}"
TAKO_PSQL="${TAKO_PSQL:-psql}"
TAKO_ENV="${TAKO_ENV:-$ROOT/yk-tako-eino/.env}"
TAKO_WS_ROOT="${TAKO_WS_ROOT:-$ROOT/tmp/tm-org-slot-live}"
WS="${TAKO_WS_ROOT}"

ENG_PORT="${TAKO_BASE##*:}"; ENG_PORT="${ENG_PORT%%/*}"
TM_PORT="${TM_BASE##*:}"; TM_PORT="${TM_PORT%%/*}"
PGHOST="$(echo "${TAKO_PG_DSN}" | tr ' ' '\n' | sed -n 's/^host=//p' | head -1)"; PGHOST="${PGHOST:-127.0.0.1}"
PGPORT="$(echo "${TAKO_PG_DSN}" | tr ' ' '\n' | sed -n 's/^port=//p' | head -1)"; PGPORT="${PGPORT:-5433}"
PGDB="$(echo "${TAKO_PG_DSN}" | tr ' ' '\n' | sed -n 's/^dbname=//p' | head -1)"; PGDB="${PGDB:-tako_live_tm3_orgslot}"

JWT_SECRET='tm-orgslot-live-jwt-secret-32b!!'
TAKO_DATA_KEY='tm-orgslot-live-data-key-32byte!'
TM_DATA_KEY='tm-orgslot-live-tm-data-key-32b!'

PASS=0; FAIL=0; FAIL_NOTES=""
ok()   { PASS=$((PASS+1)); echo "  ✓ $*"; }
fail() { FAIL=$((FAIL+1)); FAIL_NOTES="${FAIL_NOTES}
$*"; echo "  ✗ $*"; }
die()  { echo "环境不对：$*" >&2; exit 2; }
psqlq() { "${TAKO_PSQL}" "${TAKO_PG_DSN}" -tAc "$1"; }

REDIS_PID=""; FAKE_PID=""; TM_PID=""; ENG_PID=""; DB_CREATED=0
cleanup() {
  [ -n "${ENG_PID}" ]   && kill "${ENG_PID}"   2>/dev/null || true
  [ -n "${TM_PID}" ]    && kill "${TM_PID}"    2>/dev/null || true
  [ -n "${FAKE_PID}" ]  && kill "${FAKE_PID}"  2>/dev/null || true
  [ -n "${REDIS_PID}" ] && kill "${REDIS_PID}" 2>/dev/null || true
  wait 2>/dev/null || true
  if [ "${DB_CREATED}" = 1 ]; then
    "${DROPDB}" -h "${PGHOST}" -p "${PGPORT}" --if-exists "${PGDB}" 2>/dev/null || true
    echo "  · 已删隔离库 ${PGDB}"
  fi
}
trap cleanup EXIT

echo "===== T3 组织两格落表与即时推送活体 ====="
command -v lsof >/dev/null || die "缺少 lsof"
command -v python3 >/dev/null || die "缺少 python3"
command -v redis-server >/dev/null || die "缺少 redis-server"
if ! command -v go >/dev/null; then
  [ -x "$HOME/sdk/go1.27.0/bin/go" ] || die "找不到 go"
  export PATH="$HOME/sdk/go1.27.0/bin:$PATH"
fi
if ! command -v "${TAKO_PSQL}" >/dev/null; then
  for cand in "${PG_BIN_DIR:-}" \
    /opt/homebrew/opt/postgresql@17/bin /opt/homebrew/bin /usr/local/opt/postgresql@17/bin \
    "$HOME/dev/ykcode/learn-golang/otel-ch-native/bin/postgres/bin"; do
    if [ -n "${cand}" ] && [ -x "${cand}/psql" ]; then TAKO_PSQL="${cand}/psql"; break; fi
  done
fi
command -v "${TAKO_PSQL}" >/dev/null || die "找不到 psql"
PSQLDIR="${TAKO_PSQL%psql}"
CREATEDB="${PSQLDIR}createdb"
DROPDB="${PSQLDIR}dropdb"
[ -f "${TAKO_ENV}" ] || die "找不到 ${TAKO_ENV}"

for p in "${ENG_PORT}" "${TM_PORT}" "${REDIS_PORT}" "${FAKE_PORT}"; do
  if lsof -nP -iTCP:"${p}" -sTCP:LISTEN >/dev/null 2>&1; then
    die "端口 ${p} 被占用"
  fi
done
ok "端口空闲：引擎 ${ENG_PORT} / tm ${TM_PORT} / redis ${REDIS_PORT} / 假模型 ${FAKE_PORT}"

PG_DSN_ISOLATED="${TAKO_PG_DSN}"
set -a
. "${TAKO_ENV}"
set +a
TAKO_PG_DSN="${PG_DSN_ISOLATED}"
BROKERS="${TAKO_REDPANDA_BROKERS:-}"
[ -n "${BROKERS}" ] || die "缺少 TAKO_REDPANDA_BROKERS"

rm -rf "${WS}"
mkdir -p "${WS}/engine-ws"

"${DROPDB}" -h "${PGHOST}" -p "${PGPORT}" --if-exists "${PGDB}" 2>/dev/null || true
"${CREATEDB}" -h "${PGHOST}" -p "${PGPORT}" "${PGDB}" || die "createdb 失败"
DB_CREATED=1
"${TAKO_PSQL}" "${TAKO_PG_DSN}" -c "CREATE EXTENSION IF NOT EXISTS vector CASCADE; CREATE EXTENSION IF NOT EXISTS pg_search CASCADE;" >/dev/null || die "装扩展失败"
ok "隔离库就绪（${PGDB}）"

( cd "${ROOT}/yk-tako-eino" && go build -o "${WS}/yktako" ./cmd/yktako ) || die "编译 yktako 失败"
( cd "${ROOT}/yk-tako-eino/third_party/yk-tako-mem" && go build -o "${WS}/tmbin" ./cmd/tm ) || die "编译 tm 失败"
ok "引擎与 tm 编译完成"

redis-server --port "${REDIS_PORT}" --save '' --appendonly no --daemonize no >"${WS}/redis.log" 2>&1 &
REDIS_PID=$!

TAKO_FLOW_FAKE_KEY="${FAKE_KEY}" python3 "${ROOT}/scripts/acceptance/flow_v2_fake_model.py" \
  --host 127.0.0.1 --port "${FAKE_PORT}" >"${WS}/fake.log" 2>&1 &
FAKE_PID=$!

TM_HTTP_ADDR="127.0.0.1:${TM_PORT}" \
TM_PG_DSN="${TAKO_PG_DSN}" \
TM_SCHEMA="tm" \
TM_DATA_KEY="${TM_DATA_KEY}" \
TM_TRUSTED_ISSUER="tako" \
TM_TRUSTED_SECRET="${JWT_SECRET}" \
TM_SERVICE_SECRET="${JWT_SECRET}" \
TM_CARRIER="pg" \
  "${WS}/tmbin" >"${WS}/tm.log" 2>&1 &
TM_PID=$!

for i in $(seq 1 30); do
  curl -sf "${TM_BASE}/healthz" 2>/dev/null | grep -q '"status":"ok"' && break
  sleep 1
done
curl -sf "${TM_BASE}/healthz" 2>/dev/null | grep -q '"status":"ok"' || { tail -20 "${WS}/tm.log"; die "tm 未就绪"; }
ok "tm 已就绪"

(
  cd "${ROOT}/yk-tako-eino" && \
  TAKO_JWT_SECRET="${JWT_SECRET}" \
  TAKO_DATA_KEY="${TAKO_DATA_KEY}" \
  TAKO_MEMORY_MODE="pipeline" \
  TAKO_REDPANDA_BROKERS="${BROKERS}" \
  TAKO_TM_BASE_URL="${TM_BASE}" \
  TAKO_TM_SERVICE_SECRET="${JWT_SECRET}" \
  TAKO_TM_TRUSTED_ISSUER="tako" \
  exec "${WS}/yktako" -engine "127.0.0.1:${ENG_PORT}" \
    -pg "${TAKO_PG_DSN}" \
    -redis "redis://127.0.0.1:${REDIS_PORT}/0" \
    -workspace "${WS}/engine-ws"
) >"${WS}/engine.log" 2>&1 &
ENG_PID=$!

for i in $(seq 1 60); do
  code="$(curl -s -o /dev/null -w '%{http_code}' "http://127.0.0.1:${ENG_PORT}/api/me/model-slots" 2>/dev/null || true)"
  if [ "${code}" != "000" ] && [ -n "${code}" ]; then break; fi
  sleep 1
done
[ "${code:-000}" != "000" ] || { tail -30 "${WS}/engine.log"; die "引擎未就绪"; }
ok "引擎已就绪"

call() {
  local m="$1" u="$2" tok="${3:-}" body="${4:-}"
  local -a args=()
  [ -n "${tok}" ] && args+=(-H "Authorization: Bearer ${tok}")
  if [ -n "${body}" ]; then
    HTTP_CODE="$(curl -s -o "${WS}/last.body" -w '%{http_code}' -X "${m}" "${u}" \
      ${args[@]+"${args[@]}"} -H 'Content-Type: application/json' -d "${body}")"
  else
    HTTP_CODE="$(curl -s -o "${WS}/last.body" -w '%{http_code}' -X "${m}" "${u}" \
      ${args[@]+"${args[@]}"} -H 'Content-Type: application/json')"
  fi
}

wait_sql() {
  local i=0 got=""
  while [ "${i}" -lt "$3" ]; do
    got="$(psqlq "$1" 2>/dev/null || true)"
    if [ "${got}" = "$2" ]; then return 0; fi
    sleep 1; i=$((i+1))
  done
  return 1
}

svc_token() {
  python3 - "${JWT_SECRET}" <<'PYEOF'
import base64, hashlib, hmac, json, sys, time
secret = sys.argv[1]
def b64(b): return base64.urlsafe_b64encode(b).rstrip(b"=")
now = int(time.time())
seg = b64(json.dumps({"alg":"HS256","typ":"JWT"},separators=(",",":")).encode()) + b"." + \
      b64(json.dumps({"sub":"tako-platform","typ":"service","iss":"tako","iat":now,"exp":now+300},separators=(",",":")).encode())
print((seg + b"." + b64(hmac.new(secret.encode(), seg, hashlib.sha256).digest())).decode())
PYEOF
}

# 注册管理员 A
call POST "${TAKO_BASE}/api/auth/signup" "" '{"email":"orgslot-'"${TS}"'@tako.test","password":"changeme123"}'
[ "${HTTP_CODE}" = "201" ] && ok "注册管理员 A" || fail "注册 HTTP ${HTTP_CODE}"
A_TOK="$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1]))["data"]["accessToken"])' "${WS}/last.body")"
A_UID="$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1]))["data"]["user"]["id"])' "${WS}/last.body")"
A_TEN="$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1]))["data"]["tenant"]["id"])' "${WS}/last.body")"
wait_sql "SELECT count(*) FROM tm.tm_users WHERE org_id='${A_TEN}' AND role='owner'" 1 10 \
  && ok "A 用户副本就位（org=${A_TEN}）" || fail "A 用户副本未到"

call POST "${TAKO_BASE}/api/auth/memory-token" "${A_TOK}"
SHORT_TOK="$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1]))["data"]["accessToken"])' "${WS}/last.body")"

overview_embed() {
  call GET "${TM_BASE}/api/console/config-overview" "${SHORT_TOK}"
  python3 -c 'import json,sys; v=json.load(open(sys.argv[1])); d=v.get("data"); print(d.get("embeddingView","") if isinstance(d,dict) else "ERR:"+json.dumps(v))' "${WS}/last.body"
}

dump_replica() {
  local label="$1"
  echo "  [${label}] 真源 org_model_slot_settings："
  "${TAKO_PSQL}" "${TAKO_PG_DSN}" -c "SELECT tenant_id, slot, ref, base_url, version FROM org_model_slot_settings WHERE tenant_id='${A_TEN}' ORDER BY slot" | sed 's/^/    /'
  echo "  [${label}] 副本 tm.tm_org_slots："
  "${TAKO_PSQL}" "${TAKO_PG_DSN}" -c "SELECT org_id, slot, ref, base_url, version, deleted FROM tm.tm_org_slots WHERE org_id='${A_TEN}' ORDER BY slot" | sed 's/^/    /'
  echo "  [${label}] tm 解析生效视图 embeddingView=$(overview_embed)"
}

# ── 段 1：改前 ──
echo "== 段 1：改前 =="
dump_replica "改前"
N0="$(psqlq "SELECT count(*) FROM tm.tm_org_slots WHERE org_id='${A_TEN}' AND slot='embedding'")"
EV0="$(overview_embed)"
[ "${N0}" = "0" ] && [ -z "${EV0}" ] && ok "改前：副本无 embedding 行，生效视图为空" || fail "改前异常：n=${N0} ev=${EV0}"

# ── 段 2：改组织级 embedding = org/embed-v1 → tm 副本立刻变 ──
echo "== 段 2：改组织级 embedding 为 org/embed-v1（不等对账，立刻推）=="
call PUT "${TAKO_BASE}/api/tenants/${A_TEN}/runtime-config" "${A_TOK}" \
  '{"modelRef":"deepseek/deepseek-chat","mcpServers":{},"secrets":{},"sandbox":{"network":false},"embedding":{"ref":"org/embed-v1","baseUrl":"http://127.0.0.1:'"${FAKE_PORT}"'/v1","protocol":"openai","apiKey":"'"${FAKE_KEY}"'"}}'
[ "${HTTP_CODE}" = "200" ] && ok "PUT runtime-config 写 org/embed-v1 返回 200" || fail "PUT v1 HTTP ${HTTP_CODE}: $(head -c 200 "${WS}/last.body")"

if wait_sql "SELECT ref || '|' || deleted FROM tm.tm_org_slots WHERE org_id='${A_TEN}' AND slot='embedding'" "org/embed-v1|false" 10; then
  VER1="$(psqlq "SELECT version FROM tm.tm_org_slots WHERE org_id='${A_TEN}' AND slot='embedding'")"
  TVER1="$(psqlq "SELECT version FROM org_model_slot_settings WHERE tenant_id='${A_TEN}' AND slot='embedding'")"
  ok "副本立刻变为 org/embed-v1（真源 version=${TVER1}, 副本 version=${VER1}, deleted=false）"
else
  fail "10s 内副本未立刻变为 v1（实际=$(psqlq "SELECT ref || '|' || deleted FROM tm.tm_org_slots WHERE org_id='${A_TEN}' AND slot='embedding'")）"
fi
EV1="$(overview_embed)"
[ "${EV1}" = "org/embed-v1 (org)" ] && ok "tm 生效视图立刻显示 org/embed-v1 (org)" || fail "生效视图=${EV1}"
dump_replica "改后-v1"

# ── 段 3：再改成 org/embed-v2 → 立刻变 v2 ──
echo "== 段 3：再改成 org/embed-v2 =="
call PUT "${TAKO_BASE}/api/tenants/${A_TEN}/runtime-config" "${A_TOK}" \
  '{"modelRef":"deepseek/deepseek-chat","mcpServers":{},"secrets":{},"sandbox":{"network":false},"embedding":{"ref":"org/embed-v2","baseUrl":"http://127.0.0.1:'"${FAKE_PORT}"'/v1","protocol":"openai","apiKey":"'"${FAKE_KEY}"'"}}'
[ "${HTTP_CODE}" = "200" ] && ok "PUT runtime-config 写 org/embed-v2 返回 200" || fail "PUT v2 HTTP ${HTTP_CODE}: $(head -c 200 "${WS}/last.body")"
if wait_sql "SELECT ref || '|' || deleted FROM tm.tm_org_slots WHERE org_id='${A_TEN}' AND slot='embedding'" "org/embed-v2|false" 10; then
  VER2="$(psqlq "SELECT version FROM tm.tm_org_slots WHERE org_id='${A_TEN}' AND slot='embedding'")"
  TVER2="$(psqlq "SELECT version FROM org_model_slot_settings WHERE tenant_id='${A_TEN}' AND slot='embedding'")"
  ok "副本立刻变为 org/embed-v2（真源 version=${TVER2}, 副本 version=${VER2}, deleted=false）"
else
  fail "10s 内副本未立刻变为 v2"
fi
EV2="$(overview_embed)"
[ "${EV2}" = "org/embed-v2 (org)" ] && ok "tm 生效视图立刻显示 org/embed-v2 (org)" || fail "生效视图=${EV2}"
dump_replica "改后-v2"

# ── 段 4：改回旧模型 org/embed-v1 → 副本跟着回（真源 version=3）──
echo "== 段 4：改回旧模型 org/embed-v1 =="
call PUT "${TAKO_BASE}/api/tenants/${A_TEN}/runtime-config" "${A_TOK}" \
  '{"modelRef":"deepseek/deepseek-chat","mcpServers":{},"secrets":{},"sandbox":{"network":false},"embedding":{"ref":"org/embed-v1","baseUrl":"http://127.0.0.1:'"${FAKE_PORT}"'/v1","protocol":"openai","apiKey":"'"${FAKE_KEY}"'"}}'
[ "${HTTP_CODE}" = "200" ] && ok "PUT runtime-config 改回 org/embed-v1 返回 200" || fail "PUT revert HTTP ${HTTP_CODE}: $(head -c 200 "${WS}/last.body")"
if wait_sql "SELECT ref || '|' || deleted FROM tm.tm_org_slots WHERE org_id='${A_TEN}' AND slot='embedding'" "org/embed-v1|false" 10; then
  VER3="$(psqlq "SELECT version FROM tm.tm_org_slots WHERE org_id='${A_TEN}' AND slot='embedding'")"
  TVER3="$(psqlq "SELECT version FROM org_model_slot_settings WHERE tenant_id='${A_TEN}' AND slot='embedding'")"
  ok "副本立刻跟着改回 org/embed-v1（真源 version=${TVER3}, 副本 version=${VER3}, deleted=false）"
else
  fail "10s 内副本未改回 v1"
fi
EV3="$(overview_embed)"
[ "${EV3}" = "org/embed-v1 (org)" ] && ok "tm 生效视图立刻回到 org/embed-v1 (org)" || fail "生效视图=${EV3}"
dump_replica "改回-v1"

# ── 段 5：批量与对账重放不产生重复行 ──
echo "== 段 5：批量与对账不产生重复行 =="
SVC="$(svc_token)"
RECON_PAYLOAD='{"orgs":[{"orgId":"'"${A_TEN}"'","name":"orgslot","version":1}],"users":[{"orgId":"'"${A_TEN}"'","userId":"'"${A_UID}"'","role":"owner","tokenVersion":0,"version":1,"deleted":false}],"orgSlots":[{"orgId":"'"${A_TEN}"'","slot":"embedding","ref":"org/embed-v1","baseUrl":"http://127.0.0.1:'"${FAKE_PORT}"'/v1","protocol":"openai","apiKey":"'"${FAKE_KEY}"'","version":'"${VER3}"',"deleted":false}]}'
call POST "${TM_BASE}/platform/batch" "${SVC}" "${RECON_PAYLOAD}"
[ "${HTTP_CODE}" = "200" ] && ok "POST /platform/batch 200" || fail "batch HTTP ${HTTP_CODE}"
call POST "${TM_BASE}/platform/reconcile" "${SVC}" "${RECON_PAYLOAD}"
[ "${HTTP_CODE}" = "200" ] && ok "POST /platform/reconcile 200" || fail "reconcile HTTP ${HTTP_CODE}"
ROW_CNT="$(psqlq "SELECT count(*) FROM tm.tm_org_slots WHERE org_id='${A_TEN}' AND slot='embedding'")"
[ "${ROW_CNT}" = "1" ] && ok "批量与对账后副本组织格行数仍为 1（无重复行）" || fail "重复行：count=${ROW_CNT}"

# ── 段 6：清空（embedding: null）→ 真源删行，副本立刻软删 ──
echo "== 段 6：清空组织格（null）→ 副本立刻软删 =="
call PUT "${TAKO_BASE}/api/tenants/${A_TEN}/runtime-config" "${A_TOK}" \
  '{"modelRef":"deepseek/deepseek-chat","mcpServers":{},"secrets":{},"sandbox":{"network":false},"embedding":null}'
[ "${HTTP_CODE}" = "200" ] && ok "PUT runtime-config 清空 embedding 返回 200" || fail "PUT null HTTP ${HTTP_CODE}"
if wait_sql "SELECT deleted FROM tm.tm_org_slots WHERE org_id='${A_TEN}' AND slot='embedding'" "t" 10; then
  ok "清空后副本立刻软删（deleted=t）"
else
  fail "清空后副本未软删"
fi
TRUTH_CNT="$(psqlq "SELECT count(*) FROM org_model_slot_settings WHERE tenant_id='${A_TEN}' AND slot='embedding'")"
EV4="$(overview_embed)"
[ "${TRUTH_CNT}" = "0" ] && [ -z "${EV4}" ] && ok "真源表行已删、tm 生效视图回空" || fail "清空后真源=${TRUTH_CNT} ev=${EV4}"
dump_replica "清空后"

echo ""
echo "== 结果：PASS=${PASS} FAIL=${FAIL} =="
if [ "${FAIL}" -gt 0 ]; then
  echo "失败清单：${FAIL_NOTES}"
  exit 1
fi
exit 0
