#!/usr/bin/env bash
# memory_vector_milvus_live.sh —— 记忆向量臂（Milvus）与换 embedding 模型活体
# （doc/109 §9.1–§9.2；施工包 §11.2 T2 Milvus 档 + T4 装配②③④换模型）。
#
# 参数化支持三种含 Milvus 的装配（TM_CARRIER）：
#   pg-milvus（装配②）/ es-milvus（装配③）/ milvus（装配④）
#
# 场景（与 memory_vector_live.sh 同形状，直打 tm + 真实 Zilliz / ES / Redpanda）：
#   1. 没配 embedding 时：语义查询「周末什么时候部署」0 命中（甲、乙皆 0），词面查 TAKO-1234 命中；
#   2. 甲配 fake/alpha → 补算跑完 → 语义查询命中「周六凌晨发布新版」，乙仍 0 命中；
#   3. 甲换到 fake/delta（慢假模型）→ 补算期间词面（TAKO-1234）仍可用 → 补算跑完新查询命中；
#   4. 甲换回 fake/alpha → 立刻命中（旧空间仍在 Zilliz 上）；
#   5. 混合检索「TAKO-1234 周末什么时候部署」→ 词面＋向量两条同时命中；
#   6. 收尾清理：删两个 memory_vec_* collection +（装配④）词面 collection +（装配③）ES 索引 + PG 库，
#      并确认 Zilliz 仅剩既有生产 collection（绝不动 tako_dialogue_*）。
#
# 参数（全部走环境变量，不写死路径与端口）：
#   TM_CARRIER      pg-milvus（默认）/ es-milvus / milvus
#   TM_BASE         tm 地址（默认 http://127.0.0.1:8968）
#   TAKO_PG_DSN     隔离库 DSN（默认 host=127.0.0.1 port=5433 dbname=tako_live_vec_milvus sslmode=disable）
#   TAKO_PSQL       psql 路径
#   TAKO_ENV        .env 路径（读 Milvus / ES / Redpanda，值不打印）
#   TAKO_WS_ROOT    工作目录（默认 <仓库根>/tmp/tm-vec-milvus-live）
#   TM_FAKE1_PORT / TM_FAKE2_PORT  两台假模型端口（默认 8969 / 8970）
set -euo pipefail
export LC_ALL=C

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
TM_CARRIER="${TM_CARRIER:-pg-milvus}"
case "${TM_CARRIER}" in
  pg-milvus|es-milvus|milvus) ;;
  *) echo "环境不对：TM_CARRIER=${TM_CARRIER}（本脚本仅测 pg-milvus / es-milvus / milvus）" >&2; exit 2 ;;
esac

TS="$(date +%s)"
TM_BASE="${TM_BASE:-http://127.0.0.1:8968}"
TM_PORT="${TM_BASE##*:}"; TM_PORT="${TM_PORT%%/*}"
FAKE1_PORT="${TM_FAKE1_PORT:-8969}"
FAKE2_PORT="${TM_FAKE2_PORT:-8970}"
TAKO_PG_DSN="${TAKO_PG_DSN:-host=127.0.0.1 port=5433 dbname=tako_live_vec_milvus sslmode=disable}"
TAKO_PSQL="${TAKO_PSQL:-psql}"
TAKO_ENV="${TAKO_ENV:-$ROOT/yk-tako-eino/.env}"
TAKO_WS_ROOT="${TAKO_WS_ROOT:-$ROOT/tmp/tm-vec-milvus-live}"
WS="${TAKO_WS_ROOT}"

PGHOST="$(echo "${TAKO_PG_DSN}" | tr ' ' '\n' | sed -n 's/^host=//p' | head -1)"; PGHOST="${PGHOST:-127.0.0.1}"
PGPORT="$(echo "${TAKO_PG_DSN}" | tr ' ' '\n' | sed -n 's/^port=//p' | head -1)"; PGPORT="${PGPORT:-5433}"
PGDB="$(echo "${TAKO_PG_DSN}" | tr ' ' '\n' | sed -n 's/^dbname=//p' | head -1)"; PGDB="${PGDB:-tako_live_vec_milvus}"

JWT_SECRET='tm-vec-milvus-live-jwt-secret-32b!!'
TM_DATA_KEY='tm-vec-milvus-live-data-key-32b!!'
FAKE_KEY="fake-milvus-vec-${TS}-${RANDOM}"
TM_GROUP_SUFFIX="-tm-veclive-${TS}-${RANDOM}"
TM_ES_INDEX_LIVE="${TM_ES_INDEX:-memory_lexical_live_${TS}_${RANDOM}}"
TM_MILVUS_LEX_LIVE="${TM_MILVUS_LEXICAL_COLLECTION:-memory_lexical_live_${TS}_${RANDOM}}"

PASS=0; FAIL=0; FAIL_NOTES=""
ok()   { PASS=$((PASS+1)); echo "  ✓ $*"; }
fail() { FAIL=$((FAIL+1)); FAIL_NOTES="${FAIL_NOTES}
$*"; echo "  ✗ $*"; }
die()  { echo "环境不对：$*" >&2; exit 2; }
psqlq() { "${TAKO_PSQL}" "${TAKO_PG_DSN}" -tAc "$1"; }

FAKE1_PID=""; FAKE2_PID=""; TM_PID=""; DB_CREATED=0
cleanup() {
  [ -n "${TM_PID}" ]    && kill "${TM_PID}"    2>/dev/null || true
  [ -n "${FAKE1_PID}" ] && kill "${FAKE1_PID}" 2>/dev/null || true
  [ -n "${FAKE2_PID}" ] && kill "${FAKE2_PID}" 2>/dev/null || true
  wait 2>/dev/null || true
  echo "== 收尾清理确认（carrier=${TM_CARRIER}）=="
  if [ -x "${WS}/milvus-eval" ]; then
    local vec_colls="" c=""
    if [ "${DB_CREATED}" = 1 ]; then
      vec_colls="$(psqlq "SELECT table_name FROM tm.memory_embedding_spaces" 2>/dev/null || true)"
    fi
    for c in $vec_colls; do
      case "$c" in
        memory_vec_*)
          TAKO_MILVUS_URI="${MILVUS_URI_LIVE}" TAKO_MILVUS_TOKEN="${MILVUS_TOKEN_LIVE}" \
          TAKO_MILVUS_DB="${MILVUS_DB_LIVE}" TAKO_MILVUS_USE_TLS="${MILVUS_TLS_LIVE}" \
            "${WS}/milvus-eval" drop -collection "$c" >/dev/null 2>&1 \
            && echo "  · 已删 Milvus 向量 collection：${c}" || echo "  ! 删 ${c} 失败"
          ;;
      esac
    done
    if [ "${TM_CARRIER}" = "milvus" ]; then
      case "${TM_MILVUS_LEX_LIVE}" in
        memory_lexical_live_*)
          TAKO_MILVUS_URI="${MILVUS_URI_LIVE}" TAKO_MILVUS_TOKEN="${MILVUS_TOKEN_LIVE}" \
          TAKO_MILVUS_DB="${MILVUS_DB_LIVE}" TAKO_MILVUS_USE_TLS="${MILVUS_TLS_LIVE}" \
            "${WS}/milvus-eval" drop -collection "${TM_MILVUS_LEX_LIVE}" >/dev/null 2>&1 \
            && echo "  · 已删 Milvus 词面 collection：${TM_MILVUS_LEX_LIVE}" || echo "  ! 删 ${TM_MILVUS_LEX_LIVE} 失败"
          ;;
      esac
    fi
    local left_colls
    left_colls="$(curl -sS -X POST "${MILVUS_URI_LIVE}/v2/vectordb/collections/list" \
      -H "Authorization: Bearer ${MILVUS_TOKEN_LIVE}" -H "Content-Type: application/json" -d '{}' 2>/dev/null || true)"
    echo "  · 清理后 Zilliz collections：${left_colls}"
  fi
  if [ "${TM_CARRIER}" = "es-milvus" ] && [ -n "${ES_URL_LIVE:-}" ]; then
    case "${TM_ES_INDEX_LIVE}" in
      memory_lexical_live_*)
        curl -sS -o /dev/null -X DELETE -u "${ES_USER_LIVE}:${ES_PASS_LIVE}" "${ES_URL_LIVE%/}/${TM_ES_INDEX_LIVE}" 2>/dev/null || true
        local es_code
        es_code="$(curl -sS -o /dev/null -w '%{http_code}' -u "${ES_USER_LIVE}:${ES_PASS_LIVE}" "${ES_URL_LIVE%/}/${TM_ES_INDEX_LIVE}" 2>/dev/null || true)"
        echo "  · 已删 ES 索引 ${TM_ES_INDEX_LIVE}（复查 HTTP ${es_code}）"
        ;;
    esac
  fi
  if [ "${DB_CREATED}" = 1 ]; then
    "${DROPDB}" -h "${PGHOST}" -p "${PGPORT}" --if-exists "${PGDB}" 2>/dev/null || true
    echo "  · 已删隔离库 ${PGDB}"
  fi
}
trap cleanup EXIT

echo "===== Milvus 向量臂与换模型活体（TM_CARRIER=${TM_CARRIER}）====="

command -v lsof >/dev/null || die "缺少 lsof"
command -v python3 >/dev/null || die "缺少 python3"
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

for p in "${TM_PORT}" "${FAKE1_PORT}" "${FAKE2_PORT}"; do
  if lsof -nP -iTCP:"${p}" -sTCP:LISTEN >/dev/null 2>&1; then
    die "端口 ${p} 被占用（用 TM_BASE / TM_FAKE1_PORT / TM_FAKE2_PORT 换口）"
  fi
done
ok "端口空闲：tm ${TM_PORT} / 假模型 ${FAKE1_PORT}+${FAKE2_PORT}"

PG_DSN_ISOLATED="${TAKO_PG_DSN}"
set -a
. "${TAKO_ENV}"
set +a
TAKO_PG_DSN="${PG_DSN_ISOLATED}"

BROKERS="${TAKO_REDPANDA_BROKERS:-}"
MILVUS_URI_LIVE="${TM_MILVUS_URI:-${TAKO_MILVUS_URI:-}}"
MILVUS_TOKEN_LIVE="${TM_MILVUS_TOKEN:-${TAKO_MILVUS_TOKEN:-}}"
MILVUS_DB_LIVE="${TM_MILVUS_DB:-${TAKO_MILVUS_DB:-}}"
MILVUS_TLS_LIVE="${TM_MILVUS_USE_TLS:-${TAKO_MILVUS_USE_TLS:-}}"
ES_URL_LIVE="${TM_ES_URL:-${TAKO_ES_URL:-}}"
ES_USER_LIVE="${TM_ES_USERNAME:-${TAKO_ES_USERNAME:-}}"
ES_PASS_LIVE="${TM_ES_PASSWORD:-${TAKO_ES_PASSWORD:-}}"

[ -n "${BROKERS}" ] || die "缺少 TAKO_REDPANDA_BROKERS"
[ -n "${MILVUS_URI_LIVE}" ] && [ -n "${MILVUS_TOKEN_LIVE}" ] && [ -n "${MILVUS_DB_LIVE}" ] && [ -n "${MILVUS_TLS_LIVE}" ] \
  || die "缺少 Milvus 连接参数"
if [ "${TM_CARRIER}" = "es-milvus" ]; then
  [ -n "${ES_URL_LIVE}" ] && [ -n "${ES_USER_LIVE}" ] && [ -n "${ES_PASS_LIVE}" ] || die "缺少 ES 连接参数"
fi

rm -rf "${WS}"
mkdir -p "${WS}"

"${DROPDB}" -h "${PGHOST}" -p "${PGPORT}" --if-exists "${PGDB}" 2>/dev/null || true
"${CREATEDB}" -h "${PGHOST}" -p "${PGPORT}" "${PGDB}" || die "createdb 失败"
DB_CREATED=1
if [ "${TM_CARRIER}" = "pg-milvus" ]; then
  "${TAKO_PSQL}" "${TAKO_PG_DSN}" -c "CREATE EXTENSION IF NOT EXISTS pg_search CASCADE" >/dev/null || die "装 pg_search 失败"
fi
ok "隔离库就绪（${PGDB}）"

( cd "${ROOT}/yk-tako-eino/third_party/yk-tako-mem" && go build -o "${WS}/tmbin" ./cmd/tm ) || die "编译 tm 失败"
( cd "${ROOT}/yk-tako-eino" && go build -o "${WS}/milvus-eval" ./cmd/tako-dialogue-eval ) || die "编译 milvus-eval 失败"
ok "tm 与 milvus-eval 编译完成"

# 起两台假模型（复用 flow_v2_fake_model.py：周六/周末同方向，TAKO-1234 正交方向）。
TAKO_FLOW_FAKE_KEY="${FAKE_KEY}" python3 "${ROOT}/scripts/acceptance/flow_v2_fake_model.py" \
  --host 127.0.0.1 --port "${FAKE1_PORT}" >"${WS}/fake1.log" 2>&1 &
FAKE1_PID=$!
TAKO_FLOW_FAKE_KEY="${FAKE_KEY}" TAKO_FLOW_FAKE_EMBED_DELAY=4 python3 "${ROOT}/scripts/acceptance/flow_v2_fake_model.py" \
  --host 127.0.0.1 --port "${FAKE2_PORT}" >"${WS}/fake2.log" 2>&1 &
FAKE2_PID=$!

# 起 tm。
TM_HTTP_ADDR="127.0.0.1:${TM_PORT}" \
TM_PG_DSN="${TAKO_PG_DSN}" \
TM_SCHEMA="tm" \
TM_DATA_KEY="${TM_DATA_KEY}" \
TM_TRUSTED_ISSUER="tako" \
TM_TRUSTED_SECRET="${JWT_SECRET}" \
TM_SERVICE_SECRET="${JWT_SECRET}" \
TM_CARRIER="${TM_CARRIER}" \
TM_REDPANDA_BROKERS="${BROKERS}" \
TM_REDPANDA_GROUP_SUFFIX="${TM_GROUP_SUFFIX}" \
TM_MILVUS_URI="${MILVUS_URI_LIVE}" \
TM_MILVUS_TOKEN="${MILVUS_TOKEN_LIVE}" \
TM_MILVUS_DB="${MILVUS_DB_LIVE}" \
TM_MILVUS_USE_TLS="${MILVUS_TLS_LIVE}" \
TM_MILVUS_LEXICAL_COLLECTION="${TM_MILVUS_LEX_LIVE}" \
TM_ES_URL="${ES_URL_LIVE}" \
TM_ES_USERNAME="${ES_USER_LIVE}" \
TM_ES_PASSWORD="${ES_PASS_LIVE}" \
TM_ES_INDEX="${TM_ES_INDEX_LIVE}" \
  "${WS}/tmbin" >"${WS}/tm.log" 2>&1 &
TM_PID=$!

for i in $(seq 1 30); do
  if ! kill -0 "${TM_PID}" 2>/dev/null; then
    tail -30 "${WS}/tm.log"; die "tm 进程没起来"
  fi
  if curl -sf "${TM_BASE}/healthz" 2>/dev/null | grep -q '"status":"ok"'; then break; fi
  sleep 1
done
curl -sf "${TM_BASE}/healthz" 2>/dev/null | grep -q '"status":"ok"' || die "tm 30s 未就绪"
ok "tm 已就绪（${TM_BASE}，carrier=${TM_CARRIER}）"

# JWT 生成助手（HS256，匹配 tm/auth.go）。
make_jwt() { # make_jwt <typ> <sub/user> [org] [role]
  python3 - "${JWT_SECRET}" "$1" "$2" "${3:-}" "${4:-}" <<'PYEOF'
import base64, hashlib, hmac, json, sys, time
secret, typ, sub, org, role = sys.argv[1:6]
def b64(b): return base64.urlsafe_b64encode(b).rstrip(b"=")
now = int(time.time())
if typ == "service":
    claims = {"sub": sub, "typ": "service", "iss": "tako", "iat": now, "exp": now + 600}
else:
    claims = {"sub": sub, "uid": sub, "tid": org, "role": role, "ver": 1, "iss": "tako", "iat": now, "exp": now + 600}
seg = b64(json.dumps({"alg":"HS256","typ":"JWT"},separators=(",",":")).encode()) + b"." + \
      b64(json.dumps(claims,separators=(",",":")).encode())
print((seg + b"." + b64(hmac.new(secret.encode(), seg, hashlib.sha256).digest())).decode())
PYEOF
}

ORG="org_vec_${TS}"
U_ALPHA="u_alpha_${TS}"
U_NOVEC="u_novec_${TS}"
SVC_TOK="$(make_jwt service tako-platform)"
ALPHA_TOK="$(make_jwt user "${U_ALPHA}" "${ORG}" owner)"
NOVEC_TOK="$(make_jwt user "${U_NOVEC}" "${ORG}" member)"

call() { # call <method> <url> <token> [json]
  local m="$1" u="$2" tok="$3" body="${4:-}"
  if [ -n "${body}" ]; then
    HTTP_CODE="$(curl -s -o "${WS}/last.body" -w '%{http_code}' -X "${m}" "${u}" \
      -H "Authorization: Bearer ${tok}" -H 'Content-Type: application/json' -d "${body}")"
  else
    HTTP_CODE="$(curl -s -o "${WS}/last.body" -w '%{http_code}' -X "${m}" "${u}" \
      -H "Authorization: Bearer ${tok}" -H 'Content-Type: application/json')"
  fi
}

wait_sql() { # wait_sql <sql> <expect> <timeout_s>
  local i=0 got=""
  while [ "${i}" -lt "$3" ]; do
    got="$(psqlq "$1" 2>/dev/null || true)"
    if [ "${got}" = "$2" ]; then return 0; fi
    sleep 1; i=$((i+1))
  done
  return 1
}

search_count() { # search_count <tok> <uid> <query> -> prints count, stores body in $WS/last.body
  call POST "${TM_BASE}/search" "$1" '{"query":"'"$3"'","filters":{"user_id":"'"$2"'"}}'
  if [ "${HTTP_CODE}" != "200" ]; then echo "HTTP_${HTTP_CODE}"; return; fi
  python3 -c 'import json,sys; print(len(json.load(open(sys.argv[1])).get("results") or []))' "${WS}/last.body"
}

# 初始化组织与两位用户。
call POST "${TM_BASE}/platform/organizations" "${SVC_TOK}" '{"orgId":"'"${ORG}"'","name":"vec-live","version":1}'
[ "${HTTP_CODE}" = "200" ] && ok "推组织 ${ORG}" || fail "推组织 HTTP ${HTTP_CODE}"
call POST "${TM_BASE}/platform/users" "${SVC_TOK}" '{"orgId":"'"${ORG}"'","userId":"'"${U_ALPHA}"'","role":"owner","tokenVersion":1,"version":1,"deleted":false}'
[ "${HTTP_CODE}" = "200" ] && ok "推用户 alpha" || fail "推 alpha HTTP ${HTTP_CODE}"
call POST "${TM_BASE}/platform/users" "${SVC_TOK}" '{"orgId":"'"${ORG}"'","userId":"'"${U_NOVEC}"'","role":"member","tokenVersion":1,"version":1,"deleted":false}'
[ "${HTTP_CODE}" = "200" ] && ok "推用户 novec" || fail "推 novec HTTP ${HTTP_CODE}"

# 写三条记忆（与 memory_vector_live.sh 同文本）。
call POST "${TM_BASE}/memories" "${ALPHA_TOK}" \
  '{"messages":[{"role":"user","content":"周六凌晨发布新版"},{"role":"user","content":"灰度单号 TAKO-1234 走的是灰度通道"}],"user_id":"'"${U_ALPHA}"'","infer":false}'
[ "${HTTP_CODE}" = "200" ] && ok "甲写两条记忆（周六 + TAKO-1234）" || fail "甲写记忆 HTTP ${HTTP_CODE}"
call POST "${TM_BASE}/memories" "${NOVEC_TOK}" \
  '{"messages":[{"role":"user","content":"周六凌晨发布新版"}],"user_id":"'"${U_NOVEC}"'","infer":false}'
[ "${HTTP_CODE}" = "200" ] && ok "乙写一条记忆（周六）" || fail "乙写记忆 HTTP ${HTTP_CODE}"

if [ "${TM_CARRIER}" = "es-milvus" ] || [ "${TM_CARRIER}" = "milvus" ]; then
  if wait_sql "SELECT count(*) FROM tm.memory_jobs WHERE kind='lexical_upsert' AND tenant_id='${ORG}' AND status='done'" 3 70; then
    ok "M6 词面同步 3 条记忆全部完成"
  else
    fail "M6 词面同步 70s 未完成（done=$(psqlq "SELECT count(*) FROM tm.memory_jobs WHERE kind='lexical_upsert' AND tenant_id='${ORG}' AND status='done'")）"
  fi
fi

# ① 没配 embedding：语义查询 0 命中，词面查 TAKO-1234 命中。
echo "== ① 没配 embedding =="
N="$(search_count "${ALPHA_TOK}" "${U_ALPHA}" "周末什么时候部署")"
[ "${N}" = "0" ] && ok "甲没配 embedding 语义查询 0 命中" || fail "甲没配 embedding 期望 0 实际 ${N}"
N="$(search_count "${NOVEC_TOK}" "${U_NOVEC}" "周末什么时候部署")"
[ "${N}" = "0" ] && ok "乙没配 embedding 语义查询 0 命中" || fail "乙没配 embedding 期望 0 实际 ${N}"
N="$(search_count "${ALPHA_TOK}" "${U_ALPHA}" "TAKO-1234")"
[ "${N}" = "1" ] && ok "甲词面查 TAKO-1234 命中 1 条" || fail "词面查 TAKO-1234 期望 1 实际 ${N} body=$(head -c 200 "${WS}/last.body")"

# ② 甲配 fake/alpha @ FAKE1 → 触发补算 → 语义命中，乙仍 0。
echo "== ② 甲配 fake/alpha（Milvus 空间 1）=="
call PUT "${TM_BASE}/platform/users/${ORG}/${U_ALPHA}/slots/embedding" "${SVC_TOK}" \
  '{"ref":"fake/alpha","baseUrl":"http://127.0.0.1:'"${FAKE1_PORT}"'/v1","protocol":"openai","apiKey":"'"${FAKE_KEY}"'","version":1,"deleted":false}'
[ "${HTTP_CODE}" = "200" ] && ok "推送甲 embedding=fake/alpha" || fail "推 alpha embedding HTTP ${HTTP_CODE}"

# 首次搜索触发 ensureSpace + noteVectorGap 登记 reembed。
_="$(search_count "${ALPHA_TOK}" "${U_ALPHA}" "周末什么时候部署")"
SPACE_ALPHA="$(psqlq "SELECT space_id FROM tm.memory_embedding_spaces WHERE ref='fake/alpha' LIMIT 1")"
KIND_ALPHA="$(psqlq "SELECT index_kind FROM tm.memory_embedding_spaces WHERE ref='fake/alpha' LIMIT 1")"
if [ -n "${SPACE_ALPHA}" ] && [ "${KIND_ALPHA}" = "milvus_auto_cosine" ]; then
  ok "空间 1 已登记到 Milvus（space=${SPACE_ALPHA} kind=${KIND_ALPHA}）"
else
  fail "空间 1 登记异常（space=${SPACE_ALPHA} kind=${KIND_ALPHA}）"
fi

if wait_sql "SELECT count(*) FROM tm.memory_jobs WHERE kind='reembed' AND target_id='${SPACE_ALPHA}' AND status='done'" 1 80 && \
   wait_sql "SELECT count(*) FROM tm.memory_jobs WHERE kind='embed' AND dedup_key LIKE 'embed:%:${SPACE_ALPHA}' AND status='done'" 2 100; then
  ok "空间 1 补算完成（reembed=1 done，embed=2 done）"
else
  fail "空间 1 补算未完成：$(psqlq "SELECT kind || ':' || status || ':' || count(*) FROM tm.memory_jobs WHERE tenant_id='${ORG}' GROUP BY kind,status")"
fi

N="$(search_count "${ALPHA_TOK}" "${U_ALPHA}" "周末什么时候部署")"
if [ "${N}" = "1" ] && grep -q "周六凌晨发布新版" "${WS}/last.body"; then
  ok "空间 1 补算后语义命中「周六凌晨发布新版」"
else
  fail "空间 1 语义查询失败：n=${N} body=$(head -c 300 "${WS}/last.body")"
fi
N="$(search_count "${NOVEC_TOK}" "${U_NOVEC}" "周末什么时候部署")"
[ "${N}" = "0" ] && ok "乙未配 embedding 仍 0 命中" || fail "乙不应命中：n=${N}"

# ③ 甲换到 fake/delta @ FAKE2（延迟 4s）→ 补算期间词面可用 → 补算跑完新查询命中。
echo "== ③ 换 embedding 模型到 fake/delta（Milvus 空间 2）=="
call PUT "${TM_BASE}/platform/users/${ORG}/${U_ALPHA}/slots/embedding" "${SVC_TOK}" \
  '{"ref":"fake/delta","baseUrl":"http://127.0.0.1:'"${FAKE2_PORT}"'/v1","protocol":"openai","apiKey":"'"${FAKE_KEY}"'","version":2,"deleted":false}'
[ "${HTTP_CODE}" = "200" ] && ok "推送甲新 embedding=fake/delta（version=2）" || fail "推 delta embedding HTTP ${HTTP_CODE}"

# 立刻用词面查 TAKO-1234：同时触发 space_delta 建空间 + reembed 登记，且词面立即可用！
N="$(search_count "${ALPHA_TOK}" "${U_ALPHA}" "TAKO-1234")"
SPACE_DELTA="$(psqlq "SELECT space_id FROM tm.memory_embedding_spaces WHERE ref='fake/delta' LIMIT 1")"
REEMBED_PENDING="$(psqlq "SELECT count(*) FROM tm.memory_jobs WHERE kind='reembed' AND target_id='${SPACE_DELTA}' AND status IN ('pending','running')")"
if [ "${N}" = "1" ] && grep -q "TAKO-1234" "${WS}/last.body"; then
  ok "换模型补算期间词面照常可用（TAKO-1234 命中，space_delta=${SPACE_DELTA} reembed_inflight=${REEMBED_PENDING}）"
else
  fail "补算期间词面失败：n=${N} body=$(head -c 300 "${WS}/last.body")"
fi
[ -n "${SPACE_DELTA}" ] && [ "${SPACE_DELTA}" != "${SPACE_ALPHA}" ] \
  && ok "新空间已独立建在 Milvus（space=${SPACE_DELTA}）" \
  || fail "新空间未建（space_delta=${SPACE_DELTA}）"

if wait_sql "SELECT count(*) FROM tm.memory_jobs WHERE kind='reembed' AND target_id='${SPACE_DELTA}' AND status='done'" 1 90 && \
   wait_sql "SELECT count(*) FROM tm.memory_jobs WHERE kind='embed' AND dedup_key LIKE 'embed:%:${SPACE_DELTA}' AND status='done'" 2 120; then
  ok "空间 2 补算完成（reembed=1 done，embed=2 done）"
else
  fail "空间 2 补算未完成：$(psqlq "SELECT kind || ':' || status || ':' || count(*) FROM tm.memory_jobs WHERE tenant_id='${ORG}' GROUP BY kind,status")"
fi

N="$(search_count "${ALPHA_TOK}" "${U_ALPHA}" "周末什么时候部署")"
if [ "${N}" = "1" ] && grep -q "周六凌晨发布新版" "${WS}/last.body"; then
  ok "空间 2 补算后新查询命中「周六凌晨发布新版」"
else
  fail "空间 2 语义查询失败：n=${N} body=$(head -c 300 "${WS}/last.body")"
fi

# ④ 换回空间 1（fake/alpha）→ 旧空间仍可用，立刻命中。
echo "== ④ 换回 fake/alpha（旧空间仍可用）=="
call PUT "${TM_BASE}/platform/users/${ORG}/${U_ALPHA}/slots/embedding" "${SVC_TOK}" \
  '{"ref":"fake/alpha","baseUrl":"http://127.0.0.1:'"${FAKE1_PORT}"'/v1","protocol":"openai","apiKey":"'"${FAKE_KEY}"'","version":3,"deleted":false}'
[ "${HTTP_CODE}" = "200" ] && ok "切回 fake/alpha（version=3）" || fail "切回 alpha HTTP ${HTTP_CODE}"

N="$(search_count "${ALPHA_TOK}" "${U_ALPHA}" "周末什么时候部署")"
if [ "${N}" = "1" ] && grep -q "周六凌晨发布新版" "${WS}/last.body"; then
  ok "切回旧空间立刻命中（无需重新补算）"
else
  fail "切回旧空间失败：n=${N} body=$(head -c 300 "${WS}/last.body")"
fi

# ⑤ 混合检索：词面（TAKO-1234）＋向量（周末→周六）同进召回。
echo "== ⑤ 混合检索（词面 + Milvus 向量 RRF）=="
N="$(search_count "${ALPHA_TOK}" "${U_ALPHA}" "TAKO-1234 周末什么时候部署")"
if [ "${N}" = "2" ] && grep -q "TAKO-1234" "${WS}/last.body" && grep -q "周六凌晨发布新版" "${WS}/last.body"; then
  ok "混合检索两条同时命中（TAKO-1234 + 周六凌晨发布新版）"
else
  fail "混合检索失败：n=${N} body=$(head -c 300 "${WS}/last.body")"
fi

echo ""
echo "== 结果（carrier=${TM_CARRIER}）：PASS=${PASS} FAIL=${FAIL} =="
if [ "${FAIL}" -gt 0 ]; then
  echo "失败清单：${FAIL_NOTES}"
  exit 1
fi
exit 0
