#!/usr/bin/env bash
# memory_vector_bench.sh —— 向量检索的**规模压测**（doc/109 第一包 M6；施工包 §12.2 末行）。
#
# **不进必过项**：它量的是规模上限，不是对错。数字交回主 Agent，写进 doc/109 §9.3。
#
# 场景（不调模型）：
#   往一个空间表**直接灌** N 条随机向量（N 取十万、百万两档），按租户和用户分摊
#   （10 个租户 × 10 个用户 = 100 个「租户-用户」对，每对 N/100 行）；
#   查询向量也是随机的；量「前 50 名」查询在**可见比例 100%、10%、1%** 三档下的 P50 和 P95。
#
# 口径说明（写在这里，免得数字被误读）：
#   - 表的形状用**真表**：引擎自己建 memory_items 与 recall_items；空间表照
#     EnsureSpace 的 DDL 建（vector(64) + 主键外键 + HNSW 余弦索引）；
#   - 向量是**稠密的 64 维随机向量**，按 200 个簇生成（查询向量取某个簇心），
#     这样「前 50 名」是真的前 50 名（纯随机向量在 64 维里两两余弦≈0，
#     生产阈值 0.1 会把候选全滤掉，量出来的就不是「前 50 名查询」了）；
#   - 可见比例走**生产那条可见性谓词**（tenant_id / scope / user_id / expires_at / state）。
#
# 用法：
#   LC_ALL=C TAKO_PG_DSN="host=127.0.0.1 port=5433 dbname=tako_bench sslmode=disable" \
#   TAKO_PSQL="$HOME/dev/ykcode/learn-golang/otel-ch-native/bin/postgres/bin/psql" \
#     bash scripts/acceptance/memory_vector_bench.sh
#
# 参数化：TAKO_PG_DSN（必填）、TAKO_PSQL、TAKO_ENGINE_PORT、TAKO_REDIS_URL、
#   TAKO_BENCH_SIZES（默认 100000,1000000）、TAKO_BENCH_QUERIES（每格查询数，默认 20）、
#   TAKO_BENCH_CLUSTERS（簇数，默认 200）、TAKO_BENCH_DIM（维度，默认 64）、
#   TAKO_BENCH_INDEX（before=默认，生产建法：先建 HNSW 索引再灌向量；after=非生产建法：灌完批量建索引）、
#   TAKO_BENCH_SKIP_LOAD（1=不重灌，直接量现有表）。
set -uo pipefail
export LC_ALL=C

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
# shellcheck disable=SC1090
source "$ROOT/scripts/acceptance/model_slot_live_lib.sh"

SIZES="${TAKO_BENCH_SIZES:-100000,1000000}"
QUERIES="${TAKO_BENCH_QUERIES:-20}"
CLUSTERS="${TAKO_BENCH_CLUSTERS:-200}"
DIM="${TAKO_BENCH_DIM:-64}"
BENCH_TABLE="memory_vec_bench"
BENCH_USER="usr_0"
BENCH_TENANT="ten_0"
BENCH_TENANT_USERS="usr_0,usr_10,usr_20,usr_30,usr_40,usr_50,usr_60,usr_70,usr_80,usr_90"

echo "===== 向量检索规模压测（不进必过项）====="
echo "  规模档：$SIZES；每格查询数：$QUERIES；簇数：$CLUSTERS；维度：$DIM"

# 前置：命令、库、扩展（**不要求 broker**——压测不跑记忆任务）。
msl_need_cmd curl "要发 HTTP 请求"
msl_need_cmd jq "要读 JSON 响应"
msl_need_cmd python3 "要生成向量与算分位"
[ -n "$PSQL" ] || { echo "缺环境，未跑：没有 psql（用 TAKO_PSQL 指绝对路径）" >&2; exit 2; }
command -v "$PSQL" >/dev/null 2>&1 || { echo "缺环境，未跑：找不到 psql：$PSQL" >&2; exit 2; }
if [ -z "$DSN" ]; then
  echo "缺环境，未跑：必填参数缺了：TAKO_PG_DSN（隔离 PG 库，别拿开发库当靶子）" >&2
  exit 2
fi
msl_ensure_db
msl_scratch
trap 'msl_stop' EXIT

MSL_ENGINE_PORT=$(msl_free_port "${TAKO_ENGINE_PORT:-8951}")
msl_start_engine "$MSL_ENGINE_PORT"
B="http://127.0.0.1:$MSL_ENGINE_PORT"
export TAKO_BASE="$B"
echo "  引擎（自起）：$B（pid=$MSL_ENGINE_PID）"

# ── 生成器（python3，随机向量；输出 CSV 给 psql COPY）──────────────────────
GEN="$MSL_SCRATCH/gen_vectors.py"
cat > "$GEN" <<'PYEOF'
import math, random, sys

n = int(sys.argv[1])
dim = int(sys.argv[2])
clusters = int(sys.argv[3])
seed = int(sys.argv[4])

rng = random.Random(seed)
centers = []
for _ in range(clusters):
    v = [rng.gauss(0.0, 1.0) for _ in range(dim)]
    norm = math.sqrt(sum(x * x for x in v)) or 1.0
    centers.append([x / norm for x in v])

out = sys.stdout
for g in range(1, n + 1):
    c = centers[g % clusters]
    noise = [rng.gauss(0.0, 0.25) for _ in range(dim)]
    v = [c[i] + noise[i] for i in range(dim)]
    norm = math.sqrt(sum(x * x for x in v)) or 1.0
    v = [x / norm for x in v]
    # 向量字面量里有逗号 → CSV 里要加引号（不加会被当成多列）。
    out.write('mem_bench_%d,"[%s]",2026-01-01 00:00:00+00\n' % (g, ",".join("%.7g" % x for x in v)))
PYEOF

# 簇心（查询向量用同一套随机源 → 查询落在某个簇里）
QGEN="$MSL_SCRATCH/gen_query.py"
cat > "$QGEN" <<'PYEOF'
import math, random, sys

dim = int(sys.argv[1]); clusters = int(sys.argv[2]); seed = int(sys.argv[3]); pick = int(sys.argv[4])
rng = random.Random(seed)
centers = []
for _ in range(clusters):
    v = [rng.gauss(0.0, 1.0) for _ in range(dim)]
    norm = math.sqrt(sum(x * x for x in v)) or 1.0
    centers.append([x / norm for x in v])
c = centers[pick % clusters]
print("[" + ",".join("%.7g" % x for x in c) + "]")
PYEOF

# ── 建空间表（照 EnsureSpace 的 DDL：主键外键 + vector(N)）──────────────────
# HNSW 索引的建法有两档，**默认 before = 生产建法**：
#   before（默认）——照 EnsureSpace 的顺序：先建表 + 先建 HNSW 索引，**再灌向量**
#     （生产就是这个顺序：EnsureSpace 建空间时索引就在了，向量是一条条写进去的）。
#     灌一百万行时索引要增量维护，55 分钟还没灌完——这是**批量灌**的成本，
#     不是生产的稳态写路径（生产一条条写）。
#   after —— 灌完再批量建索引：100 万行 COPY 只用 41 秒，建索引几分钟。
#     **这不是生产建法**：图结构不同、而且规划器可能改走扫描路径，数字不能直接比。
#     想跑这档用 TAKO_BENCH_INDEX=after。
BENCH_INDEX="${TAKO_BENCH_INDEX:-before}"
# **SKIP_LOAD 路径不许碰表**：只测不重灌时，表里已经有（灌好的数据 + 建好的索引），
# 开头无条件 DROP 会把「灌了一小时的 100 万行 + 143 秒建好的索引」全清掉，
# 然后自己报「表里没数据，测不了」——本脚本第一版就是这样把 1M 那一档的数据毁掉的。
# 所以 DROP 与建表都放在「要重灌」这一支里。
if [ "${TAKO_BENCH_SKIP_LOAD:-0}" != "1" ]; then
  "$PSQL" "$DSN" -c "DROP TABLE IF EXISTS $BENCH_TABLE;" >/dev/null 2>&1
fi
"$PSQL" "$DSN" -c "CREATE TABLE IF NOT EXISTS $BENCH_TABLE (
  memory_item_id text PRIMARY KEY REFERENCES memory_items(id) ON DELETE CASCADE,
  embedding      vector($DIM) NOT NULL,
  created_at     timestamptz NOT NULL
);" >/dev/null || { echo "缺环境，未跑：建空间表失败" >&2; exit 2; }
if [ "$BENCH_INDEX" = "before" ]; then
  "$PSQL" "$DSN" -c "CREATE INDEX IF NOT EXISTS ${BENCH_TABLE}_hnsw ON $BENCH_TABLE USING hnsw (embedding vector_cosine_ops);" >/dev/null \
    || { echo "缺环境，未跑：建 HNSW 索引失败" >&2; exit 2; }
  echo "  空间表：$BENCH_TABLE（vector($DIM) + HNSW 余弦索引；索引先建、向量后灌 = 生产建法）"
else
  echo "  空间表：$BENCH_TABLE（vector($DIM)；HNSW 索引灌完后批量建 = 非生产建法）"
fi

# ── 三个可见比例的谓词 ─────────────────────────────────────────────────────
# 数组元素要**逐个加引号**：ARRAY['a,b'] 是一个含逗号的元素，不是两个元素。
# 早先写成 ANY(ARRAY['$BENCH_TENANT_USERS'])（逗号串整体塞进一个引号）时，
# 10% 那档一条都匹配不到——而且「可见比例」标签是算出来的，看不出来。
# 下面用 printf 把逗号串拆成逐个带引号的元素。
quoted_array(){ printf '%s' "$1" | tr ',' '\n' | sed "s/^/'/; s/\$/'/" | tr '\n' ',' | sed 's/,\$//'; }
VIS_ALL="(m.tenant_id = ANY(ARRAY['ten_0','ten_1','ten_2','ten_3','ten_4','ten_5','ten_6','ten_7','ten_8','ten_9'])
       AND (m.scope = 'user' AND m.user_id = ANY(ARRAY['usr_0','usr_1','usr_2','usr_3','usr_4','usr_5','usr_6','usr_7','usr_8','usr_9','usr_10','usr_11','usr_12','usr_13','usr_14','usr_15','usr_16','usr_17','usr_18','usr_19','usr_20','usr_21','usr_22','usr_23','usr_24','usr_25','usr_26','usr_27','usr_28','usr_29','usr_30','usr_31','usr_32','usr_33','usr_34','usr_35','usr_36','usr_37','usr_38','usr_39','usr_40','usr_41','usr_42','usr_43','usr_44','usr_45','usr_46','usr_47','usr_48','usr_49','usr_50','usr_51','usr_52','usr_53','usr_54','usr_55','usr_56','usr_57','usr_58','usr_59','usr_60','usr_61','usr_62','usr_63','usr_64','usr_65','usr_66','usr_67','usr_68','usr_69','usr_70','usr_71','usr_72','usr_73','usr_74','usr_75','usr_76','usr_77','usr_78','usr_79','usr_80','usr_81','usr_82','usr_83','usr_84','usr_85','usr_86','usr_87','usr_88','usr_89','usr_90','usr_91','usr_92','usr_93','usr_94','usr_95','usr_96','usr_97','usr_98','usr_99'])))"
VIS_TEN="(m.tenant_id = '$BENCH_TENANT' AND (m.scope = 'user' AND m.user_id = ANY(ARRAY[$(quoted_array "$BENCH_TENANT_USERS")])))"
VIS_USER="(m.tenant_id = '$BENCH_TENANT' AND (m.scope = 'user' AND m.user_id = '$BENCH_USER'))"

# ── 灌数据 + 测量 ──────────────────────────────────────────────────────────
# measure 跑 QUERIES 次「前 50 名」查询，回显命中行数与耗时分位。
#
# **向量字面量直接内联进 SQL**：psql 的 `-c` 路径**不做 `-v` 变量插值**
# （只有交互/stdin 输入路径才插值；`-c "SELECT :'q'"` 会报语法错）。
# 早先用 `-v q=... + :'q'` 的写法，每条 measure 查询都被 PostgreSQL 当语法错拒掉，
# 输出里只剩 ERROR: 和 Time:（psql 对失败语句照样打 Time:）——
# 量到的是「拒绝一条语法错语句」的耗时，数字全是假的。所以这里内联，并自检行数。
measure(){ # $1=标签 $2=谓词 $3=空间行数 $4=比例标签 $5=期望可见比例（小数）
  local label="$1" vis="$2" rows="$3" ratio="$4" frac="$5" i q out=""
  local hits_list="" vis_rows="" hits t
  # 实测可见行数（不是算出来的比例标签）。
  vis_rows=$(ml_sql "SELECT count(*) FROM $BENCH_TABLE v JOIN recall_items m ON m.id = v.memory_item_id WHERE $vis")
  [ -n "$vis_rows" ] || { echo "  ❌ 数不出可见行数（$label）——SQL 报错" >&2; exit 1; }
  # 自检：实测可见行数必须与期望比例对得上。对不上（尤其 0 行）说明谓词写坏了——
  # 「可见比例」只是个标签，不数一遍就不知道它是不是事实。
  local want got
  want=$(python3 -c "print(int(round($rows * $frac)))")
  got="$vis_rows"
  if [ "$want" -ge 1 ] && [ "$got" -eq 0 ]; then
    echo "  ❌ $label：期望可见约 $want 行（$rows × $frac），实测 0 行——谓词写坏了" >&2
    exit 1
  fi
  if [ "$want" -ge 1 ]; then
    local dev
    dev=$(python3 -c "print(abs($got - $want) / $want)")
    if python3 -c "import sys; sys.exit(0 if float('$dev') > 0.05 else 1)"; then
      echo "  ❌ $label：期望可见约 $want 行，实测 $got 行（偏差 $(python3 -c "print('%.1f%%' % (float('$dev')*100))")）——谓词与比例对不上" >&2
      exit 1
    fi
  fi
  for i in $(seq 1 "$QUERIES"); do
    q=$(python3 "$QGEN" "$DIM" "$CLUSTERS" 20261206 "$i")
    # 内联前先验字面量：只允许数字、逗号、e/E、正负号（小数点由 . 允许）——
    # 生成器出的是 [%.7g,%.7g,…]，不含引号与反斜杠，可以安全内联。
    if ! printf '%s' "$q" | grep -qE '^\[[0-9eE+.,-]+\]$'; then
      echo "  ❌ 查询向量字面量形状不对（$label 第 $i 次）：$q" >&2; exit 1
    fi
    out=$("$PSQL" "$DSN" -q \
      -c "\timing on" \
      -c "SELECT count(*) FROM (SELECT v.memory_item_id FROM $BENCH_TABLE v JOIN recall_items m ON m.id = v.memory_item_id WHERE $vis AND (1 - (v.embedding <=> '$q'::vector)) >= 0.1 ORDER BY v.embedding <=> '$q'::vector LIMIT 50) t;" \
      2>&1)
    hits=$(printf '%s' "$out" | grep -E "^[[:space:]]*[0-9]+[[:space:]]*$" | tail -1 | tr -d ' ')
    # **自检**：查询没出行数 = SQL 报错（不是「0 行」）。显式判红并退出非零，
    # 顺手把原文打出来——「没拿到数」不许当成「零」继续往下跑。
    if [ -z "$hits" ]; then
      echo "  ❌ 查询没出行数，说明 SQL 报错了（$label 第 $i 次查询）——原文如下：" >&2
      printf '%s\n' "$out" >&2
      exit 1
    fi
    hits_list="$hits_list $hits"
    t=$(printf '%s' "$out" | grep -E "^Time:" | tail -1 | awk '{print $2}')
    [ -n "$t" ] || t=0
    printf '%s ' "$t" >> "$MSL_SCRATCH/times.txt"
    if [ "$i" = "1" ]; then
      # 一次 EXPLAIN（ANALYZE）：数字要能读——这条查询到底走没走 HNSW 索引。
      "$PSQL" "$DSN" -q -c "EXPLAIN (ANALYZE, BUFFERS) SELECT count(*) FROM (SELECT v.memory_item_id FROM $BENCH_TABLE v JOIN recall_items m ON m.id = v.memory_item_id WHERE $vis AND (1 - (v.embedding <=> '$q'::vector)) >= 0.1 ORDER BY v.embedding <=> '$q'::vector LIMIT 50) t;" 2>&1 \
        | grep -E "Seq Scan|Index Scan|Index Only Scan|Bitmap|Sort Method|Execution Time" | grep -v "Sort Key" | sed 's/^/      计划：/' >&2
    fi
  done
  local pct hits_stat
  pct=$(tr ' ' '\n' < "$MSL_SCRATCH/times.txt" | grep -E "^[0-9.]+$" | python3 -c '
import sys
vals = sorted(float(x) for x in sys.stdin if x.strip())
if not vals:
    print("n/a n/a"); raise SystemExit
def pct(p):
    k = (len(vals) - 1) * p
    lo, hi = int(k), min(int(k) + 1, len(vals) - 1)
    return vals[lo] + (vals[hi] - vals[lo]) * (k - lo)
print("%.2f %.2f" % (pct(0.5), pct(0.95)))
')
  # 命中行数：报 20 次查询的分布（min/中位/max），不是最后一次。
  hits_stat=$(printf '%s' "$hits_list" | python3 -c '
import sys
vals = sorted(int(x) for x in sys.stdin.read().split())
if not vals:
    print("?"); raise SystemExit
mid = vals[len(vals)//2] if len(vals) % 2 else (vals[len(vals)//2 - 1] + vals[len(vals)//2]) // 2
print("%d/%d/%d" % (vals[0], mid, vals[-1]))
')
  echo "  $label｜空间行数=$rows｜实测可见行数=$vis_rows｜可见比例=$ratio｜命中行数(min/中位/max，$QUERIES 次)=$hits_stat｜P50=$(echo "$pct" | cut -d' ' -f1) ms｜P95=$(echo "$pct" | cut -d' ' -f2) ms"
}

for N in $(echo "$SIZES" | tr ',' ' '); do
  echo "  ── 规模 $N 行 ──"
  if [ "${TAKO_BENCH_SKIP_LOAD:-0}" = "1" ]; then
    # 只测量、不重灌：表里已经有数据时用（灌一百万行要 20 多分钟，别重灌一遍）。
    ROWS=$(ml_sql "SELECT count(*) FROM $BENCH_TABLE")
    echo "  跳过灌数据（TAKO_BENCH_SKIP_LOAD=1），直接量现有表：$ROWS 行"
    [ "${ROWS:-0}" -gt 0 ] 2>/dev/null || { echo "  表里没数据，测不了" >&2; exit 1; }
  else
    # 清掉上一档的数据（外键级联把空间表也清干净）。
    "$PSQL" "$DSN" -c "TRUNCATE memory_items CASCADE;" >/dev/null 2>&1
    if [ "$BENCH_INDEX" != "before" ]; then
      # 批量建索引这档：先把上一档的索引删掉（否则 COPY 要增量维护它——百万行要 55 分钟）。
      "$PSQL" "$DSN" -c "DROP INDEX IF EXISTS ${BENCH_TABLE}_hnsw;" >/dev/null 2>&1
    fi
    "$PSQL" "$DSN" -c "INSERT INTO memory_items (id, tenant_id, user_id, workspace, layer, scope, content, quote, state, source, created_at, updated_at)
      SELECT 'mem_bench_' || g, 'ten_' || (g % 10), 'usr_' || (g % 100), '', 'recall', 'user', 'bench', '', 'active', 'user', now(), now()
        FROM generate_series(1, $N) g;" >/dev/null || { echo "  灌 memory_items 失败" >&2; exit 2; }
    echo "  灌向量（COPY FROM PROGRAM，python 边生成边灌）……"
    T0=$SECONDS
    "$PSQL" "$DSN" -c "\copy $BENCH_TABLE (memory_item_id, embedding, created_at) FROM PROGRAM 'python3 $GEN $N $DIM $CLUSTERS 20261206' WITH (FORMAT csv)" >/dev/null 2>&1 \
      || { echo "  灌向量失败" >&2; exit 2; }
    ROWS=$(ml_sql "SELECT count(*) FROM $BENCH_TABLE")
    echo "  灌完：$ROWS 行，用时 $((SECONDS - T0))s"
    if [ "$BENCH_INDEX" != "before" ]; then
      echo "  建 HNSW 索引（批量建，不在灌的时候增量维护）……"
      T1=$SECONDS
      # maintenance_work_mem 给足：pgvector 的图装不下时会降级（NOTICE 说
      # 「Building will take significantly more time」）——降级图既慢又不准。
      "$PSQL" "$DSN" -q -c "SET maintenance_work_mem='1GB';" -c "CREATE INDEX IF NOT EXISTS ${BENCH_TABLE}_hnsw ON $BENCH_TABLE USING hnsw (embedding vector_cosine_ops);" >/dev/null \
        || { echo "缺环境，未跑：建 HNSW 索引失败" >&2; exit 2; }
      echo "  HNSW 索引建好，用时 $((SECONDS - T1))s"
    fi
  fi
  # **显式 ANALYZE**：不然规划器拿的是刚灌完的表（统计还没自动跑），
  # 会把可见行数估成个位数 → 选「扫可见行 + 排 top-N」而不是 HNSW 索引扫描。
  # 计划一变，数字就没法比（实测：估成 1 行时 100% 档 P50 从 19ms 变 105ms）。
  "$PSQL" "$DSN" -c "ANALYZE memory_items;" >/dev/null 2>&1
  "$PSQL" "$DSN" -c "ANALYZE $BENCH_TABLE;" >/dev/null 2>&1
  : > "$MSL_SCRATCH/times.txt"
  measure "100% 可见" "$VIS_ALL" "$ROWS" "100%" 1.0
  : > "$MSL_SCRATCH/times.txt"
  measure "10% 可见" "$VIS_TEN" "$ROWS" "10%" 0.1
  : > "$MSL_SCRATCH/times.txt"
  measure "1% 可见" "$VIS_USER" "$ROWS" "1%" 0.01
done

echo
echo "  （数字交回主 Agent，写进 doc/109 §9.3 之前 doc/109 不写规模上限）"
