#!/usr/bin/env bash
# dialogue_hybrid_workspace_lifecycle_live.sh — 历史对话混合检索（doc/104 批次 1）
# 项目归属生命周期活体：会话改项目（move）与删项目（delete）必须把 ES／Milvus
# 的项目元数据收敛到与 PG 一致，不能只看 PG 任务行。
#
# 真实走完：
#   1. 建项目 A／B + SQL 造 complete run（不打模型）→ 等 chunk + upsert outbox
#      + ES／Milvus 都收敛
#   2. PATCH 会话 A→B：等 move 任务终态，两个目标共用 event_id，ES 与 Milvus
#      的 workspace_id 都变成 B；再解绑，外部项目归属清空
#   3. DELETE 项目 A（run 的 workspace_id 在 Acquire 时写入，会话挪走不解绑
#      这一列）：等 delete 任务终态，PG chunk=0、delete 任务行仍在、ES 文档
#      不存在、Milvus 对应实体不存在
#
# hybrid 关的分支由 Go 测试覆盖，本脚本不伪造第二套配置。
# 不调用 /api/dev/reset，不碰开发库 tako，只 destroy 自己 init 的环境。
#
# 用法：
#   bash scripts/acceptance/dialogue_hybrid_workspace_lifecycle_live.sh
# 参数化：DH_ENV_NAME、DH_PORT、DH_REDIS_DB、TAKO_ENV、TAKO_PSQL、TAKO_PG_HOST/PORT。
# 依赖：本机 PG（默认 5433）、.env 里的 ES／Milvus／Redpanda。缺任一侧前置检查非零退出。
set -uo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
UP="$ROOT/scripts/acceptance/dialogue_hybrid_up.sh"
LIB="$ROOT/scripts/acceptance/dialogue_hybrid_live_lib.sh"
EINO="$ROOT/yk-tako-eino"
ENV_FILE="${TAKO_ENV:-$EINO/.env}"
PSQL="${TAKO_PSQL:-$HOME/dev/ykcode/learn-golang/otel-ch-native/bin/postgres/bin/psql}"
PG_HOST="${TAKO_PG_HOST:-127.0.0.1}"; PG_PORT="${TAKO_PG_PORT:-5433}"
PORT="${DH_PORT:-8950}"
RDB="${DH_REDIS_DB:-14}"
ENV_MAIN="${DH_ENV_NAME:-lifecycle$(date +%m%d%H%M%S)}"

SCRATCH="$(mktemp -d "${TMPDIR:-/tmp}/dh-lifecycle.XXXXXX")"
EVIDENCE="$SCRATCH/evidence"
mkdir -p "$EVIDENCE"
DH_PSQL="$PSQL"; DH_ENV_FILE="$ENV_FILE"; DH_NAME="$ENV_MAIN"
# shellcheck disable=SC1090
source "$LIB"

cleanup() {
  set +u
  echo ""
  echo "===== 清理（只删本脚本创建的东西）====="
  echo "  证据目录 ${EVIDENCE:-} (EXIT 后随 scratch 删除)"
  bash "$UP" stop "$ENV_MAIN" 2>/dev/null | sed 's/^/  /'
  bash "$UP" destroy "$ENV_MAIN" 2>/dev/null | sed 's/^/  /'
  rm -rf "${SCRATCH:-}"
}
trap cleanup EXIT

fail_fast() { echo "基础设施前置检查失败：$*"; exit 1; }
die_step() { echo "步骤失败：$*"; dh_summary; exit 1; }

echo "===== 前置检查 ====="
[ -f "$ENV_FILE" ] || fail_fast ".env 不在 $ENV_FILE"
"$PSQL" "host=$PG_HOST port=$PG_PORT dbname=postgres sslmode=disable" -qAt -c "SELECT 1" >/dev/null 2>&1 \
  || fail_fast "psql 连不上 $PG_HOST:$PG_PORT"
dh_es_conf "$ENV_FILE"
[ -n "$DH_ES_URL" ] || fail_fast ".env 缺 TAKO_ES_URL"
curl -s -o /dev/null -u "$DH_ES_USER:$DH_ES_PASS" "$DH_ES_URL" || fail_fast "ES 不可达"
echo "✓ PG/ES/.env 就绪"

echo ""
echo "===== 起环境（init + 引擎 hybrid）====="
bash "$UP" init "$ENV_MAIN" | sed 's/^/  /' || fail_fast "init 失败"
STATE_MAIN="${TMPDIR:-/tmp}/tako-dialogue-eval/$ENV_MAIN/state.env"
# shellcheck disable=SC1090
source "$STATE_MAIN"
DH_PG_DSN="$DH_PG_DSN"; DH_WS="$DH_WS"; DH_ES_INDEX="$DH_ES_INDEX"; DH_MILVUS_COLL="$DH_MILVUS_COLL"; DH_EVAL_BIN="$DH_EVAL_BIN"

BASE="http://127.0.0.1:$PORT"
bash "$UP" start "$ENV_MAIN" --tag a --port "$PORT" --redis-db "$RDB" --mode hybrid | sed 's/^/  /' \
  || fail_fast "引擎起不来"

dh_signup "$BASE" lc
TOK="$DH_TOK"
WSA="$(dh_mk_ws "$BASE" "$TOK" dh-lifecycle-a)"
WSB="$(dh_mk_ws "$BASE" "$TOK" dh-lifecycle-b)"
[ -n "$WSA" ] && [ -n "$WSB" ] && ok "项目 A=$WSA B=$WSB" || die_step "建项目失败"

SID="s${ENV_MAIN}lc"; RID="r${ENV_MAIN}lc"

save() { # save <stem> <text> — 把一步的证据落到 scratch
  printf '%s\n' "$2" > "$EVIDENCE/$1"
}

# dh_wait_kind_settled <run_id> <kind> <timeout_sec>
# 该 run 的指定 kind 两条目标任务都已终态（done/failed 且 done_at 非空），且至少有一行。
dh_wait_kind_settled() {
  local rid="$1" kind="$2" timeout="${3:-180}"
  local waited=0
  while [ "$waited" -lt "$timeout" ]; do
    local rows unsettled
    rows="$(dh_sql "SELECT count(*) FROM dialogue_index_jobs WHERE run_id='$rid' AND kind='$kind'")"
    unsettled="$(dh_sql "SELECT count(*) FROM dialogue_index_jobs
      WHERE run_id='$rid' AND kind='$kind' AND (status NOT IN ('done','failed') OR done_at IS NULL)")"
    [ "$unsettled" = "0" ] && [ "${rows:-0}" -ge 1 ] && return 0
    sleep 1; waited=$((waited+1))
  done
  return 1
}

# dh_es_ws <index> <run_id> → workspace_id；文档不存在打印 MISSING
dh_es_ws() {
  local idx="$1" rid="$2"
  dh_es POST "/$idx/_refresh" >/dev/null 2>&1 || true
  dh_es GET "/$idx/_doc/$rid" | python3 -c '
import json,sys
try:
    d=json.load(sys.stdin)
except Exception:
    print("MISSING"); raise SystemExit
if not d.get("found"):
    print("MISSING")
else:
    print((d.get("_source") or {}).get("workspace_id",""))
'
}

# dh_wait_es_ws <index> <run_id> <want> <timeout>
dh_wait_es_ws() {
  local idx="$1" rid="$2" want="$3" timeout="${4:-120}"
  local waited=0 got=""
  while [ "$waited" -lt "$timeout" ]; do
    got="$(dh_es_ws "$idx" "$rid")"
    [ "$got" = "$want" ] && { echo "$got"; return 0; }
    sleep 2; waited=$((waited+2))
  done
  echo "$got"
  return 1
}

# dh_wait_mil_expr <expr> <want_count> <timeout>
dh_wait_mil_expr() {
  local expr="$1" want="$2" timeout="${3:-120}"
  local waited=0 got=""
  while [ "$waited" -lt "$timeout" ]; do
    got="$(dh_eval count -collection "$DH_MILVUS_COLL" -expr "$expr" 2>/dev/null || echo "")"
    [ "$got" = "$want" ] && { echo "$got"; return 0; }
    sleep 2; waited=$((waited+2))
  done
  echo "$got"
  return 1
}

dump_pg() { # dump_pg <stem>
  save "${1}_jobs.sql.txt" "$(dh_sql "SELECT kind, target, status, event_id, coalesce(workspace_id,'') AS workspace_id, published_at IS NOT NULL AS pub
    FROM dialogue_index_jobs WHERE run_id='$RID' ORDER BY kind, target")"
  save "${1}_chunks.sql.txt" "$(dh_sql "SELECT count(*) FROM dialogue_chunks WHERE run_id='$RID'")"
}

echo ""
echo "═══ 1. 建项目 A／B + complete run，等 chunk／upsert／ES／Milvus 收敛 ═══"
dh_seed_run "$SID" "$RID" "'$WSA'" \
  "生命周期项目归属怎么改" "把这场会话从项目 A 挪到项目 B，外部索引的 workspace_id 必须跟着变" \
  "删项目呢" "删项目 A 之后 chunk 清掉，ES 文档和 Milvus 行也必须消失"
dh_wait_jobs_settled "$RID" 180 && ok "upsert 任务收敛（done）" || die_step "upsert 任务 180s 未收敛"

CHUNK_N="$(dh_sql "SELECT count(*) FROM dialogue_chunks WHERE run_id='$RID'")"
eq "$CHUNK_N" "1" "PG dialogue_chunks 恰好 1 行"
dump_pg "01_seed"
save "01_seed_status.json" "$(dh_api_at "$BASE" "$TOK" GET "/api/dev/dialogue-retrieval/status")"

ES_N=""; MIL_N=""; w1=0
while [ "$w1" -lt 120 ]; do
  dh_es POST "/$DH_ES_INDEX/_refresh" >/dev/null 2>&1 || true
  ES_N="$(dh_es_count "$DH_ES_INDEX" '{"query":{"term":{"run_id":"'"$RID"'"}}}')"
  MIL_N="$(dh_eval count -collection "$DH_MILVUS_COLL" -expr "run_id == \"$RID\"" 2>/dev/null || echo "")"
  [ "$ES_N" = "1" ] && [ "$MIL_N" = "1" ] && break
  sleep 2; w1=$((w1+2))
done
save "01_seed_es_count.txt" "$ES_N"
save "01_seed_milvus_count.txt" "$MIL_N"
eq "$ES_N" "1" "ES 文档恰好 1 份"
eq "$MIL_N" "1" "Milvus 实体恰好 1 行"
[ "$ES_N" = "1" ] && [ "$MIL_N" = "1" ] || die_step "外部索引未收敛（ES=$ES_N Milvus=$MIL_N）"

ES_WS0="$(dh_es_ws "$DH_ES_INDEX" "$RID")"
save "01_seed_es_workspace.txt" "$ES_WS0"
eq "$ES_WS0" "$WSA" "ES workspace_id 初始为项目 A"
MIL_A="$(dh_eval count -collection "$DH_MILVUS_COLL" -expr "run_id == \"$RID\" && workspace_id == \"$WSA\"" 2>/dev/null || echo "")"
eq "$MIL_A" "1" "Milvus workspace_id 初始为项目 A"

echo ""
echo "═══ 2. 会话 A → B：move 任务终态 + 外部项目元数据变成 B ═══"
MOVE_HTTP="$(dh_api_at "$BASE" "$TOK" PATCH "/api/sessions/$SID" '{"workspaceId":"'"$WSB"'"}')"
save "02_move_http.json" "$MOVE_HTTP"
MOVE_CODE="$(echo "$MOVE_HTTP" | python3 -c 'import json,sys;print(json.load(sys.stdin).get("code"))' 2>/dev/null || echo ERR)"
eq "$MOVE_CODE" "0" "PATCH 会话 A→B HTTP 信封 code=0"
[ "$MOVE_CODE" = "0" ] || die_step "PATCH 会话 A→B 失败（code=$MOVE_CODE body=$MOVE_HTTP）"

dh_wait_kind_settled "$RID" "move" 180 && ok "move 任务终态" || die_step "move 任务 180s 未收敛"
dump_pg "02_move"
EVT_ES="$(dh_sql "SELECT event_id FROM dialogue_index_jobs WHERE run_id='$RID' AND kind='move' AND target='es'")"
EVT_MIL="$(dh_sql "SELECT event_id FROM dialogue_index_jobs WHERE run_id='$RID' AND kind='move' AND target='milvus'")"
eq "$EVT_ES" "$EVT_MIL" "move 两个目标共用 event_id"
[ -n "$EVT_ES" ] && ok "move event_id=$EVT_ES" || no "move event_id 为空"
PG_MOVE_WS="$(dh_sql "SELECT workspace_id FROM dialogue_index_jobs WHERE run_id='$RID' AND kind='move' AND target='es'")"
eq "$PG_MOVE_WS" "$WSB" "PG move 任务 workspace_id=B"

ES_WSB="$(dh_wait_es_ws "$DH_ES_INDEX" "$RID" "$WSB" 120)"
save "02_move_es_workspace.txt" "$ES_WSB"
eq "$ES_WSB" "$WSB" "ES workspace_id 变为项目 B"
MIL_B="$(dh_wait_mil_expr "run_id == \"$RID\" && workspace_id == \"$WSB\"" "1" 120)"
save "02_move_milvus_b.txt" "$MIL_B"
eq "$MIL_B" "1" "Milvus workspace_id 变为项目 B"
[ "$ES_WSB" = "$WSB" ] && [ "$MIL_B" = "1" ] || die_step "move 后外部索引未变成 B"

echo ""
echo "═══ 2b. 解绑：外部项目归属清空 ═══"
UNBIND_HTTP="$(dh_api_at "$BASE" "$TOK" PATCH "/api/sessions/$SID" '{"workspaceId":""}')"
save "02b_unbind_http.json" "$UNBIND_HTTP"
UNBIND_CODE="$(echo "$UNBIND_HTTP" | python3 -c 'import json,sys;print(json.load(sys.stdin).get("code"))' 2>/dev/null || echo ERR)"
eq "$UNBIND_CODE" "0" "PATCH 解绑 HTTP 信封 code=0"
[ "$UNBIND_CODE" = "0" ] || die_step "PATCH 解绑失败（code=$UNBIND_CODE body=$UNBIND_HTTP）"

dh_wait_kind_settled "$RID" "move" 180 && ok "解绑 move 任务终态" || die_step "解绑 move 180s 未收敛"
dump_pg "02b_unbind"
PG_UN_WS="$(dh_sql "SELECT coalesce(workspace_id,'') FROM dialogue_index_jobs WHERE run_id='$RID' AND kind='move' AND target='es'")"
eq "$PG_UN_WS" "" "PG move 任务 workspace_id 空串（解绑）"

ES_UN="$(dh_wait_es_ws "$DH_ES_INDEX" "$RID" "" 120)"
save "02b_unbind_es_workspace.txt" "$ES_UN"
eq "$ES_UN" "" "ES workspace_id 清空"
# 实体还在，只是归属空了：B 上为 0，空串上为 1。
MIL_B_GONE="$(dh_wait_mil_expr "run_id == \"$RID\" && workspace_id == \"$WSB\"" "0" 120)"
eq "$MIL_B_GONE" "0" "Milvus 不再挂在项目 B"
MIL_EMPTY="$(dh_wait_mil_expr "run_id == \"$RID\" && workspace_id == \"\"" "1" 120)"
save "02b_unbind_milvus_empty.txt" "$MIL_EMPTY"
eq "$MIL_EMPTY" "1" "Milvus workspace_id 空串（解绑后实体仍在）"
[ "$ES_UN" = "" ] && [ "$MIL_EMPTY" = "1" ] || die_step "解绑后外部项目归属未清空"

echo ""
echo "═══ 3. 删除项目 A：chunk=0、delete 任务保留、ES／Milvus 实体消失 ═══"
# run.workspace_id 在造 run 时写成 A，会话挪走不解绑这一列。删 A 才会走
# OnWorkspaceDeleted 的 chunk 删除 + delete outbox。
DEL_HTTP="$(dh_api_at "$BASE" "$TOK" DELETE "/api/workspaces/$WSA")"
save "03_delete_http.json" "$DEL_HTTP"
DEL_STATUS="$(echo "$DEL_HTTP" | python3 -c 'import json,sys;print((json.load(sys.stdin).get("data") or {}).get("status",""))' 2>/dev/null || echo ERR)"
eq "$DEL_STATUS" "deleted" "DELETE 项目 A data.status=deleted"
[ "$DEL_STATUS" = "deleted" ] || die_step "DELETE 项目 A 失败（$DEL_HTTP）"

# PG 级联在同一笔 HTTP 事务里：此时 chunk 必须已经是 0。级联软删会话后，
# 索引循环不再把这个 run 写回（doc/84 §6.3 删除持久性：自愈查询排除已软删会话，
# 否则 delete outbox 的收敛会被重新 upsert 抵消——本脚本首轮实跑实证）；
# chunk 断言仍在 DELETE 返回当下取，不等外部 delete 任务终态。
CHUNK_AFTER="$(dh_sql "SELECT count(*) FROM dialogue_chunks WHERE run_id='$RID'")"
eq "$CHUNK_AFTER" "0" "PG dialogue_chunks=0（级联当时）"
[ "$CHUNK_AFTER" = "0" ] || die_step "级联未删 chunk（count=$CHUNK_AFTER）"

dh_wait_kind_settled "$RID" "delete" 180 && ok "delete 任务终态" || die_step "delete 任务 180s 未收敛"
dump_pg "03_delete"
DEL_ROWS="$(dh_sql "SELECT count(*) FROM dialogue_index_jobs WHERE run_id='$RID' AND kind='delete'")"
[ "${DEL_ROWS:-0}" -ge 2 ] && ok "delete 任务行仍保留（$DEL_ROWS 行）" || no "delete 任务行丢失（$DEL_ROWS）"
DEL_EVT_ES="$(dh_sql "SELECT event_id FROM dialogue_index_jobs WHERE run_id='$RID' AND kind='delete' AND target='es'")"
DEL_EVT_MIL="$(dh_sql "SELECT event_id FROM dialogue_index_jobs WHERE run_id='$RID' AND kind='delete' AND target='milvus'")"
eq "$DEL_EVT_ES" "$DEL_EVT_MIL" "delete 两个目标共用 event_id"

ES_GONE=""; MIL_GONE=""; w3=0
while [ "$w3" -lt 120 ]; do
  dh_es POST "/$DH_ES_INDEX/_refresh" >/dev/null 2>&1 || true
  ES_GONE="$(dh_es_count "$DH_ES_INDEX" '{"query":{"term":{"run_id":"'"$RID"'"}}}')"
  MIL_GONE="$(dh_eval count -collection "$DH_MILVUS_COLL" -expr "run_id == \"$RID\"" 2>/dev/null || echo "")"
  [ "$ES_GONE" = "0" ] && [ "$MIL_GONE" = "0" ] && break
  sleep 2; w3=$((w3+2))
done
save "03_delete_es_count.txt" "$ES_GONE"
save "03_delete_milvus_count.txt" "$MIL_GONE"
eq "$ES_GONE" "0" "ES 文档不存在"
eq "$MIL_GONE" "0" "Milvus 实体不存在"
[ "$ES_GONE" = "0" ] && [ "$MIL_GONE" = "0" ] || die_step "delete 后外部索引未消失"

echo ""
echo "证据：$EVIDENCE"
ls -1 "$EVIDENCE" | sed 's/^/  /'
dh_summary
