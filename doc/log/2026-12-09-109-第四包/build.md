> 性质：**施工记录（已冻结，不再更新）**——当前状态以同目录 [README.md](README.md)、[doc/112](../../112-LLM网关与虚拟key.md) 与代码为准。
> 结果：**已落地，2026-12-09 验收并提交**（分支 `feat/109-tm-pack4`：宿主 `ef7c2b4`/`4dbff8f`/`71ec04e`；子仓零改动；push 冻结）。施工期关键事实：Bifrost v2.9.0 两个选型硬指标绿灯（VK 当普通 Bearer、per-VK 用量可拉）不评 Portkey；实踩修两处机制——代配格 baseUrl 指网关 /v1、自定义 token 解析按正典 ref 补目录元数据（catalogRef，修「档位经网关丢失」）；R8 补代配清空不推 tm 软删的既有缺口；R10 dev.sh 一键起 Bifrost（默认起、复用不杀、自起自收）。
> 未做项：GLM/OpenCode 经网关（无 key）；anthropic 协议经网关 v1 未覆盖；Bifrost Postgres/高可用（运维事）；durable/SQLite 形态 modelconfig 查询 `public.` 前缀的既存潜在 bug（登记在 doc/112，建议单独立项）。

---

# LLM 网关施工包（109 第四包）：虚拟 key 分发 ＋ 代配 ＋ 用量对账

> 性质：**施工包（用户 2026-12-09 点头开工：「基于 111 去改」，D1–D5 按推荐执行）**
> 日期：2026-12-09
> 方案真源：[doc/109](../../109-记忆独立产品与模型配置.md) §5.11（网关要接入、选型顺序、落地六条）、§7.6（日志六环节）、§11（第四包完成线 0–4）、§14（不自研虚拟 key）；[doc/111](../../111-模型供应商目录与页面配置.md)（租户供应商/级联/档位，本包不复读）
> 工作面：`yk-tako-eino/` 与子仓 `yk-tako-eino/third_party/yk-tako-mem/`（子仓预期零改动或仅测试——tm 侧透传是设计目标，见 §4.8）
> 分支与 worktree（**用户 2026-12-09 拍：基于 111 去改**）：**复用 worktree `/Users/yuweikang/dev/ykcode/learn/yk-tako-111`**，宿主与子仓都在里面建分支 `feat/109-tm-pack4`（基线＝`feat/111-provider-page` 顶端：宿主 `d3f8499`、子仓 `c76d1fc`，与 main `a2d31e3` 同树）；主 worktree 只留 main，施工期间绝不把本包改动带进去；push 冻结
> 选型顺序（2026-12-06 用户定，doc/109 §5.11）：**先试 Bifrost**；Bifrost 过不了（虚拟 key 不能当普通 Bearer 用、用量 API 对不上、或缺关键能力）再试 Portkey；LiteLLM 不进默认顺序

---

## 0. 一句话

接入带 key 管理功能的 LLM 网关（默认 Bifrost）：组织管理员把真实 key 放进网关，在**我们的控制台**给成员代配三格——后端调网关开**虚拟 key**（可限额度、按 key 看用量）写进成员三格并照常推 tm，成员什么都不用填；额度不够时调用被拒、原因在「模型调用」页可见；控制台能把网关记的花费/用量和自己记的 token 对到账。

## 1. 背景：一场会真实发生的戏

组织买了一把 DeepSeek 真实 key 和一份方舟 Agent Plan。没有网关时（doc/111 现状）：管理员要么把真实 key 填进 `tenant_providers` 全组织共用——**谁用了多少、哪把 key 超了预算，没有地方看**；要么每个成员自己填 key——组织买的 key 发不下去。doc/109 §5.11 用户原话：「这个也是因为有类似LLM lite这样的带key 管理功能的LLM网关的作用，这个我们要接入」。网关解决的是 **key 的分发**：真实 key 只在网关侧一份，每个成员发一把虚拟 key，可限额度、可禁用、按 key 记用量——「组织可以私下分发或者帮它的用户配置好这些信息」在网关上的做法。

## 2. 范围与非目标

### 2.1 范围

| # | 内容 | 落点 |
|---|---|---|
| R1 | 阶段 0 探针：Bifrost 管理面五件事实测（§5），选型确认 | `tmp/109-tm4网关/阶段0-*.md` |
| R2 | 租户网关连接配置：`tenant_gateway` 表（baseURL＋管理凭证 seal2）＋ admin 端点 | 宿主 `internal/runengine/` |
| R3 | 网关客户端：Bifrost 管理 API 封装（开/改/禁/查 VK、拉用量），httptest 快闸 | 宿主 `internal/runengine/gateway_*.go` |
| R4 | 代配：开/复用 VK → 写成员三格（网关地址＋VK）→ 推 tm；`tenant_gateway_keys` 映射表；VK 列表/改额度/禁用端点 | 宿主 `internal/runengine/` |
| R5 | 用量对账端点：网关 per-VK 用量 vs 本地 `model_call_logs` per `key_fp`，并排回 | 宿主 `internal/runengine/` |
| R6 | 前端：设置页「模型供应商」页加「LLM 网关」块（连接＋VK 列表＋对账）；MembersView 代配对话框加「经网关代配」模式 | `web/src/` |
| R7 | 验收底座：假模型多 key 扩展；`gateway_live.sh` 活体脚本入库 | `scripts/acceptance/` |
| R8 | 既有缺口补全：`deleteMemberModelSlot` 推 tm 软删（代配闭环必需——代配清空不同步 tm 是 explore 实证缺口） | `internal/runengine/model_slots_api.go` |
| R9 | 文档：新建 doc/112；doc/109 §5.11/§11/§12.6；doc/16 6b 行；doc/README；doc/40 业务码；19v6-04＋expected.json 同批 | `doc/` |
| R10 | dev.sh 一键起 Bifrost（用户 2026-12-09 拍「加」）：默认起、`TAKO_DEV_BIFROST=0` 关；status/stop 一体；缺 node/npx 优雅跳过 | `scripts/dev.sh`、根 README、doc/112 部署节 |

### 2.2 非目标（不许顺手做）

- **不自研虚拟 key 管理**（doc/109 §14 明令）；网关本体（Bifrost）的部署形态、高可用、Postgres 迁移是运维事，本包只记录结论不施工。
- 不做「在我们页面里登记真实 key 进网关」——v1 真实 key 由管理员在 Bifrost 自带 UI/API 登记（D2）。
- 不做按格分别限额（一用户一把 VK 三格共用，doc/109 §5.11 落地 4；以后要拆再拆）。
- 不接 Bifrost 的 MCP 网关、语义缓存、fallback 路由、Code Mode；不动 mem0 协议与 `memory_items`。
- 不翻案「tako 对外发 API key」（2026-10-22 已拍不做，doc/16 §2）——本包的虚拟 key 是**网关发给终端用户的模型调用凭证**，不是 tako 平台自己的 API key。
- 不改 tm 控制台「模型调用」页形状（拒绝原因经既有 `model_call_logs` 链路可见，§6 M5）。

## 3. 已拍与待点头

### 3.1 已拍（真源整句）

- 「网关解决的是 key 的分发。组织管理员把厂商的真实 key 放进网关，给每个成员发一把虚拟 key（可以限额度、看用量）。」（doc/109 §5.11）
- 三格结构不变：「指向网关的格，key 是虚拟 key；指向厂商的格，key 是真实 key。两种可以混着填。」（§5.11 落地 1）
- 「一个组织对应网关的一个 team（或等价物）；一个用户一把虚拟 key，三格共用。」（§5.11 落地 4）
- 「网关是独立进程：tako 和 tm 都不自己管 key，只保存『网关地址 + 虚拟 key』。」（§5.11 落地 6）
- 用量对账：「我们从网关拉每个 key 的用量，显示在控制台『模型调用』页，和第 7.6 节自己记的 token 数互相核对。」（§5.11 落地 5）
- 选型顺序：先 Bifrost 后 Portkey（2026-12-06 用户定）；「本机没有 docker」（AGENTS.md）→ Bifrost 走 `npx`/二进制 + 自带 SQLite。

### 3.2 待点头

| # | 决定 | 推荐 | 不这么做会怎样 |
|---|---|---|---|
| D1 | 真实 key 登记入口：v1 走 **Bifrost 自带 UI/API**（部署文档写清步骤），我们控制台只做「网关连接＋代配开 VK＋对账」 | Bifrost UI 已有 provider 管理，自建一套等于重写它的控制台；代配闭环不依赖它 | 在我们页面里做 provider 登记＝把 Bifrost 的 provider 管理 API 全包一层，范围翻倍 |
| D2 | 对账展示面：宿主 web 设置页「LLM 网关」块（tako 后端拉网关用量，与 `model_call_logs` 按 `key_fp` 并排）；**tm 控制台不动** | 管理凭证在 tako 侧（§5.11 落地 6），tako 拉数最自然；`model_call_logs.key_fp` 每行已记「哪把 key 调的」（`calllog/calllog.go:66`），对账不用改表 | 放 tm 控制台则 tm 也要持有网关凭证/等 tako 推送，违背落地 6 |
| D3 | 代配格范围：三格都可代配；**embedding 格走网关会换索引空间号**（`SpaceID=sha256(ref+baseURL)`，`modelconfig/space.go:34`）→ 触发后台补算，页面明示「换地址＝重算向量」 | 符合 doc/109 §9.3「换 embedding＝重算」既有语义；禁掉反而挡了「组织统一走网关」的正当用法 | 禁 embedding 代配：组织想连向量也走网关统一结算时做不到 |
| D4 | 代配写格走「**网关自定义地址**」形态：格子里 `ref` 保持目录正典（如 `deepseek/deepseek-flash`）、`baseUrl`＝网关地址、`apiKey`＝VK——档位 patch 仍按 ref 查目录渲染（`model_reasoning_test.go` 的 fixture 正是「自定义 baseURL＋目录档位」形状） | 级联/档位/推送全部复用 doc/111 既有链路，零新机制 | 发明「网关厂商」假目录条目：污染厂商识别（resolve.go 的 siblings 规则），档位表还得复制一份 |
| D5 | 业务码扩 1210xx 段：121013 网关未配置/未启用、121014 网关连接失败或凭证无效、121015 代配冲突（VK 状态不允许/预算参数非法）、121016 网关侧模型未登记 | 沿用 doc/40 §4.2h 既有扩位惯例 | — |

## 4. 现有接缝（main `a2d31e3` 实读，带行号）

1. **tm 控制台**：6 tab（记忆/实体/配置/请求日志/模型调用/部署设置），`console/src/App.vue:223-230`；「模型调用」页＝`GET /api/console/model-calls`（`tm/consoleapi.go:168`，裸行最近 N 条，成员看自己、admin 看全组织，`server.go:98` 注册）——**本包不动它**；拒绝原因经 `model_call_logs` 错误行在其中自然可见。
2. **calllog**：`model_call_logs` 全字段 `calllog/calllog.go:52-89`（含 `key_fp`、`reasoning_level`，**无金额列**——对账是「token vs token＋网关金额展示」，不是金额对金额）；汇总函数 `calllog/summary.go:54/71/88`（无按 ref 分组、无端点消费）；三写入点汇 `runengine.ModelCallSink`（`modelcall.go:33`）。
3. **手工代配（第一包）**：`PUT /api/tenants/:id/members/:user_id/model-slots/:slot`（admin，`server.go:275-277`；`model_slots_api.go:274` `putMemberModelSlot`，请求体 `{ref,baseUrl,protocol,apiKey*,providerId,reasoningLevel}` 密钥三态）；前端 `MembersView.vue:337/369/388`。**缺口**：`deleteMemberModelSlot`（`:309-333`）不推 tm 软删（`deleteMyModelSlot:227` 有推）——R8 补。
4. **写格与推送**：`modelconfig.Resolver.Save`（子仓 `resolver.go:523`，封密钥落表 version+1）→ `TmPushUserSlotFromTruth`（`tmpush.go:418`，重读真源解封推 tm）。代配开 VK 后写格**复用同一条**，不发明第二写径。
5. **格子→引擎客户端**：`BuildSlotEnv`（子仓 `resolver.go:848`）——baseURL 非空 → `TAKO_PROVIDER_u<12hex>_{API_KEY,BASE_URL,PROTOCOL}` 三对；`resolve.go:104` discoverProviders 认自定义 token、`:62` baseURLFor 第一优先读覆盖。即「ref 正典＋自定义 baseURL」是既有形状（D4 的依据）。
6. **租户级配置惯例**：带密钥、进解析链的租户配置一律**独立表**（`tenant_providers`/`tenant_web_tools`/`org_model_slot_settings`），runtime-config JSON 只剩杂项——`tenant_gateway` 照此惯例（`tenant_providers.go:22-33` 行形状与 Upsert version+1 直接可仿）。
7. **假模型**：`scripts/acceptance/flow_v2_fake_model.py:451-458` 只认一把 `TAKO_FLOW_FAKE_KEY`（hmac.compare_digest，chat/embeddings 都校验）；**不支持多 key 分行为**——R7 扩展（多 key 表：keyA 通、keyB 恒 429 带网关错误形状，供无 Bifrost 环境的回归）。
8. **tm 侧零改动依据**：`tm/kernel.go:52-78` `buildChatModel` 对 baseURL/key 原样透传（无目录无校验）；副本行 `tm_user_slots` 原样落（`tm/replica.go:67-99`）。三格填网关地址＋VK 时推送链、副本、客户端**全程不用改**。唯一连带：embedding 格 baseURL 换网关 → `SpaceID` 变 → 新索引空间＋补算（D3 已明示）。
9. **Bifrost 已知面**（2026-12-06 本机探针 `tmp/109-tako-mem/bifrost-probe/result.txt`）：v2.8.0 `npx` 无 docker 可起、SQLite、约 40s bootstrap、`/health` 200、UI `:8081`；**未核**：VK 当 Bearer 还是 `x-bf-vk`、管理 API 形状、按 key 用量。公网文档（2026-12-09 查）：VK 是治理实体（access＋budget＋rate limit），budget 必有 `reset_duration`（[governance.go CreateBudgetRequest](https://github.com/maximhq/bifrost/discussions/1832)），v1.6.10 起支持 per-model budget；管理 handler 在 `transports/bifrost-http/handlers/governance.go`；有 setup token 概念（probe 目录留有 `setup_token.txt`——**不许打印内容**）。

## 5. 阶段 0：探针（先做，产出证据；选型被推翻就停下报告）

| # | 探针 | 要回答什么 | 产出 |
|---|---|---|---|
| P1 | 起 Bifrost（`npx -y @maximhq/bifrost`，记录版本）：管理面认证形状（setup token？session？哪些端点要认证） | 我们后端调管理 API 带什么凭证 → `tenant_gateway.admin_token_sealed` 存的是什么 | `阶段0-P1-管理面认证.md` |
| P2 | 登记 DeepSeek 真实 key 进 Bifrost（UI 或 API，记录形状）；`POST /v1/chat/completions` 经网关用**真实 key 对应的 provider** 打通一次 | 「真实 key 在网关侧」的最小配置长什么样（D1 的部署文档素材） | `阶段0-P2-provider登记.md`（密钥打码） |
| P3 | VK 全生命周期：开（带 budget＋reset_duration＋metadata 记 org/user）、改额度、禁、删；**VK 当 `Authorization: Bearer` 打 `/v1/chat/completions`**（若只认 `x-bf-vk` 头 → 选型红灯，按顺序评 Portkey） | 代配要调的精确 API；VK 能不能当普通 Bearer（doc/109 标的选型硬指标） | `阶段0-P3-虚拟key生命周期.md` |
| P4 | 把 VK 额度调到不够一次调用 → 下一次调用的 HTTP 状态与错误体逐字形状 | 超限拒绝长什么样（快闸期望字节＋「模型调用」页错误行文案来源） | `阶段0-P4-超限返回.md` |
| P5 | 按 key 拉用量：logs/usage 类端点的形状（per-VK tokens/cost、时间窗、分页、按 metadata 过滤） | 对账端点（R5）的数据源；拉不到 per-VK 用量＝选型红灯 | `阶段0-P5-用量拉取.md` |
| P6 | `reasoning_effort` 经网关透传：VK＋`deepseek-flash`＋`reasoning_effort:"low"` → 200 且响应带推理（与 doc/111 直连实测对照） | 档位经网关是否被吞（被吞 → 代配格不支持档位的限制写进 doc/112，不静默） | `阶段0-P6-档位透传.md` |
| P7 | 存储形态记录：OSS SQLite 的适用边界、迁 Postgres 的官方路径（只记录不施工） | 部署文档素材（多副本形态是运维决策） | 附在 P1 |

## 6. 施工步骤（每步四问：做什么／不做的后果／输入从哪来／输出到哪去）

### M1 租户网关连接（R2，先打 curl）
- **做什么**：新表 `tenant_gateway`（PK `tenant_id`；`base_url`、`admin_token_sealed`、`token_fp`、`enabled`、`updated_by`、`version`、时间戳；seal2 同 `tenant_providers`）。端点（tako 信封）：`GET/PUT /api/tenants/:id/gateway`（admin；token 三态：缺席＝保留、空串＝清空、有值＝新封；PUT 时做连通校验——调网关 `/health`＋一次管理面只读调用，不通回 121014 不落库）。
- **不做的后果**：后端不知道网关在哪、拿什么凭证调管理 API。
- **输入**：P1 的认证形状。**输出**：表＋2 端点＋快闸。

### M2 网关客户端（R3）
- **做什么**：`internal/runengine/gateway_client.go`：Bifrost 管理 API 封装——`EnsureTeam(orgID)`（幂等）、`EnsureVirtualKey(teamID, userID, budget, resetDuration, metadata)`（按 name/metadata 查重复用，不重复开）、`UpdateVirtualKeyBudget`、`DisableVirtualKey`、`UsageByKey(from,to)`。全部经 P3/P5 实测形状；httptest 假网关快闸（请求字节、幂等、错误映射 121014/121015/121016）。
- **不做的后果**：代配与对账没有可调的手。**输入**：P1–P5。**输出**：客户端＋快闸。

### M3 代配（R4）
- **做什么**：`tenant_gateway_keys` 表（PK `(tenant_id,user_id)`；`vk_id`、`key_fp`、`budget_max`、`reset_duration`、`status(active|disabled)`、时间戳）——VK 明文**只进成员格子的 `api_key_sealed`**，本表不存第二份。端点（admin）：`POST /api/tenants/:id/members/:user_id/gateway-slot`（体 `{slot, ref, reasoningLevel?, budget{maxLimit,resetDuration}}` → EnsureVK → 复用 `putMemberModelSlot` 同一写径写格（`ref` 正典＋`baseUrl`＝网关地址＋`apiKey`＝VK，D4）→ 推 tm → 回格子视图）；`GET /api/tenants/:id/gateway/keys`（VK 列表带 keyFP/额度/状态）；`PUT /api/tenants/:id/gateway/keys/:userId`（改额度→同步网关；禁用→网关禁＋状态落表；**禁用不删格**——格子留着，调用被网关拒，原因可见）。
- **不做的后果**：完成线 1（代配闭环）不存在。**输入**：M1 配置＋M2 客户端＋既有代配写径（§4.3/§4.4）。**输出**：表＋3 端点＋快闸（写格字节、幂等、并发唯一约束）。
- **并发**：两管理员同时代配同一成员 → `(tenant_id,user_id)` 主键冲突即闸；网关侧按 name 查重复用（M2）。

### M4 用量对账（R5）
- **做什么**：`GET /api/tenants/:id/gateway/usage?from&to`（admin）：左表＝网关 per-VK 用量（M2 `UsageByKey`），右表＝本地 `model_call_logs` 按 `key_fp` 聚合（token 三列＋次数，SQL 直查，不动子仓 summary 函数）；按 `key_fp` join，并排回 `{userId, keyFP, gateway:{tokens,cost}, local:{prompt,completion,total,calls}, delta}`；拉取失败回 121014 不伪造右表。
- **不做的后果**：完成线 3（对账）不存在。**输出**：端点＋快闸（join 口径、缺侧行的呈现）。

### M5 拒绝可见性（完成线 2，主要是验证不是新建）
- **做什么**：确认并钉死链路：网关拒（P4 形状）→ 引擎模型调用失败 → `model_call_logs` 错误行（`error_code` 记网关状态与摘要，密钥永不入日志）→ tm 控制台「模型调用」页可见。若现有错误摘要会吞掉网关错误体关键信息（额度不足字样），在 `recordModelCall` 的错误截断处补足（带单测）。
- **输出**：快闸（假网关 429 → 日志行形状）＋活体断言。

### M6 前端（R6）
- **做什么**：设置页「模型供应商」页加「LLM 网关」块：连接配置（地址＋管理凭证三态＋启用）、VK 列表（成员/keyFP/额度/状态/改额度/禁用）、对账表（M4 数据并排）；`MembersView` 代配对话框加「经网关代配」模式（选格→选模型（目录级联，同 doc/111 组件）→填额度与 reset 周期→提交 M3 端点；embedding 格选网关时显示 D3 的重算提示）。`configureApi.ts` 类型与函数同批。
- **输出**：页面＋`npm run typecheck`/`build`＋web 单测。

### M7 验收底座与既有缺口（R7/R8）
- **做什么**：`flow_v2_fake_model.py` 扩多 key（`TAKO_FLOW_FAKE_KEYS` 逗号表：首 key 通、其余恒 429 带 P4 错误形状；不设则行为与今天逐字节一致）；`model_slot_live_lib.sh` 等用到假模型的底座核对兼容；`deleteMemberModelSlot` 补推 `TmPushUserSlotDeleted`（带回归测试——这是既有缺口，代配清空闭环需要）；新建 `scripts/acceptance/gateway_live.sh`（参数化 `TAKO_BASE/TM_BASE/TAKO_PG_DSN/TAKO_PSQL/TAKO_ENV/TAKO_BIFROST_BASE`，头注写清预起 Bifrost 的方式）。
- **输出**：底座扩展＋入库活体脚本。

### M8 文档（R9）
- 新建 `doc/112-LLM网关与虚拟key.md`（方案与实现真源）；doc/109 §5.11 标「第四包已落地」＋§11 第四包完成线核对表＋§12.6 落点；doc/16 6b 行（第四包落地）＋§2c 若新增横切契约（「虚拟 key 只在网关侧，tako/tm 只存地址＋VK」）＋头注基线；doc/README §1 加 doc/112（与 doc/16 同批，收尾 `check-master-plan.sh`）；doc/40 §4.2h 登记 121013–121016；19v6-04＋expected.json 新用例同批。

### M9 dev.sh 一键起 Bifrost（R10，用户 2026-12-09 拍「加」）
- **做什么**：`scripts/dev.sh` 增加 Bifrost 组件——`npx -y @maximhq/bifrost`（默认起，`TAKO_DEV_BIFROST=0` 关）；端口默认 8080（先 `lsof`，被占按 dev.sh 既有惯例处理，不许杀别人的进程）；日志落 `tmp/`（gitignored）；`status` 显示、`stop` 一并停；setup token 从 Bifrost 数据目录读（P1 已查明位置）落 `tmp/` 一份 0600 供 `gateway_live.sh` 等取用；缺 node/npx 打一行提示优雅跳过，不阻塞其余组件。根 README 快速开始与 doc/112 部署节同批一句。
- **不做的后果**：网关页面上手要先手动 npx，一键开发环境缺一角。
- **验证约束**：用户的 dev 实例可能占着 8901/5173/6379/5433——**不许杀**；组件级验证（bifrost 单组件 start/status/stop）或用替代端口，全程不碰用户进程。

## 7. 契约

### 7.1 新端点（tako 信封，顺序 `code`→`message`→`data`）
| 端点 | 谁 | 要点 |
|---|---|---|
| `GET/PUT /api/tenants/:id/gateway` | admin | 连接配置；token 三态；PUT 连通校验不过 121014 |
| `POST /api/tenants/:id/members/:user_id/gateway-slot` | admin | 代配一格（D4 形状写格）；回格子视图 |
| `GET /api/tenants/:id/gateway/keys` | admin | VK 列表（keyFP/额度/状态，永不回 VK 明文） |
| `PUT /api/tenants/:id/gateway/keys/:userId` | admin | 改额度/禁用 |
| `GET /api/tenants/:id/gateway/usage` | admin | 对账并排（M4 形状） |
| 既有代配/槽位端点 | 不变 | R8 只补 tm 软删推送，请求/响应字节不变 |

### 7.2 存储
- 新表：`tenant_gateway`、`tenant_gateway_keys`（宿主 runengine 拥有，AutoMigrate 清单登记）。
- 不动：`model_slot_settings`/`org_model_slot_settings`（网关格就是普通格子行）、`model_call_logs`（对账按 `key_fp` 直查，不加列）、子仓全部表、mem0 协议。

## 8. 必须保持的既有行为（回归清单）

1. 没配网关的租户：全部既有行为零变化（代配走手工路径、供应商页照旧）。
2. deepseek 默认档全套：宿主/子仓 go test、assert_contract 775/0/7、tm_pack2/3、`provider_page_live.sh` 全绿。
3. 假模型不设 `TAKO_FLOW_FAKE_KEYS` 时与今天逐字节一致（`model_slots_live.sh` 等全绿）。
4. tm 推送与副本：网关格推送体与副本行形状不变（地址＋VK 就是普通 baseURL＋key）。
5. doc/111 全部契约用例（111–121）原样绿。

## 9. 权限、并发、恢复、安全、观测

- **权限**：网关配置/代配/keys/usage 全 admin-only（`RequireTenantRole("admin")`）；成员对自己被代配的格子只有既有视图（keyFP）。
- **并发**：`tenant_gateway`/`tenant_gateway_keys` 行级 upsert＋version；VK 开通按 name 查重（M2）；代配并发＝主键冲突即闸。
- **恢复**：表可清可重灌；网关侧 VK 与本地映射不一致时，代配重进按 name 查重复用收敛（M2 幂等）。
- **安全**：管理凭证与 VK 只 seal2 落库；接口只回指纹；**VK 明文只出现在「写进格子」一步**；日志只记指纹（§7.6 两条规矩）；网关地址过既有出站地址校验（同供应商 baseURL 的 `CheckOutbound`）。
- **观测**：代配/改额度/禁用各落一条审计日志（谁、对谁、什么动作）；`model_call_logs.key_fp` 天然就是对账键。

## 10. 临时实现与转正要求

- **没有临时实现**。若 P3 证明 Bifrost 的 VK 不能当普通 Bearer 用（只认 `x-bf-vk`），**不静默降级**——停下报告，按选型顺序评 Portkey（用户已定顺序）；若两家的 VK 都不能当 Bearer，再回来拍「引擎客户端加网关头」的备选（那是设计变更，不是本包默认路径）。

## 11. 测试与活体场景

- 快闸：M1 三态与连通校验、M2 客户端字节与幂等、M3 写格字节/并发/禁用不删格、M4 join 口径、M5 拒绝错误行、R8 软删推送、假模型多 key 兼容。
- 活体（真 Bifrost＋真 DeepSeek key，起法入库 `gateway_live.sh`）：
  1. **代配闭环（完成线 1）**：管理员配网关连接 → 给成员代配 agent＋extract 格（网关地址＋VK）→ 成员零操作 → 真 run 与记忆抽取走通 → `model_call_logs` 行 `key_fp`＝VK 指纹、ref 正典。
  2. **预算拒绝（完成线 2）**：网关侧把 VK 额度调到不够一次 → 下一次调用被拒 → tm 控制台「模型调用」页看得到原因（错误行形状与 P4 对得上）。
  3. **对账（完成线 3）**：跑若干调用后拉 M4 端点 → 网关 per-VK tokens 与本地 per-key_fp tokens 并排，差异如实登记（缓存/重试造成的差要有解释）。
  4. **回归（§8.2/8.3/8.5）**。
- 崩溃/多副本：不新设机制（复用既有 upsert/推送语义），不另设场景。

### 11.3 机器验收命令
```bash
cd yk-tako-eino && PATH="$HOME/sdk/go1.27.0/bin:$PATH" go build ./cmd/yktako && go vet ./internal/runengine && go test ./internal/runengine
cd third_party/yk-tako-mem && PATH="$HOME/sdk/go1.27.0/bin:$PATH" go test ./...   # 若动子仓
cd ../../web && npm run typecheck && npm run build
bash scripts/acceptance/check-expected.sh && bash scripts/check-master-plan.sh && bash scripts/check-doc-layout.sh && bash scripts/check-package-boundaries.sh
TAKO_BASE=… TM_BASE=… TAKO_PG_DSN=… bash scripts/acceptance/gateway_live.sh
```

## 12. 完成线（对齐 doc/109 §11 第四包 0–4）

0. **探针先行**：P1–P7 实录齐全；选型结论明确（Bifrost 过/不过，不过则 Portkey 评估记录）。
1. **代配闭环**：管理员在控制台给一位成员代配三格：成员端什么都不填，run 与记忆抽取走通，用的是网关地址和一把虚拟 key（doc/109 §11 第四包 1 原文）。
2. **预算拒绝**：在网关里把这把 key 的额度调低到不够一次调用：下一次调用被拒，控制台「模型调用」页看得到原因（同上 2 原文）。
3. **对账**：控制台里的花费和网关自己记的对得上（同上 3 原文；token 并排＋金额展示，差异有解释）。
4. **接口形状留档**：选定实现上「开／改／禁 key、超限返回、按 key 拉用量」的接口形状，开工前实测并有记录（同上 4 原文＝P3/P4/P5）。
5. **零破坏**：§8 回归清单全绿；新契约用例入库 expected.json＋19v6-04 同批。

## 13. 禁止事项

- 不自动 commit/push；粒度用户定。不调 `/api/dev/reset`；不碰 `tako`/`tako_cookie`/`tako_mem109` 三库；活体起隔离库。
- 不打印密钥值、VK 明文、Bifrost setup token；`.env` 走 `set -a; . <path>; set +a`。
- 期望字节先实跑再抄；活体脚本参数化并入库 `scripts/acceptance/`。
- 不自研虚拟 key、不做 §2.2 非目标任何一项；不翻案「平台对外发 API key」。
- bash 3.2：`${VAR}` 一律带花括号。
- 探针推翻选型（P3/P5 红灯）→ 停下报告，按选型顺序评 Portkey，不静默换实现也不静默降级需求。

## 14. 交付证据清单

1. P1–P7 探针记录（原始输出，密钥/setup token 打码）。
2. 每步 diff 与对应测试；新契约用例前后对照。
3. 活体 1–3 原始日志（代配闭环的调用日志行、预算拒绝的错误行、对账并排输出）。
4. §12 完成线逐条核对表。
5. 变异验证 ≥4 处：VK 查重复用（去掉 → 重复开 key 测试红）、写格走既有写径（改坏 → 推送/视图红）、对账 join 口径（换错 key_fp → 红）、R8 软删推送（去掉 → 红）——还原后 shasum 一致。
6. 检查脚本退出码；文档 diff（doc/112/109/16/README/40/19v6-04）。
