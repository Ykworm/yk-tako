> 性质：**施工记录（build log）**——只回答「当时怎么施工的」；「现在该怎么做」以 [doc/109](../../109-记忆独立产品与模型配置.md) 与代码为准，冲突以 doc/109 为准。
> 状态：**已完成并验收**（2026-12-08 用户点头）；分支 feat/109-tm-pack2 已 merge 进 main（merge `9f04b3f`，两仓各 4 commit）；**push 冻结**。结论提炼见本目录 [README.md](README.md)；施工期交接见 [handoff.md](handoff.md)；交付时的验收证据见 [evidence/交付报告.md](evidence/交付报告.md)。
> 结果：九里程碑全绿 ＋ 三缺口收口 ＋ 当日修复四个真产品 bug（推送日志空主键、mem0 三端响应形状与实采不符、tm 信封键序违反 doc/40、对账快照 orgSlots 清空副本）和一处活体脚本缺陷。未做项：索引空间写端点、控制台实体页（归第三包）；APMPlus 端到端核验（等真 AppKey）。
> 搬入时的两处改动：①下面「方案真源」「顺序真源」两个链接的相对路径各去掉了多余的 `doc/`（施工包原在 `tmp/` 下，搬到 `doc/log/` 后原路径会多出一层，点开是坏链）；②正文其余部分是施工包原文，未改——它写于开工前，其中「待用户点头」「已登记为已知边界」等说法是当时的状态。

---

# 施工包 · tm 第二包（tm 独立服务 ＋ 推送 ＋ 控制台）

> 性质：施工包（不入库，验收后按 AGENTS.md 搬 `doc/log/<日期>-tm第二包>/build.md`）。
> 状态：**待用户点头**——2026-12-08 主 Agent 写就；点头前不动任何代码。
> 施工面：**新 worktree ＋ 新分支 `feat/109-tm-pack2`，基线 main `a3415ad`**（doc/110 第 5 步定死：不直接落在 main 上）。内核与 tm 的改动全在子仓 `yk-tako-eino/third_party/yk-tako-mem/`；宿主只动推送动作、换票端点、schema 切换三处。
> 方案真源：[doc/109](../../109-记忆独立产品与模型配置.md)（第 7/8/9.5/12.2 节）；顺序真源：[doc/110](../../110-记忆线施工路线图.md) 第 5 步。

---

## 1 背景：这一包要回答的三件事

第一包把记忆内核抽进了子仓 `yk-tako-mem`（`memory/` 内核、`modelconfig/` 三格配置、`calllog/` 调用日志），tako 进程内直接链内核。但「独立记忆产品 tm」还不存在：外部程序、别的语言、别的宿主，今天没有任何办法用这套记忆；配置也只在 tako 一处生效。第二包交付三件事：

1. **tm 独立进程**：链同一个内核包，自己起 HTTP 服务，对外说 mem0 自托管 REST 协议——mem0 的客户端不改代码就能接上，只有六处明写的偏差（本文第 6.4 节会变成第七处，见 6.3-PUT）。
2. **推送**：配置只在主场（agent 平台）填一次，由平台经写入接口推进 tm 的副本（含批量导入、版本防乱序、定期全量对账）。C 端一人组织与 B 端公司走同一条路。
3. **控制台**：tm 自带 Vue 应用（记忆／配置／请求日志／模型调用／部署设置五页），登录用平台签发的 token，tako 用户免二次登录。

同场交付的还有：把记忆表一次性搬进 `tm` schema（第 9.5 节已定「第二包 tm 接进来时一次性搬」）、日志与指标导出到 APMPlus、tako 侧的推送动作与换票小端点。

## 2 完整业务链路（修完之后要成立的那条链）

```
管理员在 tako「我的模型」给用户改一格 embedding
   → tako 保存真源（public.model_slot_settings）
   → 【新增】tako 异步推 tm：PUT /platform/users/:uid/slots/embedding（带版本号）
   → tm 写副本（tm schema 四张副本表）＋ 记 tm_push_log ＋ 失效解析缓存
   → mem0 客户端带平台 token 调 tm：POST /memories（一段对话）
   → tm 验签（用户/组织）→ 按副本解析这位用户的 memory.extract 模型 → 请求内同步抽取 → 写 tm.memory_items
   → mem0 客户端 POST /search → 词面＋向量两路 RRF 合并 → {"results":[…]}
   → 用户从 tako 打开 tm 控制台（换票端点给短期 token）→ 免登录搜／删记忆
   → 运维在控制台「部署设置」改 APMPlus AppKey → 不重启 → 新日志出现在 APMPlus
```

## 3 范围与非目标

**范围（八块）**

| # | 块 | 落点 |
|---|---|---|
| 1 | tm 独立进程骨架（HTTP、验签、信封、请求日志） | 子仓 `cmd/tm/` ＋ `tm/` |
| 2 | 记忆表一次性搬 `tm` schema（宿主跟着切） | 子仓 `memory/schema.go` ＋ 宿主 `internal/app/` |
| 3 | 副本表 ＋ 写入接口（单条／批量／版本防乱序／全量对账）＋推送日志 | 子仓 `tm/`，路径 `/platform/*` |
| 4 | mem0 协议端点（对照真 mem0 采字节） | 子仓 `tm/`，路径 `/memories` 等 |
| 5 | 索引空间接口（部署级，service token） | 子仓 `tm/`，路径 `/spaces*` |
| 6 | tako 推送动作 ＋ 换票端点（契约用例 117） | 宿主 `internal/runengine/` |
| 7 | 控制台五页 ＋ console API | 子仓 `console/` ＋ `tm/` 的 `/api/console/*` |
| 8 | APMPlus 日志／指标导出（可热改端点与 AppKey） | 子仓 `otelx/` ＋ `tm_deploy_settings` |

**非目标（本包不做，做了算越权）**

- `/auth/*`、`/api-keys`、`/requests`（方案已定不做）。
- `/entities`、`/generate-instructions`、控制台**实体页**——**归第三包**。doc/109 §12.2 第二包的页面清单里写了「实体」、第三包又写「控制台实体页」，两行矛盾；按包切分理由（第二包完成线第 4 条不要求实体页）与第三包原文裁决归三包。**此裁决请用户点头时确认。**
- 装配 ②③④（ES／Milvus）、Milvus SDK 升级——第三包。
- LLM 网关、代配走网关、虚拟 key——第四包。
- halfvec 路径（待用户拍板）、`TAKO_MEMORY_MODEL` 对带租户任务生效（另议）。
- **搭车修两个已登记的生产缺陷**（doc/109 §11.1 第 8、9 条，修法方案里已写，各配快闸；**不想要就从包里划掉**）：
  - **常驻行白算向量**：`registerEmbedJobsForWrite`（`memory_vector_jobs.go`）不看 `layer`，常驻行也真调 embedding 而检索永远读不到——修法：登记前按 `item.Layer == 'recall'` 过滤；
  - **calllog 失败行会丢**：`calllog/store.go` 的 `Write` 用调用方 ctx，run 收尾已取消 → 失败那次调用恰恰留不下痕——修法：先在本机复现一次，然后改 `context.WithoutCancel(ctx)` ＋ 短超时落库。
- tako web 前端不改（换票端点是后端口；控制台入口直接用 tm 的 URL）。

## 4 已拍定的设计选择（方案原文为据，施工不再发明）

- **tm 是独立产品、独立进程**，不挂 tako 进程上；链同一个内核包（§2.8、§7.1）。
- **tm 不自带注册登录**，认平台签发的 token（§7.2）；**tm 不发 API key**（§7.1 三种 key 的第 3 种）。
- **隔离单位是组织**：先从 token 解析组织，再在组织内按请求条件查（§7.1）。mem0 的全局 ADMIN key 不存在——「admin」= 本组织主人（偏差 2）。
- **配置只在主场填一次**，tm 无模型设置页；C 端一人组织与 B 端同一条推送路（§5.9）。
- **写入接口是配置进 tm 的唯一通道**，要幂等、带版本防乱序、定期全量对账；响应用 tako 信封（§7.3）。
- **索引空间自动建**，控制台只展示；空间接口留给预先建／查看的接入方（§7.3、§9.3）。
- **记忆库只有一份；宿主是 tako 时 tm 连同一个 database，表按 schema 分开**：记忆表在 `tm`，宿主自己的表留在原处；第二包一次性搬表（§9.5）。
- **没配 embedding 时 `/search` 退回只做词面**（偏差 4）；**检索两路并集按名次合并 RRF k=60**（偏差 6）；**`/configure` 不收密钥**，出现密钥字段按 400 拒（偏差 3）。
- **HTTP 不做 SDK**，tm 自带 `/openapi.json`（§7.5）。
- **日志六个环节留痕**（§7.6 表），密钥永不入日志只记指纹；出口两路：库表 ＋ APMPlus；APMPlus 端点与 AppKey 在「部署设置」页可改、不重启生效、落库加密、env 打底（§7.6）。
- **每条推送带版本号，旧版本不覆盖新版本**；批量导入重复写结果一样（§7.3）。

## 5 架构落点

### 5.1 子仓新目录（`github.com/Ykworm/yk-tako-mem`）

```
cmd/tm/main.go          入口（旗标与 env 见 5.3）
tm/                     服务包：路由、中间件、token 验签、推送、协议端点、console API
  token.go                平台 token 验签（HS256；issuer/secret/claims 映射可配）
  platform.go             /platform/* 推送与对账（副本写口）
  mem0.go                 mem0 协议端点（对照 expected_mem0.json 的形状）
  spaces.go               /spaces* 索引空间接口
  consoleapi.go           /api/console/* 五页的数据口
  replica.go              副本表读写与解析（orgs/users/用户三格/组织三格）
  requestlog.go           请求日志中间件与表
console/                Vue 3 + Vite 应用（五页；build 产物由 tm 托管静态）
otelx/                  OTLP gRPC 日志＋指标导出（端点/AppKey 可运行时重建）
```

子仓 `go.mod` 新增依赖：`github.com/gin-gonic/gin`（HTTP）、OTel 的 logs/metrics SDK 与 otlp 导出器。**子仓新包不许 import `yk-tako-eino` 任何包**（与 `memory` 同一条纪律；`scripts/check-package-boundaries.sh` 若有等价规则需保持绿）。

内核（`memory/`）与 `modelconfig/`、`calllog/` **一字不改**（搭车项与 schema 迁移 helper 除外——迁移 helper 放 `memory/schema.go`，是纯新增函数）。

### 5.2 两个进程、同一个库、schema 分界

```
                       ┌─ 同一个 PG database ───────────────────────────────┐
tako 进程（引擎）        │  public：宿主自己的表 + 真源表                        │
  kernel ──直接链──> memory/  │   model_slot_settings（用户三格真源）                │
  解析配置读真源        │   tenant_settings（组织三格真源，runtime-config JSON）  │
                      │  tm：记忆产品全部表（本包搬入）                        │
tm 进程（独立）          │   memory_items / memory_jobs / 空间表 / 视图          │
  kernel ──同一份──> memory/  │   model_call_logs                                   │
  解析配置读副本        │   tm_orgs / tm_users / tm_user_slots / tm_org_slots   │
                      │   tm_push_log / tm_request_logs / tm_deploy_settings │
                      │   tm_memory_history                                  │
                      └────────────────────────────────────────────────────┘
```

- **真源与副本是两套表**（§5.6：「tako 进程内读真源表；tm 读自己的副本表」），中间只有一条 HTTP 推送通道。同库只是宿主是 tako 时的部署巧合，tm 不连宿主的库。
- **postrun 同事务**仍成立：记忆表与 runs 表同 database（§9.5 实跑依据：同库跨 schema 可同事务）。
- **durable／SQLite 模式不动**：schema 空串＝无前缀，迁移函数对非 PG 直接返回。

### 5.3 tm 进程配置（env，全部有缺省或明确报错）

| env | 干什么 | 缺省 |
|---|---|---|
| `TM_HTTP_ADDR` | 监听地址 | `127.0.0.1:8907` |
| `TM_PG_DSN` | 库连接（必填，缺了启动即退） | — |
| `TM_SCHEMA` | 记忆表 schema | `tm` |
| `TM_DATA_KEY` | 副本密钥列加密（seal2 同款）；与宿主同库部署时通常填同一个值，但**读自己的 env，不读 TAKO_DATA_KEY** | 必填 |
| `TM_TRUSTED_ISSUER` / `TM_TRUSTED_SECRET` | 平台 access token 的签发方与 HS256 密钥（同库部署＝tako 的 issuer 与 `TAKO_JWT_SECRET` 同值） | 必填 |
| `TM_SERVICE_SECRET` | 推送服务 token 的验签密钥（可与上同一把） | 必填 |
| `TM_INSTANCE_AGENT_REF` 等 | 实例默认三格（解析第五跳；空＝实例默认缺失按现有语义处理） | 空 |
| `TM_REDPANDA_BROKERS` | embed 任务消费者；**不配＝不起消费者，靠对账器每 30 秒补投兜底**（内核既有语义） | 空 |
| `TM_CONSOLE_DIST` | 控制台静态文件目录 | `console/dist` |
| `TM_APMPLUS_ENDPOINT` / `TM_APMPLUS_APP_KEY` | APMPlus 导出打底；库里的部署设置优先 | 空＝不导出 |
| `TM_DEPLOY_ADMINS` | 部署管理员（平台用户 id，逗号分隔）；空＝部署设置页只读 | 空 |

旗标：`-schema`、`-migrate`（跑一次性表搬迁后退出；默认进程启动即跑迁移再起服务）。

### 5.4 宿主侧改动（就三处，别的不许碰）

1. **schema 切换**：`internal/app/memory.go` 的 `init()` 里五个硬编码 `"public"`（ApplyMemorySchema / ApplyMemoryViews / ApplyMemoryVectorSchema / ApplyMemoryEnsureSpace）改 `"tm"`（durable 的 `""` 不动）；`ComposeMemory` 的 `cfg.Schema` 填 `"tm"`；`calllog` 装配的 schema 同步切 `tm`。**`modelconfig` 的宿主表（真源）留在 public，不搬。**
2. **推送动作**：`internal/runengine/` 新文件 `tmpush.go`——保存用户三格／代配／组织 runtime-config（memoryExtract、embedding、agent 三键变化）后异步推 tm；env `TAKO_TM_BASE_URL` ＋ `TAKO_TM_SERVICE_SECRET` 都非空才启用，**没配＝行为与今天逐字节一致**；推送失败进进程内重试（1m／5m／30m 三档退避，同 memoryRetryBackoff 口径），不重试到影响请求返回；每小时全量 reconcile 兜底。
3. **换票端点**：`POST /api/auth/memory-token`（cookie 或 Bearer 已认证）→ 复用 `issueAccessToken` 签一张 **15 分钟** access token → 信封 `{"code":0,"message":"","data":{"accessToken":"…","tokenType":"Bearer","expiresIn":900}}`。契约用例 **117**（expected.json ＋ 19v6-04 ＋ contract_test.go 同批）。

## 6 契约

### 6.0 两套返回形状的边界（路径级，写死）

- **mem0 协议路径**（`/memories`、`/search`、`/reset`、`/configure*`、`/openapi.json`）：返回 **mem0 形状**——成功 `{"results":[…]}`／`{"message":"…"}`，错误 `{"detail":"…"}` ＋ HTTP 400/401/403/404。**不用 tako 信封。**
- **tm 自己的路径**（`/platform/*`、`/spaces*`、`/api/console/*`、`/healthz`）：**tako 信封** `{code,message,data}`，业务码登记 doc/40 §4（新段 **122001–122099**，与 121xxx 模型配置段相邻不重叠）。

### 6.1 mem0 协议端点（形状以 M1 实采字节为准）

下表是**从 ref-agent/mem0 源码核对的当前认识**（§7.4 表 ＋ v1 路径）；**M1 起真 mem0 实采后，路径／字段／消息文本若与本表有出入，以实采为准回填本节**，差异逐条列进交付报告——不许照本表硬写。

| 端点 | 语义（映射到内核什么） | 备注 |
|---|---|---|
| `POST /memories` | 同步抽取写库。`messages` 必填；`user_id`/`agent_id`/`run_id` 至少一个（三者可并存，分别落列）。`infer=true`（默认）走内核抽取管线；`infer=false` 把每条 message 的 content 直写为一条记忆（source=`user`，不走模型） | 返回 `{"results":[{"id","memory","event":"ADD"}]}` |
| `GET /memories` | 列表。带 `user_id`/`agent_id`/`run_id` 过滤（AND）；不带任何标识＝列**本组织全部**，仅组织主人（偏差 2）。只回 active。防御上限 500 条（偏差注记：mem0 无分页） | 每条 `id,memory,hash,metadata,created_at,updated_at`＋有则带 `user_id,agent_id,run_id,expiration_date`，**不含 score** |
| `GET /memories/{id}` | 单条 | 组织内可见即可读 |
| `PUT /memories/{id}` | **改口**：插新行（新 id）＋旧行 `superseded_by` 指新行＋历史记 event=UPDATE。**返回新 id** | 见 6.3 的第七处偏差 |
| `DELETE /memories/{id}` | 删单条（state=removed 留痕）＋删该行全部空间向量＋历史记 event=DELETE | `{"message":"Memory deleted successfully"}` |
| `DELETE /memories` | 按 `user_id`/`agent_id`/`run_id` 批量删，同上语义 | `{"message":"All relevant memories deleted"}` |
| `GET /memories/{id}/history` | 历史 | 每条 `id,memory_id,old_memory,new_memory,event,created_at,updated_at` |
| `POST /search` | 检索。query 必填；标识过滤同列表；`limit` 默认 10 上限 100。词面＋向量两路并集 RRF（偏差 6）；**没配 embedding 只走词面**（偏差 4） | 每条含 `score`（RRF 合并分） |
| `POST /reset` | 清**本组织**全部记忆＋向量＋历史（仅组织主人） | `{"message":"…"}`（以实采为准） |
| `GET /configure` / `POST /configure` / `GET /configure/providers` | 只存载体与模型名，**不存密钥**；POST 体里任何层级出现 `api_key`/`secret`/`token` 字段 → 400 | 偏差 3 |
| `/openapi.json` | tm 路由的静态 OpenAPI 描述 | — |

**新表 `tm_memory_history`**：`id, org_id, memory_id, old_memory, new_memory, event(ADD/UPDATE/DELETE), actor(请求者), created_at, updated_at`。tako 进程内路径不写这张表（它有自己的 runlog 溯源），**只有 tm 协议路径写**。

**§6.1 实采回填（2026-12-08 M1，真 mem0 = mem0ai 2.2.1 self-hosted，25 条全采，机器真源 `scripts/acceptance/expected_mem0.json`；采集脚本 `scripts/acceptance/capture_mem0_baseline.py`）**——与上表有出入处，以下列实采为准：

- **ADD 响应每条带 `actor_id`（null）与 `role`**（`"role":"user"|"assistant"`）——方案表格没有这两列；tm 从请求 messages 的 role 带上，actor_id 恒 null。
- **GET /memories/{未知id} 回 200 + `null`**，不是 404；DELETE 已删的 id 才是 404：`{"detail":"Memory with id … not found"}`。tm 照此：按 id 取行，不见/已删回 null（HTTP 200）。
- **history 条目含 `is_deleted`（false）、`actor_id`、`role`**——比方案 §7.4 的列清单多三样；event 词表实测 ADD/UPDATE（DELETE 后行没了，history 随物理删消失）。
- **DELETE 单条文案 `"Memory deleted successfully"`（无叹号）**；批量删 `"All relevant memories deleted"`；**reset 是 `"All memories reset"`**；PUT 是 `"Memory updated successfully!"`（**响应不含 id**）。
- **mem0 的 DELETE 是物理删**（删后 GET 回 null）——tm 用墓碑但 GET 同样回 null，字节一致；历史链 tm 侧有自己的 `tm_memory_history`，删除记 event=DELETE（mem0 删了行就查不到 history，这条属 tm 的增强，注进 openapi 文档）。
- **POST /memories 缺标识** → 400 `{"detail":"At least one identifier (user_id, agent_id, run_id) is required."}`；**缺 messages** → **422**（FastAPI 校验形状 `{"detail":[{type,loc,msg,input}]}`）——方案 §7.4 写「400/401/403/404」，422 是实测事实，tm 的校验路径照 422 形状回。
- **POST /search 缺过滤** → 400 `{"detail":"filters must contain at least one of: user_id, agent_id, run_id. Example: filters={'user_id': 'u1'}"}`；顶层 user_id 是兼容路径（真 mem0 打 warning 照常工作）；search 结果带 `score`（实测 0.5，mem0 内部混合分——tm 填 RRF 合并分，即偏差 6 已定语义）。
- **列表参数实测有 `top_k`（默认 1000 上限）与 `show_expired`**；序列化形状 `_serialize_memory`：`id,memory,user_id,agent_id,run_id,hash,expiration_date,metadata,created_at,updated_at`（metadata = payload 去保留键）。
- **POST /configure 真的接受密钥字段**（成功回 `{"message":"Configuration set successfully"}`，GET /configure 密钥自动 `[redacted]`）——「拒收密钥按 400」是我们偏差 3 的**有意不同**，照方案做。
- GET /configure/providers 实测 `{"llm":["openai","anthropic","gemini"],"embedder":["openai","gemini"]}`——tm 回自己的清单（openai 兼容一套），注进 openapi。

### 6.2 推送接口 `/platform/*`（tako 信封；service token）

| 端点 | 体 | 语义 |
|---|---|---|
| `POST /platform/organizations` | `{orgId, name, version}` | upsert；同 version 重推＝幂等 |
| `POST /platform/users` | `{orgId, userId, role, tokenVersion, version, deleted?}` | upsert；`deleted=true` 软删 |
| `PUT /platform/users/:userId/slots/:slot` | `{ref, baseUrl, protocol, apiKey, version}` | apiKey 明文进 body（HTTPS／内网传输），落库 seal 加密；日志与请求日志**绝不落 body** |
| `PUT /platform/orgs/:orgId/slots/:slot` | 同上 | 组织级 `agent`/`memory.extract`/`embedding` |
| `POST /platform/batch` | `{items:[…]}` | **一批上限 1000**（§13 留给施工包的数，本包拍定）；单事务分批落 |
| `POST /platform/reconcile` | 全量快照（orgs/users/userSlots/orgSlots） | 全量 upsert ＋ 快照里没有的副本行软删；「定期全量重推不产生重复」就验它 |

**版本防乱序**：每条带平台侧单调 `version`（组织级用 tenantmodel 的配置版本；用户级用真源行 `updated_at` 的 UnixNano）。tm 存 per-record version；**到达的 version < 已存 version → 不覆盖**，响应 `data:{"applied":false}`；相等＝幂等重放 `applied:true`；更大才真写。所有成功写入记 `tm_push_log`（org、target、kind、version、applied、error）。

**业务码（登记 doc/40 §4，段 122001–122099）**：`122001` 未认证、`122002` 角色不够、`122003` 版本过期忽略、`122004` 批量超上限、`122005` 体校验失败、`122006` 密钥字段混入、`122007` 空间不空拒删、`122008` 组织已存在（幂等另计不算错）、`122009` 部署设置被只读（未配 TAKO_TM_DEPLOY_ADMINS）。其余按需续登记，**同批改 doc/40**。

### 6.3 对 mem0 的**第七处**有意偏差：PUT 之后旧 id 的语义（M1 实采后收窄）

M1 实采证实：mem0 的 PUT 响应只有 `{"message":"Memory updated successfully!"}`，**不含 id**——所以响应字节 tm 可以逐字一致，偏差比原拍定的还窄：只剩**语义差**——mem0 原地改（同 id 内容变新，实采证据 `get-memory-after-put-same-id`），tm 插新行（新 id 新内容、旧 id 保留旧内容、旧行 superseded）。内核不变量 3（doc/65 §4.3）禁就地改正文，这条不动。调用方若在 PUT 后用旧 id GET：mem0 拿到新内容，tm 拿到旧内容——写进 openapi 文档与 expected_mem0.json 的 deviations（已登记 #7）。~~对外 id 是否保持不变，施工包里对着真 mem0 的返回字节定~~——已定，见上。

### 6.4 权限矩阵（token 的 role 来自副本 `tm_users.role`）

| 操作 | member | owner | service |
|---|---|---|---|
| 写／读／搜／删 `user_id=自己` | ✅ | ✅ | — |
| 写／读／搜／删别人的 user_id | 403 | ✅ | — |
| 列表不带标识（全组织） | 403 | ✅ | — |
| `/reset`、`/configure` 写 | 403 | ✅ | — |
| `/platform/*`、`/spaces*` | — | — | ✅ |
| console 五页 | 记忆／模型调用（仅自己） | 记忆／配置／请求日志／模型调用（全组织） | — |
| `/api/console/deploy-settings` 写 | 需在 `TM_DEPLOY_ADMINS` | 同左 | 同左 |

**隔离硬规则**：任何查询的 `tenant_id` 一律取自 token 的组织，**请求体里的任何字段都不能改变它**（§7.1 隔离单位是组织）。完成线第 3 条（两个组织互不可见）就验这条。

### 6.5 tm 写入行的证据时间（§14 指定本包拍定）

经 tm 协议写入的行没有 runlog，`evidence_at = tm 收到该请求的 UTC 时刻`。理由：原话就在请求里，请求时刻是「被说出」能拿到的最近实证锚点；不认请求体里自报的时间（调用方不可信，也不为 mem0 协议加私有字段——那会是第八处偏差）。tako 自己的 `/api/memory/remember` 带 `evidenceAt` 的行为不变。

### 6.6 `agent_id` / `run_id` 的存法（§13 指定本包拍定）

`memory_items` 加两列 `agent_id text`、`run_id text`（NULLable）＋ 索引 `(tenant_id, agent_id)`、`(tenant_id, run_id)`。tako 三条写路径不填（NULL），行为不变；tm 按请求落列。列表／搜索按列过滤。一次性迁移随 §M2 的 schema 搬迁同批做（AutoMigrate 加列）。

## 7 权限、并发、恢复、安全、观测

- **并发**：推送写副本用 upsert（自然键唯一约束：org id；(org,user)；(org,user,slot)；(org,slot)），同键并发推不产生重复行；版本比较在 `UPDATE … WHERE version <= ?` 一句里做，**旧版本并发晚到同样写不进去**（同 unique-index 闸的思路：条件更新本身就是闸）。副本缓存进程内、写后失效、兜底 TTL **60 秒**（§13 留给施工包的数）。
- **恢复**：tm 无状态可重启；副本数据全在库；推送丢失靠对账兜底（tako 每小时全量 reconcile）。embed 任务消费不配 broker 时靠内核对账器（既有语义）。
- **安全**：密钥只在 POST body 过网络一次，落库 seal 加密（`TM_DATA_KEY`）；**请求日志中间件绝不记 body／query／header 值**；错误日志不记密钥；模型调用日志沿用 calllog 的清洗纪律（指纹、短词、`••••`）。服务 token 与用户 token 用不同 claim 区分（`typ=service`），互不通用。
- **观测**：请求日志表（§7.6 第 1 行）字段照抄方案：method、path、status、耗时、认证方式、org、user、request id；保留 **30 天**每日清（`tm_request_logs`）。推送日志、调用日志（calllog 既有 180 天）、索引补算进度（memory_jobs 既有）各就各位——完成线第 4 条「六行逐项核对」的对照表在 §11。

## 8 里程碑（连续施工，不向用户逐拍交审；顺序是硬要求）

| # | 里程碑 | 出口判据 |
|---|---|---|
| M1 | **起真 mem0、实采字节**：python3.13 + `pip install --cert /etc/ssl/cert.pem mem0ai`（**官方 PyPI**——清华镜像无此包，2026-12-08 实测；本机还有 `~/.local/bin/uv` 可兜底装 3.12）；mem0 自托管指向本机假模型（复用 `flow_v2_fake_model.py` 的 /v1/chat/completions ＋ /v1/embeddings），存储用本机 PG 建一次性库 | `scripts/acceptance/expected_mem0.json` ＋ 路径／字段实采清单 ＋ 偏差登记（含 PUT id 结论）。**起不来：如实停在该里程碑交报告，不许手写期望冒充实采** |
| M2 | 表搬迁 `tm` schema：`memory.MoveTablesToSchema(db, "public", "tm")`（advisory lock；搬 `memory_items`/`memory_jobs`/`memory_embedding_spaces`/`model_call_logs`/`memory_vec_%`，视图重建，索引随表走；目标已存在则跳过）；`memory_items` 加 `agent_id`/`run_id` 列；宿主切 `tm`（§5.4-1）＋ 搭车项两修 | 子仓 vet＋test 全绿；宿主 vet＋test 无新增失败用例名；`assert_contract.py` 干净库 PASS/FAIL 与合并基线一致（754/0/5） |
| M3 | tm 骨架：进程、config、token 验签、信封与错误形状、请求日志中间件＋表、`/healthz` | 子仓快闸：token 有效/过期/伪签/跨组织、信封字节、请求日志不落 body |
| M4 | 副本表 ＋ `/platform/*` 推送与对账 ＋ 版本幂等 ＋ `tm_push_log` | 快闸：单条幂等、批量 1000 上限、旧版本不覆盖、reconcile 不重复、密钥落库已 seal |
| M5 | mem0 协议端点（按 M1 实采形状）＋ history ＋ reset ＋ configure ＋ openapi ＋ 证据时间 ＋ RRF 检索接线 | 快闸逐端点字节对照 expected_mem0.json 的形状断言＋六＋一处偏差各有用例 |
| M6 | tako 推送动作 ＋ 换票端点（契约 **117** 三处同批：contract_test / expected.json / 19v6-04） | 宿主 vet＋test 绿；未配 `TAKO_TM_BASE_URL` 时行为与今天逐字节一致（快闸钉住） |
| M7 | 控制台五页 ＋ `/api/console/*` ＋ 免登录（`#token=` fragment ＋ 粘贴兜底） | `console/` `npm run typecheck` ＋ `npm run build` 绿；**没有模型设置页**（快闸：路由表断言） |
| M8 | APMPlus 导出 `otelx/` ＋ 部署设置热生效（改库配置 → 重建 exporter，不重启） | 快闸：改配置后 exporter endpoint 变更可观测；AppKey 落库已 seal |
| M9 | 活体（§10）＋ 完成线逐条 ＋ 交付证据汇总 | §12 全绿 |

## 9 与既有行为的兼容（必须保持）

- **没配 `TAKO_TM_BASE_URL` 的部署**：tako 行为与本包开工前逐字节一致（无推送、无额外端点副作用；换票端点是新增路径，不影响既有用例）。
- **契约字节零变化**：既有 754 条断言一条不许掉（M2 后重跑对照）；本包新增只有用例 117 与 doc/40 新码段。
- **durable／SQLite**：无 schema、无 tm、无推送——全部照旧。
- **七步抽取、预算、裁决判据、向量臂收口**：一字不动（tm 复用，不复制）。

## 10 活体（隔离环境；起前 `lsof` 查端口，不许动 8901／8943／6390）

`scripts/acceptance/tm_pack2_live.sh`（参数化 `TAKO_BASE`/`TM_BASE`/`TAKO_PG_DSN`/`TAKO_PSQL`/`TAKO_WS_ROOT`），一个隔离 PG 库、tako（8957–8999 空闲口）＋ tm（另一空闲口）＋ 假模型两口＋ 独立 Redis db。五场：

1. **推送链路**：tako 改一格 → tm 副本三秒内可见（查 tm_user_slots 与解析生效视图）；断 tm 进程改一格 → tako 照常工作、tm 恢复后 reconcile 补齐；全量重推两遍副本行数不变。
2. **mem0 全流程**：平台 token 走 增→列→搜→改→删→历史；**形状对照 expected_mem0.json**；六＋一处偏差各有专门断言；没配 embedding 的调用者 search 只走词面。
3. **双组织隔离**：A 组织 token 打 B 组织的任何 user_id / 列表 / search / 配置 → 一律 403/404，字节不泄露存在性。
4. **控制台**：tako 换票 → 控制台 fragment 免登录 → 搜／删记忆成功；请求日志页、模型调用页有数据（§7.6 六行逐项核对表）；**无模型设置页**。
5. **APMPlus 热改**：部署设置页换 AppKey → 不重启 → 新请求日志出现在 APMPlus（复用 `.env` 的真 AppKey）。

## 11 测试与机器验收

**子仓快闸**（`tm/*_test.go`，httptest，不打真模型）：token 五态、信封字节、请求日志不落 body、推送四条（幂等／批量上限／版本防乱序／reconcile）、副本密钥已 seal、mem0 各端点形状、PUT 产生新 id＋历史 UPDATE、reset 只清本组织、configure 拒密钥、隔离矩阵逐格、console 五口角色门、部署设置热生效、迁移函数幂等（public→tm 两遍结果一致）。搭车项：`registerEmbedJobsForWrite` 过滤 layer 两态、calllog 失败行落库（复现后修）。

**宿主**：`go vet ./internal/runengine` ＋ `go test -count=1 ./internal/runengine`（失败用例名要拿到；既有间歇红 `TestFlowAcceptanceSelfProcessWaitsForExactRelease` 按既有问题记）；契约 117 三处同批；`assert_contract.py` 干净库与合并基线 754/0/5 对照。

**检查脚本**：`check-master-plan` / `check-expected` / `check-package-boundaries` 全绿；`check-doc-layout` 不得出现**新增**红。

## 12 完成线（doc/109 §11 第二包六条，逐条对应证据）

| # | 完成线（方案原文） | 证据 |
|---|---|---|
| 1 | tako 改一格 → tm 副本跟着变 → tm 用上新模型；批量导入一千条结果幂等；旧版本后到不覆盖；定期全量重推不重复 | 活体场 1 ＋ 快闸四条 |
| 2 | mem0 客户端带平台 token 走完 增→列→搜→改→删→历史；返回字节与 expected_mem0.json 一致；六处偏差有专门用例 | 活体场 2（第七处偏差 6.3 一并） |
| 3 | 两个组织：A 用任何端点、任何 user_id 都读不到 B | 活体场 3 |
| 4 | 控制台：tako 登录后免登录打开，能搜能删；没有模型设置页；请求日志页和模型调用页有数据（§7.6 六行逐项核对） | 活体场 4 ＋ 六行对照表 |
| 5 | 前端 `npm run typecheck`、`npm run build` 绿 | console/ 两命令输出 |
| 6 | APMPlus 端点与 AppKey 在部署设置页改完后不重启，新日志出现在 APMPlus | 活体场 5 |

**§7.6 六行 → 本包落点对照**：①HTTP 请求日志＝`tm_request_logs`（30 天）；②模型调用＝`model_call_logs` 既有（tm 的抽取／向量化走同一内核口）；③记忆变更＝`tm_memory_history`；④配置推送＝`tm_push_log`；⑤索引与补算＝`memory_jobs` 既有＋console 配置页读进度；⑥错误带请求号＝结构化日志。⑥「错误」与 ② 的 APMPlus 出口＝`otelx/`。

## 13 禁止事项

- 不 commit、不 push、不 deploy；新 worktree 里也叠不起别人的未提交改动——开工先 `git status` 记基线。
- 不许 `git checkout` / `restore` / `stash` / `revert` / `reset`。
- **不许手写 mem0 期望字节冒充实采**（M1 是硬前置）；实采与源码冲突时以实采为准并如实报告。
- 绝不调 `DELETE /api/dev/reset`；不碰 `tako`/`tako_cookie`/`tako_mem109` 三个库。
- **脱敏纪律**：不跑未过滤的 `ps`（用 `lsof -nP -iTCP:<port> -sTCP:LISTEN` 或窄 `pgrep`）；不打印任何密钥值；`.env` 值用 `set -a; . .env; set +a` 走环境；假模型的假 key 除外。
- 不动 doc/72/74/75/76；文档同步归主 Agent（§14），开发模型不许改 doc/。
- 不许悄悄降级：活体达不到如实写「未达成」＋原文与日志。

## 14 交付证据（缺一项不算完成）

1. 两仓（父仓新 worktree ＋ 子仓）开工与交付各一次 `git status --short` ＋ `git diff --stat`，逐项对比。
2. M1 的实采记录：mem0 起服命令（脱敏）、采样请求与真实返回字节样本（每组端点至少一条原文）、路径／字段实采清单、偏差登记（七处）。
3. 子仓 `go vet ./...` ＋ `go test -count=1 ./...`；宿主 vet ＋ test（失败用例名）；`assert_contract.py` 数字与 754/0/5 对照。
4. 每条新增快闸的**变异验证记录**（改哪行 → 哪条红 → 还原后 sha256 一致），至少覆盖：版本防乱序、批量上限、隔离一格、请求日志不落 body、PUT 新 id、部署设置热生效、layer 过滤。
5. 活体五场的真实结论与证据（响应原文、库终态、页面截图或 curl 证据）。
6. console `npm run typecheck` ＋ `npm run build` 输出。
7. 与本包不一致之处逐条列出（含 M1 实采对本包 §6.1 的所有回填）。

## 15 文档同步（主 Agent 同批做，不在施工范围）

doc/109（§7.3 路径与业务码落地实况、§7.4 偏差表加第七处、§12.2/§12.3 第二包落点、§11 第二包完成线核对表）、doc/40 §4（122 段）、契约 117（expected.json ＋ 19v6-04 ＋ contract_test 同批）、doc/16 头注基线、doc/README 最后核对、doc/110 第 5 步状态行。收尾跑 `check-master-plan.sh` ＋ `check-doc-layout.sh`。

## 16 与方案文本的两处对齐（请用户点头时一并确认）

1. **实体页归第三包**（§3 非目标的裁决理由）。
2. **PUT 返回新 id 作第七处偏差**（§6.3 的裁决理由）。
3. **搭车项两个缺陷修复**（§3 末尾；不想要就划掉，其余范围不变）。
