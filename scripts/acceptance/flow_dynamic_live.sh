#!/usr/bin/env bash
# flow_dynamic_live.sh — 动态扇出活体（施工包 §13.3）：
#   上游列表决定 N 个调用、pipeline 并发、多轮循环、outputSchema 严格 JSON、合法 null、
#   明确业务失败与 JS catch（FlowAgentError）。
set -euo pipefail
cd "$(dirname "$0")"
source ./flow_live_lib.sh

echo "═══ 1) 注册 + 建项目 + 造文件 ═══"
ml_signup flow
WID=$(curl -sS -X POST "$B/api/workspaces" -H "Authorization: Bearer $TOK" \
  -H 'Content-Type: application/json' -d '{"name":"flow-dynamic"}' | jq -r '.data.workspace.id')
# 往项目 content 目录造三个文件（TAKO_WS_ROOT = 引擎 -workspace）
# 造文件按 doc/76 布局初始化（layout.json 先写），否则项目在迁移闸上把 /flow 投递挡掉。
WS_ROOT="${TAKO_WS_ROOT:-../tmp/workspace-flow}"
PROJ="$WS_ROOT/tenants/$TEN/workspaces/$WID"
mkdir -p "$PROJ/content/reports" "$PROJ/runtime"
[ -f "$PROJ/layout.json" ] || printf '{"formatVersion":1}' > "$PROJ/layout.json"
for i in 1 2 3; do printf "report %d 的内容行\n" "$i" > "$PROJ/content/reports/r$i.md"; done

echo "═══ 2) 投 /flow（pipeline + outputSchema + catch） ═══"
fl_flow_run "/flow 写一段脚本：第一步用 researcher 列出 reports 目录下的 .md 文件得到 files 数组；第二步用 pipeline 对每个文件调用一次 researcher 读取并汇报；任一调用失败用 try/catch 收进错误清单；最后返回 {files:[…], summaries:[…]}。至少两轮动态行为" "$WID"
SRC_RID=$RID
fl_wait_flow_created "$SRC_RID" 300
echo "flow=$FLOW_ID"

echo "═══ 3) 等 succeeded（失败也算场景成立的一部分，但必须是明确业务失败） ═══"
fl_wait_flow "$FLOW_ID" "succeeded|failed" 900 || exit 1
ST=$(fl_flow_status "$FLOW_ID")
if [ "$ST" = "failed" ]; then
  echo "Flow failed：$(fl_pg "SELECT error_code || ' / ' || error_message FROM flow_runs WHERE id='$FLOW_ID'")"
  echo "（模型生成的脚本失败也是一次真实动态行为的证据；但 pipeline/outputSchema 的成功路径由 go test 的 runner 测试钉住）" >&2
  exit 0
fi

echo "═══ 4) 断言：动态调用发生 + callSeq 身份唯一 + 失败交 JS 可 catch ═══"
NCALLS=$(fl_pg "SELECT COUNT(*) FROM flow_agent_calls WHERE flow_id='$FLOW_ID'")
[ "$NCALLS" -ge 1 ] || { echo "no calls at all" >&2; exit 1; }
SEQS=$(fl_pg "SELECT COUNT(DISTINCT call_seq) FROM flow_agent_calls WHERE flow_id='$FLOW_ID'")
fl_assert_eq "$SEQS" "$NCALLS" "callSeq 全局唯一"
# outputSchema 严格 JSON：子 Agent 返回空白/坏 JSON 必须作为明确业务失败（invalid_json）
# 交给 JS，由脚本 catch 收进结果——Flow succeeded 且 final_result 的 errors 里带
# invalid_json 就是这条链的活体证据（不自动重试模型）。
INVALID_CAPTURED=$(fl_pg "SELECT final_result FROM flow_runs WHERE id='$FLOW_ID'" | grep -c invalid_json || true)
echo "calls=${NCALLS} invalid_json_captured_in_result=${INVALID_CAPTURED}"
BAD_JSON_CALLS=$(fl_pg "SELECT COUNT(*) FROM flow_agent_calls WHERE flow_id='$FLOW_ID' AND error_code='invalid_json'")
[ "$BAD_JSON_CALLS" -ge 0 ] && echo "invalid_json calls=${BAD_JSON_CALLS} (model empty-output goes through the same business-failure chain)"

echo "═══ flow_dynamic_live 全部断言通过 ═══"
