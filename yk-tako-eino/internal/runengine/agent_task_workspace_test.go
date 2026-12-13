// 本文件是工作区配置与存量迁移的确定性测试（doc/74 施工包 §12.1 第 1 组）：
// 配置校验词表、plan_hash 与旧计划逐字节兼容、单件转换带配置、旧库补列回填默认值。
package runengine

import (
	"testing"
	"time"
)



// TestPlanWorkspaceHashCompat 钉住幂等比对的兼容根基（doc/74 §4.2）：
// 省略配置、显式 shared 的计划，与 doc/74 之前同一份计划的 plan_hash 逐字节一致；
// isolated 与 verifyCommand 是真实内容，变了必须变哈希（否则真换配置被判成同一计划）。
func TestWorkspaceColumnsMigrationBackfill(t *testing.T) {
	store := newTestStore(t, 30*time.Second, 300*time.Second)
	db := store.db
	for _, ddl := range []string{
		`DROP INDEX IF EXISTS agent_orchestrations_publication`,
		`ALTER TABLE agent_orchestrations
			DROP COLUMN IF EXISTS workspace_mode,
			DROP COLUMN IF EXISTS verify_command,
			DROP COLUMN IF EXISTS publication_status,
			DROP COLUMN IF EXISTS publication_error_code,
			DROP COLUMN IF EXISTS publication_epoch,
			DROP COLUMN IF EXISTS published_at`,
		`ALTER TABLE workspaces
			DROP COLUMN IF EXISTS publication_orchestration_id,
			DROP COLUMN IF EXISTS publication_epoch,
			DROP COLUMN IF EXISTS touched_at`,
	} {
		if err := db.Exec(ddl).Error; err != nil {
			t.Fatalf("模拟旧库失败：%v\n%s", err, ddl)
		}
	}
	// 旧行不带任何新列（列已删，想带也带不了）。
	if err := db.Exec(`
INSERT INTO agent_orchestrations (id, tenant_id, workspace_id, source_session_id, goal, final_task_id, idempotency_key, created_at, updated_at)
VALUES ('or_legacy', 't1', 'ws1', 's1', '旧目标', 'at_legacy', 'k1', now(), now())`).Error; err != nil {
		t.Fatalf("插旧组行：%v", err)
	}
	if err := db.Exec(`
INSERT INTO workspaces (id, tenant_id, user_id, name, created_at)
VALUES ('ws_legacy', 't1', 'u1', '旧项目', now())`).Error; err != nil {
		t.Fatalf("插旧项目行：%v", err)
	}
	if err := autoMigrate(db); err != nil {
		t.Fatalf("重跑 migrate：%v", err)
	}
	var orch AgentOrchestration
	if err := db.Raw(`SELECT * FROM agent_orchestrations WHERE id = 'or_legacy'`).Scan(&orch).Error; err != nil {
		t.Fatalf("读回旧组：%v", err)
	}
	if orch.WorkspaceMode != "shared" || orch.VerifyCommand != "" ||
		orch.PublicationStatus != "" || orch.PublicationErrorCode != "" ||
		orch.PublicationEpoch != 0 || orch.PublishedAt != nil {
		t.Fatalf("旧组回填不对：%+v", orch)
	}
	var ws Workspace
	if err := db.Raw(`SELECT * FROM workspaces WHERE id = 'ws_legacy'`).Scan(&ws).Error; err != nil {
		t.Fatalf("读回旧项目：%v", err)
	}
	if ws.PublicationOrchestrationID != "" || ws.PublicationEpoch != 0 {
		t.Fatalf("旧项目回填不对：%+v", ws)
	}
	// touched_at（2026-11-30，doc/50 §2）：旧项目没有「动过」的概念，回填成 created_at
	// 当保守起点——列表里它排在「最近动过」那批的后面，不抢前排。
	if !ws.TouchedAt.Equal(ws.CreatedAt) {
		t.Fatalf("旧项目 touched_at 应回填为 created_at：touched=%v created=%v", ws.TouchedAt, ws.CreatedAt)
	}
	// 收紧也在 expand 步就地完成（GORM 不改存量列的可空性，见 expandWorkspaceTouchedAt）。
	var tightened bool
	if err := db.Raw(`SELECT is_nullable = 'NO' FROM information_schema.columns
		 WHERE table_schema = current_schema() AND table_name = 'workspaces' AND column_name = 'touched_at'`).
		Scan(&tightened).Error; err != nil {
		t.Fatalf("查 touched_at 可空性：%v", err)
	}
	if !tightened {
		t.Error("workspaces.touched_at 应回填后收紧成 NOT NULL")
	}
	// 新索引也要在重跑后存在（慢对账按它扫）。
	var n int64
	if err := db.Raw(`SELECT COUNT(*) FROM pg_indexes WHERE indexname = 'agent_orchestrations_publication'`).Scan(&n).Error; err != nil {
		t.Fatalf("查索引：%v", err)
	}
	if n != 1 {
		t.Fatalf("发布状态索引没建回来")
	}
}