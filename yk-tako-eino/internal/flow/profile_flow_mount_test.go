package flow

// profile_flow_mount_test.go 钉 doc/92 §5.1 的挂载矩阵：read_flow 不再只服务
// waiting_user——本会话有任意未删 Flow（尤其 succeeded）就要挂，否则成功态追问
// 只能靠模型猜 content/ 里的中间笔记。start_flow 仍只随 waiting_user 出现。
// 探针 /api/dev/flow-mount 与真装配共用 assembleFlowMounts，这里的矩阵就是
// 活体脚本机器断言的前提。

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestAssembleFlowMountsNoFlow(t *testing.T) {
	s := newTestStore(t, testLease, testTTL)
	_, sid, _ := crosscutWorkspace(t, s, "flow-mount-empty")
	srv := &Handlers{store: s}
	m, aerr := srv.AssembleFlowMounts(context.Background(), testOwner, sid)
	if aerr != nil {
		t.Fatalf("assembleFlowMounts: %v", aerr)
	}
	if m.ReadFlow || m.StartFlow || m.Instruction != "" {
		t.Fatalf("no Flow must mount nothing: %+v", m)
	}
}

func TestAssembleFlowMountsSucceededOnly(t *testing.T) {
	s := newTestStore(t, testLease, testTTL)
	ws, sid, rid := crosscutWorkspace(t, s, "flow-mount-succeeded")
	f := seedFlowStoreRun(t, s, ws, sid, rid, FlowStatusSucceeded)
	if err := s.db.Model(&FlowRun{}).Where("id=?", f.ID).Updates(map[string]any{
		"goal":        "父会话事后追问的成功调研",
		"result_path": "2026-11-28-成功调研.md",
	}).Error; err != nil {
		t.Fatal(err)
	}
	srv := &Handlers{store: s}
	m, aerr := srv.AssembleFlowMounts(context.Background(), testOwner, sid)
	if aerr != nil {
		t.Fatalf("assembleFlowMounts: %v", aerr)
	}
	if !m.ReadFlow {
		t.Fatal("succeeded Flow must still mount read_flow")
	}
	if m.StartFlow {
		t.Fatal("succeeded-only session must not mount start_flow")
	}
	for _, want := range []string{
		"本会话有 Flow。目录（最多 8 条）：",
		"- " + f.ID + " succeeded 父会话事后追问的成功调研 resultPath=2026-11-28-成功调研.md",
		"不要只凭 content 里的中间笔记",
	} {
		if !strings.Contains(m.Instruction, want) {
			t.Fatalf("instruction missing %q:\n%s", want, m.Instruction)
		}
	}
	if strings.Contains(m.Instruction, flowRecoveryInstruction) {
		t.Fatalf("no waiting_user must not append recovery instruction:\n%s", m.Instruction)
	}
}

func TestAssembleFlowMountsWaitingAddsStartFlow(t *testing.T) {
	s := newTestStore(t, testLease, testTTL)
	ws, sid, rid := crosscutWorkspace(t, s, "flow-mount-waiting")
	succeeded := seedFlowStoreRun(t, s, ws, sid, rid, FlowStatusSucceeded)
	waiting := seedFlowStoreRun(t, s, ws, sid, rid, FlowStatusWaitingUser)
	srv := &Handlers{store: s}
	m, aerr := srv.AssembleFlowMounts(context.Background(), testOwner, sid)
	if aerr != nil {
		t.Fatalf("assembleFlowMounts: %v", aerr)
	}
	if !m.ReadFlow || !m.StartFlow {
		t.Fatalf("waiting_user session must mount read_flow and start_flow: %+v", m)
	}
	if !strings.Contains(m.Instruction, waiting.ID) || !strings.Contains(m.Instruction, succeeded.ID) {
		t.Fatalf("catalog must list both flows:\n%s", m.Instruction)
	}
	// 顺序：短目录／通用指引在前，恢复指引在后（施工包 §5.1 第 3 条）。
	if i, j := strings.Index(m.Instruction, "本会话有 Flow。目录"), strings.Index(m.Instruction, flowRecoveryInstruction); i >= j {
		t.Fatalf("recovery instruction must follow the catalog (catalog=%d recovery=%d):\n%s", i, j, m.Instruction)
	}
	for _, want := range []string{"ask_user", "用户回答前不要动手", "recoveryOf 必填"} {
		if !strings.Contains(m.Instruction, want) {
			t.Fatalf("recovery instruction missing %q", want)
		}
	}
}

func TestAssembleFlowMountsCatalogCappedAndSkipsDeleted(t *testing.T) {
	s := newTestStore(t, testLease, testTTL)
	ws, sid, rid := crosscutWorkspace(t, s, "flow-mount-cap")
	for i := 0; i < flowCatalogMax+2; i++ {
		f := seedFlowStoreRun(t, s, ws, sid, rid, FlowStatusSucceeded)
		if err := s.db.Model(&FlowRun{}).Where("id=?", f.ID).
			UpdateColumn("created_at", time.Now().UTC().Add(time.Duration(i)*time.Second)).Error; err != nil {
			t.Fatal(err)
		}
	}
	// 已删除的 Flow 不进目录、也不足以单独挂工具。
	gone := seedFlowStoreRun(t, s, ws, sid, rid, FlowStatusSucceeded)
	now := time.Now().UTC()
	if err := s.db.Model(&FlowRun{}).Where("id=?", gone.ID).UpdateColumn("deleted_at", now).Error; err != nil {
		t.Fatal(err)
	}
	srv := &Handlers{store: s}
	m, aerr := srv.AssembleFlowMounts(context.Background(), testOwner, sid)
	if aerr != nil {
		t.Fatalf("assembleFlowMounts: %v", aerr)
	}
	if !m.ReadFlow {
		t.Fatal("live Flows must mount read_flow")
	}
	if got := strings.Count(m.Instruction, "resultPath="); got != flowCatalogMax {
		t.Fatalf("catalog lines = %d, want %d", got, flowCatalogMax)
	}
	if strings.Contains(m.Instruction, gone.ID) {
		t.Fatalf("deleted Flow must not appear in catalog:\n%s", m.Instruction)
	}
}

func TestAssembleFlowMountsDeletedOnlyMountsNothing(t *testing.T) {
	s := newTestStore(t, testLease, testTTL)
	ws, sid, rid := crosscutWorkspace(t, s, "flow-mount-deleted")
	f := seedFlowStoreRun(t, s, ws, sid, rid, FlowStatusSucceeded)
	if err := s.db.Model(&FlowRun{}).Where("id=?", f.ID).
		UpdateColumn("deleted_at", time.Now().UTC()).Error; err != nil {
		t.Fatal(err)
	}
	srv := &Handlers{store: s}
	m, aerr := srv.AssembleFlowMounts(context.Background(), testOwner, sid)
	if aerr != nil {
		t.Fatalf("assembleFlowMounts: %v", aerr)
	}
	if m.ReadFlow || m.StartFlow || m.Instruction != "" {
		t.Fatalf("deleted-only session must mount nothing: %+v", m)
	}
}
