# internal/filetools — 文件围栏域

路径牢笼、原子写、跨副本/本机文件锁、读写指纹基准、读窗、F 系列文件工具。
内核（`internal/runengine`）不 import 本包：接本包只靠 `runengine/filetools_ports.go` 里的注入点，
由 `internal/app` 在 `init` / `WireFiletools` 里装配（nil = 未装配）。本包只用内核的导出符号，
不持有 `*runengine.Store` / `*Server` / `*Worker`。

## 入口点

| 入口 | 谁调 | 说明 |
|---|---|---|
| `ResolveInWorkspace` / `AtomicWriteFile` / `SyncDir` | 编排 / 项目布局 / 记忆 / product_api（注入点） | 路径牢笼与原子写 |
| `NewPGFileLocker` / `NewFlockFileLocker` / `NewChainFileLocker` / `WithFileLocker` | worker / 编排 / 记忆迁移 | 写锁 |
| `FingerprintOf` / `NewFileBaseline` / `WithFileBaseline` | worker / product_api | 读写基准 |
| `NewWriteFileTool` … `NewSearchFilesTool` / `NewReadMediaFileTool` | worker 工具池 | F 系列工具 |
| `ResolveReadMediaPath` | 内核薄封装（可见性回调不带 `*Store`） | 媒体读路径 |

## 有意留内核

- `fileops.go`：compact / midfold / skillops 入边重（同 skillops 留内核）。
- `mediaDirName` / `mediaMaxBytes` / `lockTimeout` / `Fingerprint` / `FileLocker` 接口：
  export_aliases 与 product_api / server 入边；类型由内核声明，域实现经注入回灌。
- `hashFile` / `runGit`：第 7 步已抽到 `hashfile.go` / `gitexec.go`，本步不搬。

## 前置断环（批次 3c）

- 项目目录 6 个布局符号：第 7 步布局词汇留内核，本域经 `ProjectRuntimeDirName` /
  `EnsureProjectLayout` / `ProjectLayoutNeedsMigration` / `ResolveRuntimeReadPath` 等导出用。
- 媒体 4 个符号：`ErrStorageQuota` / `MediaDirName` / `MediaMaxBytes` 留内核别名；
  `ParseSessionMediaPath` / `MediaReceiptPlaceholder` 经媒体注入点用。
