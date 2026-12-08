> 性质：**施工记录（已冻结，不再更新）**——当前状态以同目录 [README.md](README.md)、[doc/109](../../109-记忆独立产品与模型配置.md) §12.5 与代码为准。
> 结果：**已落地并通过全部活体验收，2026-12-08 合并入 main**（施工期关键取舍：D1 升级为全仓统一迁 `milvus/client/v2 v2.6.5`；装配④词面采独立共享 collection `memory_lexical`，避免与 §9.3.1 离开 active 物理删向量冲突；活体驱动修复 4 个真 bug 并全部回补快闸）。
> 未做项：无（本包范围 R1–R3 全量落地；第四包 LLM 网关另立施工包）。

---

# 109 第三包施工包：其余三种载体 ＋ `/entities` ＋ 控制台实体页 ＋ 组织两格独立表

> 性质：**施工包（待用户点头；点头前不动代码）**
> 日期：2026-12-08
> 方案真源：[doc/109](../../doc/109-记忆独立产品与模型配置.md)（§5.4、§7.4、§9.1–§9.3、§11 第三包、§12.2）、[doc/110](../../doc/110-记忆线施工路线图.md) §5
> 工作面：`yk-tako-eino/` 与子仓 `yk-tako-eino/third_party/yk-tako-mem/`
> 分支：**不直接落 main**，另起分支 ＋ 独立 worktree（分支名开工时定；基线＝main `b5df59c`）
> push 冻结（第一包起的规矩）

---

## 0. 一句话

让记忆检索的**向量臂**和**词面臂**各自能落到 PG 之外（Milvus、ES），由 tm 的启动配置切换成四种装配之一；同时补上 mem0 协议里还没做的三个端点和控制台实体页；并把组织级的两格模型配置从运行时配置的 JSON 搬进独立表。

---

## 1. 背景：一场会真实发生的戏

某个部署里已经有一套 Zilliz Cloud 和一套自建 ES（对话检索在用）。运维不想让记忆产品再依赖 PG 的两个检索扩展，或者反过来——想让它跟对话检索共用同一套检索设施，省一套运维。于是他在 tm 的部署配置里把「载体」从「PG 单库」切成「ES ＋ Milvus」或「纯 Milvus」，然后一个 mem0 客户端照常增、列、搜、改、删。

今天这一场跑不起来，断在四处：

1. **写不进去**：tm 的向量臂只有一份 PG 实现（`PGVectorIndex`，[memory_vector.go:460](../../yk-tako-eino/third_party/yk-tako-mem/memory/memory_vector.go#L460)），子仓里 Milvus 字样 0 处。
2. **搜不出来**：词面臂是写死的 pg_search SQL（[memory_search.go:100](../../yk-tako-eino/third_party/yk-tako-mem/memory/memory_search.go#L100) 的 `bm25MemorySQL`），没有可以替换的接口；连启动期的索引建立都硬要求 pg_search 已预加载（[memory_store.go:817](../../yk-tako-eino/third_party/yk-tako-mem/memory/memory_store.go#L817) 缺了就报错）。
3. **看不见的那一半会错**：两路检索的可见性谓词今天是同一份 **SQL 片段**（[memory_vector_search.go:65](../../yk-tako-eino/third_party/yk-tako-mem/memory/memory_vector_search.go#L65)），Milvus 只认自己的布尔表达式、ES 只认 bool filter。搬过去时各写一套，就会复发那句注释警告过的病：「向量看得见、词面看不见」。
4. **纯 Milvus 那一档没有客户端支持**：仓库锁的 `milvus-sdk-go/v2` 停在 v2.4.2，**连 `Function` 类型都没有**（本机模块缓存 grep 全空）；而纯 Milvus 的词面检索要的是稀疏向量加 BM25 函数。新客户端在另一个模块路径 `github.com/milvus-io/milvus/client/v2`（最新 v2.6.5），带 `entity.FunctionTypeBM25`。

另外两件与载体无关、但同属本包的事：

5. **组织格改了不推给 tm**：`TmPushOrgSlotsFromRuntime`（[tmpush.go:419](../../yk-tako-eino/internal/runengine/tmpush.go#L419)）**全仓没有生产调用方**——只有定义和测试里的注释。管理员在运行时配置页改组织级的 `memoryExtract`／`embedding`，tm 当场收不到；等每小时对账，而对账按已知边界「条目 version=1、只插不更」，**改已有的一格等于永远不生效**。
6. **mem0 协议还缺三个端点**：`GET /entities`、`DELETE /entities/{type}/{id}`、`POST /generate-instructions` 在 tm 里零实现（Go/Vue/TS/JSON 全仓 grep 零命中），控制台也没有实体页。

---

## 2. 范围与非目标

### 2.1 范围

| # | 内容 | 落点 |
|---|---|---|
| R1 | 四种装配可切换：① PG 单库（现状）② pg_search ＋ Milvus ③ ES ＋ Milvus ④ 纯 Milvus（稀疏 BM25 ＋ 稠密） | 子仓 `memory/` 新增两个索引实现 ＋ `tm/` 装配配置 |
| R2 | mem0 协议三个端点 ＋ 控制台实体页 | 子仓 `tm/mem0.go`、`tm/consoleapi.go`、`console/src/App.vue` |
| R3 | 组织两格（`memory.extract`／`embedding`）落独立表 ＋ 存量迁移 ＋ 读写换表 ＋ 即时推送挂上 | 子仓 `modelconfig/`、宿主 `internal/runengine/` |

### 2.2 非目标（不许顺手做）

- 不做 LLM 网关与代配配额（第四包）。
- 不开 `halfvec`（2026-12-08 已拍维持不开）。
- 不动第二包已验收的 mem0 协议端点形状（25 条实采必须继续逐字绿）。
- 不改 `memory_items` 的表结构（真源不动，动的只有派生索引与配置真源）。
- 不改抽取器、召回块渲染、RRF 合并口径（k=60）、缺向量标注（D 块）。
- 不动 `doc/72/74/75/76`。
- 宿主 `internal/dialogue` 的 Milvus 客户端**不换**（见 D1）。

---

## 3. 已拍与待点头

### 3.1 已拍（来源：doc/109 ＋ 用户 2026-12-08）

- 四种装配都做，装配由**启动配置**切换（doc/109 §11 第三包完成线 1；用户 2026-12-08「做」）。
- 组织两格落独立表，迁移在本包做（doc/109 §5.4「迁移放第三包开工时做」；doc/110 §5 第三包清单）。
- 页面与接口形状不变：`memoryExtract`／`embedding` 两个 JSON 键退化为读写视图的映射（doc/109 §10 注记）。
- 一个索引空间一个存放处；建的时候维度和索引一起定；换模型＝加空间、补算、切换（doc/109 §9.2）。
- 词法臂二选一、向量臂二选一，正常查询不叠加不互备（doc/84 规矩，doc/109 §9.1 引用）。

### 3.2 待你点头的六处（推荐已给，点头后写进「已拍」）

| # | 决定 | 推荐 | 不这么做会怎样 |
|---|---|---|---|
| D1 | Milvus 客户端怎么引 | **只在子仓引 `github.com/milvus-io/milvus/client/v2`（v2.6.5）**；宿主 `internal/dialogue` 继续用 `milvus-sdk-go/v2 v2.4.2` | doc/109 §9.2 写的「升 SDK 会连带动对话检索」只在**宿主模块内**升才成立；子仓是独立 Go 模块，两条模块路径可以共存。不这么做就要改 `internal/dialogue` ＋ `cmd/tako-dialogue-eval`，并重跑对话检索全部活体 |
| D2 | 可见性谓词怎么跨后端 | 把 `memoryVisibilityClause` 改成**结构化 Filter**，各后端各自渲染（PG 的渲染结果必须与今天逐字节相同，附对照测试） | SQL 片段没法直接喂给 Milvus／ES；各写一套就会复发「向量看得见、词面看不见」 |
| D3 | 派生索引里存不存过滤用的标量列 | **存**：`tenant_id`、`scope`、`user_id`、`workspace`、`state`、`expires_at`、`valid_from`、`created_at`、`left_active_at` | 不存就只能「取全局 top-K 再回 PG 过滤」，那正是 doc/109 §11.1 第 6 条实测过的坑（可见范围里明明有近邻，向量那一路却返回 0 条）。对话检索已经这么做了（`dialogue_milvus.go` 的标量过滤） |
| D4 | 组织格即时推送 | **本包修**：在保存运行时配置的路径上挂 `TmPushOrgSlotsFromRuntime`，并把对账与即时推两处读法都改成读新表 | 不修就是第 1 节第 5 条那个洞：组织格改了永远不生效 |
| D5 | 组织格换表后的版本口径 | 用**表行的 `version` 列**（与用户格同构），不再用 runtime-config 原文哈希（今天在 [modelconfig_host.go:74](../../yk-tako-eino/internal/runengine/modelconfig_host.go#L74)） | 哈希口径在换表后没有对应物；缓存键会跟着 JSON 里任何无关改动一起失效 |
| D6 | `as_of` 现实回放与 `include_history` 在非 PG 词面下的口径 | **都能在索引侧做**：标量列已含 `state`／`left_active_at`／`valid_from`／`expires_at`，够渲染 as_of 谓词；`include_history` 的替代链遍历仍回 PG（那是真源的关系） | 若只做 active 检索，装配 ③④ 的 `as_of` 会与 ① 行为不同，同一套验收在四种装配下就不可能都绿 |

---

## 4. 现有接缝（全部实读，带行号）

### 4.1 向量臂（已经是可换接口）

- 接口 `VectorIndex`：[memory_vector.go:173](../../yk-tako-eino/third_party/yk-tako-mem/memory/memory_vector.go#L173)——`EnsureSpace` / `Put` / `Delete` / `Search`。
- 唯一实现 `PGVectorIndex`：[memory_vector.go:460](../../yk-tako-eino/third_party/yk-tako-mem/memory/memory_vector.go#L460)；`Search` 的分数口径是 **`1 - 余弦距离`**（[memory_vector.go:601](../../yk-tako-eino/third_party/yk-tako-mem/memory/memory_vector.go#L601)），JOIN `recall_items` 视图取可见性，查询包在事务里并 `SET LOCAL` 两个 HNSW 参数。
- 注入点：`Deps.Index`（[memory_deps.go:146](../../yk-tako-eino/third_party/yk-tako-mem/memory/memory_deps.go#L146)，nil＝纯词面）；tm 侧写死装配 ①：[tm/kernel.go:104](../../yk-tako-eino/third_party/yk-tako-mem/tm/kernel.go#L104)。
- 空间登记表 `memory_embedding_spaces`（`TableName` / `IndexKind` 列，`IndexKind` 现值 `hnsw`）；空间表名 `memory_vec_<16 位十六进制>`；空间数上限 `TAKO_MEMORY_MAX_SPACES` 默认 64（[memory_vector.go:42](../../yk-tako-eino/third_party/yk-tako-mem/memory/memory_vector.go#L42)）。
- 检索入口 `memorySearchRows`（[memory_vector_search.go:102](../../yk-tako-eino/third_party/yk-tako-mem/memory/memory_vector_search.go#L102)）：词面一路取整行，向量一路取 `id + score` 后用 `memoryRowsByIDs` 回 PG 取整行（[memory_vector_search.go:323](../../yk-tako-eino/third_party/yk-tako-mem/memory/memory_vector_search.go#L323)），再 `mergeSearchRows` 按 RRF 合并。
- 缺向量计数 `noteVectorGap`（[memory_vector_search.go:356](../../yk-tako-eino/third_party/yk-tako-mem/memory/memory_vector_search.go#L356)）：**直接用 SQL 查空间表**（`m.id NOT IN (SELECT memory_item_id FROM memory_vec_…)`）——换装配后这句不成立，必须抽象。

### 4.2 词面臂（写死，无接口）

- `bm25MemoryRows`（[memory_search.go:75](../../yk-tako-eino/third_party/yk-tako-mem/memory/memory_search.go#L75)）→ `bm25MemorySQL`（[memory_search.go:100](../../yk-tako-eino/third_party/yk-tako-mem/memory/memory_search.go#L100)）：`paradedb.score` ＋ `@@@ paradedb.boolean` ＋ `paradedb.tokenize`（`chinese_lindera`），查 `recall_items` 视图，排序 `score DESC, fact_at DESC, id DESC`。
- 索引建立 `EnsureMemoryIndexes`（[memory_store.go:785](../../yk-tako-eino/third_party/yk-tako-mem/memory/memory_store.go#L785)）：`USING paradedb (id, content)`，并且**缺 pg_search 预加载／扩展就返回错误**。调用点：tm 的 [cmd/tm/main.go:62](../../yk-tako-eino/third_party/yk-tako-mem/cmd/tm/main.go#L62)（失败只 log）、宿主的 [internal/app/memory.go:115](../../yk-tako-eino/internal/app/memory.go#L115)（施工时必须读清两处的失败处理）。

### 4.3 可见性谓词

`memoryVisibilityClause`（[memory_vector_search.go:65](../../yk-tako-eino/third_party/yk-tako-mem/memory/memory_vector_search.go#L65)）返回 `(SQL 片段, 参数)`，表别名 `m`，条件含 `tenant_id` / `scope` / `user_id` / `workspace` / `expires_at` / `now()` / `state`，`as_of` 模式再加 `valid_from` / `created_at` / `left_active_at`。**两路共用这一份**是刻意立的规矩。

### 4.4 tm 的配置与控制台

- 配置全来自环境变量（[tm/config.go:60](../../yk-tako-eino/third_party/yk-tako-mem/tm/config.go#L60)）：`TM_HTTP_ADDR`、`TM_PG_DSN`、`TM_SCHEMA`、`TM_DATA_KEY`、`TM_TRUSTED_*`、`TM_SERVICE_SECRET`、`TM_CONSOLE_DIST`、`TM_APMPLUS_*`、`TM_REDPANDA_BROKERS`、`TM_DEPLOY_ADMINS`、`TM_INSTANCE_{AGENT,EXTRACT,EMBEDDING}_{REF,BASE_URL,API_KEY}`。**没有任何载体／装配字段**。
- 部署设置（可在控制台改、落库 `tm_deploy_settings`）只有四个键：`apmEndpoint` / `apmAppKey` / `logExportOn` / `metricExportOn`（[tm/deploy.go:79](../../yk-tako-eino/third_party/yk-tako-mem/tm/deploy.go#L79)）。**装配不做成运行时可改**——它决定进程连哪些外部服务，只能是启动配置。
- 控制台是**单文件 `App.vue` ＋ tab 切换**（无 vue-router，tab 词表 `memories | config | requests | calls | deploy`）；`config-overview` 返回体里 carrier 是硬编码字符串 `"pgvector + pg_search（装配①）"`（[tm/consoleapi.go:115](../../yk-tako-eino/third_party/yk-tako-mem/tm/consoleapi.go#L115)）。
- mem0 端点已实现 12 个（`/memories` 增列单条改删批量删、`/memories/{id}/history`、`/search`、`/reset`、`/configure` 读写、`/configure/providers`、`/openapi.json`）；三个缺的端点连 openapi 的 paths 里都没有。

### 4.5 组织两格（真源在 JSON）

- 用户级表 `model_slot_settings`（[modelconfig/store.go:55](../../yk-tako-eino/third_party/yk-tako-mem/modelconfig/store.go#L55)）：复合主键 `(tenant_id, user_id, slot)`，列 `ref / base_url / protocol / api_key_sealed / key_fp / updated_by / version / created_at / updated_at`；只靠 GORM `AutoMigrate` 建表；密钥 `seal2`（`TAKO_DATA_KEY`）。
- 写：`PUT /api/tenants/:id/runtime-config` → [product_api.go:1500](../../yk-tako-eino/internal/runengine/product_api.go#L1500)，`orgSlotFromPatch` 三态（缺席／null／对象）→ `sealSecret` → 整串 JSON 落 `tenant_settings.config`；保存后只调 `slots.OrgChanged`（[product_api.go:1547](../../yk-tako-eino/internal/runengine/product_api.go#L1547)）——**没有调推送**。
- 读：`hostOrgSource.LookupOrgSlot`（[modelconfig_host.go:69](../../yk-tako-eino/internal/runengine/modelconfig_host.go#L69)）从 JSON 取两格并解封；`version` 取 `configVersion(raw)`。
- 对账快照：[tmpush.go:238](../../yk-tako-eino/internal/runengine/tmpush.go#L238)（用户格一条 SELECT；组织两格是「读 JSON ＋ 解封」）。即时推：[tmpush.go:419](../../yk-tako-eino/internal/runengine/tmpush.go#L419)，同一读法。组织 `agent` 格两处都不推（它同时是 run 的默认模型，不进记忆的格表）。
- 旁路读 `cfg.Embedding`：[memory_vector_host.go:159](../../yk-tako-eino/internal/runengine/memory_vector_host.go#L159)（`TenantEmbeddingSpaces`）。
- 字节序契约测试：[contract_test.go:1663](../../yk-tako-eino/internal/runengine/contract_test.go#L1663)（钉住 `…"memoryExtract":{…},"embedding":null`）——**接口形状不变，这条必须继续绿**。

### 4.6 可借鉴的先例

- Milvus 稠密 ＋ 标量过滤：`internal/dialogue/dialogue_milvus.go`（collection 创建时维度写死、`DescribeCollection` 比对维度不符即永久错误、冷启动重试 2 次）。
- ES BM25：`internal/dialogue/dialogue_es.go`（标准库 HTTP ＋ Basic auth，不引第三方库）。
- Milvus 体检小工具：`cmd/tako-dialogue-eval/main.go`——头注记着 **Zilliz v2 REST 对 describe/query/drop 回 403，只有 has/list 可用**（所以别走 REST）。
- 表搬迁（幂等 ＋ advisory lock）：`memory/schema.go:193` 的 `MigrateTablesToSchema`；数据级幂等搬迁：`internal/runengine/memory_migrate.go:383` 的 `appendTeamInstructions`。

---

## 5. 阶段 0：探针（先做，产出证据文件；没有证据不许进 M1）

探针只读或只动自己造的对象；每条产出写进 `tmp/109-第三包/阶段0-*.md`，贴**原始输出**（不许只写结论）。

| # | 探针 | 要回答什么 | 产出 |
|---|---|---|---|
| P1 | 用 `milvus/client/v2 v2.6.5` 对**真 Zilliz** 建一个 collection：`id`(VarChar 主键) ＋ `text`(VarChar，开 analyzer) ＋ `sparse`(SparseVector) ＋ `dense`(FloatVector，维度取假模型或 8 维) ＋ 第 3 节 D3 的九个标量列；`WithFunction(... FunctionTypeBM25)`；建 `index.NewAutoIndex(entity.BM25)` 与稠密索引；写入 20 行；各跑一次全文检索、稠密检索、带标量过滤的稠密检索 | 服务端**真的**支持 BM25 函数吗；稠密 COSINE 的 score 与 PG 的 `1 - 余弦距离` 是不是同一个数（阈值 0.1 靠它）；标量过滤表达式能不能表达 `as_of` 那三个时间条件 | `阶段0-P1-milvus-bm25.md`（建表语句、写入、三个查询的原始返回、清理结果） |
| P2 | 在同一个 Zilliz 上反复建 collection 直到失败，记录上限与报错原文；结束后**只删自己建的** | 一实例能开几个 collection；`TAKO_MEMORY_MAX_SPACES` 默认 64 在 Milvus 装配下要不要改、超限怎么报错 | `阶段0-P2-collection上限.md` |
| P3 | 子仓 `go.mod` 加 `github.com/milvus-io/milvus/client/v2 v2.6.5`，宿主 `go mod tidy` 后 `go build ./cmd/yktako` ＋ `go vet ./internal/runengine` | 两条 Milvus 模块路径能不能在同一构建里共存（D1 的前提） | `阶段0-P3-双客户端共存.md` |
| P4 | 实跑复现第 1 节第 5 条：改组织级 `embedding` 格 → 立刻查 tm 副本 → 等一次对账 → 再查 | 即时推送缺失是不是真的；对账「只插不更」在改已有格时到底会不会生效 | `阶段0-P4-组织格推送缺口.md`（两次查询的原始结果） |
| P5 | 起真 mem0ai 2.2.1（第二包那套自托管），实采 `GET /entities`、`DELETE /entities/{type}/{id}`、`POST /generate-instructions` 三个端点的请求与响应字节，含错误情形（不存在的 type／id、无权限、空结果） | 这三个端点的**真实形状**（机器真源，不手写期望） | `阶段0-P5-mem0三端实采.md` ＋ 追加进 `scripts/acceptance/expected_mem0.json` |
| P6 | 读 `internal/app/memory.go:115` 与 `cmd/tm/main.go:62` 两处 `EnsureMemoryIndexes` 的失败处理；确认 `shared_preload_libraries` 在开发库的现值 | 装配 ③④ 下这两处要改成什么行为（缺 pg_search 不该再是错误） | `阶段0-P6-索引建立调用点.md` |

---

## 6. 施工步骤

每一步写清四问：**做什么／不做的后果／输入从哪来／输出到哪去**。

### M1 内核抽象：结构化可见性谓词（D2）

- **做什么**：把 `memoryVisibilityClause` 拆成「结构化 `VisibilityFilter`」＋「PG 渲染器」。`VisibilityFilter` 字段：`TenantID`、`UserID`、`WorkspaceID`、`Mode`（active／as_of）、`AsOf`。PG 渲染器产出的 SQL 片段与参数**必须与今天逐字节相同**（附对照测试：同一组输入，新旧两条路径的字符串与参数逐项相等）。
- **不做的后果**：Milvus／ES 侧没有可用的过滤表达，只能各写一套，两路可见性口径分叉。
- **输入**：`memoryVisibilityClause` 今天的实现（4.3 节）与它的 4 个调用点（`bm25MemoryRows`、`vectorCandidates`、`memoryRowsByIDs`、`noteVectorGap`）。
- **输出**：`memory_visibility.go`（Filter ＋ PG 渲染器 ＋ 对照测试）；其余后端的渲染器在 M3／M4／M5 各自补。

### M2 词面臂接口化（D6）

- **做什么**：新增 `LexicalIndex` 接口：`Search(ctx, query string, f VisibilityFilter, limit int) ([]LexicalHit, error)`，`LexicalHit{ID string, Score float64}`。PG 实现 `PGLexicalIndex`：内部仍用今天的 `bm25MemorySQL` 形状取 `id + score`，再统一走 `memoryRowsByIDs` 回查整行；回查后按 `score DESC, fact_at DESC, id DESC` 重排（与今天 SQL 的排序键同款）。`Deps` 增加 `Lexical LexicalIndex`（nil＝退回今天的直连 SQL，行为不变）。
- **不做的后果**：词面臂换不掉，ES／Milvus 稀疏两档都做不了。
- **输入**：4.2 节的 `bm25MemoryRows`／`bm25MemorySQL`；4.1 节的回查与合并入口。
- **输出**：`memory_lexical.go`（接口 ＋ PG 实现 ＋ 对照测试：同一批数据，接口路径与直连路径的返回行、顺序、score 逐项相等）。**装配 ① 的响应字节一个都不许变。**

### M3 向量臂：Milvus 实现（装配 ②③）

- **做什么**：`MilvusVectorIndex` 实现 `VectorIndex` 四个方法。空间＝collection（名 `memory_vec_<空间号>`，与 PG 表名同款）；`EnsureSpace` 建 collection ＋ 稠密索引 ＋ 标量列，幂等；维度不符 → `ErrSpaceDimMismatch`；空间数到上限 → 复用内核已有的 `ErrTooManySpaces`（[memory_vector.go:411](../../yk-tako-eino/third_party/yk-tako-mem/memory/memory_vector.go#L411)），上限由 `MaxSpaces()` 给（`TAKO_MEMORY_MAX_SPACES`，Milvus 装配下的默认值按 P2 实测定）。`Put`／`Delete` 幂等。`Search` 用 COSINE ＋ 标量 expr 过滤，score 口径与 PG 一致（P1 已核），阈值同 `memoryVectorThreshold`。登记表 `TableName` 存 collection 名，`IndexKind` 存 Milvus 的索引类型。
- **不做的后果**：装配 ②③ 做不出来。
- **输入**：M1 的 `VisibilityFilter`（渲染成 Milvus expr）、4.1 节的接口与登记表、P1 的实跑结论。
- **输出**：`memory_vector_milvus.go` ＋ 单测（用 P1 建的测试 collection 或跳过并登记原因）。

### M4 向量臂补齐：缺向量计数抽象

- **做什么**：给 `VectorIndex` 加 `Missing(ctx, spaceID string, ids []string) ([]string, error)`（这些 id 里哪些在索引里没有）。PG 实现用现有 `NOT IN` 语义；Milvus 用 `id in [...]` 查询。`noteVectorGap` 改成：PG 侧按可见性分批列出 active 的 id（每批 1000）→ 问索引 → 数缺口。分批上限与总上限写死并在超限时如实标注（不许静默少算）。
- **不做的后果**：换装配后「有 N 条记忆还没算好向量」这句标注会错或直接报错。
- **输入**：4.1 节 `noteVectorGap` 今天的样子。
- **输出**：接口扩一个方法 ＋ 两份实现 ＋ 回归测试（钉住两态：全有／缺 N 条）。

### M5 词面臂：ES 实现（装配 ③）与 Milvus 稀疏实现（装配 ④）

- **做什么**：`ESLexicalIndex`（标准库 HTTP ＋ Basic auth，照 `dialogue_es.go`；索引名 `TM_ES_INDEX`；mapping 含 `content` 与九个标量列；查询＝bool filter ＋ match，按 BM25 分排序）与 `MilvusLexicalIndex`（同一 collection 里 `text` 字段开 analyzer ＋ `sparse` 字段 ＋ `FunctionTypeBM25` ＋ `index.NewAutoIndex(entity.BM25)`）。两者都只回 `id + score`，整行回 PG 取。
- **不做的后果**：装配 ③ 缺词面臂；装配 ④ 做不出来。
- **输入**：M1 的 Filter、M2 的接口、P1 的实跑结论、P5 之外无依赖。
- **输出**：两份实现 ＋ 单测。

### M6 派生索引同步（词面臂新增；向量臂沿用）

- **做什么**：记忆行的新增／替代／删除／状态变化，要同步到 ES／Milvus 的**词面**索引（今天 PG 装配靠同库自动同步，不需要这一层）。做法与 `memory_vector_jobs` 同构：写事务里登记一条 lexical 任务 → worker 消费 → 幂等写／删 → 失败重试 ＋ 补算任务兜底。向量臂的同步路径一个字不改（接口没变）。
- **不做的后果**：装配 ③④ 下词面索引会陈旧——搜到的 id 回 PG 一查发现已作废，或者新写的记忆搜不到。
- **输入**：`memory_vector_jobs.go` 的既有任务模型（租约、`claim_epoch`、重试）。
- **输出**：`memory_lexical_jobs.go` ＋ 回归测试（写一条 → 索引里有；删一条 → 索引里没；任务失败 → 重试后补上）。

### M7 tm 装配配置与启动行为

- **做什么**：`TM_CARRIER` 取值 `pg`（默认）／`pg-milvus`／`es-milvus`／`milvus`；新增连接参数 `TM_MILVUS_URI`／`TM_MILVUS_TOKEN`／`TM_MILVUS_DB`／`TM_MILVUS_USE_TLS`、`TM_ES_URL`／`TM_ES_USERNAME`／`TM_ES_PASSWORD`／`TM_ES_INDEX`（命名照宿主 `TAKO_*` 加 `TM_` 前缀）。`tm/kernel.go` 按装配注入 `Deps.Index` 与 `Deps.Lexical`；装配非 PG 词面时，`EnsureMemoryIndexes` 不再建 paradedb 索引、也不再因为缺 pg_search 而报错（P6 已核两处调用点）。`config-overview` 的 `carrier` 字段返回真实装配值，不再是硬编码字符串。非法装配值 → 启动即报错退出（不许静默回落 `pg`）。
- **不做的后果**：装配切不动；或者切了之后 tm 因为缺 pg_search 起不来／起得来但词面索引没建。
- **输入**：4.4 节的配置与装配点。
- **输出**：`tm/config.go` ＋ `tm/kernel.go` ＋ `memory_store.go` 的装配感知 ＋ 控制台 `config-overview` 的真实值。

### M8 mem0 三端点 ＋ 控制台实体页（R2）

- **做什么**：按 P5 的实采字节实现 `GET /entities`（列出有记忆的 `user`／`agent`／`run` 及条数，本组织内）、`DELETE /entities/{type}/{id}`（本组织内，只删本组织的）、`POST /generate-instructions`；三者的请求／响应字节进 `expected_mem0.json` 与 `tm/openapi.go` 的 paths。控制台加一个「实体」tab（沿用单文件 tab 形态，不引 vue-router）：列表、条数、删除。
- **不做的后果**：mem0 客户端的实体管理与指令生成两个能力缺失；控制台看不到实体。
- **输入**：P5 的实采真源；第二包已实现的端点风格（`tm/mem0.go`）。
- **输出**：`tm/mem0.go` 三个 handler ＋ 路由 ＋ openapi ＋ `console/src/App.vue` 一个 tab ＋ 契约用例。

### M9 组织两格落独立表（R3 ＋ D4／D5）

- **做什么**：
  1. 子仓新增 `OrgModelSlotSetting`（表 `org_model_slot_settings`）：复合主键 `(tenant_id, slot)`，列与用户表同构去掉 `user_id`（`ref / base_url / protocol / api_key_sealed / key_fp / updated_by / version / created_at / updated_at`），`AutoMigrate` 建表。
  2. 存量迁移：从 `tenant_settings.config` 的 JSON 读出两格 → 写进表（幂等：表里已有同 `version` 或更新的行就跳过；密钥保持 `seal2` 原样搬，不重新封存）。迁移挂载点照 `ApplyModelConfigSchema` 的 hook 形态。
  3. 读写换表：写路径（`product_api.go`）改成写表，JSON 两键**继续按原样回写**（退化为视图映射，接口形状与字节序契约不变）；读路径 `LookupOrgSlot` 改读表；`version` 用表行 `version`（D5）；`memory_vector_host.go:159` 的旁路一并改。
  4. 推送：对账快照与即时推两处都改成一条 SELECT 读表；**即时推挂在保存运行时配置成功之后**（D4）。
- **不做的后果**：组织格继续活在 JSON 里，对账要「解析 JSON ＋ 解封」两步、与用户格不同构（第二包那个每小时清空副本组织格的 bug 的根因）；改了不推的洞继续在。
- **输入**：4.5 节的全部接缝；P4 的复现证据。
- **输出**：新表 ＋ 迁移 ＋ 四处读改写 ＋ 推送挂点 ＋ 回归测试。

---

## 7. 契约

### 7.1 装配配置（启动期，不是运行时可改）

| 键 | 取值 | 含义（接收端拿它干什么） |
|---|---|---|
| `TM_CARRIER` | `pg`（默认）／`pg-milvus`／`es-milvus`／`milvus` | tm 启动时决定注入哪份向量索引与词面索引实现；非法值启动即失败 |
| `TM_MILVUS_URI` / `TM_MILVUS_TOKEN` / `TM_MILVUS_DB` / `TM_MILVUS_USE_TLS` | 字符串 | 装配含 Milvus 时必填；缺一个就启动失败并说明缺哪个 |
| `TM_ES_URL` / `TM_ES_USERNAME` / `TM_ES_PASSWORD` / `TM_ES_INDEX` | 字符串 | 装配含 ES 时必填 |
| `TAKO_MEMORY_MAX_SPACES` | 整数 | 空间数上限。**沿用内核已有的键**（[memory_vector.go:42](../../yk-tako-eino/third_party/yk-tako-mem/memory/memory_vector.go#L42) 的 `MaxSpaces()` 读它，默认 64，`ErrTooManySpaces` 也已存在并有回归 `TestMaxSpacesLimit`）——tm 不新增同名键，免得两套上限互相覆盖。Milvus 装配下的默认上限按 P2 实测值定 |

### 7.2 端点

- 三个新端点的请求／响应字节：**以 P5 的实采为准**，不许手写期望。业务码沿用 `1220xx` 段（新增码在 doc/40 §4.2j 登记，`122003`／`122008` 是留的扩位）。
- 第二包已验收的 12 个端点：**一个字节都不许变**。
- 运行时配置接口 `PUT /api/tenants/:id/runtime-config` 与 `GET`：请求与响应形状不变（`memoryExtract`／`embedding` 两键照旧），字节序契约测试继续绿。

### 7.3 存储

- 真源不动：`memory_items` 一个列都不加。
- 新增：`org_model_slot_settings`（子仓 `modelconfig` 拥有）；派生索引：Milvus collection `memory_vec_<空间号>`、ES 索引 `TM_ES_INDEX`。
- 空间登记表 `memory_embedding_spaces` 复用：`TableName` 在 Milvus 装配下存 collection 名，`IndexKind` 存 Milvus 索引类型。

---

## 8. 必须保持的既有行为（回归清单）

1. 装配 ①（默认）下，mem0 全部端点响应与第二包实采逐字节一致。
2. 词面检索的 SQL 形状、排序键、可见性谓词与今天逐字节相同（M1／M2 各有对照测试）。
3. RRF 合并（k=60）、向量阈值只卡向量路、缺向量如实标注——行为不变。
4. 运行时配置接口的字节序契约（`contract_test.go` 那条）继续绿。
5. 抽取、召回块渲染、工具面（`search_memory`）行为不变。
6. 宿主 `internal/dialogue` 一行不改（D1），对话检索活体与今天同结果。

---

## 9. 权限、并发、恢复、安全、观测

- **权限**：三个新端点都限本组织；实体删除只删本组织内的；控制台实体页沿用 `requireConsoleOwner`／`requireConsoleUser` 的既有门。
- **并发**：lexical 同步任务沿用向量任务的租约 ＋ `claim_epoch` 守卫（旧 worker 写不进去）；Milvus／ES 的写入幂等（同一 id 覆盖、删除幂等）。
- **恢复**：派生索引可从真源重建——补算任务与「启动自愈」对词面索引同样成立；索引与真源不一致时以真源为准。
- **安全**：密钥只以 `seal2` 形态落库与搬运；日志、接口、控制台一律只出指纹；`.env` 走 `set -a` 不打印值。
- **观测**：派生索引的写入失败、维度不符、空间数到上限都要落到日志与控制台（部署设置页之外不许藏）。

---

## 10. 临时实现与转正要求

- **没有临时实现。** 本包每一处都是转正形态。
- 若阶段 0 探针推翻了某条设计（例如 Zilliz 不支持 BM25 函数），**停下来报告**，不许静默缩小范围（例如悄悄把装配 ④ 降级成 ③）。

---

## 11. 测试与活体场景

### 11.1 单元／快闸（不打模型、不用外部服务）

- M1：谓词渲染对照测试（新旧逐字节相等）。
- M2：词面接口路径与直连路径返回逐项相等。
- M4：缺向量计数两态。
- M6：lexical 任务三态（写／删／失败重试）。
- M9：组织格读写换表、迁移幂等、推送挂点（改一格 → 推送函数被调用一次）、版本口径。
- 契约快闸：`go test ./internal/runengine`（含 `TestContract*` 与 `TestContractMemoryTokenBytes`）。

### 11.2 活体（真起服务、真连外部）

- **四种装配各跑一遍第二包那套 mem0 活体**（`scripts/acceptance/tm_pack2_live.sh` 参数化加 `TM_CARRIER`，隔离环境，**不共用开发库**）：每种装配都绿，25 条实采逐字对照。
- **向量臂活体**：现有 `scripts/acceptance/memory_vector_live.sh` 是 PG 装配那一档的活体，必须先原样跑绿（证明没连带），再给 Milvus 装配加一档同样形状的脚本。
- **组织格链路**：在 tako 改组织级 `embedding` 格 → tm 副本立刻变（不再等对账）；改回旧模型 → 副本跟着回；批量与对账不产生重复。
- **换 embedding 模型**：补算跑完 → 新查询命中；旧空间仍可用；补算期间词面可用（装配 ②③④ 各一场）。
- **控制台**：实体页有数据、能删；`config-overview` 显示真实装配。
- **对话检索**：`scripts/acceptance/dialogue_hybrid_live.sh` 至少一场，证明 D1 选的「宿主不动」确实零连带（`scripts/check-package-boundaries.sh` 里已经带上 `check-dialogue-boundary-types.go`，跑它即可）。
- **崩溃**：lexical 同步任务中途 `kill -9` → 重启后补算补齐，索引与真源一致。
- **空间上限**：把 `TAKO_MEMORY_MAX_SPACES` 调到 1，再配第二个 embedding 模型 → 明确拒绝并说明原因（不许静默覆盖或静默失败）。

> **新增的活体脚本一律入库到 `scripts/acceptance/`**（`tmp/` 不入库，放那儿等于没有）；参数化用 `TAKO_BASE`／`TAKO_ENV`／`TAKO_PG_DSN`／`TM_CARRIER`，不许写死本机路径与端口。

### 11.3 机器验收命令

```bash
cd yk-tako-eino
PATH="$HOME/sdk/go1.27.0/bin:$PATH" go build ./cmd/yktako
PATH="$HOME/sdk/go1.27.0/bin:$PATH" go vet ./internal/runengine
PATH="$HOME/sdk/go1.27.0/bin:$PATH" go test ./internal/runengine

cd third_party/yk-tako-mem
PATH="$HOME/sdk/go1.27.0/bin:$PATH" go build ./cmd/tm
PATH="$HOME/sdk/go1.27.0/bin:$PATH" go vet ./...
PATH="$HOME/sdk/go1.27.0/bin:$PATH" go test ./...

cd ../../web && npm run typecheck && npm run build          # 宿主前端（本包未改，跑一次证明没连带）
cd ../third_party/yk-tako-mem/console && npm run typecheck && npm run build   # tm 控制台（改过）

bash scripts/acceptance/check-expected.sh
bash scripts/check-master-plan.sh
bash scripts/check-doc-layout.sh
bash scripts/check-package-boundaries.sh
```

---

## 12. 完成线

### 12.1 doc/109 §11 已有的两条

1. 第二包那套 mem0 验收在**四种装配下各绿一遍**（装配由启动配置切换）。
2. 换客户端之后，**对话检索的 hybrid 活体仍绿**。

### 12.2 本包新增（需你点头）

3. 三个 mem0 端点与真 mem0 实采逐字一致（含错误情形），控制台实体页可用。
4. 组织两格落表：迁移幂等、读写换表、接口形状与字节序不变；**改一格 → tm 副本立刻变**；对账不再需要解析 JSON。
5. 装配 ① 的全部既有行为零变化（回归清单 8.1–8.6 全绿）。

---

## 13. 禁止事项

- 不自动 commit／push／deploy；粒度由用户定。
- **不调 `/api/dev/reset`**（全库 TRUNCATE）；不碰 `tako`／`tako_cookie`／`tako_mem109` 三个库；活体一律起隔离库。
- 不跑未过滤的 `ps`（用 `lsof -nP -iTCP:<port> -sTCP:LISTEN`）；端口被占先查是谁，换端口，不杀别人的进程。
- 不打印密钥值；`.env` 走 `set -a; . "$TAKO_ENV"; set +a`。
- 期望字节先实跑再抄，不许手写。
- 不许用「假数据」冒充已定义的后端契约；不许为了验收去改一次性单页前端。
- 活体脚本必须参数化（`TAKO_BASE`／`TAKO_ENV`／`TAKO_PG_DSN`／`TM_CARRIER`），不许写死本机路径与端口。
- 阶段 0 探针推翻设计时停下来报告，不许静默缩小范围。

---

## 14. 交付证据清单

1. 阶段 0 六份探针记录（P1–P6），每份贴原始输出。
2. 每一步的 diff 与对应测试；装配 ① 的对照测试结果。
3. 四种装配的活体日志（各一份，含 PASS/FAIL 计数与尾部清理确认）。
4. 组织格链路的实跑记录（改前／改后／改回的副本查询结果）。
5. `kill -9` 那一场的日志与恢复后的索引一致性查询。
6. 五个检查脚本的退出码。
7. 变异验证记录：至少对「可见性谓词渲染」「缺向量计数」「组织格推送挂点」「空间上限拒绝」四处各做一次（撤掉修复 → 测试红 → 还原 → 绿，且还原后 `shasum -a 256` 一致）。
8. 文档同步清单：doc/109（§9.1 落地注记、§11 第三包逐条核对、§12.5 第三包落点）、doc/40（新增业务码）、doc/16（能力表 6b 行与 §2c）、doc/README、doc/110 §5 状态行。
