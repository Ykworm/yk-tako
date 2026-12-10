# 92 · Dynamic Workflow（Flow）：项目进程、PG 面板与用户触发恢复

> 性质：**方案（已点头）**。整篇重写 Flow 的执行与恢复，不在旧方案上叠加修订。
> 取代：[doc/91](91-动态工作流Flow-独立引擎与失败处理.md) 全部内容，以及 [doc/90](90-动态工作流Flow-执行引擎与脚本版本.md) 的全部施工设计；doc/90 的 Starlark 实验数字只作历史证据，不再是施工时需要拼接的真源。
> 状态：✅ 已落地（2026-11-27 收口）。macOS 全量活体与契约验收通过；Linux 已完成交叉编译与测试二进制编译；Linux 专用单测未在 Linux 执行，真机 cgroup 活体也未跑（当前验收机为 macOS，见第 10 节验收记录）。
> 2026-11-28 修订（用户点头）：第 8 节 `map_agent` 成功返回值由 `[值, …]` 改为带 `callId`／`callSeq`／`agent`／`key`／`label`／`value` 的结果对象列表（仍按输入顺序）；组内 call 帧校验改为 `items[i].seq == frame.seq + i`，修复「先 agent 再 map_agent」被误杀。失败即停语义不变；不引入 `strict`／跨版本复用。
> 日期：2026-11-25 立项；2026-11-26 按用户确认澄清：脚本未发出的后续调用不创建 `flow_agent_calls` 行，只记录「后续脚本未执行」；不设独立注册中心，Driver down 的清理由 Flow 引擎内的 supervisor 与启动 PG 对账承担。
> 2026-11-26 恢复翻案（用户确认）：失败收口后**不**在 Flow 引擎内再跑恢复规划器，也**不**再起「chat 同款」Driver 子进程跑 Todo。现场收齐进 `waiting_user` 后，**人回父会话才动**（通知可指路，不自动起协调 run）。由**会话主 Agent**决定：用现有看板 **Task** 在会话里修完，或 `start_flow(recoveryOf=…)` 开新 Flow，或面板「放弃」。引擎内无 `continue` 起恢复 Driver、无恢复执行 Claim。详见第 2 节第 7 条与第 6 节。
> 2026-11-26 评审修订（用户点头）：Flow 级 `waiting_user/succeeded` 只有一个写入者——supervisor 在清扫并确认进程组空后写入；进程组改两级（Linux 执行 cgroup 套调用 cgroup，macOS 为调用级进程组名册），调用结束即清调用组，「调用完成条件 2」改为按组机械可查；第 7 节的「注册中心」措辞统一为 supervisor。
> 2026-11-26 停止/放弃修订（用户点头）：「停止」拆成两个显式意图——停止（`stop` 端点，`stop_intent=recover`）打断当前执行，supervisor 清扫确认后写 `waiting_user`，可回会话处理；放弃（`abandon` 端点，`stop_intent=abandon`）只在 `waiting_user` 受理，supervisor 清扫确认后写终态 `stopped`。Flow 级 `stopped` 唯一写入者是 supervisor。运行中显示「停止」，`waiting_user` 显示「去会话处理」和「放弃」（无引擎内「继续」起 Driver）。
> 2026-11-26 通知挂钩：状态翻转同事务写／销用户可见通知（`waiting_user`／`succeeded`），见 [doc/93](93-Flow通知中心-等待与终态的应用内通知.md)（正文已按恢复翻案对齐：销账 = 接手／abandon；去会话不销；无 `flow_failed`）。本文状态机与单写者规则不变，挂钩落在第 3.3、第 6、第 9 节。本期 Flow 级无 `failed` 终态。
> 2026-11-26 终值归一（用户确认）：凡脚本路径写入 `flow_runs.final_result` 的终值由 Driver 归一成合法 JSON 文本：已是合法 JSON 则原样；否则包成 `{"report_md":"<原文>"}` 再写入，以接 doc/89；空输出或超 256 KiB 不写成功终值。会话 Task 路径的结果留在会话／看板，**不**经本字段走 doc/89，除非另立「主 Agent 显式完结 Flow」接口（本期不做）。详见第 4.1 节。
> 2026-11-26 发版排空（用户确认）：正常发版／换 Driver 二进制走有界排空——停接新活，让已在跑的 Driver（含尚未发出的后续调用）在旧进程里跑完再换；超时残留才按 Driver down 清现场进 `waiting_user`。不做发版后自动续跑或换进程后认领旧脚本。详见第 2 节第 13 条与第 7.1 节。
> 2026-11-26 数据面并入（原独立草稿 doc/94，已融合进本文后删除）：Driver↔子代理取消私有业务行协议——结果／进度／非密钥装配／用量走 PG 黑板，生命周期仍只信 `wait()` 与进程组；出生只带 `callId`＋窄凭据＋call 级模型代理句柄（env 或短握手，不进 argv）；**租户密钥不上黑板、不进子代理 env**；调用业务终态由子代理自写，Driver 确认或补 `interrupted`；**保留** Driver↔脚本宿主控制通道；额度检查在 Driver 受理 call 时做；文件原子写先于终态行。详见第 2 节第 14–19 条与第 3.4、第 5、第 8 节。
> 2026-11-26 模型代理归属（用户确认）：call 级模型代理挂在 **Driver 进程内**（本机 UDS／等价监听），**不**另起常驻独立 proxy 服务，也**不**由 Driver 代聊。升格为跨 Driver／跨机会话共用的独立服务须另立方案。详见第 2 节第 19 条与第 3.4 节。
> 2026-11-26 调度领取（用户确认）：仅 `queued`（初始 `/flow` 与主 Agent 开的 `new_flow`）由 **Flow 引擎进程内的调度循环** Claim 后才 `fork/exec` Driver；创建路径只写 PG 并 Wake，不起 Driver。无「恢复执行」领取对象。调度循环与 Driver supervisor 是同一 OS 进程里的两段逻辑。详见第 2 节第 20 条、第 3.1 节与第 7.0 节。
> 2026-11-26 资源保护与观测（用户确认）：两级组既管归属／杀掉，也管资源上限；保护与观测并列。Linux：调用叶子／脚本宿主叶子／执行根各设 `memory.max`／`pids.max`／`cpu.max`；观测由 Driver 直接读 cgroup（macOS 读进程组 RSS）。详见第 2 节第 21 条、第 3.3 节与第 8 节。
> 2026-11-26 评审修正：用量改子代理**逐枪落账**（终态事务不重复记；被杀在途枪不计账，登记为已知边界），终态条件更新与存储预留释放钉死同一笔事务；**需 secret 的 MCP 本期不入 Flow 子代理工具池**（stdio secret 启动进 env，call 级代理贴不上钥），代理只承载模型流量，全文「模型／MCP 代理」更名「模型代理」；第 8 节资源表补 Driver 叶子行；存储预留的 interrupted 泄漏进第 10 节仍开表；删第 3.3 节残留的「预算耗尽写 failed」括号（与第 4.2／7.2 节矛盾）。
> 代码落点：`yk-tako-eino/internal/flow/flow_v2_*.go`、`internal/flowhost/`、`cmd/yktako/{main,flow_runtime}.go`、`internal/flow/flow_{api,tools,store,types}.go`、`internal/runengine/{tasktools,workspace_publish}.go`、`web/src/{FlowView,FlowDock,FlowNotifications}.vue`、`flowApi.ts`、`mutation.ts`，以及 `scripts/acceptance/flow_*_live.sh`／`flow_v2_*`。详见第 10 节。
> 前置真源：[doc/85](85-动态工作流Flow.md) 的 `/flow` 产品入口与现有 v1 代码事实、[doc/89](89-Flow结果发布.md) 的结果发布、[doc/76](76-项目内容目录与运行资源容器.md) 的项目容器、[doc/74](74-并行任务工作区隔离.md) 第 9.1 节的发布准入先例、[doc/34](34-租户运行时装配.md) 的默认／租户 agent 落 DB、[doc/40](40-响应信封统一.md) 第 4 节的业务码；看板 Task 真源见既有 Task／技能相关现行文档。
> 与 doc/85 的关系：用户仍用 `/flow` 提交目标，模型仍写程序，程序用循环、分支和扇出调用普通子代理。本文替换程序执行、进程监督、失败收口；**失败后的语义修复交回 doc/85 已承认的「主 Agent + Todo／Task」路线**，不在引擎内再造半套恢复运行时。doc/85 被替换的条款已在 doc/92 落地后标注。doc/85 的 v1 代码与手工验收状态只作历史诊断，现行执行与恢复以本文为准。
> 本文不自行宣布服务版本号，也不把示例 JSON 当作已验收字节。

## 0. 一句话

一个 Flow 由一个 Driver 只跑**脚本路径**：启动脚本宿主和若干子代理进程；子代理与 Driver 用 PG 黑板传结果与进度，生命周期只信 `wait()` 与进程组；面板读 PG。任一调用失败后，在途兄弟先收尾，后续调用不启动，supervisor 清扫确认空后 Flow 进入 `waiting_user`。之后**不**自动重试，也**不**在 Flow 引擎里再规划、再起进程修——等人回到**父会话**，由**主 Agent**决定开新 Flow，或用现有看板 **Task** 在会话里把活干完，或在面板放弃。

## 1. 先演完整的一场戏

用户要求「A、B 两个主题并行调研，都完成后交给 C 汇总」。规划模型写出：

```python
reviews = map_agent(
    ["调研 A", "调研 B"],
    agent = "researcher",
    keys = ["research-a", "research-b"],
    concurrency = 2,
)
result = agent("汇总：" + json.encode(reviews), agent = "researcher", key = "summary")
```

正常链路：

```text
用户发 /flow
  → 规划 run 提交并通过开跑前检查
  → PG 写 Flow、执行和事件，面板显示 queued；创建路径 Wake 调度循环
  → Flow 引擎调度循环 Claim 成功 → fork/exec Driver
  → Driver 启动脚本宿主
  → map_agent 启动 A、B 两个子代理进程
  → A、B 都退出，各自的调用组清扫并确认空，结果已保存
  → 脚本继续，启动 C；C 同样退出、清组、落账
  → C 的结果和脚本终值保存，Driver 退出
  → supervisor 清扫执行组、确认空，写 Flow=succeeded
  → 按 doc/89 发布项目文件 → 父会话收到交付
```

B 出错时：

```text
B=failed，A 仍在运行
  → B 子代理把 failed 写进自己的调用行（黑板），面板可见；B 的调用组清扫并确认空
  → A 不被 B 连坐，继续运行并自写结果，A 的调用组同样清扫
  → 全组落定含失败，Driver 经控制通道把错误回给脚本宿主；map_agent 抛错，脚本停在原地；
    不创建 C 的调用行，只记录「后续脚本未执行」，C 的 prompt 依赖运行期结果，事先并不存在
  → Driver 写执行级失败结果与 result.md，随后退出
  → supervisor 清扫执行组、确认空，才写 Flow=waiting_user
  → 通知亮起（doc/93）；面板显示「去会话处理」和「放弃」
  → 用户回到父会话并说话（或点入口进会话）后，主 Agent 才读现场并决定：
       看板 Task 修完 / start_flow 开新 Flow / 或用户在面板放弃
```

没有这条「先收尾、再等人」规则会怎样：B 一失败就启动恢复工作，A 还在改同一项目；或者 C 带着缺失的 B 结果继续汇总，把不完整结果说成完整成功。

没有「人回会话才动」会怎样：Flow 一进 `waiting_user` 就自动起协调 run，用户不在场也烧模型，和「失败不自动恢复」打架。

## 2. 本期已经收敛的选择

1. **脚本路径子代理不借会话 run/session。** 每次 `agent()` 或 `map_agent` 的一项是一个独立进程，进程内运行 Eino Agent。失败后交回父会话主 Agent 时，主 Agent **本来就**活在 session/run 里——那是会话路线，不是 Flow 子代理借会话。
2. **PG 保留，且是面板与业务状态真源。** 不讨论删除 Flow 表，也不要求扫描 Markdown 才能知道 Flow 状态。主 Agent 修之前先读面板／`result.md`，不靠猜。
3. **文件保存大内容。** 完整结果、transcript、长命令输出和进度快照放项目 `runtime/`；PG 存摘要、错误和路径。
4. **子代理整棵进程树限制在项目容器内。** 不是只限制 bash 的一条命令。
5. **bash 对 Flow 子代理只有前台语义。** 工具等命令退出，不登记后台任务，不返回 `bj_…` 让模型提前交差。
6. **失败不自动恢复。** 业务失败、子代理被杀、脚本错误和 Driver 中断都先到 `waiting_user`；不自动起规划、不自动起 Driver、不自动起父会话 run。
7. **失败后的语义修复交回父会话主 Agent；引擎内不做恢复执行。** 与 doc/85「要持续语义判断走主 Agent + Todo／Task」一致。人回父会话并触发一轮主 Agent 之后，由主 Agent 决定：(a) 用**现有看板 Task**在会话里把剩余工作做完；(b) 调 `start_flow(…, recoveryOf=旧FlowId)` 开新 Flow（仍走脚本路径 + Claim）；(c) 建议用户在面板放弃。不续跑原脚本或原 C；不在 Flow 引擎内再跑恢复规划 LLM；不另起 chat 同款 Driver 子进程；不为 Todo 建 `flow_agent_calls`。会话 Task 的进度、额度、工具 ctx 全部走既有会话机器。旧 Flow 在主 Agent 显式接手（创建与该 Flow 关联的 Task，或成功提交 `recoveryOf` 新 Flow）后进入 `handed_off`；Task 路径的业务结果留在会话／看板，不自动写成旧 Flow 的 `final_result`／doc/89 发布。
8. **意外 Driver down 只清现场、不续业务。** 崩溃、`kill -9`、排空超时强杀适用本条：supervisor 观察退出并确认进程树清空；旧执行不原地接管。之后同样进 `waiting_user`，等人回会话。正常发版不走本条默认路径，见第 13 条。
9. **不做同脚本回放和结果匹配。** 没有 `past()`、attempt、`result_revision`、`result_delivered_at` 或脚本版本继承规则。
10. **不用内部 MQ；子代理业务面走黑板；开跑也不靠 MQ。** 子代理是 Driver 的本地子进程。结果、进度、装配与用量在 PG（加大结果文件）；谁活着、谁死了只信 `wait()` 与进程组清空。新建 Flow 的领取只靠 PG 条件更新（第 20 条），不引入 outbox／Redpanda／asynq 当 Flow 工作队列。
11. **写入者分层。** 调用行业务终态（`succeeded`／`failed`）与进度、**token** 用量由**子代理**写；组级 CPU／内存／pids（或 macOS RSS）资源快照由 **Driver** 读内核账本写入（第 21 条）。Driver／supervisor／启动对账只在进程死后补 `interrupted` 并确认。执行级 `result.md`／执行结局／脚本成功时的 `flow_runs.final_result`（含 JSON 归一，见第 4.1 节）由 Driver 写。Flow 级在清扫并确认进程组空之后，只由 supervisor（含启动对账）写入 `waiting_user`／`succeeded`／`stopped`。`handed_off` 由接手事务写入（主 Agent 经工具创建关联 Task，或 `start_flow(recoveryOf=…)` 受理成功的同一笔事务）。Driver 不写上述 Flow 级状态。成功路径同样过清扫。
12. **停止与放弃是两个显式意图。** 停止打断当前执行、保留回会话处理权（清扫后 `waiting_user`）；放弃是终态决定（清扫后 `stopped`）。意图在请求受理时落库（`flow_runs.stop_intent`），supervisor 清扫确认后按意图机械收敛。按钮：执行中「停止」；`waiting_user`「去会话处理」与「放弃」——**没有**「继续」去起恢复 Driver。
13. **正常发版／换 Driver 二进制走有界排空。** 「A、B 完了再开 C」记在当前 Driver 进程的脚本内存里；换掉 Driver 进程就接不上未发出的 C。因此正常发版默认：停接新 Flow（含主 Agent 新开的 `start_flow`）→ 调度循环停 Claim → 已在跑的 Driver 继续把当前执行收完 → 执行组空后再换二进制。硬上限 `T`（旗标；施工包钉默认值）：`T` 内跑完的不进 `waiting_user`；超时残留才强杀并按第 8 条进 `waiting_user`，再等人回会话。不做「换进程后认领旧脚本接着开 C」，也不做发版后自动点继续或自动叫醒主 Agent。
14. **保留 Driver↔脚本宿主控制通道；取消 Driver↔子代理业务行协议。** 脚本宿主仍是独立进程，用短控制通道向 Driver 发 call、拿返回值／错误（施工包钉帧与上限）。Starlark 宿主接口（`agent`／`map_agent`／`phase`…）与第 8 节上限表保留，不是行协议，不陪葬。子代理侧不跑业务帧。
15. **每个写者自己连 PG；出生行李极瘦。** 锁、配额、调用行条件更新由正在写的进程持有。子代理出生只带 `callId`＋窄凭据（及连库地址若不能从环境推断）＋**本 call 的模型代理句柄**（见第 19 条），经 **env 或短握手**传递，**不进 argv**（`ps` 可见）。prompt、agent 规格、非密钥工具配置上黑板读；**租户模型密钥与 MCP secret 不上黑板、不进子代理环境变量**。
16. **装配跟 doc/34。** 默认与租户 agent 都在 DB；`agents/*.md` 只做发版种子／导入，运行时不读 md。沙箱安全配置仅 Driver 在启动前读取并套到进程上，子代理对该配置无写权。密钥解封与 `ModelRegistry` 解析只发生在 Driver／Flow 引擎进程内（与会话 run 同一纪律：无平台 key 回退）。
17. **取消投影到调用行。** 用户停止时，Driver 在受理后把在途调用行标上取消意图（调用行可读字段）；子代理轮询或 `LISTEN` 本行即可优雅收尾，不必读 `flow_runs.stop_intent`。强杀主路径仍是进程组／`cgroup.kill`。
18. **日额度在受理 call 时检查。** Flow 子代理不走 `worker.Run`，不能靠会话 run 起手的额度闸。Driver 在脚本发出 call、写调用行并起进程之前查 `tenant_usage_daily`（与 `worker.go` 同一张表）；超额则本 call 记 `failed`（带额度原因）、不启动进程，行为钉死为失败而非静默 queued。会话 Task 路径的额度仍走会话既有闸。
19. **模型密钥经 Driver 内 call 级代理进推理，不进子代理；本期不做独立 proxy 服务。** 真实泄漏路径：若密钥进子代理 env 或窄凭据可读列，bash 子进程默认继承 env，且 Flow 子代理出站网络可用——一行 `env`／读库／写 `content/` 就能把租户 key 带出。因此 Driver 在起进程前于**本进程**解封 secrets、解析模型（doc/34）；为该 `callId`／`attemptId` 在 **Driver 内**开一个仅本机可达的代理（Unix socket 或等价），子代理只拿「代理地址＋一次性 call 票」；一切厂商模型 HTTP 走该代理，由代理附加真密钥；**需 secret 的 MCP 本期不入 Flow 子代理工具池**（见第 3.4 节），代理上没有 MCP 流量。票随调用结束作废；代理不向子代理回显密钥明文。代理不是聊天中继：子代理自己组 Chat／工具请求并读响应，Driver 不代跑子代理的 Agent 循环。实现默认 in-process 监听；若要 crash 隔离，可为本 call `fork` 短命转发子进程——密钥仍不进业务子代理，也不进常驻全局 daemon。本期**禁止**另起跨 Flow／跨副本共享的独立 proxy 产品。升格条件见第 3.4 节。施工包钉协议与票的绑定字段。
20. **开跑唯一领取者是 Flow 引擎内的调度循环（Claim）。** 领取对象只有 `flow_runs.status = queued`（初始 `/flow` 与主 Agent 提交的 `recoveryOf` 新 Flow）。创建路径只写 PG 并 Wake，**不**在 HTTP／工具请求里直接起 Driver。**没有**「恢复执行／recovering 待起跑」这一类领取物。调度循环与 Driver supervisor 同属一个 Flow 引擎 OS 进程里的两段逻辑。形态对齐 v1 的 `ClaimQueuedFlow`＋对账 tick；抛弃的是 running 失联后跨副本接管旧 Driver。详见第 3.1 节与第 7.0 节。
21. **资源：保护与观测并列；用量由 Driver 读组，不另养监督进程。** 两级组回答「谁的子孙、怎么杀、跑疯了别拖死整机、面板能看见吃了多少」。Linux 在调用叶子、脚本宿主叶子、Driver 叶子、执行根设 cgroup 硬上限（默认见第 8 节表）；macOS 由 Driver 按进程组 RSS 软采样杀组。观测由 Driver 秒级读内核账本写入调用行／执行行；不另起 `flowsup`／sidecar，不让子代理自报 CPU／内存。详见第 3.3 节与第 8 节。
22. **`recoveryOf` 链上限。** 同一恢复链上经 `start_flow(recoveryOf=…)` 新建的 Flow 最多 8 个（计数落在链头／各节点可追溯字段，施工包钉）；超限时工具拒绝创建，旧 Flow 若仍在 `waiting_user` 可改走会话 Task 或放弃。会话看板 Task **不计入**该 8。不再使用「引擎内恢复规划已用次数」与 continue 预算耗尽写 `failed` 的旧模型。

## 3. 进程树、项目边界与退出保证

### 3.1 谁启动谁

```text
会话引擎 / HTTP API
  - 创建 Flow、停止与放弃、去会话入口、面板、发布与交付
  - 只写 PG + Wake；不起 Driver

Flow 引擎进程（常驻；一个 OS 进程）
  ├─ 调度循环（进程内逻辑，非子进程）
  │    - 定时 tick + Wake：Claim queued（仅新 Flow）
  │    - Claim 成功才 fork/exec Driver
  ├─ Driver supervisor（进程内逻辑，非子进程）
  │    - wait(Driver)、清扫进程组、按 stop_intent 写 Flow 级状态
  │    - 正常发版有界排空；崩溃重启时做启动 PG 对账
  └─ Driver 子进程（仅脚本路径）
       ├─ 脚本宿主进程（Starlark）——与 Driver 之间保留控制通道（发 call／拿返回值）
       ├─ 本 call 模型代理（挂在本 Driver：in-process 或本 call 短命转发子进程；仅本机；持钥）
       ├─ 子代理 A 进程——连 PG 黑板；经上述代理打模型；无业务行协议；环境无租户密钥
       │    └─ bash 及其子孙进程（继承不到租户 API key）
       ├─ 子代理 B 进程
       └─ 脚本后续 C：只有执行到该语句并发出 call 后，才创建调用和启动进程

父会话（失败后的语义修复；不是 Flow 引擎子进程）
  └─ 主 Agent run（人回会话后才起）
       ├─ 读 Flow 面板／result.md
       ├─ 看板 Task（现有 Task 机器）……或
       └─ start_flow(recoveryOf=旧FlowId) → 新 Flow 进 queued → 再经 Claim 起新 Driver
```

「Flow 引擎 / Driver supervisor」不是两个 OS 进程：斜杠两侧是同一常驻进程里的职责划分。唯一作为 Flow 引擎子进程拉起的是脚本路径 Driver（及其宿主／子代理）。失败后的 Task 跑在父会话主 Agent 里，不挂在 Driver 下。

Driver 负责：受理宿主发出的 call、查日额度、写调用行、在本进程解封 secrets 并开 **Driver 内** call 级模型代理、套沙箱与调用组（含 cgroup／进程组上限）、启动子代理（行李含代理句柄与 call 票）、**周期读组资源计数并写调用／执行行快照**、`wait()`／清组／确认或补 `interrupted`（含资源越限原因）、作废 call 票、经控制通道把返回值或错误喂回宿主、写执行级结局与 `result.md`（成功时含 `final_result` JSON 归一）。子代理自己读非密钥装配、写进度／业务终态／**token** 用量，大正文落 `runtime/`；**不**自报 CPU／内存。模型调用只打本机代理，不经 Driver 代聊。

每次启动 Driver 或子代理都生成新的 `instanceId/attemptId`，心跳、结果和退出事件都带这个身份。它用于辨认迟到数据，不承担跨副本租约或旧执行接管。

### 3.2 项目沙箱

子代理进程启动时就套 seatbelt/bwrap，文件工具和 bash 都继承限制。

**文件：**

- 可写：项目 `content/` 和本次执行分配的工作目录；
- 只读：明确允许的系统依赖、租户工具及恢复时需要引用的旧结果文件；
- 不可写：其他项目、其他租户、`runtime/flows/` 中不属于本次输出的控制与结果位置。

**网络（相对 v1 的姿态翻转，必须写死）。**  
v1 的 Flow **脚本 runner**（Node／QuickJS）沙箱是**禁网**的：`flow_service.go` 的 bwrap 带 `--unshare-net`，seatbelt 为 `(deny network-outbound)`／`(deny network-inbound)`——与会话 bash profile（允许出站）不同。那条禁网成立，是因为 runner 只跑脚本、经 stdio 跟 Driver 说话，自己不连库、不打模型。

本期子代理是独立 Eino Agent 进程，**不能再整网封死**，否则黑板与推理都断：

| 出站／可达 | 要不要 | 说明 |
|---|---|---|
| PostgreSQL（黑板） | **必须放行** | 子代理自连 PG 读调用行／非密钥装配、写进度与业务终态；目标为配置的 PG 地址（TCP 或库用 Unix socket），不是任意主机 |
| 本 call 的模型代理 | **必须放行** | 仅本机：Unix socket 或 loopback 上的代理句柄（第 2 节第 19 条）。**子代理不直连厂商模型 API**；真密钥出站由 Driver 侧代理完成 |
| 任意公网／任意 DNS | **默认不作为「必须」开放** | 与「必须放行 PG＋本机代理」分开。若工具面（如 `web_fetch`／搜索）需要出站，施工包按工具白名单另钉，不得借「要连 PG」写成全网放开 |
| 入站监听 | **默认拒绝** | 子代理不是服务端 |

施工包须把上述三条（PG 可达、本机代理可达、非默认全网）写成 seatbelt／bwrap 的可测断言，并与 v1 runner 禁网配置对照：不得误把 `flowRunnerBwrapArgs` 的 `--unshare-net` 原样套到新子代理上。脚本宿主若仍只经控制通道与 Driver 说话、不连 PG／模型，可继续禁网——与子代理分轨，不要共用同一份「Flow 一律禁网」模板。

沙箱回答「能碰哪里、网能通到哪」，进程监督回答「是否还活着」。只把活动范围限制在项目内，并不能阻止旧进程和新进程同时修改该项目，所以恢复前仍必须确认旧进程树已经退出。

### 3.3 两级进程组与退出保证

进程组按「执行组套调用组」两级组织。关键事实：孤儿进程被过继给 init 后 ppid 祖先链断裂，但 **cgroup／进程组成员身份不变**——`npm run &` 留下的 npm 仍在启动它的子代理所属的组里。所以归属和清扫都按组做，不追祖先链；「某调用名下还有没有活进程」由此变成机械可查。

- **Linux 生产环境**：每次执行一个 cgroup v2 子树；每个调用各占一个叶子 cgroup，Driver 与脚本宿主也各占叶子组，执行根组不直接住进程（cgroup v2 启用控制器后禁止内部进程）。子代理、bash、`cmd &` 和孙进程都继承进所属调用组。杀一个调用写该组 `cgroup.kill`，不碰兄弟组；杀整棵执行树写执行根组 `cgroup.kill`，连同所有子组一起清。创建叶子／根时写入第 8 节表的 `memory.max`／`pids.max`／`cpu.max`，`memory.swap.max=0`，`memory.oom.group=1`；参数须读回一致，否则该执行拒绝启动并记资源不可用。
- **macOS 开发环境**：进程组不能嵌套，改为**调用级进程组名册**：Driver 启动每个子代理（及脚本宿主）时 setpgid 各建一组，内部 bash 不再另建组，继承子代理的组。杀一个调用 `kill(-pgid, SIGKILL)`；执行级兜底 = 先杀 Driver 进程本体，再按名册逐组 kill。这可覆盖普通后台命令和孙进程，但防不了主动 `setsid`；引擎重启后按名册 kill 还有 pgid 复用风险。两条都属已登记的开发边界，不冒充生产级保证。资源硬上限不可用：由 Driver 按名册对组 RSS 合计做软采样，越限杀该组；面板须标明「开发采样、非内核硬限」。

调用组标识（cgroup 路径／pgid）随调用行落 PG，执行组与脚本宿主组标识随执行行落 PG。cgroup 路径和 pgid 都活得比创建它们的进程久，Flow 引擎重启后仍能找到并清扫。

**资源上限落在哪一层（保护）：**

| 层 | 限什么 | 超限怎么收 |
|---|---|---|
| 调用叶子 | 单个脚本路径子代理整棵树（含 bash／孙进程） | 内核（或 macOS 上 Driver）杀该组；该调用记 `interrupted`（资源原因）；兄弟调用不连坐 |
| 脚本宿主叶子 | 只跑 Starlark 的瘦进程 | 只死宿主；已发出调用按既有失败收口，不把引擎拖死 |
| Driver 叶子 | Driver 本体（受理、代理转发、采样、清组） | 只死 Driver；在途子代理按 Driver down 收口（第 7.2 节），不单独连坐调用 |
| 执行根 | 一次执行内 Driver＋宿主＋所有在途调用的总和 | 整次执行被收掉 → Driver／组空 → supervisor 按意图收敛（资源耗尽须在失败现场标明，避免与业务 `failed` 混读） |

失败后的会话 Task **不**进入上述 Flow 执行 cgroup 树：它们是父会话主 Agent 进程内的工作，资源与额度走会话既有约束。新开的 `recoveryOf` Flow 自己再起一棵执行树。

业务上限（并发数、恢复链进程数、脚本字节等，见第 8 节）管「会不会无限派活」；cgroup／RSS 上限管「已经派出去的进程会不会吃空机器」。两套都要。

**资源快照谁读谁写（观测）：**

```text
Driver 握有各组 cgroup 路径／pgid
  → 秒级读 memory.current / cpu.stat / pids.current（macOS：组 RSS 合计）
  → 写入对应 flow_agent_calls／flow_executions 资源快照列（施工包钉列名与 JSON 形状）
  → 清扫该组前再采一笔终值／peak
  → 面板与管理端读 PG；不另开用量专用通道
```

不做：每调用旁路采样进程；子代理经 stdio／黑板自报 CPU／内存；把观测采样塞进 Driver↔宿主控制通道。Driver 意外 down 后采样停止——与「意外 down 只清现场」一致，启动对账不补造时序曲线。组内 per-pid cmdline 下钻本期不做，先做组级合计。

清理职责分两级，触发点穷举：

- **调用结束（成功、失败、被杀都算）**：Driver 杀该调用组、确认组空，再读调用行——已是业务终态则确认（并核结果文件若路径非空）；仍为 `running` 则补 `interrupted`（若本组因内存／pids／CPU 越限被杀，错误原因标明资源耗尽）。B 被 `kill -9` 时它 `cmd &` 的孤儿在这一步即被清掉，不会活过 settling 去占端口、无人监督地写项目。
- **执行结束（正常成功、失败收口、用户停止、用户放弃、发版排空收完、Driver 或引擎意外退出／排空超时强杀）**：Driver 写完执行结局与结果文件后退出（调用业务终态已由子代理写，或已由本机／对账补 `interrupted`）；supervisor 用操作系统退出通知观察 Driver（它是 Flow 引擎的本机子进程），清扫执行组、确认全部组空，再按第 7.2 节收敛规则写 Flow 级状态。不能依赖子代理「退出前清理」，`kill -9` 没有执行清理代码的机会。正常发版见第 7.1 节有界排空；意外退出或排空超时后，由重启后的启动 PG 对账按同一份名册承担清现场。
- **单一写入者（Flow 级清扫态）**：Driver 不写 `waiting_user`／`succeeded`／`stopped`。任何路径下确认不了组空，Flow 停在 `stopping`，面板显示清理中，「去会话处理」不放行。写 `waiting_user`／`succeeded` 的同一笔事务里落用户可见通知（`flow_waiting`／`flow_succeeded`，见 doc/93）；`stopped` 不落。通知写入失败则整个事务回滚，状态也不翻转。`handed_off` 由接手事务写（第 6 节），不经本组清扫。
- 心跳只用于展示和辅助发现异常，不单独证明进程已退出，也不代替资源快照。

### 3.4 黑板数据面、出生模型与窄凭据

**为什么不换 HTTP。** HTTP 框架成熟、能 curl，但在本机 Driver↔子代理链路上买不到监督真正依赖的东西：子代理被 `kill -9` 时的操作系统死亡通知。换成 HTTP，`wait()` 一点不能少，还多付端口、就绪竞态、本机谁能连。业务行协议（`start/call/result/progress/done/cancel`）等于私有 HTTP——分帧与编码全要自钉，却不是 curl 验收对象。故：数据面统一到 PG（加大结果文件），生命周期统一到 `wait()`／进程组；仅保留 Driver↔脚本宿主控制通道。

**单次调用链路：**

1. 脚本宿主经控制通道发出 call → Driver 查日额度（超额则回失败、不起进程）→ 写 `flow_agent_calls`（prompt、agent 名、`attemptId`、组标识），启动瞬间把行置 `running`（避免子代理连库失败时行卡在 `queued`）。
2. Driver 在本进程解封租户 secrets、按 agent 规格解析模型（doc/34，无平台 key 回退）；为该 call 打开仅本机代理并签发一次性 call 票。
3. Driver 套沙箱与调用组，起子代理；行李：`callId`＋窄凭据＋代理地址＋call 票（env／短握手）。**行李与子代理环境不得含租户 API key／MCP secret／解封主密钥。**
4. 子代理连 PG：读本调用行与**非密钥**装配（agent 规格、model ref、工具名策略等）；跑 Agent 时所有厂商模型调用经本机代理；**每枪回执随进度同一笔事务把本枪 token 用量累加进 `tenant_usage_daily`（`AddDailyTokens`；单 Agent ≤50 枪，不违反「禁止每 token 写库」）**；进度与心跳写本行及 `progress.md`。
5. 退出前：**先**原子写结果文件（若有大正文），**再**在**同一笔 PG 事务**里条件更新本行为 `succeeded`／`failed`（`attempt_id` 匹配且仍为 `running`）、写结果路径并释放存储预留。token 已在第 4 步逐枪落账，终态事务不重复记。**被 `kill -9` 瞬间在途的那一枪不计账**（进程已死、回执未得）——登记为已知边界；已完成各枪的账不受影响。
6. Driver `wait()` ＋清调用组 ＋作废 call 票 ＋读行确认；路径非空但文件不存在 → 不得当成功喂给宿主，补 `interrupted` 或失败。经控制通道把摘要／路径或错误回给脚本宿主。

**调用行谁写哪些列：**

| 列／内容 | 写入者 |
|---|---|
| 创建、prompt、agent 名、序号、组标识、`running`（启动瞬间） | Driver |
| 进度、心跳续约、**逐枪 token 落账**、`succeeded`／`failed`、错误、结果路径 | 子代理（`attempt_id` 匹配；token 逐枪记，终态不重复记） |
| 资源快照（组级 memory／cpu／pids 或 macOS RSS；含采样时刻与可选 peak） | **Driver**（读 cgroup／ps；子代理不写） |
| 取消意图（优雅窗可读字段） | Driver（停止受理后投影到在途调用行） |
| `interrupted` | Driver（`wait()` 后仍非终态，含资源越限）或 supervisor／启动对账 |
| `cancelled` | Driver（进程启动前被停止或失败清理） |
| 调用级 `stopped` | **不保留**。优雅取消由子代理写成 `failed`（带取消原因）或由 Driver 补 `interrupted`；Flow 级 `stopped` 仍只 supervisor 写 |

迟到旧 `attemptId` 的条件更新影响行数 0，直接退出。

**窄凭据（硬门槛）。** 子代理不得持有引擎 DSN，也不得持有解封主密钥（`TAKO_DATA_KEY`／`TAKO_JWT_SECRET` 等）。最小能力：

- 读：本 `callId` 调用行；本租户默认／覆盖 agent 规格与**非密钥**运行时配置（model ref、工具策略名等只读）。
- 写：本调用行允许列；本租户 `tenant_usage_daily` 累加；本租户 `tenant_storage` 的预留／释放（`ReserveStorage` 同一形状）。
- 禁：`tenant_settings.secrets` 及任何含 secret 明文／密文的列；解封相关系统配置；其他 Flow／其他调用行；`flow_runs` 写；沙箱配置写；管理面表；跨租户行。
- advisory lock：锁 key 必须纳入租户（或 call）命名空间；施工包钉「窄凭据进程不得占任意全局 key」，验收含跨租户占锁失败。

验收必须含：凭据越权写邻行失败；无 `tenant_storage` 写权则文件写入配额检查失败而非绕过；窄角色 `SELECT` secrets 失败；子代理／其 bash 的环境与 `/proc/self/environ` 采样不含租户 API key。

**模型密钥怎么进推理（写死，避免「上黑板读」与「独立 proxy」歧义）。**

```text
Driver（有解封权；代理挂在本进程树）
  → 解封 tenant secrets → Resolve(model ref)（doc/34）
  → 在本 Driver 内听本机 UDS（或等价），只接受持本 call 票的请求
  → 子代理自己组 Chat 请求，只连该 UDS（Driver 不代聊）
  → 代理鉴票 → 转发厂商模型 API 并附加真密钥 → 响应回子代理时剥掉密钥
  → 调用结束：关监听、作废票（与 call 同生共死）
```

**归属（本期拍定）。** 密钥纪律独立：子代理永不持钥。进程不独立：代理是 Driver 为本 call 开的本机能力，默认 in-process；可为 crash 隔离做成同 call 的短命转发子进程，仍由本 Driver 启停，不算独立服务。票与监听随 `wait()`／清组结束，不必另做跨副本票库。

**本期不做的形态。** （1）密钥进 env、进 argv、进可被窄凭据读的 PG 列、进 `progress.md`／transcript、把 `TAKO_DATA_KEY` 塞进子代理「自己解封」——在「bash 继承环境 + 出站网络」下可复现泄漏。（2）另起跨 Flow／跨副本常驻的独立 proxy 服务——要另做发现、鉴权、票过期与监督；本期子代理是 Driver 本地子进程，UDS 到本 Driver 已够。（3）Driver 把子代理的整段 Agent 循环搬回自己跑——那是代聊，不是贴钥转发。

**何时再议独立服务（另立方案，不在本期施工包）。** 子代理或沙箱跑到别的机器、会话 run 与 Flow 要共用同一套贴钥面、或出现订阅类 OAuth／选号等必须单独 worker 的协议面。那些条件成立前，禁止借「持钥」把独立 proxy 产品塞进本期完成线。

**装配。** 非密钥规格运行时只读 PG；发版播种默认行。下一枪新调用读到租户覆盖的规格；已在跑的调用不热切（启动时点一次）。密钥始终只在 Driver 侧按该枪现解。

**工具 ctx 已钉死。** 必给：PG `fileLocker`、每进程 `fileBaseline`＋`agentName`、同目录原子写、`ReserveStorage`、项目／call 根与 `workspaceRef`；读工具含 `read_file/read_text_file/list_directory/directory_tree/search_files/get_file_info/read_media_file/read_pdf_text`，写工具含 `write_file/edit_file/move_file/create_directory`，另有 `get_time`、前台 `bash` 和带签名回执的模型代理客户端。项目 `content/` 与 `runtime/` 可读，但只有 `content/` 和本 call 目录可写；runtime 根、宿主目录与其他 call 目录只读。Agent allow 与安全允许集取交集。bash 等命令自然退出，不转后台 job，保留尾部 64,000 字节与全文落盘。记忆、会话历史、技能、MCP、网络搜索／抓取、Flow 嵌套、恢复、提问／计划／等待工具全部禁给；需 secret 的 MCP 本期也不入池。文件工具按字典序取完锁再做存储写入，bash 不经过 `fileLocker`，同项目并发 call 对同一路径仍是后写覆盖，不承诺语义合并。

## 4. PG、文件与状态

### 4.1 持久记录

| 记录 | 保存什么 | 谁读 |
|---|---|---|
| `flow_runs` | 目标、来源会话／项目、当前状态、当前执行、`recoveryOf`／链计数、停止意图（`stop_intent`）、Driver 实例与心跳、最终摘要与结果路径、接手指针（新 FlowId 或关联 Task 引用，施工包钉） | 列表、详情、停止与放弃、主 Agent 读现场、`start_flow(recoveryOf)` |
| `flow_executions` | 一次**脚本路径**执行：脚本、args、种类、结局、执行组与脚本宿主组标识、**执行根／宿主组资源快照**（Driver 写）。无引擎内「恢复执行／Todo 执行」行 | 详情、重启对账、资源面板 |
| `flow_agent_calls` | 脚本路径下一次 A/B/C 调用：序号、提示词、状态、`attemptId`、心跳、活动命令数、取消意图、错误、结果路径、调用组标识、**调用组资源快照**（Driver 写） | 调用时间线、重启对账、子代理自读／自写、资源面板 |
| `flow_events` | 创建、启动、进度、失败、后续脚本未执行、等人、接手（Task／新 Flow）、停止与放弃历史 | 历史页签 |
| `flow_driver_instances`、`flow_draining_builds` | Driver 实例的主机／启动批次／PID＋启动时间／租约与排空请求；实例身份和发版排空是跨副本共享事实 | launcher 释放、supervisor 对账、异机证明恢复、排空 |
| `flow_call_reservations` | 每次调用预留与实际物化字节、释放时刻；终态行与释放同事务，审计行不删 | 配额检查、崩溃补偿；以 `released_at IS NULL` 判断仍占用 |
| `flow_model_usage_keys`、`flow_model_receipts` | Driver 实例的 HMAC 密钥和逐枪签名用量回执；回执按 call＋轮次唯一，重复回放不重复计账 | 模型代理验签、逐枪落账、崩溃后重放 |
| `flow_network_leases` | Linux 调用占用的网络 subnet 与释放时刻；未释放 subnet 由部分唯一索引防重 | 沙箱网络分配与清理 |
| `flow_notifications` | `flow_waiting`／`flow_succeeded` 的待处理、已解决、已关闭记录；title 保存创建时的 Flow 目标 | 通知中心；状态翻转同事务写，接手／放弃同事务解决 |

会话看板 Task 仍在既有 Task 表，不进上表；与 Flow 的关联字段（如 `source_flow_id`）由施工包钉，避免无指针的「口头接手」。

不需要 `flow_steps`、`flow_failures`、outbox、attempt 审计表、脚本版本表，也不需要引擎内恢复规划／Todo 执行表。现有 v1 表如何重建与清理由施工包给出可执行 DDL；未上线窗口不保留旧 v1 Flow，不做数据迁移。

文件至少包括：

```text
runtime/flows/<flowId>/<executionId>/
  result.md
  calls/<callId>/progress.md
  calls/<callId>/transcript.md
```

`result.md` 不只写成功答案。失败时也要列出每个已发出调用的成功、失败、中断或取消状态，并明确写出「后续脚本未执行」，以及错误和已有产物路径，让**主 Agent**回会话时不需要猜现场。未发出的后续调用不是 `flow_agent_calls` 的一行，更不能凭空补出 skipped。Driver down 时，由 supervisor 或启动对账先根据 PG 与已有文件补齐这份记录，再允许「去会话处理」。

**`final_result` JSON 归一（仅脚本路径成功时，Driver 写库）。** doc/89 与现码要求 `final_result` 能被严格解析为 JSON。脚本 `result = …` 本来就是 JSON；若宿主交出非 JSON 文本，Driver 仍归一，不改 doc/89：

1. 输出为空 → 不写成功终值，本执行按失败收口；
2. 输出已是合法 JSON 文本 → 原样写入；
3. 否则 → 写成 `{"report_md":"<原文>"}` 再写入；
4. 归一后超过 256 KiB → 不写成功终值，本执行按失败收口。

会话 Task 路径**不**写旧 Flow 的 `final_result`，也不自动走 doc/89；业务结果在会话／看板／主 Agent 写的项目文件里。`handed_off` 的旧 Flow 面板只留历史与跳转（新 Flow 或 Task）。

### 4.2 状态词表

调用状态：`queued / running / succeeded / failed / interrupted / cancelled`。

- `failed`：子代理明确返回业务错误、脚本明确报错，或优雅取消后子代理带取消原因收尾（见第 3.4 节）；
- `interrupted`：进程被意外终止、Driver down、强杀后无法取得完整结果，或 `wait()` 后行仍非终态由 Driver／对账补写；
- `cancelled`：调用已经被引擎受理、有自己的调用行，但在进程启动前被用户停止或失败清理接管；
- **没有调用级 `stopped`。** Flow 级 `stopped` 只表示用户放弃整场 Flow（supervisor 写入）；运行中停止对已启动调用的收口只用 `failed`（取消原因）或 `interrupted`，见第 3.4 节写入者表。
- 从未发出的后续调用**不创建调用行**，面板以「后续脚本未执行」事件说明，不能把 C 当作 `skipped` 调用展示。

执行状态：`queued / running / succeeded / failed / interrupted / stopped`，结束后不再修改（此处 `stopped` 是**执行级**结局，表示本执行因用户停止而收口；与调用级词表无关，也与 Flow 级 `stopped` 分清）。**没有**执行级 `kind=recovery`。

Flow 状态：

| 状态 | 含义 |
|---|---|
| `queued` | 已创建，尚未被 Claim 启动 Driver |
| `running` | 脚本正常执行，尚未出现需要等人的失败 |
| `settling` | 已有失败或中断，正在等其他在途调用收尾 |
| `waiting_user` | supervisor 已确认进程组清空、现场收齐；等人回父会话处理，或面板放弃 |
| `handed_off` | 责任已离开本 Flow：主 Agent 已关联看板 Task，或已成功创建 `recoveryOf` 新 Flow；本页只留历史与跳转 |
| `succeeded` | 脚本路径最终结果已完成，可发布与交付（doc/89） |
| `stopping` | 停止或放弃已受理，正在清扫整棵进程树；「去会话处理」不放行 |
| `stopped` | 用户放弃后的终态；不可再接手，只能查看历史或重新发起独立 `/flow` |

**删除**引擎内 `recovering`（不再有「点继续 → 引擎规划／跑 Todo」）。词表若仍见历史文档中的 `failed`（预算耗尽），本期不以 continue 预算模型写入；`recoveryOf` 超链上限时工具拒绝即可，旧 Flow 保持 `waiting_user` 直至 Task 接手、放弃或用户另想办法。

`unresponsive` 只是面板根据心跳派生的提示，不是终态。

Flow 级 `waiting_user`／`succeeded`／`stopped` 的写入者是 supervisor（含启动对账），且都在清扫并确认进程组空之后。`handed_off` 由接手事务写入（第 6 节）。Driver 不写这些状态。

`flow_runs.stop_intent`：空串 = 无停止请求；`recover` = 停止（清扫后 `waiting_user`，可回会话）；`abandon` = 放弃（清扫后 `stopped`）。由 stop／abandon 端点在受理事务里写入，supervisor 收敛时读它、写收敛态的同一事务里清空。按钮：执行中（`queued/running/settling`）「停止」；`waiting_user`「去会话处理」与「放弃」。

## 5. 调用完成、长命令与 watcher

一次调用必须同时满足以下条件才算完成：

1. 子代理进程已经由操作系统报告退出；
2. 它的调用组已清扫并确认空——bash、`cmd &` 孤儿和孙进程按组成员身份归属，不追 ppid（见第 3.3 节）；
3. 调用行已是业务终态（`succeeded`／`failed`）或已被补 `interrupted`；若结果路径非空，对应文件必须存在（原子写文件先于终态行，见第 3.4 节）。路径非空而文件缺失，不得当成功经控制通道喂给脚本宿主。

因此 C 等待的不是 A/B 的一句「我完成了」，而是完整退出、组空与黑板落账（含文件）。

Flow 子代理的 bash 不使用普通会话的后台任务机制。命令运行多久，工具调用就等待多久；没有后台任务行，也没有命令终态唤醒模型的第二套协议。

每个子代理内可以有 watcher：它把本进程正在运行的命令数、命令摘要、开始时间和输出路径写入自己的 `progress.md`，并**直接**写进 `flow_agent_calls`（Driver 不再投影命令列表）。watcher **只**管活动命令观测，**不**采 CPU／内存，也不把 `N=0` 当作成功证明；子代理被杀后 watcher 也会死，最终 `interrupted` 由 Driver 或 supervisor／启动对账补写。组级 CPU／内存／pids 快照由 Driver 读内核账本写入同一调用行（第 3.3 节），与 watcher 分工，互不替代。

长命令不因心跳缺失被自动判死。A 永久卡住时 Flow 可以一直停在 `settling`，但用户始终能停止整个 cgroup／进程树。

## 6. 失败之后：人回父会话，主 Agent 接手

### 6.1 为什么不在引擎里「继续」

上一版在 `waiting_user` 后设引擎内 continue → 恢复规划 LLM → 再拉 chat 同款 Driver 跑 Todo。那样等于在 Flow 引擎里再造半套会话运行时：cgroup 叶子、进度行、日额度、借不借 session 全要重钉一遍，而 doc/85 本来就把「持续语义判断」划给主 Agent + Todo／Task。

本期拍死：**脚本失败收口是 Flow 引擎的活；怎么修是父会话主 Agent 的活。** 引擎不提供 `POST …/continue` 起恢复 Driver，不跑恢复规划器，不 Claim 任何 `recovering` 执行。

### 6.2 谁触发、何时动

```text
supervisor 写 waiting_user（现场已齐）
  → 同事务落 flow_waiting 通知（doc/93）
  → 用户看到铃铛／面板「去会话处理」
  → 用户打开父会话并发送消息（或等价地触发一轮主 Agent）
  → 主 Agent 本轮才运行；运行前／运行中用工具读 Flow 详情与 result.md
  → 主 Agent 决定分支（第 6.3 节）
```

**工具挂载（2026-11-28 修订）**：`read_flow` 在**本会话存在任意未删 Flow** 时挂进主 Agent 工具池，不限 `waiting_user`——成功态事后追问（「什么情况／结果怎样」）同样要能读现场，不能让模型只凭 `content/` 里的中间笔记猜「没完成」。装配时同时注入最多 8 条短目录（`flowId`、`status`、`goal` 截断、`resultPath`）与指引：成功态以 `status`、`resultPath` 与已发布文件（doc/89）为准，需要正文再 `read_file`。`start_flow` 仍只在本会话有 `waiting_user` 时挂（成功态开 `recoveryOf` 语义不成立），恢复指引接在短目录之后。落点 `profile.go` `assembleFlowMounts`；机器断言 `scripts/acceptance/flow_parent_visibility_live.sh`。

**去会话处理**（建议）：`POST /api/flows/:id/open_session` 或前端纯跳转——校验 `waiting_user`、打开／聚焦来源会话；**不起** Driver，**不**改 Flow 状态（仍 `waiting_user`，直到真正接手）。是否在跳转时销 `flow_waiting`，由 doc/93 与施工包同批钉：倾向「真正接手（Task 关联或 `recoveryOf` 成功）或放弃时才销」，避免只点开瞄一眼就当处理完。

**明确不做：** Flow 一进 `waiting_user` 就自动创建父会话协调 run／自动投喂主 Agent。

### 6.3 主 Agent 的三条分支

**(a) 看板 Task（小修／语义续作）。**  
主 Agent 用现有 `TaskCreate`（及既有看板／`wait_task` 机器）在本会话把剩余工作做完。创建与该 Flow 关联的 Task 的同一笔事务（或紧邻的显式接手 API）把 Flow 置 `handed_off`，记下 Task 引用，记事件，销 `flow_waiting`。进度、失败重试、额度、工具 ctx 全部是会话既有行为。旧 Flow **不**因 Task 成功而变 `succeeded`，也**不**自动 doc/89 发布——除非将来另立「主 Agent 显式完结并提交 final_result」接口（本期不做）。

**(b) 新 Flow（重编排）。**  
主 Agent 调 `start_flow(goal, script, args, allowAgents, recoveryOf=旧FlowId)`。受理事务：核对旧 Flow 属主且为 `waiting_user`；核对 `recoveryOf` 链未超 8；创建新 Flow（`queued`）并 Wake Claim；旧 Flow → `handed_off`，记下 `newFlowId`；销 `flow_waiting`。新 Flow 仍走脚本路径（OS 进程子代理 + `allowAgents`），与会话 Task 无关。创建路径不起 Driver。链上第 9 次 `recoveryOf` 被拒；旧 Flow 保持 `waiting_user`，可改走 Task 或放弃。

**(c) 放弃。**  
用户在面板点「放弃」（第 9 节）：不经主 Agent。supervisor 写 `stopped`。

旧结果如何复用由主 Agent 自己表达：Task 提示词引用 `result.md`／成功调用路径；新 Flow 的 `args` 或只读输入引用旧产物。引擎不做脚本指纹匹配，也不自动宣告某旧结果可复用。

### 6.4 与停止的关系

运行中「停止」清扫后仍进 `waiting_user`（`stop_intent=recover` 语义改为「可回会话」，不是「可点引擎继续」）。之后同样走第 6.2–6.3 节。`stopped` 与 `handed_off` 上主 Agent 不得再当可接手现场去建关联 Task 或 `recoveryOf`（工具／API 拒）。

## 7. 调度领取、Driver down、发版排空与启动对账

Driver 是 Flow 引擎经 Claim 启动的本机子进程，由同一进程内的 Driver supervisor 监督。它不自动重启旧执行；意外退出只做清理与状态收敛。正常发版与意外停机分开，不共用「全员 interrupted」的默认后果。

### 7.0 调度循环与 Claim（谁把活变成 Driver）

**病灶（没写领取时）：** `start_flow` 成功后库里已有 `queued`，面板能看见，但正文只写了 supervisor 如何收尸、启动对账又不扫 `queued`——没有演员负责出生，Flow 会永远停在「已创建、未开跑」。

**领取者：** Flow 引擎进程内的**调度循环**（与 supervisor 同进程、通常为 goroutine；不是子进程）。它是开跑的唯一分配者／领取者。

**循环形态：** 常驻；默认定时 tick（量级对齐 v1：约 1 秒一轮，施工包钉旗标）+ 事件 Wake。`start_flow`（含 `recoveryOf`）创建路径在事务提交后 `Wake`。每轮尝试 Claim；无可领或租户已满则等到下一轮。

**领取对象（仅一类）：** `flow_runs.status = queued`——初始 `/flow` 与主 Agent 提交的 `recoveryOf` 新 Flow。**没有**恢复执行／`recovering` 领取物。

**Claim 怎么做：** 一笔 PG 事务内 `FOR UPDATE SKIP LOCKED`（或等价行锁）选出候选，核对租户活动执行未超上限后做条件更新：推进 Flow／执行进入 `running`，写入本机 `driver_instance_id` 与心跳起点。Claim 前先启动同二进制的阻塞 launcher；事务提交并把启动字节交给 launcher 后，launcher 才 `exec` 成 Driver，因此不会出现「PG 已记 running、进程却还没开始启动」的窗口。若 Claim 后、release 前失败，launcher 被回收，execution／instance 留待 supervisor 对账。多副本下同一行只有一个 Claim 成功。

**领不到时：** 租户并发已满、排空中停领、或行已被别人抢走 → **保持 `queued`**。默认每租户 8 个活动 Driver，跨副本按 PG 计数；旗标为 `-flow-max-drivers`，同一部署的各副本必须一致。

**与创建路径的分工：** HTTP／工具路径禁止直接起 Driver。发版排空的「停接新活」= 调度循环停止 Claim（受理端也可同时拒新建 `start_flow`）。

**与启动对账的分工：** 启动对账扫描 `running / settling / stopping`，补 interrupted、清组、按第 7.2 节收敛——**不**把 `queued` 当半截执行修，也**不**自动叫醒父会话主 Agent。引擎重启后调度循环继续 Claim 仍在 `queued` 的行。

**Claim 成功、进程未起就死了：** 库里可能已是 `running` 且挂了 `driver_instance_id`，但没有活进程 → 对账／supervisor 按意外 Driver down 清现场 → 按意图进 `waiting_user`。

**与停止 `queued` 的竞态：** 谁先条件更新成功谁赢——领到了按运行中停止收；没领到按无 Driver 的 queued 停止直接收敛。

**明确不做：** 内部 MQ／outbox 当 Flow 工作队列；Claim 接管别机半截 Driver；把调度循环或 supervisor 拆成独立 OS 进程；Claim 会话 Task。

### 7.1 三条停机路径

| 路径 | 触发 | 怎么做 | 落到哪 |
|---|---|---|---|
| 正常发版／换 Driver 二进制 | SIGTERM、滚动发布、显式升级 | 有界排空（本小节下文） | 多数执行自然收完；只有超时残留进 `waiting_user` |
| 崩溃／`kill -9` | 进程没机会收尾 | 启动对账清现场（第 7.2 节） | 调用／执行补 `interrupted`；组空后 Flow → `waiting_user`，等人回会话 |
| 迁到另一台机器 | 部署把 Flow 引擎挪走 | 旧机先走排空；排空失败或旧树不可确认时，由部署层杀干净旧树后再对账 | 同排空或同崩溃 |

**为什么换 Driver 不能「杀掉再接着开 C」。** 戏就一帧：Driver 已启动 A、B，脚本卡在等待，C 还没有调用行。此时「下一步开 C」只活在这个 Driver 进程的脚本内存里。换掉该进程后，A、B 即使当孤儿跑完，也没有旧脚本去创建 C。要么让**同一个** Driver 把 A→B→C 跑完再换（排空），要么中断后人回父会话，由主 Agent 另作安排（第 6 节）。本期不做换进程后认领旧脚本。

**有界排空（正常发版默认）：**

```text
收到发版／SIGTERM
  → 停止受理：新建 Flow（含 recoveryOf）；调度循环停止 Claim（已 queued 的先不领）
  → 已在跑的 Driver 不杀：在途调用继续；脚本仍可发出尚未发出的后续调用（如 C）
  → 等到：本机活动执行归零，或达到硬上限 T
  → 归零：旧 Driver 与执行组已空，再启动新二进制；本轮发版不制造 waiting_user
  → 超时：对仍在跑的执行强杀进程树，按意外 Driver down 补调用／执行 `interrupted`，组空后 Flow → `waiting_user`
  → 超时残留的 Flow：人回父会话后各由主 Agent 接手（残留成本，不是每次发版的默认账单）
```

`T` 做成旗标，默认值由施工包钉死并配一条测试。排空期间面板可显示「发版排空中」；超时强杀写入的失败结果应标明发版超时中断，避免和业务调用级 `failed` 混读。

没把正常发版从 Driver down 里拆出会怎样：每一次滚动发布都把当时所有在跑 Flow 打进 `waiting_user`，用户回来各要主 Agent 处理一遍——运维动作被收成全场业务中断。

### 7.2 意外退出后的观察与对账

1. **正常观察。** supervisor 从 `wait()` 得到 Driver 退出通知。Driver 正常退出（执行结局与结果文件已写完；调用业务终态已由子代理写或已确认）时，supervisor 清扫执行组、确认空，再按下面收敛规则写 Flow 级状态，写收敛态的同一事务清空 `stop_intent`；Driver 意外退出时，supervisor 先按 PG 与文件把没有终态的调用补成 `interrupted`、执行补成 `interrupted`、写失败结果，再清扫确认空，最后按同一规则收敛。
2. **启动对账。** Flow 引擎在崩溃重启后，或排空超时强杀并换二进制后，扫描仍处于 `running / settling / stopping` 的记录，执行同一条收敛链；它补的是 PG 与文件现场，不启动旧脚本、不重跑 B、不自动创建恢复执行、不自动叫醒主 Agent，也**不**把仍在 `queued` 的行当成半截执行去「修复」。排空成功、活动执行已归零时，启动后对账不应再把已收完的执行打成中断。引擎起来后，**调度循环**继续 Claim 仍在 `queued` 的行（第 7.0 节）。
3. **不能确认时。** 若本机 cgroup 或进程组仍不为空，Flow 保持 `stopping`，面板显示正在清理；清理完成前「去会话处理」不可用。心跳只辅助发现异常，不能替代进程退出与进程树清空的确认。
4. **放弃的即时收敛。** 放弃只在 `waiting_user` 受理，此时进程组已确认空、没有 Driver 在跑。端点把状态置 `stopping`、`stop_intent=abandon` 并提交后通知 supervisor；supervisor 确认组空（此时必然为空）即写 `stopped`。通知丢失时由 `stopping` 行的周期对账兜底，不依赖通知必达。

**清扫确认后的收敛规则（supervisor／启动对账共用；写状态的同一事务落／不落通知见 doc/93）：**

```text
stop_intent = abandon
  → Flow = stopped（不落通知）
stop_intent = recover
  → Flow = waiting_user（落 flow_waiting；可回父会话）
无停止意图（正常／意外退出收尾）
  → 本执行已有可用终值且执行成功 → succeeded（落 flow_succeeded）
  → 否则 → waiting_user（落 flow_waiting；等人回会话，由主 Agent 接手）
```

Driver 不写以上任一 Flow 级状态。`handed_off` 不经本规则，见第 6 节。不再按「恢复链已用次数 ≥ 8」在清扫后写 `failed`。

Driver 只由本机 supervisor 确认。迁机时：旧机器先排空；若旧机器上的进程树不可确认，另一台机器不得假装清理完成。运维在**旧主机**核对持久记录的 host／boot／Driver PID＋启动时间／名册／PGID，并在确认整棵树没有可执行成员后，运行 `yktako -flow-attest-host-cleared <executionID> -host <hostID> -boot <bootID> -pgid <PGID> -reason <原因> -confirm`（离线命令，必须带 `-confirm` 和非空原因）。命令分别持久化 `driver_death_reported_*` 与 `host_clearance_attested_*`；当前副本只消费这两份证明，不读或 signal 外国主机 PID。周期 supervisor 随后按 execution 级 PG 锁重放签名用量回执、恢复仍运行的 execution／调用、收敛 Flow 并完成 instance；第二副本重读已完成实例，不重复恢复。身份、证明或回执损坏都会阻止业务收敛。

因为旧执行从不被另一实例接管，本方案不需要旧方案的跨副本抢占 running Driver、续租代次或同脚本重放。`driver_instance_id` 与心跳只用于面板和本机清理。**谁能开始一次尚未开跑的执行**，由调度循环的 Claim 条件更新决定（第 7.0 节）；多副本可以同时争领 `queued`，但同一行只有一个成功，且领到的副本只在本机起 Driver，不接管别人已经在跑的半截执行。

## 8. 脚本契约、控制通道与上限

本期只保留同步、失败即停的宿主接口（不是业务行协议，保留）：

```text
agent(prompt, agent, key=None, label=None, schema=None, outputSchema=None) -> 值
map_agent(prompts, agent, concurrency=1, schema=None, outputSchema=None, keys=None, labels=None) -> [结果对象, ...]
phase(name) / log(text) / print(x, ...)
args / json.encode / json.decode / len / range / str
result = 最终 JSON 值
```

`str(x)` 只做转字符串（规划模型常按 Python 习惯写出）；拼进提示词时数字／对象仍优先 `json.encode(x)`。

`map_agent` 没有 `key=`／`label=` 单数参数——要给每项定键或标注，用 `keys=`／`labels=`（各与 `prompts` 等长的字符串列表），或把每项写成字典 `{"prompt": …, "key": …, "label": …, "schema": …}`（字段只允许这四个；逐项 `schema` 优先于组级 schema）。`key` ≤128 字节，`label` ≤256 字节；`concurrency` 缺省 1，合法 1–8，且不得超过该 Flow 的并发上限。位置序照上一块写：`agent()` 第一个位置参数是 prompt，`map_agent()` 第一个是 prompts——写反会把代理名绑到提示词上。

`map_agent` 收齐整组请求后受理，按 `concurrency` 启动进程，并等全组落定：全部成功才按输入顺序返回结果对象列表；任一项失败或中断，成功项结果保留，后续脚本语句不执行。没有 `optional`、`strict=False` 或把部分失败交给脚本自行判断的路径。落定判据见第 5 节；宿主从 **Driver↔脚本宿主控制通道**拿返回值，不从子代理管道解业务帧。

每个结果对象带调用身份，业务正文在 `value`：

```text
{
  "callId": "fc_…",     # flow_agent_calls.id
  "callSeq": 2,         # 整场 execution 连续序号（不是组内从 1 重数）
  "agent": "researcher",
  "key": "",
  "label": "",
  "value": <子代理输出原值>,
}
```

脚本用 `drafts[i]["value"]` 取正文；需要认人时用 `callId`／`callSeq`。列表下标仍与输入 `prompts` 对齐（并发完成可以乱序，交回脚本前按序号排好座位）。组内 call 帧的 `items[i].seq` 必须等于 `frame.seq + i`。

Starlark 方言允许顶层 `for/if` 与顶层变量重新赋值；禁止文件、网络、时间、随机数、`while`、`load` 和递归。`start_flow` 在创建 Flow 前完成解析、名字解析、宿主参数检查和 `result` 赋值检查；同一规划 run 最多提交 3 次。真实模型一次通过率仍需实测，但不阻塞施工包编写。

**Driver↔脚本宿主控制通道（仅存的私有控制协议）。** 宿主发 call、收返回值／错误、进度摘要（若需要）走这一条；帧集合、编码与单行上限由施工包用真实进程往返钉进测试。不恢复 `start/call/result/progress/done/cancel` 那套子代理业务行协议。

**Driver↔子代理。** 无业务帧。出生握手只递身份；结果与进度在黑板。

| 项 | 上限 |
|---|---|
| 脚本 / args / 单个 prompt | 64 KiB / 64 KiB / 32 KiB |
| 单条结果 / 最终结果 | 256 KiB / 256 KiB |
| 单组与全 Flow 并发 | `concurrency` 1–8；全 Flow 同时最多 8 个子代理 |
| 真实子代理 OS 进程 | 同一 `recoveryOf` 链内，各脚本路径 Flow 累计 64 个（会话看板 Task 不计入） |
| 单个 Agent | 最多 50 轮模型调用；长 bash 不按固定墙钟判死 |
| 心跳 | 默认 5 秒；过期只提示，不单独决定重跑 |
| 子代理 PG 连接 | 每进程 1 条；粗算 ≤8×租户 Driver 上限，纳入 `max_connections` 预算 |
| 进度写频率 | 禁止每 token 写库；资源快照秒级写库（禁止 50ms 写库；那是杀组节奏不是观测节奏） |

**Linux cgroup 资源上限（保护；旗标可调，下表为默认起点）：**

| 角色 | `memory.max` | `pids.max` | `cpu.max` |
|---|---|---|---|
| 脚本宿主叶子 | 256 MiB | 32 | `25000 100000`（约 25% 核） |
| Driver 叶子 | 512 MiB | 128 | 不单独节流（由执行根覆盖） |
| 调用叶子（脚本路径子代理） | 1 GiB | 256 | `100000 100000`（约 1 核；可不另节流则施工包写明） |
| 执行根 | ≈ 宿主上限 + Driver 叶子上限 + 全 Flow 并发上限 × 调用叶子上限（例：8×1 GiB 量级时根约 8–9 GiB，按机器再缩） | 各叶子之和加余量 | 可选：略小于叶子之和，防多路同时打满 |

一律 `memory.swap.max=0`、`memory.oom.group=1`。macOS：无上表硬限，Driver 对脚本宿主／调用组用与上表 memory 同量级的 RSS 软阈值杀组；CPU 占空比若保留，由 Driver 自己做，**不**再挂独立 `flowsup` 进程。墙钟时间不限（长 bash 可以跑很久）；累计脚本 CPU 时间若另设，只约束宿主叶子、不含等子代理阻塞的时间，施工包决定是否本期启用。

资源快照字段（观测）挂在调用行／执行行，由 Driver 写入；与上表上限对照展示（例如 current／max）。租户级同时活动 Driver 上限保留为 `-flow-max-drivers`，默认 8；Claim 与调用组受理共用 `flow-tenant:<tenantId>` advisory lock，跨副本按 PG 实数计数，满额时 Flow 留在 `queued`。

## 9. 面板、API 与既有行为

面板直接读 PG，至少显示：Flow 状态、当前阶段、每次执行、每个调用的状态与错误、最近心跳、活动命令数、**组级资源快照（memory／cpu／pids 或 macOS RSS，对照上限）**、失败结果、`recoveryOf` 链计数、`newFlowId`／关联 Task 跳转，以及按状态显示的操作按钮。跨 Flow 的管理员汇总读同一快照字段集；是否另做管理页由施工包钉。

- 只有 `waiting_user` 时显示「去会话处理」与「放弃」（该状态仅在 supervisor 清扫确认后写入，见第 3.3 节）；
- `queued / running / settling` 显示「停止」，不显示「去会话处理」与「放弃」；
- `stopping` 显示清理中，停止幂等回当前态，去会话与放弃均拒绝；
- `settling` 显示还在等谁，不允许与旧进程并行接手；
- `handed_off` 提供新 Flow 与／或关联 Task 入口；
- `stopped` 只显示历史与重新发起独立 `/flow` 的入口；
- `succeeded` 沿用 doc/89 的 `resultPath/resultPublishStatus` 与 `republish`；
- 发布 `blocked` 不改变已经成功或已经等待用户的执行结局，也不自动叫醒主 Agent。
- 通知中心见 [doc/93](93-Flow通知中心-等待与终态的应用内通知.md)：与状态翻转同事务写入；销账 = abandon／接手（Task 关联或 `recoveryOf` 成功），去会话不销；**不再**依赖引擎内 continue。doc/93 正文已按本翻案对齐。

读口沿用项目 Flow 列表、详情和历史；写口保留 `stop`、`republish`，新增 `abandon`。「去会话处理」只让页面跳到既有父会话，不新增后端 `open_session` 接口，也不起 Driver；**不**新增起恢复 Driver 的 `continue`；旧 `pause/resume/resolve` 不进入本期。所有新接口先 curl 实跑，再把字节同步进 `expected.json`、`19v6-04` 和 `contract_test.go`；状态翻转仍发 `flows_changed`。

**停止（`POST /api/flows/:id/stop`）。** 受理 `queued / running / settling`，在一笔 PG 事务里把状态置 `stopping`、`stop_intent=recover`、记停止事件；若已有 Driver，则把在途调用行标上取消意图（第 3.4 节）；到点仍活则杀组。执行结局记 `stopped`。已有执行的 Flow 由 supervisor 在 Driver 退出、清扫确认空后收敛 `waiting_user`，用户可回会话。尚未被 Claim 的 `queued` Flow 没有进程组，在同一笔事务里直接收敛 `stopped` 并清空停止意图；与 Claim 竞态见第 7.0 节。运行中想彻底放弃：先停止进 `waiting_user`，再放弃。

**放弃（`POST /api/flows/:id/abandon`）。** 只受理 `waiting_user`，置 `stopping`、`stop_intent=abandon`、记放弃事件，销 pending `flow_waiting`（doc/93），提交后 supervisor 收敛 `stopped`。不创建新执行、不改已有执行结局、不触发主 Agent、不交付。双击放弃由条件更新防重。

## 10. 施工组织与完成线

本期只有**一个完整施工包**：从 `/flow` 创建到面板、失败等人、主 Agent 接手（Task 或 `recoveryOf`）和脚本成功交付一次完成，不能只交执行器或只交页面。

代码落点：`yk-tako-eino/internal/flow/flow_v2_{types,schema,store,runtime_store,runtime,driver,host,agent,process,sandbox,network,resource,proxy,receipt,assembly,operator,handoff,acceptance}.go` 承担状态、Claim、Driver、Host、窄凭据、沙箱、资源、回执与恢复；`internal/flowhost/` 是 Starlark 宿主；`cmd/yktako/{main,flow_runtime}.go` 装配普通引擎、launcher／Driver／agent 三种内部模式；`internal/flow/flow_{api,tools,store,types}.go` 与 `internal/runengine/tasktools.go` 接父会话工具和 Task handoff；`internal/runengine/workspace_publish.go` 接项目发布／删除协调。2026-12-10 runengine 拆包后：flow 契约视图 DTO 与 ctx 身份盒留 core（`internal/runengine/{contract_views,run_box}.go`），core→flow 导出别名在 `internal/runengine/export_aliases.go`，装配胶水在 `internal/flow/{coordination,handlers,mounts,web_tools}.go`。项目产物在 `runtime/flows/`，最终结果发布进 `content/`。前端落在 `web/src/FlowView.vue`、`web/src/FlowDock.vue`、`web/src/flowApi.ts` 与对话页接入；通知中心由 doc/93 施工。会话引擎不再创建 Flow 子 run/session，Node／QuickJS 执行链和 continue／恢复规划／Todo Driver 均已退役。

施工包必须先钉死：真实 API 字节、DDL、Claim（仅 `queued`）、控制通道、Driver 内 call 级代理、子代理沙箱网络、两级 cgroup 与资源快照、状态迁移（含 `handed_off` 接手事务）、排空、启动对账、日额度、工具 ctx 清单、`recoveryOf` 链计数、Task↔Flow 关联、doc/93 销账触发与本文对齐、错误码与测试夹具。没有临时实现；不在创建 HTTP 路径起 Driver；不为失败修复另起 chat 同款 Driver。

**确定性测试（摘）：**

- A/B 成功才允许发出 C；B 失败时在途 A 收尾、无 C 调用行；
- 业务失败／被杀分记 `failed`／`interrupted`；资源越限原因不与业务 `failed` 混读；
- `waiting_user`／`succeeded`／`stopped` 只在 supervisor 确认组空后出现；Driver 不写；
- 无 `continue` 起恢复 Driver；无 `recovering` 领取；Claim 只领 `queued`；
- 人回会话前不自动起主 Agent run；本会话有任意未删 Flow 时主 Agent 经 `read_flow` 可读现场（含 `succeeded`，2026-11-28 起），`start_flow` 仍仅 `waiting_user` 时挂；
- Task 关联接手 → `handed_off`，旧 Flow 无新 `final_result`／不自动 doc/89；
- `start_flow(recoveryOf)` 成功 → 旧 `handed_off`、新 `queued` 经 Claim 起 Driver；第 9 次链上创建被拒；
- 脚本成功终值 JSON 归一；双击放弃只收敛一次；排空停 Claim；两副本争领同一 `queued` 只有一个 Driver；
- `kill -9` 后 `tenant_usage_daily` 已含该调用已完成各枪的用量（逐枪落账）；终态条件更新与存储预留释放同一笔事务。

**施工包钉死的落地选择：**

| 项 | 当前实现 |
|---|---|
| 发布准入 | 活 run、未终态 Flow、活调用与正在发布结果都参与准入；workspace 行锁＋publication advisory lock＋共享 runtime flock 协调发布和删除，锁忙返回 409 `117113` |
| 删除忙保护 | 未终态 Flow 或 pending／publishing 结果返回 409 `120205`「项目还有未完成的工作」；`stopping/waiting_user/handed_off` 均按未终态保护，无 `recovering` |
| 租户级 Driver 上限 | 默认 8，`-flow-max-drivers` 配置；Claim 与 call-group 都用 `flow-tenant:<tenantId>` advisory lock，跨副本按 PG 计数，满则留 queued |
| 工具执行 ctx | 文件读写／媒体与 PDF 读取、`get_time`、前台 bash；记忆、历史、技能、MCP、联网、嵌套与恢复工具禁给，逐项清单见第 2 节 |
| 存储预留补偿 | call 终态与 reservation 释放同一事务；Driver 清理、启动对账和异机证明恢复都会释放仍持有的预留，审计行保留并以 `released_at IS NULL` 判定 |
| 通知同批 | `waiting_user/succeeded` 与 pending 通知同事务；Task handoff、`recoveryOf` handoff、abandon 同事务 resolved；doc/93 负责通知中心页面与浏览器收口 |

**活体与对抗（摘）：**

1. A/B/C 正常跑到发布与父会话交付；
2. B 失败 → `waiting_user` → 通知可见 → 人回会话 → 主 Agent 建 Task 接手 → `handed_off`；
3. 同上路径走 `start_flow(recoveryOf)` → 新 Flow Claim 跑通；
4. 不回会话则无自动协调 run；排空超时进 `waiting_user` 后同样等人回会话；
5. 停止 → `waiting_user` → 放弃 → `stopped`；`kill -9` 孤儿随调用组清扫；
6. Linux cgroup kill／撑爆叶子；macOS 普通进程组与 RSS 软杀；
7. 仅 Claim 后出现 Driver；两副本争领只有一个成功。

收尾按改动面运行 `go test ./internal/runengine`、`go vet ./internal/runengine`、前端 typecheck/build、契约断言与活体验收。

### 10.1 验收记录（2026-11-27）

最终验收二进制为 `flow92-debug-10`。macOS 二进制 SHA-256 `91db463a1a70a64a28094a574dc9226541ba0ff009c12ed42236852fb9bfc72c`，Linux 交叉编译产物 SHA-256 `9662b3dc0e71fd008ac959d0f2b9a35c4d2456764c1ab476e295bdb30ac77254`。

| 验收 | 结果 | 证据 |
|---|---|---|
| Go 测试 + vet | 通过 | `go test ./internal/runengine`、`go vet ./internal/runengine` |
| 前端 typecheck/build | 通过 | `web/` 下 `npm run typecheck`、`npm run build` |
| Linux 交叉编译与测试二进制编译 | 通过 | `/tmp/yktako-flow92-linux`、`/tmp/yk-tako-runengine-linux.test`；cgroup 单测在 Darwin 按平台跳过，未在 Linux 执行 |
| 沙箱与安全 | 32 条断言通过 | `sandbox-final-r9.log` |
| 崩溃、孤儿进程、用量回执与恢复 | 203 条断言通过 | `crash-final-r15.log` |
| 双副本 Claim 与对账 | 55 条断言通过 | `multireplica-final-r7.log` |
| 通知与浏览器 | 72 条断言通过 | `notifications-debug10.log` |
| Flow 生命周期 | 66 条断言通过 | `lifecycle-debug10.log` |
| 全量契约 | 626 通过／0 失败／5 跳过 | `contract-final-r4.log` |
| 真实模型活体抽验 | 37 通过／0 失败 | `spotcheck-real-model-debug10.log` |

表中证据日志已于 2026-11-29 随施工包留档至 `doc/log/2026-11-27-92-Flow项目进程与用户触发恢复/evidence/`（原 `tmp/92-Flow项目进程与用户触发恢复/`）。

**验证边界**：以上活体均在 macOS 完成。Linux 侧只验证了引擎与测试二进制的交叉编译，没有在 Linux 真机执行 cgroup 单测或活体；因此不能把「macOS 验收全绿」写成「Linux cgroup 真机已验证」。本次未 commit、未 push、未 deploy。

## 11. 明确不做

- 自动失败恢复、自动重试、Driver down 后自动续跑，或 `waiting_user` 后自动起父会话协调 run；
- 发版后自动叫醒主 Agent，或换 Driver 进程后认领旧脚本接着开未发出的调用；
- 引擎内恢复规划 LLM、`POST …/continue` 起恢复 Driver、chat 同款 Todo Driver 进程；
- 为失败修复新增独立「恢复 Agent」规格／模型／工具池（修的活交给已有主 Agent + 看板 Task）；
- 独立注册中心或跨机 Driver 接管；
- 从脚本静态推导未发出的调用，或为这类调用保存 prompt／依赖图；
- 同脚本回放、`past()`、脚本版本、attempt 与「结果已交付」分界；
- Redpanda Flow 调度、outbox、跨副本旧 Driver 接管；
- 在 `start_flow` 的 HTTP 或工具路径里直接 `fork/exec` Driver（开跑只经调度循环 Claim）；
- 把调度循环或 supervisor 再拆成独立 OS 进程专管领取／收尸；
- 子代理后台 bash、`waiting_jobs` 停靠与命令唤醒；
- 独立 Flow 会话、暂停、脚本主动向人提问；
- 子代理跨机器分散执行；
- macOS 对主动脱离进程组命令的硬保证；
- 用本机 HTTP／gRPC 做 Driver↔子代理业务数据面，或恢复子代理业务行协议；
- 子代理持有引擎 DSN 或解封主密钥，或运行时从 `agents/*.md` 读出厂规格；
- 凭据或租户模型密钥放进 argv；密钥进子代理 env、进窄凭据可读列、进 transcript／progress；
- 子代理「自己解封 secrets」或平台 key 回退；
- 另起跨 Flow／跨副本常驻的独立模型 proxy 服务（或把 Driver 代聊当成「代理」）；本期只允许 Driver 内 call 级本机代理；
- 需 secret 的 MCP 进本期 Flow 子代理工具池（stdio secret 启动进 env，代理贴不上钥）；
- 为 CPU／内存另起 `flowsup` 式旁路监督进程、每调用 sidecar，或让子代理自报资源用量；
- 本期做组内每个 OS pid 的 cmdline 下钻面板；
- 本期「主 Agent 显式完结旧 Flow 并写入 `final_result`／走 doc/89」——Task 路径结果留在会话侧。

## 12. 所以这解决了什么

用户能看到每个已发出的子代理调用到底在运行、失败、被中断还是取消；B 出错不会连坐尚在运行的 A，也不会让未发出的后续调用凭空出现在调用列表里。长命令不会提前交差，Driver 消失不会留下需要旧实例接管的半截执行。

子代理业务面走 PG 黑板；脚本宿主仍经短控制通道与 Driver 说话；密钥经 Driver 内 call 级代理贴钥，不进子代理 env。日额度在受理 call 时检查，用量逐枪落账（被杀在途枪不计账为已知边界），文件先于终态行落盘。两级组既有硬上限（Linux）／软采样杀组（macOS），又有 Driver 直接读组写入的快照。

失败收口之后，**不再**在 Flow 引擎里再造半套会话：不跑恢复规划器，不起 chat 同款进程。人回父会话，由主 Agent 用现有看板 Task 修，或 `start_flow(recoveryOf)` 开新脚本 Flow，或面板放弃——与 doc/85「语义判断走主 Agent」对齐，只把稀路（失败后）还回去。开跑侧：创建只写 PG，**调度循环 Claim** 才起 Driver。正常发版走有界排空。发布受阻保留已成功的业务结局，删除／发布遇锁返回明确的忙状态，租户 Driver 默认上限为 8，工具按固定允许集装配；通知在状态翻转同事务写入，并由接手或放弃同事务销账。旧方案中自动回放、引擎内自动修复和跨副本接管这三组复杂机器都不再需要。
