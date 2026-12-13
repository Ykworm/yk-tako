# internal/mcp

MCP 域：stdio server 连接、mcp.json 配置面、工具入池中间件。

## 边界

- 只 import `runengine`（经导出符号与注入点）。
- 不 import 同层域；围栏经 `runengine.SandboxWrap` / `CommandInsideRoot`。
- 类型词汇 `McpConfig` / `McpServerConfig` / `McpServerConn` 留内核（product_store / profile / Server 字段入边）。
- `ensureMcpConn` / `getMcpServers` / `getMcpStatus` 留内核薄方法（持 Server 缓存字段）。
- `connectRunMCP` / `mergeServers` / `materializeServers` 留 `profile.go`（编排装配）。

## 注入点

见 `runengine/mcp_ports.go`：`ConnectMcpServerAt` · `LoadMcpConfigAt` · `ParseMcpConfigAt` ·
`SortedServerNamesAt` · `McpToolNameAt` · `McpFenceRootAt` · `NewMcpToolHandlerAt`。
组合根 `app/mcp.go` 装配；`mcp_link_test.go` 直接装域（不 import app）。
