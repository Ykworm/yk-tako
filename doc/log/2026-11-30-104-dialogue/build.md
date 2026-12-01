> 性质：施工记录（批次 1 施工包原样冻结），状态以 doc/README 与代码为准。
> 结果：批次 1 完成线 14/14 全勾、8/8 活体 EXIT=0、契约矩阵 681 过/1 模式互斥失败（非回归）、六端点与施工前逐字节一致；2026-11-30 用户验收。
> 未做项：批次 2–4（Flow／编排／记忆）不在本包范围；既有基线红两个（记忆域、Flow 域）按非目标未修。

# 施工包：批次 1 · Dialogue 迁出（doc/104）

> 性质：施工包（用户点头后开工）。方案真源：[doc/104](../../104-Go项目结构重构.md)。
> 日期：2026-11-30。同日按检查修订：hybrid 判断、删 chunk、业务码、测试边界；复审后修正迁移 hook、DB 访问口、未导出依赖和真实 delete／move 活体；再次复审补齐四条生产迁移路径与 Rebuild 离线 DB 交接。
> 施工面：`yk-tako-eino/`。交付单位：本文完成线全部满足。
> 本文授权开发模型一次完成批次 1。**不授权**动批次 2–4，不授权改契约字节，不授权改 `web/`。

方案文档里的 `MoveSessionWorkspace` 就是现有的 `SetSessionWorkspace`（`session_access.go`）。本批不改名。

## 1. 背景与完整业务链路

当前 `internal/runengine` 把对话检索、记忆、Flow、编排和主循环平铺在一个包里。开发者改历史对话召回权限时，无法只读对话检索文件就判断影响面：未导出函数在同包全局可达，`Store` / `Server` 被全域共享。

doc/104 收窄完成线：主循环的工具清单留在 `runengine`；旁边四套系统分四批迁出。批次 1 只迁 **Dialogue**，并同时建立后续各批都要用的 `app`、`httpapi`、召回组合器和跨域事务端口。

本批服务的端到端链路（任一环断了都算没完成）：

```
用户发消息 → AcquireRun → Worker.prepareInput
  → recallBlock → 组合器（仍在 runengine）
      → 记忆半边（本批仍在 runengine，经 app 注入）
      → 对话半边（迁入 dialogue，经 app 注入）
  → 拼出 block（memory 在前、dialogue 在后）注入本轮 user
  → 模型回答 → EndRun（本批不迁记忆 postrun）

并行：complete run → dialogue indexer 写 dialogue_chunks
  → hybrid 时同事务登记 upsert outbox → ES/Milvus 消费者

并行：用户删项目 / 改会话项目
  → runengine 在原事务里无条件调用 dialogue 端口
  → dialogue 自己看 hybrid：开则登记 delete/move，chunk 删除始终发生
  → outbox 把外部索引收敛到与 PG 一致

观测：GET /api/memory/recall 与主循环共用组合器
      GET /api/memory/dialogue 与 /api/dev/dialogue-retrieval/* 仍由 RouterFor 挂在原中间件上，处理函数进 dialogue
```

## 2. 范围与非目标

**范围（必须一次做完）**：

1. 新增 `internal/httpapi`：只放 `{code,message,data}` 写入（从 `auth.go` 的 `writeEnvelope` / `envelope` 抽出）。
2. 新增 `internal/app`：对外 HTTP 进程的组合根最小接缝。`cmd` 在 `flag.Parse` 之后、任何离线命令分流之前组好**唯一一组** Dialogue 迁移 hooks。普通 HTTP 路径把这组 hooks 交给 `app`，由 `app` 调用 `runengine.OpenStore`；`main` 不再直接 `OpenStore`。三条离线命令在 `app` 之前返回，直接使用 cmd 传入的同一组 hooks，不走 app、不用零值。普通 HTTP 中，`app` 通过 runengine 新增的窄访问器 `(*Store).Postgres() *gorm.DB` 取得同一个连接，构造 DialogueStore，再注入召回两端、Dialogue 事务端口、路由处理函数。该访问器只允许组合根使用，不得把 `*Store` 交给 dialogue。HTTP 路由装配与领域注入必须经过 `app`，不得再让 main 直接 `NewServer(...).RouterFor()` 后绕过注入。
3. 在同包阶段把 Dialogue 的存储／查询／路由处理／后台循环挪到 `dialogue` 自己的类型上；再 `git mv` 到 `internal/dialogue`。
4. 把 `recall.go` 拆开：`runengine` 只留薄组合器与 `RecallResult`；对话查询与 `<dialogue-context>` 渲染进 `dialogue`；记忆查询与 `<memory-context>` 渲染本批仍留在 `runengine`，由 `app` 适配进组合器。
5. 接好项目删除、会话移动的 Dialogue 事务端口。登记和删 chunk 都在端口实现里，使用调用方传入的 `tx`。
6. 新增 `scripts/check-package-boundaries.sh`，按本批已存在包的允许列表判红，并用 `go/types` 禁止 dialogue 出现 `*Store`／`*Server`／`*Worker`。
7. 机器验收与活体按第 10 节跑完，留下证据。

**非目标（动了就是越界）**：

- 迁 Flow、Orchestration、Memory 包（批次 2–4）。
- 拆 `NewWorker` 工具清单或 handler 链；Dialogue 本来就没有工具格。
- 改 HTTP／SSE／帧／业务码数值／SQL 语义／表结构／默认值／恢复语义。
- 改 `expected.json` 或 `19v6-04`。
- 改 `web/`。
- 新建 `common`／`util`／`shared`／`persistence`／`eventing`／`agent`／`tooling`／`skills`。
- 抽 `run`／`identity`／`project` 叶子包。
- 内部进程改道经 `app`（本批不碰 Flow 内部模式）。`-rebuild-dialogue-retrieval` 仍由 `cmd` 直接调 dialogue，不经 `app`。
- 借重构修既有红测试（例如已知的记忆迁移测试失败）。
- 自动 commit／push。

## 3. 已拍定的设计选择

| 项 | 选择 | 没它会怎样 |
|---|---|---|
| 迁出顺序 | 先同包挪到领域类型，再 `git mv` | 方法还在 `*Store`／`*Server` 上时搬家，编不过或被迫传整 Store |
| 数据库 | cmd 组唯一一组 hooks；HTTP 由 app 传入 `OpenStore`，三条离线命令各自显式接收；`Postgres()` 只暴露同一连接给组合根 | 只覆盖 HTTP 就会让三条离线命令跳过 Dialogue 表结构自检；runengine 仍不 import dialogue |
| 召回主人 | `runengine` 薄组合器；`app` 注入 memory／dialogue 两个查询函数 | `recall.go` 整进 memory 后对话半边丢失，或两域互相 import |
| 预览与注入 | `Worker.recallBlock` 与 `GET /api/memory/recall` 调同一组合器函数 | 页面预览与模型实际注入各走一套，doc/29 被推翻 |
| 失败降级 | 主循环召回失败只打日志并注入空串；预览端点失败走现有 500／信封 | 行为变化 |
| 事务端口 | 接口在 `runengine`。实现在 `dialogue`。`runengine` 在原事务里无条件调用。hybrid 开关只在 dialogue 实现里读 | 调用方再判断 hybrid，配置就留在 `runengine`；或者删 chunk 的 SQL 继续留在 `runengine` |
| 配置 | `app` 把 `TAKO_RAG`、租户回退值、作业根抄进 dialogue 配置一次。此后 dialogue 不读 `MemoryConfig` | 查询时回读 `MemoryConfig`，两个包又粘上 |
| `httpapi` | 只有信封写入，没有业务码表、没有路由 | 业务码散落失控，或各域重新造信封 |
| 包边界检查 | `go list -test -json` + 允许列表；另用 `go/types` 扫参数和字段 | grep 文件名冒充依赖检查；import 合法但仍把 `*Store` 当参数 |
| 停止条件 | 为编译传 `*Store`／`*Server`／`*Worker`，或必须拆开 `NewWorker` 清单，或必须复制 Dialogue SQL，或召回预览与主循环分叉 → **停止本批** | 目录整齐了，行为却断了 |

## 4. 现有代码接缝（施工面）

### 4.1 必须迁入 `internal/dialogue` 的文件

生产：

- `dialogue.go`
- `dialogue_embedding.go`
- `dialogue_es.go`
- `dialogue_es_consumer.go`
- `dialogue_index_jobs.go`
- `dialogue_milvus.go`
- `dialogue_milvus_consumer.go`
- `dialogue_outbox_relay.go`
- `dialogue_rebuild.go`
- `dialogue_recall_hybrid.go`
- `dialogue_reconcile.go`
- `dialogue_retrieval.go`
- `dialogue_retrieval_api.go`
- `dialogue_rrf.go`

这些文件里的方法从 `*Store`／`*Server` 挪到 `DialogueStore` 和 dialogue 自己的路由处理类型。`Store` 上的 `dialogueRetrieval`、`dialogueRuntime`、`ConfigureDialogueRetrieval`、`StartDialogueRetrieval` 一并离开 `*Store`。`StartDialogueRetrieval` 的存储参数改为本包的 `*DialogueStore`（或本包的 `*gorm.DB` 加配置）。`TAKO_RAG=off` 时仍返回 `(nil, nil)` 并保留现有日志。不要为了少改签名继续传 `*runengine.Store`。

`TokenCounter`、`MaskPIIKeepUserMasked` 已是 `runengine` 导出符号，可以继续作为参数／调用；加入第 4.8 节允许清单。

搬家前还必须处理以下内部依赖，开发模型不得自行补选择：

| 现有符号 | 唯一做法 |
|---|---|
| `withStartupDDLLock` | `runengine` 导出薄包装 `WithStartupDDLLock`，内部仍调用原函数与原 `startupDDLLockKey`。dialogue 调包装，不复制锁 key |
| `newRowID` | dialogue 私有实现 `newDialogueRowID`，沿用 `crypto/rand` + ULID，前缀 `evt_`／`dij_` 和错误返回不变 |
| `isUniqueViolation` | dialogue 私有实现，仍同时认 `gorm.ErrDuplicatedKey` 与 SQLSTATE `23505`，不得改成字符串匹配 |
| `finishSpan` | dialogue 私有实现，逐行保留原 `codes.Ok`／取消时 `Unset`／其他错误 `RecordError + Error` 与 `End` 语义 |
| `attrOperation` | dialogue 私有常量，值逐字仍是 `gen_ai.operation.name` |

这些私有实现只用于避免扩大 runengine 公开面，不新建 `common`。`WithStartupDDLLock` 是必须复用的唯一锁入口，防止两个包各拿一把同名不同值的锁。

完成线硬条件：`runengine` 不再含 `dialogue.go` 与任何 `dialogue_*.go`。

测试文件按第 4.9 节拆，不按文件名整搬。

### 4.2 `recall.go` 怎么拆（不可整文件搬家）

当前 `Store.Recall`（`recall.go`）同时做四件事：记忆查询、对话查询、拼接、统计。拆法：

**留在 `runengine`：**

- `RecallResult`
- 组合器。`Worker.recallBlock` 与 `getMemoryRecall` 必须调用同一个函数。本批允许这个函数仍挂在 `*Store` 上，但对话半边是注入的 `func(ctx, query) (block string, hits int, err error)`，不是 dialogue 的具体类型，这样 `runengine` 生产代码不 import `dialogue`。
- OTel `tako.step.recall` span 与现有 attributes。pg_search 的 `retrieval` span、hybrid 查询 span 若现在写在即将搬走的函数里，随函数进 dialogue，attribute 名和值不变。
- 拼接规则：记忆查询失败立即返回，不查对话。对话查询失败返回错误，此时结果里可以已经有记忆命中（与现在 `return res, derr` 相同）。memory 块在前、dialogue 块在后、`"\n\n"` 连接；两边都空则 `Block=""`。
- `MemoryHits`／`DialogueHits`／`InjectedRunes` 统计
- 记忆半边查询与 `renderMemoryBlock`／`memoryCandidate`／相关常量
- `escapeRecallHTML` 的记忆侧那一份

**迁入 `dialogue`：**

- `recallDialogueItems`、`dialogueCandidate`、`renderDialogueBlock`、`dialogueContextNote`、对话侧 rune／条数上限
- `recallDialogueHybrid` 及 hybrid 运行时查询面
- `memoryRecallFilter` 的函数体。它只有 `recallDialogueItems` 一个调用方，搬走后从 `recall.go` 删掉。

**身份与配置，查询时不再读 `MemoryConfig`：**

`app` 在 `ConfigureMemory` 之后把下面三份值抄进 dialogue 配置一次。来源就是现在的 `MemoryConfig`，抄完两边不再互相读：

| 配置字段 | 现在的来源 | 用途 |
|---|---|---|
| `RAG` | `MemoryConfig.RAG`（`TAKO_RAG`） | `EnsureDialogueIndex`、`RunDialogueIndexer`、`-rebuild-dialogue` 的互斥判断、`StartDialogueRetrieval` 里「hybrid 但 RAG 关」那条日志、对话查询是否执行 |
| `TenantID` | `MemoryConfig.TenantID`（启动写死 `"default"`） | 无身份时的租户回退。有身份时被上下文盖掉 |
| `WorkspaceRoot` | `MemoryConfig.Workspace`（`-workspace` 的绝对路径） | 写入 `dialogue_chunks.workspace`，也是 pg_search 的 `c.workspace = ?`。这是作业根，不是项目 id |

hybrid 开关（`TAKO_DIALOGUE_RETRIEVAL`）和 `EmbeddingModel` 进 dialogue 自己的检索配置，对应现在的 `ConfigureDialogueRetrieval`。

上下文由 `app` 注入的读函数提供。`runengine` 导出一个函数 `DialogueScope(ctx)`，内部只调用现有未导出的 `scopeFrom`、`scopeActive`、`workspaceFrom`。返回 `runengine` 自己的结构：`Active`、`TenantID`、`UserID`、`Scope`、`WorkspaceID`。`app` 抄进 dialogue 定义的同字段结构。不导出 `principal`，不导出 `dataScope`。

查询规则（与现在两套函数一致）：

- `RAG` 关：对话查询返回空块和 `nil` 错误。组合器不再读 `memoryCfg.RAG`。
- `RAG` 开且 hybrid：走现有 hybrid 链。运行时未挂上（关停窗口）仍 fail closed，不退回 pg_search。
- `RAG` 开且非 hybrid：走现有 `recallDialogueItems`。无身份时租户用配置里的 `TenantID`；有身份时用 `DialogueScope` 盖掉。`Scope=="tenant"` 不限人，否则 `user_id` 等于 `UserID`。`c.workspace` 永远等于配置里的 `WorkspaceRoot`，不从项目 id 取。
- hybrid 的项目 id 仍来自 `DialogueScope.WorkspaceID`（现 `dialogueRecallWorkspaceID`）。预览没有 run 上下文时是空串。

`recallBlock` 开头的短路保持原语义：记忆召回关且对话 RAG 关时直接返回空串，不打「无命中」日志。RAG 是否开启问组合器上的对话查询是否启用（`app` 只在 `RAG` 开时注入查询函数），不读 `MemoryConfig.RAG`。

`renderDialogueBlock`、`buildDialoguePassage`、`dialogue_es.go`、`dialogue_rrf.go`、`dialogue_rebuild.go` 现在调用 `memory.go` 的 `clipMemoryText`。dialogue 内私有复制这份按 rune 截断的函数，记忆侧原函数留在 `memory.go`。`dialogue.go` 的索引循环与 `dialogue_outbox_relay.go` 的 relay 都用 `memory.go` 的 `sleepCtx`，两处统一改用 dialogue 私有实现；`ctx.Done()` 返回 `false`、定时器到期返回 `true` 的行为不变。`ListDialogueChunks` 现在走 `applyMemoryScope`：三分支原样复制进 dialogue（无身份不加条件；`scope=tenant` 只滤租户；其余租户加人）。禁止为了复用去调 `memory.go`。

`escapeRecallHTML` 若对话渲染还要用，dialogue 再留一份私有实现。禁止为此新建 `common`。

**`app` 注入：**

```text
composer.SetMemoryQuery(runengine 现有记忆查询适配)
composer.SetDialogueQuery(dialogue 包导出的查询适配)  // 仅 RAG 开时注入
```

批次 1–3：记忆端适配 `runengine` 现有实现。批次 4 只换记忆端实现，组合器、主循环、预览不动。

### 4.3 事务端口（本批必须接上）

接口定义在 `runengine`。实现在 `dialogue`。`app` 把 dialogue 的方法赋给接口。规格类型不要跨包：`runengine` 不出现 `dialogue.DialogueIndexEventSpec`。端口只收 id，dialogue 内部照现有 SQL 组装任务行。

```text
OnWorkspaceDeleted(ctx, tx, workspaceID) error
OnSessionMoved(ctx, tx, sessionID, workspaceID) error
```

两个方法都使用调用方传入的 `tx`，禁止用自己的连接另开事务，禁止写 `memory_items`／`memory_jobs`／`flow_runs`。

**端口 A · 项目删除（现 `pgstore.go` `DeleteWorkspaceCascade`）**

`runengine` 在现有事务里、`memory_jobs` 删除之后、`project_cleanups` 插入之前，无条件调用 `OnWorkspaceDeleted`。不在调用方读 hybrid。

dialogue 实现保持现在的顺序和 SQL：

1. hybrid 开：按现有 `SELECT ... FROM dialogue_chunks c JOIN runs r` 枚举，对每个 run 登记 `kind=delete`（两个目标共用 `event_id`）。
2. 不论 hybrid 是否开启，都执行现在这条 `DELETE FROM dialogue_chunks WHERE run_id IN (SELECT id FROM runs WHERE workspace_id = ?)`。
3. 任一步失败返回错误，整笔项目删除事务回滚。

同事务里对 `memory_items`／`memory_jobs`／`flow_runs`／`project_cleanups` 的处理本批不改语义，仍由 `runengine` 写。

**端口 B · 会话改项目（现 `session_access.go` `SetSessionWorkspace`）**

权限判断和 `UPDATE sessions` 留在 `runengine`。更新成功后无条件调用 `OnSessionMoved`。`workspaceID` 空串仍表示解绑。

dialogue 实现：hybrid 关时立刻 `return nil`（会话行已经由调用方写在同一 `tx` 里）。hybrid 开时按现有 `SELECT ... FROM dialogue_chunks WHERE session_id = ?` 枚举，每个已有 chunk 的 run 登记 `kind=move`。没有 chunk 的 run 不登记。

**端口 C · upsert 登记（indexer 写 chunk 时）**

`indexDialogueRun` 整段进 dialogue 后，upsert 登记是包内调用，不必经 `runengine`。chunk 行的 `tenant_id` 空则回退 dialogue 配置的 `TenantID`；`workspace` 列写 `WorkspaceRoot`；任务上的项目 id 仍在同一事务里读 `runs.workspace_id`。hybrid 关不登记。不要为它反向加 `runengine` 端口。

**读 runlog：** dialogue 用自己的 `*gorm.DB` 继续执行文件里已有的 `runs`／`sessions`／`runlog_entries` 查询。禁止为此新造一套 runlog 仓储，也禁止拿 `*Store`。

**未注入：** 生产路径 `app` 必须注入。测试里调用 `DeleteWorkspaceCascade`／`SetSessionWorkspace` 的辅助函数也必须注入。未注入时返回错误，禁止当成 hybrid 关闭而静默跳过删 chunk。客户端仍走现有 500 信封，不新增业务码。

**本批不接但必须保持可编译、行为不变：**

- `EndRun` 的 `registerMemoryJob`（批次 4）
- 编排读 Flow（批次 3）

### 4.4 路由

`RouterFor` 里下面五行的路径、`authn`、`if s.dev` 的位置保持不变。五个 `*Server` 方法留下，方法体只做转发，供 `memory_observe_test.go` 的 `observeCall` 继续调用 `s.getMemoryDialogue`。业务处理进 dialogue。`runengine` 生产代码通过接口字段持有处理函数，不 import `dialogue`。

| 方法 | 路径 | 现落点 |
|---|---|---|
| GET | `/api/memory/dialogue` | `server.go` `getMemoryDialogue` |
| POST | `/api/dev/dialogue-retrieval/query` | `dialogue_retrieval_api.go` |
| GET | `/api/dev/dialogue-retrieval/status` | 同上 |
| GET | `/api/dev/dialogue-retrieval/project` | 同上 |
| GET | `/api/dev/dialogue-retrieval/chunks` | 同上 |

**留下：**

| 方法 | 路径 | 原因 |
|---|---|---|
| GET | `/api/memory/recall` | 组合器主人是 runengine；预览必须与注入同源。data 继续用现在的 `gin.H` 四键，不要改成结构体。契约字节按键名字典序是 `block`、`dialogueHits`、`injectedRunes`、`memoryHits` |

dialogue 的处理函数通过 `app` 注入的回调做身份和项目可见性，回调的实现留在 `runengine`。禁止把 `*Server` 传入 dialogue。

`runengine` 导出两个薄包装，函数体就是现有方法，判断不改：

- `(*Server).BindRecallScope`：现 `memoryContext`。登录、`scope=tenant` 的权限、`tenantId` 覆盖，并把 scope 放进请求上下文。
- `(*Server).RequireUser`：现 `requirePrincipal` 的「是否已写好响应」那个布尔结果。不导出 `principal`。

各处理函数的调用顺序保持今天的代码，不要合并：

| 处理函数 | 顺序 |
|---|---|
| `getMemoryDialogue` | 只 `BindRecallScope`。不调用 `memoryPipelineOnly`。markdown 模式这个口仍返回 chunk（现有 `TestMemoryObserveMarkdownMode`：200，不是 409／118001） |
| query | 先看 hybrid 运行时；没有则 409／119005。然后 `BindRecallScope`。再解析 body |
| status | 只 `RequireUser` |
| project | 先 `RequireUser`，再 `BindRecallScope` |
| chunks | 只 `BindRecallScope` |

项目可见性：`runengine` 导出一个方法（可挂在 `*Store` 上），内部仍走现有 `VisibleWorkspace`、`projectContainerDir`、`projectContentDir`、`projectRuntimeDir`、`projectLayoutReady`、`projectLayoutNeedsMigration`、`readProjectLayout`。返回 `runengine` 自己的结构，字段与现在的 `dialogueProjectData` 相同，并带上 `TenantID`。`app` 抄进 dialogue 的 `ProjectView`。`ErrWorkspaceNotFound` 由 `app` 的适配转成 dialogue 自己的未找到错误，dialogue 仍回 404／114001、文案「找不到这个项目」。

会话是否属于项目：`app` 的适配调用现有 `ChatSessionInWorkspace`。false 仍回 404／112001、文案「找不到这个会话」。dialogue 不直接拿 `*Store`。

dev 诊断路由仍只在 `-dev` 时注册。契约用例 84／85／86／103／104 与召回用例字节零变化。

### 4.5 启动装配（main → app）

`TAKO_INTERNAL_MODE` 仍在 cmd 读取 `.env` 之前分流。`flag.Parse` 之后、任何离线命令判断之前，cmd 组好唯一一组 Dialogue hooks，并校验三项都非 nil；组 hook 只做函数值装配，不打开 DB。四条生产入口按下面顺序分流：三条离线命令不经过 `app`，普通 HTTP 由 `app` 装配；四者使用同一组函数值，不各自重建 hooks：

1. `-migrate-project-layout`：cmd 把 hooks 作为新增最后一个参数传给 `runengine.RunProjectLayoutMigration`；函数仍自行打开、探活 DB，但改为 `autoMigrate(db, hooks)` 后返回。
2. `-memory-migrate-to`：cmd 同样把 hooks 传给 `runengine.RunMemoryModeMigration`；函数仍自行打开、探活 DB，改为 `autoMigrate(db, hooks)` 后返回。
3. `-rebuild-dialogue-retrieval`：cmd 先调用 `dialogue.LoadDialogueRebuildConfig()`，在任何 DB 动作前完成环境解析与 hybrid 校验；再校验 DSN，用现有 GORM 配置打开并探活 PG，调用新增的 `runengine.MigrateSchema(db, hooks)` 做原表结构自检，然后调用 `dialogue.RunDialogueRebuild(ctx, db, cfg)`，最后关闭 DB。Rebuild 不再接收 DSN，不自行打开、探活或迁移，不经过 app。
4. 普通 HTTP：cmd 把 hooks 交给 app，后续顺序如下。

普通 HTTP 中，`main` 继续解析旗标，但不再直接 `OpenStore`：

1. `app` 接收 cmd 的 hooks，调用 `runengine.OpenStore`；PG／Redis 探活和迁移仍在 `OpenStore` 内原位置发生。
2. `ConfigureMemory`（记忆仍在 runengine）。
3. `app` 通过 `store.Postgres()` 取得同一个 `*gorm.DB`，构造 DialogueStore，并把 `RAG`／`TenantID`／`WorkspaceRoot` 抄进 dialogue 配置一次。
4. `EnsureDialogueIndex`。
5. 可选 `-rebuild-dialogue`。互斥判断读 dialogue 配置里的 `RAG`。关时仍是现在这句 fatal：需要 `TAKO_RAG=on`。
6. `MigrateMemorySchema`／`EnsureMemoryIndexes`／`StartMemoryConsumer`（本批不动）。
7. `StartDialogueRetrieval`。返回的 stop 仍由进程生命周期持有。必须仍在索引循环之前。
8. `RAG` 开时 `RunDialogueIndexer`。
9. `NewWorker`（工具清单不动）。
10. `app` 注入召回组合器、事务端口、五个路由处理函数，然后 `RouterFor`。

### 4.6 迁移：hooks 在 `OpenStore` 之前注入，runengine 不 import dialogue

`runengine` 定义下列不与任何领域关联的迁移 hook 形状；`cmd` 把 dialogue 的三个实现组齐一次。`OpenStore` 改为可变参数 `hooks ...MigrationHooks`，保留既有测试调用形式；生产 HTTP 由 app 传入 cmd 那一组，三条离线命令由 cmd 直接传入。**零值拒绝只放在 cmd 的四个分支与 app 的 HTTP 装配，拨号前返回；`OpenStore`、`RunMemoryModeMigration`、`RunProjectLayoutMigration`、`autoMigrate` 在零值时跳过三项，兼容不能 import dialogue 的内部测试。** 生产路径不得绕过 cmd／app 校验。

```text
MigrationHooks {
  DialogueModels      func(*gorm.DB) error
  DialogueConstraints func(*gorm.DB) error
  DialogueScopeIndex  func(*gorm.DB) error
}
```

`autoMigrate`／`autoMigrateLocked` 接收这一组 hooks 并在原位置调用。**runengine 只调用函数值，不出现 `dialogue.Migrate*`，因此不产生反向 import。** 另导出薄包装 `MigrateSchema(db, hooks)`，函数体只调用 `autoMigrate(db, hooks)`，专供 cmd 的 Dialogue 离线重建使用；它不是第二套迁移逻辑。

1. 现有那次 `AutoMigrate` 拆成三段，只为让三个 dialogue 模型留在原来的相对位置：`MemoryJob` 之前的模型仍由 `runengine` 迁；接着调用 `DialogueModels`，由它迁 `DialogueChunk`、`DialogueIndexJob`、`DialogueRetrievalPointer`；`User` 及之后的模型仍由 `runengine` 迁。
2. `migrateFlowHandoffSchema` 之后、`alignLegacyMemoryColumns` 之前：调用 `DialogueConstraints`，执行现在的三条 CHECK（status／target／kind）。
3. `alignLegacyMemoryColumns` 之后：调用 `DialogueScopeIndex`，执行现在的 `alignDialogueScopeIndex`。

四个生产调用点的唯一规则：

| 入口 | 迁移怎么发生 |
|---|---|
| HTTP `OpenStore` | app 把 cmd 的 hooks 传入，OpenStore 内执行 `autoMigrate(db, hooks)` |
| `RunProjectLayoutMigration` | 新增 hooks 参数；函数内原打开／探活之后执行 `autoMigrate(db, hooks)` |
| `RunMemoryModeMigration` | 新增 hooks 参数；函数内原打开／探活之后执行 `autoMigrate(db, hooks)` |
| `RunDialogueRebuild` | cmd 打开并探活 DB，先执行 `MigrateSchema(db, hooks)`，再把同一 DB 交给 Rebuild |

Rebuild 的公开形状改成 `dialogue.RunDialogueRebuild(ctx, db, cfg)`。新增 `DialogueRebuildConfig` 作为当前检索配置的导出别名，并由 `LoadDialogueRebuildConfig()` 返回；该函数封装当前的 `DialogueRetrievalConfigFromEnv`、hybrid 限定和原错误文案；cmd 必须先调它，配置非 hybrid 时在拨号前失败，DSN 为空仍报 `PG DSN 为空（-pg）`。Rebuild 不再读环境或校验 DSN，只做 counter／外部索引装配和重建核心流程；`dialogueRebuildDeps.store` 改为本包 `*DialogueStore`，`dialogueRebuildPage`、`dialoguePointer` 等接收者随第 4.1 节一起迁到该类型。禁止保留 `autoMigrate(db)`、`&Store{db: db}`、DSN 参数或二次打开连接，也禁止 `Close` 传入的 `*gorm.DB`。cmd 沿用当前 Rebuild 的 GORM `TranslateError` 与 Warn logger 配置打开、探活，并在 Rebuild 返回后关闭 DB，保证只是装配位置移动，没有第二套连接参数。

`OpenStore` 没传 hooks 时三项跳过，只供不接触 Dialogue 表的旧单测使用。需要真实 Dialogue 表与实现的测试必须迁到 `package dialogue`，或 `package app_test`／`package runengine_test` 外部集成测试包，由那里注入三 hook。**`package runengine` 内部测试禁止 import dialogue**：dialogue 已 import runengine，内部测试再反向 import 会形成测试导入环。

Flow 四表仍禁止 `AutoMigrate`。`EnsureFlowV2Schema` 仍在启动锁之外、由 `runengine` 调用。禁止 dialogue 在 `init` 里自己迁。用测试钉住这三段相对记忆 expand 和 Flow schema 的顺序，并新增 cmd／app 的四个生产入口校验测试：任一 hook 缺失都在打开 DB 前拒绝，齐全时各走各的原表结构自检。库函数的直接测试继续传零值并跳过三项，**不得为了这组生产拒绝测试把校验塞进 `OpenStore`、两个离线库函数或 `autoMigrate`**。

### 4.7 `httpapi` 与业务码

从 `auth.go` 抽出并导出：

- `Envelope`：字段序 `Code`、`Message`、`Data`；json 为 `code`、`message`、`data`。`Data` 不加 `omitempty`，失败时 `null` 仍要出现。
- `WriteEnvelope`

全仓调用点只改调用包名。不改状态码、业务码、`message`、`data`。`getMemoryRecall` 的 data 继续用 `gin.H`。

业务码：

- `119001`–`119005` 和对应的 `ErrDialogue*` 定义迁进 dialogue。`auth.go` 删掉这五个常量。dialogue 测试断言数值和 `Error()` 文案与迁前逐字相同。
- 诊断路由还会写 `0`、`111001`、`111002`、`112001`、`114001`。定义仍在 `auth.go`。`runengine` 只导出这五个别名：`CodeOK`、`CodeBadJSON`、`CodeBadInput`、`CodeSessionMissing`、`CodeWorkspaceMissing`。dialogue 引用别名，禁止在 dialogue 里再写一遍数字字面量。
- `111901` 仍由 `runengine` 持有。导出 `WriteInternal`，行为与现 `internal` 相同：打日志、HTTP 500、码 `111901`、文案「服务暂时不可用，请再试一次」、`data` 为 null。dialogue 的处理函数调用它，不自己重写文案。
- 其余业务码保持未导出。不把码表放进 `httpapi`。

### 4.8 包依赖允许列表（本批）

```
app            → runengine, dialogue, httpapi, config, observability（按实际需要）
dialogue       → runengine, httpapi
runengine 生产 → httpapi, config, observability     （禁止 → dialogue）
runengine 内部测试（package runengine）→ 禁止 dialogue（会与 dialogue → runengine 形成测试导入环）
runengine 外部测试（package runengine_test）／app_test → 允许 app, runengine, dialogue（真实组合装配）
httpapi        → （无业务域）
cmd/yktako     → app, runengine, dialogue, config, …
```

`cmd` import `dialogue` 用于组装唯一的迁移 hooks，以及 Dialogue Rebuild 的配置加载与执行。普通 HTTP 的 Router 装配仍只走 `app`。

dialogue 对 `runengine` 的生产依赖只允许：已导出的 `RunID`、`SessionID`、`RunlogEntry`、`DialogueScope` 的返回结构、`WriteInternal`、`WithStartupDDLLock`、第 4.7 节五个业务码别名、`TokenCounter`、`NewCl100kCounter` 与 `MaskPIIKeepUserMasked`。禁止 `*Store`／`*Server`／`*Worker` 作参数、返回值或结构体字段；`Postgres()` 只允许 `app` 调用，dialogue 不得通过它反取连接。这条用 `go/types` 扫 `internal/dialogue` 的生产代码和测试，不只查 import。

### 4.9 测试怎么拆

同包阶段（仍是 `package runengine`）：方法改挂 `DialogueStore`；测试仍可使用 `principal`、`scopeFrom`、`*Server`。`DeleteWorkspaceCascade`／`SetSessionWorkspace` 改为调包内端口。组合器改为调包内 dialogue／memory 函数，此阶段不跨包，所以没有测试导入环。

`git mv` 时按依赖拆，不按文件名整搬：

- 只依赖 dialogue 内部类型和 `*gorm.DB` 的测试进 `package dialogue`。不导出 `newTestStore`／`newDialogueHybridStore`／`newRagStore`。不连库的测试（RRF、客户端桩）不必建表。需要表的测试自己打开 `*gorm.DB`，组好本包三个 hook，调用 `runengine.MigrateSchema`。三个 hook 只迁 `DialogueChunk`、`DialogueIndexJob`、`DialogueRetrievalPointer`，加上 CHECK 和 `dialogue_chunks_scope`；`runs`、`sessions`、`runlog_entries` 仍由 `autoMigrate` 的其余部分创建。索引循环、outbox、pg_search 召回、重建都要这些表。不要只调用那三个函数，也不要持有 `*Store` 或调用 `Postgres()`。
- 只测 runengine 未导出内部逻辑的测试留在 `package runengine`，Dialogue 端口与查询函数使用测试替身；这些文件不得 import dialogue。`newTestStore` 继续使用无 hooks 的 `OpenStore`，因此凡fixture需要真实 Dialogue 表的测试都必须移出，不能靠缺表跳过。
- 需要真实 Dialogue 实现又要调用 runengine 的测试，迁到 `internal/app` 的 `package app_test` 或独立的 `package runengine_test` 外部集成测试。它们经 app 的公开装配、真实 Router／HTTP 与公开 Store 方法验证，不能继续写 `&Server{store: s}` 或访问 `principal`、`scopeFrom`、Store.db。
- `TestDialogueDeleteCascadeRegistersDeleteJobs`、`TestDialogueMoveJobsOnSetSessionWorkspace` 改为外部集成测试：用真实 HTTP DELETE／PATCH 驱动，PG 另开只读查询连接核对任务行与 chunk。`TestRecallHybrid*` 的纯查询半进 dialogue；走组合器／Server 的半进外部集成测试。
- `TestMemoryObserveMarkdownMode` 的真实 200 与 chunk 响应改在外部集成测试经真实 Router 验证；留在 runengine 的薄转发单测只使用假处理函数，不冒充真实 Dialogue 契约。
- 一个文件两边都有就拆成两个文件。
- `contract_test.go` 里的 `TestContractDialogueStatusBytes`、`TestContractDialogueQueryBytes` 随未导出的诊断 DTO 进 dialogue 同包测试。期望 JSON 字符串逐字不改。`mustJSON` 在 dialogue 测试里私有复制一份。禁止为了把这两则测试留在 `runengine` 而导出诊断 DTO。
- `pgstore_align_test.go` 的 `TestAutoMigrateAlignsLegacyMemoryShape` 拆成两半：`memory_items`／`memory_jobs` 的默认值和 `memory_items.updated_at` 回填与收紧留在 `package runengine`，可用零值 hooks；`dialogue_chunks.user_id` 的添加与默认值、`dialogue_chunks_scope` 三列形状、第二次幂等迁移都迁到 `package app_test`，注入真实 hooks 后调用 `runengine.MigrateSchema`。旧夹具没有 `user_id` 列，该列由 `DialogueModels` 的 AutoMigrate 添加；`alignLegacyMemoryColumns` 只在列已存在且无默认值时补默认值，因此这项断言不能留在零值 hooks 的内部测试。

`check-package-boundaries.sh` 必须区分 `TestGoFiles` 与 `XTestGoFiles`：前者是 `package runengine` 内部测试，禁止 import dialogue；后者是外部测试，允许经 app 组合。禁止为了少拆文件而导出 `principal`，或把 `*Store` 传入 dialogue。

## 5. 必须保持的既有行为

- 召回：memory 开且有命中才出 `<memory-context>`；RAG／hybrid 开且有命中才出 `<dialogue-context>`；两者皆无则模型输入与无记忆功能时逐字节相同。
- 记忆查询失败不查对话。对话查询失败：`recallBlock` 打现有日志并返回空串；预览走 `WriteInternal`（500／111901）。
- hybrid 零向量不注入；臂失败不回退 pg_search；停机 fail closed（既有测试名：`TestRecallHybrid*`）。
- 无身份租户回退仍是启动配置里的 `TenantID`（测试为 `"default"`）。pg_search 的 workspace 过滤仍是作业根。
- 项目删除：hybrid 下 delete outbox 与 chunk 删除同事务；hybrid 关只删 chunk 不登记；user 级记忆保留；workspace 记忆与 jobs 清理语义不变。
- 会话移动：hybrid 下 move outbox 与 `sessions.workspace_id` 更新同事务；hybrid 关只改会话行；无 chunk 的 run 不登记；解绑仍是空串。
- `UNIQUE(event_id,target)`／领取互斥／写回 epoch 守卫不变。
- 诊断页与契约用例 84／85／86／103／104 响应形状不变。query 的守卫次序仍是 119005 → 111001 → 111002 → 114001 → 执行。
- `NewWorker` 工具声明顺序与 handler 包装顺序一字不改。
- `GET /api/memory/recall` 的 data 仍是 `gin.H`，键序由 `encoding/json` 按字典序排出。

## 6. 临时实现与转正

本批允许：

1. `runengine` 对已迁走的 Dialogue 公开类型做**本批别名**（若为减少无关 import 修改所必需）。下一批开工前必须删除。
2. 召回组合器的记忆端仍适配 runengine 内实现（doc/104 第 8 节已写明）。批次 4 在同一注入点替换。
3. 未迁域仍由现有 `Server` 注册路由。Dialogue 的五条路由仍由 `RouterFor` 注册，处理函数由 `app` 注入。不得双写、不得运行时开关新旧实现。

不允许：全局变量绕依赖、复制 Store／Server、build tag 切换、把 Dialogue 符号全部导出、「先建空目录下周再搬」。

## 7. 施工步骤（开发模型按此连续推进，不向用户逐拍确认）

**进度交接**：同级维护 `tmp/104-dialogue/progress.md`（不入库）。施工过程中每完成或卡在一步就更新：当前方向、已完成（带证据路径或测试名）、进行中、未做。token 断了或换人接手时先读它，再回本文核对完成线。下一任可以改未完成项的排法与拆法，**不得**据此缩减本文第 2／10／11 节的范围与完成线；若发现本文写错，先停下来报告，不要边写代码边改完成线。`progress.md` 不是验收交付物，验收后随 `tmp/104-dialogue/` 一并清理。

1. **真实端点基线（先于任何代码改动）**：按 `scripts/acceptance/README.md` 起隔离引擎与数据，实际登录并打到 `/api/memory/dialogue`、四个 `/api/dev/dialogue-retrieval/*` 路由和 `/api/memory/recall`；hybrid 专属 query 在 hybrid 隔离实例上打。先跑一遍 `assert_contract.py`，再把六个端点的真实状态码与响应字节存进 `tmp/104-dialogue/evidence/baseline/`。期望只能抄这次实跑与现有 `expected.json`，不得手写新期望。随后记录 `go test ./...` 与 `go vet ./...` 的现状（含既有失败），记下失败用例名。本批不得「顺手修」，完成线用同一范围比较。
2. **抽 `httpapi`**：信封写入搬家；全仓调用点改 import；相关测试绿。
3. **同包抽出 Dialogue 类型**：新建 `DialogueStore` 与路由处理类型，仍在 `package runengine`。把第 4.1 节的方法从 `*Store`／`*Server` 挪过去。`DeleteWorkspaceCascade`／`SetSessionWorkspace` 改为调包内端口。组合器改为调包内 dialogue／memory 函数。配置抄写按第 4.2 节落地。
4. **同包测试全绿**（相对基线无新增失败）。此阶段补上第 10.2 节的回滚测试和「预览与注入同一组合器」测试，先在同包跑通。
5. **建 `app` 最小组合并接通四条迁移入口**：cmd 组唯一 hooks；普通 HTTP 由 `app` 带 hooks 调 `OpenStore`，经 `Postgres()` 共享同一连接；两条 runengine 离线迁移增加 hooks 参数；Dialogue Rebuild 改为 cmd 先 `MigrateSchema` 再传 DB。`app` 注入组合器两端、事务端口、五个处理函数，再出 Router；四个入口缺 hook 的拒绝测试先红后绿。
6. **`git mv` 到 `internal/dialogue`**：按第 4.9 节拆测试。改 package 名与 import。删 runengine 别名以外的残留。`runengine` 生产代码不 import `dialogue`。
7. **加 `scripts/check-package-boundaries.sh`** 并纳入本批验收命令。
8. **全量** `go test ./...`、`go vet ./...`、`go build ./cmd/...`。
9. **活体与契约**（第 10 节）。
10. **证据**：把命令、退出码、断言汇总写入 `tmp/104-dialogue/evidence/`（本地目录即可）。在施工包同级写一份 `验收记录.md` 勾完成线。

纯移动与接缝修改尽量分开 commit 意图呈现（是否真 commit 由用户定；开发模型不自动 commit）。

## 8. 权限／并发／恢复／观测

- 多副本：outbox 唯一索引与 `FOR UPDATE SKIP LOCKED` 领取语义不变；不引入进程内互斥代替它们。
- 恢复：索引循环、relay、reconcile、versioned rebuild 行为不变。
- 观测：召回 OTel span 字段保留；dialogue 消费者／诊断 status 的 coverage／lag 语义保留。
- 安全：诊断路由仍 `-dev`；错误 `message` 仍不含密钥与堆栈。

## 9. 禁止事项（再列一次）

- 传 `*runengine.Store`／`*Server`／`*Worker` 进 dialogue；Rebuild 保留 DSN、自行 `autoMigrate`、构造 `&Store{db: db}`，或 `Close` 调用方传入的 `*gorm.DB`，也属于同一禁止项。
- 任一生产入口绕过 cmd／app 校验而使用零值 hooks。缺项拒绝只在 cmd 四分支与 app HTTP 装配中、打开 DB 前执行；`OpenStore`、两个离线库函数和 `autoMigrate` 被内部测试直接调用时，零值仍跳过三项，不得在这些库函数里拒绝零值。
- 在 dialogue 与 memory 之间建 import（本批 memory 还没迁出）。
- 在 `runengine` 里留 `DELETE FROM dialogue_chunks`，或复制 `registerDialogueIndexJobs` 的 SQL。
- 在 `runengine` 里判断 hybrid 再决定是否调用端口。
- 让 dialogue 再读 `MemoryConfig`。
- 拆开 `NewWorker` 清单来「顺便清理」。
- 改 `expected.json`／前端／业务码数值。`119001`–`119005` 只能在 dialogue 定义一次；runengine 与其他包不得保留或重复定义这些字面量。
- 导出 `principal` 或诊断 DTO 来逃避测试拆分。
- 宣称「编译过了」代替活体。把 `memory_project_delete_live.sh` 当作对话事务证据。只在验收记录里写「已审查」来代替组合器测试。
- 把 `progress.md` 当成第二份施工包：用它缩范围、改契约，或验收时只交进度勾选而不交第 11 节交付物。

## 10. 验收命令与完成线

### 10.1 每批固定命令

```bash
cd yk-tako-eino
PATH="$HOME/sdk/go1.27.0/bin:$PATH" go test ./...
PATH="$HOME/sdk/go1.27.0/bin:$PATH" go vet ./...
PATH="$HOME/sdk/go1.27.0/bin:$PATH" go build ./cmd/...

cd ..
bash scripts/check-package-boundaries.sh
bash scripts/acceptance/check-expected.sh
```

契约矩阵（隔离引擎，**不打开发库**，不起 `/api/dev/reset`）：

```bash
TAKO_BASE=http://127.0.0.1:8943 TAKO_ENV=yk-tako-eino/.env \
  python3 scripts/acceptance/assert_contract.py
bash scripts/acceptance/spotcheck.sh
```

### 10.2 本批领域活体与必须新增的 Go 测试

按各脚本 README／头注的参数起隔离实例，退出码必须是 0：

- `scripts/acceptance/dialogue_hybrid_live.sh`
- `scripts/acceptance/dialogue_hybrid_crash_live.sh`
- `scripts/acceptance/dialogue_hybrid_two_replicas_live.sh`
- `scripts/acceptance/dialogue_hybrid_rebuild_live.sh`
- `scripts/acceptance/dialogue_hybrid_realrun_live.sh`
- `scripts/acceptance/dialogue_hybrid_workspace_lifecycle_live.sh`（本批新增，入库）
- `scripts/acceptance/memory_migrate_live.sh`（覆盖 `-memory-migrate-to` 的 hooks 传递）
- `scripts/acceptance/project_layout_migration_live.sh`（覆盖 `-migrate-project-layout` 的 hooks 传递）

`memory_project_delete_live.sh` 不断言 `dialogue_chunks` 或 outbox，本批不把它当作对话事务证据。新增 lifecycle 脚本复用 `dialogue_hybrid_live_lib.sh` 与既有隔离 harness，参数化地址、DSN、ES／Milvus 配置，不写死本机路径，不调用 `/api/dev/reset`。它必须真实走完：

1. 建项目 A／B 与完成 run，等 chunk + upsert outbox + ES／Milvus 都收敛。
2. 会话 A → B：等 move 任务终态，断言两个目标共用 event_id，ES 与 Milvus 的项目元数据都变成 B；再解绑，断言外部项目归属清空。不能只查 PG 任务行。
3. 删除项目：等 delete 任务终态，断言 PG chunk 为 0、delete 任务行仍保留、ES 文档不存在、Milvus 对应实体不存在。
4. 每一步都保存 HTTP、PG outbox 与外部索引三侧证据；任一侧未收敛即退出非零。hybrid 关的分支由下面的 Go 测试覆盖，不在活体里伪造第二套配置。

对话事务的 Go 证据是这些测试，都要进验收记录：

1. 现有 `TestDialogueDeleteCascadeRegistersDeleteJobs`、`TestDialogueMoveJobsOnSetSessionWorkspace` 仍通过（成功路径：调用点还在，hybrid 下任务行与 chunk 结果与迁前相同）。
2. 新增回滚测试：对 `OnWorkspaceDeleted` 和 `OnSessionMoved` 各做一次。在调用方事务里调用端口，然后让事务返回错误。断言 chunk 与任务行都还在迁前状态。再做一次提交：hybrid 开时 delete／move 任务出现且 chunk 删除或会话归属与现在一致；hybrid 关时不出现任务行，项目删除仍删掉 chunk，会话移动仍只改 `sessions.workspace_id`。这个测试专门抓「实现改用自己的连接，外层回滚撤销不了」。
3. 新增 `TestRecallPreviewAndInjectShareComposer`（名字可调整，断言不能少）：注入返回固定 memory／dialogue 块的查询函数。先分别调用 `recallBlock` 与 `getMemoryRecall`，确认同一 `Block` 和 `DialogueHits`；再经过 `recallIntoCurrentInput` 或 `prepareInput` 走到真实模型输入，断言 memory 块在前、dialogue 块在后，且写回 model history 的 seq=1 末尾所追加的块与预览 `Block` 逐字相同。随后让查询函数返回错误：`recallBlock` 得到空串，预览得到 500／111901。调用次数按各段独立计数，不写死一个掩盖多余查询的总数。禁止用代码审查记录代替这则测试。
4. 新增 cmd／app 的生产迁移装配测试：三个 Dialogue hooks 缺任一时，HTTP、项目布局迁移、记忆模式迁移、Dialogue Rebuild 都在打开 DB 前拒绝；齐全时四个入口都执行原表结构自检，调用顺序仍为模型列表 → constraints → scope index，且 Flow 显式 SQL 的相对位置不变。拒绝测试只打 cmd／app，库函数的直接内部测试仍传零值。Rebuild 不再出现 `autoMigrate`、DSN 或 `*Store`，由 `go/types` 边界检查兜底，也不得 `Close` 传入的 DB。非 hybrid 配置与空 DSN 仍在拨号前失败。
5. 拆分 `TestAutoMigrateAlignsLegacyMemoryShape`：runengine 内部只验证 `memory_items`／`memory_jobs` 默认值与 `updated_at`；外部 `app_test` 用真实 hooks 验证 `dialogue_chunks.user_id` 添加与默认值、`dialogue_chunks_scope` 三列形状和重复迁移幂等，防止零值 hooks 造成假绿。

### 10.3 完成线清单（全部勾上才算交付）

- [ ] `internal/dialogue` 存在；`runengine` 无 `dialogue.go`／`dialogue_*.go`
- [ ] `internal/httpapi` 只有信封写入
- [ ] `internal/app` 负责注入召回组合器、Dialogue 事务端口、五个路由处理函数
- [ ] cmd 只组一组迁移 hooks；HTTP、项目布局、记忆模式、Dialogue Rebuild 四个生产入口全部显式接收并执行；缺项拒绝只在 cmd／app，库函数的内部测试可用零值跳过；runengine 不出现 `dialogue.Migrate*`
- [ ] HTTP 经 `Postgres()` 共享同一连接；Rebuild 只接收已迁移 DB，不含 DSN、`autoMigrate`、`*Store` 或 `Close`
- [ ] 施工前六个端点的真实响应已存入 `evidence/baseline/`，施工后逐字节对质无差异
- [ ] `runengine` 生产代码的 import 图不含 `dialogue`
- [ ] `scripts/check-package-boundaries.sh` 通过，含 `go/types` 对 `*Store`／`*Server`／`*Worker` 的扫描
- [ ] `NewWorker` 工具清单与 handler 链相对顺序未改（diff 可证明）
- [ ] `expected.json` 与 `19v6-04` 零 diff
- [ ] `go test ./...`／`go vet ./...`／`go build ./cmd/...` 相对基线无**新增**失败
- [ ] 第 10.2 节活体全部退出码 0，含新增 lifecycle 的 ES／Milvus delete／move 实证及两条离线迁移；回滚、模型输入组合器、四入口 hooks 与拆分后的 align 测试通过
- [ ] 证据在 `tmp/104-dialogue/evidence/`
- [ ] 未引入 `common`／双 Store／双路由／build tag
- [ ] 开发模型交付：`验收记录.md` + 关键 diff 说明（接缝改动 vs 纯移动）

## 11. 交付物

1. 代码：`internal/{httpapi,app,dialogue}` + `runengine`／`cmd/yktako` 接缝改动 + `scripts/check-package-boundaries.sh` + 入库的 `scripts/acceptance/dialogue_hybrid_workspace_lifecycle_live.sh`
2. `tmp/104-dialogue/验收记录.md`（基线失败列表、命令、退出码、完成线勾选）
3. `tmp/104-dialogue/evidence/`（活体日志摘要）
4. **不**改 `doc/` 状态头（收口由主 Agent 在用户验收后同批更新 doc/53／README／16）

## 12. 所以这解决了什么

批次 1 之后，对话检索成为编译器可检查的独立包。主循环与预览仍通过同一个召回组合器看到 memory 和 dialogue 的结果。项目删除和会话移动仍在原事务里登记 Dialogue outbox：hybrid 开关和 chunk 删除都在 dialogue 里，调用方只把 `tx` 传进去。HTTP 与三条离线命令共用 cmd 组的同一组迁移 hooks，Rebuild 只接收已完成表结构自检的 DB，不存在跳过 Dialogue 迁移的生产旁路。后续 Flow／编排／记忆三批可以复用本批验证过的 `app`、信封、组合注入和事务端口，而不必再拆 `NewWorker`。
