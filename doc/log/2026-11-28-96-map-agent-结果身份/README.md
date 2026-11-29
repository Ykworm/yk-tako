# 96 · map_agent 结果身份 + 组内序号校验修复（施工留档）

> 性质：施工留档结论提炼；施工包原样见同目录 [build.md](build.md)。
> 状态：✅ 已落地（2026-11-28）；现行真源 [doc/92](../../92-动态工作流Flow-项目进程与用户触发恢复.md) 第 8 节。

## 问题

用户写「先 `agent()` 规划、再 `map_agent(prompts, …)` 并行调研」的脚本必挂：Host 发出的组帧 `items.seq` 是 execution 连续号（2,3,4），而读帧校验写死 `item.Seq == i+1`（组内从 1 重数），判非法 → 杀 Host → Driver 异常退出 → 监督器只留 `driver_exited_abnormally`，并行调研一行都建不出来。同时 map 返回值是裸值数组，脚本认不出「哪个值是哪次调用」。不做的后果是「先规划再扇出」这个最常用的调研形态在 Flow 里跑不通。

## 完成线与做法

两处一起改，缺一不算交付：

1. **校验对齐生成规则**：组内 call 帧校验改 `items[i].seq == frame.seq + i`（与 `flowhost` 生成、acceptFrame 一致），「先 agent 再 map_agent」不再被误杀；失败即停语义不变。
2. **返回值带身份**：`map_agent` 成功返回由 `[值, …]` 改为结果对象列表（`callId`／`callSeq`／`agent`／`key`／`label`／`value`，仍按输入顺序；`callSeq` 是整场 execution 连续序号，不是组内从 1 重数），脚本用 `drafts[i]["value"]` 取正文、要认人时用 `callId`／`callSeq`。不引入 `strict`／跨版本复用。

## 动了什么

- 代码：`internal/runengine/flow_v2_driver.go`（组帧校验）、`internal/flowhost/runtime.go`（返回值组装）+ 对应单测；doc/92 §8 修订同批。
- 提交：修复入 commit `5848add`（doc/92/93 施工线入库）。

## 验收

`go test ./internal/flowhost ./internal/runengine` 绿（含「先 agent 再 map_agent」seq 断言与 callSeq 断言）；`flowhost` 单独复跑 ok。活体旁证：主库 `tako.flow_agent_calls` 可见 2026-11-28 的 map 组 call_seq 2–5（seq 1 为规划 agent，即本修复的目标形态）。施工包 §8 要求的独立取证文件未单独留档（未做项，见 build.md 头）。

## 关联真源

- 现行方案：[doc/92](../../92-动态工作流Flow-项目进程与用户触发恢复.md) 第 8 节（2026-11-28 修订）
- 前置：[doc/90](../../90-动态工作流Flow-执行引擎与脚本版本.md)（已取代，Starlark 实验数字只作历史证据）
