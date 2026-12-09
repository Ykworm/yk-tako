# tako

tako 是一个多租户 Agent 运行时与 AI 工作台。你给它一个目标，它不仅能对话，还能读写项目、执行命令、搜索资料、委派子代理，把长工作拆成可恢复的 Task，最后交付一份可以打开检查的文件。

例如你说：「调研两个方案，修改这个项目，跑完构建，最后给我一份报告；构建期间我还要问别的问题。」主 Agent 可以直接修改文件，让两件调研 Task 按依赖推进，把长构建留在后台；需要结果时主动等待，完成后验证并发布报告。页面能看到工具调用、任务进展和改动文件，而不是只看到一句“正在处理”。

如果目标本身是一套确定的编排——「A、B 并行调研，都完成后交给 C 汇总」——可以用 `/flow`：模型把编排写成一段 Starlark 程序，引擎起独立子代理进程按程序执行，面板实时可见；某个环节失败后先收尾、再等人回会话，由主 Agent 决定修完还是重开，不会悄悄自动重试。

tako **不是知识库产品**：记忆与检索只支撑 Agent 工作。它也**不是多人协同编辑产品**：一个员工一个项目，项目文件由本人的多场会话共享；团队共享账号、额度与审计，不共享文件。

技术栈：**Go 1.27 + [Eino](https://github.com/cloudwego/eino) + Gin + PostgreSQL/pgvector + Redis**，前端 **Vue 3 + Vite**。`pipeline` 记忆模式另用 Redpanda 派送抽取作业。唯一服务入口是 `yk-tako-eino/cmd/yktako`。

## 架构导览

**进度叙事（面试／对外一页）**：仓库根目录 [`brief/`](brief/)——已做成／怎么做的／缺口与下一步，正文在 Markdown，[`brief/index.html`](brief/index.html) 渲染它们。本地：`cd brief && python3 -m http.server 8765`。叙事冲突时以 `doc/16` 为准。

**在线文档站**：<https://tako.docs.yktea.fun/> —— 五张可交互说明页，加上全部文档的网页版（每个 md 一页）。改 `doc/` 里的东西推 main 就自动重新发布。

[![tako 系统架构总览](doc/assets/tako-architecture.png)](https://tako.docs.yktea.fun/assets/tako-architecture.html)

五张说明页，点开即用：

- [系统架构总览](https://tako.docs.yktea.fun/assets/tako-architecture.html)：谁把什么交给谁，同步执行与异步任务怎样接成一条交付链。
- [单场 run 生命周期](https://tako.docs.yktea.fun/assets/tako-run-lifecycle.html)：创建、模型工具循环、九种帧、定稿、等人、压缩与显式续跑。
- [长任务与多 Agent 编排](https://tako.docs.yktea.fun/assets/tako-orchestration.html)：持久 Task、依赖、shared/isolated、后台 bash、发布、通知与重规划。
- [数据、状态与存储](https://tako.docs.yktea.fun/assets/tako-data-model.html)：PostgreSQL 表、四类 Redis 临时状态、项目 content/runtime、会话 wire 与记忆双模式。
- [Flow 求值 step 驱动](https://tako.docs.yktea.fun/assets/tako-flow-driver.html)：**v1 历史页**（QuickJS runner 五拍循环与 step 重放）。现行 Flow 已换成 Starlark Driver + 独立子代理进程，执行与恢复真源是 [doc/92](doc/92-动态工作流Flow-项目进程与用户触发恢复.md)；本页待按 v2 重写。

离线看：克隆仓库后用浏览器打开 `doc/assets/` 下的同名 HTML，无需构建或联网（GitHub 上点 HTML 文件只会显示源码，所以上面的链接指向线上站）。

这些页面是现行文档的导读，不是另一份施工契约；实现与专项文档冲突时，以代码和专项文档为准。

全部文档另有网页版：`doc/html/` 下每个 md 对应一页，由 `scripts/build-doc-html.py` 从 md 自动生成（内容以 md 为准）。线上入口是 <https://tako.docs.yktea.fun/>；本地入口是 `doc/index.html`（站点首页）与 `doc/html/index.html`（全部文档索引）。

## 快速开始

### 1. 启动开发环境

前置条件：

- Go 1.27；脚本会把 `$HOME/sdk/go1.27.0/bin` 加进 PATH。
- Node.js >= 20.19。
- 本机可用的 Redis 与 PostgreSQL 工具；端口已有实例就复用，否则脚本会在本地创建开发实例。
- 至少一个可用模型。可以在启动前配置平台默认模型，也可以注册后在配置页给当前租户安装模型密钥。租户没有可用密钥时，run 会按设计拒绝，而不是悄悄换用别人的 Key。

在仓库根目录执行：

```bash
./scripts/dev.sh
```

默认地址：

- 前端：<http://127.0.0.1:5173>
- 引擎：`127.0.0.1:8901`
- Redis：`127.0.0.1:6390`
- PostgreSQL：`127.0.0.1:5433/tako`
- Bifrost（LLM 网关，doc/112）：<http://127.0.0.1:8080>——默认随 dev.sh 起（`TAKO_DEV_BIFROST=0` 关；`BIFROST_PORT` 换端口），setup token 在 `tmp/dev/bifrost-setup-token`（0600）

`dev.sh` 会自动生成开发用的 `TAKO_JWT_SECRET` 和 `TAKO_DATA_KEY`。手动启动引擎时，需要自行提供至少 32 字节的这两个值。

### 2. 注册并配置租户

第一次使用可以先用 API 注册；注册会创建个人租户，密码至少 8 位：

```bash
curl -s -X POST http://127.0.0.1:8901/api/auth/signup \
  -H 'Content-Type: application/json' \
  -d '{"email":"you@example.com","password":"changeme123"}'
```

然后打开前端，在配置页为当前租户安装模型密钥，再登录并发送第一条消息。完整业务链是：**注册 → 配置当前租户模型 → 登录 → 发消息**。

### 3. 选择记忆模式

默认 `pipeline` 模式使用 PostgreSQL 两层记忆、Redpanda 异步抽取和 BM25 召回。若启用后台抽取，需要配置 `TAKO_REDPANDA_BROKERS / USER / PASSWORD / MECH`；不配 broker 也能启动引擎，但抽取作业会留在队列里等待，不能当作已经完成。

如果希望少一套 MQ 依赖，可在启动前设置：

```bash
export TAKO_MEMORY_MODE=markdown
```

此模式同步维护用户 `USER.md` 与项目 `runtime/memory/MEMORY.md`，不启动 Redpanda 和 BM25。两种模式共用对话块召回。

对话原文检索默认走 PG（`pg_search`），不依赖额外组件；要启用 ES 词法 + Milvus 向量的混合检索（doc/84），设置 `TAKO_DIALOGUE_RETRIEVAL=hybrid` 并配置 `TAKO_ES_* / TAKO_MILVUS_* / TAKO_DIALOGUE_EMBEDDING_*`，缺配置会在启动时明确拒绝而不是静默降级。

**本机开发不走 docker**：Redpanda 用服务器上的 broker，配置在 `yk-tako-eino/.env` 的 `TAKO_REDPANDA_BROKERS`（引擎 godotenv 自读，连通性 2026-11-28 实测可达）；`dev.sh` 识别这份配置，本机没有 docker/podman 也能按 pipeline 模式正常启动。

### 常用开发命令

```bash
./scripts/dev.sh status
./scripts/dev.sh stop
./scripts/dev.sh restart

ENGINE_PORT=8905 WEB_PORT=5180 REDIS_ADDR=127.0.0.1:6392 PG_PORT=5434 ./scripts/dev.sh
```

### 测试与构建

```bash
cd yk-tako-eino
PATH="$HOME/sdk/go1.27.0/bin:$PATH" go test ./internal/runengine
PATH="$HOME/sdk/go1.27.0/bin:$PATH" go vet ./internal/runengine
PATH="$HOME/sdk/go1.27.0/bin:$PATH" go build ./cmd/yktako

cd web
npm run typecheck
npm run build
```

单元测试不调用模型，不需要 API Key。契约与活体验收见 [scripts/acceptance/README.md](scripts/acceptance/README.md)；请使用隔离引擎，不要拿开发库做全量重置。

## 排查问题 SOP

排查任何「行为不对」，第一步永远是**确认你在跟哪个引擎进程、哪个库、哪个二进制说话**。本机经常同时跑多个引擎实例（开发 8901、验收 8943/8947…），而本仓库最高频的三类假故障恰好都是定位错误造成的：**改了代码没重启（引擎是旧的）**、**连错库/拿旧库状态复现新问题**、**测试数据没清理**。2026-11-28 排查 Flow 恢复链失败时，前两步差点把整场排查拐进「代码有 bug」的死胡同——实际代码已修、引擎没重启，最后靠二进制字符串比对才排除。

### 第 0 步：定位三件套——谁在跑、连的哪个库、端口上是谁

```bash
ps aux | grep yktako | grep -v grep     # 所有引擎实例：PID、启动时刻、二进制路径、-pg 指向的库
lsof -tiTCP:8901 -sTCP:LISTEN           # 你以为你在用的端口上到底是谁
```

- 从命令行的 `-pg dbname=…` 直接读出每个实例连的库。先钉死「现象发生在哪个库」，再看别的——在验收库上复现开发库的现象（或反过来），查一晚上代码，两边根本不是同一个世界。
- 端口被占先 `lsof` 查是谁：可能是你自己留着的实例，换端口，不要杀别人的进程。
- **重启用的是新 shell**：上一次启动的 export（如 `TAKO_MEMORY_MODE`）不会跟过来，环境断档本身就能让引擎「起不来」——先比对两次启动的环境，再怀疑代码。

### 第 1 步：引擎是不是旧的（改动没生效）

```bash
ls -l <ps 里抄来的二进制路径>                              # 二进制构建时刻
ls -lt yk-tako-eino/internal/runengine/*.go | head -5      # 源码最近一次改动
```

- 二进制比源码旧 = 你在跑旧代码：`./scripts/dev.sh restart`（会重新构建）。`go run` 场景看父进程的启动时刻，同一判据。
- 终手段（确认旧二进制里有没有某个特性）：`LC_ALL=C grep -a -c "<特征字符串>" <二进制>`，比如拿一条新错误文案当探针。
- 没这一步会怎样：整场排查对着一份已经不存在的代码找 bug。

### 第 2 步：错误现场三查——DB、事件链、日志

Flow 类问题（`host_protocol`／`agent_failed` 等错误码）按顺序查（`$PG` 指向你本机的 psql，不在 PATH 时用 PG bin 目录下的那份）：

```bash
$PG -h 127.0.0.1 -p 5433 -d <库> -c "SELECT id,status,error_code,left(error_message,120),created_at
  FROM flow_executions WHERE flow_id='<flowId>' ORDER BY created_at;"
$PG … -c "SELECT kind,text,payload,created_at FROM flow_events
  WHERE flow_id='<flowId>' ORDER BY event_seq;"                    # 事件链：死前最后一帧是什么
$PG … -c "SELECT count(*) FROM flow_agent_calls WHERE flow_id='<flowId>';"
```

- `error_message` 是唯一真源。像 `record not found` 这种裸 gorm 文本说明错误没被包装，只能反推：零调用行 = 受理事务回滚（死在受理段）；事件链里「死前最后一帧 + 下一帧缺失」框定死在哪两帧之间。
- 引擎日志：`dev.sh` 起的实例打到你的终端（终端关了日志就没了，重要实验用隔离实例，日志落 `tmp/<实例名>/*.log`）；run／会话类问题同理查 `runs`／`runlog_entries`／`run_questions`。
- 事件与状态是同事务写入的（见 [doc/92](doc/92-动态工作流Flow-项目进程与用户触发恢复.md)），事件链不会说谎；终端里的印象会。

### 第 3 步：数据状态——清没清、脏没脏、打的是哪个模型

- **永远不调 `DELETE /api/dev/reset`**：全库 TRUNCATE、无认证、清不掉单个测试账号，会把开发库的会话历史、账号、租户配置一起清掉（2026-10-21 出过一次）。清自己的测试数据用表级 `DELETE`（连带子表，如 `flow_agent_calls` → `flow_executions` → `flow_runs`）。
- 怀疑「现象是旧数据造成的」：把同一条请求打到**隔离实例的一次成型新库**上对照（起法见 `scripts/acceptance/README.md`）。新库没有历史迁移与残留，一次对照排除「库脏了」这一整类。
- 确认实例连的是 fake model（`TAKO_MODEL=flowfake/fake-model`）还是真租户密钥。「以为在打 fake、实际在打真模型」既烧额度又污染对照。

### 第 4 步：改最小、复现一次、再定位

- 静态排查到「同码异果」（代码相同、两个环境一绿一红）时，别再猜数据——给可疑路径的裸错误加包装（`fmt.Errorf("accept: recovery root %w", err)`），或起一次性实例开 gorm debug 重放。下次失败，错误信息直接点名是哪张表哪一读。
- 每次只改一个变量（二进制版本／库／模型路由），否则复现了也不知道是哪个变量起作用。

## 现在能做什么

| 领域 | 已落地的能力 | 边界与验证口径 |
|---|---|---|
| 对话与工具 | bash、文件、搜索与抓取、历史查询、MCP；工具定义按需检索；每次工具调用上屏 | macOS seatbelt 与 Linux bwrap 代码均已落地；Linux 活体脚本已入库，但当前开发机未实跑 |
| 长命令 | bash 前台等待超时后保留进程并返回 `bj_…`；读取输出、有限等待、停止进程组、持久通知与失联处理 | 默认前台等待窗口为 30 秒，可配置；引擎重启不自动重放命令，`interrupted` 不表示仍在运行 |
| 多 Agent 编排 | 持久 Task、初始依赖图、有界计划修订、Task 内提问、依赖推进、失败阻断、整组交付与执行历程 | 不是 Agent 自由群聊；shared 当前同组串行，isolated 当前同组最多两件并行 |
| 工作区与发布 | Git worktree 或普通目录副本、不可变结果、结果验证、项目级发布协调与受阻重试 | 中间结果不直接写 `content/`；不承诺外部副作用 exactly-once |
| 重规划 | 最终节点未开始时同组修订；原组已交付后判断继任组；复用旧结果并记录 handoff | 只有 `goalAssessment.outcome == feasible` 才能创建继任组；不可行或不确定不会自动新建 |
| Flow 工作流 | `/flow` 提交目标，模型写 Starlark 脚本，Driver 起独立子代理进程确定性执行；PG 面板与数据黑板、失败先收尾再进 `waiting_user`、人回父会话由主 Agent 用 Task 或 `recoveryOf` 接手、通知中心、联网三档 HITL、结果发布成 `content/` 可读 md | macOS 全量契约与活体通过；Linux 只完成交叉编译，真机 cgroup 未跑；不做自动重试、同脚本回放与引擎内恢复 |
| 同步子代理 | 独立上下文、委派折叠、coder/researcher 权限边界、完整 wire 档案与 resume | 父 Agent 等待结果；它不是另一种后台 Task |
| 项目与文件 | 项目目录树、文件预览与下载、Markdown 预览、改动文件回执、删除与过期清理 | `content/` 是用户内容，`runtime/` 是工作现场、结果、输出、媒体与项目记忆 |
| 上下文 | compact、mid-run fold、溢出处理、图片落盘与按需重读、分页读取、长输出留尾和全文落盘 | 页面历史与模型输入分开；压缩不会把用户历史替换成摘要 |
| 记忆 | active 结论双模式（`pipeline` / `markdown`）；常驻与按需召回；`search_memory` 时点与历史链；对话原文 ES + Milvus + RRF 混合检索（横切两种模式，默认 PG 词法） | 旧 `notes` 路径已迁移退役；`markdown` 不启动 MQ 与 BM25；对话索引是派生数据，可版本化重建 |
| 人工参与 | `ask_user` 追问、Plan 审核、技能安装确认；问答现场落库，崩溃后可接回 | 越界命令由沙箱拒绝，不另做框架替模型拦截的审批回路 |
| 多租户与团队 | 注册登录、租户、成员邀请、模型配置、日 token 与并发容量、存储额度 | 一个员工一个项目；不做团队共享文件、计费、SSO 与 API Key 自服务 |
| 前端 | 多会话并行、项目会话树、任务处理提醒、右侧工作区、后台命令视图、账号事件同步 | 事件只通知失效，页面仍须重拉权威状态 |
| 可靠性 | run 租约与执行代次、journal、显式 resume、Task 通知恢复、后台命令失联对账 | 普通 run 由客户端显式续跑，不做服务端自动巡检接管 |
| 可观测 | OTel GenAI span → Langfuse | 观测出口不是恢复或业务历史的权威来源，导出失败不影响 run |
| 技能与扩展 | 技能安装、更新、禁用、依赖检查、对话内确认；租户上传可执行文件 | 工具根进入子进程 PATH，不等于自动新增模型工具 schema；不做技能市场 |
| 质量 | 单元契约检查、机器可重跑活体验收、公开基准双臂对照 | 场景化 Eval 仍待点头；公开基准不替代确定性回归 |

## 先分清这些对象

| 对象 | 调用方是否等待 | 身份与记录在哪里 | 主要用途 |
|---|---|---|---|
| `session` | 不是执行单元 | PostgreSQL `sessions`；另有会话目录 | 一串对话或一件 Task 的执行归属 |
| `run` | HTTP 创建后立即返回，页面随后观察 | `runs`、runlog、journal、Redis 临时帧 | 一条用户消息或一次 Task/交付处理触发的一场执行 |
| 直接工具 | 等本次工具结果 | 调用与结果进入 run 帧和历史 | 当前上下文能完成的动作 |
| 同步子代理 | 父 Agent 等独立上下文的结果 | 独立模型上下文；会话 `.tako/subagents/` wire | 隔离中间过程，并立即拿结果继续 |
| run 内 Todo | 不是独立执行单元 | PostgreSQL `run_tasks` | 展示当前 run 的步骤与结果，不参与 DAG 调度 |
| 持久 Task | 可离开，也可 `wait_task` | PG Task/依赖/通知 + 独立 session/run | 后台推进、依赖、独立恢复与整组交付 |
| Flow | 提交后离开，面板与通知中心看进展 | PG `flow_*` 表；Driver 与每个子代理是独立 OS 进程 | 一段 Starlark 程序确定性地编排多个子代理 |
| 后台 bash | 等待窗口后可离开，也可 `bash_output` | PG `background_jobs` + runtime 输出 + owner 进程 | 长构建、长测试与持续输出 |

## 系统结构

```mermaid
flowchart LR
    U[用户] --> WEB[Vue 工作台]
    WEB --> API[Gin 接入与身份]
    API --> WORKER[run worker]
    WORKER --> LOOP[Eino 模型—工具循环]
    LOOP --> MODEL[模型厂商]
    LOOP --> TOOLS[工具与同步子代理]
    LOOP -->|创建持久工作| SCHED[Task 调度与通知]
    SCHED --> TRUN[独立 Task session/run]
    TRUN --> LOOP
    SCHED --> PROVIDER[工作现场与结果发布]
    PROVIDER --> FS[(共享持久卷<br/>content / runtime / sessions / users)]
    LOOP -->|/flow 提交脚本| FLOWENG[Flow 引擎<br/>调度 Claim 与 supervisor]
    FLOWENG --> DRV[Driver 进程<br/>脚本宿主 + 子代理进程]
    DRV --> PG
    DRV --> FS
    FLOWENG --> PG
    WORKER --> PG[(PostgreSQL<br/>权威业务记录)]
    WORKER --> REDIS[(Redis<br/>过程帧 / epoch / Streams)]
    SCHED --> PG
    SCHED --> FS
    LOOP --> MEMORY[记忆双模式]
    MEMORY --> PG
    MEMORY --> RP[Redpanda<br/>仅 pipeline 派送]
    MEMORY --> FS
    WORKER --> OTEL[OTel<br/>Langfuse]
    REDIS -->|过程帧与变更通知| WEB
    PG -->|重拉权威状态| WEB
    FS -->|最终文件与输出| WEB
```

进程内不保存权威运行状态。PostgreSQL 负责业务事实与事务协调，Redis 负责临时过程帧、执行代次和变更通知，共享持久卷负责真实文件，Redpanda 只负责 `pipeline` 记忆派送与对话索引投递。普通 run 崩溃后由用户显式 resume；Task、Flow、后台命令和记忆作业各有自己的恢复规则，不能统称“另一副本自动重放”。

## 四个关键工程取舍

1. **执行权与容量由数据库裁决，而不是先数后放。** 同一会话的唯一运行由 `runs` 部分唯一索引保证；租户容量在同一笔 PG 事务里计数与放行，并使用 advisory lock 串起竞争请求。代价是放行时可能多一次锁等待，但不会出现两个副本同时看到“尚未满员”而一起超发。详见 [doc/43](doc/43-租户并发闸入DB.md) 与 [doc/61](doc/61-并发控制设计.md)。

2. **页面历史、模型输入和恢复记录分开。** `runlog_entries` 保存实际产出，`run_model_messages` 保存下一枪模型该看到什么，`run_journal` 保存每一步意图与结果。compact 只改第二份，resume 使用第三份。代价是多份数据与明确写入纪律，换来的是用户历史不被摘要覆盖、恢复不依赖被压缩的聊天记录。

3. **等人与恢复都落库，外部副作用不盲目重做。** 追问、方案和安装确认写 `run_questions`；续跑时 `lease_epoch+1`，旧执行者无法继续写。已经取得结果的工具可以回放，只有 intent 没有结果的调用标记中断，由模型结合现状决定下一步。代价是那次调用的副作用可能需要人工判断，但避免了自动重复写文件或调用外部服务。

4. **中间结果与最终内容分开。** 项目 `content/` 只放用户内容与最终发布结果，`runtime/` 放工作现场、不可变结果、输出、媒体与项目记忆。短写入使用锁内版本校验、同目录临时文件和原子替换；Task 最终结果还要验证与发布。代价是多一次结果固化与发布，但用户不会把并行任务的半成品当成最终交付。详见 [doc/71](doc/71-文件写入竞争.md)、[doc/74](doc/74-并行任务工作区隔离.md) 与 [doc/76](doc/76-项目内容目录与运行资源容器.md)。

## 记忆：结论与原文分开记

tako 的记忆不是「有没有」一个开关，而是两层职责，各管一件事：

1. **active 记忆——记住结论与偏好**（「用户喝茶不喝咖啡」「这个项目用 pnpm」）。由 `TAKO_MEMORY_MODE` 在启动时二选一，两种模式整实例互斥：

| 维度 | `pipeline` | `markdown` |
|---|---|---|
| 长期记忆位置 | PG `memory_items` 的 resident / recall 两层 | 用户 `USER.md` + 项目 `runtime/memory/MEMORY.md` |
| 写入 | inrun / postrun 作业，统一抽取代理处理（`TAKO_MEMORY_POSTRUN` 默认 on，可 `off` 关掉定稿兜底；同 run inrun 已写过的事实 postrun 不再近义双写） | 主 Agent 调 memory 工具，同步 add / replace / remove / batch |
| 派送与故障 | Redpanda 正常派送，PG jobs、前置条件与对账器处理补投和崩溃 | 无 MQ；锁内重读、跨副本 advisory lock 与原子替换 |
| 读取 | 常驻读取、BM25 召回、`search_memory` 时点与历史链 | 后续回合直接读取文件，不启动 BM25 |
| 项目删除 | 清当前项目 workspace 范围记忆与相关 jobs，保留 user 行 | 项目 MEMORY.md 随容器清理，用户 USER.md 保留 |

2. **对话原文检索——找回「当时具体怎么说的」**。两种 active 模式共用、横切：每轮对话落成 `dialogue_chunks`，hybrid 模式下同时建 ES 词法索引与 Milvus 向量索引，RRF 合并后按租户/用户/项目过滤，命中必须带来源与「仅供参考」说明；向量臂零命中就不注入，不硬凑。索引是派生数据，可版本化重建；默认 `pg_search` 模式不依赖 ES/Milvus。

完整设计见 [doc/65](doc/65-记忆两层方案.md)（active 双模式）与 [doc/84](doc/84-历史对话混合检索方案.md)（对话原文混合检索），时点查询的故事版说明见 [doc/68](doc/68-记忆检索的故事演示.md)。下一代记忆体系（多载体 Memory Kernel、能力驱动验收）见 [doc/96](doc/96-理想记忆体系.md) 与 [doc/97](doc/97-记忆能力Eval.md)——仍是待点头方案，不是现状。

## 基准与验证边界

在 GAIA L1 的 25 道纯文本题上，使用同一模型 deepseek-flash、每题跑 5 次，比较 tako 与参照 harness 的天花板（Pass@5）和重复可靠性（pass^5）：

| 指标 | tako | 参照 harness |
|---|---:|---:|
| Pass@5 | 24 / 25 | 23 / 25 |
| pass^5 | 20 / 25 | 14 / 25 |
| 平均模型轮次 / 题 | 4.8 | 11.8 |
| token 总量 | 10.8M | 34.5M |

这是**特定模型、题目切片、harness 与时间点的对照**，不是通用产品排名，也不替代确定性回归。完整口径、同臂重跑分歧与归因方法见 [doc/56](doc/56-Agent测试与基准选型.md)。

当前验证分三层：单元契约检查、真实引擎活体验收、公开基准对照。场景化 Eval 用来进一步回答“活有没有真正干完”，目前仍是待点头方案。Linux 沙箱实现与活体脚本虽已入库，但尚未在本开发机外的 Linux 环境实跑，不能用 macOS 结果代替。

## 下一步

**已立项或已有方案的待做**：

- **IM / cron 入口**：成为 Web 之外的第二个产品入口。
- **场景化 Eval**：把“接口按约返回”推进到“任务结果真正完成”；方案见 [doc/83-场景化Eval方案](doc/83-场景化Eval方案/README.md)（原 doc/45 迁入并重写，第一版 = 阶段一·最小骨架，待点头、未施工），思路参照见 [Anthropic 思路稿](doc/83-场景化Eval方案/Anthropic思路稿.md)。
- **下一代记忆体系**：多载体 Memory Kernel + 能力驱动验收，方案见 [doc/96](doc/96-理想记忆体系.md) 与 [doc/97](doc/97-记忆能力Eval.md)（待点头、未施工）。

**持续强化（长期方向，不随单个版本收口）**：

- **Agent 安全**：沙箱（seatbelt / bwrap）、子代理权限边界、联网 HITL、密钥不出引擎——能力每长一寸，这块就跟着收紧一寸。
- **可观测性**：OTel GenAI span（Langfuse）已落地，继续往覆盖更全、排障更快演进。

**可能做（候选方向，均未拍板、不代表承诺，排序不分先后）**：

质量与评测：

- **记忆与 Flow 的场景化 Eval**：记忆双模式与 Flow 目前只过了机制级验收——回答的是「行有没有写进去、崩了能不能补」，还没回答「记的对不对、编排的结果好不好」。方向是把 [doc/97](doc/97-记忆能力Eval.md) 的能力 ID 挂进 [doc/83](doc/83-场景化Eval方案/README.md) 的场景框架，让这两块也有能力级金样。

新方向探索（都只有问题，没有方案）：

- **外部探索资料**：[Google Docs](https://docs.google.com/document/d/e/2PACX-1vR8QuUn3MV149qu0UMUOH_7TYacQGlLTy1ChpNmKZlnmGP-oAPvBC_TOXbpDNGx0BBYe0gMYpIH2Nat/pub)（待读取与评估）。
- **3D 与机器人**：tako 的编排、工具与沙箱面能不能接 3D 场景或机器人本体，完全没论证过，先当问题放着。
- **社科 Agent**：参照清华 [AgentSociety](https://github.com/tsinghua-fib-lab/AgentSociety/blob/main/README_zh.md) 一类社会模拟框架，评估大规模多 Agent 仿真是不是 tako 值得支持的场景。
- **类 Cursor Cloud Agent**：把 Agent 执行搬进云端沙箱、异步交付结果。动工前有个硬前置：先把现有自定义 Agent 流程（`agents/` 出厂规格、装配、权限边界）重新梳理成文档——自己的流程还没讲清，谈不上借鉴谁。
- **云环境运行 Agent**：探索在 Kubernetes 这类编排平台上跑 tako，以及参照 Google 的 [google/ax](https://github.com/google/ax) 这类 Agent 执行运行时。多副本设计（状态全在 PG / Redis / 共享卷，进程内不留权威状态）是现成底子，缺的是容器化交付与平台适配这一层。

学习与修炼：

- **记忆方向研学**：以 [Anthropic《Components of Agent Memory》](https://www.anthropic.com/research/components-of-agent-memory) 等资料为输入，反哺 [doc/96](doc/96-理想记忆体系.md) 的演进，先读后评。
- **开发流程成文化**：分支、评审、发布目前全靠默契，没有任何成文流程，需要补一份。
- **早前登记的候选**：浏览器操作、跨子代理结构化产物黑板、run 级预算中断、Prompt 缓存边界优化、受限自修改实验。

多 Agent 编排、持久 Task、并行工作区、后台命令、Flow 与对话混合检索已经落地，不再列为未做。完整能力状态与排序以 [doc/16](doc/16-能力复刻总规划.md) 为准。

## 项目结构

```text
yk-tako-eino/                  Go 引擎 + Vue 前端
  cmd/yktako/                  唯一服务入口与工程参数
  internal/runengine/          API、worker、存储与工具
    agent_task_*.go            持久 Task、DAG、修订、通知、恢复与执行历程
    flow_*.go                  Flow v2：API、调度 Claim、store、工具与联网 HITL
    dialogue_*.go              对话原文块、ES/Milvus 索引、RRF 召回与重建
    workspace_*.go             Git/Directory Provider、结果验证与发布
    bash_job*.go               后台命令、owner 租约与失联对账
    project_*.go               content/runtime 布局、迁移与删除补偿
    memory_*.go                pipeline / markdown、召回与抽取
    ...                        run、compact、技能、MCP、媒体、问答等
  internal/flowhost/           Flow Driver 进程：脚本宿主、子代理进程与进程组
  internal/config/             模型厂商目录、模型客户端与系统提示词
  internal/observability/      OTel 装配与内容序列化
  agents/                      coder / researcher 出厂规格
  web/src/                     Vue 工作台、任务页与右侧工作区
doc/
  19-v6/                       第六代运行引擎文档集
  70-多Agent编排与Task/        持久 Task 与编排方案集
  assets/                      五张系统说明页与总览海报
  html/                        文档网页版（由 build-doc-html.py 从 md 生成）
  robots.txt                   爬虫规则（sitemap 指向构建时生成的 sitemap.xml）
  problems/                    设计决策档案
  log/                         交接、施工记录与文章，不作施工真源
  archive/                     被整代取代的旧线与旧引擎
scripts/
  dev.sh                       一键开发环境
  acceptance/                  可机器重跑的契约与活体验收
  bench/                       公开基准对照
  build-doc-html.py            doc/ 树转网页站（pandoc + 链接改道 + 每页 SEO meta）
  build-sitemap.py             生成站点地图（构建时产出，不入库）
  notify-indexnow.py           发布后通知 Bing 等索引器（IndexNow）
  export-architecture-poster.sh 从总览 HTML 导出 PNG
  check-architecture-pages.mjs  检查页面数据、导航与本地链接
.github/workflows/pages.yml    把 doc/ 发布成 GitHub Pages
```

## 文档与协作

- [doc/README.md](doc/README.md)：文档索引，区分现行真源、历史记录与归档。
- [在线文档站](https://tako.docs.yktea.fun/)：五张系统说明页 + 全部文档的网页版。本地入口：`doc/index.html`（站点首页，可离线打开）、`doc/html/index.html`（全部文档索引）。
- [doc/16-能力复刻总规划.md](doc/16-能力复刻总规划.md)：产品能力、当前状态与下一步。
- [doc/19-v6/19-运行引擎架构-v6.md](doc/19-v6/19-运行引擎架构-v6.md)：第六代运行引擎架构入口；v6 是代际编号，不是服务版本。
- [doc/53-模块地图.md](doc/53-模块地图.md)：模块职责与真实代码落点。
- [doc/problems/README.md](doc/problems/README.md)：设计问题、候选与取舍档案。
- [doc/63-参照实现对照-子代理与折叠回查.md](doc/63-参照实现对照-子代理与折叠回查.md)：与 kimi / DSH 的专项对照，不再占用首页篇幅。
- [AGENTS.md](AGENTS.md)：施工、验收与文档协作规范。
- [LICENSE](LICENSE)：MIT 协议。
