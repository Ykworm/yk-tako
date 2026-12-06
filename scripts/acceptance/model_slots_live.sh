#!/usr/bin/env bash
# model_slots_live.sh —— 用户自己的三格（doc/109 第一包 M4/M5）。
#
# 场景（施工包 §12.2）：
#   两个用户各填三格（agent／memory.extract／embedding，指向假模型的不同路由，
#   **假模型在回答里报出自己的名字**）→ 各跑一场 → 回答与抽取各自对得上；
#   第三位什么都不填 → 与今天一致（回落到组织配置）；
#   管理员代配一位 → 成员端什么都不填也能走通。
#
# 证据：
#   - 两个用户各自的回答原文（能从回答里看出是哪个模型答的）；
#   - 引擎日志里的 assemble model（run 用的模型）与 memory model（抽取用的模型）；
#   - GET /api/me/model-slots/effective 的四份返回；
#   - model_call_logs 的行（**表还没有时明确标「未跑」，不假装通过**）。
#
# 用法（本机无 docker，PG 沿 dev.sh 的 5433 实例；psql 不在 PATH 时给 TAKO_PSQL）：
#   LC_ALL=C TAKO_PG_DSN="host=127.0.0.1 port=5433 dbname=tako_slots sslmode=disable" \
#   TAKO_PSQL="$HOME/dev/ykcode/learn-golang/otel-ch-native/bin/postgres/bin/psql" \
#     bash scripts/acceptance/model_slots_live.sh
#
# 参数化：TAKO_PG_DSN（必填）、TAKO_PSQL、TAKO_ENGINE_PORT（默认 8951）、
#   TAKO_FAKE_PORT（默认 8952）、TAKO_REDIS_URL、TAKO_ENV、TAKO_WORKDIR。
#   给了 TAKO_BASE 就用预起的引擎（不自起）；给了 TAKO_FAKE_BASE 就用现成的假模型。
set -uo pipefail
export LC_ALL=C

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
# shellcheck disable=SC1090
source "$ROOT/scripts/acceptance/model_slot_live_lib.sh"

SKIPPED=0
skip(){ SKIPPED=$((SKIPPED+1)); echo "  ⏭ 未跑：$1"; }

echo "===== 模型配置面活体：三格各自生效（doc/109 第一包）====="
msl_preflight
msl_scratch
trap 'msl_stop' EXIT

# ── 引擎与假模型 ────────────────────────────────────────────────────────────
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

if [ -n "${TAKO_FAKE_BASE:-}" ]; then
  MSL_FAKE_BASE="$TAKO_FAKE_BASE"
  [ -n "${TAKO_FLOW_FAKE_KEY:-}" ] && MSL_FAKE_KEY="$TAKO_FLOW_FAKE_KEY"
  echo "  假模型（现成）：$MSL_FAKE_BASE"
else
  MSL_FAKE_PORT=$(msl_free_port "${TAKO_FAKE_PORT:-8952}")
  TAKO_FLOW_FAKE_ECHO_MODEL=1 msl_start_fake "$MSL_FAKE_PORT" "$MSL_FLOG" 0
  MSL_FAKE_BASE="http://127.0.0.1:$MSL_FAKE_PORT"
  echo "  假模型（自起）：$MSL_FAKE_BASE（pid=$MSL_FAKE_PID，钥匙只进环境）"
fi
FAKE_V1="$MSL_FAKE_BASE/v1"

# ── 组织与四位成员 ──────────────────────────────────────────────────────────
echo "  组织与成员……"
ml_signup owner
OWNER_TOK="$TOK"; OWNER_TEN="$TEN"; OWNER_UID="$ML_UID"; OWNER_EMAIL="$ML_EMAIL"

# add_member 注册一位新用户 → 把他加进组织 → 切到组织 → 给他一个组织里的 token。
# 设 NEW_TOK／NEW_UID／NEW_EMAIL。
#
# 这里自己发一次注册而不是用 ml_signup：换组织走 Bearer 路径要 refreshToken，
# ml_signup 不留它（它只留 TOK/TEN/ML_UID）。密码每次随机生成，不进日志与证据。
add_member(){
  local name="$1" em pw resp tok refresh uid code ntok
  em="mlive_${name}_$(date +%s)_${RANDOM}@tako.test"
  pw="pw_${RANDOM}_$(date +%s)_$$"
  resp=$(curl -sS -X POST "$B/api/auth/signup" -H 'Content-Type: application/json' \
    -d '{"email":"'"$em"'","password":"'"$pw"'"}')
  tok=$(printf '%s' "$resp" | jq -r '.data.accessToken // empty')
  refresh=$(printf '%s' "$resp" | jq -r '.data.refreshToken // empty')
  uid=$(printf '%s' "$resp" | jq -r '.data.user.id // empty')
  if [ -z "$tok" ] || [ -z "$refresh" ] || [ -z "$uid" ]; then
    no "$name 注册失败：$resp"; return 1
  fi
  resp=$(msl_add_member "$OWNER_TOK" "$OWNER_TEN" "$em" member)
  code=$(printf '%s' "$resp" | jq -r '.code')
  if [ "$code" != "0" ]; then no "把 $name 加进组织失败：$resp"; return 1; fi
  ntok=$(msl_switch_tenant "$tok" "$OWNER_TEN" "$refresh")
  if [ -z "$ntok" ]; then no "$name 切到组织失败"; return 1; fi
  NEW_TOK="$ntok"; NEW_UID="$uid"; NEW_EMAIL="$em"
  return 0
}

add_member beta || true
BETA_TOK="$NEW_TOK"; BETA_UID="$NEW_UID"; BETA_EMAIL="$NEW_EMAIL"
add_member plain || true
PLAIN_TOK="$NEW_TOK"; PLAIN_UID="$NEW_UID"; PLAIN_EMAIL="$NEW_EMAIL"
add_member proxy || true
PROXY_TOK="$NEW_TOK"; PROXY_UID="$NEW_UID"; PROXY_EMAIL="$NEW_EMAIL"

eq "同组织有 4 位成员（甲 + 乙 + 丙 + 丁）" "4" "$(ml_sql "SELECT count(*) FROM tenant_members WHERE tenant_id='$OWNER_TEN' AND status='active'")"

# ── 填三格 ─────────────────────────────────────────────────────────────────
# put_three 给一位用户填三格：agent / memory.extract / embedding，都指向假模型。
# $2 = 假模型上的模型名（回答里会报出来）。
put_three(){
  local tok="$1" name="$2" slot resp code
  local ref="fake/$name"
  for slot in agent "memory.extract" embedding; do
    resp=$(msl_put_slot "$tok" "$slot" "$ref" "$FAKE_V1" openai "$MSL_FAKE_KEY")
    code=$(printf '%s' "$resp" | jq -r '.code')
    if [ "$code" != "0" ]; then
      no "$name 写 $slot 格失败：$resp"
      return 1
    fi
  done
  ok "$name 填好三格（ref=$ref，地址=$FAKE_V1）"
  return 0
}

put_three "$OWNER_TOK" alpha
put_three "$BETA_TOK" beta

# ── 各跑一场 ───────────────────────────────────────────────────────────────
# run_as 投一场 run，等 terminal，打印回答原文与终态。
run_as(){
  local tok="$1" label="$2"
  TOK="$tok"
  ml_run "（活体）回一句就好：这一轮是谁在答？"
  if ! ml_wait_terminal 120; then no "$label 的 run 没到 terminal"; return 1; fi
  ml_frames
  RUN_STATUS=$(msl_terminal_status)
  RUN_ANSWER=$(msl_answer_of)
  echo "  $label 的回答原文：$RUN_ANSWER"
  echo "  $label 的终态：$RUN_STATUS（run=$RID）"
  [ "$RUN_STATUS" = "complete" ] && ok "$label 的 run 走完（complete）" || no "$label 的 run 终态是 $RUN_STATUS"
  return 0
}

run_as "$OWNER_TOK" "甲（填了 alpha）"
OWNER_RUN="$RID"; OWNER_ANSWER="$RUN_ANSWER"
run_as "$BETA_TOK" "乙（填了 beta）"
BETA_RUN="$RID"; BETA_ANSWER="$RUN_ANSWER"

case "$OWNER_ANSWER" in
  *alpha*) ok "甲的回答里带 alpha（回答的是他自己填的那一格）";;
  *) no "甲的回答里没有 alpha：$OWNER_ANSWER";;
esac
case "$BETA_ANSWER" in
  *beta*) ok "乙的回答里带 beta（同一台假模型，两个用户各答各的）";;
  *) no "乙的回答里没有 beta：$BETA_ANSWER";;
esac
if [ "$OWNER_ANSWER" != "$BETA_ANSWER" ]; then
  ok "两个人的回答原文不同（各走各的模型）"
else
  no "两个人的回答原文一样：$OWNER_ANSWER"
fi

# ── 第三位不填：与今天一致 ──────────────────────────────────────────────────
echo "  丙（什么都不填）……"
run_as "$PLAIN_TOK" "丙（不填）"
PLAIN_RUN="$RID"; PLAIN_ANSWER="$RUN_ANSWER"
case "$PLAIN_ANSWER" in
  *alpha*|*beta*) no "丙不填却答出了别人的模型：$PLAIN_ANSWER";;
  *) ok "丙的回答不是甲乙那两台假模型（回落到组织配置）";;
esac

# ── 管理员代配 ─────────────────────────────────────────────────────────────
echo "  丁（管理员代配，成员端什么都不填）……"
PROXY_RESP=$(msl_put_member_slot "$OWNER_TOK" "$OWNER_TEN" "$PROXY_UID" agent \
  "$(jq -cn --arg r "fake/proxy" --arg b "$FAKE_V1" --arg p openai --arg k "$MSL_FAKE_KEY" \
     '{ref:$r,baseUrl:$b,protocol:$p,apiKey:$k}')")
eq "管理员代配丁的 agent 格成功" "0" "$(printf '%s' "$PROXY_RESP" | jq -r '.code')"
PROXY_VIEW=$(msl_member_slot "$OWNER_TOK" "$OWNER_TEN" "$PROXY_UID" agent)
echo "  管理员读代配：$PROXY_VIEW"
run_as "$PROXY_TOK" "丁（代配）"
PROXY_RUN="$RID"; PROXY_ANSWER="$RUN_ANSWER"
case "$PROXY_ANSWER" in
  *proxy*) ok "丁什么都没填，却答出了代配的那一格（proxy）";;
  *) no "丁的回答里没有 proxy：$PROXY_ANSWER";;
esac

# ── effective 四份 ─────────────────────────────────────────────────────────
echo "  effective："
for pair in "甲:$OWNER_TOK" "乙:$BETA_TOK" "丙:$PLAIN_TOK" "丁:$PROXY_TOK"; do
  label="${pair%%:*}"; tok="${pair#*:}"
  echo "  $label → $(msl_effective "$tok")"
done

EFF_OWNER=$(msl_effective "$OWNER_TOK")
EFF_BETA=$(msl_effective "$BETA_TOK")
EFF_PLAIN=$(msl_effective "$PLAIN_TOK")
EFF_PROXY=$(msl_effective "$PROXY_TOK")

eq "甲的 agent 格生效在用户级" "user" "$(printf '%s' "$EFF_OWNER" | jq -r '.data.slots.agent.level')"
eq "甲的 agent 格引用是 fake/alpha" "fake/alpha" "$(printf '%s' "$EFF_OWNER" | jq -r '.data.slots.agent.ref')"
eq "甲的抽取格生效在用户级" "user" "$(printf '%s' "$EFF_OWNER" | jq -r '.data.slots["memory.extract"].level')"
eq "甲的 embedding 格生效在用户级" "user" "$(printf '%s' "$EFF_OWNER" | jq -r '.data.slots.embedding.level')"
eq "乙的 agent 格引用是 fake/beta" "fake/beta" "$(printf '%s' "$EFF_BETA" | jq -r '.data.slots.agent.ref')"
eq "丙的 agent 格回落到组织级" "org" "$(printf '%s' "$EFF_PLAIN" | jq -r '.data.slots.agent.level')"
eq "丙的 agent 引用是组织的 ModelRef" "deepseek/deepseek-flash" "$(printf '%s' "$EFF_PLAIN" | jq -r '.data.slots.agent.ref')"
eq "丙没配 embedding（没有实例默认）" "none" "$(printf '%s' "$EFF_PLAIN" | jq -r '.data.slots.embedding.level')"
eq "丁的 agent 格生效在用户级（管理员代配写的就是用户级行）" "user" "$(printf '%s' "$EFF_PROXY" | jq -r '.data.slots.agent.level')"
eq "丁的 agent 引用是代配的 fake/proxy" "fake/proxy" "$(printf '%s' "$EFF_PROXY" | jq -r '.data.slots.agent.ref')"
# 「代配」这一格的落点：写的是**丁自己那行用户级记录**，updated_by 是管理员（甲）——
# 也就是说这行确实是管理员写的，不是丁自己填的。
eq "丁那行是管理员代配写的（updated_by=甲）" "$OWNER_UID" \
  "$(ml_sql "SELECT updated_by FROM model_slot_settings WHERE tenant_id='$OWNER_TEN' AND user_id='$PROXY_UID' AND slot='agent'")"
eq "丁自己那一格在视图里是代配来的（ref=fake/proxy）" "fake/proxy" \
  "$(msl_slots "$PROXY_TOK" | jq -r '.data.slots.agent.ref')"

# ── 引擎日志：run 用的模型与抽取用的模型 ────────────────────────────────────
echo "  引擎日志（assemble model = run 用的模型；memory model = 抽取用的模型）："
grep -E "assemble model tenant=" "$MSL_ELOG" | sed 's/^/    /' || true
grep -E "memory model tenant=" "$MSL_ELOG" | sed 's/^/    /' || true

if grep -q "assemble model tenant=.*ref=.*alpha" "$MSL_ELOG"; then
  ok "引擎日志里甲那场的模型是 alpha"
else
  no "引擎日志里没找到甲那场的 alpha"
fi
if grep -q "assemble model tenant=.*ref=.*beta" "$MSL_ELOG"; then
  ok "引擎日志里乙那场的模型是 beta"
else
  no "引擎日志里没找到乙那场的 beta"
fi
if grep -q "assemble model tenant=.*ref=deepseek/deepseek-flash" "$MSL_ELOG"; then
  ok "引擎日志里丙那场用的是组织模型 deepseek/deepseek-flash（与今天一致）"
else
  no "引擎日志里没找到丙那场的 deepseek"
fi
if grep -q "assemble model tenant=.*ref=.*proxy" "$MSL_ELOG"; then
  ok "引擎日志里丁那场用的是代配的 proxy"
else
  no "引擎日志里没找到丁那场的 proxy"
fi

# ── 抽取用的模型（等 postrun 任务收口）─────────────────────────────────────
echo "  等记忆任务收口（抽取要过一遍模型）……"
# 只等 postrun：向量那两种任务（embed/reembed）目前**不会**被翻成 done
# （third_party/yk-tako-mem/memory/memory_queue.go 的 processJob 走向量分支后没有写回，
# CompleteMemoryJob 没有任何调用方）——那是 Go 侧的缺陷，本段只报告不改。
if msl_wait_jobs_kind postrun 240; then ok "本租户的 postrun 记忆任务 240s 内收口"; else no "postrun 记忆任务 240s 没收口"; fi
echo "  抽取用的模型（引擎日志 memory model 行）："
grep -E "memory model tenant=" "$MSL_ELOG" | sed 's/^/    /' || true
if grep -q "memory model tenant=.*ref=.*beta" "$MSL_ELOG"; then
  ok "抽取走的是乙自己填的 beta"
else
  no "抽取日志里没找到 beta"
fi
if grep -q "memory model tenant=.*ref=.*alpha" "$MSL_ELOG"; then
  ok "抽取走的是甲自己填的 alpha"
else
  no "抽取日志里没找到 alpha"
fi

# ── 模型调用日志（M7 的表；没有就明确标未跑）──────────────────────────────
if [ "$(ml_sql "SELECT COALESCE(to_regclass('public.model_call_logs')::text,'')")" = "" ]; then
  skip "model_call_logs 的行（表还没有——M7 并行施工中；这一条等 M7 落地后补跑）"
else
  echo "  model_call_logs（purpose / origin / ref / key_fp / level / ok）："
  ml_sql_raw "SELECT purpose, origin, ref, key_fp, level, ok FROM model_call_logs WHERE tenant_id='$OWNER_TEN' ORDER BY created_at" | sed 's/^/    /'
  # 甲：run 与抽取都走他自己的 alpha（level=user、keyFP 与 effective 对得上）。
  eq "甲的 run 调用记在 agent 这一行上" "1" \
    "$(ml_sql "SELECT count(*) FROM model_call_logs WHERE tenant_id='$OWNER_TEN' AND purpose='agent' AND ref LIKE '%/alpha' AND level='user' AND ok")"
  eq "甲的抽取调用记在 memory.extract 这一行上" "1" \
    "$(ml_sql "SELECT count(*) FROM model_call_logs WHERE tenant_id='$OWNER_TEN' AND purpose='memory.extract' AND ref LIKE '%/alpha' AND level='user' AND ok")"
  eq "乙的 run 调用记在 agent 这一行上" "1" \
    "$(ml_sql "SELECT count(*) FROM model_call_logs WHERE tenant_id='$OWNER_TEN' AND purpose='agent' AND ref LIKE '%/beta' AND level='user' AND ok")"
  eq "乙的抽取调用记在 memory.extract 这一行上" "1" \
    "$(ml_sql "SELECT count(*) FROM model_call_logs WHERE tenant_id='$OWNER_TEN' AND purpose='memory.extract' AND ref LIKE '%/beta' AND level='user' AND ok")"
  eq "丙的 run 调用记在组织级（level=org）" "1" \
    "$(ml_sql "SELECT count(*) FROM model_call_logs WHERE tenant_id='$OWNER_TEN' AND purpose='agent' AND ref='deepseek/deepseek-flash' AND level='org' AND ok")"
  eq "丁的 run 调用记的是代配那一格" "1" \
    "$(ml_sql "SELECT count(*) FROM model_call_logs WHERE tenant_id='$OWNER_TEN' AND purpose='agent' AND ref LIKE '%/proxy' AND level='user' AND ok")"
  # 同一个人的 run 与抽取，keyFP 要一致（同一把钥匙）；两个人的 keyFP 可以相同（同一把假模型钥匙），
  # **各拿各的**靠的是厂商标签（ref 的前缀）不同。
  eq "甲的 run 与抽取用同一把钥匙（keyFP 一致）" "1" \
    "$(ml_sql "SELECT count(DISTINCT key_fp) FROM model_call_logs WHERE tenant_id='$OWNER_TEN' AND user_id='$OWNER_UID' AND purpose IN ('agent','memory.extract') AND ok AND key_fp <> ''")"
  eq "甲的 run 与抽取各自一把客户端（厂商标签不同）" "2" \
    "$(ml_sql "SELECT count(DISTINCT split_part(ref,'/',1)) FROM model_call_logs WHERE tenant_id='$OWNER_TEN' AND user_id='$OWNER_UID' AND purpose IN ('agent','memory.extract') AND ok")"
  eq "甲乙丁三人的厂商标签各不相同（各拿各的客户端）" "3" \
    "$(ml_sql "SELECT count(DISTINCT split_part(ref,'/',1)) FROM model_call_logs WHERE tenant_id='$OWNER_TEN' AND purpose='agent' AND ok AND ref LIKE 'u%/%'")"
fi

echo
echo "  证据文件：引擎日志 $MSL_ELOG"
ml_summary
if [ "$SKIPPED" -gt 0 ]; then echo "  （另有 $SKIPPED 条明确标了「未跑」，不算通过）"; fi
