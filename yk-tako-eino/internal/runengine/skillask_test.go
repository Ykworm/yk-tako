// skillask_test.go 钉住对话内安装（doc/52 C3）「人点了批准之后」的边界。
package runengine

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeProposalSkill(t *testing.T, staging, name string) string {
	t.Helper()
	dir := filepath.Join(staging, name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	body := "---\nname: " + name + "\ndescription: 演示用技能。\n---\n\n正文。\n"
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	prop := map[string]any{
		"source": map[string]any{
			"kind": "github", "owner": "o", "repo": "r", "ref": "main",
			"url": "https://codeload.github.com/o/r/tar.gz/main",
		},
		"staging": staging, "skills": []string{name}, "warnings": []string{},
	}
	b, err := json.Marshal(prop)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func tenantSkillsRootForTest(mediaRoot, tenantID string) string {
	return filepath.Join(mediaRoot, "tenants", tenantID, "skills")
}

func TestInstallApprovedProposal(t *testing.T) {
	store := newTestStore(t, testLease, testTTL)
	mediaRoot := t.TempDir()
	skillsRoot := tenantSkillsRootForTest(mediaRoot, "t1")
	staging := filepath.Join(skillsRoot, ".staging", "p1")
	if err := os.MkdirAll(staging, 0o755); err != nil {
		t.Fatal(err)
	}
	args := writeProposalSkill(t, staging, "demo")
	srv := &Server{store: store, mediaRoot: mediaRoot, systemSkillsDir: filepath.Join(mediaRoot, "system-skills")}
	if AttachSkillsToServer != nil {
		AttachSkillsToServer(store, srv)
	}
	row := RunQuestion{TenantID: "t1", Kind: QuestionKindInstall, Args: args, Status: questionStatusAnswered}

	text := srv.installApprovedProposal(context.Background(), row)
	if !strings.Contains(text, "已安装技能：demo") {
		t.Fatalf("结果文本 = %q", text)
	}
	got, found, err := store.GetSkill(context.Background(), "t1", "demo")
	if err != nil || !found {
		t.Fatalf("应装出 demo: found=%v err=%v", found, err)
	}
	if !strings.Contains(got.Path, "demo") {
		t.Fatalf("path = %q", got.Path)
	}
	if _, err := os.Stat(staging); !os.IsNotExist(err) {
		t.Fatalf("staging 应已清掉: %v", err)
	}
}

func TestInstallApprovedProposalExpired(t *testing.T) {
	store := newTestStore(t, testLease, testTTL)
	mediaRoot := t.TempDir()
	skillsRoot := tenantSkillsRootForTest(mediaRoot, "t1")
	staging := filepath.Join(skillsRoot, ".staging", "gone")
	args, _ := json.Marshal(map[string]any{
		"source": map[string]any{"kind": "github", "owner": "o", "repo": "r", "ref": "main", "url": "u"},
		"staging": staging, "skills": []string{"demo"}, "warnings": []string{},
	})
	srv := &Server{store: store, mediaRoot: mediaRoot, systemSkillsDir: filepath.Join(mediaRoot, "system-skills")}
	if AttachSkillsToServer != nil {
		AttachSkillsToServer(store, srv)
	}
	text := srv.installApprovedProposal(context.Background(), RunQuestion{TenantID: "t1", Kind: QuestionKindInstall, Args: string(args)})
	if !strings.Contains(text, "过期") && text != "安装已过期（暂存目录已被清理），请重新发起安装。" {
		t.Fatalf("文本 = %q", text)
	}
	if _, found, _ := store.GetSkill(context.Background(), "t1", "demo"); found {
		t.Error("过期提议不应装出任何行")
	}
}

func TestDiscardInstallProposal(t *testing.T) {
	store := newTestStore(t, testLease, testTTL)
	mediaRoot := t.TempDir()
	skillsRoot := tenantSkillsRootForTest(mediaRoot, "t1")
	staging := filepath.Join(skillsRoot, ".staging", "p1")
	if err := os.MkdirAll(staging, 0o755); err != nil {
		t.Fatal(err)
	}
	args := writeProposalSkill(t, staging, "demo")
	discardInstallProposal(store, mediaRoot, "t1", args)
	if _, err := os.Stat(staging); !os.IsNotExist(err) {
		t.Fatalf("取消应删 staging: %v", err)
	}
}

func TestInstallApprovedProposalFail(t *testing.T) {
	store := newTestStore(t, testLease, testTTL)
	mediaRoot := t.TempDir()
	skillsRoot := tenantSkillsRootForTest(mediaRoot, "t1")
	staging := filepath.Join(skillsRoot, ".staging", "p1")
	if err := os.MkdirAll(staging, 0o755); err != nil {
		t.Fatal(err)
	}
	// 空 staging：找不到候选 → 失败文案
	b, _ := json.Marshal(map[string]any{
		"source": map[string]any{"kind": "github", "owner": "o", "repo": "r", "ref": "main", "url": "u"},
		"staging": staging, "skills": []string{"demo"}, "warnings": []string{},
	})
	srv := &Server{store: store, mediaRoot: mediaRoot, systemSkillsDir: filepath.Join(mediaRoot, "system-skills")}
	if AttachSkillsToServer != nil {
		AttachSkillsToServer(store, srv)
	}
	text := srv.installApprovedProposal(context.Background(), RunQuestion{TenantID: "t1", Kind: QuestionKindInstall, Args: string(b)})
	if !strings.HasPrefix(text, "安装失败") {
		t.Fatalf("文本 = %q", text)
	}
	if _, found, _ := store.GetSkill(context.Background(), "t1", "demo"); found {
		t.Error("失败不应装出任何行")
	}
}
