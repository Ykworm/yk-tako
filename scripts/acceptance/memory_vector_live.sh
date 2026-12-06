#!/usr/bin/env bash
# memory_vector_live.sh —— 记忆的向量臂（doc/109 第一包 M6；施工包 §12.2）。
#
# 场景（一条一条都要跑到）：
#   1. 存一条「周六凌晨发布」的记忆；
#   2. **没配 embedding 时** q=周末什么时候部署 是 0 命中（BM25 是词面检索：「周末」不命中「周六」）；
#   3. 用户配 embedding（指向假模型的 embeddings 路由）→ **等补算完成** → 同一查询命中 1 条；
#   4. 同组织另一位没配的用户仍是 0 命中；
#   5. 第三位用另一个 embedding 模型的用户不受影响：他的向量表行数不变、他自己的查询照旧命中；
#   6. 这位用户换到另一个 embedding 空间 → 补算期间**词面照常**、补完后命中；
#   7. 换回第一个空间立刻命中（旧空间的向量还在）；
#   8. 罕见标识符 TAKO-1234 只在词面命中：开了向量之后仍查得到，且稳进召回前 5
#      （它和向量第一名并列在最前）。
#
# 证据：recall 的返回（前后两份）、两张空间表各自的行数、pg_indexes 里两张表的 HNSW 索引。
#
# 用法（本机无 docker，PG 沿 dev.sh 的 5433 实例；psql 不在 PATH 时给 TAKO_PSQL）：
#   LC_ALL=C TAKO_PG_DSN="host=127.0.0.1 port=5433 dbname=tako_vec sslmode=disable" \
#   TAKO_PSQL="$HOME/dev/ykcode/learn-golang/otel-ch-native/bin/postgres/bin/psql" \
#     bash scripts/acceptance/memory_vector_live.sh
#
# 参数化：TAKO_PG_DSN（必填）、TAKO_PSQL、TAKO_ENGINE_PORT（默认 8951）、
#   TAKO_FAKE_PORT（默认 8952）、TAKO_FAKE2_PORT（默认 8953，第二台假模型：embeddings 慢一点，
#   用来留出「补算还在进行」的观察窗）、TAKO_REDIS_URL、TAKO_ENV、TAKO_WORKDIR。
set -uo pipefail
export LC_ALL=C

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
# shellcheck disable=SC1090
source "$ROOT/scripts/acceptance/model_slot_live_lib.sh"

echo "===== 记忆向量臂活体：换了说法能查到（doc/109 第一包）====="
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
msl_start_fake "$MSL_FAKE_PORT" "$MSL_FLOG" 0
FAKE1="http://127.0.0.1:$MSL_FAKE_PORT"
# 第二台假模型：embeddings 先睡一会儿（默认关），用来把「补算进行中」这个窗口留住。
MSL_FAKE2_PORT=$(msl_free_port "${TAKO_FAKE2_PORT:-8953}")
msl_start_fake "$MSL_FAKE2_PORT" "$MSL_SCRATCH/fake2.log" "${TAKO_FAKE_EMBED_DELAY:-12}" MSL_FAKE2_PID
FAKE2="http://127.0.0.1:$MSL_FAKE2_PORT"
echo "  假模型 1：$FAKE1（pid=$MSL_FAKE_PID）"
echo "  假模型 2：$FAKE2（pid=$MSL_FAKE2_PID，embeddings 延迟 ${TAKO_FAKE_EMBED_DELAY:-12}s）"

# ── 三位用户（同一个组织）───────────────────────────────────────────────────
ml_signup owner
TEN="$TEN"; OWNER_TOK="$TOK"; OWNER_UID="$ML_UID"; OWNER_EMAIL="$ML_EMAIL"

add_member(){
  local name="$1" em pw resp tok refresh uid code ntok
  em="mlive_${name}_$(date +%s)_${RANDOM}@tako.test"
  pw="pw_${RANDOM}_$(date +%s)_$$"
  resp=$(curl -sS -X POST "$B/api/auth/signup" -H 'Content-Type: application/json' \
    -d '{"email":"'"$em"'","password":"'"$pw"'"}')
  tok=$(printf '%s' "$resp" | jq -r '.data.accessToken // empty')
  refresh=$(printf '%s' "$resp" | jq -r '.data.refreshToken // empty')
  uid=$(printf '%s' "$resp" | jq -r '.data.user.id // empty')
  [ -n "$tok" ] || { no "$name 注册失败：$resp"; return 1; }
  resp=$(msl_add_member "$OWNER_TOK" "$TEN" "$em" member)
  code=$(printf '%s' "$resp" | jq -r '.code')
  [ "$code" = "0" ] || { no "把 $name 加进组织失败：$resp"; return 1; }
  ntok=$(msl_switch_tenant "$tok" "$TEN" "$refresh")
  [ -n "$ntok" ] || { no "$name 切到组织失败"; return 1; }
  NEW_TOK="$ntok"; NEW_UID="$uid"; NEW_EMAIL="$em"
  return 0
}
add_member novec || true
NOVEC_TOK="$NEW_TOK"; NOVEC_UID="$NEW_UID"
add_member other || true
OTHER_TOK="$NEW_TOK"; OTHER_UID="$NEW_UID"

# ── 1. 存三条记忆（直接写 memory_items，与既有验收用例 105/110 同一手法）──────
# 甲：两条（一条「周六凌晨发布」、一条罕见标识符）；乙丙各一条同样的「周六凌晨发布」。
# 乙也有一条同样的记忆——这样「乙 0 命中」才是真的（同样的数据摆在面前，词面查不到）。
insert_item(){ # $1=id $2=uid $3=content
  ml_sql "INSERT INTO memory_items (id, tenant_id, user_id, workspace, layer, scope, content, quote, state, source, created_at, updated_at) VALUES ('$1', '$TEN', '$2', '', 'recall', 'user', '$3', '$3', 'active', 'user', now(), now())"
  eq "写入记忆 $1" "1" "$(ml_sql "SELECT count(*) FROM memory_items WHERE id='$1'")"
}
insert_item mem_m8_alpha_weekend "$OWNER_UID" "周六凌晨发布新版"
insert_item mem_m8_alpha_ident "$OWNER_UID" "灰度单号 TAKO-1234 走的是灰度通道"
insert_item mem_m8_novec_weekend "$NOVEC_UID" "周六凌晨发布新版"
insert_item mem_m8_other_weekend "$OTHER_UID" "周六凌晨发布新版"

# ── 帮手 ───────────────────────────────────────────────────────────────────
# QVEC 是查询「周末什么时候部署」在假模型上的向量（含「周末」→ 第 0 分量 1.0，其余 0）。
QVEC="[$(python3 -c "print(','.join(['1']+['0']*63))")]"
# sim_table 打印空间表里每条向量与查询向量的余弦相似度（**库里的事实**）。
sim_table(){ # $1=空间表
  ml_sql_raw "SELECT memory_item_id, round((1-(embedding <=> '$QVEC'::vector))::numeric,3) AS cos FROM $1" | sed 's/^/      /'
}
# hits 打一次召回，回显命中数与块。
hits(){ # $1=token $2=query → 设 HIT_N / HIT_BLOCK
  local resp; resp=$(msl_recall "$1" "$2")
  HIT_N=$(printf '%s' "$resp" | jq -r '.data.memoryHits')
  HIT_BLOCK=$(printf '%s' "$resp" | jq -r '.data.block')
  echo "    查询「$2」→ memoryHits=$HIT_N"
}
# space_of 查某个引用对应的空间表名。
space_of(){ ml_sql "SELECT table_name FROM memory_embedding_spaces WHERE ref='$1' ORDER BY created_at LIMIT 1"; }
# space_rows 查空间表里的行数。
space_rows(){ ml_sql "SELECT count(*) FROM $1"; }
# wait_space_rows 等空间表里的行数到期望值（补算是异步的：任务跑完才有向量）。
wait_space_rows(){ # $1=表 $2=期望 $3=超时秒
  local tbl="$1" want="$2" deadline=$((SECONDS + ${3:-240})) n
  while [ "$SECONDS" -lt "$deadline" ]; do
    n=$(ml_sql "SELECT count(*) FROM $tbl")
    [ "${n:-0}" = "$want" ] && return 0
    sleep 2
  done
  return 1
}

# ── 2. 没配 embedding：0 命中 ──────────────────────────────────────────────
echo "  ① 还没配 embedding（词面检索：「周末」不命中「周六」）"
hits "$OWNER_TOK" "周末什么时候部署"
eq "甲没配 embedding 时 0 命中" "0" "$HIT_N"
hits "$NOVEC_TOK" "周末什么时候部署"
eq "乙没配 embedding 时 0 命中" "0" "$HIT_N"

# ── 3. 甲配 embedding → 等补算 → 同一查询命中 1 条 ───────────────────────
echo "  ② 甲配 embedding（fake/alpha @ $FAKE1/v1）"
RESP=$(msl_put_slot "$OWNER_TOK" embedding "fake/alpha" "$FAKE1/v1" openai "$MSL_FAKE_KEY")
eq "写 embedding 格成功" "0" "$(printf '%s' "$RESP" | jq -r '.code')"
SPACE_ALPHA=$(space_of "fake/alpha")
eq "空间表已建（memory_vec_<空间号>）" "1" "$(ml_sql "SELECT count(*) FROM memory_embedding_spaces WHERE ref='fake/alpha'")"
echo "    甲的空间表：$SPACE_ALPHA"
if wait_space_rows "$SPACE_ALPHA" 2 240; then
  ok "补算完成：甲的空间表里 2 条向量"
else
  no "补算 240s 没做完：$SPACE_ALPHA 里 $(space_rows "$SPACE_ALPHA") 条（要 2 条）"
fi
hits "$OWNER_TOK" "周末什么时候部署"
eq "甲配了 embedding 后同一查询命中 1 条" "1" "$HIT_N"
echo "    命中块：$HIT_BLOCK"
echo "    库里这条向量与查询向量的余弦相似度（数据本身对不对）："
sim_table "$SPACE_ALPHA"

# ── 4. 同组织另一位没配的用户仍是 0 命中 ──────────────────────────────────
hits "$NOVEC_TOK" "周末什么时候部署"
eq "乙仍然 0 命中（他没配 embedding，只有词面那一路）" "0" "$HIT_N"

# ── 5. 第三位用另一个 embedding 模型的用户不受影响 ────────────────────────
echo "  ③ 丙配另一个 embedding 模型（fake/gamma @ $FAKE1/v1）"
RESP=$(msl_put_slot "$OTHER_TOK" embedding "fake/gamma" "$FAKE1/v1" openai "$MSL_FAKE_KEY")
eq "写丙的 embedding 格成功" "0" "$(printf '%s' "$RESP" | jq -r '.code')"
SPACE_GAMMA=$(space_of "fake/gamma")
echo "    丙的空间表：$SPACE_GAMMA"
ALPHA_BEFORE=$(space_rows "$SPACE_ALPHA")
if wait_space_rows "$SPACE_GAMMA" 1 240; then
  ok "丙的补算完成：他的空间表里 1 条向量"
else
  no "丙的补算 240s 没做完：$SPACE_GAMMA 里 $(space_rows "$SPACE_GAMMA") 条（要 1 条）"
fi
eq "甲的空间表行数没被丙影响" "$ALPHA_BEFORE" "$(space_rows "$SPACE_ALPHA")"
hits "$OTHER_TOK" "周末什么时候部署"
eq "丙自己的查询照旧命中" "1" "$HIT_N"
echo "    丙的空间表与查询向量的余弦相似度："
sim_table "$SPACE_GAMMA"
hits "$OWNER_TOK" "周末什么时候部署"
eq "甲的查询照旧命中" "1" "$HIT_N"

# ── 6. 甲换到另一个 embedding 空间：补算期间词面照常，补完后命中 ─────────
echo "  ④ 甲换到另一个 embedding 空间（fake/delta @ $FAKE2/v1，embeddings 慢一点）"
RESP=$(msl_put_slot "$OWNER_TOK" embedding "fake/delta" "$FAKE2/v1" openai "$MSL_FAKE_KEY")
eq "写甲的新 embedding 格成功" "0" "$(printf '%s' "$RESP" | jq -r '.code')"
SPACE_DELTA=$(space_of "fake/delta")
echo "    新空间表：$SPACE_DELTA"
eq "新空间已建但还没有向量（补算刚开始）" "0" "$(space_rows "$SPACE_DELTA")"
echo "    补算中的任务行："
ml_sql_raw "SELECT kind, status, attempts FROM memory_jobs WHERE tenant_id='$TEN' AND kind IN ('embed','reembed') ORDER BY created_at" | sed 's/^/      /'
hits "$OWNER_TOK" "TAKO-1234"
eq "补算期间词面照常（罕见标识符仍查得到）" "1" "$HIT_N"
echo "    命中块：$HIT_BLOCK"
if wait_space_rows "$SPACE_DELTA" 2 300; then
  ok "新空间的补算完成：2 条向量"
else
  no "新空间的补算 300s 没做完：$(space_rows "$SPACE_DELTA") 条（要 2 条）"
fi
hits "$OWNER_TOK" "周末什么时候部署"
eq "补完后新空间命中 1 条" "1" "$HIT_N"
echo "    新空间表与查询向量的余弦相似度："
sim_table "$SPACE_DELTA"
eq "旧空间的向量还在（没被清）" "2" "$(space_rows "$SPACE_ALPHA")"

# ── 7. 换回第一个空间：立刻命中 ───────────────────────────────────────────
echo "  ⑤ 甲换回第一个空间（fake/alpha）"
RESP=$(msl_put_slot "$OWNER_TOK" embedding "fake/alpha" "$FAKE1/v1" openai "$MSL_FAKE_KEY")
eq "写回 fake/alpha 成功" "0" "$(printf '%s' "$RESP" | jq -r '.code')"
hits "$OWNER_TOK" "周末什么时候部署"
eq "换回第一个空间立刻命中 1 条（旧向量还在）" "1" "$HIT_N"

# ── 8. 罕见标识符：只在词面命中，仍稳进召回前 5 ───────────────────────────
echo "  ⑥ 罕见标识符 TAKO-1234（词面命中，向量那一路相似度恰好 0）"
hits "$OWNER_TOK" "TAKO-1234 周末什么时候部署"
eq "标识符与向量第一名都在召回里" "2" "$HIT_N"
# 位置按**条目序**量：块里两行是块头（<memory-context> 与 [System note…]），
# 条目行是 "- …" 开头的那几行。早先拿 grep -n 的原始行号去比「≤2」，
# 把块头算进了名次——文案写「行号是 3」、条件却是 -le 2，两边自相矛盾。
# 现在同时打印原始行号与条目序（该行之前有几条 "- " 行），断言按条目序判。
entry_ord(){ # $1=目标行号 → 它是第几条（块头不算）
  printf '%s\n' "$HIT_BLOCK" | awk -v target="$1" 'NR<target && /^- /{c++} END{print c+1}'
}
POS_ID_LINE=$(printf '%s' "$HIT_BLOCK" | grep -n "TAKO-1234" | head -1 | cut -d: -f1)
POS_VEC_LINE=$(printf '%s' "$HIT_BLOCK" | grep -n "周六凌晨发布" | head -1 | cut -d: -f1)
POS_ID=$(entry_ord "$POS_ID_LINE")
POS_VEC=$(entry_ord "$POS_VEC_LINE")
echo "    标识符在块里的行号：$POS_ID_LINE（条目序 $POS_ID）；向量第一名的行号：$POS_VEC_LINE（条目序 $POS_VEC）"
echo "    块原文："
printf '%s\n' "$HIT_BLOCK" | sed 's/^/      /'
if [ -n "$POS_ID" ] && [ "$POS_ID" -le 2 ]; then
  ok "标识符稳进召回前 2（和向量第一名并列在最前）"
else
  no "标识符的名次是 $POS_ID（没进前 2）——原始行号 $POS_ID_LINE"
fi

# ── 索引证据 ───────────────────────────────────────────────────────────────
echo "  向量表与索引："
ml_sql_raw "SELECT space_id, ref, dim, table_name, index_kind FROM memory_embedding_spaces ORDER BY created_at" | sed 's/^/    /'
ml_sql_raw "SELECT indexname, indexdef FROM pg_indexes WHERE tablename LIKE 'memory_vec_%' ORDER BY indexname" | sed 's/^/    /'
eq "三张空间表都建了 HNSW 索引" "3" "$(ml_sql "SELECT count(*) FROM pg_indexes WHERE tablename LIKE 'memory_vec_%' AND indexdef ILIKE '%hnsw%'")"
eq "alpha 空间表的维度是 64" "64" "$(ml_sql "SELECT dim FROM memory_embedding_spaces WHERE ref='fake/alpha'")"

echo
echo "  证据文件：引擎日志 $MSL_ELOG"
ml_summary
