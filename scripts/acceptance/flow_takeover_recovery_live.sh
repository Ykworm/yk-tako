#!/usr/bin/env bash
# 95-flow-takeover-recovery live acceptance (施工包 §9 活体 1–4):
#   1 recoveryOf 分支  2 Task 分支  3 暂不接手  4 放弃回归
# The waiting_user Flow is created with the deterministic fake model; the parent
# session's recovery round is seeded with the exact frontend pointer seed
# (施工包 §6) and driven through the real ask_user doc/47 machinery.
# Required: TAKO_BASE TAKO_PG_DSN TAKO_WS_ROOT TAKO_FLOW_FAKE_BASE TAKO_FLOW_FAKE_KEY
# (same contract as the other flow_v2 suites). Never calls /api/dev/reset.
set -euo pipefail
source "$(dirname "${BASH_SOURCE[0]}")/flow_v2_live_lib.sh"
FV_KEEP_TMP=1
fv_preflight
EVIDENCE="${TAKO_FLOW_EVIDENCE_DIR:-$FV_TMP}"
mkdir -p "$EVIDENCE"
printf 'evidence=%s\n' "$EVIDENCE" | tee "$EVIDENCE/00-start.txt"

# 施工包 §6 种子文本，逐字（前端 gotoFlowRecovery 的 draft 模板同款）。
fv_seed_text() { # flowId
  printf '接手处理 Flow %s：它已停在 waiting_user。请先 read_flow 读现场，再向我解释问题，并用 ask_user 问下一步（给选项，我也可以自己写）。' "$1"
}

fv_send_seed() { # sourceSession flowId; sets RID
  local session="$1" flow="$2" text body code deadline=$((SECONDS+120))
  text=$(fv_seed_text "$flow")
  body=$(jq -cn --arg t "$text" --arg s "$session" --arg m "m_tk_$(date +%s)_$RANDOM" \
    '{messageId:$m,text:$t,sessionId:$s}')
  while :; do
    fv_auth_http POST /api/runs "$body"; code=$(fv_code)
    case "$FV_HTTP_CODE:$code" in 200:0|202:0) break;; esac
    [ "$code" = 112101 ] && [ "$SECONDS" -lt "$deadline" ] || fv_fail "seed run HTTP $FV_HTTP_CODE code $code body=$(cat "$FV_RESP")"
    sleep 2
  done
  RID=$(jq -r '.data.runId // ""' "$FV_RESP")
  [ -n "$RID" ] && [ "$RID" != null ] || fv_fail 'seed run identity missing'
}

fv_wait_question() { # runId timeout label; sets QID
  local rid="$1" deadline=$((SECONDS+$2)) n
  while [ "$SECONDS" -lt "$deadline" ]; do
    fv_auth_http GET "/api/runs/$rid/questions?status=pending"
    if [ "$FV_HTTP_CODE" = 200 ] && [ "$(fv_code)" = 0 ]; then
      n=$(jq '.data | length' "$FV_RESP")
      if [ "$n" -ge 1 ]; then
        QID=$(jq -r '.data[0].questionId' "$FV_RESP")
        cp "$FV_RESP" "$EVIDENCE/question-$3.json"
        fv_ok "$3: pending question $QID"
        return 0
      fi
    fi
    sleep 1
  done
  fv_fail "$3: no pending question after $2 s"
}

fv_question_options() { # questionId → option count
  fv_sql "SELECT jsonb_array_length(coalesce(args::jsonb->'options','[]'::jsonb)) FROM run_questions WHERE id='$(fv_sql_literal "$1")'"
}

fv_answer() { # questionId answer label
  local body
  body=$(jq -cn --arg a "$2" '{answer:$a}')
  fv_auth_http POST "/api/questions/$1/answer" "$body"
  fv_expect 200 0 "$3"
}

fv_wait_run_complete() { # runId timeout label
  fv_wait_sql "SELECT status FROM runs WHERE id='$(fv_sql_literal "$1")'" complete "$2" "$3"
}

fv_wait_runlog_tool() { # runId toolName timeout label; sets RLOG_SEQ
  local deadline=$((SECONDS+$3)) seq
  RLOG_SEQ=''
  while [ "$SECONDS" -lt "$deadline" ]; do
    seq=$(fv_sql "SELECT min(seq) FROM runlog_entries WHERE run_id='$(fv_sql_literal "$1")' AND role='tool_call' AND payload::jsonb->>'name'='$2'")
    if [ -n "$seq" ] && [ "$seq" != "0" ]; then RLOG_SEQ=$seq; fv_ok "$4"; return 0; fi
    sleep 1
  done
  fv_fail "$4: no $2 tool_call in runlog after $3 s"
}

fv_frames() { # runId; sets FRAMES
  local rid="$1" off=0 nxt
  FRAMES=""
  while :; do
    fv_auth_http GET "/api/runs/$rid/frames?eventOffset=$off"
    FRAMES="$FRAMES$(cat "$FV_RESP")
"
    nxt=$(jq -r '.data.nextOffset // 0' "$FV_RESP")
    [ -z "$nxt" ] && nxt=0
    [ "$nxt" = "$off" ] && break
    off="$nxt"
  done
}

fv_expect_handoff_task() { # flowId label: 通知 resolved 且 task_id 指向 source_flow_id 关联行
  fv_wait_notification "$1" flow_waiting resolved 120
  fv_eq "$2 task link" 1 "$(fv_sql "SELECT count(*) FROM run_tasks WHERE source_flow_id='$(fv_sql_literal "$1")'")"
}

printf '=== signup + deterministic tenant ===\n'
fv_signup takerec

printf '=== live 1: recoveryOf 分支 ===\n'
fv_create_flow waiting
W1="$FID"; W1_SID="$SID"
fv_wait_status "$W1" waiting_user "$FV_TIMEOUT"
fv_wait_notification "$W1" flow_waiting pending 30
fv_send_seed "$W1_SID" "$W1"; R1="$RID"
fv_wait_question "$R1" 180 'live1-question'
opts=$(fv_question_options "$QID")
if [ "$opts" -ge 2 ] 2>/dev/null && [ "$opts" -le 4 ] 2>/dev/null; then
  fv_ok "live1 ask_user options 2–4 (n=$opts)"
else
  fv_fail "live1 ask_user options out of range: $opts"
fi
fv_frames "$R1"
qframes=$(printf '%s' "$FRAMES" | jq -s '[.[].data.frames[]? | select(.kind=="question")] | length')
fv_eq 'live1 question frame emitted' 1 "$qframes"
fv_answer "$QID" '重开新 Flow：start_flow(recoveryOf=旧FlowId)
补充：尽量复用旧 result.md 里已有的产物。' 'live1 answer'
fv_wait_run_complete "$R1" "$FV_TIMEOUT" 'live1 recovery run complete'
fv_wait_runlog_tool "$R1" read_flow 60 'live1 first beat read_flow tool_call'
r1_read="$RLOG_SEQ"
fv_wait_runlog_tool "$R1" ask_user 60 'live1 second beat ask_user tool_call'
r1_ask="$RLOG_SEQ"
[ -n "$r1_read" ] && [ -n "$r1_ask" ] && [ "$r1_read" -lt "$r1_ask" ] 2>/dev/null || fv_fail "live1 order: read_flow seq $r1_read not before ask_user seq $r1_ask"
fv_ok 'live1 read_flow precedes ask_user'
fv_wait_runlog_tool "$R1" start_flow 60 'live1 third beat start_flow tool_call'
fv_eq 'live1 start_flow recoveryOf targets old flow' 1 \
  "$(fv_sql "SELECT count(*) FROM runlog_entries WHERE run_id='$(fv_sql_literal "$R1")' AND role='tool_call' AND payload::jsonb->>'name'='start_flow' AND payload::jsonb->>'args' LIKE '%\"recoveryOf\":\"$(fv_sql_literal "$W1")\"%'")"
fv_wait_sql "SELECT status FROM flow_runs WHERE id='$(fv_sql_literal "$W1")'" handed_off 120 'live1 old flow handed_off'
NEW1=$(fv_sql "SELECT handoff_flow_id FROM flow_runs WHERE id='$(fv_sql_literal "$W1")'")
[ -n "$NEW1" ] && [ "$NEW1" != "0" ] || fv_fail 'live1 handoff_flow_id empty'
fv_wait_status "$NEW1" succeeded "$FV_TIMEOUT"
fv_eq 'live1 recovery chain linked' "$W1" "$(fv_sql "SELECT coalesce(recovery_of,'') FROM flow_runs WHERE id='$(fv_sql_literal "$NEW1")'")"
fv_wait_notification "$W1" flow_waiting resolved 60
printf 'FLOW_TAKEOVER_LIVE1 newFlow=%s\n' "$NEW1" | tee "$EVIDENCE/live1-conclusion.txt"

printf '=== live 2: Task 分支 ===\n'
fv_create_flow waiting
W2="$FID"; W2_SID="$SID"
fv_wait_status "$W2" waiting_user "$FV_TIMEOUT"
fv_send_seed "$W2_SID" "$W2"; R2="$RID"
fv_wait_question "$R2" 180 'live2-question'
fv_answer "$QID" '转成会话 Task：在本会话把剩余工作做完
补充：沿用旧 goal，别改脚本方向。' 'live2 answer'
fv_wait_run_complete "$R2" "$FV_TIMEOUT" 'live2 recovery run complete'
fv_wait_runlog_tool "$R2" TaskCreate 60 'live2 TaskCreate tool_call'
TASK2=$(fv_sql "SELECT id FROM run_tasks WHERE source_flow_id='$(fv_sql_literal "$W2")' LIMIT 1")
[ -n "$TASK2" ] && [ "$TASK2" != "0" ] || fv_fail 'live2 run_tasks.source_flow_id row missing'
fv_ok "live2 run_tasks row task=$TASK2"
fv_wait_sql "SELECT status FROM flow_runs WHERE id='$(fv_sql_literal "$W2")'" handed_off 120 'live2 old flow handed_off'
fv_expect_handoff_task "$W2" 'live2'
fv_detail "$W2"
linked=$(jq -r --arg t "$TASK2" '[.data.linkedTaskIds[]?] | index($t) != null' "$FV_RESP")
fv_eq 'live2 detail linkedTaskIds contains the task' true "$linked"
cp "$FV_RESP" "$EVIDENCE/live2-detail.json"

printf '=== live 3: 暂不接手 ===\n'
fv_create_flow waiting
W3="$FID"; W3_SID="$SID"
fv_wait_status "$W3" waiting_user "$FV_TIMEOUT"
fv_send_seed "$W3_SID" "$W3"; R3="$RID"
fv_wait_question "$R3" 180 'live3-question'
fv_answer "$QID" '先不处理：本轮不动，Flow 保持 waiting_user' 'live3 answer'
fv_wait_run_complete "$R3" "$FV_TIMEOUT" 'live3 recovery run complete'
fv_wait_sql "SELECT count(*) FROM run_tasks WHERE source_flow_id='$(fv_sql_literal "$W3")'" 0 30 'live3 no linked Task'
fv_wait_sql "SELECT count(*) FROM flow_runs WHERE recovery_of='$(fv_sql_literal "$W3")' AND deleted_at IS NULL" 0 30 'live3 no recovery Flow'
fv_eq 'live3 old flow still waiting_user' waiting_user "$(fv_sql "SELECT status FROM flow_runs WHERE id='$(fv_sql_literal "$W3")'")"
fv_wait_notification "$W3" flow_waiting pending 30
printf 'FLOW_TAKEOVER_LIVE3 deferred: flow=%s notification stays pending\n' "$W3" | tee "$EVIDENCE/live3-conclusion.txt"

printf '=== live 4: 放弃回归（既有行为复跑）===\n'
fv_create_flow waiting
W4="$FID"; W4_SID="$SID"
fv_wait_status "$W4" waiting_user "$FV_TIMEOUT"
fv_auth_http POST "/api/flows/$W4/abandon" '{}'
fv_expect 202 0 'live4 abandon accepted'
fv_wait_status "$W4" stopped 120
fv_wait_notification "$W4" flow_waiting resolved 120
fv_ok 'live4 abandon regression green'

printf 'FLOW_TAKEOVER_RECOVERY_LIVE_PASS=%s FAIL=%s\n' "$FV_P" "$FV_F"
[ "$FV_F" = 0 ]
printf 'FLOW_TAKEOVER_EVIDENCE=%s\n' "$EVIDENCE"
