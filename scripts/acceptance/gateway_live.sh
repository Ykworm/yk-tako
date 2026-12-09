#!/usr/bin/env bash
# gateway_live.sh —— LLM 网关活体（doc/112 §11 活体 1–3）：
# 代配闭环（完成线 1）＋ 预算拒绝（完成线 2）＋ 用量对账（完成线 3）。
#
# 覆盖：
#   场 0：Bifrost 侧登记 DeepSeek provider + 真实 key（幂等；D1：真实 key 只在网关侧）；
#   场 1：管理员配网关连接 → 给成员代配 agent＋memory.extract 格（网关地址＋VK）→
#         成员零操作真 run 走通 → model_call_logs 行 key_fp=VK 指纹、ref 正典 →
#         tm 副本行 base_url=网关；memory.extract 格生效视图同形状（pipeline 模式另等抽取行）；
#   场 2：把 VK 额度调到不够一次 → 下一次调用被拒（402 budget_exceeded）→
#         model_call_logs 错误行 error_code=http_402（tm「模型调用」页同一条链路可见）；
#   场 3：GET gateway/usage → 网关 per-VK tokens/cost 与本地 per-key_fp tokens 并排。
#
# 参数（全部走环境变量，不写死本机路径与端口）：
#   TAKO_BASE                引擎地址（**预起**，必填；pipeline 模式 + -task-interval=-1s +
#                            TAKO_MODEL_URL_ALLOW_PRIVATE=on + TAKO_TM_* 指向 TM_BASE）
#   TM_BASE                  tm 地址（**预起**，必填；carrier=pg）
#   TAKO_BIFROST_BASE        Bifrost 地址（**预起**，必填，如 http://127.0.0.1:8080）
#   TAKO_BIFROST_SETUP_TOKEN Bifrost 的 setup token（必填；只进环境，不打印）
#   TAKO_PG_DSN              隔离库 DSN（必填；带 options=-csearch_path=tm,public）
#   TAKO_PSQL                psql 路径（默认 psql）
#   TAKO_ENV                 读 DEEPSEEK_API_KEY 的 .env（默认 <仓库根>/yk-tako-eino/.env）
#
# 纪律：key/token/VK 明文只进环境与请求，不打印；不调 /api/dev/reset；只打预起的隔离实例。
set -uo pipefail
export LC_ALL=C

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
B="${TAKO_BASE:-}"
TM="${TM_BASE:-}"
BF="${TAKO_BIFROST_BASE:-}"
BF_TOKEN="${TAKO_BIFROST_SETUP_TOKEN:-}"
DSN="${TAKO_PG_DSN:-}"
PSQL="${TAKO_PSQL:-psql}"
ENV="${TAKO_ENV:-$ROOT/yk-tako-eino/.env}"

for v in TAKO_BASE TM_BASE TAKO_BIFROST_BASE TAKO_BIFROST_SETUP_TOKEN TAKO_PG_DSN; do
  eval "val=\$$v"
  if [ -z "$val" ]; then echo "必填参数缺了：$v（见本文件头）" >&2; exit 2; fi
done
command -v "$PSQL" >/dev/null 2>&1 || { echo "缺环境，未跑：找不到 psql（用 TAKO_PSQL 指绝对路径）" >&2; exit 2; }
command -v jq >/dev/null 2>&1 || { echo "缺环境，未跑：找不到 jq" >&2; exit 2; }

DS_KEY=$(grep '^DEEPSEEK_API_KEY=' "$ENV" 2>/dev/null | head -1 | cut -d= -f2- | tr -d '"' | tr -d "'")
[ -n "$DS_KEY" ] || { echo "读不到 DEEPSEEK_API_KEY：${ENV}" >&2; exit 2; }

J='Content-Type: application/json'
BFH="X-Bifrost-Setup-Token: ${BF_TOKEN}"
P=0; F=0
ok(){ echo "  ✅ $1"; P=$((P+1)); }
no(){ echo "  ❌ $1"; F=$((F+1)); }
eq(){ if [ "$2" = "$3" ]; then ok "$1"; else no "$1 —— 期望 [$2] 实际 [$3]"; fi; }

# 等一场 run 出 terminal 帧。$1=token $2=runId → 打印 terminal 帧 JSON。
wait_terminal(){
  local tok="$1" rid="$2" i fr
  for i in $(seq 120); do
    fr=$(curl -sS "$B/api/runs/$rid/frames?eventOffset=0" -H "Authorization: Bearer $tok")
    if echo "$fr" | jq -e '.data.frames[]? | select(.kind=="terminal")' >/dev/null 2>&1; then
      echo "$fr" | jq -c '[.data.frames[]? | select(.kind=="terminal")][-1]'
      return 0
    fi
    sleep 1
  done
  return 1
}

echo "== 场 0：Bifrost 侧登记 DeepSeek provider + 真实 key（幂等）=="
curl -sS -X POST "$BF/api/providers" -H "$BFH" -H "$J" -d '{"provider":"deepseek"}' > /dev/null 2>&1
KEYS=$(curl -sS "$BF/api/providers/deepseek/keys" -H "$BFH")
if [ "$(echo "$KEYS" | jq -r '.total // 0')" = "0" ]; then
  R=$(curl -sS -X POST "$BF/api/providers/deepseek/keys" -H "$BFH" -H "$J" \
    -d '{"name":"deepseek-main","value":"'"$DS_KEY"'","models":["deepseek-flash","deepseek-v4-pro"]}')
  eq "登记 DeepSeek key" "success" "$(echo "$R" | jq -r '.status // "?"')"
else
  ok "DeepSeek key 已在网关（复用）"
fi

echo "== 场 1：代配闭环 =="
EM="gw_$(date +%s)_${RANDOM}@tako.test"
SIGN=$(curl -sS -X POST "$B/api/auth/signup" -H "$J" -d '{"email":"'"$EM"'","password":"changeme123"}')
TOK=$(echo "$SIGN" | jq -r .data.accessToken)
TEN=$(echo "$SIGN" | jq -r .data.tenant.id)
[ -n "$TOK" ] && [ "$TOK" != "null" ] || { echo "注册失败：$SIGN"; exit 2; }
# 成员：第二个账号进本组织。
EM2="gw_m_$(date +%s)_${RANDOM}@tako.test"
SIGN2=$(curl -sS -X POST "$B/api/auth/signup" -H "$J" -d '{"email":"'"$EM2"'","password":"changeme123"}')
TOK2=$(echo "$SIGN2" | jq -r .data.accessToken)
REFRESH2=$(echo "$SIGN2" | jq -r .data.refreshToken)
UID2=$(echo "$SIGN2" | jq -r .data.user.id)
R=$(curl -sS -X POST "$B/api/tenants/$TEN/members" -H "Authorization: Bearer $TOK" -H "$J" \
  -d '{"email":"'"$EM2"'","role":"member"}')
eq "加成员" "0" "$(echo "$R" | jq -r .code)"
R=$(curl -sS -X POST "$B/api/auth/switch-tenant" -H "Authorization: Bearer $TOK2" -H "$J" \
  -d '{"tenantId":"'"$TEN"'","refreshToken":"'"$REFRESH2"'"}')
MTOK=$(echo "$R" | jq -r .data.accessToken)
[ -n "$MTOK" ] && [ "$MTOK" != "null" ] && ok "成员切到组织" || { no "成员切组织失败：$R"; }

R=$(curl -sS -X PUT "$B/api/tenants/$TEN/gateway" -H "Authorization: Bearer $TOK" -H "$J" \
  -d '{"baseUrl":"'"$BF"'","adminToken":"'"$BF_TOKEN"'","enabled":true}')
eq "配网关连接（连通校验过）" "0" "$(echo "$R" | jq -r .code)"

for SLOT in agent memory.extract; do
  R=$(curl -sS -X POST "$B/api/tenants/$TEN/members/$UID2/gateway-slot" -H "Authorization: Bearer $TOK" -H "$J" \
    -d '{"slot":"'"$SLOT"'","ref":"deepseek/deepseek-flash","reasoningLevel":"low","budget":{"maxLimit":5,"resetDuration":"1d"}}')
  eq "代配 $SLOT（回格子视图）" "0" "$(echo "$R" | jq -r .code)"
  eq "$SLOT baseUrl=网关/v1" "$BF/v1" "$(echo "$R" | jq -r .data.baseUrl)"
  eq "$SLOT 档位 low" "low" "$(echo "$R" | jq -r .data.reasoningLevel)"
done
VKFP=$(curl -sS "$B/api/tenants/$TEN/gateway/keys" -H "Authorization: Bearer $TOK" | jq -r '.data.keys[0].keyFP')
[ -n "$VKFP" ] && [ "$VKFP" != "null" ] && ok "VK 列表有 keyFP" || no "VK 列表空"

# 成员零操作真 run。
RUN=$(curl -sS -X POST "$B/api/runs" -H "Authorization: Bearer $MTOK" -H "$J" \
  -d '{"messageId":"m_gw1_'$RANDOM'","text":"用一句话回答：1+1 等于几？"}')
RID=$(echo "$RUN" | jq -r .data.runId)
[ -n "$RID" ] && [ "$RID" != "null" ] || { echo "投递失败：$RUN"; exit 2; }
TERM=$(wait_terminal "$MTOK" "$RID")
eq "成员真 run complete（走网关+VK）" "complete" "$(echo "$TERM" | jq -r '.status // "?"')"
sleep 2
LOGROW=$("$PSQL" "$DSN" -tAc "SELECT ref||'|'||key_fp||'|'||ok||'|'||reasoning_level FROM tm.model_call_logs WHERE tenant_id='$TEN' AND purpose='agent' ORDER BY created_at DESC LIMIT 1" 2>/dev/null | tr -d ' \n')
# ref 是解析后的自定义 token（u<hash>/deepseek-flash，doc/109 M4 既有形状）；档位经 catalogRef 补上（doc/112 D4）。
case "$LOGROW" in
  *"/deepseek-flash|$VKFP|true|low") ok "调用日志：VK 指纹 + 成功 + 档位 low（ref 尾正典）" ;;
  *) no "调用日志形状不对：$LOGROW" ;;
esac
TMROW=$("$PSQL" "$DSN" -tAc "SELECT base_url FROM tm.tm_user_slots WHERE org_id='$TEN' AND user_id='$UID2' AND slot='agent'" 2>/dev/null | tr -d ' \n')
eq "tm 副本行 base_url=网关/v1" "$BF/v1" "$TMROW"
EFF=$(curl -sS "$B/api/me/model-slots/effective" -H "Authorization: Bearer $MTOK")
eq "extract 格生效=用户级（网关+VK）" "user" "$(echo "$EFF" | jq -r '.data.slots["memory.extract"].level')"
eq "extract 格生效 baseUrl=网关/v1" "$BF/v1" "$(echo "$EFF" | jq -r '.data.slots["memory.extract"].baseUrl')"

# memory.extract 真走通（pipeline 模式：等抽取任务收口，调用日志有 extract 行）。
if [ "${TAKO_MEMORY_MODE:-pipeline}" = "pipeline" ]; then
  RUN=$(curl -sS -X POST "$B/api/runs" -H "Authorization: Bearer $MTOK" -H "$J" \
    -d '{"messageId":"m_gw2_'$RANDOM'","text":"记住：我们团队的网关验收暗号是「蓝鲸-42」。回个「好」。"}')
  RID=$(echo "$RUN" | jq -r .data.runId)
  TERM=$(wait_terminal "$MTOK" "$RID")
  eq "抽取场 run complete" "complete" "$(echo "$TERM" | jq -r '.status // "?"')"
  EXTRACT_OK=""
  for i in $(seq 180); do
    N=$("$PSQL" "$DSN" -tAc "SELECT count(*) FROM tm.model_call_logs WHERE tenant_id='$TEN' AND purpose='memory.extract' AND key_fp='$VKFP' AND ok=true" 2>/dev/null | tr -d ' \n')
    if [ "${N:-0}" -ge 1 ]; then EXTRACT_OK=1; break; fi
    sleep 1
  done
  [ -n "$EXTRACT_OK" ] && ok "记忆抽取走网关+VK（extract 调用行 key_fp=VK 指纹）" || no "180s 内未见 extract 调用行"
fi

echo "== 场 2：预算拒绝 =="
R=$(curl -sS -X PUT "$B/api/tenants/$TEN/gateway/keys/$UID2" -H "Authorization: Bearer $TOK" -H "$J" \
  -d '{"budget":{"maxLimit":0.000001,"resetDuration":"1d"}}')
eq "改额度到不够一次" "0" "$(echo "$R" | jq -r .code)"
RUN=$(curl -sS -X POST "$B/api/runs" -H "Authorization: Bearer $MTOK" -H "$J" \
  -d '{"messageId":"m_gw3_'$RANDOM'","text":"再说一次：1+1 等于几？"}')
RID=$(echo "$RUN" | jq -r .data.runId)
TERM=$(wait_terminal "$MTOK" "$RID")
eq "run 被拒（terminal=error）" "error" "$(echo "$TERM" | jq -r '.status // "?"')"
sleep 1
ERRROW=$("$PSQL" "$DSN" -tAc "SELECT error_code||'|'||ok FROM tm.model_call_logs WHERE tenant_id='$TEN' AND purpose='agent' ORDER BY created_at DESC LIMIT 1" 2>/dev/null | tr -d ' \n')
eq "错误行 error_code=http_402" "http_402|false" "$ERRROW"

echo "== 场 3：用量对账 =="
R=$(curl -sS "$B/api/tenants/$TEN/gateway/usage" -H "Authorization: Bearer $TOK")
eq "对账端点 200" "0" "$(echo "$R" | jq -r .code)"
ROW=$(echo "$R" | jq -c '.data.rows[] | select(.userId=="'"$UID2"'")')
GT=$(echo "$ROW" | jq -r '.gateway.total')
LT=$(echo "$ROW" | jq -r '.local.total')
GC=$(echo "$ROW" | jq -r '.gateway.cost')
[ "${GT:-0}" -ge 1 ] && ok "网关 tokens>0（$GT）" || no "网关 tokens=0"
[ "${LT:-0}" -ge 1 ] && ok "本地 tokens>0（$LT）" || no "本地 tokens=0"
echo "$ROW" | jq -e '.gateway.cost > 0' >/dev/null && ok "网关花费>0（$GC 美元）" || no "网关花费=0"
echo "$R" | jq -c '.data.rows' | head -c 400; echo

echo
echo "═══ 通过 $P 条，失败 $F 条 ═══"
[ "$F" -eq 0 ]