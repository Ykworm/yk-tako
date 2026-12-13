package runengine

import "errors"

var (
	ErrArtifactUnreadable   = errors.New("artifact unreadable")
	ErrTaskNotRepublishable  = errors.New("task not republishable")
	ErrCreateSource          = errors.New("creation: source session invalid")
	ErrCreateWorkspace       = errors.New("creation: workspace invalid")
	ErrCreateAgent           = errors.New("creation: agent invalid")
	ErrCreateModel           = errors.New("creation: model ref invalid")
	ErrPlanConflict          = errors.New("creation: idempotency key reused for another plan")
	ErrTaskNotStoppable      = errors.New("agent task already finished")
	ErrOrchNotStoppable      = errors.New("agent orchestration already finished")
	ErrTaskNotResumable      = errors.New("agent task not resumable")
	ErrSubmitBad             = errors.New("submit: result invalid")
	ErrJobNotFound           = errors.New("background job not found")
	ErrJobNotStoppable       = errors.New("background job not stoppable")

	ErrArtifactBad         = errors.New("submit: artifact invalid")
	ErrSubmitStale         = errors.New("submit: stale execution")
	ErrRevisionStale       = errors.New("plan revision stale")
	ErrRevisionConflict    = errors.New("revision idempotency key reused for another command")
	ErrSubmitNotRunning    = errors.New("submit: task not running")
	ErrSubmitJobsRunning   = errors.New("submit: background jobs still running")
	ErrSuccessorRefused    = errors.New("successor creation not allowed")
)

// 小写别名：同包测试。
var (
	errArtifactUnreadable  = ErrArtifactUnreadable
	errTaskNotRepublishable = ErrTaskNotRepublishable
	errCreateSource        = ErrCreateSource
	errCreateWorkspace     = ErrCreateWorkspace
	errCreateAgent         = ErrCreateAgent
	errCreateModel         = ErrCreateModel
	errPlanConflict        = ErrPlanConflict
	errTaskNotStoppable    = ErrTaskNotStoppable
	errOrchNotStoppable    = ErrOrchNotStoppable
	errTaskNotResumable    = ErrTaskNotResumable
	errSubmitBad           = ErrSubmitBad
	errJobNotFound         = ErrJobNotFound
	errJobNotStoppable     = ErrJobNotStoppable

	errArtifactBad      = ErrArtifactBad
	errSubmitStale      = ErrSubmitStale
	errRevisionStale    = ErrRevisionStale
	errRevisionConflict = ErrRevisionConflict
	errSubmitNotRunning = ErrSubmitNotRunning
	errSubmitJobsRunning = ErrSubmitJobsRunning
	errSuccessorRefused  = ErrSuccessorRefused
)
