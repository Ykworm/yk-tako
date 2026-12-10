// Package app 是批次 1 的组合根：把 runengine 的通用存储层与对话检索侧
// 拼成可运行的 HTTP/Worker 实例，同时把迁移 hooks 收敛在一处。
package app

import (
	"context"
	"fmt"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"yk-tako-eino/internal/dialogue"
	"yk-tako-eino/internal/flow"
	"yk-tako-eino/internal/runengine"
)

// ComposeDialogue 装配 DialogueStore、召回组合器与事务端口（不含 HTTP 路由）。
func ComposeDialogue(ctx context.Context, db *gorm.DB, store *runengine.Store, tenantID, workspace string, counter runengine.TokenCounter) (*dialogue.DialogueStore, error) {
	rtCfg := dialogue.RuntimeConfig{
		RAG: store.RAG(), TenantID: tenantID, WorkspaceRoot: workspace,
	}
	ds := dialogue.NewDialogueStore(db, rtCfg, dialogue.DialogueRetrievalCfg{}, counter)
	ds.SetScopeReader(runengine.NewDialogueScope)

	store.SetWorkspaceDeletionPort(ds)
	store.SetSessionMovedPort(ds)

	comp := runengine.NewRecallComposer()
	if q := store.MemoryBlockQuery(); q != nil {
		comp.SetMemoryQuery(q)
	}
	// 线二对话召回的 push 注入已退役（doc/108，2026-12-04 用户拍板）：Composer 不再挂
	// dialogue 半边，每轮 run 起跑不发 ES/Milvus 查询。同一份 ds.RecallDialogue 改注入
	// search_dialogue 工具的检索口——检索链（hybrid/pg_search 分发、可见性口径、脱敏）
	// 原样复用，只是触发方从 Worker 起跑变成模型主动的工具调用。RAG=on 才注入；off 时
	// 工具不进工具面（与今天 SetDialogueQuery 的门控一致）。
	if store.RAG() {
		store.SetDialogueRecallPort(ds)
	}
	store.SetRecallComposer(comp)
	_ = ctx
	return ds, nil
}

// WireDialogueHTTP 在 Server 创建后注入五条对话路由处理函数。
func WireDialogueHTTP(srv *runengine.Server, store *runengine.Store, ds *dialogue.DialogueStore) {
	root := store.WorkspaceRoot()
	h := &dialogue.Handlers{
		DS: ds,
		BindRecall: func(c *gin.Context) (bool, runengine.DialogueScope) {
			return srv.BindRecallScope(c)
		},
		RequireUser: srv.RequireUser,
		VisibleWorkspace: func(ctx context.Context, workspaceID string, sc runengine.DialogueScope) (runengine.Workspace, error) {
			return store.VisibleProject(ctx, workspaceID, sc.TenantID, sc.UserID)
		},
		SessionInProject: func(ctx context.Context, sessionID runengine.SessionID, tenantID, workspaceID string) (bool, error) {
			return store.ChatSessionInWorkspace(ctx, sessionID, tenantID, workspaceID)
		},
		ProjectDirs: func(tenantID, workspaceID string) (container, content, runtime string, ready bool, version int, needsMigration bool, err error) {
			return runengine.ProjectLayoutDirs(root, tenantID, workspaceID)
		},
	}
	srv.SetDialogueHTTP(h.AttachHTTP())
}

// MigrationHooks 返回迁移 hooks（dialogue 实现 → runengine 形状）。
func MigrationHooks() runengine.MigrationHooks {
	return dialogue.DialogueMigrationHooks()
}

// OpenStore 在拨号前校验迁移 hooks，再委托 runengine.OpenStore（施工包 4.5）。
func OpenStore(ctx context.Context, redisAddr, pgDSN string, ttl, leaseTTL time.Duration, hooks runengine.MigrationHooks) (*runengine.Store, error) {
	if err := ValidateHooks(hooks); err != nil {
		return nil, err
	}
	store, err := runengine.OpenStore(ctx, redisAddr, pgDSN, ttl, leaseTTL, hooks)
	if err != nil {
		return nil, err
	}
	// D-G：flow 族 schema 由组合根在 core 迁移之后建（core 不得 import flow）。
	if err := flow.MigrateSchema(ctx, store.Postgres()); err != nil {
		_ = store.Close()
		return nil, fmt.Errorf("flow migrate: %w", err)
	}
	return store, nil
}

// Migrate 是 app 组合根的迁移入口：先 core 迁移，再 flow 迁移。
// D-G：schema ensure 上移到 app、先 core.Migrate 再 flow.Migrate、SQL 与顺序不变。
func Migrate(ctx context.Context, db *gorm.DB, hooks runengine.MigrationHooks) error {
	if err := runengine.MigrateSchema(ctx, db, hooks); err != nil {
		return err
	}
	if err := flow.MigrateSchema(ctx, db); err != nil {
		return fmt.Errorf("flow migrate: %w", err)
	}
	return nil
}

// ValidateHooks 校验三个 hook 都已设置。
func ValidateHooks(hooks runengine.MigrationHooks) error {
	if hooks.DialogueModels == nil {
		return fmt.Errorf("DialogueModels hook 未设置")
	}
	if hooks.DialogueConstraints == nil {
		return fmt.Errorf("DialogueConstraints hook 未设置")
	}
	if hooks.DialogueScopeIndex == nil {
		return fmt.Errorf("DialogueScopeIndex hook 未设置")
	}
	return nil
}
