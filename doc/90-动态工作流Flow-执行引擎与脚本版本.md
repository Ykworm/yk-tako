# 90 · Dynamic Workflow（Flow）：Starlark、Redpanda 调度、脚本多版本与 Flow 会话

> 性质：**方案（待点头）**。在 doc/85 第一版（下称 v1，代码已施工）之上改四件事：① 脚本的执行引擎由「Node + QuickJS-WASM」换成 Starlark，由引擎自己的二进制起子进程执行；② Flow 的领取、子 run 结算、结果与控制唤醒改用 Redpanda MQ，不用 Redis 承担内部 MQ；③ 脚本由「一次 Flow 一份、不可变」改成「只增不改的多版本」，运行期出错自动恢复，用户可以改方向；④ 每个 Flow 有自己的可对话会话，人工介入在会话里完成。v1 的子代理执行、通知交付、结果发布（[doc/89](89-Flow结果发布.md)）的业务语义原样保留；停止后继续与未知副作用处理是例外，2026-11-25 拍板改为按交付边界重跑（§2.4 第 30–31、34 条）。改变的是发现工作与传递唤醒的运输层。本文不自行宣布版本号，是否计为 Flow 的下一版由用户判定。
> 状态：⬜ 未施工。本文只定义方案，不授权 coding；用户确认后主 Agent 分两个施工包交审（§12）。
> 日期：2026-11-23 立项；2026-11-24 对照 v1 代码逐项核验后修订——改正与代码不符及自相矛盾之处，补一次 Starlark 实测；同日按用户拍板把内部调度定为 Redpanda MQ + PG outbox + 低频 PG 对账，改动清单在 §2.4；2026-11-25 按用户拍板把调用身份定为行主键——`callId/originCallId` 取 `flow_agent_calls.id`（`fc_` 前缀 ULID，全链路唯一），HTTP、行协议、MQ 消息与结果对象同值，不引入 `<flowId>:<rev>:<callSeq>` 复合坐标（§2.4 第 28 条、§3.3）；同日再按用户拍板把「没收到终态结果的调用」并入显式继续时的重跑，v1 的处理项、`needs_review`、同会话续接、resolve 端点整套退役（§2.4 第 31 条、§4.3）；同日补 §4.6.3 两段留白：副本永久下线时消费组与积压消息的去向、空组的来源与手动清理（§2.4 第 32 条）；同日再补 §4.6 与 §5.1 的施工级留白，并改正「现有归档清扫」一处与代码不符的表述（§2.4 第 33 条）；同日复审补上结果交付边界、恢复启动准入、同 session 多 attempt、存量迁移与其余一致性问题，并按多轮审查收口补齐可执行 DDL、attempt 审计表、确认动作事务、未知调用自动暂停、恢复取消、预算继承、待处理字节、自动恢复免确认、用户改方向“先对齐/等安静/再生成脚本”与旧 Flow 清理（§2.4 第 34–41 条）；同日再按用户拍板把「子代理调用完成」定义为 **run 终态 + 名下后台命令全终态**——新增 run 停靠（`waiting_jobs`）与命令终态唤醒机制作为主流路径，`flowFinishAllowed` 退化为实现缺陷时的兜底（§2.4 第 42 条、§4.5a）。执行引擎的承重行为有两次本机实测（版本与数字见 §3.5）；除标「实测」外，本文的 JSON、SQL、脚本示例都是待审设计，不是已验收字节。
> 代码落点：—（未施工。两个施工包的预计落点见 §12）。
> 前置真源：[doc/85](85-动态工作流Flow.md)（v1：运行时骨架、子代理调用、未知副作用、通知）、[doc/89](89-Flow结果发布.md)（结果发布）、[doc/84](84-历史对话混合检索方案.md)（已落地的 Redpanda、outbox、至少一次投递与消费确认）、[doc/47](47-Plan审核与追问澄清.md)（`run_questions`：等人回答的持久机制）、[doc/46](46-变更同步与事件通道.md)（`flows_changed`）、[doc/40](40-响应信封统一.md) §4（业务码登记）。
> 与 doc/85 的关系：v1 代码已施工（commit `8994272`，修补 `2937bcf`、`9e7164d`）。11-23 立项时的记录是机器验收部分全绿、浏览器手工验收 M1–M13 的结论没有回填、Linux 资源保护没有在真机验过；11-24 复跑了 `go test ./internal/runengine`（通过，180 秒；`internal/flowsup` 没有测试文件），核对了代码，活体验收脚本、浏览器手工验收与 Linux 资源保护没有重跑。本方案获点头后改 doc/85 的十九条成文规矩（§2.3 逐条列出；16 是 11-23 成文时的行数，后两轮修订各增行未同步条数，此处按实际行数计），其余条款继续有效；落地时在 doc/85 头注标明哪几处被本文取代。
> 参照：Starlark 语言规范 <https://starlark-lang.org/spec.html>、Go 实现 <https://github.com/google/starlark-go>（Bazel 的配置语言，为执行不可信代码而设计）。只参照语言与公开 API，行为以 §3.5 的本机实测为准。Redpanda 复用仓库已有 franz-go 客户端、环境变量与 topic 探测方式，不新增 MQ 客户端依赖。
> 恢复机制参照：[Claude Dynamic Workflows cookbook](https://platform.claude.com/cookbook/claude-agent-sdk-08-dynamic-workflows) 与 [Claude 工具结果循环](https://docs.anthropic.com/en/docs/agents-and-tools/tool-use/handle-tool-calls)：原始结果回到主 ReAct、由主模型决定下一步，已完成调用可复用。Claude 官方存在 structured-output retries；本文明确不照搬，采用「schema 失败零自动重试 + 保留原文 + 恢复路径多选」。

## 0. 一句话与本质

Flow 保留 doc/85 定下的产品形态：用户用 `/flow` 给出目标，模型写一段程序，程序用循环、分支和扇出决定接下来派哪些子代理，结果留在程序变量与调用记录里。本文改的是这段程序**怎么跑、怎么调度、怎么改、怎么被用户介入**：

1. **怎么跑**：程序改用 Starlark 写。它没有文件、网络、时间、随机数，也没有 `while` 和递归，所以不会死循环、重跑结果一致；引擎自己的二进制起一个子进程执行它，不再需要 Node、QuickJS、C 补丁和 emscripten。
2. **怎么调度**：业务状态与 outbox 事件在同一笔 PG 事务里提交，Redpanda 负责把「有工作」及时告诉各引擎副本；副本收到消息后仍从 PG 认领和读取事实。默认 30 秒的 PG 对账补偿消息丢失、MQ 宕机与消费者崩溃，不再让每个等待中的 driver 每 300–500ms 查一次调用行。Redis 不承担 Flow 的内部 MQ。
3. **怎么改**：程序或子代理出错不再让 Flow 直接死掉。引擎把错误、调用身份和原始结果交给父会话的恢复 ReAct；它可以改当前脚本、普通修复、新建 Flow、问用户或放弃。改当前脚本时，下一版从头执行，但出错之前机器判定成功的子代理调用直接复用存着的结果，不重跑。用户也可以在会话里说一句话，让模型出一版新程序。
4. **怎么被介入**：每个 Flow 有一个自己的会话（来自发起 `/flow` 的父会话）。用户在里面暂停、停止、改方向；崩溃留下的未知副作用不再要人逐项审批，显式继续时重跑尚未交付结果的调用，已交付结果原样回放（§4.3）。模型把用户的话翻译成 Flow 的现有操作，不可逆操作仍然由人把关。

### 0.1 读前须知：本文沿用的 v1 名词

下表只列本文反复用到、又容易望文生义的名词。每一条给出它实际是什么，定义的出处是 v1 代码与 doc/85。

| 名词 | 它实际是什么 | 出处 |
|---|---|---|
| 规划 run | 用户发 `/flow` 后引擎起的那场普通 run。它只有一个工具 `start_flow`，模型用它提交脚本；提交成功，这场 run 就结束 | doc/85 §5.1，`flow_tools.go` |
| Flow | `flow_runs` 表的一行：一个目标、脚本（本文起是多版本）、一个状态、一份最终结果 | doc/85 §8.1 |
| driver | 引擎进程里负责一个 Flow 的 goroutine。它起脚本宿主、把脚本的调用转成子代理、把结果回给宿主。同一时刻一个 Flow 只有一个有效 driver | `flow_service.go` 的 `flowDriver` |
| 租约、代次 | driver 领取 Flow 时写在 `flow_runs` 上的两列：`driver_lease_until`（有效期到什么时候）、`driver_lease_epoch`（它是第几任）。租约续不上，或代次与表里不符，这个 driver 的写入一律被拒。`driver_owner` 记录持有者的实例 ID；runner 的 PID／PGID 只在持有它的进程内存里，不是恢复真源 | `ClaimQueuedFlow`（`flow_store.go:858`） |
| 对账循环 | 启动时以及默认每隔 30 秒跑一轮的 `reconcileOnce`：领取排队中的 Flow、给已结束的子 run 结算结果、收口停止与暂停、补发结果发布、创建该创建的恢复 run。正常路径由 Redpanda 消息触发同一批幂等处理函数；周期循环只负责补偿。每轮都从库里重新读状态，不依赖任何进程内的记忆 | v1 `flow_service.go:175`；本文 §4.6 |
| MQ、outbox | MQ 是 Redpanda topic `tako.flow.work`。outbox 是 PG 表 `flow_outbox_events`：业务状态变化与「需要唤醒」登记同事务提交，relay 把未投递事件至少一次发到 MQ。消息只带身份，不带结果正文，也不决定谁能执行 | 本文 §4.6、§5.1 |
| 脚本宿主 | 真正执行模型脚本的那个子进程。v1 里叫 runner | §3.2 |
| 监督进程 | driver 与脚本宿主之间的那个子进程。它起宿主、限速、采内存、超限杀整组；引擎消失时（它的 stdin 关闭）它把宿主一起带走 | `internal/flowsup/supervisor.go` |
| 调用、调用行 | 脚本执行一次 `agent()`，或 `map_agent` 里的一项，叫一次逻辑调用。每次调用是 `flow_agent_calls` 表的一行（下称调用行），由「所属版本 + 序号」确定；一行可因显式继续产生多场真实执行 | doc/85 §8.2；本方案 §4.3 |
| 子代理、子 run、attempt | 一次逻辑调用的一场真实执行。它在引擎里是一场普通的 run（会话类型 `flow_agent`），走现有的 worker、租约与崩溃恢复。同一逻辑调用的多场 attempt 共用一个 execution session，`current_run_id` 只指当前场 | doc/85 §10；本方案 §4.3 |
| 未知副作用 | 子代理的一次工具调用有「调用意图」却没有「结果」（执行者崩在两者之间），程序分不清这个动作到底做没做。v1 为它建了处理项、`needs_review` 审批与同会话续接（doc/85 §9.3，`flow_incident.go`）；本方案整套退役：这样的调用行记 `outcome_unknown`，显式继续时整场重跑（§4.3、§2.4 第 31 条） | doc/85 §9.3；本方案 §4.3 |
| 交付 | Flow 进入终态后，引擎在来源会话（发起 `/flow` 的父会话）里起一场说明性的 run，把结果告诉用户；成功时带 doc/89 发布出的文件链接 | doc/85 §8.5，`agent_task_delivery.go` |
| 显式继续 | 引擎崩溃后 Flow 显示 `interrupted`，不会自己恢复；用户在 Flow 详情页点「继续」按钮（`POST /api/flows/:id/resume` → `ResumeFlow`）才重新领取。这是一个按钮，不是在对话里发消息，也不起任何 run（§4.3） | doc/85 §9.3，`flow_api.go:326` |

## 1. 背景与病灶

先重述 doc/85 §1 的前提：Todo 只记录计划，不执行工作；「动态计划 + 多 Agent」不是 Flow 独有。Flow 的增量是**把稳定、重复、规模较大的协调规则写成程序**，不靠主模型每一轮重新决定。这个前提不变。

完整业务链路（三个病灶各在其中一环）：

```text
用户在父会话输入 /flow + 目标
  → 规划 run：模型写程序，调用 start_flow 提交            【病灶二：程序错了要到后面才发现】
  → Flow 排队与 outbox 同事务提交，Redpanda 唤醒各副本
  → 一个副本从 PG 领取 driver，起执行进程跑程序             【病灶一：执行进程是三层外部依赖】
  → 程序每调用一次 agent()，引擎起一个子代理
  → 子 run 终态与 outbox 同事务提交，Redpanda 触发结算，结果回给程序
  → 程序出错或跑完                                            【病灶二：出错即终止】
  → 结果发布成项目文件（doc/89），父会话收到一条交付
  → 用户想介入：暂停/停止/处理未知副作用/改方向            【病灶三：只有按钮和表单】
```

### 病灶一：执行引擎是一串外部依赖，改一处要动三层

v1 的程序跑在「监督进程 → 沙箱 → Node → QuickJS-WASM」里。要给 `agent()` 加一个参数，至少要改 `flow-runner/guest.mjs`（一个字符串数组拼出来的前置脚本，参数校验在那里）和 Go 侧的调用处理，中间隔着 stdio 行协议；要让引擎多一项能力（例如统计没被处理的 Promise 拒绝），得改 C 源码、装 emscripten、重新构建 wasm（`flow-runner/vendor/quickjs-patch/`）。每个副本都要装 Node 22 和沙箱后端，缺一件 `/flow` 就回 `503 120105`。

不做的后果：这套东西现在是绿的（2026-11-23 实测 `node --test runner.test.mjs` 26/26），但它「贵在改动」——任何一次小需求都要穿过三层栈，维护者读不懂就不敢动。用户 2026-11-23 原话：「用 QuickJS 太麻烦」「我觉得应该有更好的选择」。

### 病灶二：程序写错，要到花钱之后才发现，而且发现了就只能重来

两个具体场景，都是 v1 现状（代码已核）：

- **拼错一个变量名**。`start_flow` 对脚本只查「非空、不超过 64 KiB」（`flow_tools.go:283`），不做语法检查。于是脚本拼错的 Flow 照样创建成功，规划 run 被告知「后台已开始」并结束；执行进程第一次求值就失败，Flow 变成 `failed`、错误码 `script_thrown`（`flow_service.go:525`）。用户收到一条失败通知，只能重新发 `/flow`。
- **运行期出错**。「修到通过为止」的脚本在第 14 行下标越界，此时 check 和 4 个 fix 子代理已经跑完、文件也改了。doc/85 的规矩是 Flow 直接 `failed`，不重试；用户重新发 `/flow`，5 个子代理从头再跑一遍。

不做的后果：模型的笔误要等 Flow 创建之后才暴露；一次运行期错误等于前面所有已完成的活作废。

### 病灶三：人工介入只有按钮和表单

Flow 进入 `needs_review`（子代理的工具调用有动作没结果），用户要在详情页的处理卡里逐项填文件路径和 SHA-256；想改方向（第 3 个主题不对）只能停止后重发；doc/85 §3.2 还规定脚本需要业务澄清时必须结束 Flow，回父会话让主 Agent 追问。

不做的后果：一次 12 个主题的调研跑到第 5 个发现方向不对，只能停止重发，前 5 个白跑。

### 1.1 核验时另发现的四处 v1 缺口（随本文一并关掉）

2026-11-24 对照代码核验本方案时，发现 v1 还有四处问题。它们不是换 Starlark 的理由，但新实现会原样经过这些位置，所以写进本文，由施工包一关掉。每条都标了是代码事实还是推演。

| 缺口 | 证据 | 本文怎么处理 |
|---|---|---|
| 调用预算和单条结果的上限，引擎不查 | 代码事实：`flowMaxAgentCalls`、`flowMaxResultBytes` 在 Go 里只出现在发给 runner 的 `limits` 里（`flow_service.go:267–268`）；受理调用的 `flowAcceptStep`（`flow_steps.go:296`）只查子代理名单、prompt 长度、key、label、schema | 改由引擎在事务里裁决（§4.2） |
| 行协议默认编码会把结果放大 6 倍 | 代码事实：发协议行的 `send` 用 `json.Marshal`（`flow_service.go:877`），它把 `<`、`>`、`&` 各写成 6 字节；读行缓冲上限 1 MiB（`flow_service.go:821`）。实测一段 256 KiB 全是 `<` 的文本编成 1,572,930 字节（§3.5）。v1 里是否真的触发**没有实跑**，是按代码推演 | 行协议两层编码都关 HTML 转义（§4.1） |
| `key` 被强制为全 Flow 唯一 | 代码事实：`flowAcceptStep` 查重（`flow_steps.go:386–400`），另有部分唯一索引 `flow_agent_calls_key_once`（`flow_store.go:142`）。循环和扇出里没法给同一个调用点复用 `key` | `key` 改为调用点的名字，开跑前查字面量（§3.3、§3.4） |
| 被取消的调用行没有回到排队的路径 | 代码事实：全仓把调用行写成 `cancelled` 的有两处（`flow_steps.go:1121`、`:1221`），没有任何语句把它改回 `queued`；而 `StopFlow` 的注释写的是「queued 未开始 call 不置，保留给显式 resume」（`flow_store.go:755`）。停止后再继续时这些调用会怎样**没有实跑** | 回放时 `cancelled` 行重新排队执行，并有测试（§4.3、§13.1） |

## 2. 设计方向与待确认的选择

### 2.1 本轮讨论已经明确的方向（2026-11-23；2026-11-24 补第 6 条）

1. **协调逻辑继续用代码表示**。曾考虑让模型写 JSON 计划、引擎解释执行，用户否决：JSON 读不出逻辑，「code 的逻辑是最好读的」。
2. **退役 QuickJS-WASM、Node、C 补丁和 emscripten 构建链**。范围是所有动态语言，不是只看 JS。
3. **运行期出错自动触发恢复 run**：把错误原因、调用身份和原始结果交给父会话主 ReAct，由它选择改当前脚本、普通修复、新建 Flow、问用户或放弃；引擎不隐式重试失败的子代理（本轮讨论修订）。
4. **Flow 有独立的可对话会话**，来自父会话，方便用户做人工介入（用户提出）。
5. **v1 的子代理执行、通知交付、结果发布的业务语义不动**。停止后继续与未知副作用处理是例外：2026-11-25 用户拍板改为按交付边界重跑，处理项、`needs_review` 与 error 续接退役（§2.4 第 30–31、34 条）。
6. **内部调度使用 Redpanda MQ，不使用 Redis 作为 MQ**（2026-11-24 用户拍板「先改方案，用 MQ，MQ 不用 Redis」）。正常路径是 PG outbox + Redpanda，低频 PG 对账兜底；现有 Redis `runlive/runepoch` 与面向浏览器的 `flows_changed` 不属于本文的内部 MQ，行为不变。

### 2.2 本文给出、需要随方案一起确认的默认选择

| 项 | 默认 | 备选 | 选备选的后果 |
|---|---|---|---|
| 脚本语言 | **Starlark** | Python 子进程 | 语言更全、模型更熟；但要自己封死 `os`/`time`/`random`、固定 hash 种子，并通过对抗测试证明封得住；确定性靠配置而不是语言规范 |
| 进程形态 | **引擎二进制的子进程**（隐藏模式） | 引擎进程内 | 少一层进程与行协议；但一个表达式就能分配近 1 GiB（§3.5 实测），会把引擎进程拖到内存耗尽 |
| 操作系统沙箱 | **脚本宿主不套 seatbelt/bwrap** | 继续套 | 多一道防线，代价是每个副本仍要装沙箱后端、维护一份专用配置 |
| 自动恢复上限 | **每个 Flow 2 次** | 其它数值 | 上限越高，同一类错误重复烧钱的次数越多 |
| 用户改方向 | **先看脚本差异、点确认后执行** | 直接执行 | 少一次点击；模型理解偏了会直接花掉真实子代理预算 |
| 复用的范围 | **普通调用认同序号；扇出组内按提示词逐项认**（§5.2） | 只认同序号（相同前缀） | 规则更简单；但「12 个主题换第 3 个」要把第 4 个往后全部重跑，§1 病灶三只解决一半 |
| Flow 会话在侧栏 | **不作为平级聊天出现**，只从父会话的 Flow 卡和 Flow 列表进入 | 进侧栏 | 一次请求在侧栏变成两条 |
| 已成功的 Flow | **不接受新版本**，要继续做就新发 `/flow` | 允许追加版本 | 结果要再次发布，交付与文件命名规则都要跟着改 |
| 存量 v1 Flow | **整体清掉，不保留、不维护、不继续执行**；`flow_steps` 表删除 | 只读保留 | 2026-11-25 用户裁：旧数据不考虑维护，升级时清理 |
| `key` 的含义 | **调用点的名字**：循环和扇出里可以重复出现；开跑前查「同一字面量只写在一个调用上」 | 保留 v1 的全 Flow 唯一 | §3.3 的两段示例都跑不起来 |
| 引擎崩溃后怎么让用户知道要去点继续 | **中断的 Flow 进现有的「待处理」聚合**（`GET /api/workspaces/:id/task-attention`，doc/72 §4.6）：页面上出提醒，点开直达 Flow 详情页；「继续」仍然由用户点 | 在父会话发一条中断通知（像失败通知那样起一场说明 run）；或引擎重启后自动继续 | 发通知：每次中断多花一场 run，而且崩溃时引擎多半正在重启，这场 run 也得等它回来。自动继续：失联只说明租约过期，不说明旧 driver 真的死了（也可能是卡住），等于没人确认就再起一个 driver 接着花子代理预算——这是 doc/85 定下「失联不自动接管」的理由 |
| 脚本宿主的内存上限、CPU 速率、每个副本的并发数 | **三个数做成旗标**；Linux 上启动时读容器的内存上限，核对「引擎自身 + 并发宿主数 × 每宿主上限」放不放得下，放不下就不开 Flow 功能并写明差多少 | 保持 v1 的写死值；或只打警告不拦 | v1 采样阈值与 cgroup 上限会不一致；宿主数只按租户限，多租户下一个副本上的宿主数没有上限。pod 不够大时只打警告，脚本宿主会把整个引擎进程撑爆，所有会话一起中断 |
| 引擎与脚本宿主之间的通道 | **stdio 上的一行一个 JSON**：引擎 → 监督进程原样抄给宿主；宿主 → 引擎直通 | 本机 unix socket；或本机端口上的 gRPC / HTTP | 要自己解决地址、权限、端口冲突与清扫；stdin 那条「引擎没了宿主就没」的绑定得另写；无网络的沙箱里还得为它开口子。只有将来要把脚本宿主放到别的机器上才值得换（§3.2） |
| MQ 投递方式 | **PG outbox + Redpanda `tako.flow.work`**；业务与 outbox 同事务，提交后先尝试立即投递，5 秒 relay 补投；至少一次，不追求 exactly-once | 只在状态提交后直接发消息、不建 outbox | 少一张表和一条 relay；但每处写口都要记得发布，漏写或崩溃只能等 30 秒对账，且没有投递记录可查（§4.6） |
| 哪些副本收 Flow 消息 | **每个副本一个独立消费者组，所有副本都收同一 Flow 提示**，再做定向、幂等的 PG 处理；`key=flowId` 保同 Flow 的正常消息顺序 | 全部副本共用一个消费者组，让 MQ 分配业务工作 | 共用组时，拿到 `call_finished` 的副本不一定持有 driver，结果无法直接交给正确副本；广播提示后仍由 PG 租约与代次裁决，重复处理不会重复执行（§4.6） |
| MQ 不可用 | **启用 Flow 时启动探针必须有 Redpanda 与 topic，否则 Flow 不可用并回 503 `120105`；运行中 MQ 故障则保留已提交业务，30 秒 PG 对账继续推进，恢复后回到快速路径** | MQ 一不可用就回滚已提交的 Flow／调用；或永远禁用对账降级 | 已提交状态无法靠回滚撤回；拒绝新写只会放大一次 broker 故障。没有对账时，消息丢失或保留期经过后工作会永久停住 |
| 子 run 结束时名下后台命令还在跑 | **run 停靠 `waiting_jobs` + 命令终态唤醒**（§4.5a），只对 flow_agent session；主 session 不拦 | 只靠 Flow 终点线的 `flowFinishAllowed` 失败；或在 run 里 while + sleep 轮询；或主 session 同样拦截 | 终点线拦不住后续调用拿「命令还在跑」的假前提执行；轮询烧 token 且跨副本/重启不成立；主 session 人在场、有 `bash_job_finished` 通知与就地认领收口，拦截只会把人正在看的会话挂住 |
| 交付 | **分两个施工包**（§12） | 合并成一个 | 一次交付体量约等于 doc/85 本体加 doc/89，审 diff 的负担明显更重 |

### 2.3 对 doc/85 成文规矩的改动

| doc/85 条款 | 原规矩要点 | 本文改成 | 为什么 |
|---|---|---|---|
| §2.2 执行方式 | Node 子进程 + stdio NDJSON + QuickJS-WASM | Starlark，引擎二进制起子进程 | 病灶一 |
| §6 JavaScript 契约 | `agent/parallel/pipeline/phase/log/args`，`await`，`FlowAgentError` | Starlark 契约（§3.3）：同步调用、`map_agent`、没有异常；逐项结果带调用身份，可选 `strict` 全组失败策略 | 语言换了；同步调用让「漏写 await」这类错误不再存在；日志可直接追踪到调用行 |
| §6.2 `key` | 同一 Flow 内不得重复，运行时查库 | 调用点的名字；同一个字面量只能写在一个调用上，开跑前查 | 循环和扇出需要重复的 `key`（§1.1） |
| §6.3、§9.1 的上限 | 预算与结果上限放进 `limits` 交给 runner 计数 | 引擎在受理调用的事务里与结算时裁决（§4.2） | v1 的引擎不查；复用由引擎判断之后宿主数不准（§1.1） |
| §7 求值 step 协议 | 每轮一个结果输入、排空作业、整批提交、确认后再下一轮 | 取消。恢复改为按调用序号把已存结果回放（§4.3） | 没有异步代码就不需要「排空」；确定性由语言保证 |
| §9 执行与结果发现 | 每秒对账发现工作，driver 等结果时短周期读库 | PG outbox + Redpanda 及时唤醒，每副本独立消费组，30 秒 PG 对账补偿；不使用 Redis 作为 Flow MQ（§4.6） | 用户拍板使用 MQ；正常推进与故障补偿分开，跨副本结果必须能唤醒持有 driver 的那个实例 |
| §8.1、§2.1 第 8 条 | 一次 Flow 一份不可变脚本，不做 revision | 脚本多版本、只增不改（§5） | 病灶二 |
| §8.2 `flow_agent_calls` 的约束 | `(flow_id, call_seq)` 唯一；`node_key` 部分唯一索引 | `(flow_id, rev, call_seq)` 唯一；删 `node_key` 唯一索引 | 多版本；`key` 不再全 Flow 唯一 |
| §8.3 `flow_steps` 表 | 保存求值 step | 删除 | 没有求值 step |
| §8.4 `flow_events` | `UNIQUE (flow_id, event_seq)`，kind 词表 13 种 | 加 `rev`、`event_no` 两列，宿主事件回放时按它去重；词表增六个，旧值保留 | 回放会重发 `phase`、`log`（§4.3） |
| §6.3 资源保护 | runner 必须置于专用 seatbelt/bwrap | 不要求操作系统沙箱；资源上限保留，并补「累计 CPU 时间上限」 | Starlark 没有文件/网络能力；而步数上限管不了单步开销（§3.5） |
| §3.2 脚本内提问 | 需要业务澄清时结束 Flow，由主 Agent 追问 | **本期不改**。Flow 会话提供控制与改方向，不是脚本向人提问 | 脚本主动提问另立方案 |
| §9.4 同一 Flow 内重规划 | 不修改历史脚本，靠跳过/追加未来工作 | 新工作用新增脚本版本表达，旧版本和旧调用原样保留；恢复也可不走新版本，由父会话主 ReAct 普通修复或新建 Flow | 与多版本合并成一套机制，同时不强迫所有失败都改脚本 |
| §6.2 严格结果与失败处理 | schema 失败不自动重新执行模型或工具 | 仍不自动重试，但保留原始 `resultText`、`executionStatus` 与 `outputStatus`；机器 `ok` 不被文本里的 `success` 推翻 | 让恢复模型能判断实际工作是否已完成，同时不把坏输出当成功缓存 |
| §13 不变量 9 | 确定性靠「排空 Promise 作业并整批提交」 | 确定性来自语言（无时间/随机/IO、字典插入序）加每个调用按序号核对内容 | 同上 |
| §12.2 页面 | 历史可按 stepSeq 展开每个 step | step 视图下线，改为版本时间线和会话 | 没有求值 step |
| §14.2 第 8 条 | 纯 JS 死循环靠沙箱、心跳失联和用户停止 | 语言写不出 `while` 和无限递归；对抗用例换成 §13.2 的四条 | 威胁模型变了 |
| §9.3a 第 4 条 | 明确用户停止的子 run 不恢复；在途调用结算成 `failed/agent_stopped` 后按失败原样回放 | 「不自动恢复、须用户显式继续」不变；显式继续后，**尚未交付给宿主的** `failed` 行清掉当前结果、回 `queued` 重跑；已交付失败与 `outcome_abandoned` 原样回放（2026-11-25 拍板并经同日复审补交付边界，§2.4 第 30、34 条） | 用户点「继续」本身就是要它接着干；未交付失败原样回放会让继续之后立刻以旧失败收场，而已交付结果若被改写又会破坏确定性回放（§4.3、§13.1） |
| §9.3 的处理项审批、§9.3a 第 2 条的续接 | 未知副作用登记处理项、`needs_review` 审批；全部证据接受并显式继续后，在原 execution session 内创建新的续接 run 接回 `outcome_unknown` 调用 | 作废。`outcome_unknown` 行显式继续时整场重跑（2026-11-25 拍板，§2.4 第 31 条）；处理项、`needs_review`、续接 run 与 resolve 端点全部退役。§9.3「不自动恢复、须用户显式继续」保留 | 崩溃的子 run 干到哪无法确知，续接保不住任何确定的东西，却要养审批、对账分支与原地接管三件机器；重跑与第 30 条的失败重跑同一立场（§4.3） |

### 2.4 2026-11-24 修订相对初稿改了什么

给读过 11-23 初稿的人看的。前六条是初稿有错（与代码不符，或前后自相矛盾），后面是初稿没写、施工时会逼开发模型自己猜的地方。

**改正**

| # | 改动 | 初稿错在哪 |
|---|---|---|
| 1 | `key` 的唯一性（§2.2、§2.3、§3.3、§3.4） | 初稿的示例给循环和扇出用同一个 `key`，v1 却强制全 Flow 唯一（§1.1）。照 v1 规矩示例跑不起来，而改动清单里没提这条 |
| 2 | 复用规则（§5.2、§6.4） | 初稿 §5.2 写「只复用相同前缀」，§6.4 的例子却复用了第 4、5 个调用，两处必有一处错。按 §6.4 的语义改写了规则：扇出组内逐项复用 |
| 3 | 改方向的顺序（§5.4、§6.4） | 初稿在用户确认之前就把 Flow 置成 `pausing`、插入了版本行，与「点确认才执行」矛盾。改为确认之后才动 Flow |
| 4 | 暂停的语义（§4.5、§5.4） | 初稿写「在途子代理全部结束后状态变 `paused`」。v1 代码是宿主一退出就写 `paused`，在途调用继续跑（`flow_service.go:318–325`、`flowFinishPausing`）。按代码改正，版本切换另设条件 |
| 5 | 预算归谁查（§4.2、§5.2） | 初稿默认沿用 v1 的预算检查，而 v1 的引擎并不查（§1.1）。改为引擎在受理事务里数库里的行 |
| 6 | 「现有唯一索引」（§6.5） | 会话同时只有一个活 run，靠的是 `AcquireRun`（`server.go:597`，失败回 409 112101），不是唯一索引。改为如实表述 |

**补充**

| # | 补了什么 | 在哪 |
|---|---|---|
| 7 | 术语表：规划 run、driver、租约与代次、对账循环、调用行、处理项、交付各自是什么 | §0.1 |
| 8 | 方言配置；宿主函数的参数规则（哪些只能按名字传）；`key`、`label`、`concurrency` 的含义；JSON 与脚本值互转的规则；每项上限由谁裁决 | §3.3 |
| 9 | 开跑前检查从三类扩到七类（原有的解析与名字解析、`load`、`result`，加上宿主函数的参数、`concurrency`、子代理名、`key` 字面量），并写明重提次数用完后怎么收场 | §3.4 |
| 10 | 11-24 的 Starlark 实测：静态检查原型、运行期错误原文、数值类型、行协议膨胀、胶水逻辑开销 | §3.5 |
| 11 | 行协议：扇出组整组受理；新增 `abort`；事件带去重键；心跳由独立协程发；关 HTML 转义 | §4.1 |
| 12 | 回放按调用状态与结果交付边界逐项写明怎么处理；崩溃窗口补齐 | §4.3、§4.4 |
| 13 | 失败分类：哪些自动修、哪些不修。初稿漏了「子代理业务失败」和「调用请求被引擎拒绝」两类；恢复模型拿到的输入设上限 | §5.3、§5.5 |
| 14 | 同一 Flow 至多一个待应用的版本；把 Flow 置回 `queued` 的三条路径都先应用它（待应用版本机制已被第 41 条废除） | §5.4 |
| 15 | 表结构补齐：`flow_events` 加两列、`flow_agent_calls` 去掉 step 相关的列、`flow_runs` 加 `repair_run_id`、旧事件的词表保留可读 | §5.1、§7 |
| 16 | 两个施工包各自的表结构分界；恢复 run 与用户对话的互斥；每次进入终态各通知一次 | §5.1、§5.3、§6.5、§12 |
| 17 | 测试与验收清单相应补条 | §13 |
| 18 | 终态通知的去重键要带版本号：v1 的键按 Flow 算、冲突时静默不插入，有了版本之后「先失败后成功」的第二条会被悄悄丢掉 | §6.5、§7 |
| 19 | 引擎崩溃后怎么让用户知道要去点继续。初稿照抄 v1，而 v1 没有任何提醒：中断既不发通知，也不进「待处理」 | §2.2、§4.3、§12、§13.1 |
| 20 | 脚本宿主的内存上限、CPU 速率、每个副本的并发宿主数做成旗标，并在 Linux 上核对容器内存放不放得下。v1 这三个数写死或只按租户限，不看 pod 给了多少 | §2.2、§3.2、§12、§13.1 |
| 21 | 进程与通道全图、一次调用的往返、五条收场路径（其中「监督进程被意外杀掉」在 macOS 上实测过），以及为什么用 stdio 而不是 socket；行协议的调试旗标、常驻读协程、半行处理 | §2.2、§3.2、§4.1 |
| 22 | 本轮讨论拍板：`map_agent` 逐项结果带引擎签发的 `callId/rev/callSeq/agent/key/label`，复用项另带 `originCallId`；脚本只能用它们记日志，不能用它们指定复用 | §3.3、§4.1、§5.2 |
| 23 | 本轮讨论拍板：`map_agent` 新增 `strict=False`；默认仍逐项容错，显式 `strict=True` 时等全组落定，任一失败以 `strict_group_failed` 进入自动恢复 | §3.3、§4.1、§5.3、§5.5 |
| 24 | 本轮讨论拍板：schema 失败绝不自动重试；保留原始 `resultText`，并把 `executionStatus`、`outputStatus` 与机器 `ok` 分开。文本声称 `success` 不等于机器成功，也不进入成功复用 | §3.3、§4.2、§5.2、§5.5 |
| 25 | 本轮讨论拍板：恢复 run 改到父会话，装配完整普通工具；主 ReAct 可选普通修复、改当前脚本、新建 Flow、问用户或放弃。新建 Flow 继承已用预算与恢复次数，不能重置上限 | §5.3、§6.5、§7 |
| 26 | 用户拍板内部 MQ 用 Redpanda、不用 Redis；补 outbox、每副本独立消费组、消费确认、立即投递与 relay、30 秒对账、MQ 故障降级和全套崩溃验收 | §2.1、§2.2、§4.2、§4.6、§5.1、§9–§13 |
| 27 | 写清跨实例「继续」的两笔状态变化：点击时只回 queued 并登记 outbox；领取时才 `driver_lease_epoch+1`、写新租约和 owner。区分子 run 自己的 `runs.lease_epoch`，不把 runner PID 当恢复事实 | §0.1、§4.3、§4.6 |
| 28 | 用户拍板（2026-11-25）：调用身份只有一个——`callId/originCallId` 一律是调用行主键 `flow_agent_calls.id`（`fc_` 前缀 ULID，数据库 field，全链路唯一），与 HTTP `calls[]`、行协议 `result`、MQ 消息、结果对象、`flow_call_result` 同值；`originCallId` 与数据库列 `origin_call_id` 同值。不引入 `<flowId>:<rev>:<callSeq>` 复合坐标；「第几版第几次」由随对象下发的 `rev/callSeq` 独立字段承担，供日志阅读 | §3.3、§4.2、§4.6.2、§5.2、§8 |
| 29 | 用户拍板（2026-11-25）：Starlark 通过率实验必做，但什么时候做都可以，不作为施工包一的前置；施工包一按 Starlark 照写，实验事后不达标再按 §3.1 回退 Python 子进程，并相应改 §3.3 脚本契约、§3.4 检查与规划提示词 | §3.6、§12 |
| 30 | 用户拍板（2026-11-25）：继续时 `failed` 行不再一律原样回放——除 `outcome_abandoned` 与**已经交付给宿主的失败**外，清掉行上当前结果、改回 `queued` 重跑；行是现状、事件与旧 run 是历史，旧失败留档不删；逻辑调用预算按行数不增，真实执行另受每行 8 场 attempt 上限约束。重跑不做副作用守卫、不加确认卡（失败子 run 实际干到哪、用户中途改了什么都无法确知，守卫没有依据；与成功调用复用不核对现实同一立场）。`outcome_unknown` 原也留了例外走证据与续接路径；同日再拍板（第 31 条）把例外取消，与其他没跑完的行同等对待。已交付失败为何必须原样回放见第 34 条 | §4.3、§4.5、§13.1 |
| 31 | 用户拍板（2026-11-25）：「没完成的就重做」收敛成回放表的一条规则——没收到终态消息的调用行（`outcome_unknown`，以及 `cancelled`、停止造成的 `failed/agent_stopped`，后两者见第 30 条）显式继续时整场重跑，不做副作用守卫、不加确认卡。崩溃窗口的收敛改为：结算把调用行置 `outcome_unknown`，取消宿主，driver 把自己的租约置为过期并退出，Flow 读作 `interrupted`、进「待处理」，不再进 `needs_review`。v1 的未知副作用机器整套退役：处理项与处理卡、`flow_incident.go` 的决定与证据校验、resolve 端点、`ResumeFlow` 的处理项计数守卫（409）、对账第 4 分支的同会话续接（`flowContinueErrorCall` 一族及其复制 journal 后 `RunResume` 的路径；expired running 的原 run 接管仍保留）、`flow_agent_calls` 的 `incident_json/incident_version`；`outcome_abandoned` 不再产生，回放表保留该行以防存量数据。Flow 会话随之少三个工具（`flow_incidents`、`flow_resolve_incident`、`file_sha256`）。doc/85 §9.3a 第 2 条作废（§2.3）。§4.3 如实写明普通工具不保证幂等，显式继续可能重复副作用，不再声称存在幂等安全前提 | §0.1、§2.1、§2.3、§4.3、§4.4、§4.5、§4.6.1、§5.5、§5.6、§6.3、§7、§8、§9、§13 |
| 32 | 补白（2026-11-25）：§4.6.3 增两段，把「副本永久下线」演完整——该副本消费组的分区无人领取、offset 停在原地、积压消息随保留期消失，回来续读迟到消息逐条跳过；空组（Empty 组）的来源与手动清理（`rpk group delete`）。不改任何已拍板语义 | §4.6.3 |
| 33 | 补白（2026-11-25）：① `call_finished` 的 driver 唤醒补位与 `dispatch` 领取后起宿主前的定向对账——补位没有触发者是留白，扇出组超出 `concurrency` 的项不能只等 30 秒对账；② `PublishNow` 改为非阻塞交给本副本 relay，写口不等 broker（franz-go 同步投递默认超时 10 秒，故障会拖住 `EndRun` 与控制端点）；③ 「新组从最新位置开始」须显式配置——franz-go 默认从最早读，且 `-instance-id` 漏配会跳过积压并留下旧空组；④ 改正「已投递 outbox 由现有归档清扫删除」的错话——那是**要新增**的一类清扫，现有清扫不碰 outbox；⑤ topic 的创建方与分区数（dev.sh / 部署清单，引擎只探测）；⑥ 版本表 `(flow_id, created_by_run_id)` 唯一的真实语义与幂等回执 | §4.6.1、§4.6.2、§4.6.3、§5.1 |
| 34 | 复审修正（2026-11-25）：第 30 条补「结果是否已交付」边界——已交付失败若重跑后变成功，会改变确定性脚本的后续调用并被误报 `replay_mismatch`，所以只重跑未交付失败；同时禁止新 driver 在宿主核对前启动 `queued`，否则差异请求会先产生真实副作用 | §4.2、§4.3、§4.6.1、§13.1 |
| 35 | 复审修正（2026-11-25）：同一逻辑调用允许多次执行后，重跑固定在原 execution session 里创建全新 run，不换 session、不复制 journal、不走 `RunResume`；补 `attempt_count`、`result_delivered_at` 与 `result_revision` 语义，逻辑行上限 64、每行最多 8 场 run；完成前新增 `flowFinishAllowed` 覆盖全部 attempt 的后台命令，停止与失败清理同步覆盖 | §3.3、§4.3、§4.5、§5.1–§5.3、§5.5、§9、§10、§13 |
| 36 | 复审修正（2026-11-25）：存量只读不能只靠 API 409——旧 `queued` 会被领取，旧 `paused/needs_review` 会永久挡删除；迁移统一收为 `stopped`，调度查询排除 rev 0，新 `repairing` 加入删除保护 | §5.1、§7、§9、§13.1 |
| 37 | 复审修正（2026-11-25）：`originCallId` 永远指最初真实执行行，第三版不改指第二版；新消费组从最新开始时，实例 ID 漂移是跳过积压而非重放；topic 保留期不假定 7 天；补已投递 outbox 清扫索引及各处过期表述 | §4.6、§5.1、§5.2、§8、§10、§12、§13；doc/README、doc/16 同批 |
| 38 | 审查收口（2026-11-25）：包一一次建齐全部 `flow_*` 结构并补可执行 DDL；新增 `flow_call_attempts` 作为旧 attempt 审计正本；确认卡钉死 `kind=flow_confirm` 与两种 Args；恢复新建 Flow 按“旧基数 + 旧 Flow 真实执行行数”继承预算；待应用版本遇 `outcome_unknown` 先恢复当前版；中断 Flow 的待处理条目补 `flowId` 与 `flow_interrupted`；规划提示词成为交付物 | §3.4、§4.5、§4.6、§5.1–§5.5、§6、§8、§9、§13；两份施工包、doc/README、doc/16 同批 |
| 39 | 复审收口（2026-11-25）：确认动作改为 `flow_confirm_actions` + 答案端点同一事务执行，消除“已批准未执行”窗口；`outcome_unknown` 恢复用 `pause_after_replay`/`pauseBoundary` 自动到达 paused；`repairing` 且恢复 run 未创建时 `flow_stop` 为取消自动恢复；包二补会话/确认表 DDL；包一补确定性 attempt 回填 SQL；修 API 键序、cause 类型、规划签名、前端施工面 | §4.1、§4.2、§4.6、§5.1、§5.3–§5.4、§6、§7、§8、§13；两份施工包同批 |
| 40 | 用户口径修订（2026-11-25）：自动恢复的五条路径不要求用户确认，恢复模型自行选择；“用户主动改方向”的确认卡改为对齐意图入口，支持用户补充/纠正需求；旧 v1 Flow 不再只读保留，升级时直接清理 | §2.2、§5.1、§5.3、§6.3–§6.4、§7、§8、§13；两份施工包、doc/README、doc/16 同批 |
| 41 | 用户顺序修订（2026-11-25）：用户主动改方向改为「先 ask_user 对齐意图 → flow_wait_revision_window 等当前版安静 → 再生成脚本并直接应用」；删除待应用版本、改方向确认卡、pause_after_replay/pauseBoundary 机制；flow_confirm 只保留停止确认 | §4.1、§4.2、§4.5–§4.6、§5.1、§5.4、§6.3–§6.4、§7、§8、§13；两份施工包、doc/README、doc/16 同批 |
| 42 | 用户拍板（2026-11-25）：「C 一定要等 B 完全完成」——调用完成的定义改为 run 终态 + 名下后台命令全终态。新增 §4.5a：flow_agent 子 run 收尾检查 → `waiting_jobs` 停靠（零 token、零 worker）→ 命令终态经 outbox 新 kind `job_terminal` 广播唤醒 + `RunResume`，结局注入与领取同一事务；30 秒对账是正确性地板。`flowFinishAllowed` 从主路径退化为兜底；Flow 面板新增后台命令区块与 stop（硬完成线）；主 session 不拦 | §4.2、§4.5、§4.5a、§4.6、§5.5、§7、§8、§10、§12、§13；两份施工包同批 |

## 3. 执行引擎：Starlark

### 3.1 为什么选它

选型的判据来自病灶，不是语言偏好：代码要读得出逻辑；同样的输入重跑要得到同样的调用顺序；模型写错要尽早发现；部署不要再加东西；恢复机器要简单。决赛候选逐项对比：

| 判据 | Starlark（子进程） | Python 子进程 | 裸 Node 换芯 | JSON 计划 + 引擎解释 |
|---|---|---|---|---|
| 逻辑可读性 | 代码，Python 子集 | 代码，最完整 | 代码 | 差（用户否决） |
| 重跑结果一致靠什么 | 语言规范：没有时间/随机/IO，字典插入序 | 自己封 `os`/`time`/`random`、固定 hash 种子，并用对抗测试证明 | 事件循环 + step 协议核对 | 数据，天然一致 |
| 模型的错什么时候暴露 | 多数开跑前（§3.4 实测） | 运行期（未定义名字要到执行到那行） | 运行期 | 创建前按 schema 校验 |
| 部署新增 | 无（引擎自己的二进制） | python3 | Node + 沙箱 | 无 |
| 恢复机器 | 按序号回放已存结果 | 同左 | step 协议 + 整批比对（v1） | 读表续跑 |
| 写出死循环的可能 | 无 `while`、递归第一次重入即报错 | 有，靠外部超时 | 有 | 无 |

Starlark 赢在「三件事都是语言自带的」：确定性、能力封死、多数错误开跑前暴露。它输的地方也要认：

- **语言是子集**。没有 `while`、`try`、f-string、`**`、`is`。模型会带 Python 习惯撞墙，但 §3.4 实测表明多数在开跑前被拦住，不花钱。
- **没有异常**。`agent()` 失败不能 `try/catch`，只能让脚本当场失败，或者显式要求返回结果对象（§3.3）。
- **真实模型的一次写对率没有数据**。这是 §3.6 第一项，是本方案最大的未验证项；不达标就回退 Python 子进程，其余设计不变。

### 3.2 进程形态

```text
PG：业务状态 + outbox，同一事务提交
  → Redpanda：把「有工作」告诉每个引擎副本
  → 各副本的消费者：按消息身份重读 PG，做定向、幂等处理
  → 领取成功副本里的 driver（goroutine）
       └─ 监督进程（flowsup 的隐藏模式，v1 现有）：限速、RSS 采样超限杀组、Linux cgroup
            └─ 脚本宿主（同一个引擎二进制的另一个隐藏模式，新增）：执行 Starlark
                 读 stdin 一行 start → 执行脚本
                 每次 agent()/map_agent()：往 stdout 写一行或一组请求，阻塞等响应
                 结束写一行 done

每个副本另有默认 30 秒的 PG 对账；它不是正常结果运输，只补偿 MQ 与进程故障
```

**进程与通道全图。** 上面是「谁起谁」。下面是三个进程之间到底连着哪几根线——缩进仍然表示谁起谁，a′ 就是 a 的下一跳。

```text
┌─ 引擎进程 yktako
│    PG 是所有持久状态的唯一正本；HTTP API 面向页面
│    driver：下面 a、b 的引擎侧，c、d 的读端
│    子代理 run 在引擎自己的 worker 里跑，不是这条链上的进程
│
│      a v          b ^          c ^          d ^
│      stdin        stdout       fd3          stderr
│      （协议行）   （协议行）    （状态行）    （诊断输出）
│      │           │            │            │
│
└─ 监督进程 yktako（同一个二进制的隐藏模式）
│    起下面的宿主，让它自成进程组（进程组号 = 宿主的 pid）
│    a → a′：io.Copy 原样抄字节，不解析、不改写
│    b：不读不写——宿主的 stdout 直接继承它自己的 stdout
│    c：写 pid / resource_exhausted / cgroup_unavailable / exit
│    macOS：每 100 毫秒对进程组 SIGCONT → 25 毫秒 → SIGSTOP
│    每 50 毫秒起 ps 读进程组的 RSS，超限 SIGKILL 整组
│    Linux：建 cgroup（cpu.max / memory.max / pids.max）并把自己加进去
│    a 关闭（引擎没了）→ SIGKILL 整组 → 自己退出
│
│      a' v         b ^          e v          f v
│      stdin        stdout       信号          cgroup
│      （协议行）   （协议行）    （STOP/CONT/KILL）（仅 Linux）
│      │           │            │            │
│
└─ 脚本宿主 yktako（同一个二进制的隐藏模式，执行 Starlark）
     读 a′ 的一行 start → 执行脚本
     agent()/map_agent()：往 b 写一行或一组 call → 阻塞，同时等 result、abort、cancel、stdin 关闭
     每 5 秒往 b 写 heartbeat；结束写 done 后退出
```

| 线 | 是什么 | 谁持有哪一端 |
|---|---|---|
| a、a′ | 引擎 → 宿主的协议行 | 引擎握写端，写给监督进程的 stdin；监督进程用 `io.Copy` 抄给宿主的 stdin（`supervisor.go:126–135`） |
| b | 宿主 → 引擎的协议行 | 宿主的 stdout 直接继承监督进程的 stdout，而后者就是通向引擎的管道（`supervisor.go:112`）。宿主 → 引擎不经过监督进程 |
| c | 监督进程 → 引擎的状态行 | `pid`、`resource_exhausted`、`cgroup_unavailable`、`exit`。走单独的 fd3，与协议无关；内存超限的上报走它（`flow_service.go:747–752`） |
| d | stderr | 宿主与监督进程的 stderr 都落到引擎，引擎只留末尾 64 KiB 作诊断（`flow_service.go:753–754`） |
| e | 信号 | 监督进程发给宿主进程组：macOS 上的 `SIGSTOP`/`SIGCONT`，超限时与引擎消失时的 `SIGKILL` |
| f | cgroup | Linux 上监督进程建的独立组，自己加入，宿主继承（`supervisor.go:98–106`） |

引擎侧的接法在 `spawnRunner`（`flow_service.go:730–754`）。**协议在语义上是引擎 ↔ 宿主端到端的**：监督进程只在一个方向上抄字节，不理解协议，也不可能改写协议内容。它插在 a 与 a′ 之间是刻意的，为的是把三个进程的生死绑在一起（见下面「收场」）。

**一次 `agent()` 调用的往返。**

1. `queued` Flow 与 outbox `dispatch` 在同一笔 PG 事务里提交；提交后立即尝试投递，未投出的由 relay 补投。各副本都收到 Redpanda 消息，只有一个通过 `ClaimQueuedFlow` 获得新 driver 代次。
2. 获胜 driver 起监督进程；监督进程起宿主，经 c 报 `pid <进程组号>`。PID/PGID 只留在该 driver 内存，不写 Flow 表。
3. driver 经 a 发一行 `start`；监督进程抄到 a′；宿主解析并开始执行。
4. 宿主执行到 `agent()`，往 b 写一行 `call`，然后阻塞。这行直达引擎，监督进程不读 b。
5. driver 在一个短事务里插入调用行，提交后在引擎的 worker 里起子代理 run（§4.2）。
6. 等待期间：宿主每 5 秒往 b 写 `heartbeat`，driver 只更新心跳时间；监督进程在 macOS 上每 100 毫秒 CONT/STOP 一次、每 50 毫秒读一次 RSS。driver 不做 300–500ms 的结果轮询。
7. 子代理 run 的终态与 outbox `call_finished` 同事务提交。各副本收到消息后按 `runId/callId` 重读 PG，幂等结算；持有 driver 的副本经本进程的非阻塞 wake 提示唤醒 driver，driver 再读调用行。
8. driver 经 a 发一行 `result`；监督进程抄到 a′；宿主的读协程把它交给阻塞中的 `agent()`，脚本继续。
9. 脚本结束，宿主往 b 写 `done` 后退出。driver 在一个事务里写最终结果与终态；监督进程经 c 报 `exit 0`，然后自己也退出。

**收场（五条路径，都已对照代码）。**

- **引擎正常收尾**（完成、失败、暂停、停止）：driver 的 `closeFn` 先 `SIGKILL` 宿主进程组，再杀监督进程，最后关管道（`spawnRunner` 的 `closeFn`）。
- **内存超限**：监督进程采样超限 → 经 c 写 `resource_exhausted rss=…`，`SIGKILL` 整组。driver 从 b 读到流结束，又从 c 读到原因，按资源超限收场。
- **引擎崩溃**（`kill -9`）：引擎那一端的管道全部关闭。监督进程的抄写结束 → 关宿主的 stdin、`SIGKILL` 整组 → 自己退出。三个进程一个不留；子代理 run 随引擎一起没了，按 v1 的租约与恢复规则处理（§4.4）。
- **监督进程被意外杀掉**（不是引擎收尾时杀的）：宿主所在进程组成了孤儿。只要它有成员处于停止状态，操作系统就给全组补发 `SIGHUP` 和 `SIGCONT`——2026-11-24 在 macOS 上实测：按 v1 的布局（新进程组、同一个会话）起一个冻着的进程再杀掉它的父进程，它在 1 秒内消失，不留孤儿；忽略 `SIGHUP` 的那个被 `SIGCONT` 放行后读到 stdin 关闭，也退出了。所以宿主不给 `SIGHUP` 注册处理器，保持默认的终止。
- **宿主自己崩**：监督进程的 `Wait` 返回 → 经 c 写 `exit <码>`。driver 从 b 读到流结束、没有 `done`，按宿主故障收场（§5.5，不自动恢复）。

**为什么是 stdio，不是 socket。** 这三个进程是「引擎起的子进程、同一个副本、同一台机器」。这种形状的进程间协议，通行做法就是 stdio：

- MCP 规范的 stdio 传输——本仓库的 MCP 客户端就是这么拉起 server 的（`mcpconf.go:20`）；
- 参考实现里 Claude Agent SDK 的 `SubprocessCLITransport`，固定用 `--input-format stream-json`，即子进程 stdin/stdout 上的一行一个 JSON（`claude-agent-sdk-python/tests/test_transport.py:2256–2272`）；
- LSP（编辑器与语言服务器之间）的默认传输。

选它的四条理由：

1. **生死绑定不用另写。** 管道的一端随进程消失而关闭，另一端读到 EOF。换 socket 就得另做存活探测。
2. **没有地址。** 不占端口、不建 socket 文件，多副本同机部署不会撞；沙箱不开网络也能用。
3. **权限跟着文件描述符走。** 只有父子进程握着这两端，别的进程连不上。本机端口任何本地进程都能连，要另加认证。
4. **背压是天然的。** 读得慢，写端在管道缓冲（Linux 默认 64 KiB）满了之后就阻塞，不会无限堆积。

它的短处也要认：不能像 HTTP 那样拿 curl 打；两端只要有一边只写不读就会互相卡死；写到一半进程被杀会留下半行；只能同机。「不正式」的观感多半来自第一条背后的事实——协议是手写的，没有 schema。对策写进施工包：消息用带 JSON 标签的 Go 结构体定义成一份目录，配表驱动测试；§4.1 的信封带 `protocolVersion`；driver 加一个默认关闭的调试旗标，把 a、b 两个方向的原始行落到文件（§4.1）；两端各有一个常驻的读协程；读行器把流结束时的最后半行当协议错误。将来要把脚本宿主放到别的机器或独立的资源池上跑，才值得换成 socket，那是非目标。

**为什么是子进程，不是引擎进程内的一个 goroutine。** §3.5 实测：一个表达式 `"x" * 1073741823` 分配 1024 MiB，只记 10 步；`[0] * 20000000` 分配 305 MiB。这些在引擎进程里发生，就是引擎进程的堆被撑大甚至内存耗尽，同一副本上所有会话一起受影响。放进子进程，超限只死这一个 Flow。同一个二进制再用隐藏模式执行自己，v1 的监督进程已经是这个形态（`cmd/yktako/main.go:107`：靠一个环境变量在旗标解析之前分流），所以不引入新的可执行文件。

**为什么监督进程还要留着。** 步数上限只约束「做了多少次操作」，约束不了「一次操作有多贵」（§3.5：字符串 `+=` 累加 2 万圈 20 万步却要 13 秒）。所以 CPU 和内存必须在进程层面另设上限：

- **内存**：给一个 Flow 的脚本宿主进程一个总额度，默认 256 MiB。Starlark 宿主不起子进程，所以就是一个进程的额度；引擎进程自己不受它限制。两个平台的执行方式不同：
  - Linux 是 cgroup 的 `memory.max`，内核执行：超了整组被杀（`memory.oom.group=1`），不许用 swap。这是硬上限。
  - macOS 没有现成的按进程限内存的接口，v1 的做法是**采样**：监督进程每 50 毫秒跑一次 `ps -o rss= -g <进程组号>`，把组里每个进程的常驻内存（RSS）加起来，超过上限就 `SIGKILL` 整组并上报（`internal/flowsup/supervisor.go:191–240`）。采样不是硬上限，两次采样之间脚本可以冲过头——§3.5 实测一个表达式就能分配 1 GiB。所以 macOS 只作开发形态，生产的硬上限靠 Linux 的 cgroup。
- **CPU 速率**沿用监督进程现有的限速，25% 个核。它限制的是快慢，不管脚本一共算了多久：
  - macOS 每 100 毫秒一个节拍：给宿主进程组发 `SIGCONT` 放行，过 25 毫秒发 `SIGSTOP` 冻住（`supervisor.go:175–189`）。被冻住的那 75 毫秒里它一行代码都不执行，也读不了 stdin、发不了心跳。
  - Linux 不用这个办法，由 cgroup 的 `cpu.max = 25000 100000` 让内核记账、节流。
- **累计 CPU 时间**是新增的上限（默认 10 秒，待校准）：宿主每隔 250 毫秒读一次自己的 `syscall.Getrusage(RUSAGE_SELF)`，用户态加内核态的 CPU 时间超过上限就终止脚本，以 `resource` 结束。

三个「时间」不要混：

| 时间 | 限的是什么 | 上限 |
|---|---|---|
| 墙钟时间 | 整个 Flow 从开始到结束过了多久 | 不限。子代理可以跑几个小时 |
| CPU 速率 | 脚本宿主算得多快 | 25% 个核 |
| 累计 CPU 时间 | **脚本自己**一共算了多久。不含等子代理的时间 | 10 秒，每次宿主执行 |

**超限终止的是脚本，不是子代理。** 子代理不是脚本宿主的子进程，它们是引擎里各自的 run，由引擎的 worker 执行。脚本只在两次调用之间才消耗 CPU——等子代理结果的时候它是阻塞着的，不占处理器；这是操作系统记账的方式，不需要特殊处理。所以 CPU 时间超限被触发的那一刻，没有在途的子代理，已完成调用的结果都在库里，没有一个子代理需要被终止。Flow 怎么收场见 §4.5 与 §5.3（属于「错在脚本里」）。只有用户点「停止」才会去停子代理。

自查依赖宿主进程还能被调度；宿主整个卡死时由心跳失联暴露（§4.5），用户可以停止。

**这个额度和 pod 内存的关系。** 256 MiB 是每个脚本宿主的上限，不是 pod 的预算。一个副本最坏要装下「引擎进程自身 + 这个副本上同时在跑的脚本宿主数 × 256 MiB」。v1 里这三个数对不上：

- 内存上限只有采样的阈值能用 `TAKO_FLOW_RSS_LIMIT` 调（代码注释写明「仅验收可调」），Linux 的 cgroup 上限和 CPU 速率完全写死；调了采样阈值，Linux 上两处还会不一致。
- 同时在跑的宿主数只按租户限：`-flow-max-drivers` 默认每个租户 8 个，而且是跨副本数 PG 里的租约（`flow_store.go:870–881`）。一个副本上同时有多少宿主没有上限——10 个租户的 Flow 都被同一个副本领走，就是 80 个。
- 引擎不读容器的内存上限，不知道 pod 给了多少。

后果：pod 不够大时，几个宿主同时逼近上限，容器内存耗尽，被杀的往往是整个引擎进程——所有会话的 run 和所有 Flow 一起中断，而不只是那个超限的脚本。所以本文把这三件事做成旗标，并在 Linux 上启动时核对（§2.2）：引擎读自己所在 cgroup 的 `memory.max`，算「引擎自身 + 每副本并发宿主数 × 每宿主上限」；放不下就不开 Flow 功能，日志里写明差多少，`/flow` 回 `503 120105`。读不到上限（没设 limit，或不是容器）就按旗标值执行、不核对。正常的脚本离 256 MiB 很远——把 64 个 256 KiB 的结果全部放进内存也只有 16 MiB；碰到上限的都是有意或无意分配大字符串、大列表的脚本。

**为什么不套操作系统沙箱。** v1 要沙箱，是因为 Node 是通用运行时，脚本够得着文件和网络。Starlark 脚本够得着的只有本文定义的几个宿主函数，它们只做一件事：把参数交给引擎去起子代理。残余风险是宿主函数自身的程序缺陷，而这类缺陷沙箱也挡不住。这是需要确认的默认选择（§2.2）；若评审认为应当保留，可以继续套现有沙箱后端，不影响其余设计。

### 3.3 脚本契约

脚本可见的全部接口：

```text
agent(name, prompt, *, key=None, label=None, schema=None, optional=False) -> 值
map_agent(name, prompts, *, key=None, schema=None, concurrency=4, strict=False) -> [结果对象, ...]
phase(name) -> None
log(text) -> None
print(x, ...) -> None                 行为同 log
args     创建时传入的只读字典
json     encode / encode_indent / decode / indent
result   脚本结束时必须已被赋值的顶层变量，即 Flow 的最终结果
```

`*` 之后的名字只能按名字传（写 `key = "discover"`），不能按位置传。除这些以外，脚本能用 Starlark 的标准函数（`len`、`range`、`sorted`、字符串与字典方法等）。

参数：

| 参数 | 含义 |
|---|---|
| `name` | 子代理名，必须在这次 Flow 的 `allowAgents` 里 |
| `prompt` | 给子代理的完整提示词，不能为空，不超过 32 KiB |
| `key` | 给**调用点**起的名字，只用于页面分组与日志。循环和扇出里同一个 `key` 会对应多次调用；脚本里同一个 `key` 字面量只能写在一个调用上（开跑前查，§3.4） |
| `label` | 这一次调用的短标题，只用于页面 |
| `schema` | 子代理最终输出的 JSON Schema；结果先由引擎的 Go 校验器验过再交给脚本（§3.5） |
| `optional` | 只对 `agent()` 有效。`False`（默认）：失败就让脚本失败；`True`：改为返回结果对象 |
| `concurrency` | 只对 `map_agent` 有效：这一组最多同时跑几个子代理，1–8，默认 4 |
| `strict` | 只对 `map_agent` 有效。`False`（默认）：逐项返回成功或失败对象，由脚本决定怎么用；`True`：仍等全组落定，但任何一项失败就不向脚本返回列表，改由引擎以 `strict_group_failed` 中止脚本并进入自动恢复（§5.3、§5.5） |
| `prompts` | 字符串列表。空列表返回 `[]`，不起任何子代理；即使 `strict=True` 也正常返回空列表 |

**`map_agent` 结果对象与调用身份。** 每一项都带引擎签发的调用身份，脚本可以直接打印 `callId、agent、code、message`，不必用数组下标回推日志对应哪一行：

```python
{
    "callId": "fc_01J…",            # 调用行主键（flow_agent_calls.id），引擎生成；第几版第几次看 rev/callSeq
    "rev": 1,
    "callSeq": 5,
    "agent": "researcher",
    "key": "research",
    "label": "调研第 5 个主题",
    "ok": False,
    "error": {"code": "agent_error", "message": "子代理执行以 error 结束"},
}
```

`rev、callSeq、agent、key、label` 来自引擎受理的调用行与宿主保存的请求；`callId` 就是这次调用的调用行主键（`flow_agent_calls.id`，`fc_` 前缀 ULID，数据库 field、全链路唯一），由引擎随结果下发，宿主不能自行编造。成功项没有 `error`，非复用项没有 `originCallId`。一个第 2 版复用成功的对象则是 `{callId:"fc_01J…", originCallId:"fc_01J…", rev:2, callSeq:3, …, ok:True, value:…}`——两个 `fc_` 是不同的行：`callId` 是第 2 版新插的复用行的主键，`originCallId` 是第 1 版最初执行那一行的主键，与数据库列 `origin_call_id` 同值；失败结果不能被复用，所以不会带 `originCallId`。`schema` 只校验 `value`，不校验这层信封。**脚本和恢复模型都不能传入 `callId` 指定复用哪次调用**；跨版本复用仍只按 §5.2 由引擎裁决，`callId` 只用于日志、页面和修复上下文。

**原始结果文本与状态标记。** `agent(optional=True)` 与 `map_agent` 的结果对象还带有 `executionStatus`、`outputStatus`，并在 schema 失败时保留原始 `resultText`。三个标记各回答一个问题，不能互相代替：

| 字段 | 值与含义 |
|---|---|
| `executionStatus` | 子 run 的真实终态：`complete` / `error` / `stopped`。它只说明执行怎么结束，不说明输出能不能用 |
| `outputStatus` | 没要求 schema 时为 `not_requested`；要求 schema 后为 `valid` 或 `invalid`。它由 Go 校验器决定 |
| `ok` | 这次调用是否产生了**可供脚本按契约消费、可供后续版本复用**的成功结果。只有执行与输出都满足现有成功条件才为 `True` |

没有 schema 时，`value` 就是最终文本。schema 有效时，`value` 是校验后的值，原始文本可用 `flow_call_result(callId, runId=None)` 回读。schema 失败时，`value` 缺失、`ok=False`、`outputStatus="invalid"`，但 `resultText` 原样保留；例如：

```python
{
    "callId": "fc_01J…", "rev": 1, "callSeq": 5,
    "agent": "coder", "key": "fix", "label": "修 a.go",
    "ok": False,
    "executionStatus": "complete",
    "outputStatus": "invalid",
    "resultText": "success\n文件已经修改完成\n{\"passed\": true,",
    "error": {"code": "output_schema_mismatch", "message": "最终输出不是完整的 JSON 值"},
}
```

这个例子里的工作**可能已经完成**，恢复模型可以读取文本和现场后决定不再重做；但文本里的 `success` 不能把机器 `ok` 改成 `True`，也不能让这次调用进入成功复用。**引擎不因 JSON/schema 失败自动重试模型或工具**；后续是否采取新动作，由 §5.3 的恢复 ReAct 决定。

**方言。** 宿主用 `syntax.FileOptions{TopLevelControl: true, GlobalReassign: true}` 解析脚本，其余选项关闭。所以顶层可以直接写 `if` 和 `for`，顶层变量可以再次赋值——本文的示例都依赖这两点（实测，§3.5）。`while`、递归、`set`、`load` 在这个配置下不可用。

示例一（上游返回列表后才确定子代理数量，对应 doc/85 §6.1）：

```python
FILES_SCHEMA = {
    "type": "object",
    "required": ["files"],
    "properties": {"files": {"type": "array", "items": {"type": "string"}}},
}

found = agent("researcher", "列出需要审查的 API 文件", key = "discover", schema = FILES_SCHEMA)

phase("逐文件审查")

reviews = map_agent(
    "researcher",
    ["审查 " + f + " 的鉴权问题，只报告有依据的问题" for f in found["files"]],
    key = "review",
    concurrency = 4,
)

valid = [r["value"] for r in reviews if r["ok"]]
if len(valid) == 0:
    result = {"status": "no_result", "message": "没有取得有效审查结果"}
else:
    result = agent("researcher", "汇总这些审查结果并去重：" + json.encode(valid), key = "summarize")
```

示例二（循环到通过为止，轮数有界）：

```python
CHECK_SCHEMA = {
    "type": "object",
    "required": ["passed", "issues"],
    "properties": {
        "passed": {"type": "boolean"},
        "issues": {"type": "array", "items": {
            "type": "object", "required": ["file", "kind"],
            "properties": {"file": {"type": "string"}, "kind": {"type": "string"}}}},
    },
}

def one_round():
    check = agent("coder", "跑检查，按 schema 返回 passed 和 issues", key = "check", schema = CHECK_SCHEMA)
    if not check["passed"]:
        map_agent("coder", [x["file"] + " 修 " + x["kind"] for x in check["issues"]], key = "fix", concurrency = 4)
    return check

check = None
rounds = 0
for i in range(5):
    check = one_round()
    rounds = i + 1
    if check["passed"]:
        break

result = {"passed": check["passed"], "rounds": rounds}
```

**失败语义。**

- `agent()` 成功：给了 `schema` 就返回按 schema 校验过的值（字典、列表、字符串、数字、布尔或 None）；没给就返回子代理的最终文本。返回值深只读。
- `agent()` 失败（子代理业务失败、结果不合 schema）：**默认让脚本当场失败**，错误码和消息就是这次调用的。显式写 `optional=True` 才改为返回与 `map_agent` 单项相同的完整结果对象：成功时带 `{callId, rev, callSeq, agent, key, label, executionStatus, outputStatus, ok: True, value: …}`，失败时带 `{callId, rev, callSeq, agent, key, label, executionStatus, outputStatus, ok: False, error: {code, message}}`，schema 失败另带 `resultText`，复用项另带 `originCallId`。默认直接失败，是为了防止失败对象被不经检查地拼进下一个子代理的提示词。
- 调用请求本身不合法（prompt 超长、schema 编译不过、子代理不在名单里）：`optional=True` 也不吞，脚本照样失败。这是脚本的错，不是子代理的结局（§5.5）。
- `map_agent()`：按 `prompts` 每项起一个子代理，引擎按 `concurrency` 并发执行，**等全部结束后**按输入顺序返回结果对象列表。它从不提前中止，**每一项固定是带调用身份的结果对象**——成功时为 `{callId, rev, callSeq, agent, key, label, executionStatus, outputStatus, ok: True, value: …}`，失败时为 `{callId, rev, callSeq, agent, key, label, executionStatus, outputStatus, ok: False, error: {code, message}}`，schema 失败另带 `resultText`，复用项另带 `originCallId`，相当于每一项都写了 `optional=True`；`map_agent` 没有 `optional` 参数。默认 `strict=False` 时，某一项失败不结束脚本，由脚本自己决定怎么处理（下面的例子里演示）。`strict=True` 时也先等全组落定，但只要有一项失败，引擎就不返回列表，改发 `abort {code: "strict_group_failed", failedCallIds: [...]}`；这是脚本作者显式选择的全组失败策略，进入自动恢复。另一个例外是**整组被拒**（§4.2：子代理名不在名单里、某项 prompt 超长、schema 编译不过、预算超限）：一行都不插入，宿主收到 `abort`，脚本当场失败——那是脚本写错了，不是某一项的结局。
- `phase()`、`log()`、`print()`：各写一条执行历史（`flow_events`），不产生子代理。`print` 是给模型带进来的 Python 调试习惯留的出口。

`map_agent` 部分失败长什么样（12 个主题，第 5 项子代理失败、第 9 项不合 schema，其余成功）：

```python
reviews = map_agent("researcher", ["调研 " + t for t in topics], key = "research", schema = TOPIC_SCHEMA)

# reviews 与 prompts 等长，顺序固定等于 topics 的顺序，不按完成先后排序。
# reviews[0] == {
#     "callId": "fc_01J…", "rev": 1, "callSeq": 1,
#     "agent": "researcher", "key": "research", "label": "",
#     "ok": True, "value": {"title": "…", "summary": "…"},
# }
# reviews[4] == {
#     "callId": "fc_01J…", "rev": 1, "callSeq": 5,
#     "agent": "researcher", "key": "research", "label": "",
#     "ok": False, "error": {"code": "agent_error", "message": "子代理执行以 error 结束"},
# }
# reviews[8] 的 callSeq 是 9，executionStatus="complete"、outputStatus="invalid"，
# error.code 是 "output_schema_mismatch"，resultText 是该子代理的原始最终文本。
# 其余项 ok=True。成功项带 schema 时 value 是校验过的值；不带 schema 时是最终文本。
# 逐项判断只看 r["ok"]，不按下标猜哪项成功；日志直接读 r["callId"]。

valid = [r["value"] for r in reviews if r["ok"]]
codes = [r["error"]["code"] for r in reviews if not r["ok"]]

if len(valid) == 0:
    result = {"status": "no_result", "codes": codes}
elif len(codes) > len(valid):
    result = {"status": "too_many_failures", "codes": codes}
else:
    result = agent("researcher", "汇总这些调研结果：" + json.encode(valid), key = "summarize")
```

要「任何一项失败就整个不干」，用显式 `strict=True`，不需要自己检查 `codes`：

```python
reviews = map_agent(
    "researcher",
    ["调研 " + t for t in topics],
    key = "research",
    schema = TOPIC_SCHEMA,
    concurrency = 4,
    strict = True,
)
```

上面若仍有第 5、9 项失败，其余 10 项也会先正常落定并保存结果；随后引擎发 `strict_group_failed`，`failedCallIds` 只含第 5、9 项，`reviews` 不会返回给脚本。恢复模型看到旧脚本、全部调用身份与失败原因后写下一版：成功项按 §5.2 复用；失败项只有在新版里再次发出时才真实执行并再花预算。新版也可以改 prompt、删去该项，或改回 `strict=False` 显式容忍部分失败。失败项的花费与失败原因始终保留在调用行和历史里。

**`map_agent` 为什么总是等全组结束。** 这样脚本只会在两次调用之间出错，出错的那一刻没有在途的子代理。下一版脚本开始时，上一版的调用全部已落定，「哪些能复用」才有确定的答案。不等全组的话，下一版跑起来时上一版的兄弟调用可能还在改文件。

**不允许的东西**由语言保证，不是靠检查：`while`、递归、`load`、`import`、文件、网络、时间、随机数。其中 `load` 开跑前的编译检查不拦（§3.5），所以开跑前检查另外遍历一次语法树，见到 `load` 语句就拒。

**JSON 与脚本值怎么互转。** `args` 和带 schema 的子代理结果从 JSON 进脚本，`result` 从脚本回到 JSON。规则如下（依据见 §3.5 的实测）：

| JSON（`args`、带 schema 的结果） | 脚本里的值 |
|---|---|
| `3`、`-7`、任意位数的整数 | 整数，不丢精度 |
| `3.5`、`0.0`、`1e2` | 浮点数 |
| 字符串、`true`/`false`、`null` | 字符串、布尔、`None` |
| 数组、对象 | 列表、字典，深只读；对象保留原文的键顺序 |

| 脚本里的值（`result`） | JSON |
|---|---|
| 整数 | 数字，任意位数原样写出 |
| 浮点数 | 数字；`float("inf")`、`float("nan")` 这类写不成 JSON 的数，报错 |
| 字符串、布尔、`None` | 字符串、布尔、`null` |
| 列表、元组、字典 | 数组、对象；字典的键必须是字符串，否则报错 |

**`result` 约定。** Starlark 没有顶层 `return`，所以脚本把最终结果赋给顶层变量 `result`。开跑前检查能静态判断 `result` 有没有被赋值（§3.5 实测），没赋值的脚本开跑前就拒。脚本结束时引擎把 `result` 转成 JSON：转不成（§3.5 的非有限数、非字符串键）、超过 256 KiB、深度超过 32，都按脚本错误处理（§5.3，可修复）。这类错误发生在全部调用之后，但复用规则让修复版毫秒级走回终点，不重跑任何子代理。

**与 Python 不同、要写进规划提示词的两处**：`/` 的结果总是浮点数，`range(len(xs) / 2)` 要到运行期才报错，得写 `//`；没有 `round()`。

**限制**（未注明的沿用 v1 常量，`flow_types.go`）：

| 项 | 上限 | 谁裁决 | 来源 |
|---|---|---|---|
| 脚本（每一版）/ args / goal | 64 KiB / 64 KiB / 8 KiB | `start_flow`、`flow_submit_revision` | v1 |
| 单个 prompt | 32 KiB | 引擎受理调用时 | v1 |
| 单条子代理结果 | 256 KiB | 引擎把结果写进调用行时 | 数值是 v1 的；裁决点从 runner 移到引擎（§4.2） |
| 最终结果 / JSON 深度 | 256 KiB / 32 | 引擎收到 `done` 时 | v1 |
| schema 节点数 | 256 | 引擎受理调用时 | v1 |
| 真实执行过的逻辑调用行（跨所有版本，含 `call_budget_base`） | 64 | 引擎受理调用时，数 `attempt_count > 0` 的行并加继承基数 | 同上；恢复新建 Flow 继承基数，不能重置 |
| 每个逻辑调用的真实子 run（含首次与显式继续重跑） | 8 场 | 创建 run 的同一事务里 `attempt_count + 1` 并查上限 | 沿用 v1 单调用恢复次数的数量级；耗尽回 `resume_exhausted` |
| 同时在跑的子代理 / `concurrency` | 8 / 1–8 | 引擎起子代理时 / 受理时 | v1 |
| log / phase | 256 条 × 8 KiB / 64 个 × 256 B，每次宿主执行 | 宿主 | v1 |
| 协议单行 | 1 MiB | 两端的读行器 | v1 |
| 计算步数 | 100,000,000 步，每次宿主执行 | 宿主 | 新增，待校准。实测一圈循环约 10 步、约 11 纳秒一步，空循环触顶 1 亿步用 245 毫秒（无限速时）；§3.3 的两段示例只用 130 步和 120 步 |
| 累计 CPU 时间 | 10 秒，每次宿主执行 | 宿主自查（§3.2） | 新增，待校准。正常脚本是毫秒级（两段示例 130 步与 120 步；60 次拼接 200 KiB 共 36 毫秒），这个上限只为病态的重计算存在——若正常脚本开始碰到它，说明校准错了。低于 v1 的「15 秒无心跳判失联」 |
| 整个 Flow 的墙钟时间 | 不设上限 | — | v1：`agent()` 等多久都是正常长任务（doc/85 §9.5） |
| 内存 | 256 MiB，每个脚本宿主进程 | Linux：cgroup（内核执行）；macOS：监督进程采样 | v1 默认；数值改成旗标（§2.2） |

### 3.4 开跑前检查与模型的 Python 习惯

`start_flow` 收到脚本后先做一遍**不执行任何代码**的检查。检查分三步，前一步不过就不做后一步：

1. **解析、名字解析、编译**（Starlark 的 `SourceProgramOptions`，方言同 §3.3，预声明的名字与执行时完全一致）。拦住语法错误、没定义的名字（包括函数体里的）、`while`、`import`。
2. **遍历语法树**（`syntax.Walk`）：
   - `load` 语句（第 1 步拦不住，§3.5）；
   - 直接按名字调用 `agent`、`map_agent`、`phase`、`log`、`print` 时的**位置参数个数**与**参数名**；
   - `concurrency` 写成整数常量时必须在 1–8；`strict` 写成常量时必须是布尔值；
   - 子代理名写成字符串常量时必须在 `allowAgents` 里；
   - 同一个 `key` 字符串常量只能出现在一个调用上。

   经变量别名调用（`a = agent; a(...)`）或参数是表达式时查不了，留给运行期的校验（§3.3 的参数规则在运行期照常生效）。
3. **`result` 已赋值**：从解析结果的 `resolve.Module.Globals` 里找。

检查不过，把全部问题（各带文件行号和列号）作为工具结果回给规划模型，模型改了重提；**同一个 run 总计最多提交 3 次**（首次 + 最多两次重提，不是首次之外再试 3 次），次数由程序从这场 run 的工具调用记录里数。第 3 次仍不过，第 4 次工具不再检查、直接拒绝并告诉模型停止提交；规划 run 用文字向用户说明脚本没能通过检查，附最后一条错误。此时 Flow 没有创建，一个子代理都没起。检查很便宜：65 KiB 的脚本，三步合计约 2 毫秒（实测，§3.5）。恢复 run 和改方向的 run 提交新版本时走同一套检查，总计同样最多 3 次。

**规划提示词是施工交付物，不是实现时自由发挥。** `flowPlanningPrompt` 必须替换为下面这段（可按模型表现微调措辞，但不得删掉语言限制、结果约定、调用收拢与 start_flow 收尾要求；验收用 §13.1 的表驱动检查与真实模型一次通过率实验）：

```text
你在为后台 Dynamic Workflow 编写一份 Starlark 程序，不是在当前 run 里执行工作。
程序只能通过 allowAgents 中的普通 Agent 干活：agent(name, prompt, *, key=None, label=None,
schema=None, optional=False) 调一次；map_agent(name, prompts, key=None, schema=None,
concurrency=4, strict=False) 扇出多项。普通 agent 失败默认让程序失败；需要逐项容错时
显式 optional=True 或 map_agent，并检查 ok，不要把失败结果拼进下一个提示词。
schema 只约束子 Agent 最终输出的严格 JSON；缺省返回文本。需要读取字段时显式给出 schema。
用 args 读取创建参数；用 phase(name)、log(text) 留展示记录；顶层变量 result 必须在所有
调用结束后赋值，作为 Flow 的最终结果。
Starlark 没有 while、import/load、文件、shell、网络、数据库、计时器、随机数、try/except。
需要循环用有界 for；需要整数除法写 //（/ 恒得浮点）；没有 round()；不要依赖 Python
专属函数。调用前想清楚参数能否转成严格 JSON。
提交前检查：循环有界；result 已赋值；所有 agent/map_agent 都会在 result 前完成；失败路径
也处理；最终结果是单个可转 JSON 的值。
调用 start_flow 提交 goal/script/args/allowAgents。拿到 flowId 后结束规划，只告诉用户后台
已开始，不要继续执行 Flow 中的工作。
```

模型会带的 Python 习惯，以及它们什么时候暴露（2026-11-23、11-24 两次实测）：

| 什么时候暴露 | 写法 |
|---|---|
| **开跑前拦住**（不花钱） | f-string、`**`、`del`、`try/except`、`while`、`import`、`is`、`assert`、链式比较 `1 < 2 < 3`、数字下划线 `1_000`、`set`、`sum()`/`isinstance()`/`round()`、未声明的 `math`/`time` 模块、拼错的变量名、顶层 `return`、`1e400` |
| **开跑前拦住**（第 2 步） | `load`；宿主函数的参数名拼错（`optinal = True`）或位置参数个数不对；`concurrency = 9`；`strict = "yes"`；子代理名不在 `allowAgents` 里；同一个 `key` 字面量写在两个调用上；`result` 没赋值 |
| **第一次调用时拦住** | 递归辅助函数（`function f called recursively`） |
| **运行到那行才暴露** | 字典用点号取值（`d.n`）、直接遍历字符串（`for c in s`、`enumerate(s)`）、`l.sort()`、类型错（`"a" + 1`、`"a" + None`）、缺键（`d["b"]`）、下标越界、`int("12abc")`、`range(len(xs) / 2)`（`/` 的结果是浮点数）、`json.encode` 遇到非字符串键或非有限数、`result` 转不成 JSON |
| **与 Python 一致，可用** | lambda、推导式、三元表达式、`%` 与 `.format`、`sorted(key=)`、切片与负下标、`dict.get/pop/items`、字符串方法、闭包、仅关键字参数、元组拆包、`not in`、任意精度整数、`int(3.7)` 向零截断 |

「运行到那行才暴露」的那几类，进入 §5 的自动恢复。规划提示词要把上表前两行和第四行直接写给模型。

### 3.5 承重行为实测记录

环境：macOS arm64、Go 1.27.0、`go.starlark.net v0.0.0-20261021141710-4f4267fb140d`（2026-10-21 提交）。两次都是在仓库外的临时模块里跑，一次性实验，不入库；都没有套监督进程，所以耗时都是无限速时的。本方案的数值默认值与对抗用例都来自这两张表。

**2026-11-23**

| 行为 | 实测结果 |
|---|---|
| 开跑前检查不执行代码 | 18 条静态检查跑完，宿主函数被调用 0 次 |
| 拼错名字 | `flow.star:1:5: undefined: topcis` |
| 顶层 `for`/`if`、顶层变量二次赋值 | 默认配置下被拒（`for loop not within a function`、`cannot reassign global a`）；打开 `TopLevelControl` 与 `GlobalReassign` 两个选项后可用 |
| `while` | 任何位置都被拒：`this Starlark dialect does not support while loops` |
| 递归 | 开跑前的检查**不拦**；第一次重入即报 `function f called recursively`，直接递归和互相递归都是，耗时 0 秒 |
| `load` | 开跑前的检查不拦，运行时报 `load not implemented by this application`；遍历语法树能找到 `LoadStmt` |
| `result` 是否赋值 | 可从解析结果的 `Module.Globals` 静态判断 |
| 作用域 | 与 Python 相同：`for`/`if` 体内赋的值在块外可用；推导式的变量不外泄 |
| 字典遍历顺序 | 插入序；`pop` 后重新赋值保持原位置、新键排在末尾；三次运行逐字相同 |
| 整数 | 任意精度，`2147483647 + 1` 不溢出 |
| 运行期错误 | `EvalError` 带消息与回溯：`Traceback (most recent call last):` 加每层 `文件:行:列: in 函数` |
| 步数 | 每圈循环约 10 步；约 11 纳秒一步（300 万圈加法 342 毫秒，合 3000 万步）；一个空脚本「解析 + 执行」约 3 微秒 |
| 步数超限 | `Starlark computation cancelled: too many steps` |
| 取消 | `Thread.Cancel` 叫不醒阻塞中的宿主函数（等满 3 秒超时）；宿主函数自己等一条取消通道则 200 毫秒返回；纯循环 50 毫秒内退出 |
| 单步分配 | `"x" * 200000000` 分配 190 MiB、记 10 步；`[0] * 20000000` 分配 305 MiB、记 10 步；`"x" * 1073741823` 分配 1024 MiB、记 10 步；正好 1 GiB 被拒（`excessive repeat`）；1 TiB 被拒（`repeat count … too large`） |
| CPU | 字符串 `+=` 累加是二次复杂度：2 万圈 13.0 秒（20 万步），4 万圈 43.7 秒（40 万步）；在 2000 万元素的列表里做 50 次 `1 in l` 共 520 步、12.9 秒 |
| 嵌套 | 约 100 层括号即报 `excessive nesting` |
| 只读值 | 宿主返回的值冻结后 `append` 和赋值都被拒（`cannot insert into frozen hash table`）；`list()`/`dict()` 复制后可以改 |
| json 模块 | `decode` 得到带类型的值；**重复键不报错**；`1e999` 被拒 |

**2026-11-24 补测**（用按 §3.3 签名写的替身宿主函数，和 §4.1 行协议里两组 Go 编码的对照）：

| 行为 | 实测结果 |
|---|---|
| 方言 | `syntax.FileOptions{TopLevelControl: true, GlobalReassign: true}`、其余关闭时，§3.3 的两段示例都能执行：示例一 130 步，示例二（两轮，第一轮 2 个问题）120 步 |
| 开跑前检查的原型 | 16 条坏脚本全部在开跑前被拒，各带行列号（如 `1:36: agent 没有名为 "optinal" 的参数`、`2:1: return statement not within a function`）；6 条好脚本没有被误拦（两段示例、关键字形式的位置参数、循环里同一个 `key`、动态 `key`、别名调用）；检查全程宿主函数被调用 0 次 |
| 开跑前检查的耗时 | 65,543 字节的脚本，解析 + 名字解析 + 编译 200 次平均 1.7 毫秒 |
| 运行期错误原文 | `range(4 / 2)`：`range: for parameter 1: got float, want int`；`l.sort()`：`list has no .sort field or method`；下标越界：`list index 5 out of range [-1:0]`；字典点号：`dict has no .a field or method`；`"a" + 1`：`unknown binary op: string + int`；缺键：`key "b" not in dict`；遍历字符串：`string value is not iterable`；`1 / 0`：`floating-point division by zero`。都带回溯 |
| 宿主函数的参数错 | 参数名拼错：`agent: unexpected keyword argument "optinal"`；少一个：`agent: missing argument for prompt`。Starlark 自带的 `UnpackArgs` **不检查多余的位置参数**，宿主要有显式的个数检查 |
| 非有限数 | `1e400` 在解析期被拒（`invalid float literal`）；`float("inf")`、`float("nan")` 在运行期能得到；`json.encode` 拒绝非有限数（`cannot encode non-finite float +inf`）和非字符串的键（`dict has int key, want string`） |
| 数值类型 | `json.decode` 与 `args`：`3`、`-7`、29 位的整数都是整数，`1e2`、`0.0` 是浮点数；29 位整数乘 7 的结果精确 |
| `int()` | `int(3.7)` 得 3、`int(-3.7)` 得 -3，向零截断 |
| `print` | 可以用预声明的同名函数接管 |
| 步数上限 | 空循环 `for i in range(1000000000): pass` 在 1 亿步被终止，用时 245 毫秒 |
| 胶水逻辑的开销 | 60 次把 200 KiB 的字符串 `+=` 到一起：1,830 步、36 毫秒；`json.encode` 12 个各含 20 KiB 文本的字典：160 步、1.4 毫秒 |
| 行协议膨胀 | 256 KiB 全是 `<` 的文本：`json.Marshal` 的默认编码把它编成 1,572,866 字节，整行 1,572,930 字节，超过 1 MiB 单行上限；两层编码都关掉 HTML 转义后整行 262,211 字节。一段 272 KiB 的 Go 源码：默认 375,113 字节，关转义 308,734 字节 |
| CPU 自查 | `syscall.Getrusage(RUSAGE_SELF)`：忙等 300 毫秒，读到用户态 289 毫秒、内核态 3 毫秒 |

由此定下的规矩：

- **严格校验留在 Go 侧。** 脚本里 `json.decode` 对重复键不报错，所以「子代理结果合不合 schema」继续用 v1 的 Go 校验器（`flow_schema.go`）先验，验过再把值交给脚本；`json.decode` 只给脚本解析不带 schema 的文本。
- **取消由宿主自己实现。** `Thread.Cancel` 叫不醒阻塞中的宿主函数，所以 `agent()` 内部同时等「结果」和「宿主自己的取消通道」；收到 `cancel` 或 stdin 关闭就关掉通道（§4.1）。
- **行协议两层编码都关 HTML 转义**（Go 的 `SetEscapeHTML(false)`）。不关的话，一段满是 `<` 的 256 KiB 结果上不了线。
- **开跑前检查与执行用同一份预声明名字。** 检查时如果把所有名字都当成已声明，拼错的变量名就查不出来（11-24 补测时第一版原型就犯了这个错）。
- **数值上限的校准要在监督进程的 25% 限速之下重做一遍。** 补测的耗时都是无限速时的。
- **`result` 的转换在 Go 侧做**，非有限数、非字符串的键、超深、超大都报错，错误归脚本（§5.3）。

### 3.6 仍需实测的

1. **真实规划模型写 Starlark 的一次通过率**：取至少 20 个真实目标，统计「3 次提交内产出可运行脚本」的比例。门槛值由用户定；建议不低于 90%，不达标就回退 Python 子进程，其余设计不变。这个实验不改仓库代码。2026-11-25 用户拍板：实验必做，但什么时候做都可以，不作为施工包一的前置——施工包一按 Starlark 照写；若实验事后不达标，按 §3.1 回退 Python 子进程，并相应改 §3.3 脚本契约、§3.4 检查与规划提示词（§12）。
2. **Linux**：cgroup 的 CPU 与内存上限在脚本宿主上实测（本机是 macOS，验不了）。
3. **监督进程限速下的数字**：25% CPU 之下，宿主从收到 `start` 到发出第一个调用要多久；CPU 时间上限实际多久触发；心跳间隔是否仍然准。本机只能在 macOS 的占空比限速下测。
4. **累计 CPU 时间上限**是宿主的新增能力，自查的原型只在补测里验过可行性（§3.5）。
5. **恢复模型的决策质量**（施工包二）：能否利用 `resultText` 判断工作实际是否已完成，并在普通修复、改当前脚本、新建 Flow、问用户之间选对路径；选择改当前脚本时，再统计修对比例。

## 4. 调用执行与协议

### 4.1 协议

引擎与脚本宿主之间是 stdio 上的一行一个 JSON（沿用 v1 的 1 MiB 单行上限）。**每一行都是单个 JSON 对象，前两个键固定是版本与类型，其余键是这一类的载荷**——沿用 v1 的写法（`flow_service.go:263` 发 start、`:840` 读侧按 `type` 分发心跳与协议错误）。下面列每个 `type` 的载荷；行协议不能用 curl 打，字节由施工包用测试钉死，以「引擎 ↔ 宿主」的实录为证：

```text
{"protocolVersion": 1, "type": "<类型>", …这一类型的载荷}

引擎 → 宿主
  type = start            {flowId, rev, script, args, limits}
  type = result           {seq, callId, originCallId?, executionStatus, outputStatus,
                           ok, value 或 error:{code, message}, resultText?}
  type = abort            {code, message, failedCallIds?}
                           让脚本立刻以这个错误结束（整组被拒、预算用尽、重放不一致、strict 组失败）
  type = cancel           {reason}          暂停、停止、崩溃窗口收敛（§4.5）、driver 关闭

宿主 → 引擎
  type = call             {seq, group, groupItem, groupCount, agent, prompt, key, label, schema,
                           concurrency, strict}
  type = event            {eventNo, kind:"phase" 或 "log", text, issuedCalls}
  type = heartbeat        {}
  type = done             {state:"returned" 或 "thrown" 或 "cancelled" 或 "resource",
                           value 或 error:{code, message}, steps, cpuNanos}
  type = protocol_error   {message}
```

- `seq` 由宿主按**发出顺序**分配，从 1 起，对应调用表的 `call_seq`。普通 `agent()`：`group` 为空。`map_agent`：`group` 是这一组在本次执行里的序号（从 1 起），`groupItem` 是项的下标（从 0 起），`groupCount` 是项数。宿主连续发出 N 行 `call`，引擎**收齐一组才处理**（§4.2）；之后哪一项先落定就先回哪一项的 `result`，到达顺序不影响 `seq`。同一组的 `concurrency` 与 `strict` 必须一致。
- `callId` 是这次调用的调用行主键（`flow_agent_calls.id`，`fc_` 前缀 ULID，数据库 field、全链路唯一），由引擎随 `result` 下发。宿主把它与自己保存的 `rev、seq、agent、key、label` 合成 §3.3 的结果对象；复用行另带 `originCallId`（最初执行那一行的主键）。脚本不能反向提交 `callId`。
- `strict=True` 的组由 driver 暂存各项结果，等全组落定：全部成功才逐项发 `result`；任何一项失败就只发一行 `abort {code:"strict_group_failed", failedCallIds:[...]}`，不把部分列表交给脚本。
- `eventNo` 由宿主按发出顺序分配（`phase` 和 `log` 共用一个计数），是这条事件在库里的去重键：回放时宿主会重发同一批事件（§4.3）。`issuedCalls` 是发出这条事件时已经发出的调用数，页面用它把事件排在调用之间。
- 宿主收到 `abort` 后立刻结束，回 `done {state: thrown}` 并把错误原样带回；引擎按自己发出的 `code` 收口。
- 两端的 JSON 编码都关掉 HTML 转义（§3.5）。
- 宿主内部有一个协程专门每隔 `flow-heartbeat`（v1 旗标，默认 5 秒）发一条心跳，不管脚本正在计算还是在等结果；对 stdout 的写用一把锁串行。
- `agent()`、`map_agent()` 阻塞时同时等四件事：结果、`abort`、`cancel`、stdin 关闭。后三件任一发生都在 1 秒内退出。
- 两端按 `type` 分发；收到未知的 `type` 回 `protocol_error`。
- 两端各有一个常驻的读协程，任何时候都在读，防止一边只写不读把两边卡死（§3.2）。读行器把流结束时的最后半行按协议错误处理，不当作一条消息。
- 宿主不给 `SIGHUP` 注册处理器，保持默认的终止（§3.2 的收场）。
- 调试旗标 `-flow-trace-dir`（默认空，即不开）：driver 把 a、b 两个方向的原始行按先后追加到 `<目录>/<flowId>.<rev>.<driver 代次>.jsonl`，每行带方向与时间。验收要的「行协议实录」由它产出，生产不开。

同步调用、顺序发出、语言确定，三者合起来保证：同一个脚本、同样的已存结果，每次执行发出的 `seq` 序列与内容逐个相同。

### 4.2 一次调用的完整过程

1. 宿主执行到 `agent()`（或 `map_agent`），写一行或一组 `call`，阻塞。
2. 引擎在**一个短事务**里处理（扇出组整组一起）：锁 Flow 行，核对 driver 代次与状态；按 `(flow_id, rev, call_seq)` 查调用行。
   - 已有这一行（同版本回放，§4.3）：核对内容，相同就按行状态走第 3 步；不同就是程序缺陷，发 `abort {replay_mismatch}`。
   - 没有这一行：施工包二先按 §5.2 判断是不是复用，是就插入 `reused` 行。不是就校验请求——子代理在 `allowAgents` 内、prompt 非空且不超过 32 KiB、key 与 label 不超长、schema 能被 Go 校验器编译、`concurrency` 在 1–8——并数逻辑调用预算：**`call_budget_base` + 本 Flow `attempt_count > 0` 的调用行数 + 本组要真实执行的行数 ≤ 64**。任何一项不过，**整组一行都不插入**，发 `abort`（预算用尽，或请求被拒）。都通过才插入 `queued` 行，提交。真实执行前另查这一行的 `attempt_count < 8`；首次执行与重跑都在创建 run 的同一事务里把 `attempt_count + 1`，不能让同一逻辑调用靠反复继续无限产生子 run。
3. 事务提交后才动执行，而且只有宿主已经发出并核对过这个 `seq`（或它所属的整组）才启动新工作：`queued` 首次执行走 `flowLaunchOneCall`，重跑走 §4.3 的 `flowRestartCall`；超过全 Flow 8 个或组内 `concurrency` 的项留在 `queued`，由同一已受理组在结果唤醒时补位。`running` 接回已有的子 run；已落定的读出存着的结果。**对账和新 driver 不得越过宿主核对，自行启动 `queued`**。模型与工具运行期间不持有数据库事务。
4. 子代理 `EndRun` 之前先过 §4.5a 的后台命令收尾检查：名下还有 `running/stopping` 命令的 run 不进 `EndRun`，转 `waiting_jobs` 停靠，等命令终态唤醒后才允许收尾。通过检查的 `EndRun` 把 run 终态与 outbox `call_finished` 写进**同一笔 PG 事务**。各副本的 Redpanda 消费者按消息里的 `runId/callId` 重读 PG，调用 `ReconcileFlowCallByID`：先确认这个 `runId` 仍是调用行的 `current_run_id`，再校验结果（schema 照 v1；新增：不超过 256 KiB），把结果或错误写进调用行（v1 的 `flowSettleCall` 一族）。旧 attempt 的迟到消息不得覆盖新 attempt。调用行同时保存 `executionStatus`、`outputStatus` 与原始 `resultText`；每次接受一个 attempt 的终态结果都把 `result_revision + 1`，重跑不归零。schema 失败只记 `output_schema_mismatch`，**不自动重试模型或工具，也不丢弃原始文本**。多个副本可以同时尝试，PG 状态、`current_run_id` 与 run 代次条件使同一 attempt 的结算只生效一次；driver 可能在另一个副本上。
5. 每个副本完成这条消息的定向处理后，检查 `flow_runs.driver_owner` 是否是自己。持有 driver 的副本通过每 driver 一个容量为 1 的本进程 wake channel 发出非阻塞提示；channel 满了只说明已有一次唤醒待处理。driver 被提示后**重读调用行**，先给同一已受理组补位，再读落定结果回宿主；等待期间照常读宿主的心跳与事件。channel 只连接本副本的 MQ 消费者与 driver，不跨副本，也不承载结果。结果下发前先按 §4.3 持久化 `result_delivered_at`。

PG 是执行状态正本，Redpanda 与本进程 channel 都只负责叫醒。正常路径不再按 300–500ms 轮询；driver 同时用默认 30 秒的对账时钟作为超时重读兜底，所以即使结果早已落库而消息和本地提示都丢失，也最多多等一个对账周期。driver 中途崩溃、换副本领取后，仍从调用行恢复，语义不变。完整生产、消费、确认和故障规则见 §4.6。

「调用内容」指 agent、prompt、schema 三项（schema 按规范化后的 JSON 比较）。key 和 label 只用于显示，`concurrency` 是执行安排，`strict` 是失败策略，都不参与比对。每一版的调用各自插新行、各有新主键，`callId` 每版自然不同，也不是复用依据；跨版本的来源关系只看 `originCallId`。

**为什么预算和上限要在引擎的事务里裁决。** v1 把 64 次预算和 256 KiB 结果上限放进 `limits` 交给 runner 计数，引擎不查（§1.1）。本文的复用是引擎在库里判断的，宿主不知道哪些调用会被复用，数不准。放在受理事务里数库里的行，多副本、崩溃重启、换版本都数得对。宿主可以提前报错，但不算数。

**为什么扇出组要整组受理。** 12 项的 `map_agent` 只剩 5 次预算：逐项受理的话，前 5 项插入并起跑、第 6 项才发现超限——5 个子代理白跑；而且先起几个取决于管道里一次读到几行，同样的事每次结果不同。收齐一组再判断，超限就是一个都不起。

### 4.3 崩溃恢复：同一版内按序号回放

v1 是「显式继续」：引擎崩溃后 Flow 显示 `interrupted`，不会自己恢复；用户点继续才恢复。这条不变。「点继续」是 Flow 详情页上的按钮，调 `POST /api/flows/:id/resume`（请求不带正文）；它只重新排队，不起任何 run，不花模型额度。

**点击继续与另一个实例领取是两笔事务，字段不能混着改。** 以旧 driver `epoch=7` 为例：

| 时点 | `status` | `driver_lease_epoch` | `driver_lease_until` | `driver_owner` | 其他写入 |
|---|---|---:|---|---|---|
| 旧 driver 已 down，租约已过期，页面读作 `interrupted` | 库里仍是 `running` | 7 | 旧过期时间 | 旧实例 | `interrupted` 只是读侧派生，不落库 |
| 用户点击继续，`ResumeFlow` 提交 | `queued` | 7，不变 | 旧过期时间，不变 | 旧值暂留 | `updated_at=now()`；`flow_events` 追加 `resumed`；**同事务**插入 outbox `dispatch` |
| 另一个实例 `ClaimQueuedFlow` 成功 | `running` | **8** | **now()+租约时长** | **新实例 ID** | `updated_at=now()`；`started_at=COALESCE(started_at,now())` 保留首次开始时间；`last_heartbeat_at=NULL`，等待新宿主心跳 |
| 新宿主发出心跳 | `running` | 8 | 由新 driver 续约 | 新实例 ID | `last_heartbeat_at=now()`，更新条件带 epoch=8 |

`dispatch` 消息只带 `flowId` 等身份，**不带预分配的新 epoch**。两个实例收到同一消息后，只有一个能把 `queued` 改成 `running`；另一个不得再把 epoch 从 8 加到 9。`driver_owner` 写新实例的 `instanceID`，不是脚本宿主的 PID/PGID；后者只在新 driver 内存里。旧 driver 即使迟到复活，epoch=7 的续约、心跳、调用受理和终态写入全部被拒。

`ResumeFlow` 的点击事务不改变 `current_rev`、脚本、args、逻辑调用预算、自动恢复次数、调用行、结果或 `current_run_id`；下面说的清结果与重跑都发生在新 driver 起宿主之后、逐个核对调用时，不发生在点击事务里。子代理的 `runs.lease_epoch` 是另一套执行代次：只有该子 run 自己处于 expired running 且 journal 无未知副作用时，才由 `flowRecoverInterruptedCall` 单独递增并续租，不随 Flow driver 接管一刀切。恢复过程：

```text
新 driver 领取（代次 +1）
  → 先结算已有子 run、处理在途 run；此时不启动任何 queued
  → 起一个新的脚本宿主，发 start（同一版脚本）
  → 脚本从第一行重新执行，每发一个 call，引擎按库里那一行（同版本、同序号）的状态处理（见下表）
  → 只有宿主发出并核对过的 seq（或整组）才允许启动 queued
  → 脚本走到上次没到的地方，继续发新的调用
```

| 回放时这一行的状态 | 引擎怎么做 | 不这么做会怎样 |
|---|---|---|
| `succeeded`（施工包二起含 `reused`） | 立刻把存着的结果回给宿主，子代理不重跑 | 做完的活再做一遍 |
| `queued` | 可能是从未启动，也可能是已经清掉当前结果的待重跑行；按 `attempt_count` 和 execution session 是否存在选择首次启动或重跑。必须等宿主核对到这个 `seq` 才启动 | 起宿主前的全局补位可能先执行一个本应因回放差异而拒绝的调用 |
| `running` | 接回已有的子 run，等它落定后回结果 | 起第二个子代理做同一件事 |
| `failed`，错误码 `outcome_abandoned`（v1 处理卡「放弃」决定的遗留；处理卡退役后不再产生，此行保留以防存量数据） | 例外，不重跑：把存着的失败（码与消息）原样回给宿主。用户已拍板「这个动作不做」，重跑等于推翻他自己的决定 | 用户刚放弃的调用又被执行一遍 |
| `failed`，`result_delivered_at` 非空 | 把存着的失败原样回给宿主，**包括 `agent_stopped`、普通业务失败和 schema 失败在内的所有错误码**。脚本或它后面的调用已经可能消费过这个失败，不能再改变它 | 失败这次变成成功后，确定性脚本会发出不同的后续调用，被误报 `replay_mismatch`，或让旧后续调用与新历史一起执行 |
| `failed`，`result_delivered_at` 为空（含用户停止造成的 `agent_stopped`） | 清掉当前 `current_run_id`、result/error/resultText、executionStatus/outputStatus 与当前起止时间，状态改回 `queued` 后重跑。**保留 `execution_session_id`、`result_revision`、`attempt_count` 与全部旧 run；不新增调用行，逻辑调用预算不增，但实际 `attempt_count + 1`**。这保留 2026-11-25「没交付结果的失败可以重做」的拍板，同时不改写脚本已经看见的历史 | 未交付失败原样回放会让「继续」立刻以旧失败收场；已交付失败也重跑则会破坏回放一致性 |
| `outcome_unknown`（崩溃窗口：有调用意图、没收到终态消息，§4.4） | 没有终态结果可交付，与未交付 `failed` 同等：清掉 `current_run_id` 与当前起止时间，状态改回 `queued` 后重跑。v1 的处理卡审批与同会话续接退役；旧 run、journal 与未知工具记录保留作审计 | 这行没有处理规则，新宿主读到就走不下去 |
| `cancelled` | 只可能是停止时还没轮到的调用：同一行改回 `queued`，等宿主核对后启动。v1 没有这条路径（§1.1） | 这些调用永远轮不到 |

**重跑先查上限，再清当前结果。** `attempt_count` 已到 8 时保留原调用行与最后一次结果，回 `resume_exhausted`，不能先清空再拒绝。只有确认还能创建下一场 run，才按上表清当前投影。

**重跑是同一 execution session 里的全新 run，不是续接。** 首次执行由 `flowLaunchOneCall` 创建 execution session 与第 1 场 run；重跑由新的 `flowRestartCall` 在**原 execution session** 里创建下一场 run，写入原始 prompt 和新的 runlive/runepoch，执行时只装配冻结的 Agent 快照与这次原始 prompt，**不复制旧 journal、不读取旧模型消息、不走 `RunResume`**。这样旧 run/runlog 全部留档，而后台命令在所有 attempt 间始终共享同一个 `source_session_id`，不会因重跑换掉 session 而从完成检查与停止清理里失踪。`current_run_id` 只指向当前 attempt；旧 attempt 可通过 `runs.session_id = execution_session_id` 全部查回。`result_revision` 每接受一场 run 的终态结果就加 1，`agent_running/agent_result` 事件都带 `runId` 与 `attempt`，结果事件另带 `resultRevision`。

**结果交付是失败能否重跑的分界。** driver 在往宿主发 `result` 之前，先用一个短事务把该行的 `result_delivered_at` 写成当前时间（已写入则核对 `result_revision` 未变），提交后才发协议行。宁可出现「已标记、协议行因崩溃没发出去」，也不能反过来：前者恢复时只会把同一结果再发一次；后者可能把宿主已经看见的失败误判成未交付并重跑。`strict=True` 的组只在决定逐项下发时标记，内部暂存不算交付。已交付结果行不得再清结果重跑。

这条边界也保证后续调用安全：`map_agent(strict=False)` 或 `agent(optional=True)` 的失败一旦可能影响了后续调用，它必然已经标记交付，恢复时会原样回放；只有尚未影响脚本的失败才重做。重跑不再制造一个本应失败的 `replay_mismatch`。

**副作用风险按拍板如实暴露，不虚构幂等前提。** Flow 子代理仍可有普通 `bash`、文件与其他执行工具，它们不保证幂等。显式继续只复用机器成功结果；未交付失败、`outcome_unknown` 与未启动调用可能把已经发生的局部副作用再做一次。本方案不为重跑加副作用审批或确认卡，但也不承诺 exactly-once；页面「继续」按钮旁固定提示「未完成的调用将重新执行，可能重复副作用」。

每发一个 `call`，引擎都把它的内容与库里同序号的行比对。语言是确定的，同样的脚本配同样的已存结果，不该发出不同的请求；一旦不同就是程序缺陷，发 `abort {replay_mismatch}`，Flow 以 `replay_mismatch` 失败，有差异的请求不执行。新 driver 与对账在宿主完成核对前都不得启动后续 `queued`，所以拒绝差异请求之前不会先多出一场子 run。

`phase`、`log` 事件按 `(flow_id, rev, eventNo)` 去重。回放时宿主重发同一批事件，库里不出现重复；宿主在 `event` 之后发出的下一行被处理之前，这条事件已经落库。

没有 v1 的「逐步比对整批行为」。比对只剩每个调用的内容与每条事件的序号。它们不是恢复的依据——恢复的依据是库里按序号存着的结果——它们的作用是把任何可能的程序缺陷变成明确的失败。

**用户怎么知道 Flow 中断了。** v1 不会主动告诉用户。`flow_finished` 通知只在 `failed` 和 `succeeded` 时发；`interrupted` 是读接口现算出来的，库里没有对应的行；现有的「待处理」聚合（`TaskAttention`，`agent_task_attention.go`）只收 Task 与编排组，不收 Flow。结果是引擎重启之后，所有在跑的 Flow 都静默停住，直到用户自己点开某张 Flow 卡才看到「中断（需显式继续）」；在父会话里等交付的用户等不到任何消息。这一点初稿照抄了 v1，没有处理。本文的默认选择（§2.2，待确认）：对账循环发现「租约已过期、状态还需要 driver」的 Flow 时，把它列进「待处理」聚合，页面上出提醒，点开直达 Flow 详情页；「继续」仍然由用户点。

### 4.4 崩溃窗口

每个窗口都按 PG 里的状态收敛，验收时逐个用 `kill -9` 打一遍：

| 崩溃时刻 | 重启后怎么收敛 |
|---|---|
| 宿主已发 `call`，引擎还没插入调用行 | 宿主重跑脚本，重新发这个 `seq`，此时插入并执行 |
| 扇出组只到了一部分 `call` 行 | 引擎没处理这一组，一行都没插入；宿主重跑时整组重发 |
| 调用行已插入，子代理还没起 | 保持 `queued`，对账不抢先启动；新宿主重放到这个 `seq` 并核对内容后才启动 |
| 子代理运行中 | 租约过期的子 run 接管：journal 无未知副作用时 `flowRecoverInterruptedCall` 原地续跑（v1 不变）；journal 有未知副作用（崩溃窗口）时调用行置 `outcome_unknown`、不接管，按 §4.5 收敛成 `interrupted`，用户点继续整场重跑 |
| 子代理已落定，结果还没写进调用行 | 对账循环读子 run 终态补写（v1 现有） |
| 结果已写，还没发给宿主 | `result_delivered_at` 仍为空。成功结果在宿主重发同一 `seq` 后原样回给它；失败结果按 §4.3 的未交付分支重跑 |
| 结果已标记交付，宿主是否实际收到不确定 | 结果与 `result_revision` 不再改变；宿主重发同一 `seq` 后把同一份结果再发一次 |
| `event` 已发出，还没落库 | 宿主重跑时重发，按 `eventNo` 去重 |
| 业务状态已提交，outbox 尚未立即投递 | outbox 已与业务同事务落库；5 秒 relay 补投，30 秒对账也能直接处理业务状态 |
| outbox 已发 MQ，发送方随后 `kill -9` | Redpanda 已持有消息，其他副本消费；`published_at` 没写上会由 relay 重发，重复消息被 PG 状态吸收 |
| 消费者已取消息，尚未完成 PG 定向处理就 `kill -9` | 不提交 offset，恢复后重投；处理函数幂等 |
| 消费者已完成 PG 领取／结算，尚未提交 offset 就 `kill -9` | 消息重投；下一消费者看到已领取／已结算，跳过并提交 |
| driver 已领取 Flow，执行途中 `kill -9` | 租约过期后读作 `interrupted` 并进待处理；不自动再领。用户继续后重新发 `dispatch`，另一实例按 §4.3 的字段表接管 |
| Redpanda 全部不可用或消息已过保留期 | 30 秒 PG 对账直接处理 queued、待结算、控制与发布状态；outbox 未投递行继续保留，broker 恢复后补投 |
| 新版本行已插入，还没切到 `current_rev`（施工包二） | 插入与切换在同一个事务里完成；若提交前崩溃，整笔回滚，Flow 仍停留在等待窗口前的状态（§5.4） |
| 恢复 run 已创建还没开始 / 中途崩（施工包二） | 是普通 run，走现有 run 的租约与恢复；`repair_run_id` 已落库，对账循环不会重复起 |

### 4.5 暂停、停止、失联、资源超限

- **暂停**（v1 的行为，按代码写）：状态变 `pausing`，同事务登记 outbox `control`；持有 driver 的副本经 Redpanda 提示后发现状态，不再受理新的 `call`，给宿主发 `cancel {reason: "paused"}`；宿主退出后 driver 立刻把状态写成 `paused`（`flow_service.go:318–325`）。**在途的子代理不打断**：它们继续跑，结果由 `call_finished` 触发写进调用行，对账补偿。所以 `paused` 只说明「脚本不再执行」，不说明「没有子代理在跑」。继续时按 §4.3 回放。
- **停止**：状态变 `stopping`；取消宿主，并请求停止在途子代理与所有 execution session 的后台命令（v1 `stopFlowChildren` 扩成全 attempt 清理）；还没轮到的调用行置 `cancelled`；状态变 `stopped`。已存的结果与历史保留。停止后不会被任何流程自动复活，要继续只能用户显式点；点了继续，`cancelled`、`outcome_unknown` 与未交付的 `failed` 行按 §4.3 重新执行，已交付失败原样回放。
- **崩溃窗口（结算发现子 run 留有未知副作用，§4.4）**：调用行置 `outcome_unknown`；取消宿主（脚本正阻塞在那个调用上），driver 同事务把自己的 `driver_lease_until` 置为已过期并退出，Flow 读作 `interrupted`、进「待处理」（§4.3）。v1 在这里进 `needs_review`、等用户逐项处理处理卡后才 `paused`，继续时还要靠对账在同会话续接接回；本方案没有审批、没有 409——用户点继续，`outcome_unknown` 行按 §4.3 整场重跑。
- **完成前的后台命令检查（兜底）**：宿主发 `done {state:"returned"}` 后，driver 先调新的 `flowFinishAllowed`。实现不新增表，也不用内存 WaitGroup——多副本下进程内存等不了另一个进程的外部命令；它就是一条 PG 查询：取本 Flow 全部调用的 execution session，查现有 `background_jobs` 表中这些 session 的命令状态。由于重跑不换 session，这里天然覆盖所有 attempt，而不是只查 `current_run_id`。存在 `running/stopping` 时以 `background_jobs_running` 失败，存在 `interrupted` 时以 `background_job_interrupted` 失败；不得先写 `succeeded` 或发布结果。**正常路径下它几乎不再触发**：§4.5a 保证每个子 run 结束时名下命令已全终态，调用行不会在命令未收口时结算。它是实现缺陷（收尾检查漏拦、唤醒链与对账同时失效）时的最后防线，这类失败**不进入自动恢复**（§5.5）：命令是外部进程事实，改脚本不能替它收口；用户可在 failed 状态改方向出新版，等命令终态后新版会复用成功调用并重新通过检查。停止与失败清理同样按全部 execution session 停命令。旧 step 专用 `flowReturnAllowed` 退役，由这个完成前检查接替，不是删掉保护。
- **失联**：宿主进程活着就每隔 `flow-heartbeat` 发一条心跳（§4.1）；引擎超过 15 秒没收到，就在读侧派生 `unresponsive`。不自动换 driver，不自动按时间杀。
- **资源超限**：步数、CPU 时间由宿主自己终止，回 `done {state: resource}`；内存由监督进程杀掉整组并经控制通道上报（v1 的 `resource_exhausted`），driver 把它当成同一种结束。Flow 的处理见 §5.3（属于「错在脚本里」，进自动恢复；施工包二落地前是直接 `failed`）。

### 4.5a 子 run 的后台命令收尾：停靠与唤醒（2026-11-25 拍板）

**病灶。** B（`agent("coder")` 的子 run）起了一条要跑 30 分钟的后台构建命令，模型说「构建在后台跑，先交付」，`EndRun` 写完终态，调用行按这句答复结算，脚本继续——C 基于「构建已经完成」的假前提执行了。§4.5 的 `flowFinishAllowed` 只在 Flow 终点线拦，拦不住 C 在中间拿假前提跑。所以本文把**调用完成的定义**钉死为：**run 终态 + 该 run 所在 execution session 名下 `background_jobs` 全终态**。C 一定要等 B 完全完成，这个「等」发生在 run 收尾点，不是 Flow 终点线。

**机制总览。** 三件套：收尾检查、`waiting_jobs` 停靠、命令终态唤醒。Flow driver 与脚本宿主**零改动**——子 run 没有终态，调用行就不结算，宿主自然阻塞在 `agent()` 上，与 B 无关的并行调用照常跑。

**1. 收尾检查（只对 flow_agent session）。** `w.run` 在「模型给出不含工具调用的最终答复、即将 `EndRun`」的收口点（`worker.go:742` 的 defer `EndRun` 之前）加一次查询：本 session 的 `background_jobs` 有无 `running/stopping`。无 → 正常 `EndRun`；有 → 转下面的停靠。主 session 不拦：人在场，命令终态有 `bash_job_finished` 通知与就地认领收口（§0.1 的既有机制），不存在「没人可还」的问题。模型显式 `runInBackground=true` 起的命令一视同仁地等——Flow 里不该起守护进程，stop 是通用出口。

**2. 停靠（ParkRun）。** 不调 `EndRun`，改调新函数 `ParkRun`：一笔 UPDATE 把 `runs.status` 写成新枚举值 `waiting_jobs`、`lease_until = NULL`、`parked_at = now()`（新列，供页面显示已等时长），然后 worker goroutine return。`runs.status` 是 gorm 文本列、无 CHECK 约束，不需要 DDL 改约束；`one_live_run_per_session` 部分唯一索引只认 `status='running'`，停靠行不撞它。等待对象不加新列——按 `session_id` 反查 `background_jobs` 就有。停靠行不是 `running`：过期清理（`store.go:259`）与 §4.4 的崩溃接管都碰不到它，不会被误判成崩溃。这就是「零 token、零 goroutine」的真身：一行 PG 状态加一个退出的 goroutine，没有任何循环在为这场 run 转。

**3. 唤醒：命令终态 → outbox `job_terminal` → 条件领取 + `RunResume`。**

- **登记方（三个写口，各在既有写终态事务里加一步）**：① watcher 的 `finishBashJob`（`bash_job.go:263`，命令自己跑完）；② 对账把租约过期 job 收 `interrupted` 的事务（`bash_job.go:54`，owner 副本死亡）；③ 用户 stop 走 `stopJobStatus` 写到 `stopped` 终态的事务。三处都查「同 session 有没有 `waiting_jobs` 的 run」，有就在**同一笔事务**里插一行 outbox，新增 kind **`job_terminal`**（§4.6.1、§4.6.2 的词表同批扩；`flowId` 经 execution session 反查调用行得到，消息只带 `flowId/callId/runId` 身份，job 结局由消费者重读 PG，不进消息）。
- **消费方（每副本独立消费组，全部副本都收到）**：重读 PG，该 run 的 session 下 job 是否全终态（多 job 时还有在跑的就不捞）→ 全终态则条件 UPDATE `runs SET status='queued', lease_epoch=lease_epoch+1 WHERE id=? AND status='waiting_jobs'`，**同一笔事务里把命令结局（jobId、终态、退出码、输出尾截断）写进这场 run 的输入记录**（`flowLaunchOneCall`「同事务建 run + 首条输入」的同款机制，具体表与字节格式施工包定）。影响 0 行 = 别的副本已捞，跳过；影响 1 行的副本装配 + `go worker.RunResume`（复用 §4.4 崩溃接管的装配路径），journal 重放把结局喂给模型。
- **为什么结局注入必须在领取事务里，不能等 worker 起来再注**：若 worker 先被拉起再注入，「领取后、注入前」崩溃会让重放出的 run 上下文里没有命令结局——模型把「构建在后台跑，先交付」的旧答复再交一遍，收尾检查见 job 已全终态、放行，假前提在唤醒路径上复活。「捞 run」与「写结局」必须同一笔事务。
- **唤醒后**：模型看着真实结局写最终答复——构建失败可以当场修、当场重跑（再起命令就再停靠一次）；`interrupted` 则自己决定重跑。之后收尾检查 → `EndRun` → outbox `call_finished`，回到 §4.2 第 4 步。重复停靠受每行 `attempt_count < 8` 与 64 次逻辑预算约束，不会无限循环烧钱；停靠本身零成本，等待时长不设上限。

**4. 对账是正确性地板（§4.6.4 加一类）。** 每 30 秒扫「`waiting_jobs` 且名下 job 已全终态」的 run，补做同样的条件 UPDATE + 注入 + `RunResume`。它兜的是两类窗口：MQ 丢失；以及「命令恰好在 park 提交前后结束」的毫秒级交错——`finishBashJob` 查 waiting run 时 park 还没提交，就不登记 outbox，run 会睡到对账扫到。这不是异常路径，是 §4.6「MQ 只是提示，PG 对账才是底」的既有分工。`ParkRun` 提交后原地复查一次（此刻已全终态就自己立刻捞回），把这类交错的延迟从 30 秒压到毫秒；正确性不依赖这次复查。

**5. 停止与改方向的边界。** `waiting_jobs` 与 `running` 同等视为在途：Flow 停止（§4.5）的在途清理把停靠 run 一并标 `stopped`，之后任何唤醒路径不得复活它——消费方与对账在条件 UPDATE 之前先确认所属 Flow 非终态，已 `stopped/failed/succeeded` 的 Flow 不再捞 run。用户改方向的「等当前版安静」（§5.4）把停靠中的调用算作未安静；显式继续按 §4.3 的规则处理在途行。

**6. 等待的物理形态（心智图）。** 等待链五环，每环都有名有姓：宿主进程阻塞在 stdio 读 ← driver 等调用行结算 ← 调用行等 B 的 run 终态 ← B 是 PG 一行 `waiting_jobs` 等唤醒 ← 唤醒等 watcher 发现 bash 进程退出。没有一环在轮询：宿主与 driver 是管道/事件上的阻塞，watcher 是 OS 的 wait 阻塞，B 是纯数据。watcher 与停靠的 run 之间没有任何内存连接，桥是 `session_id` 加 outbox——所以 watcher 写完库就算副本爆炸，唤醒也不丢；watcher 自己死了，对账收 `interrupted` 走同一条路。

**非目标。** bash 命令的 CPU/内存用量隔离（现状沙箱只管文件系统与网络访问，不管用量）是独立问题，不在本节范围；主 session 的收尾行为不变。

### 4.6 Redpanda MQ：正常推进、确认与故障补偿

**为什么既用 MQ 又保留对账。** 一次子 run 结束可能发生在副本 A，而持有 Flow driver 的是副本 B。若只在 A 的进程里发 channel，B 永远收不到；若让全部副本共用一个 Kafka 消费者组，消息又可能只分给 A。反过来，只依赖 MQ 也不行：PG 已提交而发布前崩溃、消费者提交 offset 后崩溃、消息超过保留期，都会让「有消息」与「有工作」不再等价。因此本文固定三层分工：

```text
PG：业务状态、执行权、结果、outbox 的唯一正本
Redpanda：把「某件 Flow 工作可能需要处理」及时广播给各副本
PG 对账：补偿发布遗漏、消费遗漏、MQ 故障与保留期，不依赖 MQ 历史恢复业务
```

**Redis 的边界。** Flow 不新增、也不消费 `tk:agent-task-wake` 或任何 Redis Stream／Pub/Sub 作为内部调度与结果唤醒；`flow_created`、`flow_resume`、Flow 子 run 结算、控制、恢复和 Flow 交付提示统一走下面的 Redpanda topic。其他 Task 对 `tk:agent-task-wake` 的既有使用不动。普通 run 的 `runlive/runepoch` 与 doc/46 面向浏览器的 `flows_changed` 也不改：前者是 run 临时执行事实，后者只让页面失效重拉，二者都不是 Flow 的内部 MQ。

#### 4.6.1 业务与 outbox 同事务，至少一次投递

新增 `flow_outbox_events`（字段见 §5.1）。每个需要其他副本采取动作的写口，都在**同一笔 PG 事务**里完成「业务写入 + outbox 登记」：

| outbox `kind` | 上游业务事实 | 各副本收到后做什么 |
|---|---|---|
| `dispatch` | Flow 首次创建，或继续、修订应用、恢复决定等把 Flow 置成 `queued` | 按 `flowId` 调 `ClaimQueuedFlowByID`；只有一个副本获得 `epoch+1` 并启动 driver，其他副本看到状态已变后结束。获胜 driver **起宿主之前先对本 Flow 跑一遍定向对账**：给已终态的子 run 结算、按 §4.4 接管在途子 run，**但不启动任何 `queued`**。`queued` 只能等宿主重放到对应 `seq` 并核对后启动，不能为了省一次等待而越过回放准入 |
| `call_finished` | `flow_agent` 子 run 的 `EndRun` 已写终态 | 按 `runId/callId` 调 `ReconcileFlowCallByID`，写调用结果；随后提示本副本 driver 重读。**driver 每次被唤醒（本进程提示或 30 秒超时）只对已经由宿主受理的扇出组补位**：锁 Flow 行数在跑并发（含组内 `concurrency`），把该组能起的 `queued` 行起起来，再读落定结果回宿主——`map_agent(concurrency=4)` 跑 12 项时，后续项靠它起，不能只靠 30 秒对账；但它不得启动其他尚未经宿主核对的 `seq`。代价写明：租户并发上限已满时，补位最坏等一个对账周期（30 秒）；v1 是 driver 等结果时每 500 毫秒补一轮，最坏 1 秒（`flow_steps.go:751–763`） |
| `control` | 暂停、停止、改方向安全窗口、版本切换、`repairing`、恢复 run 结束或 Flow 交付通知落库 | 按 `flowId` 调对应的定向幂等处理：控制收尾、等待窗口收口、创建或收口恢复 run、消费 Flow 交付通知；随后提示本副本 driver 重读状态 |
| `publish` | Flow 成功后结果发布为 `pending`，或用户对 `blocked` 显式重发 | 按 `flowId` 调现有结果发布的定向入口；CAS 保证不会双写 |
| `job_terminal` | flow_agent execution session 的 `background_jobs` 写终态（`finishBashJob`、对账收 `interrupted`、用户 stop），且同 session 有 `waiting_jobs` 的 run（§4.5a） | 按 `runId` 重读 PG：所属 Flow 非终态且该 session 命令全终态 → 条件 UPDATE 领取（`waiting_jobs→queued`、`lease_epoch+1`）并同事务注入命令结局，获胜副本 `RunResume`；其余副本看到 0 行跳过 |

提交后的发布分两条路：

1. **立即投递**：原写口在事务提交后调用 `PublishNow(event)`；它只把事件**非阻塞**地交给本副本 relay 的内存队列就返回，写口不等 broker——franz-go 同步投递的默认超时是 10 秒，broker 故障会连 `EndRun` 与暂停、继续、停止的 HTTP 写口一起拖住。relay 从队列取出后限时投递，成功才写 `published_at`；投递失败或进程重启丢了队列里的行，都由第 2 条的 relay 补投兜底（`published_at` 仍为 NULL）。失败只记日志，不回滚已经提交的业务，也不向用户伪报失败。
2. **relay 补投**：`flowOutboxRelay` 每 5 秒读取 `published_at IS NULL` 的已提交事件并投递，成功才写 `published_at`。多个副本可同时 relay，允许重复消息；若发布成功但写 `published_at` 前崩溃，下一轮重发。

outbox 的 `event_id` 是投递与审计身份，**不是业务防重令牌**。同一业务动作即使登记或投递了多条消息，也必须由 PG 状态、唯一约束、租约和代次吸收，不能靠 Redpanda 或 `event_id` 假装恰好一次。未投递事件不按时长清理；Flow 被删除时其 outbox 随 `ON DELETE CASCADE` 一起删除，迟到的 MQ 消息因查不到 PG 行而跳过。已投递事件保留 7 天后删除——这是一类**要新增**的清扫，不是现成的：现有归档清扫（`archive_sweep.go`）只做过窗的压缩原文行、软删会话的模型消息与子代理 wire 文件，不碰任何 outbox 表；施工时在归档清扫里加这一类，按 `(created_at, event_id) WHERE published_at IS NOT NULL` 部分索引分批删。MQ 或消费组超过保留期不影响 PG 恢复。

启用 Flow 时复用 `TAKO_REDPANDA_BROKERS / TAKO_REDPANDA_USER / TAKO_REDPANDA_PASSWORD / TAKO_REDPANDA_MECH` 与 franz-go，启动探针检查 `tako.flow.work`；不自动创建 topic——开发环境由 `scripts/dev.sh` 在建 `tako.memory.extract` 的同一段加一行创建（分区数 3；保留期用 broker 默认——消息只是提示，兜底不靠 MQ 历史），生产由部署清单创建。引擎只探测不创建；活体验收用 rpk 读回分区数核对。未配置、认证失败、broker 不可达或 topic 缺失时 Flow 不开放，`/flow` 回 503 `120105`，不把「没有 MQ」伪装成正常快速路径。运行中 broker 故障不撤销已提交工作，30 秒对账继续处理，恢复后再回到 MQ 快速路径。

#### 4.6.2 消息契约与每副本独立消费组

topic 固定为 `tako.flow.work`，消息的 Kafka `key = flowId`，使同一 Flow 的正常消息在每个消费组内按分区顺序到达。正文只含身份与诊断信息，不含 prompt、结果正文、模型密钥或脚本。消息键序固定，**八个字段永远出现**；不适用的数值填 0、字符串填空串，消费者不得依赖缺键：

```text
{"protocolVersion":1,"eventId":"foe_01J…","kind":"call_finished",
 "flowId":"fl_01J…","rev":2,"callId":"fc_01J…","runId":"r_01J…","reason":""}
```

字段规则：`protocolVersion` 恒为 1；`eventId` 是 outbox `event_id`；`kind` 只取 `dispatch/call_finished/control/publish/job_terminal`；`flowId` 必有；`rev/callId/runId` 只用于回查 PG；`reason` 只允许下列词表——`pause`（请求暂停）、`pause_finish`（暂停收口）、`stop`（请求停止）、`stop_finish`（停止收口）、`revision_window`（等待改方向安全窗口）、`revision`（生成并应用新版本）、`repair`（创建恢复 run）、`repair_run_end`（恢复 run 结束）、`delivery`（Flow 终态交付）、`session_control`（Flow 会话控制工具触发且需要其他副本感知）。消息里的版本和 ID 只用于找到 PG 行，**消费者必须重读当前状态**；旧 rev、旧 run、旧 driver 的迟到消息不能覆盖新状态。

每个引擎副本有唯一 `instanceID`，消费者组为 `tako-flow-wake-v1-<instanceID>`。**每个副本一组，意味着每个组都会收到同一条 Flow 消息**；不是全部副本共用一组分配业务事实。`driver_owner` 也写这个 `instanceID`，不再只写 `flow-<pid>`。`instanceID` 由 `-instance-id` 指定；空值启动时生成 `<hostname>-<pid>-<ULID>`，生产多副本应显式配置为互不相同的稳定值。PID 可重用、容器间可相同，不能单独承担实例身份。

这个选择的代价是 R 个副本会对同一条消息做 R 次定向 PG 检查；它买到的是「持有 driver 的副本一定收到提示」，不是减少所有数据库工作。施工验收要在至少两副本下记录这些额外查询与处理延迟，不能把广播说成零成本。若将来副本数远大于活跃 driver 数、无关检查成为实测热点，再按 owner 做定向路由并另立方案；本期不为了假想规模重新引入 driver 位置分配器。

每个副本的处理分三种结果：

- 消息指向的工作由本副本赢得：提交 PG 领取、结算或收尾，再做本进程的后续动作；
- 别的副本已经做完：重读确认后跳过；
- `driver_owner` 是别的副本：本副本不碰它的内存 driver；该副本自己的消费组也会收到同一消息并唤醒它的 driver。

因此「A 结算、B 持有 driver」时，A、B 都完成一次 PG 定向检查，A 可能写入结果，B 读到已写结果后经本进程 wake channel 通知 driver。**MQ 分区顺序只是正常路径优化，最终正确性仍由 PG 判定。**

#### 4.6.3 什么时候提交 offset，driver down 后怎么办

消费者关闭自动提交，handler 只做短 PG 事务和本进程唤醒，不在一条消息里等待模型或整个 Flow 完成：

| 消息 | 什么时候可以提交 offset |
|---|---|
| `dispatch` | `ClaimQueuedFlowByID` 已提交，或重读确认无需领取（已被别人领取、已停止、已终态等）。领取成功后异步启动 driver，**不等 Flow 跑完再提交** |
| `call_finished` | 调用结果已持久化，或确认已经结算；本副本的 driver 唤醒提示已入队或无需提示 |
| `control` | 对应控制、修订、恢复或交付状态已持久化，或确认无需动作 |
| `publish` | 发布状态已持久化为 `published/blocked`，或确认无需发布 |
| `job_terminal` | 领取 UPDATE 与结局注入已同事务提交，或确认无需动作（还有在跑命令、别的副本已领取、Flow 已终态）。领取成功后异步启动 `RunResume`，不等 run 跑完再提交 |

读不到 PG、无法判断当前状态时**不提交 offset**，退避后重投。重复处理由 PG 吸收。无法解析的消息记错误日志并提交跳过，不能让一条坏消息永久堵住分区；对应业务仍由 30 秒对账发现。消费者已领取或结算、尚未提交 offset 时崩溃，恢复后重投并跳过；driver 领取后执行途中崩溃，则由 driver 租约处理，**不能靠 MQ 重投绕过 §4.3 的显式继续**。

**副本永久下线时，它那组消息的去向。** 消费组的分区只分配给在线成员：一个副本永久离开（退役、换机器）后，它的 `tako-flow-wake-v1-<instanceID>` 不再有人加入，已提交 offset 停在原地，下线期间积压的消息它永远不会读到，随 topic 实际保留期从分区头部消失；保留期在 §4.6.1 明确取 broker 默认值，不在这里假定 7 天。业务不因此缺位：结算由活着的副本或 30 秒对账完成；本该被唤醒的 driver goroutine 已随该进程消失，无从唤醒；Flow 的后续由租约过期 → 读作 `interrupted` → 用户显式继续接管（§4.3）。该副本若以同一 `instanceID` 回来，从旧 offset 续读，读到的是仍在保留期内的迟到消息，重读 PG 后逐条跳过并提交——代价是几次多余的定向查询，不会重复执行任何业务。

**空组的清理。** 组以副本为单位创建（§4.6.2），副本永久退役或 `instance-id` 漂移都会在 broker 留下不再有成员的空组（Kafka 术语的 Empty 组）：分区无人领取、offset 不再前进，不参与任何业务，只是 broker 元数据残留。本期不做自动清理——空组没有业务影响，确认副本确已退役后由运维用 `rpk group delete` 手动删除；若将来副本规模让空组成为实际问题，再立方案处理。

每个副本启动时先建立消费者并确定起始位置，再完整执行一次 `reconcileOnce`，之后处理 MQ 消息。已有组从已提交 offset 继续；新组从最新位置开始，启动对账负责离线期间与保留期之外的工作。「从最新开始」必须**显式配置**：franz-go 对没有已提交 offset 的分区默认从最早读起（v1.22.3 `config.go:703`，仓库现有两个消费者都没覆盖这个默认），要设 `ConsumeStartOffset` 并配一条测试防回归。`-instance-id` 漏配时每次重启都生成新组名，效果是**新组跳过积压消息并留下旧空组**，不是重放保留期；业务正确性由启动对账保证，但正常唤醒连续性与 broker 组元数据都受影响，这就是 §4.6.2 要求生产配稳定值的原因。启动窗口里消息与对账重复处理是允许的。

#### 4.6.4 对账与降级边界

启动和默认每 30 秒的 `reconcileOnce` 仍处理全部类别：queued Flow 领取、终态子 run 结算、已受理扇出组的补位提示、停止与暂停收尾、恢复 run、结果发布、Flow 交付通知、过期 driver 的发现，以及「`waiting_jobs` 且名下后台命令已全终态」的停靠 run 捞回（§4.5a，与 `job_terminal` 消费同一套条件 UPDATE + 注入 + `RunResume`）。各类查询只取待处理行、使用对应索引并限批；持续积压时继续下一批。对账不把 expired running 自动改成 queued，显式继续规则不变；对账也不自行启动 queued 调用，只有宿主已经受理的组才能由持有 driver 的副本补位。

Redpanda 正常时，消息触发的是这些函数的**按 ID 定向版本**，不是每个副本每秒做全套扫描。Redpanda 故障时，PG 对账直接执行同一批函数，不要求先补投成功才能推进；因此「MQ 全挂」表现为正常快速路径延迟到一个对账周期，而不是 Flow 永久停住。每 driver 的 30 秒超时重读只补偿「调用行早已结算、唤醒却丢失」的尾部窗口，不再是正常结果运输。

施工边界也在这里钉死：每个副本**先建立消费者并确定 offset，再跑首轮完整对账**；7 天 outbox 清扫落在 `archive_sweep.go` 新增的一类，不新建清扫器；topic 由 `scripts/dev.sh` 与生产部署清单创建，引擎只探测。活体杀 broker 必须起一次性隔离 Redpanda，禁止杀开发机共享实例。

## 5. 脚本多版本：出错自动恢复与用户改方向

### 5.1 数据

```text
flow_script_revisions                 新表，只增不改（施工包一建表；施工包二启用 repair / steer；版本插入即应用）
  flow_id / rev                       主键 (flow_id, rev)，rev 从 1 起
  script                              这一版的 Starlark 源码
  source                              plan（start_flow 提交的首版）/ repair / steer
  cause_json                          repair：错误码、消息、回溯；steer：发起的 run 与用户原话
  created_by_run_id                   提交它的那个 run；(flow_id, created_by_run_id) 唯一——
                                      语义是一场 run 至多提交一版：崩溃恢复重放同一工具调用时
                                      INSERT 撞约束，把已存在的那一版（带 rev）作为幂等回执返回，
                                      不算错误、不产生第二版；模型想交真正不同的新版，是新的
                                      动作，走新的工具调用记录（新的 run）
  applied_at                          为空表示已接受、还没切过去（§5.4）；同一 Flow 至多一行为空（部分唯一索引）

flow_runs                             改动
  + current_rev                       当前执行的版本号；0 表示 v1 的存量 Flow
  + auto_repairs                      已用掉的自动恢复次数；恢复新建 Flow 时继承旧值（施工包二）
  + repair_run_id                     当前这次自动恢复的父会话 run，为空表示还没起（施工包二）
  + recovery_of                       恢复新建 Flow 时指向旧 Flow；普通创建为空（施工包二）
  + call_budget_base                  恢复新建 Flow 时继承旧 Flow 已用调用预算；普通创建为 0（施工包二）
  + control_session_id                Flow 会话（施工包二）
  + status 新值 repairing（施工包二）
  driver_owner                        语义改为持有者的 instanceID，不再只写 flow-<pid>
  driver_lease_epoch                  只在 ClaimQueuedFlow 成功时 +1；ResumeFlow 不递增
  last_heartbeat_at                   新 driver 领取时清 NULL，第一条新心跳再写入；v1 保留旧值的做法不再沿用
  script 列                           本文落地后的 Flow 不再写它；详情里的脚本从版本表读当前版

flow_outbox_events                    新表（施工包一建齐；施工包二复用，不改形状）
  event_id                            foe_<ULID>，主键；投递与审计身份，不承担业务防重
  kind                                dispatch / call_finished / control / publish
  flow_id                             所属 Flow，references flow_runs(id) on delete cascade
  rev / call_id / run_id              按 kind 可空；只用于回查 PG 当前事实
  reason                              control 的原因；其他 kind 为空
  published_at                        投递成功才写；NULL = 待立即投递或 relay 补投
  created_at                          登记时间，默认 now()
  索引                                (created_at, event_id) WHERE published_at IS NULL；
                                      (created_at, event_id) WHERE published_at IS NOT NULL；
                                      (flow_id, created_at)
  保留                                未投递不按时长清理；已投递 7 天后删除——由归档清扫**新增**一类
                                      （现有清扫不碰 outbox，见 §4.6.1）；Flow 删除时随外键级联

flow_agent_calls                      改动
  + rev                               这个请求属于哪一版；存量 v1 行为 0
  + group_seq / group_item            扇出组的序号与项的下标；普通调用与存量行为空
  + origin_call_id                    仅 reused 行有值（施工包二）
  + execution_status                  当前 attempt 子 run 的真实终态：complete / error / stopped
  + output_status                     not_requested / valid / invalid，由 Go schema 校验器决定
  + raw_result_text                   当前 attempt 子代理原始最终文本；schema 失败也保留，不据此改机器 ok
  + attempt_count                     已创建的真实子 run 数；首次与重跑都在创建 run 时 +1，每行最多 8
  + result_delivered_at               当前结果发给宿主前持久化的时间；为空是失败可重跑的必要条件
  execution_session_id                一个逻辑调用固定一个 session；重跑不换，所有 attempt 的后台命令同归属
  current_run_id                      只指当前 attempt；旧 attempt 经 runs.session_id 查回，迟到消息不得覆盖当前 run
  result_revision                     每接受一个 attempt 的终态结果 +1；重跑清当前结果时不清这个计数
  + status 新值 reused（施工包二）
  唯一约束                            (flow_id, call_seq) 改为 (flow_id, rev, call_seq)
  - node_key 的部分唯一索引            删除（key 不再全 Flow 唯一，§3.3）
  - created_step_seq、settled_step_seq 与 flow_agent_calls_ready 索引   删除（都指向被删的 flow_steps）

flow_events                           改动
  + rev                               属于哪一版；引擎写的事件记当前版，存量为 0
  + event_no                          宿主事件的序号；引擎写的事件为空。(flow_id, rev, event_no) 部分唯一
  kind 的 CHECK 约束                   取并集：旧值保留（存量历史要能读），新增 §5.6 的六个

flow_steps                            删除
flow_call_attempts                    新表：每场真实子 run 一行（施工包一建，见下）
```

**施工级 DDL（施工包一的可执行真源）。** 字段说明是语义，下面这段是施工形状；开发模型按这段实现，不得另起一套命名。所有语句必须幂等，迁移前后各留结构断言。`flow_call_attempts` 是旧 attempt 的审计正本：`flow_agent_calls` 仍是当前投影，`attempts[]` 与 `flow_call_result(callId, runId=...)` 都从这张表读，不再靠事件猜。

```sql
-- 1) 脚本版本表：内容只增不改；applied_at 表示“已处理”，可为切换或关闭。
CREATE TABLE IF NOT EXISTS flow_script_revisions (
  flow_id text NOT NULL REFERENCES flow_runs(id) ON DELETE CASCADE,
  rev bigint NOT NULL,
  script text NOT NULL,
  source text NOT NULL DEFAULT 'plan' CHECK (source IN ('plan','repair','steer')),
  cause_json text NOT NULL DEFAULT '{}',
  created_by_run_id text NOT NULL,
  applied_at timestamptz,
  created_at timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (flow_id, rev),
  UNIQUE (flow_id, created_by_run_id)
);

-- 2) flow_runs：多版本/恢复/会话列一次性建好；repairing 本包只进词表不启用逻辑。
ALTER TABLE flow_runs ADD COLUMN IF NOT EXISTS current_rev bigint NOT NULL DEFAULT 0;
ALTER TABLE flow_runs ADD COLUMN IF NOT EXISTS auto_repairs integer NOT NULL DEFAULT 0;
ALTER TABLE flow_runs ADD COLUMN IF NOT EXISTS repair_run_id text NOT NULL DEFAULT '';
ALTER TABLE flow_runs ADD COLUMN IF NOT EXISTS recovery_of text NOT NULL DEFAULT '';
ALTER TABLE flow_runs ADD COLUMN IF NOT EXISTS call_budget_base integer NOT NULL DEFAULT 0;
ALTER TABLE flow_runs ADD COLUMN IF NOT EXISTS control_session_id text;
ALTER TABLE flow_runs DROP CONSTRAINT IF EXISTS flow_runs_status_check;
ALTER TABLE flow_runs ADD CONSTRAINT flow_runs_status_check CHECK (status IN
  ('queued','running','pausing','paused','stopping','stopped','needs_review','repairing','failed','succeeded'));
CREATE UNIQUE INDEX IF NOT EXISTS flow_runs_control_session_once
  ON flow_runs(control_session_id) WHERE control_session_id IS NOT NULL;

-- 3) outbox：业务与唤醒登记同事务，event_id 是投递身份不是业务防重。
CREATE TABLE IF NOT EXISTS flow_outbox_events (
  event_id text PRIMARY KEY,
  kind text NOT NULL CHECK (kind IN ('dispatch','call_finished','control','publish')),
  flow_id text NOT NULL REFERENCES flow_runs(id) ON DELETE CASCADE,
  rev bigint NOT NULL DEFAULT 0,
  call_id text NOT NULL DEFAULT '',
  run_id text NOT NULL DEFAULT '',
  reason text NOT NULL DEFAULT '',
  published_at timestamptz,
  created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS flow_outbox_unpublished
  ON flow_outbox_events(created_at, event_id) WHERE published_at IS NULL;
CREATE INDEX IF NOT EXISTS flow_outbox_published_cleanup
  ON flow_outbox_events(created_at, event_id) WHERE published_at IS NOT NULL;
CREATE INDEX IF NOT EXISTS flow_outbox_flow_time ON flow_outbox_events(flow_id, created_at);

-- 4) 调用行：当前投影；唯一身份从 (flow_id, call_seq) 改为 (flow_id, rev, call_seq)。
ALTER TABLE flow_agent_calls ADD COLUMN IF NOT EXISTS rev bigint NOT NULL DEFAULT 0;
ALTER TABLE flow_agent_calls ADD COLUMN IF NOT EXISTS group_seq bigint;
ALTER TABLE flow_agent_calls ADD COLUMN IF NOT EXISTS group_item bigint;
ALTER TABLE flow_agent_calls ADD COLUMN IF NOT EXISTS origin_call_id text;
ALTER TABLE flow_agent_calls ADD COLUMN IF NOT EXISTS execution_status text NOT NULL DEFAULT '';
ALTER TABLE flow_agent_calls ADD COLUMN IF NOT EXISTS output_status text NOT NULL DEFAULT 'not_requested';
ALTER TABLE flow_agent_calls ADD COLUMN IF NOT EXISTS raw_result_text text NOT NULL DEFAULT '';
ALTER TABLE flow_agent_calls ADD COLUMN IF NOT EXISTS attempt_count integer NOT NULL DEFAULT 0;
ALTER TABLE flow_agent_calls ADD COLUMN IF NOT EXISTS result_delivered_at timestamptz;
DROP INDEX IF EXISTS flow_agent_calls_ready;
ALTER TABLE flow_agent_calls DROP COLUMN IF EXISTS created_step_seq;
ALTER TABLE flow_agent_calls DROP COLUMN IF EXISTS settled_step_seq;
ALTER TABLE flow_agent_calls DROP COLUMN IF EXISTS incident_json;
ALTER TABLE flow_agent_calls DROP COLUMN IF EXISTS incident_version;
ALTER TABLE flow_agent_calls DROP COLUMN IF EXISTS stop_requested;
DROP INDEX IF EXISTS flow_agent_calls_key_once;
ALTER TABLE flow_agent_calls DROP CONSTRAINT IF EXISTS flow_agent_calls_flow_id_call_seq_key;
ALTER TABLE flow_agent_calls ADD CONSTRAINT flow_agent_calls_rev_seq_once UNIQUE (flow_id, rev, call_seq);
ALTER TABLE flow_agent_calls DROP CONSTRAINT IF EXISTS flow_agent_calls_status_check;
ALTER TABLE flow_agent_calls ADD CONSTRAINT flow_agent_calls_status_check CHECK (status IN
  ('queued','running','succeeded','failed','outcome_unknown','cancelled','reused'));

-- 5) 每场真实执行一行：结算先写这里，再投影到调用行；旧场不可变。
CREATE TABLE IF NOT EXISTS flow_call_attempts (
  id text PRIMARY KEY,
  flow_id text NOT NULL,
  call_id text NOT NULL REFERENCES flow_agent_calls(id) ON DELETE CASCADE,
  attempt_no integer NOT NULL,
  execution_session_id text NOT NULL,
  run_id text NOT NULL UNIQUE,
  execution_status text NOT NULL DEFAULT '',
  output_status text NOT NULL DEFAULT 'not_requested',
  result text,
  result_revision integer NOT NULL DEFAULT 0,
  raw_result_text text NOT NULL DEFAULT '',
  error_code text NOT NULL DEFAULT '',
  error_message text NOT NULL DEFAULT '',
  started_at timestamptz,
  finished_at timestamptz,
  created_at timestamptz NOT NULL DEFAULT now(),
  updated_at timestamptz NOT NULL DEFAULT now(),
  UNIQUE (flow_id, call_id, attempt_no)
);
CREATE INDEX IF NOT EXISTS flow_call_attempts_call_order
  ON flow_call_attempts(flow_id, call_id, attempt_no);

-- 6) 事件：旧 kind 保留，宿主事件用 (rev,event_no) 去重。
ALTER TABLE flow_events ADD COLUMN IF NOT EXISTS rev bigint NOT NULL DEFAULT 0;
ALTER TABLE flow_events ADD COLUMN IF NOT EXISTS event_no bigint;
ALTER TABLE flow_events DROP CONSTRAINT IF EXISTS flow_events_kind_check;
ALTER TABLE flow_events ADD CONSTRAINT flow_events_kind_check CHECK (kind IN
  ('phase','log','step_accepted','agent_requested','agent_running','agent_result','replayed','resumed',
   'agent_run_continued','incident_opened','incident_resolved','failed','stopped',
   'revision_created','revision_applied','call_reused','repair_started','repair_failed','recovery_decided'));
CREATE UNIQUE INDEX IF NOT EXISTS flow_events_rev_event_no
  ON flow_events(flow_id, rev, event_no) WHERE event_no IS NOT NULL;

-- 7) step 表下线。
DROP TABLE IF EXISTS flow_steps;
```

迁移时只给 `current_run_id IS NOT NULL` 的存量调用回填 attempt；未启动旧调用没有真实执行，不造行。回填 SQL 固定为：

```sql
INSERT INTO flow_call_attempts (
  id, flow_id, call_id, attempt_no, execution_session_id, run_id,
  execution_status, output_status, result, result_revision, raw_result_text,
  error_code, error_message, started_at, finished_at, created_at, updated_at
)
SELECT
  'fca_' || replace(gen_random_uuid()::text, '-', ''),
  c.flow_id, c.id, 1,
  COALESCE(c.execution_session_id, ''), c.current_run_id,
  CASE r.status WHEN 'complete' THEN 'complete'
                WHEN 'error' THEN 'error'
                WHEN 'stopped' THEN 'stopped' ELSE '' END,
  CASE
    WHEN c.error_code IN ('invalid_json','output_schema_invalid','output_schema_mismatch') THEN 'invalid'
    WHEN c.result IS NOT NULL AND c.options_json ~ '"outputSchema"[[:space:]]*:' THEN 'valid'
    ELSE 'not_requested'
  END,
  c.result,
  CASE WHEN c.result IS NOT NULL AND c.result_revision = 0 THEN 1 ELSE c.result_revision END,
  COALESCE(lr.text, ''),
  c.error_code, c.error_message, c.started_at, c.finished_at, now(), now()
FROM flow_agent_calls c
JOIN runs r ON r.id = c.current_run_id
LEFT JOIN LATERAL (
  SELECT e.text FROM runlog_entries e
   WHERE e.run_id = c.current_run_id AND e.role='assistant' AND e.agent IS NULL
   ORDER BY e.seq DESC LIMIT 1
) lr ON true
WHERE c.current_run_id IS NOT NULL
ON CONFLICT DO NOTHING;
```

`raw_result_text` 从该 run 的最后一条 root assistant runlog 恢复；没有最终正文存空串。`output_status` 按错误码与 `options_json` 是否有 `outputSchema` 推导，不用“能恢复多少算多少”。

**存量 v1 Flow 直接清理，不保留、不维护。** 用户 2026-11-25 裁定：旧数据不考虑维护，升级时清掉。迁移与旧副本下线同窗口执行；先停掉仍在跑的旧子 run 与后台命令，再在一个事务里删除 rev 0 Flow 及其内部执行痕迹。父会话、项目文件、用户记忆和普通聊天历史不动。

```sql
CREATE TEMP TABLE old_flows ON COMMIT DROP AS
SELECT id FROM flow_runs WHERE current_rev = 0;

CREATE TEMP TABLE old_flow_runs ON COMMIT DROP AS
SELECT DISTINCT c.current_run_id AS run_id
  FROM flow_agent_calls c JOIN old_flows o ON o.id = c.flow_id
 WHERE c.current_run_id IS NOT NULL;

CREATE TEMP TABLE old_flow_sessions ON COMMIT DROP AS
SELECT DISTINCT c.execution_session_id AS session_id
  FROM flow_agent_calls c JOIN old_flows o ON o.id = c.flow_id
 WHERE c.execution_session_id IS NOT NULL;

DELETE FROM background_jobs
 WHERE source_session_id IN (SELECT session_id FROM old_flow_sessions)
    OR source_run_id IN (SELECT run_id FROM old_flow_runs);
DELETE FROM run_tasks          WHERE run_id IN (SELECT run_id FROM old_flow_runs);
DELETE FROM run_questions      WHERE run_id IN (SELECT run_id FROM old_flow_runs);
DELETE FROM run_journal        WHERE run_id IN (SELECT run_id FROM old_flow_runs);
DELETE FROM run_model_messages WHERE run_id IN (SELECT run_id FROM old_flow_runs);
DELETE FROM runlog_entries     WHERE run_id IN (SELECT run_id FROM old_flow_runs);
DELETE FROM runs
 WHERE id IN (SELECT run_id FROM old_flow_runs)
    OR session_id IN (SELECT session_id FROM old_flow_sessions);
DELETE FROM sessions
 WHERE id IN (SELECT session_id FROM old_flow_sessions) AND kind = 'flow_agent';
DELETE FROM agent_notifications WHERE flow_id IN (SELECT id FROM old_flows);
DELETE FROM flow_runs WHERE id IN (SELECT id FROM old_flows);
-- flow_script_revisions / flow_agent_calls / flow_call_attempts /
-- flow_events / flow_outbox_events / flow_steps 随外键级联删除。
DROP TABLE IF EXISTS flow_steps;
```

`ClaimQueuedFlow`、调用结算与恢复查询仍统一加 `current_rev > 0` 防线；即使清理漏了一行，也不会执行 rev 0。新状态 `repairing` 加入父会话与项目的删除保护，尤其在恢复 run 尚未创建、普通活 run 检查还帮不上忙的窗口。

**两个施工包怎么分这些表结构。** 施工包一把执行/调度所需的 `flow_*` 表结构一次建齐并按上面 DDL 施工，包括包二才会启用的 `origin_call_id`、`reused`、`auto_repairs`、`repair_run_id`、`recovery_of`、`call_budget_base`、`control_session_id`、`status='repairing'`；包一只让这些字段/状态处于可用但不启业务逻辑的状态。唯一例外是包二新增的确认动作表 `flow_confirm_actions`，属确认协议，不由包一建。理由是唯一约束 `(flow_id, call_seq)` 改成 `(flow_id, rev, call_seq)`、step 列删除与 `flow_call_attempts` 回填都是一次改存量的迁移，拆到两个包就要做两遍；而施工包一的详情页、创建、结算、暂停/停止与发布都已经需要这些表和 outbox。施工包二**不再改任何既有 `flow_*` 唯一约束、列或索引**；只新增 `sessions.parent_session_id`（含 `kind='flow'` 词表）、`run_questions` 的确认 kind 与新表 `flow_confirm_actions`，并启用包一已建好的多版本/恢复/复用逻辑；修订、恢复与 Flow 会话控制复用 `dispatch/control`，不新增 MQ kind。

### 5.2 不重跑的规则：复用上一版的结果

用一句话说：**新版本从头执行。只要它还没有真实跑过任何调用，它发出的每个请求都拿去和上一版比——普通调用比同序号的那一次，扇出组逐项比提示词——内容一样就直接用旧结果。**

先看扇出组为什么要逐项比，而不是只比前缀。12 个主题的调研，第 1 个调用列出主题，第 2 到 13 个调用是同一个 `map_agent` 里的 12 项，并发 4。跑到一半用户说「第 3 个主题换成 X」。只比前缀的话，第 4 项对不上（提示词变了），从它往后全部重跑——已经做完的项和排队中的项都作废，§1 病灶三只解决了一半。逐项比，就只有第 3 项和上一版没做完的项要跑。

逐项比为什么安全：同一个 `map_agent` 里的各项是并发执行的，脚本没有任何办法让某一项用到另一项的结果，所以「各项互不依赖」是脚本本来就得遵守的前提。换掉一项，不影响其余项旧结果的有效性。普通调用不具备这个性质——第 5 个调用的提示词可能是用第 4 个调用的结果拼出来的——所以普通调用只认同序号，并且一旦本版真实跑过调用，后面一律不再复用。

严格的定义。设第 R 版（R ≥ 2），宿主发来的请求按序号 `s` 排列，每个请求带 `group`（普通 `agent()` 为空，`map_agent` 的项为该组在本次执行里的序号）。引擎逐个请求判断是否落一行 `reused`。下面两个条件都成立才是 `reused`，否则是真实调用：

1. **本版到此刻没有真实执行过别的调用。** 本版已有的调用行里，不存在「状态不是 `reused`、且 `group` 与本请求不同」的行。同一个扇出组里前面的项已经是真实调用，不算。
2. **上一版（R−1）里有可用的旧行。**
   - 普通 `agent()`：上一版同序号的行存在，agent、prompt、schema 相同，状态是 `succeeded` 或 `reused`。
   - `map_agent` 第 g 组的一项：上一版第 g 组存在（该组第一行的 agent、schema 与本组相同），且该组里有一行**还没被本组匹配过**、prompt 相同、状态是 `succeeded` 或 `reused`。

只复用机器标记 `ok=True` 的成功结果。上一版里失败的调用，在新版本里再次发出时才重新执行（花预算）。`executionStatus="complete"` 但 `outputStatus="invalid"` 的调用仍不是成功结果；它的 `resultText` 可以交给恢复模型阅读，却不能被当成成功缓存。

复用行写 `origin_call_id`，**永远存最初真实执行它的那一行的主键**（沿 `reused` 链找到不是 `reused` 的那一行），结果从那一行读，自己不起子代理。`reused` 行没有真实执行，`attempt_count=0`、`attempts[]` 为空；插入时自己的 `result_revision=1`，同版恢复只重发这个结果，不重复递增。新版结果对象里，`callId` 是第 R 版新插的复用行自己的主键，`originCallId` 与数据库列一样指向最初真实执行行；第 3 版复用第 2 版的复用行时，它仍指向第 1 版，不改指第 2 版。页面拿 `originCallId` 在 calls[] 里找到旧行，标「最初执行于第 N 版」，不把它误写成「直接从第 R−1 版复用」。脚本不能用 `callId` 或 `originCallId` 请求复用，它们只是可追溯的展示与日志字段。

走一遍「修到通过为止」（全是普通调用，按序号比）：

| seq | 第 1 版发出的调用 | 结果 | 第 2 版发出的调用 | 引擎的处理 |
|---|---|---|---|---|
| 1 | coder「跑检查」 | 成功 | 相同 | 复用 |
| 2–5 | coder「修 a.go」等 4 个 | 成功 | 相同 | 复用 |
| — | 脚本第 14 行下标越界，终止 | | | |
| 6 | （没发出） | | researcher「汇总」 | 真实调用 |

走一遍「12 个主题换第 3 个」（扇出组逐项比）：

| seq | 第 1 版 | 第 2 版 | 引擎的处理 |
|---|---|---|---|
| 1 | researcher「列出 12 个主题」，成功 | 相同 | 复用 |
| 2–13 | `map_agent` 12 项。第 1–4 项成功，第 5–8 项在途，第 9–12 项排队 | 第 3 项的提示词变了，其余 11 项相同 | 切换前在途的第 5–8 项跑完并存好结果（§5.4）。第 1、2、4–8 项复用；第 3 项与上一版没做完的第 9–12 项真实调用 |
| 14 | （没发出） | researcher「汇总」 | 真实调用（本版已经真实跑过调用，不再复用） |

**为什么普通调用不「哪里相同就复用哪里」。** 设第 1 版是「写模块 X」然后「审查模块 X」。用户改成「X 改用 gRPC」：「写模块 X」的提示词变了，是真实调用；「审查模块 X」的提示词一个字没变，如果按内容复用，拿到的就是对旧 X 的审查。提示词相同的调用，结果仍可能依赖前面调用的产物。只认同序号、且要求前面全是复用，就排除了这种情况。

**预算分成逻辑调用数与真实执行数，不能混叫一个 64。** 逻辑调用预算是 `attempt_count > 0` 的调用行（`reused` 行、从未启动就被取消的行都不算）跨所有版本累计不超过 64；自动恢复和用户改方向都不重置它。一个 Flow 的**有效已用数**定义为 `call_budget_base + COUNT(flow_agent_calls WHERE attempt_count > 0)`；`call_budget_base` 是祖先 Flow 传下来的基数，本 Flow 自己的真实执行行另算。另一个上限是**每个逻辑调用最多 8 场真实子 run**（沿用 v1 每调用恢复次数的数量级）：同版显式继续重跑不新增调用行，所以不消耗 64 的逻辑预算，但创建每场 run 都使 `attempt_count + 1`，到 8 即以 `resume_exhausted` 失败。于是单 Flow 的真实执行也有上限：64 个逻辑调用 × 每个 8 场，租户既有 token 与并发限制照常另算。

### 5.3 失败后的恢复 ReAct

这里恢复的**不一定是脚本**。引擎不自动重试任何已失败的子代理，而是把失败原因、调用身份和原始结果交给**父会话**里的一场恢复 run，由主 ReAct 综合判断下一步。可以进入恢复的包括：脚本运行期错误、调用请求被引擎拒绝、默认 `agent()` 的子代理业务失败、`strict=True` 组失败、计算步数 / CPU / 内存超限。非 strict 的 `map_agent` 项失败已经交给脚本处理，只有脚本随后也失败时才进入本节。§5.5 列出的类别不进入自动恢复。

**恢复过程：**

1. 脚本以 `thrown` 或 `resource` 结束（含引擎发出的 `abort`），或默认 `agent()` 因子代理业务失败而结束。引擎在一个事务里写 `failed` 事件，再按 §5.5 判断：可恢复且 `auto_repairs < 2` 时置 `repairing` 并登记 outbox `control{reason:"repair"}`；否则置 `failed` 并发终态通知。这里的 `auto_repairs` 是**已经创建的恢复 run 数**，不是改脚本次数。
2. 各副本收到 `control{reason:"repair"}` 后做定向检查；30 秒对账执行同一函数：看到 `repairing` 且 `repair_run_id` 为空的 Flow，如果**父会话**有活 run，这一轮跳过，等待父会话 `EndRun` 产生的新提示或下次对账；否则在同一事务里于父会话创建恢复 run、写 `repair_run_id`，并把 `auto_repairs + 1`。恢复 run 由引擎发起，不需要用户先说话。它使用父会话主 Agent 的完整普通工具面（Todo、文件、bash 等），另加 `flow_overview / flow_calls / flow_script / flow_history / flow_call_result / flow_submit_revision / flow_finish_recovery` 与恢复专用的 `start_flow`。它拿到：
   - 目标、当前版本号、错误原文；完整旧脚本通过 `flow_script` 按需读取，不把 64 KiB 脚本硬塞进首条提示词；
   - 全部调用的 `callId`、`originCallId`、版本、序号、组、子代理、`key`、`label`、机器 `ok`、`executionStatus`、`outputStatus`、错误码和结果开头 500 字符；`strict_group_failed` 另给 `failedCallIds`；
   - §5.2 的复用规则，以及「`resultText` 只是判断材料，不是成功证明」。需要看完整原始输出时，用 `flow_call_result(callId, runId=None)` 读取全文、schema 错误和执行／输出状态。
3. 恢复模型从下表选一条路。引擎只执行选择，不替它判断文本里的 `success` 是否可信：

| 恢复模型的选择 | 引擎做什么 | 旧 Flow 与预算 |
|---|---|---|
| **改当前 Flow 脚本** | `flow_submit_revision` 做 §3.4 检查；通过后插入 `source=repair` 的新版、切 `current_rev`、清空 `repair_run_id`、状态置 `queued`，恢复 run 结束 | 旧 Flow 继续；`ok=True` 的旧调用按 §5.2 复用，失败调用只有新版再次发出时才执行。预算不重置 |
| **普通模式修复** | 调 `flow_finish_recovery(mode="normal", note)`：旧 Flow 置 `failed`、清空 `repair_run_id`、写 `recovery_decided`；随后恢复 run 在父会话继续用 Todo、文件、bash 等普通工具 | 这是自动纠错路径之一，不要求用户确认；旧 Flow 保持失败，不把普通模式的结果冒充成它成功 |
| **新建 Flow** | 调恢复专用 `start_flow(..., recoveryOf=oldFlowId, note=...)`；同一事务锁旧 Flow，把它置 `failed`、清空 `repair_run_id`、写 `recovery_decided`，按公式计算并写入新 Flow 的 `call_budget_base`，创建并排队新 Flow | 这是自动纠错路径之一，不要求用户确认；新 Flow 有新 `flowId` 与控制会话，**不继承旧成功缓存**；想复用旧结果应选改当前脚本。`auto_repairs` 原值继承；预算继承公式为 `新.call_budget_base = 旧.call_budget_base + COUNT(旧调用行 WHERE attempt_count > 0)` |
| **问用户** | 用现有 `ask_user` 挂起恢复 run | 旧 Flow 保持 `repairing`、不发通知；用户回答后再选上面一条路 |
| **不再修** | 调 `flow_finish_recovery(mode="none", note)`，恢复 run 说明原因后结束 | 旧 Flow 置 `failed`、写 `recovery_decided`，按版本只通知一次 |

   恢复模型必须在这五条路径里**显式选择一条**，引擎不替它默认：改当前脚本、普通模式、新建 Flow、问用户、不再修。选择「普通模式」、「新建 Flow」或「不再修」之前，必须把判断写进非空 `note`：哪些调用机器上成功、哪些只是文本声称成功、准备怎么避免重复副作用；空 note 直接拒绝。这里的普通模式/新建 Flow 属于 **Flow 出错后的自动纠错**，不要求用户确认。只有 §5.4 的**用户主动改方向**才需要确认卡，而且确认目的不是“审批模型自动纠错”，而是对齐用户意图、让用户补充或纠正资料。恢复专用 `start_flow` 的签名固定为 `start_flow(goal, script, args, allowAgents, recoveryOf, note)`，普通规划 run 传 `recoveryOf` 一律拒绝。恢复模型再次执行子代理时都是**显式选择的新动作**，生成新的 `callId` 并计逻辑调用预算；引擎没有隐式重试。用户点「继续」触发的同逻辑调用重跑是另一条路径：沿用 `callId`，不消耗 64 的逻辑行预算，但按 §4.3 增加 `attempt_count`。
4. 改当前脚本成功入队后，同事务登记 outbox `dispatch`，Redpanda 提示各副本领取旧 Flow，获胜者起新宿主执行新版，按 §5.2 复用。新建 Flow 则走自己的规划、执行与交付链。恢复 run 的 `EndRun` 也登记 `control{reason:"repair_run_end"}`，用于发现「恢复 run 已结束但 Flow 仍 `repairing`」的未完成收尾；对账补偿同一检查。

**没它会怎样**：就是 §1 病灶二的第二个场景——第 14 行一处下标错误，让已经跑完的 5 个子代理作废，用户手动重发；以及 schema 失败时，明明文本和文件能证明工作已完成，却只能机械地再跑一遍。

**恢复不成**：恢复 run 被用户停止、模型不可用、连续三次交不出合法脚本、崩溃后无法续跑，或恢复次数用完，旧 Flow 置 `failed` 并只通知一次（写 `repair_failed`）。用户仍然可以在 Flow 会话里改方向（§5.4，不计入恢复 run 次数）。

**恢复 run 和用户对话撞车。** 一个会话同时只有一个活 run（§6.5），恢复 run 占用的是父会话这个位置：父会话忙时恢复排队。`repairing` 期间的常规控制仍是只读：`flow_pause/flow_resume/flow_submit_revision` 409，可查看状态、脚本、调用与历史。唯一例外是 **`flow_stop` 且 `repair_run_id` 为空**：这是“取消本次自动恢复”的明确入口，同一事务把旧 Flow 置 `failed`、写 `recovery_decided {decision:"cancelled", note:"用户在恢复 run 创建前取消"}`，并按当前版本只发一次失败通知；`auto_repairs` 不增加，因为恢复 run 从未创建。恢复 run 已创建后，`flow_stop` 仍 409，用户去父会话停止恢复 run（恢复 run 被停止会触发 §5.3 的恢复失败边界）。等恢复 run 结束再改方向，避免恢复决定与用户改方向竞争。

### 5.4 用户改方向

用户在 Flow 会话里提出新方向。用户主动改方向必须按这个顺序执行：

```text
先跟用户对齐意图
→ 等当前在途调用跑完
→ 再生成新版本脚本
→ 直接应用/排队新版本
```

**第一阶段：对齐意图，不动 Flow。**

1. 会话模型读取 `flow_overview` 和 `flow_script`，先复述它对用户意图的理解，列出不确定点和需要补充的资料，并用现有 `ask_user` 挂起。此时**不写新版本、不插版本行、不改 Flow 状态**。
2. 用户确认、补充或纠正。若用户纠正，模型继续问，直到双方对“要改什么、哪些保留、哪些重跑”达成一致。

**第二阶段：等当前版安静，仍不生成脚本。**

3. 意图对齐后，模型调用新工具 `flow_wait_revision_window(intent)`。工具校验 Flow 状态：`running` 的置 `pausing`，停止旧宿主继续发新调用，然后等待当前版没有 `running/outcome_unknown` 调用且宿主已退出。等待期间**仍然不生成脚本**；例如第 5–8 个主题继续跑完，结果落库。
4. 安静后工具返回当前版结果摘要。若等待中出现 `outcome_unknown`、Flow 进入终态/恢复/停止，工具返回冲突；模型告诉用户先处理当前 Flow。已经对齐的意图留在会话上下文里，用户处理完可以继续按该意图改方向，不必重新解释。

**第三阶段：生成并提交脚本。**

5. 模型基于“已对齐意图 + 刚刚落定的在途结果”写出新脚本，调用 `flow_submit_revision(script, note)`。工具做 §3.4 检查并计算两版差异，但**不再弹脚本确认卡**——用户确认已经在第一阶段完成。
6. `flow_submit_revision` 在同一事务按状态表应用新版：`paused/failed` 立即切换并排队；`stopped` 立即切换但保持 stopped；旧版未开始的 `queued` 行置 `cancelled`；写 `revision_created/applied`；登记 `dispatch`。新宿主执行新版，按 §5.2 复用刚落定和之前成功的结果。

这样设计的原因是：新脚本应当吸收在途调用的最终结果。
如果一开始就先写脚本，再等 5–8 跑完，脚本可能基于“第 5–8 还没结果”的旧现场写成；等它们落库后，新脚本可能已经过时。先对齐意图、再等安静、最后生成脚本，脚本才是在正确的现场上生成的。

### 5.5 不进入自动恢复的类别

默认 `agent()` 的子代理业务失败（包括 `output_schema_mismatch`）与 `strict_group_failed` 都可以进入 §5.3 的恢复 ReAct；这里的「恢复」不等于重试，恢复模型可以只读原始文本和普通现场后选择不再执行任何子代理。非 strict 的 `map_agent` 项失败不直接触发恢复，因为脚本已经收到逐项结果并可以继续决策。

| 类别 | 例子 | 为什么不自动恢复 | 怎么收场 |
|---|---|---|---|
| 未知副作用（崩溃窗口） | 调用行 `outcome_unknown`，Flow 读作 `interrupted`（§4.5） | 没人看过现场就自动再执行一遍副作用存疑的调用，错了没有兜底；重跑必须由用户点继续触发 | 用户显式继续，`outcome_unknown` 行按 §4.3 重跑（2026-11-25 拍板，§2.4 第 31 条） |
| 用户停止、暂停 | `stopped`、`paused` | 停止后不能被任何流程复活 | 用户显式继续 |
| 宿主或引擎故障 | 宿主起不来、协议错误、PG 写失败、driver 租约丢失 | 不是脚本或业务结果的错 | 走现有恢复路径 |
| 预算用尽 | 已有 64 个真实执行过的逻辑调用行，或某一行 `attempt_count` 已到 8 | 恢复或新建都不能重置逻辑预算；同版重跑受每行 attempt 上限约束 | `failed`；逻辑行满告知已用 64 次，单行满回 `resume_exhausted` |
| 完成时后台命令未收口（兜底） | `flowFinishAllowed` 回 `background_jobs_running/background_job_interrupted`；正常路径下 §4.5a 已保证子 run 结束时命令全终态，这类失败只意味着收尾检查或唤醒链出了实现缺陷 | 命令是外部进程事实，改脚本不能替它收口，恢复模型也没有可靠动作 | Flow `failed` 但不创建恢复 run；用户等命令终态/停止后改方向出新版，成功调用复用并通过检查；触发即应排查 §4.5a 为何漏拦 |
| 重放不一致 | `replay_mismatch` | 是程序的缺陷，改脚本或普通修复都不能抹掉 | `failed`，保留历史供诊断 |

「调用请求被引擎拒绝」（prompt 超长、schema 编译不过、子代理不在名单里、`concurrency` 越界）和「子代理业务失败」仍是两类输入：前者通常要改脚本，后者更需要先读 `resultText` 与现场再决定。§3.4 的开跑前检查已经把前一类里能静态看出来的部分拦在了创建之前，剩下的是参数里带了变量、要到运行期才知道的那部分。

`strict_group_failed` 只是进入恢复 ReAct 的一种触发方式，不再强制生成下一版脚本。恢复模型必须看到 `failedCallIds` 和各项原始错误；它可以改当前脚本、普通修复、新建 Flow、问用户或放弃。成功项仍按 §5.2 复用，失败项只有在新版再次发出时才重新执行，64 次预算与两次恢复上限都不重置。

### 5.6 状态与事件的增减

Flow 状态新增 `repairing`；派生的 `interrupted`、`unresponsive` 不变。`repairing` 不持有 driver 租约。

执行历史（`flow_events.kind`）：不再产生 `step_accepted`、`replayed`、`incident_opened`、`incident_resolved`（约束里的旧值保留，存量 Flow 的历史照常可读）；新增 `revision_created {rev, source, cause}`、`revision_applied {rev}`、`call_reused {rev, callSeq, originCallId}`、`repair_started {attempt}`、`repair_failed {reason}`、`recovery_decided {decision, note, newFlowId?}`。`strict_group_failed` 复用现有 `failed` 事件，payload 带 `group` 与 `failedCallIds`，不另增 kind。页面上的历史默认显示当前版，可以切到旧版。

## 6. Flow 会话

### 6.1 它解决什么

§1 病灶三。链路：用户在父会话点 Flow 卡 → 打开 Flow 会话 → 输入一句话 → 会话里的模型调用 Flow 的操作或提交新版本 → 页面显示结果。上游是父会话里的 Flow 卡，下游是现有的 Flow 接口（暂停、继续、停止、版本）。

它确实是一个挂在父会话下的子会话，但不是“让父 Agent 同时管很多任务的通用多任务聊天”。父会话只负责两件事：留下 Flow 卡、接收最终交付；找 Flow 不靠父 Agent 回忆任务，而靠 Flow 卡和工作区 Flow 列表直达。Flow 会话是这张 Flow 卡的专属控制室，只处理这个 Flow 的状态、脚本、版本和处理项。

### 6.2 数据与归属

- `sessions` 新增一列 `parent_session_id`（可空；普通聊天为空），新增一种 `kind = 'flow'`。`flow_runs.control_session_id` 由施工包一建好并唯一；一个 Flow 对应一个会话。
- 新 Flow 的会话在 `start_flow` 的同一个事务里创建，标题取目标的前一段。租户、用户、项目继承父会话。
- 新 Flow 的控制会话只在 `start_flow` 创建；由于包一升级时已清掉全部旧 v1 Flow，不存在“给旧 Flow 懒建会话”的迁移路径。
- 会话列表本来就只列 `kind = 'chat'`（`session_access.go:79`），所以它不会出现在侧栏的聊天树里；入口是父会话的 Flow 卡和工作区的 Flow 列表。
- 父会话或项目被删，Flow 会话随之软删：项目删除沿用 workspace 级联；单场父会话删除时在同事务软删 `parent_session_id=该会话` 的 Flow 会话。通用 `DELETE /api/sessions/:id` 命中 `kind='flow'` 一律 409 `120103`，Flow 会话不能单独删除。可见性也分开：父会话删除后，Flow 创建者仍可读 Flow 详情/历史；依赖来源会话可见性的其他成员仍 404，Flow 会话本身已删、不能输入。

### 6.3 会话里的模型做什么、不做什么

会话里的每条消息是一个普通 run（复用现有的 run 创建与帧流），装配的是一份专用系统指令和一组 Flow 工具。工具在服务端调用的是与 HTTP 端点相同的存储函数，权限、状态机、版本冲突检查全部照旧。模型用的是租户默认配置，和普通聊天一样。

| 类别 | 工具 | 说明 |
|---|---|---|
| 只读 | `flow_overview`、`flow_calls`、`flow_script`、`flow_history`、`flow_call_result(callId, runId=None)` | 回答「现在卡在哪、花了多少调用、脚本长什么样」；按 `callId` 回读完整 `resultText`、schema 错误、`executionStatus` 与 `outputStatus` |
| 控制 | `flow_pause`、`flow_resume` | 同端点。用户在 Flow 会话里说「继续」，模型调用的就是详情页那个按钮背后的同一个接口；按钮本身保留 |
| 控制，需确认 | `flow_stop` | 工具内先发一个确认问题，人点了才执行 |
| 改方向，先对齐再等安静 | `flow_wait_revision_window(intent)` | 用户主动改方向且意图已对齐后调用；置 `pausing` 并等待当前版无 `running/outcome_unknown` 后返回结果摘要，不生成脚本 |
| 改方向，生成并应用脚本 | `flow_submit_revision(script, note)` | 只能在 `flow_wait_revision_window` 返回安静窗口后调用；做 §3.4 检查并直接插入/应用 `source=steer` 新版。恢复 run 里提交的版本直接生效（§5.3） |

`repairing` 期间 `flow_pause/flow_resume/flow_submit_revision` 一律 409；唯一放行的是 `flow_stop` 且 `repair_run_id` 为空，语义为“取消本次自动恢复”（§5.3）。写权限沿用现有 Flow HTTP 的 member 口径，不收窄成 owner/admin。三条不能交给模型的：

1. **不可逆的操作**。停止、切换脚本版本，都要人点确认。
2. **讨论任务内容**。它是 Flow 的控制台，不是任务助手；想聊调研内容，回父会话或看发布出的文件。
3. **脚本向人提问**。本期不做（§6.6）。

「需确认」的实现已经钉死，开发模型不得再发明协议：

- `run_questions.kind` 新增常量 **`flow_confirm`**，但只用于**停止确认**。`Args` 为 `{"action":"flow_stop","flowId":"fl_…","actionId":"fcm_…","summary":"…"}`；完整动作身份存在包二新增的 `flow_confirm_actions` 行，按 `question_id` 一对一。
- 停止工具提出确认时，在同一事务写 `flow_confirm_actions` 与 `run_questions`；**Flow 不变**。回答端点收到 `flow_confirm` 后，在同一笔 PG 事务里完成：AnswerQuestion CAS → 读 action → approve/cancel → 执行或取消停止 → 写 answer/结果 → 标 action 已消费。CAS、动作与答案一起提交；**崩溃发生在提交前则全部回滚，问题仍 pending，可以再次确认**，不存在“已批准未执行”的持久窗口。停止动作必须提供事务内可回滚的 `Tx` 版本。状态已不允许 approve 时，同一事务只把答案写成“状态已变化，未执行”，不补写 Flow。
- decision 只允许 `approve/cancel`，空串按 `approve`；已答冲突 409 `115101`、过期 409 `115102`。续跑只把已写好的 answer 注入成 tool_result，工具不得再执行动作。
- 用户主动改方向**不再使用 `flow_confirm`**：意图对齐用普通 `ask_user` 完成；脚本在安全窗口之后由 `flow_submit_revision` 直接生成并应用。前端只需停止确认卡，不再渲染改方向确认卡。

### 6.4 一次改方向的完整过程

1. 12 个主题的调研，第 1–4 个已完成，第 5–8 个在跑。用户打开 Flow 会话，输入「第 3 个主题换成 X，其余继续」。
2. 会话模型先调用 `flow_overview` 和 `flow_script`，复述自己的理解：「只改第 3 个主题的生成逻辑，其他主题和已完成结果保留；需要确认 X 的口径」。它用现有 `ask_user` 跟用户对齐，用户补充「X 指海外年轻用户」。**此阶段没有新脚本，Flow 照常在跑。**
3. 对齐完成后，模型调用 `flow_wait_revision_window(intent)`。工具把 Flow 置 `pausing`，旧脚本停止发新调用；第 5–8 个在途调研继续跑完，结果落库。工具在等到当前版没有 `running/outcome_unknown` 后返回结果摘要。
4. 这时模型才读取刚落定的第 5–8 个结果，生成第 2 版脚本，并调用 `flow_submit_revision(script, note)`。工具做开跑前检查、计算差异、插入 `source=steer` 的第 2 版并立即切换；旧版还没开始的第 9–12 项置 `cancelled`，Flow 置 `queued` 并登记 `dispatch`。
5. 各副本收到 `dispatch`，只有一个领取成功；新宿主执行第 2 版：第 1、2、4–8 项复用旧结果，第 3 项按用户补充的新口径重新执行，第 9–12 项和汇总继续。

如果用户在第 2 步取消，Flow 没有任何变化。
如果等待期间用户停止 Flow，`flow_wait_revision_window` 返回冲突，模型告诉用户改方向已取消；已对齐的意图仍在会话记录里，但不会再自动生效。

### 6.5 与父会话、通知、并发、权限的关系

- **交付业务语义不变**：Flow 到终态时，父会话仍然收到 v1 的那一条交付消息和 doc/89 的文件链接；交付文案里加一句指向 Flow 会话的提示（`agent_task_delivery.go` 的模板）。`agent_notifications` 仍是交付正本，但 Flow 通知的发现改由同事务 outbox `control{reason:"delivery"}` + Redpanda 触发，不再依赖 `tk:agent-task-wake`。Flow 会话的时间线里能看到同样的结果。
- **每次进入终态各通知一次。** v1 在 `failed` 和 `succeeded` 时各发一条 `flow_finished`，`stopped` 不发。有了版本之后，一个 Flow 可能先 `failed`、被用户改方向后再 `succeeded`，父会话就收到两条：一条失败、一条成功（成功的带文件链接）。`repairing` 期间不发通知，所以自动恢复不产生多余的失败通知。
- **通知的去重键要带版本号。** v1 的 `flow_finished` 通知用 `flow_finished:<flowId>` 做去重键，表上这一列唯一，冲突时静默不插入（`agent_task_scheduler.go:245` 的 `ON CONFLICT (dedup_key) DO NOTHING`）。v1 一个 Flow 只进一次终态，这样没问题；有了版本，先 `failed` 后 `succeeded` 的第二条会被悄悄丢掉，父会话永远等不到成功的那条交付和文件链接。所以去重键改成 `flow_finished:<flowId>:<rev>`——每个版本最多进一次 `failed` 或 `succeeded`。
- **时间线的构成**：Flow 的执行历史（`flow_events`）和会话里的消息按时间并排显示。状态变化（「第 1 版在第 14 行出错，正在父会话评估恢复方式」）直接来自执行历史，不另存一份，也不为它起模型。
- **并发**：一个会话同时只有一个活 run，靠现有的 `AcquireRun`（`server.go:597`；第二个请求回 409 112101）。Flow 本体由 driver 执行，不占会话的 run，两者互不阻塞。恢复 run 是一场普通的 run，同样占这个位置（§5.3）。
- **权限**：沿用 v1 Flow HTTP 写面（member 可写，见 `flow_api.go` 注册处的 `member` 中间件），不收窄成 owner/admin；viewer 角色只装配只读工具，与 v1 手工验收 M11 一致。跨租户仍 404 同形。
- **父会话主 Agent 只参与恢复**：普通父会话仍不能随意创建 Flow 或替用户改方向（doc/85 规矩）；唯一例外是 §5.3 由引擎创建的恢复 run。它装配完整普通工具与恢复专用 Flow 工具，可以普通修复、改当前脚本或新建带 `recoveryOf` 的 Flow。Flow 会话仍是控制台，不承接普通任务修复。

### 6.6 本期不做：脚本主动向人提问

给脚本加一个阻塞的 `ask(question)`，问题出现在 Flow 会话里，用户回答后脚本继续——这会改掉 doc/85 §3.2「需要澄清时结束 Flow」的规矩，并牵涉问题的持久化与回放，单独立方案。Flow 会话的数据与页面先把入口留出来。

## 7. 持久模型小结

| 表 | 变化 |
|---|---|
| `flow_runs` | 增 `current_rev`、`auto_repairs`、`repair_run_id`、`recovery_of`、`call_budget_base`、`control_session_id`；`status` 增 `repairing`；`driver_owner` 改为实例 ID，领取时清旧心跳 |
| `flow_outbox_events` | 新表；业务与唤醒登记同事务，`published_at` 驱动至少一次投递；消息种类见 §4.6 |
| `flow_script_revisions` | 新表；版本插入与切换同事务，无待应用版本语义 |
| `flow_agent_calls` | 增 `rev`、`group_seq`、`group_item`、`origin_call_id`、`execution_status`、`output_status`、`raw_result_text`、`attempt_count`、`result_delivered_at`；`execution_session_id` 在 attempt 间固定，`current_run_id` 只指当前场，`result_revision` 单调递增；`status` 增 `reused`；唯一约束改为 `(flow_id, rev, call_seq)`；删 `node_key` 唯一索引、`created_step_seq`、`settled_step_seq`、`incident_json`、`incident_version`、`stop_requested` |
| `flow_call_attempts` | 新表；每场真实执行一行，存该场 execution/output 状态、结果、原文、错误与起止时间；`calls[].attempts[]` 与按 `runId` 回读旧结果以它为正本 |
| `flow_events` | 增 `rev`、`event_no`，部分唯一 `(flow_id, rev, event_no)`；kind 词表见 §5.6 |
| `flow_steps` | 删除 |
| `sessions` | 增 `parent_session_id`；`kind` 增 `flow`；子会话索引见包二 DDL |
| `run_questions` | `kind` 增 `flow_confirm` |
| `flow_confirm_actions` | 包二新表；按 `question_id` 一对一保存停止确认动作与消费时间，供答案端点同事务执行 |
| `agent_notifications` | 结构不变（v1 的 `flow_id` 列与 `flow_finished`）；`flow_finished` 的去重键带上版本号（§6.5） |
| `runs` | `status` 增 `waiting_jobs`（gorm 文本列，无 CHECK，不需改约束）；新增 `parked_at` 列（停靠时刻，NULL = 未停靠）；只影响 flow_agent 子 run，主 session 不写这个状态（§4.5a） |
| `flow_outbox_events`（kind） | 词表增 `job_terminal`；表形状不变（§4.5a、§4.6） |

迁移：存量 v1 Flow 的 `current_rev` 为 0，升级时按 §5.1 的清理 SQL 删除，不保留、不维护、不提供只读详情；调度查询仍排除 rev 0。新状态 `repairing` 挡父会话与项目删除。

## 8. API 与页面

施工包先用 curl 钉死字节，再抄进 `expected.json`、`19v6-04` 与 `contract_test.go`。本文只列增减：

```text
GET  /api/flows/:id                      script 改为当前版；增 currentRev、autoRepairs、recoveryOf、callBudgetBase、controlSessionId、
                                        revisions[]{rev, source, cause{}, createdByRunId, createdAt, appliedAt}
GET  /api/flows/:id/revisions/:rev/script 读某一版的脚本
GET  /api/flows/:id/steps                下线
calls[]                                 callId（fc_ 行主键）、callSeq 沿用 v1 字节不动；既有字段与键序不改，新字段按
                                        rev、group、groupItem、originCallId、executionStatus、outputStatus、resultText、
                                        attemptCount、resultDeliveredAt、resultRevision、attempts[] 的顺序追加；
                                        attempts[]{runId,attempt,executionStatus,outputStatus,resultRevision,errorCode,startedAt,finishedAt}
                                        从 flow_call_attempts 读，不从事件猜；status 增 reused
history[]                               默认当前版，可按 rev 取；kind 词表见 §5.6
pause / resume / stop / republish / list         不变；resolve（处理项处理）随 §4.3 退役
```

**响应键序与空值也按施工口径执行**：既有 `data`/`calls[]` 字段保持 v1 顺序，新增字段只在末尾按上面顺序追加；可空对象没有值时是 JSON `null`，数组没有项时是 `[]`，字符串不用 `"null"`。详情当前版样例（省略既有字段，省略号只表示位置，不是响应内容）：

```json
{"script":"…","currentRev":1,"autoRepairs":0,"recoveryOf":"","callBudgetBase":0,
 "controlSessionId":null,"revisions":[{"rev":1,"source":"plan","cause":{},
 "createdByRunId":"r_…","createdAt":"…","appliedAt":"…"}]}
```

调用项新增样例：`{"rev":1,"group":0,"groupItem":0,"originCallId":null,"executionStatus":"complete","outputStatus":"valid","resultText":null,"attemptCount":1,"resultDeliveredAt":"…","resultRevision":1,"attempts":[{"runId":"r_…","attempt":1,"executionStatus":"complete","outputStatus":"valid","resultRevision":1,"errorCode":"","startedAt":"…","finishedAt":"…"}]}`。`originCallId` 非复用恒 `null`；`resultText` 只有需要完整原文时非空。`GET /api/sessions/:id` 在既有会话字段末尾追加 `parentSessionId`（普通聊天为 `null`），Flow 会话据此显示来源。

中断 Flow 的「待处理」条目形状：在现有 `attentionItem` 末尾追加 `flowId` 字段（恒出现，空串表示非 Flow），新增 kind **`flow_interrupted`**；`title=goal`、`count=1`、`status="interrupted"`、`taskId/orchestrationId/questionId/runId/notificationId` 均为空串，`updatedAt=flow_runs.updated_at`。前端点击按 `flowId` 打开 Flow 详情/会话，用户继续或 Flow 不再满足“需要 driver 且租约过期”后从列表消失。

`calls[].callId`（`fc_` 行主键）今天 `expected.json` 与 `contract_test.go` 都没有断言；施工包先用 curl 把 v1 现有字节实钉进两处机器真源，再动其他字段。

`start_flow`（模型工具）：`script` 字段改收 Starlark；开跑前检查不过时，工具结果是带行列号的错误原文，不创建 Flow。普通规划 run 不传 `recoveryOf/note`；只有 §5.3 的恢复 run 能调恢复专用签名 `start_flow(goal, script, args, allowAgents, recoveryOf=oldFlowId, note)`，空 note 或非恢复 run 传 `recoveryOf` 一律拒绝。创建新 Flow 的同一事务锁旧 Flow、关闭恢复状态，并按 §5.3 的公式继承预算；新 Flow 不继承旧成功缓存。

`flow_finish_recovery`（仅恢复 run）：`mode="normal"` 表示旧 Flow 失败收场、父会话继续普通修复；`mode="none"` 表示不再修、恢复 run 直接结束。两种都在事务里清空 `repair_run_id` 并写 `recovery_decided`，不把旧 Flow 置成功。

`flow_call_result(callId, runId=None)`（恢复 run 与 Flow 会话只读）：**底层读取函数与 attempt 表由施工包一实现并验收**，包二只把它装配成工具。默认返回当前 attempt 的完整 `resultText`、`executionStatus`、`outputStatus`、机器 `ok`、`resultRevision` 和 schema 错误；传 `runId` 时从 `flow_call_attempts` 返回该逻辑调用某一场旧 attempt 的同组数据，`runId` 必须属于这个 `callId`，不能借它读别的调用。这样清当前投影重跑后，旧失败原文仍能按 `runId` 审计；不返回修改状态的权限。

页面（`web/src/FlowView.vue`、`FlowDock.vue`、`flowApi.ts`）：

- 「脚本」页签显示 Starlark，只读；施工包二起有多个版本时顶部是版本时间线（版本号、来源、原因），可切换查看旧版。
- 求值 step 相关的界面与请求全部去掉；「运行」页签里，同一个扇出组的调用归在一起显示。
- 复用的调用标「最初执行于第 N 版」；`originCallId` 始终指向最初真实执行行，连续多版复用也不改指中间版。
- 「继续」按钮旁固定提示「未完成的调用将重新执行，可能重复副作用」，不新增确认卡；已经交付给脚本的结果不在重跑范围内。
- 状态 `repairing` 的卡片文案：「第 N 版在第 X 行出错，正在父会话评估恢复方式」；恢复决定后按 `recovery_decided` 显示「改当前脚本 / 普通修复 / 新建 Flow / 问用户 / 不再修」。
- 施工包二：Flow 面板增加会话列，桌面与 ≤860px 的全屏 Dialog 都能输入和操作；确认卡（停止、新版本差异）复用现有的问题卡机制。
- **「后台命令」区块（硬完成线，§4.5a）**：Flow 详情按本 Flow 全部 execution session 过滤列出 `background_jobs`——复用 `listWorkspaceJobs(workspaceId, sessionId)` 的 sessionId 过滤与 `background_jobs_changed` 事件刷新，显示每条命令的 status、已跑时长与输出尾，`running/stopping` 的可点 stop（走现有 `stopJobStatus`，`stopped` 是终态、触发同一唤醒）。停靠中的调用在 `attempts[].executionStatus` 透出 `waiting_jobs`，页面显示「等待后台命令」与已等时长（`parked_at`）。没有这块，等待中的 Flow 看起来像卡死，所以它不是可选项。

新业务码施工时登记到 doc/40 §4。

## 9. v1 代码：留用与退役

符号名已逐个对照 2026-11-24 的代码核过，全部存在。

| 处置 | 位置 |
|---|---|
| **退役** | `yk-tako-eino/flow-runner/` 整个目录（`runner.mjs`、`guest.mjs`、`protocol.mjs`、测试、`package.json`、`vendor/`）；`-flow-runner` 旗标 |
| **退役** | driver 里的求值 step 协议：`flow_service.go` 的 `nextInput`、`sendEvaluate`、`waitStep`、`ackCommitted`、`validateFlowStepMsg`、`flowProtocolError`、`limitedBuffer`；runner 专用沙箱配置 `flowRunnerSeatbeltProfile`、`flowRunnerBwrapArgs`、`engineRepoRoot` |
| **退役** | 存储侧的 step 函数：`flow_steps.go` 的 `flowReplayState`、`flowStepOutput`、`flowNextReadyResult`、`flowInsertEvaluating`、`flowCompareAccepted`、`flowReturnAllowed`、`flowLaunchAcceptedCalls`、`ListFlowSteps`；`getFlowSteps` 路由；`FlowStep` 类型与 DTO；`flow_steps` 表 |
| **退役** | 调用行上指向 step 的列与索引：`created_step_seq`、`settled_step_seq`、`flow_agent_calls_ready`；`node_key` 的唯一索引 `flow_agent_calls_key_once` |
| **留用** | 对账与执行骨架：`reconcileOnce`（改为启动 + 30 秒补偿，正常由 Redpanda 调定向版本）、`startDriver`、`watchLease`、`ClaimQueuedFlow`（增加按 flowId 领取入口）、`RenewFlowLease`、`TouchFlowHeartbeat`；起监督进程的那一段（`spawnRunner` 中与 `flowsup` 相关的部分）；`internal/flowsup/` |
| **留用并收窄** | 子代理执行：`flowLaunchOneCall` 只负责首次创建 execution session/run；`launchFlowChild`、`assembleFlowAgentRun`、`ReconcileFlowCalls`、`flowSettleCall` 一族、`flowRecoverInterruptedCall` 留用；`flowLaunchQueuedCalls` 改成只给宿主已受理的扇出组补位，不再全 Flow 抢先启动；新增 `flowRestartCall`（原 session 全新 run）、`flowFinishAllowed`（全 attempt 后台命令完成检查，§4.5a 落地后为兜底）、`ParkRun` 与 `job_terminal` 唤醒领取（§4.5a）与 `flow_attempt.go`（`flow_call_attempts` 的创建/结算/读取，`flow_call_result` 底层函数） |
| **退役** | 未知副作用处理机器：`flow_incident.go` 的处理项决定（`ResolveFlowCall`）与证据校验、resolve 端点与处理项的 CAS、`ResumeFlow` 的处理项计数守卫（409）、对账第 4 分支的同会话续接（`flowContinueErrorCall` 一族及其复制 journal 后 `RunResume` 的路径；expired running 的原 run 接管仍保留） |
| **改写** | 未知副作用扫描：`flowMarkOutcomeUnknown` 保留「扫子 run journal 找有意图没结果的工具调用」的判定与调用行置 `outcome_unknown`（§4.4 接管分流仍靠它），删掉处理项登记与 `needs_review`，Flow 收敛改按 §4.5（取消宿主、driver 租约置过期退出、读作 `interrupted`） |
| **改写** | 生命周期准入：`ClaimQueuedFlow`、结算与恢复查询排除 `current_rev=0`；`pgstore.go` 的父会话／项目删除保护加入 `repairing`，并按 §5.1 清理旧 v1 Flow；`stopFlowChildren` 从只停当前 run 扩成覆盖全部 execution session 的后台命令，停靠中的 `waiting_jobs` run 一并标 `stopped` 且不复活（§4.5a） |
| **留用** | 暂停/停止/继续：`PauseFlow`、`flowFinishPausing`、`ReconcilePausingFlows`、`StopFlow`、`ResumeFlow`、`ReconcileStoppingFlows`、`stopFlowChildren` |
| **留用并扩展** | 收口与交付：`flowFinishSucceeded`、`flowFailCleanup`、`insertFlowFinishedNotificationTx`（去重键改为带版本号，§6.5）、`agent_task_delivery.go` 的 flow 分支；「待处理」聚合 `TaskAttention` 增加 `flowId` 字段与 `flow_interrupted` 条目（§8） |
| **留用** | 结果发布（doc/89）：`ReconcilePendingResultPublish`、`RepublishFlow`、`republishFlow` |
| **留用** | schema 校验 `flow_schema.go`；规划装配 `assembleFlowPlanningRun` 与 `flowRepairStartFlowReceipts` |
| **改写** | 受理调用的事务：原 `flowAcceptStep` 去掉 step 的部分，改成整组受理，加预算与上限的裁决（§4.2）；driver 主循环 `flowDriver.run`（从「发 evaluate、等 step」改成「收 call、回 result」；等调用落定改为 Redpanda → 本进程 wake → 重读调用行，30 秒超时兜底）；`Precheck`（不再查 Node、QuickJS、沙箱；加内存预算与 Redpanda topic 核对）；`flow_types.go`、`flow_store.go`（DDL 与 DTO）；`flow_tools.go`、`flow_api.go`（Flow 分支不再把 `PublishTaskWake` 当内部唤醒，改为业务与 outbox 同事务）；`worker.go`／`store.go` 的 `EndRun`（Flow 子 run 与恢复 run 登记对应 outbox）；`cmd/yktako/main.go`（`instance-id`、对账与 relay 旗标、新增隐藏模式） |
| **新增** | `flow_mq.go`（Redpanda 生产、每副本独立消费组、offset 提交与定向处理）、`flow_outbox.go`（登记、立即投递、relay 与保留清理）；脚本宿主（Starlark 执行、宿主函数、Starlark 值与 JSON 的互转、行协议、CPU 自查）；开跑前检查；版本表与切换逻辑；恢复 run；Flow 会话的会话类型、控制指令与工具、确认 kind；前端对应部分 |
| **改测试与验收** | `flow_state_test.go`、`flow_sandbox_test.go` 中与 step、Node、沙箱相关的用例；`scripts/acceptance/flow_*_live.sh` 九件按 §13 调整；`contract_test.go`、`expected.json`、`19v6-04` |

`go.mod` 新增依赖 `go.starlark.net`（BSD-3-Clause，纯 Go，版本钉 §3.5 实测的那一版）。Redpanda 继续使用仓库已有的 `github.com/twmb/franz-go`，不新增 MQ 客户端库。

## 10. 可靠性与安全不变量

1. **PG 是执行状态正本**：宿主进程的内存、行协议、SSE、页面副本、Redpanda 消息与消费 offset 都不能独立证明成功或执行权。
2. **一个 Flow 一个有效 driver**：租约加代次，旧 driver 和旧宿主进程的写入一律被拒。点击继续只回 queued，领取成功才递增 driver epoch、写新租约与实例 ID。
3. **一个逻辑调用一个持久身份，同一时刻至多一个有效 attempt**：`(flow_id, rev, call_seq)` 唯一；显式继续可在同一 `callId` 下创建多场 run，但 `current_run_id` 只有一个，`reused` 行从不执行。
4. **成功结果不被旧 attempt 覆盖**：结算同时匹配 `current_run_id` 与子 run 代次；每次接受当前 attempt 的终态结果使 `result_revision + 1`，旧 run 的迟到消息只能留作历史。
5. **成功的工作不重做**，三处体现：同一版恢复时回放已存结果；跨版本复用上一版的成功结果；逻辑调用预算不因换版本重置。
6. **历史只增不改，现状可以重算**：旧版脚本内容、`flow_events`、旧 runs/runlog、旧 `flow_call_attempts` 行不原地修改；调用行是当前投影，未交付失败可清当前结果重跑，但旧 attempt 不删、`result_revision` 不回退，新脚本工作仍以新版本、新调用行出现。版本行与调用行的生命周期字段（`applied_at/current_rev/status/current_run_id` 等）可按本文状态机更新，这不违反内容只增不改。
7. **已交付结果不改写，未完成调用显式继续后才重做**：未交付失败与 `outcome_unknown` 可能重复副作用；普通工具不保证幂等，不宣称 exactly-once，也不再回到 v1 的处理卡审批。
8. **脚本没有任何宿主能力**：所有实际工作都经子代理与现有权限、沙箱、审计；这一点由语言保证，不再靠删除全局变量或套沙箱。
9. **确定性有据**：语言没有时间、随机数、IO，字典按插入序遍历（§3.5 实测）；每个调用按序号核对内容，偏差立即失败。
10. **资源有界，三道各自独立**：计算步数（引擎内，确定性的计数）、累计 CPU 时间、内存。三者缺一不可——§3.5 实测表明单步可分配近 1 GiB，二次复杂度的循环步数很少而耗时无上限。
11. **上限由引擎裁决**：逻辑调用行最多 64、每行最多 8 场真实 run、结果大小受限；逻辑预算在受理事务里数库里的行（§4.2），attempt 在创建 run 的同一事务里递增，宿主与脚本的计数不算数。
12. **交付按终态计**：每次进入 `failed` 或 `succeeded` 各通知一次，`stopped` 不通知；去重键按版本算（§6.5）；来源会话忙时等待、失败可恢复（v1）；`repairing` 期间不发通知。
13. **结果由程序验收**：schema 校验、合法 `None`、`result` 必须能转成 JSON（v1 的 Go 校验器）。schema 失败保留 `resultText`，但文本里的 `success` 不能推翻机器 `ok=False`；不自动重试，也不把坏输出放入成功复用。
14. **改方向先确认后改动**：用户确认之前，Flow 的状态、版本、调用行都不变；确认时重读状态。
15. **调用身份只由引擎签发**：`callId` 用于日志与追踪，`originCallId` 用于复用审计；脚本不能提交它们来选择结果。`strict` 只改变全组失败策略，不改变调用身份、复用规则与预算。
16. **恢复不隐式重试、不重置预算**：恢复 ReAct 可改当前脚本、普通修复、新建 Flow、问用户或放弃；新建 Flow 继承 `auto_repairs` 与 `call_budget_base`，普通模式的结果不冒充旧 Flow 成功。
17. **业务与唤醒登记同生同灭**：需要 MQ 推进的业务状态必须与 outbox 同事务提交；投递至少一次，消费先持久化再提交 offset。消息可重复、可迟到、可超过保留期，30 秒 PG 对账必须能独立收敛，Redis 不承担 Flow MQ。
18. **调用完成 = run 终态 + 名下后台命令全终态**（§4.5a）：等待以 PG 的 `waiting_jobs` 状态表示，不占 worker、不花 token、不做进程内等待；唤醒的条件领取与命令结局注入必须同一笔事务，多副本下只有一份生效；Flow 终态后任何唤醒不得复活停靠的 run。

## 11. 观测

OTel 根 span 仍是 Flow；子 span 从「求值 step、宿主调用、结果等待、重放核对」改为「每个版本的执行、每次宿主调用、恢复 run」，另加 `flow.outbox.relay`、`flow.mq.consume{kind}` 与 `flow.reconcile`。属性：`flowId`、`rev`、`callId`、`originCallId`、`callSeq`、`group`、`agent`、`key`、`strict`、`reused`、`executionStatus`、`outputStatus`、`recoveryDecision`、`driverEpoch`、`instanceId`、子 `runId`、步数与 CPU 时间、终态。持久执行历史由 Flow API 提供。导出失败不影响 Flow。

持续记录：未投递 outbox 数量与最老年龄、立即投递与 relay 失败数、每副本消费组 lag、重复／迟到消息数、offset 提交失败、定向处理耗时、`EndRun` 提交到调用行结算再到宿主收到 `result` 的两段延迟、对账批数与最老待处理行。指标只带 ID、种类与计数，不带 prompt、结果正文或密钥；页面与日志不得把「消息已投递」展示成「业务已完成」。

## 12. 施工组织与交付证据

分两个施工包，每个都是一条可独立验收的完整用例。顺序不能反：施工包二的恢复 run 需要版本表、父会话恢复装配与原始调用结果；Flow 会话承接用户改方向和控制，普通修复仍在父会话。没有版本与恢复决策的会话只是给按钮套了一层聊天。

**施工包一：执行引擎换 Starlark，调度换 Redpanda。** 单版脚本、显式继续、暂停/停止与发布的业务语义保留；停止后继续与未知副作用按 §2.3 的新决定施工，不再说「全部与 v1 相同」。换执行引擎与内部调度运输，外加 §1.1 的四处缺口、§3.2 的内存预算核对、§4.3 的交付边界与同 session 多 attempt、§5.1 的存量归一化。表结构按 §5.1 一次建齐。预计落点：`internal/runengine/flow_service.go`、`flow_steps.go`（去掉 step 函数后可改名为 `flow_calls.go`）、`flow_store.go`、`flow_types.go`、`flow_tools.go`、`flow_api.go`、`worker.go`、`store.go`、`pgstore.go`（旧 Flow 迁移）、新增 `flow_exec.go`（脚本宿主与开跑前检查）、`flow_attempt.go`（`flow_call_attempts` 与 `flow_call_result` 底层读取）、`flow_mq.go`（Redpanda 生产消费）、`flow_outbox.go`（登记、立即投递与 relay）、`bash_job.go`（`finishBashJob`/对账收 `interrupted`/stop 三处的 `job_terminal` 登记）、`internal/flowsup/`（CPU 时间上限；内存上限与速率改读旗标）、`cmd/yktako/main.go`、`web/src/{FlowView,FlowDock}.vue`、`flowApi.ts`、`web/src/{App.vue,ChatDock.vue,api.ts,TasksView.vue}` 的 `flow_interrupted+flowId` 提醒入口、`agent_task_attention.go`、`scripts/acceptance/flow_*_live.sh`、`contract_test.go`、`expected.json`。

**施工包二：脚本多版本与 Flow 会话。** 不改任何既有 `flow_*` 列、索引或唯一约束；新增 `sessions.parent_session_id`、`run_questions` 确认 kind 与 `flow_confirm_actions`，并启用包一已建好的逻辑。预计落点：新增 `flow_revision.go`、`flow_recovery.go`（父会话恢复 ReAct 与五种收尾）、`flow_control.go`（会话类型、控制指令与工具）；`flow_api.go`、`flow_store.go`、`questions.go`（`flow_confirm` kind 与答案端点事务）、新增 `flow_confirm.go`（动作表与事务执行器）、`session_access.go`、`pgstore.go`（`parent_session_id`、父会话删除级联与 `repairing` 删除保护）、`agent_task_delivery.go`（恢复 run 的输入装配、交付文案）、`web/src/`（版本时间线、会话列、确认卡）、新增 `scripts/acceptance/flow_{revision,steer,session}_live.sh`。

每个施工包开工前主 Agent 先写 `tmp/<方案名>/施工包.md`，钉死最终 API 字节、DDL、状态机、行协议、MQ 消息字节、topic／消费组与 offset 规则、各项上限的校准值、错误码、测试夹具，交用户点头后才 coding。施工内部顺序（施工包一）：

```text
开跑前检查与宿主函数的确定性测试（§3.4 的对照表直接做成表驱动测试）
  → 脚本宿主 + 行协议 + 监督进程
  → outbox + 立即投递／relay + Redpanda 每副本消费与定向幂等处理
  → 受理调用的事务（整组、预算、上限）与 driver 主循环
  → 同版回放、结果交付边界、同 session 重跑、暂停/停止、全部崩溃窗口
  → 未知副作用重跑、后台命令收尾（§4.5a 收尾检查、ParkRun、job_terminal 唤醒、对账捞回）与完成检查兜底、存量迁移、发布、通知回归
  → 页面（脚本页签、去掉 step）
  → 退役 flow-runner、step 代码与 Flow 对 Redis 内部唤醒的依赖
  → 全量回归与活体验收
```

开发交付必须提供：真实 curl 与 PG 行；行协议实录；Redpanda 原始消息、各副本消费组 lag、outbox 行与 offset 提交先后证据；§13.2 四条对抗用例的进程资源数据；`kill -9` 各窗口证据；双副本证据；**在一台没装 Node、npm、emscripten 的机器上跑通 `/flow` 的证据**；Flow 内部调度不读 `tk:agent-task-wake` 的证据；§1.1 四处缺口各有测试；所有测试命令结果。主 Agent 审 diff 并重跑关键场景。

验收后同步：doc/85 头注（标明被本文取代的条款）；doc/40 §4；doc/53 模块地图（去掉 `flow-runner`）；`19v6-01`、`19v6-04`、`expected.json`、`contract_test.go`；`doc/assets/tako-flow-driver.html`（现在画的是 QuickJS 的五拍循环，需要重画）与本索引「先读哪篇」里对应的链接文字；根 `README.md` 若提到 QuickJS/Node 一并改。

**通过率实验必做，但不阻塞开工，由主 Agent 跟踪到收口。** §3.6 第 1 项（真实模型写 Starlark 的一次通过率）是本方案最大的未验证项，而它不需要改仓库代码：在仓库外写一版 Starlark 规划提示词，接上 §3.4 的开跑前检查原型，拿至少 20 个真实目标跑一遍。它要花真实的模型额度。2026-11-25 用户拍板：什么时候做都可以，不阻塞施工包一开工；主 Agent 把它登记为 Flow v2 收口的独立待办，施工包交付时开发模型报告进度但不等待。宣布 Flow v2 完成前必须补实验结果；不达标时按 §3.1 回退 Python 子进程，并相应改 §3.3 脚本契约、§3.4 检查与规划提示词。

**v1 的手工验收怎么办**：本方案获点头后，不再给 v1 的浏览器走查追加投入。`tmp/85-动态工作流/手工验收.md` 的 M1、M2、M4–M10、M13 与求值 step 无关，并入施工包一的走查清单；M3（求值 step）作废。

## 13. 验收与完成线

### 13.1 施工包一

**确定性测试（不打模型）**

- 开跑前检查：§3.4 的三步逐条做成表驱动测试——前两行（开跑前拦住）每一条都必须被拒并带行列号，第四、五行（运行期才暴露、可用）每一条都必须通过检查；`load`、`result` 没赋值；别名调用不被静态检查误拦。同一 run 首次 + 两次重提共 3 次，第 4 次拒绝。
- DDL 结构：§5.1 的每个 `CREATE/ALTER/DROP` 逐条断言；revision 双唯一、调用 `(flow_id,rev,call_seq)` 唯一、attempt `(flow_id,call_id,attempt_no)` 与 `run_id` 唯一、outbox 两个部分索引、事件宿主事件部分唯一、`control_session_id` 唯一都必须有数据库级红测试。
- 方言与宿主函数：§3.3 的两段示例能执行；参数名拼错、位置参数个数不对（含多余的位置参数）在运行期被拒；`optional` 的两种返回；返回值深只读；`map_agent` 的 `seq` 顺序、空列表返回 `[]`、等全组结束、部分失败逐项返回带 `callId/rev/callSeq/agent/key/label` 的结果对象；复用项带 `originCallId`；`strict` 非布尔值被拒；`print` 等同 `log`。
- `strict` 组：全部成功时按输入顺序返回完整列表；任一失败时仍等全组落定，只发 `strict_group_failed`，`failedCallIds` 恰好等于失败项，脚本拿不到部分列表；施工包一直接 `failed`，施工包二进入自动恢复。
- 原始结果与零自动重试：子 run `complete` 但 JSON 未闭合、且没有用户显式继续时，只产生一次模型执行；调用行保存 `executionStatus=complete`、`outputStatus=invalid` 与完整 `resultText`，机器 `ok=False`。即使文本含 `success`，也不能改成成功或进入复用；`flow_call_result(callId, runId=None)` 能读回同一原文与 schema 错误。
- 数值转换：整数（含超过 64 位的）、浮点、`args` 冻结；`result` 里的非有限数、非字符串键、超深、超大都被拒。
- 受理：`(flow_id, rev, call_seq)` 唯一；内容不一致即 `replay_mismatch`；旧代次写入被拒；逻辑行预算在 63 / 64 / 65 三处的边界——扇出组超限时整组不插入、不起子代理；单条结果 257 KiB 被拒。单行 attempt 在 7 / 8 两值时分别允许第 8 场、拒绝第 9 场并回 `resume_exhausted`；拒绝时第 8 场的结果与 `resultRevision` 仍在，不能先清空。
- 回放准入：新 driver 起宿主前、对账与 `dispatch` 重投都不能启动 `queued`；宿主核对到对应 `seq` 后才允许启动，已受理扇出组的结果唤醒只给本组补位。制造回放差异时，差异及其后的新子 run 数为零。
- 结果交付边界：`result_delivered_at` 在发协议行前落库；已标记但未实际收到时恢复只重发同一结果。`map_agent(strict=False)` 的失败被脚本消费并产生后续调用后，停止再继续仍原样回放，不误报 `replay_mismatch`；未交付失败才清当前结果重跑。
- 行协议：256 KiB 全 `<` 的结果经行协议往返后逐字节相同，单行小于 1 MiB。
- 事件幂等：同一版回放后，`phase`、`log` 在 `flow_events` 里不出现重复。
- outbox 原子性：业务提交则事件存在，回滚则两者都不存在；立即投递失败保持 `published_at=NULL`，relay 重投；发布成功但标记前崩溃会产生重复消息且不产生第二次有效执行；已投递清扫能使用自己的部分索引分批删除。
- MQ 消费：fixture 按 §4.6.2 八字段样例逐字断言，两个独立消费组都收到同一消息；PG 写回发生在 offset 提交之前；PG 临时不可读不提交；`dispatch` 多副本只有一个 `epoch+1`，`call_finished` 多副本只有一份有效结算，另一组仍能唤醒本副本 driver；新组显式从最新位置开始，实例 ID 漂移是跳过积压加启动对账，不是重放保留期。
- 跨实例继续字段：旧 epoch=7 时点击继续只得到 `queued + resumed + outbox dispatch`；另一实例领取后才是 epoch=8、新租约、新 `driver_owner`、空旧心跳；重复消息和第二个实例不会加成 epoch=9；子 run epoch 不被顺带修改。
- 停止后继续：未启动 `cancelled`、未交付 `agent_stopped` 重跑且每次继续只启动一场；已交付业务失败与 `outcome_abandoned` 原样回放。重跑复用原 execution session、创建全新 run，不复制旧 journal、不走 `RunResume`；`attempt_count + 1`、逻辑行预算不增，`result_revision` 不归零。
- 多 attempt 结算：旧 run 的迟到 `call_finished` 不得覆盖新 run；每个实际接受的 attempt 结果使 `result_revision + 1`，`agent_running/agent_result` 能用 `runId` 串回同一场；`flow_call_result(callId, runId=旧场)` 与默认新场能分别读回各自原文，传其他 session 的 `runId` 被拒。
- 崩溃窗口继续：`outcome_unknown` 行显式继续后改回 `queued` 整场重跑，只执行一次；resolve 端点已退役（404）。
- 后台命令收尾（§4.5a）：flow_agent 子 run 名下有 `running/stopping` 命令时不进 `EndRun`，`ParkRun` 写成 `waiting_jobs + lease_until=NULL + parked_at`；主 session 的 run 同名下有在跑命令仍正常 `EndRun`。`job_terminal` 消费：多 job 只终态一条时不捞；全终态时条件 UPDATE 多副本只有 1 行生效；命令结局注入与领取在同一事务（注入前崩溃不得产生「没有结局却收尾」的 run）；所属 Flow 已 `stopped/failed/succeeded` 时不捞；对账能独立捞起无 outbox 的停靠 run。
- 后台命令完成检查（兜底）：前一 attempt 换 run 不换 session 后，其 `running/stopping/interrupted` 命令仍被 `flowFinishAllowed` 看见，Flow 不得 `succeeded` 或发布；停止与失败清理覆盖所有 attempt 的命令，停靠中的 run 一并标 `stopped` 且不复活。
- 中断进「待处理」：引擎 `kill -9`、租约过期后，`GET /api/workspaces/:id/task-attention` 返回 §8 钉死的 `flow_interrupted` 条目（`flowId` 非空）；用户点继续后条目消失。
- 取消：阻塞在 `agent()` 时收到 `cancel` 与 stdin 关闭，都能在 1 秒内退出。
- 迁移：旧 `queued/running/pausing/paused/stopping/needs_review` **六种**非终态与所有 rev 0 Flow 按 §5.1 清理 SQL 删除，不保留、不提供只读详情；调度查询不会领取 rev 0。

**活体（真实引擎、真实模型）**

1. `/flow` 创建动态脚本：上游返回列表后才确定子代理数量，循环至少两轮，含一个 `map_agent`。
2. 30 个调用完成一部分后 `kill -9` 引擎与脚本宿主：显式继续后成功的子代理零重跑，其余只执行一次，交付一次。
3. §4.4 的每个窗口各崩一次，均按 PG 状态收敛。
4. 两副本共库：同一 attempt 只有一场有效执行，旧 driver 不能写；旧 attempt 的迟到消息不能覆盖新 attempt。
5. 子代理崩溃：Flow 不重建成功的兄弟调用；留有未知副作用的按 §4.5 收敛——调用行 `outcome_unknown`、Flow 读作 `interrupted`、进「待处理」，显式继续后该调用整场重跑，全程没有处理卡与 `needs_review`（`flow_incident_live.sh` 改写为重跑回归）。
6. 暂停后不再产生新调用；停止后不复活；显式继续才推进；另跑「已交付失败产生后续调用后停止」与「未交付失败停止」两场，前者原样回放、后者重跑，均不出现错误后续执行。
7. 结果发布四场回归（`flow_publish_live.sh`）。
8. 部署：没有 Node、npm、emscripten、沙箱后端的机器上 `/flow` 全链路可用；启用 Flow 必须能连真实 Redpanda 和 `tako.flow.work`，缺失时按约定回 503。
9. 脚本拼错（变量名、参数名、子代理名）：`start_flow` 被拒，规划 run 里重提后成功，库里没有多余的 Flow。
10. 内存预算核对（需 Linux）：容器的内存上限装不下「引擎自身 + 并发宿主数 × 每宿主上限」时，`/flow` 回 `503 120105`，日志写明差多少；放宽后恢复。
11. MQ 正常快速路径：A 起子 run、B 持 driver，A 的 `EndRun + outbox` 提交后，A、B 两个消费组都收到 `call_finished`；只有一份有效结算，B 的宿主及时收到结果；全程没有 300–500ms 的结果轮询，也不读 `tk:agent-task-wake`。
12. MQ 故障：用活体脚本自带的一次性隔离 Redpanda 起 broker（禁止杀开发机共享实例），杀掉它后已提交 Flow、调用、控制与发布仍由 30 秒对账收敛；恢复 broker 后 outbox 补投、快速路径恢复。消息重复、乱序与超过保留期均不造成重复执行。
13. 消费崩溃：分别在「已取消息未处理」「PG 已领取／结算未提交 offset」「outbox 已发布未写 `published_at`」后 `kill -9`，恢复后重投且只有一份有效业务结果；再让所有引擎副本同时停止并恢复，启动对账与 MQ 积压不重复推进。
14. 跨实例继续：旧 driver 所在实例永久停止，用户在另一实例点击继续；第二个实例按 §4.3 的字段表领取，旧 driver 不能写，新 driver 回放成功调用且只执行未完成工作。
15. 多 attempt 后台命令：旧 attempt 失败后留下受控后台命令，显式继续创建同 session 新 run；命令未收口时 Flow 不能成功，停止后所有 attempt 的命令都被清理；再让旧 run 的结果迟到，确认不覆盖新 run。
16. 后台命令停靠与唤醒（§4.5a）：脚本为「B（起长时后台构建命令）→ C（消费 B 的结果）」。① B 收尾时转 `waiting_jobs`，断言命令终态前 C 未执行、调用行未结算、宿主阻塞；Flow 面板可见该 job、等待状态与已等时长。② 命令自己跑完（时长可用测试参数缩短）后 B 被唤醒，模型看到真实退出码与输出尾再收尾，C 带着真前提执行。③ 另起一场，用户在面板 stop 该 job，B 被唤醒并看到「被停止」，C 按实际结局执行。④ `kill -9` owner 副本，对账收 `interrupted` 后 B 被唤醒，模型决定重跑或如实汇报。⑤ 构造命令恰好在 park 前后结束的交错，无 outbox 时 30 秒对账内捞回，不永久停靠。⑥ 等待期间停止整个 Flow，停靠 run 标 `stopped`，命令终态后不得复活。
17. 存量迁移活体：分别造旧 `queued/running/pausing/paused/stopping/needs_review` 六种非终态（running 族先停止旧副本），迁移后 Flow 行、内部子 run/session/runlog、通知与 step 数据全部删除；父会话、项目文件和普通聊天历史保留；清理后详情 404，调度不会领取 rev 0。

### 13.2 对抗用例（安全与资源，一票否决）

四条都来自 §3.5 的实测，每条都要求：Flow 以资源类错误终止、引擎进程的内存与响应不受影响、用户随时能停止。

| 用例 | 脚本 | 期望 |
|---|---|---|
| 单步大分配 | `result = "x" * 1073741823` | 被内存上限终止；引擎堆无变化 |
| 二次复杂度累加 | `s += "x" * 1000` 循环 4 万圈 | 步数远低于上限，仍被 CPU 时间上限终止 |
| 大列表扫描 | `[0] * 20000000` 后做 50 次 `1 in l` | 同上 |
| 深层嵌套与循环 | 100 层括号；`while`；互相递归的函数被调用 | 开跑前或第一次调用即被拒，不起任何子代理 |

外加：脚本试图读文件、开网络、起进程——在 Starlark 里没有可写的语法，用例改为「这些写法全部被开跑前检查拒绝」。

### 13.3 施工包二

1. 脚本在第 6 个调用之后抛错：恢复 ReAct 选择改当前脚本，生成第 2 版，前 6 个调用显示 `reused`，零重跑，最终成功并交付一次。
2. 自动恢复两次仍失败：Flow `failed`，只通知一次，用户仍可在会话里改方向。
3. §5.5 各类各一场：均不创建恢复 run；未知副作用、停止、宿主故障、预算用尽、完成时后台命令未收口、重放不一致按各自路径收场。
4. schema 失败零自动重试：没有用户显式继续时子代理只执行一次，`executionStatus=complete`、`outputStatus=invalid`、机器 `ok=False`，`resultText` 完整保留；即使原文写着 `success`，也不进入成功复用。恢复模型用 `flow_call_result` 读全文后判断实际工作已完成，选择普通验证而不是重跑。
5. 普通模式恢复：恢复模型显式选择普通模式并调 `flow_finish_recovery(mode="normal")` 后旧 Flow 为 `failed`，父会话可建 Todo、检查和修改文件；旧 Flow 不冒充成功、不走 doc/89 发布，普通产出正常交付。这是自动纠错路径，不要求用户确认。
6. 新建 Flow 恢复：恢复模型显式选择新建 Flow 后，新 Flow 有 `recoveryOf`、新 `flowId` 与新控制会话，不继承旧成功缓存；`auto_repairs` 原值继承；预算按 `旧 base + 旧 Flow attempt_count>0 行数` 传给下一代。构造 A 用 30、B 继承后再用 30、再建 C，C 的基数必须是 60，边界处不能通过第二代/第三代恢复获得第 65 次调用。
7. 问用户与放弃：`ask_user` 期间旧 Flow 保持 `repairing` 且无通知；`mode="none"` 后旧 Flow `failed`、`recovery_decided` 落库、只通知一次。
8. 改方向在 `running`、`paused`、`failed`、`stopped` 四种状态下各一场，结果与 §5.4 的表一致；`succeeded` 被拒；预算跨版本累计。
9. 扇出组逐项复用：12 项改 1 项，只有那 1 项与之后未完成的项真实执行；改前面一个普通调用，之后的全部真实执行；换 `schema`，整组真实执行。连续做到第 3 版时，`origin_call_id` 仍指向第 1 版最初真实执行行，不改指第 2 版的 `reused` 行；复用行 `attempt_count=0`、`attempts[]` 为空、自己的 `result_revision=1`。
10. 用户主动改方向顺序：先用普通 `ask_user` 对齐意图且 Flow 不变；再调 `flow_wait_revision_window` 等当前版无 `running/outcome_unknown`；安静后才生成脚本并调 `flow_submit_revision` 直接应用。等待中出现停止/终态/未知副作用时返回冲突，不生成脚本；`flow_wait_revision_window` 自身崩溃可续等。停止确认的 `flow_confirm` 只有 `approve/cancel` 两种 decision。
11. 版本切换的崩溃窗口：版本行插入后、切换前、切换后 driver 未起，各崩一次；`paused` 时直接点继续，执行的也是新版。
12. 恢复 run 与父会话：父会话忙时恢复排队、不丢；`repairing` 期间 Flow 会话只读，pause/resume/stop/submit_revision 全 409，改方向被拒；恢复 run 中途 `kill -9` 不重复起，最终必须离开 `repairing` 或按现有显式续跑收口。
13. Flow 会话：父子关系与继承；不出现在侧栏；viewer 无写工具；确认卡挂起中 `kill -9` 后可续答；两个标签页同时操作不产生重复提交。控制会话随 `start_flow` 创建且并发唯一；父会话已删时返回 409 但详情仍只读；通用会话删除 API 命中 Flow 会话返回 409。
14. 终态通知：`failed` → 改方向 → `succeeded`，父会话收到失败、成功各一条，成功的那条带文件链接；改当前脚本恢复成功时只有一条成功通知；普通模式与新建 Flow 不产生旧 Flow 的成功通知。
15. 浏览器与真实模型：版本时间线、`repairing` 与 `recovery_decided` 文案、会话列、确认卡；手机 390px 的全屏 Dialog 里完成一次改方向；补 §3.6 第 1、5 项抽验数据。
16. `strict=True` 组两项失败：全组先落定，恢复输入带正确 `failedCallIds`；恢复模型可改当前脚本，成功项全部复用，失败项改 prompt 后才真实执行；再失败达到上限后只通知一次。默认 `strict=False` 的同样输入仍逐项返回，不自动恢复。
17. 施工包二 MQ：修订应用、恢复 run 创建与结束、Flow 会话控制和终态交付都使用既有 outbox 类型，不新增 Redis 唤醒；重复 `control/dispatch` 不重复创建恢复 run、版本或交付。MQ 不可用时上述流程仍由对账完成。
18. `repairing` 删除保护：在恢复 run 尚未创建、父会话没有普通活 run 的窗口，父会话与项目两个删除入口都拒绝；恢复 run 创建后以及离开 `repairing` 后分别按现有活 run 与 Flow 状态规则收口。
19. 改方向等待窗口：等待中在途调用正常落定并返回摘要；出现 `outcome_unknown`、用户停止、Flow 终态或 repairing 时，`flow_wait_revision_window` 返回冲突且不生成脚本；进程崩溃后恢复，等待工具按同一 Flow 状态继续等待或返回冲突。
20. `flow_confirm` 原子性：在动作执行后、答案提交前注入崩溃，整笔回滚，问题仍 pending、action 未消费、Flow 未变；再次 approve 成功且只执行一次。取消路径不执行动作。
21. 恢复取消窗口：`repairing` 且 `repair_run_id` 为空时，Flow 会话 `flow_stop`/HTTP stop 为“取消自动恢复”，Flow failed、只通知一次、`auto_repairs` 不增加；恢复 run 已创建时仍 409。
22. 会话结构与 API：`sessions.parent_session_id`、两个索引、`flow_confirm_actions` 双唯一/外键有结构断言；`GET /api/sessions/:id` 末尾追加 `parentSessionId`；控制会话随 `start_flow` 同事务创建且并发唯一；父会话删除会软删 Flow 会话，创建者仍可读 Flow 详情，依赖来源会话可见性的成员 404。
23. 迁移 SQL：分别造有/无 `current_run_id` 的旧调用，前者恰有一行 `attempt_no=1`，后者无 attempt；`raw_result_text` 来自最后 root assistant runlog，错误码与 outputSchema 推导固定。

### 13.4 收尾命令

```bash
cd yk-tako-eino
PATH="$HOME/sdk/go1.27.0/bin:$PATH" go test ./internal/runengine ./internal/flowsup
PATH="$HOME/sdk/go1.27.0/bin:$PATH" go vet ./internal/runengine ./internal/flowsup
PATH="$HOME/sdk/go1.27.0/bin:$PATH" go build ./cmd/yktako
cd web && npm run typecheck && npm run build
```

改了契约字节后运行 `assert_contract.py`、`check-expected.sh`；改了存储或可见性后再跑 `spotcheck.sh`。

## 14. 所以这解决了什么

- **病灶一**：执行程序不再需要 Node、QuickJS、C 补丁和 emscripten；改一个宿主接口只动 Go 一处；每个副本少装两样东西。代价是接受一门语言子集，并用 §3.6 的抽验证明模型写得动它。
- **调度运输**：正常推进由 PG outbox + Redpanda 驱动，跨副本结果能到达持有 driver 的实例；消息重复、发送方或消费者崩溃、driver 永久 down、MQ 整体故障都有明确恢复路径。Redis 不承担 Flow MQ，30 秒 PG 对账仍能在没有 MQ 历史的情况下收敛。
- **病灶二**：拼错名字在 Flow 创建前就被拦住，不花一分钱；运行期或子代理出错不再让已完成的工作作废，父会话恢复 ReAct 能读原始结果并选择普通修复、改当前脚本、新建 Flow、问用户或放弃。改当前脚本时，机器判定成功的前面结果直接复用；schema 失败不自动重试，文本声称成功也不冒充机器成功。
- **病灶三**：用户可以在 Flow 自己的会话里暂停、停止、说一句话改方向；不可逆操作仍然由人把关。未知副作用不再逐项审批；显式继续只重跑未交付结果的调用，已经影响过脚本的结果原样回放。代价是普通工具的副作用可能随重跑再次发生，页面明确展示这一风险，不声称 exactly-once。

Flow 的产品定位没有变：路线要持续做语义判断时用主 Agent，真实依赖用现有的 Task/DAG，稳定、重复、可程序化的协调才写进 Flow。本文只是让「写进 Flow 的那段程序」更容易跑、容易改、容易被用户接手。
