package runengine

// orch_assemble.go — Task 执行装配留内核（connectRunMCP / resolveToolPool / 笔记）。
// 域调度器经 AttachTaskScheduler 注入 assembleTask = Orchestration.assembleAgentTaskRun。

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"

	"github.com/cloudwego/eino/components/tool"
)

var agentTaskNoTools = map[string]bool{
	"delegate_task": true, "create_orchestration": true, "create_successor_orchestration": true,
	"enter_plan_mode": true, "submit_plan": true,
	"revise_orchestration": true, "continue_orchestration": true,
	"wait_task": true,
}
const taskExecutorPrompt = `你是一场持久任务的执行者：你的首条输入里有目标、上游结果与执行约定。
完成约定的工作、把产物写进项目根之后，调用 submit_task_result 提交交接摘要，然后结束本轮。
不要把工具回执当作已经成功交付：结果由程序对账裁决，成功与否以任务状态为准。`
func (orch *Orchestration) agentTaskExecutorBase(ctx context.Context, mcpTools []tool.BaseTool) []tool.BaseTool {
	w := orch.worker
	if w == nil {
		return append([]tool.BaseTool(nil), mcpTools...)
	}
	base := make([]tool.BaseTool, 0, len(w.tools)+len(mcpTools))
	for _, t := range w.tools {
		info, err := t.Info(ctx)
		if err != nil {
			base = append(base, t) // 拿不到名的原样保留：与既有 drop helper 同一取舍
			continue
		}
		if agentTaskNoTools[info.Name] {
			continue
		}
		base = append(base, t)
	}
	base = dropMemoryAndSearchTools(ctx, base)
	base = dropSkillTools(ctx, base)
	base = append(base, mcpTools...)
	return base
}

// agentTaskSubmitTool 是执行者专属的交付工具，装配时追加在规格过滤**之后**：
// 带 tools: 白名单的规格（coder 就是）只能拿到白名单里写过的工具，把 submit 放在基座里
// 会被 resolveToolPool 裁掉——执行者于是永远交不出结果（result_not_submitted）。
// 与池内工具同款包错误：提交被拒（如验证未过）要回注「错误：…」让执行者返工，
// 裸 append 会让 ToolsNode 把拒绝当 NodeRunError 直接打挂整场 run。
func (orch *Orchestration) agentTaskSubmitTool() tool.BaseTool {
	if NewSubmitTaskResultToolAt == nil {
		log.Printf("task executor: submit_task_result 未装配")
		return nil
	}
	st, err := NewSubmitTaskResultToolAt(orch.store)
	if err != nil {
		log.Printf("task executor: submit_task_result 装配失败: %v", err)
		return nil
	}
	return WrapToolErrors(st)
}

// agentTaskRow 按 id 读 Task 与它的组（内部路径：领取/恢复前刚做过可见性判定，这里不再 JOIN 权限）。
func (orch *Orchestration) AssembleAgentTaskRun(ctx context.Context, p principal, taskID string) (*RunProfile, *assembleError) {
	if orch.worker == nil || orch.worker.models == nil {
		return nil, FailAssemble(http.StatusConflict, codeModelUnavailable, "这个工作区的模型还不可用", errors.New("tenant models not configured"))
	}
	rev := orch.store.reverse()
	if rev == nil {
		return nil, FailAssemble(http.StatusInternalServerError, codeInternal, "服务暂时不可用，请再试一次", errors.New("orch reverse not bound"))
	}
	t, o, err := rev.AgentTaskRow(ctx, taskID)
	if err != nil {
		return nil, FailAssemble(http.StatusInternalServerError, codeInternal, "服务暂时不可用，请再试一次", err)
	}
	cfg, raw, err := orch.store.RuntimeConfigRecord(ctx, p.TenantID)
	if err != nil {
		return nil, FailAssemble(http.StatusInternalServerError, codeInternal, "服务暂时不可用，请再试一次", err)
	}
	secrets, err := UnsealSecretMap(cfg.Secrets)
	if err != nil {
		log.Printf("task assemble unseal tenant=%s: %v", p.TenantID, err)
		return nil, FailAssemble(http.StatusInternalServerError, codeInternal, "服务暂时不可用，请再试一次", err)
	}
	// 执行者规格重解析（§6.3 第 1 条）：找不到 = 规格在创建后被删，执行无从谈起。
	var spec AgentSpec
	found := false
	specs, err := orch.store.EffectiveSubagentSpecs(ctx, p.TenantID, p.UserID)
	if err != nil {
		return nil, FailAssemble(http.StatusInternalServerError, codeInternal, "服务暂时不可用，请再试一次", err)
	}
	for _, sp := range specs {
		if sp.Name == t.AgentName {
			spec, found = sp, true
			break
		}
	}
	if !found {
		return nil, FailAssemble(http.StatusInternalServerError, codeInternal, "服务暂时不可用，请再试一次",
			fmt.Errorf("task %s: 执行者规格 %q 不存在", t.ID, t.AgentName))
	}
	// 模型三落：Task 的显式 ref → 来源会话 mAgent 的 ref → 租户默认。
	ref := strings.TrimSpace(t.ModelRef)
	if ref == "" || IsInheritRef(ref) {
		sourceRef := ""
		var sess struct {
			AgentID string `gorm:"column:agent_id"`
		}
		if err := orch.store.db.WithContext(ctx).Raw(
			`SELECT COALESCE(agent_id, '') AS agent_id FROM sessions WHERE id = ?`, o.SourceSessionID).Scan(&sess).Error; err != nil {
			return nil, FailAssemble(http.StatusInternalServerError, codeInternal, "服务暂时不可用，请再试一次", err)
		}
		if sess.AgentID != "" {
			if row, aerr := orch.store.ResolveRunAgent(ctx, p.TenantID, p.UserID, sess.AgentID); aerr == nil {
				sourceRef = row.ModelRef
			}
		}
		ref = sourceRef
	}
	// 任务显式要的 ref 与来源会话助手的 ref 照旧优先；都没有时才是「没人指定模型」，
	// 那时用户自己填的 agent 格接管（doc/109 M5）。
	built, _, err := orch.worker.models.ResolveAgent(ctx, p.TenantID, p.UserID, ref, cfg.ModelRef, raw, secrets)
	if err != nil {
		log.Printf("task assemble model tenant=%s ref=%s: %v", p.TenantID, ref, err)
		return nil, FailAssemble(http.StatusConflict, codeModelUnavailable, "这个工作区的模型还不可用", err)
	}
	conns, mcpTools, aerr := orch.server.connectRunMCP(ctx, p, cfg, secrets)
	if aerr != nil {
		closeMCP(conns)
		return nil, aerr
	}
	pool, terr := ResolveToolPool(ctx, spec, orch.agentTaskExecutorBase(ctx, mcpTools))
	if terr != nil {
		closeMCP(conns)
		return nil, FailAssemble(http.StatusInternalServerError, codeInternal, "服务暂时不可用，请再试一次",
			fmt.Errorf("task %s: 执行者规格 %q 工具解析失败: %w", t.ID, t.AgentName, terr))
	}
	if st := orch.agentTaskSubmitTool(); st != nil {
		pool = append(pool, st)
	}
	instruction := spec.Prompt
	if team := TeamInstructionsSection(orch.store.TeamInstructionsFor(ctx)); team != "" {
		instruction = instruction + "\n\n" + team
	}
	// 笔记快照与子代理同政策（读库失败 = 记忆层不可信不静默 → 装配失败）。
	snap, err := renderRunNotes(ctx, orch.store, orch.worker.workspace)
	if err != nil {
		closeMCP(conns)
		return nil, FailAssemble(http.StatusInternalServerError, codeInternal, "服务暂时不可用，请再试一次",
			fmt.Errorf("task %s: 笔记快照读库失败: %w", t.ID, err))
	}
	if snap != "" {
		instruction = instruction + "\n\n" + snap
	}
	instruction = instruction + "\n\n" + taskExecutorPrompt
	log.Printf("task executor %s: agent=%s ref=%s tools=%d", t.ID, t.AgentName, built.Ref, len(pool))
	_, toolNames := PoolIndex(ctx, pool)
	log.Printf("task executor tools %s: %s", t.AgentName, strings.Join(toolNames, ", "))
	return &RunProfile{
		TenantID:    p.TenantID,
		UserID:      p.UserID,
		ModelRef:    built.Ref,
		Model:       built.Chat,
		Translator:  TranslatorFor(built.Protocol),
		Instruction: instruction,
		Tools:       pool,
		ConfigVer:   ConfigVersion(raw),
		KeyFP:       built.KeyFP,
		Provider:    built.Provider,
		Vision:      built.Vision,
		Resolver: TenantResolver{
			Models: orch.worker.models, TenantID: p.TenantID, UserID: p.UserID, Raw: raw, Secrets: secrets,
		},
		conns: conns,
	}, nil
}

func (orch *Orchestration) assembleAgentTaskRun(ctx context.Context, p principal, taskID string) (*RunProfile, *assembleError) {
	return orch.AssembleAgentTaskRun(ctx, p, taskID)
}
