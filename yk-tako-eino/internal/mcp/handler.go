package mcp

import (
	"context"
	"log"

	"github.com/cloudwego/eino/adk"

	"yk-tako-eino/internal/runengine"
)

// ToolHandler 把 MCP 工具接进 run（A3，doc/33 §4.2/§5）：BeforeAgent 在 run 起手扫
// mcp.json → 逐 server 拉起 + 握手 + GetTools → 以 mcp__短名__工具名 append 进 runCtx.Tools。
// 排在 agentSpecHandler 之前 = 子代理的入口快照 base 已含 MCP 工具 → 四态继承/排除零新增生效。
// runCtx.Tools 每 run 从冻结基座克隆、每 run 重建进声明面与执行面（agents.go 头注），append 不跨 run 累积。
type ToolHandler struct {
	*adk.BaseChatModelAgentMiddleware
	ConfPath string
	// Connect 可注入替身，单测不真拉子进程；生产 = ConnectServer。
	Connect func(ctx context.Context, name string, sc runengine.McpServerConfig, root string) (*runengine.McpServerConn, error)
	// FenceRoot 是围栏根（空 = 不围栏）。这条路径读的是**系统** mcp.json（平台自己配的）→ 不围栏；
	// 租户自己配的 MCP 走 profile.go 的 connectRunMCP，围栏根 = 该租户的存储根。
	FenceRoot string
}

// NewToolHandler 造 MCP 工具入池中间件（worker 链样板）。
func NewToolHandler(confPath string) adk.ChatModelAgentMiddleware {
	return &ToolHandler{
		BaseChatModelAgentMiddleware: &adk.BaseChatModelAgentMiddleware{},
		ConfPath:                     confPath,
	}
}

func (h *ToolHandler) BeforeAgent(ctx context.Context, runCtx *adk.ChatModelAgentContext) (context.Context, *adk.ChatModelAgentContext, error) {
	// 租户 run 在抢闸前已经连过 MCP，工具在 profile 里。这里再连一次会多出一份进程。
	if runengine.ProfileFrom(ctx) != nil {
		return ctx, runCtx, nil
	}
	cfg, err := LoadConfig(h.ConfPath)
	if err != nil {
		// 配置拒载不当致命：本场 run 照跑、只是没有 MCP 工具（与「server 起不来降级」同一立场）。
		log.Printf("mcp: 配置拒载，本场 run 无 MCP 工具: %v", err)
		return ctx, runCtx, nil
	}
	if len(cfg.McpServers) == 0 {
		return ctx, runCtx, nil
	}
	connect := h.Connect
	if connect == nil {
		connect = ConnectServer
	}
	var conns []*runengine.McpServerConn
	for _, name := range SortedServerNames(cfg) {
		conn, err := connect(ctx, name, cfg.McpServers[name], h.FenceRoot)
		if err != nil {
			// 外围故障不当致命（doc/33 §5）：记观测行、该 server 工具不进本轮池、run 照常走。
			log.Printf("mcp: server %s 启动失败: %v", name, err)
			continue
		}
		conns = append(conns, conn)
		log.Printf("mcp: connected %s tools=%d", name, len(conn.ToolNames))
	}
	if len(conns) == 0 {
		return ctx, runCtx, nil
	}
	for _, conn := range conns {
		for _, t := range conn.Tools {
			// 与一手工具同一条语义：调用失败转错误文本回注模型（tools.go wrapToolErrors 的机制说明），
			// server 崩了/参数错了不炸 run。
			runCtx.Tools = append(runCtx.Tools, runengine.WrapToolErrors(t))
		}
	}
	// 收尾挂 run ctx（doc/33 §5「run 到终态杀」）：Worker.Run 无条件 defer cancelRun（worker.go），
	// complete/error/stopped 三出口都触发 ctx.Done——watcher 关全部会话，一处覆盖全部出口，
	// 不押注 AfterAgent（error/停止出口不保证走到它）。
	go func() {
		<-ctx.Done()
		for _, conn := range conns {
			_ = conn.Session.Close()
		}
	}()
	return ctx, runCtx, nil
}
