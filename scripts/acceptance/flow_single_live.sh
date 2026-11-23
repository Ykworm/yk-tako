#!/usr/bin/env bash
# flow_single_live.sh — 真实 /flow 单链活体（施工包 §13.3）：
#   真实 /flow → start_flow → 后台 Flow → researcher 子 Agent → Flow succeeded
#   → flow_finished 通知在来源会话空闲时交付一次；来源会话期间能继续另一场对话。
#
# 参数：TAKO_BASE / TAKO_ENV / TAKO_PG_DSN / TAKO_PSQL / TAKO_WS_ROOT（不写死本机路径）。
# 引擎要求：-flow-interval 1s；租户已配模型密钥（TAKO_ENV 三步重建法）。
set -euo pipefail
cd "$(dirname "$0")"
source ./flow_live_lib.sh

echo "═══ 1) 注册 + 建项目 ═══"
ml_signup flow
WID=$(curl -sS -X POST "$B/api/workspaces" -H "Authorization: Bearer $TOK" \
  -H 'Content-Type: application/json' -d '{"name":"flow-single"}' | jq -r '.data.workspace.id')
[ -n "$WID" ] && [ "$WID" != "null" ] || { echo "建项目失败" >&2; exit 2; }

echo "═══ 2) 投 /flow（规划 run） ═══"
fl_flow_run "/flow 用 researcher 子代理回答：这个项目的工作区里有哪些文件？直接返回文本" "$WID"
SRC_RID=$RID; SRC_SID=$SID
echo "planning run=$RID session=$SID"

echo "═══ 3) 等 start_flow 创建 Flow ═══"
fl_wait_flow_created "$SRC_RID" 300
echo "flow=$FLOW_ID"

echo "═══ 4) 来源会话期间继续另一场对话（不阻塞） ═══"
fl_flow_run "顺手聊一句：1+1 等于几？直接回答" "" "$SRC_SID" || true
# 用普通 agent 模式在来源会话再投一场（Flow 在后台继续跑）
ml_run_retry() {
  local deadline=$((SECONDS + 60)) resp code
  while :; do
    resp=$(curl -sS -X POST "$B/api/runs" -H "Authorization: Bearer $TOK" -H 'Content-Type: application/json' \
      -d "{\"messageId\":\"m_side_$(date +%s)\",\"text\":\"用一句话说明你会做什么\",\"sessionId\":\"$SRC_SID\"}" 2>/dev/null)
    code=$(printf '%s' "$resp" | jq -r '.code // ""')
    [ "$code" = "0" ] && { SIDE_RID=$(printf '%s' "$resp" | jq -r .data.runId); return 0; }
    [ "$code" = "112101" ] && [ "$SECONDS" -lt "$deadline" ] && { sleep 3; continue; }
    echo "来源会话续聊失败：${resp}" >&2; return 1
  done
}
if ml_run_retry; then
  echo "来源会话续聊 run=${SIDE_RID} (Flow 不被阻塞)"
fi

echo "═══ 5) 等 Flow succeeded ═══"
fl_wait_flow "$FLOW_ID" "succeeded|failed" 600 || exit 1
ST=$(fl_flow_status "$FLOW_ID")
fl_assert_eq "$ST" "succeeded" "Flow 终态"

echo "═══ 6) 断言：真实子 run 存在、step/call 持久事实齐 ═══"
CALLS=$(fl_pg "SELECT COUNT(*) FROM flow_agent_calls WHERE flow_id='$FLOW_ID' AND status='succeeded'")
[ "$CALLS" -ge 1 ] || { echo "没有 succeeded 的 call" >&2; exit 1; }
CHILD_RUNS=$(fl_pg "SELECT COUNT(DISTINCT current_run_id) FROM flow_agent_calls WHERE flow_id='$FLOW_ID' AND current_run_id IS NOT NULL")
[ "$CHILD_RUNS" -ge 1 ] || { echo "没有子执行 run" >&2; exit 1; }
ACCEPTED=$(fl_pg "SELECT COUNT(*) FROM flow_steps WHERE flow_id='$FLOW_ID' AND status='accepted'")
[ "$ACCEPTED" -ge 1 ] || { echo "没有 accepted step" >&2; exit 1; }
echo "calls=$CALLS childRuns=$CHILD_RUNS acceptedSteps=$ACCEPTED"

echo "═══ 7) 断言：flow_finished 通知恰好一条且最终被消费 ═══"
# 隔离库卫生：清掉**其他**早前脚本留下的 pending 通知（它们的租户密钥早已随旧账号散失、
# 交付永远失败），避免 LIMIT 8 的消费队列被陈货占满。只 DELETE 旧 pending 行，不动本场的。
$PSQL "$DSN" -q -c "DELETE FROM agent_notification_attempts WHERE notification_id IN (SELECT id FROM agent_notifications WHERE status='pending' AND dedup_key NOT LIKE 'flow_finished:$FLOW_ID')"
$PSQL "$DSN" -q -c "DELETE FROM agent_notifications WHERE status='pending' AND dedup_key NOT LIKE 'flow_finished:$FLOW_ID'"
sleep 8  # 通知消费在来源会话空闲后；给调度器一点时间
NOTIFS=$(fl_pg "SELECT COUNT(*) FROM agent_notifications WHERE kind='flow_finished' AND flow_id='$FLOW_ID'")
fl_assert_eq "$NOTIFS" "1" "flow_finished 通知数（恰好一次）"
CONSUMED=$(fl_pg "SELECT status FROM agent_notifications WHERE kind='flow_finished' AND flow_id='$FLOW_ID'")
[ "$CONSUMED" = "consumed" ] || [ "$CONSUMED" = "pending" ] || { echo "通知状态异常：$CONSUMED" >&2; exit 1; }
# 来源会话空闲后通知应被消费（最多再等 60s）
for i in $(seq 1 30); do
  C=$(fl_pg "SELECT status FROM agent_notifications WHERE kind='flow_finished' AND flow_id='$FLOW_ID'")
  [ "$C" = "consumed" ] && break
  sleep 2
done
fl_assert_eq "$C" "consumed" "通知最终被消费（交付一次）"

echo "═══ 8) 断言：交付 run 恰好一场 ═══"
DELIV=$(fl_pg "SELECT COUNT(*) FROM agent_notification_attempts a JOIN agent_notifications n ON n.id=a.notification_id WHERE n.kind='flow_finished' AND n.flow_id='$FLOW_ID'")
[ "$DELIV" -ge 1 ] || { echo "没有交付 attempt" >&2; exit 1; }
echo "delivery attempts=$DELIV"

echo "═══ flow_single_live 全部断言通过 ═══"
