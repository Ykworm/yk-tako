# 95 · Flow 联网 HITL 与输出约束——联网拍（施工留档）

> 性质：施工留档结论提炼；施工包原样见同目录 [build.md](build.md)，交接见 [handoff.md](handoff.md)，验收证据见 [evidence/](evidence/)。
> 状态：✅ 已落地（2026-11-27）；现行真源 [doc/95](../../95-Flow联网HITL与输出约束.md)。

## 问题

Flow 脚本里的子代理要联网（搜索/抓取），但租户可能不允许外呼、或要求人工确认每一次出站；模型还可能不按约定格式回结构化结果。不做的后果是：要么联网能力整个关死（调研类 Flow 没法跑），要么出站无闸（策略形同虚设），要么下游拿不到可解析的结果。

## 完成线与做法

三档联网策略（`autonomous`／`approval`／`denied`）随 Flow 落 PG，出站前过 NetGate：`denied` 直接拒、`approval` 落 `flow_net_approvals` 行等用户在面板决定（pending 行经 PG 轮询 + SSE 旁路推送）。输出约束走 `response_format` + 围栏剥离，真接口不可用时登记**回退路径生效**（降档注入 + 围栏剥离在代码里）。

## 动了什么

- 后端：`flow_net_gate.go`／`flow_net_api.go`／`flow_net_outbound.go`／`flow_v2_proxy.go`、`profile.go`。
- 前端：`App.vue` 联网策略 chip 三档菜单、`flowApi.ts` 审批读写、`mutation.ts`。
- 业务码：`111006`、`120301`–`120303` 进 `auth.go` + 快闸 + [doc/40](../../40-响应信封统一.md)。

## 验收

活体 1–8 PASS=65／FAIL=0（`scripts/acceptance/flow_net_hitl_live.sh`，证据 [evidence/](evidence/)）；契约用例 99 与 `expected.json`、[19v6-04](../../19-v6/19v6-04-验收-curl.md) 散文同批。可选两项未做：硬重启 live5、浏览器接手面板走查（见 build.md 头）。

## 关联真源

- 现行方案：[doc/95](../../95-Flow联网HITL与输出约束.md)（执行面 [doc/92](../../92-动态工作流Flow-项目进程与用户触发恢复.md)）
- 恢复轮拍（接手语义修订）留档：[2026-11-28-95-flow-takeover-recovery](../2026-11-28-95-flow-takeover-recovery/README.md)
