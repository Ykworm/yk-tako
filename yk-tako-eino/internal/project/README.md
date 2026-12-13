# internal/project — 项目目录域

离线布局迁移、项目删除后的磁盘清理与调度补偿。
布局路径词汇（`EnsureProjectLayout` / `projectRuntimeDirName` 等）留在内核 `project_layout.go`：
编排、文件围栏、记忆宿主入边重，搬走会逼内核 import 域或开大量薄封装。
`durable_*` 有意留内核（Store 的 SQLite 模式，不是项目布局）。

内核（`internal/runengine`）不 import 本包：接本包只靠 `runengine/project_ports.go` 里的注入点，
由 `internal/app` 在 `init` / `WireProject` 里装配。本包只用内核的导出符号，不持有
`*runengine.Store` / `*Server` / `*Worker`。

## 入口点

| 入口 | 谁调 | 说明 |
|---|---|---|
| `RunProjectLayoutMigration` | `main -migrate-project-layout` 经注入点 | 离线迁移 |
| `CleanupStorage` | `Store.CleanupProjectStorage` 薄封装 | 删项目磁盘 |
| `CompensateCleanups` | `TaskScheduler` 慢路径经注入点 | pending 补偿 |

## 有意留内核

- `project_layout.go` / `project_layout_export.go`：路径词汇与入边。
- `ProjectCleanup` 行模型：`pgstore` 建表清单。
- `durable_store.go` / `durable_live.go`：Store SQLite 模式。

## 前置断环（批次 3c）

- `hashFile` / `runGit` 抽到内核底座（`hashfile.go` / `gitexec.go`），域经 `HashFile` / `RunGit` 用。
- `TaskScheduler.compensateProjectCleanups` 改成调注入点（真跨域边）。
- `AgentTask` 边原在 `durable_store` 建表清单——durable 有意未搬，边不进本域。
