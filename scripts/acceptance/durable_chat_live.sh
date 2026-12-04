#!/usr/bin/env bash
# durable 最小一场：不拨 Postgres / Redis，在非主分支端口上完成一轮聊天，
# 再 kill -9，确认重启后不会自己跑完，原 user 行还在，resume 能收口。
# 首场 complete run 之后还会在保留窗内挂一次 GET /api/runs/<id>/stream 做存量重放
# （首块 start、末块 terminal、id 严格 +1、terminal 后零字节），并与 frames 拉路对账
# ——doc/31 §11.3(c)：durable 的 HTTP 流路要有活体验证。
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
ENGINE_DIR="$ROOT/yk-tako-eino"
BASE="${TAKO_BASE:-http://127.0.0.1:8971}"
ENV_FILE="${TAKO_ENV:-$ENGINE_DIR/.env}"
WORK="${TAKO_STATE:-$ROOT/tmp/106-durable-live}"
STATE="${WORK}/state/tako.db"
WS="${TAKO_WORKSPACE:-$WORK/workspace}"
LOG="$WORK/engine.log"
PIDFILE="$WORK/engine.pid"

case "$BASE" in
  *://127.0.0.1:8901|*://localhost:8901|*:8901|/*:8901)
    echo "拒绝使用主分支端口 8901。把 TAKO_BASE 指到别的端口。" >&2
    exit 2
    ;;
esac

ADDR="${BASE#http://}"
ADDR="${ADDR#https://}"
ADDR="${ADDR%%/*}"

if [[ ! -f "$ENV_FILE" ]]; then
  echo "找不到 $ENV_FILE" >&2
  exit 2
fi

mkdir -p "$(dirname "$STATE")" "$WS"
rm -f "$STATE" "$STATE-wal" "$STATE-shm" "$STATE.lock"

PATH="${HOME}/sdk/go1.27.0/bin:${PATH}"
BIN="$WORK/yktako"
echo "build $BIN"
(cd "$ENGINE_DIR" && go build -o "$BIN" ./cmd/yktako)

start_engine() {
  : >"$LOG"
  (
    cd "$ENGINE_DIR"
    export TAKO_PG_DSN='host=127.0.0.1 port=1 user=durable dbname=durable sslmode=disable'
    export TAKO_DURABLE_EMAIL="${TAKO_DURABLE_EMAIL:-durable-live@example.com}"
    export TAKO_DURABLE_PASSWORD="${TAKO_DURABLE_PASSWORD:-durable-live-pass}"
    # 这份密钥只签本机 SQLite 上的登录，不读取、不复用 8901 那个进程的密钥。
    export TAKO_JWT_SECRET='durable-live-only-jwt-secret-32bytes'
    exec "$BIN" -durable \
      -engine "$ADDR" \
      -state "$STATE" \
      -workspace "$WS" \
      -pg "$TAKO_PG_DSN" \
      -redis 127.0.0.1:1 \
      -lease-ttl 5s \
      -lease-renew 2s
  ) >>"$LOG" 2>&1 &
  echo $! >"$PIDFILE"
  for _ in $(seq 1 60); do
    if curl -sf -o /dev/null "$BASE/api/auth/login" 2>/dev/null; then
      : # login without body is 400, curl -f fails. Don't use -f.
    fi
    if grep -q "engine listening on" "$LOG" 2>/dev/null; then
      return 0
    fi
    if ! kill -0 "$(cat "$PIDFILE")" 2>/dev/null; then
      echo "引擎退出了。日志：" >&2
      tail -80 "$LOG" >&2
      exit 1
    fi
    sleep 0.5
  done
  echo "引擎 30 秒内没有开始监听。日志：" >&2
  tail -80 "$LOG" >&2
  exit 1
}

stop_engine() {
  if [[ -f "$PIDFILE" ]]; then
    local pid
    pid="$(cat "$PIDFILE")"
    if kill -0 "$pid" 2>/dev/null; then
      kill "$pid" 2>/dev/null || true
      for _ in $(seq 1 20); do
        kill -0 "$pid" 2>/dev/null || break
        sleep 0.2
      done
      kill -9 "$pid" 2>/dev/null || true
    fi
    rm -f "$PIDFILE"
  fi
}

trap stop_engine EXIT

start_engine
if ! grep -q "postgres and redis are not dialed" "$LOG"; then
  echo "启动日志没有写明未拨 Postgres/Redis" >&2
  tail -40 "$LOG" >&2
  exit 1
fi

EMAIL="${TAKO_DURABLE_EMAIL:-durable-live@example.com}"
PASSWORD="${TAKO_DURABLE_PASSWORD:-durable-live-pass}"

python3 - "$BASE" "$EMAIL" "$PASSWORD" <<'PY'
import json, sys, time, urllib.request, urllib.error
base, email, password = sys.argv[1:]

def call(method, path, body=None, token=None, ok=(200,)):
    data = None if body is None else json.dumps(body).encode()
    req = urllib.request.Request(base + path, data=data, method=method)
    req.add_header("Content-Type", "application/json")
    if token:
        req.add_header("Authorization", "Bearer " + token)
    try:
        with urllib.request.urlopen(req, timeout=30) as resp:
            raw = resp.read()
            code = resp.status
    except urllib.error.HTTPError as e:
        raw = e.read()
        code = e.code
    parsed = json.loads(raw.decode() or "null")
    if code not in ok:
        raise SystemExit(f"{method} {path} -> {code} {raw[:500]!r}")
    return code, parsed

def login():
    _, body = call("POST", "/api/auth/login", {"identifier": email, "password": password})
    if body.get("code") != 0 or not body.get("data", {}).get("accessToken"):
        raise SystemExit(f"login envelope {body}")
    return body["data"]["accessToken"]

# 不该挂上的路由保持 404，不发明新的业务码。
for path, method in (("/api/auth/signup", "POST"), ("/api/dev/reset", "DELETE")):
    req = urllib.request.Request(base + path, data=b"{}", method=method)
    req.add_header("Content-Type", "application/json")
    try:
        with urllib.request.urlopen(req, timeout=10) as resp:
            raise SystemExit(f"{method} {path} should be 404, got {resp.status}")
    except urllib.error.HTTPError as e:
        if e.code != 404:
            raise SystemExit(f"{method} {path} -> {e.code}")

token = login()
_, created = call("POST", "/api/runs", {
    "text": "用一句话打个招呼，不要调用工具。",
    "messageId": "m_live_1",
    "executionMode": "agent",
}, token, ok=(202,))
if created.get("code") != 0:
    raise SystemExit(f"post run {created}")
session_id = created["data"]["sessionId"]
run_id = created["data"]["runId"]
print(f"session {session_id} run {run_id}", flush=True)

terminal = {"complete", "error", "stopped"}
status = ""
deadline = time.time() + 240
while time.time() < deadline:
    _, body = call("GET", f"/api/runs/{run_id}", token=token)
    status = body["data"]["status"]
    if status in terminal:
        break
    time.sleep(1)
else:
    raise SystemExit(f"run stayed {status}")
print(f"status {status}", flush=True)

_, log = call("GET", f"/api/sessions/{session_id}/log", token=token)
roles = [row.get("role") for row in log["data"]["rows"]]
if "user" not in roles or "assistant" not in roles:
    raise SystemExit(f"log roles {roles} body {json.dumps(log)[:800]}")
for row in log["data"]["rows"]:
    if row.get("role") == "assistant" and str(row.get("text") or "").startswith("ChatModelAgent"):
        raise SystemExit(f"engine failed the run: {row.get('text')[:500]}")
user_text = next(row.get("text") for row in log["data"]["rows"] if row.get("role") == "user")
print("log has user and assistant", flush=True)

# —— 首场 complete run 的流重放（doc/31 §11.3(c)）——
# durableFinish 把本场全部帧的 expires_at 统一推到 now+ttl，所以此刻 runlive 还在保留窗内：
# 挂一次 GET /stream 把存量帧读完，断言首块 start、末块 terminal、id 从 1 起严格 +1 无重复、
# terminal 之后零字节、服务端正常关连接；再与「拉路按 nextOffset 翻页拉全」的结果对账。
# 积压超过单批上限 W 的回归由 Go 的 TestDurableRunStreamBacklogBeyondBatch 覆盖，
# 这里验的是 durable 的 HTTP 流路本身（SQLite durable_live_frames）。
import http.client

MAX_STREAM_BYTES = 4 * 1024 * 1024
host_port = base.split("://", 1)[1].split("/", 1)[0]
host, _, port = host_port.partition(":")
conn = http.client.HTTPConnection(host, int(port or 80), timeout=60)
conn.request("GET", f"/api/runs/{run_id}/stream", headers={
    "Authorization": "Bearer " + token,
    "Accept": "text/event-stream",
})
resp = conn.getresponse()
ctype = (resp.getheader("Content-Type") or "").split(";")[0].strip()
if resp.status != 200:
    raise SystemExit(f"stream status {resp.status}")
if ctype != "text/event-stream":
    raise SystemExit(f"stream content-type {ctype!r}")

buf = b""
total = 0
while True:
    chunk = resp.read1(65536)
    if not chunk:
        break  # 服务端正常关连接（EOF）
    total += len(chunk)
    if total > MAX_STREAM_BYTES:
        raise SystemExit(f"stream exceeded {MAX_STREAM_BYTES} bytes without closing")
    buf += chunk
conn.close()

blocks = [b for b in buf.split(b"\n\n") if b.strip()]
parsed = []
for blk in blocks:
    ev, bid, data_lines = None, None, []
    for line in blk.decode().split("\n"):
        if line.startswith(":"):
            continue  # `: ping` 心跳
        field, _, value = line.partition(":")
        value = value[1:] if value.startswith(" ") else value
        if field == "id":
            bid = int(value)
        elif field == "event":
            ev = value
        elif field == "data":
            data_lines.append(value)
    parsed.append({"event": ev, "id": bid, "frame": json.loads("\n".join(data_lines)) if ev == "frame" else None})

if any(p["event"] == "gone" for p in parsed):
    raise SystemExit("stream returned gone for a completed run still inside its retention window")
frames = [p for p in parsed if p["event"] == "frame"]
if not frames:
    raise SystemExit(f"stream had no frame blocks: {buf[:400]!r}")
if frames[0]["frame"].get("kind") != "start":
    raise SystemExit(f"first stream block kind {frames[0]['frame'].get('kind')!r}")
last = parsed[-1]
if last["event"] != "frame" or (last["frame"] or {}).get("kind") != "terminal":
    raise SystemExit(f"last stream block is not a terminal frame: {last}")
ids = [p["id"] for p in frames]
if ids != list(range(1, len(ids) + 1)):
    raise SystemExit(f"stream ids are not strictly +1 from 1: {ids[:20]} … {ids[-5:]}")
print(f"stream replay: {len(ids)} frames, start → terminal, ids 1..{len(ids)}, server EOF", flush=True)

pulled, off = [], 0
for _ in range(200):
    _, page = call("GET", f"/api/runs/{run_id}/frames?eventOffset={off}", token=token)
    data = page["data"]
    pulled.extend(data.get("frames") or [])
    nxt = data.get("nextOffset") or 0
    if nxt == off:
        break
    off = nxt
else:
    raise SystemExit("frames endpoint never stopped advancing")
if len(pulled) != len(ids):
    raise SystemExit(f"stream {len(ids)} frames vs frames endpoint {len(pulled)}")
stream_text = "".join((p["frame"] or {}).get("text") or "" for p in frames if (p["frame"] or {}).get("kind") == "delta")
pulled_text = "".join(f.get("text") or "" for f in pulled if f.get("kind") == "delta")
if stream_text != pulled_text:
    raise SystemExit("stream delta text differs from frames endpoint delta text")
if (pulled[-1].get("kind") if pulled else None) != "terminal":
    raise SystemExit(f"frames endpoint last kind {(pulled[-1].get('kind') if pulled else None)!r}")
print(f"stream replay matches frames endpoint ({len(pulled)} frames)", flush=True)

# 第二场：看到至少一帧就 kill -9。由外壳接着做。
open("/tmp/durable_live_ids.json", "w").write(json.dumps({
    "sessionId": session_id, "userText": user_text, "base": base,
}))
_, created2 = call("POST", "/api/runs", {
    "sessionId": session_id,
    "text": "再说一句，不要调用工具。",
    "messageId": "m_live_2",
    "executionMode": "agent",
}, token, ok=(202,))
run2 = created2["data"]["runId"]
seen = False
deadline = time.time() + 60
while time.time() < deadline:
    _, frames = call("GET", f"/api/runs/{run2}/frames?eventOffset=0", token=token)
    if frames["data"].get("frames"):
        seen = True
        break
    time.sleep(0.3)
if not seen:
    raise SystemExit("no frame before kill")
open("/tmp/durable_live_ids.json", "w").write(json.dumps({
    "sessionId": session_id, "runId": run2, "userText": user_text, "base": base,
}))
print(f"frame seen on {run2}", flush=True)
PY

PID="$(cat "$PIDFILE")"
kill -9 "$PID" || true
# 等内核放开文件锁。
for _ in $(seq 1 50); do
  kill -0 "$PID" 2>/dev/null || break
  sleep 0.1
done
rm -f "$PIDFILE"

start_engine
# 租约 5 秒。重启后这段时间里不该自己变成 complete。
sleep 6

python3 - "$BASE" "$EMAIL" "$PASSWORD" <<'PY'
import json, sys, time, urllib.request, urllib.error
base, email, password = sys.argv[1:]
ids = json.load(open("/tmp/durable_live_ids.json"))

def call(method, path, body=None, token=None, ok=(200,)):
    data = None if body is None else json.dumps(body).encode()
    req = urllib.request.Request(base + path, data=data, method=method)
    req.add_header("Content-Type", "application/json")
    if token:
        req.add_header("Authorization", "Bearer " + token)
    try:
        with urllib.request.urlopen(req, timeout=30) as resp:
            raw = resp.read()
            code = resp.status
    except urllib.error.HTTPError as e:
        raw = e.read()
        code = e.code
    parsed = json.loads(raw.decode() or "null")
    if code not in ok:
        raise SystemExit(f"{method} {path} -> {code} {raw[:800]!r}")
    return parsed

def login():
    body = call("POST", "/api/auth/login", {"identifier": email, "password": password})
    if body.get("code") != 0:
        raise SystemExit(f"login {body}")
    return body["data"]["accessToken"]

token = login()
body = call("GET", f"/api/runs/{ids['runId']}", token=token)
status = body["data"]["status"]
print(f"after restart {status}", flush=True)
if status == "complete":
    raise SystemExit("restart completed the run by itself")
if status not in {"interrupted", "running"}:
    raise SystemExit(f"unexpected status {status}")

# 租约已过就该是 interrupted。running 说明租约还在，再等一轮。
deadline = time.time() + 20
while status == "running" and time.time() < deadline:
    time.sleep(1)
    body = call("GET", f"/api/runs/{ids['runId']}", token=token)
    status = body["data"]["status"]
if status != "interrupted":
    raise SystemExit(f"want interrupted before resume, got {status}")

resumed = call("POST", f"/api/runs/{ids['runId']}/resume", {}, token, ok=(200, 202))
if resumed.get("code") != 0:
    raise SystemExit(f"resume {resumed}")
print(f"resume {resumed['data']}", flush=True)

terminal = {"complete", "error", "stopped"}
deadline = time.time() + 240
while time.time() < deadline:
    body = call("GET", f"/api/runs/{ids['runId']}", token=token)
    status = body["data"]["status"]
    if status in terminal:
        break
    time.sleep(1)
else:
    raise SystemExit(f"resumed run stayed {status}")
print(f"resumed status {status}", flush=True)

log = call("GET", f"/api/sessions/{ids['sessionId']}/log", token=token)
texts = [row.get("text") for row in log["data"]["rows"] if row.get("role") == "user"]
if ids["userText"] not in texts:
    raise SystemExit(f"user row missing: {texts}")
print("previous user row still present", flush=True)
PY

echo "durable live ok"
