#!/usr/bin/env bash
# tm 第二包活体五场（施工包「tm第二包」§10；doc/109 §11 第二包完成线）。
#
# 一个脚本起全套隔离环境并跑完五场：
#   场 1 推送链路   注册→副本三秒可见；断 tm 改格→引擎照常→tm 恢复后重试补齐；
#                   旧版本后到不覆盖；重复推组织不产生重复行。
#   场 2 mem0 全流  增→列→搜→改→删→历史；稳定字节逐字比（与 expected_mem0.json
#                   实采一致的文案）；偏差 4/7/3 各有专门断言；请求日志不落 body。
#   场 3 双组织隔离 A 的任何 user_id / 单条 / 搜 / reset 都动不到 B，反之亦然。
#   场 4 控制台     换票（15 分钟短期票）→ console 四口有数据；部署管理员就位；
#                   API 层不存在模型设置端点。浏览器 fragment 免登录与 console UI
#                   由 M7 的 typecheck/build 与活体走查覆盖，这里钉 API 面。
#   场 5 APM 热换   部署设置 PUT → 不重启 → tm.log 出现「导出器已热换」；服务仍健康。
#                   （本机没有真 AppKey，「新日志出现在 APMPlus 控制台」端到端不在本脚本断言内。）
#
# 参数（环境变量，全部有缺省）：
#   TM_CARRIER        检索载体装配      缺省 pg（合法值：pg / pg-milvus / es-milvus / milvus）
#   TAKO_BASE         引擎地址          缺省 http://127.0.0.1:8957
#   TM_BASE           tm 地址            缺省 http://127.0.0.1:8958
#   TAKO_PG_DSN       隔离库 DSN         缺省 host=127.0.0.1 port=5433 dbname=tako_live_tm2 sslmode=disable
#   TAKO_PSQL         psql 路径          缺省 psql（createdb/dropdb 取同目录）
#   TAKO_WS_ROOT      工作目录（日志等）  缺省 <仓库根>/tmp/tm-pack2-live
#   TAKO_ENV          .env 路径（读 Redpanda/Milvus/ES/厂商 key，值不打印）缺省 <仓库根>/yk-tako-eino/.env
#   TM_FAKE_CHAT_PORT / TM_FAKE_EMBED_PORT / TM_REDIS_PORT   假模型两口与一次性 Redis（8959/8960/8961）
#
# 退出码：0 五场全绿；1 有失败；2 环境不对。
# 起前先 lsof 查端口，不动 8901/8943/6390。绝不调 /api/dev/reset。

set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
TM_CARRIER="${TM_CARRIER:-pg}"
case "${TM_CARRIER}" in
  pg|pg-milvus|es-milvus|milvus) ;;
  *) echo "环境不对：TM_CARRIER=${TM_CARRIER} 不合法（要 pg / pg-milvus / es-milvus / milvus）" >&2; exit 2 ;;
esac
TS="$(date +%s)"
TAKO_BASE="${TAKO_BASE:-http://127.0.0.1:8957}"
TM_BASE="${TM_BASE:-http://127.0.0.1:8958}"
TAKO_PG_DSN="${TAKO_PG_DSN:-host=127.0.0.1 port=5433 dbname=tako_live_tm2 sslmode=disable}"
TAKO_PSQL="${TAKO_PSQL:-psql}"
TAKO_WS_ROOT="${TAKO_WS_ROOT:-$ROOT/tmp/tm-pack2-live}"
TAKO_ENV="${TAKO_ENV:-$ROOT/yk-tako-eino/.env}"
FAKE_CHAT_PORT="${TM_FAKE_CHAT_PORT:-8959}"
FAKE_EMBED_PORT="${TM_FAKE_EMBED_PORT:-8960}"
REDIS_PORT="${TM_REDIS_PORT:-8961}"
TM_GROUP_SUFFIX="-tm-live-${TS}-${RANDOM}"
TM_ES_INDEX_LIVE="${TM_ES_INDEX:-memory_lexical_live_${TS}_${RANDOM}}"
TM_MILVUS_LEX_LIVE="${TM_MILVUS_LEXICAL_COLLECTION:-memory_lexical_live_${TS}_${RANDOM}}"
USE_MILVUS=0
USE_ES=0
case "${TM_CARRIER}" in
  pg-milvus|es-milvus|milvus) USE_MILVUS=1 ;;
esac
[ "${TM_CARRIER}" = "es-milvus" ] && USE_ES=1
EXPECTED_CARRIER_LABEL="pgvector + pg_search（装配①）"
case "${TM_CARRIER}" in
  pg-milvus) EXPECTED_CARRIER_LABEL="pg_search + Milvus（装配②）" ;;
  es-milvus) EXPECTED_CARRIER_LABEL="ES + Milvus（装配③）" ;;
  milvus)    EXPECTED_CARRIER_LABEL="纯 Milvus（稀疏 BM25 + 稠密，装配④）" ;;
esac

# DSN 拆 host/port/dbname（createdb/dropdb 用；psql 直接吃整串）。
PGHOST="$(echo "$TAKO_PG_DSN" | tr ' ' '\n' | sed -n 's/^host=//p' | head -1)"
PGPORT="$(echo "$TAKO_PG_DSN" | tr ' ' '\n' | sed -n 's/^port=//p' | head -1)"
PGDB="$(echo "$TAKO_PG_DSN" | tr ' ' '\n' | sed -n 's/^dbname=//p' | head -1)"
PGHOST="${PGHOST:-127.0.0.1}"
PGPORT="${PGPORT:-5433}"
PGDB="${PGDB:-tako_live_tm2}"

ENG_PORT="${TAKO_BASE##*:}"
ENG_PORT="${ENG_PORT%%/*}"
TM_PORT="${TM_BASE##*:}"
TM_PORT="${TM_PORT%%/*}"

WS="$TAKO_WS_ROOT"
JWT_SECRET='tm-pack2-live-jwt-secret-32bytes-pad!!'
TAKO_DATA_KEY='tm-pack2-live-data-key-32bytes-pad!!'
TM_DATA_KEY='tm-pack2-live-tm-data-key-32bytes-pad!!'

PASS=0; FAIL=0
FAIL_NOTES=""

ok()   { PASS=$((PASS+1)); echo "  ✓ $*"; }
fail() { FAIL=$((FAIL+1)); FAIL_NOTES="$FAIL_NOTES
$*"; echo "  ✗ $*"; }
die()  { echo "环境不对：$*" >&2; exit 2; }
note() { echo "  · $*"; }

psqlq() { "$TAKO_PSQL" "$TAKO_PG_DSN" -tAc "$1"; }

# 进程登记（cleanup 杀）。
REDIS_PID=""
FAKE_PID=""
TM_PID=""
ENG_PID=""
DB_CREATED=0
cleanup() {
  [ -n "$ENG_PID" ]  && kill "$ENG_PID"  2>/dev/null || true
  [ -n "$TM_PID" ]   && kill "$TM_PID"   2>/dev/null || true
  [ -n "$FAKE_PID" ] && kill "$FAKE_PID" 2>/dev/null || true
  [ -n "$REDIS_PID" ] && kill "$REDIS_PID" 2>/dev/null || true
  wait 2>/dev/null || true
  echo "== 收尾清理确认（carrier=${TM_CARRIER}）=="
  # Milvus 清理：在删 PG 库之前查出本轮登记的 memory_vec_*，再按前缀严格删除（绝不动 tako_dialogue_*）。
  if [ "$USE_MILVUS" = 1 ] && [ -x "$WS/milvus-eval" ]; then
    local vec_colls="" c=""
    if [ "$DB_CREATED" = 1 ]; then
      vec_colls="$(psqlq "SELECT table_name FROM tm.memory_embedding_spaces" 2>/dev/null || true)"
    fi
    for c in $vec_colls; do
      case "$c" in
        memory_vec_*)
          TAKO_MILVUS_URI="${MILVUS_URI_LIVE}" TAKO_MILVUS_TOKEN="${MILVUS_TOKEN_LIVE}" \
          TAKO_MILVUS_DB="${MILVUS_DB_LIVE}" TAKO_MILVUS_USE_TLS="${MILVUS_TLS_LIVE}" \
            "$WS/milvus-eval" drop -collection "$c" >/dev/null 2>&1 \
            && echo "  · 已删 Milvus 向量 collection：${c}" || echo "  ! 删 ${c} 失败"
          ;;
      esac
    done
    if [ "${TM_CARRIER}" = "milvus" ]; then
      case "${TM_MILVUS_LEX_LIVE}" in
        memory_lexical_live_*)
          TAKO_MILVUS_URI="${MILVUS_URI_LIVE}" TAKO_MILVUS_TOKEN="${MILVUS_TOKEN_LIVE}" \
          TAKO_MILVUS_DB="${MILVUS_DB_LIVE}" TAKO_MILVUS_USE_TLS="${MILVUS_TLS_LIVE}" \
            "$WS/milvus-eval" drop -collection "${TM_MILVUS_LEX_LIVE}" >/dev/null 2>&1 \
            && echo "  · 已删 Milvus 词面 collection：${TM_MILVUS_LEX_LIVE}" || echo "  ! 删 ${TM_MILVUS_LEX_LIVE} 失败"
          ;;
      esac
    fi
    local left_colls
    left_colls="$(curl -sS -X POST "${MILVUS_URI_LIVE}/v2/vectordb/collections/list" \
      -H "Authorization: Bearer ${MILVUS_TOKEN_LIVE}" -H "Content-Type: application/json" -d '{}' 2>/dev/null || true)"
    echo "  · 清理后 Zilliz collections：${left_colls}"
  fi
  # ES 清理：只删本轮时间戳索引。
  if [ "$USE_ES" = 1 ] && [ -n "${ES_URL_LIVE:-}" ]; then
    case "${TM_ES_INDEX_LIVE}" in
      memory_lexical_live_*)
        curl -sS -o /dev/null -X DELETE -u "${ES_USER_LIVE}:${ES_PASS_LIVE}" "${ES_URL_LIVE%/}/${TM_ES_INDEX_LIVE}" 2>/dev/null || true
        local es_code
        es_code="$(curl -sS -o /dev/null -w '%{http_code}' -u "${ES_USER_LIVE}:${ES_PASS_LIVE}" "${ES_URL_LIVE%/}/${TM_ES_INDEX_LIVE}" 2>/dev/null || true)"
        echo "  · 已删 ES 索引 ${TM_ES_INDEX_LIVE}（复查 HTTP ${es_code}）"
        ;;
    esac
  fi
  if [ "$DB_CREATED" = 1 ]; then
    "$DROPDB" -h "$PGHOST" -p "$PGPORT" --if-exists "$PGDB" 2>/dev/null || true
    echo "  · 已删隔离库 ${PGDB}"
  fi
}
trap cleanup EXIT

# ───────────────────────── 前置检查 ─────────────────────────
echo "== 前置检查 =="

command -v lsof >/dev/null || die "lsof 不在 PATH"
command -v python3 >/dev/null || die "python3 不在 PATH"
command -v redis-server >/dev/null || die "redis-server 不在 PATH（引擎要 asynq）"
if ! command -v go >/dev/null; then
  [ -x "$HOME/sdk/go1.27.0/bin/go" ] || die "go 不在 PATH 且 $HOME/sdk/go1.27.0/bin/go 不存在"
  export PATH="$HOME/sdk/go1.27.0/bin:$PATH"
fi
if ! command -v "$TAKO_PSQL" >/dev/null; then
  # psql 不在 PATH：按 dev.sh 同款候选目录找（PG_BIN_DIR 优先）。
  for cand in "${PG_BIN_DIR:-}" \
    /opt/homebrew/opt/postgresql@17/bin /opt/homebrew/bin /usr/local/opt/postgresql@17/bin \
    "$HOME/dev/ykcode/learn-golang/otel-ch-native/bin/postgres/bin"; do
    if [ -n "$cand" ] && [ -x "$cand/psql" ]; then TAKO_PSQL="$cand/psql"; break; fi
  done
fi
command -v "$TAKO_PSQL" >/dev/null || die "psql 不在（用 TAKO_PSQL 指绝对路径）"
# createdb/dropdb 取 psql 同目录。
PSQLDIR="${TAKO_PSQL%psql}"
CREATEDB="${PSQLDIR}createdb"
DROPDB="${PSQLDIR}dropdb"
[ -f "$TAKO_ENV" ] || die "找不到 .env（${TAKO_ENV}）——引擎 pipeline 模式要 Redpanda broker"

# 端口占用检查（起前 lsof，不动 8901/8943/6390——默认口不撞它们）。
for p in "$ENG_PORT" "$TM_PORT" "$FAKE_CHAT_PORT" "$FAKE_EMBED_PORT" "$REDIS_PORT"; do
  if lsof -nP -iTCP:"$p" -sTCP:LISTEN >/dev/null 2>&1; then
    die "端口 $p 被占用（lsof -nP -iTCP:$p 查是谁；用 TAKO_BASE/TM_BASE/TM_*_PORT 换口）"
  fi
done
ok "端口空闲：引擎 $ENG_PORT / tm $TM_PORT / 假模型 $FAKE_CHAT_PORT+$FAKE_EMBED_PORT / redis $REDIS_PORT"

# .env 走环境（AGENTS.md 标准做法，值不打印）：引擎启动 fail fast 要求至少一个
# 模型厂商 key，pipeline 模式要 Redpanda broker。引擎的显式赋值/旗标覆盖 .env 同名项
# （-pg/-redis 指隔离库与一次性 Redis；JWT/DATA_KEY/TM_* 全在起进程时显式给）。
# 隔离 DSN 先存后恢复——.env 里的 TAKO_PG_DSN 指开发库，绝不能被它带偏（dropdb 会删库）。
PG_DSN_ISOLATED="$TAKO_PG_DSN"
set -a
. "$TAKO_ENV"
set +a
TAKO_PG_DSN="$PG_DSN_ISOLATED"
BROKERS="${TAKO_REDPANDA_BROKERS:-}"
[ -n "$BROKERS" ] || die ".env 里没有 TAKO_REDPANDA_BROKERS——pipeline 引擎起不来"
MILVUS_URI_LIVE="${TM_MILVUS_URI:-${TAKO_MILVUS_URI:-}}"
MILVUS_TOKEN_LIVE="${TM_MILVUS_TOKEN:-${TAKO_MILVUS_TOKEN:-}}"
MILVUS_DB_LIVE="${TM_MILVUS_DB:-${TAKO_MILVUS_DB:-}}"
MILVUS_TLS_LIVE="${TM_MILVUS_USE_TLS:-${TAKO_MILVUS_USE_TLS:-}}"
ES_URL_LIVE="${TM_ES_URL:-${TAKO_ES_URL:-}}"
ES_USER_LIVE="${TM_ES_USERNAME:-${TAKO_ES_USERNAME:-}}"
ES_PASS_LIVE="${TM_ES_PASSWORD:-${TAKO_ES_PASSWORD:-}}"
if [ "$USE_MILVUS" = 1 ]; then
  [ -n "$MILVUS_URI_LIVE" ] && [ -n "$MILVUS_TOKEN_LIVE" ] && [ -n "$MILVUS_DB_LIVE" ] && [ -n "$MILVUS_TLS_LIVE" ] \
    || die "装配 ${TM_CARRIER} 缺少 Milvus 连接参数（在 ${TAKO_ENV} 或 TM_MILVUS_* 配齐）"
fi
if [ "$USE_ES" = 1 ]; then
  [ -n "$ES_URL_LIVE" ] && [ -n "$ES_USER_LIVE" ] && [ -n "$ES_PASS_LIVE" ] \
    || die "装配 ${TM_CARRIER} 缺少 ES 连接参数（在 ${TAKO_ENV} 或 TM_ES_* 配齐）"
fi
note "已载入 ${TAKO_ENV}（值不打印）：carrier=${TM_CARRIER} / Redpanda / 外部检索参数"

rm -rf "$WS"
mkdir -p "$WS/engine-ws"

# ───────────────────────── 建隔离库 + 编译 ─────────────────────────
echo "== 建隔离库 $PGDB + 编译 =="

"$DROPDB" -h "$PGHOST" -p "$PGPORT" --if-exists "$PGDB" 2>/dev/null || true
"$CREATEDB" -h "$PGHOST" -p "$PGPORT" "$PGDB" || die "createdb $PGDB 失败"
DB_CREATED=1
# vector：向量臂空间表；pg_search：引擎对话召回 fail fast 依赖。
"$TAKO_PSQL" "$TAKO_PG_DSN" -c "CREATE EXTENSION IF NOT EXISTS vector CASCADE" >/dev/null || die "装 vector 扩展失败"
"$TAKO_PSQL" "$TAKO_PG_DSN" -c "CREATE EXTENSION IF NOT EXISTS pg_search CASCADE" >/dev/null || die "装 pg_search 扩展失败"
ok "隔离库就绪（vector + pg_search）"

( cd "$ROOT/yk-tako-eino" && go build -o "$WS/yktako" ./cmd/yktako ) || die "编译引擎失败"
( cd "$ROOT/yk-tako-eino/third_party/yk-tako-mem" && go build -o "$WS/tmbin" ./cmd/tm ) || die "编译 tm 失败"
if [ "$USE_MILVUS" = 1 ]; then
  ( cd "$ROOT/yk-tako-eino" && go build -o "$WS/milvus-eval" ./cmd/tako-dialogue-eval ) || die "编译 milvus-eval 失败"
fi
ok "引擎与 tm 编译完成（carrier=${TM_CARRIER}）"

# ───────────────────────── 起进程 ─────────────────────────
echo "== 起进程 =="

# 一次性 Redis（引擎 asynq / runlive 键）。
redis-server --port "$REDIS_PORT" --save '' --appendonly no --daemonize no \
  >"$WS/redis.log" 2>&1 &
REDIS_PID=$!

# 假模型：两口，OpenAI 兼容；embedding 64 维确定性（同文本同向量），chat 回空抽取。
cat > "$WS/fake_model.py" <<'PYEOF'
import hashlib, json, sys, threading
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

def embed(text, dim=64):
    out = []
    for i in range(dim):
        h = hashlib.md5((text + "#" + str(i)).encode()).digest()
        out.append((h[0] * 256 + h[1]) / 65535.0 * 2 - 1)
    return out

class Base(BaseHTTPRequestHandler):
    def _reply(self, obj):
        data = json.dumps(obj).encode()
        self.send_response(200)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(data)))
        self.end_headers()
        self.wfile.write(data)
    def log_message(self, *a):
        pass

class Chat(Base):
    def do_POST(self):
        n = int(self.headers.get("Content-Length", 0)); self.rfile.read(n)
        self._reply({"id": "chatcmpl-fake", "object": "chat.completion", "created": 1,
                     "model": "fake-chat",
                     "choices": [{"index": 0, "message": {"role": "assistant", "content": "[]"},
                                  "finish_reason": "stop"}],
                     "usage": {"prompt_tokens": 1, "completion_tokens": 1, "total_tokens": 2}})

class Embedder(Base):
    def do_POST(self):
        n = int(self.headers.get("Content-Length", 0))
        raw = json.loads(self.rfile.read(n) or b"{}")
        inp = raw.get("input", "")
        texts = inp if isinstance(inp, list) else [inp]
        self._reply({"object": "list", "model": raw.get("model", "fake-embed"),
                     "data": [{"object": "embedding", "index": i, "embedding": embed(str(t))}
                              for i, t in enumerate(texts)],
                     "usage": {"prompt_tokens": 1, "total_tokens": 1}})

def serve(port, cls):
    ThreadingHTTPServer(("127.0.0.1", port), cls).serve_forever()

t1 = threading.Thread(target=serve, args=(int(sys.argv[1]), Chat), daemon=True)
t2 = threading.Thread(target=serve, args=(int(sys.argv[2]), Embedder), daemon=True)
t1.start(); t2.start(); t1.join()
PYEOF
python3 "$WS/fake_model.py" "$FAKE_CHAT_PORT" "$FAKE_EMBED_PORT" >"$WS/fake_model.log" 2>&1 &
FAKE_PID=$!

# tm 先起：两边的表都建在 tm schema、幂等（MigrateTablesToSchema 的 advisory lock）。
# $1 = TM_DEPLOY_ADMINS 值（可空）；杀旧实例再起（场 1 会用不同 admin 重启）。
start_tm() {
  if [ -n "$TM_PID" ]; then
    kill "$TM_PID" 2>/dev/null || true
    wait "$TM_PID" 2>/dev/null || true
  fi
  : > "$WS/tm.log"
  TM_HTTP_ADDR="127.0.0.1:$TM_PORT" \
  TM_PG_DSN="$TAKO_PG_DSN" \
  TM_SCHEMA="tm" \
  TM_DATA_KEY="$TM_DATA_KEY" \
  TM_TRUSTED_ISSUER="tako" \
  TM_TRUSTED_SECRET="$JWT_SECRET" \
  TM_SERVICE_SECRET="$JWT_SECRET" \
  TM_DEPLOY_ADMINS="$1" \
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
  "$WS/tmbin" >"$WS/tm.log" 2>&1 &
  TM_PID=$!
}
start_tm ""

wait_http() {  # wait_http <URL> <期望子串> <超时秒> <PID> <日志>
  local i=0
  while [ "$i" -lt "$3" ]; do
    if ! kill -0 "$4" 2>/dev/null; then
      echo "--- $5 尾部 ---"; tail -20 "$5"; die "$1 进程没起来（见上）"
    fi
    if curl -sf -o /dev/null "$1" 2>/dev/null && curl -sf "$1" 2>/dev/null | grep -q "$2"; then
      return 0
    fi
    sleep 1; i=$((i+1))
  done
  echo "--- $5 尾部 ---"; tail -20 "$5"; die "$1 在 ${3}s 内没就绪"
}

wait_http "$TM_BASE/healthz" '"status":"ok"' 30 "$TM_PID" "$WS/tm.log"
ok "tm 起来了（${TM_BASE}）"

# 引擎：cwd 必须在 yk-tako-eino（agents/ 相对路径）；推送配置全在 env。
(
  cd "$ROOT/yk-tako-eino" && \
  TAKO_JWT_SECRET="$JWT_SECRET" \
  TAKO_DATA_KEY="$TAKO_DATA_KEY" \
  TAKO_MEMORY_MODE="pipeline" \
  TAKO_REDPANDA_BROKERS="$BROKERS" \
  TAKO_TM_BASE_URL="$TM_BASE" \
  TAKO_TM_SERVICE_SECRET="$JWT_SECRET" \
  TAKO_TM_TRUSTED_ISSUER="tako" \
  exec "$WS/yktako" -engine "127.0.0.1:$ENG_PORT" \
    -pg "$TAKO_PG_DSN" \
    -redis "redis://127.0.0.1:$REDIS_PORT/0" \
    -workspace "$WS/engine-ws"
) >"$WS/engine.log" 2>&1 &
ENG_PID=$!

wait_engine() {
  local i=0 code
  while [ "$i" -lt 60 ]; do
    if ! kill -0 "$ENG_PID" 2>/dev/null; then
      echo "--- engine.log 尾部 ---"; tail -30 "$WS/engine.log"; die "引擎进程没起来（见上）"
    fi
    code="$(curl -s -o /dev/null -w '%{http_code}' "http://127.0.0.1:$ENG_PORT/api/me/model-slots" 2>/dev/null || true)"
    if [ "$code" != "000" ] && [ -n "$code" ]; then return 0; fi
    sleep 1; i=$((i+1))
  done
  echo "--- engine.log 尾部 ---"; tail -30 "$WS/engine.log"; die "引擎 60s 内没就绪"
}
wait_engine
ok "引擎起来了（${TAKO_BASE}）"

# ───────────────────────── 工具函数 ─────────────────────────

# HTTP 调用：状态码进全局 HTTP_CODE，body 落 $WS/last.body。
call() {  # call <method> <url> [auth_token] [json_body]
  local m="$1" u="$2" tok="${3:-}" body="${4:-}"
  local -a args=()
  if [ -n "$tok" ]; then
    args+=(-H "Authorization: Bearer $tok")
  fi
  # bash 3.2 + set -u：空数组展开会炸，用 ${arr[@]+…} 兼容模式。
  if [ -n "$body" ]; then
    HTTP_CODE="$(curl -s -o "$WS/last.body" -w '%{http_code}' -X "$m" "$u" \
      ${args[@]+"${args[@]}"} -H 'Content-Type: application/json' -d "$body")"
  else
    HTTP_CODE="$(curl -s -o "$WS/last.body" -w '%{http_code}' -X "$m" "$u" \
      ${args[@]+"${args[@]}"} -H 'Content-Type: application/json')"
  fi
}

body_is() {  # 逐字比对
  [ "$(cat "$WS/last.body")" = "$1" ]
}
body_has() { grep -q "$1" "$WS/last.body"; }

# 平台 service token（HS256，与引擎 TmPusher 同形状）。
svc_token() {
  python3 - "$JWT_SECRET" <<'PYEOF'
import base64, hashlib, hmac, json, sys, time
secret = sys.argv[1]
def b64(b): return base64.urlsafe_b64encode(b).rstrip(b"=")
now = int(time.time())
seg = b64(json.dumps({"alg":"HS256","typ":"JWT"},separators=(",",":")).encode()) + b"." + \
      b64(json.dumps({"sub":"tako-platform","typ":"service","iss":"tako","iat":now,"exp":now+300},separators=(",",":")).encode())
print((seg + b"." + b64(hmac.new(secret.encode(), seg, hashlib.sha256).digest())).decode())
PYEOF
}

# JSON 断言助手：live_check.py <动词> <body文件> [参数…]；输出行由调用方取。
cat > "$WS/live_check.py" <<'PYEOF'
import hashlib, json, sys

def walk_pairs(text):
    """解析 JSON 并保留每个对象的键序，返回 (值, {id(obj): 键列表})。"""
    orders = {}
    def hook(pairs):
        o = dict(pairs)
        orders[id(o)] = [k for k, _ in pairs]
        return o
    v = json.loads(text, object_pairs_hook=hook)
    return v, orders

def die(msg):
    print("BAD:" + msg); sys.exit(1)

verb, path = sys.argv[1], sys.argv[2]
text = open(path).read()
v, orders = walk_pairs(text)

if verb == "signup":          # envelope: data.accessToken / user.id / tenant.id
    d = v.get("data") or {}
    if v.get("code") != 0 or not d.get("accessToken"): die("signup 信封不对: " + text[:200])
    print(d["accessToken"]); print(d["user"]["id"]); print(d["tenant"]["id"])
elif verb == "add_shape":      # ADD：两条结果，键序 id,memory,event,actor_id,role
    rs = v.get("results") or []
    if len(rs) != 2: die("ADD 结果数 != 2: " + text[:300])
    want = ["id", "memory", "event", "actor_id", "role"]
    for r in rs:
        if orders.get(id(r)) != want: die("ADD 键序不对: " + json.dumps(orders.get(id(r))))
        if r["event"] != "ADD" or r["actor_id"] is not None or r["role"] not in ("user", "assistant"):
            die("ADD 形状不对: " + json.dumps(r))
    print(rs[0]["id"]); print(rs[1]["id"])
elif verb == "add_one":        # 单条 ADD（种子行）
    rs = v.get("results") or []
    if len(rs) != 1 or rs[0]["event"] != "ADD": die("单条 ADD 不对: " + text[:200])
    print(rs[0]["id"])
elif verb == "list_shape":     # 列表：键序 id,memory,hash,metadata,created_at,updated_at,user_id,role；hash=md5
    uid, n = sys.argv[3], int(sys.argv[4])
    rs = v.get("results") or []
    if len(rs) != n: die("列表结果数 %d != %d: %s" % (len(rs), n, text[:300]))
    want = ["id", "memory", "hash", "metadata", "created_at", "updated_at", "user_id", "role"]
    for r in rs:
        if orders.get(id(r)) != want: die("列表键序不对: " + json.dumps(orders.get(id(r))))
        if r["hash"] != hashlib.md5(r["memory"].encode()).hexdigest(): die("hash 不是 md5(memory)")
        if r["metadata"] is not None: die("metadata 应为 null")
        if r["user_id"] != uid: die("user_id 漂了: %s" % r["user_id"])
elif verb == "get_shape":      # 单条：score null；键序含 score
    want = ["id", "memory", "hash", "metadata", "score", "created_at", "updated_at", "user_id", "role"]
    if orders.get(id(v)) != want: die("单条键序不对: " + json.dumps(orders.get(id(v))))
    if v.get("score") is not None: die("单条 score 应为 null")
elif verb == "search_shape":   # 搜：每条有 score 且是数
    rs = v.get("results") or []
    want = ["id", "memory", "hash", "metadata", "score", "created_at", "updated_at", "user_id", "role"]
    if len(rs) < 1: die("搜索结果为空（词面/向量至少一路该有行）")
    for r in rs:
        if orders.get(id(r)) != want: die("搜索键序不对: " + json.dumps(orders.get(id(r))))
        if not isinstance(r.get("score"), (int, float)): die("score 不是数: " + json.dumps(r))
elif verb == "missing_422":   # FastAPI 422 形状：detail[0].type=missing, loc 含 body.messages
    d = v.get("detail")
    if not isinstance(d, list) or d[0].get("type") != "missing" or "messages" not in d[0].get("loc", []):
        die("422 形状不对: " + text[:200])
elif verb == "exchange":      # 换票：data 键序 accessToken,tokenType,expiresIn
    d = v.get("data") or {}
    if orders.get(id(d)) != ["accessToken", "tokenType", "expiresIn"]:
        die("换票 data 键序不对: " + json.dumps(orders.get(id(d))))
    if v.get("code") != 0 or d.get("tokenType") != "Bearer" or d.get("expiresIn") != 900:
        die("换票字段不对: " + text[:200])
    print(d["accessToken"])
elif verb == "env_keys":      # 引擎信封 code/message/data 键序
    if list(v.keys()) != ["code", "message", "data"]: die("信封键序不对: " + text[:120])
elif verb == "console_overview":
    d = v.get("data") or {}
    if v.get("code") != 0: die("config-overview code != 0: " + text[:200])
    if len(sys.argv) > 3 and d.get("carrier") != sys.argv[3]:
        die("carrier 不对: got=%r want=%r" % (d.get("carrier"), sys.argv[3]))
    if "fake/embed" not in (d.get("embeddingView") or ""): die("embeddingView 不含 fake/embed")
    if not d.get("pushLog"): die("pushLog 为空")
    if not isinstance(d.get("jobs"), list): die("jobs 不是数组")
elif verb == "entities_shape":
    want_spec = sys.argv[3]  # "agent:a_p5:1,run:r_p5:1,user:u_p5:2"
    if not isinstance(v, list): die("entities 不是顶层数组: " + text[:200])
    want_keys = ["id", "type", "total_memories", "created_at", "updated_at"]
    got = []
    for item in v:
        if orders.get(id(item)) != want_keys:
            die("entities 键序不对: " + json.dumps(orders.get(id(item))))
        got.append("%s:%s:%s" % (item["type"], item["id"], item["total_memories"]))
    expected = [s for s in want_spec.split(",") if s]
    if got != expected:
        die("entities 内容不对: got=%r want=%r" % (got, expected))
elif verb == "literal_422":
    d = v.get("detail")
    if not isinstance(d, list) or d[0].get("type") != "literal_error" or d[0].get("loc") != ["path", "entity_type"]:
        die("literal_error 422 形状不对: " + text[:200])
elif verb == "gen_inst":
    if orders.get(id(v)) != ["custom_instructions", "test_message"]:
        die("generate-instructions 键序不对: " + json.dumps(orders.get(id(v))))
    if not isinstance(v.get("custom_instructions"), str) or not v["custom_instructions"]:
        die("custom_instructions 为空")
    if not isinstance(v.get("test_message"), str) or not v["test_message"]:
        die("test_message 为空")
elif verb == "missing_use_case_422":
    d = v.get("detail")
    if not isinstance(d, list) or d[0].get("type") != "missing" or "use_case" not in d[0].get("loc", []):
        die("missing use_case 422 形状不对: " + text[:200])
elif verb == "array_nonempty":
    d = v.get("data")
    if not isinstance(d, list) or len(d) < 1: die("应为非空数组: " + text[:200])
elif verb == "deploy_get":
    d = v.get("data") or {}
    if v.get("code") != 0: die("deploy GET code != 0")
    if d.get("readOnly") is not False: die("部署管理员未生效（readOnly=%r）" % d.get("readOnly"))
elif verb == "deploy_put":  # PUT 回读：信封序＋apmAppKeySet 真＋导出开关真
    d = v.get("data") or {}
    if list(v.keys()) != ["code", "message", "data"]: die("信封键序不对: " + text[:120])
    if v.get("code") != 0: die("deploy PUT code != 0")
    if d.get("apmAppKeySet") is not True: die("apmAppKey 没落库（apmAppKeySet=%r）" % d.get("apmAppKeySet"))
    if d.get("logExportOn") is not True or d.get("metricExportOn") is not True: die("导出开关没写上")
elif verb == "find_active":   # 在列表里找指定文本的 active 行，打 id
    text_want = sys.argv[3]
    for r in (v.get("results") or []):
        if r.get("memory") == text_want:
            print(r["id"]); sys.exit(0)
    die("列表里没有目标行: " + text[:300])
elif verb == "no_model_settings":
    if "model-slots" in text or "model-settings" in text: die("openapi 里出现了模型设置端点")
elif verb == "configure":
    if v.get("version") != "v1.1": die("configure version 不对: " + text[:200])
    cfg = ((v.get("vector_store") or {}).get("config") or {})
    if cfg.get("password") != "[redacted]": die("password 应一律 [redacted]")
else:
    die("未知动词 " + verb)
PYEOF

check() {  # check <动词> [参数…]（对 $WS/last.body 跑 live_check.py，非零即红）
  local verb="$1"; shift
  python3 "$WS/live_check.py" "$verb" "$WS/last.body" "$@" >/dev/null
}

# pyline <行号> <动词> [参数…]：跑 live_check.py 取输出第 N 行（失败回 BAD，调用方判前缀）。
pyline() {
  local n="$1" verb="$2"; shift 2
  local out
  if out="$(python3 "$WS/live_check.py" "$verb" "$WS/last.body" "$@" 2>&1)"; then
    echo "$out" | sed -n "${n}p"
  else
    echo "BAD"
  fi
}

wait_sql() {  # wait_sql <SQL> <期望值> <超时秒>
  local i=0 got=""
  while [ "$i" -lt "$3" ]; do
    got="$(psqlq "$1" 2>/dev/null || true)"
    if [ "$got" = "$2" ]; then return 0; fi
    sleep 1; i=$((i+1))
  done
  return 1
}

# ───────────────────────── 场 1：推送链路 ─────────────────────────
echo "== 场 1：推送链路（carrier=${TM_CARRIER}）=="

A_EMAIL="tm2-live-a-$TS@tako.test"
call POST "$TAKO_BASE/api/auth/signup" "" "{\"email\":\"$A_EMAIL\",\"password\":\"changeme123\"}"
if [ "$HTTP_CODE" = "201" ] && check env_keys; then ok "注册 A（HTTP 201，信封键序对）"
else fail "signup HTTP ${HTTP_CODE}：$(head -c 200 "$WS/last.body")"; fi
A_TOK="$(pyline 1 signup)"
A_UID="$(pyline 2 signup)"
A_TEN="$(pyline 3 signup)"
if [ -n "$A_TOK" ] && [ -n "$A_UID" ] && [ -n "$A_TEN" ] && [ "${A_TOK:0:3}" != "BAD" ]; then
  ok "user=$A_UID tenant=$A_TEN"
else
  die "signup 响应解析失败（user=$A_UID tenant=${A_TEN}）"
fi

# 注册推 → 副本可见。
if wait_sql "SELECT count(*) FROM tm.tm_orgs WHERE id='$A_TEN'" 1 10; then ok "org 副本落行"
else fail "org 副本 10s 没落行"; fi
if wait_sql "SELECT count(*) FROM tm.tm_users WHERE org_id='$A_TEN' AND user_id='$A_UID' AND role='owner'" 1 10; then ok "user 副本落行（owner）"
else fail "user 副本 10s 没落行"; fi
APPLIED="$(psqlq "SELECT count(*) FROM tm.tm_push_log WHERE org_id='$A_TEN' AND applied" 2>/dev/null || echo 0)"
if [ "$APPLIED" -ge 2 ]; then ok "推送日志 applied ≥2（org+user）"; else fail "推送日志 applied=${APPLIED}（期望 ≥2）"; fi

# 改一格：embedding 指向假模型 → PUT /platform/users/.../slots/embedding → 副本落行。
call PUT "$TAKO_BASE/api/me/model-slots/embedding" "$A_TOK" \
  '{"ref":"fake/embed","baseUrl":"http://127.0.0.1:'"$FAKE_EMBED_PORT"'/v1","protocol":"openai","apiKey":"fake-key-live"}'
if [ "$HTTP_CODE" = "200" ] && check env_keys; then ok "引擎改 embedding 格 200"
else fail "改 embedding 格 HTTP ${HTTP_CODE}：$(head -c 200 "$WS/last.body")"; fi
if wait_sql "SELECT count(*) FROM tm.tm_user_slots WHERE org_id='$A_TEN' AND user_id='$A_UID' AND slot='embedding' AND base_url LIKE '%:$FAKE_EMBED_PORT/%'" 1 15; then ok "embedding 格推送落副本"
else fail "embedding 格 15s 没到副本"; fi
call GET "$TAKO_BASE/api/me/model-slots/effective" "$A_TOK"
if body_has '"fake/embed"'; then ok "生效视图见 fake/embed"; else fail "生效视图不见 fake/embed：$(head -c 200 "$WS/last.body")"; fi

# 断 tm 改第二格（memory.extract）→ 引擎照常、进重试队列；重启 tm（这次带部署管理员）后补齐。
kill "$TM_PID" 2>/dev/null || true
wait "$TM_PID" 2>/dev/null || true
sleep 1
call PUT "$TAKO_BASE/api/me/model-slots/memory.extract" "$A_TOK" \
  '{"ref":"fake/chat","baseUrl":"http://127.0.0.1:'"$FAKE_CHAT_PORT"'/v1","protocol":"openai","apiKey":"fake-key-live"}'
if [ "$HTTP_CODE" = "200" ]; then ok "tm 断档时引擎照常（改格 200）"
else fail "tm 断档时引擎改格 HTTP ${HTTP_CODE}（引擎不该受牵连）"; fi
call GET "$TAKO_BASE/api/me/model-slots/effective" "$A_TOK"
if [ "$HTTP_CODE" = "200" ]; then ok "引擎仍健康"; else fail "tm 断档时引擎 HTTP $HTTP_CODE"; fi

start_tm "$A_UID"
wait_http "$TM_BASE/healthz" '"status":"ok"' 30 "$TM_PID" "$WS/tm.log"
ok "tm 重启（带 TM_DEPLOY_ADMINS=A）"
# 引擎重试：失败时刻 +60s 进首档退避，retryLoop 20s 扫一次 → 最坏 ~85s。
if wait_sql "SELECT count(*) FROM tm.tm_user_slots WHERE org_id='$A_TEN' AND user_id='$A_UID' AND slot='memory.extract' AND base_url LIKE '%:$FAKE_CHAT_PORT/%'" 1 130; then ok "断档期的推送由重试队列补齐"
else fail "memory.extract 格 130s 没被重试补齐（看 engine.log 的 tm push 行）"; fi

# 旧版本后到不覆盖：以 service token 推 version=1（低于引擎的 unixnano 版本）→ 副本不动。
SVC="$(svc_token)"
call PUT "$TM_BASE/platform/users/$A_TEN/$A_UID/slots/embedding" "$SVC" \
  '{"orgId":"'"$A_TEN"'","userId":"'"$A_UID"'","ref":"stale-model","baseUrl":"http://127.0.0.1:1/v1","protocol":"openai","apiKey":"","version":1,"deleted":false}'
[ "$HTTP_CODE" = "200" ] || fail "stale 推送 HTTP ${HTTP_CODE}（期望 200）"
CUR_REF="$(psqlq "SELECT ref FROM tm.tm_user_slots WHERE org_id='$A_TEN' AND user_id='$A_UID' AND slot='embedding'")"
CUR_VER="$(psqlq "SELECT version FROM tm.tm_user_slots WHERE org_id='$A_TEN' AND user_id='$A_UID' AND slot='embedding'")"
if [ "$CUR_REF" = "fake/embed" ]; then ok "旧版本后到被拒（ref 仍 ${CUR_REF}，version=${CUR_VER}）"
else fail "旧版本覆盖了副本：ref=$CUR_REF"; fi

# 重复推同一组织（同 version）不产生重复行。
call POST "$TM_BASE/platform/organizations" "$SVC" "{\"orgId\":\"$A_TEN\",\"name\":\"dup\",\"version\":1}"
call POST "$TM_BASE/platform/organizations" "$SVC" "{\"orgId\":\"$A_TEN\",\"name\":\"dup\",\"version\":1}"
ORG_N="$(psqlq "SELECT count(*) FROM tm.tm_orgs WHERE id='$A_TEN'")"
if [ "$ORG_N" = "1" ]; then ok "重复推组织不产生重复行（count=1）"; else fail "组织行数 ${ORG_N}（期望 1）"; fi

# ───────────────────────── 场 2：mem0 全流程 ─────────────────────────
echo "== 场 2：mem0 全流程（A 的 token）=="

call GET "$TM_BASE/configure" "$A_TOK"
if [ "$HTTP_CODE" = "200" ] && check configure; then ok "GET /configure（密钥一律 [redacted]）"
else fail "configure HTTP $HTTP_CODE"; fi
call GET "$TM_BASE/configure/providers" "$A_TOK"
if [ "$HTTP_CODE" = "200" ] && body_has '"llm"'; then ok "GET /configure/providers"; else fail "providers HTTP $HTTP_CODE"; fi

# 增（infer=false）：与实采同文本（hash 可对 md5）。
call POST "$TM_BASE/memories" "$A_TOK" \
  '{"messages":[{"role":"user","content":"I like hiking on weekends."},{"role":"assistant","content":"Got it — noted."}],"user_id":"'"$A_UID"'","infer":false}'
ID1=""; ID2=""
if [ "$HTTP_CODE" = "200" ]; then
  ID1="$(pyline 1 add_shape)"; ID2="$(pyline 2 add_shape)"
fi
if [ -n "$ID1" ] && [ -n "$ID2" ] && [ "${ID1:0:3}" != "BAD" ]; then ok "ADD 形状（actor_id:null＋role；两条）"
else fail "ADD 形状断言失败：$(head -c 300 "$WS/last.body")"; fi

# 装配③④：等 M6 词面同步任务把 ID1 落进外部词面索引并探测 active 命中。
LEX_PROBE_BACKEND=""
LEX_PROBE_TARGET=""
if [ "${TM_CARRIER}" = "es-milvus" ]; then
  LEX_PROBE_BACKEND="es"; LEX_PROBE_TARGET="${TM_ES_INDEX_LIVE}"
elif [ "${TM_CARRIER}" = "milvus" ]; then
  LEX_PROBE_BACKEND="milvus"; LEX_PROBE_TARGET="${TM_MILVUS_LEX_LIVE}"
fi
if [ -n "${LEX_PROBE_BACKEND}" ]; then
  if wait_sql "SELECT count(*) FROM tm.memory_jobs WHERE kind='lexical_upsert' AND target_id='${ID1}' AND status='done'" 1 70; then
    ok "M6 lexical_upsert 任务完成（${ID1}）"
  else
    fail "M6 lexical_upsert 70s 未完成（target=${ID1}）"
  fi
  if ( cd "$ROOT/yk-tako-eino/third_party/yk-tako-mem" && \
       TM_LEX_PROBE_BACKEND="${LEX_PROBE_BACKEND}" TM_LEX_PROBE_TARGET="${LEX_PROBE_TARGET}" \
       TM_LEX_PROBE_TENANT="${A_TEN}" TM_LEX_PROBE_USER="${A_UID}" TM_LEX_PROBE_QUERY="hiking" \
       TM_LEX_PROBE_WANT_ACTIVE="${ID1}" \
       TAKO_ES_URL="${ES_URL_LIVE}" TAKO_ES_USERNAME="${ES_USER_LIVE}" TAKO_ES_PASSWORD="${ES_PASS_LIVE}" \
       TAKO_MILVUS_URI="${MILVUS_URI_LIVE}" TAKO_MILVUS_TOKEN="${MILVUS_TOKEN_LIVE}" \
       TAKO_MILVUS_DB="${MILVUS_DB_LIVE}" TAKO_MILVUS_USE_TLS="${MILVUS_TLS_LIVE}" \
       go test -count=1 ./memory -run '^TestLexicalIndexProbeLive$' ) >"$WS/lex_probe_add.log" 2>&1; then
    ok "词面索引写入活体命中（${LEX_PROBE_BACKEND} active 含 ${ID1}）"
  else
    fail "词面索引写入探测失败：$(tail -10 "$WS/lex_probe_add.log")"
  fi
fi

call GET "$TM_BASE/memories?user_id=$A_UID" "$A_TOK"
if [ "$HTTP_CODE" = "200" ] && check list_shape "$A_UID" 2; then ok "按 user 列表（键序＋md5 hash＋metadata null）"
else fail "by-user 列表：$(head -c 300 "$WS/last.body")"; fi

call GET "$TM_BASE/memories" "$A_TOK"
if [ "$HTTP_CODE" = "200" ] && body_has '"agent_id"' && body_has '"run_id"'; then ok "owner 全组织列表（agent_id/run_id 形状）"
else fail "全组织列表：$(head -c 300 "$WS/last.body")"; fi

call GET "$TM_BASE/memories?user_id=$A_UID&top_k=1" "$A_TOK"
N1="$(python3 -c 'import json,sys;print(len(json.load(open(sys.argv[1]))["results"]))' "$WS/last.body" 2>/dev/null || echo x)"
if [ "$HTTP_CODE" = "200" ] && [ "$N1" = "1" ]; then ok "top_k=1 列表"; else fail "top_k 列表 HTTP $HTTP_CODE n=$N1"; fi

call GET "$TM_BASE/memories/$ID1" "$A_TOK"
if [ "$HTTP_CODE" = "200" ] && check get_shape; then ok "单条（score null 键序）"; else fail "单条：$(head -c 300 "$WS/last.body")"; fi

call GET "$TM_BASE/memories/00000000-0000-0000-0000-000000000000" "$A_TOK"
if [ "$HTTP_CODE" = "200" ] && body_is "null"; then ok "不存在单条回 200 null（实采形状）"
else fail "不存在单条：HTTP $HTTP_CODE body=$(head -c 100 "$WS/last.body")"; fi

# 搜：A 配了 embedding 格 → 真向量召回。
call POST "$TM_BASE/search" "$A_TOK" '{"query":"hiking","filters":{"user_id":"'"$A_UID"'"}}'
if [ "$HTTP_CODE" = "200" ] && check search_shape; then ok "搜（filters；score 是数）"
else fail "搜 filters：$(head -c 300 "$WS/last.body")"; fi
call POST "$TM_BASE/search" "$A_TOK" '{"query":"hiking","user_id":"'"$A_UID"'"}'
if [ "$HTTP_CODE" = "200" ]; then ok "搜（顶层 user_id 同义）"; else fail "顶层 user_id 搜 HTTP $HTTP_CODE"; fi
call POST "$TM_BASE/search" "$A_TOK" '{"query":"hiking"}'
if [ "$HTTP_CODE" = "400" ] && body_is '{"detail":"filters must contain at least one of: user_id, agent_id, run_id. Example: filters={'"'"'user_id'"'"': '"'"'u1'"'"'}"}'; then ok "搜缺 filters 400（逐字）"
else fail "缺 filters 搜：HTTP $HTTP_CODE body=$(head -c 200 "$WS/last.body")"; fi

call POST "$TM_BASE/memories" "$A_TOK" '{"messages":[{"role":"user","content":"x"}]}'
if [ "$HTTP_CODE" = "400" ] && body_is '{"detail":"At least one identifier (user_id, agent_id, run_id) is required."}'; then ok "增缺标识 400（逐字）"
else fail "缺标识增：HTTP $HTTP_CODE body=$(head -c 200 "$WS/last.body")"; fi
call POST "$TM_BASE/memories" "$A_TOK" '{"user_id":"'"$A_UID"'"}'
if [ "$HTTP_CODE" = "422" ] && check missing_422; then ok "增缺 messages 422（FastAPI 形状）"
else fail "缺 messages 增：HTTP $HTTP_CODE body=$(head -c 200 "$WS/last.body")"; fi

# 改：PUT 逐字；偏差 7——旧 id 不再是 active 行，新行新 id。
T_BEFORE_PUT_MS="$(python3 -c 'import time; print(int(time.time()*1000))')"
if [ -n "${LEX_PROBE_BACKEND}" ]; then sleep 1; fi
call PUT "$TM_BASE/memories/$ID1" "$A_TOK" '{"text":"I love hiking on Saturday mornings."}'
if [ "$HTTP_CODE" = "200" ] && body_is '{"message":"Memory updated successfully!"}'; then ok "PUT 响应逐字（与 mem0 实采一致）"
else fail "PUT：HTTP $HTTP_CODE body=$(head -c 200 "$WS/last.body")"; fi
call GET "$TM_BASE/memories?user_id=$A_UID" "$A_TOK"
NEW_ID="$(pyline 1 find_active "I love hiking on Saturday mornings.")"
if [ -n "$NEW_ID" ] && [ "${NEW_ID:0:3}" != "BAD" ] && [ "$NEW_ID" != "$ID1" ]; then ok "PUT 产生新 id（偏差 7）"
else fail "没找到 PUT 新行或 id 没变（NEW=$NEW_ID ID1=${ID1}）"; fi
if [ -n "${LEX_PROBE_BACKEND}" ]; then
  if wait_sql "SELECT count(*) FROM tm.memory_jobs WHERE kind='lexical_upsert' AND target_id='${ID1}' AND status='done'" 2 70 && \
     wait_sql "SELECT count(*) FROM tm.memory_jobs WHERE kind='lexical_upsert' AND target_id='${NEW_ID}' AND status='done'" 1 70; then
    ok "M6 tombstone + 新行 lexical_upsert 均完成"
  else
    fail "M6 tombstone/新行 lexical_upsert 70s 未完成（ID1=${ID1} NEW_ID=${NEW_ID}）"
  fi
  if ( cd "$ROOT/yk-tako-eino/third_party/yk-tako-mem" && \
       TM_LEX_PROBE_BACKEND="${LEX_PROBE_BACKEND}" TM_LEX_PROBE_TARGET="${LEX_PROBE_TARGET}" \
       TM_LEX_PROBE_TENANT="${A_TEN}" TM_LEX_PROBE_USER="${A_UID}" TM_LEX_PROBE_QUERY="hiking" \
       TM_LEX_PROBE_WANT_ACTIVE="${NEW_ID}" TM_LEX_PROBE_FORBID_ACTIVE="${ID1}" \
       TM_LEX_PROBE_ASOF_MS="${T_BEFORE_PUT_MS}" \
       TM_LEX_PROBE_WANT_ASOF="${ID1}" TM_LEX_PROBE_FORBID_ASOF="${NEW_ID}" \
       TAKO_ES_URL="${ES_URL_LIVE}" TAKO_ES_USERNAME="${ES_USER_LIVE}" TAKO_ES_PASSWORD="${ES_PASS_LIVE}" \
       TAKO_MILVUS_URI="${MILVUS_URI_LIVE}" TAKO_MILVUS_TOKEN="${MILVUS_TOKEN_LIVE}" \
       TAKO_MILVUS_DB="${MILVUS_DB_LIVE}" TAKO_MILVUS_USE_TLS="${MILVUS_TLS_LIVE}" \
       go test -count=1 ./memory -run '^TestLexicalIndexProbeLive$' ) >"$WS/lex_probe_asof.log" 2>&1; then
    ok "tombstone + as_of 活体命中（${LEX_PROBE_BACKEND}：active=${NEW_ID}，as_of 回放=${ID1}）"
  else
    fail "tombstone + as_of 探测失败：$(tail -10 "$WS/lex_probe_asof.log")"
  fi
fi
call GET "$TM_BASE/memories/$ID1" "$A_TOK"
if [ "$HTTP_CODE" = "200" ] && body_is "null"; then ok "旧 id 查不回 active 行（偏差 7）"
else fail "旧 id GET：HTTP $HTTP_CODE body=$(head -c 200 "$WS/last.body")"; fi
call GET "$TM_BASE/memories/$ID1/history" "$A_TOK"
if [ "$HTTP_CODE" = "200" ] && body_has '"event":"ADD"' && body_has '"event":"UPDATE"'; then ok "history 有 ADD＋UPDATE"
else fail "history：$(head -c 300 "$WS/last.body")"; fi

# 删：删 PUT 产生的新行；message 逐字；再删 404 实采 detail。
call DELETE "$TM_BASE/memories/$NEW_ID" "$A_TOK"
if [ "$HTTP_CODE" = "200" ] && body_is '{"message":"Memory deleted successfully"}'; then ok "DELETE 响应逐字"
else fail "删：HTTP $HTTP_CODE body=$(head -c 200 "$WS/last.body")"; fi
call GET "$TM_BASE/memories/$NEW_ID" "$A_TOK"
if [ "$HTTP_CODE" = "200" ] && body_is "null"; then ok "删后 GET 200 null（实采形状）"
else fail "删后 GET：HTTP $HTTP_CODE body=$(head -c 100 "$WS/last.body")"; fi
call DELETE "$TM_BASE/memories/$NEW_ID" "$A_TOK"
if [ "$HTTP_CODE" = "404" ] && body_is '{"detail":"Memory with id '"$NEW_ID"' not found"}'; then ok "再删 404（实采 detail 逐字）"
else fail "再删：HTTP $HTTP_CODE body=$(head -c 200 "$WS/last.body")"; fi
# 被 supersede 的旧 id 按「不存在」处理（偏差 7）。
call DELETE "$TM_BASE/memories/$ID1" "$A_TOK"
if [ "$HTTP_CODE" = "404" ]; then ok "superseded 旧 id 再删 404（偏差 7）"; else fail "superseded 旧 id 删：HTTP $HTTP_CODE"; fi

# 按 user 清：种子一行到 u_extra，再按 user 清。
call POST "$TM_BASE/memories" "$A_TOK" \
  '{"messages":[{"role":"user","content":"Temp memory one."}],"user_id":"u_extra","infer":false}'
if [ "$HTTP_CODE" = "200" ]; then ok "种子 u_extra"; else fail "种子 u_extra HTTP $HTTP_CODE"; fi
call DELETE "$TM_BASE/memories?user_id=u_extra" "$A_TOK"
if [ "$HTTP_CODE" = "200" ] && body_is '{"message":"All relevant memories deleted"}'; then ok "按 user 清（逐字）"
else fail "按 user 清：HTTP $HTTP_CODE body=$(head -c 200 "$WS/last.body")"; fi
call DELETE "$TM_BASE/memories" "$A_TOK"
if [ "$HTTP_CODE" = "400" ] && body_is '{"detail":"At least one identifier is required."}'; then ok "无过滤清 400（逐字）"
else fail "无过滤清：HTTP $HTTP_CODE body=$(head -c 200 "$WS/last.body")"; fi

# configure：拒密钥（偏差 3）；正常设置 200 逐字。
call POST "$TM_BASE/configure" "$A_TOK" '{"llm":{"provider":"openai","config":{"api_key":"sk-x"}}}'
if [ "$HTTP_CODE" = "400" ]; then ok "configure 拒密钥 400（偏差 3）"; else fail "configure 带密钥 HTTP ${HTTP_CODE}（应 400）"; fi
call POST "$TM_BASE/configure" "$A_TOK" '{"llm":{"provider":"openai","config":{"model":"gpt-5-mini"}}}'
if [ "$HTTP_CODE" = "200" ] && body_is '{"message":"Configuration set successfully"}'; then ok "configure 设置（逐字）"
else fail "configure 设置：HTTP $HTTP_CODE body=$(head -c 200 "$WS/last.body")"; fi

# 请求日志不落 body／query（M2 变异的靶子）。
call GET "$TM_BASE/memories?user_id=QUERY-LEAK-MARKER" "$A_TOK"
LEAK="$(psqlq "SELECT count(*) FROM tm.tm_request_logs WHERE path LIKE '%QUERY-LEAK-MARKER%'")"
LEAK2="$(psqlq "SELECT count(*) FROM tm.tm_request_logs WHERE path LIKE '%hiking%'")"
if [ "$LEAK" = "0" ] && [ "$LEAK2" = "0" ]; then ok "请求日志不含 query/body 内容"
else fail "请求日志泄内容（marker=$LEAK hiking=${LEAK2}）"; fi

# reset：A 是 owner → 清全组织。
call POST "$TM_BASE/reset" "$A_TOK"
if [ "$HTTP_CODE" = "200" ] && body_is '{"message":"All memories reset"}'; then ok "reset（逐字）"
else fail "reset：HTTP $HTTP_CODE body=$(head -c 200 "$WS/last.body")"; fi

# P5 实采的 14 条：/entities 三端点 + /generate-instructions（cases 26–39）。
call GET "$TM_BASE/entities" "$A_TOK"
if [ "$HTTP_CODE" = "200" ] && body_is "[]"; then ok "GET /entities 空库回 []"
else fail "GET /entities 空库：HTTP ${HTTP_CODE} body=$(head -c 200 "$WS/last.body")"; fi

call POST "$TM_BASE/memories" "$A_TOK" '{"messages":[{"role":"user","content":"P5 user mem 1"}],"user_id":"u_p5","infer":false}'
[ "$HTTP_CODE" = "200" ] && ok "P5 seed user 1" || fail "P5 seed user 1 HTTP ${HTTP_CODE}"
call POST "$TM_BASE/memories" "$A_TOK" '{"messages":[{"role":"user","content":"P5 agent mem 1"}],"agent_id":"a_p5","infer":false}'
[ "$HTTP_CODE" = "200" ] && ok "P5 seed agent 1" || fail "P5 seed agent 1 HTTP ${HTTP_CODE}"
call POST "$TM_BASE/memories" "$A_TOK" '{"messages":[{"role":"user","content":"P5 run mem 1"}],"run_id":"r_p5","infer":false}'
[ "$HTTP_CODE" = "200" ] && ok "P5 seed run 1" || fail "P5 seed run 1 HTTP ${HTTP_CODE}"
call POST "$TM_BASE/memories" "$A_TOK" '{"messages":[{"role":"user","content":"P5 user mem 2"}],"user_id":"u_p5","infer":false}'
[ "$HTTP_CODE" = "200" ] && ok "P5 seed user 2" || fail "P5 seed user 2 HTTP ${HTTP_CODE}"

call GET "$TM_BASE/entities" "$A_TOK"
if [ "$HTTP_CODE" = "200" ] && check entities_shape "agent:a_p5:1,run:r_p5:1,user:u_p5:2"; then ok "GET /entities（排序＋五键序＋计数）"
else fail "GET /entities：HTTP ${HTTP_CODE} body=$(head -c 300 "$WS/last.body")"; fi

call DELETE "$TM_BASE/entities/user/u_p5" "$A_TOK"
if [ "$HTTP_CODE" = "200" ] && body_is '{"message":"Entity deleted"}'; then ok "DELETE /entities/user/u_p5（逐字）"
else fail "DELETE entity：HTTP ${HTTP_CODE} body=$(head -c 200 "$WS/last.body")"; fi

call GET "$TM_BASE/entities" "$A_TOK"
if [ "$HTTP_CODE" = "200" ] && check entities_shape "agent:a_p5:1,run:r_p5:1"; then ok "删后 GET /entities 剩 agent+run"
else fail "删后 GET /entities：HTTP ${HTTP_CODE} body=$(head -c 300 "$WS/last.body")"; fi

call DELETE "$TM_BASE/entities/user/u_p5" "$A_TOK"
if [ "$HTTP_CODE" = "200" ] && body_is '{"message":"Entity deleted"}'; then ok "再删实体幂等 200（逐字）"
else fail "再删实体：HTTP ${HTTP_CODE} body=$(head -c 200 "$WS/last.body")"; fi

call DELETE "$TM_BASE/entities/widget/w_1" "$A_TOK"
if [ "$HTTP_CODE" = "422" ] && check literal_422; then ok "非法 entity_type 回 422 literal_error"
else fail "非法 entity_type：HTTP ${HTTP_CODE} body=$(head -c 200 "$WS/last.body")"; fi

call POST "$TM_BASE/generate-instructions" "$A_TOK" '{"use_case":"personal assistant"}'
if [ "$HTTP_CODE" = "200" ] && check gen_inst; then ok "POST /generate-instructions（两键序）"
else fail "generate-instructions：HTTP ${HTTP_CODE} body=$(head -c 200 "$WS/last.body")"; fi

call POST "$TM_BASE/generate-instructions" "$A_TOK" '{}'
if [ "$HTTP_CODE" = "422" ] && check missing_use_case_422; then ok "POST /generate-instructions 缺 use_case 回 422"
else fail "generate-instructions 缺字段：HTTP ${HTTP_CODE} body=$(head -c 200 "$WS/last.body")"; fi

call POST "$TM_BASE/reset" "$A_TOK"
if [ "$HTTP_CODE" = "200" ] && body_is '{"message":"All memories reset"}'; then ok "P5 收尾 reset（逐字）"
else fail "P5 收尾 reset：HTTP ${HTTP_CODE}"; fi

# ───────────────────────── 场 3：双组织隔离 ─────────────────────────
echo "== 场 3：双组织隔离 =="

B_EMAIL="tm2-live-b-$TS@tako.test"
call POST "$TAKO_BASE/api/auth/signup" "" "{\"email\":\"$B_EMAIL\",\"password\":\"changeme123\"}"
B_TOK="$(pyline 1 signup)"; B_UID="$(pyline 2 signup)"
if [ -n "$B_TOK" ] && [ "${B_TOK:0:3}" != "BAD" ]; then ok "注册 B：user=${B_UID}（另一组织）"
else fail "B signup：$(head -c 200 "$WS/last.body")"; fi

# A 种一条记忆，供 B 探。
call POST "$TM_BASE/memories" "$A_TOK" \
  '{"messages":[{"role":"user","content":"Project delta site is Boulder."}],"user_id":"'"$A_UID"'","infer":false}'
A_ID="$(pyline 1 add_one)"
if [ -n "$A_ID" ] && [ "${A_ID:0:3}" != "BAD" ]; then ok "A 种记忆 $A_ID"; else fail "A 种记忆失败：$(head -c 200 "$WS/last.body")"; fi

call GET "$TM_BASE/memories?user_id=$A_UID" "$B_TOK"
B_SEES="$(python3 -c 'import json,sys;print(len(json.load(open(sys.argv[1]))["results"]))' "$WS/last.body" 2>/dev/null || echo x)"
if [ "$HTTP_CODE" = "200" ] && [ "$B_SEES" = "0" ]; then ok "B 列 A 的 user_id → 空"
else fail "B 列 A：HTTP $HTTP_CODE n=$B_SEES"; fi
call GET "$TM_BASE/memories/$A_ID" "$B_TOK"
if [ "$HTTP_CODE" = "200" ] && body_is "null"; then ok "B 读 A 单条 → 200 null（不泄露存在性）"
elif [ "$HTTP_CODE" = "404" ]; then ok "B 读 A 单条 → 404（不泄露存在性）"
else fail "B 读 A 单条 HTTP $HTTP_CODE body=$(head -c 100 "$WS/last.body")"; fi
call POST "$TM_BASE/search" "$B_TOK" '{"query":"Boulder","filters":{"user_id":"'"$A_UID"'"}}'
if [ "$HTTP_CODE" = "200" ]; then
  if body_has "Boulder"; then fail "B 搜到了 A 的记忆"; else ok "B 搜 A 的 user_id → 无 A 内容"; fi
else
  ok "B 搜 A 的 user_id → HTTP ${HTTP_CODE}（无内容）"
fi
call POST "$TM_BASE/reset" "$B_TOK"
if [ "$HTTP_CODE" = "200" ] && body_is '{"message":"All memories reset"}'; then ok "B reset 自己组织"
else fail "B reset：HTTP $HTTP_CODE"; fi
call GET "$TM_BASE/memories/$A_ID" "$A_TOK"
if [ "$HTTP_CODE" = "200" ] && body_has "Boulder"; then ok "B 的 reset 没动 A 的数据"
else fail "B reset 影响了 A：HTTP $HTTP_CODE body=$(head -c 200 "$WS/last.body")"; fi

# ───────────────────────── 场 4：控制台（换票 → console API）─────────────────────────
echo "== 场 4：控制台 =="

call POST "$TAKO_BASE/api/auth/memory-token" "$A_TOK"
if [ "$HTTP_CODE" != "200" ]; then fail "换票 HTTP $HTTP_CODE"; fi
SHORT_TOK="$(pyline 1 exchange)"
if [ -n "$SHORT_TOK" ] && [ "${SHORT_TOK:0:3}" != "BAD" ]; then ok "换票 → 15 分钟短期票（键序 accessToken,tokenType,expiresIn；expiresIn=900）"
else fail "换票响应形状不对：$(head -c 200 "$WS/last.body")"; fi

# 117 用例第二步的真相（方法不匹配时 Gin 的真实行为——期望字节以实跑为准）。
call GET "$TAKO_BASE/api/auth/memory-token" "$A_TOK"
note "GET /api/auth/memory-token → HTTP ${HTTP_CODE}（expected.json 用例 117 的第二步以这个实跑为准）"

call GET "$TM_BASE/api/console/config-overview" "$SHORT_TOK"
if [ "$HTTP_CODE" = "200" ] && check console_overview "${EXPECTED_CARRIER_LABEL}"; then ok "config-overview（carrier=${EXPECTED_CARRIER_LABEL}；embeddingView=fake/embed；pushLog 有行）"
else fail "config-overview：$(head -c 300 "$WS/last.body")"; fi
call GET "$TM_BASE/api/console/request-logs" "$SHORT_TOK"
if [ "$HTTP_CODE" = "200" ] && check array_nonempty; then ok "request-logs 页有数据"
else fail "request-logs：$(head -c 300 "$WS/last.body")"; fi
call GET "$TM_BASE/api/console/model-calls" "$SHORT_TOK"
if [ "$HTTP_CODE" = "200" ] && check array_nonempty; then ok "model-calls 页有数据（写时向量化的调用行）"
else fail "model-calls：$(head -c 300 "$WS/last.body")"; fi
call GET "$TM_BASE/api/console/deploy-settings" "$SHORT_TOK"
if [ "$HTTP_CODE" = "200" ] && check deploy_get; then ok "deploy-settings（A 已是部署管理员，readOnly=false）"
else fail "deploy-settings：$(head -c 300 "$WS/last.body")"; fi

# 无模型设置页：API 层不存在模型设置端点；openapi 也没有。
call GET "$TM_BASE/api/console/model-slots" "$SHORT_TOK"
if [ "$HTTP_CODE" = "404" ]; then ok "console 无模型设置端点（404）"; else fail "console model-slots HTTP ${HTTP_CODE}（应 404）"; fi
call GET "$TM_BASE/openapi.json" ""
if check no_model_settings; then ok "openapi 不含模型设置端点"; else fail "openapi 里出现了模型设置端点"; fi

# 短期票也能打协议面（控制台「能搜能删」的 API 面）。
call POST "$TM_BASE/search" "$SHORT_TOK" '{"query":"Boulder","filters":{"user_id":"'"$A_UID"'"}}'
if [ "$HTTP_CODE" = "200" ]; then ok "短期票搜"; else fail "短期票搜 HTTP $HTTP_CODE"; fi
call DELETE "$TM_BASE/memories/$A_ID" "$SHORT_TOK"
if [ "$HTTP_CODE" = "200" ] && body_is '{"message":"Memory deleted successfully"}'; then ok "短期票删记忆"
else fail "短期票删：HTTP $HTTP_CODE body=$(head -c 200 "$WS/last.body")"; fi

# ───────────────────────── 场 5：APMPlus 热改 ─────────────────────────
echo "== 场 5：APMPlus 部署设置热生效 =="

# on = AppKey 已配 &&（log||metric）——不设 apmAppKey 导出器永远起不来（run 7/8 的
# 「on=true 热换行不出现」就是脚本没配 key，不是产品不热换）。给一把假的 AppKey：
# 落库封存、导出器真建（OTLP 打向 127.0.0.1:4317 无人接，后台静默失败，不影响断言）。
call PUT "$TM_BASE/api/console/deploy-settings" "$SHORT_TOK" \
  '{"apmEndpoint":"127.0.0.1:4317","apmAppKey":"tm-live-test-key","logExportOn":true,"metricExportOn":true}'
if [ "$HTTP_CODE" = "200" ] && check deploy_put; then ok "PUT deploy-settings 200（信封序＋apmAppKeySet=true）"
else fail "PUT deploy-settings：HTTP $HTTP_CODE body=$(head -c 200 "$WS/last.body")"; fi
HOT=0
for i in 1 2 3 4 5 6 7 8 9 10 11 12 13 14 15; do
  if grep -q "导出器已热换（on=true" "$WS/tm.log"; then HOT=1; break; fi
  sleep 1
done
if [ "$HOT" = "1" ]; then ok "不重启热换（tm.log：导出器已热换 on=true）"
else fail "15s 内 tm.log 没出现热换行（看 $WS/tm.log）"; fi
call GET "$TM_BASE/healthz" ""
if [ "$HTTP_CODE" = "200" ]; then ok "热换后服务健康"; else fail "热换后 healthz HTTP $HTTP_CODE"; fi

# 热换后日志管道仍记账：打一条请求 → tm_request_logs 计数 +1。
N_BEFORE="$(psqlq "SELECT count(*) FROM tm.tm_request_logs")"
call GET "$TM_BASE/memories?user_id=$A_UID" "$A_TOK"
N_AFTER="$(psqlq "SELECT count(*) FROM tm.tm_request_logs")"
if [ "$N_AFTER" -gt "$N_BEFORE" ]; then ok "热换后请求日志仍落行（${N_BEFORE}→${N_AFTER}）"
else fail "热换后请求日志没落行（${N_BEFORE}→${N_AFTER}）"; fi

# 关回去（off 断言），不留 OTLP 报错噪音。
call PUT "$TM_BASE/api/console/deploy-settings" "$SHORT_TOK" \
  '{"apmEndpoint":"","logExportOn":false,"metricExportOn":false}'
HOT2=0
for i in 1 2 3 4 5 6 7 8 9 10 11 12 13 14 15; do
  if grep -q "导出器已热换（on=false" "$WS/tm.log"; then HOT2=1; break; fi
  sleep 1
done
if [ "$HOT2" = "1" ]; then ok "热换关回 off"; else fail "15s 内没看到 on=false 热换行"; fi
note "端到端「新日志出现在 APMPlus 控制台」需要真 AppKey——本机 .env 没有，脚本只断言热换与落行（施工包如实注记）"

# ───────────────────────── 收尾 ─────────────────────────
echo ""
echo "== 结果：PASS=$PASS FAIL=$FAIL =="
if [ "$FAIL" -gt 0 ]; then
  echo "失败清单：$FAIL_NOTES"
  exit 1
fi
echo "五场全绿。日志与工作目录留在：${WS}（库已删、进程已停）"
exit 0
