// 本文件是存储层的 PG 半：五张表的 GORM model、建表（AutoMigrate），以及纯 PG 的读方法。
//
// 边界（planning §8）：**GORM 只管「行 ↔ struct」**——契约 JSON（Row/Frame 的字段序）由 Go 结构体
// 渲染，不经 GORM；全设计零 JSONB。表名/列名即 19v6-03 与 planning §8.2 的定稿形态。
//
// 「闸在手上」的统一谓词（三处共用：读侧 / endRun 守卫 / 清扫的补集）：
//
//	status='running' AND lease_until > now()
//
// ——它就是现役 Redis 形态「tk:live 键存在且等于本 run」的 DB 等价物（A7 的租约语义）。
package runengine

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/cloudwego/eino/schema"
	"github.com/oklog/ulid/v2"
	"gorm.io/gorm"
)

// Session = `sessions` 表（19v6-03 + doc/28 A1）：会话登记，存在即已登记（懒建于 POST 事务内）。永久状态。
// TenantID/UserID 是归属；Visibility 默认 private，tenant 表示同租户成员只读。
type Session struct {
	ID    SessionID `gorm:"primaryKey"`
	Title string    `gorm:"not null"` // 展示字段（会话列表用），非契约；初值 = 首条用户消息截断
	// Icon 是用户在侧栏右键给会话挑的 emoji 标记（icons.go 白名单）；空串 = 没设图标。
	Icon        string  `gorm:"not null;default:''"`
	TenantID    string  `gorm:"not null;default:'';index:sessions_tenant_visibility,priority:1"`
	UserID      string  `gorm:"not null;default:''"`
	Visibility  string  `gorm:"not null;default:private;index:sessions_tenant_visibility,priority:2"`
	AgentID     string  `gorm:"not null;default:''"`
	WorkspaceID *string `gorm:"index"` // 空 = 游离会话，作业根仍是 sessions/<sid>/
	// Kind 区分普通聊天会话与 Task 执行会话（doc/70 §5.5）：agent_task 会话不进普通聊天列表，
	// 归属仍是原用户与原项目。
	Kind      string    `gorm:"not null;default:chat"`
	CreatedAt time.Time `gorm:"not null;index:sessions_tenant_visibility,priority:3"`
	// DeletedAt 非空表示这场会话已经随项目删掉。按 id 取、列表、抢闸都要把它当成没有这行。
	DeletedAt *time.Time `gorm:"column:deleted_at"`
}

func (Session) TableName() string { return "sessions" }

// Run = `runs` 表：run = 闸 + 状态 + 租约（执行单元本身），不存消息文本（消息在 run_model_messages）。
// 闸本体 = 部分唯一索引 one_live_run_per_session（status='running' 的行上 session_id 唯一）——
// INSERT 冲突就是 409 的证据（AGENTS.md「闸放数据库不放进程」，19v6-01 §1 点名此索引名）。
type Run struct {
	ID         RunID      `gorm:"primaryKey"`
	SessionID  SessionID  `gorm:"not null;uniqueIndex:one_live_run_per_session,where:status = 'running';index:runs_session_status_lease,priority:1"`
	Status     string     `gorm:"not null;index:runs_session_status_lease,priority:2"` // running / complete / error / stopped
	LeaseUntil *time.Time `gorm:"index:runs_session_status_lease,priority:3"`          // 活行租约（终态置 NULL）；出生即带，watchdog 续
	// LeaseEpoch 是接管令牌（doc/30 §7）：出生 = 1，每一次 claim 续跑 +1；所有写点带它，
	// 被接管后旧进程的每次写都自然失败。default:1 让 AutoMigrate 给存量 running 行补 1。
	LeaseEpoch int64     `gorm:"not null;default:1"`
	CreatedAt  time.Time `gorm:"not null"`
	FinishedAt *time.Time
	// WorkspaceID 是这场 run 要写的项目。2026-10-22 起不再有「空 = 游离会话」：
	// 每场会话都挂一个项目（没指定就用该成员的默认项目），产出落项目目录。
	// 原「活行上的部分唯一索引 one_live_run_per_workspace 保证同一项目同时只有一场 running」
	// 已随项目闸退役而删除（doc/42）。
	WorkspaceID *string
	// ExecutionMode 固定这场 run 的装配方式；恢复不能借 UI 选择改成 Flow。
	ExecutionMode string `gorm:"not null;default:agent"`
	// PlanMode 是计划模式真源（doc/47 §5.1）：enter_plan_mode 置 true、方案批准置 false。
	// 不出 API；resume 起手从这里播种进程内守卫快照。
	PlanMode bool `gorm:"not null;default:false"`
}

func (Run) TableName() string { return "runs" }

// RunModelMessage = `run_model_messages` 表：run 内的模型侧消息序列（model_history 的落库形态）。
// worker 组装模型输入的唯一读源（单表：WHERE session_id AND compacted=false ORDER BY run_id, seq）。
// 表名即真源划分——模型侧投影，历史展示永不读它（只读 runlog）。
// 主键 id（msg_<ULID>）供未来 tool_call/HITL 引用某条消息；与契约字段 messageId（客户端生成的 m_1）是两回事。
// T2 加 tool_calls / tool_call_id 两列：重建 OpenAI 工具消息（assistant 带 calls、tool 带回指）。
// 一次工具循环的 4 行样例（同一 run 内）：
//
//	Seq  Role       Text                                         ToolCalls                                                                                             ToolCallID  说明
//	1    user       "现在几点？"                                  ""                                                                                                    ""          POST 投递
//	2    assistant  ""                                           `[{"id":"call_abc","type":"function","function":{"name":"get_time","arguments":"{\"tz\":\"Asia/Shanghai\"}"}}]`  ""          模型返回工具调用，原生 JSON 不重编码
//	3    tool       "2026-10-10T15:30:00+08:00"                 ""                                                                                                    "call_abc"  工具结果，tool_call_id 必须与上一行某条 id 字面完全相等（模型靠字符串关联，非行号）
//	4    assistant  "现在是 15:30。"                              ""                                                                                                    ""          终稿正文
type RunModelMessage struct {
	ID         string    `gorm:"primaryKey"`
	SessionID  SessionID `gorm:"not null;index:run_model_messages_input,where:compacted = false"` // 冗余列：消息不跨 run/session 移动
	RunID      RunID     `gorm:"not null;uniqueIndex:run_model_messages_run_seq,priority:1"`
	Seq        int       `gorm:"not null;uniqueIndex:run_model_messages_run_seq,priority:2"` // run 内序号，从 1 起；0 = compact 摘要行
	Role       string    `gorm:"not null"`                                                   // OpenAI 标准枚举：system/user/assistant/tool（本步产生 user/assistant/tool）
	Text       string    `gorm:"not null"`
	ToolCalls  string    // assistant 行：[]schema.ToolCall 的原生 JSON（Index 保留，回放/续轮原样）——可空
	ToolCallID string    // tool 行：回指 assistant 行 tool_calls 里的 id——可空
	Compacted  bool      `gorm:"not null"` // true = 被 compact 压掉的原文行：保留作审计，不进模型输入
	CreatedAt  time.Time `gorm:"not null"`
}

func (RunModelMessage) TableName() string { return "run_model_messages" }

// RunlogEntry = `runlog_entries` 表：历史真源；seq 从 1 起连续——**seq 即 runlogOffset 的列形态**，
// 契约词汇（runlogOffset/nextOffset）不变；列名避用 offset（PG 保留字）。
// 只增不删：「seq N 恒指同一条消息」是客户端对齐游标只前进的地基。
// T2 加 agent / payload 两列：agent 空 = root（T2 恒空，T3 起子代理行非空）；
// payload 只有工具扩展行（role=tool_call/tool_result）有，存帧同款结构化负载的 JSON。
// T3-2 加 model 列：产出该行的模型生效 ref——user 行为空（非模型产物），root 行 = 主 ref，
// 子代理行 = 该规格的生效 ref（md 改 model 的持久验证面，19v6-05 §6）。
type RunlogEntry struct {
	ID        string    `gorm:"primaryKey"` // rl_<ULID>
	SessionID SessionID `gorm:"not null;uniqueIndex:runlog_entries_session_seq,priority:1"`
	Seq       int64     `gorm:"not null;uniqueIndex:runlog_entries_session_seq,priority:2"` // session 内序号 = runlogOffset
	RunID     RunID     `gorm:"not null"`
	Role      string    `gorm:"not null"` // user / assistant / tool_call / tool_result（扩展行随 T2 工具循环）
	Agent     string    // 产出该行的 agent 名；空 = root
	Model     string    // 产出该行的模型生效 ref（T3-2）；空 = 非模型产物（user 行）
	MessageID string    // 仅 user 行（契约：assistant 行无此字段）——可空
	Text      string    `gorm:"not null"`
	Payload   string    // 工具扩展行的结构化 JSON（{"name","args"|"output"}）——可空
	// Internal 标记用户没发过的行（doc/70 §5.6）：交付／协调 run 的 user 指令为 true。
	// 历史读取与可见高水位只统计 internal=false；Task 执行 run 的 user 行仍是 false
	//（agent_task 会话本身已被会话列表那层藏掉）。
	Internal  bool      `gorm:"not null;default:false"`
	CreatedAt time.Time `gorm:"not null"`
}

func (RunlogEntry) TableName() string { return "runlog_entries" }

// RunJournal = `run_journal` 表（doc/30 §6.2）：在途 run 的崩溃账本，**终态即删**（不是历史）。
// 与 runlog 的分工：runlog 只记已定稿的消息、永不删；账本记「模型说到哪、哪些工具可能跑过」，
// 供崩溃续跑重放出模型输入，正常结束/清扫/停止后立即清空。
// seq 由 PG bigserial 发号（GORM autoIncrement）：root 多个工具在 ToolsNode 里并行执行，
// MAX+1 会撞号；重放按 call id 归组，不按 seq 猜配对（§9.1）。
// 三个 role：assistant（模型一枪的合并全文 + tool_calls）/ tool_call（执行前 intent）/
// tool_result（执行后回执）。空串列一律写 ”（不是 NULL）——dev 端点逐字段出，便于 curl 断言。
type RunJournal struct {
	Seq        int64     `gorm:"primaryKey;autoIncrement"`
	RunID      RunID     `gorm:"not null;index:run_journal_run_id"`
	Epoch      int64     `gorm:"not null"`
	Role       string    `gorm:"not null"`
	Text       string    `gorm:"not null"`
	ToolCalls  string    `gorm:"not null;default:''"`
	ToolCallID string    `gorm:"not null;default:''"`
	ToolName   string    `gorm:"not null;default:''"`
	Args       string    `gorm:"not null;default:''"`
	Model      string    `gorm:"not null;default:''"`
	Usage      string    `gorm:"not null;default:''"`
	CreatedAt  time.Time `gorm:"not null"`
}

func (RunJournal) TableName() string { return "run_journal" }

// Workspace 是 workspaces 表（doc/35）：某个用户在当前 tenant 下的一个项目。
// 一行记归属、名字和 visibility。磁盘目录 tenants/<tid>/workspaces/<id>/ 不在创建时建，
// 挂上第一场 run 时由 worker 建。visibility 只有 private 和 tenant，新建是 private。
type Workspace struct {
	ID       string `gorm:"primaryKey"`
	TenantID string `gorm:"not null;index:workspaces_owner,priority:1"`
	UserID   string `gorm:"not null;index:workspaces_owner,priority:2"`
	Name     string `gorm:"not null"`
	// Icon 是用户在侧栏右键给项目挑的 emoji 标记（icons.go 白名单）；空串 = 没设图标。
	Icon       string `gorm:"not null;default:''"`
	Visibility string `gorm:"not null;default:private"`
	// IsDefault 标记「当前租户 × 这个用户」的默认工作区。部分唯一索引保证每对至多一个。
	IsDefault bool      `gorm:"not null;default:false"`
	CreatedAt time.Time `gorm:"not null"`
	// TouchedAt 是「这个项目最近一次被用户动过」的时间（建/改名/换图标刷新），列名 touched_at。
	// 项目列表的展示顺序由它决定（最近动过的在前，客户端排序）。**刻意不叫 UpdatedAt**：
	// GORM 对同名字段有约定式自动跟踪，任何 Model(&Workspace{}) 的 Updates（包括发布标记
	// 这类内部状态翻转）都会被顺手改写，排序就被内部事务搅乱了。只有下面三处显式写它。
	TouchedAt time.Time `gorm:"not null"`
	// 当前发布标记（doc/74 §9.1）：只表示「这个项目正在发布某组的结果」的短窗口，
	// 不保存 Provider 历史。发布准入与新 run 准入共用 workspaceID 的 advisory lock。
	PublicationOrchestrationID string `gorm:"not null;default:''"`
	PublicationEpoch           int64  `gorm:"not null;default:0"`
}

func (Workspace) TableName() string { return "workspaces" }

// CleanerState 是清扫器的两行状态。key=lease 是多副本租约，key=archive 的 watermark 是下一轮的起点。
// 两行在 autoMigrate 里种下，owner 空、时间是 epoch。闸在这张表上，不在进程里。
type CleanerState struct {
	Key       string    `gorm:"primaryKey;type:text"`
	Owner     string    `gorm:"not null;default:'';type:text"`
	ExpiresAt time.Time `gorm:"not null"`
	Watermark time.Time `gorm:"not null"`
}

func (CleanerState) TableName() string { return "cleaner_state" }

// CreateWorkspace 插入一行。id 用 ws_ 前缀。tenant 和 user 由调用方从 token 传入，不从请求体取。
func (s *Store) CreateWorkspace(ctx context.Context, tenantID, userID, name string) (Workspace, error) {
	id, err := NewRowID("ws_")
	if err != nil {
		return Workspace{}, err
	}
	now := time.Now()
	row := Workspace{ID: id, TenantID: tenantID, UserID: userID, Name: name, Visibility: "private", CreatedAt: now, TouchedAt: now}
	if err := s.db.WithContext(ctx).Create(&row).Error; err != nil {
		return Workspace{}, err
	}
	return row, nil
}

// ErrWorkspaceNotFound 表示这行不存在，或当前用户看不见。两种情况对调用方一样。
var ErrWorkspaceNotFound = errors.New("workspace not found")

// ListWorkspaces：只返回这个用户在当前 tenant 下创建的项目，按创建时间再按 id。
// 展示顺序（默认项目第一、最近动过的在前）不在这条 SQL 里——客户端按 touched_at 自排，
// 服务端保持稳定序。
//
// 2026-10-22（doc/42 形态收窄）：跨成员共享项目退役 → **scope 参数不再有任何作用**
// （`?scope=tenant` 曾经列全租户可见的项目，现在与不传同形）。参数保留是为了不打断
// 已在用这个 query 的客户端；它已退役，不是「无效但静默」的新坑。
func (s *Store) ListWorkspaces(ctx context.Context, tenantID, userID, scope string) ([]Workspace, error) {
	q := s.db.WithContext(ctx).Where("tenant_id = ?", tenantID).Where("user_id = ?", userID)
	var rows []Workspace
	err := q.Order("created_at, id").Find(&rows).Error
	return rows, err
}

// SetWorkspaceVisibility 已退役（2026-10-22，doc/42 形态收窄）：跨成员共享项目取消，
// 项目可见性恒为 private（`visibility` 列保留但不写别的值，见 pgstore.go 的 Workspace）。
// 端点 `PATCH /api/workspaces/:id/visibility` 同批退役（回 404，与「目标不存在」同形）。
//
// 原实现留档：
//
//	SetWorkspaceVisibility 只改创建者自己的项目。对不上就当没有这个项目。
//	visibility 只接受 private 与 tenant。
//	func (s *Store) SetWorkspaceVisibility(ctx context.Context, tenantID, userID, id, visibility string) error {
//		if visibility != "private" && visibility != "tenant" {
//			return ErrBadVisibility
//		}
//		res := s.db.WithContext(ctx).Model(&Workspace{}).
//			Where("id = ? AND tenant_id = ? AND user_id = ?", id, tenantID, userID).
//			Update("visibility", visibility)
//		if res.Error != nil {
//			return res.Error
//		}
//		if res.RowsAffected == 0 {
//			return ErrWorkspaceNotFound
//		}
//		return nil
//	}

// RenameWorkspace 只改创建者自己的那一行。对不上就当没有这个项目。
// 改名算「动过项目」：touched_at 一并刷新，项目在列表里浮到最近动过的那批前面。
func (s *Store) RenameWorkspace(ctx context.Context, tenantID, userID, id, name string) (Workspace, error) {
	res := s.db.WithContext(ctx).Model(&Workspace{}).
		Where("id = ? AND tenant_id = ? AND user_id = ?", id, tenantID, userID).
		Updates(map[string]any{"name": name, "touched_at": time.Now()})
	if res.Error != nil {
		return Workspace{}, res.Error
	}
	if res.RowsAffected == 0 {
		return Workspace{}, ErrWorkspaceNotFound
	}
	var row Workspace
	err := s.db.WithContext(ctx).
		Where("id = ? AND tenant_id = ? AND user_id = ?", id, tenantID, userID).
		Take(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return Workspace{}, ErrWorkspaceNotFound
	}
	return row, err
}

// SetWorkspaceIcon 只改创建者自己的那一行的 emoji 标记（icons.go 白名单，空串 = 清除）。
// 对不上就当没有这个项目（与 RenameWorkspace 同口径：不透露别人有没有这个项目）。
// 换图标也算「动过项目」，touched_at 同步刷新。
func (s *Store) SetWorkspaceIcon(ctx context.Context, tenantID, userID, id, icon string) (Workspace, error) {
	res := s.db.WithContext(ctx).Model(&Workspace{}).
		Where("id = ? AND tenant_id = ? AND user_id = ?", id, tenantID, userID).
		Updates(map[string]any{"icon": icon, "touched_at": time.Now()})
	if res.Error != nil {
		return Workspace{}, res.Error
	}
	if res.RowsAffected == 0 {
		return Workspace{}, ErrWorkspaceNotFound
	}
	var row Workspace
	err := s.db.WithContext(ctx).
		Where("id = ? AND tenant_id = ? AND user_id = ?", id, tenantID, userID).
		Take(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return Workspace{}, ErrWorkspaceNotFound
	}
	return row, err
}

// ErrWorkspaceBusy 表示项目上还有租约没过的 running run。删除整笔回滚，项目行和会话行都留着。
var ErrWorkspaceBusy = errors.New("workspace busy")

// ErrSessionBusy 表示这场会话自己还有租约没过的 running run。删除整笔回滚，会话行留着。
var ErrSessionBusy = errors.New("session busy")

// ErrWorkspaceDefault 表示这行是默认工作区，不能删。
var ErrWorkspaceDefault = errors.New("default workspace")

// ErrWorkspaceUnfinishedFlow 表示项目还有未完成 Flow 或待收尾发布（doc/92 §13.2）。
// 同时包装 ErrWorkspaceBusy，兼容尚未切换业务码的调用方；新调用方应优先映射 120205。
var ErrWorkspaceUnfinishedFlow = fmt.Errorf("%w: unfinished flow", ErrWorkspaceBusy)

// lockOwnedWorkspace 锁住创建者自己的项目行。删除和 PATCH 挪进仍走这把锁。
// 新建会话改走 lockVisibleWorkspace：同租户里 visibility=tenant 的项目，成员也能挂上新会话。
func lockOwnedWorkspace(tx *gorm.DB, id, tenantID, userID string) error {
	return lockWorkspace(tx, id, tenantID, userID)
}

// lockVisibleWorkspace 锁住当前用户看得见的项目行：创建者自己的，或本租户 visibility=tenant 的。
// 新建会话写入 workspace_id 之前拿这把锁，和删除排队。
// lockVisibleWorkspace 与 lockOwnedWorkspace 现在同形（跨成员共享项目已退役，doc/42）——
// 保留这个名字是因为调用点的语义是「看一眼这个项目在不在我名下」，不是「可见即可」。
func lockVisibleWorkspace(tx *gorm.DB, id, tenantID, userID string) error {
	return lockWorkspace(tx, id, tenantID, userID)
}

// seeVisibleWorkspace 在已经锁着会话行的事务里再看一次项目。不加 FOR UPDATE：
// PATCH 挪进是先锁项目再锁会话，这里再锁项目会和它对死。
func seeVisibleWorkspace(tx *gorm.DB, id, tenantID, userID string) error {
	var rows []struct {
		ID string
	}
	// 2026-10-22（doc/42）：跨成员共享项目退役 → 只认属主（`visibility='tenant'` 分支已删）。
	err := tx.Raw(
		`SELECT id FROM workspaces WHERE id = ? AND tenant_id = ? AND user_id = ?`,
		id, tenantID, userID).Scan(&rows).Error
	if err != nil {
		return err
	}
	if len(rows) == 0 {
		return ErrWorkspaceNotFound
	}
	return nil
}

// workspaceOwned 只认创建者自己的项目行。列表放宽和解绑别人的会话都用它，不看 visibility。
func workspaceOwned(db *gorm.DB, id, tenantID, userID string) (bool, error) {
	var rows []struct {
		ID string
	}
	err := db.Raw(
		`SELECT id FROM workspaces WHERE id = ? AND tenant_id = ? AND user_id = ?`,
		id, tenantID, userID).Scan(&rows).Error
	if err != nil {
		return false, err
	}
	return len(rows) > 0, nil
}

// lockWorkspace 锁项目行（FOR UPDATE）。2026-10-22（doc/42）：跨成员共享项目退役 →
// 只认属主，原来的「visible」变体（带 `OR visibility='tenant'`）已删。
func lockWorkspace(tx *gorm.DB, id, tenantID, userID string) error {
	var rows []struct {
		ID string
	}
	err := tx.Raw(
		`SELECT id FROM workspaces WHERE id = ? AND tenant_id = ? AND user_id = ?`+sqlForUpdate(tx),
		id, tenantID, userID).Scan(&rows).Error
	if err != nil {
		return err
	}
	if len(rows) == 0 {
		return ErrWorkspaceNotFound
	}
	return nil
}

// DeleteWorkspaceCascade 在一笔事务里删掉创建者自己的项目，并软删挂在上面的会话。
// 顺序是：锁项目行 → 默认工作区拒绝 → 数活 run → 写 deleted_at（这一步才锁会话行）
// → 再数一次活 run → 检查未收口的组／Task／发布 → 清项目记忆 → 写 project_cleanups.pending
// → 删项目行。活 run 的谓词与读侧相同：status='running' AND lease_until > now()。
// 数到就整笔回滚。磁盘清理不在这笔事务里：提交后由调用方走 CleanupProjectStorage
// （doc/76 §6.4），删不掉也不回滚业务删除，记录留 pending 由调度器补偿。
func (s *Store) DeleteWorkspaceCascade(ctx context.Context, tenantID, userID, id string) error {
	// doc/82 §8「先请求停止…再按忙拒绝」：停止请求必须先在**独立提交**的事务里落库——
	// 放进下面这笔会因忙拒绝整笔回滚的事务，flag 一起被回滚，owner 永远看不到（2026-11-15 活体实翻）。
	if err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := lockOwnedWorkspace(tx, id, tenantID, userID); err != nil {
			return err
		}
		var flags []bool
		if err := tx.Raw(`SELECT is_default FROM workspaces WHERE id = ?`, id).Scan(&flags).Error; err != nil {
			return err
		}
		if len(flags) > 0 && flags[0] {
			return ErrWorkspaceDefault
		}
		return tx.Exec(
			`UPDATE background_jobs SET stop_requested = true, updated_at = now()
			  WHERE workspace_id = ? AND tenant_id = ? AND status = 'running'`, id, tenantID).Error
	}); err != nil {
		return err
	}
	var unlock func()
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// doc/92 §13.2：workspace 行 NOWAIT → publication advisory try → 共享 flock try。
		// flock 持有到软删事务提交，blocked 的 succeeded Flow 也必须证明没有旧发布者写盘。
		if err := TryLockWorkspacePublicationTx(tx, id); err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return ErrWorkspaceNotFound
			}
			return err
		}
		lockPath, err := WorkspacePublicationLockPath(s.workspaceRoot, tenantID, id)
		if err != nil {
			return err
		}
		unlock, err = LockWorkspacePublicationFile(lockPath)
		if err != nil {
			return err
		}
		var mark string
		if err := tx.Raw(`SELECT publication_orchestration_id FROM workspaces WHERE id = ?`, id).Scan(&mark).Error; err != nil {
			return err
		}
		if mark != "" {
			return errWorkspacePublishing
		}
		var flags []bool
		if err := tx.Raw(`SELECT is_default FROM workspaces WHERE id = ?`, id).Scan(&flags).Error; err != nil {
			return err
		}
		if len(flags) > 0 && flags[0] {
			return ErrWorkspaceDefault
		}
		var n int64
		if err := tx.Raw(
			`SELECT COUNT(*) FROM runs WHERE workspace_id = ? AND status = 'running' AND lease_until > now()`,
			id).Scan(&n).Error; err != nil {
			return err
		}
		if n > 0 {
			return ErrWorkspaceBusy
		}
		if err := tx.Exec(`UPDATE sessions SET deleted_at = now() WHERE workspace_id = ?`, id).Error; err != nil {
			return err
		}
		// 上面的 UPDATE 才锁住会话行，并等到正在发消息的事务提交。
		// 第一次计数若早于那次提交，会看不见刚插入的 running 行。锁到手后再数一次，有活 run 就整笔回滚。
		if err := tx.Raw(
			`SELECT COUNT(*) FROM runs WHERE workspace_id = ? AND status = 'running' AND lease_until > now()`,
			id).Scan(&n).Error; err != nil {
			return err
		}
		if n > 0 {
			return ErrWorkspaceBusy
		}
		// 后台命令停止保护（doc/82 §8）：数「非终态 job > 0」并入忙检查。停止请求已在上面
		// 独立事务里先落库（忙拒绝回滚不了它）；已置终止请求的行由 owner 看到后杀组收终态，
		// 确认终态后重试即可删。
		if err := tx.Raw(
			`SELECT COUNT(*) FROM background_jobs WHERE workspace_id = ? AND status IN ('running', 'stopping')`,
			id).Scan(&n).Error; err != nil {
			return err
		}
		if n > 0 {
			return ErrWorkspaceBusy
		}
		// 通知接收保护（doc/82 §8）：项目里的会话是还没消费通知的接收者（bash 完成通知的
		// 接收者 = 来源会话）——级联软删后交付认领永远找不到接收者。与单场会话删除同一闸。
		if err := tx.Raw(
			`SELECT COUNT(*) FROM agent_notifications n
			  JOIN sessions s ON s.id = n.receiver_session_id
			 WHERE s.workspace_id = ? AND n.status IN ('pending', 'claimed')`,
			id).Scan(&n).Error; err != nil {
			return err
		}
		if n > 0 {
			return ErrWorkspaceBusy
		}
		// 项目删除保护（doc/70 §10.2）：编排组没收口（active/cancelling，含 doc/75 的
		// preparing/waiting_previous）或还有没落终态的
		// Task（pending/ready/running/publishing；租约过期的 running 在存储里仍是 running，
		// 自动覆盖「interrupted 也算未收口」）。已终态的组与 Task 保留历史事实，不挡删除。
		// doc/74 §4.6：publishing 的 Task 与 publishing／blocked 的发布同样挡删除。
		if err := tx.Raw(
			`SELECT COUNT(*) FROM agent_orchestrations WHERE workspace_id = ? AND status IN ('active', 'cancelling', 'preparing', 'waiting_previous')`,
			id).Scan(&n).Error; err != nil {
			return err
		}
		if n > 0 {
			return ErrWorkspaceBusy
		}
		if err := tx.Raw(
			`SELECT COUNT(*) FROM agent_orchestrations WHERE workspace_id = ? AND publication_status IN ('publishing', 'blocked')`,
			id).Scan(&n).Error; err != nil {
			return err
		}
		if n > 0 {
			return ErrWorkspaceBusy
		}
		if err := tx.Raw(
			`SELECT COUNT(*) FROM agent_tasks WHERE workspace_id = ? AND status IN ('pending', 'ready', 'running', 'publishing')`,
			id).Scan(&n).Error; err != nil {
			return err
		}
		if n > 0 {
			return ErrWorkspaceBusy
		}
		// Flow 忙保护（doc/92 §13.2）：所有未终态 Flow 都挡删除；succeeded 只有
		// pending/publishing 挡删除，blocked/published 在取得共享发布锁后可删。
		if err := tx.Raw(
			`SELECT COUNT(*) FROM flow_runs
			  WHERE workspace_id = ? AND deleted_at IS NULL
			    AND (status IN ('queued','running','settling','waiting_user','handed_off','stopping')
			         OR result_publish_status IN ('pending','publishing'))`,
			id).Scan(&n).Error; err != nil {
			return err
		}
		if n > 0 {
			return ErrWorkspaceUnfinishedFlow
		}
		if err := tx.Exec(
			`UPDATE flow_runs SET deleted_at = now() WHERE workspace_id = ? AND deleted_at IS NULL`,
			id).Error; err != nil {
			return err
		}
		// 记忆按 **scope** 清（doc/65 §3.3）：删这个项目的 scope='workspace' 的记忆，
		// **两层都删**（resident 与 recall 不分）；scope='user' 的记忆**保留**
		//（它跟人走，即使产生于这个被删的项目）。
		// runs / runlog_entries / usage 不动（运行档案留着）；单场会话删除不动记忆。
		if s.memPorts.OnWorkspaceDeleted != nil {
			if err := s.memPorts.OnWorkspaceDeleted(ctx, tx, id); err != nil {
				return err
			}
		} else {
			if err := tx.Exec(
				`DELETE FROM memory_items WHERE scope = 'workspace' AND workspace = ?`, id).Error; err != nil {
				return err
			}
			if err := tx.Exec(
				`DELETE FROM memory_jobs WHERE workspace = ?`, id).Error; err != nil {
				return err
			}
		}
		// 历史对话检索的删除事件（doc/84 §6.3）：由注入的端口在同笔事务里登记 delete
		// 任务并删对话块；端口未注入是装配错误，禁止静默跳过。
		if s.workspaceDeletionPort == nil {
			return fmt.Errorf("dialogue workspace deletion port 未注入")
		}
		if err := s.workspaceDeletionPort.OnWorkspaceDeleted(ctx, tx, id); err != nil {
			return err
		}
		// 磁盘清理进度先落在同一笔事务里（doc/76 §5.4）：提交后调用方删容器，
		// 失败时回写 pending 由调度器补偿。放事务里是为了「项目行在、清理记录一定在」。
		if err := tx.Exec(
			`INSERT INTO project_cleanups (workspace_id, tenant_id, status, error, created_at, updated_at)
			 VALUES (?, ?, 'pending', '', now(), now())`, id, tenantID).Error; err != nil {
			return err
		}
		res := tx.Exec(`DELETE FROM workspaces WHERE id = ?`, id)
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return ErrWorkspaceNotFound
		}
		return nil
	})
	if unlock != nil {
		defer unlock()
	}
	return err
}

// DeleteSession 软删属主自己的一场会话。锁的是 sessions 行，和 AcquireRun 抢同一把。
// 看不见（没有、已删、跨租户、private 非本人）是 ErrSessionNotFound。
// 同租户看得见但不是本人是 ErrSessionForbidden，tenant owner 也不豁免。
// 活 run 的谓词与读侧相同：status='running' AND lease_until > now()。数到就整笔回滚。
// 这里不删 runs / runlog，也不碰目录。目录由调用方在提交之后只清 .tako 与 .media。
func (s *Store) DeleteSession(ctx context.Context, tenantID, userID string, id SessionID) error {
	// doc/82 §8「先请求停止…再按忙拒绝」：停止请求先在**独立提交**的事务里落库——
	// 放进下面这笔会因忙拒绝整笔回滚的事务，flag 一起被回滚，owner 永远看不到（2026-11-15 活体实翻）。
	if err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var rows []Session
		if err := tx.Raw(
			`SELECT id, tenant_id, user_id, visibility FROM sessions WHERE id = ? AND deleted_at IS NULL`+sqlForUpdate(tx),
			id).Scan(&rows).Error; err != nil {
			return err
		}
		if len(rows) == 0 {
			return ErrSessionNotFound
		}
		kind := decideAccess(rows[0], principal{TenantID: tenantID, UserID: userID})
		if kind == accessNone {
			return ErrSessionNotFound
		}
		if kind != accessOwner {
			return ErrSessionForbidden
		}
		return tx.Exec(
			`UPDATE background_jobs SET stop_requested = true, updated_at = now()
			  WHERE source_session_id = ? AND status = 'running'`, id).Error
	}); err != nil {
		return err
	}
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var n int64
		if err := tx.Raw(
			`SELECT COUNT(*) FROM runs WHERE session_id = ? AND status = 'running' AND lease_until > now()`,
			id).Scan(&n).Error; err != nil {
			return err
		}
		if n > 0 {
			return ErrSessionBusy
		}
		// 停止请求已在上面独立事务里先落库（忙拒绝回滚不了它）；这里只数非终态 job 并入忙检查。
		// 后台命令停止保护（doc/82 §7）：软删后命令不能还在往会话目录写，通知也失去接收会话。
		if err := tx.Raw(
			`SELECT COUNT(*) FROM background_jobs WHERE source_session_id = ? AND status IN ('running', 'stopping')`,
			id).Scan(&n).Error; err != nil {
			return err
		}
		if n > 0 {
			return ErrSessionBusy
		}
		// 来源会话删除保护（doc/70 §10.2）：还有没交付完的编排组就拒绝——结果与失败通知的
		// 接收者是这场会话，删了它们永远找不到接收者。组还在跑（active/cancelling）、继任组
		// 还在出生／等原组终态（preparing/waiting_previous，doc/75 §4.2）或交付在途
		// （pending/delivering）都算没交付完；已 delivered、失败组（失败通知已消费）与
		// 用户主动取消的组不算。
		if err := tx.Raw(
			`SELECT COUNT(*) FROM agent_orchestrations
			  WHERE source_session_id = ?
			    AND (status IN ('active', 'cancelling', 'preparing', 'waiting_previous')
			         OR delivery_status IN ('pending', 'delivering'))`,
			id).Scan(&n).Error; err != nil {
			return err
		}
		if n > 0 {
			return ErrSessionBusy
		}
		// 通知接收保护（与上一条同一原则）：还没消费的通知以这场会话为接收者
		// （bash_job_finished 的接收者 = 来源会话，doc/82 §6.5）——删了它交付认领永远
		// 找不到接收者，通知卡死在 pending 每秒重试（2026-11-15 活体实翻）。
		if err := tx.Raw(
			`SELECT COUNT(*) FROM agent_notifications
			  WHERE receiver_session_id = ? AND status IN ('pending', 'claimed')`,
			id).Scan(&n).Error; err != nil {
			return err
		}
		if n > 0 {
			return ErrSessionBusy
		}
		// Flow 忙保护（施工包 §13.2）：非终态与尚未收尾的发布都挡删除。
		if err := tx.Raw(
			`SELECT COUNT(*) FROM flow_runs
			  WHERE source_session_id = ? AND deleted_at IS NULL
			    AND (status IN ('queued','running','settling','waiting_user','handed_off','stopping')
			         OR result_publish_status IN ('pending','publishing'))`,
			id).Scan(&n).Error; err != nil {
			return err
		}
		if n > 0 {
			return ErrSessionBusy
		}
		return tx.Exec(`UPDATE sessions SET deleted_at = now() WHERE id = ?`, id).Error
	})
}

// VisibleWorkspace 认当前用户在 active tenant 里看得见的项目：自己创建的，或 visibility=tenant 的。
// 对不上与不存在相同。跨租户看不见。
func (s *Store) VisibleWorkspace(ctx context.Context, id, tenantID, userID string) (Workspace, error) {
	var row Workspace
	// 2026-10-22（doc/42）：跨成员共享项目退役 → 只认属主。
	err := s.db.WithContext(ctx).
		Where("id = ? AND tenant_id = ? AND user_id = ?", id, tenantID, userID).
		Take(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return Workspace{}, ErrWorkspaceNotFound
	}
	return row, err
}

// SessionWorkspaceID 读会话挂着的项目。没有挂，或会话行还不存在，都返回空串。
func (s *Store) SessionWorkspaceID(ctx context.Context, id SessionID) (string, error) {
	var rows []struct {
		WorkspaceID *string `gorm:"column:workspace_id"`
	}
	err := s.db.WithContext(ctx).Raw(`SELECT workspace_id FROM sessions WHERE id = ?`, id).Scan(&rows).Error
	if err != nil || len(rows) == 0 || rows[0].WorkspaceID == nil {
		return "", err
	}
	return *rows[0].WorkspaceID, nil
}

// SessionKind 读会话 kind（chat / agent_task / flow_agent）。行不存在 = 空串。
func (s *Store) SessionKind(ctx context.Context, id SessionID) (string, error) {
	var rows []struct {
		Kind string
	}
	err := s.db.WithContext(ctx).Raw(`SELECT COALESCE(kind, '') AS kind FROM sessions WHERE id = ?`, id).Scan(&rows).Error
	if err != nil || len(rows) == 0 {
		return "", err
	}
	return rows[0].Kind, nil
}

// EnsureDefaultWorkspace 取出「当前租户 × 这个用户」的默认工作区。没有就在这一笔事务里建。
// 名字是「默认」，visibility 是 private，is_default 为 true。两副本同时建时，唯一索引只留一行，
// 没插上的那笔回读已有行。
func (s *Store) EnsureDefaultWorkspace(ctx context.Context, tenantID, userID string) (Workspace, error) {
	var found Workspace
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		row, err := FindDefaultWorkspace(tx, tenantID, userID)
		if err != nil {
			return err
		}
		if row.ID != "" {
			found = row
			return nil
		}
		if err := tx.SavePoint("default_ws").Error; err != nil {
			return err
		}
		id, err := NewRowID("ws_")
		if err != nil {
			return err
		}
		now := time.Now()
		row = Workspace{
			ID: id, TenantID: tenantID, UserID: userID,
			Name: "默认", Visibility: "private", IsDefault: true,
			CreatedAt: now, TouchedAt: now,
		}
		if err := tx.Create(&row).Error; err != nil {
			if !IsUniqueViolation(err) {
				return err
			}
			if rb := tx.RollbackTo("default_ws").Error; rb != nil {
				return rb
			}
			row, err = FindDefaultWorkspace(tx, tenantID, userID)
			if err != nil {
				return err
			}
			if row.ID == "" {
				return err
			}
		}
		found = row
		return nil
	})
	return found, err
}

func FindDefaultWorkspace(tx *gorm.DB, tenantID, userID string) (Workspace, error) {
	var rows []Workspace
	err := tx.Where("tenant_id = ? AND user_id = ? AND is_default = ?", tenantID, userID, true).
		Limit(1).Find(&rows).Error
	if err != nil || len(rows) == 0 {
		return Workspace{}, err
	}
	return rows[0], nil
}

// expandWorkspaceTouchedAt 给 workspaces 预置 touched_at 列（expand 步，与记忆表同一套路）：
// 升级库上老行没有这个列的值，直接让 AutoMigrate 加 NOT NULL 列会被 PG 拒
// （column contains null values）。先可空铺开、回填 created_at（老项目的「最近动过」
// 保守起点就是创建时间），**就地收紧成 NOT NULL**——GORM 的 AutoMigrate 只加新列，
// 不会改存量列的可空性（见 autoMigrateLocked 里 alignLegacyMemoryColumns 的注释）；
// memory 表把收紧放在后面的迁移步骤是因为它的数据要搬完才能收紧，workspaces 没有数据
// 迁移、回填即完成，没必要分两拍。全新库上 workspaces 表还不存在 → 跳过（AutoMigrate
// 直建含列的表）。幂等：IF NOT EXISTS + WHERE ... IS NULL，第二次跑是空操作。
func expandWorkspaceTouchedAt(db *gorm.DB) error {
	var reg string
	if err := db.Raw(`SELECT COALESCE(to_regclass($1)::text, '')`, "workspaces").Scan(&reg).Error; err != nil {
		return err
	}
	if reg == "" {
		return nil
	}
	if err := db.Exec(`ALTER TABLE workspaces ADD COLUMN IF NOT EXISTS touched_at timestamptz`).Error; err != nil {
		return fmt.Errorf("升级预置 workspaces.touched_at: %w", err)
	}
	if err := db.Exec(`UPDATE workspaces SET touched_at = created_at WHERE touched_at IS NULL`).Error; err != nil {
		return fmt.Errorf("回填 workspaces.touched_at: %w", err)
	}
	if err := db.Exec(`ALTER TABLE workspaces ALTER COLUMN touched_at SET NOT NULL`).Error; err != nil {
		return fmt.Errorf("收紧 workspaces.touched_at NOT NULL: %w", err)
	}
	return nil
}

// expandLegacyMemorySchema 是记忆表的**升级预置**（expand 步）。
//
// 为什么要它：GORM 的 AutoMigrate 加 NOT NULL 新列时，老行没有值 → PG 拒
// （"column \"updated_at\" of relation \"memory_items\" contains null values"）。
// 所以先把新列按**可空**铺上去并回填默认值，再让 AutoMigrate 去收紧成 NOT NULL。
//
// 这一步**只铺结构、不动语义**：回填的默认值是「旧行在新结构里的保守起点」——
// 旧 memory_items 行是租户内按 user 过滤的召回事实，所以 layer='recall'、scope='user'
// 是保守值（迁移步骤随后把它们改成 recall/workspace 并补项目 id）。
//
// 幂等：全部 IF NOT EXISTS + WHERE ... IS NULL，第二次跑是空操作。
func expandLegacyMemorySchema(db *gorm.DB) error {
	// 全新库上这两张表还不存在（AutoMigrate 还没跑）→ 没什么可预置的，直接跳过。
	// **不能**在这里无条件 ALTER：表不存在会报 relation does not exist。
	for _, tbl := range []string{"memory_items", "memory_jobs"} {
		var reg string
		if err := db.Raw(`SELECT COALESCE(to_regclass($1)::text, '')`, tbl).Scan(&reg).Error; err != nil {
			return err
		}
		if reg == "" {
			return nil
		}
	}
	// memory_items 与 memory_jobs 的新列（可空铺开）。
	for _, ddl := range []string{
		`ALTER TABLE memory_items ADD COLUMN IF NOT EXISTS layer text`,
		`ALTER TABLE memory_items ADD COLUMN IF NOT EXISTS scope text`,
		`ALTER TABLE memory_items ADD COLUMN IF NOT EXISTS state text`,
		`ALTER TABLE memory_items ADD COLUMN IF NOT EXISTS source text`,
		`ALTER TABLE memory_items ADD COLUMN IF NOT EXISTS quote text`,
		`ALTER TABLE memory_items ADD COLUMN IF NOT EXISTS superseded_by text`,
		`ALTER TABLE memory_items ADD COLUMN IF NOT EXISTS conflict_with text`,
		`ALTER TABLE memory_items ADD COLUMN IF NOT EXISTS left_active_at timestamptz`,
		`ALTER TABLE memory_items ADD COLUMN IF NOT EXISTS removed_at timestamptz`,
		`ALTER TABLE memory_items ADD COLUMN IF NOT EXISTS valid_from timestamptz`,
		`ALTER TABLE memory_items ADD COLUMN IF NOT EXISTS expires_at timestamptz`,
		`ALTER TABLE memory_items ADD COLUMN IF NOT EXISTS updated_at timestamptz`,
		`ALTER TABLE memory_jobs ADD COLUMN IF NOT EXISTS kind text`,
		`ALTER TABLE memory_jobs ADD COLUMN IF NOT EXISTS target_layer text`,
		`ALTER TABLE memory_jobs ADD COLUMN IF NOT EXISTS quote text`,
		`ALTER TABLE memory_jobs ADD COLUMN IF NOT EXISTS source_seq bigint`,
		`ALTER TABLE memory_jobs ADD COLUMN IF NOT EXISTS trace_parent text`,
		`ALTER TABLE memory_jobs ADD COLUMN IF NOT EXISTS claim_epoch bigint`,
		`ALTER TABLE memory_jobs ADD COLUMN IF NOT EXISTS batch_id text`,
		`ALTER TABLE memory_jobs ADD COLUMN IF NOT EXISTS batch_payload text`,
		`ALTER TABLE memory_jobs ADD COLUMN IF NOT EXISTS batch_committed_at timestamptz`,
		`ALTER TABLE memory_jobs ADD COLUMN IF NOT EXISTS dedup_key text`,
	} {
		if err := db.Exec(ddl).Error; err != nil {
			return fmt.Errorf("升级预置 %s: %w", ddl, err)
		}
	}
	// 回填：让 NOT NULL 收紧时老行有值。
	for _, ddl := range []string{
		`UPDATE memory_items SET layer = 'recall' WHERE layer IS NULL`,
		`UPDATE memory_items SET scope = 'user' WHERE scope IS NULL`,
		`UPDATE memory_items SET state = 'active' WHERE state IS NULL`,
		`UPDATE memory_items SET source = 'extracted' WHERE source IS NULL`,
		`UPDATE memory_items SET quote = '' WHERE quote IS NULL`,
		`UPDATE memory_items SET updated_at = created_at WHERE updated_at IS NULL`,
		`UPDATE memory_jobs SET kind = 'postrun' WHERE kind IS NULL`,
		`UPDATE memory_jobs SET quote = '' WHERE quote IS NULL`,
		`UPDATE memory_jobs SET source_seq = 0 WHERE source_seq IS NULL`,
		`UPDATE memory_jobs SET trace_parent = '' WHERE trace_parent IS NULL`,
		`UPDATE memory_jobs SET claim_epoch = 0 WHERE claim_epoch IS NULL`,
		`UPDATE memory_jobs SET batch_id = '' WHERE batch_id IS NULL`,
		`UPDATE memory_jobs SET batch_payload = '' WHERE batch_payload IS NULL`,
	} {
		if err := db.Exec(ddl).Error; err != nil {
			return fmt.Errorf("升级回填 %s: %w", ddl, err)
		}
	}
	return nil
}

// alignLegacyMemoryColumns 把存量列补成当前 model 声明的「默认值 + 可空性」。
//
// 为什么 AutoMigrate 不管：它只在**新增列**时按标签写默认值。空串默认值是后来才加到
// model 标签上的，存量列不会被补；可空性同理（本机实测 dev 库上 memory_items.updated_at
// 一直是 YES）。后果是真事故（2026-11-13）：EndRun 登记 memory_jobs 时省略
// batch_id/batch_payload 等列 → PG 报 23502 null value in column，收尾事务回滚 →
// run 挂到租约过期，界面显示 interrupted。
//
// 幂等：先查 information_schema，只改缺的；第二次跑是空操作。
func alignLegacyMemoryColumns(db *gorm.DB) error {
	specs := []struct {
		table string
		cols  []string
	}{
		{"memory_items", []string{"user_id", "workspace", "quote", "source_session_id", "source_run_id"}},
		{"memory_jobs", []string{
			"session_id", "tenant_id", "user_id", "workspace", "quote",
			"trace_parent", "batch_id", "batch_payload", "last_error",
		}},
		{"dialogue_chunks", []string{"user_id"}},
	}
	type columnFact struct {
		ColumnName    string
		ColumnDefault *string
	}
	for _, spec := range specs {
		var facts []columnFact
		if err := db.Raw(
			`SELECT column_name, column_default FROM information_schema.columns
			  WHERE table_schema = current_schema() AND table_name = ?`, spec.table).
			Scan(&facts).Error; err != nil {
			return fmt.Errorf("读 %s 列定义: %w", spec.table, err)
		}
		have := make(map[string]columnFact, len(facts))
		for _, f := range facts {
			have[f.ColumnName] = f
		}
		for _, col := range spec.cols {
			f, ok := have[col]
			if !ok || f.ColumnDefault != nil {
				continue
			}
			if err := db.Exec(fmt.Sprintf(
				`ALTER TABLE %s ALTER COLUMN %s SET DEFAULT ''`, spec.table, col)).Error; err != nil {
				return fmt.Errorf("补齐默认值 %s.%s: %w", spec.table, col, err)
			}
		}
	}
	// updated_at 是空时收紧成 NOT NULL（回填口径与 expandLegacyMemorySchema 一致：取 created_at）。
	var nullable bool
	if err := db.Raw(
		`SELECT is_nullable = 'YES' FROM information_schema.columns
		  WHERE table_schema = current_schema() AND table_name = 'memory_items' AND column_name = 'updated_at'`).
		Scan(&nullable).Error; err != nil {
		return fmt.Errorf("读 memory_items.updated_at 可空性: %w", err)
	}
	if nullable {
		if err := db.Exec(`UPDATE memory_items SET updated_at = created_at WHERE updated_at IS NULL`).Error; err != nil {
			return fmt.Errorf("回填 memory_items.updated_at: %w", err)
		}
		if err := db.Exec(`ALTER TABLE memory_items ALTER COLUMN updated_at SET NOT NULL`).Error; err != nil {
			return fmt.Errorf("收紧 memory_items.updated_at: %w", err)
		}
	}
	return nil
}

// alignDialogueScopeIndex 把同名但形状过期的索引换成当前 model 声明的那条。
//
// 为什么 AutoMigrate 不管：gorm v1.31 的 AutoMigrate 只判「同名索引在不在」
// （migrator.go: HasIndex 为真就跳过），不比对列。dev 库实测残留
// (tenant_id, workspace) 两列旧形状，而 dialogue.go 的标签要三列。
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

// startupDDLLockKey 是启动期结构变更的跨副本互斥键（事务级 advisory lock，不会与 filelock
// 的 hashtextextended 文本键撞上）。
const startupDDLLockKey int64 = 0x74616b6f5f64646c

// withStartupDDLLock 把一轮启动期结构变更放进同一个事务，并先取一把事务级 advisory lock。
//
// 问题（2026-11-12 双副本活体实测）：两个副本同时启动时都会 DROP/CREATE 同名视图、
// 跑 CREATE INDEX IF NOT EXISTS。PG 靠 pg_type / pg_class 上的唯一索引保证同名对象只有一个，
// 并发 CREATE 时后到者撞 duplicate key（实测 pg_type_typname_nsp_index）→ 该副本直接启动失败。
// 事务级锁在提交时自动释放；DDL 进一个事务还顺带消掉了「DROP 之后、CREATE 之前视图不存在」
// 的读窗口——读者看到的是提交前的旧视图。
func withStartupDDLLock(db *gorm.DB, fn func(tx *gorm.DB) error) error {
	return db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Exec(`SELECT pg_advisory_xact_lock(?)`, startupDDLLockKey).Error; err != nil {
			return err
		}
		return fn(tx)
	})
}

// WithStartupDDLLock 导出给 app/cmd 的离线迁移/重建使用：在启动期 DDL 事务锁内执行 fn。
func WithStartupDDLLock(db *gorm.DB, fn func(tx *gorm.DB) error) error {
	return withStartupDDLLock(db, fn)
}

// MigrateSchema 是 core 的迁移入口：在 DDL 锁内跑 autoMigrateLocked。
// flow 族 schema 不在这里建：由 app.Migrate / app.OpenStore 在 core 迁移之后调
// flow.MigrateSchema（拆包第 1 拆 D-G）。core 不得 import flow，故此处不调用。
func MigrateSchema(ctx context.Context, db *gorm.DB, hooks MigrationHooks) error {
	if err := withStartupDDLLock(db, func(tx *gorm.DB) error {
		return autoMigrateLocked(tx, hooks)
	}); err != nil {
		return err
	}
	// flow 族 schema 由 app.Migrate / app.OpenStore 在 core 迁移之后建（core 不得 import flow）。
	return nil
}

// autoMigrate 从九个 struct 建表（dev 迁移方式，待定项①已裁：AutoMigrate 够用，无迁移文件；
// 上生产换不换显式迁移归部署面）。部分索引（WHERE 条件）优先走 GORM index tag；
// 若某版 GORM 表达不全，在这里补 CREATE ... IF NOT EXISTS 兜底——仍是代码内，不引迁移文件。
// 后三张是长期记忆：memory_items / memory_jobs（pipeline，doc/65 §4）与 dialogue_chunks（线二，
// pg_search 索引另由 ensureDialogueIndex 手写；建表本身不需要扩展）。
//
// **memory_items / memory_jobs 的结构已换成 doc/65 §4.2 的新形态**：
// 旧结构靠 kind/topic 分类 + 正文去重唯一索引，新结构改成 layer/scope/state + 无去重。
// GORM 的 AutoMigrate **只加列不删列**：旧列（kind/topic）与旧唯一索引必须显式 DROP，
// 否则它们会继续挡着「A→B→A 改口产生新历史行」这条正确性要求。
func autoMigrate(db *gorm.DB, hooks ...MigrationHooks) error {
	var h MigrationHooks
	if len(hooks) > 0 {
		h = hooks[0]
	}
	if err := withStartupDDLLock(db, func(tx *gorm.DB) error {
		return autoMigrateLocked(tx, h)
	}); err != nil {
		return err
	}
	// flow 族 schema 由 app.Migrate / app.OpenStore 在 core 迁移之后建（core 不得 import flow）。
	return nil
}

func autoMigrateLocked(db *gorm.DB, hooks MigrationHooks) error {
	// 旧结构的两个唯一索引先丢掉（正文去重 + episode 唯一）——新结构不再有这两条语义。
	// 这两条索引不依赖「行内容」，只依赖列，删掉不影响存量行的可读性：
	// 迁移要读的 kind/topic **列本身**留到迁移步骤再删（见下面）。
	_ = db.Exec(`DROP INDEX IF EXISTS memory_items_dedup`).Error
	_ = db.Exec(`DROP INDEX IF EXISTS idx_memory_items_memory_items_dedup`).Error
	_ = db.Exec(`DROP INDEX IF EXISTS memory_items_episode_once`).Error
	_ = db.Exec(`DROP INDEX IF EXISTS idx_memory_items_memory_items_episode_once`).Error
	// 注意：**没有 &Note{}**——旧的 notes 表随存量迁移退役（memory_migrate.go 会搬它的数据
	// 再删表）。全新库不再建这张表；升级库上它还留着，等迁移步骤来搬。
	//
	// 升级预置（expand）：GORM 的 AutoMigrate 加 NOT NULL 新列时，老行没有值 → PG 直接拒
	// （column contains null values）。所以**先**用可空列把新结构铺开并回填，
	// **再**让 AutoMigrate 去收紧成 NOT NULL。这是 expand/contract 的第一步——
	// 收紧与删列都在迁移步骤（memory_migrate.go）里做，那时数据已经搬完了。
	if err := expandLegacyMemorySchema(db); err != nil {
		return err
	}
	if err := expandWorkspaceTouchedAt(db); err != nil {
		return err
	}
	if err := db.AutoMigrate(&Session{}, &Run{}, &RunModelMessage{}, &RunlogEntry{}, &RunJournal{}); err != nil {
		return err
	}
	if hooks.MemoryModels != nil {
		if err := hooks.MemoryModels(db); err != nil {
			return err
		}
	} else if ApplyMemorySchema != nil {
		if err := ApplyMemorySchema(db); err != nil {
			return err
		}
	}
	// 索引空间登记表（doc/109 M6）。只在 PG 形态建——向量臂不在 durable 形态里。
	if ApplyMemoryVectorSchema != nil {
		if err := ApplyMemoryVectorSchema(db); err != nil {
			return err
		}
	}
	// 用户级模型配置那张表（doc/109 M4）。跟记忆表一样由 app 指过来，引擎不 import 子仓。
	if ApplyModelConfigSchema != nil {
		if err := ApplyModelConfigSchema(db); err != nil {
			return err
		}
	}
	// 模型调用日志那张表（doc/109 M7）。同样由 app 指过来。
	if ApplyCallLogSchema != nil {
		if err := ApplyCallLogSchema(db); err != nil {
			return err
		}
	}
	if hooks.DialogueModels != nil {
		if err := hooks.DialogueModels(db); err != nil {
			return err
		}
	}
	if err := db.AutoMigrate(
		&User{}, &Tenant{}, &TenantMember{}, &RefreshToken{}, &AuditLog{}, &TenantUsageDaily{},
		// web_sessions：web 端 Cookie 会话行（施工包 auth-cookie-session §5），与身份表同一迁移处。
		&WebSession{},
		&TenantInvitation{}, &TenantAgent{}, &AgentDefault{}, &TenantSetting{}, &TenantStorage{},
		&Workspace{}, &CleanerState{}, &RunTask{}, &RunQuestion{},
		&SkillRow{}, &SkillDisable{},
		&AgentOrchestration{}, &AgentTask{}, &AgentTaskLink{}, &AgentNotification{}, &AgentPlanRevision{},
		&AgentNotificationAttempt{}, &ProjectCleanup{}, &BackgroundJob{},
		// 租户供应商配置与网络工具（doc/111 M2/M5）：宿主侧 key 仓。
		&TenantProvider{}, &TenantWebTool{},
		// 租户网关连接与代配 VK 映射（doc/112 M1/M3）。
		&TenantGateway{}, &TenantGatewayKey{}); err != nil {
		return err
	}
	// 组织两格的存量搬家（doc/109 §5.4，施工包 M9）：org_model_slot_settings 由上面的
	// ApplyModelConfigSchema 建、tenant_settings 由上面那笔 AutoMigrate 建——两个都在了
	// 才能把 runtime-config JSON 里的 memoryExtract/embedding 搬进表（幂等）。
	if err := migrateOrgModelSlotsFromRuntimeConfig(db); err != nil {
		return err
	}
	// Flow 四表禁止 AutoMigrate：doc/92 的 flow_v2_schema.sql 是唯一 DDL 真源。
	// Task↔Flow 横切字段与 Flow schema 均由 flow.MigrateSchema 负责（拆包第 1 拆上移）。
	if hooks.DialogueConstraints != nil {
		if err := hooks.DialogueConstraints(db); err != nil {
			return err
		}
	}
	// AutoMigrate 只补「新增列」的结构、只管「同名索引在不在」；存量列后加的默认值/可空性
	// 与形状过期的索引要在这里显式对齐（问题见两个函数的注释）。
	if err := alignLegacyMemoryColumns(db); err != nil {
		return err
	}
	if hooks.DialogueScopeIndex != nil {
		if err := hooks.DialogueScopeIndex(db); err != nil {
			return err
		}
	}
	// 旧列 kind/topic **不在这里删**——它们是存量迁移的**输入**：
	// 迁移要靠 kind 认出 episode 行（置 archived）、靠 topic 保留旧分组语义，
	// 复制完成后才删（施工包 §7.3「先加新列不先删旧列」）。
	// 删列由 memory_migrate.go 的迁移步骤在复制之后执行（那里会连依赖这两个列的
	// 非唯一索引一起删——PG 虽然会自动删掉依赖索引，但索引名要留在迁移里才说得清）。
	// 读视图：普通应用读取只打视图（doc/65 §4.1）。视图与 BM25 索引由
	// EnsureMemoryIndexes 在启动装配期建（main.go 调）；这里先把视图建出来，
	// 让迁移期间的读口与测试有视图可用（幂等，EnsureMemoryIndexes 会重建）。
	if hooks.MemoryViews != nil {
		if err := hooks.MemoryViews(db); err != nil {
			return err
		}
	} else if ApplyMemoryViews != nil {
		if err := ApplyMemoryViews(db); err != nil {
			return err
		}
	}
	// memory_jobs 的 run_id **不再全局唯一**（doc/65 §4.5：一个 run 可有 inrun/postrun/tidy
	// 多条任务，幂等由 dedup_key 保证，EndRun 已走 dedup_key 登记）。
	// 旧库升级时残留的 run_id 唯一索引由 dropLegacyMemorySchema 负责摘掉（memory_migrate.go）。
	// 技能目录的部分唯一索引（doc/52 §4.7、D7）：(tenant_id, name) WHERE valid。
	// 同一个桶内生效名字唯一——数据库层就是闸，插入失败本身就是拒装。
	// 同名的 invalid 行可以并存（盘上有几份同名东西就记几条），所以必须是部分索引。
	if err := skillRowsUniqueIdx(db); err != nil {
		return err
	}
	// 项目闸退役（2026-10-22，doc/42 形态收窄）：「同一项目同时只跑一场」这道整层排队取消
	// ——项目变成个人的之后，它挡的「两个员工互相删产物」场景不存在了；跨用户同时改同一个文件
	// 改由**文件级**防护兜（flock 写锁 + 写前指纹比对，见 filefp.go）。
	// 原索引 `one_live_run_per_workspace` 在此 DROP（幂等，每次启动跑一遍）。
	//
	// 为什么 DROP 而不是留着：留着它就会**继续**挡「同一项目两场并发」——那正是形态收窄要放开的
	//（团队里一人起长跑，别人在自己的会话里投消息会被 409 挡）。
	_ = db.Exec(`DROP INDEX IF EXISTS one_live_run_per_workspace`).Error
	// 会话列表按 tenant_id + user_id 查还活着的行。软删行不进这支索引。
	if err := db.Exec(`CREATE INDEX IF NOT EXISTS sessions_owner_alive
ON sessions (tenant_id, user_id)
WHERE deleted_at IS NULL`).Error; err != nil {
		return err
	}
	// 清扫按 deleted_at 找过窗软删会话。列表用的 sessions_owner_alive 只含还活着的行，帮不上这支。
	if err := db.Exec(`CREATE INDEX IF NOT EXISTS sessions_deleted_at
ON sessions (deleted_at)
WHERE deleted_at IS NOT NULL`).Error; err != nil {
		return err
	}
	// 清扫过窗 run 时先滤 compacted 再按 run_id 找终态。小表上 EXPLAIN 仍是 seq scan，索引留给行数上来。
	if err := db.Exec(`CREATE INDEX IF NOT EXISTS run_model_messages_compacted_run
ON run_model_messages (compacted, run_id)`).Error; err != nil {
		return err
	}
	if err := db.Exec(`INSERT INTO cleaner_state (key, owner, expires_at, watermark)
VALUES ('lease', '', 'epoch', 'epoch'), ('archive', '', 'epoch', 'epoch')
ON CONFLICT (key) DO NOTHING`).Error; err != nil {
		return err
	}
	// Task 领取的唯一性（doc/70 §5.2）：execution_session_id / current_run_id 可空直到领取，
	// 非空时唯一——一个执行 session 与一场 run 同时只归一个 Task。部分唯一索引把这条约束
	// 放进数据库，两个副本同时领取同一 Task 时 INSERT 冲突本身就是败者。
	if err := db.Exec(`CREATE UNIQUE INDEX IF NOT EXISTS agent_tasks_exec_session_once
ON agent_tasks (execution_session_id)
WHERE execution_session_id IS NOT NULL`).Error; err != nil {
		return err
	}
	if err := db.Exec(`CREATE UNIQUE INDEX IF NOT EXISTS agent_tasks_current_run_once
ON agent_tasks (current_run_id)
WHERE current_run_id IS NOT NULL`).Error; err != nil {
		return err
	}
	// 协调通知的生命周期索引（doc/73 §5.1）：调度轮按 status 找 claimed 且 run 已终态的行；
	// 通知详情按 claim_run_id 反查；交付对账按 (delivery_status, delivery_run_id) 扫。
	if err := db.Exec(`CREATE INDEX IF NOT EXISTS agent_notifications_status_created
ON agent_notifications (status, created_at)`).Error; err != nil {
		return err
	}
	if err := db.Exec(`CREATE INDEX IF NOT EXISTS agent_notifications_claim_run
ON agent_notifications (claim_run_id)
WHERE claim_run_id <> ''`).Error; err != nil {
		return err
	}
	if err := db.Exec(`CREATE INDEX IF NOT EXISTS agent_orchestrations_delivery_run
ON agent_orchestrations (delivery_status, delivery_run_id)`).Error; err != nil {
		return err
	}
	// 发布对账索引（doc/74 §5.1）：慢速对账按 publication_status 扫 pending/publishing/blocked
	// 的隔离组；shared 组恒空串，不进这支部分索引。存量组由列默认值回填 shared/空/0。
	if err := db.Exec(`CREATE INDEX IF NOT EXISTS agent_orchestrations_publication
ON agent_orchestrations (publication_status)
WHERE publication_status <> ''`).Error; err != nil {
		return err
	}
	// 回填（doc/73 §5：升级库上的存量行必须能被新读面与状态机解释，重复启动安全）：
	// ① 已 failed 但没有机器原因的组，补 delivery_run_error——旧代码只翻状态不写原因，
	//    读面会把空串当成「不知道」，回填后与当时唯一可能的失败路径一致；
	// ② 已经认领过的通知补一行 attempt=1，让「这次通知被处理过几次」从第一天起就是真值。
	//    id 用 gen_random_uuid（PG13+ 内建），attempt 表只需行存在，主键格式不对外。
	// doc/82 §6.4：agent_notifications.orchestration_id 从 not null 放开——bash 通知没有编排组。
	// AutoMigrate 对已存在列不保证收回 NOT NULL，这里显式幂等地对齐（新库上已是可空，无害）。
	if err := db.Exec(`ALTER TABLE agent_notifications ALTER COLUMN orchestration_id DROP NOT NULL`).Error; err != nil {
		return err
	}
	if err := db.Exec(`UPDATE agent_orchestrations SET delivery_error_code = 'delivery_run_error'
WHERE delivery_status = 'failed' AND delivery_error_code = ''`).Error; err != nil {
		return err
	}
	// 回填排除 claimed_in_place=true（doc/82 §5）：就地认领不写 attempt 行，也绝不能被回填补成
	// 交付身份——否则普通聊天 run 一 resume 就被当成交付 run、工具面被裁成只读。
	if err := db.Exec(`INSERT INTO agent_notification_attempts (id, tenant_id, notification_id, attempt, run_id, created_at)
SELECT 'ana_' || replace(gen_random_uuid()::text, '-', ''), tenant_id, id, 1, claim_run_id,
       COALESCE(claimed_at, created_at)
  FROM agent_notifications
 WHERE claim_run_id <> '' AND claimed_in_place = false
ON CONFLICT DO NOTHING`).Error; err != nil {
		return err
	}
	return db.Exec(`CREATE UNIQUE INDEX IF NOT EXISTS one_default_workspace_per_user
ON workspaces (tenant_id, user_id)
WHERE is_default`).Error
}

// newRowID 生成行级代理主键：前缀 + ULID（同 s_/r_ 的铸法）。
// 记忆写入口用 memoryRowID（同一字节格式）。迁移工具仍走这里。
func NewRowID(prefix string) (string, error) {
	id, err := ulid.New(ulid.Now(), rand.Reader)
	if err != nil {
		return "", err
	}
	return prefix + id.String(), nil
}

// Exists 报告这场会话是否还在。deleted_at 非空与没有这行相同。
// 唯一调用点是 ReadLog。getSessionLog 先用 SessionAccess 拦人，ReadLog 再用 Exists
// 决定回不回 404。这里滤掉软删行，已删会话的定稿不会从 ReadLog 漏出去。
func (s *Store) Exists(ctx context.Context, sessionID SessionID) (bool, error) {
	var n int64
	if err := s.db.WithContext(ctx).Model(&Session{}).Where("id = ? AND deleted_at IS NULL", sessionID).Count(&n).Error; err != nil {
		return false, err
	}
	return n > 0, nil
}

// CountMediaPlaceholders 数会话里已有的 [media 占位**出现次数**（doc/32 A6）——一条 user 行
// 可带最多 4 个占位，按行数会漏编。唯一用途是给新消息的图起 seq（全会话累计序号）：
// 占位行只由 user 行携带，同会话同时只有一个 run 在写（409 忙闸），准入期读无并发竞争；
// 计数在 PG 不在进程，多副本下成立。marker 无 LIKE 通配符（无 % _），原样匹配安全。
func (s *Store) CountMediaPlaceholders(ctx context.Context, sessionID SessionID) (int, error) {
	const marker = "[media "
	var n int64
	err := s.db.WithContext(ctx).Model(&RunlogEntry{}).
		Select("COALESCE(SUM((length(text) - length(replace(text, ?, ''))) / length(?)), 0)", marker, marker).
		Where("session_id = ? AND role = 'user' AND text LIKE ?", sessionID, "%"+marker+"%").
		Scan(&n).Error
	if err != nil {
		return 0, err
	}
	return int(n), nil
}

// SessionStatus 返回状态查询五要素（19v6-01 §4 三要素 + doc/17 §4 手动停止加的 lastRunStatus
// + doc/30 A1 加的 lastRunId）：活 run id（"" = 闲着）、runlog 高水位、是否已登记、
// 该会话最新一场 run 的终态（无 run = ""）、该 run 的 id（无 run = ""）。
// 单条 SQL 子查询取一致快照（原 MULTI 的等价物，预登记裁定）。liveRunId 读侧即回收：
// lease 已过的死行当场不再算活，不等清扫（清扫只为放行新 run，planning §8.3）。
// lastRunStatus 是 closeOut 无 terminal 帧路径（刷新 / 掉线重连）判断「停过没」的依据——
// stopped 不写 assistant 行，只看 log 会把「已停止」猜成「失败」。
// running + 租约已过（doc/30 A1）读侧派生为 interrupted：崩溃后的 run 第一次对状态端点可见，
// 不必等下一次 POST 的清扫把它翻成 error。lastRunId 与 lastRunStatus 同一 ORDER BY，指同一场 run。
func (s *Store) SessionStatus(ctx context.Context, sessionID SessionID, p principal) (liveRunID RunID, runlogOffset int, lastStatus string, lastRunID RunID, exists bool, err error) {
	if _, _, err := s.SessionAccess(ctx, sessionID, p); err != nil {
		if errors.Is(err, ErrSessionNotFound) {
			return "", 0, "", "", false, nil
		}
		return "", 0, "", "", false, err
	}
	var live, last string
	var hw int64
	// 高水位只数 internal=false 的行（doc/70 §5.6）：协调 run 的内部指令占 seq 空间但不占
	// 用户可见历史，客户端按可见 seq 对齐游标才能收敛。
	err = s.db.WithContext(ctx).Raw(`
SELECT EXISTS (SELECT 1 FROM sessions WHERE id = ?),
       COALESCE((SELECT id FROM runs WHERE session_id = ? AND status = 'running' AND lease_until > now() LIMIT 1), ''),
       COALESCE((SELECT MAX(seq) FROM runlog_entries WHERE session_id = ? AND internal = false), 0),
       COALESCE((SELECT id FROM runs WHERE session_id = ? ORDER BY created_at DESC, id DESC LIMIT 1), ''),
       COALESCE((SELECT CASE WHEN status = 'running' AND lease_until > now() THEN 'running'
                             WHEN status = 'running' THEN 'interrupted'
                             ELSE status END
                 FROM runs WHERE session_id = ? ORDER BY created_at DESC, id DESC LIMIT 1), '')`,
		sessionID, sessionID, sessionID, sessionID, sessionID).Row().Scan(&exists, &live, &hw, &last, &lastStatus)
	if err != nil {
		return "", 0, "", "", false, err
	}
	return RunID(live), int(hw), lastStatus, RunID(last), exists, nil
}

// RunState 是 GET /api/runs/{id} 的读侧派生结果（doc/30 §5.1）。状态不新增存储值：
// running + 租约过期当场派生 interrupted，resumeCount 由 epoch-1 推出，resumable 只是它与上限的比较。
type RunState struct {
	RunID       RunID
	SessionID   SessionID
	Status      string
	ResumeCount int
	Resumable   bool
}

// RunStatus 取一场 run 的对外状态；未知 run → found=false（HTTP 层回 404）。
// 单条 SQL 一并拿回租约是否仍然有效——判定用 PG now()，多副本共用一个时钟，不用进程钟。
// interrupted 是派生值不是存储值（runs.status 仍是 running）：读侧不要求先有人清扫。
func (s *Store) RunStatus(ctx context.Context, runID RunID, resumeMax int) (st RunState, found bool, err error) {
	var row struct {
		SessionID  SessionID
		Status     string
		LeaseEpoch int64
		Alive      sqlBool
	}
	res := s.db.WithContext(ctx).Raw(`
SELECT session_id, status, lease_epoch, COALESCE(lease_until > now(), false) AS alive
  FROM runs WHERE id = ?`, runID).Scan(&row)
	if res.Error != nil {
		return RunState{}, false, res.Error
	}
	if row.SessionID == "" && row.Status == "" {
		return RunState{}, false, nil
	}
	status := row.Status
	if status == "running" {
		if row.Alive {
			status = "running"
		} else {
			status = "interrupted"
		}
	}
	count := int(row.LeaseEpoch - 1)
	if count < 0 {
		count = 0
	}
	return RunState{
		RunID:       runID,
		SessionID:   row.SessionID,
		Status:      status,
		ResumeCount: count,
		Resumable:   status == "interrupted" && count < resumeMax,
	}, true, nil
}

// InsertJournal 追加一行账本（doc/30 §6.3 的三处写入共用）。seq 由 bigserial 发号，不读回。
// A3 起是短事务：先 FOR SHARE 锁 runs 行验「仍在跑且令牌还是我的」，再 INSERT——防「claim
// 提交后旧 epoch 的 intent 才落账」（旧执行者的写必须自然失败）。FOR SHARE 与 claim 的
// 行锁互斥：claim 提交时本事务要么已提交（账本属于旧代，重放会看到它）、要么被挡到 claim
// 之后重验（0 行 → errJournalGateLost）。写失败由调用方升级为 run error（账本是恢复唯一依据，
// 不静默降级）。
func (s *Store) InsertJournal(ctx context.Context, row RunJournal) error {
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var ones []int
		res := tx.Raw(
			`SELECT 1 FROM runs WHERE id = ? AND status = 'running' AND lease_epoch = ?`+sqlForShare(tx),
			row.RunID, row.Epoch).Scan(&ones)
		if res.Error != nil {
			return res.Error
		}
		if len(ones) == 0 {
			return errJournalGateLost
		}
		return tx.Exec(
			`INSERT INTO run_journal (run_id, epoch, role, text, tool_calls, tool_call_id, tool_name, args, model, usage, created_at)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, now())`,
			row.RunID, row.Epoch, row.Role, row.Text, row.ToolCalls, row.ToolCallID,
			row.ToolName, row.Args, row.Model, row.Usage).Error
	})
}

// JournalRows 读本 run 的账本全序（seq 升序）。重放按 call id 归组，seq 只用于稳定顺序。
func (s *Store) JournalRows(ctx context.Context, runID RunID) ([]RunJournal, error) {
	var rows []RunJournal
	err := s.db.WithContext(ctx).Where("run_id = ?", runID).Order("seq").Find(&rows).Error
	return rows, err
}

// DeleteJournal 删本 run 的账本（EndRun / StopRun / 清扫三处在各自事务里内联同一条 DELETE；
// 本方法留给需要独立删除的调用方）。终态即删：账本不是历史，是恢复期的临时现场。
func (s *Store) DeleteJournal(ctx context.Context, runID RunID) error {
	return s.db.WithContext(ctx).Exec(`DELETE FROM run_journal WHERE run_id = ?`, runID).Error
}

// JournalView 是 dev 端点的一笔读：run 的当前 epoch + 账本全序。found=false = run 不存在
// （账本可能有孤儿行，但端点契约是 404——账本只对存在的 run 有意义）。
func (s *Store) JournalView(ctx context.Context, runID RunID) (epoch int64, rows []RunJournal, found bool, err error) {
	res := s.db.WithContext(ctx).Raw(`SELECT lease_epoch FROM runs WHERE id = ?`, runID).Scan(&epoch)
	if res.Error != nil {
		return 0, nil, false, res.Error
	}
	if res.RowsAffected == 0 {
		return 0, nil, false, nil
	}
	rows, err = s.JournalRows(ctx, runID)
	if err != nil {
		return 0, nil, false, err
	}
	return epoch, rows, true, nil
}

// ModelMessages 返回 session 的模型侧消息全序（worker 组装本次生成的输入）——单表、双列过滤，无 JOIN。
// ORDER BY run_id, seq：run_id 是 ULID，字典序即 run 时序；seq 同理（0=摘要行排在本 run 最前）。
// user 半在 AcquireRun 入、assistant/tool 半在 EndRun(complete) 逐轮入——error 结局只留 user 那一半。
// run_id/seq 一并读出：compact 的分组与 seq=0 识别靠它（C 系列）；
// 被压行（compacted=true）读不出来是**有意的**——「压掉」= 不回模型输入，只在库里留档。
// T2：tool_calls 列在这里解成 []schema.ToolCall（坏 JSON = 硬错误，不静默吞——归一层写的，坏了就是坏了）。
func (s *Store) ModelMessages(ctx context.Context, sessionID SessionID) ([]ModelMessage, error) {
	var rows []RunModelMessage
	if err := s.db.WithContext(ctx).
		Where("session_id = ? AND compacted = false", sessionID).
		Order("run_id, seq").Find(&rows).Error; err != nil {
		return nil, err
	}
	out := make([]ModelMessage, 0, len(rows))
	for _, r := range rows {
		var calls []schema.ToolCall
		if r.ToolCalls != "" {
			if err := json.Unmarshal([]byte(r.ToolCalls), &calls); err != nil {
				return nil, fmt.Errorf("mh %s tool_calls: %w", r.ID, err)
			}
		}
		out = append(out, ModelMessage{
			RunID: r.RunID, Seq: r.Seq, Role: r.Role, Text: r.Text,
			ToolCalls: calls, ToolCallID: r.ToolCallID,
		})
	}
	return out, nil
}

// UpdateRunUserText 改写某 run 的 user 行（seq=1）的正文——召回块写回 mh 用（doc/29 §6.1 修订）。
//
// 为什么需要它：mh 的语义是「下一轮 run 的模型应该看到什么」（doc/30 §6）。召回块是本轮
// 输入的一部分，落进 mh 后，下一轮读 mh 拿到的就是模型这一枪真看到的那份；折叠重建时
// 文本也从 mh 取（convertState 的 base 段），块因此活过折叠。
//
// 只改 seq=1 的 user 行，不碰 runlog（runlog 是用户看到的定稿历史，append-only，
// doc/30 §6 表格三行）——页面上不该冒出「用户说：…<memory-context>…」这种混合文本。
// 行不存在（不该发生：AcquireRun 已入 seq=1）时返回错误，调用方按「记忆不是硬依赖」降级。
func (s *Store) UpdateRunUserText(ctx context.Context, sessionID SessionID, runID RunID, text string) error {
	res := s.db.WithContext(ctx).Model(&RunModelMessage{}).
		Where("session_id = ? AND run_id = ? AND seq = 1", sessionID, runID).
		Update("text", text)
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return fmt.Errorf("mh 里没有 %s 的 user 行（seq=1）", runID)
	}
	return nil
}

// runlogUserSeq 返回某 run 的 user 行在 runlog 的 seq（笔记的 source_seq 来源，M1）。
// AcquireRun 保证每 run 恰一条 user 行；查不到时落 0（违例态，但不必在这条读路径上拦截——
// 它只喂笔记行的溯源列，不参与任何判定）。
func (s *Store) runlogUserSeq(ctx context.Context, sessionID SessionID, runID RunID) (int64, error) {
	var seq int64
	err := s.db.WithContext(ctx).Model(&RunlogEntry{}).
		Where("session_id = ? AND run_id = ? AND role = 'user'", sessionID, runID).
		Select("COALESCE(MAX(seq), 0)").Scan(&seq).Error
	return seq, err
}

// ReadLog 返回 session 中 seq > from 的定稿记录（升序，最多 w 条）与 nextOffset（空批 = from）。
// internal=true 的行（交付／协调 run 的内部指令，doc/70 §5.6）不出现：用户历史里没有自己
// 没发过的消息。exists=false = session 未登记，log 端点据此回 404。W 截断规则与 frames 共用同一条
// （planning §0 第 4 条），这里实现为 `WHERE seq > from ORDER BY seq LIMIT w`；w<=0 直接空批——
// 契约里没有「一次拿全部」。seq 即 runlogOffset（列形态），读侧只做字段注入。
func (s *Store) ReadLog(ctx context.Context, sessionID SessionID, from, w int) (rows []Row, nextOffset int, exists bool, err error) {
	rows = []Row{}
	nextOffset = from
	// Exists 已把软删会话算成未登记。已删会话在这里和从未建过一样，调用方回 404。
	exists, err = s.Exists(ctx, sessionID)
	if err != nil || !exists {
		return rows, nextOffset, exists, err
	}
	if w <= 0 {
		return rows, nextOffset, true, nil
	}
	var entries []RunlogEntry
	if err := s.db.WithContext(ctx).
		Where("session_id = ? AND seq > ? AND internal = false", sessionID, from).
		Order("seq").Limit(w).Find(&entries).Error; err != nil {
		return nil, 0, false, err
	}
	for _, e := range entries {
		row := Row{
			RunlogOffset: int(e.Seq),
			RunID:        e.RunID,
			Role:         e.Role,
			Agent:        e.Agent,
			Model:        e.Model,
			MessageID:    e.MessageID,
			Text:         e.Text,
			Payload:      e.Payload,
		}
		// assistant 行 payload = usage JSON（doc/27 §4b）＋可选分段清单（planning §3.1）：
		// 解出注入 usage/segments 字段、原文不透出；无 payload（user 行 / 账单与分段都缺）
		// 不写这些字段。tool 扩展行 payload 照旧原样透出。
		if e.Role == "assistant" && e.Payload != "" {
			var p assistantLogPayload
			if err := json.Unmarshal([]byte(e.Payload), &p); err == nil {
				row.Usage = p.UsageBill
				row.Segments = p.Segments
				row.Payload = ""
			}
		}
		rows = append(rows, row)
		nextOffset = int(e.Seq)
	}
	return rows, nextOffset, true, nil
}
