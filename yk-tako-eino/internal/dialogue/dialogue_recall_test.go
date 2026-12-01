package dialogue

import (
	"context"
	"testing"

	"gorm.io/gorm"
)

// openRagDialogueDB：RAG 开 + pg_search 索引已建的 DialogueStore（召回两测的底座）。
func openRagDialogueDB(t *testing.T) (*gorm.DB, *DialogueStore) {
	t.Helper()
	db, ds := openDialogueDB(t)
	if err := db.Exec(`CREATE EXTENSION IF NOT EXISTS pg_search CASCADE`).Error; err != nil {
		t.Fatalf("CREATE EXTENSION pg_search: %v", err)
	}
	if err := ds.EnsureDialogueIndex(context.Background()); err != nil {
		t.Fatalf("EnsureDialogueIndex: %v", err)
	}
	return db, ds
}

// B3：@@@ 召回的排序、scope 过滤、条数上限与特殊字符安全（doc/29 §6.2）。
func TestRecallDialogueItems(t *testing.T) {
	ctx := context.Background()
	db, ds := openRagDialogueDB(t)
	addDialogueChunk(t, db, "r_a", "s_1", testWorkspaceRoot, "dev 库是 PostgreSQL 5433 端口，5433 是本机 dev 库")
	addDialogueChunk(t, db, "r_b", "s_1", testWorkspaceRoot, "迁移窗口那天旧实例只读到月底")
	addDialogueChunk(t, db, "r_c", "s_2", testWorkspaceRoot, "5433 端口已经确认")
	addDialogueChunk(t, db, "r_d", "s_3", testWorkspaceRoot, "这场对话和端口无关")
	addDialogueChunk(t, db, "r_out", "s_4", "/tmp/ws-other", "5433 端口在别的工作区")

	items, err := ds.recallDialogueItems(ctx, "5433")
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 2 {
		t.Fatalf("召回条数 = %d, want 2（scope 过滤 + 无关块不命中）", len(items))
	}
	for _, it := range items {
		if it.RunID == "r_out" {
			t.Fatalf("别的工作区块进了召回: %+v", items)
		}
	}
	if items[0].Score <= items[1].Score {
		t.Fatalf("score 未降序: %v", items)
	}

	if _, err := ds.recallDialogueItems(ctx, `: * " 5433`); err != nil {
		t.Fatalf("特殊字符查询: %v", err)
	}

	addDialogueChunk(t, db, "r_e", "s_5", testWorkspaceRoot, "5433 5433 又一次")
	addDialogueChunk(t, db, "r_f", "s_6", testWorkspaceRoot, "5433 再来一条")
	items, err = ds.recallDialogueItems(ctx, "5433")
	if err != nil || len(items) != dialogueRecallItemsMax {
		t.Fatalf("条数上限 = %d err=%v, want %d", len(items), err, dialogueRecallItemsMax)
	}
}

// B3：词面局限契约——库里有「周六」，用「周末」查 0 命中；生造词同样 0（doc/29 §6.3）。
func TestRecallLexicalGap(t *testing.T) {
	ctx := context.Background()
	db, ds := openRagDialogueDB(t)
	addDialogueChunk(t, db, "r_sat", "s_1", testWorkspaceRoot, "旧实例只读到月底，周六凌晨切到 5433。")

	items, err := ds.recallDialogueItems(ctx, "周末")
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 0 {
		t.Fatalf("「周末」应 0 命中，得 %+v", items)
	}
	items, err = ds.recallDialogueItems(ctx, "周六")
	if err != nil || len(items) != 1 {
		t.Fatalf("「周六」应 1 命中，得 %d err=%v", len(items), err)
	}
	items, err = ds.recallDialogueItems(ctx, "zzzqqqxyz")
	if err != nil || len(items) != 0 {
		t.Fatalf("生造词应 0 命中，得 %d err=%v", len(items), err)
	}
}