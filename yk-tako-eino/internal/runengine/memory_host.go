package runengine

import (
	"context"
	"errors"
	"io/fs"
	"log"
	"strings"
	"time"

	"github.com/Ykworm/yk-tako-mem/calllog"
	"github.com/Ykworm/yk-tako-mem/modelconfig"
	"github.com/cloudwego/eino/components/model"
	"gorm.io/gorm"
)

// MemoryViewer 是给记忆内核的身份快照。字段和内核 Viewer 对齐。
type MemoryViewer struct {
	TenantID         string
	UserID           string
	HasPrincipal     bool
	WorkspaceID      string
	WorkspaceTenant  string
	WorkspacePresent bool
	WorkspaceRootOK  bool
	Scope            string
	ScopeTenant      string
	ScopeUser        string
	ScopeActive      bool
}

// ReadMemoryViewer 从 ctx 取出身份。principal 只要放进 ctx 就算有，不要求 UserID 非空。
func ReadMemoryViewer(ctx context.Context) MemoryViewer {
	var v MemoryViewer
	if p, ok := ctx.Value(principalKey).(principal); ok {
		v.HasPrincipal = true
		v.TenantID = p.TenantID
		v.UserID = p.UserID
	}
	sc := scopeFrom(ctx)
	v.Scope = sc.Scope
	v.ScopeTenant = sc.TenantID
	v.ScopeUser = sc.UserID
	v.ScopeActive = scopeActive(sc)
	if ref, ok := ctx.Value(workspaceKey).(WorkspaceRef); ok {
		v.WorkspacePresent = true
		v.WorkspaceID = ref.WorkspaceID
		v.WorkspaceTenant = ref.TenantID
		v.WorkspaceRootOK = ref.Root != ""
	}
	return v
}

// MemoryRunFrom 取出本场 run 的位置。没有 noteBox 时 ok=false。
func MemoryRunFrom(ctx context.Context) (runID RunID, sessionID SessionID, userSeq int64, ok bool) {
	box := noteBoxFrom(ctx)
	if box == nil {
		return
	}
	return box.run, box.session, box.userSeq, true
}

// MemoryEvidenceSQL 是嵌进词面检索的证据时间子查询，不带列别名，也不带记忆 schema 前缀。
func MemoryEvidenceSQL() string {
	return `(SELECT e.created_at FROM runlog_entries e WHERE e.run_id = m.source_run_id AND e.seq = m.source_seq ORDER BY e.created_at LIMIT 1)`
}

// MemoryEvidenceAt 查 runlog 里这句话的时间。
func MemoryEvidenceAt(ctx context.Context, db *gorm.DB, runID RunID, seq int64) (time.Time, bool, error) {
	if runID == "" || seq <= 0 || db == nil {
		return time.Time{}, false, nil
	}
	var t time.Time
	err := db.WithContext(ctx).Raw(
		`SELECT created_at FROM runlog_entries WHERE run_id = ? AND seq = ? ORDER BY created_at LIMIT 1`,
		runID, seq).Scan(&t).Error
	if err != nil || t.IsZero() {
		return time.Time{}, false, err
	}
	return t, true, nil
}

// MemoryRunlogLine 是交给抽取器的一行。
type MemoryRunlogLine struct {
	Role      string
	Content   string
	Agent     string
	Seq       int64
	CreatedAt time.Time
}

// MemoryRunlogWindow 取锚点前后 n 行。按 run_id + seq，不按 session。
func MemoryRunlogWindow(ctx context.Context, db *gorm.DB, runID RunID, seq int64, n int) ([]MemoryRunlogLine, error) {
	var entries []RunlogEntry
	err := db.WithContext(ctx).
		Where("run_id = ? AND seq BETWEEN ? AND ?", runID, seq-int64(n), seq+int64(n)).
		Order("seq").Find(&entries).Error
	if err != nil {
		return nil, err
	}
	return memoryRunlogLines(entries), nil
}

// MemoryRunlogTrajectory 取这场 run 的全部运行记录。
func MemoryRunlogTrajectory(ctx context.Context, db *gorm.DB, runID RunID) ([]MemoryRunlogLine, error) {
	var entries []RunlogEntry
	if err := db.WithContext(ctx).Where("run_id = ?", runID).Order("seq").Find(&entries).Error; err != nil {
		return nil, err
	}
	return memoryRunlogLines(entries), nil
}

func memoryRunlogLines(entries []RunlogEntry) []MemoryRunlogLine {
	out := make([]MemoryRunlogLine, 0, len(entries))
	for _, en := range entries {
		out = append(out, MemoryRunlogLine{
			Role: en.Role, Content: en.Text, Agent: en.Agent, Seq: en.Seq, CreatedAt: en.CreatedAt,
		})
	}
	return out
}

// ErrTenantModelsUnwired 表示这份 Store 还没 SetTenantModels。
var ErrTenantModelsUnwired = errors.New("租户模型未装配")

// ResolveTenantMemoryModel 解析记忆抽取用的模型。
//
// 五跳（doc/109 §5.7）：用户的记忆抽取 → 组织的记忆抽取 → 用户的 agent → 组织的 agent → 实例默认。
// 前三跳命中 = 用户级或组织级抽取格命中，按 M4 的办法建客户端（缓存键用 Origin）。
// 第四跳（组织的 agent，也就是组织 ModelRef）与第五跳（实例默认）走**今天的路**——
// 那一档不是 Slot 记录（组织 agent 是 ModelRef + Secrets），今天的 Resolve 原样处理；
// 走今天的路还保证「谁都没填」时引用、环境变量对、缓存键三样与今天逐字节相同。
func (s *Store) ResolveTenantMemoryModel(ctx context.Context, tenantID, userID string) (model.BaseChatModel, error) {
	if s == nil || s.tenantModels == nil {
		return nil, ErrTenantModelsUnwired
	}
	plan, err := s.planMemoryModel(ctx, tenantID, userID)
	if err != nil {
		return nil, err
	}
	built, _, err := s.tenantModels.buildPlan(ctx, plan)
	if err != nil {
		return nil, err
	}
	log.Printf("memory model tenant=%s user=%s ref=%s provider=%s", tenantID, userID, built.Ref, built.Provider)
	return built.Chat, nil
}

// planMemoryModel 算出这场记忆抽取用哪份模型（引用 / 环境变量对 / 缓存键）。
func (s *Store) planMemoryModel(ctx context.Context, tenantID, userID string) (modelPlan, error) {
	cfg, raw, err := s.RuntimeConfigRecord(ctx, tenantID)
	if err != nil {
		return modelPlan{}, err
	}
	secrets, err := unsealSecretMap(cfg.Secrets)
	if err != nil {
		return modelPlan{}, err
	}
	if slots := s.ModelConfig(); slots != nil && tenantID != "" {
		eff, err := slots.Effective(ctx, tenantID, userID, modelconfig.SlotMemoryExtract)
		if err != nil {
			return modelPlan{}, err
		}
		if eff.Level == modelconfig.LevelUser ||
			(eff.Level == modelconfig.LevelOrg && eff.Via == modelconfig.SlotMemoryExtract) {
			return s.planSlotModel(ctx, tenantID, userID, eff)
		}
	}
	// 都没命中：原样走今天的公式（引用、环境变量对、缓存键三样都不变）。
	ref := effectiveModelRef("", cfg.ModelRef, s.tenantModels.RootRef())
	level := calllog.LevelOrg
	if strings.TrimSpace(cfg.ModelRef) == "" {
		// 组织没配 ModelRef → 落到实例主模型。
		level = calllog.LevelInstance
	}
	meta := extractCallMeta()
	meta.Level = level
	meta.TenantID = tenantID
	meta.UserID = userID
	return modelPlan{
		Ref:      ref,
		Env:      tenantEnvPairs(s.tenantModels.platform, secrets, s.tenantModels.keepPlatformKeys),
		CacheKey: tenantID + "\x00" + ref + "\x00" + configVersion(raw),
		Call:     meta,
	}, nil
}

// planSlotModel 按一次生效结果算解析计划（引用 / 环境变量对 / 缓存键）。
func (s *Store) planSlotModel(ctx context.Context, tenantID, userID string, eff modelconfig.Effective) (modelPlan, error) {
	slots := s.ModelConfig()
	pairs, ref, err := slots.SlotEnvFor(ctx, tenantID, userID, eff)
	if err != nil {
		return modelPlan{}, err
	}
	base, err := slots.BaseEnv(ctx, tenantID, eff.Level)
	if err != nil {
		return modelPlan{}, err
	}
	meta := extractCallMeta()
	meta.Level = string(eff.Level)
	meta.TenantID = tenantID
	meta.UserID = userID
	return modelPlan{
		Ref:      ref,
		Env:      append(append([]string{}, base...), pairs...),
		CacheKey: eff.Origin + "\x00" + ref + "\x00" + eff.Version,
		Call:     meta,
	}, nil
}

// MemoryResidentRunes 读租户常驻预算。出错由内核退回默认 2200。
func (s *Store) MemoryResidentRunes(ctx context.Context, tenantID string) (int, error) {
	cfg, err := s.GetRuntimeConfig(ctx, tenantID)
	if err != nil {
		return 0, err
	}
	return cfg.Memory.ResidentRunes, nil
}

// MemoryUserDir / MemoryProjectDir / MemoryLock / MemoryWriteAtomic 是 markdown 文件面。
func MemoryUserDir(root, tenantID, userID string) (string, error) {
	return userDir(root, tenantID, userID)
}

func MemoryProjectDir(root, tenantID, workspaceID string) (string, error) {
	return projectMemoryDir(root, tenantID, workspaceID)
}

func MemoryLock(ctx context.Context, root string, keys ...string) (func(), error) {
	if len(keys) == 1 {
		return lockMemoryFile(ctx, root, keys[0])
	}
	if locker := fileLockerFrom(ctx); locker != nil {
		return locker.Lock(ctx, keys)
	}
	return lockPathsCtx(ctx, lockDirFor(ctx, root), keys)
}

func MemoryWriteAtomic(path string, data []byte, perm fs.FileMode) error {
	return atomicWriteFile(path, data, perm)
}
