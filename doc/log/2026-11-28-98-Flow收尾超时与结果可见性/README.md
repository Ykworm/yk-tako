# 98 · Flow 收尾超时与结果可见性（施工留档）

> 性质：施工留档结论提炼；施工包原样见同目录 [build.md](build.md)。
> 状态：✅ 已落地（2026-11-28）；现行真源 [doc/98](../../98-Flow收尾超时与结果可见性.md)。

## 问题

收尾阶段四个可见性缺口：cleanup 超时与 `wait()` 同时开（收尾窗口不可控）；`getMedia` 读不到 `runtime/`（模型拿不回自己落的媒体）；Replay 按整场重放且会盖掉业务失败码（重放把真错因冲掉）；非法 JSON 终稿只报错不留现场、spill 落错根导致文件工具找不到、spill 失败回执谎称「仅本次可见」。不做的后果是：一场 Flow 跑完，人和模型都拿不到可信的结果现场，失败时还被回执误导成「外网坏了」。

## 完成线与做法

按 doc/98 落地顺序五件：`cleanupCtx` 在 `Wait` **之后**再开；`getMedia` 可读 `runtime/`；Replay 按 call 重放且**不盖业务失败**；非法终稿 → `result_not_json` + `final.raw.txt` 留现场；Flow spill 进 CallRoot、文件工具根 → `content`。第 4 节续：spill 失败回执改诚实文案（不再写「仅本次可见」，回执声明本次无正文）——doc/22／doc/57 引用句同批。

## 动了什么

- 代码：`flow_v2_driver.go`（waitCall/completeCall/cleanupCtx）、`server.go`（getMedia）、`flow_v2_receipt.go`（按 call 重放）、`flow_v2_agent.go`（终稿校验、raw 落盘、WorkspaceRef/spill）、`project_layout.go`（CallRoot 特判）、`webfetch.go`／`websearch.go`（回执文案）。

## 验收

单测覆盖五件（Wait 后才起 cleanup 超时、getMedia runtime、Replay 按 callId、非法 JSON 文案 + raw 文件、spill 进 CallRoot）；`go test ./internal/flowhost ./internal/runengine` + vet + build 全绿；spill 诚实回执同批（doc/16 2026-11-28 基线记录）。

## 关联真源

- 现行方案：[doc/98](../../98-Flow收尾超时与结果可见性.md)
- 执行面：[doc/92](../../92-动态工作流Flow-项目进程与用户触发恢复.md)；发布：[doc/89](../../89-Flow结果发布.md)；布局：[doc/76](../../76-项目内容目录与运行资源容器.md)
