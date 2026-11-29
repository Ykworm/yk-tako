# 92 · Flow 项目进程与用户触发恢复（施工留档）

> 性质：施工留档结论提炼；施工包原样见同目录 [build.md](build.md)，执行期交接见 [handoff.md](handoff.md)。
> 状态：✅ 已落地收口（2026-11-27）；现行真源 [doc/92](../../92-动态工作流Flow-项目进程与用户触发恢复.md)。

## 问题

Flow v1（doc/90 Starlark 实验线、doc/91 独立引擎线）的执行与恢复不可信：失败后语义靠引擎内 continue/恢复规划器硬凑，Driver down 的现场没人清，用户不知道 Flow 死了还是在跑。不做的后果是每场失败 Flow 都要人肉翻 PG 和日志判断「现在到底停在哪」。

## 完成线与做法

一个 Flow 一个 Driver 只跑脚本路径：Driver 起脚本宿主和若干子代理进程，子代理与 Driver 用 PG 黑板传结果、生命周期只信 `wait()` 与进程组；面板读 PG。任一调用失败先收尾在途兄弟、后续调用不再启动，supervisor 清扫确认进程组空后写 `waiting_user`，**不自动重试**——人回父会话由主 Agent 决定（看板 Task / `start_flow(recoveryOf)` / 面板放弃）。状态机单写者（Flow 级 `waiting_user/succeeded/stopped` 只由 supervisor 写）；停止与放弃拆两个显式意图。

## 动了什么

- 代码：`internal/runengine/flow_v2_*.go`、`internal/flowhost/`、`cmd/yktako/{main,flow_runtime}.go`、`flow_{api,tools,store,types}.go`、`tasktools.go`、`workspace_publish.go`。
- 验收脚本：`scripts/acceptance/flow_*_live.sh`；契约面 `scripts/acceptance/expected.json` 用例 87–98。

## 验收

macOS 全量通过：契约 626/0/5、真实模型抽验 37/0、崩溃 203、双副本 55、沙箱 32、通知 72、生命周期 66。curl 实测取证见 [evidence/flow-v2-contract-curl-evidence.txt](evidence/flow-v2-contract-curl-evidence.txt)。Linux 仅交叉编译，专用单测与真机 cgroup 活体未跑（未做项，见 build.md 头）。

## 关联真源

- 现行方案：[doc/92](../../92-动态工作流Flow-项目进程与用户触发恢复.md)
- 通知层：[doc/93](../../93-Flow通知中心-等待与终态的应用内通知.md)；联网 HITL：[doc/95](../../95-Flow联网HITL与输出约束.md)；收尾可见性：[doc/98](../../98-Flow收尾超时与结果可见性.md)
- 人读版验收字节：[doc/19-v6/19v6-04](../../19-v6/19v6-04-验收-curl.md) §2026-11-27
