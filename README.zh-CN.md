# tako

> English version: [README.md](README.md)

tako 是一个 **AI Agent 特性探索项目**。它研究的是一个 Agent 从「能对话」走到「能独立把一件长活干完」，中间每一类问题该怎么解：工具怎么安全地用、上下文不够怎么压、一件活太长怎么拆给多个 Agent、进程崩了怎么接着跑、说过的话怎么记住。

每一类问题都做成能真跑的实现，不停在方案上：特性有落地的代码和写清取舍的方案文档（`doc/`），关键链路另有对着真实引擎可重跑的验收脚本（`scripts/acceptance/`）。本文先讲探索了哪些特性，再讲背后定了哪些技术决策。

例如你说：「调研两个方案，修改这个项目，跑完构建，最后给我一份报告；构建期间我还要问别的问题。」主 Agent 可以直接修改文件，让两件调研 Task 按依赖推进，把长构建留在后台；需要结果时主动等待，完成后验证并发布报告。页面上能看到工具调用、任务进展和改动文件，而不是只看到一句「正在处理」。

如果目标本身是一套确定的编排——「A、B 并行调研，都完成后交给 C 汇总」——可以用 `/flow`：模型把编排写成一段 Starlark 程序，引擎起独立子代理进程按程序执行，面板实时可见；某个环节失败后先收尾、再等人回会话，由主 Agent 决定修完还是重开，不会悄悄自动重试。

技术栈：**Go 1.27 + [Eino](https://github.com/cloudwego/eino) + Gin + PostgreSQL/pgvector + Redis**，前端 **Vue 3 + Vite**；LLM 网关是 Bifrost，`pipeline` 记忆模式另用 Redpanda 派送作业。唯一服务入口是 `yk-tako-eino/cmd/yktako`。

## 项目特性

### 先分清这些对象

下文反复出现这几个词。注意「任务」有两个意思，不要混：**看板任务**是一场 run 内部的步骤清单，**Task**（大写）是能独立在后台跑的长活。

| 对象 | 调用方是否等待 | 身份与记录在哪里 | 主要用途 |
|---|---|---|---|
| `session`（会话） | 不是执行单元 | PostgreSQL `sessions`；另有会话目录 | 一串对话或一件 Task 的执行归属 |
| `run` | HTTP 创建后立即返回，页面随后观察 | `runs`、runlog、journal、Redis 临时帧 | 一条用户消息触发的一场执行：模型循环「调工具 → 看结果 → 再决定」，直到给出回答 |
| 直接工具 | 等本次工具结果 | 调用与结果进入 run 帧和历史 | 当前上下文能完成的动作 |
| 同步子代理 | 父 Agent 等独立上下文的结果 | 独立模型上下文；会话 `.tako/subagents/` wire | 隔离中间过程，并立即拿结果继续 |
| 看板任务 | 不是独立执行单元 | PostgreSQL `run_tasks` | 展示当前 run 的步骤与结果，不参与 DAG 调度 |
| 持久 Task | 可离开，也可 `wait_task` | PG Task/依赖/通知 + 独立 session/run | 后台推进、依赖、独立恢复与整组交付 |
| Flow | 提交后离开，面板与通知中心看进展 | PG `flow_*` 表；Driver 与每个子代理是独立 OS 进程 | 一段 Starlark 程序确定性地编排多个子代理 |
| 后台 bash | 等待窗口后可离开，也可 `bash_output` | PG `background_jobs` + runtime 输出 + owner 进程 | 长构建、长测试与持续输出 |

### 模型—工具循环与沙箱

主 Agent 在一场 run 里可以跑 bash、读写项目文件、搜网络、抓网页、翻同会话历史、调用 MCP 工具（stdio 本地 server）。产出以帧流式回给页面。

- **沙箱**：模型能跑命令、能改文件，越界动作由操作系统级沙箱直接拒绝——macOS 用 seatbelt，Linux 用 bwrap；MCP 进程套同一款围栏。读项目外的文件、写别人的目录，在系统调用那一层就失败，不靠模型自觉，也不靠事后审计。Linux 实现已落地，活体脚本待在 Linux 机器上实跑。
- **PII 脱敏**：工具返回值、模型输入、记忆入库前三处统一过一遍——密钥类整条拒收，证件类打码。
- **同文件并发写**：写之前在锁内比对文件指纹；文件没读过、或读过之后被别人改过，就拒绝写入让模型重读。真正落盘走「同目录临时文件 + rename」的原子替换。两个并行任务改同一个文件，后写的不会拿旧版整份盖掉先写的。
- **可见性**：页面上每次工具调用都画成一张卡——一行摘要，展开看参数与回执；模型的思考过程单独成块、可折叠。

### 长命令：前台等不到就转后台

构建、测试动辄几分钟。bash 的前台等待窗口（默认 30 秒，可配置）超时后，进程不被杀，转成后台任务；模型拿到一个 `bj_…` 句柄，之后可以读输出、有限等待、停止整个进程组。后台任务有 owner 租约与失联对账：引擎重启后不重放命令，状态是 `interrupted` 只表示「断了」，不表示「还在跑」。

### 上下文管理：长对话跑得下去

- **压缩**：一场 run 结束后把历史折叠成摘要，下一枪从摘要开始（compact）；一场 run 内太久也会就地折叠（mid-run fold）；折叠完仍超长，还有一层溢出救援继续收。压缩只改「模型看到什么」，页面上的历史一字不动。
- **大东西不进上下文**：图片落盘、对话里只存路径，模型需要看时才还原成图片；`read_file` 分页读，长文件读得到中间；bash 长输出只留尾部，全文落盘并回路径。
- **技能正文用完让位**：见下面「技能」一节。

### 子代理：把会撑爆上下文的活派出去

读大文档、翻一堆文件，这类活在主 Agent 的上下文里做会把它撑爆。主 Agent 可以把活委派给**子代理**：子代理有自己独立的模型上下文，跑完后只把最终答复回给父 Agent，中间的工具调用不回传，折叠成一条记录。父 Agent 在原地等结果——这是上下文隔离，不是后台任务。

出厂两个规格，权限边界不同：`coder` 能改代码，但工具白名单挡掉搜历史与搜网；`researcher` 能搜，但不能跑 bash。每个子代理实例有一份追加式的完整记录，跑完后还能接着问。

### 持久 Task 与多 Agent 编排：长活拆成有依赖的几件

「调研 A、调研 B，都完成后写报告」这种活，靠一场 run 从头跑到尾，会在中途撞上上下文上限和页面关闭。主 Agent 用 `delegate_task` 派发一件，或用 `create_orchestration` 整组建一个带依赖关系的 Task 组：

- **依赖推进**：每个 Task 有自己独立的会话与 run；上游全部完成才启动下游，一个失败就阻断下游，整组只向来源会话交付一次。执行历程可以从持久记录里回看。
- **人在环里**：Task 执行中可以向人提问，问答落库。
- **有界修订**：计划可以在限定范围内修订，不是一次写死。
- **工作区隔离**：并行的 Task 各有一份工作现场（Git worktree 或目录副本），结果先固化成不可变版本，验证后才发布回项目 `content/`。当前同组内 shared 串行、isolated 最多两件并行。
- **重规划**：目标做不下去时——最终节点还没开始，就在同组内修订；原组已交付、且判定目标仍可行，才建继任组，复用上一组的结果并留一份交接说明给它。

不承诺外部副作用只发生一次。

### Flow 工作流：把编排写成一段程序

编排本身是确定的——「A、B 并行调研，都完成后交给 C 汇总」——用 `/flow`：模型把编排写成一段 Starlark 程序，引擎起一个独立的 Driver 进程按程序执行，每个子代理是一个独立操作系统进程；子代理与 Driver 之间通过 PostgreSQL 里的一块共享数据区（项目文档里叫「黑板」）传结果与进度。面板实时可见，等待与终态进通知中心。

- **联网策略三档**：联网前确认 / 自主模式 / 完全访问，由用户在发起时选；需要审批的出网调用挂起等人点。
- **输出约束**：脚本可以给调用声明 JSON 输出结构，请求带上 `response_format`，模型用 Markdown 围栏包 JSON 时先剥围栏再校验。
- **失败处理**：任一环节失败后，先等在途的兄弟环节结束、清掉进程组，再进入 `waiting_user` 等人；之后由主 Agent 决定怎么接手（见技术决策 10）。
- **结果**：发布成项目 `content/` 里可读的 Markdown。

macOS 上契约与活体验收全部通过；Linux 只完成交叉编译，真机上的资源限制（cgroup）未实跑。不做同脚本回放，也不在引擎内恢复。

### 记忆：记住结论，也找得回原话

两份分开管：

- **长期记忆**（结论与偏好，例如「这个项目用 pnpm」）：模型把对话里值得记的抽成条目落库，分两层——**常驻层**每场全量进系统提示，**召回层**用到才检索。检索候选取词面与向量两路的并集，按名次合并。两种运行模式启动时二选一：`pipeline`（PG 两层 + 异步抽取作业 + BM25 召回，可用 `search_memory` 查时点与历史链）与 `markdown`（同步直写用户 `USER.md` 与项目 `MEMORY.md`，不依赖消息队列）。
- **对话原文检索**（「当时具体怎么说的」）：每轮对话落成检索块，词法 + 向量混合检索——默认 PG 词法，可切 ES 词法 + Milvus 向量，RRF 合并。它不是每轮自动塞给模型，而是模型判断需要时调 `search_dialogue`；命中必须带来源与「仅供参考」说明，向量一路零命中就不注入。

记忆内核、模型配置与调用日志在 git 子仓库 `third_party/yk-tako-mem`。

### 人工参与：模型主动问人

三个入口：`ask_user` 追问（可带快捷选项）；Plan 审核（模型进入计划模式后，写文件与执行被硬挡，方案交人审批，通过才放行）；技能安装确认。问答现场落库，进程被 `kill -9` 后重启也能接回继续等。

### 技能（Agent Skills）：Markdown 写的说明书

技能是一个带 frontmatter 的 `SKILL.md` 包，可以上传本地包、给 GitHub 来源串，或贴一条 `npx skills add …` 命令（只解析、不执行）。run 装配时，可用技能的名字与描述拼成一份目录给主 Agent；主 Agent 用 `use_skill` 读正文、自己执行，并把正文里的步骤拆成看板任务。任务一建好，正文整块换成一行占位——压缩时正文可折、任务不折。普通子代理看不到技能；技能可声明依赖（如 ffmpeg），缺了在回执里提示上传。

### 任务看板与崩溃续跑

- **任务看板**：模型用建、改、列、查四把工具，把一件活的步骤记进数据库表 `run_tasks`，页面显示看板。进程被 `kill -9` 再续跑，崩前建的行一条不丢。
- **崩溃续跑**：每场 run 持有租约与执行代次，每一步的意图与结果写 journal。进程崩了，页面提示「继续这一轮」；续跑时旧执行者写不进来，已拿到结果的工具调用直接回放，只有意图、没有结果的标成中断交给模型判断。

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
    MEMORY --> RP[Redpanda<br/>记忆 pipeline 派送 / 对话索引投递]
    MEMORY --> FS
    WORKER --> OTEL[OTel<br/>APMPlus]
    REDIS -->|过程帧与变更通知| WEB
    PG -->|重拉权威状态| WEB
    FS -->|最终文件与输出| WEB
```

进程内不保存权威运行状态。PostgreSQL 负责业务事实与事务协调，Redis 负责临时过程帧、执行代次和变更通知，共享持久卷负责真实文件，Redpanda 只负责 `pipeline` 记忆派送与对话索引投递。普通 run 崩溃后由用户显式 resume；Task、Flow、后台命令和记忆作业各有自己的恢复规则，不能统称「另一副本自动重放」。

## 技术决策

下面这些不是「某个功能怎么做」，而是做每个功能时都得守的规矩。每条写了三样：定了什么、不这样会出什么事、代价是什么。

### 状态与恢复：换成两个副本还成立吗

**1. 权威状态不留在进程里。** 哪场 run 在跑、哪件 Task 依赖谁、人答了什么，这些事实都在 PostgreSQL；真实文件在共享持久卷；Redis 里只有丢了能追回的临时态——进行中的帧、执行代次、变更通知。不这样做：进程内加的互斥锁、用 `chan` 挂着的等待者、内存里的事件缓存，部署第二个副本就全部失效，A 副本加的锁拦不住 B 副本。代价是每次状态变化都要落库。

**2. 「能不能跑」由数据库裁决，不由应用层先数后放。** 同一会话同时只跑一场 run，靠 `runs` 表上的部分唯一索引保证：两个副本同时想给同一会话起 run，第二个插入直接失败。并发上限同理——计数与放行收在同一笔事务里，期间持一把所有副本共享的 advisory lock。不这样做：两个请求都读到「还没满」就都放行，实测上限 2 能进来 4 场。代价是放行时可能多一次锁等待。见 [doc/43](doc/43-租户并发闸入DB.md)、[doc/61](doc/61-并发控制设计.md)。

**3. 页面历史、模型输入、恢复记录是三份数据，各管各的。** `runlog_entries` 存实际产出（页面显示的就是它），`run_model_messages` 存下一枪模型该看到什么，`run_journal` 存每一步的意图与结果。压缩只改第二份，续跑只用第三份。不这样做：要么用户刷新后发现自己说过的话被摘要替换了，要么恢复只能依赖一份已经被压缩过的聊天记录。代价是三份数据和一条写入纪律。见 [19v6-03](doc/19-v6/19v6-03-存储形态与生命周期.md)。

**4. 等人现场落库，不用进程内阻塞等。** 模型要问人（`ask_user`）或等人批准方案（`submit_plan`）时，先往 `run_questions` 写一行，再发一帧通知页面，worker 轮询这张表。不这样做：进程一崩，悬着的提问就没了，用户答了也没人接；两个副本下谁在等、人在哪个入口答，也对不上。代价是问答多一次落库与轮询。见 [doc/47](doc/47-Plan审核与追问澄清.md)。

**5. 崩溃后不盲目重做外部副作用；续跑由人显式触发。** 续跑时执行代次加一，旧执行者从此写不进来；已经拿到结果的工具调用直接回放，只有意图、没有结果的调用标成中断，由模型结合文件现状决定要不要重做。普通 run 崩了由页面提示、人点「继续这一轮」，服务端不做自动巡检接管。不这样做：自动重放一次「写文件」或「调外部接口」就是重复落盘或重复调用；自动接管则会在人不知情时继续烧额度。代价是那一次调用的副作用要人或模型判断。见 [doc/30](doc/30-崩溃续跑.md)。

**6. 中间结果与最终内容分开。** 项目目录拆成 `content/`（用户内容与最终发布结果）和 `runtime/`（工作现场、不可变结果、输出、媒体、项目记忆）。异步任务的中间产物只进 `runtime/`，最终结果经验证、在项目级事务锁内才发布进 `content/`。不这样做：用户打开文件，看到两个并行任务各写了一半的半成品，还以为是交付物。代价是每次交付多一步固化与发布。见 [doc/74](doc/74-并行任务工作区隔离.md)、[doc/76](doc/76-项目内容目录与运行资源容器.md)。

### Agent 怎么用它的能力

**7. 越界由沙箱在系统调用层硬挡，不做「框架替模型拦、弹窗给人批」的审批回路。** bash、文件、MCP 进程的越界动作直接失败，所以没有需要挂起问人的场景。人在环里走另一条线：模型自己判断该问时调 `ask_user`，或进计划模式把方案交人审批。不这样做（越界靠弹窗问人，而不是沙箱拒绝）：审批弹窗变成噪音，而且拦不拦要靠命令规则去猜，漏一条就是越权读写。见 [doc/41](doc/41-任务看板与人工审批.md)。

**8. 工具定义按需装载。** 模型只能调用当前请求里声明了的工具，而每个声明都要占上下文、还会稀释注意力。所以工具分两档：常用工具每次模型调用都声明；MCP 工具默认不声明，模型用 `tool_search`（BM25 检索）搜到并激活后，才在本次 run 里进入声明——激活只活一场 run，新 run 或崩溃续跑都从零开始。不这样做：工具一多，光定义就吃掉一大块窗口。代价是可能多一次检索调用。见 [19v6-05](doc/19-v6/19v6-05-tool-loop.md)、[19v6-06](doc/19-v6/19v6-06-deferred-tools与缓存机制.md)。

**9. 技能不设专门的「技能代理」，主 Agent 自己读正文、自己执行。** 技能是一份说明书，不是一类特殊任务；知识该留在能用它的上下文里。正文里的步骤由主 Agent 拆成看板任务，任务建好后正文整块换成一行占位。不这样做：读和用被一次委派切开，中间多一道委派、一份大回传，还会带上「不能问人、不能再委派」两条限制。见 [doc/52](doc/52-技能.md)。

**10. Flow 失败先收尾再等人，不自动重试。** 任一环节失败后，先等在途的兄弟环节结束、清掉进程组，Flow 进入 `waiting_user`；之后不在引擎里重试、不再规划，等人回到父会话，由主 Agent 决定：用一件持久 Task 在会话里把剩余工作做完，还是开新 Flow 接手。不这样做：Flow 一进 `waiting_user` 就自动起一轮轮协调，用户不在场也在烧模型额度。见 [doc/92](doc/92-动态工作流Flow-项目进程与用户触发恢复.md)。

### 记忆与验证

**11. 记忆的结论与对话原话分开记；召回入口是工具，不是每轮自动注入。** 结论抽成条目，原话只做检索索引——索引是派生数据，坏了能从 `runlog_entries` 重建。找原话由模型调 `search_dialogue`：此前每轮自动注入，实测会把不相关的对话塞进上下文（问一位演员，混进另一场「Gin vs go-zero」的讨论）。见 [doc/65](doc/65-记忆两层方案.md)、[doc/84](doc/84-历史对话混合检索方案.md)、[doc/108](doc/108-对话召回改工具.md)。

**12. 契约字节的期望有机器真源，验收能一句命令重跑。** 接口的请求、响应、帧格式的期望字节放在 `scripts/acceptance/expected.json`，断言器对着真实引擎逐条比对，红了退出码非零；`go test` 里另有一层不打模型的检查。不这样做：期望只以散文形式存在，改了契约没人发现文档已经不对。公开基准（GAIA L1 切片对照）只作口径参考、不作排名，见 [doc/56](doc/56-Agent测试与基准选型.md)。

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

## 项目结构

```text
yk-tako-eino/                  Go 引擎 + Vue 前端
  cmd/yktako/                  唯一服务入口与工程参数
  internal/app/                组合根：把下面的包装配成一个能跑的引擎
  internal/httpapi/            响应信封 {code, message, data}
  internal/runengine/          运行引擎：run 生命周期、模型—工具循环、压缩与折叠、问答、崩溃续跑、存储
  internal/orchestration/      持久 Task、依赖图、后台命令、修订、交付、工作区隔离与重规划
  internal/agents/             子代理：规格、委派、记录与 resume
  internal/skills/             技能：扫描、读取、安装、作用域
  internal/sandbox/            bash / MCP 沙箱与 PII 脱敏
  internal/filetools/          文件工具：读分页、并发写防护、原子替换
  internal/nettools/           网络搜索、抓取、PDF 文本与 tool_search
  internal/media/              媒体落盘与按需还原
  internal/mcp/                MCP client
  internal/flow/               Flow：API、调度、状态、联网 HITL 与 v2 执行
  internal/flowhost/           Flow Driver：脚本宿主、子代理进程与进程组
  internal/flowdriver/         Driver 侧的平台相关代码（识别本机连接对端的进程）
  internal/dialogue/           对话原文块、ES/Milvus 索引与 RRF 召回
  internal/memoryhost/         记忆宿主端口（内核在子仓库）
  internal/modelhost/          模型配置宿主端口
  internal/tenant/             租户、身份、模型供应商、LLM 网关
  internal/project/            项目容器迁移与清理
  internal/config/             模型厂商目录、模型客户端与系统提示词
  internal/observability/      OTel 装配
  internal/testpg/             测试用的一次性 PostgreSQL 库
  third_party/yk-tako-mem/     记忆内核 / 模型配置 / 调用日志（git 子仓库，独立模块）
  agents/                      coder / researcher 出厂规格
  web/src/                     Vue 工作台
doc/
  19-v6/                       第六代运行引擎文档集
  70-多Agent编排与Task/        持久 Task 与编排方案集
  assets/                      系统说明页与总览海报
  html/                        文档网页版（由 build-doc-html.py 从 md 生成）
  robots.txt                   爬虫规则（sitemap 指向构建时生成的 sitemap.xml）
  problems/                    设计决策档案
  log/                         交接、施工记录与文章，不作施工真源
  archive/                     被整代取代的旧线与旧引擎
scripts/
  dev.sh                       一键开发环境
  sync-remotes.sh              先推 GitHub，成功后再推 AtomGit 镜像
  acceptance/                  可机器重跑的契约与活体验收
  bench/                       公开基准对照
  check-*.sh / *.go / *.mjs    机器检查：包边界、行数、文档布局、总纲一致性、说明页链接
  build-doc-html.py            doc/ 树转网页站（pandoc + 链接改道 + 每页 SEO meta）
  build-sitemap.py             生成站点地图（构建时产出，不入库）
  notify-indexnow.py           发布后通知 Bing 等索引器（IndexNow）
  export-architecture-poster.sh 从总览 HTML 导出 PNG
.github/workflows/pages.yml    把 doc/ 发布成 GitHub Pages
```

## 文档与协作

- **在线文档站**：<https://tako.docs.yktea.fun/>——五张可交互说明页，加上全部文档的网页版（每个 md 一页，由 `scripts/build-doc-html.py` 从 md 生成，内容以 md 为准）。本地入口是 `doc/index.html`（站点首页）与 `doc/html/index.html`（全部文档索引）；克隆后用浏览器打开 `doc/assets/` 下的同名 HTML 可离线看说明页。
  - [系统架构总览](https://tako.docs.yktea.fun/assets/tako-architecture.html)（另有[总览海报](doc/assets/tako-architecture.png)）、[单场 run 生命周期](https://tako.docs.yktea.fun/assets/tako-run-lifecycle.html)、[长任务与多 Agent 编排](https://tako.docs.yktea.fun/assets/tako-orchestration.html)、[数据、状态与存储](https://tako.docs.yktea.fun/assets/tako-data-model.html)：谁把什么交给谁。
  - [Flow 求值 step 驱动](https://tako.docs.yktea.fun/assets/tako-flow-driver.html)：v1 历史页；现行 Flow 的执行与恢复真源是 [doc/92](doc/92-动态工作流Flow-项目进程与用户触发恢复.md)。
  - 这些页面是现行文档的导读，不是另一份施工契约；冲突时以代码和专项文档为准。
- **进度叙事**（面试／对外一页）：[`brief/`](brief/)——已做成／怎么做的／缺口与下一步，本地 `cd brief && python3 -m http.server 8765`。与 `doc/16` 冲突时以 `doc/16` 为准。
- [doc/README.md](doc/README.md)：文档索引，区分现行真源、历史记录与归档。
- [doc/16-能力复刻总规划.md](doc/16-能力复刻总规划.md)：能力总表、现状快照与下一步。
- [doc/19-v6/19-运行引擎架构-v6.md](doc/19-v6/19-运行引擎架构-v6.md)：第六代运行引擎架构入口；v6 是代际编号，不是服务版本。
- [doc/53-模块地图.md](doc/53-模块地图.md)：模块职责与真实代码落点。
- [doc/56-Agent测试与基准选型.md](doc/56-Agent测试与基准选型.md)：公开基准的对照口径。
- [doc/83-场景化Eval方案/README.md](doc/83-场景化Eval方案/README.md)：场景化 Eval（回答「活有没有真正干完」）。
- [doc/problems/README.md](doc/problems/README.md)：设计问题、候选与取舍档案。
- [AGENTS.md](AGENTS.md)：施工、验收与文档协作规范。
- [LICENSE](LICENSE)：MIT 协议。
