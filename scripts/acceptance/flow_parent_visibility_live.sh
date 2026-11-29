#!/usr/bin/env bash
# Flow 父会话可见性活体验收（doc/92 §5.1，2026-11-28）。
#
# 断言（全部机器可判，不靠模型聊天）：
#   1. 装配探针 GET /api/dev/flow-mount?sessionId=…（引擎内真实 assembleRun）：
#      - 无 Flow 的会话：readFlow=false、startFlow=false；
#      - 仅有 succeeded Flow 的会话：readFlow=true、startFlow=false、短目录与成功态指引在位；
#      - 有 waiting_user 的会话：readFlow=true、startFlow=true（恢复指引随目录之后）。
#   2. 真跑一场父会话 run（普通 agent 模式，带 FLOW_PARENT_READ=<flowId> 标记）：
#      run_journal 里出现 read_flow 的 tool_call 与 tool_result（回执含该 flowId）——
#      证明工具不是「探针说有、真跑没有」。
#   3. 列表会话对齐：GET /api/flows/:id 的 sourceSessionId 就是规划会话；
#      GET /api/workspaces/:id/flows?sessionId= 的列表含该 flowId（通知「查看 Flow」
#      切来源会话后，FlowDock 拉到的就是这一份）。
#
# declared_not_asserted：search／fetch spill 失败回执的活体场景。坏 CallSpillRoot 需要
# 在 Driver 创建 call 目录后、子代理写盘前把该目录置为不可写并和 Driver 抢时序，现有
# Flow v2 活体底座没有暴露这个夹具缝；不造假夹具。回执字节由单测钉死
# （TestWebSearchNoNoteBoxOnlyVisible / TestWebSearchSpillFailureDegrades /
# TestWebFetchSpillDegrade，期望串「落盘失败，本次回执不含正文…」）。
#
# 前置：与 flow_v2_live_lib.sh 相同（TAKO_BASE / TAKO_PG_DSN / TAKO_WS_ROOT /
# TAKO_FLOW_FAKE_BASE / TAKO_FLOW_FAKE_KEY，TAKO_PSQL 默认 psql；TAKO_ENV 可选）。
# 另外引擎必须暴露装配探针：起引擎时带 TAKO_FLOW_ACCEPTANCE=1（Flow v2 各套件同款）。
# 不起隔离引擎、不调 /api/dev/reset、不杀任何不是本脚本起的进程。
set -euo pipefail
source "$(dirname "${BASH_SOURCE[0]}")/flow_v2_live_lib.sh"
fv_preflight
fv_signup parentvis

printf '=== parent visibility: probe availability ===\n'
fv_auth_http GET '/api/dev/flow-mount?sessionId=s_probe_availability'
if [ "$FV_HTTP_CODE" = 404 ]; then
  fv_die '装配探针不可用：起引擎时要带 TAKO_FLOW_ACCEPTANCE=1（见脚本头注）'
fi
fv_expect 200 0 'flow-mount probe reachable'

printf '=== parent visibility: session without any Flow mounts no flow tools ===\n'
fv_auth_http POST /api/runs "{\"messageId\":\"pv_none_$(date +%s)_$RANDOM\",\"text\":\"PARENT_VIS_NONE $(date +%s)\",\"workspaceId\":\"$WID\"}"
fv_expect 202 0 'create parent session without Flow'
NONE_SID=$(jq -r '.data.sessionId // ""' "$FV_RESP")
[ -n "$NONE_SID" ] || fv_fail 'no-flow session id missing'
fv_auth_http GET "/api/dev/flow-mount?sessionId=$NONE_SID"
fv_expect 200 0 'probe no-flow session'
fv_eq 'no-flow session mounts no read_flow' false "$(jq -r '.data.readFlow' "$FV_RESP")"
fv_eq 'no-flow session mounts no start_flow' false "$(jq -r '.data.startFlow' "$FV_RESP")"
fv_eq 'no-flow session has no catalog' false "$(jq -r '.data.hasCatalog' "$FV_RESP")"

printf '=== parent visibility: succeeded Flow mounts read_flow, not start_flow ===\n'
fv_create_flow abc
SUCCEEDED="$FID"; SOURCE_SID="$SID"
fv_wait_status "$SUCCEEDED" succeeded "$FV_TIMEOUT"

fv_auth_http GET "/api/dev/flow-mount?sessionId=$SOURCE_SID"
fv_expect 200 0 'probe succeeded session'
fv_eq 'succeeded session mounts read_flow' true "$(jq -r '.data.readFlow' "$FV_RESP")"
fv_eq 'succeeded session does not mount start_flow' false "$(jq -r '.data.startFlow' "$FV_RESP")"
fv_eq 'tool surface contains read_flow by name' true "$(jq -r '[.data.tools[]? | select(.=="read_flow")] | length == 1' "$FV_RESP")"
fv_eq 'tool surface has no start_flow by name' true "$(jq -r '[.data.tools[]? | select(.=="start_flow")] | length == 0' "$FV_RESP")"
fv_eq 'instruction carries the short catalog' true "$(jq -r '.data.hasCatalog' "$FV_RESP")"
fv_eq 'instruction warns against trusting intermediate notes' true "$(jq -r '.data.hasGuidance' "$FV_RESP")"

printf '=== parent visibility: a real parent run actually calls read_flow ===\n'
fv_auth_http POST /api/runs "{\"messageId\":\"pv_read_$(date +%s)_$RANDOM\",\"text\":\"FLOW_PARENT_READ=$SUCCEEDED\",\"sessionId\":\"$SOURCE_SID\"}"
fv_expect 202 0 'create parent run with read_flow probe marker'
READ_RID=$(jq -r '.data.runId // ""' "$FV_RESP")
[ -n "$READ_RID" ] || fv_fail 'parent run id missing'
RID_L=$(fv_sql_literal "$READ_RID")
# run_journal 是「终态即删」的在途账本；历史回放看 runlog_entries（tool_call 行
# 形如 read_flow({"flowId":"…"})），跑完再查也稳定。
fv_wait_sql "SELECT count(*) FROM runlog_entries WHERE run_id='$RID_L' AND role='tool_call' AND text LIKE 'read_flow(%'" 1 "$FV_TIMEOUT" \
  'parent run log has a read_flow tool_call'
fv_wait_sql "SELECT count(*) FROM runlog_entries WHERE run_id='$RID_L' AND role='tool_result' AND text LIKE '%\"flowId\":\"$(fv_sql_literal "$SUCCEEDED")\"%'" 1 "$FV_TIMEOUT" \
  'parent run log has a read_flow tool_result that names the Flow'
fv_eq 'read_flow receipt is the Flow detail JSON (has status)' 1 \
  "$(fv_sql "SELECT count(*) FROM runlog_entries WHERE run_id='$RID_L' AND role='tool_result' AND text LIKE '%\"flowId\":\"$(fv_sql_literal "$SUCCEEDED")\"%' AND text LIKE '%\"status\":\"succeeded\"%'")"

printf '=== parent visibility: waiting Flow mounts both tools ===\n'
fv_create_flow waiting
WAITING="$FID"; WAITING_SID="$SID"
fv_wait_status "$WAITING" waiting_user "$FV_TIMEOUT"
fv_auth_http GET "/api/dev/flow-mount?sessionId=$WAITING_SID"
fv_expect 200 0 'probe waiting session'
fv_eq 'waiting session mounts read_flow' true "$(jq -r '.data.readFlow' "$FV_RESP")"
fv_eq 'waiting session mounts start_flow' true "$(jq -r '.data.startFlow' "$FV_RESP")"

printf '=== parent visibility: notification source session resolves to a non-empty list ===\n'
fv_auth_http GET "/api/flows/$SUCCEEDED"
fv_expect 200 0 'flow detail for notification source resolution'
DETAIL_SID=$(jq -r '.data.sourceSessionId // ""' "$FV_RESP")
DETAIL_WID=$(jq -r '.data.workspaceId // ""' "$FV_RESP")
fv_eq 'notification getFlow sourceSessionId is the planning session' "$SOURCE_SID" "$DETAIL_SID"
fv_auth_http GET "/api/workspaces/$DETAIL_WID/flows?sessionId=$DETAIL_SID&limit=200"
fv_expect 200 0 'session-scoped flow list'
fv_eq 'session-scoped list contains the succeeded Flow' 1 \
  "$(jq -r --arg f "$SUCCEEDED" '[.data.flows[]? | select(.flowId==$f)] | length' "$FV_RESP")"
fv_eq 'session-scoped list length is exactly one (list matches source session)' 1 \
  "$(jq -r '.data.flows | length' "$FV_RESP")"
fv_eq 'session-scoped list row carries resultPath or result status' true \
  "$(jq -r --arg f "$SUCCEEDED" '[.data.flows[]? | select(.flowId==$f)][0] | (.resultPath|length>0) or (.resultPublishStatus=="published") or (.resultPublishStatus=="blocked")' "$FV_RESP")"

printf 'FLOW_PARENT_VISIBILITY_PASS assertions=%s\n' "$FV_P"
