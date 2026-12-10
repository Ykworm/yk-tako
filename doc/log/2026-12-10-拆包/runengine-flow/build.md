# 施工包：runengine 拆包 · 第 1 拆 flow（M5 修订版）· 施工记录

> **性质**：施工记录（原样留档）。**状态以同目录 [README.md](README.md) 与代码为准**——本包写成于施工前，其中「基线 786/1/7」等预期数字与施工实测不符，实测以 README 为准。
> 施工日 2026-12-10；当日验收并提交（分支 `feat/113-split-flow`，基线 main `0640dd4`）；push 冻结。
> 结果：四刀 M5-0…M5-3 全部落地；M5-4 验收 a/b/c/d 全绿（契约零字节变化、活体五场、三包测试、五检查脚本）；另按用户拍板并线修绿 doc/109 遗留三红（见 README「加刀」节）。
> 未做项：`flow_single_live.sh` 未判绿（脚本过期＋引擎 env 前置，非 113；env 前置已补 `scripts/acceptance/README.md`）；留档时 tmp/113-拆包/ 已按规矩删除，耦合矩阵原始产物随之清理。

---

# 施工包 M5（修订版）：runengine 拆包 · 第 1 拆 flow 的收尾

> 写于 2026-12-10，主 Agent 在 M1 收尾后自查发现 P0 后的修订。**本文是 M5 的权威施工面**，与 `handoff.md` §4 并读；handoff §4 的 M5-1…M5-4 若与本文冲突，以本文为准。

## 0. 本轮要解决的真实状态

M1–M4 主体已落盘，全仓 `go build ./...` 绿；`cmd/yktako` / `internal/flow` / `internal/config` / `internal/app` 四个包 vet＋测试绿；`internal/runengine` 测试编译红（M5-1 范畴）。

**但产品代码有一个 P0 功能回归必须先修**：flow 族 schema 的迁移调用点在拆包中丢失。

## 1. P0：flow schema 迁移调用点丢失（必须最先修）

### 1.1 现象与证据链

基线（tag `pre-runengine-split` = 0640dd4）里，core 的迁移入口负责建 flow 族 schema：

```go
// baseline internal/runengine/pgstore.go:980
func MigrateSchema(ctx context.Context, db *gorm.DB, hooks MigrationHooks) error {
	if err := withStartupDDLLock(db, func(tx *gorm.DB) error {
		return autoMigrateLocked(tx, hooks)
	}); err != nil {
		return err
	}
	return EnsureFlowV2Schema(ctx, db)   // ← 基线在这里建 flow schema
}
```

拆包后（当前 worktree HEAD）：

- `internal/runengine/pgstore.go:980` `MigrateSchema`：core 迁移后 `return nil`，原调用位置留了一行注释「flow 族 schema 已上移：组合根在 core 迁移后调 flow.MigrateSchema」——**注释在，调用没了**。
- `internal/runengine/pgstore.go:1000` `autoMigrate`：同样只剩 `return nil`（基线是 `return EnsureFlowV2Schema(context.Background(), db)`）。
- `internal/flow/flow_v2_schema.go:447` `flow.MigrateSchema`：实现完整（D-G 的 advisory lock 安全网也在，`flowSchemaLockKey` + `pg_advisory_xact_lock`），**但产品代码零调用点**。
- `cmd/yktako/main.go:357`（`-rebuild-dialogue-retrieval` 分支）：只调 `runengine.MigrateSchema`。
- 生产启动路径：`app.OpenStore` → `runengine.OpenStore`（`internal/runengine/store.go:288` → `autoMigrate`）→ **flow schema 从未被建**。
- durable 模式（`cmd/yktako/main.go:411` `runengine.OpenDurableStore`）走 SQLite、不迁 PG，本条不涉及。

### 1.2 后果

1. **空库起引擎**：flow v2 的表（flow_runs / flow_calls / flow_executions / flow_events / flow_notifications / flow_net_approvals 等）不会被创建 → 第一次调 flow 接口即报 `relation "flow_runs" does not exist`。
2. **存量库起引擎**：`MigrateFlowV2Schema` 的 v1→v2 迁移不会在普通启动路径发生（该入口是独立的 `-flow-v2-migrate` CLI，不受影响）；`migrateFlowHandoffSchema` 补的 Task↔Flow 横切字段也不会补。
3. `ErrFlowV2V1NeedsOfflineMigration` 这类「库里 schema 状态不对要人工迁移」的信号，普通启动时不再出现。

### 1.3 为什么现有绿测没抓到（写给接手者，别重复踩）

- `go build` / `go vet` 只到编译级，少一个调用语句不红。
- `internal/flow` 目前**零测试文件**，没有一条断言覆盖 flow schema。
- `internal/runengine` 的测试二进制**编译不过**（16 个 flow 测试文件待迁），而真正覆盖 `EnsureFlowV2Schema` 的 `flow_v2_schema_test.go` 正在这批待迁文件里。
- `internal/app/migrate_align_test.go` / `migrate_entries_test.go` 调的是 `runengine.MigrateSchema`，但**只断言 core 表**，不碰 flow 表。
- 契约快闸（`contract_test.go`）只钉字节，不连 PG。
- 活体验收（M5-4）尚未跑。

### 1.4 修法（D-G 原文已指定落点，不需要重新设计）

D-G 原文（`施工包-第1拆-flow.md:53`）：

> schema ensure 上移到 app、先 core.Migrate 再 flow.Migrate、SQL 与顺序不变，flow 侧 ensure 新增 advisory lock 安全网（D-G，**交付报告须点名这处新增**）

「上移到 app」＝ flow schema 的 ensure 责任从 core 上移到组合根。core 不得 import flow（方向单向是本拆包的完成线之一），所以调用点只能在 core 之上：`internal/app` 或 `cmd/yktako`。

**具体做法（按此实现，不需再设计）**：

1. `internal/app/app.go` 新增一个组合根迁移入口：

   ```go
   // Migrate 是 app 组合根的迁移入口：先 core 迁移，再 flow 迁移。
   // D-G：schema ensure 上移到 app、先 core.Migrate 再 flow.Migrate、SQL 与顺序不变。
   func Migrate(ctx context.Context, db *gorm.DB, hooks runengine.MigrationHooks) error {
       if err := runengine.MigrateSchema(ctx, db, hooks); err != nil {
           return err
       }
       if err := flow.MigrateSchema(ctx, db); err != nil {
           return fmt.Errorf("flow migrate: %w", err)
       }
       return nil
   }
   ```

2. `app.OpenStore`：`runengine.OpenStore` 成功返回之后调 `flow.MigrateSchema(ctx, store.Postgres())`（core 迁移已在 `runengine.OpenStore` 内部完成，顺序满足 core→flow）。失败要关 Redis 并返回错误，错误文案带 `flow migrate:` 前缀。

3. `cmd/yktako/main.go:357`（`-rebuild-dialogue-retrieval` 分支）：把 `runengine.MigrateSchema(ctx, db, hooks)` 换成 `app.Migrate(ctx, db, hooks)`，保持「core→flow」顺序。

4. `internal/runengine/pgstore.go:986` 与 `:1010` 两处**只留注释没留调用**的行：改成指向新落点的注释（例如「flow 族 schema 由 app.Migrate / app.OpenStore 在 core 迁移后调用 flow.MigrateSchema；core 不得 import flow」），不留误导性的「已上移」措辞。

5. 依赖方向核过：`internal/app` → `internal/flow` 无环（flow 只依赖 flowdriver / flowhost / runengine；dialogue 只依赖 httpapi / observability / runengine）。durable 模式不变。

### 1.5 抓得住这个 P0 的机器断言（必须落地，这是本条的核心交付）

1. **单测（快闸级）**：新增 `internal/app/migrate_flow_test.go`——用 `internal/testpg` 起一个空 PG，调 `app.Migrate(ctx, db, app.MigrationHooks())`，然后断言：
   - flow v2 表存在（至少 `flow_runs`、`flow_calls`、`flow_executions`、`flow_events`、`flow_notifications`、`flow_net_approvals`；以 `internal/flow/flow_v2_schema.go` 的 `FlowV2SQL()` 实际建的表为准，断言表名取自该 SQL，不要凭印象写）；
   - Task↔Flow 横切字段存在（`migrateFlowHandoffSchema` 补的列，以 `internal/flow/flow_v2_handoff.go` 实际 ALTER 的列为准）；
   - 第二次调用 `app.Migrate` 幂等不报错（对齐 `internal/app/migrate_align_test.go` 现有断言口径）。
2. **活体（引擎级）**：空库起一次引擎 → `SELECT to_regclass('public.flow_runs') IS NOT NULL` 为 true。落进 M5-4 的 flow 活体清单，不许只在单测里自证。

## 2. M5 步骤（修订后）

### 2.0 拆刀表（2026-12-10 追加：后台开发模型连败两次的处置）

handoff §5 坑 1 记：后台开发模型连续两次失败（一次 65 分钟、一次 29 秒，原因未明，疑似上下文过大）。**M5 整包丢给一个长后台任务这条路不要再走。**

两次失败是两种病，对策不同：
- **29 秒那次**：几乎立刻死 → prompt 太大（把 handoff／施工包／coupling 矩阵一起塞进 prompt）或要求互相矛盾。
- **65 分钟那次**：跑了很久才死 → 任务太大、没有明确完成线，在编译错误里绕圈。

处置：**按「一个可独立验收的用例」拆成 4 刀，串行执行；前 3 刀各一个新 agent，第 4 刀由主 Agent 自做验收。**

| 刀 | 内容 | 体量 | 验收锚（agent 自己能判红绿） | 执行 |
|---|---|---|---|---|
| M5-0 | P0 修复（§1.4）＋ app 包空库断言（§1.5） | 5 文件、约 100 行 | `go test ./internal/app` 绿且新断言真跑过；`go build ./...` 绿 | 新 agent |
| M5-1 | 17 个测试文件迁移（§2.2） | 10,253 行 | `go test ./internal/runengine` **真跑全绿**（不是「可编译」）；`ls internal/runengine/flow*.go` 空 | 新 agent |
| M5-2＋M5-3 | 22 条别名清理 ＋ size 闸脚本 | 22 条 ＋ 1 新脚本 | build 仍绿；size 闸判红演示通过 | 新 agent |
| M5-4 | 全量验收（§2.5） | — | — | **主 Agent 自做，不交给 agent** |

**为什么串行**：M5-0 与 M5-1 碰的文件不重叠，但两个 agent 在同一 worktree 各自跑 `go build`/`go test` 会看到对方的半成品编译错误并互相带偏——这个代价比一次派两刀更贵。

### 2.1 每个 agent 任务的防爆清单（写进 prompt，不许省）

1. **prompt 不贴 handoff／施工包全文**，只给绝对路径＋做什么＋完成线；子 agent 有工具，让它自己读盘。
2. 给死 worktree 路径（`/Users/yuweikang/dev/ykcode/learn/yk-tako-111`）、命令 cwd（`yk-tako-eino/`）、Go 前缀（`PATH="$HOME/sdk/go1.27.0/bin:$PATH"`）。
3. 给**可直接跑的验收命令**，让它自己看退出码，**不回传大段输出**（大输出回传是第二次爆的入口）。
4. 明说「不要通读 flow 产品代码（19,811 行）」，用编译器当导航；只读两张表：`tmp/113-拆包/coupling/out/export_whitelist.txt`（131 条 core 符号白名单）与 `internal/runengine/export_aliases.go`（22 条别名）。
5. 明说迁移途中的 `undefined: <符号>` 是「这个符号正住在还没搬的文件里」，**不许补假别名**（唯一例外：白名单 131 条里确有该符号时，按白名单处理）。
6. 禁止事项逐条列：子仓一字符不许动；不 commit／push；不调 `DELETE /api/dev/reset`；不写死端口、不杀用户自己的实例（起引擎前先 `lsof`）；验收参数化（`TAKO_BASE`／`TAKO_ENV`／`TAKO_PG_DSN`）。
7. **一个 agent 一刀**，不给「顺便优化一下」的空间；不追加新需求。

### 2.1b M5-1 尾部的设计（2026-12-10 12:40 主 Agent 拍死；这一段不许再设计）

M5-1 的机械迁移已落盘且 `internal/flow` 测试全绿。剩下一个尾巴：**core 侧协调钩子的 nil 缺口 ＋ `TestNotificationAttemptNumbering` 的归属**。

**事实**：D-C 把协调实现迁到 flow 后，core 的 `Store` 持有 5 个 flow 钩子字段（`store.go:95-101`）。`tasktools.go:138` 对 `flowHandoffPrepare` **有 nil 检查**（`errors.New("flow handoff 未装配")`），但 `flowCoordinationBuild` / `flowCoordinationCreate` 的两个调用点（`agent_task_delivery.go:269`、`agent_task_recovery.go:337`）**没有 nil 检查** → flow 未装配时**空指针 panic**。基线（0640dd4）上 flow 代码同包、直接调用，永远非 nil，所以这是 113 拆包引入的回归。`internal/runengine` 的 `TestNotificationAttemptNumbering` 现在就 panic 在 `agent_task_delivery.go:269`。

**归属判定**：这个测试验的是「协调 run 认领 ＋ attempt 编号」。attempt 行是 **flow 的 `CreateCoordinationAttempt` 写的**（`internal/flow/coordination.go:26`），core 只算 `MAX(attempt)+1`；**flow 包里没有 coordination 的专门测试**——这个 core 测试是协调实现的**唯一端到端覆盖**。留在 core 只能靠测试替身，替身会抄一遍 flow 的逻辑、覆盖就空了。**所以它必须跟实现走，迁到 flow 包。**

**A. core 侧 nil 加固（2 处）**
- `internal/runengine/agent_task_delivery.go` 的 `claimNotification` 内、`internal/runengine/agent_task_recovery.go` 的同名路径内，在调 `flowCoordinationBuild` 之前加 nil 检查，形态与 `tasktools.go:138-140` 同形：`errors.New("flow coordination 未装配")`。
- 语义：返回错误 → 事务回滚 → 通知留 pending → 下一轮重试（fail closed）。生产环境 flow 必装配（`cmd/yktako/main.go` 的 flow 装配段），durable 模式不建 TaskScheduler，这是安全网不是常规路径。

**B. `PlanEnv` 别名**
- `internal/runengine/export_aliases.go` 的 type 块加一行 `PlanEnv = planEnv`（与既有 `Principal = principal` 同形）。
- 理由：`CreateAgentTask(ctx, p principal, cmd CreateTaskCommand, env planEnv)` 的两个参数类型在 core 里都未导出，flow 包无法命名 → 无法调用 core 的造任务接口。

**C. `TestNotificationAttemptNumbering` 迁到 flow 包**
- 删：`internal/runengine/agent_task_recovery_test.go` 里的 `TestNotificationAttemptNumbering` **这一个函数**。同文件的 `attemptCount` / `mustExec` / `notifStatus` / `notifClaimRun` / `deliveryState` **保留**（`orchestration_journey_test.go` 也在用）。
- 新增：`internal/flow/flow_v2_coordination_test.go`（package flow）。
- flow 侧要重写的帮手（原型位置全给了，照抄语义；core 侧原件一律保留）：
  1. `seedTaskEnv(t, s, name)`（原型 `internal/runengine/agent_task_store_test.go:45`）：core 用 `s.db.Create(&AgentDefault{...})` ＋ `s.CreateWorkspace(...)` ＋ `newSessionID()` ＋ `s.db.Create(&Session{...})`。flow 侧：`AgentDefault` / `Session` 是 core 导出类型 ✅；workspace 用 `s.core.CreateWorkspace(ctx, testOwner.TenantID, testOwner.UserID, name)` ✅；会话 ID 用 `runengine.NewRowID`，**前缀先照 `internal/runengine/server.go:2035` 的 `newSessionID()` 抄**（不许猜）；`Kind` 用 `"chat"`（core 的 `sessionKindChat = "chat"`，见 `internal/runengine/agent_task_types.go:153`）；插行用 flow 自己的 `s.db`（同一个库）。
  2. 通知插入：core 的 `insertNotificationTx` 是 core 未导出方法（`internal/runengine/agent_task_scheduler.go:236`）。flow 侧照抄那条 INSERT 的 SQL 原文，用 `s.db.Exec(...)`，ID 用 `runengine.NewRowID("an_")`，保留 `ON CONFLICT (dedup_key) DO NOTHING`。
  3. `attemptCount` / `mustExec` / `notifStatus` / `notifClaimRun`：从 `internal/runengine/agent_task_recovery_test.go`（:82 `mustExec`、:89 `attemptCount`、:94 `notifClaimRun`）照抄到 flow 侧；`*runengine.Store` 换成 flow 的 `*flow.Store`；core 的未导出类型换成 `runengine.AgentNotification` / `runengine.AgentOrchestration`；SQL 里的未导出常量（`notifStatusPending` 等）**先在 core 里查真实值，照抄字面量或已导出别名，不许猜**。
  4. 「认领退回 pending」：core 的 `s.revertDeliveryClaim(ctx, l1)` 是 core 未导出方法（`internal/runengine/agent_task_delivery.go:369`，13 行事务）。flow 侧照抄那段 SQL（`claimed → pending`、`claim_run_id=''`、`claimed_at=NULL`；`l.Kind != NotifKindOrchFinished` 时不写编排组），用 flow 的 `s.db`。
  5. `ts := &TaskScheduler{store: s}` → `ts := runengine.NewTaskScheduler(s.core, nil, 0)`（`NewTaskScheduler` 是纯结构体构造、不解引用 worker；`claimNotification` 只用 `ts.store`）。`s.core` 是 flow 包内的未导出字段，同包可访问 ✅。
  6. `s.CreateAgentTask(ctx, testOwner, cmd, planEnv{})` → `s.core.CreateAgentTask(ctx, testOwner, cmd, runengine.PlanEnv{})`（`PlanEnv` 见 B；`CreateTaskCommand` / `Principal` 已导出 ✅）。
  7. `testOwner` flow 侧已有（`internal/flow/flow_testhelpers_test.go`）✅ 不用重写。

**这一段是拍死的施工面，接手者照做即可。遇到本段没覆盖的阻塞点，停下来报告，不要自行探索替代方案。**

### 2.2 M5-1 为什么内部不切两刀
已实测 17 个文件之间的横向依赖：耦合集中在 4 个「定义方」——

| 文件 | 定义的共享符号 | 被几个文件用 |
|---|---|---|
| `flow_v2_store_test.go` | `seedFlowStoreRun` / `seedFlowStoreExecution` | 5 / 4 |
| `flow_v2_handoff_test.go` | `crosscutWorkspace` | 5 |
| `flow_v2_proxy_test.go` | `flowProxyTestRoot` / `flowV2UnixClient` / `proxyRouteConfigForTest` | 各 1 |
| `flow_v2_acceptance_test.go` | `clearFlowAcceptanceEnvironment` | 1 |

其余 13 个文件不定义任何被别文件使用的符号。

**但切开会必然有一边断**：把定义方先搬走，仍在 runengine 的使用方立刻报 `undefined: seedFlowStoreRun`；把使用方先搬走，它在 flow 包里引用 runengine 的未导出符号（无别名可指）同样报 undefined。**17 个文件要么一起搬，要么两边都红**——M5-1 在「最后一步变绿」这件事上是原子的。

10,253 行属机械活：搬进 `package flow` 后 flow 产品符号是裸名直接可用（**不需要通读那 19,811 行产品代码**），要处理的只有两类——core 符号加 `runengine.` 前缀；core 的 6 个测试 helper（`newTestStore`／`testLease`／`testTTL`／`testOwner`／`count`／`mustAcquire`）在 flow 侧按导出 API 重写（D-H）。

**M5-1 最大的陷阱（不写进 prompt 必踩）**：迁移途中冒出 `undefined: seedFlowStoreRun` 这类错误时，那**不是**「缺别名」，而是「该符号正住在我还没搬的那个文件里」。agent 大概率会去 `export_aliases.go` 补一堆假别名，把 core 撑大、把单向方向搞乱。

### M5-0 P0 修复（本次新增，先做）
按 §1.4 改完 + 按 §1.5 落两条断言。
**完成线**：`go build ./...` 绿；`go test ./internal/app ./internal/runengine ./internal/flow ./cmd/yktako ./internal/config` 全绿（runengine 的红是 M5-1 造成的，M5-0 结束时允许它仍红，但 `internal/app` 必须绿且新断言必须真跑过）；空库起引擎后 `flow_runs` 存在。

### M5-1 测试迁移（主体）
- 迁 **17 个**文件到 `internal/flow/`（`package flow`）：runengine 里现存的 16 个 `flow*_test.go` ＋ **`profile_flow_mount_test.go`**（实为 flow 测试，用 flow helper 测 `assembleFlowMounts`）；`overflow_test.go` 与 flow 无关**不迁**；`flow_v2_schema_test.go` 的 **`flowv2isolated` 构建标签保留**。
- 引用修正：裸名直接可用（同包了）；对 core 符号经 `runengine.X`（别名/导出）；**D-H**：6 个 core 测试 helper（`newTestStore`/`testLease`/`testTTL`/`testOwner`/`count`/`mustAcquire`）在 flow 测试侧基于导出 API 重写（`testpg` 已是独立包可直接 import）；`contract_test.go` **留 core 一个字节不改**。
- **验收锚（比 handoff 更严）**：迁完 `go test ./internal/runengine` 必须**真跑起来并全绿**，不是「可编译」。`contract_test.go` 在这个包里，它绿才等于「契约 786 零字节变化」这句被机器断言守住。`ls internal/runengine/flow*.go` 为空。

### M5-2 别名清理
**14:11 实测修正：这一刀是空操作。** `internal/runengine/export_aliases.go` 的 **31 条别名全部在 `internal/flow` 侧有引用**（含 `_test.go`），一条都没删——**该文件零改动**。handoff §4-M5-2 的「22 条别名清理」这个完成线**没有对象可清**，口径作废。

已完成的部分：core 侧 3 个死 helper（`attemptCount` / `notifClaimRun` / `deliveryState`）已从 `internal/runengine/agent_task_recovery_test.go` 删除（迁走后 0 调用点）；`notifStatus` / `mustExec` / `seedFailedDelivery` 仍有调用点，保留。

**另一条记录**：core 自己的 `server.go:64,69,81,89` 的 Attach 钩子签名就在用导出的 `Principal` / `AssembleError`——这两条别名**不是纯 flow 面向**，删了会打断 core。

### M5-2 别名清理（原文，保留作历史口径）
**12:55 更正**：M5-1 之后 `internal/runengine/export_aliases.go` 是 **31 条别名**（原 22 ＋ M5-1 加的 9 条：3 类型 `PlanTask`/`PlanLink`/`AgentTaskClaim`、1 常量 `WorkspaceModeIsolated`、4 error 变量 `ErrNotifNotFound`/`ErrNotifNotRetryable`/`ErrNotifArtifactInvalid`/`ErrTenantFull`、1 类型 `PlanEnv`）。handoff 写的「131 个」是 `coupling/out/export_whitelist.txt` 头注里的 **core 符号白名单数**（131 个 flow **产品代码**用到的 core 未导出符号），不是别名条数。

**判据（12:55 修正）**：原判据是「逐别名 grep `internal/flow` **产品文件**，零引用即删」——**错的**。M5-1 把 17 个测试文件搬进了 flow 包，flow 的**测试**也开始引用 core 的未导出符号；按旧判据会把那 9 条全删掉、连带打断 flow 测试。**正确判据：逐别名 grep `internal/flow` 整个目录（含 `_test.go`），零引用即删。**

另外两项：
- **删 core 侧 3 个死 helper**：`attemptCount`、`notifClaimRun`、`deliveryState`（迁走后 core 侧 0 调用点，调用全在 flow 侧）。注意 `notifStatus` / `mustExec` / `seedFailedDelivery` **仍有调用点，保留**。
- **D-I 白名单的边界要记一笔**：`export_whitelist.txt` 的 131 条只覆盖 flow **产品代码**，不含 flow **测试**；M5-1 之后 core 需要额外导出 9 条别名 ＋ 2 个转发包装（`TaskScheduler.ClaimNotification`、`Store.PrepareTaskWork`）。Go 没有方法别名，跨包调 core 未导出方法**只能加转发包装**，这是唯一通路。交付报告要点名这 11 条新增导出。

删完 `go build ./...` ＋ `go test ./internal/runengine ./internal/flow` 必须仍绿。

### M5-3 size 机械闸（2026-12-10 15:15 用户拍定口径：**豁免清单制**）

**红线的原意**（施工包 §3.4 第 5 条原文）：「注入胶水实测 160–240 行，『全仓净增 ≤200』放宽为 **≤400 且逐处点名**」；§7 的意图是「防借拆包塞私货」。

**实测**（基线 tag `pre-runengine-split`＝0640dd4；口径：`yk-tako-eino/` 子树内、非测试 `.go`、不含 `third_party/`）：
- 逐文件求和口径：基线 **87,119** → 当前 **87,521** ＝ **净增 +402**（超 400 两行）
- 拼接口径：基线 **87,094** → 当前 **87,496** ＝ 同样 **+402**
- M1 收尾时（纯拆包、无 M5 修复）是 **+332**，在线内。**+402 里的 +70 是 M5-0/M5-1 引入的**：P0 修复接线、9 条新别名、2 个转发包装、nil 加固、注释改写。
- 逐文件净增为正的既有文件：`internal/runengine/store.go` +61、`server.go` +48、`types.go` +46、`internal/app/app.go` +22、`cmd/yktako/main.go` +14、`agent_task_scheduler.go` +10、`workspace_engine.go` +7、`agent_task_recovery.go` +6、`tasktools.go` +3、`agent_task_types.go` +3；新建文件合计 +20,100（flow 包 19,811 ＋ `contract_views.go` 185 ＋ `export_aliases.go` 65 ＋ `run_box.go` 39）。

**用户拍定的口径**：**豁免清单制**——拆包胶水的 400 预算不动，M5 为「修 P0 ＋ 让测试归位」新增的行**逐文件具名豁免**；豁免量按上限算，超出声明的部分仍进 400 总账。

#### 落点

- **新建 `scripts/check-package-size.sh`**（可执行）——管规则 ②③。
- **新建 `scripts/package-size-exemptions.tsv`**（入库）——规则 ③ 的豁免清单。
- **规则 ① 加进已有的 `scripts/check-package-boundaries.sh`**（不新建重复逻辑）：那里已有同款规则「runengine 包内 `_test.go` 不得 import dialogue」，加一条「runengine（含 `_test.go`）不得 import `internal/flow`」。理由：那条脚本就是「包依赖边界检查」，flow 单向属于同一家。

#### 规则 ①（单向）：runengine 不得 import internal/flow

`internal/runengine`（**含 `_test.go`**）里任何文件出现 `"yk-tako-eino/internal/flow"` 的 import 即红。放 `scripts/check-package-boundaries.sh`，与既有 dialogue 那条同形。

#### 规则 ②：非测试单文件 ≤1200 行（豁免清单内联在脚本里）

首版豁免清单＝**拆后仍超 1200 行的文件**（主 Agent 实测，共 10 个；注意**有一半在 flow 包**——它们是随迁过来的既有大文件，本来就超标）：

| 文件 | 当前行数 | 理由 |
|---|---|---|
| `internal/flow/flow_v2_runtime.go` | 2192 | 随迁过来的既有大文件，后续拆 flow 时消 |
| `internal/runengine/server.go` | 2049 | 核心 HTTP 面，后续拆 core 时消 |
| `internal/runengine/product_api.go` | 1915 | 核心产品 API 面，后续拆 core 时消 |
| `internal/flow/flow_v2_process.go` | 1860 | 随迁过来的既有大文件，后续拆 flow 时消 |
| `internal/flow/flow_v2_store.go` | 1675 | 随迁过来的既有大文件，后续拆 flow 时消 |
| `internal/runengine/worker.go` | 1571 | 核心 worker 面，后续拆 core 时消 |
| `internal/runengine/pgstore.go` | 1520 | 核心迁移面，后续拆 core 时消 |
| `internal/flow/flow_v2_driver.go` | 1358 | 随迁过来的既有大文件，后续拆 flow 时消 |
| `internal/runengine/store.go` | 1316 | 核心存储面，后续拆 core 时消 |
| `internal/flow/flow_v2_runtime_store.go` | 1313 | 随迁过来的既有大文件，后续拆 flow 时消 |

判定：任何**不在**清单里的非测试 `.go` 文件超过 1200 行即红。清单在脚本里内联（纯名单＋理由，后续拆再消时改脚本）。

#### 规则 ③：全仓非测试行数净增 ≤400（减去豁免）

- 基线：tag `pre-runengine-split`。**脚本运行时从 git 解基线**，不硬编码数字（口径会随代码微调，硬编码会假红）。
- 行数口径：`yk-tako-eino/` 子树内、文件名不以 `_test.go` 结尾、路径不含 `third_party/` 的 `.go` 文件**逐文件行数求和**。**基线与当前必须用同一套算法。**
- 基线怎么取：`git ls-tree -r --name-only pre-runengine-split -- yk-tako-eino` 取文件列表（过滤 `.go`／去 `_test.go`／去 `third_party/`），逐个 `git show pre-runengine-split:<仓库相对路径> | wc -l` 求和。**注意 `git ls-tree` 给的是仓库相对路径（带 `yk-tako-eino/` 前缀），与 `find` 的相对路径差一级，脚本里要归一。**
- 当前怎么取：`cd yk-tako-eino && find . -name '*.go' ! -name '*_test.go' -not -path './third_party/*'`，逐文件 `wc -l` 求和。
- **豁免清单 `scripts/package-size-exemptions.tsv`**（每行：路径 `<TAB>` 允许净增行数 `<TAB>` 理由；`#` 开头是注释）——**首版内容（逐字照抄这四条）**：

```
internal/app/app.go	22	D-G 组合根接线：app.Migrate（core→flow 顺序）＋ OpenStore 建 flow 族 schema（修 P0）
internal/runengine/export_aliases.go	20	M5-1 迁测试后新增的 9 条别名与其注释（PlanEnv/PlanTask/PlanLink/AgentTaskClaim/WorkspaceModeIsolated/4 个 error 变量）
internal/runengine/agent_task_recovery.go	6	D-C 协调钩子 nil 加固（flow 未装配时 fail closed，不空指针）
internal/runengine/workspace_engine.go	4	转发包装 PrepareTaskWork：flow 侧测试要按真实执行链提交 Task 结果
```

- **豁免量计算**：对每条，算「该文件当前行数 − 基线同文件行数（基线无此文件则 0）＝实际净增 D」，豁免计入 **`max(0, min(声明值, D))`**。
  - **声明值是上限**：文件以后再长，超出声明的部分**要进 400 总账**（不许白占预算）。
  - `D < 声明值` 时打一条 WARN（清单偏大／文件缩小了），**但不判红**。
- **判红条件**：`全仓净增 − Σ豁免量 > 400` → 红。
- 按上表：豁免合计 22＋20＋6＋4 ＝ **52**，净增 402 − 52 ＝ **350 ≤ 400** ✅（留 50 行余量）。
- 脚本要**打印**：基线行数、当前行数、总净增、每条豁免的（声明值／实际净增／计入量）、豁免合计、剩余预算——让判红原因一眼可见。

#### 接入

- AGENTS.md「构建与测试」节加一句：收尾跑 `scripts/check-package-size.sh`（与 `check-master-plan.sh`／`check-doc-layout.sh` 并列）。
- **doc/16 与 doc/README 的落点同步放 M5-4**（连同留档一起做）。本刀不碰 doc/。

#### 判红演示（M5-4 的交付证据，脚本写完先自测）

- ①：往 `internal/runengine` 某文件临时加 `import "yk-tako-eino/internal/flow"` → `check-package-boundaries.sh` 红。
- ②：把某个**不在** ② 清单里、当前 <1200 行的文件临时加长到 >1200 → `check-package-size.sh` 红。
- ③：往某个**未豁免**的文件临时加 50 行 → `check-package-size.sh` 红。
- 三处还原后 `shasum` 与改前一致。

### M5-4 全量验收
- `go test ./internal/runengine ./internal/flow ./internal/config ./internal/app ./cmd/yktako`、子仓 `go test ./...`、web typecheck/build、四检查脚本 ＋ 新 size 闸。
- **`assert_contract.py` 全量**（基线 786 / 1 / 7，84 环境项同口径，起法见 `scripts/acceptance/README.md`，隔离引擎先 `lsof`）。
- **flow 活体至少五场**：single / publish / net_wait / crash / multireplica；其余 `flow_*_live` 如实登记（跑没跑、为什么）。
- **空库建表活体**（§1.5 第 2 条）：空库起引擎 → `flow_runs` 存在。
- **size 闸判红演示**：临时加 import 判红后还原，`shasum` 一致。
- 行数对账表 ＋ 净增逐处点名（**用 size 闸自己算出来的数，见 §3**）。
- D-G 的 `MigrateSchema` advisory lock（flow 侧 `flowSchemaLockKey`）在交付报告点名。

## 3. 行数对账：净增是 +332，不是 +349

主 Agent 逐目录实测（基线 tag `pre-runengine-split` vs 当前 worktree，非测试行数）：

| 目录 | 基线 | 现在 | 差 |
|---|---|---|---|
| cmd | 1551 | 1548 | -3 |
| internal/flow | 0 | 19811 | +19811 |
| internal/runengine | 74791 | 55315 | -19476 |
| 其余包（app/config/dialogue/flowdriver/flowhost/httpapi/observability/testpg） | — | — | 0 |
| **全仓净增** | | | **+332** |

handoff §3 写的 +349 是**死代码清除之前**算的数：差的 17 行正好是 `cmd/yktako/flow_runtime.go` 这一刀（基线 349 行 → 现在 332 行，删的是 `attachFlowRuntime` ＋ `flowRuntimeAttacher` 旧注入面残骸）。
**M5-3 的 size 闸自己算基线快照；M5-4 的报告用闸算出来的数，不要手抄 349。**

另：core 侧还有一处 handoff 没记的拆分——基线 `internal/runengine/flow_steps.go` 已删，其 ctx 身份盒部分进了**新增的 `internal/runengine/run_box.go`（39 行，未跟踪文件）**，`FlowPlanningRunBox` / `FlowAgentRunBox` 两个 ctx 标记盒在此。这是 core 净增的一部分，**M5-4 的「胶水逐处点名」必须包含它**，否则行数对账表少一项。

## 4. 禁止事项

1. 子仓 `third_party/yk-tako-mem` 一个字符不许动；`git status` 里子仓应始终干净。
2. 不许改 `contract_test.go`（留 core，一字节不改）。
3. 不许给 `export_aliases.go` 加反向别名（它是单向的：只解决「flow 引用 core 未导出符号」，救不了「core 测试裸引用 flow 未导出类型」——那只能靠 M5-1 把测试迁进 flow 包）。
4. 不许为了「让测试过」而删断言或放宽阈值。
5. 不许调 `DELETE /api/dev/reset`（全库 TRUNCATE）。要清测试数据用带 WHERE 的定向 DELETE，或起一次性实例。
6. 活体验收必须用隔离库/隔离端口（`TAKO_BASE` / `TAKO_ENV` / `TAKO_PG_DSN` 参数化），不许写死本机路径与端口；起引擎前先 `lsof` 查端口占用，别杀用户自己的实例。
7. 不自动 commit / push（按纪律等用户验收后定粒度）。

## 5. 完成线（修订后）

1. **P0 已修**：flow schema 在普通启动路径被建/被迁；`internal/app` 有一条机器断言证明空库调 `app.Migrate` 后 flow v2 表存在；空库起引擎后 `flow_runs` 存在。
2. `internal/flow` 成立：flow 逻辑全迁、DTO 段留 core（`contract_views.go`）；`ls internal/runengine/flow*.go` 为空。
3. 方向单向：runengine（含测试）不 import internal/flow（size 闸判红项）。
4. 回归全绿：**契约 786 零字节变化由真跑起来的 `contract_test.go` 守住**（不是「可编译」）、flow 活体（含空库建表）、宿主 / 子仓 / web / 检查脚本。
5. 行数对账：runengine 74,791→55,315 ✅；全仓净增 ≤400（实测 **+332**）逐处点名，且点名项含 `run_box.go`。
6. size 闸上线 ＋ 文档一句。
7. 交付报告必须点名：D-G 的 flow 侧 advisory lock 新增、本轮 P0 的修复与断言、22 条别名的清理结果。
