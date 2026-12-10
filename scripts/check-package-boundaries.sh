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
bad=$(module_imports ./internal/runengine | grep -E '^internal/(dialogue|app|memory)$' || true)
if [ -n "$bad" ]; then
  echo "FAIL: runengine 生产代码 import 了 $bad"
  fail=1
fi

# doc/109 M3 之后这条规则要真的被执行：runengine 生产代码不得 import **记忆内核**
# （子仓 github.com/Ykworm/yk-tako-mem/memory）。内核要能被单独抽出去复用，不能反向依赖引擎。
#
# 只禁内核那一个包：同仓的 modelconfig（模型配置真源）与 calllog（模型调用日志）是**宿主侧**
# 的东西——它们住在 tm 仓里，但不是内核，runengine import 它们是允许的。
# 上面那条 module_imports 只看 yk-tako-eino/ 前缀的 import，够不着子仓，所以这里单独查。
mem_kernel=$(go list -f '{{ range .Imports }}{{ println . }}{{ end }}' ./internal/runengine 2>/dev/null \
  | grep '^github.com/Ykworm/yk-tako-mem/memory' || true)
if [ -n "$mem_kernel" ]; then
  echo "FAIL: runengine 生产代码 import 了记忆内核（内核不得反向依赖引擎）:"
  echo "$mem_kernel"
  fail=1
fi

# doc/109 M0：internal/memory（迁出途中）只许标准库／第三方／本树；不得 import runengine/app/dialogue/config。
# 目录尚不存在时跳过（空集）。M3 之后改成检查 github.com/Ykworm/yk-tako-mem/... 不得 import yk-tako-eino/...。
if [ -d internal/memory ]; then
  mem_bad=$(go list -f '{{ range .Imports }}{{ println . }}{{ end }}' ./internal/memory/... 2>/dev/null \
    | grep '^yk-tako-eino/' | grep -vE '^yk-tako-eino/internal/memory(/|$)' || true)
  if [ -n "$mem_bad" ]; then
    echo "FAIL: internal/memory 依赖越界（只允许本树／标准库／第三方）:"
    echo "$mem_bad"
    fail=1
  fi
fi

# 子仓库已就位时：yk-tako-mem 任何包不得 import yk-tako-eino。
if [ -d third_party/yk-tako-mem ] && [ -f third_party/yk-tako-mem/go.mod ]; then
  (
    cd third_party/yk-tako-mem
    cross=$(go list -f '{{ range .Imports }}{{ println . }}{{ end }}' ./... 2>/dev/null | grep '^yk-tako-eino/' || true)
    if [ -n "$cross" ]; then
      echo "FAIL: yk-tako-mem 不得 import yk-tako-eino:"
      echo "$cross"
      exit 1
    fi
  ) || fail=1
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

# app 允许 memory／modelconfig／calllog（doc/109：装配根注入内核）。迁出途中是 internal/memory；
# M3 之后走 github.com/Ykworm/yk-tako-mem/...，不再出现在 module_imports 的 yk-tako-eino/ 列表里。
# doc/113 拆包：app 是组合根，flow 族 schema 的 ensure 责任在 app（core 不得 import flow，
# 方向单向是单向规则要禁的那一侧），所以 app import flow 是设计要的，允许。
bad=$(module_imports ./internal/app | grep -vE '^internal/(runengine|dialogue|httpapi|config|observability|memory|flow)$' || true)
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

# ── 2b. runengine（含 _test.go）不得 import internal/flow ─────────────────
# doc/113 拆包：core 不得反向依赖 flow（flow 单向属于同一家，边界检查放在这条脚本里）。
flow_bad=$(rg -l '"yk-tako-eino/internal/flow"' internal/runengine --glob '*.go' 2>/dev/null || true)
if [ -n "$flow_bad" ]; then
  echo "FAIL: runengine（含 _test.go）import 了 internal/flow（core 不得反向依赖 flow）"
  echo "$flow_bad"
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