package runengine

import (
	"io"
	"regexp"

	"github.com/cloudwego/eino/components/tool"
)

// mcp.json 的配置面（doc/33 §3）。决定连哪些 server 全在配置里，引擎零自动选择；
// 文件不存在或 mcpServers 为空 = 引擎行为与无此文件完全一致（无配置即无 MCP）。
// 形状照 Claude Code 惯例：{"mcpServers": {"<短名>": {"command","args","env"}}}。
//
// 类型留内核：product_store / product_api / profile / Server 字段入边重（同 AgentSpec）。
type McpConfig struct {
	McpServers map[string]McpServerConfig `json:"mcpServers"`
}

// McpServerConfig 是一个 stdio server 的拉起参数：command+args 是子进程命令行，env 透传子进程环境。
type McpServerConfig struct {
	Command string            `json:"command"`
	Args    []string          `json:"args"`
	Env     map[string]string `json:"env"`
}

// 短名是 mcp__<短名>__<工具名> 三段式的中段（doc/33 §4.1），收窄字符集保证拼出来的工具名无歧义。
// product_store 校验租户 mcpServers 时直接用。
var mcpServerNameRe = regexp.MustCompile(`^[a-z0-9_-]+$`)

const defaultMcpConfPath = "mcp.json"

// McpServerConn 是一个已握手的 stdio server 连接：session 与按其翻译出的工具绑定同生命周期，
// Conf 留底用于「配置没变就复用连接」的判定。字段导出给 MCP 域构造；内核 Server / profile 同型持有。
type McpServerConn struct {
	Name string
	Conf McpServerConfig
	// Root 是这个连接的围栏根（空 = 没围栏，平台的系统 MCP）。**它必须进缓存键**：
	// 同一份配置在两个租户下要连两次、围栏根不同——复用同一个连接就等于围栏串了。
	Root      string
	Session   io.Closer
	Tools     []tool.BaseTool
	ToolNames []string
}

// mcpConfEqual：同名 server 的配置变了（command/args/env 任一）就换连接。
func mcpConfEqual(a, b McpServerConfig) bool {
	if a.Command != b.Command || len(a.Args) != len(b.Args) || len(b.Env) != len(a.Env) {
		return false
	}
	for i := range a.Args {
		if a.Args[i] != b.Args[i] {
			return false
		}
	}
	for k, v := range a.Env {
		if b.Env[k] != v {
			return false
		}
	}
	return true
}
