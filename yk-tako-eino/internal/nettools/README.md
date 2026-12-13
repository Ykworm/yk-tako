# internal/nettools

联网工具域：`web_search` / `web_fetch` / `tool_search` / `read_pdf_text`。

## 边界

- 只 import `runengine`。
- 类型与常量词汇留内核 `nettools_types.go`（flow / 契约快闸入边）。
- 调用方标记（`caller_stamp.go`）留内核（worker / agents / journal 入边）。
- **`search_history`（`search.go`）有意留内核**：同会话历史查找，深耦 `*Store` + `noteBox`（同 fileops）。
- 落盘助手 `SpillNote` / `SearchRunlog` SQL 留内核。

## 注入点

见 `runengine/nettools_ports.go`。组合根 `app/nettools.go` 装配；`nettools_link_test.go` 直接装域。
