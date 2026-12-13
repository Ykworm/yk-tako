// 本文件是持久 Task 与编排组的 HTTP 端点（方案真源 = doc/70 §4；施工包 §4）。
//
// 七个端点的共性：信封照旧 runengine.WriteEnvelope；错误全部经 taskStoreErr 翻成业务码——
// 创建校验失败 117101（原因进 data.reason）、幂等冲突 117102、来源会话/项目/执行者/模型
// 复用 112001/114001/112003/111408，可见性失败一律 404（非本人与不存在同形，不给探测通道）。
// 写面挂 RequireTenantRole("member")（viewer 403 111203，既有中间件行为），读面只挂 authn，
// 再靠 store 层的可见性 JOIN 兜住。resume 端点在 agent_task_runner.go（要复用执行装配）。
package orchestration

import "yk-tako-eino/internal/runengine"

import (
	"context"
	"errors"
	"log"
	"net/http"

	"github.com/gin-gonic/gin"
)

// taskPlanEnv 组创建服务的模型校验闭包：从租户运行时配置现读 raw + secrets，
// ref 校验走 runengine.TenantModels.Resolve（带进程内缓存，领取装配时重复解析不付第二遍钱）。
// 模型面没配（worker.models 为 nil）与模型 ref 解析不了都归 111408（施工包 §4.4）。
func (orch *Orchestration) taskPlanEnv(ctx context.Context, p runengine.Principal) (runengine.PlanEnv, error) {
	if orch.models == nil || orch.models.Models() == nil {
		return runengine.PlanEnv{}, runengine.ErrCreateModel
	}
	cfg, raw, err := orch.core.RuntimeConfigRecord(ctx, p.TenantID)
	if err != nil {
		return runengine.PlanEnv{}, err
	}
	secrets, err := runengine.UnsealSecretMap(cfg.Secrets)
	if err != nil {
		log.Printf("taskPlanEnv unseal tenant=%s: %v", p.TenantID, err)
		return runengine.PlanEnv{}, err
	}
	return runengine.NewPlanEnv(func(ctx context.Context, ref string) error {
		// 计划里的 ref 是显式要的模型——照旧优先，不叠用户级覆盖。
		_, _, err := orch.models.ResolveAgent(ctx, p.TenantID, p.UserID, ref, cfg.ModelRef, raw, secrets)
		return err
	}), nil
}

// taskStoreErr 把 store 层业务错误翻成信封。true = 已写响应；false = 不认识的错，调用方走 internal。
func taskStoreErr(c *gin.Context, err error) bool {
	var pe *planError
	var wce *workspaceConfigError
	var se *successorError
	switch {
	case errors.As(err, &pe):
		runengine.WriteEnvelope(c, http.StatusBadRequest, runengine.CodePlanInvalid, "任务计划不合法", gin.H{"reason": pe.reason})
	case errors.As(err, &wce):
		runengine.WriteEnvelope(c, http.StatusBadRequest, runengine.CodeWorkspaceConfigInvalid, "工作区配置不合法", gin.H{"reason": wce.reason})
	case errors.As(err, &se):
		runengine.WriteEnvelope(c, http.StatusBadRequest, runengine.CodeSuccessorInvalid, "继任方案不合法", gin.H{"reason": se.Reason})
	case errors.Is(err, runengine.ErrPlanConflict):
		runengine.WriteEnvelope(c, http.StatusConflict, runengine.CodePlanConflict, "这个创建键已经用于另一份计划", nil)
	case errors.Is(err, errSuccessorRefused):
		runengine.WriteEnvelope(c, http.StatusConflict, runengine.CodeSuccessorNotAllowed, "这个编排组现在不能创建继任组", nil)
	case errors.Is(err, errHandoffMissing):
		runengine.WriteEnvelope(c, http.StatusNotFound, runengine.CodeHandoffMissing, "找不到这次重规划交接", nil)
	case errors.Is(err, runengine.ErrProjectLayoutUnmigrated):
		runengine.WriteEnvelope(c, http.StatusConflict, runengine.CodeLayoutUnmigrated, "这个项目还需要迁移目录后才能使用", nil)
	case errors.Is(err, runengine.ErrCreateSource):
		runengine.WriteEnvelope(c, http.StatusNotFound, runengine.CodeSessionMissing, "找不到这场会话", nil)
	case errors.Is(err, runengine.ErrCreateWorkspace), errors.Is(err, runengine.ErrWorkspaceNotFound):
		runengine.WriteEnvelope(c, http.StatusNotFound, runengine.CodeWorkspaceMissing, "找不到这个项目", nil)
	case errors.Is(err, runengine.ErrCreateAgent):
		runengine.WriteEnvelope(c, http.StatusNotFound, runengine.CodeAgentMissing, "找不到执行者规格", nil)
	case errors.Is(err, runengine.ErrCreateModel):
		runengine.WriteEnvelope(c, http.StatusConflict, runengine.CodeModelUnavailable, "这个工作区的模型还不可用", nil)
	case errors.Is(err, runengine.ErrAgentTaskNotFound):
		runengine.WriteEnvelope(c, http.StatusNotFound, runengine.CodeTaskMissing, "找不到这件任务", nil)
	case errors.Is(err, runengine.ErrOrchNotFound):
		runengine.WriteEnvelope(c, http.StatusNotFound, runengine.CodeOrchMissing, "找不到这个编排组", nil)
	case errors.Is(err, runengine.ErrTaskNotStoppable):
		runengine.WriteEnvelope(c, http.StatusConflict, runengine.CodeTaskFinished, "这件任务已经结束，不能停止", nil)
	case errors.Is(err, runengine.ErrOrchNotStoppable):
		runengine.WriteEnvelope(c, http.StatusConflict, runengine.CodeOrchFinished, "这个编排组已经结束，不能停止", nil)
	case errors.Is(err, runengine.ErrJobNotFound):
		runengine.WriteEnvelope(c, http.StatusNotFound, runengine.CodeJobMissing, "找不到这条命令", nil)
	case errors.Is(err, runengine.ErrJobNotStoppable):
		runengine.WriteEnvelope(c, http.StatusConflict, runengine.CodeJobNotStoppable, "这条命令正在停止中，不能重复请求", nil)
	case errors.Is(err, runengine.ErrArtifactUnreadable):
		runengine.WriteEnvelope(c, http.StatusConflict, runengine.CodeArtifactInvalid, "结果产物已不可读取", nil)
	case errors.Is(err, runengine.ErrTaskNotRepublishable):
		runengine.WriteEnvelope(c, http.StatusConflict, runengine.CodeTaskNotRepublishable, "这件任务现在不能重新发布", nil)
	case errors.Is(err, runengine.ErrTenantFull):
		runengine.WriteEnvelope(c, http.StatusTooManyRequests, runengine.CodeQuota, "同时在跑的任务已达上限，请稍后再试", nil)
	default:
		return false
	}
	return true
}

// postAgentTask 创建单件 Task（施工包 §4.1）。
//
//	202 {"code":0,"message":"","data":{"taskId":"at_…","orchestrationId":"or_…","status":"ready","currentRunId":""}}
//	400 117101 计划不合法（reason 进 data.reason）；409 117102 幂等键已用于另一份计划
//	404 112001/114001/112003 来源会话/项目/执行者缺失；409 111408 模型不可用
//
// 必填项在这里先判（111002），形状规则（长度、key 词法）归统一创建服务——只有一份校验。
func (orch *Orchestration) postAgentTask(c *gin.Context) {
	p, ok := runengine.PrincipalFrom(c)
	if !ok {
		runengine.WriteEnvelope(c, http.StatusUnauthorized, runengine.CodeMissingToken, "请先登录", nil)
		return
	}
	var req struct {
		IdempotencyKey  string `json:"idempotencyKey"`
		WorkspaceID     string `json:"workspaceId"`
		SourceSessionID string `json:"sourceSessionId"`
		Content         string `json:"content"`
		Agent           string `json:"agent"`
		ModelRef        string `json:"modelRef"`
		PlanCheckpoint  bool   `json:"planCheckpoint,omitempty"`
		WorkspaceMode   string `json:"workspaceMode"`
		VerifyCommand   string `json:"verifyCommand"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		runengine.WriteEnvelope(c, http.StatusBadRequest, runengine.CodeBadJSON, "请求格式不对", nil)
		return
	}
	if req.IdempotencyKey == "" || req.WorkspaceID == "" || req.SourceSessionID == "" ||
		req.Content == "" || req.Agent == "" {
		runengine.WriteEnvelope(c, http.StatusBadRequest, runengine.CodeBadInput, "idempotencyKey、workspaceId、sourceSessionId、content、agent 都是必填", nil)
		return
	}
	if orch.rejectUnmigrated(c, p, req.WorkspaceID) {
		return
	}
	env, err := orch.taskPlanEnv(c.Request.Context(), p)
	if err != nil {
		if taskStoreErr(c, err) {
			return
		}
		runengine.InternalError(c, err)
		return
	}
	resp, err := orch.os.CreateAgentTask(c.Request.Context(), p, runengine.CreateTaskCommand{
		IdempotencyKey:  req.IdempotencyKey,
		WorkspaceID:     req.WorkspaceID,
		SourceSessionID: runengine.SessionID(req.SourceSessionID),
		Content:         req.Content,
		Agent:           req.Agent,
		ModelRef:        req.ModelRef,
		PlanCheckpoint:  req.PlanCheckpoint,
		WorkspaceMode:   req.WorkspaceMode,
		VerifyCommand:   req.VerifyCommand,
	}, env)
	if err != nil {
		if taskStoreErr(c, err) {
			return
		}
		runengine.InternalError(c, err)
		return
	}
	runengine.WriteEnvelope(c, http.StatusAccepted, runengine.CodeOK, "", resp)
}

// postAgentOrchestration 创建固定 DAG 编排组（施工包 §4.2）。形状校验全在创建服务的
// normalizeOrchestrationPlan（1–32 节点、key 词法、防环、恰好一个最终节点），handler 只拆请求体。
func (orch *Orchestration) postAgentOrchestration(c *gin.Context) {
	p, ok := runengine.PrincipalFrom(c)
	if !ok {
		runengine.WriteEnvelope(c, http.StatusUnauthorized, runengine.CodeMissingToken, "请先登录", nil)
		return
	}
	var req struct {
		IdempotencyKey  string     `json:"idempotencyKey"`
		WorkspaceID     string     `json:"workspaceId"`
		SourceSessionID string     `json:"sourceSessionId"`
		Goal            string     `json:"goal"`
		Tasks           []runengine.PlanTask `json:"tasks"`
		Links           []runengine.PlanLink `json:"links"`
		WorkspaceMode   string     `json:"workspaceMode"`
		VerifyCommand   string     `json:"verifyCommand"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		runengine.WriteEnvelope(c, http.StatusBadRequest, runengine.CodeBadJSON, "请求格式不对", nil)
		return
	}
	if req.IdempotencyKey == "" || req.WorkspaceID == "" || req.SourceSessionID == "" || req.Goal == "" {
		runengine.WriteEnvelope(c, http.StatusBadRequest, runengine.CodeBadInput, "idempotencyKey、workspaceId、sourceSessionId、goal 都是必填", nil)
		return
	}
	if orch.rejectUnmigrated(c, p, req.WorkspaceID) {
		return
	}
	env, err := orch.taskPlanEnv(c.Request.Context(), p)
	if err != nil {
		if taskStoreErr(c, err) {
			return
		}
		runengine.InternalError(c, err)
		return
	}
	resp, err := orch.os.CreateAgentOrchestration(c.Request.Context(), p, runengine.CreateOrchestrationCommand{
		IdempotencyKey:  req.IdempotencyKey,
		WorkspaceID:     req.WorkspaceID,
		SourceSessionID: runengine.SessionID(req.SourceSessionID),
		Goal:            req.Goal,
		Tasks:           req.Tasks,
		Links:           req.Links,
		WorkspaceMode:   req.WorkspaceMode,
		VerifyCommand:   req.VerifyCommand,
	}, env)
	if err != nil {
		if taskStoreErr(c, err) {
			return
		}
		runengine.InternalError(c, err)
		return
	}
	runengine.WriteEnvelope(c, http.StatusAccepted, runengine.CodeOK, "", resp)
}

// getAgentTask 读一件完整 Task（施工包 §4.3）。interrupted 在 store 层读侧派生。
func (orch *Orchestration) getAgentTask(c *gin.Context) {
	p, ok := runengine.PrincipalFrom(c)
	if !ok {
		runengine.WriteEnvelope(c, http.StatusUnauthorized, runengine.CodeMissingToken, "请先登录", nil)
		return
	}
	view, err := orch.os.GetAgentTask(c.Request.Context(), p, c.Param("id"))
	if err != nil {
		if taskStoreErr(c, err) {
			return
		}
		runengine.InternalError(c, err)
		return
	}
	runengine.WriteEnvelope(c, http.StatusOK, runengine.CodeOK, "", view)
}

// listWorkspaceAgentTasks 列本人项目下的 Task（施工包 §4.3：createdAt/id 倒序，V1 无游标）。
func (orch *Orchestration) listWorkspaceAgentTasks(c *gin.Context) {
	p, ok := runengine.PrincipalFrom(c)
	if !ok {
		runengine.WriteEnvelope(c, http.StatusUnauthorized, runengine.CodeMissingToken, "请先登录", nil)
		return
	}
	if runengine.SqliteDB(orch.os.db) {
		runengine.WriteEnvelope(c, http.StatusOK, runengine.CodeOK, "", gin.H{"tasks": []any{}})
		return
	}
	// sessionId 可选：非空时只看「本会话派发的」Task（doc/80）；空串 = 不限定。
	views, err := orch.os.ListWorkspaceTasks(c.Request.Context(), p, c.Param("id"), c.Query("sessionId"))
	if err != nil {
		if taskStoreErr(c, err) {
			return
		}
		runengine.InternalError(c, err)
		return
	}
	runengine.WriteEnvelope(c, http.StatusOK, runengine.CodeOK, "", gin.H{"tasks": views})
}

// getAgentOrchestration 读组、节点、边与最终交付状态（施工包 §4.3）。
func (orch *Orchestration) getAgentOrchestration(c *gin.Context) {
	p, ok := runengine.PrincipalFrom(c)
	if !ok {
		runengine.WriteEnvelope(c, http.StatusUnauthorized, runengine.CodeMissingToken, "请先登录", nil)
		return
	}
	view, err := orch.os.GetAgentOrchestration(c.Request.Context(), p, c.Param("id"))
	if err != nil {
		if taskStoreErr(c, err) {
			return
		}
		runengine.InternalError(c, err)
		return
	}
	runengine.WriteEnvelope(c, http.StatusOK, runengine.CodeOK, "", view)
}

// stopTaskRun 是 task/group stop 落库后的收尾半：复用 run 停止链路（条件 UPDATE + 进程内取消）。
// 失败只记日志——取消请求已持久化（任务行已翻 / 组在 cancelling），这半漏了由调度对账兜住
// （running 节点的 run 终态进 ReconcileRun），不影响响应。
func (orch *Orchestration) stopTaskRun(ctx context.Context, runID runengine.RunID) {
	status, found, err := orch.core.StopRun(ctx, runID)
	if err != nil {
		log.Printf("POST task stop StopRun %s: %v", runID, err)
		return
	}
	if found && status == "stopped" {
		// 用户停止永远最大：不看 epoch，注册表里是谁就 cancel 谁（与 stopRun 同一条规则）。
		if orch.launcher != nil {
			_ = orch.launcher.CancelRun(runID)
		}
	}
}

// stopAgentTask 停一件 Task（施工包 §4.3/§8.4）。
//
//	200 {"code":0,"message":"","data":{"taskId":"at_…","status":"cancelled"}}
//	404 117001；409 117104 已终态；重复停止幂等返回 200
//
// 存储事务先翻任务行（submit 立即失效），提交后再 StopRun + 进程内取消；running 之外的
// 状态没有 run 可停。
func (orch *Orchestration) stopAgentTask(c *gin.Context) {
	p, ok := runengine.PrincipalFrom(c)
	if !ok {
		runengine.WriteEnvelope(c, http.StatusUnauthorized, runengine.CodeMissingToken, "请先登录", nil)
		return
	}
	status, runID, err := orch.os.StopAgentTask(c.Request.Context(), p, c.Param("id"))
	if err != nil {
		if taskStoreErr(c, err) {
			return
		}
		runengine.InternalError(c, err)
		return
	}
	if runID != "" {
		orch.stopTaskRun(c.Request.Context(), runID)
	}
	runengine.WriteEnvelope(c, http.StatusOK, runengine.CodeOK, "", gin.H{"taskId": c.Param("id"), "status": status})
}

// stopAgentOrchestration 停整组（施工包 §8.4）。
//
//	202 {"code":0,"message":"","data":{"orchestrationId":"or_…","status":"cancelling|cancelled"}}
//	404 117002；409 117105 已终态
//
// 组内全部终态时当场落 cancelled（响应就是 cancelled）；还有 running 节点时回 cancelling，
// running 的 run 在这里收尾（StopRun + 进程内取消），组状态由调度轮在收完后翻 cancelled。
func (orch *Orchestration) stopAgentOrchestration(c *gin.Context) {
	p, ok := runengine.PrincipalFrom(c)
	if !ok {
		runengine.WriteEnvelope(c, http.StatusUnauthorized, runengine.CodeMissingToken, "请先登录", nil)
		return
	}
	status, runIDs, err := orch.os.StopAgentOrchestration(c.Request.Context(), p, c.Param("id"))
	if err != nil {
		if taskStoreErr(c, err) {
			return
		}
		runengine.InternalError(c, err)
		return
	}
	for _, runID := range runIDs {
		orch.stopTaskRun(c.Request.Context(), runID)
	}
	runengine.WriteEnvelope(c, http.StatusAccepted, runengine.CodeOK, "", gin.H{"orchestrationId": c.Param("id"), "status": status})
}

// postOrchestrationSuccessor 为一个原组创建继任编排组（doc/75 §4.1；施工包 §4.1/§7.2）。
//
//	202 {"code":0,"message":"","data":{"orchestrationId":"or_…","status":"preparing|waiting_previous|active","replanOf":"or_原组","replanDepth":1}}
//	400 117115 继任方案不合法（reason 进 data.reason）；409 117102 同键不同方案
//	404 117002 原组不存在/不可见；409 117114 不能创建继任组（已有继任者/状态不允许）
//	409 117116 项目还是旧目录布局
//
// 校验只有一份：形状、可行性、复用、预算与 DAG 全在 store 的创建服务里；handler 只判必填。
// 原组未终态时 store 已持久化停止请求，running 节点的 run 在这里收尾（与停整组同一条链路）。
func (orch *Orchestration) postOrchestrationSuccessor(c *gin.Context) {
	p, ok := runengine.PrincipalFrom(c)
	if !ok {
		runengine.WriteEnvelope(c, http.StatusUnauthorized, runengine.CodeMissingToken, "请先登录", nil)
		return
	}
	var req struct {
		IdempotencyKey  string         `json:"idempotencyKey"`
		GoalAssessment  GoalAssessment `json:"goalAssessment"`
		Reason          string         `json:"reason"`
		SuccessorReason string         `json:"successorReason"`
		NoReplay        []string       `json:"noReplay"`
		Reuse           []struct {
			TaskID         string `json:"taskId"`
			ResultRevision int    `json:"resultRevision"`
		} `json:"reuse"`
		WorkspaceID   string     `json:"workspaceId"`
		Goal          string     `json:"goal"`
		WorkspaceMode string     `json:"workspaceMode"`
		VerifyCommand string     `json:"verifyCommand"`
		Tasks         []runengine.PlanTask `json:"tasks"`
		Links         []runengine.PlanLink `json:"links"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		runengine.WriteEnvelope(c, http.StatusBadRequest, runengine.CodeBadJSON, "请求格式不对", nil)
		return
	}
	if req.IdempotencyKey == "" || req.Goal == "" || len(req.Tasks) == 0 {
		runengine.WriteEnvelope(c, http.StatusBadRequest, runengine.CodeBadInput, "idempotencyKey、goal、tasks 都是必填", nil)
		return
	}
	env, err := orch.taskPlanEnv(c.Request.Context(), p)
	if err != nil {
		if taskStoreErr(c, err) {
			return
		}
		runengine.InternalError(c, err)
		return
	}
	cmd := SuccessorCommand{
		IdempotencyKey:  req.IdempotencyKey,
		GoalAssessment:  req.GoalAssessment,
		Reason:          req.Reason,
		SuccessorReason: req.SuccessorReason,
		NoReplay:        req.NoReplay,
		WorkspaceID:     req.WorkspaceID,
		Goal:            req.Goal,
		WorkspaceMode:   req.WorkspaceMode,
		VerifyCommand:   req.VerifyCommand,
		Tasks:           req.Tasks,
		Links:           req.Links,
	}
	for _, r := range req.Reuse {
		cmd.Reuse = append(cmd.Reuse, SuccessorReuseRef{TaskID: r.TaskID, ResultRevision: r.ResultRevision})
	}
	resp, err := orch.os.CreateSuccessorOrchestration(c.Request.Context(), p, c.Param("id"), cmd, env)
	if err != nil {
		if taskStoreErr(c, err) {
			return
		}
		runengine.InternalError(c, err)
		return
	}
	runengine.WriteEnvelope(c, http.StatusAccepted, runengine.CodeOK, "", resp)
}

// getOrchestrationHandoff 读继任组的交接文件（施工包 §4.3）。
//
//	200 {"code":0,"message":"","data":{"orchestrationId":"or_…","replanOf":"or_原组","replanDepth":1,"reuse":[…],"body":"…"}}
//	404 117002 组不存在/不可见；404 117004 组在但没有重规划交接
func (orch *Orchestration) getOrchestrationHandoff(c *gin.Context) {
	p, ok := runengine.PrincipalFrom(c)
	if !ok {
		runengine.WriteEnvelope(c, http.StatusUnauthorized, runengine.CodeMissingToken, "请先登录", nil)
		return
	}
	view, err := orch.os.GetOrchestrationHandoff(c.Request.Context(), p, c.Param("id"))
	if err != nil {
		if taskStoreErr(c, err) {
			return
		}
		runengine.InternalError(c, err)
		return
	}
	runengine.WriteEnvelope(c, http.StatusOK, runengine.CodeOK, "", view)
}
