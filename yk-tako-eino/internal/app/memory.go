package app

import (
	"context"
	"errors"
	"io/fs"
	"time"

	"github.com/Ykworm/yk-tako-mem/memory"
	"github.com/Ykworm/yk-tako-mem/modelconfig"
	"github.com/cloudwego/eino/components/model"
	"github.com/cloudwego/eino/components/tool"
	"gorm.io/gorm"

	"yk-tako-eino/internal/runengine"
)

// memorySchema 是记忆产品的表所在的 schema（doc/109 §9.5；tm 第二包 M2）：
// 记忆库只有一份、宿主是 tako 时 tm 连同一个 database，两套表按 schema 分开——
// 记忆产品的表（内核两张、空间登记表、调用日志、空间表）在 tm，
// 宿主自己的表（含 modelconfig 的真源表）留在原处。durable（SQLite）不用 schema。
const memorySchema = "tm"

func init() {
	// 离线互切入口（-memory-migrate-to）的 SQL 也要落在同一 schema（doc/109 遗留补：
	// 裸表名原本只按 public 找，升级过的库上一跑就炸）。
	runengine.MemorySchemaName = memorySchema
	// 先搬后建：老库的表还在 public 时一次性搬进 tm（幂等，advisory lock 串行），再补迁移。
	runengine.ApplyMemorySchema = func(db *gorm.DB) error {
		if err := memory.MigrateTablesToSchema(db, memorySchema); err != nil {
			return err
		}
		return memory.MigrateModels(db, memorySchema)
	}
	runengine.ApplyMemoryViews = func(db *gorm.DB) error { return memory.EnsureMemoryViews(db, memorySchema) }
	runengine.ApplyDurableMemorySchema = func(db *gorm.DB) error { return memory.MigrateModels(db, "") }
	runengine.ApplyDurableMemoryViews = func(db *gorm.DB) error { return memory.EnsureMemoryViews(db, "") }
	// 索引空间登记表（doc/109 M6）。只在 PG 形态建——向量臂和 Redpanda 一样不在 durable 形态里。
	runengine.ApplyMemoryVectorSchema = func(db *gorm.DB) error { return memory.MigrateVectorSpaces(db, memorySchema) }
	// 索引空间的建表 + 建索引 + 写登记（一步做完、幂等）。
	// 空间号由 modelconfig.SpaceID 决定——宿主与内核算出的是同一个值。
	runengine.ApplyMemoryEnsureSpace = func(ctx context.Context, db *gorm.DB, in modelconfig.EnsureSpaceInput) (string, error) {
		info, err := memory.EnsureSpace(ctx, db, memorySchema, memory.SpaceSpec{
			SpaceID: modelconfig.SpaceID(in.Ref, in.BaseURL),
			Ref:     in.Ref,
			BaseURL: in.BaseURL,
			Dim:     in.Dim,
		})
		if err != nil {
			return "", err
		}
		return info.SpaceID, nil
	}
	runengine.SetMemoryMigrationKit(
		func(db *gorm.DB) error { return memory.EnsureMemoryViews(db, memorySchema) },
		memory.ParseMarkdownEntries,
		memory.MarkdownEntryRunes,
	)
}

// MemorySetup 是启动期从环境和旗标抄来的记忆开关。ModeRaw 是 TAKO_MEMORY_MODE 原文。
type MemorySetup struct {
	ModeRaw   string
	TenantID  string
	Workspace string
	Extract   bool
	Recall    bool
	Postrun   bool
	RAG       bool
	Durable   bool
	// Window 是**抽取模型**的上下文窗（token）。0 = 没声明 → 内核按参考窗 64k 算。
	// 预算 = 窗 × 占用率（0.5）；声明了才准（施工包「抽取输入分批」§3）。
	Window int
}

// MemoryRuntime 是装好的记忆内核。消费者和索引仍由 main 按原来的顺序调用。
type MemoryRuntime struct {
	svc   *memory.Service
	cfg   memory.MemoryConfig
	glue  *memoryGlue
	store *runengine.Store
}

type counterAdapter struct{ n runengine.TokenCounter }

func (c counterAdapter) Count(text string) int {
	if c.n == nil {
		return 0
	}
	return c.n.Count(text)
}

type memoryGlue struct {
	getModel memory.MemoryModelFunc
	counter  memory.TokenCounter
	wake     memory.MemoryWakeFunc
}

// Service 把内核交给测试和召回接线。生产路径走端口，不把 *Service 交给引擎。
func (r *MemoryRuntime) Service() *memory.Service {
	if r == nil {
		return nil
	}
	return r.svc
}

// Config 返回已经按 markdown / durable 收过口的配置。
func (r *MemoryRuntime) Config() memory.MemoryConfig {
	if r == nil {
		return memory.MemoryConfig{}
	}
	return r.cfg
}

// EnsureIndexes 建视图和 BM25 索引，并对登记表里的每个索引空间**自愈**一次
// （库被恢复、表被误删时把空间表与 HNSW 索引补回来；doc/109 §9.3）。
func (r *MemoryRuntime) EnsureIndexes(ctx context.Context) error {
	if err := r.svc.EnsureMemoryIndexes(ctx); err != nil {
		return err
	}
	return r.svc.EnsureKnownSpaces(ctx)
}

// SetExtractor 记下启动时的抽取模型。Remember 在 HTTP 进来时才用，可以晚于 ComposeMemory。
func (r *MemoryRuntime) SetExtractor(getModel func(context.Context) (model.BaseChatModel, error), counter runengine.TokenCounter) {
	if r == nil || r.glue == nil {
		return
	}
	r.glue.getModel = getModel
	r.glue.counter = counterAdapter{counter}
}

// StartConsumer 起抽取消费者，并把叫醒函数交给已经装上的 Tools。
func (r *MemoryRuntime) StartConsumer(ctx context.Context, getModel func(context.Context) (model.BaseChatModel, error), counter runengine.TokenCounter, suffix string) (func(), error) {
	var counted memory.TokenCounter
	if counter != nil {
		counted = counterAdapter{counter}
	}
	stop, wake, err := memory.StartMemoryConsumer(ctx, r.svc, getModel, counted, suffix)
	if err != nil {
		return nil, err
	}
	r.glue.wake = wake
	r.glue.getModel = getModel
	r.glue.counter = counted
	return stop, nil
}

// ComposeMemory 造内核、把口装进 Store。迁移仍由引擎在原来的位置调用。
func ComposeMemory(store *runengine.Store, setup MemorySetup) (*MemoryRuntime, error) {
	mode, err := memory.ParseMemoryMode(setup.ModeRaw)
	if err != nil {
		return nil, err
	}
	postrun := setup.Postrun
	cfg := memory.MemoryConfig{
		TenantID:  setup.TenantID,
		Workspace: setup.Workspace,
		Extract:   setup.Extract,
		Recall:    setup.Recall,
		Mode:      mode,
		Postrun:   &postrun,
		// 抽取模型的上下文窗（0 = 没声明 → 内核按参考窗 64k 算预算）。
		Window: setup.Window,
	}
	if cfg.TenantID == "" {
		cfg.TenantID = "default"
	}
	// 记忆产品的表在 tm schema（doc/109 §9.5；durable/SQLite 由 schemaOf 收成空前缀）。
	if !setup.Durable {
		cfg.Schema = memorySchema
	}
	if cfg.Mode == memory.MemoryModeMarkdown || setup.Durable {
		cfg.Extract = false
		cfg.Recall = false
		off := false
		cfg.Postrun = &off
	}
	rag := setup.RAG
	if setup.Durable {
		rag = false
	}
	store.SetRAG(rag)
	store.SetMemoryRecall(cfg.Recall)

	glue := &memoryGlue{}
	svc, err := memory.New(store.Postgres(), cfg, memoryDeps(store))
	if err != nil {
		return nil, err
	}
	rt := &MemoryRuntime{svc: svc, cfg: cfg, glue: glue, store: store}
	store.SetMemoryPorts(memoryPorts(svc, glue, cfg))
	store.SetMemoryBlockQuery(func(ctx context.Context, query string) (string, int, error) {
		if !cfg.Recall {
			return "", 0, nil
		}
		// 带缺口计数（向量臂 D 块）：有记忆还没算好向量时，召回块里要如实标注，
		// 不许静默少——跨语言提问词面那路救不回来，模型把残缺候选当全集就会答错。
		res, err := svc.RecallMemoryItemsWithGap(ctx, query)
		if err != nil {
			return "", 0, err
		}
		block, n := memory.RenderMemoryBlockWithGap(res.Items, res.MissingVectors)
		return block, n, nil
	})
	return rt, nil
}

func memoryDeps(store *runengine.Store) memory.Deps {
	return memory.Deps{
		Identity: func(ctx context.Context) (memory.Viewer, bool) {
			return viewerFrom(runengine.ReadMemoryViewer(ctx)), true
		},
		Model: func(ctx context.Context, tenantID, userID string) (model.BaseChatModel, error) {
			chat, err := store.ResolveTenantMemoryModel(ctx, tenantID, userID)
			if errors.Is(err, runengine.ErrTenantModelsUnwired) {
				return nil, memory.ErrModelUnwired
			}
			return chat, err
		},
		Runlog: hostRunlog{},
		Tenant: tenantPort{store: store},
		Files:  hostFiles{},
		Now:    func() time.Time { return time.Now().UTC() },
		Run: func(ctx context.Context) (memory.RunBox, bool) {
			runID, sessionID, seq, ok := runengine.MemoryRunFrom(ctx)
			if !ok {
				return memory.RunBox{}, false
			}
			return memory.RunBox{RunID: memory.RunID(runID), SessionID: memory.SessionID(sessionID), UserSeq: seq}, true
		},
		DDLLock: runengine.WithStartupDDLLock,
		// 「请求装不下窗」的判据：**宿主那份才是权威**（overflow.go 的 24 条命中表，
		// 照抄 WeKnora）。内核拿它做**预算减半重试**——窗没声明不该让整场白跑。
		Overflow: runengine.IsOverflowError,
		// ── M6：向量臂 ──
		//
		// Embedder 给一位用户取他此刻生效的 embedding 客户端与它所属的索引空间身份；
		// 没配 embedding 时 ok=false——内核退回纯词面，行为与今天一致。
		Embedder: func(ctx context.Context, tenantID, userID string) (memory.EmbeddingClient, memory.EmbeddingIdentity, bool, error) {
			plan, ok, err := runengine.ResolveEmbeddingPlan(ctx, store, tenantID, userID)
			if err != nil || !ok {
				return nil, memory.EmbeddingIdentity{}, false, err
			}
			client := memory.NewEmbedder(memory.EmbedConfig{
				BaseURL: plan.ClientBaseURL,
				APIKey:  plan.APIKey,
				Model:   plan.Model,
			})
			return client, memory.EmbeddingIdentity{
				Ref:     plan.SpaceRef,
				BaseURL: plan.SpaceBaseURL,
				// 级别与指纹只有宿主知道（内核的模型配置真源在宿主那边）：
				// 调用日志要这两样（doc/109 §7.6），宿主在递进来时一并给上。
				Level: plan.Level,
				KeyFP: plan.KeyFP,
			}, true, nil
		},
		// Spaces 回答「这个租户里谁在用 embedding、都在哪些空间」。
		Spaces: memorySpacesPort{store: store},
		// Workspaces 列一位用户可见的项目（补算要把项目域一起补）。
		Workspaces: func(ctx context.Context, tenantID, userID string) ([]string, error) {
			return runengine.ListUserWorkspaces(ctx, store, tenantID, userID)
		},
		// Index 是向量索引的存放处：第一包只有 PG 一份实现。
		Index: memory.NewPGVectorIndex(store.Postgres(), memorySchema),
		// ── M7：模型调用日志 ──
		//
		// 内核自己发出去的调用（向量化）从这一个口交出来；
		// 落库口由 app.ComposeCallLog 指过来（runengine.ModelCallSink）。
		// 没指 = 不记（测试与没装这一套的部署）。
		Calls: func(c memory.ModelCall) {
			sink := runengine.ModelCallSink
			if sink == nil {
				return
			}
			// 内核这个口不带 ctx（它的形状是 M6 定下的）：落库只需要一个能取消的 ctx，
			// 这里用后台 ctx——写失败只打一条日志，不影响内核那一路。
			_ = sink(context.Background(), callRecordFrom(c))
		},
	}
}

// memorySpacesPort 把宿主那侧「这个租户里谁在用 embedding」的答案包成内核的端口。
type memorySpacesPort struct{ store *runengine.Store }

func (p memorySpacesPort) EmbeddingSpaces(ctx context.Context, tenantID, actorUserID string) ([]memory.SpaceInfo, error) {
	spaces, err := runengine.TenantEmbeddingSpaces(ctx, p.store, tenantID, actorUserID)
	if err != nil {
		return nil, err
	}
	out := make([]memory.SpaceInfo, 0, len(spaces))
	for _, sp := range spaces {
		out = append(out, memory.SpaceInfo{SpaceID: sp.SpaceID, Ref: sp.Ref, BaseURL: sp.BaseURL})
	}
	return out, nil
}

func viewerFrom(v runengine.MemoryViewer) memory.Viewer {
	return memory.Viewer{
		TenantID:         v.TenantID,
		UserID:           v.UserID,
		HasPrincipal:     v.HasPrincipal,
		WorkspaceID:      v.WorkspaceID,
		WorkspaceTenant:  v.WorkspaceTenant,
		WorkspacePresent: v.WorkspacePresent,
		WorkspaceRootOK:  v.WorkspaceRootOK,
		Scope:            v.Scope,
		ScopeTenant:      v.ScopeTenant,
		ScopeUser:        v.ScopeUser,
		ScopeActive:      v.ScopeActive,
	}
}

type hostRunlog struct{}

func (hostRunlog) EvidenceTime(ctx context.Context, db *gorm.DB, runID memory.RunID, seq int64) (time.Time, bool, error) {
	return runengine.MemoryEvidenceAt(ctx, db, runengine.RunID(runID), seq)
}

func (hostRunlog) Window(ctx context.Context, db *gorm.DB, anchor memory.RunlogAnchor, n int) ([]memory.RunlogLine, error) {
	rows, err := runengine.MemoryRunlogWindow(ctx, db, runengine.RunID(anchor.RunID), anchor.Seq, n)
	if err != nil {
		return nil, err
	}
	return runlogFrom(rows), nil
}

func (hostRunlog) Trajectory(ctx context.Context, db *gorm.DB, runID memory.RunID) ([]memory.RunlogLine, error) {
	rows, err := runengine.MemoryRunlogTrajectory(ctx, db, runengine.RunID(runID))
	if err != nil {
		return nil, err
	}
	return runlogFrom(rows), nil
}

func runlogFrom(rows []runengine.MemoryRunlogLine) []memory.RunlogLine {
	out := make([]memory.RunlogLine, 0, len(rows))
	for _, row := range rows {
		out = append(out, memory.RunlogLine{
			Role: row.Role, Content: row.Content, Agent: row.Agent, Seq: row.Seq, CreatedAt: row.CreatedAt,
		})
	}
	return out
}

type tenantPort struct{ store *runengine.Store }

func (t tenantPort) ResidentRunes(ctx context.Context, tenantID string) (int, error) {
	return t.store.MemoryResidentRunes(ctx, tenantID)
}

type hostFiles struct{}

func (hostFiles) UserDir(ctx context.Context, root, tenantID, userID string) (string, error) {
	return runengine.MemoryUserDir(root, tenantID, userID)
}

func (hostFiles) ProjectMemoryDir(ctx context.Context, root, tenantID, workspaceID string) (string, error) {
	return runengine.MemoryProjectDir(root, tenantID, workspaceID)
}

func (hostFiles) Lock(ctx context.Context, root string, keys ...string) (func(), error) {
	return runengine.MemoryLock(ctx, root, keys...)
}

func (hostFiles) WriteAtomic(path string, data []byte, perm fs.FileMode) error {
	return runengine.MemoryWriteAtomic(path, data, perm)
}

func memoryPorts(svc *memory.Service, glue *memoryGlue, cfg memory.MemoryConfig) runengine.MemoryPorts {
	return runengine.MemoryPorts{
		Markdown:      cfg.Mode == memory.MemoryModeMarkdown,
		PostrunActive: cfg.Extract && cfg.PostrunEnabled() && cfg.Workspace != "",
		RegisterPostrun: func(ctx context.Context, tx *gorm.DB, job runengine.PostrunJob) error {
			tid := job.TenantID
			if tid == "" {
				tid = job.DefaultTenant
			}
			dedup := "postrun:" + string(job.RunID)
			_, err := svc.RegisterMemoryJobTx(ctx, tx, memory.MemoryJobSpec{
				RunID:       memory.RunID(job.RunID),
				SessionID:   memory.SessionID(job.SessionID),
				TenantID:    tid,
				UserID:      job.UserID,
				Workspace:   job.Workspace,
				Kind:        memory.MemoryJobKindPostrun,
				TargetLayer: memory.MemoryLayerRecall,
				DedupKey:    &dedup,
			})
			return err
		},
		OnWorkspaceDeleted: func(ctx context.Context, tx *gorm.DB, workspaceID string) error {
			return svc.DeleteWorkspaceMemories(ctx, tx, workspaceID)
		},
		TruncateAll: func(ctx context.Context, tx *gorm.DB) error {
			return svc.TruncateAll(ctx, tx)
		},
		Tools: func() ([]tool.BaseTool, error) {
			if glue.wake == nil {
				return svc.Tools()
			}
			return svc.Tools(glue.wake)
		},
		Snapshot: svc.Snapshot,
		ListItems: func(ctx context.Context, layer, state string, limit int) ([]runengine.MemoryItemDTO, error) {
			rows, err := svc.ListMemoryItems(ctx, layer, state, limit)
			return itemsToDTO(rows), mapMode(err)
		},
		ListJobs: func(ctx context.Context, runID runengine.RunID) ([]runengine.MemoryJobDTO, error) {
			rows, err := svc.ListMemoryJobs(ctx, memory.RunID(runID))
			return jobsToDTO(rows), mapMode(err)
		},
		// 登记补算任务：用户第一次配 embedding、或换模型时，把这位用户看得见的 active 记忆
		// 补到那个空间（模型配置真源保存 embedding 格时调它）。
		RegisterReembed: func(ctx context.Context, tenantID, userID, spaceID string) error {
			return svc.RegisterReembedJob(ctx, tenantID, userID, spaceID)
		},
		Clear: func(ctx context.Context, tenantID, userID, workspace string) (int64, int64, error) {
			items, jobs, err := svc.ClearMemoryForPrincipal(ctx, tenantID, userID, workspace)
			return items, jobs, mapMode(err)
		},
		Batch: func(ctx context.Context, tenantID, userID, workspace string, items []runengine.BatchMemoryItem) (int, int, error) {
			in := make([]memory.BatchMemoryItem, len(items))
			for i, it := range items {
				in[i] = memory.BatchMemoryItem{
					Content: it.Content, Layer: it.Layer, Scope: it.Scope, Quote: it.Quote,
					Source: it.Source, State: it.State, ValidFrom: it.ValidFrom,
					ExpiresAt: it.ExpiresAt, CreatedAt: it.CreatedAt, EvidenceAt: it.EvidenceAt,
				}
			}
			res, err := svc.BatchInsertMemoryItems(ctx, tenantID, userID, workspace, in)
			return res.Written, res.Rejected, mapMode(err)
		},
		Remember: func(ctx context.Context, tenantID, userID, workspace string, messages []runengine.RememberMessage, evidenceAt time.Time) (int, int, int, error) {
			in := make([]memory.RememberMessage, len(messages))
			for i, m := range messages {
				in[i] = memory.RememberMessage{Role: m.Role, Content: m.Content}
			}
			res, err := svc.Remember(ctx, tenantID, userID, workspace, in, evidenceAt, glue.getModel, glue.counter)
			return res.Entries, res.ItemsWritten, res.Actions, err
		},
		Seed: func(ctx context.Context, seed runengine.DevMemorySeed) (string, error) {
			return svc.SeedMemoryFact(ctx, memory.MemorySeed{
				Layer: seed.Layer, Scope: seed.Scope, State: seed.State,
				Content: seed.Content, Quote: seed.Quote, WorkspaceID: seed.WorkspaceID,
			})
		},
		ReadFile: func(ctx context.Context, root, target, tenantID, userID, workspaceID string) (runengine.DevMemoryFileData, error) {
			data, err := svc.ReadDevMemoryFile(ctx, root, target, tenantID, userID, workspaceID)
			if errors.Is(err, memory.ErrMemoryFileID) {
				return runengine.DevMemoryFileData{}, runengine.ErrMemoryFileID
			}
			if err != nil {
				return runengine.DevMemoryFileData{}, err
			}
			return runengine.DevMemoryFileData{
				Target: data.Target, FileName: data.FileName, Content: data.Content,
				UsedRunes: data.UsedRunes, Cap: data.Cap, EntryCount: data.EntryCount,
				UsageKnown: data.UsageKnown, ParseError: data.ParseError,
			}, nil
		},
		ListDiag: func(ctx context.Context, tenantID, userID, workspaceID string, filter runengine.MemoryDiagFilter, limit, offset int) ([]runengine.MemoryItemDTO, int64, error) {
			rows, total, err := svc.ListWorkspaceMemoryItems(ctx, tenantID, userID, workspaceID, memory.DiagnosticFilter{
				Layer: filter.Layer, Scope: filter.Scope, State: filter.State,
			}, limit, offset)
			return itemsToDTO(rows), total, mapMode(err)
		},
		DeleteDiag: func(ctx context.Context, tenantID, userID, workspaceID string, ids []string) ([]string, []runengine.MemoryDeleteSkip, error) {
			deleted, skipped, err := svc.RemoveVisibleMemoryItems(ctx, tenantID, userID, workspaceID, ids)
			out := make([]runengine.MemoryDeleteSkip, 0, len(skipped))
			for _, sk := range skipped {
				out = append(out, runengine.MemoryDeleteSkip{ID: sk.ID, Reason: sk.Reason})
			}
			return deleted, out, mapMode(err)
		},
	}
}

func mapMode(err error) error {
	if errors.Is(err, memory.ErrMemoryModeUnsupported) {
		return runengine.ErrMemoryModeUnsupported
	}
	return err
}

func itemsToDTO(rows []memory.MemoryItem) []runengine.MemoryItemDTO {
	out := make([]runengine.MemoryItemDTO, 0, len(rows))
	for _, it := range rows {
		out = append(out, runengine.MemoryItemDTO{
			ID: it.ID, Layer: it.Layer, Scope: it.Scope, State: it.State, Workspace: it.Workspace,
			Content: it.Content, Quote: it.Quote, Source: it.Source,
			SourceSessionID: runengine.SessionID(it.SourceSessionID),
			SourceRunID:     runengine.RunID(it.SourceRunID),
			SourceSeq:       it.SourceSeq, SupersededBy: it.SupersededBy, ConflictWith: it.ConflictWith,
			ValidFrom: it.ValidFrom, ExpiresAt: it.ExpiresAt, CreatedAt: it.CreatedAt, UpdatedAt: it.UpdatedAt,
			LeftActiveAt: it.LeftActiveAt, RemovedAt: it.RemovedAt, EvidenceAt: it.EvidenceAt,
		})
	}
	return out
}

func jobsToDTO(rows []memory.MemoryJob) []runengine.MemoryJobDTO {
	out := make([]runengine.MemoryJobDTO, 0, len(rows))
	for _, j := range rows {
		target := ""
		if j.TargetLayer != nil {
			target = *j.TargetLayer
		}
		out = append(out, runengine.MemoryJobDTO{
			ID: j.ID, RunID: runengine.RunID(j.RunID), Kind: j.Kind, TargetLayer: target,
			TargetID: j.TargetID,
			Status:   j.Status, Attempts: j.Attempts, ClaimEpoch: j.ClaimEpoch,
			LeaseUntil: j.LeaseUntil, NextAttemptAt: j.NextAttemptAt, LastError: j.LastError,
			CreatedAt: j.CreatedAt, UpdatedAt: j.UpdatedAt,
		})
	}
	return out
}
