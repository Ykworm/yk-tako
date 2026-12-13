// 本文件：MCP 域（internal/mcp）在组合根这一侧的装配。
package app

import (
	"context"

	"github.com/cloudwego/eino/adk"

	"yk-tako-eino/internal/mcp"
	"yk-tako-eino/internal/runengine"
)

func init() {
	wireMCPFuncs()
}

func wireMCPFuncs() {
	runengine.ConnectMcpServerAt = mcp.ConnectServer
	runengine.LoadMcpConfigAt = mcp.LoadConfig
	runengine.ParseMcpConfigAt = mcp.ParseConfig
	runengine.SortedServerNamesAt = mcp.SortedServerNames
	runengine.McpToolNameAt = mcp.ToolName
	runengine.McpFenceRootAt = mcp.FenceRoot
	runengine.NewMcpToolHandlerAt = mcp.NewToolHandler
	runengine.AttachMCP = WireMCP
}

// WireMCP 装配 MCP 注入点（init 已装；给测试重绑用）。
func WireMCP(store *runengine.Store, srv *runengine.Server) {
	_ = store
	_ = srv
	wireMCPFuncs()
}

// 编译期核对注入签名与域导出逐字同型。
var (
	_ func(context.Context, string, runengine.McpServerConfig, string) (*runengine.McpServerConn, error) = mcp.ConnectServer
	_ func(string) (runengine.McpConfig, error)                                                          = mcp.LoadConfig
	_ func([]byte) (runengine.McpConfig, error)                                                          = mcp.ParseConfig
	_ func(runengine.McpConfig) []string                                                                 = mcp.SortedServerNames
	_ func(string, string) string                                                                        = mcp.ToolName
	_ func(bool, string) string                                                                          = mcp.FenceRoot
	_ func(string) adk.ChatModelAgentMiddleware                                                          = mcp.NewToolHandler
)
