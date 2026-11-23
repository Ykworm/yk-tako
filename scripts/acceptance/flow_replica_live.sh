#!/usr/bin/env bash
# flow_replica_live.sh — 双副本共库活体（施工包 §13.3 / §7.3 / §9.2a）。
#
# 脚本自建引擎（共库、双端口 8958/8959、独立 Redis db），覆盖：
#   A) 双副本对同一 queued Flow 的 claim 竞争：只产生一个 driver（epoch=1、一个 owner、
#      一个受监督 runner 进程组）；
#   B) 失联与接管：SIGSTOP 拥有 driver 的副本（进程活着但不续租）→ 租约过期
#      → 读侧派生 interrupted（存活副本不自动接管）→ 显式 resume → epoch+1 由存活副本
#      领取 → 被 SIGCONT 的旧副本续约 CAS 0 行、自行退出（旧 driver 写被拒）。
#   C) kill -9 副本后的显式 resume + 恢复完成（原有场景保留）。
#
# 参数：TAKO_ENV / TAKO_PG_DSN / TAKO_PSQL；端口可用 TAKO_ENGINE_PORT_A/B 覆盖。
set -euo pipefail
cd "$(dirname "$0")"
source ./flow_live_lib.sh
ml_need_dsn

PORT_A=${TAKO_ENGINE_PORT_A:-8958}
PORT_B=${TAKO_ENGINE_PORT_B:-8959}
ENGINE_BIN=/tmp/yktako-flow-replica
REPO_ROOT="$(cd ../.. && pwd)"
REPL_REDIS=${TAKO_FLOW_REPLICA_REDIS:-redis://127.0.0.1:6390/13}
REPL_WS="$REPO_ROOT/tmp/workspace-replica"

echo "═══ 1) 构建引擎 + 起两台（共库、双端口） ═══"
( cd "$REPO_ROOT/yk-tako-eino" && PATH="$HOME/sdk/go1.27.0/bin:$PATH" go build -o "$ENGINE_BIN" ./cmd/yktako )
mkdir -p "$REPL_WS"
set -a; [ -f "$REPO_ROOT/yk-tako-eino/.env" ] && source "$REPO_ROOT/yk-tako-eino/.env"; set +a
start_one(){ # $1=port → 设置该端口的 PID 变量名由调用方指定
  local port="$1"
  env TAKO_JWT_SECRET='dev-only-jwt-secret-change-me-32bytes' \
      TAKO_DATA_KEY='data-key-aaaaaaaaaaaaaaaaaaaaaaaa32' \
      TAKO_MEMORY_MODE=markdown \
      nohup "$ENGINE_BIN" -engine "127.0.0.1:$port" \
        -flow-runner "$REPO_ROOT/yk-tako-eino/flow-runner/runner.mjs" \
        -pg "$TAKO_PG_DSN" -redis "$REPL_REDIS" -workspace "$REPL_WS" \
        -flow-interval 1s > "/tmp/flow-replica-$port.log" 2>&1 &
  echo $!
}
wait_port(){ local port=$1; for i in $(seq 1 40); do curl -s -o /dev/null "http://127.0.0.1:$port/api/sessions" && return 0; sleep 1; done; return 1; }
PA=$(start_one "$PORT_A"); PB=$(start_one "$PORT_B")
cleanup(){ kill -9 "$PA" "$PB" 2>/dev/null || true; pkill -9 -f "$ENGINE_BIN" 2>/dev/null || true; }
trap cleanup EXIT
wait_port "$PORT_A" || { echo "A 没起来" >&2; tail -20 "/tmp/flow-replica-$PORT_A.log" >&2; exit 2; }
wait_port "$PORT_B" || { echo "B 没起来" >&2; tail -20 "/tmp/flow-replica-$PORT_B.log" >&2; exit 2; }
BA="http://127.0.0.1:$PORT_A"; BB="http://127.0.0.1:$PORT_B"; B="$BA"

echo "═══ 2) 注册 + 建项目 + 夹具会话 ═══"
ml_signup flow
WID=$(curl -sS -X POST "$B/api/workspaces" -H "Authorization: Bearer $TOK" \
  -H 'Content-Type: application/json' -d '{"name":"flow-replica"}' | jq -r '.data.workspace.id')
[ -n "$WID" ] && [ "$WID" != "null" ] || { echo "建项目失败" >&2; exit 2; }
SUFFIX="$(date +%s)_$RANDOM"
SID_FIX="s_repl_$SUFFIX"
$PSQL "$DSN" -q -c "INSERT INTO sessions (id, title, tenant_id, user_id, visibility, kind, created_at)
  VALUES ('$SID_FIX', 'repl', '$TEN', '$ML_UID', 'private', 'chat', now())"
insert_flow(){ # $1=id $2=script [$3=allowAgents JSON] [$4=snapshot JSON]
  local fid="$1" esc allow snap
  esc=$(printf '%s' "$2" | sed "s/'/''/g")
  allow="${3:-[]}"
  snap="${4:-}"
  [ -z "$snap" ] && snap='{}'
  $PSQL "$DSN" -q -c "INSERT INTO flow_runs (id, tenant_id, user_id, workspace_id, source_kind,
      source_session_id, source_run_id, create_idempotency_key, goal, status, script, args_json,
      allow_agents, agent_snapshot_json, created_at, updated_at)
    VALUES ('$fid', '$TEN', '$ML_UID', '$WID', 'flow_slash', '$SID_FIX', 'r_$fid', 'k_$fid',
      'replica fixture', 'queued', '$esc', '{}', '$allow', '$snap', now(), now())"
}
flow_col(){ $PSQL "$DSN" -tAc "SELECT $2 FROM flow_runs WHERE id='$1'" | tr -d '[:space:]'; }
runner_count_for(){ # $1=flowId：按监督进程环境里的 flowId 数受监督 runner
  local n=0 pid pgid sup
  for pid in $(pgrep -f "runner.mjs" 2>/dev/null || true); do
    pgid=$(ps -o pgid= -p "$pid" 2>/dev/null | tr -d ' '); [ -n "$pgid" ] || continue
    sup=$(ps -o ppid= -p "$pgid" 2>/dev/null | tr -d ' '); [ -n "$sup" ] || continue
    ps eww -p "$sup" 2>/dev/null | grep -q "$1" && n=$((n+1))
  done
  echo "$n"
}

echo "═══ 3) A) 双副本 claim 竞争：同一 queued Flow 只产生一个 driver ═══"
FID_A="fl_repl_claim_$SUFFIX"
insert_flow "$FID_A" 'await new Promise(function(){});'
for i in $(seq 1 30); do
  ST=$(flow_col "$FID_A" "status"); [ "$ST" = "running" ] && break; sleep 1
done
fl_assert_eq "$ST" "running" "queued Flow 被任一副本领取"
EPOCH_A=$(flow_col "$FID_A" "driver_lease_epoch")
OWNER_A=$(flow_col "$FID_A" "driver_owner")
fl_assert_eq "$EPOCH_A" "1" "首次领取 epoch=1（没有重复 claim）"
case "$OWNER_A" in
  *flow-$PA) echo "owner=A pid=$PA" ;;
  *flow-$PB) echo "owner=B pid=$PB" ;;
  *) echo "owner 无法识别：$OWNER_A" >&2; exit 2 ;;
esac
# 等 runner 起齐，断言恰好一个受监督 runner
for i in $(seq 1 20); do
  N=$(runner_count_for "$FID_A"); [ "$N" -ge 1 ] && break; sleep 1
done
fl_assert_eq "$N" "1" "同一 callSeq/Flow 只有一个 runner 进程组"
echo "claim 竞争断言通过：epoch=1 owner=$OWNER_A runners=$N"

echo "═══ 4) B) SIGSTOP 拥有 driver 的副本 → 租约过期 → 接管 → 旧副本写被拒 ═══"
case "$OWNER_A" in
  *flow-$PA) VICTIM=$PA; SURVIVOR=$PB; VB="$BB" ;;
  *) VICTIM=$PB; SURVIVOR=$PA; VB="$BA" ;;
esac
kill -STOP "$VICTIM"
echo "SIGSTOP victim=$VICTIM survivor=$SURVIVOR"
# 租约 30s：等到读侧派生 interrupted
for i in $(seq 1 50); do
  ST=$(curl -sS "$VB/api/flows/$FID_A" -H "Authorization: Bearer $TOK" | jq -r '.data.status // ""')
  [ "$ST" = "interrupted" ] && break
  sleep 1
done
fl_assert_eq "$ST" "interrupted" "租约过期后读侧派生 interrupted（存活副本不自动接管）"
RESP=$(curl -sS -X POST "$VB/api/flows/$FID_A/resume" -H "Authorization: Bearer $TOK")
fl_assert_eq "$(printf '%s' "$RESP" | jq -r '.data.status')" "queued" "显式 resume 回 queued"
for i in $(seq 1 30); do
  E2=$(flow_col "$FID_A" "driver_lease_epoch")
  [ -n "$E2" ] && [ "$E2" -ge 2 ] && break
  sleep 1
done
fl_assert_eq "$E2" "2" "接管后 epoch=2"
OWNER_B=$(flow_col "$FID_A" "driver_owner")
case "$OWNER_B" in
  *flow-$SURVIVOR) echo "新 driver 在存活副本：$OWNER_B" ;;
  *) echo "新 driver owner 意外：$OWNER_B" >&2; exit 1 ;;
esac
# SIGCONT 旧副本：它的 watchdog 续约 CAS 0 行 → 自行退出；不得把 epoch 改回/重复领取
kill -CONT "$VICTIM"
sleep 14
E3=$(flow_col "$FID_A" "driver_lease_epoch")
fl_assert_eq "$E3" "2" "旧副本恢复运行后没有重新领取（epoch 不变）"
OWNER_C=$(flow_col "$FID_A" "driver_owner")
fl_assert_eq "$OWNER_C" "$OWNER_B" "owner 仍是存活副本"
# 旧 driver 的 runner 在 supervisor 被 kill 后靠 stdin EOF 退出，给最多 30s 收敛；
# 期间打印进程画像便于诊断。
for i in $(seq 1 30); do
  N2=$(runner_count_for "$FID_A")
  [ "$N2" = "1" ] && break
  sleep 1
done
if [ "$N2" != "1" ]; then
  echo "debug: runners for $FID_A = $N2"
  for pid in $(pgrep -f "runner.mjs" 2>/dev/null || true); do
    pgid=$(ps -o pgid= -p "$pid" | tr -d ' '); sup=$(ps -o ppid= -p "$pgid" | tr -d ' ')
    if ps eww -p "$sup" 2>/dev/null | grep -q "$FID_A"; then
      echo "  runner pid=$pid pgid=$pgid supervisor=$sup state=$(ps -o state= -p "$pid") supcmd=$(ps -o command= -p "$sup" | head -c 80)"
    fi
  done
  tail -5 "/tmp/flow-replica-$PORT_A.log" "/tmp/flow-replica-$PORT_B.log" 2>/dev/null | grep -v GIN
fi
fl_assert_eq "$N2" "1" "旧副本退出后仍只有一个 runner"
if grep -q "租约已不属于本 driver" "/tmp/flow-replica-$PORT_A.log" "/tmp/flow-replica-$PORT_B.log" 2>/dev/null; then
  echo "✓ 旧 driver 续约被拒并退出（日志有「租约已不属于本 driver」）"
else
  echo "FAIL: 旧 driver 没有被租约 CAS 拒绝的日志" >&2; exit 1
fi
# 收口
curl -sS -X POST "$VB/api/flows/$FID_A/stop" -H "Authorization: Bearer $TOK" > /dev/null
for i in $(seq 1 30); do
  ST=$(flow_col "$FID_A" "status"); [ "$ST" = "stopped" ] && break; sleep 1
done
fl_assert_eq "$ST" "stopped" "B 场景 Flow 收口 stopped"

echo "═══ 5) C) kill -9 副本 + 显式 resume 恢复完成（原有场景） ═══"
FID_C="fl_repl_crash_$SUFFIX"
SNAP_C='{"researcher":{"name":"researcher","description":"short","instruction":"用一句话回答，不超过 20 字，不要调用工具。","modelRef":"","tools":[],"excludeTools":null}}'
insert_flow "$FID_C" 'const r = await agent("用一句话回答：2 加 3 等于几？", { agent: "researcher" }); return {ok:true, r};' '["researcher"]' "$SNAP_C"
for i in $(seq 1 30); do
  ST=$(flow_col "$FID_C" "status"); [ "$ST" = "running" ] && break; sleep 1
done
# 等子调用登记（queued/running），确保 kill 打在「子 Agent 在途」窗口
for i in $(seq 1 30); do
  NC=$($PSQL "$DSN" -tAc "SELECT COUNT(*) FROM flow_agent_calls WHERE flow_id='$FID_C'")
  [ "${NC:-0}" -ge 1 ] && break
  sleep 1
done
echo "crash 前子调用数=$NC"
OWNER_D=$(flow_col "$FID_C" "driver_owner")
case "$OWNER_D" in
  *flow-$PA) KILLPID=$PA; KP="$BA"; SURVPID=$PB; SV="$BB" ;;
  *) KILLPID=$PB; KP="$BB"; SURVPID=$PA; SV="$BA" ;;
esac
kill -9 "$KILLPID" 2>/dev/null || true
sleep 2
for i in $(seq 1 50); do
  ST=$(curl -sS "$SV/api/flows/$FID_C" -H "Authorization: Bearer $TOK" | jq -r '.data.status // ""')
  [ "$ST" = "interrupted" ] && break
  sleep 1
done
fl_assert_eq "$ST" "interrupted" "kill -9 后读侧派生 interrupted"
RESP=$(curl -sS -X POST "$SV/api/flows/$FID_C/resume" -H "Authorization: Bearer $TOK")
fl_assert_eq "$(printf '%s' "$RESP" | jq -r '.data.status')" "queued" "resume 回 queued"
for i in $(seq 1 120); do
  ST=$(flow_col "$FID_C" "status")
  if [ "$ST" = "succeeded" ] || [ "$ST" = "failed" ]; then break; fi
  sleep 1
done
fl_assert_eq "$ST" "succeeded" "存活副本接回并完成"
DUP=$(fl_pg "SELECT COUNT(*) FROM (SELECT current_run_id FROM flow_agent_calls WHERE flow_id='$FID_C' AND current_run_id IS NOT NULL GROUP BY current_run_id HAVING COUNT(*)>1) x")
fl_assert_eq "$DUP" "0" "一 run 一 call（旧 driver 写不进来）"

echo "═══ flow_replica_live 全部断言通过 ═══"
