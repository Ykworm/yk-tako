package orchestration

import "yk-tako-eino/internal/runengine"

type GroupHandle = runengine.GroupHandle

func newGroupHandle(root string, o runengine.AgentOrchestration, projectRoot string, locker runengine.FileLocker) (*GroupHandle, error) {
	return runengine.NewGroupHandle(root, o, projectRoot, locker)
}
