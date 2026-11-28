package runengine

// Flow 联网审批网关（95-flow-net-hitl）。Driver 内 call 出站代理在每次通用出站
// （web_search / web_fetch）前调用这里的 Authorize 做三档放行判定：
//
//	full       → 直接放行；
//	autonomous → 查 PG session 记忆（该 session 最近一条已决定的 autonomous 行，
//	             24h 内）：approved 放行 / denied 拒绝 / 无 → 落 pending（session 级
//	             一条，并发合并）→ 发 SSE 事件 → 轮询 PG 行状态（500ms、120s 上限）；
//	ask_each   → 查 PG：本 call 已 approved 放行 / denied 拒绝 / 无 → 落 call 级 pending
//	             （不写 session 记忆）→ 发 SSE → 轮询 PG 行状态。
//
// Driver 是 PG-only（FlowDriverBirthEnvironment 不注入 Redis）。session 记忆因此也落
// PG：已决定的 flow_net_approvals 行本身就是记忆，不必另开 Redis 键。闸放共享存储不放
// 进程（多副本纪律）；决定由引擎侧 REST 端点写 PG，挂起的代理只轮询，不依赖 SSE 回程。
// SSE 只管前端弹卡：Driver 不发事件（PG-only）；引擎旁路轮询 pending 行转 Redis XADD。

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"time"

	"github.com/redis/go-redis/v9"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const (
	// flowNetApprovalMemoryTTL：autonomous 档 session 级记忆的寿命（施工包 §4.3 原 Redis TTL）。
	flowNetApprovalMemoryTTL = 24 * time.Hour
	// 挂起等待节奏（施工包 §4.5）：500ms 间隔、120s 上限。超时视为本次不放行，
	// pending 行删除（不留悬挂卡片），不写 session 记忆。
	flowNetApprovalWait = 120 * time.Second
	flowNetApprovalPoll = 500 * time.Millisecond

	// 引擎旁路把 pending 行转成 SSE 的节奏与去重键寿命。
	flowNetApprovalRelayInterval = 500 * time.Millisecond
	flowNetApprovalRelayLookback = 3 * time.Minute
	flowNetApprovalSSEDedupTTL   = 10 * time.Minute
)

// flowNetDenyText 是拒绝时工具返回给模型的原句（施工包 §4.7 逐字）。
const flowNetDenyText = "错误：用户拒绝了本次联网请求（审批：deny）。请不依赖外部资料完成报告，说明哪些结论未能查证。"

// flowNetTimeoutText 是 120s 未获决定时工具返回的句子（同一处理建议；与用户显式 deny 分开）。
const flowNetTimeoutText = "错误：本次联网审批在 120 秒内未获决定，本次请求未放行。请不依赖外部资料完成报告，说明哪些结论未能查证。"

// SSE 事件类型（施工包 §4.5；登记进 doc/46 §7 事件词表与 doc/40 §4.2e）。
const (
	eventFlowNetApprovalRequested = "flow_net_approval_requested"
	eventFlowNetApprovalResolved  = "flow_net_approval_resolved"
)

// FlowNetGateRequest 是一次出站放行判定的输入。TenantID/SessionID/FlowID/Policy 来自
// flow_runs（Driver 的 LoadExecution / Resolve），CallID/AgentName 来自 call。
type FlowNetGateRequest struct {
	TenantID  string
	SessionID string
	FlowID    string
	CallID    string
	AgentName string
	Policy    string
}

// FlowNetDecision 的决定：Allow=false 时 DenyText 是工具回给模型的原句。
type FlowNetDecision struct {
	Allow    bool
	DenyText string
}

// FlowNetGate 是 Driver 侧的放行判定器。db 是业务 PG（Driver 的 PG-only Store）。
// 不持 Redis：SSE 由引擎旁路 RunFlowNetApprovalRelay 从 pending 行推出。
type FlowNetGate struct {
	db *gorm.DB
}

func NewFlowNetGate(db *gorm.DB) *FlowNetGate {
	return &FlowNetGate{db: db}
}

var (
	errFlowNetGateUnavailable = errors.New("flow net gate is unavailable")
	errFlowNetGateTimeout     = errors.New("flow net approval timed out")
)

// Authorize 三档放行判定 + 挂起审批。返回 error = 网关自身故障（代理回 503，fail closed）。
func (g *FlowNetGate) Authorize(ctx context.Context, req FlowNetGateRequest) (FlowNetDecision, error) {
	if g == nil || g.db == nil {
		return FlowNetDecision{}, errFlowNetGateUnavailable
	}
	switch req.Policy {
	case FlowNetFull:
		return FlowNetDecision{Allow: true}, nil
	case FlowNetAskEach:
		return g.authorizeAskEach(ctx, req)
	case FlowNetAutonomous, "":
		return g.authorizeAutonomous(ctx, req)
	default:
		// 未知策略按最严档处理（fail closed），照 ask_each 审一次。
		req.Policy = FlowNetAskEach
		return g.authorizeAskEach(ctx, req)
	}
}

// authorizeAutonomous：session 记忆（PG 已决定行）→ 无记录则建/并 session 级 pending → 轮询 PG。
func (g *FlowNetGate) authorizeAutonomous(ctx context.Context, req FlowNetGateRequest) (FlowNetDecision, error) {
	if decision := flowNetSessionMemory(ctx, g.db, req.SessionID); decision != "" {
		return memoryDecision(decision), nil
	}
	approval, err := createOrAdoptFlowNetApproval(ctx, g.db, req, FlowNetAutonomous)
	if err != nil {
		return FlowNetDecision{}, err
	}
	g.publishRequested(ctx, approval)
	deadline := time.Now().Add(flowNetApprovalWait)
	for {
		switch status := flowNetApprovalStatusByID(ctx, g.db, approval.ID); status {
		case "approved":
			return FlowNetDecision{Allow: true}, nil
		case "denied":
			return FlowNetDecision{DenyText: flowNetDenyText}, nil
		}
		// 并发 call 可能已把另一条 pending 决出并成为 session 记忆——也算数。
		if decision := flowNetSessionMemory(ctx, g.db, req.SessionID); decision != "" {
			return memoryDecision(decision), nil
		}
		if time.Now().After(deadline) {
			g.timeOut(ctx, approval)
			return FlowNetDecision{}, errFlowNetGateTimeout
		}
		if ctx.Err() != nil {
			return FlowNetDecision{}, ctx.Err()
		}
		select {
		case <-ctx.Done():
			return FlowNetDecision{}, ctx.Err()
		case <-time.After(flowNetApprovalPoll):
		}
	}
}

// authorizeAskEach：本 call 的 PG 决定 → 无则建 call 级 pending → 轮询 PG 行状态。
func (g *FlowNetGate) authorizeAskEach(ctx context.Context, req FlowNetGateRequest) (FlowNetDecision, error) {
	if decision := flowNetApprovalCallDecision(ctx, g.db, req.SessionID, req.CallID); decision != "" {
		return callDecision(decision), nil
	}
	approval, err := createOrAdoptFlowNetApproval(ctx, g.db, req, FlowNetAskEach)
	if err != nil {
		return FlowNetDecision{}, err
	}
	g.publishRequested(ctx, approval)
	deadline := time.Now().Add(flowNetApprovalWait)
	for {
		switch status := flowNetApprovalStatusByID(ctx, g.db, approval.ID); status {
		case "approved":
			return FlowNetDecision{Allow: true}, nil
		case "denied":
			return FlowNetDecision{DenyText: flowNetDenyText}, nil
		}
		if time.Now().After(deadline) {
			g.timeOut(ctx, approval)
			return FlowNetDecision{}, errFlowNetGateTimeout
		}
		if ctx.Err() != nil {
			return FlowNetDecision{}, ctx.Err()
		}
		select {
		case <-ctx.Done():
			return FlowNetDecision{}, ctx.Err()
		case <-time.After(flowNetApprovalPoll):
		}
	}
}

func memoryDecision(decision string) FlowNetDecision {
	if decision == "allow" {
		return FlowNetDecision{Allow: true}
	}
	return FlowNetDecision{DenyText: flowNetDenyText}
}

func callDecision(status string) FlowNetDecision {
	if status == "approved" {
		return FlowNetDecision{Allow: true}
	}
	return FlowNetDecision{DenyText: flowNetDenyText}
}

// flowNetSessionMemory 读 autonomous 档的 session 级记忆：该 session 最近一条
// 已决定的 autonomous 行（24h 内）。返回 "allow" / "deny" / ""（无记忆）。
func flowNetSessionMemory(ctx context.Context, db *gorm.DB, sessionID string) string {
	if sessionID == "" {
		return ""
	}
	var row FlowNetApproval
	err := db.WithContext(ctx).
		Where("session_id=? AND policy=? AND status IN ('approved','denied') AND decided_at IS NOT NULL AND decided_at > ?",
			sessionID, FlowNetAutonomous, time.Now().UTC().Add(-flowNetApprovalMemoryTTL)).
		Order("decided_at DESC, created_at DESC").
		Take(&row).Error
	if err != nil {
		return ""
	}
	if row.Status == "approved" {
		return "allow"
	}
	return "deny"
}

// flowNetApprovalCallDecision 读本 call 在 ask_each 档的既定结果；"" = 还没有。
func flowNetApprovalCallDecision(ctx context.Context, db *gorm.DB, sessionID, callID string) string {
	var row FlowNetApproval
	err := db.WithContext(ctx).
		Where("session_id=? AND call_id=? AND status IN ('approved','denied')", sessionID, callID).
		Order("decided_at DESC, created_at DESC").Take(&row).Error
	if err != nil {
		return ""
	}
	return row.Status
}

// createOrAdoptFlowNetApproval 建（或并）一条 pending 审批：
//   - ask_each：同 session 同 call 同时最多一条（部分唯一索引守）；
//   - autonomous：session 级同一条——advisory lock 内先查最早 pending，有则复用（call_id
//     保持首个发起者），没有才插入本 call 的。
func createOrAdoptFlowNetApproval(ctx context.Context, db *gorm.DB, req FlowNetGateRequest, policy string) (FlowNetApproval, error) {
	approval := FlowNetApproval{}
	err := db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Exec(`SELECT pg_advisory_xact_lock(hashtextextended(?,0))`,
			"flow-net-approval:"+req.SessionID).Error; err != nil {
			return err
		}
		query := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("session_id=? AND status='pending'", req.SessionID)
		if policy == FlowNetAskEach {
			query = query.Where("call_id=?", req.CallID)
		}
		switch err := query.Order("created_at,id").Take(&approval).Error; {
		case err == nil:
			return nil // 复用既有 pending（并发合流）
		case errors.Is(err, gorm.ErrRecordNotFound):
		default:
			return err
		}
		id := newFlowV2ID("fna_")
		approval = FlowNetApproval{
			ID: id, TenantID: req.TenantID, SessionID: req.SessionID, FlowID: req.FlowID,
			CallID: req.CallID, AgentName: req.AgentName, Policy: policy, Status: "pending",
			CreatedAt: time.Now().UTC(),
		}
		return tx.Create(&approval).Error
	})
	return approval, err
}

// flowNetApprovalStatusByID 读一行审批的当前状态；读不到返回 ""。
func flowNetApprovalStatusByID(ctx context.Context, db *gorm.DB, id string) string {
	var row FlowNetApproval
	if err := db.WithContext(ctx).Select("status").Where("id=?", id).Take(&row).Error; err != nil {
		return ""
	}
	return row.Status
}

// timeOut 收口超时：删掉仍 pending 的本条（不留悬挂卡片）。
// 用户迟到的决定会因行已删回 404（120301）——审批是即时交互，这是设计不是缺陷。
// SSE resolved(timeout) 由引擎旁路在下一次轮询发现行已消失后不必补发——前端以 GET/卡消失为准。
func (g *FlowNetGate) timeOut(ctx context.Context, approval FlowNetApproval) {
	_ = g.db.WithContext(ctx).Where("id=? AND status='pending'", approval.ID).Delete(&FlowNetApproval{}).Error
}

type FlowNetApprovalRequestedPayload struct {
	ApprovalID string `json:"approvalId"`
	SessionID  string `json:"sessionId"`
	FlowID     string `json:"flowId"`
	CallID     string `json:"callId"`
	AgentName  string `json:"agentName"`
	Policy     string `json:"policy"`
}

type FlowNetApprovalResolvedPayload struct {
	ApprovalID string `json:"approvalId"`
	Decision   string `json:"decision"` // allow | deny | timeout
}

// publishRequested：Driver 不发 SSE（无 Redis）。引擎旁路 RunFlowNetApprovalRelay
// 看见 pending 行后 XADD；这里留空是故意的——真源是表行。
func (g *FlowNetGate) publishRequested(_ context.Context, _ FlowNetApproval) {}

// publishFlowNetEventRedis 向租户事件流追加一条带载荷的事件（引擎侧）。
// 失败只记日志——事件是优化，真源是 flow_net_approvals。
func publishFlowNetEventRedis(st *Store, ctx context.Context, tenantID, typ, id string, payload any) {
	if st == nil || st.rdb == nil || tenantID == "" || id == "" {
		return
	}
	data, err := json.Marshal(payload)
	if err != nil {
		return
	}
	if err := st.rdb.XAdd(ctx, &redis.XAddArgs{
		Stream: keyEvents(tenantID),
		MaxLen: eventsMaxLen,
		Approx: true,
		Values: map[string]any{
			"type": typ,
			"id":   id,
			"at":   time.Now().UTC().Format(time.RFC3339),
			"data": string(data),
		},
	}).Err(); err != nil {
		log.Printf("publishFlowNetEvent %s %s: %v", typ, id, err)
	}
}

func keyFlowNetSSEDedup(approvalID string) string {
	return keyPrefix + "flow:net:sse:" + approvalID
}

// RunFlowNetApprovalRelay 是引擎旁路：轮询最近 pending 行，用 Redis SET NX 去重后
// XADD flow_net_approval_requested。Driver 无 Redis，靠这层把 PG 真源推到前端 SSE。
// 返回 stop；与 TaskScheduler 同形，进程生命周期内挂着。
func (s *Store) RunFlowNetApprovalRelay(ctx context.Context) func() {
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(flowNetApprovalRelayInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				s.relayPendingFlowNetApprovals(ctx)
			}
		}
	}()
	return func() {
		cancel()
		<-done
	}
}

func (s *Store) relayPendingFlowNetApprovals(ctx context.Context) {
	if s == nil || s.db == nil || s.rdb == nil {
		return
	}
	var rows []FlowNetApproval
	err := s.db.WithContext(ctx).
		Where("status='pending' AND created_at > ?", time.Now().UTC().Add(-flowNetApprovalRelayLookback)).
		Order("created_at").Limit(50).Find(&rows).Error
	if err != nil {
		log.Printf("flow net approval relay list: %v", err)
		return
	}
	for _, row := range rows {
		ok, err := s.rdb.SetNX(ctx, keyFlowNetSSEDedup(row.ID), "1", flowNetApprovalSSEDedupTTL).Result()
		if err != nil {
			log.Printf("flow net approval relay dedup %s: %v", row.ID, err)
			continue
		}
		if !ok {
			continue
		}
		publishFlowNetEventRedis(s, ctx, row.TenantID, eventFlowNetApprovalRequested, row.ID,
			FlowNetApprovalRequestedPayload{
				ApprovalID: row.ID, SessionID: row.SessionID, FlowID: row.FlowID,
				CallID: row.CallID, AgentName: row.AgentName, Policy: row.Policy,
			})
	}
}

// --- 引擎侧 REST（施工包 §4.4）--------------------------------------------------

// DecideFlowNetApproval 是 POST /api/flows/net-approval 的落地面：PG 行 CAS 收口 +
// 发 resolved 事件。autonomous 档的 session 记忆 = 本条 decided 行本身（24h 内查询），
// 不再另写 Redis。返回 decided 状态（approved/denied）。
func (s *Store) DecideFlowNetApproval(ctx context.Context, p principal, approvalID, decision string) (string, error) {
	status := "denied"
	if decision == "allow" {
		status = "approved"
	}
	approval := FlowNetApproval{}
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id=?", approvalID).Take(&approval).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return errFlowNetApprovalNotFound
			}
			return err
		}
		if approval.TenantID != p.TenantID {
			return errFlowNetApprovalNotFound
		}
		res := tx.Model(&FlowNetApproval{}).
			Where("id=? AND status='pending'", approvalID).
			Updates(map[string]any{"status": status, "decided_at": time.Now().UTC()})
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected != 1 {
			return errFlowNetApprovalDecided
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	publishFlowNetEventRedis(s, ctx, approval.TenantID, eventFlowNetApprovalResolved, approval.ID,
		FlowNetApprovalResolvedPayload{ApprovalID: approval.ID, Decision: decision})
	return status, nil
}

// ListFlowNetApprovals 是 GET /api/flows/net-approval?sessionId=… 的落地面（重连恢复用）：
// 返回本租户本会话的审批行（pending 在前，其余按创建时间倒序），上限 50。
func (s *Store) ListFlowNetApprovals(ctx context.Context, p principal, sessionID string) ([]FlowNetApproval, error) {
	var rows []FlowNetApproval
	err := s.db.WithContext(ctx).
		Where("tenant_id=? AND session_id=?", p.TenantID, sessionID).
		Clauses(clause.OrderBy{Expression: gorm.Expr("CASE WHEN status='pending' THEN 0 ELSE 1 END, created_at DESC")}).
		Limit(50).Find(&rows).Error
	return rows, err
}

var (
	errFlowNetApprovalNotFound = errors.New("flow net approval not found")
	errFlowNetApprovalDecided  = errors.New("flow net approval already decided")
)
