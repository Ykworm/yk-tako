# Flow v2 / doc/92 评审交接

> 性质：执行期 handoff，不是方案真源，也不是验收通过报告。
> 日期：2026-11-27。
> 当前结论：**doc/92 已收口。** 本文第 1 节记录的是交接当时的失败现场；此后缺陷已修复，最终二进制 `flow92-debug-10` 的 macOS 全量契约与活体验收通过。Linux 仅完成引擎与测试二进制的交叉编译，专用单测未在 Linux 执行，真机 cgroup 活体也未跑（当前机器为 macOS）。最终证据见文末「后续处理与最终验收」。
> 没有 commit、push、deploy，没有代替另一 chat 宣布 doc/93 通知中心前端收口。

## 1. 先看这里：当前精确停点

最新后台任务 `b8yff99t9` 已结束，退出码 1。日志：

- `tmp/92-Flow项目进程与用户触发恢复/crash-final.log`
- 证据目录：`/var/folders/82/_5f1bvvx5s91thhtjc2dl26m0000gn/T/tako-flow-v2-live.RdzDlk`

实际输出：

```text
PASS HTTP/PG/fake-model preflight
PASS create workspace
PASS configure deterministic model
PASS registered isolated tenant ...
PASS start_flow created ... (abc)
PASS ... status=succeeded
FLOW_V2_ASSERTION_FAILED: crash probe did not finish arming launcher_before_release/launcher
FLOW_V2_EVIDENCE_DIR=/var/folders/.../tako-flow-v2-live.RdzDlk
```

这次失败**不是**此前已经修过的三个调度/探针问题，而是验收脚本自身新增的路径规范化错误：

1. `flow_crash_live.sh` 的 `FV_TMP` 使用 `/var/folders/...`，把它原样作为 `--output` 和 `arm-ready.json` 的比较值。
2. `flow_crash_probe.py:_prepare_output` 对 output 父目录调用 `os.path.realpath`，在 macOS 上写成 `/private/var/folders/...`。
3. probe 实际已生成 `arm-ready.json`，但 shell 比较 `.output==$output` 时两边字符串不同，10 秒后误判未 arm。
4. cleanup 调用 abort，probe 才记录 `arm was aborted before an identity arrived`。因此不能把 probe 日志这句话单独当作根因。

直接证据是本次 `control/probe.json` 的 `output` 为 `/private/var/folders/.../before-release.json`，而 shell 等待的是 `/var/folders/.../before-release.json`。

最小修复方向尚未实施：在 shell 侧先规范化 `FV_TMP`/`output`，或让两边按同一规则比较；不要放宽身份、nonce 或私有目录校验。修后必须重新跑完整 crash suite，不能只跑第一个场景就宣布通过。

## 2. 已批准范围与当前实现形态

真源：

- `doc/92-动态工作流Flow-项目进程与用户触发恢复.md`
- `doc/93-Flow通知中心-等待与终态的应用内通知.md`
- `tmp/92-Flow项目进程与用户触发恢复/施工包.md`

doc/92 的核心约束：

- 创建 Flow 只写 PG 并 Wake；普通引擎调度循环只 Claim `queued`。
- 当前实现为了消除“Claim 已提交但进程身份未登记”的空窗，在 Claim 前先启动同二进制阻塞 launcher；Claim 事务提交 execution/instance 身份与 `released_at` 后才释放启动字节。
- Driver 执行不可变 Starlark，启动真实 Host 与子代理进程；Host 发 `call`/`call-group`。
- 子代理通过窄 PG 角色写业务状态，模型流量经 Driver 内 call 级代理访问厂商。
- Flow 级 `waiting_user/succeeded/stopped` 只由 supervisor 在证明完整进程树清空后写；Driver 不写这些状态。
- 失败后不自动重启、不重试、不重放脚本、不自动创建恢复执行。人回父会话后，由主 Agent 选择现有 Task、`start_flow(recoveryOf=...)` 或 abandon。
- 用户停止写 `stop_intent=recover`，清场后收敛 `waiting_user`；abandon 只受理 `waiting_user`，写 `stop_intent=abandon`，清场后收敛 `stopped`。
- `waiting_user` 与 pending `flow_waiting`、`succeeded` 与 pending `flow_succeeded` 同事务写入；Task/recoveryOf/abandon 在各自受理事务解决等待通知。
- 不保留 Node、QuickJS、step replay 或 v1 兼容路径。

## 3. 三个未修缺陷：请其他模型重点评审

这三项均由静态代码审查发现，本文核对过对应代码；**尚未做针对性活体复现，也没有修复**。不要把它们写成已通过或已解决。

### 3.1 长 goal 会让通知 INSERT 失败，并回滚 Flow 状态收敛

代码位置：

- `yk-tako-eino/internal/runengine/flow_v2_store.go:1567-1570`：成功通知把完整 `f.Goal` 写入 `flow_notifications.title`。
- `yk-tako-eino/internal/runengine/flow_v2_store.go:1585-1588`：等待通知同样传完整 goal。
- `yk-tako-eino/internal/runengine/flow_v2_store.go:1435-1441`：waiting upsert 的 title 来自调用方。
- `yk-tako-eino/internal/runengine/flow_v2_schema.sql:352`：`octet_length(title) BETWEEN 1 AND 512`。
- `yk-tako-eino/internal/runengine/flow_tools.go:318-319`：goal 准入只限制到 `FlowMaxGoalBytes=8192`。

触发与后果：

1. 用户提交一个合法但较长的 goal，例如 201 个中文字符，UTF-8 为 603 字节，小于 8192，可以创建 Flow。
2. Flow 成功或进入 `waiting_user` 时，supervisor 在同一个事务里写状态和通知。
3. 通知 title 超过 512 字节，PG check 约束拒绝 INSERT/UPDATE。
4. `ConvergeFlowV2` 返回错误，整个事务回滚，Flow 状态也没有翻转。
5. 后续 reconcile 会重复同一条失败路径，Flow 可能长期卡在 `settling/stopping/running` 等非终态。

需要评审的选择：

- 在通知写入处按 UTF-8 字节安全截断 title，同时不改变 `flow_runs.goal` 原值；
- 或扩大 title 的 schema 上限以匹配 goal；
- 或其他仍符合 doc/93“title 是创建时目标快照”的处理。

不能只截断等待路径而漏掉成功路径；还要决定截断是否带省略标记、上限按字节还是字符，并补成功/等待两条回归。若改 schema，要同步机器真源、人读契约和迁移方式。

### 3.2 macOS 组长死后，普通后台 descendant 无法清理

代码位置：

- `yk-tako-eino/internal/runengine/flow_v2_process.go:1557-1579`：macOS `Kill` 枚举 PGID 成员，只有找到 PID+start 仍匹配的原 leader 才 `kill(-pgid, SIGKILL)`；否则返回 `ErrFlowGroupNotClear`。
- `yk-tako-eino/internal/runengine/flow_v2_process.go:728-736`：`Clear` 发现组内仍有成员时调用同一个 `Kill`。
- doc/92 的进程组与清理要求见 `doc/92-动态工作流Flow-项目进程与用户触发恢复.md:166-171`、`:198-203`。

触发与后果：

1. 子代理启动一个没有 `setsid` 的普通后台命令，例如 `cmd &`， descendant 与子代理同 PGID。
2. 子代理 leader 先退出，或被杀；后台 descendant 仍留在组内。
3. `Members` 看得见 descendant，但 `Kill` 因原 leader 已死而拒绝发送组信号。
4. 调用组无法证明为空，call 不能完成；supervisor 可能停在 `stopping`。

设计冲突：

- 当前 fail-closed 是为了避免 leader 死后 PGID 被复用，盲杀旧 PGID 会杀到无关进程。
- doc/92 又明确承诺普通后台命令和孙进程可由调用组清扫。
- 因此不能简单恢复成“leader 不在也直接 kill(-pgid)”。

可评估方向：使用持久 roster 中每个 descendant 的 PID+start 做逐进程身份核验后精确清理，或其他能同时满足“普通后台子孙可清”和“PGID 复用不误杀”的机制。需补 leader 已死、descendant 仍在、PGID 未复用与已复用两类测试。主动 `setsid` 超出组归属仍是 doc/92 已登记的开发边界，不和本缺陷混为一谈。

### 3.3 七天 usage key 过期会破坏长任务与崩溃恢复

代码位置：

- `yk-tako-eino/internal/runengine/flow_v2_driver.go:287-293`：每个 Driver 启动时注册一个 HMAC usage key，`expires_at = now + 7*24h`，没有续期或轮换。
- `yk-tako-eino/internal/runengine/flow_v2_role.sql:268-271`：receipt ingestion 要求 `created_at <= finished <= expires_at`。
- `yk-tako-eino/internal/runengine/flow_v2_runtime.go:1639-1645`：恢复时先重放 receipt spool，任一验签/有效期/PG 错误都会阻止后续 execution recovery/convergence。
- doc/92 对长命令的承诺见 `doc/92-动态工作流Flow-项目进程与用户触发恢复.md:345-349`。

触发与后果：

1. 一个 Flow 或长 bash 调用运行超过七天。
2. Driver 仍在运行，但此时发起的模型请求使用已过期的 usage key。
3. 上游模型可能已经计费，receipt 却因 `finished > expires_at` 被拒绝，token 不入账。
4. 如果随后崩溃，spool 仍保留，但恢复在重放阶段失败，execution/Flow 无法继续收敛。

需要评审的选择：按 execution 生命周期绑定 key、长任务续期、安全轮换，或明确约束并让 Driver 在过期前停止接新模型调用。无论选哪种，都要同时考虑“仍在跑的 Driver”和“崩溃后由另一个 supervisor 重放旧 spool”两条路径，不能只修写入侧而让旧 receipt 永久无法重放。

## 4. 本段已经修过的问题

以下修复已在工作树中；是否已在最新二进制上完整回归，见第 6 节。

### 4.1 生产/运行时问题

1. **成功 call 错误取消同组 queued 兄弟**
   - 位置：`flow_v2_driver.go`。
   - 原问题：`concurrency=1` 的 `map_agent` 第一项成功后，把同组尚未启动的后续项取消。
   - 修复：只有当前 call 非 succeeded 时才取消该组 pending calls。
   - 回归：`TestFlowDriverSuccessfulCallKeepsQueuedGroupItem`，以及真实 `serialmap` 场景。

2. **stop/failure 后 call-group wait set 泄漏**
   - `cancelPending` 先快照 groups，取消 pending calls，再补 `maybeCompleteGroup`。
   - `maybeCompleteGroup` 先移除 group 再向 Host 发结果，避免 Host Send 失败时 group 遗留。
   - 不在 range `s.groups` 时删除元素。

3. **`stopping` 被 `MarkFlowSettling` 回退成 `settling`**
   - `stopping` 下 `MarkFlowSettling` 改为幂等 no-op。
   - `stopping` 下允许 execution 的非成功终态，拒绝 execution `succeeded`。

4. **stop 与 call-start 竞争**
   - `AcceptCallGroup` 先提交 queued calls，再启动成员；stop 可能先写 `stop_intent`。
   - `MarkCallRunning` 返回 `false,nil` 时，Driver 同步把内存 call 标 cancelled 并完成 group。
   - 第二个 accepted-but-unstarted group 的同类窗口也已处理。
   - 两副本批量停止场景曾验证十个 Flow 全部收敛。

5. **Linux cgroup 只检查 root，漏掉 descendant-only 叶子**
   - 位置：`flow_v2_process.go`、`flow_v2_runtime.go`。
   - 修复：递归检查整棵 cgroup；root `cgroup.procs` 为空但更深目录有 PID 时，在 root 写 `cgroup.kill=1`。
   - 回归：Linux-only `TestFlowProcessPlatformKillReachesDescendantOnlyCgroup`。
   - 限制：Linux 活体未跑。

6. **空队列也启动 pre-Claim launcher，导致 crash probe 抓错进程**
   - 位置：`flow_v2_runtime.go:655-665`、`flow_v2_store.go:574`。
   - 修复：新增 `HasQueuedFlowV2`；空队列不启动 launcher，有队列仍保持 launcher 先于 Claim。
   - 预检与 Claim 之间队列可能变化，因此原 abort/reclaim 路径保留。
   - 回归：`TestFlowRuntimeLauncherWithoutQueuedFlowDoesNotStart`、`TestFlowRuntimeLauncherReclaimsWhenQueueDrainsBeforeClaim`。

7. **项目删除错误映射**
   - `ErrWorkspaceUnfinishedFlow` 映射 HTTP 409 / `120205`。
   - `errWorkspacePublishing` 映射 HTTP 409 / `117113`。
   - `ErrWorkspaceUnfinishedFlow` wrap `ErrWorkspaceBusy`，API 先匹配更具体错误。
   - contract tests 覆盖 120205、117113；doc/40 删除 120104、收窄 120103。

8. **模型路由没有使用租户配置**
   - `NewModelRegistry(env)` 只快照非 secret 连接信息；`GetFor` 从 tenant env 构造 client。
   - 移除平台 `*_API_KEY` 回退，保留非 secret BaseURL，再覆盖 tenant secrets。
   - tenant `runtimeConfig.ModelRef` 覆盖根 `TAKO_MODEL`。

9. **恢复/Task handoff 被历史 tool result 提前结束**
   - fake model 原先看到旧 tool result 就结束当前 user turn。
   - 修复为使用 latest relevant user marker；recovery/Task 分支先于 generic early return，并按 current turn 判断完成。
   - 四个 Python tests + 真实 HTTP probes。

10. **final 文件发布权限不适合沙箱**
    - 两阶段发布：Host 写 execution 私有 staged `host/tmp/final.json`；Host 退出后 Driver 校验并原子发布 canonical `final.json`。
    - 原因是 macOS seatbelt/Linux bwrap 可能允许 Host 写文件，却不允许在同目录创建 rename 临时文件。
    - final 必须非空、≤262144 bytes、合法 JSON；纯文本包成 `{"report_md":"..."}`。

11. **chunked receipt body 读取不完整**
    - Go decoder 可能在 body EOF 前返回，trailer 只在 EOF 后进入 `resp.Trailer`。
    - `flowAgentReceiptBody.Close` 增加有界 drain。

12. **success notification 错用 waiting-only 导航模式**
    - 已修；success navigation 不 dismiss，dismiss 走显式操作。

### 4.2 验收脚本/环境问题

1. **异机 attestation helper 缺环境变量**
   - 原错误：`TAKO_FLOW_ROLE_ADMIN_DSN: TAKO_FLOW_ROLE_ADMIN_DSN is required`。
   - `set -u` 在参数展开阶段失败，helper 二进制根本没有执行；手动 shell 成功是因为手动导出了变量。
   - 修复：crash 环境显式 export，并加入 preflight。未削弱身份或 attestation 校验。

2. **probe arm 尚未完成就创建 Flow**
   - 原问题：后台启动 probe 后立即返回，shell 在 `armed.json` 发布前创建 Flow。
   - 第一轮修复：`fv_arm` 等待 arm 标记。

3. **`armed.json` 被 probe 命中后删除，shell 误判 probe 提前退出**
   - 新增 `arm-ready.json`：在 `armed.json` 后发布；probe 验证并发布 identity 后才删除；abort/failure cleanup 也按 nonce 删除。
   - shell 改为等待 `arm-ready.json`。

4. **本次新失败：`/var` 与 `/private/var` 路径比较不一致**
   - 详见第 1 节。尚未修复。

5. **其他已处理的环境/诊断问题**
   - fake model readiness 错期待 `GET /v1/models` 200；该 server 只实现 OpenAI-compatible POST，501 不代表未启动。
   - `psql` 不在 PATH，改用绝对路径。
   - zsh 的 `status` 是 readonly，诊断命令失败不代表 helper 失败。
   - 重启前 `ps` 输出中文路径被转义，导致 argv 校验失败；用 `LC_ALL=en_US.UTF-8` + `ps -ww` 后重新核验才停止任务自有引擎。
   - SQL 诊断列名写错：`flow_driver_instances` 主键是 `instance_id`；`flow_executions` 没有 `released_at`；实例主机列是 `host_id`，attestation reason 列是 `host_clearance_reason`。
   - 一次 fixture 复制查询使用不存在的 `flow_runs.script_sha256`，事务 abort，未提交 fixture。
   - Node 22 路径显式加入 `PATH`；默认 Node 18 的前端 build 不可靠。
   - sandbox 重跑缺 control dir、缺 probe executable 等已按 fail-closed 补齐，而不是跳过。
   - `spotcheck.sh` 固定真实 `deepseek/deepseek-flash`，不能套 fake-model 的 provider 假设。

## 5. 隔离环境与当前进程

所有值均为本地验收环境，不含凭据：

- 仓库：`/Users/yuweikang/dev/ykcode/learn/yk-tako`
- 二进制：`tmp/yktako-flow92-debug`
- SHA-256：`473406a135ff18e2f5a33b4764115ed1b9dc3b5184c91a3275594d4d5d6af877`
- Build ID：`flow92-debug-5`
- Engine：`127.0.0.1:8943`
- PG：`host=127.0.0.1 port=5433 dbname=tako_flow92_debug user=yuweikang sslmode=disable`
- Redis：`127.0.0.1:6390`
- Fake model：`127.0.0.1:8950`，模型 `flowfake/fake-model`，OpenAI 协议
- Workspace：`tmp/92-Flow项目进程与用户触发恢复/debug-workspace`
- Crash control：`tmp/92-Flow项目进程与用户触发恢复/control`
- 启动脚本：`tmp/92-Flow项目进程与用户触发恢复/start-debug.sh`
- 凭据文件：`tmp/92-Flow项目进程与用户触发恢复/live.env`，只能 source，不能 Read/cat/echo。

2026-11-27 本次检查时仍在运行：

- Engine PID `98550`，监听 8943。
- Fake model PID `65107`，监听 8950。
- Vite PID `94045`，监听 5173。

这些是任务启动的本地验收实例，不是生产服务。crash suite 会故意杀并重启 Engine A；后续任何操作都要重新读 `debug-engine.pid`、PID+start 和完整 argv，不能沿用本文 PID。终止前只允许针对任务自有且身份重新核验的进程；不要杀 PG、Redis、用户 dev 实例或无关 Vite。

fake model 不是 mock 掉 Agent 循环：真实 Agent、工具调用、Host、Driver、子进程、PG、模型代理和签名回执都执行。它只把厂商回复变成确定性 HTTP 响应，固定 usage 为 17 prompt + 9 completion = 26 tokens。

## 6. 验收结果：已过、失败、未跑要分开

### 6.1 当前 debug-5 二进制

已确认：

- 新二进制 build 成功，SHA-256 如上。
- 引擎 readiness 通过（未认证请求 401）。
- 最新 targeted Go tests：`ok yk-tako-eino/internal/runengine 1.094s`。
- `python3 -m py_compile scripts/acceptance/flow_crash_probe.py` 通过。
- `bash -n scripts/acceptance/flow_crash_live.sh` 通过。
- `git diff --check` 通过。

失败：

- `flow_crash_live.sh` 在 `launcher_before_release` arm 阶段失败，退出码 1；后续 crash 场景没有执行。
- 根因是第 1 节的 `/var` vs `/private/var` 比较错误。

尚未在 debug-5 上重跑：

- 完整 `go test ./internal/runengine ./internal/flowhost`
- `go vet ./internal/runengine ./internal/flowhost`
- multireplica
- 完整 `assert_contract.py`
- 真实模型 `spotcheck.sh`
- lifecycle/notifications/sandbox 全量回归
- Linux cgroup 活体

### 6.2 此前版本留下的历史全绿证据

这些证据对应**此前二进制/代码状态**，不能冒充 debug-5 的回归结果：

| 套件 | 结果 | 日志 |
|---|---|---|
| runengine 全量 Go test | `ok ... 178.009s` | `go-test-final.log` |
| lifecycle + browser | `FLOW_V2_LIFECYCLE_PASS assertions=66` | `lifecycle-node22.log` |
| notifications + browser | `FLOW_V2_NOTIFICATIONS_PASS assertions=59` | `notifications-node22.log` |
| sandbox | `FLOW_V2_SANDBOX_COMPLETE assertions=32` | `sandbox-node22-rerun.log` |
| multireplica | `FLOW_V2_MULTIREPLICA_COMPLETE assertions=44` | `multireplica-model-fixed.log` |
| crash | `FLOW_V2_CRASH_STATIC_COMPLETE assertions=151` | `crash-final-18.log` |

此前还通过：

- `go vet ./internal/runengine ./internal/flowhost`
- 前端 Node 22 `npm run typecheck` 与 `npm run build`；Vite 7.3.6，89 modules，1.35s，只有 chunk-size warning。
- `scripts/acceptance/check-expected.sh`
- 四个 Flow Python 文件的 `py_compile`。

限制：

- Linux-only cgroup 单测存在，但 Linux 活体未跑。
- `spotcheck.sh` 使用真实模型，本轮未重跑。
- 历史全绿没有覆盖第 3 节三个新发现缺陷。

## 7. 文档与交付状态仍然 stale

以下都不能当作已收口：

- `doc/92-动态工作流Flow-项目进程与用户触发恢复.md`
  - 头注仍为 `⬜ 未施工`。
  - 代码落点仍为 `—（未施工。预计落点见第 10 节）`。
  - 仍有“v1 已施工但验收未收口”等过期表述。
- `doc/README.md`
  - 92 仍写已点头、未施工；93 仍写待点头、未施工。
  - 93 的核心/完成线仍有 `failed/flow_failed/continue` 旧词。
- `doc/16-能力复刻总规划.md`
  - 基线仍 2026-11-26；#9c、§2c Flow 行仍 ⬜。
  - §5.1、§6 仍含 doc/92 未施工及旧恢复模型。
- `doc/93-Flow通知中心-等待与终态的应用内通知.md`
  - 本任务未改正文；头注与“待点头”状态 stale，由负责 93 的 chat 在自己施工时按真实状态更新。
- `.smyw/20261126-flow-v2/spec.json`
  - 仍 `stage=implementing`，不能改为 done。
  - 组件名与真实文件不一致：spec 写 `FlowNotificationBell.vue`/`FlowNotificationItem.vue`，实际是 `FlowNotifications.vue`；Flow 主体实际主要在 `FlowView.vue` 与 `flowApi.ts`。

工作树同时包含其他会话/既有未提交改动，尤其 doc/91、doc/96、doc/97 等，不要覆盖或顺手提交。`git status` 本次显示 doc/92、doc/93 及 Flow v2 的多个 Go 文件仍是未跟踪文件；`flow_crash_live.sh` 是已跟踪修改文件。

## 8. 复现与回归入口

不要直接照抄本文环境变量；从任务目录 source `live.env`，并显式设置 crash preflight 要求的变量。完整启动环境参考后台任务命令：

```bash
set -euo pipefail
export PATH="$HOME/.nvm/versions/node/v22.23.2/bin:$PATH"
set -a; source tmp/92-Flow项目进程与用户触发恢复/live.env; set +a
export TAKO_BASE=http://127.0.0.1:8943
export TAKO_PG_DSN='host=127.0.0.1 port=5433 dbname=tako_flow92_debug user=yuweikang sslmode=disable'
export TAKO_FLOW_ROLE_ADMIN_DSN="$TAKO_PG_DSN"
export TAKO_PSQL=/Users/yuweikang/dev/ykcode/learn-golang/otel-ch-native/bin/postgres/bin/psql
export TAKO_WS_ROOT="$PWD/tmp/92-Flow项目进程与用户触发恢复/debug-workspace"
export TAKO_MODEL=flowfake/fake-model
export TAKO_FLOW_FAKE_BASE=http://127.0.0.1:8950
export FV_FAKE_KEY="$TAKO_FLOW_FAKE_KEY"
export TAKO_FLOW_CRASH_CONTROL="$PWD/tmp/92-Flow项目进程与用户触发恢复/control"
export TAKO_FLOW_CRASH_PROBE="$PWD/scripts/acceptance/flow_crash_probe.py"
export TAKO_ENGINE_PID="$(cat tmp/92-Flow项目进程与用户触发恢复/debug-engine.pid)"
export TAKO_ENGINE_START="$(ps -o lstart= -p "$TAKO_ENGINE_PID" | xargs)"
export TAKO_ENGINE_BIN="$PWD/tmp/yktako-flow92-debug"
export TAKO_ENGINE_RESTART='zsh /Users/yuweikang/dev/ykcode/learn/yk-tako/tmp/92-Flow项目进程与用户触发恢复/start-debug.sh'
export TAKO_ENGINE_RESTART_PID_FILE="$PWD/tmp/92-Flow项目进程与用户触发恢复/debug-engine.pid"
export TAKO_FLOW_ATTEST_HELPER="$PWD/scripts/acceptance/flow_attest_helper.sh"
export FV_KEEP_TMP=1
bash scripts/acceptance/flow_crash_live.sh
```

关键机器命令：

```bash
cd yk-tako-eino
PATH="$HOME/sdk/go1.27.0/bin:$PATH" go test ./internal/runengine ./internal/flowhost
PATH="$HOME/sdk/go1.27.0/bin:$PATH" go vet ./internal/runengine ./internal/flowhost
PATH="$HOME/sdk/go1.27.0/bin:$PATH" go build ./cmd/yktako
```

契约验收：

```bash
TAKO_BASE=http://127.0.0.1:8943 TAKO_ENV=yk-tako-eino/.env \
  python3 scripts/acceptance/assert_contract.py
bash scripts/acceptance/check-expected.sh
```

若改存储形态、游标语义或多租户可见性，还要跑 `scripts/acceptance/spotcheck.sh`。其模型与 fake-model 环境不同，必须按脚本自己的前提准备。

## 9. 安全与操作红线

- 不自动 commit、push、deploy，不自行宣布版本。
- 禁止调用 `DELETE /api/dev/reset`；它会 TRUNCATE 全库并清 Redis，不是单租户清理。
- 不打印 `.env`、`live.env`、模型 key、MCP secret 或 access token。`live.env` 只能 source。
- `TAKO_FLOW_FAKE_KEY` 只经环境传递。
- Flow 子进程不得继承普通引擎环境；密钥只能经私有启动握手进入 Driver 侧。
- 只能杀任务自有且重新核验 PID/start/argv 的进程；端口被占先 `lsof` 查 owner。
- 沙箱/网络初始化失败必须 fail closed，不回退宿主执行或公网。
- Flow 子调用不得创建 `sessions` 或 `runs`。
- 心跳超时不能单独证明进程死亡。
- `chain_process_count` 不得下降；token 账目必须有签名回执。
- 未实际运行的 curl、browser、crash、Linux/macOS 验收不得报通过。
- 此前 `live.env` 曾意外出现在工具输出中。应提醒用户轮换本地测试凭据，尤其是 JWT、数据密钥与 fake-model key；不要在 handoff 或日志中重复那些值。

## 10. 请其他模型返回的评审结果

建议按这个顺序，先判断再施工：

1. 第 3.1 节 title 长度：选截断还是扩 schema，明确 UTF-8 字节边界与成功/等待两条路径。
2. 第 3.2 节 macOS 清理：给出同时防止 PGID 复用误杀、又能清普通后台 descendant 的机制和测试矩阵。
3. 第 3.3 节 usage key：给出运行中续期/轮换与旧 spool 恢复都成立的策略。
4. 第 1 节 crash 脚本路径：给出最小修复与回归范围。
5. 根据以上结论重跑 debug-5 的完整验收，再决定 doc/92 是否能收口。

在以上问题解决且完整验收通过前，保留 `.smyw` 的 `implementing`，不更新 doc/92 为已落地，也不宣布“93 可开工”。

## 11. 后续处理与最终验收（2026-11-27）

第 1 节与第 3 节记录的是交接当时状态，现已全部处理：

- 通知标题按 512 UTF-8 字节截断，保留 rune 边界并追加 `…`，Flow goal 本身不改。
- macOS 孤儿进程组清理先核 `PID == PGID` 与 leader 启动时间，拒绝 PGID 复用误杀，再对确认仍存在的组发 `kill(-pgid, SIGKILL)`；验收独立证明整组为空。
- usage key 在到期前 24 小时续期 7 天；spool 写 `keyId`，恢复支持多 key 与旧 spool；重复回执幂等。
- crash 脚本统一规范化 output 路径；外部沙箱探针补 `TAKO_FLOW_CRASH_CONTROL`。
- Driver 存活但子代理异常退出时，`waitCall` 在进程树清空后、调用恢复前回放签名回执；回放失败 fail closed。
- bash 与 probe 的 cwd 统一为 `CallRoot`，同时收紧 macOS seatbelt／Linux bwrap 的项目根暴露。
- Linux launcher handoff 改用 `unix.Dup2`，修复 `syscall.Dup2` 的 Linux 交叉编译错误。

最终二进制 `flow92-debug-10` 的验收结果：

| 验收 | 结果 |
|---|---|
| Go 测试 + vet | 通过 |
| 前端 typecheck/build | 通过 |
| Linux 交叉编译与测试二进制编译 | 通过 |
| 沙箱与安全 | 32 条断言通过 |
| 崩溃／孤儿／用量回执与恢复 | 203 条断言通过 |
| 双副本 Claim 与对账 | 55 条断言通过 |
| 通知与浏览器 | 72 条断言通过 |
| Flow 生命周期 | 66 条断言通过 |
| 全量契约 | 626 通过／0 失败／5 跳过 |
| 真实模型活体抽验 | 37 通过／0 失败 |

macOS 二进制 SHA-256：`91db463a1a70a64a28094a574dc9226541ba0ff009c12ed42236852fb9bfc72c`。Linux 交叉编译产物 SHA-256：`9662b3dc0e71fd008ac959d0f2b9a35c4d2456764c1ab476e295bdb30ac77254`。

**未跑项**：Linux 真机 cgroup 活体。当前验收机为 macOS，只能完成引擎与测试二进制的交叉编译，不能把 Linux 专用单测或真机 cgroup 活体写成已通过。doc/93 通知中心前端的最终收口仍由另一 chat 负责。
