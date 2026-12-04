#!/usr/bin/env bash
# run_stream_ui_live.sh —— web 前端切流的**浏览器级**活体验收（doc/31 §11.3(b)）。
#
# 验的是一件事：**web 对话页观察一场 run 的生成过程，走的是 SSE 流
# （GET /api/runs/{id}/stream），不是轮询拉帧（GET /api/runs/{id}/frames）**。
# 前端已改完（web/src/chat.ts 改用 openRunStream），本脚本是它的活体验收：
# 真引擎、真模型、真浏览器（Playwright），五场各带断言，失败即红。
#
# 五场（施工包 §11.3(b) 原文）：
#   1 金路径：出现 GET /api/runs/<id>/stream 且响应头 content-type 是 text/event-stream；
#     全程零 /frames 请求；收口前气泡文本至少被观察到两次不同长度（逐字到达，
#     不是收口一次性出现）；收口后页面文本 = GET /api/sessions/<sid>/log 里 root 的 assistant 行。
#   2 刷新重建：run 进行中 reload → 半截气泡重新出现 → 收口。
#   3 断网恢复：生成中 context.setOffline(true) → 出现离线提示「拉不到帧，改看会话状态」；
#     setOffline(false) → 5 秒内重新接管（新的 /stream 请求）、文本继续增长；
#     最终文本与 log 定稿行逐字相等。
#   4 kill -9：生成中杀隔离引擎 → offline；租约过期后气泡变「继续这一轮」（不是一直转圈）；
#     重启引擎 → 点「继续这一轮」→ 收口。等待上限按隔离引擎的租约时长放宽（TAKO_LEASE_WAIT）。
#   5 单标签页并发连接：同一标签页开 5 个会话、各投一条长回答；稳态在飞 run 流请求数 ≤ 1；
#     期间 GET /api/sessions/<sid> 持续有响应；5 场全部收口；逐个切回时按「该实例是否仍有活 run」
#     分别断言「新开一条 /stream 并重建」或「直接展示定稿、不再开流」。
#
# 纪律（对齐 AGENTS.md 与 scripts/acceptance/README.md）：
#   - 自起自停一台隔离引擎 + 一台 Vite：独立 PG 库、独立 Redis db、独立 workspace；
#     **不拿开发库（5433/tako、8901 端口）当靶子**。
#   - kill 只打脚本自己起的 PID（pid 文件 + 命令行 ASCII 段核对），不 pkill、不碰别人的进程。
#   - 不调 /api/dev/reset。
#   - 令牌/密码只落 0600 的临时文件，不进命令行、不进日志、不进交付证据；收尾删掉。
#   - 所有等待都有上限，超时判红；没有「睡一觉再看看」的宽松判定。
#
# 参数（都有默认值，全部可覆盖）：
#   TAKO_BASE        隔离引擎地址（脚本自己起这台）   默认 http://127.0.0.1:8948
#   TAKO_WEB_BASE    Vite 地址（脚本自己起这台）       默认 http://127.0.0.1:5175
#   TAKO_ENV         取模型密钥的 .env                默认 <repo>/yk-tako-eino/.env
#   TAKO_PG_DSN      隔离库 DSN                       默认 host=127.0.0.1 port=5433 dbname=tako_run_stream_ui sslmode=disable
#   TAKO_PG_DBNAME   隔离库名                         默认 tako_run_stream_ui
#   TAKO_REDIS_URL   Redis 基址                       默认 redis://127.0.0.1:6390
#   TAKO_REDIS_DB    隔离 Redis db 序号               默认 14
#   TAKO_PGBIN       postgres 客户端目录（含 createdb/psql/dropdb）
#                    默认 $HOME/dev/ykcode/learn-golang/otel-ch-native/bin/postgres/bin
#   TAKO_PSQL        psql 可执行文件                   默认 <TAKO_PGBIN>/psql
#   TAKO_CREATEDB    createdb 可执行文件              默认 <TAKO_PGBIN>/createdb
#   TAKO_DROPDB      dropdb 可执行文件                默认 <TAKO_PGBIN>/dropdb
#   TAKO_RUN_DIR     临时目录（引擎二进制/日志/workspace/凭据/证据）
#                    默认 <repo>/tmp/run-stream-ui-live
#   TAKO_LEASE_WAIT  等租约过期的秒数                 默认 35（引擎 lease TTL 30s）
#   TAKO_UI_TIMEOUT  单场等待上限（秒）               默认 300
#   TAKO_KEEP        置 1 时保留隔离库与临时目录      默认：成功删库、失败保留
#
# 用法：
#   LC_ALL=C bash scripts/acceptance/run_stream_ui_live.sh
set -o pipefail
export LC_ALL=C

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
ROOT="$(cd "$here/../.." && pwd)"
ENGINE_DIR="$ROOT/yk-tako-eino"
WEB_DIR="$ENGINE_DIR/web"

# ── 参数 ─────────────────────────────────────────────────────────────────────
BASE="${TAKO_BASE:-http://127.0.0.1:8948}"
WEB_BASE="${TAKO_WEB_BASE:-http://127.0.0.1:5175}"
ENV_FILE="${TAKO_ENV:-$ENGINE_DIR/.env}"
PGBIN="${TAKO_PGBIN:-$HOME/dev/ykcode/learn-golang/otel-ch-native/bin/postgres/bin}"
PSQL="${TAKO_PSQL:-$PGBIN/psql}"
CREATEDB="${TAKO_CREATEDB:-$PGBIN/createdb}"
DROPDB="${TAKO_DROPDB:-$PGBIN/dropdb}"
PG_DB="${TAKO_PG_DBNAME:-tako_run_stream_ui}"
if [ -n "${TAKO_PG_DSN:-}" ]; then
  DSN="$TAKO_PG_DSN"
else
  DSN="host=${TAKO_PG_HOST:-127.0.0.1} port=${TAKO_PG_PORT:-5433} dbname=$PG_DB sslmode=disable"
fi
# DSN 是真源，库名/主机/端口从它解析出来（createdb/psql/dropdb 用）。
dsn_kv(){ printf '%s' "$DSN" | tr ' ' '\n' | sed -n "s/^$1=//p" | head -1; }
PG_HOST="$(dsn_kv host)"; PG_HOST="${PG_HOST:-127.0.0.1}"
PG_PORT="$(dsn_kv port)"; PG_PORT="${PG_PORT:-5433}"
PG_DB="$(dsn_kv dbname)"; PG_DB="${PG_DB:-tako_run_stream_ui}"
REDIS_URL="${TAKO_REDIS_URL:-redis://127.0.0.1:6390}/${TAKO_REDIS_DB:-14}"
RUN_DIR="${TAKO_RUN_DIR:-$ROOT/tmp/run-stream-ui-live}"
WS="$RUN_DIR/workspace"
LOG="$RUN_DIR/engine.log"
PIDFILE="$RUN_DIR/engine.pid"
PIDLIST="$RUN_DIR/engine.pids"
START_SH="$RUN_DIR/engine-start.sh"
VITE_LOG="$RUN_DIR/vite.log"
VITE_PIDFILE="$RUN_DIR/vite.pid"
VITE_PIDLIST="$RUN_DIR/vite.pids"
VITE_START_SH="$RUN_DIR/vite-start.sh"
VITE_START_NOWS_SH="$RUN_DIR/vite-start-nows.sh"
VITE_NOWS_CONFIG="$RUN_DIR/vite-nows.config.ts"
BIN="$RUN_DIR/yktako-run-stream-ui"
AUTH_FILE="$RUN_DIR/ui-auth.json"
EVIDENCE="$RUN_DIR/evidence"
LEASE_WAIT="${TAKO_LEASE_WAIT:-35}"
UI_TIMEOUT="${TAKO_UI_TIMEOUT:-300}"
KEEP="${TAKO_KEEP:-0}"

ADDR="${BASE#http://}"; ADDR="${ADDR#https://}"; ADDR="${ADDR%%/*}"
case "$ADDR" in
  *:*) HOST="${ADDR%%:*}"; PORT="${ADDR##*:}";;
  *) echo "TAKO_BASE 要带端口（如 http://127.0.0.1:8948）" >&2; exit 2;;
esac
WADDR="${WEB_BASE#http://}"; WADDR="${WADDR#https://}"; WADDR="${WADDR%%/*}"
case "$WADDR" in
  *:*) WHOST="${WADDR%%:*}"; WPORT="${WADDR##*:}";;
  *) echo "TAKO_WEB_BASE 要带端口（如 http://127.0.0.1:5175）" >&2; exit 2;;
esac

# ── 安全栏：别拿别人的端口与开发库当靶子 ─────────────────────────────────────
case ":$PORT:$WPORT:" in
  *:8901:*) echo "拒绝使用 8901（用户的开发引擎端口）" >&2; exit 2;;
esac
if [ "$PG_DB" = "tako" ]; then
  echo "拒绝拿开发库 tako 当靶子（换 TAKO_PG_DBNAME / TAKO_PG_DSN）" >&2
  exit 2
fi
for p in "$PORT" "$WPORT"; do
  if command -v lsof >/dev/null 2>&1 && lsof -nP -iTCP:"$p" -sTCP:LISTEN >/dev/null 2>&1; then
    echo "端口 $p 已被占用——不碰它，换一个（TAKO_BASE / TAKO_WEB_BASE）" >&2
    exit 2
  fi
done
if [ ! -f "$ENV_FILE" ]; then
  echo "找不到 $ENV_FILE（用 TAKO_ENV 指定取模型密钥的 .env）" >&2
  exit 2
fi
command -v node >/dev/null 2>&1 || { echo "缺少 node（浏览器级验收要 Playwright）" >&2; exit 2; }
command -v curl >/dev/null 2>&1 || { echo "缺少 curl" >&2; exit 2; }
command -v jq >/dev/null 2>&1 || { echo "缺少 jq" >&2; exit 2; }
if [ ! -d "$WEB_DIR/node_modules/@playwright" ]; then
  echo "$WEB_DIR/node_modules 里没有 @playwright——不许装新依赖，换个已装好的工作树" >&2
  exit 2
fi

mkdir -p "$RUN_DIR" "$WS" "$EVIDENCE"

# ── 计数（沿用 memory_live_lib.sh 的 ok/no/eq 风格） ─────────────────────────
export TAKO_BASE="$BASE"
export TAKO_ENV="$ENV_FILE"
export TAKO_PG_DSN="$DSN"
export TAKO_PSQL="$PSQL"
# shellcheck disable=SC1091
source "$here/memory_live_lib.sh"

# ── 引擎：自起自停，只打自己的 PID ───────────────────────────────────────────
DISPOSED=0

# 引擎启动脚本单独成文件：浏览器脚本（run_stream_ui_check.mjs）要用**同一条命令**重启引擎
# （场景 4 kill -9 之后），两处共用一份参数，不会走偏。
write_engine_start(){
  cat >"$START_SH" <<EOF
#!/usr/bin/env bash
# 由 run_stream_ui_live.sh 生成：启动隔离引擎并把 PID 写进 pid 文件。
# 只打自己的 PID；调用方负责先确认端口没被占。
# PID 同时追加进 pid 清单：浏览器脚本可能重启引擎（场景 4），收尾要按清单把
# **每一代**都停掉——只认 pid 文件里的最后一个会漏掉前几代，端口就占着不放。
set -u
ENGINE_DIR="$ENGINE_DIR"
BIN="$BIN"
HOST="$HOST"
PORT="$PORT"
DSN="$DSN"
REDIS_URL="$REDIS_URL"
WS="$WS"
LOG="$LOG"
PIDFILE="$PIDFILE"
PIDLIST="$PIDLIST"
export TAKO_JWT_SECRET='dev-only-jwt-secret-change-me-32bytes'
export TAKO_DATA_KEY='data-key-aaaaaaaaaaaaaaaaaaaaaaaa32'
(
  cd "\$ENGINE_DIR" || exit 1
  exec "\$BIN" -engine "\$HOST:\$PORT" -pg "\$DSN" -redis "\$REDIS_URL" -workspace "\$WS"
) >>"\$LOG" 2>&1 &
echo \$! >"\$PIDFILE"
echo \$! >>"\$PIDLIST"
EOF
  chmod 700 "$START_SH"
}

# Vite 的启动脚本同样单独成文件：浏览器脚本要能停掉/重起 Vite（场景 3 要让
# **浏览器这一侧**的连接真的断掉，Chromium 的 offline 模拟不拆已建立的连接）。
# 两份：一份用项目默认配置（起 WS），一份用「不起 WS」的临时配置（见 write_vite_nows_config）。
write_vite_start(){
  # $1 = 落哪份启动脚本；$2 = 额外的 vite 配置文件路径（空 = 用项目默认配置）
  local out="$1" cfg="${2:-}"
  cat >"$out" <<EOF
#!/usr/bin/env bash
# 由 run_stream_ui_live.sh 生成：启动 Vite（/api 代理到隔离引擎）并把 PID 写进 pid 文件。
# PID 同时追加进 pid 清单：收尾要把每一代都停掉。
set -u
WEB_DIR="$WEB_DIR"
BASE="$BASE"
WHOST="$WHOST"
WPORT="$WPORT"
VITE_LOG="$VITE_LOG"
VITE_PIDFILE="$VITE_PIDFILE"
VITE_PIDLIST="$VITE_PIDLIST"
VITE_CONFIG="$cfg"
(
  cd "\$WEB_DIR" || exit 1
  if [ -n "\$VITE_CONFIG" ]; then
    TAKO_ENGINE="\$BASE" nohup ./node_modules/.bin/vite --config "\$VITE_CONFIG" --host "\$WHOST" --port "\$WPORT" --strictPort >"\$VITE_LOG" 2>&1 &
  else
    TAKO_ENGINE="\$BASE" nohup ./node_modules/.bin/vite --host "\$WHOST" --port "\$WPORT" --strictPort >"\$VITE_LOG" 2>&1 &
  fi
  echo \$! >"\$VITE_PIDFILE"
  echo \$! >>"\$VITE_PIDLIST"
)
EOF
  chmod 700 "$out"
}

# 「不起 WS 服务」的临时 vite 配置（生成在 RUN_DIR，不入库、不写死本机路径）：
# 在项目自己的 vite.config.ts 上只改两件事——root 指到 web 目录、server.ws = false。
#
# 为什么必须这样：Vite 客户端在 dev server 断开后会用 `new WebSocket(socketUrl, "vite-ping")`
# 每 1 秒探一次，**探通就 location.reload()**（web/node_modules/vite/dist/client/client.mjs:865-870、
# 1003-1048）。浏览器级活体要制造「浏览器这一侧真的断网」只能停 Vite，可 Vite 一回来
# （默认配置带 WS）就整页重载——量到的就是重载后的 activate 路径（会话恢复 → watchRun → reattach），
# 不是页内 reattach。重启后的这一台不起 WS 服务 → ping 永远探不通 → 页面不重载，
# 断流与恢复才落在页内。app 自己的请求（模块、/api 代理）不受影响。
#
# root 必须写全：配置文件不在 web/ 里，Vite 默认拿配置文件所在目录当 root。
write_vite_nows_config(){
  command -v python3 >/dev/null 2>&1 || { echo "缺少 python3（算相对路径要用）" >&2; exit 2; }
  local rel
  rel="$(cd "$RUN_DIR" && python3 -c 'import os,sys; print(os.path.relpath(sys.argv[1], "."))' "$WEB_DIR/vite.config.ts")"
  cat >"$VITE_NOWS_CONFIG" <<EOF
// 由 run_stream_ui_live.sh 生成（不入库）：在项目自己的 vite.config.ts 上只改一件事——
// 不起 WebSocket 服务，其余（/api 代理到隔离引擎、插件、root）原样。
//
// 为什么：Vite 客户端在 dev server 断开后每 1 秒用 WebSocket 探一次，探通就整页 reload()
// （web/node_modules/vite/dist/client/client.mjs:865-870、1003-1048）。浏览器级活体要制造
// 「浏览器这一侧真的断网」只能停 Vite，Vite 一回来就重载的话，量到的是重载后的 activate 路径，
// 不是页内 reattach。这台不起 WS → 探不通 → 不重载。
//
// root 必须写全：配置文件不在 web/ 里，Vite 默认拿配置文件所在目录当 root。
import base from '$rel'

const WEB = '$WEB_DIR'

export default {
  ...base,
  root: WEB,
  server: { ...(base as { server?: Record<string, unknown> }).server, ws: false },
}
EOF
  chmod 600 "$VITE_NOWS_CONFIG"
}

stop_engine(){
  # 按 pid 清单逐个停：浏览器脚本可能重启过引擎（场景 4），只认 pid 文件里的
  # 最后一个会漏掉前几代，端口就占着不放。
  # 认自己的引擎要看命令行里的 **ASCII 段**（-engine 地址）：不能拿整条路径比——
  # LC_ALL=C 下 ps 会把非 ASCII 路径转义成 M-eM-^I…，拿原路径去 case 匹配必然落空
  # （run_stream_live.sh 踩过一次，结果是引擎没被停掉）。
  [ -f "$PIDLIST" ] || return 0
  local pid cmdline
  while read -r pid; do
    pid="$(printf '%s' "$pid" | tr -d ' \t')"
    [ -n "$pid" ] || continue
    cmdline="$(ps -p "$pid" -o command= 2>/dev/null)"
    [ -n "$cmdline" ] || continue
    case "$cmdline" in
      *"-engine $HOST:$PORT"*) : ;;
      *) echo "   pid $pid 的命令行不是本脚本的引擎（$(printf '%s' "$cmdline" | cut -c1-160)），不打断它" >&2
         continue;;
    esac
    if kill -0 "$pid" 2>/dev/null; then
      kill "$pid" 2>/dev/null || true
      for _ in $(seq 1 40); do kill -0 "$pid" 2>/dev/null || break; sleep 0.25; done
      kill -9 "$pid" 2>/dev/null || true
      echo "── 隔离引擎已停（PID $pid）"
    fi
  done <"$PIDLIST"
  rm -f "$PIDLIST" "$PIDFILE"
}

stop_vite(){
  [ -f "$VITE_PIDLIST" ] || return 0
  local pid cmdline
  while read -r pid; do
    pid="$(printf '%s' "$pid" | tr -d ' \t')"
    [ -n "$pid" ] || continue
    cmdline="$(ps -p "$pid" -o command= 2>/dev/null)"
    [ -n "$cmdline" ] || continue
    case "$cmdline" in
      *vite*) : ;;
      *) echo "   pid $pid 的命令行不是本脚本的 vite（$(printf '%s' "$cmdline" | cut -c1-160)），不打断它" >&2
         continue;;
    esac
    if kill -0 "$pid" 2>/dev/null; then
      kill "$pid" 2>/dev/null || true
      for _ in $(seq 1 40); do kill -0 "$pid" 2>/dev/null || break; sleep 0.25; done
      kill -9 "$pid" 2>/dev/null || true
      echo "── Vite 已停（PID $pid）"
    fi
  done <"$VITE_PIDLIST"
  rm -f "$VITE_PIDLIST" "$VITE_PIDFILE"
}

on_exit(){
  stop_vite
  stop_engine
  if [ "$DISPOSED" -eq 0 ]; then
    echo "   处置：脚本提前退出 → 隔离库 $PG_DB 与临时目录 $RUN_DIR 保留供排查" >&2
  fi
}
trap on_exit EXIT

# ── 隔离库 ───────────────────────────────────────────────────────────────────
db_exists(){
  "$PSQL" -h "$PG_HOST" -p "$PG_PORT" -d postgres -tAc \
    "SELECT 1 FROM pg_database WHERE datname='$PG_DB'" 2>/dev/null | tr -d ' \n' | grep -qx 1
}
echo "── 准备隔离库 $PG_DB（host=$PG_HOST port=$PG_PORT）"
if db_exists; then
  echo "   库已存在，复用（里面没有要保的数据）"
else
  "$CREATEDB" -h "$PG_HOST" -p "$PG_PORT" "$PG_DB" || { echo "建库失败" >&2; exit 2; }
  echo "   库已建"
fi
# pg_search 少了引擎起不来（对话召回要它）——少了就装上。
if ! ext_out=$("$PSQL" -h "$PG_HOST" -p "$PG_PORT" -d "$PG_DB" -c "CREATE EXTENSION IF NOT EXISTS pg_search CASCADE;" 2>&1); then
  echo "装 pg_search 扩展失败：$ext_out" >&2
  exit 2
fi

echo "── 编译隔离引擎（当前工作树的代码，含被测的流端点）"
if ! (cd "$ENGINE_DIR" && PATH="$HOME/sdk/go1.27.0/bin:$PATH" go build -o "$BIN" ./cmd/yktako); then
  echo "   编译失败，等 3 秒重试一次（工作树可能正在被改）" >&2
  sleep 3
  (cd "$ENGINE_DIR" && PATH="$HOME/sdk/go1.27.0/bin:$PATH" go build -o "$BIN" ./cmd/yktako) || { echo "编译失败" >&2; exit 1; }
fi

write_engine_start

echo "── 起隔离引擎：$BASE  pg=$PG_DB  redis=$REDIS_URL"
: >"$LOG"
bash "$START_SH"
engine_code=000
for _ in $(seq 1 120); do
  engine_code=$(curl -s -o /dev/null -w '%{http_code}' "$BASE/api/auth/me" 2>/dev/null)
  [ "$engine_code" = "401" ] && break
  if ! kill -0 "$(cat "$PIDFILE")" 2>/dev/null; then
    echo "隔离引擎退出了。日志尾：" >&2
    tail -20 "$LOG" >&2
    exit 1
  fi
  sleep 0.5
done
if [ "$engine_code" != "401" ]; then
  echo "隔离引擎没起来（$BASE/api/auth/me = $engine_code）。日志尾：" >&2
  tail -20 "$LOG" >&2
  exit 1
fi
echo "   引擎就绪（$BASE/api/auth/me = 401）"

# ── Vite：自起自停，/api 代理到隔离引擎 ──────────────────────────────────────
# 起法上的坑：`&` 会把同一行前面的 cd/变量赋值一起带进后台子 shell，
# 所以 cd 与 TAKO_ENGINE 必须在子 shell 里、且在 & 之前。
# 用 node_modules/.bin/vite（symlink 到 vite.js，shebang 是 node）：这样记下的 PID
# 就是 vite 进程本身，停它等于端口真的空出来（npx 会多一层 npm 进程，停 npm 停不掉 vite）。
echo "── 起 Vite：$WEB_BASE（/api → $BASE）"
write_vite_start "$VITE_START_SH" ""
write_vite_start "$VITE_START_NOWS_SH" "$VITE_NOWS_CONFIG"
write_vite_nows_config
: >"$VITE_LOG"
bash "$VITE_START_SH"
web_code=000
for _ in $(seq 1 240); do
  web_code=$(curl -s -o /dev/null -w '%{http_code}' "$WEB_BASE/" 2>/dev/null)
  [ "$web_code" = "200" ] && break
  if ! kill -0 "$(cat "$VITE_PIDFILE" 2>/dev/null)" 2>/dev/null; then
    echo "Vite 退出了。日志尾：" >&2
    tail -20 "$VITE_LOG" >&2
    exit 1
  fi
  sleep 0.5
done
if [ "$web_code" != "200" ]; then
  echo "Vite 没起来（$WEB_BASE/ = $web_code）。日志尾：" >&2
  tail -20 "$VITE_LOG" >&2
  exit 1
fi
echo "   Vite 就绪（$WEB_BASE/ = 200）"

# ── 注册账号 + 配租户模型（凭据写 0600 文件，不进日志） ──────────────────────
echo "── 注册随机账号 + 配租户模型"
ml_signup "streamui"
umask 077
jq -cn --arg token "$TOK" --arg email "$ML_EMAIL" --arg password "$ML_PASSWORD" --arg tenant "$TEN" \
  '{token:$token,email:$email,password:$password,tenantId:$tenant}' >"$AUTH_FILE"
chmod 600 "$AUTH_FILE"

# ── 浏览器级验收 ────────────────────────────────────────────────────────────
echo "── 跑浏览器级验收（run_stream_ui_check.mjs）"
UI_LOG="$EVIDENCE/ui-check.log"
node "$here/run_stream_ui_check.mjs" \
  --base "$BASE" --web-base "$WEB_BASE" \
  --auth-file "$AUTH_FILE" --evidence-dir "$EVIDENCE" \
  --engine-pid-file "$PIDFILE" --engine-restart-cmd "bash '$START_SH'" \
  --engine-cmdline-tag "-engine $HOST:$PORT" \
  --vite-pid-file "$VITE_PIDFILE" \
  --vite-restart-cmd "bash '$VITE_START_SH'" \
  --vite-restart-nows-cmd "bash '$VITE_START_NOWS_SH'" \
  --lease-wait "$LEASE_WAIT" --timeout "$UI_TIMEOUT" 2>&1 | tee "$UI_LOG"
UI_RC=${PIPESTATUS[0]}

UI_SUMMARY="$(grep -E '^通过 [0-9]+ 条，失败 [0-9]+ 条$' "$UI_LOG" | tail -1)"
if grep -q '^FAIL' "$UI_LOG"; then
  echo "── 浏览器级验收有 FAIL 行（详见 $UI_LOG）" >&2
  UI_RC=1
fi
if [ "$UI_RC" -ne 0 ]; then
  echo "── 浏览器级验收未通过（退出码 $UI_RC）" >&2
fi

# ── 收尾：停引擎 + 停 Vite + 处置临时库与 workspace ──────────────────────────
echo
echo "── 收尾"
stop_vite
stop_engine
rm -f "$AUTH_FILE"
still_up=0
for p in "$PORT" "$WPORT"; do
  if command -v lsof >/dev/null 2>&1 && lsof -nP -iTCP:"$p" -sTCP:LISTEN >/dev/null 2>&1; then
    still_up=1
    echo "   端口 $p 还在监听" >&2
  fi
done
if [ "$F" -eq 0 ] && [ "$UI_RC" -eq 0 ] && [ "$KEEP" != "1" ] && [ "$still_up" -eq 0 ]; then
  if "$DROPDB" -h "$PG_HOST" -p "$PG_PORT" --if-exists --force "$PG_DB" >/dev/null 2>&1; then
    echo "   处置：成功 → 删隔离库 $PG_DB 与引擎二进制；证据（逐场日志/截图）留在 $EVIDENCE，凭据与 workspace 已删"
  else
    echo "   处置：成功 → 删隔离库 $PG_DB 失败（库仍在），证据留在 $EVIDENCE"
  fi
  rm -rf "$WS"
  rm -f "$BIN" "$START_SH" "$VITE_START_SH" "$VITE_START_NOWS_SH" "$VITE_NOWS_CONFIG"
elif [ "$still_up" -eq 1 ]; then
  echo "   处置：端口还在监听（进程没停干净）→ 不动隔离库 $PG_DB，临时目录 $RUN_DIR 保留供排查"
else
  echo "   处置：保留隔离库 $PG_DB 与临时目录 $RUN_DIR（引擎日志 + 浏览器证据）供排查"
fi
DISPOSED=1

echo "═══ 浏览器级验收：${UI_SUMMARY:-没有输出汇总行} ═══"
exit $(( UI_RC == 0 ? 0 : 1 ))
