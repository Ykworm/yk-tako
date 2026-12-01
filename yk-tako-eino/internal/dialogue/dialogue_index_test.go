package dialogue

import (
	"context"
	"strings"
	"testing"
	"unicode/utf8"

	"gorm.io/gorm"

	"yk-tako-eino/internal/runengine"
)

// B2：passage 组装（doc/29 §5.1）——只收 user / root 终稿 / 子代理终稿，工具行不进；
// 子代理单条截 1000，总上限 4000 从尾部截并记 truncated。
func TestBuildDialoguePassage(t *testing.T) {
	sub := strings.Repeat("研", dialogueSubFinalCap+200)
	entries := []runengine.RunlogEntry{
		{Role: "user", Text: "迁移窗口那天旧实例还能写吗？"},
		{Role: "tool_call", Text: "不该出现在 passage"},
		{Role: "tool_result", Text: "也不该出现"},
		{Role: "assistant", Agent: "researcher", Text: sub},
		{Role: "assistant", Text: "不能，5432 只读到月底。"},
	}
	passage, truncated := buildDialoguePassage("s_1", "r_1", entries)
	if truncated {
		t.Fatal("普通 run 不应 truncated")
	}
	for _, want := range []string{
		"[会话 s_1 · 场 r_1]",
		"用户：迁移窗口那天旧实例还能写吗？",
		"助手：不能，5432 只读到月底。",
		"子代理(researcher)：" + strings.Repeat("研", dialogueSubFinalCap),
	} {
		if !strings.Contains(passage, want) {
			t.Fatalf("passage 缺 %q:\n%s", want, passage)
		}
	}
	if strings.Contains(passage, "不该出现") {
		t.Fatalf("工具行进了 passage:\n%s", passage)
	}

	long := append(entries, runengine.RunlogEntry{Role: "assistant", Text: strings.Repeat("尾", dialogueChunkCap)})
	cut, truncated := buildDialoguePassage("s_1", "r_2", long)
	if !truncated || utf8.RuneCountInString(cut) != dialogueChunkCap {
		t.Fatalf("超上限 passage: truncated=%v runes=%d, want true/%d",
			truncated, utf8.RuneCountInString(cut), dialogueChunkCap)
	}
	if !strings.HasPrefix(cut, "[会话 s_1 · 场 r_2]") {
		t.Fatalf("截断应保头部: %q", cut[:30])
	}
}

// B2：反查索引 + 删行自愈 + 只索引 complete（doc/29 §5.2/§5.3）。
func TestDialogueIndexerSelfHeal(t *testing.T) {
	ctx := context.Background()
	db, ds := openDialogueDB(t)
	seedCompleteRun(t, db, "s_1", "r_1", "第一场的问题", "")
	seedCompleteRun(t, db, "s_2", "r_2", "第二场的问题", "")
	// 失败场：status=error 的 run 不索引。
	seedDialogueSession(t, db, "s_3")
	seedDialogueRun(t, db, "r_3", "s_3", "", "error")
	seedDialogueRunlog(t, db, "s_3", "r_3", "user", "失败场")

	n, err := ds.indexDialogueBatch(ctx)
	if err != nil || n != 2 {
		t.Fatalf("首批 = %d err=%v, want 2（error run 不索引）", n, err)
	}
	chunks, err := ds.ListDialogueChunks(ctx, "r_1")
	if err != nil || len(chunks) != 1 || !strings.Contains(chunks[0].Passage, "用户：第一场的问题") {
		t.Fatalf("r_1 chunk = %+v err=%v", chunks, err)
	}
	if n, err := ds.indexDialogueBatch(ctx); err != nil || n != 0 {
		t.Fatalf("二次反查 = %d err=%v, want 0", n, err)
	}

	if err := db.Exec(`DELETE FROM dialogue_chunks WHERE run_id = 'r_1'`).Error; err != nil {
		t.Fatal(err)
	}
	if n, err := ds.indexDialogueBatch(ctx); err != nil || n != 1 {
		t.Fatalf("删行后反查 = %d err=%v, want 1", n, err)
	}
	if got := testCountRows(t, db, &DialogueChunk{}, "run_id = ?", "r_1"); got != 1 {
		t.Fatalf("自愈后 r_1 chunk 数 = %d, want 1", got)
	}

	if err := ds.indexDialogueRun(ctx, unindexedRun{ID: "r_1", SessionID: "s_1"}); err != nil {
		t.Fatal(err)
	}
	if got := testCountRows(t, db, &DialogueChunk{}, "run_id = ?", "r_1"); got != 1 {
		t.Fatalf("upsert 后 r_1 chunk 数 = %d, want 1", got)
	}
}

func TestResetDialogueChunks(t *testing.T) {
	ctx := context.Background()
	db, ds := openDialogueDB(t)
	seedCompleteRun(t, db, "s_1", "r_1", "第一场", "")
	seedCompleteRun(t, db, "s_2", "r_2", "第二场", "")
	if n, err := ds.indexDialogueBatch(ctx); err != nil || n != 2 {
		t.Fatalf("首批 = %d err=%v, want 2", n, err)
	}
	removed, err := ds.ResetDialogueChunks(ctx)
	if err != nil || removed != 2 {
		t.Fatalf("ResetDialogueChunks = %d err=%v, want 2", removed, err)
	}
	if got := testCountRows(t, db, &DialogueChunk{}, "1 = 1"); got != 0 {
		t.Fatalf("清空后 chunk 数 = %d, want 0", got)
	}
	if n, err := ds.indexDialogueBatch(ctx); err != nil || n != 2 {
		t.Fatalf("重建批 = %d err=%v, want 2", n, err)
	}
	if got := testCountRows(t, db, &DialogueChunk{}, "1 = 1"); got != 2 {
		t.Fatalf("重建后 chunk 数 = %d, want 2", got)
	}
}

// 项目级联删除后的自愈方向（doc/84 §6.3 删除持久性）：会话被软删的 run 不再回索引——
// 否则 delete outbox 刚删掉的外部副本会被自愈重新 upsert 抵消（lifecycle 活体实证）。
func TestDialogueIndexerSkipsDeletedSessionRuns(t *testing.T) {
	ctx := context.Background()
	db, ds := openHybridDialogueDB(t)
	seedCompleteRun(t, db, "s_del", "r_del", "已删项目的一场", "ws_del")
	if n, err := ds.indexDialogueBatch(ctx); err != nil || n != 1 {
		t.Fatalf("首批 = %d err=%v, want 1", n, err)
	}

	// 模拟级联：端口删 chunk + 登记 delete，会话软删（同事务语义的两半）。
	if err := db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		return ds.OnWorkspaceDeleted(ctx, tx, "ws_del")
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.Exec(`UPDATE sessions SET deleted_at = now() WHERE id = 's_del'`).Error; err != nil {
		t.Fatal(err)
	}

	// 自愈扫描不得把这个 run 写回来：chunk 保持 0，也不新增 upsert 任务
	//（首批索引时已登记过一对 upsert，计数不得再涨）。
	upsertsBefore := testCountRows(t, db, &DialogueIndexJob{}, "run_id = ? AND kind = ?", "r_del", DialogueJobKindUpsert)
	if n, err := ds.indexDialogueBatch(ctx); err != nil || n != 0 {
		t.Fatalf("已删会话的 run 被重新索引 = %d err=%v, want 0", n, err)
	}
	if got := testCountRows(t, db, &DialogueChunk{}, "run_id = ?", "r_del"); got != 0 {
		t.Fatalf("chunk 被自愈写回 = %d, want 0", got)
	}
	if got := testCountRows(t, db, &DialogueIndexJob{}, "run_id = ? AND kind = ?", "r_del", DialogueJobKindUpsert); got != upsertsBefore {
		t.Fatalf("自愈新登记了 upsert 任务（%d → %d，会抵消 delete 收敛）", upsertsBefore, got)
	}

	// 未删会话的自愈不受影响：删 chunk 后下一轮照常写回。
	seedCompleteRun(t, db, "s_keep", "r_keep", "活着的一场", "ws_keep")
	if n, err := ds.indexDialogueBatch(ctx); err != nil || n != 1 {
		t.Fatalf("存活 run 首批 = %d err=%v, want 1", n, err)
	}
	if err := db.Exec(`DELETE FROM dialogue_chunks WHERE run_id = 'r_keep'`).Error; err != nil {
		t.Fatal(err)
	}
	if n, err := ds.indexDialogueBatch(ctx); err != nil || n != 1 {
		t.Fatalf("存活 run 自愈 = %d err=%v, want 1", n, err)
	}
}

func TestDialogueIndexerBatchCap(t *testing.T) {
	ctx := context.Background()
	db, ds := openDialogueDB(t)
	for i := 0; i < dialogueIndexBatch+2; i++ {
		rid := runengine.RunID("r_b" + string(rune('a'+i)))
		seedCompleteRun(t, db, runengine.SessionID("s_b"+string(rune('a'+i))), rid, "批量", "")
	}
	n, err := ds.indexDialogueBatch(ctx)
	if err != nil || n != dialogueIndexBatch {
		t.Fatalf("首批 = %d err=%v, want %d", n, err, dialogueIndexBatch)
	}
	n, err = ds.indexDialogueBatch(ctx)
	if err != nil || n != 2 {
		t.Fatalf("第二批 = %d err=%v, want 2", n, err)
	}
}