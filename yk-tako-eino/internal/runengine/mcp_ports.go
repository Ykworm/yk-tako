// 本文件：MCP 域（internal/mcp）的注入点。
//
// 内核不 import 域：连接 / 配置加载 / 工具中间件经这里的包级变量接进来
// （nil = 未装配）。组合根 internal/app/mcp.go 装配。
//
// 类型词汇（McpConfig / McpServerConfig / McpServerConn）与 Server 缓存方法留内核
// （product_store / profile / Server 字段入边重，同 AgentSpec）。
package runengine

import (
	"context"
	"errors"
	"log"

	"github.com/cloudwego/eino/adk"
	"github.com/gin-gonic/gin"
)

var errMCPNotWired = errors.New("MCP 域未装配")

// ConnectMcpServerAt 拉起子进程 → 握手 → GetTools。nil = 未装配。
var ConnectMcpServerAt func(ctx context.Context, name string, sc McpServerConfig, root string) (*McpServerConn, error)

// LoadMcpConfigAt 读 mcp.json。文件不存在 = 空配置、无错误。
var LoadMcpConfigAt func(path string) (McpConfig, error)

// ParseMcpConfigAt 解析 mcp.json 字节（未知键拒载）。
var ParseMcpConfigAt func(raw []byte) (McpConfig, error)

// SortedServerNamesAt 把 map 键定序。
var SortedServerNamesAt func(cfg McpConfig) []string

// McpToolNameAt 是暴露名的唯一拼装点：mcp__<短名>__<工具名>。
var McpToolNameAt func(server, tool string) string

// McpFenceRootAt 决定围栏根：custom=true → tenantRoot；否则空（不围栏）。
var McpFenceRootAt func(custom bool, tenantRoot string) string

// NewMcpToolHandlerAt 造 MCP 工具入池中间件（worker 链里排在 agentSpec 之前）。
var NewMcpToolHandlerAt func(confPath string) adk.ChatModelAgentMiddleware

// McpRouteRegistrar 是 MCP 诊断 HTTP 的注册口。
type McpRouteRegistrar interface {
	RegisterServers(r gin.IRouter, authn, sys gin.HandlerFunc)
	RegisterStatus(g gin.IRouter, admin gin.HandlerFunc)
}

// McpRoutes 由组合根赋成 mcp.API；nil = 诊断条仍走 Server 方法（未接线）。
var McpRoutes McpRouteRegistrar

// AttachMCP 由组合根赋成 WireMCP。
var AttachMCP func(store *Store, srv *Server)

// ── 薄封装：内核内旧名零改动 ─────────────────────────────────────────────

func connectMcpServer(ctx context.Context, name string, sc McpServerConfig, root string) (*McpServerConn, error) {
	if ConnectMcpServerAt == nil {
		return nil, errMCPNotWired
	}
	return ConnectMcpServerAt(ctx, name, sc, root)
}

func loadMcpConfig(path string) (McpConfig, error) {
	if LoadMcpConfigAt == nil {
		return McpConfig{}, errMCPNotWired
	}
	return LoadMcpConfigAt(path)
}

func parseMcpConfig(raw []byte) (McpConfig, error) {
	if ParseMcpConfigAt == nil {
		return McpConfig{}, errMCPNotWired
	}
	return ParseMcpConfigAt(raw)
}

func sortedServerNames(cfg McpConfig) []string {
	if SortedServerNamesAt == nil {
		return nil
	}
	return SortedServerNamesAt(cfg)
}

func mcpToolName(server, tool string) string {
	if McpToolNameAt == nil {
		return "mcp__" + server + "__" + tool
	}
	return McpToolNameAt(server, tool)
}

func mcpFenceRoot(srv mergedServer, tenantRoot string) string {
	if McpFenceRootAt == nil {
		if srv.custom {
			return tenantRoot
		}
		return ""
	}
	return McpFenceRootAt(srv.custom, tenantRoot)
}

func newMcpToolHandler(confPath string) adk.ChatModelAgentMiddleware {
	if NewMcpToolHandlerAt == nil {
		log.Printf("mcp: 域未装配，本场 run 无 MCP 工具")
		return &adk.BaseChatModelAgentMiddleware{}
	}
	return NewMcpToolHandlerAt(confPath)
}
