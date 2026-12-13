# internal/sandbox — 沙箱与工具根域

围栏后端（seatbelt / bwrap）、子进程 PATH、租户工具根上传写面、PII 打码。
内核（`internal/runengine`）不 import 本包：接本包只靠 `runengine/sandbox_ports.go` 里的注入点，
由 `internal/app` 在 `init` / `WireSandbox` 里装配（nil = 未装配）。本包只用内核的导出符号，不持有
`*runengine.Store` / `*Server` / `*Worker`。

## 入口点

| 入口 | 谁调 | 说明 |
|---|---|---|
| `StartBash` / `SandboxWrap` / `CommandInsideRoot` / `SandboxAvailable` / `SandboxStatus` | 内核 bash / mcp / product_api / 测试（注入点） | 围栏构造与可用性 |
| `SubprocessPath` / `ToolsRootFor` / `LookPathIn` / `TenantRootFor` / `ToolsDirFor` | 内核 bash / 技能依赖检查（注入点） | 子进程 PATH 与工具根 |
| `WithExtraWriteRoots` / `KillProcessGroup` / `ProcGroupAttr` / `GitSandboxEnv` | 内核 worker / bash_job（注入点） | ctx 附加写根与进程组 |
| `MaskPII` / `MaskPIIKeepUserMasked` / `WrapPIITool` | 内核 midfold / tools / dialogue（注入点） | PII 打码 |
| `API.RegisterTools` / `RegisterDevPii` | `RouterFor` 经 `ToolRoutes` | 工具根 3 条 + dev PII 探针 |

## 有意未搬

- `bash.go`（`newBashTool` / `runBash`）留内核：它调编排的 `runBashJob`，搬出会逼域持 `*Store`。

## 这包不提供什么

- 不持有数据库、不建表。
- 不造 bash 工具本身（装配在内核 worker）。
- 技能盒子的只读根经内核导出的 `SkillReadRoots` 读，不 import 技能文件。
