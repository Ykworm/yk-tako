#!/usr/bin/env bash
# 批次 1（doc/104 §4.8）：包依赖边界检查。
#   1. go list：runengine 生产不 import dialogue/app；dialogue 只依赖 runengine/httpapi；
#      httpapi 不依赖任何业务包；app 依赖不出允许列表。
#   2. rg：package runengine 的内部测试（与 dialogue → runengine 会成测试导入环）不得 import dialogue。
#   3. go/types：扫 internal/dialogue 生产代码与测试，禁止 runengine.Store/Server/Worker
#      出现在任何类型位置（含别名与嵌入，见 scripts/check-dialogue-boundary-types.go）。
set -euo pipefail
ROOT="$(cd "$(dirname "$0")/.." && pwd)"
EINO="$ROOT/yk-tako-eino"
cd "$EINO"
export PATH="${HOME}/sdk/go1.27.0/bin:${PATH:-}"

fail=0

# 本模块内 import 清单（去掉模块前缀，一行一个）。
module_imports() {
  go list -f '{{ range .Imports }}{{ println . }}{{ end }}' "$1" | grep '^yk-tako-eino/' | sed 's|yk-tako-eino/||' || true
}

# ── 1. go list 允许列表 ─────────────────────────────────────────────────────
bad=$(module_imports ./internal/runengine | grep -E '^internal/(dialogue|app)$' || true)
if [ -n "$bad" ]; then
  echo "FAIL: runengine 生产代码 import 了 $bad"
  fail=1
fi

# §4.2 要求 retrieval/hybrid/consumer 的 OTel span 随函数迁入 dialogue（attribute 不变），
# 这些 span 直接用 observability——§4.8 的 dialogue 行未列出它，按 app 行
# 「config, observability（按实际需要）」的同款基础设施对待（已在验收记录登记）。
bad=$(module_imports ./internal/dialogue | grep -vE '^internal/(runengine|httpapi|observability)$' || true)
if [ -n "$bad" ]; then
  echo "FAIL: dialogue 依赖越界（只允许 runengine/httpapi/observability）:"
  echo "$bad"
  fail=1
fi

bad=$(module_imports ./internal/httpapi || true)
if [ -n "$bad" ]; then
  echo "FAIL: httpapi 不得依赖任何业务包:"
  echo "$bad"
  fail=1
fi

bad=$(module_imports ./internal/app | grep -vE '^internal/(runengine|dialogue|httpapi|config|observability)$' || true)
if [ -n "$bad" ]; then
  echo "FAIL: app 依赖越界:"
  echo "$bad"
  fail=1
fi

# ── 2. runengine 包内白盒测试不得 import dialogue ───────────────────────────
if rg -l '^package runengine$' internal/runengine --glob '*_test.go' 2>/dev/null \
  | xargs rg -l '"yk-tako-eino/internal/dialogue"' 2>/dev/null | grep -q .; then
  echo "FAIL: runengine 包内 _test.go（非 external test）import dialogue"
  rg -l '^package runengine$' internal/runengine --glob '*_test.go' 2>/dev/null \
    | xargs rg -l '"yk-tako-eino/internal/dialogue"' 2>/dev/null
  fail=1
fi

# ── 3. runengine 不再含 dialogue.go/dialogue_*.go 生产文件 ──────────────────
bad=$(ls internal/runengine/dialogue.go internal/runengine/dialogue_*.go 2>/dev/null || true)
if [ -n "$bad" ]; then
  echo "FAIL: internal/runengine 仍含 dialogue.go/dialogue_*.go 生产文件"
  echo "$bad"
  fail=1
fi

# ── 4. go/types 扫 dialogue 的 banned 具名类型（生产 + 测试） ───────────────
cd "$ROOT"
if ! PATH="${HOME}/sdk/go1.27.0/bin:${PATH}" go run scripts/check-dialogue-boundary-types.go; then
  fail=1
fi

if [ "$fail" -ne 0 ]; then
  exit 1
fi
echo "OK: package boundary checks passed (go list allow-list + go/types scan)"