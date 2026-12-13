// agents_exports.go 是子代理域要用的内核导出（结构重组第 6 步）。
package runengine

import (
	"context"

	"github.com/cloudwego/eino/adk"
	"github.com/cloudwego/eino/components/tool"
)

// AgentMaxIterations 是单次 run 的模型调用上限（主代理与子代理共用）。
const AgentMaxIterations = agentMaxIterations

// FoldChainErrorMark 是子代理折叠 handler 给错误加的前缀。
const FoldChainErrorMark = foldChainErrorMark

// ToolSearchToolName 是 tool_search 保留名。
const ToolSearchToolName = toolSearchToolName

// AgentNameRuleMessage 是助手名形状不合法时的文案。
const AgentNameRuleMessage = agentNameRuleMessage

// ErrBadAgentName 是「名字形状不合法」的哨兵。
var ErrBadAgentName = errBadAgentName

// DropMemoryAndSearchTools 从工具列表剔掉 memory / search_memory。
func DropMemoryAndSearchTools(ctx context.Context, tools []tool.BaseTool) []tool.BaseTool {
	return dropMemoryAndSearchTools(ctx, tools)
}

// DropSkillTools 经注入点剔技能四工具（未装配 = 原样返回）。
func DropSkillTools(ctx context.Context, tools []tool.BaseTool) []tool.BaseTool {
	return dropSkillTools(ctx, tools)
}

// NewSkillBox / WithSkillBox 是技能根盒子（委派前给子代理空盒）。
func NewSkillBox() SkillBox                                        { return newSkillBox() }
func WithSkillBox(ctx context.Context, b SkillBox) context.Context { return withSkillBox(ctx, b) }

// SkillBoxFrom 取 ctx 里的技能根盒子。
func SkillBoxFrom(ctx context.Context) SkillBox { return skillBoxFrom(ctx) }

// SpecWantsToolSearch 报告规格是否显式要 tool_search。
func SpecWantsToolSearch(spec AgentSpec) bool { return specWantsToolSearch(spec) }

// ParseAgentSpec 解析一条 *.md 规格（product_api 导入用）。
func ParseAgentSpec(raw []byte) (AgentSpec, error) { return parseAgentSpec(raw) }

// NewAgentModelTable 建本 run 的 agent→模型身份表（root 条目预置）。
func NewAgentModelTable(rootRef string, rootTranslate Translator) *agentModelTable {
	return newAgentModelTable(rootRef, rootTranslate)
}

// WithAgentModelTable 把身份表写进 ctx。
func WithAgentModelTable(ctx context.Context, t *agentModelTable) context.Context {
	return withAgentModelTable(ctx, t)
}

// AgentModelTableFrom 取本 run 的 agent→模型身份表。
func AgentModelTableFrom(ctx context.Context) *agentModelTable { return agentModelTableFrom(ctx) }

// AgentModelLookupStrict 按调用方名取生效 ref，查不到不回落（联网工具严格读）。
func AgentModelLookupStrict(ctx context.Context, agent string) (string, bool) {
	t := agentModelTableFrom(ctx)
	if t == nil {
		return "", false
	}
	return t.lookupStrict(agent)
}

// WithJournalTarget 把账本目标写进 ctx（档案 metadata 的 run_id 用）。
func WithJournalTarget(ctx context.Context, t JournalTarget) context.Context {
	return withJournalTarget(ctx, t)
}

// SetAgentModel 往表里写一条（子代理装载成功时）。
func (t *agentModelTable) Set(name string, e AgentModelEntry) {
	if t == nil {
		return
	}
	t.set(name, e)
}

// ModelRefFor 取某 agent 的生效 ref（档案 metadata 用）。
func (t *agentModelTable) ModelRefFor(agent string) string {
	if t == nil {
		return ""
	}
	return t.entryFor(agent).Ref
}

// SessionDir 从租户根推会话目录。
func SessionDir(root, tenantID string, sessionID SessionID) (string, error) {
	return sessionDir(root, tenantID, sessionID)
}

// RenderRunNotes 渲染本场笔记快照段。
func RenderRunNotes(ctx context.Context, store *Store, workspace string) (string, error) {
	return renderRunNotes(ctx, store, workspace)
}

// TrySubagentSlot / ReleaseSubagentSlot 是租户子代理并发槽。
func (s *Store) TrySubagentSlot(ctx context.Context) (bool, error) { return s.trySubagentSlot(ctx) }
func (s *Store) ReleaseSubagentSlot(ctx context.Context)           { s.releaseSubagentSlot(ctx) }

// StoreHasRedis 报告这套库是否挂了 Redis。
func (s *Store) StoreHasRedis() bool { return s != nil && s.rdb != nil }

// NewCallerStampMiddleware 造调用方身份标记 handler。
func NewCallerStampMiddleware(name string) adk.ChatModelAgentMiddleware {
	return &callerStampMiddleware{BaseChatModelAgentMiddleware: &adk.BaseChatModelAgentMiddleware{}, name: name}
}

// NewToolSearchHandler 造工具目录分级 handler。
func NewToolSearchHandler() adk.ChatModelAgentMiddleware { return newToolSearchHandler() }

// NewAgentFoldHandler 造子代理折叠链 handler。
func NewAgentFoldHandler(name string, counter TokenCounter, window, limit int,
	summarize func(context.Context, string) (string, error), fileEffects map[string]string) adk.ChatModelAgentMiddleware {
	return newAgentFoldHandler(name, counter, window, limit, summarize, fileEffects)
}
