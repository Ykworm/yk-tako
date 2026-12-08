#!/usr/bin/env bash
# tm_pack3_lexical_crash_live.sh —— lexical_upsert 消费中途 kill -9 崩溃恢复活体
# （doc/109 §9.1；施工包 §11.2 / §14.5 / T6）。
#
# 验证完整崩溃恢复链路（零数据库手工改状态，真等 2 分钟租约自然过期＋对账补投）：
#   1. 起 tm（TM_CARRIER=es-milvus，TM_ES_URL 指本地透明代理 → 转发到真 ES）；
#   2. 写一条记忆，代理拦截首次 /_bulk 写入并阻塞，确认 PG 中 lexical_upsert 任务
#      正处于 status='running', claim_epoch=1, attempts=1；
#   3. 当场 kill -9 tm 进程（任务停留在 running、ES 里尚无该文档）；
#   4. 放开代理并重启 tm → 等 2 分钟租约自然过期 + 对账器补投 → 新进程接管
#      （claim_epoch=2, attempts=2, status='done'）；
#   5. 核对真 ES 索引内容与 PG memory_items 真源一致（文档出现、全文命中）；
#   6. 收尾删除临时 ES 索引与隔离 PG 库，并复查清理结果。
#
# 参数（全部走环境变量）：
#   TM_BASE / TM_ES_PROXY_PORT / TAKO_PG_DSN / TAKO_PSQL / TAKO_ENV / TAKO_WS_ROOT
set -euo pipefail
export LC_ALL=C

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
TS="$(date +%s)"
TM_BASE="${TM_BASE:-http://127.0.0.1:8975}"
PROXY_PORT="${TM_ES_PROXY_PORT:-8976}"
TAKO_PG_DSN="${TAKO_PG_DSN:-host=127.0.0.1 port=5433 dbname=tako_live_tm3_crash sslmode=disable}"
TAKO_PSQL="${TAKO_PSQL:-psql}"
TAKO_ENV="${TAKO_ENV:-$ROOT/yk-tako-eino/.env}"
TAKO_WS_ROOT="${TAKO_WS_ROOT:-$ROOT/tmp/tm-crash-live}"
WS="${TAKO_WS_ROOT}"

TM_PORT="${TM_BASE##*:}"; TM_PORT="${TM_PORT%%/*}"
PGHOST="$(echo "${TAKO_PG_DSN}" | tr ' ' '\n' | sed -n 's/^host=//p' | head -1)"; PGHOST="${PGHOST:-127.0.0.1}"
PGPORT="$(echo "${TAKO_PG_DSN}" | tr ' ' '\n' | sed -n 's/^port=//p' | head -1)"; PGPORT="${PGPORT:-5433}"
PGDB="$(echo "${TAKO_PG_DSN}" | tr ' ' '\n' | sed -n 's/^dbname=//p' | head -1)"; PGDB="${PGDB:-tako_live_tm3_crash}"

JWT_SECRET='tm-crash-live-jwt-secret-32byte!'
TM_DATA_KEY='tm-crash-live-data-key-32bytes!!'
TM_GROUP_SUFFIX="-tm-crash-${TS}-${RANDOM}"
TM_ES_INDEX_LIVE="memory_lexical_live_crash_${TS}_${RANDOM}"

PASS=0; FAIL=0; FAIL_NOTES=""
ok()   { PASS=$((PASS+1)); echo "  ✓ $*"; }
fail() { FAIL=$((FAIL+1)); FAIL_NOTES="${FAIL_NOTES}
$*"; echo "  ✗ $*"; }
die()  { echo "环境不对：$*" >&2; exit 2; }
psqlq() { "${TAKO_PSQL}" "${TAKO_PG_DSN}" -tAc "$1"; }

PROXY_PID=""; TM_PID=""; DB_CREATED=0
cleanup() {
  [ -n "${TM_PID}" ]    && kill "${TM_PID}"    2>/dev/null || true
  [ -n "${PROXY_PID}" ] && kill "${PROXY_PID}" 2>/dev/null || true
  wait 2>/dev/null || true
  echo "== 收尾清理确认 =="
  if [ -n "${ES_URL_LIVE:-}" ]; then
    curl -sS -o /dev/null -X DELETE -u "${ES_USER_LIVE}:${ES_PASS_LIVE}" "${ES_URL_LIVE%/}/${TM_ES_INDEX_LIVE}" 2>/dev/null || true
    local es_code
    es_code="$(curl -sS -o /dev/null -w '%{http_code}' -u "${ES_USER_LIVE}:${ES_PASS_LIVE}" "${ES_URL_LIVE%/}/${TM_ES_INDEX_LIVE}" 2>/dev/null || true)"
    echo "  · 已删 ES 索引 ${TM_ES_INDEX_LIVE}（复查 HTTP ${es_code}）"
  fi
  if [ "${DB_CREATED}" = 1 ]; then
    "${DROPDB}" -h "${PGHOST}" -p "${PGPORT}" --if-exists "${PGDB}" 2>/dev/null || true
    echo "  · 已删隔离库 ${PGDB}"
  fi
}
trap cleanup EXIT

echo "===== T6 kill -9 崩溃恢复活体（lexical_upsert 消费中途强杀）====="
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

for p in "${TM_PORT}" "${PROXY_PORT}"; do
  lsof -nP -iTCP:"${p}" -sTCP:LISTEN >/dev/null 2>&1 && die "端口 ${p} 被占用"
done
ok "端口空闲：tm ${TM_PORT} / ES 代理 ${PROXY_PORT}"

PG_DSN_ISOLATED="${TAKO_PG_DSN}"
set -a
. "${TAKO_ENV}"
set +a
TAKO_PG_DSN="${PG_DSN_ISOLATED}"
BROKERS="${TAKO_REDPANDA_BROKERS:-}"
MILVUS_URI_LIVE="${TAKO_MILVUS_URI:-}"
MILVUS_TOKEN_LIVE="${TAKO_MILVUS_TOKEN:-}"
MILVUS_DB_LIVE="${TAKO_MILVUS_DB:-}"
MILVUS_TLS_LIVE="${TAKO_MILVUS_USE_TLS:-}"
ES_URL_LIVE="${TAKO_ES_URL:-}"
ES_USER_LIVE="${TAKO_ES_USERNAME:-}"
ES_PASS_LIVE="${TAKO_ES_PASSWORD:-}"
[ -n "${BROKERS}" ] && [ -n "${ES_URL_LIVE}" ] && [ -n "${MILVUS_URI_LIVE}" ] || die "缺少 Redpanda/ES/Milvus 参数"

rm -rf "${WS}"
mkdir -p "${WS}"

"${DROPDB}" -h "${PGHOST}" -p "${PGPORT}" --if-exists "${PGDB}" 2>/dev/null || true
"${CREATEDB}" -h "${PGHOST}" -p "${PGPORT}" "${PGDB}" || die "createdb 失败"
DB_CREATED=1
ok "隔离库就绪（${PGDB}）"

( cd "${ROOT}/yk-tako-eino/third_party/yk-tako-mem" && go build -o "${WS}/tmbin" ./cmd/tm ) || die "编译 tm 失败"
ok "tm 编译完成"

# 透明 ES 代理：当 $WS/hold_bulk 存在时，拦截 POST /_bulk、写 $WS/bulk_in_flight 并挂起，
# 让脚本能 100% 确定在 lexical_upsert 正处于 running（claim_epoch=1）时发 kill -9。
touch "${WS}/hold_bulk"
cat > "${WS}/es_proxy.py" <<'PYEOF'
import os, sys, time, urllib.request, urllib.error
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

UPSTREAM = sys.argv[1].rstrip("/")
HOLD_FILE = sys.argv[2]
INFLIGHT_FILE = sys.argv[3]

class Proxy(BaseHTTPRequestHandler):
    def _handle(self):
        length = int(self.headers.get("Content-Length", 0))
        body = self.rfile.read(length) if length > 0 else None
        if self.command == "POST" and "/_bulk" in self.path and os.path.exists(HOLD_FILE):
            with open(INFLIGHT_FILE, "w") as f:
                f.write("held\n")
            while os.path.exists(HOLD_FILE):
                time.sleep(0.2)
            # 模拟强杀前的连接中断（tm 已被 kill -9）。
            return
        req = urllib.request.Request(UPSTREAM + self.path, data=body, method=self.command)
        for k, v in self.headers.items():
            if k.lower() not in ("host", "content-length", "connection", "accept-encoding"):
                req.add_header(k, v)
        try:
            with urllib.request.urlopen(req, timeout=20) as resp:
                raw = resp.read()
                self.send_response(resp.status)
                self.send_header("Content-Type", resp.headers.get("Content-Type", "application/json"))
                self.send_header("Content-Length", str(len(raw)))
                self.end_headers()
                self.wfile.write(raw)
        except urllib.error.HTTPError as e:
            raw = e.read()
            self.send_response(e.code)
            self.send_header("Content-Type", e.headers.get("Content-Type", "application/json"))
            self.send_header("Content-Length", str(len(raw)))
            self.end_headers()
            self.wfile.write(raw)
    def do_GET(self): self._handle()
    def do_HEAD(self): self._handle()
    def do_POST(self): self._handle()
    def do_PUT(self): self._handle()
    def do_DELETE(self): self._handle()
    def log_message(self, *a): pass

ThreadingHTTPServer(("127.0.0.1", int(sys.argv[4])), Proxy).serve_forever()
PYEOF
python3 "${WS}/es_proxy.py" "${ES_URL_LIVE}" "${WS}/hold_bulk" "${WS}/bulk_in_flight" "${PROXY_PORT}" >"${WS}/proxy.log" 2>&1 &
PROXY_PID=$!

start_tm() {
  local logfile="$1"
  TM_HTTP_ADDR="127.0.0.1:${TM_PORT}" \
  TM_PG_DSN="${TAKO_PG_DSN}" \
  TM_SCHEMA="tm" \
  TM_DATA_KEY="${TM_DATA_KEY}" \
  TM_TRUSTED_ISSUER="tako" \
  TM_TRUSTED_SECRET="${JWT_SECRET}" \
  TM_SERVICE_SECRET="${JWT_SECRET}" \
  TM_CARRIER="es-milvus" \
  TM_REDPANDA_BROKERS="${BROKERS}" \
  TM_REDPANDA_GROUP_SUFFIX="${TM_GROUP_SUFFIX}" \
  TM_MILVUS_URI="${MILVUS_URI_LIVE}" \
  TM_MILVUS_TOKEN="${MILVUS_TOKEN_LIVE}" \
  TM_MILVUS_DB="${MILVUS_DB_LIVE}" \
  TM_MILVUS_USE_TLS="${MILVUS_TLS_LIVE}" \
  TM_ES_URL="http://127.0.0.1:${PROXY_PORT}" \
  TM_ES_USERNAME="${ES_USER_LIVE}" \
  TM_ES_PASSWORD="${ES_PASS_LIVE}" \
  TM_ES_INDEX="${TM_ES_INDEX_LIVE}" \
    "${WS}/tmbin" >"${logfile}" 2>&1 &
  TM_PID=$!
  for i in $(seq 1 30); do
    curl -sf "${TM_BASE}/healthz" 2>/dev/null | grep -q '"status":"ok"' && return 0
    sleep 1
  done
  tail -20 "${logfile}"; die "tm 未就绪"
}

start_tm "${WS}/tm_run1.log"
ok "tm 第 1 次启动就绪（pid=${TM_PID}）"

make_jwt() {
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

ORG="org_crash_${TS}"
UID_A="u_crash_${TS}"
SVC="$(make_jwt service tako-platform)"
TOK="$(make_jwt user "${UID_A}" "${ORG}" owner)"

curl -sf -X POST "${TM_BASE}/platform/organizations" -H "Authorization: Bearer ${SVC}" -H 'Content-Type: application/json' \
  -d '{"orgId":"'"${ORG}"'","name":"crash","version":1}' >/dev/null
curl -sf -X POST "${TM_BASE}/platform/users" -H "Authorization: Bearer ${SVC}" -H 'Content-Type: application/json' \
  -d '{"orgId":"'"${ORG}"'","userId":"'"${UID_A}"'","role":"owner","tokenVersion":1,"version":1,"deleted":false}' >/dev/null

# 写一条记忆，触发 lexical_upsert。
MEM_RESP="$(curl -sf -X POST "${TM_BASE}/memories" -H "Authorization: Bearer ${TOK}" -H 'Content-Type: application/json' \
  -d '{"messages":[{"role":"user","content":"崩溃恢复靶标 CRASH-TOKEN-9091"}],"user_id":"'"${UID_A}"'","infer":false}')"
MEM_ID="$(python3 -c 'import json,sys; print(json.loads(sys.argv[1])["results"][0]["id"])' "${MEM_RESP}")"
ok "写入记忆 ${MEM_ID}（等待 worker 认领并进 ES /_bulk 写入）"

# 等代理拦截到 /_bulk（最多 60s 等首个 30s 对账周期）。
HELD=0
for i in $(seq 1 65); do
  if [ -f "${WS}/bulk_in_flight" ]; then HELD=1; break; fi
  sleep 1
done
[ "${HELD}" = 1 ] && ok "代理已拦截到 lexical_upsert 的 /_bulk 写中途" || fail "65s 内未见 /_bulk 请求"

JOB_MID="$(psqlq "SELECT id || '|' || status || '|' || attempts || '|' || claim_epoch FROM tm.memory_jobs WHERE kind='lexical_upsert' AND target_id='${MEM_ID}' LIMIT 1")"
echo "  [kill -9 前任务行] ${JOB_MID}"
case "${JOB_MID}" in
  *"|running|1|1") ok "kill -9 前状态确认：status=running, attempts=1, claim_epoch=1" ;;
  *) fail "kill -9 前任务状态异常：${JOB_MID}" ;;
esac

# 强杀 tm！
kill -9 "${TM_PID}" 2>/dev/null || true
wait "${TM_PID}" 2>/dev/null || true
TM_PID=""
rm -f "${WS}/hold_bulk"
ok "已对 tm 执行 kill -9 并解除代理拦截"

# 验证此时 ES 索引里还没有该文档（0 条）。
ES_BEFORE="$(curl -sS -u "${ES_USER_LIVE}:${ES_PASS_LIVE}" "${ES_URL_LIVE%/}/${TM_ES_INDEX_LIVE}/_count" | python3 -c 'import json,sys; print(json.load(sys.stdin).get("count",-1))')"
echo "  [kill -9 后、恢复前 ES 文档数] ${ES_BEFORE}"
[ "${ES_BEFORE}" = "0" ] && ok "强杀后 ES 尚未落盘（count=0，任务停在 running）" || fail "强杀后 ES count=${ES_BEFORE}（期望 0）"

# 重启 tm，自然等待 2 分钟租约过期 + 对账补投接管（最多 210s）。
start_tm "${WS}/tm_run2.log"
ok "tm 第 2 次启动就绪（pid=${TM_PID}），等待 2 分钟租约自然过期后对账接管……"

RECOVERED=0
for i in $(seq 1 210); do
  ST="$(psqlq "SELECT status || '|' || attempts || '|' || claim_epoch FROM tm.memory_jobs WHERE kind='lexical_upsert' AND target_id='${MEM_ID}' LIMIT 1")"
  if [ "${ST}" = "done|2|2" ]; then RECOVERED=1; break; fi
  sleep 2
done
JOB_AFTER="$(psqlq "SELECT id || '|' || status || '|' || attempts || '|' || claim_epoch FROM tm.memory_jobs WHERE kind='lexical_upsert' AND target_id='${MEM_ID}' LIMIT 1")"
echo "  [恢复后任务行] ${JOB_AFTER}"
if [ "${RECOVERED}" = 1 ]; then
  ok "重启接管完成：status=done, attempts=2, claim_epoch=2（真实租约过期补投）"
else
  fail "210s 内未见接管完成：${JOB_AFTER}"
fi

# 索引与 PG 真源一致性校验：ES 刷新后 count == PG active count 且 POST /search 命中。
curl -sS -X POST -u "${ES_USER_LIVE}:${ES_PASS_LIVE}" "${ES_URL_LIVE%/}/${TM_ES_INDEX_LIVE}/_refresh" >/dev/null
PG_CNT="$(psqlq "SELECT count(*) FROM tm.memory_items WHERE tenant_id='${ORG}' AND state='active'")"
ES_AFTER="$(curl -sS -u "${ES_USER_LIVE}:${ES_PASS_LIVE}" "${ES_URL_LIVE%/}/${TM_ES_INDEX_LIVE}/_count" | python3 -c 'import json,sys; print(json.load(sys.stdin).get("count",-1))')"
echo "  [一致性比对] PG active=${PG_CNT}, ES count=${ES_AFTER}"
[ "${PG_CNT}" = "1" ] && [ "${ES_AFTER}" = "1" ] && ok "ES 索引与 PG 真源条数一致（1 == 1）" || fail "条数不一致：PG=${PG_CNT} ES=${ES_AFTER}"

SEARCH_RESP="$(curl -sf -X POST "${TM_BASE}/search" -H "Authorization: Bearer ${TOK}" -H 'Content-Type: application/json' \
  -d '{"query":"CRASH-TOKEN-9091","filters":{"user_id":"'"${UID_A}"'"}}')"
if echo "${SEARCH_RESP}" | grep -q "${MEM_ID}"; then
  ok "恢复后 POST /search 词面命中 ${MEM_ID}（CRASH-TOKEN-9091）"
else
  fail "恢复后搜索未命中：${SEARCH_RESP}"
fi

echo ""
echo "== 结果：PASS=${PASS} FAIL=${FAIL} =="
if [ "${FAIL}" -gt 0 ]; then
  echo "失败清单：${FAIL_NOTES}"
  exit 1
fi
exit 0
