package runengine

import (
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
)

// GroupHandle 是一组编排的工作现场句柄（路径 + 锁）。方法在内核，Provider 实现在域。
type GroupHandle struct {
	OrchestrationID string
	TenantID        string
	WorkspaceID     string
	WorkspaceMode   string
	VerifyCommand   string
	Dir             string
	ProjectRoot     string
	Locker          FileLocker
}

func orchWorkspaceDir(root, tenantID, workspaceID, orchID string) string {
	if root == "" || tenantID == "" || workspaceID == "" || orchID == "" {
		return ""
	}
	base, err := ProjectRuntimeDir(root, tenantID, workspaceID)
	if err != nil || base == "" {
		return ""
	}
	return filepath.Join(base, "orchestrations", orchID, "workspace")
}

func NewGroupHandle(root string, o AgentOrchestration, projectRoot string, locker FileLocker) (*GroupHandle, error) {
	dir := orchWorkspaceDir(root, o.TenantID, o.WorkspaceID, o.ID)
	if dir == "" || projectRoot == "" || locker == nil {
		return nil, fmt.Errorf("组工作区句柄缺装配：tenant=%q orch=%q root=%q", o.TenantID, o.ID, root)
	}
	mode := o.WorkspaceMode
	if mode == "" {
		mode = workspaceModeIsolated
	}
	return &GroupHandle{
		OrchestrationID: o.ID,
		TenantID:        o.TenantID,
		WorkspaceID:     o.WorkspaceID,
		WorkspaceMode:   mode,
		VerifyCommand:   o.VerifyCommand,
		Dir:             dir,
		ProjectRoot:     projectRoot,
		Locker:          locker,
	}, nil
}

func newGroupHandle(root string, o AgentOrchestration, projectRoot string, locker FileLocker) (*GroupHandle, error) {
	return NewGroupHandle(root, o, projectRoot, locker)
}

func (g *GroupHandle) StatePath() string { return filepath.Join(g.Dir, "state.json") }
func (g *GroupHandle) ProviderDir() string {
	return filepath.Join(g.Dir, "provider")
}
func (g *GroupHandle) SharedMode() bool { return g.WorkspaceMode == workspaceModeShared }
func (g *GroupHandle) WorkDir(taskID string) string {
	if g.SharedMode() {
		return filepath.Join(g.Dir, "work", "shared")
	}
	return filepath.Join(g.Dir, "work", taskID)
}
func (g *GroupHandle) ResultDir(taskID string, revision int) string {
	return filepath.Join(g.Dir, "results", taskID, strconv.Itoa(revision))
}
func (g *GroupHandle) VerificationPath(taskID string) string {
	return filepath.Join(g.Dir, "verification", taskID+".json")
}
func (g *GroupHandle) PublicationPath(epoch int64) string {
	return filepath.Join(g.Dir, "publication", strconv.FormatInt(epoch, 10)+".json")
}
func (g *GroupHandle) GroupLockKey() string { return "orch-workspace:" + g.OrchestrationID }
func (g *GroupHandle) TaskLockKey(taskID string) string {
	return g.GroupLockKey() + "/task:" + taskID
}
func (g *GroupHandle) BaselineDir() string { return filepath.Join(g.ProviderDir(), "baseline") }
func (g *GroupHandle) BaselinePath() string {
	return filepath.Join(g.ProviderDir(), "baseline.json")
}
func (g *GroupHandle) ConflictsPath(taskID string) string {
	return filepath.Join(g.ProviderDir(), "conflicts", taskID+".json")
}
func (g *GroupHandle) GitRepoDir() string   { return filepath.Join(g.ProviderDir(), "repo.git") }
func (g *GroupHandle) GitStatePath() string { return filepath.Join(g.ProviderDir(), "git.json") }
func (g *GroupHandle) GitParentsPath(taskID string) string {
	return filepath.Join(g.ProviderDir(), "parents", taskID+".json")
}
func (g *GroupHandle) GitWorkBranch(taskKey string) string {
	if g.SharedMode() {
		return "tako/" + g.OrchestrationID + "/shared"
	}
	return GitBranchName(g.OrchestrationID, taskKey)
}
func (g *GroupHandle) GitDirArg() string { return "--git-dir=" + g.GitRepoDir() }

func GitBranchName(orchID, taskKey string) string {
	safe := strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
			return r
		case r == '_' || r == '-' || r == '.' || r == '/':
			return r
		default:
			return '_'
		}
	}, taskKey)
	safe = strings.ReplaceAll(safe, "..", "_")
	safe = strings.Trim(safe, "./")
	if safe == "" {
		safe = "task"
	}
	return "tako/" + orchID + "/" + safe
}
func gitBranchName(orchID, taskKey string) string { return GitBranchName(orchID, taskKey) }
