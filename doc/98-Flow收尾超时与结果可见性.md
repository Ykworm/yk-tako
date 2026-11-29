# 98 · Flow 收尾超时与结果可见性

> 状态：已落地（2026-11-28）
> 日期：2026-11-28
> 触发：活体 `fl_01M8GKSJECGEGK7RBVBQPNF2Y3` / `fex_d0559468ad7304f2c0b4819076be7ec8`
> 前置：doc/92（执行与收尾）、doc/76（content / runtime 布局）、doc/32（media 出口）
> 验收：`go test ./internal/flowhost ./internal/runengine` + `go vet` + `go build ./cmd/yktako` 全绿；单测覆盖 Wait 后 cleanup、getMedia `runtime/`、按 call Replay、非法 JSON + `final.raw.txt`、CallSpillRoot spill。契约用例 62 的媒体 runtime 步于 2026-11-28 按 §1 新行为更新（旧期望 404 114101 已过期；`expected.json` 与 19v6-04 同批改为 200 原字节，隔离引擎实打核对）。

讨论稿落地后的真源。默认 `cleanupCtx` 已改成「`Wait()` 返回后再起超时」；下面各节与代码同批生效。

---

## 0. cleanupCtx

- `Wait()` 不吃收尾预算。
- 进程退出后再 `context.WithoutCancel(s.ctx)` + `WithTimeout(30s)`，罩住 Clear / Replay / GetCall / Reject / Attest / CleanupRole。
- 不做 watchdog 续期。收尾就该短；真要拆就「Replay 单独限时、Attest 单独限时」，不是续同一根时钟。
- 每步包一层错误：`cleanup replay` / `cleanup get_call` / `cleanup reject` / `cleanup attest`，超时能看出卡在哪步。

落点：`flow_v2_driver.go` `waitCall`。

---

## 1. 点开 `runtime/flows/…` 报「找不到这个文件」

现状（已修）：Flow 面板把 `call.resultPath` 交给 `workspaceFileUrl` → `/api/media?path=workspaces/<wid>/runtime/flows/…`。`getMedia` 在 `inside` 以 `runtime/` 开头时，根目录用 `runtimeDir`，相对路径剥掉 `runtime/` 前缀。仍做 VisibleWorkspace + `resolveInWorkspace`，不放开任意路径。`resolveReadMediaPath` 同口径。

完成线：点调用结果路径能读到 `result.json` 字节；越权路径仍 404。

非目标：不把整棵 `runtime/` 挂进项目树浏览。

落点：`server.go` `getMedia`；`filetools.go` `resolveReadMediaPath`。

---

## 2. 收尾 Replay 与 `driver_down` 盖住业务失败

方向（已落地）：

1. **重放范围**：`waitCall` 用 `ReplayFlowReceiptSpoolForCall` 只重放该 call 的 spool 文件（文件名已是 `fc_…-NN-mr_….json`）；整场扫留给启动对账。
2. **并发**：同 execution 一把 `receiptReplayMu`，同时只有一路 Replay。
3. **失败语义**：Replay / Attest 失败记 `cleanup_warning` 事件并挂在 `rt.err`，**不要**用它覆盖已落定的 `agent_failed` / `result_missing`。整场 `driver_down` 只留给「Driver 自己活不下去」类（lease 丢、无法写终态等）。子代理已自写 failed/succeeded 时，不用「进程非 0 退出」覆盖业务终态。

完成线：人为造一个 Replay 失败且 call 已是 `agent_failed` 的路径，settle / 面板主错仍是业务码。

落点：`flow_v2_receipt.go`；`flow_v2_driver.go` `waitCall` / `completeCall`。

---

## 3. `#3`「final result is not bounded JSON」

- 非法 JSON（含剥围栏仍失败）单独文案／码 `result_not_json`，不再假装成 bounded。
- 失败时把终稿原文（可截断到 64 KiB）写到 call 目录 `final.raw.txt`，不进成功 `result.json`。
- 不改 outputSchema 策略，不强制模型重试，不改 256 KiB 上限。

完成线：再撞非法 JSON 时，错误能一眼看出「不是 JSON」，磁盘上留得下原文片段。

落点：`flow_v2_agent.go`。

---

## 4. 工具侧「未能写入文件」/ workspace「operation not permitted」

### 核对结论（2026-11-28，对着本场 call 与代码）

**「未能写入文件」是装配漏接，不是策略故意。**

- Flow agent 有 `noteBox`，`web_search` / `web_fetch` 会走 `spillNote`。
- 但原先 `WorkspaceRef` **没设 `RuntimeRoot` / `CallSpillRoot`**，`runtimeOutputDir` 退回写 `<WorkspaceRoot>/.tako/search|fetch/…`（项目根下的旧布局）。
- macOS seatbelt 对 call 只允许写：`ContentRoot`、`CallRoot`、call 的 `home`/`tmp`。项目根 `.tako/…` 不在写名单里 → 落盘被拒 → 「未能写入文件」。
- 即便补上 `RuntimeRoot=…/runtime`，默认落点仍是 `runtime/tmp/search`，而 seatbelt 对整棵 `runtime/` 是**只读**（可写的是其下的 **CallRoot**）。所以正确落点在 **本 call 目录内**（`CallRoot/.tako/search`），与 bash 已写入 `CallRoot/.tako/bash` 对齐。

**「operation not permitted」来自同一套沙箱，多半是路径根用错。**

- 文件工具原先 `activeRoot` = 项目根。seatbelt 读权限给的是 `content/` 与 `runtime/` 子树，**不包含项目根目录本身**。
- 模型对 `list_directory(".")` 一类操作会直接吃到 macOS `EPERM`。

### 已落地方向

1. Flow agent 装配：`WorkspaceRef` 带 `RuntimeRoot` + `CallSpillRoot=CallRoot`；spill 写到 CallRoot 下 `.tako/<kind>`。
2. 文件工具根：Flow 下 `Root` / 工具构造根改为 `content/`（读仍可通过 `runtime/…` 映射）。
3. `spillNote` 写失败时打一条日志（仍不向模型谎称已落盘）。
4. **失败回执诚实（2026-11-28 修订）**：回执不内联正文，落盘失败时旧文案写「仅本次可见（未能写入文件）」——回执里本来就没有标题／链接／正文，这句话是谎，模型与人都会误判成「搜到了但暂时看不见」或外网坏了。`describeSearchResult`／`describeFetchResult` 在 `rel==""` 改口：搜索回「落盘失败，本次回执不含标题／链接／摘要；请照实写未能查证。」、抓取回「落盘失败，本次回执不含正文；请照实写未能查证。」；成功路径回执形状不变。落点 `websearch.go`／`webfetch.go`，金样在同名单测。

完成线：Flow call 内 `web_search` 后，call 目录下能看到落盘文件；`list_directory` 以 content 为 `.` 可列目录；失败回执无「仅本次可见」（单测钉字节）。

非目标：不放宽 seatbelt「runtime 根只读、仅 call 目录可写」；不把 spill 改回写进共享 `runtime/tmp`。

落点：`flow_v2_agent.go` `flowAgentBaseTools`；`scope.go` `CallSpillRoot`；`project_layout.go` `runtimeOutputDir`；`search.go` `spillNote`。

---

## 非目标（整篇）

- 不改 map_agent 失败即停语义
- 不引入 cleanup watchdog 续期
- 不把 Flow runtime 产物自动发布进 content（仍走 doc/89）
- 不在本篇处理规划模型 `label=` 泛化（另案）
