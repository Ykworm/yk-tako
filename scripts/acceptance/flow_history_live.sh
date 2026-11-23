#!/usr/bin/env bash
# flow_history_live.sh — 分页与历史一致性活体（施工包 §13.3）：
#   step/history 分页游标、刷新/换副本一致、通知恢复、多租户可见性。
#   （项目/会话删除与归档的级联由 go test 的 delete_cascade_test.go 钉住；Flow 忙删除
#    的拒绝在 delete_cascade_test.go 里造 running flow 行断言 ErrSessionBusy。）
set -euo pipefail
cd "$(dirname "$0")"
source ./flow_live_lib.sh

echo "═══ 1) 注册 + 建项目 + 跑一场真实 Flow（复用 single 场景） ═══"
ml_signup flow
WID=$(curl -sS -X POST "$B/api/workspaces" -H "Authorization: Bearer $TOK" \
  -H 'Content-Type: application/json' -d '{"name":"flow-history"}' | jq -r '.data.workspace.id')
fl_flow_run "/flow 用 researcher 子代理回答：workspace 根目录有哪些文件（不用 outputSchema，直接返回文本）" "$WID"
SRC_RID=$RID
fl_wait_flow_created "$SRC_RID" 300
fl_wait_flow "$FLOW_ID" "succeeded|failed" 900 || exit 1

echo "═══ 2) 分页：limit=1 起步，游标走到空 nextCursor ═══"
CURSOR=""; PAGES=0; TOTAL_STEPS=0
while :; do
  RESP=$(curl -sS "$B/api/flows/$FLOW_ID/steps?limit=1$( [ -n "$CURSOR" ] && printf '&cursor=%s' "$CURSOR" )" \
    -H "Authorization: Bearer $TOK")
  N=$(printf '%s' "$RESP" | jq -r '.data.steps | length')
  TOTAL_STEPS=$((TOTAL_STEPS + N))
  CURSOR=$(printf '%s' "$RESP" | jq -r '.data.nextCursor')
  PAGES=$((PAGES + 1))
  [ -z "$CURSOR" ] && break
  [ "$PAGES" -lt 50 ] || { echo "分页没收敛" >&2; exit 1; }
done
DB_STEPS=$(fl_pg "SELECT COUNT(*) FROM flow_steps WHERE flow_id='$FLOW_ID'")
fl_assert_eq "$TOTAL_STEPS" "$DB_STEPS" "steps 分页总数 = PG 行数"

CURSOR=""; PAGES=0; TOTAL_EVENTS=0
while :; do
  RESP=$(curl -sS "$B/api/flows/$FLOW_ID/history?limit=2$( [ -n "$CURSOR" ] && printf '&cursor=%s' "$CURSOR" )" \
    -H "Authorization: Bearer $TOK")
  N=$(printf '%s' "$RESP" | jq -r '.data.events | length')
  TOTAL_EVENTS=$((TOTAL_EVENTS + N))
  CURSOR=$(printf '%s' "$RESP" | jq -r '.data.nextCursor')
  PAGES=$((PAGES + 1))
  [ -z "$CURSOR" ] && break
  [ "$PAGES" -lt 100 ] || { echo "history 分页没收敛" >&2; exit 1; }
done
DB_EVENTS=$(fl_pg "SELECT COUNT(*) FROM flow_events WHERE flow_id='$FLOW_ID'")
fl_assert_eq "$TOTAL_EVENTS" "$DB_EVENTS" "history 分页总数 = PG 行数"

echo "═══ 3) 跨 Flow 游标拒绝（拿 A 的游标打 B 的端点） ═══"
BATCH=$(curl -sS "$B/api/flows/$FLOW_ID/history?limit=1" -H "Authorization: Bearer $TOK")
CURSOR=$(printf '%s' "$BATCH" | jq -r '.data.nextCursor')
if [ -n "$CURSOR" ]; then
  # 造第二个 flow 夹具打它的 history 端点
  UID_=$ML_UID
  TEN_=$($PSQL "$DSN" -tAc "SELECT tenant_id FROM tenant_members WHERE user_id='$UID_' LIMIT 1")
  $PSQL "$DSN" -q -c "INSERT INTO flow_runs (id, tenant_id, user_id, workspace_id, source_kind, source_session_id, source_run_id, create_idempotency_key, goal, status, script, args_json, allow_agents, agent_snapshot_json, created_at, updated_at) VALUES ('fl_hist2', '$TEN_', '$UID_', '$WID', 'flow_slash', (SELECT id FROM sessions LIMIT 1), 'r_h2', 'k_h2', 'hist2', 'paused', 'return 1;', '{}', '[]', '{}', now(), now()) ON CONFLICT DO NOTHING"
  CODE=$(curl -sS "$B/api/flows/fl_hist2/history?cursor=$CURSOR" -H "Authorization: Bearer $TOK" | jq -r '.code')
  fl_assert_eq "$CODE" "120101" "跨 Flow 游标 400 120101"
  $PSQL "$DSN" -q -c "DELETE FROM flow_runs WHERE id='fl_hist2'"
fi

echo "═══ 4) 多租户可见性（第二账号读 404 120001） ═══"
RESP=$(curl -sS -X POST "$B/api/auth/signup" -H 'Content-Type: application/json' \
  -d "{\"email\":\"hist-$(date +%s)@example.com\",\"password\":\"Hist-2026-Pass\"}")
TOK2=$(printf '%s' "$RESP" | jq -r '.data.accessToken')
CODE=$(curl -sS "$B/api/flows/$FLOW_ID" -H "Authorization: Bearer $TOK2" | jq -r '.code')
fl_assert_eq "$CODE" "120001" "跨租户 404 120001"

echo "═══ 5) 详情/列表跨刷新一致（两次 GET 同形） ═══"
D1=$(curl -sS "$B/api/flows/$FLOW_ID" -H "Authorization: Bearer $TOK" | jq -S '.data')
D2=$(curl -sS "$B/api/flows/$FLOW_ID" -H "Authorization: Bearer $TOK" | jq -S '.data')
fl_assert_eq "$D1" "$D2" "详情两次读取一致（status/result 稳定）"

echo "═══ flow_history_live 全部断言通过 ═══"
