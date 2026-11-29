# Flow 父会话可见性与 spill 诚实回执（施工留档）

> 性质：施工留档结论提炼；施工包原样见同目录 [build.md](build.md)。
> 状态：✅ 已落地（2026-11-28）；现行真源 [doc/92](../../92-动态工作流Flow-项目进程与用户触发恢复.md) 第 6.2 节、[doc/98](../../98-Flow收尾超时与结果可见性.md) 第 4 节。

## 问题

用户跑完一场**成功**的 Flow 后回父会话问「什么情况？」，模型凭 `content/` 里的中间笔记误判「没正常完成」——因为 `read_flow` 只在本会话有 `waiting_user` 时才挂进工具池，成功态追问时工具不在。另外通知中心「查看 Flow」进详情后点返回，列表变「这个会话还没有 Flow」；Flow call 内 search/fetch 的 spill 失败回执写「结果仅本次可见」，实际回执根本不内联正文——文案说谎，模型和人都会误判成「搜到了但看不见」或「外网坏了」。三个缺口合起来：成功的事后问答不可靠、通知入口会甩空态、失败回执误导。

## 完成线与做法

1. **工具挂载放宽**：本会话有任意未删 Flow 即挂 `read_flow` + 最多 8 条短目录与成功态指引（`start_flow` 仍仅 `waiting_user`）——成功态事后追问可读现场。
2. **通知入口对齐**：「查看 Flow」先切来源会话再钉详情（不代发恢复种子）；FlowDock 返回补卡不甩空态。
3. **回执诚实**：spill 失败时回执声明本次无正文（不再写「仅本次可见」），doc/22／doc/57 引用句同批。

## 动了什么

- 代码：`profile.go`（工具挂载条件）、`flow_tools.go`（read_flow 短目录）、`App.vue`／`FlowNotifications.vue`（切会话 + 返回补卡）、`webfetch.go`／`websearch.go`（回执文案）。
- 验收脚本：`scripts/acceptance/flow_parent_visibility_live.sh`。

## 验收

`flow_parent_visibility_live.sh` 34 断言绿（含真父会话 run 实调 `read_flow`）；浏览器 succeeded 终审绿；单测／vet／build／typecheck 全绿。已知另案：`flow_notification_ui_live.sh` mobile 模式为 5848add 起的既有回归（非本批引入）。

## 关联真源

- 现行方案：[doc/92](../../92-动态工作流Flow-项目进程与用户触发恢复.md) §6.2（工具挂载修订）、[doc/98](../../98-Flow收尾超时与结果可见性.md) §4（spill 回执）
- 通知层：[doc/93](../../93-Flow通知中心-等待与终态的应用内通知.md)；回执形状：[doc/22](../../22-网络搜索.md)／[doc/57](../../57-网络抓取.md)
