package orchestration

import (
	"context"

	"yk-tako-eino/internal/runengine"
)

// ReconcileSuccessor 导出给 OrchAPI / 内核测试。
func (s *Store) ReconcileSuccessor(ctx context.Context, o runengine.AgentOrchestration) error {
	return s.reconcileSuccessor(ctx, o)
}

// ReadHandoffDoc 导出给 OrchAPI。
func (s *Store) ReadHandoffDoc(container, orchestrationID string) (*runengine.HandoffDoc, string, error) {
	return readHandoff(container, orchestrationID)
}

// ReadSuccessorMarkView 导出给 OrchAPI。
func (s *Store) ReadSuccessorMarkView(container string) (*runengine.SuccessorMarkView, error) {
	return readSuccessorMark(container)
}

// ReadGroupReuseFile 导出给 OrchAPI。
func (s *Store) ReadGroupReuseFile(container string) (*runengine.GroupReuseFile, error) {
	return readGroupReuse(container)
}

// ReadImmutableResultAt 导出给 OrchAPI。
func (s *Store) ReadImmutableResultAt(g *runengine.GroupHandle, ref runengine.ResultRef) (runengine.ImmutableResult, error) {
	return readImmutableResult(g, ref)
}


func (s *Store) RenderHandoff(doc runengine.HandoffDoc, reason, successorReason, evidence, configNote string, noReplay []string, artifactsByTask map[string][]runengine.TaskArtifact) ([]byte, error) {
	return renderHandoff(doc, reason, successorReason, evidence, configNote, noReplay, artifactsByTask)
}

func (s *Store) WriteHandoff(container string, content []byte) error {
	return writeHandoff(container, content)
}

func (s *Store) WriteSuccessorMark(container string, m runengine.SuccessorMarkView) error {
	return writeSuccessorMark(container, m)
}


func (s *Store) ReconcileOrchestrationPublication(ctx context.Context, orchID string) error {
	return s.reconcileOrchestrationPublication(ctx, orchID)
}
