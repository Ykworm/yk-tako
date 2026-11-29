> 性质：**施工记录**（施工包原样归档，冻结；只回答「当时怎么施工的」，与 `doc/NN` 冲突以 `doc/NN` 为准）。
> 状态：以同目录 `README.md` 与代码为准；结论提炼见 [README.md](README.md)。
> 结果：✅ 已落地（2026-11-28）：恢复轮活体 PASS=47／FAIL=0；浏览器终审 `flow_takeover_ui_live.sh` 20 断言 0 红；快闸／vet／typecheck／build 全绿。
> 未做项：无（施工包完成线全数满足）。
> 归档：2026-11-29 自 `tmp/95-flow-takeover-recovery` 搬入；相对链接已按新位置校正。

---

# 施工包：Flow 接手拍改「恢复轮」（doc/95 §8 修订）

> 性质：施工包（用户点头后开工）。方案真源：doc/95 §8（2026-11-27 修订）＋ doc/92 §6.2/§6.3。
> 日期：2026-11-27。施工面：`yk-tako-eino/`。交付单位：本文完成线全部满足。

## 1. 背景与病灶

Flow 进入 `waiting_user` 后，人处理它的正确顺序 doc/92 §6.2 已钉死：

> 用户打开父会话并发送消息（或等价地触发一轮主 Agent）→ 主 Agent 本轮才运行；运行前／运行中用工具读 Flow 详情与 result.md → 主 Agent 决定分支（§6.3：看板 Task／`start_flow(recoveryOf)`／建议放弃）。

doc/95 施工时把「接手」做成了面板按钮「接手处理」：前端塞死一句接手指令（`App.vue` `takeoverFlow`：`接手处理 Flow X：先 read_flow 读现场，然后修好脚本用 start_flow(recoveryOf=X) 重跑…`）并立刻 `onSend()`。后果：

1. **人被跳过**——点按钮后模型朝预设方向（修好重跑）开跑，用户没被问过"要往哪修"；
2. **没有问卡**——用户要的「先解释错误 → 给选择 → 可自由写」不存在；
3. **两套入口**——「接手处理」（代发指令）与「去会话处理」（只跳转）并排，与 doc/92「只有一种情况：回到会话触发一轮」冲突。

后端机器本身已经齐了，不动：Task 接手与 `recoveryOf` 两条分支的同事务 `handed_off`＋销 `flow_waiting`（`flow_v2_handoff.go`）、`read_flow`／`start_flow` 工具与会话级注入（`profile.go`）、doc/47 问卡、abandon 直通。**缺的只是前端交互形状与 profile 指引串里的流程顺序。**

## 2. 完整业务链路（端到端）

```
Flow 脚本调用失败 → supervisor 清扫确认进程组空 → Flow=waiting_user（现场收齐：result.md／调用结局）
  → 同事务落 flow_waiting 通知（doc/93，已落地不动）
  → 用户在通知中心点「去来源会话」或 FlowView 点「去会话处理」
      → 跳来源会话；若会话空闲，前端代发一条指针种子（普通 POST /api/runs 消息，只有 flowId，无方向指令）
      → 若会话已在跑或已有 pending 问卡：只聚焦，不重发（幂等）
  → 主 Agent 恢复轮起（profile 已按「会话有 waiting Flow」注入 read_flow／start_flow＋恢复指引）
      → 第一拍 read_flow 读现场 → 第二拍向用户解释问题 → 第三拍 ask_user 问方向（2–4 选项＋自由写）
  → 用户在 doc/47 问卡作答（答「先不处理」＝本轮不接手，Flow 保持 waiting_user，通知不销）
  → 主 Agent 按回答走既有分支：
      (a) TaskCreate 带 source_flow_id → 同事务旧 Flow handed_off＋销通知（已落地）
      (b) start_flow(recoveryOf=旧FlowId) → 同事务旧 Flow handed_off＋handoff_flow_id＋销通知（已落地）
      (c) 暂不接手 → 本轮结束，什么都不动
  → 或用户不说话，直接在 FlowView 点「放弃」→ abandon（受理事务销通知，supervisor 写 stopped，已落地）
```

上游触发者：用户点击。下游消费者：主 Agent 恢复轮（普通 run）→ 既有接手事务。没有新演员、没有新状态。

## 3. 范围与非目标

**范围**：
1. `profile.go` 恢复指引串替换（唯一后端改动）；
2. `App.vue`：删 `takeoverFlow`，新增统一入口 `gotoFlowRecovery`（跳＋种＋幂等）；
3. `FlowView.vue`：删「接手处理」按钮与 `takeover` 事件，两处「去会话处理」走统一入口，recovery 页签文案改写；
4. `FlowNotifications.vue`：「去来源会话」走统一入口，`fn-note` 文案改写；
5. 新活体脚本 `scripts/acceptance/flow_takeover_recovery_live.sh` ＋ fake model 场景；
6. 浏览器终审场景（沿用 `flow_notification_ui_live.sh` 基建）。

**非目标**（动了就是越界）：
- 后端接手／销账事务、`recoveryOf` 链上限、`run_tasks.source_flow_id` 唯一索引（已落地，不动）；
- 通知行加「放弃」按钮（放弃只在 FlowView 面板，唯一危险入口）；
- 脚本中途 ask_user（doc/95 §7 非目标不变；恢复轮的 ask_user 是**主 Agent**在会话里的既有工具，doc/47）；
- doc/92 正文（§6.2/§6.3 已是本链路真源，不改）；doc/93 销账语义；
- Linux 交叉编译遗留项；
- `doc/` 状态翻转（收尾由主 Agent 同批做，开发模型不改 doc/）。

## 4. 已拍定的设计选择

| 项 | 选择 | 没它会怎样 |
|---|---|---|
| 问卡产出者 | 主 Agent 恢复轮里调既有 `ask_user`（doc/47）；程序不拼卡 | 模型转述漂移，且问卡与 run 脱钩、答后无人裁决 |
| 种子消息 | 指针＋流程提醒（先 read_flow→解释→ask_user），**不含方向指令**；普通 POST /api/runs 消息 | 新端点＝第二份创建路径；方向词会让模型跳过问人重蹈病灶 |
| 触发入口 | FlowView 两处「去会话处理」＋通知中心「去来源会话」＝同一个 `gotoFlowRecovery` | 三处行为漂移，用户按入口不同得到不同结果 |
| 幂等 | 会话 busy／有 live 气泡／有 pending 问卡 → 只聚焦不重发 | 恢复轮中 Flow 仍 waiting_user，重复点击会起第二轮重复解释，烧 token |
| 放弃位置 | 仅 FlowView 面板（带 confirm）；通知行只保留「关闭通知」（dismiss 元操作，不触碰 Flow） | 通知行紧凑列表里放破坏性按钮，误触面大；doc/93 dismiss 语义本来就在 |
| 快闸 | 契约字节零变化，expected.json／contract_test.go 不动 | 没改契约却改机器真源，会让快闸和实现各说一套 |
| viewer | 无写权限：只跳转不发种子 | viewer 发消息必 403，种子发了也白烧一轮 |

## 5. 现有代码接缝与施工面

**要改的**：
- `web/src/App.vue:427-433`：`takeoverFlow(flowId, sourceSessionId?)` 整个删除（含 `:427` 注释）。新增 `gotoFlowRecovery(flowId: string, sourceSessionId?: string)`：
  1. `sourceSessionId` 有 → `openSessionFromProjects(sourceSessionId, flowId)`；无 → `openFlowDetail(flowId)` 并 return（面板内看完再点，面板已带 detail.sourceSessionId）；
  2. 幂等检查：目标会话 `busy`（`App.vue:94` computed）或 `hasLiveBubble`（`:106`）或该会话气泡里有 pending 未答问卡（chat.ts 的 questions state，`status==='pending'`）→ 只聚焦，不发；
  3. 否则 `draft.value = 种子文本` → `onSend()`（`:1376`，机制同被删的 takeoverFlow）。
- `web/src/FlowView.vue`：`:288`（header）与 `:420`（recovery 页签）的「接手处理」按钮删；`takeover` 函数（`emit('takeover', …)`，`:179`）与 App 对应 handler 删；两处「去会话处理」（`openSourceSession`，`:169-173`，现 emit `'open-session'`）改为 emit 统一事件（带 `flowId`＋`sourceSessionId`）→ App `gotoFlowRecovery`；`:417` 文案改写为：「去会话处理」回到来源会话并触发一轮主 Agent：它先读现场、向你解释问题，再用问卡问方向；你答完它才决定开新 Flow 还是转 Task，也可以直接点「放弃」。
- `web/src/FlowNotifications.vue`：`:259`「去来源会话」→ 走统一入口（组件已会解析 sourceSessionId，`:159-166`；按现有 emit 风格接 App）；`:272` `fn-note` 改为：「去会话处理」跳来源会话并触发主 Agent 恢复轮（先解释再问方向）；销账仍只在真正接手或放弃时。
- `internal/runengine/profile.go:180`：`recoveryInstruction` 串替换（见 §6）。注入条件 `:163-182` 不动。

**只引用不动的**（已落地机器，验收时它们是断言对象）：
- `internal/runengine/flow_v2_handoff.go`：Task 接手同事务（`:58-60` source_flow_id 列＋部分唯一索引、`:113-139` handed_off＋事件＋销账）、`CreateRecoveryFlow`（`:180-322`，recoveryOf 校验＋handoff_flow_id＋销账＋`recoveryFlowMatches` 幂等）；
- `internal/runengine/flow_tools.go`：`start_flow`／`read_flow`；
- `internal/runengine/tasktools.go`：TaskCreate 关联；
- doc/47 问卡（`run_questions` CAS、`question` 帧）、doc/93 销账、`abandonFlow`。

## 6. 契约

**无新端点、无新帧 kind、无新业务码、无存储形态变化。** 两个钉死的文本是本施工包的核心契约：

**种子文本**（前端模板，`${flowId}` 调用处传入）：

```
接手处理 Flow ${flowId}：它已停在 waiting_user。请先 read_flow 读现场，再向我解释问题，并用 ask_user 问下一步（给选项，我也可以自己写）。
```

禁止出现「修好」「重跑」「改脚本」「直接」等方向词——种子只带指针与流程提醒。

**profile 恢复指引串**（`profile.go:180` 原串整体替换）：

```go
recoveryInstruction = "\n\n当前会话有等待处理的 Flow。先用 read_flow 读取现场（失败调用、错误、已有产物），然后先向用户解释哪里出了问题，再用 ask_user 问下一步方向——给 2–4 个选项（例如：修好后用 start_flow(recoveryOf=旧FlowId) 重开新 Flow／转成会话 Task 在本会话做完／建议放弃），用户也可以自由写。用户回答前不要动手改任何东西。start_flow 的 recoveryOf 必填。"
```

这是行为约束（system prompt 的一部分），不是 API 字节——不进快闸。

**必须保持的既有行为**（回归断言对象）：
- `start_flow(recoveryOf)` 受理：旧 Flow 属主＋`waiting_user` 校验、链≤8、同事务 `handed_off`＋`handoff_flow_id`＋销 `flow_waiting`（`flow_v2_handoff.go:180-322`）；
- Task 接手：同事务 `handed_off`＋销账；一 Flow 一关联 Task（部分唯一索引）；
- abandon 只在 `waiting_user` 受理 → supervisor 写 `stopped`；
- 问卡 pending→answered 一答终答（CAS）；
- profile 注入条件：仅来源会话存在 `waiting_user` Flow 时注入 `read_flow`／`start_flow`（不改成无条件注入）；
- viewer 无写权限时 POST /api/runs 仍 403。

## 7. 权限、并发、恢复、安全、观测

- **权限**：种子发送是普通用户消息，走既有写权限（viewer 只跳不发）；`read_flow`／`start_flow` 的属主校验是既有工具内逻辑。
- **并发**：种子走既有租户并发闸与同 session 忙时拒绝（既有业务码）；前端幂等挡重复种子（§5），后端不为种子加特殊处理。
- **恢复**：恢复轮是普通 run——崩溃恢复走既有 journal replay＋doc/47 §3.3 ask_user 三分支（pending 重挂起／answered 注回）。无新恢复面。
- **安全**：种子只含 flowId，不夹带现场内容（现场经 read_flow 按属主权限读）。
- **观测**：恢复轮是普通 run，走既有 run 级 OTel；不加埋点。

## 8. 临时实现与转正

无临时实现。所有改动直接落在最终位置。

## 9. 测试、活体、机器验收与完成线

**快闸回归**（契约字节零变化）：

```bash
cd yk-tako-eino
PATH="$HOME/sdk/go1.27.0/bin:$PATH" go test ./internal/runengine
PATH="$HOME/sdk/go1.27.0/bin:$PATH" go vet ./internal/runengine
```

**新活体** `scripts/acceptance/flow_takeover_recovery_live.sh`（参数化 `TAKO_BASE`／`TAKO_ENV`／`TAKO_PG_DSN`，隔离库；fake model 场景加在 `flow_v2_fake_model.py`，复用现有骨架；waiting_user 的造法复用 doc/92 系列活体）：

| 场景 | 断言 |
|---|---|
| 1 recoveryOf 分支 | 发种子（POST /api/runs）→ 第一拍 `read_flow` tool_call → 第二拍 `question` 帧（ask_user，options 2–4）→ POST answer（选重开 Flow＋自由文本）→ 第三拍 `start_flow(recoveryOf=旧)` → 旧 Flow `handed_off`＋`handoffFlowId`、通知 resolved、新 Flow 跑到 `succeeded` |
| 2 Task 分支 | 另一 Flow → 种子 → answer（转 Task）→ `TaskCreate` 带 source_flow_id → `run_tasks.source_flow_id` 行存在、旧 Flow `handed_off`、通知 resolved、detail `linkedTaskIds` 可见 |
| 3 暂不接手 | answer「先不处理」→ 无新 Task／新 Flow，旧 Flow 仍 `waiting_user`，通知仍 pending |
| 4 放弃回归 | abandon → `stopped`（既有行为复跑） |

**浏览器终审**（沿用 `flow_notification_ui_live.sh` 基建，新增场景）：

- 「接手处理」按钮在 header 与 recovery 页签均查询不到；
- `waiting_user` 下点「去会话处理」→ 切回来源会话，恰出现一条种子用户气泡；
- 种子 run 挂起（问卡 pending）后立即再点 → 不出现第二条种子；
- 通知中心「去来源会话」同断言；
- `fn-note` 与 recovery 页签文案为新描述。

**前端构建**：`cd web && npm run typecheck && npm run build`。

**完成线**（全部满足才算完，缺一即返工）：

1. `profile.go` 指引串替换，`go test`＋`go vet` 全绿；
2. 前端三处改完；`grep -rn "接手处理\|takeoverFlow\|emit('takeover'" web/src` 无残留；typecheck＋build 绿；
3. 活体 4 场景全绿；
4. 浏览器终审断言全绿；
5. 交付证据齐（§11）。

## 10. 禁止事项

- 不新增端点／帧 kind／业务码／表列；不动 `flow_v2_handoff.go` 事务语义；
- 不改 doc/47 问卡机制、doc/93 销账语义、「放弃」直通路径；
- 种子与指引串之外，不得给模型加任何"直接执行修复"的指令；
- 不把幂等做成后端去重表（前端状态检查足够，别扩凭据面）；
- **不调 `/api/dev/reset`**（全库 TRUNCATE，清掉开发库会话历史与账号——2026-10-21 出过事）；
- 不 `git commit`／`push`；
- 不改 `doc/`（状态翻转由主 Agent 验收后同批做）。

## 11. 交付证据

1. `go test ./internal/runengine` 与 `go vet` 完整输出；
2. `flow_takeover_recovery_live.sh` 4 场景完整输出；
3. 浏览器终审断言输出；
4. `npm run typecheck`／`npm run build` 输出；
5. `grep -rn "接手处理\|takeoverFlow" web/src` 的空结果；
6. 变更文件清单（预期：`profile.go`、`App.vue`、`FlowView.vue`、`FlowNotifications.vue`、`flow_v2_fake_model.py`、`scripts/acceptance/flow_takeover_recovery_live.sh`、浏览器终审脚本）。

主 Agent 将审查 diff 并重跑场景 1／3 作为终审抽样。
