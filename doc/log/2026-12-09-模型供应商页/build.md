> 性质：**施工记录（已冻结，不再更新）**——当前状态以同目录 [README.md](README.md)、[doc/111](../../111-模型供应商目录与页面配置.md) 与代码为准。
> 结果：**已落地，2026-12-09 验收并提交**（分支 `feat/111-provider-page`：子仓 `c76d1fc`，宿主 `3162dc2`/`747405b`/`f3e75ed`；push 冻结）。施工期关键事实：P1 证明 eino-ext 有档位正规入口（§10 的 extra-body 例外未动用）；GLM/OpenCode 无 key 只写代码标未实测；MiMo key 实为 Token Plan 套餐（`tp-` 前缀），标准版端点 401 是端点走错而非 key 无效，新增 `mimo-tokenplan` 条目实测转正；活体驱动修复 5 个真 bug 并全部回补快闸。
> 未做项：GLM 官方套餐 / OpenCode / 标准版 mimo 的真 key 补测（清单在 doc/111 §11.3，key 到位逐条勾）；第四包 LLM 网关另立施工包。

---

# 模型供应商页施工包：目录 v2 ＋ 租户供应商 ＋ 三格级联与档位 ＋ 网络工具解耦

> 性质：**施工包（用户 2026-12-09 点头开工，范围调整见下）**
> 日期：2026-12-09
> 方案真源：[doc/109](../../109-记忆独立产品与模型配置.md)（§5 模型配置、§7.4 mem0 协议不变）、[doc/22](../../22-网络搜索.md)（web_search）、[doc/57](../../57-网络抓取.md)（web_fetch）、[doc/40](../../40-响应信封统一.md)（信封与业务码）；参照物：`/Users/yuweikang/dev/ykcode/ref-agent/ZCode/`（只读参考，抄「问题本质」不抄历史包袱，见 doc/16 §1）
> 工作面：`yk-tako-eino/` 与子仓 `yk-tako-eino/third_party/yk-tako-mem/`
> 分支与 worktree（**用户 2026-12-09 明确要求，照第二/三包惯例**）：**不直接落 main、不占现有 worktree**——开工第一步就建独立 worktree `/Users/yuweikang/dev/ykcode/learn/yk-tako-111`，宿主与子仓都在里面建分支 `feat/111-provider-page`（基线＝main `1db619b`，即第三包合并后的本地 main）；主 worktree（`yk-tako`）只留在 main，施工期间绝不把本包改动带进去；push 冻结
> 用户已拍（2026-12-09）：第一版只做 API-Key 模板（不做 OAuth 账号层）；思考档位＋模型能力元数据第一版就上；三格全部升级为级联选择。
> 开工调整（2026-12-09 用户开工时拍）：**GLM 官方套餐暂无 key、OpenCode 暂无 key——这两家只写代码与目录条目、本轮不实测**（原 P3 的 GLM 真 key 请求取消）；原则＝没 key 的供应商先把代码写就位，实测后补。现有真 key：**DeepSeek（既有缺省）、火山方舟 Agent Plan、MiMo**——P3 与活体改用这三家；`glm-5.3-flash` 经方舟 Agent Plan 实测（不依赖 GLM 官方套餐）。GLM/OpenCode 条目按公开资料填写并标注未实测，待 key 后补测。

---

## 0. 一句话

把「改 `.env` ＋ 手填三格」升级成 ZCode 那样的**页面配置**：内置供应商目录升级出模型元数据与思考档位，管理员在「模型供应商」页按模板填 key 启用（seal2 落 PG），三格从手填 ref 变成「供应商 → 模型 → 档位」级联选择；同时把 `web_search`/`web_fetch` 的 DeepSeek key 拆成租户级「网络工具」配置——**LLM 随便切 GLM 套餐 / 火山方舟 Agent Plan / MiMo / OpenCode，搜索抓取照常走 DeepSeek**。

## 1. 背景：一场会真实发生的戏

你（用户/管理员）手上有多把 key：GLM 有套餐（便宜）、DeepSeek 的 key 同时管着 `web_search`/`web_fetch`、偶尔想走 OpenCode 转发的 DeepSeek 或小米 MiMo。今天要切换 LLM，得改 `.env` 的 `TAKO_MODEL` 和厂商 key、重启引擎；而且一改就断——`websearch.go:165` 与 `webfetch.go:133` 写死「当前模型厂商必须是 deepseek」才走 DeepSeek 搜索/抓取，切成 GLM 后搜索退化成免费兜底、抓取直接报错。验收脚本也全仓写死 `DEEPSEEK_API_KEY`（`harness.py:43`、`memory_live_lib.sh:43`、`assert_contract.py:568`……），换了套餐测试直接起不来。

## 2. 范围与非目标

### 2.1 范围

| # | 内容 | 落点 |
|---|---|---|
| R1 | 目录 v2：模板 + 模型元数据（上下文窗/能力/kind）+ 思考档位与各协议 patch | `internal/config/provider-catalog.json` + 加载器 |
| R2 | 租户供应商配置：按模板填 key/启用（seal2），实例 env 兜底 | 宿主 `internal/runengine/` 新表与端点 |
| R3 | 三格级联：写入/读取带 `providerId`/`reasoningLevel`；推送 tm；引擎按档位渲染请求 | 宿主 `model_slots_api.go`/`org_model_slot.go`/`tmpush.go` ＋ 子仓 `tm/`、`modelconfig/` |
| R4 | 网络工具解耦：租户级「网络工具」配置（DeepSeek Search/Fetch key），web_search/web_fetch/Flow 出站改读它 | 宿主 `websearch.go`/`webfetch.go`/`flow_v2_assembly.go` |
| R5 | 前端：设置页「模型供应商」页 ＋「网络工具」块 ＋ 三格级联组件 | `web/src/` |
| R6 | 验收底座：按 `TAKO_MODEL` 厂商前缀自动取对应 key 变量 | `scripts/acceptance/` |

### 2.2 非目标（不许顺手做）

- 不做 OAuth 账号层（zai/bigmodel 登录态、配额下发）——已拍，全部走填 key。
- 不做目录远程更新/CDN LKG 缓存（ZCode 那套 `zcode-builtin-refresh.json` 租约机制不抄）。
- 不接 LLM 网关/Bifrost（第四包另议）；不自研虚拟 key。
- 不做模型拖拽排序、多账号并存（同供应商多把 key）；一个租户一个供应商一把 key。
- 不动 mem0 协议端点形状（第二包实采继续逐字绿）；不动 RRF/抽取/召回。
- CEL 表达式引擎不引入——档位 patch 用**显式 JSON**（见 §7.3）。

## 3. 已拍与待点头

### 3.1 已拍（用户 2026-12-09）

- 三条范围拍板（见头注）；接入供应商清单以现有目录为准：GLM（`zhipu-cn/intl(-codingplan)`）、MiMo（`mimo`）、DeepSeek 官直（`deepseek`）、火山方舟 Agent Plan（`volcengine-cn-agentplan`，含 `glm-5.3-flash`）、OpenCode（`opencode-zen-openai`/`opencode-go-openai`）。**（2026-12-09 开工调整：本批实测＝`deepseek`／`volcengine-cn-agentplan`／`mimo` 三家；zhipu 系与 opencode 系只写代码与目录条目、标未实测，待 key 补测。）**
- key 真源在 PG（密封），不在本地文件——多副本与 tm 推送推导（doc/03:42、AGENTS「部署形态」），ZCode 落本地文件是单机桌面形态，不抄。

### 3.2 待点头

| # | 决定 | 推荐 | 不这么做会怎样 |
|---|---|---|---|
| D1 | 档位 patch 用显式 JSON 不用 CEL | 目录里每模型带 `reasoning: {values:[...], patches: {"openai": {"low": {"reasoning_effort":"low"}, …}, "anthropic": {"low": {"thinking":{"type":"enabled"}}, …}}}` | 引 CEL 得抄 ZCode 整个 `model-option-map` 编译器，为 5 家供应商不值 |
| D2 | 供应商配置放**租户级**（管理员页配、成员共享目录与 key）；用户级三格仍可自带 key 覆盖 | 与「用户→组织→实例」既有三级解析同构 | 放用户级则每个成员都要重复填一遍组织买的 key |
| D3 | 网络工具 key 解析顺序：租户网络工具配置 > 进程 env `DEEPSEEK_WEB_API_KEY` > `DEEPSEEK_API_KEY` | 新变量名把 Web API 和 LLM 彻底拆开，目录不认它、不污染厂商识别 | 继续共用 `DEEPSEEK_API_KEY` 的话，.env 只留搜索 key 会被 LLM 解析器误判成「已配 DeepSeek 厂商」 |
| D4 | 槽位 wire 兼容：`ref` 仍是 `厂商/模型` 正典，新增可选字段 `providerId`/`reasoningLevel`；契约用例 111–115 同批扩展 | 旧客户端不带新字段照常工作；tm 推送体加可选键 | 推翻 ref 会连带动 tm 协议与全部契约快闸 |

## 4. 现有接缝（全部实读，带行号）

- **目录**：`internal/config/provider-catalog.json`（顶层 39 个供应商的**数组**；条目形状 `id/name/protocol("openai"|"anthropic")/baseURL/apiKeyEnv/models[{id,name,vision?}]`——没有任何元数据与档位）。加载与厂商识别：`internal/config/resolve.go:60`（「一个 Key 只对应一个厂商时，才认 DEEPSEEK_BASE_URL 这种变量」——D3 的新变量必须避开这个机制，目录里不出现）。
- **三格**：表 `model_slot_settings`（用户级，`modelconfig/store.go`）与 `org_model_slot_settings`（组织级，第三包）；写读 API `internal/runengine/model_slots_api.go`（路由 `server.go:261-289`）；组织格真源 `org_model_slot.go`；前端 `web/src/modelSlot.ts`（`SlotForm{modelRef,baseUrl,protocol,apiKey,clearKey}`、`buildSlotWrite`）、`ModelSlotCard.vue`/`ModelSlotDialog.vue`；契约用例 111–115（`contract_test.go` + `expected.json` + 19v6-04）。
- **tm 推送**：`tmpush.go`（slot 推送体 `{orgId,userId,slot,ref,baseUrl,protocol,apiKey,version,deleted}`）；子仓副本 `tm/replica.go`（`tm_user_slots`/`tm_org_slots`）、`tm/kernel.go`（`buildChatModel`，openai/claude 两协议）。
- **网络工具**：`websearch.go:157-185`（`searchExecute`：`vendor != "deepseek"` 直接 searchfree；key 只读 `DEEPSEEK_API_KEY`）、`webfetch.go:132-144`（`fetchExecute`：非 deepseek 报错）；Flow 出站 `flow_v2_assembly.go:413-418`（`vendor == "deepseek"` 才把槽位解封钥写进 `NetAPIKey`）、`flow_v2_proxy.go:618/642`。
- **租户密钥既有机制**：`runtime-config` 的 `secrets`（页面已可编辑，`Configure.vue:858`）＋ `env_secrets_sync.go`（同步进沙箱 env）——**只进沙箱子进程环境，`searchExecute` 读的是引擎进程 env，租户密钥到不了它**，这就是 R4 要新配置的原因。
- **验收底座**：`scripts/acceptance/harness.py:28-45`、`matrix.py:26-39`、`assert_contract.py:149/568`、`memory_live_lib.sh:30/43/68`、`model_slot_live_lib.sh:204-222`、`expected.json`（secrets 模板 `"DEEPSEEK_API_KEY": "{key}"` 多处）；`TAKO_MODEL` 缺省 `deepseek/deepseek-flash`。

## 5. 阶段 0：探针（先做，产出证据；没有证据不许进 M1）

| # | 探针 | 要回答什么 | 产出 |
|---|---|---|---|
| P1 | scratch 模块试编译：eino-ext `openai.ChatModelConfig` / `claude.Config` 能否透传 `reasoning_effort` / `thinking`；不能则试 `ExtraBody`/自定义字段 | 档位 patch 从哪条路进请求体（决定 M4 走配置直传还是小改客户端） | `tmp/模型供应商页/阶段0-P1-档位透传.md`（试编译与一次真实请求字节） |
| P2 | inventory：`expected.json` 与断言器里所有钉住 `DEEPSEEK_API_KEY` **键名**的期望字节（runtime-config GET 的 secrets 键名是否进响应字节） | 换厂商跑断言器要参数化哪几处 | `阶段0-P2-密钥名钉点清单.md` |
| P3 | 火山方舟 Agent Plan / MiMo 真连通一次（各自 key 打一条 chat completions；DeepSeek 官直是既有缺省，顺带复核即可）。**GLM 官方套餐与 OpenCode 暂无 key：不探，条目照公开资料写、标未实测，不阻塞** | 目录里的 baseURL 与模型 ID 是不是活的；拿到真实上下文窗/档位支持面填进目录 v2 | `阶段0-P3-厂商连通.md`（原始响应，密钥打码） |
| P4 | grep 全仓读 `provider-catalog.json` 的消费方 | 目录 v2 加字段是否全部向后兼容（旧消费方只认认识的键） | 探针记录附清单 |

## 6. 施工步骤（每步四问：做什么／不做的后果／输入从哪来／输出到哪去）

### M1 目录 v2（R1）
- **做什么**：`provider-catalog.json` 条目扩展：`group`（展示族，如 zhipu 系）、`logo`（前端内联 SVG 名或 emoji 兜底）、`keyManagementUrl`（拿 key 的控制台链接）、`entry`（`"standard"`/`"coding-plan"`/`"agent-plan"`/`"relay"`）；模型条目扩展 `kind`（`chat`/`embedding`）、`contextWindow`、`maxOutputTokens`、`capabilities {image,video,pdf,toolCall,jsonSchema,nativeWebSearch}`、`reasoning {values:[…], patches:{openai:{…}, anthropic:{…}}}`（D1）。加载器校验（缺 kind 视为 chat；档位 patches 的键 ⊆ values）。三家有 key 的目标供应商（`deepseek`/`volcengine-cn-agentplan`/`mimo`）按 P3 实测补全元数据；zhipu 系与 opencode 系按公开资料补全并在供应商条目加 `"verified": false` 标注（实测三家标 `true`，加载器缺省视为 false）；其余 34 家保底字段（unknown 不标错）。
- **不做的后果**：级联下拉没有数据源；档位无从渲染。
- **输出**：目录 v2 + `config` 包加载/校验 + 单测（shape 校验、档位键⊆values、五家必备字段）。

### M2 租户供应商（R2，先打 curl）
- **做什么**：新表 `tenant_providers`（PK `(tenant_id, provider_id)`；`api_key_sealed`/`key_fp`/`base_url_override`/`enabled`/`updated_by`/`version`/时间戳；seal2 同 `model_slot_settings`）。端点（tako 信封）：`GET /api/providers/catalog`（登录即可；回目录 v2 去密钥版）、`GET /api/tenants/:id/providers`（admin；配置列表带 keyFP）、`PUT /api/tenants/:id/providers/:providerId`（admin；密钥三态同槽位契约：缺席=保留、空串=清空、有值=新封）、`DELETE …/:providerId`。新业务码登记进 doc/40 §4.2h（沿用 1210xx 段扩位）。PUT 后照第三包挂点模式即时推 tm？——**不推**：tm 只消费槽位（解析结果已含 key），供应商表是宿主侧 key 仓，tm 不需要（见 D2 推导）。
- **不做的后果**：页面配置的 key 没地方放；成员各自重复填组织 key。
- **输出**：表 + 4 端点 + 契约用例（增列到 expected.json）+ 快闸。

### M3 三格级联与档位（R3）
- **做什么**：`model_slot_settings`/`org_model_slot_settings` 各加两列 `provider_id text`、`reasoning_level text`（AutoMigrate；旧行空值=行为不变）。槽位写入/读取带可选 `providerId`/`reasoningLevel`（校验：providerId 必须在目录或租户已启用供应商里；reasoningLevel ∈ 该模型 `reasoning.values`）；`providerId` 给了而 `apiKey` 缺席时，密钥解析顺序：槽位旧 key > 租户供应商 key > 实例 env（`apiKeyEnv`）> 报 121008（无 key）。GET 视图/生效视图加可选键（D4，键序同批钉进契约）。tm 推送体与 `tm_user_slots`/`tm_org_slots` 加可选 `reasoningLevel`（版本防乱序机制不动）；`tm/kernel.go buildChatModel` 接收档位。
- **不做的后果**：级联选择没有落点；tm 抽取用不上档位。
- **输出**：两侧迁移 + API 扩展 + tmpush/子仓副本扩展 + 契约用例扩展（111–115 同批）。

### M4 引擎按档位与元数据渲染（R3 后半）
- **做什么**：模型解析结果（`ResolvedModel`）带 `ReasoningLevel` 与目录元数据；发请求时按协议应用 patch（P1 定的路子：openai→`reasoning_effort`，anthropic→`thinking`）；`model_call_logs` 加 `reasoning_level` 列留痕。能力元数据第一版只用于：目录展示、embedding 格级联只列 `kind=embedding` 模型、超上下文窗预警文案（不改折叠链口径）。
- **不做的后果**：档位只在页面摆着，请求里没有；GLM 套餐的便宜档用不上。
- **输出**：解析与客户端渲染 + 调用日志列 + 快闸（同输入不同档位→请求体字节不同）。

### M5 网络工具解耦（R4）
- **做什么**：新端点 `GET/PUT /api/tenants/:id/web-tools`（admin；形状 `{vendor:"deepseek", baseUrl?, apiKey三态, keyFP}`；seal2 存新表 `tenant_web_tools`，结构同 tenant_providers）。解析顺序（D3）：租户配置 > env `DEEPSEEK_WEB_API_KEY` > env `DEEPSEEK_API_KEY`；**厂商不再绑当前 LLM**：任一层有 key 就走 deepseek 搜索/抓取，全空才回落既有行为（searchfree / 报错）。`websearch.go`/`webfetch.go` 的 `searchExecute`/`fetchExecute` 加 key-resolver 参数（普通 run 从租户配置解析；Flow 出站代理 `flow_v2_assembly.go:413` 改用同一解析器，不再只认 `vendor=="deepseek"` 的槽位钥）。`webSearchDesc`/`webFetchDesc` 文案不动。
- **不做的后果**：切 GLM 后搜索退化、抓取报错；Web key 混进 LLM 厂商识别。
- **输出**：端点 + 两条工具链改造 + 快闸（无租户配置时 env 行为逐字节不变；有租户配置时 vendor=deepseek 恒成立）。

### M6 验收底座（R6）
- **做什么**：底座统一「`TAKO_MODEL` → key 变量名」映射（`deepseek→DEEPSEEK_API_KEY`、`zhipu-*→ZHIPU_API_KEY`、`opencode-*→OPENCODE_API_KEY`、`mimo→MIMO_API_KEY`、`volcengine-*→VOLCES_API_KEY`；缺省仍是 `deepseek/deepseek-flash` 全绿不动）：`harness.py`/`matrix.py`/`assert_contract.py`/`memory_live_lib.sh`/`model_slot_live_lib.sh`/`flow_v2_live_lib.sh` 等；P2 清单里钉住密钥**键名**的期望字节改为按映射生成。`websearch_test.go`/`webfetch_test.go` 同批补「租户配置优先、env 兜底」用例。
- **不做的后果**：换了套餐 `.env` 后全套测试起不来，第三包那批活体作废。
- **输出**：底座改造 + 用 `TAKO_MODEL=volcengine-cn-agentplan/<模型>`（备选 `mimo/<模型>`）跑一轮 `assert_contract.py` 的实录（模型层用例红在模型行为差异的如实登记）。

### M7 前端（R5）
- **做什么**：设置页新增「模型供应商」页（目录卡片流：logo/名称/entry 标签/启用开关/填 key（掩码回显 keyFP，三态同槽位）/`keyManagementUrl` 外链）与「网络工具」块；`ModelSlotCard` 升级：编辑态改「供应商下拉（已启用供应商 + 可自带）→ 模型下拉（目录 kind 过滤）→ 档位下拉（无档位模型隐藏）」，高级折叠保留手填 baseUrl/protocol/key（自定义地址场景不丢）；`modelSlot.ts`/`configureApi.ts` 类型与写体扩展；组织级两格与代配对话框同享（共用组件是既有设计）。
- **不做的后果**：契约都通了页面还进不去，交付不可用。
- **输出**：页面 + `npm run typecheck`/`build` + web 单测（`modelSlot.test.ts` 扩展）。

### M8 文档与验收收口
- `doc/109` §5（三级解析补租户供应商层与档位）、doc/22/57（网络工具解耦）、doc/40（新业务码与 web-tools）、doc/16（能力表 6b 行更新）、doc/README（新增本方案 doc 真源条目，**与 doc/16 同批**，收尾跑 `check-master-plan.sh`）；新建 `doc/111-模型供应商目录与页面配置.md` 承载方案真源。

## 7. 契约

### 7.1 新端点（tako 信封，顺序 `code`→`message`→`data`）
| 端点 | 谁 | 请求 / 响应要点 |
|---|---|---|
| `GET /api/providers/catalog` | 登录用户 | 目录 v2 去密钥版（模板 + 模型元数据 + 档位 values；**不含 patches**——patch 是引擎渲染细节，不进浏览器） |
| `GET/PUT/DELETE /api/tenants/:id/providers/:providerId` | admin | 密钥三态；回 `keyFP` 不回明文 |
| `GET/PUT /api/tenants/:id/web-tools` | admin | 同上 |
| 槽位三端点（既有路径） | 不变 | 请求/响应加可选 `providerId`/`reasoningLevel`；字节序契约同批扩展 |

### 7.2 存储
- 新表：`tenant_providers`、`tenant_web_tools`（宿主 runengine 拥有）；`model_slot_settings`/`org_model_slot_settings` 加 `provider_id`/`reasoning_level`；子仓副本两表加 `reasoning_level`；`model_call_logs` 加 `reasoning_level`。
- `memory_items`、mem0 协议、tm 业务码：一个不动。

### 7.3 档位 patch 形状（D1）
```json
"reasoning": {
  "values": ["low", "high", "max"],
  "patches": {
    "openai":   { "low": {"reasoning_effort": "low"}, "high": {"reasoning_effort": "high"} },
    "anthropic": { "low": {"thinking": {"type": "enabled", "budget_tokens": 8192}} }
  }
}
```
patch 键必须 ⊆ values、协议键 ⊆ {openai, anthropic}（加载器校验）；应用方式 = 浅合并进请求体顶层（P1 若证明客户端有正规入口则走入口）。

## 8. 必须保持的既有行为（回归清单）

1. `.env` 维持 `DEEPSEEK_API_KEY` + `TAKO_MODEL=deepseek/deepseek-flash` 时：全部既有测试与活体零变化；`web_search` 无租户配置时行为与今天逐字节一致（含 searchfree 兜底文案）。
2. 槽位写入不带新字段 = 旧行为（含 121005 换地址重填 key、三态密钥）。
3. 契约 111–117、mem0 39 条、第三包四装配活体全绿。
4. tm 推送旧版本后到不覆盖、断档重试补齐不变（只是体里多一个可选键）。
5. 子仓 `go test ./...`、宿主全量、check-master-plan/check-expected/check-package-boundaries/check-doc-layout 与基线同口径。

## 9. 权限、并发、恢复、安全、观测

- **权限**：供应商/网络工具页 admin-only（`RequireTenantRole("admin")`，同 runtime-config）；catalog 登录即可（只读无密钥）。
- **并发**：`tenant_providers` 写走 `version` 递增 + 行级 upsert（同 `org_model_slot.go` 的既有形态）。
- **恢复**：表可清可重灌，派生状态无（槽位解析是读时合成）。
- **安全**：key 只 seal2 落库；接口只回 keyFP；`catalog` 端点不回 patches/密钥；日志只记指纹与档位。
- **观测**：`model_call_logs` 记 `reasoning_level`；网络工具解析命中哪一层（租户配置/env）落一条 debug 日志。

## 10. 临时实现与转正要求

- **没有临时实现**。若 P1 证明 eino-ext 透传不了档位字段，允许的最小例外是给两个客户端各加一个受控的 extra-body 入口（带单测），不算临时实现。

## 11. 测试与活体场景

- 快闸：目录校验、供应商三态、槽位新字段校验与键序、档位 patch 渲染两协议、网络工具解析三层顺序、tmpush 档位推送、调用日志档位列。
- 活体（真 key，P3 的那几把）：
  1. `.env` 切 `TAKO_MODEL=volcengine-cn-agentplan/glm-5.3-flash` + `VOLCES_API_KEY`（备选 `mimo/<模型>` + `MIMO_API_KEY`），`DEEPSEEK_WEB_API_KEY` 指向 DeepSeek：起隔离引擎，跑一场真 run → 调用日志厂商/模型/档位对得上；`web_search` 来源 `deepseek`、`web_fetch` 抓到正文——**LLM 与搜索抓取分家实证**。
  2. 页面配置闭环：catalog 拉取 → 填 key 启用 → 三格级联选「方舟 / glm-5.3-flash / low」保存 → 生效视图与 tm 副本行带档位 → 换 MiMo 模型不重填 Web key（OpenCode 切换场景待 key 后补测）。
  3. 回归：deepseek 默认档全套（§8.1）。
- 崩溃/并发不涉及新机制（复用既有 upsert/推送语义），不另设场景。

### 11.3 机器验收命令
```bash
cd yk-tako-eino && PATH="$HOME/sdk/go1.27.0/bin:$PATH" go build ./cmd/yktako && go vet ./internal/runengine && go test ./internal/runengine
cd third_party/yk-tako-mem && PATH="$HOME/sdk/go1.27.0/bin:$PATH" go build -o /dev/null ./cmd/tm && go vet ./... && go test ./...
cd ../../web && npm run typecheck && npm run build
bash scripts/acceptance/check-expected.sh && bash scripts/check-master-plan.sh && bash scripts/check-doc-layout.sh && bash scripts/check-package-boundaries.sh
TAKO_MODEL=volcengine-cn-agentplan/glm-5.3-flash python3 scripts/acceptance/assert_contract.py   # 模型层差异如实登记
```

## 12. 完成线

1. **页面可配**：供应商页按模板填 key 启用；三格级联（供应商→模型→档位）保存后生效视图与 tm 副本行一致；「网络工具」块配 DeepSeek key。
2. **分家实证**：LLM 走方舟 Agent Plan（或 MiMo）真 run 调用成功且日志记录新厂商+档位；同一引擎 `web_search`/`web_fetch` 来源仍是 deepseek。
3. **档位三段一致**：目录定义 → 槽位落库/推送 → 请求体 patch（两协议各一场快闸/活体证据）。
4. **零破坏**：§8 回归清单全绿；deepseek 默认档全套测试与第三包活体零变化。
5. **底座可切**：`TAKO_MODEL` 指向任一有 key 的目标供应商（方舟/MiMo/DeepSeek）时，断言器与活体底座自动取对 key（P2 清单全部参数化），跑通或如实登记差异。

## 13. 禁止事项

- 不自动 commit/push；粒度用户定。不调 `/api/dev/reset`；不碰 `tako`/`tako_cookie`/`tako_mem109` 三库；活体起隔离库。
- 不打印密钥值；`.env` 走 `set -a; . <path>; set +a`。
- 期望字节先实跑再抄；活体脚本参数化，新增脚本入库 `scripts/acceptance/`。
- 不做 OAuth 层、不做网关、不引入 CEL、不动 mem0 协议与 `memory_items`。
- bash 3.2：`${VAR}` 一律带花括号。
- 探针推翻设计（P1 透传不了且 extra-body 也不可行）→ 停下报告，不静默降级。

## 14. 交付证据清单

1. P1–P4 探针记录（原始输出）。
2. 每步 diff 与对应测试；契约用例 111–115 扩展的前后对照。
3. 活体 1–3 原始日志（含真 run 调用日志行、`web_search` 来源行、tm 副本档位查询）。
4. §12 完成线逐条核对表。
5. 变异验证 ≥4 处：档位 patch 渲染（撤掉 → 请求体回退且测试红）、网络工具解析顺序（调换两层 → 用例红）、槽位密钥解析链（抽掉租户供应商层 → 红）、tm 档位推送（去掉字段 → 副本行红）——还原后 shasum 一致。
6. 五个检查脚本退出码；文档 diff（doc/109/22/57/40/16/README/111）。
7. GLM/OpenCode「代码就位、未实测」清单：条目与代码落点列表 + 待 key 后的补测清单（逐条可勾选）。
