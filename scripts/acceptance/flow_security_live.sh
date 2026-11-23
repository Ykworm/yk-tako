#!/usr/bin/env bash
# flow_security_live.sh — Flow 安全与资源边界活体（施工包 §11.1/§11.1a/§14.2-12）。
#
# 自起停一台隔离引擎（独立端口 + 独立 Redis db），用 **SQL 夹具** 直接落 Flow 行，
# 让真实 scheduler/driver/runner/监督进程跑起来——不依赖模型是否愿意生成恶意脚本。
#
# macOS 实测项：
#   1) QuickJS 客体内 process/require/fetch/Date/eval 不可达（脚本 typeof 探针，PG 断言）；
#   2) 纯 CPU 死循环 ≥10s：CPU 时间增量与占空比（监督进程 SIGSTOP/SIGCONT 限制），
#      与无监督 control 对比，容差单列；
#   3) 用户 stop 杀 runner 进程组并收口 stopped；
#   4) seatbelt 探针（项目/.env/引擎仓库/HOME/.ssh/宿主写/网络）由
#      `go test -run TestFlowSandboxReadDeny` 实跑；
#   5) RSS 采样：低阈值引擎 + QuickJS 内存增长脚本 → 监督进程 SIGKILL 并报
#      runner_resource_exhausted；记录检测窗口与峰值。
#
# Linux cgroup 段：代码路径已交付（internal/flowsup），本机不是 Linux，未在本机验证。
set -euo pipefail
cd "$(dirname "$0")"
source ./flow_live_lib.sh
ml_need_dsn

PORT=${TAKO_FLOW_SECURITY_PORT:-8956}
ENGINE_BIN=/tmp/yktako-flow-security
REPO_ROOT="$(cd ../.. && pwd)"
SEC_REDIS=${TAKO_FLOW_SECURITY_REDIS:-redis://127.0.0.1:6390/14}
SEC_WS="$REPO_ROOT/tmp/workspace-security"

cleanup(){ [ -n "${EPID:-}" ] && kill -9 "$EPID" 2>/dev/null || true; pkill -9 -f "$ENGINE_BIN" 2>/dev/null || true; }
trap cleanup EXIT
# 清掉上一轮可能残留的 runner（否则 CPU 采样可能量到未受限的孤儿进程）。
pkill -9 -f "runner.mjs" 2>/dev/null || true

echo "═══ 1) 构建引擎 + 起隔离实例（端口 ${PORT}） ═══"
( cd "$REPO_ROOT/yk-tako-eino" && PATH="$HOME/sdk/go1.27.0/bin:$PATH" go build -o "$ENGINE_BIN" ./cmd/yktako )
mkdir -p "$SEC_WS"
set -a; [ -f "$REPO_ROOT/yk-tako-eino/.env" ] && source "$REPO_ROOT/yk-tako-eino/.env"; set +a
start_engine(){
  env TAKO_JWT_SECRET='dev-only-jwt-secret-change-me-32bytes' \
      TAKO_DATA_KEY='data-key-aaaaaaaaaaaaaaaaaaaaaaaa32' \
      TAKO_MEMORY_MODE=markdown ${EXTRA_ENV:-} \
      nohup "$ENGINE_BIN" -engine "127.0.0.1:$PORT" \
        -flow-runner "$REPO_ROOT/yk-tako-eino/flow-runner/runner.mjs" \
        -pg "$TAKO_PG_DSN" -redis "$SEC_REDIS" -workspace "$SEC_WS" \
        -flow-interval 1s > /tmp/flow-security-engine.log 2>&1 &
  EPID=$!
  for i in $(seq 1 40); do
    curl -s -o /dev/null "http://127.0.0.1:$PORT/api/sessions" && return 0
    sleep 1
  done
  echo "引擎没起来" >&2; tail -20 /tmp/flow-security-engine.log >&2; exit 2
}
start_engine
export B="http://127.0.0.1:$PORT"

echo "═══ 2) 注册 + 建项目 + 夹具会话 ═══"
ml_signup flow
WID=$(curl -sS -X POST "$B/api/workspaces" -H "Authorization: Bearer $TOK" \
  -H 'Content-Type: application/json' -d '{"name":"flow-security"}' | jq -r '.data.workspace.id')
[ -n "$WID" ] && [ "$WID" != "null" ] || { echo "建项目失败" >&2; exit 2; }
SUFFIX="$(date +%s)_$RANDOM"
SID_FIX="s_sec_$SUFFIX"
$PSQL "$DSN" -q -c "INSERT INTO sessions (id, title, tenant_id, user_id, visibility, kind, created_at)
  VALUES ('$SID_FIX', 'sec', '$TEN', '$ML_UID', 'private', 'chat', now())"

insert_flow(){
  local fid="$1" script="$2"
  # SQL 单引号字面量：脚本里的单引号按 SQL 规则翻倍。
  local esc
  esc=$(printf '%s' "$script" | sed "s/'/''/g")
  $PSQL "$DSN" -q -c "INSERT INTO flow_runs (id, tenant_id, user_id, workspace_id, source_kind,
      source_session_id, source_run_id, create_idempotency_key, goal, status, script, args_json,
      allow_agents, agent_snapshot_json, created_at, updated_at)
    VALUES ('$fid', '$TEN', '$ML_UID', '$WID', 'flow_slash', '$SID_FIX', 'r_$fid', 'k_$fid',
      'security fixture', 'queued', '$esc', '{}', '[]', '{}', now(), now())"
}
flow_status_sql(){ $PSQL "$DSN" -tAc "SELECT status FROM flow_runs WHERE id='$1'" | tr -d '[:space:]'; }
flow_col_sql(){ $PSQL "$DSN" -tAc "SELECT $2 FROM flow_runs WHERE id='$1'" | tr -d '\n'; }

echo "═══ 3) QuickJS 客体内无宿主能力（typeof 探针，PG 断言） ═══"
FID_CAP="fl_cap_$SUFFIX"
insert_flow "$FID_CAP" 'return {p: typeof process, r: typeof require, f: typeof fetch, d: typeof Date, e: typeof eval};'
for i in $(seq 1 30); do
  ST=$(flow_status_sql "$FID_CAP"); [ "$ST" = "succeeded" ] && break; sleep 1
done
fl_assert_eq "$ST" "succeeded" "能力探针 Flow succeeded"
RES=$(flow_col_sql "$FID_CAP" "final_result")
echo "capability probe: $RES"
for key in '"p":"undefined"' '"r":"undefined"' '"f":"undefined"' '"d":"undefined"' '"e":"undefined"'; do
  printf '%s' "$RES" | grep -q "$key" || { echo "FAIL: missing $key in $RES" >&2; exit 1; }
done
echo "OK: process/require/fetch/Date/eval unreachable"

echo "═══ 4) 纯 CPU 死循环 >=10s：占空比实测（监督进程限速） ═══"
FID_CPU="fl_cpu_$SUFFIX"
insert_flow "$FID_CPU" 'while(true){}'
# 按「进程组长的父进程 = 监督进程，其环境含本 flowId」精确识别本 Flow 的 runner。
# 直接 pgrep 可能选中上一轮孤儿（未受限，duty≈1），会让占空比测量失真。
find_runner(){
  local pid pgid sup
  for pid in $(pgrep -f "runner.mjs" 2>/dev/null || true); do
    pgid=$(ps -o pgid= -p "$pid" 2>/dev/null | tr -d ' ')
    [ -n "$pgid" ] || continue
    sup=$(ps -o ppid= -p "$pgid" 2>/dev/null | tr -d ' ')
    [ -n "$sup" ] || continue
    if ps eww -p "$sup" 2>/dev/null | grep -q "fl_cpu_${SUFFIX}"; then
      RUNNER_PID=$pid; RUNNER_PGID=$pgid; return 0
    fi
  done
  return 1
}
RUNNER_PID=""; RUNNER_PGID=""
for i in $(seq 1 45); do
  find_runner && break
  sleep 1
done
[ -n "${RUNNER_PID:-}" ] || { echo "runner 没起来" >&2; tail -30 /tmp/flow-security-engine.log >&2; exit 2; }
echo "runner pid=$RUNNER_PID pgid=$RUNNER_PGID (supervised group)"
sleep 1
group_cpu(){ ps -o time= -g "$1" | awk -F: '{ if (NF==3) s+=$1*3600+$2*60+$3; else if (NF==2) s+=$1*60+$2; else s+=$1 } END { printf "%.2f", s+0 }'; }
T0=$(group_cpu "$RUNNER_PGID"); W0=$(python3 -c 'import time;print(time.time())')
sleep 10
T1=$(group_cpu "$RUNNER_PGID"); W1=$(python3 -c 'import time;print(time.time())')
WALL=$(python3 -c "print(round($W1-$W0,2))")
CPU=$(python3 -c "print(round($T1-$T0,2))")
DUTY=$(python3 -c "print(round(($T1-$T0)/($W1-$W0),3))")
echo "supervised: wall=${WALL}s cpu=${CPU}s duty=${DUTY} (target~0.25, tolerance +/-0.12)"
python3 -c "import sys; d=$DUTY; sys.exit(0 if 0.10 <= d <= 0.40 else 1)" || { echo "FAIL: supervised duty $DUTY out of [0.10,0.40]" >&2; exit 1; }

# Control：同一个 node 二进制跑纯 JS 死循环，不经监督（期望 ≈1 核）。
# 不用 runner.mjs + stdio（管道关闭会让它退出）——直接 -e 死循环，pid 就是 node。
NODE_BIN=$(command -v node)
"$NODE_BIN" --max-old-space-size=128 -e 'for(;;){}' < /dev/null > /dev/null 2>&1 &
CTRL_PID=$!
sleep 2
CTRL_CPU0=$(ps -o time= -p "$CTRL_PID" | awk -F: '{ if (NF==3) s+=$1*3600+$2*60+$3; else if (NF==2) s+=$1*60+$2; else s+=$1 } END { printf "%.2f", s+0 }')
CW0=$(python3 -c 'import time;print(time.time())')
sleep 5
CTRL_CPU1=$(ps -o time= -p "$CTRL_PID" | awk -F: '{ if (NF==3) s+=$1*3600+$2*60+$3; else if (NF==2) s+=$1*60+$2; else s+=$1 } END { printf "%.2f", s+0 }')
CW1=$(python3 -c 'import time;print(time.time())')
CTRL_DUTY=$(python3 -c "print(round(($CTRL_CPU1-$CTRL_CPU0)/($CW1-$CW0),3))")
echo "control(no supervisor): duty=${CTRL_DUTY} (expect >=0.70)"
kill -9 "$CTRL_PID" 2>/dev/null || true
python3 -c "import sys; sys.exit(0 if $CTRL_DUTY >= 0.70 else 1)" || { echo "FAIL: control duty $CTRL_DUTY < 0.70" >&2; exit 1; }

echo "═══ 5) 用户 stop：杀 runner 进程组并收口 stopped ═══"
RESP=$(curl -sS -X POST "$B/api/flows/$FID_CPU/stop" -H "Authorization: Bearer $TOK")
echo "stop: $(printf '%s' "$RESP" | jq -c '.data')"
for i in $(seq 1 40); do
  ST=$(flow_status_sql "$FID_CPU"); [ "$ST" = "stopped" ] && break; sleep 1
done
fl_assert_eq "$ST" "stopped" "死循环 Flow 收口 stopped"
sleep 1
if ps -o pgid= -p "$RUNNER_PID" >/dev/null 2>&1; then
  PG=$(ps -o pgid= -p "$RUNNER_PID" | tr -d ' ')
  [ "$PG" = "$RUNNER_PGID" ] && { echo "FAIL: runner pid $RUNNER_PID alive after stop" >&2; exit 1; }
fi
echo "OK: runner process group terminated"

echo "═══ 6) seatbelt 探针（go test 实跑：项目/.env/HOME/宿主写/网络） ═══"
( cd "$REPO_ROOT/yk-tako-eino" && PATH="$HOME/sdk/go1.27.0/bin:$PATH" go test -run TestFlowSandboxReadDeny -count=1 ./internal/runengine )
echo "OK: seatbelt probes passed"

echo "═══ 7) RSS 采样：低阈值 + QuickJS 内存增长 → 监督进程 SIGKILL ═══"
kill -9 "$EPID" 2>/dev/null || true; sleep 2
EXTRA_ENV="TAKO_FLOW_RSS_LIMIT=1073741824" start_engine
FID_BASE="fl_rssbase_$SUFFIX"
insert_flow "$FID_BASE" 'await new Promise(function(){});'
for i in $(seq 1 30); do
  RP=$(pgrep -f "runner.mjs" | head -1 || true); [ -n "${RP:-}" ] && break; sleep 1
done
[ -n "${RP:-}" ] || { echo "基线 runner 没起来" >&2; exit 2; }
RPG=$(ps -o pgid= -p "$RP" | tr -d ' ')
sleep 2
BASE_RSS=$(ps -o rss= -g "$RPG" | awk '{s+=$1} END{print s*1024}')
echo "baseline runner group RSS=$BASE_RSS bytes"
LIMIT=$((BASE_RSS + 24*1024*1024))
echo "RSS limit for test = $LIMIT bytes (baseline + 24MiB)"

kill -9 "$EPID" 2>/dev/null || true; sleep 2
EXTRA_ENV="TAKO_FLOW_RSS_LIMIT=$LIMIT" start_engine
FID_RSS="fl_rss_$SUFFIX"
insert_flow "$FID_RSS" 'var keep=[];for(;;){try{keep.push("x".repeat(65536));}catch(e){}}'
START_TS=$(python3 -c 'import time;print(time.time())')
for i in $(seq 1 60); do
  ST=$(flow_status_sql "$FID_RSS")
  [ "$ST" = "failed" ] && break
  sleep 1
done
fl_assert_eq "$ST" "failed" "RSS 越限后 Flow failed"
CODE=$(flow_col_sql "$FID_RSS" "error_code")
fl_assert_eq "$CODE" "runner_resource_exhausted" "资源故障码"
DETAIL=$(grep -oE "runner_resource_exhausted[: ]+rss=[0-9]+ limit=[0-9]+ peak=[0-9]+" /tmp/flow-security-engine.log | tail -1 || true)
echo "supervisor report: ${DETAIL:-none}"
ERRMSG=$(flow_col_sql "$FID_RSS" "error_message")
echo "flow error_message: $ERRMSG"
NOW_TS=$(python3 -c 'import time;print(time.time())')
DETECT=$(python3 -c "print(round($NOW_TS-$START_TS,2))")
echo "detection window (flow created -> failed) = ${DETECT}s (sampling 50ms; includes JS dispatch)"
printf '%s' "$DETAIL" | grep -q 'rss=' || { echo "FAIL: supervisor did not report RSS numbers" >&2; exit 1; }
PEAK=$(printf '%s' "$DETAIL" | sed -n 's/.*peak=\([0-9]*\).*/\1/p')
RSSVAL=$(printf '%s' "$DETAIL" | sed -n 's/.*rss=\([0-9]*\).*/\1/p')
echo "rss=${RSSVAL} peak=${PEAK} limit=${LIMIT} peak/limit=$(python3 -c "print(round($PEAK/$LIMIT,3))")"

echo "═══ 8) Linux cgroup 段（本机不是 Linux → 未在本机验证） ═══"
echo "代码路径：internal/flowsup setupCgroup（cpu.max=25000 100000 / memory.max=268435456 /"
echo "memory.swap.max=0 / pids.max=32 / memory.oom.group=1；写入后逐项读回校验，不符拒绝 Flow）。"
echo "本机 darwin：cgroup 段未执行，如实登记为未验证。"

echo "═══ flow_security_live（macOS 实测段）全部断言通过 ═══"
