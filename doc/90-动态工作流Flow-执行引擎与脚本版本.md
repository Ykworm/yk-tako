# 90 · Dynamic Workflow（Flow）：执行引擎换 Starlark、脚本多版本、可对话的 Flow 会话

> 性质：**方案（待点头）**。在 doc/85 第一版（下称 v1，代码已施工）之上改三件事：① 脚本的执行引擎由「Node + QuickJS-WASM」换成 Starlark，由引擎自己的二进制起子进程执行；② 脚本由「一次 Flow 一份、不可变」改成「只增不改的多版本」，运行期出错自动恢复，用户可以改方向；③ 每个 Flow 有自己的可对话会话，人工介入在会话里完成。v1 的子代理执行、未知副作用处理、通知交付、结果发布（[doc/89](89-Flow结果发布.md)）原样保留。本文不自行宣布版本号，是否计为 Flow 的下一版由用户判定。
> 状态：⬜ 未施工。本文只定义方案，不授权 coding；用户确认后主 Agent 分两个施工包交审（§12）。
> 日期：2026-11-23 立项；2026-11-24 对照 v1 代码逐项核验后修订——改正与代码不符及自相矛盾之处，补一次 Starlark 实测，改动清单在 §2.4。执行引擎的承重行为有两次本机实测（版本与数字见 §3.5）；除标「实测」外，本文的 JSON、SQL、脚本示例都是待审设计，不是已验收字节。
> 代码落点：—（未施工。两个施工包的预计落点见 §12）。
> 前置真源：[doc/85](85-动态工作流Flow.md)（v1：运行时骨架、子代理调用、未知副作用、通知）、[doc/89](89-Flow结果发布.md)（结果发布）、[doc/47](47-Plan审核与追问澄清.md)（`run_questions`：等人回答的持久机制）、[doc/46](46-变更同步与事件通道.md)（`flows_changed`）、[doc/40](40-响应信封统一.md) §4（业务码登记）。
> 与 doc/85 的关系：v1 代码已施工（commit `8994272`，修补 `2937bcf`、`9e7164d`）。11-23 立项时的记录是机器验收部分全绿、浏览器手工验收 M1–M13 的结论没有回填、Linux 资源保护没有在真机验过；11-24 复跑了 `go test ./internal/runengine`（通过，180 秒；`internal/flowsup` 没有测试文件），核对了代码，活体验收脚本、浏览器手工验收与 Linux 资源保护没有重跑。本方案获点头后改 doc/85 的十五条成文规矩（§2.3 逐条列出），其余条款继续有效；落地时在 doc/85 头注标明哪几处被本文取代。
> 参照：Starlark 语言规范 <https://starlark-lang.org/spec.html>、Go 实现 <https://github.com/google/starlark-go>（Bazel 的配置语言，为执行不可信代码而设计）。只参照语言与公开 API，行为以 §3.5 的本机实测为准。
> 恢复机制参照：[Claude Dynamic Workflows cookbook](https://platform.claude.com/cookbook/claude-agent-sdk-08-dynamic-workflows) 与 [Claude 工具结果循环](https://docs.anthropic.com/en/docs/agents-and-tools/tool-use/handle-tool-calls)：原始结果回到主 ReAct、由主模型决定下一步，已完成调用可复用。Claude 官方存在 structured-output retries；本文明确不照搬，采用「schema 失败零自动重试 + 保留原文 + 恢复路径多选」。

## 0. 一句话与本质

Flow 保留 doc/85 定下的产品形态：用户用 `/flow` 给出目标，模型写一段程序，程序用循环、分支和扇出决定接下来派哪些子代理，结果留在程序变量与调用记录里。本文改的是这段程序**怎么跑、怎么改、怎么被用户介入**：

1. **怎么跑**：程序改用 Starlark 写。它没有文件、网络、时间、随机数，也没有 `while` 和递归，所以不会死循环、重跑结果一致；引擎自己的二进制起一个子进程执行它，不再需要 Node、QuickJS、C 补丁和 emscripten。
2. **怎么改**：程序或子代理出错不再让 Flow 直接死掉。引擎把错误、调用身份和原始结果交给父会话的恢复 ReAct；它可以改当前脚本、普通修复、新建 Flow、问用户或放弃。改当前脚本时，下一版从头执行，但出错之前机器判定成功的子代理调用直接复用存着的结果，不重跑。用户也可以在会话里说一句话，让模型出一版新程序。
3. **怎么被介入**：每个 Flow 有一个自己的会话（来自发起 `/flow` 的父会话）。用户在里面暂停、停止、处理未知副作用、改方向；模型把用户的话翻译成 Flow 的现有操作，证据的判定和不可逆操作仍然由程序与人把关。

### 0.1 读前须知：本文沿用的 v1 名词

下表只列本文反复用到、又容易望文生义的名词。每一条给出它实际是什么，定义的出处是 v1 代码与 doc/85。

| 名词 | 它实际是什么 | 出处 |
|---|---|---|
| 规划 run | 用户发 `/flow` 后引擎起的那场普通 run。它只有一个工具 `start_flow`，模型用它提交脚本；提交成功，这场 run 就结束 | doc/85 §5.1，`flow_tools.go` |
| Flow | `flow_runs` 表的一行：一个目标、脚本（本文起是多版本）、一个状态、一份最终结果 | doc/85 §8.1 |
| driver | 引擎进程里负责一个 Flow 的 goroutine。它起脚本宿主、把脚本的调用转成子代理、把结果回给宿主。同一时刻一个 Flow 只有一个有效 driver | `flow_service.go` 的 `flowDriver` |
| 租约、代次 | driver 领取 Flow 时写在 `flow_runs` 上的两列：`driver_lease_until`（有效期到什么时候）、`driver_lease_epoch`（它是第几任）。租约续不上，或代次与表里不符，这个 driver 的写入一律被拒 | `ClaimQueuedFlow`（`flow_store.go:858`） |
| 对账循环 | 引擎里每隔约一秒跑一轮的函数 `reconcileOnce`：领取排队中的 Flow、给已结束的子 run 结算结果、收口停止与暂停、补发结果发布。它每轮都从库里重新读状态，不依赖任何进程内的记忆，所以引擎重启后照常工作 | `flow_service.go:175` |
| 脚本宿主 | 真正执行模型脚本的那个子进程。v1 里叫 runner | §3.2 |
| 监督进程 | driver 与脚本宿主之间的那个子进程。它起宿主、限速、采内存、超限杀整组；引擎消失时（它的 stdin 关闭）它把宿主一起带走 | `internal/flowsup/supervisor.go` |
| 调用、调用行 | 脚本执行一次 `agent()`，或 `map_agent` 里的一项，叫一次调用。每次调用是 `flow_agent_calls` 表的一行（下称调用行），由「所属版本 + 序号」确定 | doc/85 §8.2 |
| 子代理、子 run | 一次调用对应的那个普通 Agent 的一次执行。它在引擎里是一场普通的 run（会话类型 `flow_agent`），走现有的 worker、租约与崩溃恢复 | doc/85 §10 |
| 未知副作用、处理项 | 子代理的一次工具调用有「调用意图」却没有「结果」（执行者崩在两者之间），程序分不清这个动作到底做没做。每一次这样的工具调用是一个处理项。有处理项没解决时 Flow 停在 `needs_review`，由人补证据或放弃 | doc/85 §9.3，`flow_incident.go` |
| 交付 | Flow 进入终态后，引擎在来源会话（发起 `/flow` 的父会话）里起一场说明性的 run，把结果告诉用户；成功时带 doc/89 发布出的文件链接 | doc/85 §8.5，`agent_task_delivery.go` |
| 显式继续 | 引擎崩溃后 Flow 显示 `interrupted`，不会自己恢复；用户在 Flow 详情页点「继续」按钮（`POST /api/flows/:id/resume` → `ResumeFlow`）才重新领取。这是一个按钮，不是在对话里发消息，也不起任何 run（§4.3） | doc/85 §9.3，`flow_api.go:326` |

## 1. 背景与病灶

先重述 doc/85 §1 的前提：Todo 只记录计划，不执行工作；「动态计划 + 多 Agent」不是 Flow 独有。Flow 的增量是**把稳定、重复、规模较大的协调规则写成程序**，不靠主模型每一轮重新决定。这个前提不变。

完整业务链路（三个病灶各在其中一环）：

```text
用户在父会话输入 /flow + 目标
  → 规划 run：模型写程序，调用 start_flow 提交            【病灶二：程序错了要到后面才发现】
  → Flow 排队，driver 领取并起执行进程跑程序              【病灶一：执行进程是三层外部依赖】
  → 程序每调用一次 agent()，引擎起一个子代理，结果回给程序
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

### 2.1 本轮讨论已经明确的方向（2026-11-23）

1. **协调逻辑继续用代码表示**。曾考虑让模型写 JSON 计划、引擎解释执行，用户否决：JSON 读不出逻辑，「code 的逻辑是最好读的」。
2. **退役 QuickJS-WASM、Node、C 补丁和 emscripten 构建链**。范围是所有动态语言，不是只看 JS。
3. **运行期出错自动触发恢复 run**：把错误原因、调用身份和原始结果交给父会话主 ReAct，由它选择改当前脚本、普通修复、新建 Flow、问用户或放弃；引擎不隐式重试失败的子代理（本轮讨论修订）。
4. **Flow 有独立的可对话会话**，来自父会话，方便用户做人工介入（用户提出）。
5. **v1 的子代理执行、未知副作用处理、通知交付、结果发布不动**。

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
| 存量 v1 Flow | **只读保留，不能继续执行**；`flow_steps` 表删除 | 整体清掉 | 开发库里 1–2 个 v1 Flow 的历史一起没 |
| `key` 的含义 | **调用点的名字**：循环和扇出里可以重复出现；开跑前查「同一字面量只写在一个调用上」 | 保留 v1 的全 Flow 唯一 | §3.3 的两段示例都跑不起来 |
| 引擎崩溃后怎么让用户知道要去点继续 | **中断的 Flow 进现有的「待处理」聚合**（`GET /api/workspaces/:id/task-attention`，doc/72 §4.6）：页面上出提醒，点开直达 Flow 详情页；「继续」仍然由用户点 | 在父会话发一条中断通知（像失败通知那样起一场说明 run）；或引擎重启后自动继续 | 发通知：每次中断多花一场 run，而且崩溃时引擎多半正在重启，这场 run 也得等它回来。自动继续：失联只说明租约过期，不说明旧 driver 真的死了（也可能是卡住），等于没人确认就再起一个 driver 接着花子代理预算——这是 doc/85 定下「失联不自动接管」的理由 |
| 脚本宿主的内存上限、CPU 速率、每个副本的并发数 | **三个数做成旗标**；Linux 上启动时读容器的内存上限，核对「引擎自身 + 并发宿主数 × 每宿主上限」放不放得下，放不下就不开 Flow 功能并写明差多少 | 保持 v1 的写死值；或只打警告不拦 | v1 采样阈值与 cgroup 上限会不一致；宿主数只按租户限，多租户下一个副本上的宿主数没有上限。pod 不够大时只打警告，脚本宿主会把整个引擎进程撑爆，所有会话一起中断 |
| 引擎与脚本宿主之间的通道 | **stdio 上的一行一个 JSON**：引擎 → 监督进程原样抄给宿主；宿主 → 引擎直通 | 本机 unix socket；或本机端口上的 gRPC / HTTP | 要自己解决地址、权限、端口冲突与清扫；stdin 那条「引擎没了宿主就没」的绑定得另写；无网络的沙箱里还得为它开口子。只有将来要把脚本宿主放到别的机器上才值得换（§3.2） |
| 交付 | **分两个施工包**（§12） | 合并成一个 | 一次交付体量约等于 doc/85 本体加 doc/89，审 diff 的负担明显更重 |

### 2.3 对 doc/85 成文规矩的改动

| doc/85 条款 | 原规矩要点 | 本文改成 | 为什么 |
|---|---|---|---|
| §2.2 执行方式 | Node 子进程 + stdio NDJSON + QuickJS-WASM | Starlark，引擎二进制起子进程 | 病灶一 |
| §6 JavaScript 契约 | `agent/parallel/pipeline/phase/log/args`，`await`，`FlowAgentError` | Starlark 契约（§3.3）：同步调用、`map_agent`、没有异常；逐项结果带调用身份，可选 `strict` 全组失败策略 | 语言换了；同步调用让「漏写 await」这类错误不再存在；日志可直接追踪到调用行 |
| §6.2 `key` | 同一 Flow 内不得重复，运行时查库 | 调用点的名字；同一个字面量只能写在一个调用上，开跑前查 | 循环和扇出需要重复的 `key`（§1.1） |
| §6.3、§9.1 的上限 | 预算与结果上限放进 `limits` 交给 runner 计数 | 引擎在受理调用的事务里与结算时裁决（§4.2） | v1 的引擎不查；复用由引擎判断之后宿主数不准（§1.1） |
| §7 求值 step 协议 | 每轮一个结果输入、排空作业、整批提交、确认后再下一轮 | 取消。恢复改为按调用序号把已存结果回放（§4.3） | 没有异步代码就不需要「排空」；确定性由语言保证 |
| §8.1、§2.1 第 8 条 | 一次 Flow 一份不可变脚本，不做 revision | 脚本多版本、只增不改（§5） | 病灶二 |
| §8.2 `flow_agent_calls` 的约束 | `(flow_id, call_seq)` 唯一；`node_key` 部分唯一索引 | `(flow_id, rev, call_seq)` 唯一；删 `node_key` 唯一索引 | 多版本；`key` 不再全 Flow 唯一 |
| §8.3 `flow_steps` 表 | 保存求值 step | 删除 | 没有求值 step |
| §8.4 `flow_events` | `UNIQUE (flow_id, event_seq)`，kind 词表 13 种 | 加 `rev`、`event_no` 两列，宿主事件回放时按它去重；词表增五个，旧值保留 | 回放会重发 `phase`、`log`（§4.3） |
| §6.3 资源保护 | runner 必须置于专用 seatbelt/bwrap | 不要求操作系统沙箱；资源上限保留，并补「累计 CPU 时间上限」 | Starlark 没有文件/网络能力；而步数上限管不了单步开销（§3.5） |
| §3.2 脚本内提问 | 需要业务澄清时结束 Flow，由主 Agent 追问 | **本期不改**。Flow 会话提供控制、改方向和处理项协助，不是脚本向人提问 | 脚本主动提问另立方案 |
| §9.4 同一 Flow 内重规划 | 不修改历史脚本，靠跳过/追加未来工作 | 新工作用新增脚本版本表达，旧版本和旧调用原样保留；恢复也可不走新版本，由父会话主 ReAct 普通修复或新建 Flow | 与多版本合并成一套机制，同时不强迫所有失败都改脚本 |
| §6.2 严格结果与失败处理 | schema 失败不自动重新执行模型或工具 | 仍不自动重试，但保留原始 `resultText`、`executionStatus` 与 `outputStatus`；机器 `ok` 不被文本里的 `success` 推翻 | 让恢复模型能判断实际工作是否已完成，同时不把坏输出当成功缓存 |
| §13 不变量 9 | 确定性靠「排空 Promise 作业并整批提交」 | 确定性来自语言（无时间/随机/IO、字典插入序）加每个调用按序号核对内容 | 同上 |
| §12.2 页面 | 历史可按 stepSeq 展开每个 step | step 视图下线，改为版本时间线和会话 | 没有求值 step |
| §14.2 第 8 条 | 纯 JS 死循环靠沙箱、心跳失联和用户停止 | 语言写不出 `while` 和无限递归；对抗用例换成 §13.2 的四条 | 威胁模型变了 |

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
| 12 | 回放时七种调用行状态逐个写明怎么处理；崩溃窗口补两行 | §4.3、§4.4 |
| 13 | 失败分类：哪些自动修、哪些不修。初稿漏了「子代理业务失败」和「调用请求被引擎拒绝」两类；恢复模型拿到的输入设上限 | §5.3、§5.5 |
| 14 | 同一 Flow 至多一个待应用的版本；把 Flow 置回 `queued` 的三条路径都先应用它 | §5.4 |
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
引擎进程
  └─ 对账循环：领取 Flow，为它起一个 driver（goroutine）
       └─ 监督进程（flowsup 的隐藏模式，v1 现有）：限速、RSS 采样超限杀组、Linux cgroup
            └─ 脚本宿主（同一个引擎二进制的另一个隐藏模式，新增）：执行 Starlark
                 读 stdin 一行 start → 执行脚本
                 每次 agent()/map_agent()：往 stdout 写一行或一组请求，阻塞等响应
                 结束写一行 done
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

1. driver 起监督进程；监督进程起宿主，经 c 报 `pid <进程组号>`。
2. driver 经 a 发一行 `start`；监督进程抄到 a′；宿主解析并开始执行。
3. 宿主执行到 `agent()`，往 b 写一行 `call`，然后阻塞。这行直达引擎，监督进程不读 b。
4. driver 在一个短事务里插入调用行，提交后在引擎的 worker 里起子代理 run（§4.2）。
5. 等待期间：宿主每 5 秒往 b 写 `heartbeat`，driver 只更新心跳时间；监督进程在 macOS 上每 100 毫秒 CONT/STOP 一次、每 50 毫秒读一次 RSS。
6. 子代理 run 结束。对账循环读出它的终态，校验结果，写进调用行；driver 按短周期轮询读到（§4.2，不用 channel、不用通知）。
7. driver 读出结果，经 a 发一行 `result`；监督进程抄到 a′；宿主的读协程把它交给阻塞中的 `agent()`，脚本继续。
8. 脚本结束，宿主往 b 写 `done` 后退出。driver 在一个事务里写最终结果与终态；监督进程经 c 报 `exit 0`，然后自己也退出。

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
    "callId": "fl_01J…:1:5",       # <flowId>:<rev>:<callSeq>，引擎生成
    "rev": 1,
    "callSeq": 5,
    "agent": "researcher",
    "key": "research",
    "label": "调研第 5 个主题",
    "ok": False,
    "error": {"code": "agent_error", "message": "子代理执行以 error 结束"},
}
```

`rev、callSeq、agent、key、label` 来自引擎受理的调用行与宿主保存的请求；`callId` 由引擎随结果下发，宿主不能自行编造。成功项没有 `error`，非复用项没有 `originCallId`。一个第 2 版复用成功的对象则是 `{callId:"fl_01J…:2:3", originCallId:"fl_01J…:1:3", rev:2, callSeq:3, …, ok:True, value:…}`；失败结果不能被复用，所以不会带 `originCallId`。`schema` 只校验 `value`，不校验这层信封。**脚本和恢复模型都不能传入 `callId` 指定复用哪次调用**；跨版本复用仍只按 §5.2 由引擎裁决，`callId` 只用于日志、页面和修复上下文。

**原始结果文本与状态标记。** `agent(optional=True)` 与 `map_agent` 的结果对象还带有 `executionStatus`、`outputStatus`，并在 schema 失败时保留原始 `resultText`。三个标记各回答一个问题，不能互相代替：

| 字段 | 值与含义 |
|---|---|
| `executionStatus` | 子 run 的真实终态：`complete` / `error` / `stopped`。它只说明执行怎么结束，不说明输出能不能用 |
| `outputStatus` | 没要求 schema 时为 `not_requested`；要求 schema 后为 `valid` 或 `invalid`。它由 Go 校验器决定 |
| `ok` | 这次调用是否产生了**可供脚本按契约消费、可供后续版本复用**的成功结果。只有执行与输出都满足现有成功条件才为 `True` |

没有 schema 时，`value` 就是最终文本。schema 有效时，`value` 是校验后的值，原始文本可用 `flow_call_result(callId)` 回读。schema 失败时，`value` 缺失、`ok=False`、`outputStatus="invalid"`，但 `resultText` 原样保留；例如：

```python
{
    "callId": "fl_01J…:1:5", "rev": 1, "callSeq": 5,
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
- `agent()` 失败（子代理业务失败、结果不合 schema、被放弃的未知副作用调用）：**默认让脚本当场失败**，错误码和消息就是这次调用的。显式写 `optional=True` 才改为返回与 `map_agent` 单项相同的完整结果对象：成功时带 `{callId, rev, callSeq, agent, key, label, executionStatus, outputStatus, ok: True, value: …}`，失败时带 `{callId, rev, callSeq, agent, key, label, executionStatus, outputStatus, ok: False, error: {code, message}}`，schema 失败另带 `resultText`，复用项另带 `originCallId`。默认直接失败，是为了防止失败对象被不经检查地拼进下一个子代理的提示词。
- 调用请求本身不合法（prompt 超长、schema 编译不过、子代理不在名单里）：`optional=True` 也不吞，脚本照样失败。这是脚本的错，不是子代理的结局（§5.5）。
- `map_agent()`：按 `prompts` 每项起一个子代理，引擎按 `concurrency` 并发执行，**等全部结束后**按输入顺序返回结果对象列表。它从不提前中止，**每一项固定是带调用身份的结果对象**——成功时为 `{callId, rev, callSeq, agent, key, label, executionStatus, outputStatus, ok: True, value: …}`，失败时为 `{callId, rev, callSeq, agent, key, label, executionStatus, outputStatus, ok: False, error: {code, message}}`，schema 失败另带 `resultText`，复用项另带 `originCallId`，相当于每一项都写了 `optional=True`；`map_agent` 没有 `optional` 参数。默认 `strict=False` 时，某一项失败不结束脚本，由脚本自己决定怎么处理（下面的例子里演示）。`strict=True` 时也先等全组落定，但只要有一项失败，引擎就不返回列表，改发 `abort {code: "strict_group_failed", failedCallIds: [...]}`；这是脚本作者显式选择的全组失败策略，进入自动恢复。另一个例外是**整组被拒**（§4.2：子代理名不在名单里、某项 prompt 超长、schema 编译不过、预算超限）：一行都不插入，宿主收到 `abort`，脚本当场失败——那是脚本写错了，不是某一项的结局。
- `phase()`、`log()`、`print()`：各写一条执行历史（`flow_events`），不产生子代理。`print` 是给模型带进来的 Python 调试习惯留的出口。

`map_agent` 部分失败长什么样（12 个主题，第 5 项子代理失败、第 9 项不合 schema，其余成功）：

```python
reviews = map_agent("researcher", ["调研 " + t for t in topics], key = "research", schema = TOPIC_SCHEMA)

# reviews 与 prompts 等长，顺序固定等于 topics 的顺序，不按完成先后排序。
# reviews[0] == {
#     "callId": "fl_01J…:1:1", "rev": 1, "callSeq": 1,
#     "agent": "researcher", "key": "research", "label": "",
#     "ok": True, "value": {"title": "…", "summary": "…"},
# }
# reviews[4] == {
#     "callId": "fl_01J…:1:5", "rev": 1, "callSeq": 5,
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
| 起过子代理的调用（跨所有版本，含 `call_budget_base`） | 64 | 引擎受理调用时，数库里的调用行并加继承基数 | 同上；恢复新建 Flow 继承基数，不能重置 |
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

检查不过，把全部问题（各带文件行号和列号）作为工具结果回给规划模型，模型改了重提；**同一个 run 最多重提 3 次**，次数由程序从这场 run 的工具调用记录里数。第 3 次仍不过，工具不再检查、直接拒绝并告诉模型停止提交；规划 run 用文字向用户说明脚本没能通过检查，附最后一条错误。此时 Flow 没有创建，一个子代理都没起。检查很便宜：65 KiB 的脚本，三步合计约 2 毫秒（实测，§3.5）。恢复 run 和改方向的 run 提交新版本时走同一套检查，重提次数同样计 3 次。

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

1. **真实规划模型写 Starlark 的一次通过率**（施工包一的第一道门槛）：取至少 20 个真实目标，统计「3 次提交内产出可运行脚本」的比例。门槛值由用户定；建议不低于 90%，不达标就回退 Python 子进程，其余设计不变。这个实验不改仓库代码，可以在点头之前先做（§12）。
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
  type = cancel           {reason}          暂停、停止、进入 needs_review、driver 关闭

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
- `callId = <flowId>:<rev>:<callSeq>`，由引擎随 `result` 下发。宿主把它与自己保存的 `rev、seq、agent、key、label` 合成 §3.3 的结果对象；复用行另带 `originCallId`。脚本不能反向提交 `callId`。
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
   - 没有这一行：施工包二先按 §5.2 判断是不是复用，是就插入 `reused` 行。不是就校验请求——子代理在 `allowAgents` 内、prompt 非空且不超过 32 KiB、key 与 label 不超长、schema 能被 Go 校验器编译、`concurrency` 在 1–8——并数预算：**`call_budget_base` + 本 Flow 已起过子代理的调用行数 + 本组要真实执行的行数 ≤ 64**。任何一项不过，**整组一行都不插入**，发 `abort`（预算用尽，或请求被拒）。都通过才插入 `queued` 行，提交。
3. 事务提交后才动执行：`queued` 起子代理（v1 的 `flowLaunchOneCall` 一族），同时在跑的超过 8 个时多出的留在 `queued`（v1 `flowLaunchQueuedCalls` 补位）；`running` 接回已有的子 run；`cancelled` 改回 `queued` 重新起；已落定的读出存着的结果。v1 的规矩不变：模型与工具运行期间不持有数据库事务。
4. 子代理落定后，对账循环读出子 run 的终态，校验结果（schema 照 v1；新增：不超过 256 KiB），把结果或错误写进调用行（v1 的 `flowSettleCall` 一族）。调用行同时保存 `executionStatus`、`outputStatus` 与原始 `resultText`；schema 失败只记 `output_schema_mismatch`，**不自动重试模型或工具，也不丢弃原始文本**。这一步发生在子 run 所在副本的循环里，driver 可能在另一个副本上。
5. driver 等这次调用落定时**不用进程内 channel 唤醒，也不靠任何通知**：按一个短轮询周期（施工包定值，建议 300–500ms）重读该调用行，落定了就经 a 发 `result`；等待期间照常读宿主的心跳与事件。driver 中途崩溃、换副本领取后，同样靠重读调用行恢复，语义不变。

PG 是执行状态正本，driver 拿结果只有「重读调用行」一条路：不用 `chan` 等待者（多副本下结算者与 driver 不在同一进程，channel 本来就够不着），也不用 PG `LISTEN/NOTIFY`（通知会丢、断线要重建订阅，反正得有轮询兜底，不如只留轮询）。代价是结果到达多一个轮询周期的延迟（亚秒级），换等待面为零。

「调用内容」指 agent、prompt、schema 三项（schema 按规范化后的 JSON 比较）。key 和 label 只用于显示，`concurrency` 是执行安排，`strict` 是失败策略，都不参与比对。`callId` 每版由引擎重新签发，也不是复用依据；跨版本的来源关系只看 `originCallId`。

**为什么预算和上限要在引擎的事务里裁决。** v1 把 64 次预算和 256 KiB 结果上限放进 `limits` 交给 runner 计数，引擎不查（§1.1）。本文的复用是引擎在库里判断的，宿主不知道哪些调用会被复用，数不准。放在受理事务里数库里的行，多副本、崩溃重启、换版本都数得对。宿主可以提前报错，但不算数。

**为什么扇出组要整组受理。** 12 项的 `map_agent` 只剩 5 次预算：逐项受理的话，前 5 项插入并起跑、第 6 项才发现超限——5 个子代理白跑；而且先起几个取决于管道里一次读到几行，同样的事每次结果不同。收齐一组再判断，超限就是一个都不起。

### 4.3 崩溃恢复：同一版内按序号回放

v1 是「显式继续」：引擎崩溃后 Flow 显示 `interrupted`，用户点继续才恢复。这条不变。「点继续」是 Flow 详情页上的按钮，调 `POST /api/flows/:id/resume`（请求不带正文）；它只把状态改回 `queued`，不起任何 run，不花模型额度。恢复过程：

```text
新 driver 领取（代次 +1）
  → 起一个新的脚本宿主，发 start（同一版脚本）
  → 脚本从第一行重新执行，每发一个 call，引擎按库里那一行（同版本、同序号）的状态处理（见下表）
  → 脚本走到上次没到的地方，继续发新的调用
```

| 回放时这一行的状态 | 引擎怎么做 | 不这么做会怎样 |
|---|---|---|
| `succeeded`（施工包二起含 `reused`） | 立刻把存着的结果回给宿主，子代理不重跑 | 做完的活再做一遍 |
| `queued` | 这一行还没起过子代理：现在起 | 卡在这个调用上 |
| `running` | 接回已有的子 run，等它落定后回结果 | 起第二个子代理做同一件事 |
| `failed` | 把存着的失败（码与消息）原样回给宿主，不自动重试（v1 规矩） | 把失败当成没做过而重试 |
| `outcome_unknown` | 不会出现：还有没解决的处理项时，点继续会回 409，宿主起不来 | — |
| `cancelled` | 只可能是停止时还没轮到的调用：同一行改回 `queued`，重新起子代理。v1 没有这条路径（§1.1） | 这些调用永远轮不到 |

每发一个 `call`，引擎都把它的内容与库里同序号的行比对。语言是确定的，同样的脚本配同样的已存结果，不该发出不同的请求；一旦不同就是程序缺陷，发 `abort {replay_mismatch}`，Flow 以 `replay_mismatch` 失败，有差异的请求不执行。

`phase`、`log` 事件按 `(flow_id, rev, eventNo)` 去重。回放时宿主重发同一批事件，库里不出现重复；宿主在 `event` 之后发出的下一行被处理之前，这条事件已经落库。

没有 v1 的「逐步比对整批行为」。比对只剩每个调用的内容与每条事件的序号。它们不是恢复的依据——恢复的依据是库里按序号存着的结果——它们的作用是把任何可能的程序缺陷变成明确的失败。

**用户怎么知道 Flow 中断了。** v1 不会主动告诉用户。`flow_finished` 通知只在 `failed` 和 `succeeded` 时发；`interrupted` 是读接口现算出来的，库里没有对应的行；现有的「待处理」聚合（`TaskAttention`，`agent_task_attention.go`）只收 Task 与编排组，不收 Flow。结果是引擎重启之后，所有在跑的 Flow 都静默停住，直到用户自己点开某张 Flow 卡才看到「中断（需显式继续）」；在父会话里等交付的用户等不到任何消息。这一点初稿照抄了 v1，没有处理。本文的默认选择（§2.2，待确认）：对账循环发现「租约已过期、状态还需要 driver」的 Flow 时，把它列进「待处理」聚合，页面上出提醒，点开直达 Flow 详情页；「继续」仍然由用户点。

### 4.4 崩溃窗口

每个窗口都按 PG 里的状态收敛，验收时逐个用 `kill -9` 打一遍：

| 崩溃时刻 | 重启后怎么收敛 |
|---|---|
| 宿主已发 `call`，引擎还没插入调用行 | 宿主重跑脚本，重新发这个 `seq`，此时插入并执行 |
| 扇出组只到了一部分 `call` 行 | 引擎没处理这一组，一行都没插入；宿主重跑时整组重发 |
| 调用行已插入，子代理还没起 | 对账循环把 `queued` 行起起来（v1 `flowLaunchQueuedCalls`） |
| 子代理运行中 | 按 v1：租约过期的子 run 接管；有未知副作用先登记处理项、进 `needs_review` |
| 子代理已落定，结果还没写进调用行 | 对账循环读子 run 终态补写（v1 现有） |
| 结果已写，还没发给宿主 | 宿主重跑，发同一个 `seq`，引擎读出已存结果回给它 |
| 宿主已拿到结果，在下一步之前崩 | 同上 |
| `event` 已发出，还没落库 | 宿主重跑时重发，按 `eventNo` 去重 |
| 新版本行已插入，还没切到 `current_rev`（施工包二） | 插入与切换要么在同一个事务里（立即切换），要么留一行待应用的版本由对账循环切（§5.4）；不存在丢了版本行的窗口 |
| 恢复 run 已创建还没开始 / 中途崩（施工包二） | 是普通 run，走现有 run 的租约与恢复；`repair_run_id` 已落库，对账循环不会重复起 |

### 4.5 暂停、停止、失联、资源超限

- **暂停**（v1 的行为，按代码写）：状态变 `pausing`；driver 发现后不再受理新的 `call`，给宿主发 `cancel {reason: "paused"}`；宿主退出后 driver 立刻把状态写成 `paused`（`flow_service.go:318–325`）。**在途的子代理不打断**：它们继续跑，结果由对账循环写进调用行。所以 `paused` 只说明「脚本不再执行」，不说明「没有子代理在跑」。继续时按 §4.3 回放。
- **停止**：状态变 `stopping`；取消宿主，并请求停止在途子代理（v1 `stopFlowChildren`）；还没轮到的调用行置 `cancelled`；状态变 `stopped`。已存的结果与历史保留。停止后不会被任何流程自动复活，要继续只能用户显式点；点了继续，`cancelled` 的行按 §4.3 重新执行。
- **进入 `needs_review`**：取消宿主（脚本正阻塞在那个调用上）；全部处理项解决后变 `paused`；用户点继续才回放。v1 规矩不变。
- **失联**：宿主进程活着就每隔 `flow-heartbeat` 发一条心跳（§4.1）；引擎超过 15 秒没收到，就在读侧派生 `unresponsive`。不自动换 driver，不自动按时间杀。
- **资源超限**：步数、CPU 时间由宿主自己终止，回 `done {state: resource}`；内存由监督进程杀掉整组并经控制通道上报（v1 的 `resource_exhausted`），driver 把它当成同一种结束。Flow 的处理见 §5.3（属于「错在脚本里」，进自动恢复；施工包二落地前是直接 `failed`）。

## 5. 脚本多版本：出错自动恢复与用户改方向

### 5.1 数据

```text
flow_script_revisions                 新表，只增不改（施工包一建表；施工包二启用 repair / steer 与待应用语义）
  flow_id / rev                       主键 (flow_id, rev)，rev 从 1 起
  script                              这一版的 Starlark 源码
  source                              plan（start_flow 提交的首版）/ repair / steer
  cause_json                          repair：错误码、消息、回溯；steer：发起的 run 与用户原话
  created_by_run_id                   提交它的那个 run；(flow_id, created_by_run_id) 唯一，
                                      防止工具结果丢失后 run 恢复时重复提交
  applied_at                          为空表示已接受、还没切过去（§5.4）；同一 Flow 至多一行为空（部分唯一索引）

flow_runs                             改动
  + current_rev                       当前执行的版本号；0 表示 v1 的存量 Flow
  + auto_repairs                      已用掉的自动恢复次数；恢复新建 Flow 时继承旧值（施工包二）
  + repair_run_id                     当前这次自动恢复的父会话 run，为空表示还没起（施工包二）
  + recovery_of                       恢复新建 Flow 时指向旧 Flow；普通创建为空（施工包二）
  + call_budget_base                  恢复新建 Flow 时继承旧 Flow 已用调用预算；普通创建为 0（施工包二）
  + control_session_id                Flow 会话（施工包二）
  + status 新值 repairing（施工包二）
  script 列                           本文落地后的 Flow 不再写它；详情里的脚本从版本表读当前版

flow_agent_calls                      改动
  + rev                               这个请求属于哪一版；存量 v1 行为 0
  + group_seq / group_item            扇出组的序号与项的下标；普通调用与存量行为空
  + origin_call_id                    仅 reused 行有值（施工包二）
  + execution_status                  子 run 的真实终态：complete / error / stopped
  + output_status                     not_requested / valid / invalid，由 Go schema 校验器决定
  + raw_result_text                   子代理原始最终文本；schema 失败也保留，不据此改机器 ok
  + status 新值 reused（施工包二）
  唯一约束                            (flow_id, call_seq) 改为 (flow_id, rev, call_seq)
  - node_key 的部分唯一索引            删除（key 不再全 Flow 唯一，§3.3）
  - created_step_seq、settled_step_seq 与 flow_agent_calls_ready 索引   删除（都指向被删的 flow_steps）

flow_events                           改动
  + rev                               属于哪一版；引擎写的事件记当前版，存量为 0
  + event_no                          宿主事件的序号；引擎写的事件为空。(flow_id, rev, event_no) 部分唯一
  kind 的 CHECK 约束                   取并集：旧值保留（存量历史要能读），新增 §5.6 的六个

flow_steps                            删除
```

**两个施工包怎么分这些表结构。** 施工包一把表的形状一次建齐：版本表、`current_rev`、调用行的 `rev` 与新唯一约束、去掉 step 相关的列和索引、事件的 `rev` 与 `event_no`。理由是唯一约束 `(flow_id, call_seq)` 改成 `(flow_id, rev, call_seq)` 是一次改存量的迁移，做两遍（先加 `rev` 再改约束）比做一遍风险大；而施工包一的详情页本来就要从版本表读脚本。施工包二只加列和状态值（`origin_call_id`、`reused`、`auto_repairs`、`repair_run_id`、`recovery_of`、`call_budget_base`、`control_session_id`、`repairing`）和它们的逻辑，不再改唯一约束；`execution_status`、`output_status` 与 `raw_result_text` 随施工包一的调用落定一起建齐。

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

复用行写 `origin_call_id`，指向最初执行它的那一行（沿 `reused` 链找到不是 `reused` 的那一行），结果从那一行读，自己不起子代理。新版结果对象里的 `callId` 仍按新版 `rev/callSeq` 签发，`originCallId` 才是旧调用的身份；页面在它旁边标「复用自第 R−1 版」。脚本不能用 `callId` 或 `originCallId` 请求复用，它们只是可追溯的展示与日志字段。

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

**预算怎么算。** 起过子代理的调用行（`reused` 行、从未启动就被取消的行都不算）跨所有版本累计不超过 64 次；自动恢复和用户改方向都不重置预算。恢复新建 Flow 时把旧 Flow 的已用数写进 `call_budget_base`，新 Flow 按「继承基数 + 自己真实执行的调用」继续算，不能通过换 `flowId` 重置。

### 5.3 失败后的恢复 ReAct

这里恢复的**不一定是脚本**。引擎不自动重试任何已失败的子代理，而是把失败原因、调用身份和原始结果交给**父会话**里的一场恢复 run，由主 ReAct 综合判断下一步。可以进入恢复的包括：脚本运行期错误、调用请求被引擎拒绝、默认 `agent()` 的子代理业务失败、`strict=True` 组失败、计算步数 / CPU / 内存超限。非 strict 的 `map_agent` 项失败已经交给脚本处理，只有脚本随后也失败时才进入本节。§5.5 列出的类别不进入自动恢复。

**恢复过程：**

1. 脚本以 `thrown` 或 `resource` 结束（含引擎发出的 `abort`），或默认 `agent()` 因子代理业务失败而结束。引擎在一个事务里写 `failed` 事件，再按 §5.5 判断：可恢复且 `auto_repairs < 2` 时置 `repairing`；否则置 `failed` 并发终态通知。这里的 `auto_repairs` 是**已经创建的恢复 run 数**，不是改脚本次数。
2. 对账循环看到 `repairing` 且 `repair_run_id` 为空的 Flow：如果**父会话**有活 run，这一轮跳过；否则在同一事务里于父会话创建恢复 run、写 `repair_run_id`，并把 `auto_repairs + 1`。恢复 run 由引擎发起，不需要用户先说话。它使用父会话主 Agent 的完整普通工具面（Todo、文件、bash 等），另加 `flow_overview / flow_calls / flow_script / flow_history / flow_call_result / flow_submit_revision / flow_finish_recovery` 与恢复专用的 `start_flow`。它拿到：
   - 目标、当前版本号、错误原文；完整旧脚本通过 `flow_script` 按需读取，不把 64 KiB 脚本硬塞进首条提示词；
   - 全部调用的 `callId`、`originCallId`、版本、序号、组、子代理、`key`、`label`、机器 `ok`、`executionStatus`、`outputStatus`、错误码和结果开头 500 字符；`strict_group_failed` 另给 `failedCallIds`；
   - §5.2 的复用规则，以及「`resultText` 只是判断材料，不是成功证明」。需要看完整原始输出时，用 `flow_call_result(callId)` 读取全文、schema 错误和执行／输出状态。
3. 恢复模型从下表选一条路。引擎只执行选择，不替它判断文本里的 `success` 是否可信：

| 恢复模型的选择 | 引擎做什么 | 旧 Flow 与预算 |
|---|---|---|
| **改当前 Flow 脚本** | `flow_submit_revision` 做 §3.4 检查；通过后插入 `source=repair` 的新版、切 `current_rev`、清空 `repair_run_id`、状态置 `queued`，恢复 run 结束 | 旧 Flow 继续；`ok=True` 的旧调用按 §5.2 复用，失败调用只有新版再次发出时才执行。预算不重置 |
| **普通模式修复** | 先调 `flow_finish_recovery(mode="normal", note)`：旧 Flow 置 `failed`、清空 `repair_run_id`、写 `recovery_decided`；随后恢复 run 在父会话继续用 Todo、文件、bash 等普通工具 | 旧 Flow 保持失败，不把普通模式的结果冒充成它成功；产出走普通 run 的文件与交付，不走 doc/89 的 Flow 发布 |
| **新建 Flow** | 调恢复专用 `start_flow(..., recoveryOf=oldFlowId)`；同一事务把旧 Flow 置 `failed`、清空 `repair_run_id`、记录新旧链接，创建并排队新 Flow | 新 Flow 有新 `flowId` 与控制会话，**不继承旧成功缓存**；想复用旧结果应选改当前脚本。新 Flow 继承旧 Flow 的 `auto_repairs` 与已用调用预算，不能借新建重置上限 |
| **问用户** | 用现有 `ask_user` 挂起恢复 run | 旧 Flow 保持 `repairing`、不发通知；用户回答后再选上面一条路 |
| **不再修** | 调 `flow_finish_recovery(mode="none", note)`，恢复 run 说明原因后结束 | 旧 Flow 置 `failed`、写 `recovery_decided`，按版本只通知一次 |

   选择「普通模式」或「新建 Flow」之前，恢复模型必须先把判断写进 `note`：哪些调用机器上成功、哪些只是文本声称成功、准备怎么避免重复副作用。任何再次执行子代理的动作都是模型**显式选择的新动作**，生成新的 `callId` 并计预算；引擎没有隐式重试。
4. 改当前脚本成功入队后，对账循环领取旧 Flow，起新宿主执行新版，按 §5.2 复用。新建 Flow 则走自己的规划、执行与交付链。

**没它会怎样**：就是 §1 病灶二的第二个场景——第 14 行一处下标错误，让已经跑完的 5 个子代理作废，用户手动重发；以及 schema 失败时，明明文本和文件能证明工作已完成，却只能机械地再跑一遍。

**恢复不成**：恢复 run 被用户停止、模型不可用、连续三次交不出合法脚本、崩溃后无法续跑，或恢复次数用完，旧 Flow 置 `failed` 并只通知一次（写 `repair_failed`）。用户仍然可以在 Flow 会话里改方向（§5.4，不计入恢复 run 次数）。

**恢复 run 和用户对话撞车。** 一个会话同时只有一个活 run（§6.5），恢复 run 占用的是父会话这个位置：父会话忙时恢复排队；Flow 会话仍可查看状态和控制 Flow。`repairing` 期间用户提交或确认改方向会被拒（§5.4），等恢复 run 结束再改，避免一个恢复决定与一个待应用版本竞争。

### 5.4 用户改方向

用户在 Flow 会话里说一句话（「第 3 个主题换成 X，其余继续」）。会话里的模型读出当前脚本，写出新版，调用 `flow_submit_revision(script, note)`。这是用户触发的版本（`source = steer`），不计入自动恢复次数，受同一个 64 次预算约束。

顺序是**先确认、后改动**：

1. 工具做开跑前检查、算出两版脚本的差异，写下确认问题并挂起。**这一步不碰 Flow**：不插版本行，不改状态。
2. 页面显示差异和一句说明（「前面的调用内容不变，会直接复用结果」）。用户点确认。
3. 工具继续执行，**重新读一遍 Flow 的状态**，按下面的表处理。用户点确认到这一步之间，Flow 可能已经结束或进入了别的状态；状态不允许就回失败，把原因告诉模型，Flow 仍然没动。
4. 用户拒绝或改口：把决定作为工具结果回给模型。Flow 全程没动过。

确认时的处理：

| 确认时 Flow 的状态 | 结果 |
|---|---|
| `failed` | 立即切换到新版，状态置 `queued` |
| `stopped` | 立即切换到新版，状态保持 `stopped`；用户点继续才执行新版 |
| `running`、`pausing`、`paused` | 插入一行待应用的版本（`applied_at` 为空）；`running` 的置 `pausing`。对账循环在「`paused` 且当前版没有 `running`、`outcome_unknown` 的调用行」时切过去：旧版还没开始的 `queued` 行置 `cancelled`，`current_rev` 切到新版，写 `applied_at`，状态置 `queued` |
| `repairing`、`needs_review`、`stopping`、`succeeded` | 拒绝，回状态冲突。`repairing` 等自动恢复结束；`needs_review` 先处理完再重新提交；`succeeded` 见 §2.2 |
| 已经有一行待应用的版本 | 拒绝：同一时间只接受一个 |

**为什么切版本要等在途调用落定。** §4.5 说过，`paused` 不等于没有子代理在跑。如果在途的子代理还在改文件时就切到新版，新版的真实调用会和旧版的在途调用同时作用于同一批文件。所以切换条件是「`paused` 且没有在途调用」；在途的那些会跑完并把结果存进调用行，新版按 §5.2 复用它们。

**待应用的版本不会被绕过。** 把 Flow 置回 `queued` 的路径有三条——对账循环切版本、用户点继续（`ResumeFlow`）、上表里的立即切换——前两条在同一个事务里先应用待应用的版本。用户在 `paused` 时直接点了「继续」而没有等切换，执行的也是新版。

### 5.5 不进入自动恢复的类别

默认 `agent()` 的子代理业务失败（包括 `output_schema_mismatch`）与 `strict_group_failed` 都可以进入 §5.3 的恢复 ReAct；这里的「恢复」不等于重试，恢复模型可以只读原始文本和普通现场后选择不再执行任何子代理。非 strict 的 `map_agent` 项失败不直接触发恢复，因为脚本已经收到逐项结果并可以继续决策。

| 类别 | 例子 | 为什么不自动恢复 | 怎么收场 |
|---|---|---|---|
| 未知副作用 | `needs_review` | 子代理可能有动作已经发生而结果不明，重跑等于把副作用做两遍 | 人先处理（v1 规矩） |
| 用户停止、暂停 | `stopped`、`paused` | 停止后不能被任何流程复活 | 用户显式继续 |
| 宿主或引擎故障 | 宿主起不来、协议错误、PG 写失败、driver 租约丢失 | 不是脚本或业务结果的错 | 走现有恢复路径 |
| 预算用尽 | 已起过 64 个子代理 | 恢复或新建都不能重置预算 | `failed`，告知已用 64 次 |
| 重放不一致 | `replay_mismatch` | 是程序的缺陷，改脚本或普通修复都不能抹掉 | `failed`，保留历史供诊断 |

「调用请求被引擎拒绝」（prompt 超长、schema 编译不过、子代理不在名单里、`concurrency` 越界）和「子代理业务失败」仍是两类输入：前者通常要改脚本，后者更需要先读 `resultText` 与现场再决定。§3.4 的开跑前检查已经把前一类里能静态看出来的部分拦在了创建之前，剩下的是参数里带了变量、要到运行期才知道的那部分。

`strict_group_failed` 只是进入恢复 ReAct 的一种触发方式，不再强制生成下一版脚本。恢复模型必须看到 `failedCallIds` 和各项原始错误；它可以改当前脚本、普通修复、新建 Flow、问用户或放弃。成功项仍按 §5.2 复用，失败项只有在新版再次发出时才重新执行，64 次预算与两次恢复上限都不重置。

### 5.6 状态与事件的增减

Flow 状态新增 `repairing`；派生的 `interrupted`、`unresponsive` 不变。`repairing` 不持有 driver 租约。

执行历史（`flow_events.kind`）：不再产生 `step_accepted`、`replayed`（约束里的旧值保留，存量 Flow 的历史照常可读）；新增 `revision_created {rev, source, cause}`、`revision_applied {rev}`、`call_reused {rev, callSeq, originCallId}`、`repair_started {attempt}`、`repair_failed {reason}`、`recovery_decided {decision, note, newFlowId?}`。`strict_group_failed` 复用现有 `failed` 事件，payload 带 `group` 与 `failedCallIds`，不另增 kind。页面上的历史默认显示当前版，可以切到旧版。

## 6. Flow 会话

### 6.1 它解决什么

§1 病灶三。链路：用户在父会话点 Flow 卡 → 打开 Flow 会话 → 输入一句话 → 会话里的模型调用 Flow 的操作或提交新版本 → 页面显示结果。上游是父会话里的 Flow 卡，下游是现有的 Flow 接口（暂停、继续、停止、处理项、版本）。

### 6.2 数据与归属

- `sessions` 新增一列 `parent_session_id`（可空；普通聊天为空），新增一种 `kind = 'flow'`。`flow_runs` 新增 `control_session_id`（唯一），一个 Flow 对应一个会话。
- 会话在 `start_flow` 的同一个事务里创建，标题取目标的前一段。租户、用户、项目继承父会话。
- 会话列表本来就只列 `kind = 'chat'`（`session_access.go:79`），所以它不会出现在侧栏的聊天树里；入口是父会话的 Flow 卡和工作区的 Flow 列表。
- 父会话或项目被删，Flow 会话随之删除（沿用 doc/37 与 v1 的清扫规则）。Flow 会话没有单独的删除入口。

### 6.3 会话里的模型做什么、不做什么

会话里的每条消息是一个普通 run（复用现有的 run 创建与帧流），装配的是一份专用系统指令和一组 Flow 工具。工具在服务端调用的是与 HTTP 端点相同的存储函数，权限、状态机、版本冲突检查全部照旧。模型用的是租户默认配置，和普通聊天一样。

| 类别 | 工具 | 说明 |
|---|---|---|
| 只读 | `flow_overview`、`flow_calls`、`flow_script`、`flow_history`、`flow_incidents`、`flow_call_result(callId)` | 回答「现在卡在哪、花了多少调用、脚本长什么样」；按 `callId` 回读完整 `resultText`、schema 错误、`executionStatus` 与 `outputStatus` |
| 只读 | `file_sha256(path)` | 限定在项目目录内，帮用户取文件当前的哈希 |
| 控制 | `flow_pause`、`flow_resume` | 同端点。用户在 Flow 会话里说「继续」，模型调用的就是详情页那个按钮背后的同一个接口；按钮本身保留 |
| 控制，需确认 | `flow_stop` | 工具内先发一个确认问题，人点了才执行 |
| 处理项，需确认 | `flow_resolve_incident` | 同上；证据仍由程序校验（路径加 SHA-256，或 journal 里的真实工具结果） |
| 改方向，需确认 | `flow_submit_revision` | 用户对话里提交的版本先出差异、等确认（§5.4）；恢复 run 里提交的版本直接生效（§5.3） |

四条不能交给模型的：

1. **证据的判定**。模型只帮用户把证据组织好并提交，校验是程序做的，模型不能「相信用户说没问题」。
2. **不可逆的操作**。停止、放弃整个调用、切换脚本版本，都要人点确认。
3. **讨论任务内容**。它是 Flow 的控制台，不是任务助手；想聊调研内容，回父会话或看发布出的文件。
4. **脚本向人提问**。本期不做（§6.6）。

「需确认」的实现：工具内部写一条 `run_questions`（新增一种 kind），run 挂起等人；同意则继续执行，拒绝或修改则把决定作为工具结果回给模型。run 挂起期间崩溃可续跑，这是 doc/47 的现有能力。

### 6.4 一次改方向的完整过程

1. 12 个主题的调研，第 1–4 个已完成，第 5–8 个在跑。用户打开 Flow 会话，输入「第 3 个主题换成 X，其余继续」。
2. 会话 run 启动。模型调用 `flow_overview` 和 `flow_script`，按用户的话改写脚本：只动了生成第 3 个提示词的那一处。
3. 模型调用 `flow_submit_revision(new_script, note = "第 3 个主题换成 X")`。工具做开跑前检查、算出两版差异，写下确认问题并挂起。**此时 Flow 没有任何变化，照常在跑。**
4. 页面显示两版脚本的差异和一句说明。用户点确认。
5. 工具继续执行，重新读 Flow 的状态：正在运行，于是插入第 2 版（待应用），把状态置 `pausing`。模型回复用户「已提交，等在途的 4 个调研结束后切换」。
6. 引擎这边：宿主退出，Flow 变 `paused`；第 5–8 个调研继续跑完，结果存进调用行；对账循环看到「已暂停且没有在途调用」，把旧版还没开始的第 9–12 项置 `cancelled`，切到第 2 版，状态置 `queued`。
7. 新宿主执行第 2 版：第 1、2、4–8 项复用旧结果，第 3 项重新执行，第 9–12 项和汇总继续。

如果用户在第 4 步点了拒绝，工具把「用户不同意」回给模型，Flow 从头到尾没动过。

### 6.5 与父会话、通知、并发、权限的关系

- **交付不变**：Flow 到终态时，父会话仍然收到 v1 的那一条交付消息和 doc/89 的文件链接；交付文案里加一句指向 Flow 会话的提示（`agent_task_delivery.go` 的模板）。Flow 会话的时间线里能看到同样的结果。
- **每次进入终态各通知一次。** v1 在 `failed` 和 `succeeded` 时各发一条 `flow_finished`，`stopped` 不发。有了版本之后，一个 Flow 可能先 `failed`、被用户改方向后再 `succeeded`，父会话就收到两条：一条失败、一条成功（成功的带文件链接）。`repairing` 期间不发通知，所以自动恢复不产生多余的失败通知。
- **通知的去重键要带版本号。** v1 的 `flow_finished` 通知用 `flow_finished:<flowId>` 做去重键，表上这一列唯一，冲突时静默不插入（`agent_task_scheduler.go:245` 的 `ON CONFLICT (dedup_key) DO NOTHING`）。v1 一个 Flow 只进一次终态，这样没问题；有了版本，先 `failed` 后 `succeeded` 的第二条会被悄悄丢掉，父会话永远等不到成功的那条交付和文件链接。所以去重键改成 `flow_finished:<flowId>:<rev>`——每个版本最多进一次 `failed` 或 `succeeded`。
- **时间线的构成**：Flow 的执行历史（`flow_events`）和会话里的消息按时间并排显示。状态变化（「第 1 版在第 14 行出错，正在父会话评估恢复方式」）直接来自执行历史，不另存一份，也不为它起模型。
- **并发**：一个会话同时只有一个活 run，靠现有的 `AcquireRun`（`server.go:597`；第二个请求回 409 112101）。Flow 本体由 driver 执行，不占会话的 run，两者互不阻塞。恢复 run 是一场普通的 run，同样占这个位置（§5.3）。
- **权限**：viewer 角色只装配只读工具，与 v1 手工验收 M11 一致。
- **父会话主 Agent 只参与恢复**：普通父会话仍不能随意创建 Flow 或替用户改方向（doc/85 规矩）；唯一例外是 §5.3 由引擎创建的恢复 run。它装配完整普通工具与恢复专用 Flow 工具，可以普通修复、改当前脚本或新建带 `recoveryOf` 的 Flow。Flow 会话仍是控制台，不承接普通任务修复。

### 6.6 本期不做：脚本主动向人提问

给脚本加一个阻塞的 `ask(question)`，问题出现在 Flow 会话里，用户回答后脚本继续——这会改掉 doc/85 §3.2「需要澄清时结束 Flow」的规矩，并牵涉问题的持久化与回放，单独立方案。Flow 会话的数据与页面先把入口留出来。

## 7. 持久模型小结

| 表 | 变化 |
|---|---|
| `flow_runs` | 增 `current_rev`、`auto_repairs`、`repair_run_id`、`recovery_of`、`call_budget_base`、`control_session_id`；`status` 增 `repairing` |
| `flow_script_revisions` | 新表；同一 Flow 至多一行 `applied_at` 为空 |
| `flow_agent_calls` | 增 `rev`、`group_seq`、`group_item`、`origin_call_id`、`execution_status`、`output_status`、`raw_result_text`；`status` 增 `reused`；唯一约束改为 `(flow_id, rev, call_seq)`；删 `node_key` 唯一索引、`created_step_seq`、`settled_step_seq` |
| `flow_events` | 增 `rev`、`event_no`，部分唯一 `(flow_id, rev, event_no)`；kind 词表见 §5.6 |
| `flow_steps` | 删除 |
| `sessions` | 增 `parent_session_id`；`kind` 增 `flow` |
| `run_questions` | `kind` 增一种确认类 |
| `agent_notifications` | 结构不变（v1 的 `flow_id` 列与 `flow_finished`）；`flow_finished` 的去重键带上版本号（§6.5） |

迁移：存量 v1 Flow 的 `current_rev` 为 0，没有版本行，不能继续、不能修复、不能改方向，控制端点回 `409 120103`；详情、调用、历史、结果照常可读（`flow_steps` 删除后，历史里 `step_accepted` 事件只剩文字，点不开了）。

## 8. API 与页面

施工包先用 curl 钉死字节，再抄进 `expected.json`、`19v6-04` 与 `contract_test.go`。本文只列增减：

```text
GET  /api/flows/:id                      script 改为当前版；增 currentRev、autoRepairs、recoveryOf、callBudgetBase、controlSessionId、
                                        revisions[]{rev, source, cause, createdByRunId, createdAt, appliedAt}、
                                        pendingRevision（待应用版本的 rev；施工包一恒为空）
GET  /api/flows/:id/revisions/:rev/script 读某一版的脚本
GET  /api/flows/:id/steps                下线
calls[]                                 每项增 callId、rev、callSeq、group、groupItem、originCallId、
                                        executionStatus、outputStatus、resultText；status 增 reused
history[]                               默认当前版，可按 rev 取；kind 词表见 §5.6
pause / resume / stop / resolve / republish / list   不变
```

`start_flow`（模型工具）：`script` 字段改收 Starlark；开跑前检查不过时，工具结果是带行列号的错误原文，不创建 Flow。普通规划 run 不传 `recoveryOf`；只有 §5.3 的恢复 run 能传 `recoveryOf=oldFlowId`，此时同一事务关闭旧 Flow 的恢复状态、继承 `auto_repairs` 与 `call_budget_base`，新 Flow 不继承旧成功缓存。

`flow_finish_recovery`（仅恢复 run）：`mode="normal"` 表示旧 Flow 失败收场、父会话继续普通修复；`mode="none"` 表示不再修、恢复 run 直接结束。两种都在事务里清空 `repair_run_id` 并写 `recovery_decided`，不把旧 Flow 置成功。

`flow_call_result(callId)`（恢复 run 与 Flow 会话只读）：返回该调用的完整 `resultText`、`executionStatus`、`outputStatus`、机器 `ok` 和 schema 错误，供模型判断实际工作情况；不返回修改状态的权限。

页面（`web/src/FlowView.vue`、`FlowDock.vue`、`flowApi.ts`）：

- 「脚本」页签显示 Starlark，只读；施工包二起有多个版本时顶部是版本时间线（版本号、来源、原因），可切换查看旧版。
- 求值 step 相关的界面与请求全部去掉；「运行」页签里，同一个扇出组的调用归在一起显示。
- 复用的调用标「复用自第 N 版」。
- 状态 `repairing` 的卡片文案：「第 N 版在第 X 行出错，正在父会话评估恢复方式」；恢复决定后按 `recovery_decided` 显示「改当前脚本 / 普通修复 / 新建 Flow / 问用户 / 不再修」；有待应用的版本时标「第 N+1 版待应用」。
- 施工包二：Flow 面板增加会话列，桌面与 ≤860px 的全屏 Dialog 都能输入和操作；确认卡（停止、处理项、新版本差异）复用现有的问题卡机制。

新业务码施工时登记到 doc/40 §4。

## 9. v1 代码：留用与退役

符号名已逐个对照 2026-11-24 的代码核过，全部存在。

| 处置 | 位置 |
|---|---|
| **退役** | `yk-tako-eino/flow-runner/` 整个目录（`runner.mjs`、`guest.mjs`、`protocol.mjs`、测试、`package.json`、`vendor/`）；`-flow-runner` 旗标 |
| **退役** | driver 里的求值 step 协议：`flow_service.go` 的 `nextInput`、`sendEvaluate`、`waitStep`、`ackCommitted`、`validateFlowStepMsg`、`flowProtocolError`、`limitedBuffer`；runner 专用沙箱配置 `flowRunnerSeatbeltProfile`、`flowRunnerBwrapArgs`、`engineRepoRoot` |
| **退役** | 存储侧的 step 函数：`flow_steps.go` 的 `flowReplayState`、`flowStepOutput`、`flowNextReadyResult`、`flowInsertEvaluating`、`flowCompareAccepted`、`flowReturnAllowed`、`flowLaunchAcceptedCalls`、`ListFlowSteps`；`getFlowSteps` 路由；`FlowStep` 类型与 DTO；`flow_steps` 表 |
| **退役** | 调用行上指向 step 的列与索引：`created_step_seq`、`settled_step_seq`、`flow_agent_calls_ready`；`node_key` 的唯一索引 `flow_agent_calls_key_once` |
| **留用** | 调度骨架：`reconcileOnce`、`startDriver`、`watchLease`、`ClaimQueuedFlow`、`RenewFlowLease`、`TouchFlowHeartbeat`；起监督进程的那一段（`spawnRunner` 中与 `flowsup` 相关的部分）；`internal/flowsup/` |
| **留用** | 子代理执行：`flowLaunchOneCall`、`launchFlowChild`、`assembleFlowAgentRun`、`flowLaunchQueuedCalls`、`ReconcileFlowCalls`、`flowSettleCall` 一族、`flowRecoverInterruptedCall`、`flowContinueErrorCall` 一族 |
| **留用** | 未知副作用：`flow_incident.go`、`flowMarkOutcomeUnknown`、resolve 端点与处理项的 CAS |
| **留用** | 暂停/停止/继续：`PauseFlow`、`flowFinishPausing`、`ReconcilePausingFlows`、`StopFlow`、`ResumeFlow`、`ReconcileStoppingFlows`、`stopFlowChildren` |
| **留用** | 收口与交付：`flowFinishSucceeded`、`flowFailCleanup`、`insertFlowFinishedNotificationTx`（去重键改为带版本号，§6.5）、`agent_task_delivery.go` 的 flow 分支；「待处理」聚合 `TaskAttention`（加入中断的 Flow，§4.3） |
| **留用** | 结果发布（doc/89）：`ReconcilePendingResultPublish`、`RepublishFlow`、`republishFlow` |
| **留用** | schema 校验 `flow_schema.go`；规划装配 `assembleFlowPlanningRun` 与 `flowRepairStartFlowReceipts` |
| **改写** | 受理调用的事务：原 `flowAcceptStep` 去掉 step 的部分，改成整组受理，加预算与上限的裁决（§4.2）；driver 主循环 `flowDriver.run`（从「发 evaluate、等 step」改成「收 call、回 result」；等调用落定改为短周期重读调用行，去掉 v1 的 wake channel）；`Precheck`（不再查 Node、QuickJS、沙箱；加内存预算核对，§3.2）；`flow_types.go`、`flow_store.go`（DDL 与 DTO）；`flow_tools.go`（规划提示词改 Starlark、`start_flow` 加开跑前检查）；`cmd/yktako/main.go`（旗标、新增隐藏模式） |
| **新增** | 脚本宿主（Starlark 执行、宿主函数、Starlark 值与 JSON 的互转、行协议、CPU 自查）；开跑前检查；版本表与切换逻辑；恢复 run；Flow 会话的会话类型、控制指令与工具、确认 kind；前端对应部分 |
| **改测试与验收** | `flow_state_test.go`、`flow_sandbox_test.go` 中与 step、Node、沙箱相关的用例；`scripts/acceptance/flow_*_live.sh` 九件按 §13 调整；`contract_test.go`、`expected.json`、`19v6-04` |

`go.mod` 新增依赖 `go.starlark.net`（BSD-3-Clause，纯 Go，版本钉 §3.5 实测的那一版）。

## 10. 可靠性与安全不变量

1. **PG 是执行状态正本**：宿主进程的内存、行协议、SSE、页面副本都不能独立证明成功。
2. **一个 Flow 一个有效 driver**：租约加代次，旧 driver 和旧宿主进程的写入一律被拒。
3. **一个调用身份一次执行**：`(flow_id, rev, call_seq)` 唯一；`reused` 行从不执行。
4. **成功结果不被旧执行者覆盖**：结果版本与子 run 代次共同裁决（v1）。
5. **成功的工作不重做**，三处体现：同一版恢复时回放已存结果；跨版本复用上一版的成功结果；预算不因换版本重置。
6. **历史只增不改**：旧版脚本、旧调用、旧结果不原地修改；新工作只以新版本、新调用行出现。
7. **未知副作用先处理再恢复模型**（v1 不变）。
8. **脚本没有任何宿主能力**：所有实际工作都经子代理与现有权限、沙箱、审计；这一点由语言保证，不再靠删除全局变量或套沙箱。
9. **确定性有据**：语言没有时间、随机数、IO，字典按插入序遍历（§3.5 实测）；每个调用按序号核对内容，偏差立即失败。
10. **资源有界，三道各自独立**：计算步数（引擎内，确定性的计数）、累计 CPU 时间、内存。三者缺一不可——§3.5 实测表明单步可分配近 1 GiB，二次复杂度的循环步数很少而耗时无上限。
11. **上限由引擎裁决**：调用预算与结果大小在引擎的事务里数库里的行（§4.2），宿主与脚本的计数不算数。
12. **交付按终态计**：每次进入 `failed` 或 `succeeded` 各通知一次，`stopped` 不通知；去重键按版本算（§6.5）；来源会话忙时等待、失败可恢复（v1）；`repairing` 期间不发通知。
13. **结果由程序验收**：schema 校验、合法 `None`、`result` 必须能转成 JSON（v1 的 Go 校验器）。schema 失败保留 `resultText`，但文本里的 `success` 不能推翻机器 `ok=False`；不自动重试，也不把坏输出放入成功复用。
14. **改方向先确认后改动**：用户确认之前，Flow 的状态、版本、调用行都不变；确认时重读状态。
15. **调用身份只由引擎签发**：`callId` 用于日志与追踪，`originCallId` 用于复用审计；脚本不能提交它们来选择结果。`strict` 只改变全组失败策略，不改变调用身份、复用规则与预算。
16. **恢复不隐式重试、不重置预算**：恢复 ReAct 可改当前脚本、普通修复、新建 Flow、问用户或放弃；新建 Flow 继承 `auto_repairs` 与 `call_budget_base`，普通模式的结果不冒充旧 Flow 成功。

## 11. 观测

OTel 根 span 仍是 Flow；子 span 从「求值 step、宿主调用、结果等待、重放核对」改为「每个版本的执行、每次宿主调用、恢复 run」。属性：`flowId`、`rev`、`callId`、`originCallId`、`callSeq`、`group`、`agent`、`key`、`strict`、`reused`、`executionStatus`、`outputStatus`、`recoveryDecision`、`driverEpoch`、子 `runId`、步数与 CPU 时间、终态。持久执行历史由 Flow API 提供。导出失败不影响 Flow。

## 12. 施工组织与交付证据

分两个施工包，每个都是一条可独立验收的完整用例。顺序不能反：施工包二的恢复 run 需要版本表、父会话恢复装配与原始调用结果；Flow 会话承接用户改方向和控制，普通修复仍在父会话。没有版本与恢复决策的会话只是给按钮套了一层聊天。

**施工包一：执行引擎换 Starlark。** 产品语义与 v1 相同（单版脚本、显式继续、暂停/停止、未知副作用、发布），只换执行引擎，外加 §1.1 的四处缺口和 §3.2 的内存预算核对。表结构按 §5.1 一次建齐。预计落点：`internal/runengine/flow_service.go`、`flow_steps.go`（去掉 step 函数后可改名为 `flow_calls.go`）、`flow_store.go`、`flow_types.go`、`flow_tools.go`、新增 `flow_exec.go`（脚本宿主与开跑前检查）、`internal/flowsup/`（CPU 时间上限；内存上限与速率改读旗标）、`cmd/yktako/main.go`、`web/src/{FlowView,FlowDock}.vue`、`flowApi.ts`、`agent_task_attention.go` 与前端的提醒入口（中断的 Flow 进「待处理」，§4.3）、`scripts/acceptance/flow_*_live.sh`、`contract_test.go`、`expected.json`。

**施工包二：脚本多版本与 Flow 会话。** 只加列、状态值和逻辑，不改唯一约束。预计落点：新增 `flow_revision.go`、`flow_recovery.go`（父会话恢复 ReAct 与四种收尾）、`flow_control.go`（会话类型、控制指令与工具）；`flow_api.go`、`flow_store.go`、`questions.go`（确认 kind）、`session_access.go`、`pgstore.go`（`parent_session_id`）、`agent_task_delivery.go`（恢复 run 的输入装配、交付文案）、`web/src/`（版本时间线、会话列、确认卡）、新增 `scripts/acceptance/flow_{revision,steer,session}_live.sh`。

每个施工包开工前主 Agent 先写 `tmp/<方案名>/施工包.md`，钉死最终 API 字节、DDL、状态机、行协议、各项上限的校准值、错误码、测试夹具，交用户点头后才 coding。施工内部顺序（施工包一）：

```text
开跑前检查与宿主函数的确定性测试（§3.4 的对照表直接做成表驱动测试）
  → 脚本宿主 + 行协议 + 监督进程
  → 受理调用的事务（整组、预算、上限）与 driver 主循环
  → 同版回放、暂停/停止、全部崩溃窗口
  → 未知副作用、发布、通知回归
  → 页面（脚本页签、去掉 step）
  → 退役 flow-runner 与 step 代码
  → 全量回归与活体验收
```

开发交付必须提供：真实 curl 与 PG 行；行协议实录；§13.2 四条对抗用例的进程资源数据；`kill -9` 各窗口证据；双副本证据；**在一台没装 Node、npm、emscripten 的机器上跑通 `/flow` 的证据**；§1.1 四处缺口各有测试；所有测试命令结果。主 Agent 审 diff 并重跑关键场景。

验收后同步：doc/85 头注（标明被本文取代的条款）；doc/40 §4；doc/53 模块地图（去掉 `flow-runner`）；`19v6-01`、`19v6-04`、`expected.json`、`contract_test.go`；`doc/assets/tako-flow-driver.html`（现在画的是 QuickJS 的五拍循环，需要重画）与本索引「先读哪篇」里对应的链接文字；根 `README.md` 若提到 QuickJS/Node 一并改。

**点头之前可以先做的一件事。** §3.6 第 1 项（真实模型写 Starlark 的一次通过率）是本方案最大的未验证项，而它不需要改仓库代码：在仓库外写一版 Starlark 规划提示词，接上 §3.4 的开跑前检查原型，拿至少 20 个真实目标跑一遍。建议在写施工包一之前先做，用结果决定继续 Starlark 还是回退 Python 子进程。它要花真实的模型额度，做不做由用户定。

**v1 的手工验收怎么办**：本方案获点头后，不再给 v1 的浏览器走查追加投入。`tmp/85-动态工作流/手工验收.md` 的 M1、M2、M4–M10、M13 与求值 step 无关，并入施工包一的走查清单；M3（求值 step）作废。

## 13. 验收与完成线

### 13.1 施工包一

**确定性测试（不打模型）**

- 开跑前检查：§3.4 的三步逐条做成表驱动测试——前两行（开跑前拦住）每一条都必须被拒并带行列号，第四、五行（运行期才暴露、可用）每一条都必须通过检查；`load`、`result` 没赋值；别名调用不被静态检查误拦。
- 方言与宿主函数：§3.3 的两段示例能执行；参数名拼错、位置参数个数不对（含多余的位置参数）在运行期被拒；`optional` 的两种返回；返回值深只读；`map_agent` 的 `seq` 顺序、空列表返回 `[]`、等全组结束、部分失败逐项返回带 `callId/rev/callSeq/agent/key/label` 的结果对象；复用项带 `originCallId`；`strict` 非布尔值被拒；`print` 等同 `log`。
- `strict` 组：全部成功时按输入顺序返回完整列表；任一失败时仍等全组落定，只发 `strict_group_failed`，`failedCallIds` 恰好等于失败项，脚本拿不到部分列表；施工包一直接 `failed`，施工包二进入自动恢复。
- 原始结果与零重试：子 run `complete` 但 JSON 未闭合时，只产生一次模型执行；调用行保存 `executionStatus=complete`、`outputStatus=invalid` 与完整 `resultText`，机器 `ok=False`。即使文本含 `success`，也不能改成成功或进入复用；`flow_call_result(callId)` 能读回同一原文与 schema 错误。
- 数值转换：整数（含超过 64 位的）、浮点、`args` 冻结；`result` 里的非有限数、非字符串键、超深、超大都被拒。
- 受理：`(flow_id, rev, call_seq)` 唯一；内容不一致即 `replay_mismatch`；旧代次写入被拒；预算在 63 / 64 / 65 三处的边界——扇出组超限时整组不插入、不起子代理；单条结果 257 KiB 被拒。
- 行协议：256 KiB 全 `<` 的结果经行协议往返后逐字节相同，单行小于 1 MiB。
- 事件幂等：同一版回放后，`phase`、`log` 在 `flow_events` 里不出现重复。
- 停止后继续：被取消的未启动调用重新执行，且只执行一次。
- 中断进「待处理」：引擎 `kill -9`、租约过期后，`GET /api/workspaces/:id/task-attention` 里出现这个 Flow 的 `interrupted` 条目；用户点继续后条目消失。
- 取消：阻塞在 `agent()` 时收到 `cancel` 与 stdin 关闭，都能在 1 秒内退出。
- 迁移：存量 v1 Flow 只读、控制端点回 `409 120103`；它的历史仍能读出来。

**活体（真实引擎、真实模型）**

1. `/flow` 创建动态脚本：上游返回列表后才确定子代理数量，循环至少两轮，含一个 `map_agent`。
2. 30 个调用完成一部分后 `kill -9` 引擎与脚本宿主：显式继续后成功的子代理零重跑，其余只执行一次，交付一次。
3. §4.4 的每个窗口各崩一次，均按 PG 状态收敛。
4. 两副本共库：同一调用只有一场有效执行，旧 driver 不能写。
5. 子代理崩溃：Flow 不重建成功的兄弟调用；未知副作用进 `needs_review`（`flow_incident_live.sh` 回归）。
6. 暂停后不再产生新调用；停止后不复活；显式继续才推进。
7. 结果发布四场回归（`flow_publish_live.sh`）。
8. 部署：没有 Node、npm、emscripten、沙箱后端的机器上 `/flow` 全链路可用。
9. 脚本拼错（变量名、参数名、子代理名）：`start_flow` 被拒，规划 run 里重提后成功，库里没有多余的 Flow。
10. 内存预算核对（需 Linux）：容器的内存上限装不下「引擎自身 + 并发宿主数 × 每宿主上限」时，`/flow` 回 `503 120105`，日志写明差多少；放宽后恢复。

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
3. §5.5 各类各一场：均不创建恢复 run；未知副作用、停止、宿主故障、预算用尽、重放不一致按各自路径收场。
4. schema 失败零重试：子代理只执行一次，`executionStatus=complete`、`outputStatus=invalid`、机器 `ok=False`，`resultText` 完整保留；即使原文写着 `success`，也不进入成功复用。恢复模型用 `flow_call_result` 读全文后判断实际工作已完成，选择普通验证而不是重跑。
5. 普通模式恢复：`flow_finish_recovery(mode="normal")` 后旧 Flow 为 `failed`，父会话可建 Todo、检查和修改文件；旧 Flow 不冒充成功、不走 doc/89 发布，普通产出正常交付。
6. 新建 Flow 恢复：新 Flow 有 `recoveryOf`、新 `flowId` 与新控制会话，不继承旧成功缓存；`auto_repairs` 与 `call_budget_base` 继承旧值，边界处不能通过新建获得第 65 次调用。
7. 问用户与放弃：`ask_user` 期间旧 Flow 保持 `repairing` 且无通知；`mode="none"` 后旧 Flow `failed`、`recovery_decided` 落库、只通知一次。
8. 改方向在 `running`、`paused`、`failed`、`stopped` 四种状态下各一场，结果与 §5.4 的表一致；`succeeded` 被拒；预算跨版本累计。
9. 扇出组逐项复用：12 项改 1 项，只有那 1 项与之后未完成的项真实执行；改前面一个普通调用，之后的全部真实执行；换 `schema`，整组真实执行；`origin_call_id` 指向最初执行的那一行。
10. 改方向先确认：确认之前 Flow 的状态、版本、调用行都不变；确认时状态已不允许，回失败且 Flow 不变；已有待应用版本时第二次提交被拒。
11. 版本切换的崩溃窗口：版本行插入后、切换前、切换后 driver 未起，各崩一次；`paused` 时直接点继续，执行的也是新版。
12. 恢复 run 与父会话：父会话忙时恢复排队、不丢；`repairing` 期间改方向被拒；恢复 run 中途 `kill -9` 不重复起，最终必须离开 `repairing` 或按现有显式续跑收口。
13. Flow 会话：父子关系与继承；不出现在侧栏；viewer 无写工具；确认卡挂起中 `kill -9` 后可续答；两个标签页同时操作不产生重复提交。
14. 终态通知：`failed` → 改方向 → `succeeded`，父会话收到失败、成功各一条，成功的那条带文件链接；改当前脚本恢复成功时只有一条成功通知；普通模式与新建 Flow 不产生旧 Flow 的成功通知。
15. 浏览器与真实模型：版本时间线、`repairing` 与 `recovery_decided` 文案、会话列、确认卡；手机 390px 的全屏 Dialog 里完成一次改方向和一次处理项；补 §3.6 第 1、5 项抽验数据。
16. `strict=True` 组两项失败：全组先落定，恢复输入带正确 `failedCallIds`；恢复模型可改当前脚本，成功项全部复用，失败项改 prompt 后才真实执行；再失败达到上限后只通知一次。默认 `strict=False` 的同样输入仍逐项返回，不自动恢复。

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
- **病灶二**：拼错名字在 Flow 创建前就被拦住，不花一分钱；运行期或子代理出错不再让已完成的工作作废，父会话恢复 ReAct 能读原始结果并选择普通修复、改当前脚本、新建 Flow、问用户或放弃。改当前脚本时，机器判定成功的前面结果直接复用；schema 失败不自动重试，文本声称成功也不冒充机器成功。
- **病灶三**：用户可以在 Flow 自己的会话里暂停、停止、处理未知副作用、说一句话改方向；证据和不可逆操作仍然由程序与人把关。

Flow 的产品定位没有变：路线要持续做语义判断时用主 Agent，真实依赖用现有的 Task/DAG，稳定、重复、可程序化的协调才写进 Flow。本文只是让「写进 Flow 的那段程序」更容易跑、容易改、容易被用户接手。
