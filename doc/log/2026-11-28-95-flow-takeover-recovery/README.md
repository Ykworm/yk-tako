# 95 · Flow 恢复轮（去会话处理）拍（施工留档）

> 性质：施工留档结论提炼；施工包原样见同目录 [build.md](build.md)，验收证据见 [evidence/](evidence/)。
> 状态：✅ 已落地（2026-11-28）；现行真源 [doc/95](../../95-Flow联网HITL与输出约束.md) 第 8 节。

## 问题

`waiting_user` 后用户点通知/面板进详情，旧交互是「接手处理」按钮直接在引擎侧种恢复种子——按钮语义模糊、重复点会种出多颗种子、问卡 pending 时重发没有幂等保护；跳转后也不一定落在来源会话。不做的后果是恢复入口三处（通知、面板、会话）行为不一致，用户不知道点了会发生什么。

## 完成线与做法

「接手处理」整体改为**去会话处理**：跳来源会话 + 种一颗恢复种子 + 幂等挡重发，由会话里的主 Agent 走恢复轮（`read_flow` → `ask_user` → 分 `recoveryOf`／看板 Task／暂不接手）；通知「查看 Flow」先切来源会话再钉详情；放弃不进通知行（FlowView 面板是唯一危险入口）。后端唯一方案内改动是 `profile.go` 恢复指引串。

## 动了什么

- 前端：`App.vue`（takeoverFlow → gotoFlowRecovery：跳＋种＋幂等）、`FlowView.vue`（删「接手处理」）、`FlowNotifications.vue`（「去来源会话」走 gotoFlowRecovery）。
- 后端：`profile.go` 指引串；`flow_v2_proxy.go` 两处既有红修复（超轮上限先于配额短路、vet lostcancel），属联网批次收尾非本拍面。

## 验收

恢复轮活体 PASS=47／FAIL=0（`scripts/acceptance/flow_takeover_recovery_live.sh`：种子 → read_flow → ask_user → 分 recoveryOf/Task/暂不接手 + 放弃回归，主 Agent 终审独立重跑同数）；浏览器终审 `flow_takeover_ui_live.sh` 20 断言 0 红；快闸／vet／typecheck／build 全绿。证据见 [evidence/](evidence/)（终审抽样在 `evidence/final-review-live/`）。

## 关联真源

- 现行方案：[doc/95](../../95-Flow联网HITL与输出约束.md) §8
- 联网拍留档：[2026-11-27-95-flow-net-hitl](../2026-11-27-95-flow-net-hitl/README.md)
