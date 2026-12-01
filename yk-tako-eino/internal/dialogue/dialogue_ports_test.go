package dialogue

// 批次 1（doc/104）§10.2 第 2 条：对话事务端口的回滚/提交语义。
//
// 端口实现必须使用调用方传入的 tx——「实现改用自己的连接，外层回滚撤销不了」正是
// 这组测试要抓的回归。每个端口各做三次：
//   - 回滚：在调用方事务里调端口，随后事务返回错误 → chunk 与任务行都保持迁前状态；
//   - 提交（hybrid 开）：delete/move 任务出现，chunk 删除（项目删除）或归属更新（会话移动）；
//   - 提交（hybrid 关）：不出现任务行；项目删除仍删掉 chunk；会话移动端口立即返回 nil。
//
// 调用点（DeleteWorkspaceCascade / SetSessionWorkspace 在同一事务里无条件调端口）的
// 端到端证据在 internal/app 的 app_test（真实 HTTP DELETE/PATCH 驱动）。

import (
	"context"
	"errors"
	"testing"

	"gorm.io/gorm"
)

var errInjectedRollback = errors.New("注入失败：模拟调用方事务回滚")

// TestOnWorkspaceDeletedPort 项目删除端口：hybrid 开登记 delete 并删 chunk；hybrid 关只删 chunk。
func TestOnWorkspaceDeletedPort(t *testing.T) {
	ctx := context.Background()

	t.Run("hybrid开_登记delete并删chunk", func(t *testing.T) {
		db, ds := openHybridDialogueDB(t)
		seedCompleteRun(t, db, "s_dc", "r_dc", "删除前的最后一场", "ws_del")
		if n, err := ds.indexDialogueBatch(ctx); err != nil || n != 1 {
			t.Fatalf("indexDialogueBatch = %d err=%v, want 1", n, err)
		}

		if err := db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			return ds.OnWorkspaceDeleted(ctx, tx, "ws_del")
		}); err != nil {
			t.Fatal(err)
		}

		if got := testCountRows(t, db, &DialogueChunk{}, "run_id = ?", "r_dc"); got != 0 {
			t.Fatalf("chunk 数 = %d, want 0", got)
		}
		del := dialogueJobRow(t, db, "r_dc", DialogueJobKindDelete, DialogueTargetES)
		delMil := dialogueJobRow(t, db, "r_dc", DialogueJobKindDelete, DialogueTargetMilvus)
		if del.EventID != delMil.EventID {
			t.Fatalf("delete 任务 event_id 不共用: %s vs %s", del.EventID, delMil.EventID)
		}
		if del.WorkspaceID != "ws_del" || del.Status != DialogueJobStatusPending {
			t.Fatalf("delete 任务行 = %+v", del)
		}
		if del.PublishedAt != nil {
			t.Fatal("delete 任务已标记投递（还没 relay 过）")
		}
	})

	t.Run("hybrid关_只删chunk不登记", func(t *testing.T) {
		db, ds := openDialogueDB(t) // hybrid 未开启
		seedCompleteRun(t, db, "s_dc2", "r_dc2", "pg_search 模式的一场", "ws_del2")
		if n, err := ds.indexDialogueBatch(ctx); err != nil || n != 1 {
			t.Fatalf("indexDialogueBatch = %d err=%v", n, err)
		}

		if err := db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			return ds.OnWorkspaceDeleted(ctx, tx, "ws_del2")
		}); err != nil {
			t.Fatal(err)
		}

		if got := testCountRows(t, db, &DialogueChunk{}, "run_id = ?", "r_dc2"); got != 0 {
			t.Fatalf("chunk 数 = %d, want 0（hybrid 关也删 chunk）", got)
		}
		if got := testCountRows(t, db, &DialogueIndexJob{}, "1 = 1"); got != 0 {
			t.Fatalf("hybrid 关登记了 %d 条任务, want 0", got)
		}
	})

	t.Run("回滚_chunk与任务行都保持迁前状态", func(t *testing.T) {
		db, ds := openHybridDialogueDB(t)
		seedCompleteRun(t, db, "s_rb", "r_rb", "回滚前的一场", "ws_rb")
		if n, err := ds.indexDialogueBatch(ctx); err != nil || n != 1 {
			t.Fatalf("indexDialogueBatch = %d err=%v", n, err)
		}
		// 迁前状态：1 条 chunk + 2 条 upsert 任务（indexer 登记的）。
		if got := testCountRows(t, db, &DialogueChunk{}, "run_id = ?", "r_rb"); got != 1 {
			t.Fatalf("迁前 chunk 数 = %d, want 1", got)
		}
		if got := testCountRows(t, db, &DialogueIndexJob{}, "run_id = ?", "r_rb"); got != 2 {
			t.Fatalf("迁前任务数 = %d, want 2", got)
		}

		err := db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			if err := ds.OnWorkspaceDeleted(ctx, tx, "ws_rb"); err != nil {
				return err
			}
			return errInjectedRollback
		})
		if !errors.Is(err, errInjectedRollback) {
			t.Fatalf("事务应返回注入错误: %v", err)
		}

		// 外层回滚必须撤销端口的全部写入：chunk 还在、没有 delete 任务。
		if got := testCountRows(t, db, &DialogueChunk{}, "run_id = ?", "r_rb"); got != 1 {
			t.Fatalf("回滚后 chunk 数 = %d, want 1（端口用了自己的连接？）", got)
		}
		if got := testCountRows(t, db, &DialogueIndexJob{}, "run_id = ? AND kind = ?", "r_rb", DialogueJobKindDelete); got != 0 {
			t.Fatalf("回滚后 delete 任务 = %d, want 0", got)
		}
	})
}

// TestOnSessionMovedPort 会话移动端口：hybrid 开按 chunk 登记 move；hybrid 关立即 nil。
func TestOnSessionMovedPort(t *testing.T) {
	ctx := context.Background()

	t.Run("hybrid开_登记move归属新项目", func(t *testing.T) {
		db, ds := openHybridDialogueDB(t)
		seedCompleteRun(t, db, "s_mv", "r_mv", "要搬的一场", "ws_a")
		if n, err := ds.indexDialogueBatch(ctx); err != nil || n != 1 {
			t.Fatalf("indexDialogueBatch = %d err=%v", n, err)
		}

		if err := db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			return ds.OnSessionMoved(ctx, tx, "s_mv", "ws_b")
		}); err != nil {
			t.Fatal(err)
		}

		mv := dialogueJobRow(t, db, "r_mv", DialogueJobKindMove, DialogueTargetES)
		mvMil := dialogueJobRow(t, db, "r_mv", DialogueJobKindMove, DialogueTargetMilvus)
		if mv.EventID != mvMil.EventID || mv.WorkspaceID != "ws_b" {
			t.Fatalf("move 任务 = es(ws=%s evt=%s) mil(evt=%s)", mv.WorkspaceID, mv.EventID, mvMil.EventID)
		}

		// 解绑（→ ""）：move 任务归属空串。
		if err := db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			return ds.OnSessionMoved(ctx, tx, "s_mv", "")
		}); err != nil {
			t.Fatal(err)
		}
		un := dialogueJobRow(t, db, "r_mv", DialogueJobKindMove, DialogueTargetES)
		if un.WorkspaceID != "" {
			t.Fatalf("解绑 move 任务 workspace = %q, want 空串", un.WorkspaceID)
		}
	})

	t.Run("hybrid关_立即nil不登记", func(t *testing.T) {
		db, ds := openDialogueDB(t)
		seedCompleteRun(t, db, "s_mv2", "r_mv2", "pg_search 的一场", "ws_a")
		if n, err := ds.indexDialogueBatch(ctx); err != nil || n != 1 {
			t.Fatalf("indexDialogueBatch = %d err=%v", n, err)
		}

		if err := db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			return ds.OnSessionMoved(ctx, tx, "s_mv2", "ws_b")
		}); err != nil {
			t.Fatal(err)
		}
		if got := testCountRows(t, db, &DialogueIndexJob{}, "1 = 1"); got != 0 {
			t.Fatalf("hybrid 关登记了 %d 条任务, want 0", got)
		}
	})

	t.Run("回滚_任务行保持迁前状态", func(t *testing.T) {
		db, ds := openHybridDialogueDB(t)
		seedCompleteRun(t, db, "s_mrb", "r_mrb", "回滚前的一场", "ws_a")
		if n, err := ds.indexDialogueBatch(ctx); err != nil || n != 1 {
			t.Fatalf("indexDialogueBatch = %d err=%v", n, err)
		}
		if got := testCountRows(t, db, &DialogueIndexJob{}, "run_id = ?", "r_mrb"); got != 2 {
			t.Fatalf("迁前任务数 = %d, want 2", got)
		}

		err := db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			if err := ds.OnSessionMoved(ctx, tx, "s_mrb", "ws_b"); err != nil {
				return err
			}
			return errInjectedRollback
		})
		if !errors.Is(err, errInjectedRollback) {
			t.Fatalf("事务应返回注入错误: %v", err)
		}

		if got := testCountRows(t, db, &DialogueIndexJob{}, "run_id = ? AND kind = ?", "r_mrb", DialogueJobKindMove); got != 0 {
			t.Fatalf("回滚后 move 任务 = %d, want 0（端口用了自己的连接？）", got)
		}
	})

	t.Run("无chunk的run不登记", func(t *testing.T) {
		db, ds := openHybridDialogueDB(t)
		// 会话有 run 但没有任何 chunk（未完成索引）：端口枚举不到行，不登记。
		seedDialogueSession(t, db, "s_nc")
		seedDialogueRun(t, db, "r_nc", "s_nc", "ws_a", "complete")

		if err := db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			return ds.OnSessionMoved(ctx, tx, "s_nc", "ws_b")
		}); err != nil {
			t.Fatal(err)
		}
		if got := testCountRows(t, db, &DialogueIndexJob{}, "1 = 1"); got != 0 {
			t.Fatalf("无 chunk 的 run 登记了 %d 条任务, want 0", got)
		}
	})
}