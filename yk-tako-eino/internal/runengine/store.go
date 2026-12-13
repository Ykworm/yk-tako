// 本文件是存储层的装配与跨存储方法：Store 握住两半——PG（sessions / runs / run_model_messages /
// runlog_entries / memory_items / memory_jobs，见 pgstore.go 与 memory_store.go）与 Redis（tk:runlive / tk:runepoch，见 redisstore.go）。
// 只有四个方法要同时动两半：AcquireRun / EndRun / RenewLease / Reset（planning §8.4 事务映射）。
//
// 跨存储排序的两条已裁边界（§8.4，2026-10-07）：
//   - POST = **PG 事务持有跨 Redis 写**：BEGIN → PG 写 → Redis 写 → 全成才 COMMIT；
//     Redis 败 → ROLLBACK → 500 零痕迹（与 409 同形「什么都没写」）。Redis 半是单条 Lua，
//     要么整段生效要么整段没写；
//   - endRun = **DB 先**、Redis 半失败不补偿：run 已定稿在权威（PG），runlive 走租约/300s 收敛成 gone，
//     客户端从 log 拿全文——B1 冗余收口兜住。
package runengine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/Ykworm/yk-tako-mem/modelconfig"
	"github.com/cloudwego/eino/schema"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/redis/go-redis/v9"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

// errGateBusy / errGateLost 是两处守卫的哨兵（只在包内流转，不进 HTTP 层）：
// busy = runs INSERT 撞 one_live_run_per_session（→ 409）；lost = 放闸/续约 UPDATE 影响 0 行（→ 空转/判死）。
// 四个 resume 哨兵直接对应 HTTP 409/404 的 error 字面量（doc/30 §10.2）：handler 按 errors.Is 映射，
// 不在 handler 里重拼字符串。
var (
	errGateBusy        = errors.New("gate busy")
	errProjectBusy     = errors.New("project gate busy")
	errGateLost        = errors.New("gate lost")
	errRunNotFound     = errors.New("run_not_found")
	errNotResumable    = errors.New("not_resumable")
	errRunAlive        = errors.New("run_alive")
	errResumeExhausted = errors.New("resume_exhausted")
	// errTenantFull = 租户并发闸满了（同一租户同时在跑的场数到上限，doc/43）。
	// 与 errGateBusy 分开：会话忙回 409，租户满回 429（字节见 server.go 的 postRuns）。
	errTenantFull = errors.New("tenant concurrent runs full")
	// errWorkspacePublishing = 项目正在发布隔离结果（doc/74 §9.1）：workspaces 上有当前
	// 发布标记时，同项目新 run 回 409 117113；无标记时既有行为不变。
	errWorkspacePublishing = errors.New("workspace publishing")
)

// Store 是四个 API 的存储后端（A4-3 裁：具体结构体，不抽接口；名字不再带介质——它跨两存储）。
//   - db：PG 半——会话登记 / 闸与租约 / 模型侧消息 / 历史定稿（永久状态）；
//   - rdb：Redis 半——runlive / runepoch 两键（临时态）。
//   - ttl：runlive 在 run **正常结束**后的回收期限（19v6-03「生命周期」，dev 取 300s）——只是回收参数，
//     不是正确性参数：`done` 与 `gone` 收敛到同一条收口路径。
//   - leaseTTL：闸租约期限（A7，dev 取 30s）：runs.lease_until 与 runlive/runepoch 两键 TTL 出生即带、watchdog 续回；
//     进程死亡后没人续，三处同生同灭、会话自动解锁。同为回收参数：30s/5s = 连续 6 次续约全失败才误放。
type Store struct {
	db *gorm.DB
	// authIdentity 是这套库的身份面实现（internal/tenant）。薄封装优先用它；
	// nil 时回落包级 AuthIdentity。组合根与测试在打开这套库时绑上，
	// 这样同一进程里先后打开的多套库不会互相盖掉。
	authIdentity AuthStore
	rdb          *redis.Client
	ttl          time.Duration
	leaseTTL     time.Duration
	// memPorts 是记忆内核的口。app 装配；没装时记忆写路径跳过。
	memPorts MemoryPorts
	// memoryRecall 是每回合 BM25 召回开关（TAKO_MEMORY_RECALL）。和 rag 一样钉在 Store 上。
	memoryRecall bool
	memoryQuery  memoryBlockQuery
	// rag 管对话检索（TAKO_RAG），不是记忆开关。记忆代码不读它。
	rag bool
	// tenantModels 是记忆抽取用的租户模型口。空的时候抽取仍走启动时的 getModel。
	tenantModels *TenantModels
	// modelCfg 是模型配置真源（doc/109 M4）。空的时候六个模型格端点回 121008。
	modelCfg *modelconfig.Resolver
	// workspaceRoot 是 -workspace 作业根（NewServer 装配时注入，与 Server.mediaRoot 同值）。
	// 隔离组的工作区摘要要现读组目录 state.json 与验证证据（doc/74 §4.3）；
	// 空 = 没有文件面（单测直接构造 Store），摘要退化为 pending/未运行。
	workspaceRoot string
	flowStopGrace time.Duration
	// recallComposer 由 app 注入：memory 半边的每轮注入查询在 Composer 里组装
	// （线二 dialogue 半边已退役——doc/108，对话检索改走 searchDialoguePort 的工具）。
	recallComposer *RecallComposer
	// workspaceDeletionPort / sessionMovedPort 由 app 注入，把对话检索的副作用
	// 从 runengine 的通用事务里拆出去。批次 1 仍通过函数端口同包调用，避免 runengine
	// import dialogue。
	workspaceDeletionPort WorkspaceDeletionPort
	sessionMovedPort      SessionMovedPort
	// searchDialoguePort 由 app 注入（doc/108）：对话检索工具的查询口。真身是
	// dialogue.DialogueStore.RecallDialogue（同签名实现接口），runengine 不 import dialogue。
	searchDialoguePort DialogueRecallPort
	// stateLock 是 -durable 那份 SQLite 的文件锁。进程活着就占着，Close 时放开。
	// Postgres 模式是 nil。
	stateLock *os.File
	// flowHandoffPrepare/flowHandoffResolve/flowDropRoles 是 flow 族的事务内钩子
	// （拆包第 1 拆注入点；app 装配 flow 实现，现实现为 Store 的同名导出方法）。
	// nil = 未装配 flow：带 sourceFlowId 的 CreateTask 报错，Reset 跳过 flow 角色清理。
	flowHandoffPrepare func(tx *gorm.DB, tenantID string, runID, sessionID, flowID string) (string, error)
	flowHandoffResolve func(tx *gorm.DB, flowID, taskID, relatedFlowID string) error
	flowDropRoles      func(tx *gorm.DB) error
	// flowCoordinationCreate/flowCoordinationBuild 是 flow 协调通知的事务内装配
	// （拆包第 1 拆注入点；app 装配 flow 实现，现实现为 Store 的同名导出方法）。
	flowCoordinationCreate func(ctx context.Context, tx *gorm.DB, n *AgentNotification, o *AgentOrchestration, rp CoordinationRecovery, input string) (*CoordLaunch, error)
	flowCoordinationBuild  func(ctx context.Context, tx *gorm.DB, n AgentNotification, o AgentOrchestration, rp CoordinationRecovery) (string, error)
	// orchStore 是编排自有存储面（迁出过渡）；Orch() 懒建。跨包后改走 OrchFace。
	orchStore any
	// orchReverse 是内核 → 编排的反向接缝（Resume / EndRun / ClaimResume）；Orch() / BindOrchReverse 装上。
	orchReverse OrchReverse
}

// dialogueRetrievalCfg 是混合检索的运行配置（批次 1 后由 DialogueStore 持有）。
type dialogueRetrievalCfg struct {
	Hybrid         bool   // hybrid 模式开启（预检全过、队列就绪后才置位）
	EmbeddingModel string // 登记任务行 embedding_model 用；pg_search 恒空
}

// MigrationHooks 让 app/dialogue 在 runengine 的 DDL 事务里插入自己的建表/约束/索引步骤。
// 三个 hook 的调用位置由 construction package 约定（doc/84 §8.1）。
type MigrationHooks struct {
	DialogueModels      func(*gorm.DB) error
	DialogueConstraints func(*gorm.DB) error
	DialogueScopeIndex  func(*gorm.DB) error
	MemoryModels        func(*gorm.DB) error
	MemoryViews         func(*gorm.DB) error
}

// WorkspaceDeletionPort 是项目删除时对话侧的清理回调（同笔事务）。
type WorkspaceDeletionPort interface {
	OnWorkspaceDeleted(ctx context.Context, tx *gorm.DB, workspaceID string) error
}

// SessionMovedPort 是会话挂/解项目时对话侧的移动事件回调（同笔事务）。
type SessionMovedPort interface {
	OnSessionMoved(ctx context.Context, tx *gorm.DB, sessionID SessionID, workspaceID string) error
}

// SetWorkspaceRoot 注入作业根（之后只读）。main 在 NewWorker 前先设一次——编排 Store
// 首次打开要读它；NewServer 装配时用 worker.Workspace() 再设同一个值。
func (s *Store) SetWorkspaceRoot(root string) {
	if s != nil {
		s.workspaceRoot = root
	}
}

// WorkspaceRoot 返回作业根（组合根装配 dialogue 用）。
func (s *Store) WorkspaceRoot() string {
	if s == nil {
		return ""
	}
	return s.workspaceRoot
}

func (s *Store) RunExecutionMode(ctx context.Context, runID RunID) (string, error) {
	var mode string
	if err := s.db.WithContext(ctx).Raw(`SELECT execution_mode FROM runs WHERE id=?`, runID).Scan(&mode).Error; err != nil {
		return "", err
	}
	if mode == "" {
		return RunModeAgent, nil
	}
	return mode, nil
}

// LeaseTTL 返回闸租约期限（拆包胶水：flow 侧 stale 判定与 core 同一把尺）。
func (s *Store) LeaseTTL() time.Duration {
	if s == nil {
		return 0
	}
	return s.leaseTTL
}

// FlowStopGrace 返回 flow 停止宽限（拆包胶水：flow.Store 从同一来源取值）。
func (s *Store) FlowStopGrace() time.Duration {
	if s == nil {
		return 0
	}
	return s.flowStopGrace
}

// AttachFlowHandoff 注入 flow 接手事务钩子（拆包第 1 拆注入点；组合根装配 flow 实现）。
func (s *Store) AttachFlowHandoff(prepare func(tx *gorm.DB, tenantID string, runID, sessionID, flowID string) (string, error), resolve func(tx *gorm.DB, flowID, taskID, relatedFlowID string) error, dropRoles func(tx *gorm.DB) error) {
	s.flowHandoffPrepare = prepare
	s.flowHandoffResolve = resolve
	s.flowDropRoles = dropRoles
}

// AttachFlowCoordination 注入 flow 协调通知装配（拆包第 1 拆注入点；组合根装配 flow 实现）。
func (s *Store) AttachFlowCoordination(create func(ctx context.Context, tx *gorm.DB, n *AgentNotification, o *AgentOrchestration, rp CoordinationRecovery, input string) (*CoordLaunch, error), build func(ctx context.Context, tx *gorm.DB, n AgentNotification, o AgentOrchestration, rp CoordinationRecovery) (string, error)) {
	s.flowCoordinationCreate = create
	s.flowCoordinationBuild = build
	if SyncOrchFlowCoordinationAt != nil {
		SyncOrchFlowCoordinationAt(s, create, build)
	}
}

func (s *Store) SetFlowStopGrace(grace time.Duration) {
	if s != nil && grace > 0 {
		s.flowStopGrace = grace
	}
}

func (s *Store) SetTenantModels(m *TenantModels) {
	if s != nil {
		s.tenantModels = m
	}
}

// SetModelConfig 注入模型配置真源（doc/109 M4）。没装时模型格端点回 121008。
func (s *Store) SetModelConfig(r *modelconfig.Resolver) {
	if s != nil {
		s.modelCfg = r
	}
}

// ModelConfig 返回模型配置真源。没装返回 nil。
func (s *Store) ModelConfig() *modelconfig.Resolver {
	if s == nil {
		return nil
	}
	return s.modelCfg
}

func (s *Store) SetWorkspaceDeletionPort(p WorkspaceDeletionPort) {
	if s != nil {
		s.workspaceDeletionPort = p
	}
}

func (s *Store) SetSessionMovedPort(p SessionMovedPort) {
	if s != nil {
		s.sessionMovedPort = p
	}
}

// SetDialogueRecallPort 注入对话检索工具的查询口（app 在 RAG=on 时装配，doc/108）。
func (s *Store) SetDialogueRecallPort(p DialogueRecallPort) {
	if s != nil {
		s.searchDialoguePort = p
	}
}

// DialogueRecallPort 返回已注入的对话检索口；未注入（RAG=off / -durable）返回 nil，
// Worker 装配据此把 search_dialogue 挡在工具面外。
func (s *Store) DialogueRecallPort() DialogueRecallPort {
	if s == nil {
		return nil
	}
	return s.searchDialoguePort
}

// Postgres 返回底层 PG 连接（仅组合根 app 使用，不得把 *Store 传给 dialogue）。
func (s *Store) Postgres() *gorm.DB {
	return s.db
}

// Redis 返回底层 Redis 连接（组合根装配模型配置真源的广播口时用）。
func (s *Store) Redis() *redis.Client {
	if s == nil {
		return nil
	}
	return s.rdb
}

// NewBareStore 是 flow driver 进程的轻量 Store（拆包第 1 拆胶水）：只有 db 与
// workspaceRoot，不连 Redis、不跑迁移——与拆包前 flow 文件内 &Store{db: db} 的
// 零值形态逐点一致。flow 钩子由 flow 包建 Store 后 Attach 注入。
func NewBareStore(db *gorm.DB, workspaceRoot string) *Store {
	s := &Store{db: db}
	s.SetWorkspaceRoot(workspaceRoot)
	return s
}

// OpenStore 建起两半并各自探活（main 的 fail fast：任一半不可达 = 引擎起不来，
// 与 config.MustOpen 同一处置——不留半个只能回 500 的进程），然后 AutoMigrate 建五表。
// redisAddr 支持 `host:port` 或 `redis://host:port/N`（后者给测试用独立 DB index）。
func OpenStore(ctx context.Context, redisAddr, pgDSN string, ttl, leaseTTL time.Duration, hooks ...MigrationHooks) (*Store, error) {
	rdb, err := openRedis(redisAddr)
	if err != nil {
		return nil, fmt.Errorf("redis %s: %w", redisAddr, err)
	}
	if err := rdb.Ping(ctx).Err(); err != nil {
		_ = rdb.Close()
		return nil, fmt.Errorf("redis %s: %w", redisAddr, err)
	}
	db, err := gorm.Open(postgres.Open(pgDSN), &gorm.Config{TranslateError: true})
	if err != nil {
		_ = rdb.Close()
		return nil, fmt.Errorf("pg: %w", err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		_ = rdb.Close()
		return nil, fmt.Errorf("pg: %w", err)
	}
	if err := sqlDB.PingContext(ctx); err != nil {
		_ = rdb.Close()
		return nil, fmt.Errorf("pg %s: %w", pgDSN, err)
	}
	if err := autoMigrate(db, hooks...); err != nil {
		_ = rdb.Close()
		return nil, fmt.Errorf("pg migrate: %w", err)
	}
	return &Store{db: db, rdb: rdb, ttl: ttl, leaseTTL: leaseTTL}, nil
}

// Close 收两半的连接（测试与换实例用；常驻进程不调）。
func (s *Store) Close() error {
	var err error
	if s.rdb != nil {
		err = s.rdb.Close()
	}
	s.releaseStateLock()
	if sqlDB, dbErr := s.db.DB(); dbErr == nil && sqlDB != nil {
		if closeErr := sqlDB.Close(); err == nil {
			err = closeErr
		}
	}
	return err
}

// openRedis：裸地址走 Options；带 scheme 的走 ParseURL（测试传 redis://127.0.0.1:6390/1 隔离键空间）。
func openRedis(addr string) (*redis.Client, error) {
	if strings.Contains(addr, "://") {
		opt, err := redis.ParseURL(addr)
		if err != nil {
			return nil, err
		}
		return redis.NewClient(opt), nil
	}
	return redis.NewClient(&redis.Options{Addr: addr}), nil
}

// AcquireRun 抢闸并落 POST 事务（§8.4 第一行）：**PG 事务持有跨 Redis 写**——
// BEGIN → PG 写（懒建 session → 清扫死行 → INSERT runs → mh seq1 → runlog user 行）
// → Redis 写（runlive/runepoch 两键出生，单条 Lua）→ COMMIT。
// 唯一冲突 = 会话忙（one_live_run_per_session 部分唯一索引），整笔回滚零痕迹 → (false, nil) = 409；
// Redis 败 → ROLLBACK → error = 500，与 409 同形「什么都没写」。
// 抢闸 = INSERT runs 本身；出生即带 lease_until（A7-2 的 DB 形态：不存在「先建后补租约」的两步窗口）。
func (s *Store) AcquireRun(ctx context.Context, sessionID SessionID, runID RunID, user Row, p principal, workspaceID string, executionMode string) (bool, error) {
	if executionMode == "" {
		executionMode = RunModeAgent
	}
	startJSON, err := json.Marshal(Frame{Kind: "start", MessageID: user.MessageID})
	if err != nil {
		return false, err
	}
	msgID, err := NewRowID("msg_")
	if err != nil {
		return false, err
	}
	logID, err := NewRowID("rl_")
	if err != nil {
		return false, err
	}
	err = s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// 归属在同一笔事务里判（doc/28 A1）：新会话写入调用者的 tenant/user/private；
		// 已有会话先锁行。不归属整笔回滚，调用方看到的是 404/403，库里没有新 run。
		var existing []Session
		if err := tx.Raw(
			`SELECT id, tenant_id, user_id, visibility, workspace_id FROM sessions WHERE id = ? AND deleted_at IS NULL`+sqlForUpdate(tx),
			sessionID).Scan(&existing).Error; err != nil {
			return err
		}
		// 过滤把已删行排除在外。同一 id 上若还留着 deleted_at 非空的行，这是已删会话：
		// 按未登记回 404。不能落进下面的 INSERT，主键还在，插进去会失败，也可能多出 run。
		if len(existing) == 0 {
			var gone []struct {
				ID string `gorm:"column:id"`
			}
			if err := tx.Raw(`SELECT id FROM sessions WHERE id = ?`, sessionID).Scan(&gone).Error; err != nil {
				return err
			}
			if len(gone) > 0 {
				return ErrSessionNotFound
			}
		}
		// 项目闸看这场 run 实际要写的目录。新会话用请求里的项目；已有会话用行上的列。
		// 请求带了 workspaceId 但会话是游离的，列不变，文件仍进会话目录，不占项目闸。
		var runWorkspace any
		if len(existing) == 0 {
			// workspace_id 只在新建时写入。已有会话的分支不碰这一列，挪进挪出走 PATCH。
			// 写入前锁项目行：删除那边持有同一把锁，这里要么等到删除提交后发现行没了，
			// 要么先把会话挂上，让删除的计数看到它。
			var workspace any
			if workspaceID != "" {
				if err := lockVisibleWorkspace(tx, workspaceID, p.TenantID, p.UserID); err != nil {
					return err
				}
				workspace = workspaceID
				runWorkspace = workspaceID
			}
			if err := tx.Exec(
				`INSERT INTO sessions (id, title, tenant_id, user_id, visibility, workspace_id, created_at)
				 VALUES (?, ?, ?, ?, 'private', ?, now())`,
				sessionID, TruncateTitle(user.Text), p.TenantID, p.UserID, workspace).Error; err != nil {
				return err
			}
		} else {
			switch decideAccess(existing[0], p) {
			case accessOwner:
			case accessRead:
				return ErrSessionForbidden
			default:
				return ErrSessionNotFound
			}
			if existing[0].WorkspaceID != nil && *existing[0].WorkspaceID != "" {
				// 列先留着。项目若已改回 private，非创建者这一发不建 run。
				if err := seeVisibleWorkspace(tx, *existing[0].WorkspaceID, p.TenantID, p.UserID); err != nil {
					return err
				}
				runWorkspace = *existing[0].WorkspaceID
			}
		}
		// doc/74 §9.1：可见性判完后、动活 run 之前，按 workspaceID 取与发布器同一把
		// transaction advisory lock，再看发布标记——有标记 = 短发布窗口内，拒新 run。
		if ws, ok := runWorkspace.(string); ok && ws != "" {
			if err := checkWorkspacePublicationTx(tx, ws); err != nil {
				return err
			}
		}
		// 清扫死行（§8.3）：上一任进程死掉的活行按 lease 判死翻 error，唯一索引随之放行本 run。
		if err := expireDeadSessionRunsTx(tx, sessionID); err != nil {
			return err
		}
		// 别的会话上租约已过的活行也占着项目闸。沿用同一条「lease 到了就翻 error」的清扫，
		// 不另做看门狗。只清这个项目，且只清已经过期的行。
		if ws, ok := runWorkspace.(string); ok && ws != "" {
			if SqliteDB(tx) {
				if err := expireDeadRunsSQLite(tx, "workspace_id", ws); err != nil {
					return err
				}
			} else if err := tx.Exec(
				`WITH dead AS (
				   UPDATE runs SET status = 'error', finished_at = now(), lease_until = NULL
				    WHERE workspace_id = ? AND status = 'running' AND lease_until < now()
				    RETURNING id
				 )
				 DELETE FROM run_journal WHERE run_id IN (SELECT id FROM dead)`,
				ws).Error; err != nil {
				return err
			}
		}
		// 租户并发闸（doc/43）：数活 run 与插 run 行在同一笔事务里，中间持一把所有副本
		// 共享的 DB 锁 → 并发下不可能超发。位置在死行清扫之后、INSERT 之前：会话归属
		// （404/403）先判，闸只对「这场 run 真要开跑」生效。
		if err := s.lockTenantGate(tx, p.TenantID); err != nil {
			return err
		}
		// 抢闸 = 本 INSERT（AGENTS.md「闸放数据库不放进程」）；lease_until 走 DB 时钟——
		// 多副本对租约的判定共用一个时钟。lease_epoch 显式写 1（doc/30 §7 出生令牌）：
		// 列默认值只是存量行兜底，出生点自己把话说死。
		// workspace_id 非空时再撞 one_live_run_per_workspace：同项目已有活行则整笔回滚。
		if err := tx.Exec(`SAVEPOINT project_gate`).Error; err != nil {
			return err
		}
		leaseExpr, leaseArg := sqlLeaseUntil(tx, s.leaseTTL)
		if err := tx.Exec(
			`INSERT INTO runs (id, session_id, status, lease_epoch, lease_until, workspace_id, execution_mode, created_at)
			 VALUES (?, ?, 'running', 1, `+leaseExpr+`, ?, ?, now())`,
			runID, sessionID, leaseArg, runWorkspace, executionMode).Error; err != nil {
			if !IsUniqueViolation(err) {
				return err
			}
			if rb := tx.Exec(`ROLLBACK TO SAVEPOINT project_gate`).Error; rb != nil {
				return rb
			}
			var n int64
			if qerr := tx.Raw(
				`SELECT COUNT(*) FROM runs WHERE session_id = ? AND status = 'running' AND id <> ?`,
				sessionID, runID).Scan(&n).Error; qerr != nil {
				return qerr
			}
			// 项目闸已退役（2026-10-22，doc/42）：`one_live_run_per_workspace` 索引已删，
			// 这里只保留**兜底**——多副本滚动升级期间，老副本可能还在往那个已删的索引上插
			// （或新代码先上、索引后删），撞了就回「忙」而不是 500。
			// 索引删干净后，这条分支永远不会触发。
			return errGateBusy
		}
		if err := tx.Exec(
			`INSERT INTO run_model_messages (id, session_id, run_id, seq, role, text, compacted, created_at)
			 VALUES (?, ?, ?, 1, 'user', ?, false, now())`,
			msgID, sessionID, runID, user.Text).Error; err != nil {
			return err
		}
		// seq 在事务内分配（MAX+1 兜底，UNIQUE(session_id, seq) 是底；一会话一活 run = 无并发分配）。
		if err := tx.Exec(
			`INSERT INTO runlog_entries (id, session_id, seq, run_id, role, message_id, text, created_at)
			 VALUES (?, ?, (SELECT COALESCE(MAX(seq), 0) + 1 FROM runlog_entries WHERE session_id = ?),
			         ?, 'user', ?, ?, now())`,
			logID, sessionID, sessionID, runID, user.MessageID, user.Text).Error; err != nil {
			return err
		}
		// 帧流殿后。Postgres 模式写 Redis；durable 写同一笔事务里的帧表。
		// 失败即回滚整笔——runlog 永不删行，只靠不写来保「零痕迹」。
		if s.rdb == nil {
			return durableRunliveStartTx(tx, s.leaseTTL, runID, 1, string(startJSON))
		}
		return s.RunliveStart(ctx, runID, 1, string(startJSON))
	})
	if err != nil {
		if errors.Is(err, errGateBusy) {
			return false, nil
		}
		if errors.Is(err, errProjectBusy) {
			return false, errProjectBusy
		}
		if errors.Is(err, errTenantFull) {
			return false, errTenantFull
		}
		if errors.Is(err, errWorkspacePublishing) {
			return false, errWorkspacePublishing
		}
		return false, err
	}
	return true, nil
}

// expireDeadSessionRunsTx 把该会话上租约已过的活行按 error 收尾（唯一索引随之放行新 run）。
// error 形状 = mh 只留 user 半、runlog 无 assistant 行（与 run 内出错的形状同一）。
// 账本同一条 CTE 里删（doc/30 §6.3）：只删**被本次翻 error 的** run——先 UPDATE 再按
// RETURNING 的 id 删，两步分开会误删「UPDATE 之后又续约成功」的 run 的账本。
// AcquireRun 插新 run 前调用；协调交付的认领/重试也走同一扫尾——忙检查按「租约仍有效」
// 判，而 one_live_run_per_session 只认 status='running'，不清就会撞索引永久重试。
func expireDeadSessionRunsTx(tx *gorm.DB, sessionID SessionID) error {
	if SqliteDB(tx) {
		// 这份 SQLite 不接受「CTE 里直接 UPDATE」。同一笔事务、同一条连接上先 RETURNING 再删，
		// 中间没有别的写者能插进来续约。
		return expireDeadRunsSQLite(tx, "session_id", sessionID)
	}
	return tx.Exec(
		`WITH dead AS (
		   UPDATE runs SET status = 'error', finished_at = now(), lease_until = NULL
		    WHERE session_id = ? AND status = 'running' AND lease_until < now()
		    RETURNING id
		 )
		 DELETE FROM run_journal WHERE run_id IN (SELECT id FROM dead)`,
		sessionID).Error
}

func expireDeadRunsSQLite(tx *gorm.DB, column string, arg any) error {
	var ids []string
	if err := tx.Raw(
		`UPDATE runs SET status = 'error', finished_at = now(), lease_until = NULL
		  WHERE `+column+` = ? AND status = 'running' AND lease_until < now()
		  RETURNING id`, arg).Scan(&ids).Error; err != nil {
		return err
	}
	if len(ids) == 0 {
		return nil
	}
	return tx.Exec(`DELETE FROM run_journal WHERE run_id IN ?`, ids).Error
}

// lockTenantGate 是**租户并发闸**（doc/43）：同一个租户内同时最多跑几场 run
// （tenants.max_concurrent_runs，默认 8）。它护的是共享资源——模型供应商的配额与账单、
// 同一批机器的 CPU/内存。
//
// 为什么必须落在 DB 里（AGENTS.md「闸放数据库不放进程」）：数活 run 与插 run 行之间必须有
// 一把**所有副本共享**的锁。以前这两步分属两笔独立的事（API 层数一遍 → 抢闸事务插一行），
// 并发下两个请求都读到「7 < 8」就都放行 → 实际 9 场在跑，理论上没有上限。
//
// 三条语句，顺序不能换（PG 的 READ COMMITTED）：
//
//	① SELECT pg_advisory_xact_lock(...)  拿租户互斥（事务级锁：提交/回滚自动释放，
//	   进程死了不留残留；所有副本共用同一个 PG → 互斥跨副本成立）
//	② SELECT COUNT(*) ...                数活 run —— 必须在 ① 之后**另起一条语句**
//	③ INSERT INTO runs ...               放行（由 AcquireRun 在本函数之后执行）
//
// 为什么 ② 不能与 ① 合成一条 SQL：READ COMMITTED 下**一条语句只拿一次快照**。
// 合成一条 → 快照在等锁**之前**就定了 → 等前一个事务提交后，我们仍然数不到它那行
// → 少数 → 照超发。分两条，② 在拿到锁之后才开始，取到新快照，看得见已提交的那行。
//
// 上限口径与 TenantQuota 相同（缺行或 ≤0 → 8）；计数口径与 CountLiveRuns 逐字相同
// （status='running' AND lease_until > now()）——租约已过的僵尸行不算活，所以这道闸
// 不会误拒（崩掉的 run 不占额）。
func (s *Store) lockTenantGate(tx *gorm.DB, tenantID string) error {
	if tenantID == "" {
		return nil
	}
	// ① 互斥。hashtextextended 是 64 位哈希：撞了只是两个租户互相多等一下，
	// 方向是安全的（绝不会放多）。
	if !SqliteDB(tx) {
		if err := tx.Exec(`SELECT pg_advisory_xact_lock(hashtextextended(?, 0))`, tenantID).Error; err != nil {
			return err
		}
	}
	// ② 上限：tenants.max_concurrent_runs（缺行 → 0 → 下面落回默认 8）。
	var quota struct {
		MaxConcurrentRuns int
	}
	if err := tx.Raw(`SELECT max_concurrent_runs FROM tenants WHERE id = ?`, tenantID).Scan(&quota).Error; err != nil {
		return err
	}
	maxRuns := quota.MaxConcurrentRuns
	if maxRuns <= 0 {
		maxRuns = 8
	}
	// ③ 数活 run（另起一条语句 → 拿锁之后的新快照 → 看得见已提交的那场）。
	live, err := countLiveRuns(tx, tenantID)
	if err != nil {
		return err
	}
	if live >= maxRuns {
		return errTenantFull
	}
	return nil
}

// toolCallPayload / toolResultPayload 是 runlog 扩展行 payload 列的 JSON 形状（T2）——
// 字段与同名帧一一对应（19v6-01 §3）：客户端对帧与历史行可用同一套渲染。
// args 在这里仍是字符串（模型原始 JSON 原文）：不重编码，坏 JSON 也破不了 payload 本身。
type toolCallPayload struct {
	Name string `json:"name"`
	Args string `json:"args"`
	// ToolCallID 与帧同名字段同源（doc/52 B1）：历史行与帧用同一套配对键。
	ToolCallID string `json:"toolCallId,omitempty"`
}

type toolResultPayload struct {
	Name       string `json:"name"`
	Output     string `json:"output"`
	ToolCallID string `json:"toolCallId,omitempty"`
}

// EndRun 是 run 侧动作的唯一入口（doc/19-v6 index 概念表「run 结束」；§8.4 endRun 行）：
// **同一笔 PG 事务**「放闸 + 定稿」——UPDATE runs 落终态（放闸 = 没有独立解锁动作）与 complete 的
// mh/runlog 消息行同事务，「mh 与闸同事务」就此从措辞变成事务边界（D 系列的立项理由之二）。
//
// staged（列表，空 ≡ 旧 nil）是发送前 Stage 的折叠产物（C 系列；mid-run 泛化后一轮 run 可有
// 多笔：Run fold 打头、mid-run 各次追加，19v6-10 §5）：**仅 complete 分支**并入同一笔事务——
//   - 并集翻转：所有 entry 的 DropRunIDs 并集整 run 翻死（原文保留不删）；所有 entry 的
//     MergedSummaryRunIDs 并集**只翻 seq=0**（keep 区活摘要 run：原文行还活着，只退役旧摘要）；
//   - 只落最后一份摘要：写 staged[len-1].Summary 到其 AttachRun 的 seq=0 槽——INSERT → UPSERT
//     （同槽换代：被折过的 run 再被折入时挂点撞自己上一次的摘要行，换 text 不换行）。
//
// 翻转先于摘要写（换代点：先翻死旧行、再焕新）。error / 闸失 = 零写入，下一轮从原文重压
// （「原文从未被动过」，§10.4 落库时机的全部含义）。
//
// mhRows 是 mh 表的写入源（planning 裁定 3）：Seq 由生产方赋值（A4 前 = 从 turn 派生的 root 行
// seq 2,3,4…；A4 起 = 折后 state 派生），本函数直接写 m.Seq——存储层不理解 system 丢弃 /
// 当前 run 标签 / seq 规则那套转换知识，转换归 worker。runlog 仍吃全量 turn（T2；T3-2 起含子
// 代理条目）：complete 分支两投影分拣——runlog 扩展行 + 各 agent 的终稿行，agent/model 两列随行；
// root 终稿 assistant 行 = pending[""]（= Σ root turn 正文，收口替换的锚）。**error / 闸失 =
// turn 零写入**——与「error 结局只留 user 那一半」的既有形状一致。
//
// 守卫 = 统一谓词「闸在手上」（status='running' AND lease_until > now() AND lease_epoch = 本执行者，
// 与读侧同式 + 令牌）：影响 0 行 = 本 run 不归自己了（已放 / 已被清扫 / 租约已过 / 已被接管）
// → 空转（false, nil）。它同时是竞态防线：行已翻 error 就不 INSERT——runlog 不会出现第二行 assistant。
//
// Redis 半在 commit 后：压 terminal + EXPIRE ttl + 删 runepoch。失败不补偿（§8.4）：闸确实放了
// （ok=true），runlive 到 TTL 收敛成 gone、客户端从 log 拿全文——B1 冗余收口兜住。
// 定稿正文不读 Redis：complete 分支用 pending[""]（turn 里 root assistant 文本的累计）。
func (s *Store) EndRun(ctx context.Context, sessionID SessionID, runID RunID, epoch int64, status string,
	staged []StagedCompaction, mhRows []ModelMessage, turn []TurnEntry) (eventOffset, runlogOffset int, ok bool, err error) {
	var nextSeq int64
	// stopped 收尾标记（doc/17 §4，2026-10-15 用户点头 A1）：守卫 0 行不再一律空转——
	// 行已被 stop 端点翻成 stopped 时，走 stopped 收尾（只写已配对工具行），terminal 以库为准。
	stopped := false
	// wakeTenant 供提交后的调度器唤醒（doc/72 §9.1「来源会话 run 结束」写点）：来源会话
	// 一空下来，挂起的交付通知才可能认领；顺带叫醒 Task 执行 run 的对账，不必等下一轮对账。
	var wakeTenant string
	err = s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Raw(`SELECT tenant_id FROM sessions WHERE id = ?`, sessionID).Scan(&wakeTenant).Error; err != nil {
			return err
		}
		// 两类工具行的 INSERT 构造（complete 与 stopped 两分支共用同一条 SQL，字段序一致）：
		// seq 取会话内 MAX+1（与会话其他写行同式）。
		insertToolResult := func(e TurnEntry) error {
			payload, err := json.Marshal(toolResultPayload{Name: e.ToolName, Output: e.Text, ToolCallID: e.ToolCallID})
			if err != nil {
				return err
			}
			logID, err := NewRowID("rl_")
			if err != nil {
				return err
			}
			return tx.Exec(
				`INSERT INTO runlog_entries (id, session_id, seq, run_id, role, agent, model, message_id, text, payload, created_at)
				 VALUES (?, ?, (SELECT COALESCE(MAX(seq), 0) + 1 FROM runlog_entries WHERE session_id = ?),
				         ?, 'tool_result', ?, ?, NULL, ?, ?, now())`,
				logID, sessionID, sessionID, runID, Nullable(e.Agent), Nullable(e.Model), e.Text, string(payload)).Error
		}
		insertToolCalls := func(e TurnEntry, calls []schema.ToolCall) error {
			agentSQL, modelSQL := Nullable(e.Agent), Nullable(e.Model)
			for _, tc := range calls {
				payload, err := json.Marshal(toolCallPayload{Name: tc.Function.Name, Args: tc.Function.Arguments, ToolCallID: tc.ID})
				if err != nil {
					return err
				}
				logID, err := NewRowID("rl_")
				if err != nil {
					return err
				}
				if err := tx.Exec(
					`INSERT INTO runlog_entries (id, session_id, seq, run_id, role, agent, model, message_id, text, payload, created_at)
					 VALUES (?, ?, (SELECT COALESCE(MAX(seq), 0) + 1 FROM runlog_entries WHERE session_id = ?),
					         ?, 'tool_call', ?, ?, NULL, ?, ?, now())`,
					logID, sessionID, sessionID, runID, agentSQL, modelSQL, tc.Function.Name+"("+tc.Function.Arguments+")", string(payload)).Error; err != nil {
					return err
				}
			}
			return nil
		}
		// writeMHRows 把本 run 的模型侧消息行落进 mh（下一枪的模型输入读它）。
		//
		// complete 与失败终态（error/stopped）**共用这一份**——差别不在「写不写」，而在「这一轮说了什么」：
		// complete 写终稿；失败终态写已说出的那半截（turn 里有什么写什么，不编）。
		// 失败且无产出时 rows 为空 → 一行不写（与改造前同形）。
		//
		// 逐轮落 mh（写入源 = mhRows，Seq 由生产方赋值）：assistant 轮带 tool_calls、tool 轮带
		// tool_call_id——下一轮 prepareInput 就按这两列重建 OpenAI 工具消息。两列「缺席即 NULL」
		// （与 message_id 同约定）：assistant 轮的 tool_call_id、tool 轮的 tool_calls、无调用的终轮
		// 两列，一律不写字面空串。旧「遍历 turn 跳子代理」的 root-only 分拣已上移 worker
		// （转换知识不进存储层）——mhRows 已全是本 run 该进模型输入的行，此处只做机械搬运。
		writeMHRows := func(rows []ModelMessage) error {
			for _, m := range rows {
				var callsSQL, callIDSQL any // nil = NULL
				if len(m.ToolCalls) > 0 {
					b, err := json.Marshal(m.ToolCalls)
					if err != nil {
						return err
					}
					callsSQL = string(b)
				}
				if m.ToolCallID != "" {
					callIDSQL = m.ToolCallID
				}
				msgID, err := NewRowID("msg_")
				if err != nil {
					return err
				}
				if err := tx.Exec(
					`INSERT INTO run_model_messages (id, session_id, run_id, seq, role, text, tool_calls, tool_call_id, compacted, created_at)
					 VALUES (?, ?, ?, ?, ?, ?, ?, ?, false, now())`,
					msgID, sessionID, runID, m.Seq, m.Role, m.Text, callsSQL, callIDSQL).Error; err != nil {
					return err
				}
			}
			return nil
		}

		// rootUsage 是本 run root 最后一枪的账单（complete 分支的租户用量记账要用它；
		// 失败终态不用记账——失败那轮花掉的 token 另案算，见 doc 的遗留项）。
		var rootUsage *UsageBill

		// writeTurnRows 把 turn 落成 runlog 行（历史面）：工具结果行 / 工具调用行 / assistant 文本行。
		//
		// complete 与失败终态共用：complete 写终稿（Σ root 正文），失败终态写已说出的那半截。
		// rootAlways=true → root 的 assistant 行恒写（complete：那是定稿锚，空正文也写）；
		// rootAlways=false → 只在真说了话时写（失败终态：没说就一行不写，不制造空行）。
		//
		// 行形状与改造前逐字一致（agent NULL + model=主 ref 的终稿行、子代理各归各的调用、
		// payload 列随行落账单）——失败终态复用同一套写口，不另开形状。
		writeTurnRows := func(rootAlways bool) error {
			pending := map[string]string{} // agent 名 → 该 agent 已出的 assistant 文本累计（root 键 = ""）
			var segments []RunlogSegment   // root 行内的提问分段切点（planning §3.1）
			for _, e := range turn {
				if e.Role == "tool" {
					if err := insertToolResult(e); err != nil {
						return err
					}
					continue
				}
				pending[e.Agent] += e.Text
				// 人等的工具调用在 root 正文里留一个切点：End = 此刻 root 已累积正文的
				// rune 长度（前端按 code point 切），ToolCallID 供问题行挂回该段。
				if e.Agent == "" {
					for _, tc := range e.ToolCalls {
						if waitToolNames[tc.Function.Name] {
							segments = append(segments, RunlogSegment{End: len([]rune(pending[""])), ToolCallID: tc.ID})
						}
					}
				}
				if e.Agent != "" && len(e.ToolCalls) == 0 {
					logID, err := NewRowID("rl_")
					if err != nil {
						return err
					}
					// 子代理终稿行随行落本枪账单（doc/27 A3）：payload 列 = usage JSON；账单缺失
					// （Usage nil = 厂商没报）不写列（payload NULL）。
					var usageSQL any
					if e.Usage != nil {
						b, err := json.Marshal(e.Usage)
						if err != nil {
							return err
						}
						usageSQL = string(b)
					}
					if err := tx.Exec(
						`INSERT INTO runlog_entries (id, session_id, seq, run_id, role, agent, model, message_id, text, payload, created_at)
						 VALUES (?, ?, (SELECT COALESCE(MAX(seq), 0) + 1 FROM runlog_entries WHERE session_id = ?),
						         ?, 'assistant', ?, ?, NULL, ?, ?, now())`,
						logID, sessionID, sessionID, runID, Nullable(e.Agent), Nullable(e.Model), pending[e.Agent], usageSQL).Error; err != nil {
						return err
					}
					pending[e.Agent] = ""
					continue
				}
				if err := insertToolCalls(e, e.ToolCalls); err != nil {
					return err
				}
			}
			if !rootAlways && pending[""] == "" {
				// 这一轮一个字都没说成 → 不写空的 root 行（不留空壳）。
				return nil
			}
			// root 模型生效 ref（行的 model 值）：取自 root 条目的 Model（turn 全空 = 无模型产物，
			// 照旧 NULL）。root 账单 = 最后一个带 Usage 的 root 条目（多枪工具循环取最后一枪）。
			rootModel := ""
			rootUsage = nil
			for _, e := range turn {
				if e.Agent == "" && e.Model != "" {
					rootModel = e.Model
					break
				}
			}
			for _, e := range turn {
				if e.Agent == "" && e.Usage != nil {
					rootUsage = e.Usage
				}
			}
			logID, err := NewRowID("rl_")
			if err != nil {
				return err
			}
			// assistant 文本行（text=pending[""]）：与旧形状逐字节一致（agent NULL + model=主 ref），
			// 「Σ root turn 正文 == 定稿全文」的收口锚。payload 列随行落 root 最后一枪账单
			// （doc/27 A3；账单缺失 = 厂商没报，不写列）；含等人工具时同列追加分段清单
			// （planning §3.1；无提问的 run 字节不变）。
			// RETURNING 拿回本行 seq 即 runlogOffset（旧 Lua 的 LLEN 语义）。
			var usageSQL any
			if rootUsage != nil || len(segments) > 0 {
				b, err := json.Marshal(assistantLogPayload{UsageBill: rootUsage, Segments: segments})
				if err != nil {
					return err
				}
				usageSQL = string(b)
			}
			if err := tx.Raw(
				`INSERT INTO runlog_entries (id, session_id, seq, run_id, role, agent, model, message_id, text, payload, created_at)
				 VALUES (?, ?, (SELECT COALESCE(MAX(seq), 0) + 1 FROM runlog_entries WHERE session_id = ?),
				         ?, 'assistant', NULL, ?, NULL, ?, ?, now())
				 RETURNING seq`,
				logID, sessionID, sessionID, runID, Nullable(rootModel), pending[""], usageSQL).Scan(&nextSeq).Error; err != nil {
				return err
			}
			return nil
		}

		// accountUsage 把本 run 的 token 记进租户的日用量表。
		//
		// 2026-10-22：从「只在 complete 分支记」改成**三个终态都记**——失败那一轮照样花了
		// 厂商的 token，租户照样付了钱，统计却不记 → 用量偏低（将来按用量计费就会少收）。
		// rootUsage 由 writeTurnRows 算好（最后一枪 root 的账单）。
		accountUsage := func() error {
			if rootUsage == nil || rootUsage.TotalTokens == 0 {
				return nil
			}
			var tid string
			if err := tx.Raw(`SELECT tenant_id FROM sessions WHERE id = ?`, sessionID).Scan(&tid).Error; err != nil {
				return err
			}
			if tid == "" {
				return nil
			}
			day := time.Now().UTC().Format("2006-01-02")
			return tx.Exec(`
INSERT INTO tenant_usage_daily (tenant_id, day, tokens) VALUES (?, ?, ?)
ON CONFLICT (tenant_id, day) DO UPDATE SET tokens = tenant_usage_daily.tokens + EXCLUDED.tokens`,
				tid, day, rootUsage.TotalTokens).Error
		}

		res := tx.Exec(
			`UPDATE runs SET status = ?, finished_at = now(), lease_until = NULL
			 WHERE id = ? AND session_id = ? AND status = 'running' AND lease_until > now()
			   AND lease_epoch = ?`,
			status, runID, sessionID, epoch)
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			// 守卫 0 行补读现状（doc/17 §4）：stop 端点的 UPDATE 只带 status='running' 条件，
			// 不查租约——它赢了竞态后本守卫必然 0 行。此时收尾归 stopped：历史只写已配对工具行。
			// 令牌不同 = 本执行者已被接管，即使行恰好是 stopped 也不许写（doc/30 §7：
			// 旧进程的每次写都自然失败）；只有同令牌的 stopped 才走收尾分支。
			var cur struct {
				Status     string
				LeaseEpoch int64
			}
			res := tx.Raw(`SELECT status, lease_epoch FROM runs WHERE id = ? AND session_id = ?`,
				runID, sessionID).Scan(&cur)
			if res.Error != nil {
				return res.Error
			}
			if res.RowsAffected == 0 || cur.LeaseEpoch != epoch || cur.Status != "stopped" {
				return errGateLost
			}
			stopped = true
			// stopped 收尾：**写这一轮已产出的内容**（工具行 + 已说出的那半截文本），与 error
			// 终态同待遇——两者都是「这一轮做了一半」，差别只在 stopped 是人按的。
			// 不翻转 compacted、不写摘要行、不登记记忆任务；被杀在途的调用由 worker 侧配平
			// （balanceToolResults）补一条「没拿到结果」的合成行，不编造结果。
			// turn 为空（一个字都没说成）→ 一行不写，与改造前同形。
			if err := writeMHRows(mhRows); err != nil {
				return err
			}
			if err := writeTurnRows(false); err != nil {
				return err
			}
			// runlogOffset 仍返回当前高水位（与下方非 complete 分支同式）。
			if err := tx.Raw(
				`SELECT COALESCE(MAX(seq), 0) FROM runlog_entries WHERE session_id = ?`,
				sessionID).Scan(&nextSeq).Error; err != nil {
				return err
			}
			// 用量记账：被停的那一轮也花了 token。
			if err := accountUsage(); err != nil {
				return err
			}
			// stopped 终态即删账本（doc/30 §6.3）：本场不再续跑，现场没人要了。
			return tx.Exec(`DELETE FROM run_journal WHERE run_id = ?`, runID).Error
		}
		if status == "complete" {
			// 压缩落库先于定稿写（同笔事务，顺序无约束）：两写要么随本笔全成，要么整笔回滚。
			// 并集翻转（19v6-10 §5）：两集合先各自并集、各一条 UPDATE——
			//   drop 集整 run 翻死（原文保留）；merged 集只翻 seq=0（keep 区活摘要 run 退役旧摘要、
			//   原文行留着，保留区才不丢）；
			// UPDATE 带 compacted = false 条件——幂等半写防护：只压还可见的行（重复 run_id 天然去重）。
			// 翻转先于摘要写：挂点槽若已有旧摘要（同槽换代），先被翻死、再被 UPSERT 焕新。
			var dropIDs, mergedIDs []string
			seenDrop := map[RunID]bool{}
			seenMerged := map[RunID]bool{}
			for _, sc := range staged {
				for _, id := range sc.DropRunIDs {
					if !seenDrop[id] {
						seenDrop[id] = true
						dropIDs = append(dropIDs, string(id))
					}
				}
				for _, id := range sc.MergedSummaryRunIDs {
					if !seenDrop[id] && !seenMerged[id] {
						seenMerged[id] = true
						mergedIDs = append(mergedIDs, string(id))
					}
				}
			}
			if len(dropIDs) > 0 {
				if err := tx.Model(&RunModelMessage{}).
					Where("session_id = ? AND compacted = false AND run_id IN ?", sessionID, dropIDs).
					Update("compacted", true).Error; err != nil {
					return err
				}
			}
			if len(mergedIDs) > 0 {
				if err := tx.Model(&RunModelMessage{}).
					Where("session_id = ? AND compacted = false AND run_id IN ? AND seq = 0", sessionID, mergedIDs).
					Update("compacted", true).Error; err != nil {
					return err
				}
			}
			if len(staged) > 0 {
				last := staged[len(staged)-1]
				msgID, err := NewRowID("msg_")
				if err != nil {
					return err
				}
				// 摘要行：seq=0 / role='user'（输入侧 default 分支映射成 UserMessage，§10.3 第 2 条）/
				// compacted=false（它就是要被读回模型输入的那条）。只落最后一份（前面的摘要被后续
				// 折叠整体吸收，从未落库）。UPSERT（19v6-10 §5 SQL 逐字）：挂点槽撞自己上一次的
				// seq0 行 = 同槽换代——换 text、翻回可见，id 不动（行还是那行）；
				// 槽空（Run fold 常态）= INSERT 原样生效。
				if err := tx.Exec(
					`INSERT INTO run_model_messages (id, session_id, run_id, seq, role, text, compacted, created_at)
					 VALUES (?, ?, ?, 0, 'user', ?, false, now())
					 ON CONFLICT (run_id, seq) DO UPDATE SET text = EXCLUDED.text, compacted = false`,
					msgID, sessionID, last.AttachRun, last.Summary).Error; err != nil {
					return err
				}
			}
			// 本 run 的模型侧消息逐轮落 mh（写入源 = mhRows，Seq 由生产方赋值）——
			// 与失败终态共用同一个写口（见上面的 writeMHRows）。
			if err := writeMHRows(mhRows); err != nil {
				return err
			}
			// runlog 全量行（T3-2，消息粒度）：root 与子代理都写——tool 条目 → tool_result 行；
			// assistant 条目 → tool_call 行 + 文本进该 agent 的暂存。与失败终态共用同一个写口。
			if err := writeTurnRows(true); err != nil {
				return err
			}
			// 记忆兜底抽取任务（doc/65 §4.5）：**与 run 定稿同一笔事务**登记——
			// run 定稿 ⇒ 待抽任务一定存在；进程在 COMMIT 后崩溃也有补偿线索。
			// 只登记 complete（error/stopped 没有可信结果，EndRun 本就不写完整轨迹）。
			// 登记失败 = 整笔回滚——与「同事务」同义，不是新增的异步失败面。
			//
			// 幂等靠 dedup_key（postrun:<run_id>）：重复定稿（续跑再定稿）复用同一行，
			// 不产生第二条任务。run_id 因此**不再全局唯一**（一个 run 可有 inrun/postrun/tidy 多条）。
			// Postrun 开关（默认开）：Extract=on 仍可只跑 inrun，关掉定稿兜底。
			if s.memPorts.PostrunActive && s.memPorts.RegisterPostrun != nil {
				var owner struct {
					TenantID    string
					UserID      string
					WorkspaceID string
				}
				if err := tx.Raw(`SELECT tenant_id, user_id, workspace_id FROM sessions WHERE id = ?`, sessionID).Scan(&owner).Error; err != nil {
					return err
				}
				if err := s.memPorts.RegisterPostrun(ctx, tx, PostrunJob{
					RunID:         runID,
					SessionID:     sessionID,
					TenantID:      owner.TenantID,
					DefaultTenant: "default",
					UserID:        owner.UserID,
					Workspace:     owner.WorkspaceID,
				}); err != nil {
					return err
				}
			}
			// 用量记账：三个终态都记（失败那轮也花了钱）。
			if err := accountUsage(); err != nil {
				return err
			}
		} else {
			// error 终态：**写这一轮已产出的内容**（工具行 + 已说出的那半截文本）。
			// 「失败且无产出」→ turn 为空 → 一行不写（与改造前同形）；
			// 「失败但有产出」→ 落库，页面刷新后仍看得见这半截，模型的下一枪也接得上。
			// 不翻转 compacted、不写摘要行、不登记记忆任务（记忆只吃 complete 的可信结果）。
			if err := writeMHRows(mhRows); err != nil {
				return err
			}
			if err := writeTurnRows(false); err != nil {
				return err
			}
			// 用量记账：失败那轮也花了 token（2026-10-22，从只在 complete 记改成三终态都记）。
			if err := accountUsage(); err != nil {
				return err
			}
			// runlogOffset 仍返回当前高水位（旧 Lua 的 LLEN 语义原样）。
			if err := tx.Raw(
				`SELECT COALESCE(MAX(seq), 0) FROM runlog_entries WHERE session_id = ?`,
				sessionID).Scan(&nextSeq).Error; err != nil {
				return err
			}
		}
		// 终态即删账本（doc/30 §6.3）：complete / error 同一条路。闸失（上面 0 行）不删——
		// 账本可能正被接管者使用（A3）。
		return tx.Exec(`DELETE FROM run_journal WHERE run_id = ?`, runID).Error
	})
	if err != nil {
		if errors.Is(err, errGateLost) {
			return 0, 0, false, nil
		}
		return 0, 0, false, err
	}
	// stopped 收尾 terminal 以库为准（doc/17 §4）：worker 侧事件循环因取消走 error 出口，
	// status 形参会带着 "error" 进来——帧不许说谎，stopped 就是 stopped。
	if stopped {
		status = "stopped"
	}
	s.PublishTaskWake(ctx, wakeTenant, "run_end", string(runID))
	terminalJSON, err := json.Marshal(Frame{Kind: "terminal", Status: status})
	if err != nil {
		return 0, int(nextSeq), true, err
	}
	eventOffset, err = s.runliveFinish(ctx, runID, string(terminalJSON))
	return eventOffset, int(nextSeq), true, err
}

// StopRun 是手动停止的 PG 半（doc/17 §4）：条件 UPDATE `status='running'`——影响 1 行 =
// 这次停止赢过了正常收尾的竞态（与 EndRun 守卫同抢这一行，SQL 序列化保证只有一个赢家）；
// 0 行 = 已是 complete/error/stopped，读回当前状态原样返回不改写。行不存在 = 未找到。
// 只翻行，不压 terminal 帧、不动 Redis——收尾归 worker 的 EndRun stopped 分支（一个出口）。
func (s *Store) StopRun(ctx context.Context, runID RunID) (status string, found bool, err error) {
	err = s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		res := tx.Exec(
			`UPDATE runs SET status = 'stopped', finished_at = now(), lease_until = NULL
			 WHERE id = ? AND status = 'running'`, runID)
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 1 {
			status, found = "stopped", true
			// 用户停止 = 本场不再续跑：账本随停止同笔删（doc/30 §6.3）。
			return tx.Exec(`DELETE FROM run_journal WHERE run_id = ?`, runID).Error
		}
		var cur string
		if err := tx.Raw(`SELECT status FROM runs WHERE id = ?`, runID).Scan(&cur).Error; err != nil {
			return err
		}
		if cur == "" {
			return nil
		}
		status, found = cur, true
		return nil
	})
	if err == nil && found && status == "stopped" {
		// 停止也是一次调度事实（doc/72 §9.1）：Task 停止后依赖阻断、组收口要尽快跑；
		// 租户只作诊断字段，读不到也照样叫醒（调度器按 PG 真源工作）。
		var tid string
		if qerr := s.db.WithContext(ctx).Raw(
			`SELECT tenant_id FROM sessions WHERE id = (SELECT session_id FROM runs WHERE id = ?)`,
			runID).Scan(&tid).Error; qerr == nil {
			s.PublishTaskWake(ctx, tid, "run_stop", string(runID))
		}
	}
	return status, found, err
}

// RenewLease 由 worker watchdog 在生成期间定期调用（§8.3）：PG 半是 CAS 本体——
// `UPDATE runs SET lease_until = now()+lease WHERE id AND session_id AND status='running'
//
//	AND lease_until > now() AND lease_epoch = ?`，
//
// 影响 0 行 = 闸已不属于本 run（已放 / 已易主 / 租约已过 / 已被接管）→ (false, nil) = 判死，调用方停续。
// `lease_until > now()` 那一半是「过期不可复活」：少了它，「过期但未清扫」的 run 会被迟到续约复活，
// 调用方手里的 turn 会被定稿。`lease_epoch` 那一半是「接管后旧执行者失效」（doc/30 §7）。
// Redis 半（runlive 与 runepoch 两键 PEXPIRE 回 lease）在 PG 说活之后才刷；令牌不符 = 本执行者已不是当前一代（false, nil），
// Redis 败 → error，watchdog 下一拍重试（PG 半已续，多续一次无害）。
func (s *Store) RenewLease(ctx context.Context, sessionID SessionID, runID RunID, epoch int64) (bool, error) {
	leaseExpr, leaseArg := sqlLeaseUntil(s.db, s.leaseTTL)
	res := s.db.WithContext(ctx).Exec(
		`UPDATE runs SET lease_until = `+leaseExpr+`
		 WHERE id = ? AND session_id = ? AND status = 'running' AND lease_until > now()
		   AND lease_epoch = ?`,
		leaseArg, runID, sessionID, epoch)
	if res.Error != nil {
		return false, res.Error
	}
	if res.RowsAffected == 0 {
		return false, nil
	}
	if s.rdb == nil {
		return s.durableRenewEpoch(ctx, runID, epoch)
	}
	n, err := renewRedisScript.Run(ctx, s.rdb,
		[]string{keyRunlive(runID), keyRunepoch(runID)},
		int64(s.leaseTTL/time.Millisecond), epoch).Int64()
	if err != nil {
		return false, err
	}
	if n == 0 {
		return false, nil
	}
	return true, nil
}

// ResumeClaim 是 ClaimResume 的产物：新执行者身份（session + epoch）+ 重放原料（账本全序）。
// Rows 在 claim 事务内读——FOR UPDATE 已把旧写者挡在外面（它们的账本插入持 FOR SHARE，
// claim 必须等它们提交或退出，doc/30 §11.5），所以这份快照就是接管者看到的权威账本。
type ResumeClaim struct {
	SessionID SessionID
	Epoch     int64
	Rows      []RunJournal
}

// ClaimResume 是接管 CAS（doc/30 §8.2）：一笔事务里 SELECT ... FOR UPDATE → 四态判定 →
// epoch+1 + 续租约 + finished_at=NULL → 读账本。提交即「本执行者获得这一代令牌」。
//
// 判定顺序即契约：行不存在 404 → 非 running 409 not_resumable → 租约仍有效 409 run_alive
// （可能只是慢了一拍，抢会造成双执行者）→ 次数用尽 409 resume_exhausted。
// resumeCount = epoch-1，与读侧派生同一个算式。
func (s *Store) ClaimResume(ctx context.Context, runID RunID, resumeMax int) (ResumeClaim, error) {
	var claim ResumeClaim
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var row struct {
			SessionID  SessionID
			Status     string
			LeaseEpoch int64
			Alive      sqlBool
		}
		res := tx.Raw(`
SELECT session_id, status, lease_epoch,
       COALESCE(lease_until IS NOT NULL AND lease_until > now(), false) AS alive
  FROM runs WHERE id = ?`+sqlForUpdate(tx), runID).Scan(&row)
		if res.Error != nil {
			return res.Error
		}
		if row.SessionID == "" && row.Status == "" {
			return errRunNotFound
		}
		if row.Status != "running" {
			return errNotResumable
		}
		if row.Alive {
			return errRunAlive
		}
		if int(row.LeaseEpoch-1) >= resumeMax {
			return errResumeExhausted
		}
		leaseExpr, leaseArg := sqlLeaseUntil(tx, s.leaseTTL)
		if err := tx.Raw(
			`UPDATE runs
			    SET lease_epoch = lease_epoch + 1,
			        lease_until = `+leaseExpr+`,
			        finished_at = NULL
			  WHERE id = ? RETURNING lease_epoch`,
			leaseArg, runID).Scan(&claim.Epoch).Error; err != nil {
			return err
		}
		// 接管即告知：被接管的这一代（row.LeaseEpoch）按契约要有一条 task_interrupted 通知。
		// 与调度器的中断检测互为先后时 dedup 只留一条；普通聊天 run 的 session 不是
		// agent_task，SELECT 落空就不插。
		if rev := s.reverse(); rev != nil {
			if err := rev.InsertInterruptedOnClaimTx(tx, runID, row.LeaseEpoch); err != nil {
				return err
			}
		}
		if err := tx.Where("run_id = ?", runID).Order("seq").Find(&claim.Rows).Error; err != nil {
			return err
		}
		claim.SessionID = row.SessionID
		return nil
	})
	if err != nil {
		return ResumeClaim{}, err
	}
	return claim, nil
}

// AbandonClaim 是 claim 后 Redis 种子失败的补偿（doc/30 §8.3）：把本代租约改成过期，
// 让下一次 claim 立刻可接（epoch 不回退——令牌不能倒流，这次尝试消耗一次 resume 次数）。
func (s *Store) AbandonClaim(ctx context.Context, runID RunID, epoch int64) error {
	expr := `now() - interval '1 second'`
	if SqliteDB(s.db) {
		expr = `datetime('now', '-1 seconds')`
	}
	return s.db.WithContext(ctx).Exec(
		`UPDATE runs SET lease_until = `+expr+`
		  WHERE id = ? AND lease_epoch = ?`, runID, epoch).Error
}

// Reset 全局归零（dev-only 端点 /api/dev/reset 的底座，§8.4）：PG 全表 TRUNCATE + `SCAN tk:*` + UNLINK，
// 返回 Redis 删除**键数**（响应字节与旧形态一致）。
// `runs` 必须清——它是准入的落点，漏清则幽灵 running 行永久残留
// （清扫只在新 POST 时按 session_id 触发，旧 session 已 404，再没人替它扫）；
// 记忆层（memory_items / memory_jobs）是引擎自己的状态，同属「引擎自己的东西」，全局归零一并清；
// 持久 Task 五表（agent_orchestrations / agent_tasks / agent_task_links / agent_notifications /
// agent_notification_attempts）与后台命令表 background_jobs（doc/82 §6.4）同批。
// 旧的 `notes` 表已随存量迁移退役（doc/65 §6.1），不再出现在 TRUNCATE 列表里——
// 表都不在了，还 TRUNCATE 它会直接报错。
func (s *Store) Reset(ctx context.Context) (deleted int, err error) {
	if err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if s.flowDropRoles != nil {
			if err := s.flowDropRoles(tx); err != nil {
				return err
			}
		}
		// v2 过程表按依赖顺序清；只 TRUNCATE 当前库真实存在的表，不引用已删除的 flow_steps。
		// CASCADE 用于旧库升级窗口的残留 v1 依赖，正常 v2 库无额外依赖。
		flowTables := []string{
			"flow_model_receipts", "flow_call_reservations", "flow_network_leases",
			"flow_notifications", "flow_events", "flow_agent_calls", "flow_executions",
			"flow_driver_instances", "flow_draining_builds", "flow_model_usage_keys", "flow_runs",
		}
		existing := make([]string, 0, len(flowTables))
		for _, table := range flowTables {
			var ok bool
			if err := tx.Raw(`SELECT to_regclass(?) IS NOT NULL`, table).Scan(&ok).Error; err != nil {
				return err
			}
			if ok {
				existing = append(existing, table)
			}
		}
		if s.memPorts.TruncateAll != nil {
			if err := s.memPorts.TruncateAll(ctx, tx); err != nil {
				return err
			}
		}
		base := `tenant_invitations, tenant_agents, tenant_settings, tenant_usage_daily, audit_log, refresh_tokens, tenant_members, tenants, users, sessions, runs, run_model_messages, runlog_entries, run_journal, agent_orchestrations, agent_tasks, agent_task_links, agent_notifications, agent_notification_attempts, background_jobs`
		if s.memPorts.TruncateAll == nil {
			base = `tenant_invitations, tenant_agents, tenant_settings, tenant_usage_daily, audit_log, refresh_tokens, tenant_members, tenants, users, sessions, runs, run_model_messages, runlog_entries, memory_items, memory_jobs, run_journal, agent_orchestrations, agent_tasks, agent_task_links, agent_notifications, agent_notification_attempts, background_jobs`
		}
		if len(existing) > 0 {
			base += ", " + strings.Join(existing, ", ")
		}
		return tx.Exec(`TRUNCATE TABLE ` + base + ` CASCADE`).Error
	}); err != nil {
		return 0, err
	}
	var cursor uint64
	for {
		keys, next, err := s.rdb.Scan(ctx, cursor, keyPrefix+"*", 500).Result()
		if err != nil {
			return deleted, err
		}
		if len(keys) > 0 {
			n, err := s.rdb.Unlink(ctx, keys...).Result()
			if err != nil {
				return deleted, err
			}
			deleted += int(n)
		}
		if next == 0 {
			return deleted, nil
		}
		cursor = next
	}
}

// nullable 把「空串 = 缺省」翻成 SQL NULL（T3-2：runlog 的 agent/model 两列空/非空都可能，
// 惯例不变——NULL 入、读侧归一成 ""）。
func Nullable(v string) any {
	if v == "" {
		return nil
	}
	return v
}

// isUniqueViolation 认「唯一约束冲突」：TranslateError 路径翻成 gorm.ErrDuplicatedKey；
// 兜底按 SQLSTATE 23505 直认（raw Exec 等路径可能不经翻译层）。
// 它是「插入失败本身就是闸」的唯一判定点——认漏 = 会话忙报成 500。
func IsUniqueViolation(err error) bool {
	if errors.Is(err, gorm.ErrDuplicatedKey) {
		return true
	}
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505"
}

// truncateTitle 截首条用户消息作会话 title 初值（§8.6 待定项③：初值取截断、之后不重写）。
// 按 rune 截、80 字——只影响展示列，不进四个 API 的契约字节。
func TruncateTitle(text string) string {
	const maxRunes = 80
	r := []rune(text)
	if len(r) <= maxRunes {
		return text
	}
	return string(r[:maxRunes])
}
