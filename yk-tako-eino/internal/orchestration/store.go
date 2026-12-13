package orchestration

import (
	"context"
	"sync"
	"time"

	"github.com/redis/go-redis/v9"
	"gorm.io/gorm"

	"yk-tako-eino/internal/runengine"
)

// Store 是编排自有持久化面（原 runengine.OrchStore）。
// 持 db/rdb 与 Core 接口——边界扫描禁止 *runengine.Store 出现在域类型位置，
// 故「照 flow.Store 的 core」在这里是接口，不是具体指针（有意偏离 flow 样板）。
type Store struct {
	db            *gorm.DB
	rdb           *redis.Client
	workspaceRoot string
	leaseTTL      time.Duration
	core          Core
	flowCoordinationCreate func(ctx context.Context, tx *gorm.DB, n *runengine.AgentNotification, o *runengine.AgentOrchestration, rp runengine.CoordinationRecovery, input string) (*runengine.CoordLaunch, error)
	flowCoordinationBuild  func(ctx context.Context, tx *gorm.DB, n runengine.AgentNotification, o runengine.AgentOrchestration, rp runengine.CoordinationRecovery) (string, error)
}

// Core 是编排要的内核能力合集（消费侧；app 用 *runengine.Store 适配）。
type Core interface {
	runengine.OrchEvents
	runengine.OrchRunLive
	runengine.OrchTenantGate
	runengine.OrchWorkspaceResolver
	runengine.OrchAgentCatalog
	runengine.OrchRunControl
	runengine.OrchQuestions
	runengine.OrchRuntimeConfig
}

// NewStore 从连接与 Core 构造编排存储面。
func NewStore(db *gorm.DB, rdb *redis.Client, core Core, workspaceRoot string, leaseTTL time.Duration) *Store {
	if db == nil || core == nil {
		return nil
	}
	return &Store{
		db:            db,
		rdb:           rdb,
		core:          core,
		workspaceRoot: workspaceRoot,
		leaseTTL:      leaseTTL,
	}
}

// SetFlowCoordination 装上 flow 协调两口（与内核 AttachFlowCoordination 同源闭包）。
func (s *Store) SetFlowCoordination(
	create func(ctx context.Context, tx *gorm.DB, n *runengine.AgentNotification, o *runengine.AgentOrchestration, rp runengine.CoordinationRecovery, input string) (*runengine.CoordLaunch, error),
	build func(ctx context.Context, tx *gorm.DB, n runengine.AgentNotification, o runengine.AgentOrchestration, rp runengine.CoordinationRecovery) (string, error),
) {
	if s == nil {
		return
	}
	s.flowCoordinationCreate = create
	s.flowCoordinationBuild = build
}

// AgentTaskByExecutionSession 导出给 OrchReverse。
func (s *Store) AgentTaskByExecutionSession(ctx context.Context, sessID runengine.SessionID) (runengine.AgentTask, bool, error) {
	return s.agentTaskByExecutionSession(ctx, sessID)
}

// InsertInterruptedOnClaimTx 导出给 OrchReverse。
func (s *Store) InsertInterruptedOnClaimTx(tx *gorm.DB, runID runengine.RunID, epoch int64) error {
	return s.insertInterruptedOnClaimTx(tx, runID, epoch)
}

// orchByCore 按内核 Store 身份缓存域 Store（flow / main 经 runengine.OrchFace 取）。
var (
	orchByCoreMu sync.Mutex
	orchByCore   = map[uintptr]*Store{}
)

// BindToCore 登记「这个内核库对应这份编排 Store」（组合根调用）。
func BindToCore(key uintptr, s *Store) {
	orchByCoreMu.Lock()
	defer orchByCoreMu.Unlock()
	if s == nil {
		delete(orchByCore, key)
		return
	}
	orchByCore[key] = s
}

// StoreForCore 按内核身份取编排 Store（未绑 = nil）。
func StoreForCore(key uintptr) *Store {
	orchByCoreMu.Lock()
	defer orchByCoreMu.Unlock()
	return orchByCore[key]
}

// AgentTaskRow 导出给 OrchReverse（装配用）。
func (s *Store) AgentTaskRow(ctx context.Context, taskID string) (runengine.AgentTask, runengine.AgentOrchestration, error) {
	return s.agentTaskRow(ctx, taskID)
}
