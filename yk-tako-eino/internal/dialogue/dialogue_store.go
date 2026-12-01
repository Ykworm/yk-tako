package dialogue

import (
	"context"
	"fmt"
	"strings"
	"sync/atomic"

	"gorm.io/gorm"

	"yk-tako-eino/internal/runengine"
)

// RuntimeConfig 是对话检索启动期抄写的配置（一次写入，不读 MemoryConfig）。
type RuntimeConfig struct {
	RAG           bool
	TenantID      string
	WorkspaceRoot string
}

// DialogueRetrievalCfg 是 hybrid 与 embedding 模型配置（对应原 dialogueRetrievalCfg）。
type DialogueRetrievalCfg struct {
	Hybrid         bool
	EmbeddingModel string
}

// DialogueStore 是对话检索与混合检索的存储层。
type DialogueStore struct {
	db                *gorm.DB
	cfg               RuntimeConfig
	dialogueRetrieval DialogueRetrievalCfg
	dialogueRuntime   atomic.Pointer[dialogueHybridRuntime]
	counter           runengine.TokenCounter
	scope             func(context.Context) runengine.DialogueScope
}

// NewDialogueStore 构造对话检索 Store。
func NewDialogueStore(db *gorm.DB, cfg RuntimeConfig, retrieval DialogueRetrievalCfg, counter runengine.TokenCounter) *DialogueStore {
	return &DialogueStore{db: db, cfg: cfg, dialogueRetrieval: retrieval, counter: counter}
}

// SetScopeReader 由 app 注入 runengine.NewDialogueScope。
func (s *DialogueStore) SetScopeReader(fn func(context.Context) runengine.DialogueScope) {
	s.scope = fn
}

func (s *DialogueStore) scopeFrom(ctx context.Context) runengine.DialogueScope {
	if s.scope != nil {
		return s.scope(ctx)
	}
	return runengine.NewDialogueScope(ctx)
}

// DialogueMigrationHooks 返回三段 DDL hook。
func DialogueMigrationHooks() runengine.MigrationHooks {
	return runengine.MigrationHooks{
		DialogueModels:      ensureDialogueModels,
		DialogueConstraints: ensureDialogueConstraints,
		DialogueScopeIndex:  alignDialogueScopeIndex,
	}
}

func ensureDialogueModels(db *gorm.DB) error {
	return db.AutoMigrate(&DialogueChunk{}, &DialogueIndexJob{}, &DialogueRetrievalPointer{})
}

func ensureDialogueConstraints(db *gorm.DB) error {
	for _, ddl := range []string{
		`ALTER TABLE dialogue_index_jobs DROP CONSTRAINT IF EXISTS dialogue_index_jobs_status_ck`,
		`ALTER TABLE dialogue_index_jobs ADD CONSTRAINT dialogue_index_jobs_status_ck
		   CHECK (status IN ('pending', 'running', 'done', 'failed'))`,
		`ALTER TABLE dialogue_index_jobs DROP CONSTRAINT IF EXISTS dialogue_index_jobs_target_ck`,
		`ALTER TABLE dialogue_index_jobs ADD CONSTRAINT dialogue_index_jobs_target_ck
		   CHECK (target IN ('es', 'milvus'))`,
		`ALTER TABLE dialogue_index_jobs DROP CONSTRAINT IF EXISTS dialogue_index_jobs_kind_ck`,
		`ALTER TABLE dialogue_index_jobs ADD CONSTRAINT dialogue_index_jobs_kind_ck
		   CHECK (kind IN ('upsert', 'delete', 'move'))`,
	} {
		if err := db.Exec(ddl).Error; err != nil {
			return err
		}
	}
	return nil
}

func alignDialogueScopeIndex(db *gorm.DB) error {
	var def string
	if err := db.Raw(
		`SELECT COALESCE((SELECT indexdef FROM pg_indexes
		   WHERE schemaname = current_schema() AND indexname = 'dialogue_chunks_scope'), '')`).
		Scan(&def).Error; err != nil {
		return fmt.Errorf("读 dialogue_chunks_scope 定义: %w", err)
	}
	if strings.Contains(def, "(tenant_id, user_id, workspace)") {
		return nil
	}
	if err := db.Exec(`DROP INDEX IF EXISTS dialogue_chunks_scope`).Error; err != nil {
		return fmt.Errorf("重建 dialogue_chunks_scope（DROP）: %w", err)
	}
	if err := db.Exec(`CREATE INDEX dialogue_chunks_scope ON dialogue_chunks (tenant_id, user_id, workspace)`).Error; err != nil {
		return fmt.Errorf("重建 dialogue_chunks_scope（CREATE）: %w", err)
	}
	return nil
}

// DB 返回底层 GORM 连接（组合根/离线重建）。
func (s *DialogueStore) DB() *gorm.DB { return s.db }

// ConfigureRetrieval 写入 hybrid 运行配置。
func (s *DialogueStore) ConfigureRetrieval(hybrid bool, embeddingModel string) {
	s.dialogueRetrieval = DialogueRetrievalCfg{Hybrid: hybrid, EmbeddingModel: embeddingModel}
}

// ConfigureDialogueRetrieval 是 ConfigureRetrieval 的别名。
func (s *DialogueStore) ConfigureDialogueRetrieval(hybrid bool, model string) {
	s.ConfigureRetrieval(hybrid, model)
}

func (s *DialogueStore) attachDialogueRuntime(rt *dialogueHybridRuntime) {
	s.dialogueRuntime.Store(rt)
}

func (s *DialogueStore) dialogueHybrid() *dialogueHybridRuntime {
	return s.dialogueRuntime.Load()
}

// OnWorkspaceDeleted 实现 runengine.WorkspaceDeletionPort。
func (s *DialogueStore) OnWorkspaceDeleted(ctx context.Context, tx *gorm.DB, workspaceID string) error {
	if s.dialogueRetrieval.Hybrid {
		var runs []struct {
			RunID string
			SessionID string
			TenantID  string
			UserID    string
		}
		if err := tx.WithContext(ctx).Raw(
			`SELECT c.run_id, c.session_id, c.tenant_id, c.user_id
			  FROM dialogue_chunks c
			  JOIN runs r ON r.id = c.run_id
			 WHERE r.workspace_id = ?`, workspaceID).Scan(&runs).Error; err != nil {
			return err
		}
		for _, run := range runs {
			if _, err := registerDialogueIndexJobs(ctx, tx, DialogueIndexEventSpec{
				RunID:          runengine.RunID(run.RunID),
				SessionID:      runengine.SessionID(run.SessionID),
				TenantID:       run.TenantID,
				UserID:         run.UserID,
				WorkspaceID:    workspaceID,
				Kind:           DialogueJobKindDelete,
				EmbeddingModel: "",
			}); err != nil {
				return err
			}
		}
	}
	return tx.WithContext(ctx).Exec(
		`DELETE FROM dialogue_chunks WHERE run_id IN (SELECT id FROM runs WHERE workspace_id = ?)`,
		workspaceID).Error
}

// OnSessionMoved 实现 runengine.SessionMovedPort。
func (s *DialogueStore) OnSessionMoved(ctx context.Context, tx *gorm.DB, sessionID runengine.SessionID, workspaceID string) error {
	if !s.dialogueRetrieval.Hybrid {
		return nil
	}
	var chunkRows []struct {
		RunID string
		TenantID string
		UserID   string
	}
	if err := tx.WithContext(ctx).Raw(
		`SELECT run_id, tenant_id, user_id FROM dialogue_chunks WHERE session_id = ?`, sessionID).Scan(&chunkRows).Error; err != nil {
		return err
	}
	for _, row := range chunkRows {
		if _, err := registerDialogueIndexJobs(ctx, tx, DialogueIndexEventSpec{
			RunID:       runengine.RunID(row.RunID),
			SessionID:   sessionID,
			TenantID:    row.TenantID,
			UserID:      row.UserID,
			WorkspaceID: workspaceID,
			Kind:        DialogueJobKindMove,
		}); err != nil {
			return err
		}
	}
	return nil
}