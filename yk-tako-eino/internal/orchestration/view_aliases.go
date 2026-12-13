package orchestration

import "yk-tako-eino/internal/runengine"

// 其余视图/命令别名（真身在 runengine）。
type (
	attentionItem            = runengine.AttentionItem
	handoffView              = runengine.HandoffView
	revisionResp             = runengine.RevisionResp
	continueResp             = runengine.ContinueResp
	revisionView             = runengine.RevisionView
	revisionTaskView         = runengine.RevisionTaskView
	successorResp            = runengine.SuccessorResp
	publicationRetryView     = runengine.PublicationRetryView
	jobView                  = runengine.JobView
	jobOutputView            = runengine.JobOutputView
	orchestrationJourneyView = runengine.OrchestrationJourneyView
	waitTaskView             = runengine.WaitTaskView
	RevisionCommand          = runengine.RevisionCommand
	SuccessorCommand         = runengine.SuccessorCommand
	SuccessorReuseRef        = runengine.SuccessorReuseRef
	handoffReuseEntry        = runengine.HandoffReuseEntry
	GoalAssessment           = runengine.GoalAssessment
	jobStopView              = runengine.JobStopView
	journeySummary           = runengine.JourneySummary
)


