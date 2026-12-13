# internal/tenant — 租户域（doc/111 M2/M5、doc/112，身份面同包）

密钥面：租户网关连接与代配 VK、租户供应商配置、租户级网络工具配置。
身份面：注册与成员、网页会话、平台管理员、把进程环境里的 `*_API_KEY` 写进个人租户。
控制面：租户/邀请/代理/工作区/dev HTTP（原 `product_api.go`，第 12 步并入）。

内核（`internal/runengine`）不 import 本包。接线在 `runengine/tenant_ports.go`，由 `internal/app/tenant.go` 装配：

- `WireTenantIdentity`：`AuthIdentity`、运行时配置、`TenantProviders`、`ResolveWebToolKeyAt`。不依赖 HTTP 服务器，要在 `NewAuth`、环境密钥同步、durable 播种之前。
- `WireTenant`：`TenantRoutes`（密钥面 12 条 + 身份面 13 条 + 控制面 `RegisterProduct*`）。

nil 表示还没装上。本包只用内核的导出符号与 `ProductHost` 接口，不持有 `*runengine.Store` / `*Server` / `*Worker`。

## 入口点 × 共享规则 × 额外边界

| 入口点 | 谁调 | 共享规则 | 额外边界 |
|---|---|---|---|
| `API.RegisterCatalog(r, authn)` | 内核 `RouterFor`（注入点 `TenantRoutes`） | `GET /api/providers/catalog` 登录即可；目录去密钥、不回 patches；`enabled` 只含 id | 目录来自 `internal/config`，本包不另存一份 |
| `API.RegisterProviders(g, admin)` | 同上 | 3 条全 admin；密钥三态（缺席 / 「••••」= 保留，空串 = 清掉，有值 = 新封）；读接口只回 keyFP | 写完调 `slots.OrgChanged` 丢这个租户的缓存并发广播 |
| `API.RegisterWebTools(g, admin)` | 同上 | 2 条全 admin；vendor 词表第一版只有 deepseek；密钥三态同上 | 密钥解析另经注入点 `ResolveWebToolKeyAt` 给内核的 web_search / web_fetch / worker / flow 用 |
| `API.RegisterGateway(g, admin)` | 同上 | 6 条全 admin；PUT 连接先做连通校验，不通回 121014 **不落库**；VK 明文只在创建响应出现一次 | 代配一格要模型宿主三件（`ModelSlots`）与 tm 推送（`SlotPusher`），都经组合根注入 |
| `API.RegisterMembers(g, viewer, owner, admin)` | 同上，租户组上一次注册 7 条 | `GET /members` 与 `POST /leave` 是 viewer；成员写入与 `POST /transfer-owner` 是 owner；`GET /audit-log` 是 admin | 三个门槛由内核 `RequireTenantRole` 递进来，本包不自己判角色 |
| `API.RegisterSystemAdmin(g)` | 同上，系统管理员组 | `GET /tenants`、`GET/POST /users`、`POST /promote`、`POST /revoke`、`GET /audit-log` | 组上已经挂了登录与系统管理员校验，本包不再加一层 |
| `Store` 上的 `AuthStore` 18 个方法 | 内核 `(*Auth).store` 与 `(*Store)` 薄封装（注入点 `AuthIdentity`） | 注册、查用户 / 租户、成员列表、刷新令牌、网页会话、建团队租户 | 登录判定、业务码、表模型留在内核；本包只做读写 |
| `Store.SyncEnvRuntimeForEmail` / `SyncEnvAPIKeysForEmail` / `SyncEnvRuntimeFromDevEnv` | 内核 `(*Store)` 同名薄封装，启动时在身份装配之后调用 | 非空 `*_API_KEY` 与主模型 ref 有差异才写；不删租户里多出来的密钥 | 读写走注入的 `RuntimeConfigAccess`；没装上要写时回「运行时配置未装配」 |
| `Store.GetTenantProvider` | 内核 `modelconfig_host`（注入点 `TenantProviders`） | 本包原样给行；「只回启用的」由内核判 | nil = 这一层没有，级联落下一层 |
| `Store.ResolveWebToolKey(ctx, tenantID)` | 内核 `(*Store).ResolveWebToolKey`（注入点） | 租户配置 > env `DEEPSEEK_WEB_API_KEY`；两层都没有回空 key（不是错误） | 结果形状是内核的 `WebToolKey`；调用方落旧行为层 |
| `ModelCallUsageByKeyFP` | 组合根 `app.ComposeCallLog` 指过来 | 对账右表：本地 `model_call_logs` 按 key_fp 聚合 | nil = 不拉右表；网关侧失败回 121014，不伪造右表 |
| `API.RegisterProduct*`（9 口） | 内核 `RouterFor` 原位各调一次 | 控制面路由保序；写面角色门槛由内核递进 | 真能力经 `ProductHost`；dev memory 可读内核薄封装 |

业务码全部取内核 `auth.go` 常量块的导出别名（登记处是 doc/40 第 4 节），本包不写数字字面量。

## 契约表达不了的不变量

1. **密钥永不回显**。读接口只回指纹（`config.KeyFingerprint`，12 位十六进制）；setup token 与 VK 明文
   不进日志、不进错误文案（网关错误只带状态码与网关 type）。
2. **VK 明文只有一处真源**。明文只进成员格子的 `api_key_sealed`（走模型宿主既有写径），
   `tenant_gateway_keys` 只存 `vk_id` 与 `key_fp`。
3. **代配幂等与恢复**。按 `tako-<租户>-<用户>` 查重：同名复用（授权并集、预算不同才改、禁用就启用）；
   明文从既有格子里按 keyFP 找回，一格都没有就 rotate 换新。
4. **禁用不删格**。`PUT /gateway/keys/:userId` 的 disable 只禁网关侧 VK 并把映射行置 `disabled`，
   成员格子原样留着。
5. **版本号口径**。网关连接 / 供应商 / 网络工具三张表都是「新行 version=1，覆盖 version+1，
   `created_at` 只在第一次写」。
6. **连通校验的时机**。只在「启用且地址与凭证都齐」时做；先存地址后补 token 的保存与显式停用的保存
   不挡（它们不声称可用）。
7. **身份路由的注册位置**。成员 7 条原来夹着模型格路由，现在由 `RegisterMembers` 在租户组的第一个原位一次注册完，
   模型格路由改在这 7 条之后。路径与每条自己的角色门槛不变；Gin 按路径匹配，不按注册先后。
8. **环境密钥同步的顺序**。`SyncEnv*` 写的是 `WireTenantIdentity` 装上运行时配置的那一份 `Store`。
   HTTP 路由用的是另一份同库 `Store`，不带运行时配置口，也不走这条同步。

## 这包不提供什么

- 不做登录与权限判定：登录态取内核的 `PrincipalFrom`，viewer / owner / admin 中间件由内核 `RouterFor` 递进来。
- 不写模型格：`SaveUserSlot` / `MemberSlotTarget` / `WriteSlotError` 是模型宿主的三件，经 `ModelSlots`
  接口要；模型宿主搬走后由它实现。
- 不建表、不起后台循环：用户、租户、成员、刷新令牌、网页会话、审计、用量，以及密钥面四张表的行模型与建表清单都在内核。
- 不签发 access token、不写 cookie：那是内核 `Auth`。
- 不解析网络工具密钥的旧行为层：那在 web_search / web_fetch 工具里（内核）。
