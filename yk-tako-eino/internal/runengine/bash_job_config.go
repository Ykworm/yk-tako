package runengine

import "time"

// 后台命令工程参数（域实现读这些包级变量；main 经 ConfigureBashJobs 注入）。
var (
	bashForegroundWait   = 30 * time.Second
	waitWindow           = 30 * time.Second
	jobLeaseTTL          = 30 * time.Second
	jobLeaseRenew        = 10 * time.Second
	jobReconcileInterval = 15 * time.Second
)

const jobStopPollInterval = 2 * time.Second

// ConfigureBashJobs 由 main 注入五个时长旗标。只接受正数。
func ConfigureBashJobs(foregroundWait, wait, leaseTTL, leaseRenew, reconcile time.Duration) {
	if foregroundWait > 0 {
		bashForegroundWait = foregroundWait
	}
	if wait > 0 {
		waitWindow = wait
	}
	if leaseTTL > 0 {
		jobLeaseTTL = leaseTTL
	}
	if leaseRenew > 0 {
		jobLeaseRenew = leaseRenew
	}
	if reconcile > 0 {
		jobReconcileInterval = reconcile
	}
}

// BashForegroundWait / WaitWindow / JobLeaseTTL 给域包读配置。
func BashForegroundWait() time.Duration   { return bashForegroundWait }
func WaitWindow() time.Duration           { return waitWindow }
func JobLeaseTTL() time.Duration          { return jobLeaseTTL }
func JobLeaseRenew() time.Duration        { return jobLeaseRenew }
func JobReconcileInterval() time.Duration { return jobReconcileInterval }
func JobStopPollInterval() time.Duration  { return jobStopPollInterval }
