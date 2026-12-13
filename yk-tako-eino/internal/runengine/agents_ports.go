// 本文件：子代理域（internal/agents）的注入点。
//
// 内核不 import 域：装载 handler / 档案列表 / 清扫过期判据经这里的包级变量接进来
// （nil = 未装配）。组合根 internal/app/agents.go 装配。
//
// 规格类型、池解析、模型表留在 agent_spec.go（product_store / agent_task_* / worker 共用）。
package runengine

import (
	"context"
	"time"

	"github.com/cloudwego/eino/adk"
	"github.com/cloudwego/eino/components/model"
)

// NewAgentSpecHandlerAt 由组合根赋成 agents.NewHandler 的适配闭包。
// NewWorker 调 newAgentSpecHandler → 委托这里；nil 时不挂委派（测试未接线）。
var NewAgentSpecHandlerAt func(
	dir string,
	store *Store,
	workspace string,
	m model.BaseChatModel,
	mainRef string,
	mainTranslate Translator,
	r ModelResolver,
	sem chan struct{},
	returnCap int,
	counter TokenCounter,
	window, limit int,
	summarize func(context.Context, string) (string, error),
	fileEffects map[string]string,
	archiveTTL time.Duration,
) adk.ChatModelAgentMiddleware

func newAgentSpecHandler(
	dir string,
	store *Store,
	workspace string,
	m model.BaseChatModel,
	mainRef string,
	mainTranslate Translator,
	r ModelResolver,
	sem chan struct{},
	returnCap int,
	counter TokenCounter,
	window, limit int,
	summarize func(context.Context, string) (string, error),
	fileEffects map[string]string,
	archiveTTL time.Duration,
) adk.ChatModelAgentMiddleware {
	if NewAgentSpecHandlerAt == nil {
		return &adk.BaseChatModelAgentMiddleware{}
	}
	return NewAgentSpecHandlerAt(dir, store, workspace, m, mainRef, mainTranslate, r, sem, returnCap,
		counter, window, limit, summarize, fileEffects, archiveTTL)
}

// SubagentListItem 是 GET /api/sessions/:id/subagents 的一行。
type SubagentListItem struct {
	SaID       string `json:"saId"`
	AgentName  string `json:"agentName"`
	Status     string `json:"status"`
	CreatedAt  string `json:"createdAt"`
	FinishedAt string `json:"finishedAt,omitempty"`
}

// ListSubagentWiresAt 扫档案目录。nil = 返回空列表。
var ListSubagentWiresAt func(dir string) ([]SubagentListItem, error)

func listSubagentWires(dir string) ([]SubagentListItem, error) {
	if ListSubagentWiresAt == nil {
		return []SubagentListItem{}, nil
	}
	return ListSubagentWiresAt(dir)
}

// SubagentWireExpiredAt 判断一份档案是否过期（清扫器用）。nil = 不过期。
var SubagentWireExpiredAt func(path string, ttl time.Duration, now time.Time) (bool, error)

func subagentWireExpired(path string, ttl time.Duration, now time.Time) (bool, error) {
	if SubagentWireExpiredAt == nil {
		return false, nil
	}
	return SubagentWireExpiredAt(path, ttl, now)
}

// AttachAgents 由组合根赋成 WireAgents；内核包内测试在造完 *Server 后可调。
var AttachAgents func(store *Store, srv *Server)
