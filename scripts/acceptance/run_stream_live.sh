#!/usr/bin/env bash
# run_stream_live.sh —— GET /api/runs/{id}/stream 的活体验收（doc/31 §11.3(a)）。
#
# 验的是一件具体的事：**积压帧数超过单批上限 W 时，流端点能不能走到 terminal。**
# 服务端 handler 内部每轮最多读 W 条帧（W = -batch-window）。读满一批时若不先推进游标就
# 原地重读同一批，流就会永远重复推同一批、到不了 terminal——web 前端一切到流就踩这个坑。
# 所以本脚本把 W 设成 3，投一场长回答让 run 结束时积压远超 W，再挂流核对：
#   id 严格 +1 连续、无重复、首块 start、末块 terminal、terminal 之后零字节、
#   在字节上限内收到服务端正常 EOF（不是读取器自己截断），
#   以及**流路帧数 = 拉路按 nextOffset 翻页拉全的帧数**（两条读法对账）。
#
# 纪律（对齐 doc/31 §11.3 与 scripts/acceptance/README.md）：
#   - 自起自停一台隔离引擎：独立 PG 库 + 独立 Redis db + 独立 workspace；不拿开发库当靶子。
#   - kill 只打脚本自己起的 PID（pid 文件），不 pkill、不碰别人的进程。
#   - 不调 /api/dev/reset。
#   - 所有流读取设 4 MiB 硬上限，超限立即关连接并判红；能区分「服务端正常关连接（EOF）」
#     与「读取器自己截断」——前者是绿，后者是红。
#   - 令牌只落 0600 的临时文件，不进命令行、不进输出。
#
# 参数（都有默认值，全部可覆盖）：
#   TAKO_BASE       隔离引擎地址（脚本自己起这台）  默认 http://127.0.0.1:8946
#   TAKO_ENV        取模型密钥的 .env              默认 <repo>/yk-tako-eino/.env
#   TAKO_PG_DSN     隔离库 DSN                      默认 host=127.0.0.1 port=5433 dbname=tako_run_stream sslmode=disable
#   TAKO_PG_DBNAME  隔离库名                        默认 tako_run_stream
#   TAKO_PG_HOST    PG 主机                         默认 127.0.0.1
#   TAKO_PG_PORT    PG 端口                         默认 5433
#   TAKO_REDIS_URL  Redis 基址                      默认 redis://127.0.0.1:6390
#   TAKO_REDIS_DB   隔离 Redis db 序号              默认 13
#   TAKO_PGBIN      postgres 客户端目录（含 createdb/psql/dropdb）
#                   默认 $HOME/dev/ykcode/learn-golang/otel-ch-native/bin/postgres/bin
#   TAKO_PSQL       psql 可执行文件                  默认 <TAKO_PGBIN>/psql
#   TAKO_RUN_DIR    临时目录（引擎二进制/日志/workspace/令牌/原始字节）
#                   默认 <repo>/tmp/run-stream-live
#   TAKO_BATCH_W    流端点单批上限 W                默认 3
#   TAKO_MAX_BYTES  流读取硬上限（字节）            默认 4194304（4 MiB）
#   TAKO_READ_TIMEOUT 单次流读取的墙钟上限（秒）    默认 60（只兜底，体积上限才是硬上限）
#   TAKO_KEEP       置 1 时保留隔离库与临时目录     默认：成功删库、失败保留
#
# 用法：
#   LC_ALL=C bash scripts/acceptance/run_stream_live.sh
set -o pipefail
export LC_ALL=C

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
ROOT="$(cd "$here/../.." && pwd)"
ENGINE_DIR="$ROOT/yk-tako-eino"

# ── 参数 ─────────────────────────────────────────────────────────────────────
BASE="${TAKO_BASE:-http://127.0.0.1:8946}"
ENV_FILE="${TAKO_ENV:-$ENGINE_DIR/.env}"
PGBIN="${TAKO_PGBIN:-$HOME/dev/ykcode/learn-golang/otel-ch-native/bin/postgres/bin}"
PSQL="${TAKO_PSQL:-$PGBIN/psql}"
CREATEDB="${TAKO_CREATEDB:-$PGBIN/createdb}"
DROPDB="${TAKO_DROPDB:-$PGBIN/dropdb}"
PG_DB="${TAKO_PG_DBNAME:-tako_run_stream}"
if [ -n "${TAKO_PG_DSN:-}" ]; then
  DSN="$TAKO_PG_DSN"
else
  DSN="host=${TAKO_PG_HOST:-127.0.0.1} port=${TAKO_PG_PORT:-5433} dbname=$PG_DB sslmode=disable"
fi
# DSN 是真源，库名/主机/端口从它解析出来（createdb/psql/dropdb 用）。
dsn_kv(){ printf '%s' "$DSN" | tr ' ' '\n' | sed -n "s/^$1=//p" | head -1; }
PG_HOST="$(dsn_kv host)"; PG_HOST="${PG_HOST:-127.0.0.1}"
PG_PORT="$(dsn_kv port)"; PG_PORT="${PG_PORT:-5433}"
PG_DB="$(dsn_kv dbname)"; PG_DB="${PG_DB:-tako_run_stream}"
REDIS_URL="${TAKO_REDIS_URL:-redis://127.0.0.1:6390}/${TAKO_REDIS_DB:-13}"
RUN_DIR="${TAKO_RUN_DIR:-$ROOT/tmp/run-stream-live}"
WS="$RUN_DIR/workspace"
LOG="$RUN_DIR/engine.log"
PIDFILE="$RUN_DIR/engine.pid"
BIN="$RUN_DIR/yktako-run-stream"
TOKEN_FILE="$RUN_DIR/token.env"
BATCH_W="${TAKO_BATCH_W:-3}"
MAX_BYTES="${TAKO_MAX_BYTES:-4194304}"
READ_TIMEOUT="${TAKO_READ_TIMEOUT:-60}"
KEEP="${TAKO_KEEP:-0}"

ADDR="${BASE#http://}"; ADDR="${ADDR#https://}"; ADDR="${ADDR%%/*}"
case "$ADDR" in
  *:*) HOST="${ADDR%%:*}"; PORT="${ADDR##*:}";;
  *) echo "TAKO_BASE 要带端口（如 http://127.0.0.1:8946）" >&2; exit 2;;
esac

# ── 安全栏：别拿别人的端口与开发库当靶子 ─────────────────────────────────────
case ":$PORT:" in
  *:8901:*) echo "拒绝使用 8901（用户的开发引擎端口）" >&2; exit 2;;
esac
if [ "$PG_DB" = "tako" ]; then
  echo "拒绝拿开发库 tako 当靶子（换 TAKO_PG_DBNAME / TAKO_PG_DSN）" >&2
  exit 2
fi
if command -v lsof >/dev/null 2>&1 && lsof -nP -iTCP:"$PORT" -sTCP:LISTEN >/dev/null 2>&1; then
  echo "端口 $PORT 已被占用——不碰它，换一个（TAKO_BASE）" >&2
  exit 2
fi
if [ ! -f "$ENV_FILE" ]; then
  echo "找不到 $ENV_FILE（用 TAKO_ENV 指定取模型密钥的 .env）" >&2
  exit 2
fi

mkdir -p "$RUN_DIR" "$WS"

# ── 计数与断言（沿用 memory_live_lib.sh 的 ok/no/eq 风格） ───────────────────
export TAKO_BASE="$BASE"
export TAKO_ENV="$ENV_FILE"
export TAKO_PG_DSN="$DSN"
export TAKO_PSQL="$PSQL"
# shellcheck disable=SC1091
source "$here/memory_live_lib.sh"

# ── 引擎：自起自停，只打自己的 PID ───────────────────────────────────────────
DISPOSED=0
stop_engine(){
  [ -f "$PIDFILE" ] || return 0
  local pid cmdline
  pid="$(cat "$PIDFILE")"
  cmdline="$(ps -p "$pid" -o command= 2>/dev/null)"
  # 认自己的引擎要看命令行里的 **ASCII 段**（-engine 地址 + 二进制名），
  # 不能拿整条路径比：LC_ALL=C 下 ps 会把非 ASCII 路径转义成 M-eM-^I…，
  # 拿原路径去 case 匹配必然落空（踩过一次，结果是引擎没被停掉）。
  case "$cmdline" in
    *"-engine $HOST:$PORT"*) : ;;
    *) echo "   pid $pid 的命令行不是本脚本的引擎（$(printf '%s' "$cmdline" | cut -c1-160)），不打断它" >&2
       rm -f "$PIDFILE"; return 0;;
  esac
  if kill -0 "$pid" 2>/dev/null; then
    kill "$pid" 2>/dev/null || true
    for _ in $(seq 1 40); do kill -0 "$pid" 2>/dev/null || break; sleep 0.25; done
    kill -9 "$pid" 2>/dev/null || true
    echo "── 隔离引擎已停（PID $pid）"
  fi
  rm -f "$PIDFILE"
}
on_exit(){
  stop_engine
  if [ "$DISPOSED" -eq 0 ]; then
    echo "   处置：脚本提前退出 → 隔离库 $PG_DB 与临时目录 $RUN_DIR 保留供排查" >&2
  fi
}
trap on_exit EXIT

# ── 隔离库 ───────────────────────────────────────────────────────────────────
# 判存在要用「查 pg_database」而不是 `psql -l` 的输出——后者带库体积列，
# 里面有数字就会把「不存在」误判成「存在」（踩过一次）。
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

echo "── 起隔离引擎：$BASE  W=$BATCH_W  pg=$PG_DB  redis=$REDIS_URL"
: >"$LOG"
(
  cd "$ENGINE_DIR" || exit 1
  export TAKO_JWT_SECRET='dev-only-jwt-secret-change-me-32bytes'
  export TAKO_DATA_KEY='data-key-aaaaaaaaaaaaaaaaaaaaaaaa32'
  exec "$BIN" -engine "$HOST:$PORT" -batch-window "$BATCH_W" \
    -pg "$DSN" -redis "$REDIS_URL" -workspace "$WS"
) >>"$LOG" 2>&1 &
echo $! >"$PIDFILE"

engine_code=000
for _ in $(seq 1 60); do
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

# ── 有界流读取器：4 MiB 硬上限 + 区分服务端 EOF 与读取器截断 ──────────────────
# 用法：rs_read_stream <tag> <runId> [lastEventId] → stdout 一行 JSON 摘要
rs_read_stream(){
  local tag="$1" run_id="$2" lei="${3:-}"
  local out="$RUN_DIR/stream-$tag.sse"
  python3 - "$BASE" "$run_id" "$TOKEN_FILE" "$out" "$MAX_BYTES" "$lei" "$READ_TIMEOUT" <<'PY'
import http.client, json, re, socket, sys
from urllib.parse import urlsplit

base, run_id, token_file, out_path, max_bytes, last_event_id, timeout = sys.argv[1:8]
max_bytes = int(max_bytes)
timeout = float(timeout)

tok = ""
try:
    with open(token_file, encoding="utf-8") as fh:
        for line in fh:
            if line.startswith("TOK="):
                tok = line.strip().split("=", 1)[1]
except OSError:
    pass
if not tok:
    print(json.dumps({"error": "token_file_without_TOK"}))
    sys.exit(2)

u = urlsplit(base)
conn = http.client.HTTPConnection(u.hostname, u.port or 80, timeout=timeout)
headers = {"Authorization": "Bearer " + tok, "Accept": "text/event-stream"}
if last_event_id:
    headers["Last-Event-ID"] = last_event_id

buf = bytearray()
status = 0
ctype = ""
eof = False           # True = 读到服务端正常结束的响应体（服务端自己收流），不是读取器截断
truncated_by = None   # "bytes" | "timeout" | "error:xxx" | None
err = ""
resp = None
try:
    conn.request("GET", "/api/runs/%s/stream" % run_id, headers=headers)
    resp = conn.getresponse()
    status = resp.status
    ctype = resp.getheader("Content-Type", "") or ""
    while True:
        # read1：socket 缓冲里有多少拿多少，不为凑满 size 而阻塞——逐块到达语义与流一致。
        chunk = resp.read1(65536)
        if not chunk:
            eof = True
            break
        if len(buf) + len(chunk) >= max_bytes:
            room = max_bytes - len(buf)
            if room > 0:
                buf += chunk[:room]
            truncated_by = "bytes"   # 体积上限触顶：立刻关连接
            break
        buf += chunk
except socket.timeout:
    truncated_by = "timeout"
except Exception as exc:
    truncated_by = "error"
    err = type(exc).__name__ + ":" + str(exc)[:120]
finally:
    try:
        if resp is not None:
            resp.close()
    except Exception:
        pass
    try:
        conn.close()
    except Exception:
        pass

raw = bytes(buf)
with open(out_path, "wb") as fh:
    fh.write(raw)

# data: 行是帧 JSON 原文，换行在 JSON 里是转义过的 \n，所以裸 \n\n 只出现在事件块之间。
blocks = raw.split(b"\n\n")
if blocks and blocks[-1] == b"":
    blocks = blocks[:-1]
ids, kinds, events = [], [], []
for blk in blocks:
    m = re.search(rb"(?m)^id: (\d+)", blk)
    e = re.search(rb"(?m)^event: (\S+)", blk)
    d = re.search(rb"(?m)^data: (.*)$", blk)
    ids.append(int(m.group(1)) if m else None)
    events.append(e.group(1).decode("utf-8", "replace") if e else "")
    kind = None
    if d:
        try:
            kind = json.loads(d.group(1).decode("utf-8", "replace")).get("kind")
        except ValueError:
            kind = "<bad-json>"
    kinds.append(kind)

int_ids = [i for i in ids if isinstance(i, int)]
strict = all(int_ids[i + 1] == int_ids[i] + 1 for i in range(len(int_ids) - 1))
seen = set()
dups = set()
for i in int_ids:
    if i in seen:
        dups.add(i)
    seen.add(i)

# terminal 事件块结尾在原始字节里的位置 → 它之后还剩几个字节（期望 0）。
after_terminal = -1
tidx = raw.find(b'"kind":"terminal"')
if tidx >= 0:
    end = raw.find(b"\n\n", tidx)
    if end >= 0:
        after_terminal = len(raw) - (end + 2)

summary = {
    "run_id": run_id,
    "last_event_id": last_event_id,
    "http_status": status,
    "content_type": ctype,
    "max_bytes": max_bytes,
    "bytes": len(raw),
    "blocks": len(blocks),
    "frame_blocks": sum(1 for e in events if e == "frame"),
    "comment_blocks": sum(1 for e in events if e == ""),
    "ids_head": int_ids[:5],
    "ids_tail": int_ids[-5:],
    "first_id": int_ids[0] if int_ids else None,
    "last_id": int_ids[-1] if int_ids else None,
    "ids_strict_plus1": strict,
    "duplicate_ids": sorted(dups),
    "first_kind": kinds[0] if kinds else None,
    "last_kind": kinds[-1] if kinds else None,
    "events_head": events[:3],
    "events_tail": events[-3:],
    "server_closed_connection": eof,
    "truncated_by": truncated_by,
    "error": err,
    "body_is_exactly_gone": raw == b"event: gone\n\n",
    "bytes_after_terminal": after_terminal,
    "out": out_path,
}
print(json.dumps(summary, ensure_ascii=False))
PY
}

jget(){ printf '%s' "$1" | jq -r "$2" 2>/dev/null; }
show(){ # $1=摘要 $2=一行中文说明
  echo "   观测：$2 字节=$(jget "$1" .bytes) 事件块=$(jget "$1" .blocks) 帧块=$(jget "$1" .frame_blocks) 首id=$(jget "$1" .first_id) 末id=$(jget "$1" .last_id) 首kind=$(jget "$1" .first_kind) 末kind=$(jget "$1" .last_kind) truncated_by=$(jget "$1" .truncated_by) 服务端EOF=$(jget "$1" .server_closed_connection) terminal后字节=$(jget "$1" .bytes_after_terminal)"
}

# ── 造一场长回答 ─────────────────────────────────────────────────────────────
echo "── 注册随机账号 + 配租户模型"
ml_signup "runstream"
umask 077
printf 'TOK=%s\n' "$TOK" >"$TOKEN_FILE"
chmod 600 "$TOKEN_FILE"

echo "── 投一条要求长回答的消息"
ml_run "请写一篇约 800 字的短文，介绍长江三角洲的地理、气候与历史，分五段，不要调用任何工具，直接给出正文。"
if ! ml_wait_settled 240; then
  echo "run 没在 240 秒内结束（RID=$RID SID=$SID）" >&2
  exit 1
fi
echo "   run 已结束：RID=$RID"

# 拉路对账：按 nextOffset 翻页拉全 runlive，算出总帧数。
echo "── 拉路对账（GET /frames 按 nextOffset 翻页拉全）"
ml_frames
TOTAL=$(printf '%s' "$FRAMES" | jq -s '[.[].data.frames[]?] | length' 2>/dev/null)
PULL_LAST_KIND=$(printf '%s' "$FRAMES" | jq -sr '[.[].data.frames[]? | .kind] | .[-1] // ""' 2>/dev/null)
PULL_FIRST_KIND=$(printf '%s' "$FRAMES" | jq -sr '[.[].data.frames[]? | .kind] | .[0] // ""' 2>/dev/null)
echo "   拉路总帧数=$TOTAL 首kind=$PULL_FIRST_KIND 末kind=$PULL_LAST_KIND"

eq "拉路末帧是 terminal（run 收尾帧已入 runlive）" "terminal" "$PULL_LAST_KIND"
eq "拉路首帧是 start" "start" "$PULL_FIRST_KIND"
if [ "$TOTAL" -gt "$BATCH_W" ]; then
  ok "积压超过单批上限 W=$BATCH_W（总帧数 $TOTAL > $BATCH_W，缺陷分支进得去）"
else
  no "积压超过单批上限 W=$BATCH_W —— 实际总帧数 $TOTAL，不足以触发缺陷分支"
fi
if [ "$TOTAL" -ge $((2 * BATCH_W)) ]; then
  ok "积压至少两批（总帧数 $TOTAL ≥ 2×W=$((2 * BATCH_W))）"
else
  no "积压至少两批 —— 实际总帧数 $TOTAL < 2×W=$((2 * BATCH_W))"
fi

# ── 场景 1：金路径 ───────────────────────────────────────────────────────────
echo "── 场景 1：金路径（满 W 积压下挂流）"
S1=$(rs_read_stream gold "$RID" "")
show "$S1" "场景1"
eq "场景1 HTTP 200" "200" "$(jget "$S1" .http_status)"
eq "场景1 content-type 是 text/event-stream" "text/event-stream" "$(jget "$S1" .content_type | cut -d';' -f1)"
eq "场景1 读取器没被自己的上限截断" "null" "$(jget "$S1" .truncated_by)"
eq "场景1 收到服务端正常 EOF（服务端自己收流）" "true" "$(jget "$S1" .server_closed_connection)"
eq "场景1 首块 id = 1" "1" "$(jget "$S1" .first_id)"
eq "场景1 id 严格 +1 连续" "true" "$(jget "$S1" .ids_strict_plus1)"
eq "场景1 无重复 id" "0" "$(jget "$S1" '.duplicate_ids | length')"
eq "场景1 首块 kind = start" "start" "$(jget "$S1" .first_kind)"
eq "场景1 末块 kind = terminal" "terminal" "$(jget "$S1" .last_kind)"
eq "场景1 terminal 之后零字节" "0" "$(jget "$S1" .bytes_after_terminal)"
eq "场景1 末块 id = 拉路总帧数" "$TOTAL" "$(jget "$S1" .last_id)"
eq "场景1 流路帧数 = 拉路翻页总帧数" "$TOTAL" "$(jget "$S1" .frame_blocks)"

# ── 场景 2：续传 ─────────────────────────────────────────────────────────────
echo "── 场景 2：续传（Last-Event-ID: 2）"
S2=$(rs_read_stream resume "$RID" "2")
show "$S2" "场景2"
eq "场景2 HTTP 200" "200" "$(jget "$S2" .http_status)"
eq "场景2 首块 id = 3（从 offset 2 之后接）" "3" "$(jget "$S2" .first_id)"
eq "场景2 id 严格 +1 连续" "true" "$(jget "$S2" .ids_strict_plus1)"
eq "场景2 无重复 id" "0" "$(jget "$S2" '.duplicate_ids | length')"
eq "场景2 末块 kind = terminal" "terminal" "$(jget "$S2" .last_kind)"
eq "场景2 terminal 之后零字节" "0" "$(jget "$S2" .bytes_after_terminal)"
eq "场景2 读取器没被自己的上限截断" "null" "$(jget "$S2" .truncated_by)"
eq "场景2 收到服务端正常 EOF" "true" "$(jget "$S2" .server_closed_connection)"
eq "场景2 帧数 = 拉路总帧数 - 2" "$((TOTAL - 2))" "$(jget "$S2" .frame_blocks)"

# ── 场景 3：gone ─────────────────────────────────────────────────────────────
echo "── 场景 3：gone（不存在的 runId）"
GONE_RID="r_never_exists_$(date +%s)_$$"
S3=$(rs_read_stream gone "$GONE_RID" "")
show "$S3" "场景3"
eq "场景3 HTTP 200" "200" "$(jget "$S3" .http_status)"
eq "场景3 响应体恰好 event: gone\\n\\n" "true" "$(jget "$S3" .body_is_exactly_gone)"
eq "场景3 响应体 13 字节" "13" "$(jget "$S3" .bytes)"
eq "场景3 只有一个事件块" "1" "$(jget "$S3" .blocks)"
eq "场景3 事件名是 gone" "gone" "$(jget "$S3" '.events_head[0]')"
eq "场景3 服务端正常 EOF" "true" "$(jget "$S3" .server_closed_connection)"

# ── 收尾：停引擎 + 处置临时库与 workspace ───────────────────────────────────
echo
echo "── 收尾"
stop_engine
rm -f "$TOKEN_FILE"
still_up=0
if command -v lsof >/dev/null 2>&1 && lsof -nP -iTCP:"$PORT" -sTCP:LISTEN >/dev/null 2>&1; then
  still_up=1
fi
if [ "$F" -eq 0 ] && [ "$KEEP" != "1" ] && [ "$still_up" -eq 0 ]; then
  if "$DROPDB" -h "$PG_HOST" -p "$PG_PORT" --if-exists --force "$PG_DB" >/dev/null 2>&1; then
    echo "   处置：成功 → 删隔离库 $PG_DB 与引擎二进制；原始流字节（stream-*.sse）与引擎日志留在 $RUN_DIR（证据），令牌与 workspace 已删"
  else
    echo "   处置：成功 → 删隔离库 $PG_DB 失败（库仍在），原始流字节与引擎日志留在 $RUN_DIR"
  fi
  rm -rf "$WS"
  rm -f "$BIN"
elif [ "$still_up" -eq 1 ]; then
  echo "   处置：端口 $PORT 还在监听（引擎没停干净）→ 不动隔离库 $PG_DB，临时目录 $RUN_DIR 保留供排查"
else
  echo "   处置：保留隔离库 $PG_DB 与临时目录 $RUN_DIR（引擎日志 + 原始流字节）供排查"
fi
DISPOSED=1

ml_summary
