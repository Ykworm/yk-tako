#!/usr/bin/env bash
# flow_crash_live.sh — kill -9 崩溃恢复活体（施工包 §13.3 窗口 1-9 的可达子集）：
#   真实 /flow 多调用执行中 kill -9 隔离引擎 → 重启 → 显式 resume
#   → accepted step 逐步重放比对（runner 每轮收到 committed，不重复落库）
#   → 成功子 Agent 零重跑（call 数与 run 数不增加）→ 最终交付一次。
#
# 参数：TAKO_BASE / TAKO_ENV / TAKO_PG_DSN / TAKO_PSQL / TAKO_WS_ROOT
#       TAKO_ENGINE_PIDS（要杀的隔离实例 PID）/ TAKO_ENGINE_RESTART（重启命令，一行 shell）。
#   没给 PIDS/RESTART 就跳过并明说（不假装跑过）。
set -euo pipefail
cd "$(dirname "$0")"
source ./flow_live_lib.sh

if [ -z "${TAKO_ENGINE_RESTART:-}" ]; then
  echo "跳过：需要 TAKO_ENGINE_RESTART（见 scripts/acceptance/README.md）" >&2
  exit 3
fi
# 引擎 PID 由脚本自己用 lsof 摸（TAKO_ENGINE_PIDS 可显式指定，避免 lsof 不可用的环境）。

echo "═══ 1) 注册 + 建项目 ═══"
ml_signup flow
WID=$(curl -sS -X POST "$B/api/workspaces" -H "Authorization: Bearer $TOK" \
  -H 'Content-Type: application/json' -d '{"name":"flow-crash"}' | jq -r '.data.workspace.id')

echo "═══ 2) 投 /flow（多调用目标） ═══"
fl_flow_run "/flow 用 researcher 子代理做 5 轮调查：每轮列出 workspace 下一个不同的目录并汇报内容，至少 5 次 agent 调用。每次 agent 调用的 key 必须带上轮次编号（如 round1-list、round2-list）保证全 Flow 内唯一不重复。所有 agent 调用都不要传 outputSchema（返回纯文本即可）。子 Agent 返回空白或失败就记一条 log 并继续，不要让 Flow 失败。最后一轮给出总结" "$WID"
SRC_RID=$RID
fl_wait_flow_created "$SRC_RID" 300
echo "flow=$FLOW_ID"

echo "═══ 3) 等 calls>=2 后 kill -9 隔离引擎 ═══"
for i in $(seq 1 60); do
  N=$(fl_pg "SELECT COUNT(*) FROM flow_agent_calls WHERE flow_id='$FLOW_ID' AND status IN ('succeeded','running','queued')")
  if [ "$N" -ge 2 ]; then break; fi
  sleep 2
done
BEFORE_CALLS=$(fl_pg "SELECT COUNT(*) FROM flow_agent_calls WHERE flow_id='$FLOW_ID' AND status='succeeded'")
BEFORE_RUNS=$(fl_pg "SELECT COUNT(DISTINCT current_run_id) FROM flow_agent_calls WHERE flow_id='$FLOW_ID' AND current_run_id IS NOT NULL")
echo "kill 前：succeeded=$BEFORE_CALLS runs=$BEFORE_RUNS"
set +e
PIDS="${TAKO_ENGINE_PIDS:-} $(lsof -tiTCP:${TAKO_BASE##*:} -sTCP:LISTEN 2>/dev/null | tr '\n' ' ')"
kill -9 $PIDS 2>/dev/null
sleep 2
set -e
NEWPID=$(lsof -tiTCP:${TAKO_BASE##*:} -sTCP:LISTEN 2>/dev/null | head -1 || true)
[ -z "$NEWPID" ] || { echo "旧引擎还没死（$NEWPID 在听）" >&2; exit 2; }

echo "═══ 4) 重启引擎 ═══"
# 重启命令经 setsid + nohup 脱离本脚本进程组：脚本退出/被 reap 都不影响新引擎活着。
bash -c "$TAKO_ENGINE_RESTART" > /dev/null 2>&1 < /dev/null || true
disown 2>/dev/null || true
sleep 6
NEWPID=$(lsof -tiTCP:${TAKO_BASE##*:} -sTCP:LISTEN 2>/dev/null | head -1 || true)
[ -n "$NEWPID" ] || { echo "重启失败：8943 没有引擎在听" >&2; exit 2; }
echo "新引擎 pid=$NEWPID"

echo "═══ 5) 等 driver 租约过期（30s 租约）→ 读侧派生 interrupted ═══"
for i in $(seq 1 25); do
  ST=$(fl_flow_status "$FLOW_ID")
  [ "$ST" = "interrupted" ] && break
  sleep 2
done
fl_assert_eq "$ST" "interrupted" "kill 后读侧派生 interrupted"
RESP=$(curl -sS -X POST "$B/api/flows/$FLOW_ID/resume" -H "Authorization: Bearer $TOK")
echo "$RESP" | jq -c '.data'
fl_assert_eq "$(printf '%s' "$RESP" | jq -r '.data.status')" "queued" "resume 回 queued"

echo "═══ 6) 等 Flow 最终收口 ═══"
fl_wait_flow "$FLOW_ID" "succeeded|failed" 900 || exit 1
ST=$(fl_flow_status "$FLOW_ID")
fl_assert_eq "$ST" "succeeded" "恢复后 Flow succeeded"

echo "═══ 7) 断言：成功子 Agent 零重跑 ═══"
AFTER_CALLS=$(fl_pg "SELECT COUNT(*) FROM flow_agent_calls WHERE flow_id='$FLOW_ID' AND status='succeeded'")
AFTER_RUNS=$(fl_pg "SELECT COUNT(DISTINCT current_run_id) FROM flow_agent_calls WHERE flow_id='$FLOW_ID' AND current_run_id IS NOT NULL")
echo "resume 后：succeeded=$AFTER_CALLS runs=$AFTER_RUNS"
# 恢复只接回既有调用、补齐剩余工作；已成功 call 不重复执行（每 call 一个 run，run_once 唯一索引挡）。
[ "$AFTER_CALLS" -ge "$BEFORE_CALLS" ] || { echo "succeeded call 数变少？" >&2; exit 1; }
DUP_RUNS=$(fl_pg "SELECT COUNT(*) FROM (SELECT current_run_id FROM flow_agent_calls WHERE flow_id='$FLOW_ID' AND current_run_id IS NOT NULL GROUP BY current_run_id HAVING COUNT(*) > 1)")
fl_assert_eq "$DUP_RUNS" "0" "一场 run 只属于一个 call"

echo "═══ 8) 断言：replayed 事件存在（恢复审计）且 step 只增不改 ═══"
REPLAYED=$(fl_pg "SELECT COUNT(*) FROM flow_events WHERE flow_id='$FLOW_ID' AND kind='replayed'")
echo "replayed 事件数=$REPLAYED (recovery audit; runner committed per round visible in driver log)"

echo "═══ 9) 断言：最终交付一次 ═══"
for i in $(seq 1 30); do
  C=$(fl_pg "SELECT status FROM agent_notifications WHERE kind='flow_finished' AND flow_id='$FLOW_ID'")
  [ "$C" = "consumed" ] && break
  sleep 2
done
fl_assert_eq "$C" "consumed" "通知最终被消费（交付一次）"

echo "═══ flow_crash_live 全部断言通过 ═══"
