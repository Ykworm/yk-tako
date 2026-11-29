> 性质：**施工记录**（施工包原样归档，冻结；只回答「当时怎么施工的」，与 `doc/NN` 冲突以 `doc/NN` 为准）。
> 状态：以同目录 `README.md` 与代码为准；结论提炼见 [README.md](README.md)。
> 结果：✅ 已落地（2026-11-27）：活体 1–8 PASS=65／FAIL=0；契约用例 99 与 `expected.json`、`19v6-04` 散文同批落。
> 未做项：可选两项未做（handoff §3）：硬重启 live5、浏览器接手面板走查。
> 归档：2026-11-29 自 `tmp/95-flow-net-hitl` 搬入；相对链接已按新位置校正。

---

# 施工包：Flow 联网 HITL 与输出约束（95-flow-net-hitl）

性质：施工包（待用户点头）。点头后由开发模型一次完成施工包内全部代码、测试与文档，内部步骤不再逐拍交审。

## 1. 背景与病灶

### 1.1 业务场景

用户在会话输入 `/flow 先规划 12 个主题，对每个主题并行调用 researcher 调研，汇总为 {topics, summaries}`。引擎走规划 run（工具面只有 start_flow），模型提交 Starlark 脚本创建 Flow，Driver 在沙箱里执行脚本，每个 agent call 是一个独立沙箱进程， researcher 调 `web_search`（直打 DeepSeek 搜索 API `https://api.deepseek.com/v1/tools/search`）拿资料，最后把汇总写进 `result`。

### 1.2 病灶（三个，各自的真实失败故事）

**病灶 1：Flow 的 agent 工具面里根本没有 web_search / web_fetch，联网能力在 Flow 里是缺失的，且用户无感知无控制。**
2026-11-27 的真实失败（Flow `fl_01M8EG25G46HJ9WE4NNN8AWA9E`）：复核代码事实（2026-11-27 主 Agent 核）——`flowAgentBaseTools`（flow_v2_agent.go:529）的基座工具面只有 read_file/read_text_file/write_file/edit_file/list_directory/directory_tree/search_files/get_file_info/read_media_file/read_pdf_text/get_time/bash，**不含 web_search/web_fetch**；`flowAgentResolvePool` 又会把冻结规格里基座之外的未知工具判为错误。researcher 在 Flow 里拿不到搜索工具，只能凭记忆作答，输出带 ```json 围栏的文本 → 不合 schema → 整场 Flow 白跑（直接死因见病灶 2）。用户事前没被问过「要不要让它联网」，失败后只能看到笼统的 `agent_failed`。
（修正记录：初稿写成「researcher 调 web_search 被 seatbelt 拦掉」——复核后不成立：不是被拦，是工具面压根没有这两个工具。sandbox 的网络 deny-default 只放行 relay 与代理 socket 这一点仍成立，是「接入联网必须走代理」的依据，但不是本次失败的直接环节。）

**病灶 2：output_schema 只是提示词约束，模型输出带围栏就整场报废。**
flow_v2_agent.go:889 把 schema 拼进提示词；:933 校验直接 `json.Valid(final.Content)`——模型返回 ```` ```json\n{...}\n``` ```` 带围栏的文本时校验必死（本次失败的直接死因 invalid_json → script_thrown）。全仓没有任何 `response_format` 通路（OpenAI 兼容协议的 JSON 输出参数，DeepSeek 支持 `{"type":"json_object"}`）。

**病灶 3：通知「去会话处理」点了没有下文。**
FlowNotifications.vue 的 openSourceSession 只 emit 跳转事件（注释明言：只跳转、不销账、不发消息）——用户点完按钮落到会话页，没有任何引导动作，看起来像按钮坏了。

## 2. 改后的完整业务链路

```
用户（composer 权限模式 chip 三档：联网前确认 | 自主模式 | 完全访问，默认自主模式）
  → POST /api/runs（带 networkMode）
  → 规划 run：模型 start_flow，flow_runs 落 net_policy
  → Driver 执行脚本，researcher call 起（seatbelt：文件仍锁 workspace/call root，网络只通代理 socket）
  → web_search 出站 → call 出站代理：
      完全访问 → 直接放行
      自主模式 → 查 PG session 记忆（24h 内已决定的 autonomous 行）：已允许放行；已拒绝工具拿拒绝文本；
                 无记录 → 挂起（上限 120s）→ 落 flow_net_approvals(pending) + 引擎旁路 SSE
                          → 前端输入框区弹审批卡（允许联网 / 拒绝）
                          → 用户决定 → POST /api/flows/net-approval → PG 决定行即记忆 + 唤醒代理
      联网前确认 → 每个 call 首次出网都走 PG 审批，不写 session 记忆
  → 模型请求带 response_format={"type":"json_object"}（output_schema 非空时）
      （若与 tools 并传冲突的回退方案见 §4.6）
  → 校验前剥围栏兜底 → schema 校验过 → 脚本继续
  → waiting_user / succeeded → 通知
  → 点「去会话处理」→ 跳会话 + 自动打开右侧 Flow 详情 + 接手面板
      接手 → 跳会话 + 自动发送接手指令（模型 read_flow → start_flow(recoveryOf=…) 既有语义）
      放弃 → abandonFlow（既有 API）
```

## 3. 已拍定的设计选择（2026-11-27 用户定）

1. **联网控制入口是输入框下的权限模式 chip，三档对齐 ZCode 权限模式形态**（点击 chip 弹菜单：图标+标题+一行描述）：
   - `联网前确认`（ask_each，最严档）：**每个 agent call 首次出网时审一次**。粒度是 call 级不是 HTTP 请求级——12 个并发 researcher 若按请求粒度会弹几十张卡，call 是 Flow 的自然审批单元；与 ZCode 的每操作粒度差异在此标注理由；
   - `自主模式`（autonomous，默认，中间档）：session 内首次出网触发审批；允许后本 session 全放行，拒绝后本 session 全拒绝（不再重复弹）——「有风险时问，问完记住」；
   - `完全访问`（full，最松档）：网络出站经代理全放行。文件边界不动——已核实 darwinFlowProfile 文件段与网络段独立，完全访问只改网络段，目录仍锁 workspace/call root。
2. **审批是即时交互**，不进 `flow_notifications` 通知表；但 pending 审批必须落 PG（否则引擎重启/页面刷新就丢），前端重连后拉 pending 弹卡。
3. **response_format 只接在 Flow call**（有 output_schema 的地方）。普通 run 的 researcher 返回文本给父代理、无 schema 校验，围栏不致命，不动。
4. **剥围栏兜底独立实现**：即使 response_format 因与 tools 并传冲突而回退，Driver 校验前先把围栏剥掉再验 schema（双保险）。
5. **接手不复制 REST 双写路径**：`start_flow(recoveryOf=…)` 的创建语义（lease_epoch 校验、幂等键）只有模型工具一份；前端「接手」按钮的实现是跳转来源会话 + 自动发送一条接手指令消息，让模型走既有恢复流程。「放弃」走既有 `abandonFlow`。

## 4. 契约（先于实现确认，能被 curl 打到才算数）

### 4.1 POST /api/runs 请求体

新增可选字段 `networkMode: "full" | "autonomous" | "ask_each"`，缺省 `"autonomous"`。未知值回 400 信封（新业务码，登记进 doc/40 §4）。

### 4.2 start_flow 与 flow_runs

- start_flow 工具入参**不加**网络参数（模型不感知审批，策略是会话/run 级）；
- `flow_runs` 加列 `net_policy text NOT NULL DEFAULT 'autonomous' CHECK (net_policy IN ('full','autonomous','ask_each'))`；Driver 执行与 call 代理从 run 读策略；
- 离线迁移：新列用 `ALTER TABLE ... ADD COLUMN IF NOT EXISTS`，普通启动可执行（Flow v2 schema 已存在，本列追加不触发 v1 迁移路径）。

### 4.3 session / call 审批状态（闸放共享存储，不放进程）

- **autonomous 档 session 级记忆落 PG**（不写 Redis）：查该 session 最近一条已决定的 `policy=autonomous` 行（`decided_at` 在 24h 内）即记忆。理由：Driver 是 PG-only（`FlowDriverBirthEnvironment` 白名单不含 Redis），扩大 Driver 凭据面不如复用 `flow_net_approvals` 已决定行。
- ask_each 档不写 session 记忆——每个 call 独立审批，审批结果只对当前挂起请求生效；
- PG 新表 `flow_net_approvals`：
  ```
  id text PK; tenant_id text; session_id text; flow_id text; call_id text;
  policy text CHECK (policy IN ('autonomous','ask_each'));
  status text CHECK (status IN ('pending','approved','denied'));
  created_at timestamptz; decided_at timestamptz NULL;
  ```
  部分唯一索引：`CREATE UNIQUE INDEX ... ON flow_net_approvals(session_id, call_id) WHERE status='pending'`——同 session 同 call 同时最多一个 pending 审批；autonomous 档多个 call 并发出网合并到 session 级同一条（call_id 取首个发起者，插入冲突则复用）。
- SSE：引擎旁路 `RunFlowNetApprovalRelay` 轮询 pending 行 → Redis `tk:events:<tid>`（Driver 不发事件）；去重键 `tk:flow:net:sse:<approvalId>` TTL 10m。

### 4.4 审批 REST（新端点，走响应信封）

- `POST /api/flows/net-approval`，body `{"approvalId":"…","decision":"allow"|"deny"}` → `{"code":0,"message":"","data":{"status":"approved"}}`；tenant 归属校验，非本租户回 404；
- `GET /api/flows/net-approval?sessionId=…` → 当前 pending/最近决定（前端重连恢复用）。

### 4.5 SSE 事件

- `flow_net_approval_requested`：payload `{approvalId, sessionId, flowId, callId, agentName, policy}`；
- `flow_net_approval_resolved`：payload `{approvalId, decision}`。
挂起的代理如何被唤醒：代理侧轮询 PG 审批行状态（autonomous / ask_each 同一条路径，500ms 间隔、120s 上限），不依赖 SSE 回程——SSE 只管前端弹卡（由引擎旁路从 pending 行推出）。

### 4.6 模型请求 response_format

- call relay 请求体：output_schema 非空时注入 `response_format: {"type":"json_object"}`；
- **兼容性活体验证是本项验收的一部分**：DeepSeek 真接口、researcher 带 web_search 工具、response_format 同传——若厂商拒绝该组合，回退策略 = 最后一轮（无工具调用意图）才注入 + 围栏剥离兜底；回退事实写进验收台账；
- 剥围栏兜底（独立于上条）：flow_v2_agent.go 校验前，若 `final.Content` 非合法 JSON 但能剥出 ```` ```(json)?\n(.*?)\n``` ```` 内层合法 JSON，则以剥出物为准；剥不出才报 invalid_json。

### 4.7 web_search / web_fetch 出站走代理

- websearch.go、webfetch.go 的出站 HTTP 客户端改为走 call 代理（Driver env 注入代理地址；同一 socket 复用，代理侧按路径区分模型 relay 与通用出站）；
- 代理放行判定顺序：call 身份 ticket（已有）→ net_policy：
  - `full` → 放行；
  - `autonomous` → 查 PG session 记忆（24h 内已决定的 autonomous 行）：allow=放行 / deny=拒绝 / 无=挂起走 session 级审批；
  - `ask_each` → 查 PG：本 call 已有 approved 行=放行 / denied=拒绝 / 无=挂起走 call 级审批（不写 session 记忆）；
- 拒绝时的工具返回文本：`错误：用户拒绝了本次联网请求（审批：deny）。请不依赖外部资料完成报告，说明哪些结论未能查证。`

## 5. 前端

1. **权限模式 chip（三档，对齐 ZCode 权限模式菜单形态）**：composer 输入框下方 chip，点击弹菜单，三行各带图标+标题+一行描述：
   - 「联网前确认 / 每个 agent 联网前都问我」；
   - 「自主模式 / 首次联网时询问」（默认，勾选态可见）；
   - 「完全访问 / 联网不再询问」。
   状态与 chat.ts ExecMode 同区（networkMode），随 POST /api/runs 传 `networkMode`。
2. **审批卡**：SSE 收到 `flow_net_approval_requested` → composer 区上方/消息流内弹卡（Flow 名、agent 名、「允许联网 / 拒绝」两钮）+ 铃铛不变；决定后卡片消失；页面重连时 GET 审批状态恢复未决卡。
3. **「去会话处理」有下文**：跳转来源会话后自动打开右侧 Flow 详情标签（复用 openFlowDetail）并滚到该 Flow 卡；Flow 详情里的接手面板：`waiting_user` 时显示「接手处理 / 放弃」：
   - 接手：跳会话 + 自动以用户身份发送接手指令（模板：`接手处理 Flow <flowId>：先 read_flow 读现场，然后修好脚本用 start_flow(recoveryOf=<flowId>) 重跑；无法修就告诉我原因。`）——走模型恢复语义；
   - 放弃：现有 abandonFlow + confirm 弹窗（已有，不动）。
   预填草稿还是直接发送：**直接发送**（用户已选「跳转+接手面板」，按钮本身即明确意图）。

## 6. 现有代码接缝（施工面）

| 位置 | 动作 |
|---|---|
| `internal/runengine/flow_v2_sandbox.go` | 不动（文件段已锁；网络段放行代理 socket 已有） |
| `internal/runengine/flow_v2_proxy.go` | 代理扩展：模型 relay 之外加通用出站路径；放行判定接 net_policy + Redis 审批状态；挂起等待循环 |
| `internal/runengine/websearch.go` / `webfetch.go` | 出站客户端改走代理（读 Driver 注入的代理地址 env） |
| `internal/runengine/flow_v2_agent.go` | :933 校验前剥围栏；模型请求装配注入 response_format |
| `internal/runengine/flow_v2_driver.go` / relay | 请求体透传 response_format |
| `internal/runengine/server.go` / `flow_tools.go` | runs 请求体 networkMode → run profile → flow_runs.net_policy；新审批端点注册 |
| `internal/runengine/flow_v2_schema.sql` + 离线迁移 | flow_runs 加列；flow_net_approvals 建表（含部分唯一索引） |
| `web/src/chat.ts` / `App.vue` | networkMode 状态与 chip UI；runs 请求带字段 |
| `web/src/App.vue` / `FlowNotifications.vue` | 审批卡组件与 SSE 接线；openSourceSession → 跳转+自动开详情 |
| `web/src/FlowView.vue` | waiting_user 接手面板（接手=发指令；放弃=已有） |

## 7. 测试与活体验收

**快闸**（`go test ./internal/runengine`，不打模型）：信封字节、新业务码、`POST /api/runs` networkMode 校验、审批端点鉴权与租户隔离、flow_runs.net_policy 落值、剥围栏单元用例（带围栏/不带/剥不出三种）。

**活体**（起隔离引擎，fake 模型 + 真 DeepSeek 搜索 key）：
1. 自主模式、未批：researcher web_search → 审批卡出现 → 允许 → 搜索落盘成功 → call 完成；
2. 自主模式：拒绝 → 工具拿拒绝文本 → researcher 报「未能查证」→ 脚本按 schema 完成；同 session 第二次出网不再弹（Redis 记忆生效）；
3. 联网前确认档：每个 call 首次出网都弹卡（两个 call 弹两次）；拒绝其中之一 → 对应 call 拿拒绝文本，另一 call 正常放行；
4. 完全访问：无审批直接成功；
5. 引擎重启后 GET 审批端点仍返回 pending（PG 落表生效）；
6. mock 模型返回带围栏文本 → 剥离后 schema 过、call succeeded；
7. response_format 与 tools 并传真接口验证（结论写台账，冲突则记录回退生效）；
8. 「去会话处理」→ 跳转+自动开详情+接手面板；接手按钮发出指令且模型走 recoveryOf；放弃按钮 abandonFlow 生效。

curl 断言进 `scripts/acceptance/expected.json`（与 doc/19v6-04 同批）；新场景登记 `declared_not_asserted` 之外的真实断言。

**完成线**：活体 8 项全绿 + 快闸绿 + `go vet` + `npm run typecheck` + `npm run build` + 验收脚本入库。交付证据：各场景日志与 curl 输出，不接受自我总结。

## 8. 非目标

- 脚本执行中的 `ask_user` 原语（中途问人）——独立能力，另行立项；
- 按域名粒度审批、跨 session 记忆审批；
- 普通 run（非 Flow）的网络策略与输出约束变更；
- Flow v1 兼容（已迁移，不回头）。

## 9. 禁止事项

- 不动既有 runs/sessions/mcp/media/memory 旧体信封；
- 审批状态不得只存进程内存（多副本纪律）；
- 不为接手创建第二份 recoveryOf 写路径；
- `/api/dev/reset` 不得用于清测试数据（用表级 DELETE 或一次性实例）；
- 不自动 commit/push。

## 10. 交付证据清单

- 活体 8 场景的引擎日志与 curl 输出（tmp/<方案名>/ 留档）；
- 快闸与 vet/typecheck/build 输出；
- expected.json diff 与 check-expected.sh 通过输出；
- response_format 兼容性验证结论（含回退与否的事实）。
