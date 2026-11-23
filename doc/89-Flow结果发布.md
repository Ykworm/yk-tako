# 89 · Flow 结果发布：终态结果落成项目里的可读文件

> 性质：**已落地（2026-11-23 施工并验收）**：发布链路、reconcile 补发、republish 端点、file_ref 交付日志行、前端渲染全部完成；快闸全绿（go test ./internal/runengine）、契约用例 98 全绿、活体四场（正常发布 / kill 补发与幂等 / 同名 -2 / blocked 重试）全绿，脚本入库 `scripts/acceptance/flow_publish_live.sh`。浏览器走查 M13 见 tmp/85-动态工作流/手工验收.md（交付时待用户走查项）。
> 施工包交审时修正两处（2026-11-23 钉接缝时发现）：§2.2 澄清「逻辑路径」语义；§2.3 载体从「帧」改为「runlog 持久日志行」——帧是易逝的（Redis runlive，收口 300s TTL，历史回放走 log），持久载体只有 runlog，帧词表因此不变。
> 前置真源：[doc/85](85-动态工作流Flow.md)（Flow 运行时与终态契约，v1 已施工、手工验收中）、[doc/74](74-并行任务工作区隔离.md) §9（发布准入与恢复的先例）、[doc/76](76-项目内容目录与运行资源容器.md)（content／runtime 容器布局）、[doc/48](48-前端可用性欠账.md) §10（md 文件预览，doc/79 补充）、[doc/40](40-响应信封统一.md) §4（业务码唯一登记处）。
> 立项：2026-11-23，来源 = doc/85 v1 手工验收 M7 的两个实测发现（见 §0），需求四点为用户原话。

## 0. 背景与病灶：谁想要什么，不做会怎样

业务场景：用户在会话里发 `/flow` 委托一个后台调研（12 个主题 × researcher 并发 4 × 汇总）。Flow 跑完，succeeded，最终结果是一份 24159 字符的 JSON（12 个 topics + 12 段 summaries），**完整存在库里**（`flow_runs.final_result`，2026-11-23 实测 `fl_01M83HYJHJDHT6R19GMJKD2GMB`）。然后用户回到来源会话，想看这份调研——链条在两处断了：

**断点 1：交付消息只带前 2000 字。** Flow 到终态后，交付不是转发结果原文，而是程序按模板重拼一条「协调通知」喂给交付 run 的模型：`agent_task_delivery.go` 的 `buildCoordinationInput`（flow 分支）用 `truncatePlain(*f.FinalResult, 2000)` 硬切前 2000 个 rune，**不带截断标记**。24159 字的结果切完只剩开头（topics 数组 + 第 1 条 summary），JSON 语义上没写完。交付 run 是纯说明性 run，没有任何工具能去库里补读全文——模型只能如实回答「summaries 只完整可见第 1 条，其余 11 条不在我收到的载荷里，我不会凭印象补写」。用户看到的就是一句「被截断了」。

**断点 2：结果在项目里无处可指。** `final_result` 只存在于 Postgres，文件系统上没有任何副本（这条流水线没人调过 `write_file`）；用户想留存，唯一途径是详情页逐段看或手工连库导出。Task/DAG 线没有这个问题——那边执行者把产物写进工作区文件、结果 JSON 带 artifacts 路径，最终结果经发布链进 `content/`（doc/74/76 已落地的机器）；Flow 的 v1 明确拍掉了结果文件（doc/85:118），没接这条链。

不做的后果：每一个产出大结果的 Flow，交付注定不完整；「任务完成」在用户的项目目录里不留任何痕迹；后续会话想引用结果，只能重新人肉导出。用户对此的四点原始诉求（2026-11-23 原话，本方案的需求原文）：

1. 返回的 reply 里有看 detail result 的入口；
2. 结果应该用 md 保存，而不只是存数据库；
3. 完成后迁移到项目文件夹（用户看得到的 content/）；
4. reply 里点击文件链接打开文件，顶部显示可复制的文件路径。

## 1. 目标与非目标

**目标（四句对应上面四点）：**

1. Flow succeeded 后，**引擎程序**（不是 JS、不是模型）把最终结果发布成项目 `content/` 里一个人话命名的 `.md` 文件；
2. 来源会话的交付 reply 带一个**结构化、可点**的文件引用（新帧），点开复用现成的 md 预览，顶部显示可复制的相对路径；
3. 交付节选帽保留，但节选旁边**带文件路径**，声明「全文以文件为准」；
4. 发布失败不吞不重试死循环：状态可见（详情页），用户可手动重发。

**非目标：** 不改 `final_result` ≤256KiB 契约与 JSONB 校验；不动 JS 只读模型（M4 判红线）；不做在线编辑、不做每轮 call 输出的多文件导出（仍留 runtime/ 与库）、不做用户自选发布目录、不补存量 Flow（未上线窗口，无存量）、不做 MD 排版模板美化；`report_md` 之外的 JSON→MD 语义化渲染不做（见 §2.2 的理由）。

## 2. 设计

### 2.1 发布链路与状态机

链路（每步四问：做什么／不做会怎样／输入从哪来／输出到哪去）：

```text
JS 返回终值
  → flowFinishSucceeded 事务（现状）：succeeded + final_result + flow_finished 通知行
      【新增第 5 步】同事务置 result_publish_status = pending
        （不做会怎样：事务后进程崩溃则 Flow 成功但永远无人发布；同事务登记才保证「成功必有 pending」）
  → 发布执行（终态事务提交后）：按 §2.2 生成 MD → 写 content/
      【新增】成功 → published + result_path；失败 → blocked + result_publish_error
        （输入：flow_runs 行的 goal/final_result/finished_at；输出：content/ 下一个 .md 文件）
  → crash 窗口：进程在 pending 与终写之间死掉
      【新增】reconcile 扫「succeeded 且 pending」补发布（幂等：目标文件已存在且头部 flowId 相同 → 直接 published）
        （不做会怎样：kill -9 一次，用户的成功 Flow 就永久丢文件）
  → blocked 不自动重放（对齐 doc/74 §9.3 的 blocked 语义：失败可能是权限/磁盘类，盲目重试只会刷屏）
      详情页「重新发布」按钮 → POST republish → 回 pending
```

**多副本纪律**：并发双发布的防重不靠进程互斥，靠 DB——`result_publish_status` 用单条 `UPDATE ... SET status='publishing' WHERE status='pending'` 的 CAS 抢占，抢到的执行者才写文件；抢不到的直接退出。两个副本同时 reconcile 也只有一个能抢到。文件写入用既有的原子写（`atomicWriteFile`，temp+rename，`workspace_result.go` 同款），不会出现半截文件被读到。

### 2.2 文件与命名

- **路径**：`<YYYY-MM-DD>-<目标短标题>.md`。标题 = `truncateTitle(goal)`（与会话标题、Flow 卡同一来源，三处一致）+ 文件名 sanitize（去路径分隔符与控制字符；具体规则施工包定）。**路径里没有 flowId**——ID 是机器身份，用户不想知道；flowId 只出现在文件头元信息与库里。
  存库与展示一律用**逻辑路径**（相对 content 根，如 `2026-11-23-智能体基准调研.md`）——content 根就是文件工具与用户文件列表的项目根（doc/76），逻辑路径即用户复制、点开用的那一份；物理字节落在项目容器的 `content/` 目录下。行文里写「content/<文件>」只表示「content 里的这个文件」，`content/` 前缀本身不进任何存储与展示字节。
- **同日同名冲突**：追加 `-2`、`-3` 后缀，**永不覆盖**已有文件（那可能是用户改过的）。
- **文件结构**（两段）：
  1. 元信息头：flowId、目标原文、终态、完成时间、来源 runId——想溯源时能从这里找回库里的记录；
  2. 正文，按这个约定生成：
     - final JSON 是对象且顶层含**非空字符串字段 `report_md`** → 用它作正文；
     - 否则 → ```` ```json ```` 代码块包 pretty-printed 全量 JSON。

  为什么留 `report_md` 这个口子：引擎是程序，不知道 `{topics, summaries}` 的语义，把任意 JSON 渲染成漂亮报告是不可能通用完成的；唯一知道数据语义的是脚本作者（写 JS 的人或规划模型）。给一个**显式约定字段**：想要人话报告，脚本在终值里放 `report_md`；不想要，兜底照样发布——任何形状的结果都能落成文件，只是好看程度不同。
- **只发一个 .md**：v1 不再另发 `result.json`。选了 `report_md` 时原始 JSON 不在文件里，但它在库和详情页，元信息头能定位回去。

### 2.3 交付 reply 与 file_ref 日志行

- **载体是持久日志行，不是帧。** 帧是易逝的：run 的实时帧存在 Redis `tk:runlive:<run>`，收口后 300 秒 TTL 自删，历史回放一律从 PG 的 runlog 取全文。所以 file_ref 的持久载体是一行 `runlog_entries`：`role='file_ref'`，`text` = JSON `{"path":"2026-11-23-标题.md","title":"目标短标题"}`（键序 path→title，逻辑路径）。这沿用的正是工具卡的既有先例：tool_call/tool_result 也活在 runlog 行里，doc/78 的改动文件、doc/52 C5 的技能卡都从 log 行派生——**log 是会话里结构化内容的唯一持久载体**。帧词表因此一个字不动。
- **写入时机**：创建 `flow_finished` 交付 run 的同一事务内（`CreateCoordinationAttempt`）。正常路径下此时发布已完成（终态先于通知消费），path 已就位；若发布仍 pending/blocked（罕见竞态），日志行退化为 `text={"status":"pending"}`，前端不渲染文件行，reply 照常说明结果在详情页——卡片与详情随发布完成后的 `flows_changed` 补上文件入口。
- **前端渲染**：log 流出现 `role=file_ref` 行时渲染成一行文件引用（标题 + 文件名），点击调现成的 `openFile(path)`（`ChatDock.vue`）打开 `WorkspaceFileView` 的 md 预览（doc/48 §10），顶部显示完整逻辑路径 + 一键复制。实时收口与历史回放走同一条渲染路径——这正是选 log 行而不是帧的原因：只写一个渲染器，天然活在回放里。
- **通知输入文案**（`buildCoordinationInput` flow 分支）：2000 字节选保留，其后追加：「完整结果已发布到项目文件 `<逻辑路径>`，向用户交付时引用该文件；节选可能被截断，不要编造节选之外的结论，以文件与详情页为准。」模型据此自然把文件路径写进 reply。

### 2.4 API 与业务码

- `GET /api/flows/:id` 的 data 增加 `resultPath`（字符串，未发布为空）、`resultPublishStatus`（pending/publishing/published/blocked/空）——详情页据此显示发布状态与「重新发布」按钮（仅 blocked 时）。
- 新写端点 `POST /api/flows/:id/republish`：blocked → pending，由 reconcile/driver 领走执行。权限与现有 Flow 写端点同档（member/owner；viewer 回 `403 111203`）。
- 施工中若需要新业务码（例如 republish 对不可重发状态的拒绝），统一登记进 doc/40 §4，不在代码里散落。

## 3. 契约字节变化清单（快闸与活体同批跟）

| 变化 | 位置 | 同批义务 |
|---|---|---|
| 会话 log 新增 `role=file_ref` 行 | log 端点返回行（role/text 字段已有，新 role 值） | 前端 log 渲染同批；快闸现有钉字节场景（user/assistant）不受影响 |
| flows API 新字段 | `GET /api/flows/:id` 详情与工作区列表响应（键追加在既有键序**末尾**） | `scripts/acceptance/expected.json` + `check-expected.sh` + doc/19v6-04 同批 |
| 新端点 republish | 请求/响应/错误体 | 同上；若新业务码 → doc/40 §4 |
| 通知文案 | `buildCoordinationInput` flow 分支 | 手工验收清单 M7 备注口径更新 |

## 4. 验收与完成线

- **快闸**：`go test ./internal/runengine`（帧词表、flows API 字节、republish 错误体）。
- **活体**：新 `scripts/acceptance/flow_publish_live.sh`，四场：
  1. 正常发布——真跑一轮 Flow，断言 content/ 出现 `<日期>-<标题>.md`，头部含 flowId，正文含结果数据；
  2. kill 补发布——发布前 `kill -9`，重启后 reconcile 补上，幂等不重复建文件；
  3. 同名冲突——同日同目标跑两轮，第二个文件带 `-2`；
  4. blocked 重试——制造发布失败（如目录只读），断言 blocked + 错误可见，恢复后 republish 成功。
- **手工验收**：清单加 **M13**（浏览器：reply 里 file_ref 可点、打开 md 预览、顶部路径可复制、详情页发布状态与重试按钮、移动端 Dialog 内同样可用）。
- **前端**：`npm run typecheck` + `npm run build`。
- **文档同批回填**：本篇头注（已落地/部分落地）、doc/README §1、doc/16 §2/§3、doc/40（若有新码）、手工验收清单 M13。
- **完成线一句话**：四场活体全绿 + M13 浏览器走查通过 + 快闸红 0，才算交付；只有「文件写出来了」没有「reply 里点得开」不算——四点诉求缺一即返工。

## 5. 边界与已知取舍

- **用户后来改名/删除文件，reply 里的引用会断**：不修。文件是发布出来的导出物，权威副本始终在 `flow_runs.final_result`，详情页永远可达；为断链加路径别名机器不值得。
- **2000 字帽保留**：帽防上下文爆炸的初衷仍然成立，这次缺口不是帽本身，而是「帽之外无处可去」——文件路径补的正是这一环。帽值要不要降（如 800）留给施工包按真实通知长度定。
- **发布是 Flow 成功的附加动作，不参与成败判定**：发布失败不回滚 succeeded——结果已经存在且权威，文件只是它的一次投影；这正是 blocked 只影响展示、不影响 Flow 终态的原因。
- **存量 Flow 不补发**：未上线窗口，没有存量流量，不为不存在的数据写迁移。
