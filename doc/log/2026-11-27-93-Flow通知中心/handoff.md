# doc/93 Flow 通知中心 · 开工 handoff

> 性质：执行期交接，不是方案真源，也不是验收通过报告。
> 日期：2026-11-27。
> 当前结论：**doc/93 不是从零开工。** 通知存储、API、状态／通知同事务、接手与放弃销账、事件、前端铃铛与列表、契约和 72 条活体断言已经随 doc/92 落地。剩余工作是**前端终审、补验文档承诺但现有脚本未覆盖的场景、修正发现的缺口，并把 doc/93 从「部分落地」收口为「已落地」**。
> 所有权：另一个 chat 负责 doc/93 的最终收口；本 handoff 不代替其宣布完成。doc/92 已收口，不要重做或改变其状态机。

## 1. 先读这些真源

按顺序读：

1. `doc/93-Flow通知中心-等待与终态的应用内通知.md`
2. `doc/92-动态工作流Flow-项目进程与用户触发恢复.md` 第 3.3、6、7.2、9、10 节
3. `doc/40-响应信封统一.md` 第 4 节，Flow 通知业务码 `120201`／`120202`
4. `doc/46-变更同步与事件通道.md` 的租户级事件与重拉约定
5. `tmp/92-Flow项目进程与用户触发恢复/handoff.md` 第 11 节，了解 doc/92 最终验收边界

doc/93 当前头注仍为 `🔶 部分落地`，这是准确的：代码和验收已存在，但前端最终收口尚未由本 chat 确认。

## 2. 已经落地的部分，不要重做

### 2.1 后端与契约

- `flow_notifications` 表、索引、API 和同事务挂钩已在 `yk-tako-eino/internal/runengine/flow_v2_store.go`。
- 列表与 dismiss 端点在 `yk-tako-eino/internal/runengine/flow_api.go`。
- `waiting_user`／`succeeded` 与通知同事务；Task handoff、`recoveryOf` handoff、abandon 在受理事务销等待通知。
- 事件类型 `flow_notifications_changed` 已接入 `yk-tako-eino/web/src/mutation.ts:29-31`。
- 业务码已登记：`doc/40-响应信封统一.md:240-243` 的 `120201`、`120202`、`120205`。
- 契约用例已进入 `scripts/acceptance/expected.json`：87–92、94、98；最终全量契约结果为 `626 PASS / 0 FAIL / 5 SKIP`，日志 `tmp/92-Flow项目进程与用户触发恢复/contract-final-r4.log`。

### 2.2 前端

- 铃铛、角标、全展开列表、dismiss、来源会话跳转、继任 Flow／Task 链接在 `yk-tako-eino/web/src/FlowNotifications.vue`。
  - 游标取完全部页、不做内部滚动：`FlowNotifications.vue:105-131`。
  - 「去来源会话」只发跳转事件，不 dismiss、不销账、不起 run：`FlowNotifications.vue:157-169`。
  - SSE／重连／focus／10 秒轮询重拉：`FlowNotifications.vue:192-200`。
  - 列表与操作区：`FlowNotifications.vue:212-269`。
- 导航接入在 `yk-tako-eino/web/src/App.vue:2027-2036`。
- 父会话输入区的等待提示在 `yk-tako-eino/web/src/App.vue:2628-2636`。
- API 类型与调用在 `yk-tako-eino/web/src/flowApi.ts:214-240`、`flowApi.ts:287-294`。

### 2.3 已有验收

`tmp/92-Flow项目进程与用户触发恢复/notifications-debug10.log` 最终为：

```text
FLOW_V2_NOTIFICATIONS_PASS assertions=72
```

覆盖：等待／成功通知、防重、Task／`recoveryOf`／abandon 销账、「去来源会话」不销、dismiss 幂等与 resolved 冲突、跨用户 404、长 goal 的 512 UTF-8 字节标题截断、浏览器跳转与 Flow 面板。

浏览器 runner 在 `scripts/acceptance/flow_browser_runner.mjs`，模式为 `succeeded`／`waiting`／`navigate`。

## 3. 剩余工作与完成线

### 3.1 先做代码终审，不预设“已经全对”

重点核验以下文档承诺；它们**不能仅凭现有 72 条断言判定已覆盖**：

1. **页面已打开时的实时角标**：现有浏览器脚本大多在通知已存在后重新登录再打开铃铛，需验证用户开着页面时 `waiting_user`／`succeeded` 事务提交后，无需刷新即可看到角标和列表更新。
2. **关闭页面后重开补拉**：验证重新登录或刷新页面后，pending 角标从服务端 `pendingCount` 恢复，不依赖内存状态。
3. **登录／切换账号**：doc/93 §6 要求切换账号重拉。核验当前组件生命周期是否真的覆盖租户／账号切换；若 App 未重挂载且没有 focus，需补监听或重挂载。
4. **游标分页**：构造超过 200 条通知，确认展开时取完所有页、`nextCursor` 不重复、pendingCount 始终取服务端值。
5. **移动端**：现有浏览器只跑 1440×1000。补 390px 左右走查，确认铃铛、面板宽度、操作按钮可点，且没有页面级横向溢出。
6. **权限**：viewer 不显示 dismiss 写按钮；后端仍返回 403。现有契约覆盖 API，前端可见性需人工或浏览器确认。
7. **dismissed 的 waiting 语义**：关闭后 Flow 仍 `waiting_user` 时不重复弹；下一次真正再次进入 `waiting_user` 才刷新同一条 pending 通知。
8. **无内部滚动**：列表变长时整页滚动，不出现 `.fn-list` 或面板内部 `overflow-y:auto`。

如果终审发现后端缺陷，可以修，但必须仍属 doc/93 的通知语义；不要顺手改 doc/92 的进程、恢复或状态机。

### 3.2 文档收口

只有上述活体与构建都绿后，同批更新：

- `doc/93` 头注：`🔶 部分落地` → `✅ 已落地`，写清验收日期与证据。
- `doc/93` 第 8 节：把仍在的“最终收口由另一 chat 负责”改为已完成；修正 `api.ts` 为实际文件 `flowApi.ts`。
- `doc/README.md`：doc/93 状态、代码落点、验收结论。
- `doc/16-能力复刻总规划.md`：§2、§2c、§5.1 的 doc/93 状态与基线日期。
- `.smyw/20261126-flow-v2/spec.json`：确认无未完成项后 `stage` 改为 `done`，按实际实现修正 summary／note，再运行 smyw build 重建 `preview.html`。
- 若改了契约字节，同批更新 `scripts/acceptance/expected.json`、`doc/19-v6/19v6-04-验收-curl.md` 和 `contract_test.go`。

收尾至少跑：

```bash
bash scripts/check-master-plan.sh
bash scripts/check-doc-layout.sh
bash scripts/acceptance/check-expected.sh
git diff --check
```

## 4. 本地复跑方式

本次 92 验收启动的 8943／8944／8945 引擎和 8950 fake model 已停止；5173 Vite 仍保留。不要杀 5173，也不要使用开发库 `tako` 作为验收靶子。

### 4.1 启动隔离环境

终端 A：

```bash
cd /Users/yuweikang/dev/ykcode/learn/yk-tako
set -a
source tmp/92-Flow项目进程与用户触发恢复/live.env
set +a
python3 scripts/acceptance/flow_v2_fake_model.py --host 127.0.0.1 --port 8950
```

确认 8950 监听后再启动引擎。终端 B：

```bash
cd /Users/yuweikang/dev/ykcode/learn/yk-tako
zsh tmp/92-Flow项目进程与用户触发恢复/start-debug.sh 8943
```

该脚本使用：

- PG：`127.0.0.1:5433/tako_flow92_debug`
- Redis：`127.0.0.1:6390`
- Workspace：`tmp/92-Flow项目进程与用户触发恢复/debug-workspace`
- 二进制：`tmp/yktako-flow92-debug`（`flow92-debug-10`）
- Fake model：`flowfake/fake-model`

如果端口被占，先 `lsof -nP -iTCP:<port> -sTCP:LISTEN` 查 owner；不要杀未知进程。

### 4.2 跑通知活体

```bash
cd /Users/yuweikang/dev/ykcode/learn/yk-tako
bash tmp/92-Flow项目进程与用户触发恢复/run-live-final.sh notifications notifications-93-r1.log
```

期望结尾：

```text
FLOW_V2_NOTIFICATIONS_PASS assertions=72
```

如果增加了浏览器场景，断言数可以增加，但不能减少；已有 72 条必须继续全绿。

### 4.3 前端检查

```bash
cd /Users/yuweikang/dev/ykcode/learn/yk-tako/yk-tako-eino/web
export PATH="$HOME/.nvm/versions/node/v22.23.2/bin:$PATH"
npm run typecheck
npm run build
```

如果改了后端或契约，再跑：

```bash
cd /Users/yuweikang/dev/ykcode/learn/yk-tako/yk-tako-eino
export PATH="$HOME/sdk/go1.27.0/bin:$PATH"
go test ./internal/runengine ./internal/flowhost
go vet ./internal/runengine ./internal/flowhost
```

全量契约需要 `-dev=true` 的隔离引擎和对应 `TAKO_PG_DSN`／`TAKO_WS_ROOT`，不要拿 fake-model 引擎或开发库硬套。参考 `tmp/92-Flow项目进程与用户触发恢复/handoff.md` 第 8 节。

## 5. 红线

- 不自动 commit、push、deploy，不自行宣布服务版本。
- 禁止调用 `DELETE /api/dev/reset`；它会清全库和 Redis。
- 不打印 `.env`、`live.env`、模型 key、MCP secret 或 access token；`live.env` 只能 source。
- 只杀自己启动且重新核验 PID／start／argv 的进程。
- 不改 `FlowNotifications.vue` 之外却与本任务无关的并发改动；工作树里有其他会话的 doc／代码变更。
- 不把“静态 API 通过”冒充“浏览器实时通过”，也不把 1440px 通过冒充移动端通过。
- 未实际运行的场景如实写“未跑”；Linux 真机 cgroup 与 doc/93 前端收口是两件事，不能混报。

## 6. 完成判据

同时满足以下条件才能把 doc/93 改为已落地：

1. 第 3.1 节列出的未覆盖场景有真实浏览器或自动化证据；发现的问题已修。
2. `flow_notifications_live.sh` 全绿，断言数不少于 72。
3. 前端 `typecheck`／`build` 通过；改后端则 Go test／vet 通过。
4. 契约真源、doc/93、doc/README、doc/16、smyw 预览同批对齐。
5. 文档明确记录仍未跑的外部边界（如果有），不虚构覆盖。
