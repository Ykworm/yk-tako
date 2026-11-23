#!/usr/bin/env bash
# flow_live_lib.sh — Dynamic Workflow / Flow 活体脚本（doc/85 §14.2；施工包 §13.3）的共享底座。
# **source 用，不直接执行**。复用 memory_live_lib.sh 的通用底座（注册 / HTTP / SQL 帮手），
# 这里只加 Flow 自己的投递、等待与断言帮手。
#
# 纪律（与既有活体相同）：参数化 TAKO_BASE/TAKO_ENV/TAKO_PG_DSN/TAKO_PSQL/TAKO_WS_ROOT；
# kill 只打 TAKO_ENGINE_PIDS 明确指定的隔离实例或脚本自己起的进程；不调 /api/dev/reset。
# 引擎要求：-flow-interval 1s（调度循环开着）；隔离库要装 pg_search 扩展。

source "$(dirname "${BASH_SOURCE[0]}")/memory_live_lib.sh"

# fl_flow_run $1=目标正文 [$2=workspaceId] [$3=sessionId]：投递一条 /flow（executionMode=flow）。
# 覆写 RID/SID（与 ml_run 同一约定）。忙 112101 重试至多 120s。
fl_flow_run(){
  local text="$1" wid="${2:-}" sid="${3:-}" deadline=$((SECONDS + 120)) resp code
  while :; do
    local body
    body=$(jq -cn --arg t "$text" --arg m "m_fl_$(date +%s)_$RANDOM" --arg w "$wid" --arg s "$sid" \
      '{messageId:$m,text:$t,executionMode:"flow"} +
       (if $w != "" then {workspaceId:$w} else {} end) + (if $s != "" then {sessionId:$s} else {} end)')
    resp=$(curl -sS -X POST "$B/api/runs" -H "Authorization: Bearer $TOK" -H 'Content-Type: application/json' -d "$body" 2>/dev/null)
    code=$(printf '%s' "$resp" | jq -r '.code // ""' 2>/dev/null)
    if [ "$code" = "0" ]; then
      RID=$(printf '%s' "$resp" | jq -r .data.runId)
      SID=$(printf '%s' "$resp" | jq -r .data.sessionId)
      return 0
    fi
    if [ "$code" = "112101" ] && [ "$SECONDS" -lt "$deadline" ]; then sleep 3; continue; fi
    echo "flow 投递失败：$resp" >&2; exit 2
  done
}

# fl_wait_flow_created $1=sourceRunId $2=超时秒：等规划 run 用 start_flow 建出 Flow，
# 把 FLOW_ID 存下来。规划 run 5 分钟拿不到 Flow = 失败退出。
fl_wait_flow_created(){
  local rid="$1" deadline=$((SECONDS + ${2:-300}))
  while [ "$SECONDS" -lt "$deadline" ]; do
    FLOW_ID=$($PSQL "$DSN" -tAc \
      "SELECT id FROM flow_runs WHERE source_run_id='$rid' AND deleted_at IS NULL LIMIT 1" 2>/dev/null)
    [ -n "$FLOW_ID" ] && return 0
    sleep 2
  done
  echo "规划 run $rid 在时限内没有创建 Flow" >&2; exit 2
}

# fl_wait_flow $1=flowId $2=状态词（| 分隔，如 "succeeded|failed"） $3=超时秒。
# 用 | 分隔而不是 bash 数组：带 set -u 的老 bash 对空数组下标翻车，分隔串最稳。
fl_wait_flow(){
  local fid="$1" want="${2:-succeeded}" deadline=$((SECONDS + ${3:-600})) st=""
  while [ "$SECONDS" -lt "$deadline" ]; do
    st=$($PSQL "$DSN" -tAc \
      "SELECT status FROM flow_runs WHERE id='$fid'" 2>/dev/null)
    # bash 3.2 的 case 模式里 $want 展开后 | 是字面量不是分支符（glob 无交替）——
    # 必须自己拆开逐个比（实测 NOMATCH 的根因）。
    for w in $(printf '%s' "$want" | tr '|' ' '); do
      [ "$st" = "$w" ] && return 0
    done
    sleep 2
  done
  echo "Flow $fid timeout: want=[$want] current=[$st]" >&2; return 1
}

# fl_flow_status $1=flowId → 读侧派生状态（running+租约过期=interrupted，与 API 同一规则）。
# 直接走 GET /api/flows/:id 的 data.status，不让脚本自己再实现一遍派生规则。
fl_flow_status(){
  curl -sS "$B/api/flows/$1" -H "Authorization: Bearer $TOK" 2>/dev/null | jq -r '.data.status // ""'
}

# fl_flow_json $1=flowId → GET /api/flows/:id 的 data。
fl_flow_json(){
  curl -sS "$B/api/flows/$1" -H "Authorization: Bearer $TOK" 2>/dev/null | jq -r '.data // {}'
}

# fl_assert_eq $1=实际 $2=期望 $3=标签：不等就退出 1（活体判红约定）。
fl_assert_eq(){
  if [ "$1" != "$2" ]; then
    echo "断言失败 [$3]：实际=$1 期望=$2" >&2; exit 1
  fi
}

# fl_pg $1=SQL → 输出（直接走 memory_live_lib 的 $DSN/${$PSQL}，不自己拆三段——
# 拆段版本在「psql 不在 PATH / DSN 引号」两类环境里各自翻过车，统一走 ml 的口子）。
fl_pg(){
  $PSQL "$DSN" -tAc "$1" 2>/dev/null
}
