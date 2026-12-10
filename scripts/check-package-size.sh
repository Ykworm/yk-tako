#!/usr/bin/env bash
# M5-3 size 机械闸（doc/113 拆包施工包 §2.3）。
#
#   规则 ②：yk-tako-eino/ 子树内的非测试 .go 文件，单文件不得超过 1200 行。
#            拆包后仍超标的大文件列在下面 SIZE_EXEMPT_LIST 里（随迁过来的既有
#            大文件 + 核心大面），后续拆分时逐条消。
#   规则 ③：同口径下全仓非测试行数相对基线 tag 的净增不得超过 400 行。
#            超出拆包胶水预算的「M5 修复 / 测试归位」行数在
#            scripts/package-size-exemptions.tsv 里逐文件具名豁免。
#
# 行数口径（规则 ②③ 相同）：yk-tako-eino/ 子树内、文件名不以 _test.go 结尾、
# 路径不含 third_party/ 的 .go 文件，逐文件行数（wc -l）求和。
# 基线：tag pre-runengine-split，从 git 实时解（口径变了不会假红）。
#
# 用法：scripts/check-package-size.sh
# 退出码：0 = 通过；1 = 有超标 / 超预算。
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
EINO="$ROOT/yk-tako-eino"
BASELINE_TAG="pre-runengine-split"
MAX_FILE_LINES=1200
NET_BUDGET=400
EXEMPT_TSV="$ROOT/scripts/package-size-exemptions.tsv"

fail=0

# ── 规则 ② 的豁免清单（内联；后续拆分时改这里） ──────────────────────────
# 格式：路径 <TAB> 理由（路径相对 yk-tako-eino/）
SIZE_EXEMPT_LIST="
internal/flow/flow_v2_runtime.go	随迁过来的既有大文件，后续拆 flow 时消
internal/runengine/server.go	核心 HTTP 面，后续拆 core 时消
internal/runengine/product_api.go	核心产品 API 面，后续拆 core 时消
internal/flow/flow_v2_process.go	随迁过来的既有大文件，后续拆 flow 时消
internal/flow/flow_v2_store.go	随迁过来的既有大文件，后续拆 flow 时消
internal/runengine/worker.go	核心 worker 面，后续拆 core 时消
internal/runengine/pgstore.go	核心迁移面，后续拆 core 时消
internal/flow/flow_v2_driver.go	随迁过来的既有大文件，后续拆 flow 时消
internal/runengine/store.go	核心存储面，后续拆 core 时消
internal/flow/flow_v2_runtime_store.go	随迁过来的既有大文件，后续拆 flow 时消
"

size_exempt_reason() {
  # $1 = 相对 yk-tako-eino/ 的路径；命中打印理由，否则返回非零
  printf '%s\n' "$SIZE_EXEMPT_LIST" | awk -F'\t' -v p="$1" '
    $1 == p && NF >= 2 { print $2; found = 1 }
    END { exit(found ? 0 : 1) }'
}

# 当前非测试 .go 文件清单（相对 yk-tako-eino/），与规则 ③ 同一口径
current_go_files() {
  ( cd "$EINO" && find . -name '*.go' ! -name '*_test.go' -not -path './third_party/*' \
    | sed 's|^\./||' | sort )
}

# ── 规则 ②：单文件行数 ────────────────────────────────────────────────────
echo "== 规则 ②：非测试单文件 ≤${MAX_FILE_LINES} 行 =="
size_exempt_count=0
size_over_count=0
while IFS= read -r rel; do
  [ -n "$rel" ] || continue
  lines=$(wc -l < "$EINO/$rel" | tr -d ' ')
  if size_exempt_reason "$rel" >/dev/null 2>&1; then
    size_exempt_count=$((size_exempt_count + 1))
    continue
  fi
  if [ "$lines" -gt "$MAX_FILE_LINES" ]; then
    echo "  超标且未豁免：${rel}（${lines} 行 > ${MAX_FILE_LINES}）"
    size_over_count=$((size_over_count + 1))
    fail=1
  fi
done <<EOF
$(current_go_files)
EOF
echo "  豁免大文件：$size_exempt_count 个；超标且未豁免：$size_over_count 个"

# ── 规则 ③：全仓净增预算 ──────────────────────────────────────────────────
echo "== 规则 ③：全仓非测试行数净增 ≤${NET_BUDGET} 行（减去具名豁免） =="

# 当前：逐文件 wc -l 求和
cur_total=0
while IFS= read -r rel; do
  [ -n "$rel" ] || continue
  cur_total=$((cur_total + $(wc -l < "$EINO/$rel" | tr -d ' ')))
done <<EOF
$(current_go_files)
EOF

# 基线：git ls-tree 取文件列表，逐个 git show | wc -l 求和
# ls-tree 给的是仓库相对路径（带 yk-tako-eino/ 前缀），与 find 的相对路径差一级。
base_total=0
while IFS= read -r repo_path; do
  [ -n "$repo_path" ] || continue
  base_total=$((base_total + $(git -C "$ROOT" show "${BASELINE_TAG}:${repo_path}" | wc -l | tr -d ' ')))
done <<EOF
$(git -C "$ROOT" ls-tree -r --name-only "$BASELINE_TAG" -- yk-tako-eino \
  | grep '\.go$' \
  | grep -v '_test\.go$' \
  | grep -v '/third_party/' \
  | sort)
EOF

net=$((cur_total - base_total))
echo "  基线（${BASELINE_TAG}）：$base_total 行"
echo "  当前：$cur_total 行"
echo "  总净增：+$net"

# 豁免：每条算「该文件当前行数 − 基线同文件行数（基线无此文件则 0）＝实际净增 D」，
# 计入量 = max(0, min(声明值, D))。声明值是上限，超出部分仍进总账。
exempt_total=0
echo "  豁免明细（声明值 / 实际净增 / 计入量）："
while IFS=$'\t' read -r path declared reason; do
  case "$path" in
    ''|\#*) continue ;;
  esac
  [ -n "${reason:-}" ] || continue
  cur_lines=0
  if [ -f "$EINO/$path" ]; then
    cur_lines=$(wc -l < "$EINO/$path" | tr -d ' ')
  fi
  base_lines=0
  if git -C "$ROOT" cat-file -e "${BASELINE_TAG}:yk-tako-eino/${path}" 2>/dev/null; then
    base_lines=$(git -C "$ROOT" show "${BASELINE_TAG}:yk-tako-eino/${path}" | wc -l | tr -d ' ')
  fi
  d=$((cur_lines - base_lines))
  if [ "$d" -lt 0 ]; then d=0; fi
  counted=$declared
  if [ "$counted" -gt "$d" ]; then counted=$d; fi
  if [ "$counted" -lt 0 ]; then counted=0; fi
  exempt_total=$((exempt_total + counted))
  printf '    %s\t声明 %s / 实际净增 %s / 计入 %s\n' "$path" "$declared" "$d" "$counted"
  if [ "$d" -lt "$declared" ]; then
    echo "    WARN: ${path} 实际净增 ${d} < 声明 ${declared}（清单偏大或文件缩小了，不判红）"
  fi
done < "$EXEMPT_TSV"

after_exempt=$((net - exempt_total))
remaining=$((NET_BUDGET - after_exempt))
echo "  豁免合计：$exempt_total"
echo "  计入豁免后净增：+$after_exempt"
echo "  预算：${NET_BUDGET}，剩余：${remaining}"
if [ "$after_exempt" -gt "$NET_BUDGET" ]; then
  echo "  FAIL: 净增 ${after_exempt} 超出预算 ${NET_BUDGET}（超 $((after_exempt - NET_BUDGET)) 行）"
  fail=1
fi

if [ "$fail" -ne 0 ]; then
  exit 1
fi
echo "OK: package size checks passed (单文件行数 + 全仓净增预算)"
