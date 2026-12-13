#!/usr/bin/env bash
# 批次 1（doc/104 §4.8）：包依赖边界检查。
#   1. go list：runengine 生产不 import dialogue/app；dialogue 只依赖 runengine/httpapi；
#      httpapi 不依赖任何业务包；app 依赖不出允许列表。
#   2. rg：package runengine 的内部测试（与 dialogue → runengine 会成测试导入环）不得 import dialogue。
#   3. go/types：扫 internal/dialogue 与 internal/media 生产代码与测试，禁止 runengine.Store/Server/Worker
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
bad=$(module_imports ./internal/runengine | grep -E '^internal/(dialogue|app|memory|media|tenant|modelhost|sandbox|skills|agents|project|filetools|memoryhost|mcp|nettools|orchestration)$' || true)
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

# runengine 结构重组第 1 步（媒体域）：internal/media 只许依赖 runengine 的导出符号，
# 不得 import 别的域（域 ↔ 域不互相 import，需要对方能力时经 app 注入）。
bad=$(module_imports ./internal/media | grep -vE '^internal/runengine$' || true)
if [ -n "$bad" ]; then
  echo "FAIL: media 依赖越界（只允许 runengine）:"
  echo "$bad"
  fail=1
fi

# runengine 结构重组第 2a 步（租户密钥面）：internal/tenant 只许依赖 runengine 的导出符号与
# internal/config（厂商目录与密钥指纹在 config 里），不得 import 别的域。
bad=$(module_imports ./internal/tenant | grep -vE '^internal/(runengine|config)$' || true)
if [ -n "$bad" ]; then
  echo "FAIL: tenant 依赖越界（只允许 runengine / config）:"
  echo "$bad"
  fail=1
fi

# runengine 结构重组第 3 步（模型宿主）：internal/modelhost 只许依赖 runengine 与 config
# （厂商目录与密钥指纹在 config 里），不得 import 别的域。
bad=$(module_imports ./internal/modelhost | grep -vE '^internal/(runengine|config)$' || true)
if [ -n "$bad" ]; then
  echo "FAIL: modelhost 依赖越界（只允许 runengine / config）:"
  echo "$bad"
  fail=1
fi

# runengine 结构重组第 4 步（沙箱与工具根）：internal/sandbox 只许依赖 runengine，
# 不得 import 别的域。
bad=$(module_imports ./internal/sandbox | grep -vE '^internal/runengine$' || true)
if [ -n "$bad" ]; then
  echo "FAIL: sandbox 依赖越界（只允许 runengine）:"
  echo "$bad"
  fail=1
fi

# runengine 结构重组第 5 步（技能）：internal/skills 只许依赖 runengine，
# 不得 import 别的域。
bad=$(module_imports ./internal/skills | grep -vE '^internal/runengine$' || true)
if [ -n "$bad" ]; then
  echo "FAIL: skills 依赖越界（只允许 runengine）:"
  echo "$bad"
  fail=1
fi

# runengine 结构重组第 6 步（子代理）：internal/agents 只许依赖 runengine，
# 不得 import 别的域。
bad=$(module_imports ./internal/agents | grep -vE '^internal/runengine$' || true)
if [ -n "$bad" ]; then
  echo "FAIL: agents 依赖越界（只允许 runengine）:"
  echo "$bad"
  fail=1
fi

# runengine 结构重组第 7 步（项目目录）：internal/project 只许依赖 runengine，
# 不得 import 别的域。
bad=$(module_imports ./internal/project | grep -vE '^internal/runengine$' || true)
if [ -n "$bad" ]; then
  echo "FAIL: project 依赖越界（只允许 runengine）:"
  echo "$bad"
  fail=1
fi

# runengine 结构重组第 8 步（文件围栏）：internal/filetools 只许依赖 runengine，
# 不得 import 别的域。
bad=$(module_imports ./internal/filetools | grep -vE '^internal/runengine$' || true)
if [ -n "$bad" ]; then
  echo "FAIL: filetools 依赖越界（只允许 runengine）:"
  echo "$bad"
  fail=1
fi

# runengine 结构重组第 9 步（记忆宿主）：internal/memoryhost 只许依赖 runengine，
# 不得依赖 dialogue/app/media/tenant 等同层域；内核不反向依赖它。
bad=$(module_imports ./internal/memoryhost | grep -vE '^internal/runengine$' || true)
if [ -n "$bad" ]; then
  echo "FAIL: memoryhost 依赖越界（只允许 runengine）:"
  echo "$bad"
  fail=1
fi

# runengine 结构重组第 10 步（MCP）：internal/mcp 只许依赖 runengine。
bad=$(module_imports ./internal/mcp | grep -vE '^internal/runengine$' || true)
if [ -n "$bad" ]; then
  echo "FAIL: mcp 依赖越界（只允许 runengine）:"
  echo "$bad"
  fail=1
fi

# runengine 结构重组第 11 步（联网工具）：internal/nettools 只许依赖 runengine。
if [ -d internal/nettools ]; then
  bad=$(module_imports ./internal/nettools | grep -vE '^internal/runengine$' || true)
  if [ -n "$bad" ]; then
    echo "FAIL: nettools 依赖越界（只允许 runengine）:"
    echo "$bad"
    fail=1
  fi
fi

# runengine 结构重组第 13 步（编排）：internal/orchestration 只许依赖 runengine
# （勿与 internal/flow 混淆）。生产文件迁出前本包几乎为空；迁出后同样只许 runengine。
if [ -d internal/orchestration ]; then
  bad=$(module_imports ./internal/orchestration | grep -vE '^internal/runengine$' || true)
  if [ -n "$bad" ]; then
    echo "FAIL: orchestration 依赖越界（只允许 runengine）:"
    echo "$bad"
    fail=1
  fi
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
bad=$(module_imports ./internal/app | grep -vE '^internal/(runengine|dialogue|httpapi|config|observability|memory|flow|media|tenant|modelhost|sandbox|skills|agents|project|filetools|memoryhost|mcp|nettools|orchestration)$' || true)
if [ -n "$bad" ]; then
  echo "FAIL: app 依赖越界:"
  echo "$bad"
  fail=1
fi

# ── 2. runengine 包内白盒测试不得 import dialogue / media / tenant ──────────
# （域 import 内核，包内测试再 import 域 = 导入环；接线只能放在 package runengine_test 里，
#   见 internal/runengine/media_link_test.go 与 memory_link_test.go）
if rg -l '^package runengine$' internal/runengine --glob '*_test.go' 2>/dev/null \
  | xargs rg -l '"yk-tako-eino/internal/(dialogue|media|tenant|modelhost|sandbox|skills|agents|project|filetools|memoryhost|mcp|nettools|orchestration)"' 2>/dev/null | grep -q .; then
  echo "FAIL: runengine 包内 _test.go（非 external test）import dialogue、media、tenant、modelhost、sandbox、skills、agents、project、filetools、memoryhost、mcp、nettools 或 orchestration"
  rg -l '^package runengine$' internal/runengine --glob '*_test.go' 2>/dev/null \
    | xargs rg -l '"yk-tako-eino/internal/(dialogue|media|tenant|modelhost|sandbox|skills|agents|project|filetools|memoryhost|mcp|nettools|orchestration)"' 2>/dev/null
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

# ── 4. go/types 扫 dialogue / media / tenant / modelhost / sandbox / skills 的 banned 具名类型（生产 + 测试） ───────
cd "$ROOT"
boundary_pkgs=(dialogue media tenant modelhost sandbox skills agents project filetools memoryhost mcp)
# nettools / orchestration：目录存在再扫。
if [ -d "$EINO/internal/nettools" ]; then
  boundary_pkgs+=(nettools)
fi
if [ -d "$EINO/internal/orchestration" ]; then
  boundary_pkgs+=(orchestration)
fi
if ! PATH="${HOME}/sdk/go1.27.0/bin:${PATH}" go run scripts/check-dialogue-boundary-types.go "${boundary_pkgs[@]}"; then
  fail=1
fi

if [ "$fail" -ne 0 ]; then
  exit 1
fi
echo "OK: package boundary checks passed (go list allow-list + go/types scan)"