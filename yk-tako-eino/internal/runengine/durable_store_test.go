package runengine

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

func TestDurableChatGateAndFrames(t *testing.T) {
	dir := t.TempDir()
	state := filepath.Join(dir, "state", "tako.db")
	ws := filepath.Join(dir, "workspace")
	s := openDurableForTest(t, state, ws)
	ctx := context.Background()
	if err := s.SeedDurableOperator(ctx, "durable@example.com", "durable-pass"); err != nil {
		t.Fatal(err)
	}
	if err := s.SeedDurableOperator(ctx, "durable@example.com", "changed-pass"); err != nil {
		t.Fatal(err)
	}
	var user User
	if err := s.db.Where("email = ?", "durable@example.com").Take(&user).Error; err != nil {
		t.Fatal(err)
	}
	var wsRow Workspace
	if err := s.db.Where("user_id = ? AND is_default = ?", user.ID, true).Take(&wsRow).Error; err != nil {
		t.Fatal(err)
	}
	p := principal{UserID: user.ID, Email: user.Email, TenantID: *user.DefaultTenantID, Role: "owner"}
	ok, err := s.AcquireRun(ctx, "s_durable", "r_durable", Row{MessageID: "m_1", Role: "user", Text: "hello"}, p, wsRow.ID, "agent")
	if err != nil || !ok {
		t.Fatalf("AcquireRun = %v, %v", ok, err)
	}
	busy, err := s.AcquireRun(ctx, "s_durable", "r_durable_2", Row{MessageID: "m_2", Role: "user", Text: "again"}, p, wsRow.ID, "agent")
	if err != nil {
		t.Fatal(err)
	}
	if busy {
		t.Fatal("second running run was accepted")
	}
	accepted, err := s.AppendFrame(ctx, "r_durable", 1, Frame{Kind: "delta", Text: "hi"})
	if err != nil || !accepted {
		t.Fatalf("AppendFrame = %v, %v", accepted, err)
	}
	rejected, err := s.AppendFrame(ctx, "r_durable", 99, Frame{Kind: "delta", Text: "no"})
	if err != nil {
		t.Fatal(err)
	}
	if rejected {
		t.Fatal("wrong epoch was accepted")
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	reopened := openDurableForTest(t, state, ws)
	frames, next, exists, err := reopened.ReadFrames(ctx, "r_durable", 0, 10)
	if err != nil {
		t.Fatal(err)
	}
	if !exists || len(frames) != 2 || frames[0].Kind != "start" || frames[1].Text != "hi" || next != 2 {
		t.Fatalf("frames after reopen: exists=%v next=%d frames=%+v", exists, next, frames)
	}
}

func TestDurableStateLockAndPlacement(t *testing.T) {
	dir := t.TempDir()
	state := filepath.Join(dir, "state", "tako.db")
	ws := filepath.Join(dir, "workspace")
	s := openDurableForTest(t, state, ws)
	if _, err := OpenDurableStore(state, ws, time.Second, time.Second); err == nil {
		t.Fatal("second process took the state lock")
	}
	if _, err := OpenDurableStore(filepath.Join(ws, "tako.db"), ws, time.Second, time.Second); err == nil {
		t.Fatal("state file inside the workspace was accepted")
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	again := openDurableForTest(t, state, ws)
	again.Close()
}

func openDurableForTest(t *testing.T, state, ws string) *Store {
	t.Helper()
	s, err := OpenDurableStore(state, ws, 30*time.Second, 30*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	// 播种会 Signup。身份面在域里，没绑上就落到上一个测试留下的连接（往往已经关掉）。
	if OpenAuthIdentity != nil {
		id := OpenAuthIdentity(s.Postgres())
		AuthIdentity = id
		s.UseAuthIdentity(id)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}
