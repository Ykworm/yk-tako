# 95 · Flow 联网 HITL 与输出约束

> 性质：现行真源。状态：**已落地**（联网 HITL 各拍 2026-11-27 落地，活体 PASS=65；接手拍修订——§2 收尾拍、§3「接手」行、§8——2026-11-28 施工落地：恢复轮活体 PASS=47／FAIL=0、浏览器终审 20 断言 0 红、快闸/vet/构建全绿，主 Agent 终审通过；「一个提示一直等」修订——§9——2026-12-01 施工落地：审批等待删 120s 上限、run 终态收口器发 `resolved(flow_ended)`、前端 404/409 掉卡＋窗口聚焦刷新，活体 `flow_net_wait_live.sh` 三场景全绿、单测/快闸/vet/typecheck/build 全绿）。
> 承接 [doc/92](92-动态工作流Flow-项目进程与用户触发恢复.md) 的 Flow 执行面与 [doc/93](93-Flow通知中心-等待与终态的应用内通知.md) 的通知层。
> 业务码登记在 [doc/40](40-响应信封统一.md) 第 4.2／第 4.2f 节（`111006`、`120301`–`120303`）。
> 验收：快闸 `TestContractBusinessCodes`；活体 `scripts/acceptance/flow_net_hitl_live.sh`（PASS=65）；契约用例 99。

## 1. 背景与病灶

用户用 `/flow` 起一场并行调研时，三件事会同时坏：

1. Flow 子代理工具面没有 `web_search`／`web_fetch`，researcher 在沙箱里只能凭记忆写报告；
2. `outputSchema` 只写在提示词里，模型回 ```json … ``` 围栏时 schema 校验直接整场报废；
3. 通知「去会话处理」只跳转、不打开接手面板，用户点完不知道下一步。

## 2. 改后链路（端到端）

```
用户选联网策略 chip（联网前确认 / 自主模式 / 完全访问，默认自主）
  → POST /api/runs 带 networkMode
  → 规划 run 的 start_flow 把策略写入 flow_runs.net_policy
  → Driver 起 call；web_search／web_fetch 经 unix 出站代理
      full → 直接放行
      autonomous → 查 PG 24h 内已决定的 autonomous 行；无记录则挂起审批
      ask_each → 每个 call 首次出网单独审（不写 session 记忆）
  → 用户 POST /api/flows/net-approval；引擎旁路把 pending 推到 SSE
  → outputSchema 非空时模型请求带 response_format=json_object；上游拒绝则降档；
      校验前 stripJSONFence 兜底
  → waiting_user 时「去会话处理」（面板／通知）跳来源会话并代发**指针种子**，触发一轮主 Agent 恢复轮（doc/92 §6.2 本钉顺序）；主 Agent 先 read_flow 读现场、向用户解释，再用 ask_user 问方向；答后才走会话 Task／recoveryOf（既有同事务 handed_off＋销账），放弃走 abandon
```

## 3. 已拍定选择

| 项 | 选择 | 没它会怎样 |
|---|---|---|
| 策略入口 | composer 三档 chip，随 run 传 `networkMode` | 模型感知审批参数，或每次都弹满屏 |
| 记忆落点 | autonomous 的 session 记忆 = `flow_net_approvals` 已决定行（PG，24h） | Driver 是 PG-only，另开 Redis 会扩凭据面 |
| 审批粒度 | call 级（不是每个 HTTP 请求） | 12 个并行 researcher 会弹几十张卡 |
| 输出约束 | 只接 Flow call（有 schema 的地方）；普通 run 不动 | 无 schema 的文本围栏不致命，改普通 run 会波及面过大 |
| 接手 | 「去会话处理」＝跳会话＋代发**指针种子**起主 Agent 恢复轮；方向（Task／recoveryOf／放弃／暂不接手）由主 Agent ask_user 问用户，答后才动；复用既有同事务 handed_off＋销账，不新开端点 | 2026-11-27 修订：原「前端代发接手指令直接重跑」跳过问人，违反 doc/92 §6.2 的钉死顺序（见 §8） |

## 4. 契约要点

- `POST /api/runs`：可选 `networkMode` ∈ `full|autonomous|ask_each`，缺省 `autonomous`；非法 → 400 `111006`。
- `flow_runs.net_policy`：CHECK 三值；`start_flow` 从 run profile 带入。
- `flow_net_approvals`：pending 部分唯一索引 `(session_id, call_id)`；挂起审批**无等待上限**
  （2026-12-01 修订，见 §9）——run 收场／行缺失由引擎旁路收口器删行并补发
  `resolved(flow_ended)`；只有行不存在（含被收口删除）的迟到决定才回 404。
- `POST/GET /api/flows/net-approval`：信封；决定码 `120301`／`120302`／`120303`。
- SSE：`flow_net_approval_requested`／`flow_net_approval_resolved`（引擎旁路轮询 pending → Redis；
  resolved 的 `decision` 取值 `allow`｜`deny`｜`flow_ended`——`timeout` 随超时路径删除，不再产生）。
- `response_format`：OpenAI 协议 + 非空 schema 时注入；上游 400 提到 `response_format`/`json_object` 时降档（always → noTools → off）；校验前剥围栏。

## 5. 活体验收结论（2026-11-27）

隔离引擎 `8943` + fake model `8951`，库 `tako_acc_95`，命令见 `scripts/acceptance/flow_net_hitl_live.sh`。

| 场景 | 结果 |
|---|---|
| 1 自主允许 | 绿：pending → allow → call succeeded |
| 2 自主拒绝 + session 记忆 | 绿：同 session 第二次出网不再弹卡 |
| 3 联网前确认两 call | 绿：串行两张卡，一张 allow 一张 deny |
| 4 完全访问 | 绿：零审批行 |
| 5 pending 落 PG | 绿：GET 仍可见；硬重启助手可选 |
| 6 围栏剥离 | 绿：假模型回带围栏 JSON，call succeeded |
| 7 response_format + tools | 真接口对本机密钥回 HTTP 404 → **登记回退路径生效**（降档注入 + 围栏剥离已在代码） |
| 8 接手／放弃 API | 绿：abandon → stopped；`recoveryOf` 新 Flow succeeded |

证据目录：`doc/log/2026-11-27-95-flow-net-hitl/evidence/`（原 `tmp/95-flow-net-hitl/evidence/`，2026-11-29 按施工包留档规矩搬入）。

## 6. 代码落点

- 后端：`flow_net_gate.go`／`flow_net_api.go`／`flow_net_outbound.go`／`flow_v2_proxy.go`／`flow_v2_agent.go`／`flow_tools.go`／`server.go`／`flow_v2_schema.go`
- 前端：`web/src/{chat,api,mutation,flowApi}.ts`、`App.vue`、`FlowView.vue`、`FlowNotifications.vue`
- 验收：`scripts/acceptance/flow_net_hitl_live.sh`、`flow_v2_fake_model.py`（netsearch／netsearch2／fence）

## 7. 非目标（不变）

脚本中途 `ask_user`、按域名审批、跨 session 记忆、普通 run 的网络策略、Flow v1 兼容。

## 8. 2026-11-27 修订：接手拍改「恢复轮」（已落地，2026-11-28）

**病灶**：施工时把接手做成面板按钮「接手处理」——前端塞死一句接手指令（`App.vue takeoverFlow`）并立刻发送，模型朝预设方向（修好重跑）开跑，人被跳过。这违反 doc/92 §6.2 已钉死的顺序（「用户打开父会话并发送消息（或等价地触发一轮主 Agent）→ 主 Agent 本轮才运行…主 Agent 决定分支」），也交不出「先解释错误、给选择、可自由写」的问卡。

**改后链路**（doc/92 §6.2 的逐字落地；无新端点、帧 kind、业务码、存储形态）：

```
Flow → waiting_user（现场收齐、通知已落）
  → 「去会话处理」（FlowView 两处）与「去来源会话」（通知中心）＝同一动作：
      跳来源会话 → 会话空闲则代发一条指针种子（普通 POST /api/runs 消息，不含方向指令）；
      会话已在跑或已有 pending 问卡 → 只聚焦、不重发（幂等）
  → 主 Agent 恢复轮：profile 已按「会话有 waiting Flow」注入 read_flow／start_flow 与恢复指引
      （指引串改写：先读现场 → 向用户解释 → ask_user 问方向（2–4 选项＋自由写）→ 未答不动手）
  → 用户在 doc/47 问卡里答方向；答「先不处理」＝本轮不接手，Flow 保持 waiting_user
  → 主 Agent 按回答走既有分支：TaskCreate(source_flow_id) 或 start_flow(recoveryOf)
      ——两者同事务 handed_off＋销 flow_waiting 已落地，不动；放弃仍是面板直通 abandon
```

**拍面**：后端唯一方案内改动是 `profile.go` 恢复指引串（行为约束，非 API 字节）；另有 `flow_v2_proxy.go` 两处**既有红修复**（超轮上限先于配额校验短路——`TestFlowHTTPProxyRoundLimitAndPeerBinding` 钉的行为；vet lostcancel 收进 `flowUpstreamCtx`，成功路径不 cancel 的既定取舍不变），属联网 HITL 批次收尾，不属恢复轮拍面；前端三处——`App.vue`（takeoverFlow → gotoFlowRecovery：跳＋种＋幂等）、`FlowView.vue`（删「接手处理」，两处「去会话处理」走 gotoFlowRecovery，文案改）、`FlowNotifications.vue`（「去来源会话」走 gotoFlowRecovery，fn-note 改）。放弃不进通知行（FlowView 面板是唯一危险入口）；通知行保留「关闭通知」（dismiss 通知元操作，不触碰 Flow）。恢复轮的 ask_user 是主 Agent 既有工具（doc/47），不改 §7「脚本中途 ask_user」的非目标。

**验收（2026-11-28）**：`flow_takeover_recovery_live.sh` PASS=47／FAIL=0（fake model 四场景：种子 → read_flow → ask_user → 分 recoveryOf／Task／暂不接手，另放弃回归；主 Agent 终审独立重跑同数）；浏览器终审 `flow_takeover_ui_live.sh` 20 断言 0 红（「接手处理」按钮消失、种子恰一条、问卡 pending 时重发被幂等挡、通知入口同、新文案）；快闸／vet／`npm run typecheck`／`build` 全绿；`profile.go` 指引串与种子文本逐字符合施工包。施工期证据 `doc/log/2026-11-28-95-flow-takeover-recovery/evidence/`（原 `tmp/95-flow-takeover-recovery/evidence/`，2026-11-29 搬入；终审抽样在 `evidence/final-review-live/`）。

## 9. 2026-12-01 修订：审批等待改「一直等」＋ run 终态收口（已落地）

**病灶**（2026-11-30 用户原话推翻「审批是即时交互」的旧拍面：「不应该这样的；应该一个提示一直等」）：门控轮询钉了 120s 上限（`flowNetApprovalWait`），超时删 pending 行、不写 session 记忆、不发事件，代理回 504 `net_timeout`。事故链：用户走开几分钟，researcher 六次 web_search 全因审批超时失败，报告是模型内在知识拼的（自己都标注「未经在线核实」）——审批形同虚设；pipeline 下一个 researcher 再出网会弹第二张同样的卡；用户回来点旧卡回 404 `120301` 红字；Flow 成功结束后没有任何代码清理未决审批，失效的卡永远钉在输入框，与「已成功结束」同屏矛盾。

**改后链路**：researcher 调 web_search → gate 查 session 记忆（24h 已决定行，命中即放行／拒绝）→ 无记录建/并 session 级 pending → 弹**一张**卡 → 轮询 PG 行状态（500ms，**无上限**）：

- 人点 allow／deny → 行 decided → 放行／拒绝原句（决定同时成为 24h session 记忆，不变）；
- call 的 ctx 被取消（工具被杀／进程退出）→ 代理回 503，行留给收口器；重试 call 经 createOrAdopt 复用同一条 pending，仍是同一张卡。

flow run 收场（`succeeded`／`stopped`／`handed_off`；`waiting_user` 不算——恢复轮会复用同一条 pending，提前清行会让人再点一张新卡）或 run 行消失 → 引擎旁路收口器 `RunFlowNetApprovalFinalizer`（与 relay 同形态的 ticker；多副本安全：真源是 PG 表行，条件删 `WHERE status='pending'` 与 Decide 的 CAS 互斥成功，两边幂等）删行 + `XADD flow_net_approval_resolved {decision:"flow_ended"}` → 前端掉卡。

**拍面**：删 `flowNetApprovalWait`／`timeOut()`／`flowNetTimeoutText`／`errFlowNetGateTimeout` 与 `flow_v2_proxy.go` 的 504 `net_timeout` 分支（再无超时可发生，留死代码会误导）；autonomous 与 ask_each 两档同改（同一代码路径，「联网前确认」卡同样该等人）。前端 `App.vue`：`decideNetApproval` 对 404 `120301`／409 `120303` 掉卡（行没了卡就没理由在；错误文案保留给网络类失败）；`onWindowFocus` 追加 GET 刷新（与 SSE 重连同一条恢复路径）。REST 契约字节零变化：`POST/GET /api/flows/net-approval` 的路由/请求/响应/业务码（`120301`–`120303`）全部不变，`expected.json` 既有用例不动；唯一帧字节变更是 `flow_net_approval_resolved` 的 `decision` 新取值 `flow_ended`（登记 doc/46 §7.8 与 doc/40 §4.2f）。

**验收（2026-12-01）**：单测 `flow_net_gate_test.go`（三档判定与 session 记忆、并发 call 合流同一条 pending、无上限等待多轮轮询不删行且 ctx 取消是唯一退出路径、收口器五态、代理面 deny 403 原句逐字＋放行进 serveNetSearch）；活体 `flow_net_wait_live.sh` 三场景（长挂 >190s 挂起不被沙箱／出站客户端／代理 http.Server／门控任何一层掐断，allow 后放行；SQL 置 run succeeded → 收口器删行 + SSE `resolved(flow_ended)` 帧原文；迟到点击 404 `120301`）；快闸／`go vet`／`npm run typecheck`／`build`／`assert_contract.py` 全绿。
