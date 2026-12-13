# internal/memoryhost — 记忆宿主域

给 third_party 记忆内核（`yk-tako-mem/memory`）的**宿主侧**能力：身份快照、runlog 证据窗口、
markdown 文件面锁与原子写、评测三 POST（remember / batch / clear）。

内核（`internal/runengine`）不 import 本包：接本包只靠 `runengine/memoryhost_ports.go` 注入点，
由 `internal/app` 在 `init` / `WireMemoryHost` 装配。本包只用内核导出符号，不持有
`*runengine.Store` / `*Server` / `*Worker`。

## 入口点

| 入口 | 谁调 | 说明 |
|---|---|---|
| `ReadMemoryViewer` / `MemoryRunFrom` / `MemoryEvidenceAt` / runlog 窗 | app/memory.go 经注入点 | 内核 Deps |
| `MemoryUserDir` / `MemoryProjectDir` / `MemoryLock` / `MemoryWriteAtomic` | app/memory.go 经注入点 | markdown 文件面 |
| `RegisterMemory` | server RouterFor 原位 | remember / batch / clear |

## 有意留内核

- `memory_ports.go`：与 third_party 记忆内核的契约（ApplyMemorySchema 等）。
- `ResolveTenantMemoryModel` / `planMemoryModel`：tenantmodel / modelcall 入边（第 3 步有意留内核）。
- `hostSpaceEnsurer`：模型宿主 → 记忆宿主小边，留内核适配。
- `recall.go` / `recall_composer.go`：挂 Store 字段 + startStep（trace 留内核）。
- `dialoguetool.go` / `recall_scope.go`：对话缝，不是记忆宿主。
- `memory_vector_host.go` / `memory_migrate.go`：深耦 `*Store.tenantModels` / `s.db`；本步未搬。
- 诊断口 `memory_diagnostics_api.go`：契约类型 + `diagnosticWorkspace`。
- GET `/api/memory/{items,jobs,recall,dialogue}`：观测口仍在 server.go。

## 前置断环（批次 3c）

- 模型宿主 → 记忆宿主 1（`hostSpaceEnsurer`）：留内核适配。
- 记忆宿主 → 项目目录 4：经第 7 步 `ProjectMemoryDir` / `ProjectRuntimeDirName` 导出用。
