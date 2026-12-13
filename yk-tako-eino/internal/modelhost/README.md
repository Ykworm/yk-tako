# internal/modelhost — 模型宿主域（doc/109 M4 / M6 配置面）

用户与组织的模型格 HTTP、模型配置真源装配、组织格独立表读写。

内核（`internal/runengine`）不 import 本包。接线在 `runengine/modelhost_ports.go`，由 `internal/app/modelhost.go` 装配：

- `WireModelHost`：`ModelRoutes`（7 条模型格路由）+ 返回实现 `tenant.ModelSlots` / `tenant.SlotPusher` 的 API，给 `WireTenant` 用。
- init：`BuildModelConfigAt`、组织格读写、`WriteSlotErrorAt`。

nil 表示还没装上。本包只用内核的导出符号，不持有 `*runengine.Store` / `*Server` / `*Worker`。

## 本步未搬进本包的（有意留内核）

| 留件 | 理由 |
|---|---|
| `tenantmodel.go`（`TenantModels`） | Store / Worker 字段类型；方法调未导出的 `wrapChatModel` |
| `modelcall.go` | `trace.go` 同包要用不导出的 `modelCallMeta`（批次 3a：trace 留内核） |
| `http_dialogue.go` | `Server.dialogueHTTP` 字段；对话缝不是模型宿主 |
| `tmpush.go` | 未导出全局与内核测试钩子缠在一起；下步再搬 |

## 入口点

| 入口点 | 谁调 | 共享规则 |
|---|---|---|
| `API.RegisterMeSlots(r, authn)` | 内核 `RouterFor`（`ModelRoutes`） | 用户自己的 4 条，登录即可 |
| `API.RegisterMemberSlots(g, admin)` | 同上，租户组上成员 7 条之后 | 管理员代配 3 条 |
| `NewResolver(BuildInput)` | 内核 `NewModelConfig`（`BuildModelConfigAt`） | Spaces 由内核造好递进 |
| `OrgModelSlot` / `ListOrgModelSlots` / `UpsertOrgModelSlotTx` | 内核 `*Store` 薄封装 | 按 `*gorm.DB`，签名不带 `*Store` |
| `API` 的 `ModelSlots` / `SlotPusher` | 组合根 → 租户域 | 代配一格与 tm 真源推送 |

业务码全部取内核 `auth.go` 常量块的导出别名。
