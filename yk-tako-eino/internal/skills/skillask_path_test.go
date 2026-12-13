package skills

import (
	"os"
	"path/filepath"
	"testing"
)

func TestProposalStagingPath(t *testing.T) {
	mediaRoot := t.TempDir()
	skillsRoot := tenantSkillsRoot(mediaRoot, "t1")
	inside := filepath.Join(skillsRoot, ".staging", "abc")
	if err := os.MkdirAll(inside, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, ok := proposalStagingPath(skillsRoot, inside); !ok {
		t.Fatal("根内的 staging 应当通过")
	}
	outside := filepath.Join(mediaRoot, "tenants", "t1", "elsewhere")
	if err := os.MkdirAll(outside, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, ok := proposalStagingPath(skillsRoot, outside); ok {
		t.Error("`.staging` 之外的路径应当拒绝")
	}
	if _, ok := proposalStagingPath(skillsRoot, filepath.Join(inside, "..", "..", "x")); ok {
		t.Error("越过 `.staging` 的路径应当拒绝")
	}
	if _, ok := proposalStagingPath(skillsRoot, ""); ok {
		t.Error("空路径应当拒绝")
	}
}
