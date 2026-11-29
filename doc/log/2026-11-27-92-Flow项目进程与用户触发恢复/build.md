> 性质：**施工记录**（施工包原样归档，冻结；只回答「当时怎么施工的」，与 `doc/NN` 冲突以 `doc/NN` 为准）。
> 状态：以同目录 `README.md` 与代码为准；结论提炼见 [README.md](README.md)。
> 结果：✅ 已落地收口（2026-11-27）：macOS 全量契约与活体验收通过（契约 626/0/5、真实模型抽验 37/0、崩溃 203、双副本 55、沙箱 32、通知 72、生命周期 66）。
> 未做项：Linux 专用单测未在 Linux 执行、真机 cgroup 活体未跑（仅完成交叉编译）。
> 归档：2026-11-29 自 `tmp/92-Flow项目进程与用户触发恢复` 搬入；相对链接已按新位置校正。

---

# doc/92 Flow 项目进程与用户触发恢复 · 施工包

> 性质：施工包，待用户交审。  
> 方案真源：`doc/92-动态工作流Flow-项目进程与用户触发恢复.md`。用户已确认方案，但本施工包尚未批准。  
> 状态：未施工。本文所有 JSON、DDL、帧都是**待实现的目标契约**，不是已经 curl 到的字节。  
> 日期：2026-11-26。

## 0. 一句话完成线

用户在一次普通 `/flow` 规划会话里提交 Starlark 脚本后，Flow 不再伪造子会话或子 run；引擎从 PG 领取任务，启动独立 Driver 进程，Driver 启动脚本宿主和真实子代理进程。子代理通过项目目录与 PG 共享工作成果，通过 Driver 内的本机模型代理使用模型。A、B 任一失败时不再执行 C，等在途调用收尾后进入 `waiting_user`；用户回父会话，用看板 Task 或 `start_flow(recoveryOf=...)` 接手。脚本成功时归一最终结果并按 doc/89 发布。面板、通知、用量、配额、删除保护、发布互斥、崩溃清扫和双副本验收必须同批完成。

只交执行器、只交表、只交页面、保留 Node/QuickJS 旧链、或让失败 Flow 自动继续，均不算完成。

## 1. 背景、病灶与完整业务链路

### 1.1 病灶

v1 把一个 Flow 调用做成会话里的 run。这个借用同时带来了五件看似免费的能力：run 结束时记 token、项目发布时躲活 run、删项目时躲活 run、租户并发计数、文件锁与工具上下文。doc/92 不再借用 run 后，这五件事不会自动消失：子代理仍会消耗模型 token，仍会写项目，仍可能撞上项目删除和发布，仍需要跨副本限额，仍要读写文件和执行 bash。若施工包只写“子代理自己连 PG”，却没有逐项定义写入者、事务和权限，就会出现 token 漏记、配额被绕过、删除时进程仍在写盘、发布与子代理互相覆盖。

另一条病灶是恢复：旧方案让 Flow 引擎在失败后继续规划、继续跑。用户已经看到失败结果，却不知道后台还会做什么，也不知道谁对下一笔模型费用负责。doc/92 把恢复交还用户：失败先停在一个可见状态，用户回父会话后明确选择 Task 或新 Flow。

### 1.2 业务链路

```text
用户在 /flow 会话提交目标
→ 普通规划 run 调 start_flow，静态检查 Starlark 并校验 allowAgents；每次 call 受理时冻结当时生效的 Agent 规格
→ PG 创建 Flow=queued，发 flows_changed 与调度 Wake
→ 调度循环 Claim，PG 创建 execution=running，fork/exec Driver
→ Driver 启动脚本宿主；宿主按脚本发 call
→ Driver 检查日额度、预留存储、分配窄 PG 角色、启动子代理进程
→ 子代理连 PG 读本 call 与 Agent 规格，经本机模型代理逐枪调用模型
→ 工具写项目 runtime/flows；模型回执与进度同事务写用量和调用行
→ 子代理原子写结果文件，再同事务写调用终态并释放存储预留
→ Driver wait 子代理、清进程组/叶子、确认调用终态
→ 宿主继续下一条脚本，或失败后停止发后续 call
→ 成功：Driver 写 execution=succeeded，supervisor 确认组空后写 Flow=succeeded，doc/89 发布
→ 失败：Driver 写在途收尾并置 Flow=settling，execution 落终态
→ supervisor 确认组空后写 Flow=waiting_user，同事务写 flow_waiting 通知
→ 用户回父会话：CreateTask(sourceFlowId) 或 start_flow(recoveryOf)
→ 接手事务置旧 Flow=handed_off、销等待通知；新 Task 或新 Flow 独立执行
→ 用户放弃 waiting_user：abandon → stopping → supervisor 确认空后 stopped
```

PG 是跨进程共享业务状态的真源；项目 `runtime/flows/` 是大结果与过程文件的真源；Driver 内存只保存短期进程句柄、模型代理路由与 call 票，不作为恢复依据。

## 2. 已确认选择、范围与非目标

### 2.1 按 doc/92 执行，不再改方案

- 同一二进制承担普通引擎、Flow Driver、脚本宿主、Flow 子代理四种模式。
- Driver、脚本宿主、每个子代理都是独立 OS 进程；Eino Agent 在子代理进程内运行。
- 脚本语言是 Starlark，不是 Node、QuickJS 或 JavaScript。
- 子代理不创建、不借用 `sessions/runs`，不出现在会话运行列表里。
- 父会话与来源规划 run 保留为 Flow 的归属和“去会话处理”入口。
- PG 保存 Flow、execution、call、事件、通知、用量回执、资源快照与接手关系。
- 大结果、transcript、长命令输出和内部结果文件写项目 `runtime/flows/`。
- Driver↔脚本宿主保留私有控制通道；Driver↔子代理没有业务帧。
- 模型密钥只在 Driver/Flow 引擎内解封；子代理只拿 call 票，不拿厂商 API key。
- 失败不在 Flow 引擎内自动恢复。恢复单位是用户父会话里的 Task 或新 Flow。
- 正常发版停 Claim、有界排空；不跨副本接管 running Driver。

### 2.2 本施工包钉死的选择

1. **发布静默**：活 run 与活 Flow 写入方取并集。doc/89 的 Flow 发布也走项目发布锁；锁忙时留 `pending`，由 reconcile 再领，不直接 `blocked`。
2. **删除忙保护**：所有非终态 Flow 都挡删除，包括 `settling/waiting_user/handed_off`；即使没有活进程，也保留恢复入口和历史引用。`stopped` 不挡；`succeeded` 仅在发布已收尾时不挡，`succeeded+pending/publishing` 仍挡，`blocked` 表示发布失败且无自动发布任务，可删。
3. **租户上限**：保留 `-flow-max-drivers`，默认 8。统计同一租户 `flow_executions.status='running'` 的行，不统计 `queued`，跨副本在 PG 事务内计数。
4. **工具 ctx**：本期只给文件读取/编辑、`get_time`、前台 `bash`。前台 bash 等命令自然退出，不设固定墙钟；停止或资源超限才杀组。记忆、技能、MCP、网络搜索/抓取、后台 bash、Flow 嵌套与恢复工具全部禁给。
5. **存储预留**：每个 call 默认预留 32 MiB，可配；每个 execution 最多 256 MiB。业务 `succeeded/failed` 与释放同一事务；`interrupted/cancelled` 必须等 Driver/启动对账确认进程组已空后再幂等补偿，避免进程仍写盘时先释放额度。
6. **数据库权限**：每个 call 使用独立 PG role，只可执行本 call 的 SECURITY DEFINER 函数；不授予任何表 DML，也不授予任意 advisory lock 能力。
7. **用量防伪**：模型代理对每枪 usage 回执签名并先落本 call 私有 spool；Driver 直接入账，子代理收到响应尾部回执后也可重复提交，PG 验签、按 receiptId 去重，并与进度同事务落账。
8. **网络与文件隔离**：Linux 每 call 独立网络命名空间与 Veth，只放行本机 PG TCP 转发入口；macOS 用 seatbelt 加动态 `localhost:<port>` 规则与同样的转发入口。文件由 bwrap/seatbelt 强制限制为 content 与本 call 可写、当前项目 runtime 只读；两者都默认拒绝公网，不提供“沙箱不可用就放开”的路径。
9. **Flow 执行行**：只在 Claim 成功时创建 `flow_executions`，创建 Flow 时不预建 execution。
10. **`settling` 写入者**：只有正在运行该 execution 的 Driver 可写；supervisor 不拿它当恢复状态。
11. **发版排空**：PG 记录按 `binary_build_id` 的排空请求；新 build 可 Claim，旧 build 停领。同一 build 默认排空 10 分钟，可配。
12. **旧契约**：`/steps`、pause/resume/resolve/continue 下线；旧页面不再保留半套字节。
13. **去会话处理**：纯前端跳转，不新增 `open_session` 后端状态变更。
14. **管理页与累计脚本 CPU 限额**：本期不做。资源快照仍在 Flow 详情展示；macOS RSS 是软限制，不冒充 cgroup 硬限制。

### 2.3 非目标

- 不做 Flow 自动重试、自动重放、`past()`、 recovering、continue 或恢复规划器。
- 不创建 Flow 子会话、Flow 子 run 或 Flow 专属聊天进程。
- 不做 Flow 嵌套，不做无 `recoveryOf` 的普通主 Agent 直接创建 Flow。
- 不做 Node/QuickJS/WASM 兼容层，不做 v1 数据迁移，不做双读双写。
- 不做浏览器 push、邮件、IM；通知只做应用内。
- 不做 MCP、技能、记忆工具进入 Flow 子代理。
- 不做跨副本接管旧 Driver，不做共享盘重构，不把 PG 黑板换成 Redis 或管道。
- 不把 `waiting_user/handed_off` 自动变成 `succeeded`，不自动发布旧 Flow 的恢复结果。

## 3. 现状接缝与施工面

### 3.1 改写/删除

| 现有位置 | 现在的问题 | 施工动作 |
|---|---|---|
| `internal/runengine/flow_types.go` | v1 状态、step、incident、run 借用字段 | 按 §5 重写；删 `FlowStep`、incident 字段 |
| `flow_store.go` | v1 四表与旧 CHECK；没有 execution | 换成 §5 schema、Claim、状态事务与对账 |
| `flow_steps.go` | 旧 step 状态机、尾行重放与 `flowFinishSucceeded` 直写 Flow 成功 | 整文件删除；step/epoch 写入路径不得残留，Flow 成功只归 supervisor |
| `flow_service.go` | goroutine Driver、Node/QuickJS 预检、旧 reconcile | 改为 PG 调度循环 + `exec.Cmd` Driver + supervisor |
| `flow_api.go` | steps/pause/resume/resolve；stop 直接杀本地 runner | 只留 §12 端点；stop 只写 PG 意图 |
| `flow_tools.go` | 只有 flow 规划 run 能创建；无 recoveryOf | 普通主 Agent 仅恢复分支可见；Task 关联；删旧回执修复 |
| `flow_incident.go` | 在引擎装配子 run、旧工具池 | 删除子 run 装配；提取可复用的模型解析与 Agent 规格逻辑 |
| `flow_box.go` | Flow 子 run 专用盒 | 删除 |
| `flow_publish.go` | 单行 CAS，不查项目活写者 | 增加项目发布锁与活写者准入 |
| `internal/flowsup/` | 旧 supervisor、Node 启动与 RSS 采集 | 删除整包；职责归 Driver/supervisor |
| `flow-runner/` | Node 依赖、QuickJS 补丁与 WASM | 删除整个目录，包括 lockfile/vendor/node_modules |
| `cmd/yktako/main.go` | 旧 flow flags、flowsup 分支 | 改为 §4 内部模式与 §14 flags |
| `server.go` | 旧 flowsup/runner 装配与路由引用 | 随四种模式和 §12 端点重写，不留旧分支 |
| `flow_state_test.go/flow_sandbox_test.go` | 断言 v1 step/incident/旧 sandbox | 按 v2 状态、权限与沙箱契约重写 |
| `web/src/flowApi.ts` | 旧状态、runId、incident、steps、pause/resume | 按 §12 重写 |
| `FlowView.vue/FlowDock.vue` | step 抽屉、继续/暂停/处理项 | 改为 execution/call/资源/接手/停止/放弃 |

### 3.2 横切改写

- `scope.go`：新增事务型日额度检查与 usage 累加；现有 `AddDailyTokens` 没有生产消费者，不能直接当 Flow 账本。
- `storage_reserve.go`：普通 run 的 `ReserveStorage` 保持不动；Flow 使用带 reservation 行、可重复释放的新机制，不复用其忽略错误的 release。
- `filelock.go`：Flow 文件工具使用 PG 锁，不用普通 run 的内存上下文；锁键沿用现有 `pgLockKey`：`<tenantId字节数>:<tenantId>|<filepath.Clean(absPath)>`，workspace 已包含在绝对路径中，不另拼字段。子代理不得直接执行 advisory lock SQL。
- `workspace_publish.go`：发布准入增加活 Flow 写者；复用 workspace 行 → `hashtextextended('workspace-pub:' || workspaceId, 0)` advisory → 共享 runtime flock 的顺序，flock 在准入事务提交前取得、最终状态提交后才释放。
- `pgstore.go`：删除项目时按新状态挡 Flow；软删 Flow 与物理清目录的顺序不变。`AutoMigrate` 的 Flow 模型清单删除 `FlowStep`，旧 `migrateFlowSchema` 一并替换为 v2 SQL 入口；不得只改项目删除分支后让已删类型继续参与编译或由旧迁移重建 step 表。
- `tasktools.go`：`RunTask` 增加 `source_flow_id`；创建 Task 与首次接手、通知销账同事务。
- `websearch.go/webfetch.go/sandbox.go`：从 Flow 工具池剔除，不改普通 Agent 行为；Flow 沙箱另建，不放宽现有普通 bash 的网络。
- `mutation.ts`：增加 `flow_notifications_changed`。
- `store.go`：dev Reset 的 Flow TRUNCATE 列表改为 v2 表；不得继续引用已删除的 `flow_steps`。Reset 在 truncate 前删除仍由 Flow call 记录的 `fc_` 角色，避免丢跟踪；该端点仍只用于 dev，不得拿来清活体数据。
- `scripts/acceptance/flow_incident_live.sh`、`flow_replica_live.sh`、`flow_security_live.sh`：旧 step/incident/runner 验收随旧链删除；`flow_publish_live.sh` 的发布与交付场景并入 `flow_lifecycle_live.sh`，不保留两套互相矛盾的 Flow 活体真源。`expected.json` 同步移除旧端点用例并加入 §12。
- `go.mod/go.sum`：加入已核实的 `go.starlark.net v0.0.0-20261021141710-4f4267fb140d`（2026-11-26 用 `go list -m -json go.starlark.net@latest` 实查）；不得引用 doc/90 的历史实验数字作为版本证据。
- `App.vue`：导航铃铛、角标、通知列表与来源会话跳转。

### 3.3 新增文件与固定职责

```text
internal/runengine/
  flow_runtime.go          调度 Claim、exec.Cmd、supervisor、启动对账
  flow_driver.go           Driver 主循环、宿主与 call 生命周期
  flow_host.go             Starlark 执行与私有控制协议
  flow_agent_main.go       子代理进程入口与 Eino 装配
  flow_model_proxy.go      UDS 模型代理、票、usage 回执签名
  flow_credentials.go      每 call PG role 与 SECURITY DEFINER 调用
  flow_sandbox_linux.go    bwrap 挂载、netns 加入与 cgroup 内启动
  flow_sandbox_darwin.go   seatbelt 文件/网络 profile 与启动
  flow_network_linux.go    网络命名空间、Veth、PG 转发入口
  flow_network_darwin.go   seatbelt profile 与 PG 转发入口
  flow_resources_linux.go  cgroup v2 与资源快照
  flow_resources_darwin.go 进程组、PID 身份与 RSS 软限制
  flow_schema_v2.sql      新表、索引、角色函数与迁移入口（go:embed 进二进制）
  flow_notifications.go   通知表、状态事务与 API
  flow_recovery.go        recoveryOf、Task 关联与链计数
scripts/acceptance/
  flow_lifecycle_live.sh
  flow_crash_live.sh
  flow_multireplica_live.sh
  flow_sandbox_live.sh
  flow_notifications_live.sh
  flow_fake_model.go       本地确定性 OpenAI 兼容服务
```

文件名可随实现调整，但职责不能合并回普通 run worker。

## 4. 进程拓扑与内部启动模式

### 4.1 四种模式

普通入口仍是 `yktako`。另外三个模式只由父进程启动，不监听 HTTP：

```text
TAKO_INTERNAL_MODE=flow-driver  yktako   # PG executionId + attemptId 从 stdin 读
TAKO_INTERNAL_MODE=flow-host    yktako   # Driver 子进程；stdin/stdout 是私有控制通道
TAKO_INTERNAL_MODE=flow-agent   yktako   # Driver 子进程；env 接出生行李
```

内部启动 JSON 必须含 `schemaVersion=1`、`flowId`、`executionId`、`attemptId`、`binaryBuildId`；不含模型密钥。未知 mode 或字段直接非零退出。

### 4.2 进程树

```text
普通引擎副本
└─ Driver（独立进程；写 execution 心跳、资源、调用终态确认）
   ├─ 脚本宿主（独立进程；只执行 Starlark）
   └─ 子代理 × N（独立进程；每个进程一个 Eino Agent）
```

Driver 负责启动和等待所有子进程。宿主不能直接 fork 子代理，只能通过控制通道发 call。子代理不能启动另一个 Flow，也不能创建普通 run/session。

Linux 执行根 cgroup 套 Driver 叶子、宿主叶子、各调用叶子。macOS 没有进程组层级：记录执行根 PID 名册、宿主 PGID、各调用 PGID；清理时先杀调用叶子，再杀宿主，最后处理 Driver。不得把“PGID 相同”写成真正的父子层级。

### 4.3 身份与防 PID 复用

每个进程启动时记录 `pid + processStart`：

- Linux 读 `/proc/<pid>/stat` 第 22 字段 starttime；
- macOS 用 `ps -o lstart= -p <pid>` 的原始输出。

杀进程前重新核对身份。PID 已复用或 start 不一致时只清理自己的 cgroup/名册，不杀新进程。心跳过期只标记不健康，不作为“进程已死”的证据。

### 4.4 沙箱启动顺序与最小环境

- Linux 由 Driver 先建 netns/Veth/nft 和执行根/调用 cgroup，再用同一二进制的沙箱启动器 `nsenter` 加入已配置的 netns；启动器先把自己写入调用 `cgroup.procs`，再 exec bwrap。bwrap 只新建 mount/PID namespace，**不得再新建网络命名空间**；模型代理从 UDS 的 peer credential 取得子代理在宿主命名空间中的真实 PID，绑定票的 `agentPid`，不采信 env/argv 自称的 PID。
- macOS 由启动器先 setsid，再 `sandbox-exec` 应用本 call profile，最后 exec 子代理；PID/PGID/processStart 在 exec 前后都记录。没有 cgroup，资源限制按 §9.4 的软限制执行。
- 宿主也走独立最小沙箱：不授予 PG、模型代理或公网网络；Linux 单独建立只有 loopback 的 host netns（不配 Veth/转发），macOS 用 deny-network profile。只读挂载脚本依赖与所属 Flow 的 runtime，单独 rw 绑定本 execution 的 `final.json` 和宿主自己的 home/tmp，call 目录与 `.control` 保持只读。它通过 pipe 发控制帧，不直接 fork 子代理。
- 三个内部模式都使用 Driver 显式构造的最小环境：固定 `PATH`、`LANG=C.UTF-8`、`LC_ALL=C.UTF-8`，加本模式明确列出的 `TAKO_FLOW_*`；Driver 的 HOME/TMPDIR 在 execution 的 `.driver/`，Host 在 execution 的 `host-home/` 与 `host-tmp/`，Agent 在本 call 的 `home/` 与 `tmp/`。不继承普通引擎的 env，尤其不继承 `.env`、模型/MCP 密钥、代理变量或其他租户配置。bash 后代继承本 call 的最小环境。

## 5. PG schema、角色函数与可执行迁移

### 5.1 迁移策略

新增 `flow_schema_v2.sql`，用 `//go:embed` 打进二进制，由离线命令执行：

```bash
# v1 四表确实为空时
yk-tako-eino/yktako -flow-migrate-v2

# 有 v1 数据、明确决定废弃时
yk-tako-eino/yktako -flow-migrate-v2 -confirm-discard-v1-flows
```

规则：

1. 新库没有任何 Flow 表时，普通启动可自动执行 v2 建表；SQL 先 `CREATE EXTENSION IF NOT EXISTS pgcrypto`，用于 usage 回执 HMAC 验签。
2. 已有 v1 表时普通启动拒绝进入 Flow 就绪状态，不自动 DROP。
3. 离线迁移默认要求 v1 四表行数均为 0；有行时必须显式 `-confirm-discard-v1-flows`，命令先输出 tenant/flow/row 计数再删除。
4. 迁移在一个事务内 `DROP TABLE IF EXISTS flow_steps,flow_events,flow_agent_calls,flow_runs CASCADE` 并建 v2。旧 `flow_notifications` 若已存在也按 v2 重建；CASCADE 只允许落在已识别的 v1 Flow 对象上，迁移前先列出依赖，发现额外依赖就拒绝。
5. `run_tasks` 只增列 `source_flow_id text`，不删旧 Task。
6. SQL 文件必须能在隔离空库真实执行；测试不依赖 AutoMigrate 猜表。

### 5.2 核心表

以下是字段与约束真源；类型细节必须与 SQL 文件一致。

**`flow_runs`**

- `id text PK`，`tenant_id/user_id/workspace_id/source_session_id/source_run_id text NOT NULL`。
- `create_idempotency_key text NOT NULL`，唯一键 `(source_run_id, create_idempotency_key)`。
- `goal text NOT NULL`，`status text NOT NULL`，`current_phase text NOT NULL DEFAULT ''`。
- `script text NOT NULL`（≤64 KiB），`args_json jsonb NOT NULL`（≤64 KiB），`allow_agents jsonb NOT NULL`；不再保存 Flow 级 `agent_snapshot_json`，每个 call 受理时单独冻结。
- `recovery_of text NULL REFERENCES flow_runs(id)`，`recovery_root text NOT NULL`（根 Flow 等于自己的 id），`recovery_depth smallint NOT NULL DEFAULT 0 CHECK (0..8)`。
- `handoff_flow_id text NULL`：Task 接手不写它（Task 引用走 `run_tasks.source_flow_id`）；`recoveryOf` 接手在同一事务写新 FlowId，作为 doc/92 §4.1 要求的接手指针，供 handed_off 详情提供恢复入口。
- `chain_process_count bigint NOT NULL DEFAULT 0` 是恢复链已真实启动的 Agent 进程累计值；`chain_process_reserved bigint NOT NULL DEFAULT 0` 是已受理但尚未启动的整组名额。两列只写在根 Flow 行，非根固定 0。Driver 受理整组 call 时锁根行，在同一事务检查 `count+reserved+n≤64` 并加 reserved；每次真实 `Start` 成功后把该 call 的 reserved 转成 count，启动前取消或 fork/exec 失败则扣回 reserved。进程退出不扣 count；queued 未启动行不永久占真实进程数。所有读口取根行两列，Task 与 Host/Driver 不计入。
- `stop_intent text NOT NULL DEFAULT '' CHECK ('','recover','abandon')`。
- `final_result text NULL`（保存严格校验后的 JSON 原文，不用 jsonb 重排键或归一数字），`final_result_path text NOT NULL DEFAULT ''`（runtime 内终值文件）；`result_path text NOT NULL DEFAULT ''`（doc/89 发布到 content 的逻辑路径），`publication_epoch bigint NOT NULL DEFAULT 0`。
- `result_publish_status text NOT NULL DEFAULT '' CHECK ('','pending','publishing','published','blocked')`，`result_publish_error text NOT NULL DEFAULT ''`。
- `error_code/error_message/settle_error_code/settle_error_message text NOT NULL DEFAULT ''`。
- `last_execution_id text NULL`，`deleted_at timestamptz NULL`，`created_at/updated_at timestamptz NOT NULL`，`started_at/finished_at timestamptz NULL`。首次 Claim 写 started_at；supervisor/启动对账写终态时写 finished_at。
- Flow CHECK：`queued/running/settling/waiting_user/handed_off/succeeded/stopping/stopped`。

**`flow_executions`**

- `id text PK`，`flow_id text NOT NULL REFERENCES flow_runs(id)`，`attempt_no integer NOT NULL`，唯一 `(flow_id, attempt_no)`。
- `status text NOT NULL CHECK (queued/running/succeeded/failed/interrupted/stopped)`；本期实际创建即为 `running`，`queued` 保留在词表中但不写行。
- `execution_kind text NOT NULL DEFAULT 'script' CHECK (execution_kind='script')`。
- `script text NOT NULL`，`args_json jsonb NOT NULL`，`script_sha256 text NOT NULL`，每次 Claim 从 Flow 当前不可变脚本冻结。
- `binary_build_id/driver_instance_id text NOT NULL DEFAULT ''`。
- `driver_pid integer NULL`，`driver_process_start text NOT NULL DEFAULT ''`，`host_pid/host_pgid integer NULL`，`host_process_start text NOT NULL DEFAULT ''`。
- `driver_lease_epoch bigint NOT NULL DEFAULT 1`，`driver_lease_until timestamptz NULL`，`last_heartbeat_at timestamptz NULL`。
- `driver_death_reported_at timestamptz NULL`，`driver_death_reported_by text NOT NULL DEFAULT ''`，`host_clearance_attested_at timestamptz NULL`，`host_clearance_attested_by text NOT NULL DEFAULT ''`，`host_clearance_reason text NOT NULL DEFAULT ''`。异机证明与清场证明分开存，禁止用过期心跳冒充清场。
- `root_cgroup text NOT NULL DEFAULT ''`，`driver_cgroup/host_cgroup text NOT NULL DEFAULT ''`。
- `root_pids_json jsonb NOT NULL DEFAULT '[]'`。
- `started_at/finished_at timestamptz NULL`，`error_code/error_message text NOT NULL DEFAULT ''`。
- `storage_reserved_bytes bigint NOT NULL DEFAULT 0`（当前未释放 call 预留之和），`storage_allocated_bytes bigint NOT NULL DEFAULT 0`（本 execution 已受理 call 预留的累计值，包含仍在 reserved 中的当前预留；终态释放只减 reserved，不减 allocated）。execution 上限只检查 `storage_allocated_bytes + 本组新增预留`，不能再加一次 reserved，否则同一笔当前预留会被重复计数。
- `result_path text NOT NULL DEFAULT ''`（本 execution 的 runtime 终值文件），`result_sha256 text NOT NULL DEFAULT ''`，`result_bytes bigint NOT NULL DEFAULT 0 CHECK (0..262144)`。

**`flow_agent_calls`**

- `id text PK`，`execution_id/flow_id/tenant_id text NOT NULL`。
- `call_seq integer NOT NULL`，`key/label/phase/agent_name/prompt text NOT NULL DEFAULT ''`，`output_schema_json jsonb NULL`，唯一 `(execution_id, call_seq)`。
- `status text NOT NULL CHECK (queued/running/succeeded/failed/interrupted/cancelled)`。
- `pid/pgid integer NULL`，`process_start text NOT NULL DEFAULT ''`，`cgroup/network_namespace text NOT NULL DEFAULT ''`。
- `pg_role_name text NOT NULL DEFAULT ''`；密码只在 Driver 内存与子代理 env，不入 PG、日志或 API，角色随 call 删除。
- `agent_snapshot_json jsonb NOT NULL`，Driver 受理该 call 时从租户当前生效规格冻结；同 Flow 后续新 call 可读到新覆盖，正在跑的 call 不热切。
- `process_counted boolean NOT NULL DEFAULT false`，只有真实 `Start()` 成功后才为 true；启动前取消/失败保持 false，并从根行 chain_process_reserved 扣回。
- `db_network_subnet text NOT NULL DEFAULT ''`，`pg_relay_port integer NOT NULL DEFAULT 0`。
- `model_rounds integer NOT NULL DEFAULT 0 CHECK (0..50)`，`input_tokens/output_tokens bigint NOT NULL DEFAULT 0`，`storage_used_bytes bigint NOT NULL DEFAULT 0 CHECK (>=0)`；函数按关联 reservation 校验不超过 reserved_bytes。
- `last_progress text NOT NULL DEFAULT ''`，`active_command_count integer NOT NULL DEFAULT 0`，`active_command text NOT NULL DEFAULT ''`，`active_command_started_at timestamptz NULL`，`active_command_output_path text NOT NULL DEFAULT ''`。
- `resource_json jsonb NULL`，由 Driver 写 `{memoryBytes,cpuPercent,pids,limit,source}`。
- `result_path/result_sha256/error_code/error_message text NOT NULL DEFAULT ''`，`result_bytes bigint NOT NULL DEFAULT 0 CHECK (0..262144)`。
- `cancel_requested_at timestamptz NULL`，`cancel_reason text NOT NULL DEFAULT ''`，`kill_after timestamptz NULL`。
- `created_at timestamptz NOT NULL`，`started_at/finished_at timestamptz NULL`，`storage_reservation_id text NULL`。

**`flow_call_reservations`**

- `id text PK`，`call_id text NOT NULL UNIQUE REFERENCES flow_agent_calls(id)`，`tenant_id/execution_id text NOT NULL`。
- `reserved_bytes bigint NOT NULL CHECK (>0)`，`materialized_bytes bigint NOT NULL DEFAULT 0 CHECK (0..reserved_bytes)`（已实际落盘并从租户 outstanding 预留转入目录 actualUsed 的字节；文件工具成功写入后登记，bash 只按本 call 目录的非负增量登记），`released_at timestamptz NULL`，`created_at timestamptz NOT NULL`。

**`flow_model_receipts`**

- `receipt_id text PK`，`call_id/tenant_id/key_id text NOT NULL`，`round_no integer NOT NULL`，`model text NOT NULL`。
- `input_tokens/output_tokens bigint NOT NULL CHECK (>=0)`，`usage_present boolean NOT NULL`。
- `payload_sha256 text NOT NULL`，`provider_request_id text NOT NULL DEFAULT ''`，`finished_at timestamptz NOT NULL`。
- 唯一 `(call_id, round_no)`、唯一 `(call_id, receipt_id)`。

**`flow_model_usage_keys`**

- `key_id text PK`，`tenant_id text NOT NULL`，`driver_instance_id text NOT NULL`，`secret_bytea bytea NOT NULL`。
- `created_at/expires_at timestamptz NOT NULL`，`revoked_at timestamptz NULL`。
- 子代理 role 无任何表权限；只有验签函数以 definer 身份读取。

**`flow_events`**

- `id bigserial`，`flow_id text NOT NULL`，`execution_id text NULL REFERENCES flow_executions(id)`，`call_id text NULL REFERENCES flow_agent_calls(id)`，`event_seq bigint NOT NULL`。Flow 级事件允许 execution_id 为空；execution/call 事件必须带对应 id。
- `kind text NOT NULL`，`text text NOT NULL DEFAULT ''`，`payload jsonb NOT NULL DEFAULT '{}'`，`created_at timestamptz NOT NULL`。
- 唯一 `(flow_id, event_seq)`；只增不改。所有写者先锁同一 `flow_runs` 行，再取 `MAX(event_seq)+1`，避免并发事件跳号/重号；`id bigserial` 只作物理主键。
- 写入词表固定为 `flow_created/execution_started/execution_finished/call_started/call_finished/call_progress/call_tool/phase_changed/log/stop_requested/abandon_requested/handed_off/driver_dead_reported/host_clearance_attested/result_publish_started/result_published/result_publish_blocked`；`call_finished.payload.status` 区分 succeeded/failed/interrupted/cancelled。子代理只能写 `call_progress/call_tool`，不能伪造 Flow/execution 事件。

**`flow_driver_instances`**

- `instance_id text PK`，`binary_build_id text NOT NULL`，`host_id/boot_id text NOT NULL`，`pid integer NOT NULL`，`process_start text NOT NULL`，`owner_pid integer NOT NULL`，`owner_process_start text NOT NULL`（启动 launcher 的普通引擎身份，用于识别“引擎已死但 Driver 仍活”的孤儿）。
- `state text NOT NULL CHECK (active/draining/orphaned/dead)`，`started_at/last_heartbeat_at/ended_at/released_at timestamptz`；released_at 表示父引擎已允许 launcher exec Driver，不代表 Driver 已完成启动。

**`flow_draining_builds`**

- `binary_build_id text PK`，`requested_at/drain_after/force_after timestamptz NOT NULL`，`released_at timestamptz NULL`。

**`flow_network_leases`**

- `call_id text PK`，`subnet text NOT NULL UNIQUE`，`created_at/released_at timestamptz`。

**`flow_notifications`**

- `id text PK`，`tenant_id/user_id/workspace_id/flow_id text NOT NULL`（可见性按 tenant+user+workspace 三元组过滤），`related_flow_id text NULL`，`task_id text NULL`，`execution_id text NOT NULL DEFAULT ''`（waiting 指失败的那次执行，终态指最后一次；刷新同一条 waiting 时更新它），`kind text NOT NULL CHECK (flow_waiting/flow_succeeded)`。
- `status text NOT NULL CHECK (pending/resolved/dismissed)`，`title text NOT NULL`（`flow_runs.goal` 快照，列表展示用，不回查），`created_at/updated_at timestamptz NOT NULL`，`resolved_at timestamptz NULL`。不存正文/结果摘要——通知只是指针，类别文案由前端按 kind 派生（doc/93 §6），现场在 Flow 面板读 PG 与文件。
- 唯一 partial index：同一 Flow 仅一条 `status='pending' AND kind='flow_waiting'`；写入用 upsert，已有 pending 行就更新它的 `execution_id/updated_at`，恢复链反复失败退回 waiting_user 时刷新同一条而非叠加。
- `flow_succeeded` 可重复出现于独立 Flow；同一 Flow 成功只插一次，由 `(flow_id,kind)` 唯一保证，冲突 `ON CONFLICT DO NOTHING`。列表按 `updated_at` 倒序。

外键用 RESTRICT：executions 与 calls 各加唯一 `(id,flow_id)`，calls 用 `(execution_id,flow_id)` 复合外键指向 execution，event 的 execution/call 可空但非空时用各自 `(id,flow_id)` 复合外键保证同属该 Flow；reservation/receipt/network lease 必指向 call，notification 必指向 Flow。正常清理走软删与显式补偿，不靠数据库级联删过程记录。除上面唯一键外，SQL 必须建这些索引：`flow_runs(status,deleted_at,created_at,id)`、`flow_runs(tenant_id,workspace_id,deleted_at,status)`、`flow_runs(source_session_id,updated_at)`、`flow_runs(recovery_root)`、`flow_executions(flow_id,status)`、`flow_agent_calls(flow_id,created_at)`、`flow_call_reservations(tenant_id,released_at) WHERE released_at IS NULL`、`flow_model_receipts(tenant_id,finished_at)`、`flow_notifications(user_id,status,created_at)`、`flow_driver_instances(binary_build_id,state)`、`flow_network_leases(released_at) WHERE released_at IS NULL`。

### 5.3 子代理角色与函数

Driver 使用单独的 `TAKO_FLOW_ROLE_ADMIN_DSN` 建角色；缺这个环境变量时 Flow 运行时预检失败，不回退到子代理 DSN，也不让子代理共享引擎账号。

每个 call 的角色名固定为 `fc_<callId 的小写安全字符>`。创建事务完成：

1. `CREATE ROLE ... LOGIN PASSWORD <32字节随机base64url> NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS NOINHERIT CONNECTION LIMIT 3`。三条连接分别用于 Driver TCP 中继后端、普通状态函数与持文件锁时的独占钉锁连接；不持锁时通常只占前两条。角色连接额度按真实 PG 后端连接计数，不能把中继后端排除在 `CONNECTION LIMIT` 之外。
2. 建专用 `flow_private` schema，`REVOKE ALL ... FROM PUBLIC`；call role 只 `GRANT USAGE ON SCHEMA flow_private`，不授予 public schema 权限。
3. 只 `GRANT EXECUTE` 给下列本 call 函数；所有函数同时 `REVOKE EXECUTE ... FROM PUBLIC`。Driver 管理函数只授给引擎/Driver 账号。
4. 不授予 SELECT/INSERT/UPDATE/DELETE、SEQUENCE、CREATE、TEMP、advisory lock 函数权限；不改变 public schema 的既有 CREATE 权限。
5. 部署必须为 `fc_` 角色配置 pg_hba：只允许连接本数据库与 Driver 中继来源，其他数据库/来源一律 reject；普通引擎账号不能复用这条放行规则。

下列子代理 SQL 函数全部 `SECURITY DEFINER`，owner 是迁移角色，函数体首行固定 `SET search_path = pg_catalog`，表名显式写 `public.*`。每个函数按 `session_user=pg_role_name` 找唯一 call，再核对显式传入的 callId；找不到、角色不匹配或 callId 属于别的行即拒绝。显式 callId 用于防止连接池串号，但它不是授权依据。下面管理接口是 Driver 内部接口，不授给 call role；存储两个管理接口是 Go 事务助手，因为目录扫描必须与 tenant 行锁处在同一个受控受理流程里。

**跨行写入的全局锁顺序**：workspace 行及 workspace publication advisory lock → `flow_runs` → `flow_executions` / `flow_agent_calls` / reservation 行 → tenant 行 / `tenant_usage_daily`。事件序号在 Flow、execution、call 都锁定后分配。文件工具链固定先按字典序取完 `fileLocker`，再调存储 SQL；Claim、发布、终态等数据库入口绝不回头取 fileLocker，因此不会形成反向等待。文件写完并解锁后才提交 call 终态。所有新函数都按此顺序，禁止反序等待。

- `flow_private.flow_bootstrap()`：返回本 call 的 `callId/executionId/flowId/tenantId/workspaceId/contentRoot/callRoot/agentName`、本 call 冻结的 Agent 规格、非密钥工具配置；绝不返回 secret、模型密钥、其他 call。子代理逐项核对身份与 env，缺失即拒绝装配。
- `flow_private.flow_check_cancel(call_id text)`：读本 call 取消投影，返回 `{cancel,reason}`。
- `flow_private.flow_record_model_receipt(call_id text, receipt jsonb, progress jsonb, signature text)`：只接受本 call 所属 Driver 实例登记的 key，校验未 revoked 且覆盖 finishedAt；验签、去重、加日账、更新 call token/round/progress，同一事务。receipt 允许 call 已业务终态后到达（响应在终态前已完成），usage 仍必须落账；progress 只更新 running call。Driver 注册 key 时有效期 7 天，心跳续期；调用方不能自选其他 keyId。
- `flow_private.flow_record_call_event(call_id text, kind text, summary text, payload jsonb)`：只写本 call，kind 只允许 `call_progress/call_tool`；summary ≤2 KiB、payload ≤8 KiB、每 call ≤1000 行。
- `flow_private.flow_file_lock(call_id text, path text)` / `flow_private.flow_file_unlock(call_id text, path text)`：文件工具写入/编辑/move 前取 session 级 PG advisory lock，key 与普通 `filelock.go` 同为 `<tenantId字节数>:<tenantId>|<规范化absPath>`。函数先验证 path 属于本 call 可写集，再代为执行 `pg_try_advisory_lock`/`pg_advisory_unlock`；move 由包装器对源、目标去重并排序后逐个调用。路径按 Abs+Clean 与 realpath 防符号链接逃逸，unlock 不要求文件仍存在。子代理不能传任意 key 或直接调 advisory 函数。锁必须钉在独占 `sql.Conn` 上，连接断开时 PG 自动释放，绝不能把持锁连接还回连接池。
- `flow_private.flow_consume_call_storage(call_id text, adding bigint)`：本 call 文件工具写入前调用；`adding` 必须 ≥0，reservation 未释放且 `storage_used_bytes+adding≤reserved_bytes` 才累加，负数直接拒绝，不能靠补记退还已用额度。写盘失败不退款，宁可保守占额；它只登记逻辑占用，不把尚未落盘的字节算成 materialized。
- `flow_private.flow_materialize_call_storage(call_id text, bytes bigint) returns boolean`：文件工具成功写入后调用；`bytes` 必须 ≥0，只在本 call 未释放 reservation 内增加 `materialized_bytes`，上限为 `reserved_bytes-materialized_bytes`。bash 只按本 call 目录的 `max(0,新字节-旧字节)` 调用，content 的 bash 写入无法可靠归属到单个 call，仍保留在 outstanding 中直到终态，不拿整个项目增量重复登记。字节超过剩余预留时只登记剩余部分并返回 false，已经落盘的超出部分由目录 actualUsed 计入，Driver 据此结束为 `interrupted/storage_limit`；登记失败也不能假装文件没写。
- `flow_private.flow_complete_call(call_id text, status text, result_path text, result_sha256 text, result_bytes bigint, error_code text, error_message text)`：仅允许 `succeeded/failed`；先按全局顺序锁 Flow 行、execution/call/reservation，再分配终态事件序号。succeeded 必须给出本 call 目录内非空 result 路径、64 位小写 hex sha256 与 1..262144 字节，failed 必须给出 error_code/error_message，结果路径可为空或同格式。条件更新 `running →终态`，校验本 execution/attempt；同事务把本 reservation 从未释放转为已释放、execution.storage_reserved_bytes 减除，并保留 storage_allocated_bytes 累计。重复调用必须字节等价地返回已有终态，不能再次释放。文件是否存在、实际大小、sha256 与 output schema 由 Driver 在 `wait()` 后复核；不合格时只有 Driver 可条件改为 interrupted，并记 `result_missing/result_invalid`，不再次释放。
- `flow_private.flow_heartbeat(call_id text, progress text, active_command_count integer, active_command text, active_command_started_at timestamptz, active_command_output_path text)`：只更新本 call 非终态行；终态后拒绝。watcher 可读 PG 中同一组活动命令字段，不靠模型记忆。
- `flow_private.flow_ingest_model_receipt(call_id text, key_id text, receipt jsonb, signature text, progress jsonb) returns text`：Driver 管理 SQL 函数，与子代理入口共用同一验签/去重事务；用于代理 EOF 后直接入账和 spool 补账，不授给 call role。返回 `accepted/duplicate`；参数错误、未知 key、越界 finishedAt 或验签失败抛错并留观测记录，不得静默丢账。
- `flow_tenant_storage_reserve(tx *gorm.DB, callID string, adding int64, actualUsed int64) (bool, error)` / `flow_tenant_storage_release(tx *gorm.DB, callID string) (bool, error)`：Driver 管理 Go 事务助手，不在子代理函数面开放。reserve 要求调用方已按全局顺序锁 Flow、execution、tenant，并在持锁期间完成 `actualUsed` 扫描；整组新增预留要么全写、要么全不写，不启动部分进程。release 按 callId 条件更新 `released_at IS NULL`，重复调用返回 false。子代理通过 `flow_complete_call` 获得业务终态即释放的原子效果；`interrupted/cancelled` 由 Driver 在确认组空后调用管理接口补偿。

角色清理：Driver 在 call 终态且进程退出、PG 连接关闭后 revoke connect、终止该 role 的残留连接并 drop role；启动对账对终态超过 5 分钟仍有 `fc_` 角色的调用重复清理。密码轮换不做，角色随 call 删除。

### 5.4 角色安全的活体判据

必须真实拒绝：

- 用 A 的角色 `SELECT * FROM flow_agent_calls`；
- 用 A 的角色更新 B 的调用；
- 用 A 的角色读取任何 secret 表或 `flow_model_usage_keys`；
- 用 A 的角色执行 `pg_advisory_lock(...)`；
- 用 A 的角色给 `flow_complete_call` 传 B 的路径/call；
- 用 A 的角色重复完成 A，观察第二次不产生 usage、不重复释放。

“代码里只传了自己的 id”不算权限边界。

## 6. 状态、条件更新与唯一写入者

### 6.1 状态词表

- call：`queued/running/succeeded/failed/interrupted/cancelled`，没有 stopped。
- execution：`queued/running/succeeded/failed/interrupted/stopped`。
- Flow：`queued/running/settling/waiting_user/handed_off/succeeded/stopping/stopped`，没有 failed、paused、recovering。

### 6.2 写入矩阵

| 迁移 | 写入者 | 前置条件 |
|---|---|---|
| Flow 创建 → queued | 创建事务 | 来源 run 仍持有执行权；幂等键未冲突 |
| queued → running + 建 execution | 调度 Claim 事务 | execution 计数未满；当前 build 未排空 |
| queued → stopped | supervisor 收敛助手（由 stop API 在同一事务调用） | 尚无 execution/进程组，空组条件直接成立；写终态并清空 stop_intent，不写通知 |
| running → settling | 该 execution 的 Driver | 至少一个 call 失败/中断，且仍有在途或待收尾 call |
| running/settling → stopping | stop API 或启动对账 | 只受理 running/settling；对账只能按已确认的 Driver 死亡/清场证据推进 |
| waiting_user → stopping | abandon API 事务 | stop_intent=abandon |
| execution → succeeded | Driver | 所有 call 成功且最终结果合法；同事务写 execution 终态与 flow_runs.final_result/final_result_path，但不写 Flow 终态 |
| execution → failed | Driver | 有业务 failed，或 Host/脚本协议错误且无 interrupted；最终结果可空 |
| execution → interrupted | Driver、本副本 supervisor 或启动对账 | Driver down、被杀、退出前无完整终态；本副本 supervisor 须先收到 Wait 并确认组空 |
| execution → stopped | Driver、本副本 supervisor 或启动对账 | 用户停止且无 interrupted 业务分支；本副本 supervisor/对账需先确认组空 |
| Flow → waiting_user | supervisor/启动对账 | execution 已终态，本执行所有组/叶子已确认空；同一事务写 settle_error、清空 stop_intent 与 flow_waiting 通知 |
| Flow → succeeded | supervisor | execution=succeeded、stop_intent=''，组空，final_result 已由 Driver 写好；同事务写 result_publish_status=pending、flow_succeeded 通知与既有 agent_notifications(kind=flow_finished) |
| Flow → stopped | supervisor（含 stop API 对 queued 的同事务收敛助手） | stop_intent=abandon 且组空；或 queued 无 execution 直接收敛；写终态同一事务清空 stop_intent |
| Flow → handed_off | Task 关联或 recoveryOf 创建事务 | 旧 Flow=waiting_user；同事务写 finished_at，表示旧 Flow 不再执行 |

Driver 不写 Flow 的 `waiting_user/succeeded/stopped/handed_off`。`settling` 只由 Driver 写。Driver 对当前 execution 的状态、心跳、资源与清场更新都带 `WHERE id=? AND status=? AND driver_lease_epoch=?`；影响行数 0 时停止当前写入，不覆盖新状态。本副本 supervisor 只在 `Wait()` 已返回、按 PID+start/进程组或 cgroup 确认组空后，按 execution 当前状态条件补终态，不伪造 Driver epoch；queued 停止没有进程，stop API 同事务调用的收敛助手是唯一例外。stop/abandon/接手事务没有可用的 Driver epoch，按 Flow 当前状态、stop_intent 与归属条件做条件更新，不能伪造 epoch。

成功交付必须保留 doc/89 的既有链路：Flow succeeded 事务仍插 `agent_notifications(kind=flow_finished,dedupKey=flow_finished:<flowId>)`，协调 worker 再创建父会话交付 run，并按发布状态写 `runlog_entries.role=file_ref` 的 `{"path":…,"title":…}` 或 `{"status":"pending"}`。`flow_notifications` 是新的面板通知，不替代这条交付队列。waiting_user/stopped/handed_off 一律不插 `flow_finished`、不自动创建协调 run；成功通知事务回滚时两条通知都不落。

### 6.3 A/B/C 失败链

1. A/B 的 call 行在 Driver 受理时创建；C 在 B 成功前没有 call 行。
2. B 失败后 Driver 不再向宿主发新 call，并把尚未启动的 queued call 标 `cancelled/cancel_reason=upstream_failure`。
3. 已在跑的 A 继续；Driver 把 Flow 从 running 条件更新为 settling。
4. A 成功结果保留；A 若被杀则 call=interrupted，usage 只保留已签回执。
5. 全部 call 终态、进程退出、组清空后，Driver 写 execution：无 interrupted 则 failed，有 interrupted 则 interrupted。
6. supervisor 写 waiting_user，错误摘要来自 execution；不写 final_result，不触发 doc/89。
7. 此时才允许通知用户。

### 6.4 停止与放弃

- stop 受理 queued/running/settling。queued 在同一事务调用 supervisor 收敛助手，直接写 `status=stopped, finished_at=now()` 并清空 `stop_intent`，因为尚无 execution、调用或进程组，不存在可恢复现场；不写通知、不创建 execution。running/settling 则写 `status=stopping, stop_intent=recover`，清空尚未被 supervisor 接受的 final_result/final_result_path，把所有非终态 call 写取消投影，`kill_after=now()+10s`（`-flow-stop-grace` 可配）。
- 宿主收到 cancel 后不再发新 call。子代理在每轮模型/工具前检查取消；长 bash 不被心跳杀死，超过 kill_after 后 Driver 杀调用组。
- 若当前 execution 仍运行，按实际收尾结果记 `stopped`（无 interrupted 分支）或 `interrupted`；若 execution 已终态则保留其历史结局，不再改写。supervisor 确认空后按 stop_intent=recover 写 waiting_user；停止窗口内已写好但尚未被 supervisor 接受的 Flow final_result 清空，execution 的 result_path 仍留作历史，不发布、不插成功通知。
- queued 停止没有进程组，也没有 execution；stop API 在同一事务调用 supervisor 收敛助手，由它确认空组并写 stopped、清空 stop_intent，不进入 stopping，也不写 waiting_user。
- abandon 只受理 waiting_user。事务写 stopping/abandon 并销等待通知；supervisor 确认空后 stopped。
- stopping 上重复 stop 返回当前状态，不重新计时；重复 abandon 返回 409 `120103`。

## 7. Driver↔脚本宿主控制协议

### 7.1 传输

- Driver 启动宿主时使用两根匿名 pipe：Driver→Host stdin，Host→Driver stdout；stderr 单独落 `runtime/flows/<flow>/<exec>/host.log`。
- 每行一个 JSON 对象，UTF-8，单行 ≤1 MiB；`bufio.Scanner` 必须显式放大 buffer。
- 首帧 Driver→Host：

```json
{"v":1,"op":"execute","flowId":"fl_…","executionId":"fe_…","attemptId":"fa_…","script":"…","args":{},"maxConcurrentCalls":8}
```

- Host 成功解析后回 `{"v":1,"op":"ready","pid":123,"scriptSha256":"…"}`。
- 未知 op、版本、超长行、坏 JSON 都使 Driver 结束 execution；不得忽略坏帧继续。

### 7.2 帧集合

Host→Driver：

```json
{"v":1,"op":"phase","requestId":"hr_…","name":"collect"}
{"v":1,"op":"log","requestId":"hr_…","text":"…"}
{"v":1,"op":"call","requestId":"hr_…","seq":1,"agent":"researcher","prompt":"…","key":"…","label":"…","schema":{},"concurrency":4}
{"v":1,"op":"settled","requestId":"hr_…","status":"succeeded","resultPath":"runtime/flows/fl_…/fe_…/final.json","error":null}
{"v":1,"op":"cancel_ack","requestId":"hr_…"}
```

Driver→Host：

```json
{"v":1,"op":"accepted","requestId":"hr_…","callId":"fc_…","seq":1}
{"v":1,"op":"call_result","requestId":"hr_…","callId":"fc_…","seq":1,"status":"succeeded","resultPath":"…","value":null,"error":null}
{"v":1,"op":"cancel","reason":"user_stop"}
```

`settled.status` 只允许 `succeeded/failed`：succeeded 必须带本 execution 的 final.json；failed 必须带 `{code,message}` 且不带成功结果。Driver 不得把 Host 的 failed 直接当 Flow failed，仍须收尾 call、写 execution 与 result.md，再由 supervisor 收敛。`call_result` 的 `value` 只允许 null；真实值由 Host 按相对项目根读 `resultPath`，Driver 必须校验路径属于该 call。Host 不发子代理业务帧。`log/phase` 由 Driver 写 `flow_events`，文本截断到 4 KiB。

### 7.3 map_agent

- Host 先收齐整个 prompts 列表，再发一个 `call` 帧；Driver 事务内创建整组 call 行，任一行创建失败则整组不启动。
- `concurrency` 1–8，且 Driver 当前活动 call + 本组 ≤8。
- Driver 按输入顺序持有 callId；每次完成向 Host 发对应 `call_result`。
- 任一失败/中断后，queued 项取消，running 项继续收尾；Host 不再执行后续脚本。
- 全部成功才按输入顺序读值返回；结果数组顺序不按完成顺序。

### 7.4 Starlark 方言与最终值

- 开跑前只做 parse/resolve/静态检查，不执行脚本。`start_flow` 创建事务前就完成解析、名字解析、宿主参数与唯一 `result` 赋值检查；Driver Claim 后按冻结脚本重做一次。允许顶层 `for/if`、变量重新赋值与 `def`；禁止 `while/load`，解释器关闭递归。
- 只注入 `agent/map_agent/phase/log/print/len/range/json.encode/json.decode` 与 `args`；不注入 time、random、文件、网络、MCP、技能或 Flow 工具。
- 脚本必须恰好有一个顶层 `result = ...` 赋值，不能重新赋值 result；`agent/map_agent` 的名字只能来自 allowAgents，prompt≤32 KiB，map concurrency 1–8。
- `schema` 在使用前冻结到 call 的 `output_schema_json`，保持 doc/86 的有界子集，不借此次改版扩成完整 JSON Schema：只认 `type`（单个字符串，不接受类型数组/联合类型）、`properties/required/additionalProperties/items/enum/const`、长度与数量边界、数值范围；`additionalProperties` 只接受布尔。拒绝所有 `$ref`（本地与远程）、`format`、`pattern`、组合关键字、自定义函数和未知关键字，不静默忽略、不联网解析。用 `github.com/google/jsonschema-go`（已在 go.mod，提为直接依赖）编译，并额外拒绝超过 64 KiB、重复键、嵌套超过 32 层、超过 256 个 schema 节点与无法编译的 schema。非法 schema 在模型调用前把该 call 落 `failed/output_schema_invalid`，宿主收到明确错误，不启动进程。子代理写 succeeded 后，Driver 读结果文件、严格解析 JSON 并验证 schema；不匹配则把 call 条件改为 `interrupted/result_invalid`，Host 收到失败，后续脚本不执行。
- Host 写最终值：非字符串用 `json.encode`；字符串按原始 UTF-8 文本写。Driver 读取后，空串视为失败；合法 JSON（包括 JSON `null`）原样存 `final_result`；非 JSON 包成 `{"report_md":"原文"}`；超过 256 KiB 失败。SQL NULL 只表示没有终值，文本 `null` 是合法终值。严格解析沿用现有契约：只允许一个 JSON 值、拒绝尾随内容、拒绝重复键、嵌套不超过 32 层；通过后才保留原文，不先解成 map 再序列化。
- `resultPath` 文件必须先原子写盘再交回 settled；Host 退出但没有合法 settled/result 文件时，execution 不得 succeeded。Driver 无论成功或失败都写执行级 `result.md`；失败时列出已落定 call 的结局与“后续脚本未执行”。

## 8. 出生行李、PG 黑板与模型代理

### 8.1 子代理出生行李

只通过 env 传以下值，不进 argv：

```text
TAKO_FLOW_CALL_ID
TAKO_FLOW_EXECUTION_ID
TAKO_FLOW_BOOTSTRAP_DSN       # 每 call 独立 role，host 指向本机 PG 转发入口
TAKO_FLOW_WORKSPACE_ROOT     # 项目容器根；实际读写由 §9.5 沙箱限权
TAKO_FLOW_CALL_ROOT          # 本 call 可写目录
TAKO_FLOW_PROXY_SOCKET       # 本 call UDS
TAKO_FLOW_CALL_TICKET        # 不透明 call 票
TAKO_FLOW_AGENT_NAME
```

不包含 `DEEPSEEK_API_KEY`、任何 `*_API_KEY`、MCP env、其他 tenant/call 信息。Driver 从 PG 读取 prompt、Agent 规格、非密钥工具配置，不塞进 argv。出生行李中的 DSN 密码与 call ticket 在写入 progress、transcript、error_message、事件和 Driver 日志前必须由程序脱敏；不能只靠模型“不要复述”。

### 8.2 启动顺序

1. Driver 在受理事务里查日额度、预留存储、读取并冻结本 call 当前 Agent 规格、分配窄 PG 角色与网络租约，创建整组 `queued` call 并增加根行 chain_process_reserved，提交后才启动进程。
2. Driver 建立本 call PG TCP 转发入口与 UDS 模型代理，生成 call 票。
3. Driver 在启动前把 call 条件更新为 `running`，然后 `fork/exec` 子代理；`Start()` 成功后同一身份事务把根行 reserved-1/count+1 并置 process_counted=true，再记录 PID/cgroup/processStart。fork/exec 失败则 call=`interrupted`、释放预留并扣回未真实启动的链名额；Start 成功后立即崩溃的窗口由启动对账按 PID/cgroup 现场补记，不能既扣 reserved 又漏 count。
4. 子代理用 bootstrap DSN 调 `flow_bootstrap()`，校验返回的 callId/executionId 与环境一致。
5. 子代理装配 Eino Agent；模型客户端 base URL 指向 UDS，Authorization 使用 call 票。
6. 每轮模型前 `flow_check_cancel(callId)`；每枪 usage 回执后立即调 §5.3 函数，Driver 侧同时直接入账。
7. 子代理退出前原子写结果文件，再调 `flow_complete_call`；业务 succeeded/failed 与 reservation 释放同事务。Driver wait 后再核对文件/schema/进程退出，Driver 不把“进程退出”当业务成功。

### 8.3 文件布局

```text
<workspace>/runtime/flows/<flowId>/
  <executionId>/
    host.log
    result.md                         # Driver 写；成功/失败都有
    final.json                       # Host 写成功终值；失败可不存在
    .control/                         # Driver 拥有；只放回执 spool，沙箱内只读
      receipts/<callId>-<roundNo>-<receiptId>.json  # 签名回执，不含 prompt/响应正文
    calls/<callId>/
      model.sock                      # 只连本 call 的模型代理；票与 PID 仍双重校验
      transcript.md
      progress.md
      result.json
      home/
      tmp/
      .tako/bash/...
```

所有控制帧与 API 中的 runtime 路径都相对项目根，统一以 `runtime/flows/` 开头；不再混用 `flows/` 或 `executions/` 前缀。项目 content 根由文件工具显式写入，最终发布仍由 doc/89 完成。子代理默认工作目录是本 call 目录；文件工具允许读当前项目 content 与整个 `runtime/flows/`（含恢复要引用的旧结果和其他 call 的过程文件），只允许写本 call 目录和 content。`.control`、其他 call、其他 execution、租户 secrets 不可写；整个 runtime 在 OS 沙箱中只读，读写规则由 §9.5 的工具面和 bwrap/seatbelt 同时保证。

### 8.4 模型代理与票

- UDS 使用 HTTP/1.1。当前两种模型协议分别只接受 `/v1/chat/completions`（openai 兼容）与 `/v1/messages`（anthropic）；其他路径一律 404。代理按本 call 冻结的 model ref 选择厂商路由，不接受子代理指定上游 host。
- 代理在 Driver 内，按 callId 找已解封的模型连接；子代理永远不直连厂商。
- 票格式为 `v1.<base64url(payload)>.<base64url(HMAC-SHA256)>`。payload 含 tenantId/callId/executionId/pgid/nonce；Driver 每 call 生成随机 32 字节票密钥，只在 Driver 内存。真实 agentPid 不采信 env/argv：代理从 UDS peer credential 第一次取得宿主命名空间 PID，核对该 PID 属于本 call 进程组后绑定到票据路由，后续连接必须来自同一 PID。
- 一个 call 只发一次票；该 call 内最多 50 轮模型请求可复用同一票。票不设固定墙钟过期，避免长 bash 后下一轮模型被误拒；call 进入终态后 Driver 立即撤销内存路由，后续请求拒绝。
- 代理每次请求核对票、callId、PID、call 仍 running，并在转发前检查日额度；第 51 个模型请求直接拒绝，不依赖客户端自觉。请求计数在 Driver 内存，完整响应回执再写 call.model_rounds。任何模型 key 都不写入响应、日志或 PG。
- 代理透传普通 JSON 与 SSE，响应正文不改写。OpenAI 流式请求若未显式设置，代理补 `stream_options.include_usage=true`；非流式读响应 JSON 的 `usage.prompt_tokens/completion_tokens`，流式读最终带 usage 的 data 帧，`cached_tokens` 不重复加。Anthropic 非流式读 `usage`；流式合并 `message_start` 的输入与 `message_delta` 的最终输出，`inputTokens=input_tokens+cache_creation_input_tokens+cache_read_input_tokens`，`outputTokens=output_tokens`，不把累计 output 再求和。
- 完整响应在 EOF 时签 usage 回执。提供商未给 usage 时签 `usagePresent=false/input=0/output=0` 的回执。代理先原子写 `.control/receipts/<callId>-<roundNo>-<receiptId>.json`（含规范回执和 signature），再直接调 Driver 管理函数入账；子代理读 HTTP 响应尾部后也可重复提交，PG 去重。上游中途断开且没有完整响应时不签回执；上游已完整而子代理断开时，Driver 的直接入账仍保留。
- 回执传输：响应头先声明 `Trailer: X-Tako-Flow-Receipt, X-Tako-Flow-Receipt-Signature`，EOF 后填这两个 HTTP trailer。值为 `base64url(JSON receipt)` 与 `base64(HMAC-SHA256 signature)`。Go 模型包装器必须把 body 读到 EOF 后读 `Response.Trailer` 并调用 `flow_record_model_receipt`；普通 JSON 也使用同一 trailer 形状。trailer 缺失不阻塞已由 Driver 入账的响应，但模型包装器要记一条本地诊断。
- 回执签名使用 Driver 启动时生成、登记到 `flow_model_usage_keys` 的 HMAC 密钥。密钥是 64 字符小写 hex（32 字节），以 ASCII 存进 `secret_bytea`。签名原文固定为十段换行连接：`receiptId、tenantId、callId、roundNo、model、inputTokens、outputTokens、usagePresent(true/false)、providerRequestId、finishedAt`；`finishedAt` 是 RFC3339Nano UTC；任何一段含换行都拒绝。签名是原文 HMAC-SHA256 的标准 base64。PG 用 `convert_from(secret_bytea,'UTF8')` 取同一密钥验签，避免 jsonb 重排键序影响签名。

规范回执的 JSON 字段与形状固定如下；`keyId` 与 `signature` 不在 receipt 内，keyId 由提交入口附带，signature 单独传输。数字用十进制，boolean 用 true/false。

```json
{"receiptId":"mr_…","tenantId":"t_…","callId":"fc_…","roundNo":1,"model":"vendor/model","inputTokens":123,"outputTokens":45,"usagePresent":true,"providerRequestId":"req_…","finishedAt":"2026-11-26T12:34:56.123456789Z"}
```

spool 文件是 `{"receipt":{上述十个字段},"signature":"<base64>"}`；`flow_model_receipts.payload_sha256` 存上述十段规范签名原文的 SHA-256 小写 hex。子代理入口按 session_user 找本 call 当前唯一有效 key，不接收调用方自选 keyId；Driver 入口显式传 keyId，两条入口最后调用同一验签事务。
- PG 函数验签后按 receiptId 去重；重复同一规范回执返回 duplicate，不改账；同 id 不同规范回执拒绝。spool 只收签名回执，不收模型 key、prompt 或响应正文；启动对账按文件名中的 callId/roundNo 补扫未入账 spool。

### 8.5 用量事务

每枪完整模型回执到达时，Driver 先写 spool，再由 Driver 管理入口或子代理入口二选一先到者执行；另一个入口重复提交时走同一事务：

1. 验 key、签名、call、round≤50；
2. 插入 `flow_model_receipts`；
3. `tenant_usage_daily.tokens += input+output`；
4. call 的 `model_rounds/input_tokens/output_tokens/last_progress` 累加；
5. 写最近进度摘要。

终态事务不再次加 usage。PG 在模型请求期间不可用时，该枪不能继续转发；已经完整返回的在途枪由 spool 等 PG 恢复后补账。call 准入时若日额度检查失败（PG 不可用、quota 行不存在），不启动进程；PG 可用但配置行缺失时同事务写 call=`failed/quota_unavailable`（无 reservation），PG 整体不可用时宿主收到 `quota_unavailable` 且不落半套受理状态。模型请求前检查失败则由代理拒绝该枪并返回 `quota_unavailable`，由子代理按模型调用失败收尾，Driver 不越权代写业务 failed。`daily_limit=0` 保持“无限额”的既有含义。

## 9. 沙箱、网络与资源保护

### 9.1 Linux 网络

每个 call 使用独立网络命名空间与 Veth：

1. 从 `flow_network_leases` 分配一个 `/30`，默认网段 `10.253.0.0/16`，可配 `-flow-netns-prefix`。
2. 宿主侧 Veth 名 `tf<8位hash>`，netns 名 `tfn<8位hash>`；内侧地址 `.2/30`，外侧 `.1/30`。
3. Driver 在外侧 `.1` 上启动 TCP 转发，随机端口，只接受来源 `.2`，字节透传到真实 PG；子代理 bootstrap DSN 指向 `.1:<port>`。
4. netns 内禁用 IPv6，nft 默认 drop input/output/forward，只允许 loopback、ARP、已建立连接和 `destination .1 port <relayPort>`；不配默认路由，不启用 IP forward，不做 NAT。
5. 模型走 UDS，不需要网络。公网、DNS、其他宿主端口全部拒绝。
6. 进程退出且 Driver 确认组空后，释放网络租约、删 Veth/netns、关闭转发入口。

Linux 文件边界由 bwrap 强制：启动器先加入上述 netns 并进入调用 cgroup，再 bwrap `--unshare-mnt --unshare-pid --proc /proc`，不指定 `--unshare-net`。以最小只读根启动，只挂 `/usr`、`/bin`、`/lib` 等解释器依赖、固定租户工具只读根、本 call 的 agent 二进制、`/dev/null` 与 `/dev/urandom`；不挂引擎仓库、`.env`、Docker socket、其他项目/租户。项目 content 以 rw 绑定，`runtime/flows` 整棵 ro 绑定，本 call 目录 rw 绑定；HOME/TMPDIR 指向本 call 的 home/tmp。PID namespace 使子代理看不到宿主 `/proc`；UDS peer credential 仍给 Driver 提供宿主命名空间 PID。

需要 `bwrap`、`nsenter`（通常由 util-linux 提供）、`ip`、`nft`、可写 cgroup v2 和创建 netns 的权限。预检先逐个定位这些可执行文件，再真实创建一个临时 netns/Veth/nft 规则、连通本机 TCP 回声服务，并用 bwrap 探针验证 content 可写、runtime 只读、其他项目不可见、公网不可达，最后删除规则与临时资源。任一步失败，Flow 创建回 503 `120105`，不退回宿主网络。

子代理自身常态保持 1 条 PG 连接；持文件锁时额外占用 1 条钉锁连接。Driver 的 TCP 转发每个 call 额外占用 1 条后端连接，三条都使用本 call 角色，因此角色 `CONNECTION LIMIT` 必须为 3；单 call 容量按最多 3 条计算，而不是沿用 doc/92 的 1 条粗算。第 4 条连接必须被 PG 拒绝，不能靠连接池重试绕过。

### 9.2 macOS 网络

- Driver 同样在 `127.0.0.1:0` 起 PG TCP 转发；seatbelt 动态规则只允许 `remote ip "localhost:<port>"`。
- profile 保留执行、fork、项目读写所需权限，但默认拒绝网络，再按上述单端口放行。
- 文件 profile 同样从 deny default 开始：只允许读固定系统/租户工具、agent 二进制、当前项目 content 与整个 `runtime/flows`；只允许写 content、本 call 目录及其 home/tmp；拒绝写 `.control`、其他 call/execution、引擎仓库、`.env`、其他项目/租户。路径先 `realpath` 展开 macOS 的 `/tmp → /private/tmp`，禁止用字符串前缀代替规范化路径。
- 实现前必须完成最小探针：在 deny default 下既能执行子进程，又能连指定 localhost 端口，同时连接另一个 localhost 端口失败，并验证 content 可写、runtime 只读、其他项目不可读。当前只验证了 `allow default` 下 localhost 规则可解析，`deny default` 探针曾退出 134，不能把未通过探针写进“已支持”。
- 若本机 seatbelt 无法同时满足功能与隔离，预检失败，Flow 不可用；不降级为整段 `(allow network-outbound)`。

### 9.3 Linux cgroup

执行根、Driver 叶子、宿主叶子、每 call 叶子默认值：

| 叶子 | memory.max | pids.max | cpu.max |
|---|---:|---:|---|
| 宿主 | 256 MiB | 32 | 25000 100000 |
| Driver | 512 MiB | 128 | 不单独节流 |
| call | 1 GiB | 256 | 100000 100000 |
| 执行根 | 各叶子上限之和 | 各叶子之和加 32 | 不另设 |

全部叶子 `memory.swap.max=0`、`memory.oom.group=1`。Driver 启动后先创建执行根与自己的 driver 叶子并把自己写入 `driver/cgroup.procs`；宿主启动器写入 host 叶子，调用启动器写入 call 叶子，执行根最终只含子 cgroup、不直接住进程。沙箱启动器在 exec 子代理前先把自己写入调用 `cgroup.procs`，之后每个后代由 cgroup 自动继承；Driver 的 `Start()` 只证明启动器已创建，随后用 UDS peer credential 核实真实 agent PID 在同一 cgroup。杀组使用 cgroup.kill；先确认没有非本 execution 的 PID。

资源快照每秒最多写一次：读 `memory.current`、`pids.current`、`cpu.stat` 的 usage_usec 增量，写 call/execution 的 `resource_json`。快照写失败不影响业务，但连续失败写一条错误事件。

### 9.4 macOS 资源

- 每个 call 独立 PGID，Driver 保存 PID+processStart 名册；宿主独立 PGID。
- RSS 软阈值：宿主 256 MiB、Driver 512 MiB、call 1 GiB。Driver 每秒采样；连续 3 次超阈值先发取消，5 秒后仍未下降则杀本组。
- pids 软阈值 32/128/256，CPU 不另设累计上限；墙钟不设上限。
- macOS 没有 cgroup 硬限制，UI 必须显示 `source=soft`，不得显示成硬上限。能主动 setsid 逃出 PGID 的进程是已知平台边界，活体验收不把它说成已解决。

### 9.5 工具 ctx 逐项清单

| 能力 | 必给/禁给 | 缺省行为 |
|---|---|---|
| `fileLocker` | 必给 PG 实现；key=`<tenantId字节数>:<tenantId>|<Clean(absPath)>`，move 对源/目标排序后取两把 | 缺 ctx 拒绝 write/edit/move；锁连接独占，30 秒等待上限不变 |
| `fileBaseline` + `agentName` | 必给；每个子代理进程一份内存基准，read_file 记整文件指纹，write_file 写前比对，edit_file 以 old_text 为锚 | 缺基准时覆盖已有文件按“未读过”拒绝，不放宽为盲写 |
| 原子写 | 必给现有 `atomicWriteFile`；同目录临时文件写完再 rename | 不让读者看到半截文件；不把原子替换冒充并发冲突解决 |
| `ReserveStorage` | 必给；Driver 受理时预留，文件工具经 `flow_consume_call_storage` 消耗，bash 命令结束后补记 | 缺预留不启动 call；超额拒绝，不静默放宽 |
| 项目根/call 根 | 必给；content 与整个 runtime 可读，本 call+content 可写 | 路径越界直接工具错误；OS 沙箱同步拒绝 |
| `workspaceRef` | 必给 `tenantId/workspaceId/contentRoot/callRoot`，供锁键、路径解析与存储归属使用 | 缺 tenant/workspace 身份时拒绝文件工具，不从路径或 env 猜租户 |
| `read_file/read_text_file/list_directory/directory_tree/search_files/get_file_info/read_media_file/read_pdf_text` | 必给，再与 Agent allow 策略求交 | Agent 未 allow 则不声明；runtime 只读 |
| `write_file/edit_file/move_file/create_directory` | 必给，再与 Agent allow 策略求交；源与目标都只允许 content/本 call | 越界拒绝，不静默重定向；move 不得跨出可写集 |
| `get_time` | 必给 | 无外部依赖 |
| 前台 `bash` | 必给；直接在本 call 已应用的沙箱内执行，不再套普通 run 的放行网络 sandbox；等命令自然退出，无固定墙钟 | 不转后台 job；不提供 bash_output/stop_bash；停止/资源超限由 Driver 杀组 |
| bash 输出留存 | 必给现有尾部 64,000 字节回传与全文落盘行为；全文写本 call 的 `.tako/bash/`，回执带路径 | 缺留存实现不开放 bash，不把长输出全塞模型上下文 |
| `memory/search_memory` | 禁给 | 不注入记忆正文，不装配工具 |
| `search_history` | 禁给 | 无会话历史访问 |
| `read_skill/use_skill/read_skill_file/skill_install` | 禁给 | 不注入技能目录，不执行技能脚本 |
| MCP | 全部禁给 | 不启动 stdio，不注入 secret/env |
| `web_search/web_fetch` | 禁给 | 不注入 DeepSeek key；无公网兜底 |
| `delegate_task/create_orchestration/resume_subagent/start_flow` | 禁给 | 防嵌套与恢复逃逸 |
| `ask_user/enter_plan_mode/submit_plan/wait_task` | 禁给 | 宿主接口不提供这些能力 |
| 模型客户端 | 必给 UDS 代理客户端；包装器读取 §8.4 响应 trailer 并提交回执 | 无票/无代理拒绝模型调用；不读取厂商 key |

Agent 原策略与安全允许集取交集，不能因为 Agent allow 了禁给工具就恢复它。工具 schema 与具体执行对象必须来自同一个最终集合，schema 的路径描述同步改成“content 与 runtime 可读、本 call 与 content 可写”，不能沿用普通 run 的全 workspace 文案。文件工具的 PG 锁只覆盖文件工具；bash 直接写 content 不经过 fileLocker，同项目并发 call 对同一路径仍是“后写覆盖”，不承诺语义合并。发布准入会等所有活 call 退出，因此这条边界不会漏进发布窗口。

## 10. 配额、用量与存储

### 10.1 日额度

Driver 受理 call 的事务内执行：

```sql
SELECT COALESCE(SUM(tokens), 0) FROM tenant_usage_daily
WHERE tenant_id=? AND day=UTC当前日
```

与 `tenants.daily_tokens` 合并判断；受理事务先 `SELECT daily_tokens FROM tenants WHERE id=? FOR UPDATE`，串行化 Flow call 的起手额度检查。`used >= limit` 且 limit>0 时 call=`failed/quota_exceeded`。检查与 call 创建在同一事务，但不预占未来 token；已知边界是多个 call 同时越过日限额，最后一枪仍可能超用。本期不新增 token 预留，不把 run 的起手检查当 Flow 保证。

### 10.2 存储

这是 PG 里的逻辑配额，不是云服务器那种文件系统硬磁盘上限：call/execution 的预留与工具写入由数据库同步拒绝，tenant 实际字节在受理时按目录扫描；bash 后代不经过文件工具，单次命令仍可能短暂越界，命令结束后扫描本 call 目录补记并判 `storage_limit`。OS 层不做跨平台文件系统 quota，也不把逻辑预留说成硬限制。

- 默认 `-flow-call-storage-bytes=33554432`（32 MiB），允许 1–256 MiB。
- 默认 `-flow-execution-storage-bytes=268435456`（256 MiB），不得小于单 call 预留。execution 的 `storage_allocated_bytes + 本组新增预留 ≤ 上限`；allocated 已包含当前未释放预留，不再另加 reserved。整组 map_agent 在同一事务检查。历史 call 即使已结束并释放 tenant/execution reserved，也仍计入 execution allocated，避免多个小 call 累积绕过；8 个 32 MiB call 恰好达到 256 MiB，第 9 个才拒绝。
- 受理事务按 Flow → execution → tenant 的顺序锁定；`max_storage_bytes<=0` 保持既有“不限租户总字节”语义，但仍写 reservation 与执行级 256 MiB 上限。大于 0 时在 tenant 行锁保护下扫描**该租户全部 workspace** 的实际字节 `actualUsed = directoryBytes(tenantStorageRoot(workspaceRoot, tenantId))`，与现有 `workspaceReserve()` 的 `used` 回调逐字同范围，不能只数当前项目；并计算 `outstanding = tenant_storage.reserved - COALESCE(SUM(materialized_bytes),0)`，其中 SUM 只取本租户 `released_at IS NULL` 的 Flow reservation。其他 Provider/上传若同时持预留，其尚未落盘字节也保守留在 outstanding，不因扫描 workspace 目录而漏算或重复减免。检查 `actualUsed + outstanding + adding <= max`。已成功落盘的字节在 actualUsed 里，只把尚未落盘的 outstanding 再加一次；`materialized_sum>reserved` 是账本损坏，拒绝受理而不是 clamp 成 0。整组 map_agent 的预留要么全部写入，要么全部不写；不足时同事务把该组已创建 call 全写成 `failed/storage_limit`、不写 reservation、不启动任何进程，控制通道向宿主返回整组错误，成功项结果不假装存在。
- 写 reservation 行、增加 `tenant_storage.reserved` 与 execution.storage_reserved_bytes/storage_allocated_bytes，然后才启动进程。
- 文件工具在写/编辑/move 前调 `flow_consume_call_storage`，把本次新增字节计入 call.storage_used_bytes；edit 传 `max(0,新字节-旧字节)`，同一 workspace 内 move 传 0，create_directory 传 0。超过本 call 预留直接拒绝，负数 adding 由函数拒绝。写失败不退款，避免并发写入把已用额度算小；写成功后调 `flow_materialize_call_storage` 登记实际新增字节，把等量字节从 outstanding 转给目录 actualUsed，不能把同一字节同时算在两边。bash 在命令结束后只按本 call 目录的 `max(0,新字节-旧字节)` 登记 materialized；content 的 bash 写入无法可靠归属单 call，终态前保守保留整份 outstanding，只做 tenant 目录复查，不冒充精确 per-call 硬计量。
- 业务 `succeeded/failed` 的 `flow_complete_call` 条件终态更新与 `released_at=now()`、tenant reserved/execution reserved 减除在同一事务；SQL 必须要求 `released_at IS NULL`，防止双击误减。此时子代理可能还没退出，但 doc/92 已明确由业务写入者释放，Driver 不能推迟到 wait 后。已登记边界是：若 shell 故意留下 `cmd &` 后代，业务终态到组空之间仍可能继续写 content；Driver 必须在组空后复查实际字节，tenant 下次受理也重新扫描，不把 reservation 当作这段窗口的硬保证。
- `interrupted/cancelled` 由 Driver 在 wait 并确认进程组已空后调 `flow_tenant_storage_release(callId)`；启动对账同样必须先证明组空。释放函数按 callId 条件更新 `released_at IS NULL`，重复调用不再减额。
- 启动对账对终态 execution 的所有未释放 reservation 逐条补偿；先补扫 usage spool，再释放，重复执行不影响其他 call。Driver 收尾若发现本 execution 的 runtime 实际字节超过上限，execution 记 `interrupted/storage_limit`，不写成功；本 call 目录的超限文件可在组空后隔离，content 中已写入文件不自动删除。
- reservation 释放不代表删除结果文件；实际磁盘占用仍由项目目录计入租户存储使用量。

## 11. 调度、排空与启动对账

### 11.1 Claim

调度循环默认每 1 秒扫一次（`-flow-interval`，负数关闭）。一个事务：

1. `SELECT binary_build_id FROM flow_draining_builds WHERE released_at IS NULL AND binary_build_id=?`；有则不领。
2. 只取候选 id：`status='queued' AND deleted_at IS NULL`，`ORDER BY created_at,id LIMIT 8`，先不加行锁。逐个候选先 `SELECT ... FOR UPDATE NOWAIT` 锁 workspace 行，再 try 既有 workspace publication advisory lock，两者任一竞争就跳过；然后 `SELECT ... FOR UPDATE SKIP LOCKED` 复查 Flow，发布标记非空或行已被别的 Claim 锁住也跳过，保证 queued Flow 不会在发布窗口内被领走。这把锁与 `workspace_publish.go` 的 `lockWorkspacePublicationTx` 共用精确 key：`pg_advisory_xact_lock(hashtextextended('workspace-pub:' || workspaceId, 0))`，不得另造 Flow 专用 key。
3. 对每个仍 queued 的候选，在同一事务锁 tenant 的统计行：

```sql
SELECT pg_advisory_xact_lock(hashtextextended(?, 0))
```

其中 key 为 `flow-tenant:<tenantId>`。这是**引擎管理员连接**的操作，不是子代理权限。

4. 统计：

```sql
SELECT COUNT(*) FROM flow_executions e
JOIN flow_runs f ON f.id=e.flow_id
WHERE f.tenant_id=? AND e.status='running'
```

`-flow-max-drivers` 默认 8；计数满则跳过，Flow 保持 queued。
5. 生成 execution/instance id，冻结脚本后先启动一个**阻塞式 launcher**：它是本二进制，拿到 PID 与 processStart 后只在匿名 pipe 上等一个释放字节，尚未 exec Driver、尚未读脚本或模型配置。launcher 独立进程组；父进程只持 pipe 写端，子进程不继承写端。启动失败则保留 Flow=queued、不写 execution/instance，记日志后退避重试。
6. 在同一 Claim 事务写 Flow=queued→running、首次 `started_at=now()`、递增 `attempt_no`、插入 execution=running，并把 `flow_driver_instances` 注册为 active，`pid/process_start` 使用刚启动的 launcher 身份，`owner_pid/owner_process_start` 使用当前普通引擎身份。提交后先写 instance.released_at，再向 pipe 写释放字节并关闭写端；released_at 写入失败就关闭 pipe，让 launcher 退出。launcher 随即 `exec` 同二进制 `-flow-driver`，PID 与 processStart 不变，父进程继续持有该 `exec.Cmd` 并 `Wait()`。事务回滚或父引擎在释放前死亡，pipe 写端消失，launcher 因 EOF 退出，绝不会在 execution 未提交时先跑业务；提交后释放失败也按 launcher 退出交 supervisor 收口。Claim 为每个候选保存独立写端；候选失败或整笔事务回滚时，在返回事务前关闭本轮**全部** launcher pipe 写端并 `Wait()` 回收，launcher 未退出则按已核实的 PID+start 杀后等待，不得留下可能稍后读到释放字节的进程。

同一 Flow 只能一个 Claim 成功；同一租户的 advisory xact lock 串行化“统计再插入”，避免两个副本各看到 7 个后同时开第 8、9 个。Claim 的锁序固定为 workspace 行 → workspace publication advisory → Flow 行 → tenant advisory，不能先锁 Flow 再回头拿 workspace 锁。execution 与 driver instance 必须同事务提交，instance 的 PID+start 来自释放前已存在的 launcher，因此不存在“Claim 已提交、Driver 身份尚未登记”的对账空窗。

### 11.2 Driver 心跳与退出

Driver 默认 5 秒更新 execution 与 instance 心跳；租约默认 30 秒。心跳只用于健康展示。普通引擎持有 Driver 的 `exec.Cmd`，`Wait()` 返回才是本副本的退出通知。Driver 每次心跳还按 PID+processStart 核对 owner_pid；owner 已不存在或身份变化时停止接新 call、杀自己的调用组与宿主组后退出，不继续烧模型额度。Driver 正常退出前必须等待自己启动的所有调用组与宿主组退出；对 `wait()` 后仍为 running 的 call 才补 interrupted。仍有组未清时不得宣称正常退出，以非零退出交给 supervisor/启动对账按现场处理，不能靠补一行 interrupted 掩盖活进程。

### 11.3 发版排空

- `binary_build_id` 默认取可执行文件内容 SHA-256；部署可用 `TAKO_BUILD_ID` 指定发布号。
- 收到 SIGTERM 或执行 `yktako -flow-drain` 时，在 PG 插当前 build 的排空行，默认 `drain_after=now(), force_after=now()+10m`。
- 当前 build 不再 Claim；已 running Driver 继续执行脚本，包括尚未发出的后续调用。
- 当前 build 在排空表时，受理端拒绝新建：`/flow` 创建与 `start_flow`（含 recoveryOf）返回 409 `120206`，message=`Flow 正在发版排空，请稍后重试`；新活交给新 build 受理与 Claim（doc/92 §2.13「停接新 Flow」）。
- 新 build 不在排空表，可立即 Claim queued Flow；无需等旧 build 全部退出。
- 到 force_after：Driver 给宿主 cancel，10 秒后杀本执行所有叶子；未完整完成的 call=interrupted。仍 running 的 execution 由 Driver/本副本 supervisor 收为 interrupted，已终态 execution 不改；supervisor 写 waiting_user。
- 排空行在 build 所有 execution 终态且本 build 无 Driver 后标 released。重复命令幂等。

### 11.4 启动对账

新引擎启动时只处理自己能证明死亡的 Driver：

1. 读 `flow_driver_instances` 与 execution。
2. 同一 `host_id+boot_id`：重新读 instance PID 的 processStart；进程不存在或 start 不一致才标 instance=dead。Driver PID 仍存在且身份一致时，再核对 `owner_pid/owner_process_start`；owner 已死亡或 PID 被复用则标 instance=orphaned，认定它是失去属主实例的孤儿执行。两种证据都来自 OS 的 PID+start，不靠心跳超时推断。
3. Driver 被释放后必须先创建并持久化 execution.root_cgroup（macOS 先持久化 PGID/PID 名册），再启动宿主或任何 call；没有这一步就不准出现子进程。因此 dead launcher 且 `released_at IS NULL` 时直接证明未 exec；dead Driver 且 root_cgroup/名册为空时直接证明尚未启动子进程。Linux 同机对已证实 dead/orphaned 且 root_cgroup 非空的 instance，先按 Driver/PID+start/cgroup 身份校验，再 `cgroup.kill` 杀整棵执行树，等待为空。**仍存活的 orphaned Driver 即使 root_cgroup 为空，也不能把空目录当作清场证明**：它仍可能继续创建子进程，必须先按已核实的 Driver PID+start/PGID 杀死，等待并复查同一 PID+start 已消失（只有本进程的直接子进程才能 `Wait()` 回收），再检查 cgroup 与名册；若身份无法确认则保持 stopping，不得猜 PID。只有 PID+start 已消失且 cgroup/名册为空才允许写 Flow 终态；清理不了就保持 `stopping/stop_intent=recover`，health=`cleaning`。instance 与其 owner 都仍存活的 execution 不因新引擎启动而被杀。
4. macOS 同机按 PGID/PID+start 名册清理；仍活的 orphaned Driver 先杀并确认其 PID+start 消失，再确认整组名册为空。不能确认时同样保持 stopping，空名册不能替代对活 Driver 的终止证明。
5. 对确认 dead/orphaned 的 execution：先补扫该 call 目录的签名 usage spool；只有仍为 running 的 execution 才补收尾——按 PG 与已有文件补写执行级 `result.md`（已落定 call 结局与「后续脚本未执行」，doc/92 §4.1），未终态 call 补 interrupted，确认组空后补偿 reservation，无停止意图时 execution=interrupted，有停止意图且无 interrupted 分支时 execution=stopped。已 succeeded/failed/interrupted/stopped 的 execution 原样保留。supervisor 再按 execution 结局与 stop_intent 写 succeeded（须 execution=succeeded 且无停止意图）、waiting_user 或 stopped，写 finished_at，并在同一事务清空 stop_intent。
6. 异机实例只标记 lease 过期/不健康，不自动杀进程、不写 Flow 终态，并把 Flow 保持 stopping/cleaning。`yktako -flow-mark-driver-dead <instanceId>` 只写 driver_death_reported_at/by，明确表示“据报死亡”，不表示进程树已清空。所有 supervisor/启动对账写 waiting_user/succeeded/stopped 的事务都同时清空 stop_intent；重复对账不得把已清空意图再写回。
7. 异机永久故障且旧主机无法恢复时，运维必须先由部署层确认旧主机及整棵进程树已终止，再执行 `yktako -flow-attest-host-cleared <executionId> -host <hostId> -boot <bootId> -pgid <pgid> -reason <原因> -confirm`。命令核对 execution 身份，写 host_clearance_attested_at/by/reason 与审计事件；只有这份显式证明可以代替异机的组空检查。没有证明就只能显示不健康/正在清理，不能推进 waiting_user/succeeded/stopped。

因此“另一副本心跳超时”永远不会单独触发清扫或 Flow 成功/失败；清场证明也不能由普通 API 或子代理角色写入。

## 12. HTTP 契约

### 12.1 通用规则

- 全部使用 `{code,message,data}`，键序固定。
- 读面登录 + 项目/来源会话可见性；写面 member 起。
- 不存在、跨租户、不可见、已删除统一 404 `120001`，不泄露存在性。
- cursor 是 opaque base64；默认 limit=50，最大 200；非法 cursor 400 `120101`。
- 下列 JSON 是目标形状。开发第一步必须在隔离实例 curl 现有端点，迁移后逐路径实跑，再把真实字节抄入 `expected.json` 与 `contract_test.go`。

### 12.2 列表

`GET /api/workspaces/:id/flows?sessionId=&cursor=&limit=`

```json
{"code":0,"message":"","data":{"flows":[{"flowId":"fl_…","goal":"…","status":"running","currentPhase":"collect","counts":{"total":3,"queued":1,"running":1,"succeeded":1,"failed":0,"interrupted":0,"cancelled":0,"attention":0},"sourceSessionId":"ses_…","sourceRunId":"run_…","recoveryOf":"","recoveryDepth":0,"chainProcessCount":2,"resultPath":"","resultPublishStatus":"","createdAt":"2026-11-26T00:00:00Z","updatedAt":"2026-11-26T00:00:00Z"}],"nextCursor":""}}
```

`counts` 统计该 Flow 全部 execution 的 call；`attention` 在 waiting_user 时为 1，其他为 0。sessionId 只过滤，不改变可见性校验。

### 12.3 详情

`GET /api/flows/:id`

```json
{"code":0,"message":"","data":{"flowId":"fl_…","workspaceId":"ws_…","sourceSessionId":"ses_…","sourceRunId":"run_…","goal":"…","status":"running","health":"normal","currentPhase":"collect","script":"…","args":{},"allowAgents":["researcher"],"stopIntent":"","calls":[{"callId":"fc_…","callSeq":1,"executionId":"fe_…","attemptNo":1,"key":"…","label":"…","phase":"collect","agent":"researcher","prompt":"…","outputSchema":null,"status":"running","modelRounds":2,"inputTokens":100,"outputTokens":20,"lastProgress":"正在读取材料","activeCommand":"","activeCommandCount":0,"activeCommandStartedAt":null,"activeCommandOutputPath":"","resource":{"memoryBytes":1048576,"cpuPercent":12.5,"pids":4,"limit":{"memoryBytes":1073741824,"pids":256},"source":"hard"},"resultPath":"","error":null,"createdAt":"2026-11-26T00:00:00Z","startedAt":"2026-11-26T00:00:00Z","finishedAt":null}],"executions":[{"executionId":"fe_…","attemptNo":1,"status":"running","binaryBuildId":"build_…","driverInstanceId":"fdi_…","health":"normal","resource":{"memoryBytes":2097152,"cpuPercent":20,"pids":8,"limit":{"memoryBytes":9663676416,"pids":1312},"source":"hard"},"error":null,"startedAt":"2026-11-26T00:00:00Z","finishedAt":null}],"hasResult":false,"result":null,"error":null,"settleError":null,"recoveryOf":"","recoveryDepth":0,"chainProcessCount":2,"chainProcessReserved":0,"linkedTaskIds":[],"handoffFlowId":"","lastHeartbeatAt":"2026-11-26T00:00:00Z","createdAt":"2026-11-26T00:00:00Z","startedAt":"2026-11-26T00:00:00Z","finishedAt":null,"updatedAt":"2026-11-26T00:00:00Z","resultPath":"","resultPublishStatus":"","resultPublishError":""}}
```

删除旧 `runId/incident/driverEpoch`。密码、role DSN、call 票、模型 key、host/boot 安全信息不出 API。详情 `result` 用严格校验后的 `json.RawMessage` 注入响应，不先解成 `map[string]any`；这样 JSON `null` 与 `hasResult=true` 可同时表达，已接受 JSON 的键序也不会在 API 层被 map 重排。

`health` 是读侧派生值，不另存状态机：`normal`=当前执行/Driver 心跳未超过 15 秒或已终态；`unresponsive`=非终态且心跳超过 15 秒；`cleaning`=stopping 且组未空、正在杀组或等待异机清场证明。`hasResult` 只在 Flow=succeeded 且 final_result 非空时为 true；Driver 已写但 supervisor 尚未接受的 final_result 不对外冒充成功结果。`resultPublishStatus` 只取 `''/pending/publishing/published/blocked`。`chainProcessCount` 与 `chainProcessReserved` 都读恢复链根行；UI 可显示“已启动/已预留”，不能把 queued 未启动项说成真实进程。`handoffFlowId` 是 recoveryOf 接手写入的新 FlowId，handed_off 详情据此提供恢复入口；Task 接手不写该列，入口走 `linkedTaskIds`。

### 12.4 历史

`GET /api/flows/:id/history?cursor=&limit=`

```json
{"code":0,"message":"","data":{"events":[{"eventSeq":1,"kind":"execution_started","executionId":"fe_…","callId":"","text":"开始执行","payload":{},"createdAt":"2026-11-26T00:00:00Z"}],"nextCursor":""}}
```

kind 词表与 §5.2 一致：`flow_created/execution_started/execution_finished/call_started/call_finished/call_progress/call_tool/phase_changed/log/stop_requested/abandon_requested/handed_off/driver_dead_reported/host_clearance_attested/result_publish_started/result_published/result_publish_blocked`。payload 必须可 JSON 序列化且 ≤8 KiB；Flow 级事件 executionId 返回空串，execution/call 事件返回真实 id。

### 12.5 写口

- `POST /api/flows/:id/stop`：无 body。queued 直接终态化返回 HTTP 200；running/settling 受理返回 HTTP 202；重复请求幂等返回 200。data=`{"flowId":"fl_…","status":"stopped"}`（queued/已终态）或 `{"flowId":"fl_…","status":"stopping"}`（running/settling）。
- `POST /api/flows/:id/abandon`：无 body。data 同上；只受理 waiting_user，否则 409 `120103`。
- `POST /api/flows/:id/republish`：保持 doc/89 的请求与 data；仅 blocked。事务按 workspace 行 NOWAIT → workspace advisory try → 发布 flock try → Flow 的顺序加锁；锁忙返回 117113，不改变状态。取得 flock 即证明没有旧发布者仍在写盘；若 workspace 标记仍是本 Flow 则清掉，再置 pending、清空 `publication_epoch/result_publish_error`，下一次 reconcile 按 §13.1 重新准入。别人的标记不清，也不能在旧发布者仍持锁时抢先 republish。
- 旧 `GET /api/flows/:id/steps`、`POST .../pause`、`.../resume`、`.../calls/:callId/resolve`、`POST .../continue` 全部返回 HTTP 410 与 `120204`，message=`这个 Flow 操作已下线`。

状态翻转与通知在同一事务提交后发 `flows_changed`；通知变化发 `flow_notifications_changed`。HTTP 请求不直接杀进程。

### 12.6 通知

- `GET /api/flow-notifications?cursor=&limit=` → `{items,nextCursor,pendingCount}`。
- item：`{notificationId,flowId,relatedFlowId,taskId,kind,status,executionId,title,createdAt,updatedAt,resolvedAt}`；不含正文，类别文案前端按 kind 派生。
- `POST /api/flow-notifications/:id/dismiss` → `{notificationId,status:"dismissed"}`。
- waiting 与 succeeded 与 Flow 状态同事务写入；succeeded 同时按 §6.2 保留既有 `agent_notifications.flow_finished` 交付。
- 点击“去会话处理”只跳 sourceSessionId，不 dismiss、不 resolved。
- Task 关联/recoveryOf/abandon 把 pending waiting 置 resolved；recoveryOf 同时写 relatedFlowId，Task 关联写 taskId。stopped/handed_off 不新增通知。
- `flow_succeeded` 不因重新发布、页面刷新或通知已读而重复插。

### 12.7 start_flow 与 read_flow

`start_flow` 增加可选 `recoveryOf`：

- flow 规划 run：`recoveryOf` 必须空；保持当前完整创建能力。
- 普通主 Agent：`assembleRun` 查询当前用户、当前 sourceSessionId 下是否存在 waiting_user Flow；有则声明 `start_flow(recoveryOf)` 与 `read_flow`，否则不声明。`start_flow` 的 recoveryOf 必填；普通无 recoveryOf 创建仍拒绝。工具声明是起手快照，创建事务仍重新校验状态，避免 run 开始后旧 Flow 已被接手。
- `read_flow(flowId)` 只读 Flow 详情、execution/call 错误、结果路径与关联 Task；不返回秘密。
- recoveryOf 创建事务校验旧 Flow 属于同一 tenant/user/sourceSessionId 且 waiting_user，链深度 <8、根行 `chain_process_count+chain_process_reserved<64`；创建新 queued Flow 后旧 Flow=handed_off、行内 `handoff_flow_id` 写新 FlowId（doc/92 §6.3(b)「记下 newFlowId」）、waiting 通知 resolved，三者同事务。实际 call 受理还会再按整组数量检查一次，创建时不预占未发生的进程。
- 同一规划 run 最多提交 3 次脚本；第 4 次返回工具错误，不创建 Flow。
- 创建幂等仍用 `(source_run_id, create_idempotency_key)`；同键同内容返回旧 Flow，同键不同内容 409 `120102`。

## 13. 发布、删除与接手

### 13.1 项目发布准入

把“项目正在被谁写”定义为一个谓词：

- 活 run：现有 `runs.status='running' AND lease_until>now()`；
- 活 Flow：Flow 属于 workspace、未删除，且 execution 存在 running，或 Flow 状态为 `queued/running/settling/stopping`；
- `waiting_user/handed_off` 没有活写入者，不阻止发布，但仍阻止删除。

Claim 与新 run 按 workspace 行 → workspace advisory lock 的顺序加锁并检查标记；发布、删除与 republish 在同一顺序后再 try 共享 workspace 的发布 `flock`，不能形成 Flow→workspace 的反序。发布器在准入事务内先取得 PG 锁，再取得 `<workspaceRoot>/runtime/workspace-publish.lock` 的 OS `flock`，随后提交 `publishing`+workspace 标记，但**提交不释放 flock**；它跨过整个 ≤256 KiB 的文件写入，最后用新短事务按 epoch 条件收尾并提交后才释放。flock 必须在准入事务提交前取得，不能提交后再补取，否则删除或另一个发布者能插入空窗。PG 标记在提交后对 Claim/新 run 可见，flock 则保证 PG 连接中途断开时旧写者仍占着文件互斥；两者缺一不可。部署必须确认多副本共享同一 workspace 且该文件系统支持跨主机 `flock`，预检不通过就不启用发布，不能退回单进程锁。竞争时 pending 保持 pending，republish/删除返回 117113。doc/89 的 reconcile 候选同时包含 pending 与 publishing，但 publishing 只能按下面的同标记同 epoch 续跑：

1. 取得锁后复查没有活 run/活 Flow，再读 workspace 的 `publication_orchestration_id/publication_epoch` 与 Flow 的发布状态、epoch。标记为空则继续。非 `flow:` 命名空间的既有标记属于其他发布链，保留 pending 后退出。`flow:<id>` 标记指向的 Flow 不存在、已非 publishing 或 epoch 不一致时，它是上次已收尾/冲突留下的陈旧标记，在本事务清掉后继续；标记属于另一个仍 publishing 且 epoch 一致的 Flow 时，当前候选保留 pending 后退出。
2. 新领取只允许 `pending→publishing`：锁 Flow 行，条件更新状态并写 `publication_epoch=workspace.publication_epoch+1`；RowsAffected=0 时重读 Flow，不直接当成“别人已领”。若 Flow 已 published/blocked 则退出；若仍是 publishing 且 workspace 标记为空，说明发布标记丢失，条件更新 `publishing→blocked` 并写 `result_publish_error='发布标记丢失，请重新发布'`；若 publishing 但标记不是本 Flow 或 epoch 不一致，条件更新 `publishing→blocked` 并写 `result_publish_error='发布标记冲突，请重新发布'`。因为能持有发布 flock 就证明没有仍守约的旧发布者正在写盘；两种异常都保留别人的标记，不清空。
3. 新领取成功的同事务写 workspace 标记：orchestration 列用命名空间值 `flow:<flowId>`，epoch 与 Flow 行一致。提交这个准入事务后标记才对 Claim/新 run 可见；flock 不随事务提交释放，继续守住文件写入。新的普通 run 与 Flow Claim 都会拒绝，不存在“检查后放锁”的空窗。
4. 活写者存在时保留 pending，不写 blocked。若 workspace 标记已是 `flow:<flowId>`、Flow 仍是 publishing 且两者 epoch 相同，说明是同一发布者崩溃后的续跑：沿用原 epoch，不新建文件时复用文件头幂等。标记为空但 Flow=publishing 不走续跑路径，按第 2 步落 blocked。
5. 文件写完后另起短事务，重新按 workspace 行 → advisory 顺序加锁（flock 仍由本发布者持有），更新 Flow 时带 `WHERE id=? AND status='publishing' AND publication_epoch=<本场>`；成功落 published，I/O 失败落 blocked 与错误摘要。只有这个条件更新成功，才在 workspace 标记仍等于 `flow:<flowId>` 且 epoch 一致时清标记，提交后才释放 flock。条件更新影响 0 行时不得清标记，下次 reconcile 重查；旧发布者既不能清新标记，也不能把新 publishing/blocked 改回自己的 published。I/O 失败同样按本场 epoch 条件落 blocked 并清自己的标记，等显式 republish。
6. 成功交付的 `agent_notifications.flow_finished` 可以先生成；协调 worker 若因发布标记拿不到新 run，保留 pending 并重试，不能把一次锁竞争记成交付失败。任何提前退出都在回滚或提交后释放 flock；只有成功提交最终 published/blocked 更新并清掉本人标记后才算发布者收尾。

`flow:<flowId>` 与现有 orchestration id 不会同名；`workspace_publish.go` 必须复用同一把 workspace PG 锁与同一个 runtime flock 文件，并改为在 Flow 状态与 epoch 条件同时满足时才清标记，不新增第二把项目锁。flock 只保护文件写入互斥，不是业务状态真源；进程崩溃后 OS 自动释放，PG 的 publishing+标记仍在，下一轮 reconcile 按同 epoch 续跑。

### 13.2 删除

删除事务在现有检查中增加。事务必须先按 workspace 行 NOWAIT → workspace publication advisory try → 发布 flock try 的顺序加锁，再做下面计数与软删，和 Claim/新 run 准入共用同一把 PG 锁，并和发布器共用同一文件锁；不能无锁 COUNT 后另开事务删除。

```sql
SELECT COUNT(*) FROM flow_runs
WHERE workspace_id=? AND deleted_at IS NULL
  AND (status IN ('queued','running','settling','waiting_user','handed_off','stopping')
       OR result_publish_status IN ('pending','publishing'))
```

非 0 返回 409 `120205`，message 为 doc/40 同批登记的“项目还有未完成的工作”。workspace 行锁 NOWAIT、publication advisory try 或发布 flock try 失败返回既有 117113，不绕过发布写锁。现有 `117113` 仍只表示“项目正在发布结果”，不扩成删除忙保护，避免改变 `POST /api/runs` 的既有文案。stopped、published、blocked 的 succeeded 可删，但 blocked 也必须先取得同一发布锁，证明没有旧发布者仍在写盘；`succeeded+pending/publishing` 仍挡，直到发布器领取并收尾。删除仍先软删 Flow/停后台任务，再按项目清理队列删目录；不得先删文件。

### 13.3 Task 关联

- `RunTask` 增加 `source_flow_id text NULL`，索引 `(tenant_id,source_flow_id)`。
- `CreateTask` 工具入参增加可选 `sourceFlowId`；不提供时保持旧行为。
- 提供时事务锁 Flow，校验 tenant/user/sourceSessionId 与当前 run 一致，状态必须为 `waiting_user`。`handed_off/stopped` 不是可接手现场，第二个及后续关联 Task 明确拒绝，避免重复派发与重复模型费用。
- 第一条关联：Flow→handed_off、pending waiting→resolved、写 handed_off 事件。同一 Flow 只允许一条关联 Task；`linkedTaskIds` 至多包含该 TaskId，不因重复请求增长。
- Task 成功只结束 Task，不改旧 Flow 结果、不自动发布。Flow 详情 `linkedTaskIds` 按 TaskNo 升序返回。
- Task 创建失败则整笔回滚，不出现“Task 有了、Flow 未接手”。

### 13.4 recoveryOf

- recoveryRoot 为根 FlowId；depth 为父 depth+1；新 Flow 不继承旧 allowAgents、预算或脚本，必须重新明确。创建事务锁旧 Flow 与根 Flow，根行计数是并发恢复分支共享的唯一真源。
- depth=8 再创建返回工具错误“这条恢复链已经达到上限”，不创建 Flow；该错误不占用 HTTP 业务码。
- 真实子代理启动前在同一事务预占链进程名额；根行 `chain_process_count+chain_process_reserved+n>64` 时整组拒绝，对应 call=`failed/recovery_process_limit`，不发模型请求。`Start()` 成功才把 reserved 转 count；启动前取消/fork 失败只扣 reserved。整组 map_agent 必须原子预占，禁止并发 call 各自读到 63 后同时启动。
- 会话 Task 不计入 64。
- 新 Flow 的 sourceSessionId 必须是当前用户处理旧 Flow 的父会话，不能把 recovery 挂到别的会话。

## 14. 配置与错误码

### 14.1 Flags / 环境

| 名称 | 默认 | 说明 |
|---|---:|---|
| `-flow-interval` | 1s | Claim 轮询；负数关闭 |
| `-flow-max-drivers` | 8 | 每租户 running execution 上限 |
| `-flow-heartbeat` | 5s | Driver/资源观测周期 |
| `-flow-lease` | 30s | 健康/排空参考租约，不用于自动接管 |
| `-flow-drain-timeout` | 10m | 同 build 排空上限 |
| `-flow-stop-grace` | 10s | 用户停止后杀组宽限 |
| `-flow-call-storage-bytes` | 32 MiB | 每 call 预留 |
| `-flow-execution-storage-bytes` | 256 MiB | 每 execution 预留总上限 |
| `-flow-netns-prefix` | 10.253.0.0/16 | Linux call 网络租约 |
| `TAKO_FLOW_ROLE_ADMIN_DSN` | 无 | 建每 call PG role；无则预检失败 |
| `TAKO_BUILD_ID` | 二进制 SHA-256 | 排空分组 |
| `TAKO_FLOW_WORKSPACE_ROOT` | 现有 workspace | 必须与引擎 `-workspace` 对齐 |

删除 `-flow-lease` 的旧 goroutine 接管语义、`-flow-runner`、Node 版本旗标与 QuickJS WASM 路径。`-flow-lease` 只保留为健康展示和排空参考。

### 14.2 业务码

实现同批登记 doc/40，不能只留在施工包：

| code | HTTP | message | 用途 |
|---:|---:|---|---|
| 120201 | 404 | 找不到这条 Flow 通知 | 通知不存在/不可见 |
| 120202 | 409 | 这条 Flow 通知当前状态不能这样处理 | dismiss 状态冲突 |
| 120204 | 410 | 这个 Flow 操作已下线 | steps/pause/resume/resolve/continue |
| 120205 | 409 | 项目还有未完成的工作 | 删除项目时存在未终态 Flow 或正在发布结果的 Flow |
| 120206 | 409 | Flow 正在发版排空，请稍后重试 | 排空 build 的受理端拒绝新建 Flow |

保留 120001/120002/120101/120102/120103/120106。120105 文案改为“Flow 运行环境不可用”，doc/40 去掉 Node/QuickJS 描述。120104 incident stale 随 resolve 删除。复用 117113、111408、111901、114001、112001、112003。

调用/execution 的 `error.code` 是机器分类，不进 message：`script_error/host_protocol/agent_unavailable/agent_error/quota_exceeded/quota_unavailable/storage_limit/recovery_process_limit/process_limit/resource_memory/resource_pids/driver_down/drain_timeout/output_schema_invalid/result_missing/result_too_large/result_invalid/cancelled/upstream_failure`。

## 15. 前端完成线

- `flowApi.ts` 使用判别联合描述 call/execution/Flow 状态；删除 step、incident、driverEpoch、runId 和 pause/resume/resolve。
- Flow 列表卡显示状态、当前阶段、call counts、recovery 链与发布状态。
- Flow 详情显示 execution 列表、call 列表、错误、最近心跳、活动命令数/开始时间/输出路径、资源 current/limit/source、链已启动/已预留数；不再显示求值 step 抽屉。
- queued/running/settling 显示停止；stopping 显示清理中；waiting_user 显示去会话处理与放弃；handed_off 显示 linkedTaskIds、recoveryOf 与 `handoffFlowId` 的恢复入口；succeeded 显示结果与 republish；stopped 只显示历史与重新发起独立 `/flow` 的入口。
- 导航栏增加铃铛与 pending 角标；点击打开完整通知列表页/面板，列表全展开，不做内部滚动条。通知可 dismiss，等待项可跳来源会话。
- 普通主 Agent 收到 waiting 通知后，在父会话输入区展示“去处理”的轻量入口，不自动发消息、不自动起 run。
- `flows_changed` 与 `flow_notifications_changed` 都触发所属列表/详情/角标重拉；重连先全量拉，再按游标续读。
- ≤860px：Flow 详情改为单列，资源卡换行；通知入口保留，操作按钮不挤成图标缩写。

## 16. 测试与活体验收

### 16.1 确定性单测

至少覆盖：

1. A/B/C：B 失败无 C 行；A 成功结果保留；settling 只在 Driver 写。
2. call 业务失败=failed，进程被杀=interrupted；用户停止且无 interrupted 分支时 execution=stopped，有中断分支时 execution=interrupted；queued Flow 无 execution 时由 stop API 同事务调用 supervisor 助手直接写 Flow=stopped，不卡 stopping；所有 Flow 终态收敛清空 stop_intent；三者不混写。
3. Driver 不写 Flow 终态；supervisor 组非空时拒绝 waiting/succeeded/stopped；finished_at 只在终态收敛写。
4. Claim 两并发只一个 execution；同租户第 9 个留 queued；不同租户不受影响；发布标记存在时 queued 也不被 Claim。launcher 释放前崩溃不得产生 Driver 业务；Claim 提交后、释放前崩溃能按已登记 PID+start 证明 launcher 死亡并收敛；释放后 exec 保持 PID/start，注册不存在空窗。另造“释放字节已写、launcher 尚未 exec、owner 已死、root_cgroup 仍为空”的窗口：必须先杀活 launcher 并确认 PID+start 消失，才可写终态；只凭空 cgroup 收敛判红。
5. 排空：同 build 不 Claim，新 build 可 Claim；排空 build 的受理端拒新建（120206）；超时按 interrupted 收口。
6. usage：普通 JSON/SSE trailer、OpenAI/Anthropic 用量口径、签名错、key 错、call 错、超 50 轮、重复 receipt、同 id 不同字节；Driver/child 双提交只加一次，事务 rollback 时 token 不增加，spool 可补账。
7. 存储：业务 succeeded/failed 在进程退出前释放；interrupted/cancelled 必须等组空才补偿；双击完成、重复补偿、并发补偿只释放一次；终态回滚时 reservation 不释放；execution 历史 allocated 不被后续 call 重置；8 个 32 MiB call 可占满 256 MiB、第 9 个拒绝；负数 adding 与 bash 净减字节不得退还已用额度。文件工具成功写入后 actualUsed 与 outstanding 之和只算一次，失败写入仍占 outstanding；materialized_sum>reserved 拒绝受理；content bash 无法归属的字节明确保持保守占用。
8. 角色越权：邻行、secret、advisory lock、其他 call、其他数据库连接全部真实拒绝。同一 call 的中继后端、状态连接、持锁连接三条可同时存在，第 4 条被 `CONNECTION LIMIT 3` 拒绝。
9. final_result：空串失败、JSON `null` 成功、合法 JSON 原文保留键序、重复键/尾随内容/超 32 层拒绝、非 JSON report_md、256 KiB 边界；失败不写 final_result；output schema 不匹配落 result_invalid。schema 保持 doc/86 子集：所有 `$ref`/format/pattern/组合/未知关键字在模型调用前拒绝并落 output_schema_invalid；64 KiB、32 层、256 节点三个边界分别实测。
10. Task 关联/abandon/recoveryOf/通知 resolved 同事务；任一失败整体回滚；recoveryOf 同事务写旧 Flow `handoff_flow_id`；成功仍生成既有 flow_finished 交付，失败/等待不生成；同一 Flow 的第二个关联 Task 在 handed_off 上被拒，不重复派发。
11. depth=9 与根行 count+reserved 超 64 被拒；整组原子预留；Start 成功 reserved 转 count，启动前取消只扣 reserved；Task 不增加链进程数。
12. 发布：活 run、活 Flow 都挡；waiting/handed_off 不挡发布但挡删除；succeeded+pending/publishing 挡删除，blocked/published 在取得发布锁后可删；准入事务提交前取得共享 workspace 的 flock，提交 PG 标记后继续持锁跨文件写入，锁忙留 pending，republish/删除锁忙回 117113；准入提交后断 PG 连接仍由 flock 挡住第二个发布者；`flow:<id>`+epoch 标记保留，陈旧其他 Flow 标记按归属/epoch 清理，别人的有效标记不清；publishing+标记丢失/冲突落 blocked，republish 重新领取，同标记同 epoch 才续跑；最终 published/blocked 更新带本场 epoch，旧发布者不能清新标记或覆盖新状态。
13. 旧端点全部 410；DTO 不含 password/ticket/key/incident/runId；health 三值与 publish status 词表固定。
14. Host 坏帧、超长帧、PID 复用、退出无终态、重复 call_result；Host/脚本自身错误且零业务失败 call 时 execution=failed，不因“没有 failed call”卡死；本地 supervisor 仅在 Wait+组空后补 interrupted/stopped。普通引擎死亡但 Driver 仍活时按 owner PID+start 判 orphan；Driver 自停或重启对账按 cgroup/名册清组，owner 仍活的 Driver 不被新引擎误杀。
15. 文件沙箱：Linux bwrap 与 macOS seatbelt 都允许 content/本 call 写、runtime 只读，拒绝其他项目与 `.control` 写；工具面与 OS 面结论一致。
16. 前台 bash 无固定墙钟；stop/resource kill 才终止；最小环境不含 Driver secret，沙箱内公网/DNS/其他 localhost 端口失败。
17. 异机心跳超时不写终态；mark-driver-dead 只记录；缺 host-clearance attestation 不收敛，有审计证明后才允许 waiting/stopped。
18. 每次新 call 冻结当时 Agent 规格；Flow 创建时没有 agentSnapshot；Agent 在受理时已禁用则 agent_unavailable，不起进程。

### 16.2 活体脚本

所有脚本参数化 `TAKO_BASE/TAKO_ENV/TAKO_PG_DSN/TAKO_WS_ROOT`，使用隔离库与隔离 workspace；禁止调用 `/api/dev/reset`。本地 fake model 提供确定性工具调用与 usage，不让网络供应商行为决定红绿。当前平台确实无法执行的检查必须在 `expected.json` 的 `declared_not_asserted` 登记原因，或保留红灯；自动 skip 不算通过，也不口头降级完成线。

- `flow_lifecycle_live.sh`：创建 A→B→C 成功；最终结果与发布；核对既有 flow_finished 父会话交付与 file_ref；stop；waiting→abandon；确认失败/等待无自动协调 run；旧端点；分页/不可见。
- `flow_crash_live.sh`：kill -9 子代理、Host、Driver、普通引擎；分别覆盖 launcher 释放前、Claim 提交后释放前、释放后尚未 exec/root-ready、Driver exec 后四个窗口。杀普通引擎后必须在同一主机、同一 workspace 与 PG 上重启一个隔离引擎，由启动对账按 owner/Driver PID+start 与执行根 cgroup/进程名册清 orphan，再核对 usage 已落部分、签名 spool 补账、reservation 释放、waiting_user、无自动续跑。释放后空 cgroup 场景必须实际验证活 launcher 被终止且 PID+start 消失后才写终态；若不重启，只能断言 Flow 保持 stopping/cleaning，不得把孤儿仍活着写成已收敛。异机只标不健康，缺清场证明不收敛。
- `flow_multireplica_live.sh`：两引擎共享 PG/Redis/workspace；争领、租户上限、排空、发布/删除锁、异机心跳超时不误清扫。
- `flow_sandbox_live.sh`：PG 邻行越权、secret 读取、公网/DNS/其他 localhost 端口、runtime 可读但不可写、其他 call 可读不可写、content/本 call 可写、其他项目不可见、UDS 无票；Linux cgroup OOM/pids；macOS deny-default 功能/文件探针与 RSS 软限制。
- `flow_notifications_live.sh`：waiting/succeeded 同事务、双击、 dismiss、跳转不销账、Task/recovery/abandon 销账、重连不重复。

机器验收命令：

```bash
cd yk-tako-eino
PATH="$HOME/sdk/go1.27.0/bin:$PATH" go test ./internal/runengine
PATH="$HOME/sdk/go1.27.0/bin:$PATH" go vet ./internal/runengine
PATH="$HOME/sdk/go1.27.0/bin:$PATH" go build ./cmd/yktako
cd ../web
npm run typecheck
npm run build
cd ..
bash scripts/acceptance/check-expected.sh
python3 scripts/acceptance/assert_contract.py
bash scripts/acceptance/flow_lifecycle_live.sh
bash scripts/acceptance/flow_crash_live.sh
bash scripts/acceptance/flow_multireplica_live.sh
bash scripts/acceptance/flow_sandbox_live.sh
bash scripts/acceptance/flow_notifications_live.sh
bash scripts/acceptance/spotcheck.sh
python3 scripts/build-doc-html.py --check
bash scripts/check-master-plan.sh
bash scripts/check-doc-layout.sh
```

### 16.3 浏览器活体

必须用真实 dev UI 走：

1. `/flow` 成功 A/B/C，面板出现 execution/call/资源，不出现在会话运行列表，结果可预览。
2. B 失败后 A 收尾、无 C、铃铛等待项；“去会话处理”只跳转。
3. 父会话 Task 关联后 handed_off、通知 resolved、旧 Flow 不成功不发布。
4. 新开父会话恢复，`start_flow(recoveryOf)` 生成新 Flow；旧 Flow 显示恢复链接。
5. stop→waiting_user→abandon→stopped；双击不重复。
6. 活 Flow 时发布/删项目被挡；等待/接手后发布可继续、删除仍挡。
7. 桌面与 ≤860px；页面刷新、SSE 重连、角标与列表一致。

## 17. 文档同批收口

实现与验收同批修改：

- doc/92：头注改“方案已点头、已落地/部分落地”，状态以代码与验收为准；补本施工包钉死的发布、删除、Driver 上限、工具 ctx、存储补偿、网络实现；明确 queued 停止由 supervisor 助手直接收敛 stopped 并清 stop_intent，以及 launcher 释放握手与 owner 死亡证据。
- doc/93：删除 continue、Flow failed、预算耗尽分支；按 §12.6 重写销账。
- doc/85：v1 产品入口与历史状态保留，施工设计标为已由 doc/92 取代；删除“点击继续才判断 Todo／新 Flow”等旧模型。
- doc/90：明确历史实验，不再作为现行施工真源；清理当前状态表述中的 Todo Driver/旧重跑模型。
- doc/89：补项目静默、活 run∪活 Flow、`flow:<flowId>`+epoch 发布标记、准入事务提交前取得共享 workspace flock、提交 PG 标记后持续持锁跨文件写入、锁忙留 pending、republish/删除同锁，并保留既有成功父会话交付。
- doc/40：登记 §14.2 业务码与 120105 新含义；在 117113 用途中补 Flow republish/删除项目时发布 PG 锁或 flock 忙，保留原 message。
- doc/19-v6/19v6-04 与 `scripts/acceptance/expected.json`：人读版与机器真源同批。
- doc/README、doc/16：只保留当前结论，不把旧的“用户点击继续”“预算耗尽 failed”堆在最新基线里；更新 #9c 与 §2c Flow 行。
- 根 README：删除 Node/QuickJS 启动依赖，补 Linux `bwrap`、`nsenter`（util-linux）、`ip`、`nft`、cgroup v2 与 macOS seatbelt 前置；明确 Flow 预检失败时不可用，不静默降级；发布额外要求多副本共享 workspace 且 runtime 发布锁支持跨主机 flock。
- 重跑 `scripts/build-doc-html.py` 生成网页版，不手改 HTML。

## 18. 禁止事项与交付证据

### 禁止

- 不自动 commit/push/deploy。
- 不在创建 Flow 的 HTTP 路径直接起 Driver。
- 不把子代理做成 run/session，不恢复 Flow 聊天。
- 不直连厂商模型，不把 API key 放 env/argv/PG 普通表/日志；内部进程不继承普通引擎环境。
- 不让子代理拥有裸表 DML 或任意 advisory lock。
- 不因沙箱、nft、cgroup、seatbelt 不可用而退回公网或宿主网络。
- 不用心跳超时单独证明进程死亡，不跨副本杀组；不用运维未确认的清场证明写终态。
- 不在终态事务之外重复记 token，不用终态汇总替代逐枪账。
- 不把逻辑存储预留说成文件系统硬配额，不给 Flow bash 加固定墙钟。
- 不用 `/api/dev/reset` 清测试数据，不杀端口占用者，换隔离端口。
- 不保留 Node/QuickJS/flowsup 旧入口，不做 v1 兼容双读。
- 不把未跑的 curl、未跑的 Linux、未探针通过的 macOS 写成已验收。

### 开发完成后必须交付

1. 代码 diff 与删除文件清单，尤其 Node/QuickJS/flowsup 全链删除。
2. v2 SQL 在空库与 v1 废弃迁移的真实执行输出。
3. 每个新端点的 curl 请求/原始响应，及抄入 expected.json/contract_test.go 的对应位置。
4. Go test/vet/build、前端 typecheck/build 的原始结果。
5. 五个活体脚本的逐场景绿/红计数与日志路径；红项不得口头降级。
6. kill -9 前后 PG 的 execution/call/usage/reservation 快照。
7. 双副本 Claim、上限、排空与误清扫防护输出。
8. Linux/macOS 网络与资源负路径输出；当前 macOS deny-default 未通过探针属于实现前置，不算既有通过。
9. 浏览器走查的截图/录像或可复现步骤与观察点。
10. doc/README、doc/16、doc/40、doc/93、19v6-04、expected.json 同批 diff 与文档检查结果。

## 19. 内部施工顺序（不需用户逐拍确认）

1. 起隔离当前引擎，curl 旧 Flow 端点并保存原始字节；确认真实 PG schema。
2. 写 v2 SQL、状态机与角色函数，在隔离库迁移；先跑 schema/权限测试。
3. 实现内部进程模式、Host 协议与 fake model，跑 A/B/C 确定性测试。
4. 实现 Driver、子代理 PG 黑板、模型代理、逐枪 usage 与存储事务。
5. 实现 Linux/macOS 网络、cgroup/进程组、资源快照与崩溃对账。
6. 接 Claim、排空、发布/删除、Task/recoveryOf、通知与 API。
7. 改前端并跑 typecheck/build；启动 dev UI 走浏览器活体。
8. 跑全部机器/活体/文档检查，修到全绿；如有平台阻塞，明确保留红灯并报告，不缩小完成线。
