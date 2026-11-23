#!/usr/bin/env bash
# flow_publish_live.sh —— doc/89 Flow 结果发布的活体验收（施工包 §9.2 四场）。
#
# 靶子：按 scripts/acceptance/README.md 起隔离引擎（别拿开发库当靶子）。
#   引擎要开调度循环（flow reconcile 默认 1s；交付认领走 task scheduler，
#   建议 -task-interval 1s，不然 file_ref 断言要多等几个 30s）。
#   flow-runner 的 node_modules 与 QuickJS wasm 必须就位（见 tmp/85 手工验收 §1.1）。
#
# 参数（全走环境变量，不写死本机路径）：
#   TAKO_BASE            引擎地址，默认 http://127.0.0.1:8943
#   TAKO_ENV             取模型密钥的 .env
#   TAKO_PG_DSN          直连 PG 的 DSN（必填：冲突场的第二个 Flow 用 SQL 种子，
#                        状态重置/残留造形也靠它）
#   TAKO_PSQL            psql 可执行文件，默认 psql
#   TAKO_WS_ROOT         引擎 -workspace 根（文件字节断言用）
#   TAKO_MODEL           模型 ref，默认 deepseek/deepseek-flash
#   TAKO_ENGINE_PIDS     崩溃场要 kill -9 的引擎 PID（空格分隔）——只指隔离实例
#   TAKO_ENGINE_RESTART  重启命令（一行 shell 片段，后台起；与被杀实例同 -pg/-redis/-workspace）。
#                        注意先 cd 到 yk-tako-eino 再启动——引擎从 cwd 读 .env 的模型密钥、
#                        按 cwd 找 flow-runner，在仓库根起会直接「没有可用的模型厂商」退出。
#
# 四场：
#   1 正常发布   真跑一轮 Flow（规划 run 建 Flow，脚本直接 return，不调子代理）
#                → content/ 出 <日期>-<标题>.md（头部含 flowId、正文含 report_md）；
#                详情 resultPublishStatus=published；来源会话 log 出现 file_ref 行且 path 一致。
#   2 补发与幂等 a) SQL 把已发布行重置回 pending（等价「终态事务已提交、发布没跑成」的
#                crash 残留——发布窗口是毫秒级，轮询不可判，语义等价用确定性路径承载）；
#                b) SQL 置 publishing 且 updated_at 回拨超时（发布中途死的残留）；
#                都要求 reconcile 补回 published、路径不变、该 flowId 仍只有一个文件。
#                c) 真 kill -9：带 researcher 调用的长 Flow running 时杀引擎 → 重启 →
#                显式 resume → succeeded + published + 文件在（真实崩溃链）。
#   3 同名冲突   F1 的 goal 原样 SQL 种第二个 succeeded+pending 的 Flow（标题同源，
#                走真发布路径）→ reconcile 发布时撞名 → 文件名带 -2、F1 字节不变。
#   4 blocked    content 目录置只读再真跑一轮 → blocked + 机器原因可见、Flow 仍 succeeded；
#                恢复写权 → republish → 200 pending → reconcile 补成 published；
#                再对 published republish → 400 120106；未知 Flow → 404 120001。
#
# 纪律：kill 只打 TAKO_ENGINE_PIDS 指定的隔离 PID；不调 /api/dev/reset；
# 注册密码随机；模型密钥只从 .env 读。
set -u
source "$(dirname "${BASH_SOURCE[0]}")/agent_task_live_lib.sh"

ml_need_dsn

FLOW_GOAL_A='创建一条 Dynamic Workflow：脚本不调用任何子代理，只 return 这个 JSON 对象 {"report_md":"# 发布验证甲","probe":"alpha"}。创建成功就结束，不要做别的。'
FLOW_GOAL_D='创建一条 Dynamic Workflow：脚本不调用任何子代理，只 return 这个 JSON 对象 {"report_md":"# 发布验证丁","probe":"delta"}。创建成功就结束，不要做别的。'
FLOW_GOAL_KILL='创建一条 Dynamic Workflow：必须用 agent() 调用 researcher 两次（第一次问「Go 的 context 包是什么」，第二次问「Go 的 errgroup 是什么」，两次串行 await），把两段回答合成 {"qa1":…,"qa2":…} 返回。不要给 agent() 传 outputSchema 参数。'

# —— 帮手 ——

# fp_flow_ids → 当前项目已有 flowId（换行分隔）。
fp_flow_ids(){
  curl -sS "$B/api/workspaces/$WID/flows" -H "Authorization: Bearer $TOK" 2>/dev/null \
    | jq -r '.data.flows[]?.flowId // empty' 2>/dev/null
}

# fp_post_flow $1=goal → 以 executionMode=flow 投一场（规划 run 的模型据此调 start_flow）。
# 会话忙（上一场刚落定）重试最多 120s。设 SID。
fp_post_flow(){
  local text="$1" deadline=$((SECONDS + 120)) resp code
  while :; do
    resp=$(jq -cn --arg t "$text" --arg m "m_fp_$(date +%s)_$RANDOM" --arg w "$WID" \
      '{messageId:$m,text:$t,executionMode:"flow",workspaceId:$w}' \
      | curl -sS -X POST "$B/api/runs" -H "Authorization: Bearer $TOK" -H 'Content-Type: application/json' -d @- 2>/dev/null)
    code=$(printf '%s' "$resp" | jq -r '.code // ""' 2>/dev/null)
    if [ "$code" = "0" ]; then
      SID=$(printf '%s' "$resp" | jq -r .data.sessionId)
      return 0
    fi
    if [ "$code" = "112101" ] && [ "$SECONDS" -lt "$deadline" ]; then sleep 3; continue; fi
    echo "flow 投递失败：$resp" >&2; exit 2
  done
}

# fp_new_flow $1=goal $2=超时秒（默认 180）：投递 → 轮询「列表里出现新 flowId」→ 设 FID。
# 不按 goal 文本匹配——flow_runs.goal 是规划模型在 start_flow 里自己写的。
fp_new_flow(){
  local before goal="$1" deadline=$((SECONDS + ${2:-180})) new=""
  before=$(fp_flow_ids)
  fp_post_flow "$goal"
  while [ "$SECONDS" -lt "$deadline" ]; do
    new=$(fp_flow_ids | grep -vxF "$before" | head -1)
    [ -n "$new" ] && { FID="$new"; return 0; }
    sleep 1
  done
  echo "投递后 $deadline 秒内列表里没出现新 Flow（goal=${goal}）——规划 run 没调 start_flow？" >&2
  return 1
}

# fp_field $1=flowId $2=字段名 → GET /api/flows/:id 的 data 字段值（拉不到回空）。
fp_field(){
  curl -sS "$B/api/flows/$1" -H "Authorization: Bearer $TOK" 2>/dev/null | jq -r ".data.$2 // \"\"" 2>/dev/null
}

# fp_wait_field $1=flowId $2=字段名 $3=期望值 $4=超时秒（默认 240）。等到回 0。
fp_wait_field(){
  local deadline=$((SECONDS + ${4:-240})) v
  while [ "$SECONDS" -lt "$deadline" ]; do
    v=$(fp_field "$1" "$2")
    [ "$v" = "$3" ] && return 0
    sleep 1
  done
  return 1
}

# fp_wait_succeeded $1=flowId $2=超时秒：等 succeeded（顺带意味发布已登记 pending）。
fp_wait_succeeded(){
  if fp_wait_field "$1" status succeeded "${2:-240}"; then return 0; fi
  echo "Flow $1 未在限时内 succeeded（当前 $(fp_field "$1" status)）" >&2
  return 1
}

# fp_file_of $1=flowId → 发布文件物理路径（内容根/resultPath）。
fp_file_of(){ printf '%s/%s' "$CONTENT_DIR" "$(fp_field "$1" 'resultPath')"; }

# fp_assert_file $1=flowId $2=场景名：文件存在 + 第 3 行 flowId 匹配。
fp_assert_file(){
  local f; f=$(fp_file_of "$1")
  if [ -f "$f" ]; then
    ok "${2}：content/ 文件存在（$(fp_field "$1" 'resultPath')）"
    if head -3 "$f" | tail -1 | grep -qF "Flow: \`$1\`"; then
      ok "${2}：文件头 flowId 匹配"
    else
      no "${2}：文件头 flowId 不匹配（$(head -3 "$f" | tail -1)）"
    fi
  else
    no "${2}：content/ 文件不存在（${f}）"
  fi
}

# fp_assert_single_file $1=flowId $2=场景名：目录里该 flowId 的头只出现一次（幂等不重复建文件）。
fp_assert_single_file(){
  local n
  n=$(grep -l "Flow: \`$1\`" "$CONTENT_DIR"/*.md 2>/dev/null | wc -l | tr -d ' ')
  eq "${2}：该 flowId 的文件恰好一份" "1" "$n"
}

# fp_seed_flow $1=flowId $2=goal $3=final_result $4=publish_status [$5=result_path [$6=publish_error]]：
# SQL 种一行 succeeded 的 Flow（与当前租户/项目/来源会话同归属），交给真发布路径。
fp_seed_flow(){
  local rp="${5:-}" err="${6:-}"
  ml_sql "INSERT INTO flow_runs (id,tenant_id,user_id,workspace_id,source_kind,source_session_id,source_run_id,create_idempotency_key,goal,status,script,args_json,allow_agents,agent_snapshot_json,final_result,finished_at,result_path,result_publish_status,result_publish_error,created_at,updated_at)
    VALUES ('$1','$TEN','$ML_UID','$WID','flow_slash','$SID','r_$1','k_$1','$2','succeeded','return 1;','{}','[]','{}','$3',now(),'$rp','$4','$err',now(),now())
    ON CONFLICT (id) DO UPDATE SET final_result=EXCLUDED.final_result, finished_at=now(), result_path=EXCLUDED.result_path, result_publish_status=EXCLUDED.result_publish_status, result_publish_error=EXCLUDED.result_publish_error" >/dev/null
}

# —— 场景 0：身份与项目 ——
echo "═══ 场景 0：注册 / 建项目 ═══"
ml_signup fp
WID=$(curl -sS -X POST "$B/api/workspaces" -H "Authorization: Bearer $TOK" -H 'Content-Type: application/json' \
  -d "{\"name\":\"flow-publish-$(date +%s)\"}" | jq -r .data.workspace.id)
[ -n "$WID" ] && [ "$WID" != "null" ] && ok "workspace 建好 $WID" || { echo "建项目失败" >&2; exit 2; }
CONTENT_DIR="$WS_ROOT/tenants/$TEN/workspaces/$WID/content"

# —— 场景 1：正常发布 ——
echo "═══ 场景 1：正常发布 ═══"
fp_new_flow "$FLOW_GOAL_A" 180 || exit 2
F_A="$FID"
fp_wait_succeeded "$F_A" 240 || exit 2
ok "场景1：Flow succeeded（${F_A}）"
eq "succeeded 后发布状态即 published" "published" "$(fp_field "$F_A" resultPublishStatus)"
GOAL_A=$(fp_field "$F_A" goal)
RPATH_A=$(fp_field "$F_A" 'resultPath')
if [ -n "$RPATH_A" ]; then ok "resultPath 非空（${RPATH_A}）"; else no "resultPath 为空"; fi
fp_assert_file "$F_A" "场景1"
if grep -q '发布验证甲' "$(fp_file_of "$F_A")" 2>/dev/null; then ok "场景1：正文含 report_md 数据"; else no "场景1：正文不含 report_md 数据"; fi
# file_ref 日志行：交付 run 由调度认领（task scheduler 一轮 + 模型交付），宽限 240s。
fr_deadline=$((SECONDS + 240)); fr_hit=""
while [ "$SECONDS" -lt "$fr_deadline" ]; do
  fr_hit=$(curl -sS "$B/api/sessions/$SID/log?runlogOffset=0" -H "Authorization: Bearer $TOK" 2>/dev/null \
    | jq -r --arg p "$RPATH_A" '.data.rows[]? | select(.role == "file_ref") | .text' 2>/dev/null \
    | jq -r --arg p "$RPATH_A" 'select(.path == $p) | .path' 2>/dev/null | head -1)
  [ -n "$fr_hit" ] && break
  sleep 2
done
if [ -n "$fr_hit" ]; then ok "来源会话 log 出现 file_ref 行且 path 与 API 一致"; else no "等不到 file_ref 日志行（path=${RPATH_A}）"; fi

# —— 场景 3：同名冲突（同 goal 第二个 Flow 撞名 → -2，F1 字节不变）——
# 种子 id 带随机后缀：同库重跑不撞上一轮的行（撞了 ON CONFLICT 也不改归属租户，列表里 404）。
echo "═══ 场景 3：同名冲突 ═══"
FILE_A_SHA=$(shasum -a 256 "$(fp_file_of "$F_A")" 2>/dev/null | cut -d' ' -f1)
F_CONFLICT="fl_fp_conflict_${RANDOM}_$$"
fp_seed_flow "$F_CONFLICT" "$GOAL_A" '{"report_md":"# 发布验证甲（第二份）","probe":"beta"}' "pending" ""
if fp_wait_field "$F_CONFLICT" resultPublishStatus published 60; then
  ok "场景3：第二个 Flow 由 reconcile 发布成功"
else
  no "场景3：第二个 Flow 未 published（当前 $(fp_field "$F_CONFLICT" resultPublishStatus)）"
fi
RPATH_B=$(fp_field "$F_CONFLICT" 'resultPath')
case "$RPATH_B" in
  *-2.md) ok "第二个文件带 -2 后缀（${RPATH_B}）" ;;
  *) no "第二个文件应为 -2 后缀，实际 $RPATH_B" ;;
esac
fp_assert_file "$F_CONFLICT" "场景3"
if [ "$(shasum -a 256 "$(fp_file_of "$F_A")" 2>/dev/null | cut -d' ' -f1)" = "$FILE_A_SHA" ]; then
  ok "场景3：第一个文件字节不变"
else
  no "场景3：第一个文件字节被改动"
fi

# —— 场景 2a/2b：reconcile 补发与幂等（确定性 crash 残留）——
echo "═══ 场景 2a：pending 残留补发（幂等）═══"
ml_sql "UPDATE flow_runs SET result_publish_status='pending', updated_at=now() WHERE id='$F_A'" >/dev/null
if fp_wait_field "$F_A" resultPublishStatus published 30; then
  ok "2a：reconcile 把 pending 补回 published"
else
  no "2a：pending 没被补发（当前 $(fp_field "$F_A" resultPublishStatus)）"
fi
eq "2a：路径不变" "$RPATH_A" "$(fp_field "$F_A" 'resultPath')"
fp_assert_single_file "$F_A" "2a"

echo "═══ 场景 2b：publishing 超时残留回置补发 ═══"
ml_sql "UPDATE flow_runs SET result_publish_status='publishing', updated_at=now() - interval '10 minutes' WHERE id='$F_A'" >/dev/null
if fp_wait_field "$F_A" resultPublishStatus published 30; then
  ok "2b：publishing 残留被回置并补发回 published"
else
  no "2b：publishing 残留未恢复（当前 $(fp_field "$F_A" resultPublishStatus)）"
fi
eq "2b：路径不变" "$RPATH_A" "$(fp_field "$F_A" 'resultPath')"
fp_assert_single_file "$F_A" "2b"

# —— 场景 2c：真 kill -9 → 重启 → 显式 resume → 补发 ——
echo "═══ 场景 2c：kill -9 崩溃链 ═══"
if [ -z "${TAKO_ENGINE_RESTART:-}" ]; then
  echo "  ⚠️  缺 TAKO_ENGINE_RESTART，跳过 2c（不假装跑过）"
else
  # 每轮尝试动态取引擎 PID（重启后 PID 会变）；最多两次——规划模型偶发写出带不支持
  # 关键字的 outputSchema（flow_schema 严格契约），Flow 恢复后会 failed，那是模型面
  # 抖动不是发布链缺陷，重试一轮即可，不为省事判绿。
  fp_port="${B##*:}"
  for attempt in 1 2; do
    [ "$attempt" = "2" ] && echo "  ↻ 2c 第 2 次尝试（第 1 次 Flow 恢复后 failed 属模型脚本抖动）"
    PIDS_NOW=$(lsof -tiTCP:"$fp_port" -sTCP:LISTEN 2>/dev/null | tr '\n' ' ')
    fp_new_flow "$FLOW_GOAL_KILL" 180 || exit 2
    F_KILL="$FID"
    # 等 running 的瞬间杀：带 researcher 调用的 Flow running 窗口以十秒计，轮询 0.2s 足够。
    killed=""; st=""
    for _ in $(seq 1 1500); do
      st=$(fp_field "$F_KILL" status)
      if [ "$st" = "running" ]; then
        kill -9 $PIDS_NOW && killed=1
        break
      fi
      if [ "$st" = "succeeded" ] || [ "$st" = "failed" ]; then break; fi
      sleep 0.2
    done
    if [ -z "$killed" ]; then
      no "2c：第 ${attempt} 次没能在 running 窗口内杀掉引擎（最后状态 ${st}）——Flow 太快或 PID 不对"
      continue
    fi
    ok "2c：running 中 kill -9"
    sleep 2
    eval "$TAKO_ENGINE_RESTART"
    up=""
    for _ in $(seq 1 120); do
      code=$(curl -sS -o /dev/null -w '%{http_code}' "$B/api/workspaces/$WID/flows" -H "Authorization: Bearer $TOK" 2>/dev/null)
      [ "$code" = "200" ] && { up=1; break; }
      sleep 1
    done
    if [ -z "$up" ]; then
      no "2c：引擎重启后没活过来"
      continue
    fi
    ok "2c：引擎重启就绪"
    sleep "${TAKO_LEASE_WAIT:-35}"   # 旧租约过期，resume 才接得动
    resp=$(curl -sS -X POST "$B/api/flows/$F_KILL/resume" -H "Authorization: Bearer $TOK" 2>/dev/null)
    if [ "$(printf '%s' "$resp" | jq -r '.code // ""' 2>/dev/null)" = "0" ]; then
      ok "2c：resume 被接受"
    else
      no "2c：resume 被拒（${resp}）"
      continue
    fi
    if fp_wait_field "$F_KILL" resultPublishStatus published 600; then
      ok "2c：恢复后补发成功"
      fp_assert_file "$F_KILL" "2c"
      break
    else
      no "2c：恢复后未 published（flow 状态 $(fp_field "$F_KILL" status)）"
    fi
  done
fi

echo "═══ 场景 4：blocked 与重试 ═══"
chmod 0555 "$CONTENT_DIR" 2>/dev/null || true
fp_new_flow "$FLOW_GOAL_D" 180 || { chmod 0755 "$CONTENT_DIR" 2>/dev/null || true; exit 2; }
F_BLOCK="$FID"
fp_wait_succeeded "$F_BLOCK" 240 || { chmod 0755 "$CONTENT_DIR" 2>/dev/null || true; exit 2; }
ok "场景4：Flow succeeded（${F_BLOCK}）"
eq "场景4：发布受阻落 blocked" "blocked" "$(fp_field "$F_BLOCK" resultPublishStatus)"
eq "场景4：Flow 终态不受发布影响" "succeeded" "$(fp_field "$F_BLOCK" status)"
ERR4=$(fp_field "$F_BLOCK" 'resultPublishError')
if [ -n "$ERR4" ]; then
  ok "场景4：blocked 机器原因可见（$(printf '%s' "$ERR4" | head -c 80)…）"
else
  no "场景4：blocked 没有机器原因"
fi
if [ -z "$(fp_field "$F_BLOCK" 'resultPath')" ]; then ok "场景4：只读目录下无发布文件（resultPath 为空）"; else no "场景4：只读目录下不该有 resultPath"; fi
chmod 0755 "$CONTENT_DIR" 2>/dev/null || true
resp=$(curl -sS -X POST "$B/api/flows/$F_BLOCK/republish" -H "Authorization: Bearer $TOK" 2>/dev/null)
eq "republish 成功" "0" "$(printf '%s' "$resp" | jq -r '.code // ""' 2>/dev/null)"
eq "republish 回 pending" "pending" "$(printf '%s' "$resp" | jq -r '.data.resultPublishStatus // ""' 2>/dev/null)"
if fp_wait_field "$F_BLOCK" resultPublishStatus published 60; then
  ok "republish 后 reconcile 补成 published"
  fp_assert_file "$F_BLOCK" "场景4"
else
  no "republish 后未 published（当前 $(fp_field "$F_BLOCK" resultPublishStatus)）"
fi
resp=$(curl -sS -X POST "$B/api/flows/$F_BLOCK/republish" -H "Authorization: Bearer $TOK" 2>/dev/null)
eq "published 再 republish 回 400" "400" "$(curl -sS -o /dev/null -w '%{http_code}' -X POST "$B/api/flows/$F_BLOCK/republish" -H "Authorization: Bearer $TOK" 2>/dev/null)"
eq "published 再 republish 业务码 120106" "120106" "$(printf '%s' "$resp" | jq -r '.code // ""' 2>/dev/null)"
eq "published 再 republish 文案" "Flow 结果当前状态不可重新发布" "$(printf '%s' "$resp" | jq -r '.message // ""' 2>/dev/null)"
resp=$(curl -sS -X POST "$B/api/flows/fl_nope/republish" -H "Authorization: Bearer $TOK" 2>/dev/null)
eq "未知 Flow republish 回 404" "404" "$(curl -sS -o /dev/null -w '%{http_code}' -X POST "$B/api/flows/fl_nope/republish" -H "Authorization: Bearer $TOK" 2>/dev/null)"
eq "未知 Flow republish 业务码 120001" "120001" "$(printf '%s' "$resp" | jq -r '.code // ""' 2>/dev/null)"

ml_summary
