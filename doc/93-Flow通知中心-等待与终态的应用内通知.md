# 93 · Flow 通知中心：waiting_user 与终态的应用内通知

> 性质：**方案（已点头）**。本文定义 Flow 状态翻转时面向用户的通知层。
> 状态：✅ 已落地。通知存储、API、状态／通知同事务、接手与放弃销账、事件和前端接线已随 doc/92 施工；2026-11-27 通知中心前端终审与收口完成——`flow_notifications_live.sh` 72 条断言与浏览器终审 `flow_notification_ui_live.sh` 53 条断言当日全绿（场景见第 8 节）。
> 日期：2026-11-26 立项。同日用户拍板两个岔路：**只管 Flow**（现有 TaskAttention 五类处理项照旧，两个入口并存）；**只做应用内**（PG 通知行 + 导航角标 + 列表 + SSE 实时亮，不做浏览器推送／邮件）。
> 2026-11-26 按 doc/92 恢复翻案重写销账：不再有引擎内 `continue`，也不再有 Flow 级预算 `failed`／`flow_failed`。等待通知在 **abandon／接手**（看板 Task 关联，或 `start_flow(recoveryOf=…)` 成功）的受理事务里机械 resolved；「去会话处理」只跳来源会话，不销账。本期挂钩只发 `waiting_user`／`succeeded`。
> 前置真源：[doc/92](92-动态工作流Flow-项目进程与用户触发恢复.md) 的状态词表与单写者规则、[doc/40](40-响应信封统一.md) 的信封与业务码规则、[doc/46](46-变更同步与事件通道.md) 的租户级事件流。
> 与 doc/92 的关系：doc/92 定义「状态怎么翻转、谁写」，本文定义「翻转时怎么告诉用户」。通知行与状态翻转**同一笔 PG 事务**写入。doc/92 的施工包已包含本文后端挂钩；通知中心前端的最终收口仍按另一 chat 的所有权单独确认。
> 代码落点：`yk-tako-eino/internal/flow/flow_v2_store.go`（通知存储与同事务挂钩）、`internal/flow/flow_api.go`（通知端点）、`internal/flow/flow_v2_runtime.go`／`flow_v2_store.go`（接手与放弃销账）、`web/src/FlowNotifications.vue`、`web/src/App.vue`、`web/src/flowApi.ts`、`web/src/mutation.ts`、`scripts/acceptance/flow_notifications_live.sh`。详见第 8 节。
> 本文不自行宣布服务版本号，也不把示例 JSON 当作已验收字节。

## 0. 一句话

Flow 进入 `waiting_user`／`succeeded` 时，写状态的那笔事务同时落一条用户可见的通知；导航铃铛角标亮起，通知列表点击直达 Flow 面板。用户真正接手（关联看板 Task，或开出 `recoveryOf` 新 Flow）或面板「放弃」时，受理事务机械销掉等待通知——不靠用户手动关，也不靠任何后台补发组件。只点「去会话处理」瞄一眼不算销账。

## 1. 先演完整的一场戏

用户周一上午在项目里发 `/flow`：「A、B 两个主题并行调研，都完成后交给 C 汇总」。这种活要跑十几分钟，用户发完就去干别的了——这正是 Flow 存在的意义：后台干活，干完来交付。

第 3 分钟 B 的子代理报错。doc/92 的机器侧链条全部正确执行：A 不被连坐、跑完存好结果；脚本停在原地，C 不启动；Driver 写完失败现场退出；supervisor 清扫进程组、确认空，把 Flow 写成 `waiting_user`。

**没有本文时，链条到这里就断了。** 用户下午回来：父会话里没有消息（chat 交付只挂 succeeded 终态，`waiting_user` 不挂）；项目「需要我处理」列表里没有它（TaskAttention 的 SQL 不查 flow 表）；导航任务角标不亮。除非用户自己想起来点开 Flow 面板，否则这个 Flow 永远停在那里。而 doc/92 的核心设计恰恰是「没有任何后台流程会自动重试」——整个方案里唯一能让事情继续前进的角色是**人回父会话后的主 Agent**，却没有一环负责告诉用户「轮到你了」。

**有本文后**，同一场戏的后半段变成：

```text
supervisor 清扫确认空
  → 同一笔事务：写 Flow=waiting_user + 落一条 flow_waiting 通知（收件人=Flow 属主）
  → 事务提交后发 flow_notifications_changed 事件
  → 用户若开着页面：铃铛角标实时 +1；若关着页面：回来打开时重拉，角标照样亮
  → 用户点开铃铛，看到「Flow X 停住了，等你回会话处理或放弃」
  → 点击通知 → 跳到 Flow 面板，看到失败现场
  → 点「去会话处理」→ 只跳来源会话；Flow 仍 waiting_user，通知仍 pending（瞄一眼不算处理完）
  → 父会话主 Agent 建关联看板 Task（或 start_flow(recoveryOf)）
      → 接手事务：旧 Flow=handed_off + pending flow_waiting → resolved
  → （另一条路）面板点「放弃」→ abandon 受理事务销等待通知；supervisor 收敛 stopped，不落新通知
```

没有「通知与状态同事务」会怎样：状态写了、通知没写（进程在两件事之间崩溃），用户又回到什么都收不到的老问题。没有「真正接手／放弃才销账」会怎样：用户只点开瞄一眼，角标就灭了，回来以为处理过了，现场还停着。

## 2. 本期已经收敛的选择

1. **只管 Flow。** TaskAttention 的五类（question / plan_review / interrupted / delivery_failed / publication_blocked）不改、不收编；任务角标与通知铃铛是两个并存入口。收编五类是另一个大任务，不在本期。
2. **只做应用内。** 通知是 PG 里的一行 + 前端读面；关页面就看不到，回来打开能补上。不做浏览器 Notification API、邮件、短信。
3. **不复用 `agent_notifications`。** 那张表是内部投递队列，语义是「该起哪个 run 去交付」，消费方式是往来源会话发 chat 消息；本文的表语义是「该提醒用户什么」，消费方式是用户点击。两种生命周期混在一张表里，写入者和销账规则都会互相打架。succeeded 的 chat 交付仍走既有 `agent_notifications(kind=flow_finished)`（doc/89），与本文并存。
4. **通知与状态翻转同事务。** 写 `waiting_user`／`succeeded` 的 supervisor 收敛事务，各自在同一笔事务里落通知。没有 outbox、没有事后补发、没有独立通知 worker。本期 Flow 级无 `failed` 终态，也不落 `flow_failed`。
5. **销账机械触发。** 等待通知只在 **abandon 受理**，或 **接手受理**（Task 关联成功，或 `recoveryOf` 创建成功）的事务里 resolved。信息类通知由用户显式 dismissed。「去会话处理」（跳来源会话／可选 `open_session`）**不** resolved、**不** dismissed。
6. **chat 交付不替代、不被替代。** succeeded 的 chat 交付（doc/89）照旧发进来源会话；通知是跨项目的入口与角标，两者并存，内容不重复存储——通知只存标题快照和指针，正文在 Flow 面板读 PG 与文件。

## 3. 哪些翻转发通知，哪些不发

| 翻转 | kind | 性质 | 写入者（与状态同事务） | 销账方式 |
|---|---|---|---|---|
| → `waiting_user` | `flow_waiting` | 待操作 | supervisor 收敛事务（含启动对账） | abandon／接手（Task 关联或 `recoveryOf` 成功）受理事务机械 resolved |
| → `succeeded` | `flow_succeeded` | 信息 | supervisor 收敛事务 | 用户显式 dismissed |
| → `stopped` | 不发 | — | — | 放弃时用户在场；abandon 已销 waiting，收敛 `stopped` 不再提醒 |
| → `handed_off` | 不发 | — | — | 接手事务销 waiting；不新增通知行。继任 Flow／Task 各自生命周期另计 |

`waiting_user` 的每条到达路径都发：调用业务失败、被 kill -9、Driver down、引擎重启对账、用户停止后收敛、发版排空超时强杀后收敛。其中只有「用户停止」这一条用户可能仍在场，其余用户都不在场——这正是本方案要补的缺口。

本期**不发** Flow 级 `failed`／`flow_failed`：doc/92 已取消预算耗尽写 Flow `failed`、取消引擎内 continue；链深拒建等失败留在工具／API 错误与旧 Flow 仍 `waiting_user`，等待通知继续亮着，不另插终态失败通知。

`succeeded` 已有 chat 交付为什么还要通知：chat 消息只落在来源会话里，用户不打开那个会话就看不到；通知给的是全应用可见的角标和跨项目入口。两者职责不同：chat 是交付正文，通知是「有结果了，点这里去看」。

## 4. 存储：flow_notifications

新表 `flow_notifications`，一行 = 一条用户可见通知：

| 字段 | 内容 |
|---|---|
| `id` | `fn_` 前缀 ULID |
| `tenant_id` / `user_id` / `workspace_id` | 收件人 = Flow 属主（取自 `flow_runs`），可见性按这三元组过滤 |
| `flow_id` | 指向的 Flow；点击跳转用 |
| `kind` | `flow_waiting`／`flow_succeeded`（本期无 `flow_failed`） |
| `status` | `pending`／`resolved`／`dismissed`（见下） |
| `execution_id` | 触发本次通知的执行：waiting 指失败／停止收口的那次，终态指最后一次 |
| `related_flow_id` | 可空；`recoveryOf` 接手销账时写入新 FlowId，列表可展示「已开出继任 Flow」 |
| `task_id` | 可空；看板 Task 接手销账时写入该 TaskId |
| `title` | `flow_runs.goal` 的快照，列表展示用，不回查 |
| `created_at` / `updated_at`／`resolved_at` | 排序、展示与销账时间 |

不存正文、不存结果摘要——通知只是指针，现场在 Flow 面板读 PG 与 `runtime/flows/` 文件。类别文案由前端按 `kind` 派生（第 6 节），不进库。

**状态词表：**

- `pending`：等用户处理或查看。角标只数 pending。
- `resolved`：用户已真正操作（接手或放弃受理），机械写入，只用于 `flow_waiting`。
- `dismissed`：用户显式关闭。两类都可关；`flow_waiting` 被 dismissed 后若 Flow 仍停在 `waiting_user`，不会再发新通知（直到下一次进入 `waiting_user` 的状态翻转）——这是用户明确选择「我知道了，先不处理」的后果，如实登记，不做「关了又弹」。

**防重与更新规则（多副本下靠数据库，不靠进程内锁）：**

- `flow_waiting`：同一 Flow 至多一条 pending。部分唯一索引 `(flow_id) WHERE kind='flow_waiting' AND status='pending'`；写入用 upsert——已有 pending 行就更新它的 `execution_id`／`updated_at`，没有才插入。同一 Flow 多次失败／停止再进 `waiting_user` 时，用户看到的始终是同一条通知被刷新，不是叠出多条。
- `flow_succeeded`：终态由单写者写入、不重复翻转；唯一索引 `(flow_id, kind)`（限成功类），冲突时不写（`ON CONFLICT DO NOTHING`），对账重放、重新发布、页面刷新都不会多出第二条。

**写入者穷举：**

1. **supervisor 收敛事务**（doc/92 第 3.3 节／第 7.2 节）：写 `waiting_user` 时 upsert `flow_waiting`；写 `succeeded` 时插 `flow_succeeded`（并保留既有 `agent_notifications(kind=flow_finished)`，见 doc/89）。启动对账走同一条收敛链，同样落通知。`stopped` 不落通知。
2. **接手事务**（doc/92 第 6 节）：Task 关联成功，或 `start_flow(recoveryOf=…)` 创建成功——同一笔事务把旧 Flow 置 `handed_off`，并把该 Flow 的 pending `flow_waiting` 置 resolved；Task 路径写 `task_id`，`recoveryOf` 路径写 `related_flow_id`（新 FlowId）。
3. **abandon 受理事务**（doc/92 第 9 节）：把该 Flow 的 pending `flow_waiting` 置 resolved（此时状态置 `stopping`，最终收敛 `stopped` 不发通知）。
4. **dismiss 端点**：用户显式关闭，pending → dismissed。

**明确不是写入者／销账者：** 「去会话处理」、可选 `open_session`、仅打开 Flow 面板或通知详情——都不改通知 `status`。

## 5. API

新接口一律走 doc/40 信封（`code` → `message` → `data`）。业务码施工时分配并登记进 doc/40 第 4 节（施工包已预留 `120201`／`120202` 等，以施工包与 doc/40 同批为准）。

**列表：**

```text
GET /api/flow-notifications?cursor=&limit=
响应 data：{"items":[{notificationId,flowId,relatedFlowId,taskId,kind,status,executionId,title,createdAt,updatedAt,resolvedAt},...],"nextCursor":"…","pendingCount":2}
```

按 `updated_at` 倒序分页；`pendingCount` 单独给角标用，前端不自己数。可见性：只返回当前用户自己的通知（tenant + user 过滤）。

**关闭：**

```text
POST /api/flow-notifications/:id/dismiss
响应 data：{"notificationId":"fn_…","status":"dismissed"}
```

pending → dismissed；已 dismissed 幂等回当前态；resolved 不可关（已操作完的通知没有「关闭」语义），回状态冲突。找不到或不属于当前用户：404，不泄露存在性。

**没有公开的 resolve 端点。** resolved 只从接手／abandon 受理事务里产生——「通知说等你决定」和「你已经决定了」必须是同一个事实的两面，不允许用户手动把等待通知标成已处理而 Flow 还停在 `waiting_user`。

## 6. 事件与前端

**事件：** 复用 doc/46 租户级事件流，新增 type `flow_notifications_changed`，字节仍是 `{seq,type,id,at}`，`id` 用 flowId。在通知事务提交后发，与 `flows_changed` 同级——事件是优化不是真源，发失败只记日志；漏事件的客户端靠重拉补上。

**前端重拉时机（与 TaskAttention 同一套规则）：**

1. 收到 `flow_notifications_changed`（防抖后重拉）；
2. 事件流重连；
3. 窗口重新聚焦；
4. 登录／切换账号。

**界面：** 导航栏加铃铛入口，角标 = `pendingCount`；展开是通知列表，每行 = 标题快照 + 类别文案 + 时间 + 关闭按钮。类别文案：`flow_waiting`「停住了，等你回会话处理或放弃」、`flow_succeeded`「已完成」。点击行跳转 Flow 面板（按 flowId）；关闭按钮调 dismiss。铃铛与任务角标并存，各数各的。`waiting_user` 面板上「去会话处理」只跳来源会话，角标不因这一跳而灭。列表压在视口内，超出时列表区内部滚动——app 壳 `html/body overflow:hidden`，页面本身不滚动，固定面板若不带滚动，长列表底部就是够不着的死区（2026-11-27 终审实测后修复）。

## 7. 与 doc/92 的接缝

本文不改 doc/92 的状态机，只在写状态／受理的事务里加通知动作：

1. **supervisor 收敛事务**（doc/92 第 3.3 节单一写入者、第 7.2 节收敛规则）：写 `waiting_user`／`succeeded` 时落对应通知（第 4 节写入者 1）。`stopped` 分支不落。
2. **接手事务**（doc/92 第 6.2–6.3 节）：Task 关联或 `recoveryOf` 成功时销等待通知（写入者 2）。
3. **abandon 受理事务**（doc/92 第 9 节）：销等待通知（写入者 3）。
4. **去会话处理** 不挂钩销账（与 doc/92 第 6 节倾向一致）。

doc/92 已含上述挂钩指向；状态词表与清扫确认规则以 doc/92 为准。通知写入失败 = 整个事务回滚，状态也不翻转——不允许出现「状态到了、通知没到」的半截现场。

## 8. 施工组织与完成线

施工在 doc/92 与本文同批点头之后启动，并并入 doc/92 的一个完整施工包。2026-11-27 已落地部分：`internal/runengine/` 的通知存储与 API、supervisor 收敛与接手／abandon 事务挂钩；`web/src/` 的通知铃铛组件与 `flowApi.ts`；`mutation.ts` 事件词表；契约快闸与活体验收脚本。同日前端终审完成，本文收口为已落地。

**2026-11-27 已跑验收**：`flow_notifications_live.sh` 72 条断言通过，覆盖状态与通知同事务、反复失败防重、Task／`recoveryOf`／abandon 销账、「去会话处理」不销、succeeded 与 chat 交付并存、dismiss 幂等与跨用户 404、启动对账落通知，以及浏览器实时角标和重开补拉。

**2026-11-27 前端终验收口**：新增 `scripts/acceptance/flow_notification_ui_live.sh`（Node runner `flow_notification_ui_check.mjs`，53 条断言当日全绿），补齐此前浏览器未覆盖的场景：

1. 页面开着时 Flow 落 `waiting_user`，角标无刷新 +1（租户事件流实时），面板即时出现新行；
2. 刷新后角标与列表从服务端 `pendingCount` 恢复，不依赖内存状态；
3. 切到团队租户角标清零、切回恢复；退出重登（rail 卸载重挂）角标恢复——覆盖 doc/93 §6 的全部重拉时机（租户切换走事件流重建，`onopen` 触发重拉）；
4. 223 条通知（215 pending）跨页：游标链闭合、`pendingCount` 恒取服务端值、条目无重复、最后一条可达；
5. 390px 移动端：抽屉内铃铛可达、面板宽度不溢出、「去来源会话」可点通且面板收起；
6. viewer：面板无 dismiss 按钮（`canWrite=false`），API dismiss 回 403 `111203`。

终审发现并修复一处缺陷：通知面板原为固定定位且高度无上限，而 app 壳页面不滚动，长列表底部不可达（终审以 223 条实测坐实）；改为面板压在视口内、列表超出时内部滚动（第 6 节），代码注释同步更正。dismissed 后 Flow 仍 `waiting_user` 不重复弹由既有 72 条断言覆盖（「dismissed notification stays dismissed」）；下一次真正翻转进 `waiting_user` 才按「无 pending 行才插入」落新 pending 行，由 upsert 的部分唯一索引语义保证（`upsertFlowWaitingNotificationTx`，已核代码；已终态 Flow 对账早退不再写通知，故重放不会重复弹）。

**确定性测试：**

- B 失败收敛：`waiting_user` 与 `flow_waiting` 行同事务出现；模拟事务中途失败则两者都不出现；
- 多次再进 `waiting_user`：同一 Flow 只有一条 pending `flow_waiting`，`execution_id` 随最新收口更新；
- Task 关联接手：通知 resolved，且写上 `task_id`；双击／第二次关联在 `handed_off` 上被拒，不重复销账报错；
- `recoveryOf` 接手：通知 resolved，且写上 `related_flow_id`；旧 Flow `handed_off`，新 Flow 自己的终态另发通知；
- abandon 受理：通知 resolved；随后收敛 `stopped` 不落新通知；
- 「去会话处理」／仅打开面板：通知仍 pending；
- succeeded：`flow_succeeded` 行出现，chat 交付（doc/89）不受影响、照旧发；重新发布不重复插；
- `handed_off`／`stopped` 无新增通知行；
- dismiss：pending → dismissed，幂等；resolved 拒绝；跨用户／跨租户 404；
- 启动对账收敛到 `waiting_user`／`succeeded` 的记录同样落对应通知。

**活体：**

1. 真跑 B 失败 → 浏览器铃铛角标亮（SSE 实时）；关页面重开，角标仍在（重拉补上）；
2. 点通知跳 Flow 面板 → 点「去会话处理」→ 角标仍亮 → 父会话主 Agent 建 Task（或 `recoveryOf`）→ 角标灭；
3. 停止 → `waiting_user` → 通知出现 → 放弃 → 通知销账、无新通知。

收尾按改动面运行 `go test ./internal/runengine`、`go vet ./internal/runengine`、前端 typecheck/build；新端点字节先 curl 实跑再入 `expected.json`、`19v6-04` 与 `contract_test.go`。

## 9. 明确不做

- 浏览器推送、邮件、短信等离站提醒；
- 收编 TaskAttention 五类处理项（两个入口并存是本期拍板）；
- 通知正文／结果摘要存储（通知只是指针）；
- 通知偏好、免打扰、订阅管理；
- 跨用户订阅（收件人恒为 Flow 属主）；
- 复用 `agent_notifications` 或改动 chat 交付链；
- 独立通知 worker、outbox、事后补发组件；
- 引擎内 `continue` 销账、Flow 级 `failed`／`flow_failed`（本期无此终态）。

## 10. 所以这解决了什么

doc/92 把「等人」设计成恢复机制的唯一入口，本文补上「告诉用户轮到你了」这一环：失败等人不再只有面板里一个被动状态，而是一条与状态同事务落库、角标可见、点击直达、真正接手或放弃才销账的通知。成功另有应用内入口，不再只依赖用户恰好打开来源会话。整条链没有新增任何后台自动角色——提醒的写入者是已有的状态单写者，销账的触发者是已有的用户／主 Agent 操作，通知中心只是把这两件已经发生的事如实端到用户眼前。
