# internal/orchestration — 编排域（方案 L2）

多 Agent 编排：编排组 / Task / 后台作业 / 继任组 / 交付通知 / 旅程。
**不要**与 `internal/flow`（Dynamic Workflow / Flow v2）混淆——那是另一条生命周期。

## 第 13 步现状（2026-12-13）

| 面 | 状态 |
|---|---|
| 包内 `Orchestration` HTTP/装配（27 方法 + 24 路由） | ✅ 仍在 `runengine` |
| 包内 `OrchStore`（106 个原 `*Store` 方法） | ✅ 仍在 `runengine` |
| 包内 Worker 2 方法 → `Orchestration` | ✅ 仍在 `runengine` |
| 反向接缝 7 处 → `OrchReverse` 注入 | ✅ 内核经 `Store.reverse()` |
| **跨包迁出 26 生产文件** | ❌ **未做**（本包暂只 Wire + 边界占位） |

跨包未做的原因：编排仍依赖一批内核未导出共享符号（`taskBoxFrom`、`withPrincipal`、
`closeMCP`、`startBash`、业务码常量等）与未抬升的 `runliveFinish` / `lockTenantGate` /
`seedResume`；一次搬文件会逼内核开大量临时出口。包内接收者已挪完，跨包另立一步。

## 入口点

| 入口 | 谁调 | 说明 |
|---|---|---|
| `Wire(store, srv)` | `app.WireOrchestration` / main | 绑 `OrchReverse`（同包期 = `store.Orch()`） |

生产文件迁出后：路由改 `OrchestrationRouteRegistrar`；`orchestration_ports.go` 的 10 条
消费侧接口由本包装配；域只 import `runengine` 导出符号。

## 这包不提供什么

- Flow v2 / 动态工作流（见 `internal/flow`）
- 一场普通聊天 run 的生命周期（仍在 `runengine`）
