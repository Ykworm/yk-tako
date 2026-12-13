# internal/agents — 子代理域

文件式规格装载（委派工具 + resume）、实例档案 JSONL、入口快照过滤。
规格类型 / 池解析 / 模型表留在内核 `agent_spec.go`（product_store / agent_task_* / worker 共用）。
内核不 import 本包：接本包只靠 `runengine/agents_ports.go` 里的注入点，由 `internal/app` 在
`init` / `WireAgents` 里装配。本包只用内核的导出符号，不持有 `*runengine.Store` /
`*Server` / `*Worker`。

## 入口点

| 入口 | 谁调 | 说明 |
|---|---|---|
| `NewHandler` | `NewWorker` 经 `NewAgentSpecHandlerAt` | BeforeAgent 扫盘装委派 + resume |
| `ListWires` / `ExportListWires` | `GET /api/sessions/:id/subagents` | 档案列表 |
| `ExportWireExpired` | archive sweeper | 过期判据 |

## 有意留内核

- `AgentSpec` / `LoadAgentSpecs` / `ResolveToolPool` / `PoolIndex` / `IsInheritRef` / 模型表：编排与 product 共用词汇。
- 业务码与出厂规格路径不变。

## 前置断环（批次 3c）

- `TaskSubmitToolName` 留内核导出。
- Task / 协调身份盒经 `HasAgentTaskRunBox` / `HasCoordinationBox`（内核问有无）。
- 编排工具按名单在本包 `dropOrchestrationToolsByName` 过滤，不调编排侧函数。
