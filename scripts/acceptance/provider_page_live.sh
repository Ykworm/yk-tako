#!/usr/bin/env bash
# provider_page_live.sh —— 模型供应商页活体（doc/111 §11.2 活体 1+2）：
# 页面配置闭环 + LLM 与搜索抓取分家实证。
#
# 覆盖（19 条断言）：
#   1. 目录端点：方舟 verified=true、glm-5.3-flash 四档 reasoningValues；
#   2. 租户供应商：启用方舟/DeepSeek（回 keyFP）、网络工具配 DeepSeek key；
#   3. 三格级联：「方舟 / glm-5.3-flash / low」不填 key 借租户供应商——视图/生效视图/档位/keyFP；
#   4. tm 副本行带 reasoning_level（推送链）；
#   5. 分家实证：方舟真 run complete、模型调 web_search/web_fetch、tool_result 来源均 deepseek、
#      model_call_logs 行 = 方舟 ref + low 档 + ok；
#   6. 换 DeepSeek 模型不重填 Web key（旧格无 key 显式送空串，与前端 hadKey 规则同口径），
#      搜索仍走 deepseek。
#
# 参数（全部走环境变量，不写死本机路径与端口）：
#   TAKO_BASE     引擎地址（**预起**，必填；建议 markdown 模式 + -task-interval=-1s 的隔离引擎）
#   TM_BASE       tm 地址（**预起**，必填；carrier=pg 即可，副本行断言要它）
#   TAKO_PG_DSN   隔离库 DSN（必填；tm.* 与 public.* 都要能查——带 options=-csearch_path=tm,public）
#   TAKO_PSQL     psql 路径（默认 psql）
#   TAKO_ENV      读 VOLCES_API_KEY / DEEPSEEK_API_KEY 的 .env（默认 <仓库根>/yk-tako-eino/.env）
#   TAKO_LIVE_MODEL  级联用的模型 ref（默认 volcengine-cn-agentplan/glm-5.3-flash；
#                    对应 key 变量名按厂商前缀推导：volcengine-*→VOLCES_API_KEY、mimo→MIMO_API_KEY）
#
# 纪律：key 只从 .env 读、不打印；不调 /api/dev/reset；只打 TAKO_BASE/TM_BASE 指的隔离实例。
# MiMo 两家目录条目共享 MIMO_API_KEY：标准版 mimo（api.xiaomimimo.com）与 Token Plan
# mimo-tokenplan（token-plan-cn.xiaomimimo.com）端点不同——key 是哪家的就把 TAKO_LIVE_MODEL
# 指到哪家，指错端点会 401（2026-12-09 实录：Token Plan key 打标准版端点 401，不是 key 无效）。
set -uo pipefail
export LC_ALL=C

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
B="${TAKO_BASE:-}"
TM="${TM_BASE:-}"
DSN="${TAKO_PG_DSN:-}"
PSQL="${TAKO_PSQL:-psql}"
ENV="${TAKO_ENV:-$ROOT/yk-tako-eino/.env}"
LIVE_MODEL="${TAKO_LIVE_MODEL:-volcengine-cn-agentplan/glm-5.3-flash}"

for v in TAKO_BASE TM_BASE TAKO_PG_DSN; do
  eval "val=\$$v"
  if [ -z "$val" ]; then echo "必填参数缺了：$v（见本文件头）" >&2; exit 2; fi
done
command -v "$PSQL" >/dev/null 2>&1 || { echo "缺环境，未跑：找不到 psql（用 TAKO_PSQL 指绝对路径）" >&2; exit 2; }

# key 变量名按厂商前缀推导（与 harness.key_env_name 同一张表）。
VENDOR="${LIVE_MODEL%%/*}"
case "$VENDOR" in
  zhipu-*) KEY_ENV=ZHIPU_API_KEY;;
  opencode-*) KEY_ENV=OPENCODE_API_KEY;;
  mimo*) KEY_ENV=MIMO_API_KEY;;
  volcengine-*) KEY_ENV=VOLCES_API_KEY;;
  *) KEY_ENV=DEEPSEEK_API_KEY;;
esac
LIVE_KEY=$(grep "^${KEY_ENV}=" "$ENV" 2>/dev/null | head -1 | cut -d= -f2- | tr -d '"' | tr -d "'")
DS_KEY=$(grep '^DEEPSEEK_API_KEY=' "$ENV" 2>/dev/null | head -1 | cut -d= -f2- | tr -d '"' | tr -d "'")
[ -n "$LIVE_KEY" ] || { echo "读不到 ${KEY_ENV}：${ENV}（TAKO_LIVE_MODEL=${LIVE_MODEL}）" >&2; exit 2; }
[ -n "$DS_KEY" ] || { echo "读不到 DEEPSEEK_API_KEY：${ENV}（网络工具与换模型段要它）" >&2; exit 2; }

J='Content-Type: application/json'
P=0; F=0
ok(){ echo "  ✅ $1"; P=$((P+1)); }
no(){ echo "  ❌ $1"; F=$((F+1)); }
eq(){ if [ "$2" = "$3" ]; then ok "$1"; else no "$1 —— 期望 [$2] 实际 [$3]"; fi; }

EM="pplive_$(date +%s)_${RANDOM}@tako.test"
SIGN=$(curl -sS -X POST "$B/api/auth/signup" -H "$J" -d '{"email":"'"$EM"'","password":"changeme123"}')
TOK=$(echo "$SIGN" | jq -r .data.accessToken)
TEN=$(echo "$SIGN" | jq -r .data.tenant.id)
[ -n "$TOK" ] && [ "$TOK" != "null" ] || { echo "注册失败：$SIGN"; exit 2; }
echo "租户 $TEN · 模型 $LIVE_MODEL（key 变量 $KEY_ENV）"

echo "== 段 1：页面配置闭环 =="
CAT=$(curl -sS "$B/api/providers/catalog" -H "Authorization: Bearer $TOK")
eq "目录里 $VENDOR verified=true" "true" "$(echo "$CAT" | jq -r --arg v "$VENDOR" '.data.providers[] | select(.id==$v) | .verified')"
if [ "$LIVE_MODEL" = "volcengine-cn-agentplan/glm-5.3-flash" ]; then
  eq "glm-5.3-flash 四档" '["minimal","low","high","max"]' "$(echo "$CAT" | jq -c '.data.providers[] | select(.id=="volcengine-cn-agentplan") | .models[] | select(.id=="glm-5.3-flash") | .reasoningValues')"
fi

R=$(curl -sS -X PUT "$B/api/tenants/$TEN/providers/$VENDOR" -H "Authorization: Bearer $TOK" -H "$J" -d '{"apiKey":"'"$LIVE_KEY"'","enabled":true}')
eq "启用 $VENDOR（回 keyFP）" "0" "$(echo "$R" | jq -r .code)"
VOLC_FP=$(echo "$R" | jq -r .data.keyFP)
[ -n "$VOLC_FP" ] && [ "$VOLC_FP" != "null" ] && ok "供应商 keyFP 非空" || no "供应商 keyFP 空"
R=$(curl -sS -X PUT "$B/api/tenants/$TEN/providers/deepseek" -H "Authorization: Bearer $TOK" -H "$J" -d '{"apiKey":"'"$DS_KEY"'","enabled":true}')
eq "启用 DeepSeek" "0" "$(echo "$R" | jq -r .code)"
R=$(curl -sS -X PUT "$B/api/tenants/$TEN/web-tools" -H "Authorization: Bearer $TOK" -H "$J" -d '{"vendor":"deepseek","apiKey":"'"$DS_KEY"'"}')
eq "网络工具配 DeepSeek key" "0" "$(echo "$R" | jq -r .code)"

MODEL_ID="${LIVE_MODEL#*/}"
R=$(curl -sS -X PUT "$B/api/me/model-slots/agent" -H "Authorization: Bearer $TOK" -H "$J" \
  -d '{"ref":"'"$LIVE_MODEL"'","providerId":"'"$VENDOR"'","reasoningLevel":"low"}')
eq "级联保存（$LIVE_MODEL/low，不填 key 借租户供应商）" "0" "$(echo "$R" | jq -r .code)"
eq "视图带档位" "low" "$(echo "$R" | jq -r .data.reasoningLevel)"
EFF=$(curl -sS "$B/api/me/model-slots/effective" -H "Authorization: Bearer $TOK")
eq "生效级别 user" "user" "$(echo "$EFF" | jq -r '.data.slots.agent.level')"
eq "生效 keyFP = 租户供应商 key 的指纹" "$VOLC_FP" "$(echo "$EFF" | jq -r '.data.slots.agent.keyFP')"
eq "生效档位 low" "low" "$(echo "$EFF" | jq -r '.data.slots.agent.reasoningLevel')"

sleep 2  # tm 推送是 fire-and-forget
TMROW=$("$PSQL" "$DSN" -tAc "SELECT ref||'|'||reasoning_level FROM tm.tm_user_slots WHERE org_id='$TEN' AND slot='agent'" 2>/dev/null | tr -d ' \n')
eq "tm 副本行带档位" "$LIVE_MODEL|low" "$TMROW"

echo "== 段 2：LLM 走 $VENDOR、搜索抓取走 DeepSeek（分家实证）=="
RUN=$(curl -sS -X POST "$B/api/runs" -H "Authorization: Bearer $TOK" -H "$J" \
  -d '{"messageId":"m_live1_'$RANDOM'","text":"请用 web_search 工具搜索「2026年春节是几月几号」，然后用一句话告诉我答案，并注明来源。"}')
RID=$(echo "$RUN" | jq -r .data.runId)
SID=$(echo "$RUN" | jq -r .data.sessionId)
[ -n "$RID" ] && [ "$RID" != "null" ] || { echo "投递失败：$RUN"; exit 2; }
for i in $(seq 90); do
  FR=$(curl -sS "$B/api/runs/$RID/frames?eventOffset=0" -H "Authorization: Bearer $TOK")
  echo "$FR" | jq -e '.data.frames[]? | select(.kind=="terminal")' >/dev/null 2>&1 && break
  sleep 1
done
echo "$FR" | jq -e '.data.frames[]? | select(.kind=="terminal" and .status=="complete")' >/dev/null 2>&1 \
  && ok "run complete（$VENDOR 真 run）" || no "run 未 complete：$(echo "$FR" | jq -c '[.data.frames[]? | select(.kind=="terminal")][-1]')"
echo "$FR" | jq -e '.data.frames[]? | select(.kind=="tool_call" and .name=="web_search")' >/dev/null 2>&1 \
  && ok "模型调了 web_search" || no "模型没调 web_search"
SRC=$(echo "$FR" | jq -r '[.data.frames[]? | select(.kind=="tool_result" and .name=="web_search")][-1].output // ""')
case "$SRC" in
  来源：deepseek*) ok "web_search 来源 deepseek（LLM 是 $VENDOR 也照常）" ;;
  *) no "web_search 来源不对：$(echo "$SRC" | head -c 120)" ;;
esac
LOGROW=$("$PSQL" "$DSN" -tAc "SELECT ref||'|'||reasoning_level||'|'||ok FROM tm.model_call_logs WHERE tenant_id='$TEN' AND purpose='agent' ORDER BY created_at DESC LIMIT 1" 2>/dev/null | tr -d ' \n')
eq "调用日志：$VENDOR ref + low 档 + 成功" "$LIVE_MODEL|low|true" "$LOGROW"

RUN2=$(curl -sS -X POST "$B/api/runs" -H "Authorization: Bearer $TOK" -H "$J" \
  -d '{"sessionId":"'"$SID"'","messageId":"m_live2_'$RANDOM'","text":"请用 web_fetch 抓取 https://api-docs.deepseek.com/guides/search ，告诉我页面标题。"}')
RID2=$(echo "$RUN2" | jq -r .data.runId)
for i in $(seq 90); do
  FR2=$(curl -sS "$B/api/runs/$RID2/frames?eventOffset=0" -H "Authorization: Bearer $TOK")
  echo "$FR2" | jq -e '.data.frames[]? | select(.kind=="terminal")' >/dev/null 2>&1 && break
  sleep 1
done
SRC2=$(echo "$FR2" | jq -r '[.data.frames[]? | select(.kind=="tool_result" and .name=="web_fetch")][-1].output // ""')
case "$SRC2" in
  来源：deepseek*) ok "web_fetch 来源 deepseek（抓到正文）" ;;
  *) no "web_fetch 来源不对：$(echo "$SRC2" | head -c 120)" ;;
esac

echo "== 段 3：换 DeepSeek 模型不重填 Web key =="
R=$(curl -sS -X PUT "$B/api/me/model-slots/agent" -H "Authorization: Bearer $TOK" -H "$J" \
  -d '{"ref":"deepseek/deepseek-flash","providerId":"deepseek","apiKey":""}')
eq "级联切到 DeepSeek（旧格无 key 显式送空串——与前端 hadKey 规则同口径；不重填 Web key）" "0" "$(echo "$R" | jq -r .code)"
RUN3=$(curl -sS -X POST "$B/api/runs" -H "Authorization: Bearer $TOK" -H "$J" \
  -d '{"messageId":"m_live3_'$RANDOM'","text":"请用 web_search 工具搜索「今天星期几」，一句话回答并注明来源。"}')
RID3=$(echo "$RUN3" | jq -r .data.runId)
for i in $(seq 90); do
  FR3=$(curl -sS "$B/api/runs/$RID3/frames?eventOffset=0" -H "Authorization: Bearer $TOK")
  echo "$FR3" | jq -e '.data.frames[]? | select(.kind=="terminal")' >/dev/null 2>&1 && break
  sleep 1
done
SRC3=$(echo "$FR3" | jq -r '[.data.frames[]? | select(.kind=="tool_result" and .name=="web_search")][-1].output // ""')
case "$SRC3" in
  来源：deepseek*) ok "换 LLM 后 web_search 仍走 deepseek（Web key 没重填）" ;;
  *) no "换 LLM 后 web_search 来源不对：$(echo "$SRC3" | head -c 120)" ;;
esac

echo
echo "═══ 通过 $P 条，失败 $F 条 ═══"
[ "$F" -eq 0 ]