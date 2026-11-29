# 93 · Flow 通知中心（施工留档）

> 性质：施工留档结论提炼；本任务无独立施工包，执行期交接见同目录 [handoff.md](handoff.md)（通知层随 doc/92 施工落地，本目录记录收口前的交接状态）。
> 状态：✅ 已落地（2026-11-27 收口）；现行真源 [doc/93](../../93-Flow通知中心-等待与终态的应用内通知.md)。

## 问题

Flow 进入 `waiting_user`／`succeeded` 后用户不知道——面板不主动弹，人不盯 PG 就错过「等你处理」的窗口；处理完（接手／放弃）后通知还挂着，列表越积越像未读。不做的后果是恢复链断在「没人看见」这一环。

## 完成线与做法

状态翻转与通知**同一笔事务**写入/销账（新表 `flow_notifications`，不复用内部投递队列）；只挂 `waiting_user`／`succeeded`；销账 = 接手（看板 Task 关联或 `recoveryOf` 成功）／`abandon`，「去会话处理」只跳不销；导航铃铛角标 + 列表 + SSE 实时亮，点击直达 Flow 面板。只管 Flow（TaskAttention 五类照旧），只做应用内（不做浏览器推送/邮件）。

## 动了什么

- 代码：`flow_v2_store.go`（同事务通知行）、`flow_api.go`、`server.go`（`/api/flow-notifications`）、`web/src/FlowNotifications.vue`、`App.vue` 铃铛。
- 验收：`scripts/acceptance/flow_notifications_live.sh`、`flow_notification_ui_live.sh`。

## 验收

通知活体 72 条断言 + 浏览器终审 53 条断言全绿（实时角标、重开补拉、账号/租户切换、223 条跨页游标、移动端 390px、viewer 无 dismiss 且 API 403）；终审修复长列表面板底部不可达（改面板压视口内、列表内部滚动）。已知另案：`flow_notification_ui_live.sh` mobile 模式为 5848add 起的既有回归（非本批引入）。

## 关联真源

- 现行方案：[doc/93](../../93-Flow通知中心-等待与终态的应用内通知.md)（状态机与单写者规则以 [doc/92](../../92-动态工作流Flow-项目进程与用户触发恢复.md) 为准）
- 业务码：[doc/40](../../40-响应信封统一.md) 第 4.2 节（`120201`／`120202`）
