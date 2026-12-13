package runengine

import "time"

// Orchestration 是内核侧 Task 执行装配面（assembleAgentTaskRun 留内核）。
// HTTP 路由已迁到 internal/orchestration，经 OrchestrationRoutes 注册。
type Orchestration struct {
	store            *Store
	auth             *Auth
	worker           *Worker
	taskInputTimeout time.Duration
	resumeMax        int
	server           *Server
}

// EnsureOrch 是 ensureOrch 的导出薄封装（组合根装配 assembleTask 用）。
func (s *Server) EnsureOrch() *Orchestration { return s.ensureOrch() }

func (s *Server) ensureOrch() *Orchestration {
	if s == nil {
		return nil
	}
	if s.orch == nil {
		s.orch = &Orchestration{server: s}
	}
	s.orch.store = s.store
	s.orch.auth = s.auth
	s.orch.worker = s.worker
	s.orch.taskInputTimeout = s.taskInputTimeout
	s.orch.resumeMax = s.resumeMax
	s.orch.server = s
	return s.orch
}
