package runengine

// 记忆内核挪走之后，留在本包的接线测试仍用原来的名字调用。
// 这些名字只存在于测试里：生产代码走 MemoryPorts，不 import yk-tako-mem/memory。

import (
	"context"
	"errors"
	"io/fs"
	"sync"
	"testing"
	"time"

	"github.com/Ykworm/yk-tako-mem/memory"
	"github.com/cloudwego/eino/components/model"
	"github.com/cloudwego/eino/components/tool"
	"gorm.io/gorm"
)

func init() {
	ApplyMemorySchema = func(db *gorm.DB) error { return memory.MigrateModels(db, "public") }
	ApplyMemoryViews = func(db *gorm.DB) error { return memory.EnsureMemoryViews(db, "public") }
	ApplyDurableMemorySchema = func(db *gorm.DB) error { return memory.MigrateModels(db, "") }
	ApplyDurableMemoryViews = func(db *gorm.DB) error { return memory.EnsureMemoryViews(db, "") }
	SetMemoryMigrationKit(
		func(db *gorm.DB) error { return memory.EnsureMemoryViews(db, "public") },
		memory.ParseMarkdownEntries,
		memory.MarkdownEntryRunes,
	)
}

type (
	MemoryItem      = memory.MemoryItem
	MemoryJob       = memory.MemoryJob
	MemoryConfig    = memory.MemoryConfig
	MemoryCandidate = memory.MemoryCandidate
)

const (
	memoryRecallItemsMax = 5
	memoryRecallRuneCap  = 600
)

func ptrTime(t time.Time) *time.Time { return &t }

func RenderMemoryBlock(items []MemoryCandidate) (string, int) {
	return memory.RenderMemoryBlock(items)
}

var memoryKits sync.Map

func (s *Store) ConfigureMemory(cfg MemoryConfig) {
	if cfg.TenantID == "" {
		cfg.TenantID = "default"
	}
	postrun := true
	if cfg.Postrun != nil {
		postrun = *cfg.Postrun
	}
	mc := memory.MemoryConfig{
		TenantID: cfg.TenantID, Workspace: cfg.Workspace,
		Extract: cfg.Extract, Recall: cfg.Recall,
		Mode: memory.MemoryMode(cfg.Mode), Postrun: &postrun,
	}
	svc, err := memory.New(s.Postgres(), mc, memory.Deps{
		Identity: func(ctx context.Context) (memory.Viewer, bool) {
			return memoryViewerFrom(ReadMemoryViewer(ctx)), true
		},
		Model: func(context.Context, string, string) (model.BaseChatModel, error) {
			return nil, memory.ErrModelUnwired
		},
		Runlog: engineRunlog{},
		Tenant: engineTenant{s},
		Files:  engineFiles{},
		Now:    func() time.Time { return time.Now().UTC() },
		Run: func(ctx context.Context) (memory.RunBox, bool) {
			runID, sessionID, seq, ok := MemoryRunFrom(ctx)
			if !ok {
				return memory.RunBox{}, false
			}
			return memory.RunBox{RunID: memory.RunID(runID), SessionID: memory.SessionID(sessionID), UserSeq: seq}, true
		},
		DDLLock: WithStartupDDLLock,
	})
	if err != nil {
		panic(err)
	}
	svc.ConfigureMemory(mc)
	mc = svc.MemoryConfig()
	s.SetMemoryRecall(mc.Recall)
	s.SetMemoryBlockQuery(func(ctx context.Context, query string) (string, int, error) {
		if !mc.Recall {
			return "", 0, nil
		}
		items, err := svc.RecallMemoryItems(ctx, query)
		if err != nil {
			return "", 0, err
		}
		block, n := memory.RenderMemoryBlock(items)
		return block, n, nil
	})
	s.SetMemoryPorts(testMemoryPorts(svc, mc))
	memoryKits.Store(s, svc)
}

func memoryViewerFrom(v MemoryViewer) memory.Viewer {
	return memory.Viewer{
		TenantID: v.TenantID, UserID: v.UserID, HasPrincipal: v.HasPrincipal,
		WorkspaceID: v.WorkspaceID, WorkspaceTenant: v.WorkspaceTenant,
		WorkspacePresent: v.WorkspacePresent, WorkspaceRootOK: v.WorkspaceRootOK,
		Scope: v.Scope, ScopeTenant: v.ScopeTenant, ScopeUser: v.ScopeUser, ScopeActive: v.ScopeActive,
	}
}

func memoryKit(s *Store) *memory.Service {
	v, ok := memoryKits.Load(s)
	if !ok || v == nil {
		panic("ConfigureMemory 还没装上记忆内核")
	}
	return v.(*memory.Service)
}

func (s *Store) WriteMemoryItems(ctx context.Context, items []MemoryItem) (memory.MemoryWriteResult, error) {
	return memoryKit(s).WriteMemoryItems(ctx, items)
}

func (s *Store) RecallMemoryItems(ctx context.Context, query string) ([]MemoryCandidate, error) {
	return memoryKit(s).RecallMemoryItems(ctx, query)
}

func (s *Store) ListMemoryItems(ctx context.Context, layer, state string, limit int) ([]MemoryItem, error) {
	return memoryKit(s).ListMemoryItems(ctx, layer, state, limit)
}

func (s *Store) EnsureMemoryIndexes(ctx context.Context) error {
	return memoryKit(s).EnsureMemoryIndexes(ctx)
}

func installDefaultMemory(s *Store) {
	if s == nil {
		return
	}
	root := s.WorkspaceRoot()
	if root == "" {
		root = "/tmp/ws-test"
	}
	off := false
	s.ConfigureMemory(MemoryConfig{
		TenantID: "default", Workspace: root,
		Extract: false, Recall: false, Mode: MemoryModePipeline, Postrun: &off,
	})
}

func newMemoryStore(t *testing.T) *Store {
	t.Helper()
	s := newTestStore(t, testLease, testTTL)
	s.ConfigureMemory(MemoryConfig{
		TenantID: "default", Workspace: "/tmp/ws-test",
		Extract: true, Recall: true, Mode: MemoryModePipeline,
	})
	return s
}

func newRecallStore(t *testing.T) *Store {
	t.Helper()
	s := newMemoryStore(t)
	if err := s.db.Exec(`CREATE EXTENSION IF NOT EXISTS pg_search CASCADE`).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.EnsureMemoryIndexes(context.Background()); err != nil {
		t.Fatal(err)
	}
	comp := NewRecallComposer()
	comp.SetMemoryQuery(s.MemoryBlockQuery())
	s.SetRecallComposer(comp)
	return s
}

type engineRunlog struct{}

func (engineRunlog) EvidenceTime(ctx context.Context, db *gorm.DB, runID memory.RunID, seq int64) (time.Time, bool, error) {
	return MemoryEvidenceAt(ctx, db, RunID(runID), seq)
}

func (engineRunlog) Window(ctx context.Context, db *gorm.DB, anchor memory.RunlogAnchor, n int) ([]memory.RunlogLine, error) {
	rows, err := MemoryRunlogWindow(ctx, db, RunID(anchor.RunID), anchor.Seq, n)
	return engineLines(rows), err
}

func (engineRunlog) Trajectory(ctx context.Context, db *gorm.DB, runID memory.RunID) ([]memory.RunlogLine, error) {
	rows, err := MemoryRunlogTrajectory(ctx, db, RunID(runID))
	return engineLines(rows), err
}

func engineLines(rows []MemoryRunlogLine) []memory.RunlogLine {
	out := make([]memory.RunlogLine, 0, len(rows))
	for _, row := range rows {
		out = append(out, memory.RunlogLine{
			Role: row.Role, Content: row.Content, Agent: row.Agent, Seq: row.Seq, CreatedAt: row.CreatedAt,
		})
	}
	return out
}

type engineTenant struct{ store *Store }

func (t engineTenant) ResidentRunes(ctx context.Context, tenantID string) (int, error) {
	return t.store.MemoryResidentRunes(ctx, tenantID)
}

type engineFiles struct{}

func (engineFiles) UserDir(ctx context.Context, root, tenantID, userID string) (string, error) {
	return MemoryUserDir(root, tenantID, userID)
}

func (engineFiles) ProjectMemoryDir(ctx context.Context, root, tenantID, workspaceID string) (string, error) {
	return MemoryProjectDir(root, tenantID, workspaceID)
}

func (engineFiles) Lock(ctx context.Context, root string, keys ...string) (func(), error) {
	return MemoryLock(ctx, root, keys...)
}

func (engineFiles) WriteAtomic(path string, data []byte, perm fs.FileMode) error {
	return MemoryWriteAtomic(path, data, perm)
}

func testMemoryPorts(svc *memory.Service, cfg memory.MemoryConfig) MemoryPorts {
	return MemoryPorts{
		Markdown:      cfg.Mode == memory.MemoryModeMarkdown,
		PostrunActive: cfg.Extract && cfg.PostrunEnabled() && cfg.Workspace != "",
		RegisterPostrun: func(ctx context.Context, tx *gorm.DB, job PostrunJob) error {
			return svc.RegisterPostrun(ctx, tx, memory.PostrunJob{
				RunID: memory.RunID(job.RunID), SessionID: memory.SessionID(job.SessionID),
				TenantID: job.TenantID, DefaultTenant: job.DefaultTenant,
				UserID: job.UserID, Workspace: job.Workspace,
			})
		},
		OnWorkspaceDeleted: func(ctx context.Context, tx *gorm.DB, workspaceID string) error {
			return svc.DeleteWorkspaceMemories(ctx, tx, workspaceID)
		},
		TruncateAll: func(ctx context.Context, tx *gorm.DB) error {
			return svc.TruncateAll(ctx, tx)
		},
		Tools: func() ([]tool.BaseTool, error) {
			return svc.Tools()
		},
		Snapshot: svc.Snapshot,
		ListItems: func(ctx context.Context, layer, state string, limit int) ([]MemoryItemDTO, error) {
			rows, err := svc.ListMemoryItems(ctx, layer, state, limit)
			return linkItems(rows), linkMode(err)
		},
		ListJobs: func(ctx context.Context, runID RunID) ([]MemoryJobDTO, error) {
			rows, err := svc.ListMemoryJobs(ctx, memory.RunID(runID))
			return linkJobs(rows), linkMode(err)
		},
		Seed: func(ctx context.Context, seed DevMemorySeed) (string, error) {
			return svc.SeedMemoryFact(ctx, memory.MemorySeed{
				Layer: seed.Layer, Scope: seed.Scope, State: seed.State,
				Content: seed.Content, Quote: seed.Quote, WorkspaceID: seed.WorkspaceID,
			})
		},
		ReadFile: func(ctx context.Context, root, target, tenantID, userID, workspaceID string) (DevMemoryFileData, error) {
			data, err := svc.ReadDevMemoryFile(ctx, root, target, tenantID, userID, workspaceID)
			if errors.Is(err, memory.ErrMemoryFileID) {
				return DevMemoryFileData{}, ErrMemoryFileID
			}
			if err != nil {
				return DevMemoryFileData{}, err
			}
			return DevMemoryFileData{
				Target: data.Target, FileName: data.FileName, Content: data.Content,
				UsedRunes: data.UsedRunes, Cap: data.Cap, EntryCount: data.EntryCount,
				UsageKnown: data.UsageKnown, ParseError: data.ParseError,
			}, nil
		},
		ListDiag: func(ctx context.Context, tenantID, userID, workspaceID string, filter MemoryDiagFilter, limit, offset int) ([]MemoryItemDTO, int64, error) {
			rows, total, err := svc.ListWorkspaceMemoryItems(ctx, tenantID, userID, workspaceID, memory.DiagnosticFilter{
				Layer: filter.Layer, Scope: filter.Scope, State: filter.State,
			}, limit, offset)
			return linkItems(rows), total, linkMode(err)
		},
		DeleteDiag: func(ctx context.Context, tenantID, userID, workspaceID string, ids []string) ([]string, []MemoryDeleteSkip, error) {
			deleted, skipped, err := svc.RemoveVisibleMemoryItems(ctx, tenantID, userID, workspaceID, ids)
			out := make([]MemoryDeleteSkip, 0, len(skipped))
			for _, sk := range skipped {
				out = append(out, MemoryDeleteSkip{ID: sk.ID, Reason: sk.Reason})
			}
			return deleted, out, linkMode(err)
		},
		Batch: func(ctx context.Context, tenantID, userID, workspace string, items []BatchMemoryItem) (int, int, error) {
			in := make([]memory.BatchMemoryItem, len(items))
			for i, it := range items {
				in[i] = memory.BatchMemoryItem{
					Content: it.Content, Layer: it.Layer, Scope: it.Scope, Quote: it.Quote,
					Source: it.Source, State: it.State, ValidFrom: it.ValidFrom,
					ExpiresAt: it.ExpiresAt, CreatedAt: it.CreatedAt, EvidenceAt: it.EvidenceAt,
				}
			}
			res, err := svc.BatchInsertMemoryItems(ctx, tenantID, userID, workspace, in)
			return res.Written, res.Rejected, linkMode(err)
		},
		Remember: func(ctx context.Context, tenantID, userID, workspace string, messages []RememberMessage, evidenceAt time.Time) (int, int, int, error) {
			in := make([]memory.RememberMessage, len(messages))
			for i, m := range messages {
				in[i] = memory.RememberMessage{Role: m.Role, Content: m.Content}
			}
			res, err := svc.Remember(ctx, tenantID, userID, workspace, in, evidenceAt, nil, nil)
			return res.Entries, res.ItemsWritten, res.Actions, linkMode(err)
		},
	}
}

func linkMode(err error) error {
	if errors.Is(err, memory.ErrMemoryModeUnsupported) {
		return ErrMemoryModeUnsupported
	}
	return err
}

func linkItems(rows []memory.MemoryItem) []MemoryItemDTO {
	out := make([]MemoryItemDTO, 0, len(rows))
	for _, it := range rows {
		out = append(out, MemoryItemDTO{
			ID: it.ID, Layer: it.Layer, Scope: it.Scope, State: it.State, Workspace: it.Workspace,
			Content: it.Content, Quote: it.Quote, Source: it.Source,
			SourceSessionID: SessionID(it.SourceSessionID), SourceRunID: RunID(it.SourceRunID),
			SourceSeq: it.SourceSeq, SupersededBy: it.SupersededBy, ConflictWith: it.ConflictWith,
			ValidFrom: it.ValidFrom, ExpiresAt: it.ExpiresAt, CreatedAt: it.CreatedAt, UpdatedAt: it.UpdatedAt,
			LeftActiveAt: it.LeftActiveAt, RemovedAt: it.RemovedAt, EvidenceAt: it.EvidenceAt,
		})
	}
	return out
}

func linkJobs(rows []memory.MemoryJob) []MemoryJobDTO {
	out := make([]MemoryJobDTO, 0, len(rows))
	for _, j := range rows {
		target := ""
		if j.TargetLayer != nil {
			target = *j.TargetLayer
		}
		out = append(out, MemoryJobDTO{
			ID: j.ID, RunID: RunID(j.RunID), Kind: j.Kind, TargetLayer: target,
			Status: j.Status, Attempts: j.Attempts, ClaimEpoch: j.ClaimEpoch,
			LeaseUntil: j.LeaseUntil, NextAttemptAt: j.NextAttemptAt, LastError: j.LastError,
			CreatedAt: j.CreatedAt, UpdatedAt: j.UpdatedAt,
		})
	}
	return out
}
