// Store 层 shared 契约（领取→提交→对账→发布）。纯 FS 面在 orchestration/workspace_shared_fs_test.go。
package runengine

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestStoreSharedFinalResultPublishesIntoContent(t *testing.T) {
	s := newTestStore(t, testLease, testTTL)
	wsID, sessID := seedTaskEnv(t, s, "researcher")
	ctx := context.Background()
	content, runtimeDir, err := EnsureProjectLayout(s.workspaceRoot, testOwner.TenantID, wsID)
	if err != nil {
		t.Fatalf("ensureProjectLayout: %v", err)
	}
	if err := os.WriteFile(filepath.Join(content, "report.md"), []byte("原始"), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := mkTwoLayerCmd(wsID, sessID, "shared-pub")
	cmd.WorkspaceMode = workspaceModeShared
	orch, err := s.Orch().CreateAgentOrchestration(ctx, testOwner, cmd, planEnv{})
	if err != nil {
		t.Fatalf("CreateAgentOrchestration: %v", err)
	}
	// shared 组串行（doc/82 §9.2）：一次只领一件，A 收尾后才领 B；两件仍共用同一棵 work/shared 现场。
	claimA := claimOne(t, s, orch.OrchestrationID)
	workA, kind, err := s.Orch().PrepareTaskWork(ctx, claimA.TaskID)
	if err != nil {
		t.Fatalf("prepareTaskWork(A): %v", err)
	}
	if kind != workspaceProviderDirectory {
		t.Fatalf("Provider = %q, want directory", kind)
	}
	wantWork := filepath.Join(runtimeDir, "orchestrations", orch.OrchestrationID, "workspace", "work", "shared")
	if workA.Root != wantWork {
		t.Fatalf("shared 工作现场应落在 runtime/orchestrations 下：%s != %s", workA.Root, wantWork)
	}
	if err := os.WriteFile(filepath.Join(workA.Root, "a.txt"), []byte("共享中间产物"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(content, "a.txt")); !os.IsNotExist(err) {
		t.Fatal("工作现场写入不应提前进 content")
	}
	revA, err := s.Orch().SubmitTaskResult(ctx, claimA.TaskID, claimA.RunID, claimA.Epoch,
		TaskResult{Summary: "A 结果", Artifacts: []TaskArtifact{{Path: "a.txt", Kind: "file"}}}, workA.Root)
	if err != nil {
		t.Fatalf("SubmitTaskResult(A): %v", err)
	}
	if _, err := os.Stat(filepath.Join(runtimeDir, "orchestrations", orch.OrchestrationID, "workspace",
		"results", claimA.TaskID, "1", "artifacts", "a.txt")); err != nil {
		t.Fatalf("中间结果应固化在 results 下（rev %d）：%v", revA, err)
	}
	if _, err := os.Stat(filepath.Join(content, "a.txt")); !os.IsNotExist(err) {
		t.Fatal("接受中间结果后 content 仍不应出现文件")
	}
	setRunStatus(t, s, claimA.RunID, "complete")
	if err := s.Orch().ReconcileRun(ctx, claimA.RunID); err != nil {
		t.Fatal(err)
	}
	// A 收尾后领 B：同一 shared 组共用一棵现场。
	claimB := claimOne(t, s, orch.OrchestrationID)
	workB, _, err := s.Orch().PrepareTaskWork(ctx, claimB.TaskID)
	if err != nil {
		t.Fatalf("prepareTaskWork(B): %v", err)
	}
	if workB.Root != wantWork {
		t.Fatalf("同组应共用一棵现场：%s != %s", workB.Root, wantWork)
	}
	submitOK(t, s, claimB.TaskID, claimB.RunID, claimB.Epoch)
	setRunStatus(t, s, claimB.RunID, "complete")
	if err := s.Orch().ReconcileRun(ctx, claimB.RunID); err != nil {
		t.Fatal(err)
	}
	if n, err := s.Orch().PromoteReadyTasks(ctx); err != nil || n != 1 {
		t.Fatalf("promote n=%d err=%v, want 1（C）", n, err)
	}
	claimC := claimOne(t, s, orch.OrchestrationID)
	workC, _, err := s.Orch().PrepareTaskWork(ctx, claimC.TaskID)
	if err != nil {
		t.Fatalf("prepareTaskWork(C): %v", err)
	}
	if workC.Root != wantWork {
		t.Fatalf("最终任务应复用同一棵 shared 现场：%s", workC.Root)
	}
	if err := os.WriteFile(filepath.Join(workC.Root, "report.md"), []byte("最终"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workC.Root, "final.md"), []byte("汇总"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Orch().SubmitTaskResult(ctx, claimC.TaskID, claimC.RunID, claimC.Epoch,
		TaskResult{Summary: "最终结果", Artifacts: []TaskArtifact{
			{Path: "report.md", Kind: "file"},
			{Path: "final.md", Kind: "file"},
		}}, workC.Root); err != nil {
		t.Fatalf("SubmitTaskResult(C): %v", err)
	}
	// 提交后、对账前：content 仍是原始字节（发布由 ReconcileRun 的快路径触发）。
	if b, err := os.ReadFile(filepath.Join(content, "report.md")); err != nil || string(b) != "原始" {
		t.Fatalf("提交不应直接改 content：%q / %v", b, err)
	}
	if _, err := os.Stat(filepath.Join(content, "final.md")); !os.IsNotExist(err) {
		t.Fatal("提交不应把 final.md 直接写进 content")
	}
	setRunStatus(t, s, claimC.RunID, "complete")
	if err := s.Orch().ReconcileRun(ctx, claimC.RunID); err != nil {
		t.Fatal(err)
	}
	if st, _ := taskStatus(t, s, claimC.TaskID); st != agentTaskStatusSucceeded {
		t.Fatalf("最终 Task 对账后 = %s, want succeeded", st)
	}
	for path, want := range map[string]string{
		"a.txt": "共享中间产物", "report.md": "最终", "final.md": "汇总",
	} {
		b, err := os.ReadFile(filepath.Join(content, path))
		if err != nil || string(b) != want {
			t.Fatalf("content/%s = %q / %v，want %q", path, b, err, want)
		}
	}
}
