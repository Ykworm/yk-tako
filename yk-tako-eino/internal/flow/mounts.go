package flow

// mounts.go — 普通 run 的 Flow 工具与短目录挂载决策（拆包第 1 拆从 runengine 的
// profile.go 迁入，doc/92 §5.1）：函数体逐字未动，接收者从 *Server 改 *Handlers；
// core 的 assembleRun 经注入钩子（AttachFlowMounts）调用。

import (
	"context"
	"fmt"
	"net/http"
	"strings"

	"yk-tako-eino/internal/runengine"
)

// flowCatalogGoalMax 是短目录里单个目标保留的字数（完整目标仍可用 read_flow 读到）。
const flowCatalogGoalMax = 80

// flowCatalogMax 是短目录条数上限：用户只说「什么情况」时给最近的几条做入口，
// 不把整段历史塞进 Instruction（更老的 Flow 仍可 read_flow(flowId)）。
const flowCatalogMax = 8

// flowCatalogGeneral 是本会话有 Flow（不一定 waiting）时的通用指引（doc/92 §2 第 2/7 条）。
// 成功态最容易出的错是「只看 content/ 里的中间笔记就判没完成」——这里点名禁止。
// 恢复指引接在它后面（第 6 节 B），两段并存。
const flowCatalogGeneral = "用户问进度、结果或「什么情况」时，先用 read_flow(flowId) 读现场；成功态以 status、resultPath 与已发布文件为准，不要只凭 content 里的中间笔记（如 research_note.md）判断未完成。需要正文时对 resultPath 或发布路径 read_file。"

// flowRecoveryInstruction 是 waiting_user 接手指引（沿用原装配语义：先读现场、再解释、
// 再用 ask_user 问方向；用户回答前不动手；start_flow 的 recoveryOf 必填）。
const flowRecoveryInstruction = "当前会话有等待处理的 Flow。先用 read_flow 读取现场（失败调用、错误、已有产物），然后先向用户解释哪里出了问题，再用 ask_user 问下一步方向——给 2–4 个选项（例如：修好后用 start_flow(recoveryOf=旧FlowId) 重开新 Flow／转成会话 Task 在本会话做完／建议放弃），用户也可以自由写。用户回答前不要动手改任何东西。start_flow 的 recoveryOf 必填。"

// flowCatalogRow 是短目录的一行（轻量查询，不碰 final_result 全文）。
type flowCatalogRow struct {
	ID              string `gorm:"column:id"`
	Status          string `gorm:"column:status"`
	Goal            string `gorm:"column:goal"`
	ResultPath      string `gorm:"column:result_path"`
	FinalResultPath string `gorm:"column:final_result_path"`
}

// assembleFlowMounts 决定本会话挂哪些 Flow 工具并拼指引（doc/92 §5.1）：
//   - 任意未删 Flow（不限状态）→ read_flow + 短目录 + 成功态／通用指引；
//   - waiting_user 计数 > 0 → 另挂 start_flow，并在通用指引后追加恢复指引。
//
// 查询失败 → failAssemble(500)，不静默少挂工具（少挂会让模型以为「本会话没有 Flow」）。
func (s *Handlers) AssembleFlowMounts(ctx context.Context, p runengine.Principal, sourceSessionID runengine.SessionID) (runengine.FlowMounts, *runengine.AssembleError) {
	mounts := runengine.FlowMounts{}
	if sourceSessionID == "" || runengine.SqliteDB(s.store.db) {
		return mounts, nil
	}
	var rows []flowCatalogRow
	if err := s.store.db.WithContext(ctx).Raw(
		`SELECT id,status,goal,result_path,final_result_path FROM flow_runs
		 WHERE tenant_id=? AND user_id=? AND source_session_id=? AND deleted_at IS NULL
		 ORDER BY created_at DESC,id DESC LIMIT ?`,
		p.TenantID, p.UserID, sourceSessionID, flowCatalogMax).Scan(&rows).Error; err != nil {
		return mounts, runengine.FailAssemble(http.StatusInternalServerError, runengine.CodeInternal, "服务暂时不可用，请再试一次", err)
	}
	if len(rows) == 0 {
		return mounts, nil
	}
	mounts.ReadFlow = true
	mounts.Instruction = renderFlowCatalog(rows)
	var waiting int64
	if err := s.store.db.WithContext(ctx).Model(&FlowRun{}).
		Where("tenant_id=? AND user_id=? AND source_session_id=? AND status=? AND deleted_at IS NULL",
			p.TenantID, p.UserID, sourceSessionID, flowStatusWaitingUser).
		Count(&waiting).Error; err != nil {
		return mounts, runengine.FailAssemble(http.StatusInternalServerError, runengine.CodeInternal, "服务暂时不可用，请再试一次", err)
	}
	if waiting > 0 {
		mounts.StartFlow = true
		mounts.Instruction += "\n\n" + flowRecoveryInstruction
	}
	return mounts, nil
}

// renderFlowCatalog 拼「本会话有 Flow。目录（最多 8 条）：」那段（施工包 §6 A 的原句结构）。
// resultPath 先取已发布路径；发布未成时退回本执行的最终结果路径（read_file 仍可读）。
func renderFlowCatalog(rows []flowCatalogRow) string {
	var b strings.Builder
	b.WriteString("\n\n本会话有 Flow。目录（最多 8 条）：\n")
	for _, r := range rows {
		resultPath := r.ResultPath
		if resultPath == "" {
			resultPath = r.FinalResultPath
		}
		fmt.Fprintf(&b, "- %s %s %s resultPath=%s\n", r.ID, r.Status, runengine.ClipRunes(strings.ReplaceAll(r.Goal, "\n", " "), flowCatalogGoalMax), resultPath)
	}
	b.WriteString(flowCatalogGeneral)
	return b.String()
}

