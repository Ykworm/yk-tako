package orchestration

import "yk-tako-eino/internal/runengine"

// 视图 DTO 真身在 runengine（跨包契约）；域侧别名方便本包方法签名。
type (
	taskError                 = runengine.TaskError
	agentTaskView             = runengine.AgentTaskView
	taskWorkspaceView         = runengine.TaskWorkspaceView
	workspaceVerificationView = runengine.WorkspaceVerificationView
	workspacePublicationView  = runengine.WorkspacePublicationView
	orchestrationBody         = runengine.OrchestrationBody
	taskLinkView              = runengine.TaskLinkView
	orchestrationView         = runengine.OrchestrationView
)
