package flow

import (
	"context"
	"errors"
	"time"

	"github.com/redis/go-redis/v9"
	"gorm.io/gorm"

	"yk-tako-eino/internal/runengine"
)

// Store 是 flow 族的持久化口（拆包第 1 拆从 runengine.Store 拆出）：方法集与 SQL
// 与原 *Store 上的 flow 方法逐字相同，只是住到了 flow 包。db/rdb/leaseTTL/
// flowStopGrace/workspaceRoot 为值字段（NewStore 从 core Store 访问器抽值；
// driver 进程只填 db/workspaceRoot，与拆包前 &Store{db: db} 的零值形态一致）。
// core 是引擎侧 core Store 引用：flow 方法里调用 core Store 方法（PublishEvent/
// CreateTask 等）经它走；driver 场景由 NewBareStore 提供，行为与拆包前一致。
type Store struct {
	db  *gorm.DB
	rdb *redis.Client
	// core 是引擎侧 core Store 引用：flow 方法里调用 core Store 方法（PublishEvent/
	// CreateTask 等）经它走；leaseTTL/flowStopGrace/workspaceRoot 也经它动态读
	// （与拆包前读同一个 Store 字段语义一致，无装配时序问题）。driver 场景由
	// NewBareStore 提供，行为与拆包前 &Store{db: db} 的零值形态一致。
	core *runengine.Store
}

// NewStore 引擎侧构造：从 core Store 访问器抽值，并把 core Store 的 flow 钩子
// 自注到本 Store 的实现上（CreateTask 事务内 handoff、协调通知装配）。
func NewStore(cs *runengine.Store) *Store {
	s := &Store{db: cs.Postgres(), rdb: cs.Redis(), core: cs}
	cs.AttachFlowHandoff(s.PrepareTaskFlowHandoffTx, s.ResolveFlowWaitingTx, DropTrackedFlowRolesTx)
	cs.AttachFlowCoordination(s.CreateCoordinationAttempt, s.BuildCoordinationInput)
	return s
}

// newDriverStore driver 进程构造：只开业务 PG（不连 Redis、不跑普通引擎迁移），
// core 引用由 NewBareStore 提供——与拆包前 &Store{db: db} 的行为逐点一致。
func newDriverStore(db *gorm.DB, workspaceRoot string) *Store {
	core := runengine.NewBareStore(db, workspaceRoot)
	s := &Store{db: db, core: core}
	core.AttachFlowHandoff(s.PrepareTaskFlowHandoffTx, s.ResolveFlowWaitingTx, DropTrackedFlowRolesTx)
	core.AttachFlowCoordination(s.CreateCoordinationAttempt, s.BuildCoordinationInput)
	return s
}

var (
	errFlowNotFound         = ErrFlowV2NotFound
	errFlowCallNotFound     = errors.New("flow_call_not_found")
	errFlowStateConflict    = ErrFlowV2StateConflict
	errFlowBadCursor        = ErrFlowV2CursorInvalid
	errFlowCreateUsed       = errors.New("flow_create_key_used")
	errFlowIncidentStale    = errors.New("flow_incident_stale")
	errFlowRepublishState   = errors.New("flow_republish_state")
)

func (s *Store) ReconcilePendingResultPublish(ctx context.Context) error {
	stale := 2 * s.core.LeaseTTL()
	if stale <= 0 {
		stale = 2 * time.Minute
	}
	if err := s.db.WithContext(ctx).Exec(
		`UPDATE flow_runs SET result_publish_status='pending', updated_at=now()
		 WHERE result_publish_status='publishing' AND updated_at < now()-make_interval(secs=>?)`, stale.Seconds()).Error; err != nil {
		return err
	}
	var flows []FlowRun
	if err := s.db.WithContext(ctx).Raw(
		`SELECT id,tenant_id FROM flow_runs WHERE status='succeeded' AND result_publish_status='pending'
		 AND deleted_at IS NULL ORDER BY updated_at LIMIT 16`).Scan(&flows).Error; err != nil {
		return err
	}
	for _, f := range flows {
		changed, _, err := s.publishFlowResult(ctx, f.ID)
		if err != nil {
			continue
		}
		if changed {
			s.core.PublishEvent(ctx, f.TenantID, FlowEventStreamFlowsChanged, f.ID)
		}
	}
	return nil
}


func newFlowID() (string, error) { return runengine.NewRowID("fl_") }
