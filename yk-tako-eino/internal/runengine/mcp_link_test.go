// package runengine_test：MCP 域接线（不 import app——app/memory init 会改记忆 schema）。
package runengine_test

import (
	"yk-tako-eino/internal/mcp"
	"yk-tako-eino/internal/runengine"
)

func init() {
	runengine.ConnectMcpServerAt = mcp.ConnectServer
	runengine.LoadMcpConfigAt = mcp.LoadConfig
	runengine.ParseMcpConfigAt = mcp.ParseConfig
	runengine.SortedServerNamesAt = mcp.SortedServerNames
	runengine.McpToolNameAt = mcp.ToolName
	runengine.McpFenceRootAt = mcp.FenceRoot
	runengine.NewMcpToolHandlerAt = mcp.NewToolHandler
}
