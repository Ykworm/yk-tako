> 性质：**施工记录**（施工包原样归档，冻结；只回答「当时怎么施工的」，与 `doc/NN` 冲突以 `doc/NN` 为准）。
> 状态：以同目录 `README.md` 与代码为准；结论提炼见 [README.md](README.md)。
> 结果：✅ 已落地（2026-11-28）：cleanupCtx 在 Wait 后再开、getMedia 可读 runtime/、按 call Replay 不盖业务失败、非法终稿 → result_not_json + final.raw.txt、spill→CallRoot、文件根→content、spill 失败回执诚实文案；`go test`／vet／build 全绿。
> 未做项：无。
> 归档：2026-11-29 自 `tmp/98-Flow收尾超时与结果可见性` 搬入；相对链接已按新位置校正。

---

# 施工包：doc/98 Flow 收尾超时与结果可见性

> 性质：施工材料（不入库）
> 方案真源：doc/98（用户 2026-11-28 开工）
> 完成线：见 doc/98 各节；交付前 `go test ./internal/flowhost ./internal/runengine` + vet + build

## 范围

按 doc/98 落地顺序一次做完：cleanupCtx、getMedia runtime、Replay 范围与勿盖业务失败、非法 JSON+raw、spill→CallRoot + 文件根→content。

## 非目标

见 doc/98；不改 map_agent 失败即停；不抬 256 KiB；不 commit。

## 接缝

| 节 | 文件 |
|---|---|
| 0 | `flow_v2_driver.go` waitCall / completeCall |
| 1 | `server.go` getMedia |
| 2 | `flow_v2_receipt.go` 按 call 重放；`flow_v2_driver.go` completeCall 语义 |
| 3 | `flow_v2_agent.go` 终稿校验与 raw 落盘 |
| 4 | `flow_v2_agent.go` WorkspaceRef / spill；`project_layout.go` 或 spill 特判 CallRoot；文件工具 root |

## 验收

- 单测覆盖：Wait 后才起 cleanup 超时；getMedia runtime 路径；Replay 按 callId；非法 JSON 文案 + raw 文件；Flow spill 进 CallRoot。
- `PATH="$HOME/sdk/go1.27.0/bin:$PATH" go test ./internal/flowhost ./internal/runengine` + vet + `go build ./cmd/yktako`
