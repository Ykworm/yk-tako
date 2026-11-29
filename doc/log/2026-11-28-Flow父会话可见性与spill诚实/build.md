> 性质：**施工记录**（施工包原样归档，冻结；只回答「当时怎么施工的」，与 `doc/NN` 冲突以 `doc/NN` 为准）。
> 状态：以同目录 `README.md` 与代码为准；结论提炼见 [README.md](README.md)。
> 结果：✅ 已落地（2026-11-28）：`flow_parent_visibility_live.sh` 34 断言绿（含真父会话 run 实调 read_flow）、浏览器 succeeded 终审绿、单测／vet／build／typecheck 全绿。
> 未做项：无（可选 spill 活体未做项已在施工包 §11 声明）。
> 归档：2026-11-29 自 `tmp/Flow父会话可见性与spill诚实` 搬入；相对链接已按新位置校正。

---

# 施工包：Flow 父会话可见性与 spill 诚实回执

> 性质：施工包（用户点头后开工）。不入库；验收后按 AGENTS「施工包与留档」搬进 `doc/log/`。
> 日期：2026-11-28。施工面：`yk-tako-eino/`。交付单位：本文完成线全部满足。
> 触发现场：`fl_01M8GZD56M8ZAEX28FQ1EW7EZ3`（succeeded + content 已发布；父会话追问时模型误判未完成；通知／focus 打开详情后返回列表空；Flow call 内 search/fetch 回执「仅本次可见」实为 spill 失败且正文未内联）。
> 前置真源：doc/92（父会话恢复与 `read_flow`）、doc/89（成功发布与 `file_ref`）、doc/93（通知入口）、doc/98 第 4 节（CallSpillRoot 已修装配；本文不重做落盘路径）、doc/22／doc/57（search／fetch 回执形状）。

---

## 1. 背景与病灶

用户跑完一场调研 Flow 后，在父会话问「什么情况？」。模型依据 `content/` 里 19:44 的中间笔记判断「没正常完成」；用户指出面板第 5 步已成功，模型才道歉，并声称结果只在 `runtime/…/result.json`、本会话查不了 Flow。现场核对：

1. Flow 已 `succeeded`，doc/89 已把终稿发到 `content/2026-11-28-….md`（19:49）——父会话 Agent **够得着**，却没用。
2. `read_flow` 只在「本会话有 `waiting_user`」时挂进主 Agent 工具池（`profile.go`）。成功态追问时工具不在，模型只能猜文件。
3. 通知中心「查看 Flow」只 `openFlowDetail(flowId)`，**不切来源会话**；列表却按当前 `sessionId` 过滤 → 详情看得到，点「← 返回」变成「这个会话还没有 Flow」。
4. Flow call 内 `web_search`／`web_fetch` 上游已回数据，spill 失败时回执写「结果／内容仅本次可见（未能写入文件）」——实际回执**并不内联**标题／链接／正文（doc/22／doc/57：工具只回描述段）。文案说谎，模型与人都会误判成「搜到了但暂时看不见」或「外网坏了」。

不做的后果：每场成功 Flow 的事后问答都可能再演一遍「没完成／外网故障」；用户从通知进详情再返回，列表空，以为 Flow 丢了。

---

## 2. 完整业务链路

```
用户 /flow → 规划 run start_flow → Flow 跑完
  → succeeded + doc/89 发布 content/*.md + 交付 run（file_ref + 路径文案）  【已有，不动】
  → 用户事后在父会话问「什么情况／结果怎样」
      → 主 Agent 装配：本会话有任意未删 Flow → 挂 read_flow + 短目录（flowId／status／goal／resultPath）
      → 有 waiting_user 时另挂 start_flow + 恢复指引（现状保留）
      → 模型 read_flow → 看 status／resultPath／调用结局 → 需要正文则 read_file(发布路径)
  → 用户从通知点「查看 Flow」（任意 kind）
      → 先解析 sourceSessionId → 切到来源会话再钉详情（与「去来源会话」同切会话，但不代发恢复种子）
      → 返回列表：当前会话列表含该 Flow（不再空）
  → 若仍出现 focus 打开的 Flow 不在当前列表（极端）：返回时至少保留一张该 flowId 的卡片，不甩空态
  → Flow／普通 run 调 web_search／web_fetch：spill 失败 → 回执明确「落盘失败，本次回执无正文」；成功仍回路径
```

上游：用户说话或点通知。下游：主 Agent 读现场；列表与详情同一会话对齐。不新增 Flow 状态、不改 Claim／Driver。

---

## 3. 范围与非目标

**范围**：

1. **父会话工具与指引**：本会话存在任意未删 Flow 时挂 `read_flow`，并注入短目录；`waiting_user` 时仍挂 `start_flow` + 恢复指引（可与短目录并存）。
2. **通知「查看 Flow」切来源会话**：`FlowNotifications` 标题／「查看 Flow」与「去来源会话」一样先拿 `sourceSessionId` 再打开；成功通知不代发恢复种子。
3. **FlowDock 返回空列表**：切会话后列表应非空；兜底——`flowFocus` 对应 Flow 不在 `flows[]` 时，返回列表至少展示该条（`getFlow` 补一张卡或保留 focus 卡）。
4. **spill 回执诚实**：`describeSearchResult`／`describeFetchResult` 在 `rel==""` 时改文案；单测金样同步；**不**改成功路径形状。
5. **文档**：收尾同批改 doc/92（`read_flow` 挂载条件）、doc/98 或短补记（回执诚实）、`doc/README.md` + `doc/16`（若能力表述变了）；跑 `scripts/check-master-plan.sh`。

**非目标**（动了即越界）：

- 重做 CallSpillRoot／seatbelt 落盘路径（doc/98 第 4 节已落地）。
- 新增 `list_flows` 工具、新业务码、改 `GET /api/flows` 契约字节。
- 把 Flow 子代理工具卡画进父会话；为 spill 新建 PG 列或调用行字段。
- 改 doc/89 发布链、交付 `file_ref`、通知销账语义。
- 改 `waiting_user` 恢复轮种子文案与 `ask_user` 流程（doc/95 接手拍已收口）。
- 自动 commit／push。

**临时实现**：无。不许用「先只改前端文案、工具以后再挂」冒充交付。

---

## 4. 已拍定的设计选择

| 项 | 选择 | 没它会怎样 |
|---|---|---|
| `read_flow` 挂载 | 本会话 `source_session_id` 匹配且 `deleted_at IS NULL` 的 Flow **计数 > 0** 即挂；不限 `waiting_user` | 成功态追问继续盲 |
| `start_flow` 挂载 | **仅** `waiting_user` 计数 > 0 时挂（与现状一致） | 成功态会话也能开 `recoveryOf`，语义乱 |
| 短目录 | 装配时查本会话最近若干条（建议上限 8）：`flowId`、`status`、`goal` 截断、`resultPath`；写进 Instruction，不新工具 | 用户只说「什么情况」时模型没有 flowId |
| 成功态指引 | 短句：问进度／结果先 `read_flow`；成功看 `resultPath`／已发布文件；勿只凭 content 中间笔记判未完成 | 模型继续用 `research_note.md` 下结论 |
| 通知「查看 Flow」 | 解析 `sourceSessionId` → `openSessionFromProjects(sessionId, flowId)`；**不**走 `gotoFlowRecovery` 的种子发送 | 列表仍空；或误触发恢复轮 |
| 返回空列表兜底 | focus 的 flowId 不在列表 → `getFlow` 补卡或列表区展示当前 focus 一条 | 切会话竞态仍可能闪空 |
| spill 失败文案 | 搜索：`落盘失败，本次回执不含标题／链接／摘要；请照实写未能查证。`；抓取：`落盘失败，本次回执不含正文；请照实写未能查证。`；**不**再写「仅本次可见」 | 继续撒谎 |
| spill 面板「露脸」 | 本期不做新 UI 字段；靠诚实回执进子代理笔记／终稿 + 引擎 `spillNote` 日志 + call 目录有无 `.tako/search\|fetch`。父会话靠 `read_flow` 读到的终态／发布路径与笔记内容间接看见 | 另立调用级工具账 = 超范围 |
| 契约 | HTTP／帧字节不改；`read_flow` 回执仍是现有 `GetFlowDetailV2` JSON | 无谓扩 expected.json |

承重前提（真源整句）：

- doc/92 第 2 节第 7 条：「人回父会话并触发一轮主 Agent 之后，由主 Agent 决定…」——主 Agent 必须能读现场；现场工具不应只服务失败态。
- doc/92 第 2 节第 2 条：「主 Agent 修之前先读面板／`result.md`，不靠猜。」——成功态追问同理：读详情与发布路径，不靠猜中间文件。
- doc/89 第 2.3 节：成功后发布进 content，交付带路径——父会话本应够得着终稿；缺的是工具与指引，不是再发明一条发布链。
- doc/98 第 4 节：「『未能写入文件』是装配漏接… `spillNote` 写失败时打一条日志（仍不向模型谎称已落盘）。」——回执诚实与此同向；装配漏接已修，本文修的是失败文案仍在说谎的半截。

---

## 5. 现有代码接缝与施工面

### 5.1 后端：`profile.go` 装配

文件：`yk-tako-eino/internal/runengine/profile.go`（约 159–182 行）。

现状：只 `Count(status=waiting_user)`；>0 则挂 `start_flow` + `read_flow` + 恢复指引。

改成：

1. 查本会话 Flow 总数（未删）；>0 → `newReadFlowTool` 加入 `filtered`，拼 **短目录 + 成功态／通用指引**（见第 6 节文案）。
2. 另查 `waiting_user` 计数；>0 → 再挂 `start_flow`，并追加 **恢复指引**（可沿用现文案，或微调「先 read_flow」不重复）。
3. 两段指引顺序：短目录／通用在前，恢复指引在后。
4. 查询失败 → 与现逻辑一样 `failAssemble(500, …)`，不静默少挂工具。

短目录查询：复用 `ListFlowsV2`（已有 `SessionID` 过滤）取第一页 `limit=8`，或等价轻量 SQL；不要在 Instruction 里塞 `final_result` 全文。

单测：在现有 profile／assemble 相关测试旁加——「仅 succeeded → 有 read_flow 无 start_flow」；「有 waiting_user → 两者都有」；「无 Flow → 两者都无」。

### 5.2 前端：通知打开详情

文件：

- `web/src/FlowNotifications.vue`：标题与「查看 Flow」不要再裸 `emit('open-flow', flowId)`。改为解析 `sourceSessionId`（已有 `sources`／`getFlow` 路径，对齐 `openSourceSession`），再 `emit` 新事件或复用带 session 的入口，例如 `emit('open-flow-session', flowId, sessionId)`。
- `web/src/App.vue`：新增 handler（建议名 `openFlowInSourceSession(flowId, sourceSessionId?)`）：
  - 有 `sourceSessionId` → `openSessionFromProjects(sourceSessionId, flowId)`（已会钉 `flowFocus`）；
  - 无 → 退回 `openFlowDetail(flowId)`；
  - **禁止**调用 `gotoFlowRecovery`（避免成功态代发恢复种子）。
- 「去来源会话」仍只对 `flow_waiting` + pending，继续走 `gotoFlowRecovery`。

### 5.3 前端：FlowDock 返回空列表

文件：`web/src/FlowDock.vue`。

1. 切会话后 `reload()` 应用来源会话的 `sessionId`——在 5.2 修好后，正常路径列表应含该 Flow。
2. 兜底：`openFlowId` 清空（返回／关闭）时，若 `props.flowFocus?.flowId` 非空且不在 `flows` 中，则 `getFlow(focusId)` 补一张 `FlowListItem` 形状的卡插到列表头（或单独「当前查看」块）；失败再显示空态文案。
3. 空态文案可改为：「当前会话列表没有 Flow。若你从通知打开了别的会话的详情，请确认已切到来源会话。」——仅当兜底也失败时。

### 5.4 spill 回执

文件：

- `internal/runengine/websearch.go`：`describeSearchResult` 在 `rel==""` 分支改文案（第 4 节表内句子）。
- `internal/runengine/webfetch.go`：`describeFetchResult` 同改；失败早退时仍不要拼「内容为外部文本」护栏在空内容上（保持现结构：失败直接 return）。
- `websearch_test.go`／`webfetch_test.go`：断言旧串「仅本次可见」的用例改断言新串。
- 注释：`websearch.go` 顶部与 `describeSearchResult` 注释里「降级为仅本次可见」改为「落盘失败则声明本次无正文」。

不改：`finalizeSearchResult` 落盘策略、CallSpillRoot、成功回执「完整结果已写入 …」。

### 5.5 文档（开发收尾、与代码同批）

- `doc/92`：写明 `read_flow` 在「本会话有 Flow」时挂载；`start_flow` 仍仅 `waiting_user`；短目录用途。
- `doc/98`：第 4 节补一句——失败回执不得再写「仅本次可见」；指向本次落地。
- `doc/README.md` + `doc/16`：若第 2／2c 节 Flow 行需要点明「父会话成功态可读」，同批改；跑 `scripts/check-master-plan.sh`。

---

## 6. 指引文案（须按此落地，开发勿自行改语义）

**A. 本会话有 Flow 时追加（无 waiting 也挂）：**

```
本会话有 Flow。目录（最多 8 条）：
- <flowId> <status> <goal 短截断> resultPath=<路径或空>
用户问进度、结果或「什么情况」时，先用 read_flow(flowId) 读现场；成功态以 status、resultPath 与已发布文件为准，不要只凭 content 里的中间笔记（如 research_note.md）判断未完成。需要正文时对 resultPath 或发布路径 read_file。
```

**B. 有 `waiting_user` 时追加（可接在 A 后，保留现语义）：**

沿用现 `recoveryInstruction` 核心：先 `read_flow` → 向用户解释 → `ask_user` 问方向 → 用户回答前不要动手；`start_flow` 的 `recoveryOf` 必填。若与 A 重复「先 read_flow」，允许略收，但不得删 `ask_user`／禁止抢跑。

---

## 7. 必须保持的既有行为

- doc/89 发布、交付 `file_ref`、2000 字节选 + 路径声明。
- doc/93 通知种类与销账；`flow_waiting`「去来源会话」仍走恢复轮种子。
- doc/95 联网 HITL、`networkMode`、输出围栏。
- doc/98 CallSpillRoot 落盘路径与 `getMedia` 读 `runtime/`。
- `read_flow` 回执形状 = 现 `GetFlowDetailV2`；权限与「当前用户可处理」不变。
- Flow 规划 run 工具面仍只有 `start_flow`（本包不改规划装配）。

---

## 8. 权限、并发、安全

- `read_flow`／列表短目录：沿用现 store 的属主／可见性；不得跨用户泄漏。
- 通知切会话：与现 `openSessionFromProjects` 相同权限；viewer 只跳转不发消息（本包「查看 Flow」本就不发种子）。
- 短目录不进 secrets、不进 final_result 全文。
- spill 文案不含绝对本机路径以外的新信息；失败时仍不谎称已落盘。

---

## 9. 测试与活体验收

### 9.1 单测／类型

```bash
cd yk-tako-eino
PATH="$HOME/sdk/go1.27.0/bin:$PATH" go test ./internal/runengine -count=1
PATH="$HOME/sdk/go1.27.0/bin:$PATH" go vet ./internal/runengine
PATH="$HOME/sdk/go1.27.0/bin:$PATH" go build ./cmd/yktako
cd web && npm run typecheck && npm run build
```

必覆盖：`describeSearchResult`／`describeFetchResult` 新文案；profile 挂载矩阵（无 Flow／仅成功／有 waiting）。

### 9.2 契约

HTTP／帧字节无 intentional 变更 → **不必**改 `expected.json`。若误改响应形状，红了先撤，不扩契约。

### 9.3 活体（新脚本入库）

新增 `scripts/acceptance/flow_parent_visibility_live.sh`（参数化 `TAKO_BASE`／`TAKO_ENV`），断言：

1. **装配**：同会话创建 Flow → `succeeded` 后，再投一条普通消息（非 flow 规划）；从 run／工具账或可观测装配结果确认本场带 `read_flow`、不带 `start_flow`（实现上可用 dev 探针或对 `read_flow` 实调：对已知 flowId 调用应返回详情 JSON；无工具则模型无法稳定调通——优先用可机器断言的装配探针，施工时与现有 fake／dev 口对齐，**禁止**只靠模型聊天判绿）。
2. **列表会话对齐**：模拟「通知查看」路径——用 API/`getFlow` 取 `sourceSessionId`，切到该会话后 `GET /api/workspaces/:id/flows?sessionId=` 含该 `flowId`。
3. **spill 文案**：单测已钉字节；活体若方便可在 Flow call 故意坏 `CallSpillRoot` 的隔离夹具上抓工具回执含「落盘失败」（可选；不做则在脚本头注释 `declared_not_asserted` 原因并登记）。

浏览器：扩或旁路 `flow_notification_ui_live.sh`／对应 mjs——

1. 在非来源会话（或先清 session）点成功通知「查看 Flow」→ 应切到来源会话且详情打开；
2. 点「← 返回」→ 列表含该 Flow，**不得**长期停在「这个会话还没有 Flow」。

### 9.4 完成线（缺一即返工）

1. 本会话仅有 succeeded Flow 时，主 Agent 工具池有 `read_flow`、无 `start_flow`；有 waiting 时两者都有。
2. Instruction 含短目录；成功态指引含「勿只凭中间笔记判未完成」。
3. 通知「查看 Flow」切来源会话；返回列表非空（含兜底）。
4. search／fetch spill 失败回执无「仅本次可见」；单测绿。
5. `go test ./internal/runengine` + vet + build + `npm run typecheck` + `npm run build` 绿。
6. 活体脚本入库且本机对隔离引擎跑通；文档与 `check-master-plan.sh` 同批。

---

## 10. 禁止事项

- 点头前写业务代码或「顺手改一点脚手架」。
- 成功态挂 `start_flow`「图个方便」。
- 通知「查看 Flow」误走 `gotoFlowRecovery` 代发种子。
- spill 失败时把全文内联进工具回执「先顶上」（改 doc/22／57 契约，另案）。
- 假装覆盖：无装配探针却宣称「模型会调 read_flow」即绿。
- 调用 `/api/dev/reset` 清开发库。

---

## 11. 开发完成后必须交付的证据

1. diff 摘要（按第 5 节文件列出）。
2. 上述测试命令输出摘要（通过／失败数）。
3. 活体脚本路径 + 最后一次退出码 0 的关键日志片段（装配断言、列表含 flowId、返回非空）。
4. 浏览器终审：返回列表截图或 Playwright 断言名。
5. 未做项清单（须空；若有可选 spill 活体未做，写在 `declared_not_asserted` 并说明）。

---

## 12. 所以这解决了什么

父会话在 Flow **成功之后**仍能用 `read_flow` 读现场，不再靠中间笔记误判；通知进详情与列表同一会话，返回不再空；spill 失败回执说实话，避免把落盘失败说成「本次还看得见」。发布链与恢复轮不动——补的是视力、入口对齐和一句诚实的失败文案。
