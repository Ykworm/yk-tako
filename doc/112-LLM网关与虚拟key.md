# 112 · LLM 网关与虚拟 key（109 第四包）

> 状态：**已落地（2026-12-09 验收并提交：`feat/109-tm-pack4` 宿主 `ef7c2b4`/`4dbff8f`/`71ec04e`，子仓零改动，push 冻结）**——Bifrost 选型过（两个硬指标绿灯）＋ 租户网关连接 ＋ 代配开 VK ＋ 用量对账 ＋ 拒绝可见性 ＋ R8 既有缺口补全。
> 真源关系：本文是「LLM 网关（虚拟 key 分发＋代配＋用量对账）」的方案与实现真源；总框架在 [doc/109](109-记忆独立产品与模型配置.md) §5.11（落地六条）/§7.6/§11（第四包完成线 0–4）/§14（不自研虚拟 key）；三格/级联/档位/推送链路在 [doc/111](111-模型供应商目录与页面配置.md)（本包全部复用，不重写）；业务码登记在 [doc/40](40-响应信封统一.md) §4.2h；契约字节人读版在 [doc/19-v6/19v6-04-验收-curl.md](19-v6/19v6-04-验收-curl.md) 用例 122（机器真源 `scripts/acceptance/expected.json`）。
> 探针实录：`tmp/109-tm4网关/阶段0-P1~P6`（Bifrost v2.9.0 真机）。

## 0. 一句话

接入带 key 管理功能的 LLM 网关（Bifrost）：组织管理员把真实 key 放进网关，在我们的控制台给成员代配三格——后端调网关开**虚拟 key**（可限额度、按 key 看用量）写进成员三格并照常推 tm，成员什么都不用填；额度不够时调用被拒、原因在「模型调用」页可见；控制台能把网关记的花费/用量和自己记的 token 对到账。

## 1. 背景：一场会真实发生的戏

组织买了一把 DeepSeek 真实 key 和一份方舟 Agent Plan。没有网关时（doc/111 现状）：管理员要么把真实 key 填进 `tenant_providers` 全组织共用——**谁用了多少、哪把 key 超了预算，没有地方看**；要么每个成员自己填 key——组织买的 key 发不下去。doc/109 §5.11 用户原话：「这个也是因为有类似LLM lite这样的带key 管理功能的LLM网关的作用，这个我们要接入」。网关解决的是 **key 的分发**：真实 key 只在网关侧一份，每个成员发一把虚拟 key，可限额度、可禁用、按 key 记用量——「组织可以私下分发或者帮它的用户配置好这些信息」在网关上的做法。

## 2. 已拍决定（施工包 §3.2，D1–D5 按推荐执行）

- **D1 真实 key 登记走 Bifrost 自带 UI/API**（我们不做 provider 登记页；部署步骤见 §9.1）。
- **D2 对账展示在宿主 web 设置页「LLM 网关」块**，tm 控制台不动（管理凭证在 tako 侧，doc/109 §5.11 落地 6）。
- **D3 embedding 格可代配但页面明示「换地址＝向量重算」**（`SpaceID=sha256(ref+baseURL)`，doc/109 §9.3 既有语义）。
- **D4 代配格＝「ref 目录正典＋baseUrl 网关地址＋apiKey＝VK」**——级联/档位/推送全部复用 doc/111 既有链路。**施工期实踩两处机制修正**（目标不变，见 §4.4/§4.5）：baseUrl 要指到网关的 `/v1`（管理面在根、chat 在 /v1）；自定义 token 解析时目录元数据按正典 ref 补（catalogRef）。
- **D5 业务码 121013–121016**（doc/40 §4.2h）。
- **选型**：先 Bifrost 后 Portkey（2026-12-06 用户定）——**Bifrost 过**（§3），不评 Portkey。

## 3. 探针结论（P1–P7，Bifrost v2.9.0 真机，2026-12-09）

| 探针 | 结论 | 关键事实 |
|---|---|---|
| P1 管理面认证 | `X-Bifrost-Setup-Token` 头 | 不设 token 全 403；Bearer 401 错误体自证正确头；SQLite 在 `~/.config/bifrost/`（P7） |
| P2 provider 登记 | 两步：建壳 + 加 key | body 带 keys 被静默忽略；key 字段名是 `value`；响应掩码 |
| P3 VK 生命周期 | **硬指标绿灯：VK 可当普通 `Authorization: Bearer`** | 授权三层 deny-by-default（provider/allowed_models/key_ids）；预算 `{max_limit 美元, reset_duration 30s..1Q}`；metadata 传播到日志行；禁用 403；列表/单条 value 掩码（明文只创建时一次） |
| P4 超限返回 | **HTTP 402** `budget_exceeded` | 调用前看 current_usage，首调放行后记账；治理拒绝词表 6 行（401/402/403×3/400） |
| P5 按 key 拉用量 | **硬指标绿灯：`/api/logs?virtual_key_id=`** | 列表行带 token_usage（含 reasoning_tokens 细分）+cost+metadata；stats 块恒 0 不能靠，客户端自己聚合 |
| P6 档位透传 | 透传正常 | low/max/minimal/xhigh 全 200 带推理；bogus 422 网关词表校验——我们目录值全在词表内 |

**→ `tenant_gateway.admin_token_sealed` 存 setup token；VK 命名 `tako-<tenant>-<user>`（查重复用键）；org/user 归因走 `metadata{org,user}`（传播到日志行），不建 team（metadata 是 doc/109 落地 4 的「等价物」）。**

## 4. 设计

### 4.1 租户网关连接（M1）

`tenant_gateway`（一行一租户；`base_url`/`admin_token_sealed`/`token_fp`/`enabled`/`version`；seal2 同 `tenant_providers`）。`GET/PUT /api/tenants/:id/gateway`（admin；token 三态）。**PUT 做连通校验**：地址过出站校验后真调 `/health`＋管理面只读调用，不通回 **121014 不落库**（配错地址/凭证不该存进去等下次炸）。

### 4.2 网关客户端（M2）

`gateway_client.go`：Ping / ListVirtualKeys / FindVirtualKeyByName / CreateVirtualKey / UpdateVirtualKeyBudget / SetVirtualKeyActive / ReplaceVirtualKeyProviders / RotateVirtualKey / UsageByKey（`/api/logs` 翻页累加 token+cost）。错误映射：连不上/超时/5xx/管理面 401·403 → **121014**；4xx 参数/状态 → **121015**；Provider not found → **121016**。密钥纪律：setup token 与 VK 明文永不进日志、永不进错误文案。

### 4.3 代配（M3）

`tenant_gateway_keys`（PK `(tenant_id,user_id)`；`vk_id`/`key_fp`/`budget_max`/`reset_duration`/`status`）——**VK 明文只进成员格子的 `api_key_sealed`**（P3 实测：网关列表/单条 value 掩码，明文只在创建响应出现一次，本表不存第二份）。

`POST /api/tenants/:id/members/:user_id/gateway-slot`（admin；体 `{slot, ref, reasoningLevel?, budget{maxLimit,resetDuration}}`）：

1. 预检（成员 121007／格名 121001／ref 121002／预算 121015／档位 121011）——**在开国网 VK 之前**，别让坏参数留下没用的 VK；
2. `ensureGatewayVK`：按 name（`tako-<tenant>-<user>`）查重——**新开**（provider_configs 三层一次给全：provider=ref 厂商、allowed_models `["*"]`、key_ids `["*"]`；budget；metadata{org,user}）；**复用**（授权并厂商、预算不同步就改、禁用就启用；**明文从成员既有格子 keyFP 恢复**，全丢则 rotate 换新——「网关侧 VK 与本地映射不一致时按 name 查重复用收敛」）；
3. **复用既有写径**（`saveUserSlot`，D4）：ref 正典＋baseUrl＝**网关根 + `/v1`**＋apiKey＝VK（§4.4）；
4. Upsert 映射 → 推 tm（`TmPushUserSlotFromTruth`）→ 审计日志（谁、对谁、什么动作）。

`GET /api/tenants/:id/gateway/keys`（本地映射＋网关侧状态/预算窗用量并排，永不回明文）；`PUT /api/tenants/:id/gateway/keys/:userId`（改额度→同步网关；禁用→网关禁＋状态落表，**禁用不删格**——格子留着，调用被网关拒，原因可见）。

### 4.4 机制修正一：baseUrl 指到 `/v1`（活体场 1 实踩）

管理面在网关根（`/api/…`），chat 在 `/v1/chat/completions`。格子写网关根会被 405。所以代配写格的 baseUrl＝`网关根 + /v1`（`tenant_gateway.base_url` 仍存根——Ping 用根）。

### 4.5 机制修正二：catalogRef 补目录元数据（活体场 1 实踩）

D4 的格子（ref 正典＋自定义 baseUrl）经 `BuildSlotEnv` 走**自定义 token**（`u<hash>`）解析——自定义 token 没有目录条目，`ResolvedModel.Reasoning` 是 nil，**档位经网关丢失**（施工包 D4 说「档位 patch 仍按 ref 查目录渲染」，其依据的 fixture 是手工构造的 ResolvedModel，生产路径不经过它——探针/活体推翻的是机制不是目标）。修法：`TenantModelSource.Build`/`GetFor` 加 `catalogRef`（格子的正典 ref）——解析结果是自定义 token 且 `Reasoning==nil` 时按 catalogRef 查目录补档位表（连带 vision/窗口）。**目标不变**（D4：档位经网关可用），机制按实踩修正；P6 证明网关不吞档位，缺口只在我们客户端的元数据解析。

### 4.6 用量对账（M4）

`GET /api/tenants/:id/gateway/usage?from&to`（admin）：左表＝网关 per-VK 用量（`UsageByKey` 翻页累加 token+cost），右表＝本地 `model_call_logs` 按 `key_fp` 聚合（`ModelCallUsageByKeyFP` 钩子 app 装配，SQL 直查不动子仓 summary），按 `key_fp` join，并排回 `{userId, keyFP, gateway:{tokens,cost,calls}, local:{tokens,calls}, delta}`；拉取失败回 121014 不伪造右表。差值＝网关−本地（缓存/重试/网关侧非 chat 调用都会让两边不等——页面文案如实说明）。

### 4.7 拒绝可见性（M5，主要是验证）

链路：网关拒（402 budget_exceeded／403 inactive）→ openai 客户端上抛（`StatusCode()`）→ `model_call_logs` 错误行（`error_code=http_402`，摘要带 `Budget exceeded`，密钥清洗）→ tm 控制台「模型调用」页可见。**不改 tm**。

### 4.8 R8 既有缺口补全

`deleteMemberModelSlot` 补 `TmPushUserSlotDeleted`（此前只 `deleteMyModelSlot` 推——代配清空不同步 tm 是 explore 实证缺口，代配闭环必需）。请求/响应字节不变。

## 5. 契约

### 5.1 端点（tako 信封；均 admin，除标注外）

| 端点 | 要点 |
|---|---|
| `GET/PUT /api/tenants/:id/gateway` | 连接配置；token 三态；PUT 连通校验不过 121014 不落库 |
| `POST /api/tenants/:id/members/:user_id/gateway-slot` | 代配一格（D4 形状写格）；回格子视图 |
| `GET /api/tenants/:id/gateway/keys` | VK 列表（keyFP/额度/状态/网关已用，永不回明文） |
| `PUT /api/tenants/:id/gateway/keys/:userId` | 改额度/禁用/启用 |
| `GET /api/tenants/:id/gateway/usage?from&to` | 对账并排 |

### 5.2 存储

新表 `tenant_gateway`、`tenant_gateway_keys`（宿主 runengine 拥有，AutoMigrate 登记，durable 同建）。不动：`model_slot_settings`/`org_model_slot_settings`（网关格就是普通格子行）、`model_call_logs`（对账按 key_fp 直查不加列）、子仓全部表、mem0 协议。

### 5.3 业务码（doc/40 §4.2h）

121013 网关未配置/未启用；121014 连接失败或凭证无效（502）；121015 代配冲突（预算参数/VK 状态）；121016 网关侧模型未登记。

## 6. 必须保持的既有行为（回归清单）

1. 没配网关的租户：全部既有行为零变化（代配走手工路径、供应商页照旧）。
2. deepseek 默认档全套：宿主/子仓 go test、assert_contract 775/0/7、tm_pack2/3、provider_page_live.sh 全绿。
3. 假模型不设 `TAKO_FLOW_FAKE_KEYS` 时与今天逐字节一致。
4. tm 推送与副本：网关格推送体与副本行形状不变（地址＋VK 就是普通 baseURL＋key）。
5. doc/111 全部契约用例（111–121）原样绿。

## 7. 权限、并发、恢复、安全、观测

- **权限**：网关配置/代配/keys/usage 全 admin-only；成员对自己被代配的格子只有既有视图（keyFP）。
- **并发**：`tenant_gateway`/`tenant_gateway_keys` 行级 upsert＋version；VK 开通按 name 查重；代配并发＝主键冲突即闸。
- **恢复**：表可清可重灌；VK 明文全丢 → 代配重进 rotate 收敛（§4.3）。
- **安全**：管理凭证与 VK 只 seal2 落库；接口只回指纹；VK 明文只出现在「写进格子」一步；日志只记指纹；网关地址过既有出站地址校验（`CheckOutbound`，与槽位自定义地址同一把尺）。
- **观测**：代配/改额度/禁用各落一条审计日志；`model_call_logs.key_fp` 天然就是对账键。

## 8. 边界与非目标

不自研虚拟 key 管理；不做在我们页面里登记真实 key 进网关（D1）；不做按格分别限额（一用户一把 VK 三格共用）；不接 Bifrost 的 MCP 网关/语义缓存/fallback/Code Mode；不动 mem0 协议与 `memory_items`；不翻案「tako 对外发 API key」；不改 tm 控制台「模型调用」页形状；anthropic 协议经网关未测（v1 代配只走 openai 兼容入口）；Bifrost 的部署形态/高可用/Postgres 迁移是运维事（P7 只记录结论）。

## 9. 验收

### 9.1 部署（D1：真实 key 登记步骤）

**一键（开发）**：`./scripts/dev.sh` 默认连 Bifrost 一起起（`TAKO_DEV_BIFROST=0` 关、`BIFROST_PORT` 换端口、`status`/`stop` 一体）——`npx -y @maximhq/bifrost -port <端口> -app-dir tmp/dev/bifrost-data`，setup token 生成后落 `tmp/dev/bifrost-setup-token`（0600，重启不变，`gateway_live.sh` 的 `TAKO_BIFROST_SETUP_TOKEN` 从这取）；缺 node/npx 打一行提示优雅跳过，不阻塞其余组件。**网关连接是租户级页面配置，引擎不需要为 Bifrost 加环境变量**（dev 模式 `-dev` 默认放行 127.0.0.1 出站——`flag.Bool("dev", true, …)`，所以页面里填 `http://127.0.0.1:8080` 不会被出站校验拦）。

**手动（任何环境）**：

1. 起 Bifrost：`BIFROST_SETUP_TOKEN=<随机串> npx -y @maximhq/bifrost`（无 docker；SQLite 落 `~/.config/bifrost/`；UI 与 API 同端口，v2.9.0 默认 8080，`-port`/`-app-dir` 可换）。
2. 浏览器开 UI → Providers → Add Provider（如 `deepseek`）→ Add Key（粘真实 key、勾模型）；或 API：`POST /api/providers` 建壳 + `POST /api/providers/{name}/keys` 加 key（字段 `value`）。
3. 我们控制台「模型供应商」页「LLM 网关」块：填网关地址＋setup token＋启用（保存时真调连通校验）。
4. 成员代配：MembersView → 代配模型 →「经网关代配」→ 选格/模型/档位/额度 → 提交。

### 9.2 机器验收

- 快闸 `tenant_gateway_test.go` 7 测试（客户端字节与错误映射、存储、EnsureVK 新开/复用/rotate、代配端点全链路含 tm 推送与 R8、对账 join、M5 错误行）＋ `catalog_ref_test.go`（catalogRef 补档位）＋ 契约用例 122（连接与代配前置校验）。
- 命令与退出码见交付报告。

### 9.3 活体（真 Bifrost＋真 DeepSeek key，`scripts/acceptance/gateway_live.sh`）

场 0 登记（幂等）→ 场 1 代配闭环（成员零操作真 run、调用日志 VK 指纹+档位 low、tm 副本行、extract 格生效）→ 场 2 预算拒绝（402 → 错误行 http_402）→ 场 3 对账（网关 tokens/cost vs 本地 tokens 并排）。结果见交付报告。

### 9.4 待补

GLM/OpenCode 经网关（无 key，维持「代码就位未实测」）；anthropic 协议经网关；Bifrost Postgres 迁移（运维）。
