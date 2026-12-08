#!/usr/bin/env bash
# model_slot_custom_url_live.sh —— 自定义地址 + 自己的钥匙（doc/109 第一包 M4/M5）。
#
# 场景（施工包 §12.2）：
#   起假模型（它会校验钥匙：TAKO_FLOW_FAKE_KEY 对不上回 401）。
#   用户甲的 agent 格填假模型的 /v1 地址加**对的**钥匙 → 跑一场（带工具、流式）→ 等抽取完成 → 都走通。
#   同一格**只把钥匙改成错的** → 再跑一场 → 这场**明确失败，错误里带 401**，**不悄悄落到别的模型**。
#   把这一格删掉 → effective 回到组织配置，行为与不填时一致。
#
# 证据：两场的回答原文与错误原文、model_call_logs 里的成功行与失败行、
#   GET /api/me/model-slots/effective 的三次返回、假模型收到的请求（工具面与流式）。
#
# 用法：
#   LC_ALL=C TAKO_PG_DSN="host=127.0.0.1 port=5433 dbname=tako_custom sslmode=disable" \
#   TAKO_PSQL="$HOME/dev/ykcode/learn-golang/otel-ch-native/bin/postgres/bin/psql" \
#     bash scripts/acceptance/model_slot_custom_url_live.sh
set -uo pipefail
export LC_ALL=C

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
# shellcheck disable=SC1090
source "$ROOT/scripts/acceptance/model_slot_live_lib.sh"

echo "===== 自定义地址 + 自己的钥匙活体（doc/109 第一包）====="
msl_preflight
msl_scratch
trap 'msl_stop' EXIT

if [ -n "${TAKO_BASE:-}" ]; then
  B="$TAKO_BASE"
  echo "  引擎（预起）：$B"
else
  MSL_ENGINE_PORT=$(msl_free_port "${TAKO_ENGINE_PORT:-8951}")
  msl_start_engine "$MSL_ENGINE_PORT"
  B="http://127.0.0.1:$MSL_ENGINE_PORT"
  echo "  引擎（自起）：$B（pid=$MSL_ENGINE_PID）"
fi
export TAKO_BASE="$B"

MSL_FAKE_PORT=$(msl_free_port "${TAKO_FAKE_PORT:-8952}")
TAKO_FLOW_FAKE_ECHO_MODEL=1 TAKO_FLOW_FAKE_LOG_TOOLS=1 msl_start_fake "$MSL_FAKE_PORT" "$MSL_FLOG" 0
FAKE_V1="http://127.0.0.1:$MSL_FAKE_PORT/v1"
echo "  假模型（自起）：http://127.0.0.1:$MSL_FAKE_PORT（pid=$MSL_FAKE_PID）"
echo "  假模型收到的请求（工具面 + 流式）："
grep "fake-model request" "$MSL_FLOG" | tail -5 | sed 's/^/    /'

# ── 组织与用户 ──────────────────────────────────────────────────────────────
ml_signup owner
TEN="$TEN"; TOK_OWNER="$TOK"; UID_OWNER="$ML_UID"

# ── 1. agent 格填自定义地址 + 对的钥匙 ─────────────────────────────────────
echo "  ① agent 格填自定义地址 + 对的钥匙"
RESP=$(msl_put_slot "$TOK" agent "fake/custom" "$FAKE_V1" openai "$MSL_FAKE_KEY")
eq "写 agent 格成功" "0" "$(printf '%s' "$RESP" | jq -r '.code')"
echo "    回显：$RESP"
EFF1=$(msl_effective "$TOK")
echo "    effective（第 1 次）：$EFF1"
eq "生效在用户级" "user" "$(printf '%s' "$EFF1" | jq -r '.data.slots.agent.level')"
eq "引用是 fake/custom" "fake/custom" "$(printf '%s' "$EFF1" | jq -r '.data.slots.agent.ref')"
eq "地址是自定义的那条" "$FAKE_V1" "$(printf '%s' "$EFF1" | jq -r '.data.slots.agent.baseUrl')"

ml_run "（活体）用自定义地址回一句就好。"
ml_wait_terminal 120 || no "第一场没到 terminal"
ml_frames
ANSWER1=$(msl_answer_of)
STATUS1=$(msl_terminal_status)
echo "    第一场的回答原文：$ANSWER1"
echo "    第一场的终态：$STATUS1"
eq "第一场走通（complete）" "complete" "$STATUS1"
case "$ANSWER1" in
  *custom*) ok "回答来自自定义地址上的那个模型（回答里报出了 custom）";;
  *) no "回答里没有 custom：$ANSWER1";;
esac
echo "    假模型收到的请求（证明工具面在、流式在）："
grep "fake-model request" "$MSL_FLOG" | tail -3 | sed 's/^/      /'
if grep "fake-model request .*tools=[1-9]" "$MSL_FLOG" >/dev/null 2>&1; then
  ok "这一场的请求带着工具（tools>0）"
else
  no "没看到带工具的请求"
fi

# 等抽取完成（postrun 任务跑完，抽取那一路也过了模型）
if msl_wait_jobs_kind postrun 240; then ok "第一场的抽取（postrun）240s 内收口"; else no "抽取没收口"; fi
echo "    模型调用日志（第一场）："
ml_sql_raw "SELECT purpose, origin, ref, key_fp, level, ok, error_code FROM model_call_logs WHERE tenant_id='$TEN' ORDER BY created_at" | sed 's/^/      /'
eq "成功行：agent 调用 ok" "1" "$(ml_sql "SELECT count(*) FROM model_call_logs WHERE tenant_id='$TEN' AND purpose='agent' AND ok")"
eq "成功行：抽取调用 ok" "1" "$(ml_sql "SELECT count(*) FROM model_call_logs WHERE tenant_id='$TEN' AND purpose='memory.extract' AND ok")"

# ── 2. 只把钥匙改成错的 → 这场明确失败 ────────────────────────────────────
echo "  ② 同一格只把钥匙改成错的"
BAD_KEY="wrong-key-$(date +%s)"
RESP=$(msl_put_slot "$TOK" agent "fake/custom" "$FAKE_V1" openai "$BAD_KEY")
eq "写错钥匙成功（这一格不校验钥匙，通不通要等真调）" "0" "$(printf '%s' "$RESP" | jq -r '.code')"
EFF2=$(msl_effective "$TOK")
echo "    effective（第 2 次）：$EFF2"
eq "地址没变（只换了钥匙）" "$FAKE_V1" "$(printf '%s' "$EFF2" | jq -r '.data.slots.agent.baseUrl')"
eq "引用没变" "fake/custom" "$(printf '%s' "$EFF2" | jq -r '.data.slots.agent.ref')"
eq "密钥指纹变了" "1" \
  "$( [ "$(printf '%s' "$EFF1" | jq -r '.data.slots.agent.keyFP')" != "$(printf '%s' "$EFF2" | jq -r '.data.slots.agent.keyFP')" ] && echo 1 || echo 0)"

ml_run "（活体）这一场的钥匙是错的。"
ml_wait_terminal 180 || no "第二场没到 terminal"
ml_frames
ANSWER2=$(msl_answer_of)
STATUS2=$(msl_terminal_status)
echo "    第二场的回答/错误原文：$ANSWER2"
echo "    第二场的终态：$STATUS2"
eq "第二场明确失败（error）" "error" "$STATUS2"
case "$ANSWER2" in
  *401*) ok "错误原文里带 401";;
  *) no "错误原文里没有 401：$ANSWER2";;
esac
# 不悄悄落到别的模型：这一场用的仍然是用户自己那一格（引擎日志里的 ref 还是那个自定义厂商标签）。
if grep -q "assemble model tenant=.*ref=u.*custom" "$MSL_ELOG"; then
  ok "这一场用的仍是用户自己填的那一格（没有落到组织/实例模型）"
else
  no "引擎日志里没找到这一场用的自定义模型"
fi
echo "    模型调用日志（第二场）："
ml_sql_raw "SELECT purpose, origin, ref, key_fp, level, ok, error_code FROM model_call_logs WHERE tenant_id='$TEN' ORDER BY created_at" | sed 's/^/      /'
eq "失败行：agent 调用 ok=false" "1" "$(ml_sql "SELECT count(*) FROM model_call_logs WHERE tenant_id='$TEN' AND purpose='agent' AND ok=false")"
eq "失败行：错误里带 401" "1" "$(ml_sql "SELECT count(*) FROM model_call_logs WHERE tenant_id='$TEN' AND purpose='agent' AND ok=false AND error_code LIKE '%401%'")"

# ── 3. 删掉这一格 → effective 回到组织配置 ────────────────────────────────
echo "  ③ 删掉这一格"
RESP=$(msl_del_slot "$TOK" agent)
eq "删格成功" "0" "$(printf '%s' "$RESP" | jq -r '.code')"
EFF3=$(msl_effective "$TOK")
echo "    effective（第 3 次）：$EFF3"
eq "回到组织级" "org" "$(printf '%s' "$EFF3" | jq -r '.data.slots.agent.level')"
eq "引用回到组织的 ModelRef" "deepseek/deepseek-flash" "$(printf '%s' "$EFF3" | jq -r '.data.slots.agent.ref')"
eq "视图里那一格空了" "null" "$(msl_slots "$TOK" | jq -r '.data.slots.agent')"

echo
echo "  证据文件：引擎日志 $MSL_ELOG；假模型日志 $MSL_FLOG"
ml_summary
