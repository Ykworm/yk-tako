#!/usr/bin/env bash
# flow_incident_live.sh — outcome_unknown 处理活体（施工包 §13.3）：
#   同 run 两项 + 跨 call 一项未知（用 SQL 造 incident 夹具：工具调用本身不真执行）；
#   逐项处理不自动恢复；全部处理后显式继续；stop/resolve 并发；file/journal_result/abandon。
#   注：incident 的**扫描**（真实 expired running/error run 的 journal 扫描）由
#   go test 钉住；本活体验证 resolve 端点的状态机、CAS 与证据验证。
set -euo pipefail
cd "$(dirname "$0")"
source ./flow_live_lib.sh

echo "═══ 1) 注册 + 建项目 + 造三夹具（同 call 两项 + 另一 call 一项） ═══"
ml_signup flow
WID=$(curl -sS -X POST "$B/api/workspaces" -H "Authorization: Bearer $TOK" \
  -H 'Content-Type: application/json' -d '{"name":"flow-incident"}' | jq -r '.data.workspace.id')
RANDOM_SUFFIX="$(date +%s)_$RANDOM"
FID="fl_inc_$RANDOM_SUFFIX"
CALLA="fc_a_$RANDOM_SUFFIX"
CALLB="fc_b_$RANDOM_SUFFIX"
UID_=$ML_UID
TEN_=$($PSQL "$DSN" -tAc "SELECT tenant_id FROM tenant_members WHERE user_id='$UID_' LIMIT 1")
SID_=$($PSQL "$DSN" -qAtc "SELECT id FROM sessions WHERE tenant_id='$TEN_' AND deleted_at IS NULL LIMIT 1" | tr -d '[:space:]')
[ -n "$SID_" ] || { SID_=$($PSQL "$DSN" -qAtc "INSERT INTO sessions (id, title, tenant_id, user_id, visibility, kind, created_at) VALUES ('s_fl_inc_' || floor(random()*100000)::text, 'inc', '$TEN_', '$UID_', 'private', 'chat', now()) RETURNING id" | tr -d '[:space:]'); }
$PSQL "$DSN" -q -c "DELETE FROM flow_agent_calls WHERE flow_id='$FID'"
$PSQL "$DSN" -q -c "DELETE FROM flow_runs WHERE id='$FID'"
INC='{"items":[{"incidentId":"fi_a1","status":"pending","runId":"r_child1","journalSeq":3,"toolCallId":"c1","toolName":"write_file","args":{"path":"reports/a.md"},"decision":"","verification":null,"evidence":null,"injectedResult":null,"resolvedBy":"","resolvedAt":null},{"incidentId":"fi_a2","status":"pending","runId":"r_child1","journalSeq":5,"toolCallId":"c2","toolName":"edit_file","args":{"path":"reports/a.md"},"decision":"","verification":null,"evidence":null,"injectedResult":null,"resolvedBy":"","resolvedAt":null}]}'
INC2='{"items":[{"incidentId":"fi_b1","status":"pending","runId":"r_child2","journalSeq":2,"toolCallId":"c1","toolName":"bash","args":{"command":"ls"},"decision":"","verification":null,"evidence":null,"injectedResult":null,"resolvedBy":"","resolvedAt":null}]}'
$PSQL "$DSN" -q <<SQL
INSERT INTO flow_runs (id, tenant_id, user_id, workspace_id, source_kind, source_session_id, source_run_id,
  create_idempotency_key, goal, status, script, args_json, allow_agents, agent_snapshot_json, created_at, updated_at)
VALUES ('$FID', '$TEN_', '$UID_', '$WID', 'flow_slash', '$SID_', 'r_inc_$RANDOM_SUFFIX', 'k_inc_$RANDOM_SUFFIX', 'incident 夹具',
  'needs_review', 'return 1;', '{}', '[]', '{}', now(), now())
ON CONFLICT DO NOTHING;
INSERT INTO flow_agent_calls (id, flow_id, call_seq, agent_name, prompt, options_json, status, incident_json, incident_version, created_step_seq, created_at, updated_at)
VALUES ('$CALLA', '$FID', 1, 'researcher', '写报告', '{"agent":"researcher","key":"a","label":"","outputSchema":null}', 'outcome_unknown', '$INC', 0, 1, now(), now())
ON CONFLICT DO NOTHING;
INSERT INTO flow_agent_calls (id, flow_id, call_seq, agent_name, prompt, options_json, status, incident_json, incident_version, created_step_seq, created_at, updated_at)
VALUES ('$CALLB', '$FID', 2, 'researcher', '另一调用', '{"agent":"researcher","key":"b","label":"","outputSchema":null}', 'outcome_unknown', '$INC2', 0, 1, now(), now())
ON CONFLICT DO NOTHING;
SQL
# 造文件按 doc/76 布局初始化项目容器（layout.json 先写 → 两棵树 → content/reports/a.md）。
# 手工只 mkdir 不写 layout.json 会留下裸目录，读入口按「需要迁移」拒绝。
PROJ="${TAKO_WS_ROOT:-../tmp/workspace-flow}/tenants/$TEN_/workspaces/$WID"
mkdir -p "$PROJ/content/reports" "$PROJ/runtime"
if [ ! -f "$PROJ/layout.json" ]; then
  printf '{"formatVersion":1}' > "$PROJ/layout.json"
fi
printf "报告正文 v1\n" > "$PROJ/content/reports/a.md"
SHA=$(shasum -a 256 "$PROJ/content/reports/a.md" | awk '{print $1}')

echo "═══ 2) 处理第一项（file 证据）→ Flow 仍 needs_review（另两项 pending） ═══"
R=$(curl -sS -X POST "$B/api/flows/$FID/calls/$CALLA/resolve" -H "Authorization: Bearer $TOK" \
  -H 'Content-Type: application/json' \
  -d "{\"incidentVersion\":0,\"incidentId\":\"fi_a1\",\"decision\":\"accept_evidence\",\"evidence\":{\"kind\":\"file\",\"path\":\"reports/a.md\",\"sha256\":\"$SHA\"}}")
echo "$R" | jq -c '.data'
fl_assert_eq "$(printf '%s' "$R" | jq -r '.data.status')" "needs_review" "还有 pending → 保持 needs_review"
fl_assert_eq "$(printf '%s' "$R" | jq -r '.data.incidentVersion')" "1" "version+1"
MODEL_CALLS=$($PSQL "$DSN" -tAc \
  "SELECT COUNT(*) FROM runs r JOIN sessions s ON s.id=r.session_id WHERE s.kind='flow_agent'")
echo "flow_agent 会话的 run 数（不该被 resolve 启动模型）=$MODEL_CALLS"

echo "═══ 3) 证据错误（sha 不符）→ 409 120103 且版本不动 ═══"
R2=$(curl -sS -X POST "$B/api/flows/$FID/calls/$CALLA/resolve" -H "Authorization: Bearer $TOK" \
  -H 'Content-Type: application/json' \
  -d '{"incidentVersion":1,"incidentId":"fi_a2","decision":"accept_evidence","evidence":{"kind":"file","path":"reports/a.md","sha256":"0000000000000000000000000000000000000000000000000000000000000000"}}')
fl_assert_eq "$(printf '%s' "$R2" | jq -r '.code')" "120103" "错误证据被拒"

echo "═══ 4) journal_result 证据接受第二项 ═══"
$PSQL "$DSN" -q -c "INSERT INTO run_journal (run_id, epoch, role, text, tool_calls, tool_call_id, tool_name, args, model, usage, created_at) VALUES ('r_child1', 1, 'tool_result', '写入完成：reports/a.md（人工核验随附）', '', 'c2', 'edit_file', '{}', '', '', now()) ON CONFLICT DO NOTHING"
R3=$(curl -sS -X POST "$B/api/flows/$FID/calls/$CALLA/resolve" -H "Authorization: Bearer $TOK" \
  -H 'Content-Type: application/json' \
  -d '{"incidentVersion":1,"incidentId":"fi_a2","decision":"accept_evidence","evidence":{"kind":"journal_result","journalSeq":'"$($PSQL "$DSN" -tAc "SELECT seq FROM run_journal WHERE run_id='r_child1' AND tool_call_id='c2' LIMIT 1")"'}}')
fl_assert_eq "$(printf '%s' "$R3" | jq -r '.data.incidentVersion')" "2" "第二项接受 version=2"

echo "═══ 5) 同版本双提交 → 409 120104 ═══"
R4=$(curl -sS -X POST "$B/api/flows/$FID/calls/$CALLA/resolve" -H "Authorization: Bearer $TOK" \
  -H 'Content-Type: application/json' \
  -d '{"incidentVersion":1,"incidentId":"fi_a2","decision":"accept_evidence","evidence":{"kind":"journal_result","journalSeq":1}}')
fl_assert_eq "$(printf '%s' "$R4" | jq -r '.code')" "120104" "CAS 拦住旧版本"

echo "═══ 6) 处理跨 call 项（abandon 整个 call fc_b）→ 全清 → paused ═══"
R5=$(curl -sS -X POST "$B/api/flows/$FID/calls/$CALLB/resolve" -H "Authorization: Bearer $TOK" \
  -H 'Content-Type: application/json' \
  -d '{"incidentVersion":0,"incidentId":"","decision":"abandon","evidence":null}')
fl_assert_eq "$(printf '%s' "$R5" | jq -r '.data.status')" "paused" "全部处理完 → paused"
AB=$(fl_pg "SELECT status FROM flow_agent_calls WHERE id='$CALLB'")
fl_assert_eq "$AB" "failed" "abandon 后 call=failed/outcome_abandoned"

echo "═══ 7) 模型调用次数不增加 ═══"
MODEL_CALLS2=$($PSQL "$DSN" -tAc \
  "SELECT COUNT(*) FROM runs r JOIN sessions s ON s.id=r.session_id WHERE s.kind='flow_agent'")
fl_assert_eq "$MODEL_CALLS2" "$MODEL_CALLS" "resolve 从不启动模型"

echo "═══ 8) stop 从 paused 直接停（error_code 空 → stopped；夹具脚本 return 1 会被 driver 秒成功，所以先停再验） ═══"
R_STOP=$(curl -sS -X POST "$B/api/flows/$FID/stop" -H "Authorization: Bearer $TOK")
ST8=$(printf '%s' "$R_STOP" | jq -r '.data.status // ""')
fl_assert_eq "$ST8" "stopping" "stop 从 paused → stopping"
for i in $(seq 1 15); do
  ST=$(fl_pg "SELECT status FROM flow_runs WHERE id='$FID'")
  [ "$ST" != "stopping" ] && break
  sleep 2
done
fl_assert_eq "$ST" "stopped" "停止收口（error_code 空 → stopped）"

echo "═══ 9) 公共 run resume 打 flow_agent 会话 → 409 120103 ═══"
CHILD_SID=$($PSQL "$DSN" -tAc "SELECT execution_session_id FROM flow_agent_calls WHERE id='$CALLA'")
if [ -n "$CHILD_SID" ]; then
  CHILD_RUN=$($PSQL "$DSN" -tAc "SELECT id FROM runs WHERE session_id='$CHILD_SID' LIMIT 1")
  if [ -n "$CHILD_RUN" ]; then
    R7=$(curl -sS -X POST "$B/api/runs/$CHILD_RUN/resume" -H "Authorization: Bearer $TOK")
    fl_assert_eq "$(printf '%s' "$R7" | jq -r '.code')" "120103" "公共恢复入口拒绝 flow_agent"
  fi
fi

echo "═══ 清理夹具 ═══"
$PSQL "$DSN" -q -c "DELETE FROM flow_agent_calls WHERE flow_id='$FID'"
$PSQL "$DSN" -q -c "DELETE FROM flow_runs WHERE id='$FID'"

echo "═══ flow_incident_live 全部断言通过 ═══"
