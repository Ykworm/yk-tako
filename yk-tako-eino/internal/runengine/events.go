// events.go 是变更事件流的 Redis 半（方案真源 = doc/46 §3.3）。
//
// tk:events:<tid> = Stream：租户级易失通知设施——doc/46 §4 登记的第三个临时键。
// 删除/改名成功后 XADD 一条 {type,id,at}；SSE 端点（B2）XREAD 挂读推给在线 client。
// MAXLEN ~1000 有界截断、不带 TTL：事件被挤出或 Redis 重启即丢——这是设计不是缺陷
// （doc/46 §3.1：拉是正确性，丢了全量拉追回真相）。租户归档时 DEL（流键无 TTL，不清理成残留）。
//
// 与前两个临时键的分工（doc/16 §2c 待扩行）：runlive/runepoch 是「run 存活态」（随 run 生灭），
// 本键是「租户级易失通知」（随租户生灭），真源都是 PG。
package runengine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/redis/go-redis/v9"
)

// 事件 type 词表（doc/46 §7）：只发删除/改名/创建这种「别人该失效」的变更。
// skills_changed（doc/52 D24）在安装/删除成功后发——技能目录是每个 run 拼进 system prompt
// 的派生视图，别的标签页与别的人需要知道「该重拉了」。
const (
	eventSessionDeleted   = "session_deleted"
	eventWorkspaceDeleted = "workspace_deleted"
	eventWorkspaceRenamed = "workspace_renamed"
	// session_icon_changed / workspace_icon_changed（doc/50 侧栏右键菜单）：icon PATCH 成功后发；
	// id = sessionId / workspaceId。事件不带图标值，客户端收到就重拉列表。
	eventSessionIconChanged   = "session_icon_changed"
	eventWorkspaceIconChanged = "workspace_icon_changed"
	eventSkillsChanged        = "skills_changed"
	// tools_changed（doc/52 D36）：工具根变了。与 skills_changed 分开是**故意的**——
	// 客户端按 type 决定重拉哪一页；合一个类型会让技能页为一次工具上传白拉一遍。
	eventToolsChanged = "tools_changed"
	// agent_tasks_changed / agent_orchestrations_changed（doc/70 §10.3）：持久 Task 与编排组的
	// 创建、状态翻转、停止、恢复、结果与交付状态变化在 PG 成功后发；id = Task／编排组 ID。
	eventAgentTasksChanged          = "agent_tasks_changed"
	eventAgentOrchestrationsChanged = "agent_orchestrations_changed"
	// background_jobs_changed（doc/82 §6.6）：后台命令登记为后台、进入 stopping、进入终态时发；
	// 事件不带终态正文，浏览器收到后重拉命令列表。
	eventBackgroundJobsChanged = "background_jobs_changed"
)

// eventsMaxLen：流的有界截断（doc/46 §7 开放问题第 3 条的拍定值）。
// 覆盖「断线几分钟重连」的窗口即可；溢出 = 最老的丢，client 全量拉追回。
const eventsMaxLen = 1000

// keyEvents：tk:events:<tid> —— 租户事件流。
func keyEvents(tenantID string) string { return keyPrefix + "events:" + tenantID }

// keyTaskWake = tk:agent-task-wake —— Task 调度器的内部唤醒流（doc/72 §9.1）。
// 与浏览器事件流分开：它只叫醒调度循环，不带状态、不承载正文；丢了由 30 秒对账兜住。
const keyTaskWake = keyPrefix + "agent-task-wake"

// PublishTaskWake 追加一条内部唤醒。fields 只作诊断（tenant/kind/id），不是事实真源。
// PG 写成功后调用；失败只记日志，不能反过来改变业务结果。
func (st *Store) PublishTaskWake(ctx context.Context, tenantID, kind, id string) {
	if st == nil || st.rdb == nil {
		return
	}
	if err := st.rdb.XAdd(ctx, &redis.XAddArgs{
		Stream: keyTaskWake,
		MaxLen: eventsMaxLen,
		Approx: true,
		Values: map[string]any{
			"tenant_id": tenantID,
			"kind":      kind,
			"id":        id,
		},
	}).Err(); err != nil {
		log.Printf("PublishTaskWake %s %s: %v", kind, id, err)
	}
}

// publishEvent 追加一条变更事件。失败只记日志——事件是优化不是真源（doc/46 §3.1），
// 删除/改名在 PG 早已提交，不能反过来让请求失败。
func (s *Server) publishEvent(ctx context.Context, tenantID, typ, id string) {
	s.store.PublishEvent(ctx, tenantID, typ, id)
}

// PublishEvent 是事件写入的真身：放 Store 上，因为**安装**（doc/52 C3）在端点、工具、
// 续跑对账三处都可能收尾，并不总有一个 *Server。失败只记日志。
func (st *Store) PublishEvent(ctx context.Context, tenantID, typ, id string) {
	if tenantID == "" || id == "" || st == nil || st.rdb == nil {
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
		},
	}).Err(); err != nil {
		log.Printf("publishEvent %s %s %s: %v", tenantID, typ, id, err)
	}
}

// deleteEvents 清租户事件流：租户归档（deleteTenant）时调用。
func (st *Store) deleteEvents(ctx context.Context, tenantID string) {
	if tenantID == "" {
		return
	}
	if err := st.rdb.Del(ctx, keyEvents(tenantID)).Err(); err != nil {
		log.Printf("deleteEvents %s: %v", tenantID, err)
	}
}

// streamEvent 是 SSE 帧的 JSON 载体：seq/type/id/at 键序固定（doc/46 §3.3 的字节）。
// 只通知、不带状态——客户端收到后让本地失效并永远跟一次重拉（doc/46 §3.1）。
// Data 是 95-flow-net-hitl 加的可选载荷（审批事件的 approvalId/agentName 等）；
// 既有事件不带它，字节不变。
type streamEvent struct {
	Seq  string `json:"seq"`
	Type string `json:"type"`
	ID   string `json:"id"`
	At   string `json:"at"`
	Data string `json:"data,omitempty"`
}

// getEvents：账号级变更事件流（doc/46 Loop B）。SSE 帧面不进信封（doc/40 §6 的同款裁决）。
//
// 游标语义：新连接不带 Last-Event-ID = 从 `$` 挂起，只推**之后**的新事件——历史对刚 reconcile
// 完的客户端无意义（真源是重拉），推了反而让它做无用失效；带 Last-Event-ID = 从它之后续读，
// 断线重连不丢窗口内事件。挂读是 XREAD BLOCK：任何副本写的事件任何副本的连接都读得到
// （共享 Redis，doc/46 §3.3 的多副本理由）；BLOCK 超时就再挂一轮，无事件期间不写字节。
func (s *Server) getEvents(c *gin.Context) {
	p, ok := principalFrom(c)
	if !ok {
		writeEnvelope(c, http.StatusUnauthorized, codeMissingToken, "请先登录", nil)
		return
	}
	w := c.Writer
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeEnvelope(c, http.StatusInternalServerError, codeInternal, "服务暂时不可用，请再试一次", nil)
		return
	}
	ctx := c.Request.Context()
	if s.store == nil || s.store.rdb == nil {
		// durable 没有 Redis 事件流。连接保持打开并写注释心跳，聊天框不会因为这条流断掉而锁住。
		if _, err := fmt.Fprintf(w, ": ping\n\n"); err != nil {
			return
		}
		flusher.Flush()
		ticker := time.NewTicker(15 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if _, err := fmt.Fprintf(w, ": ping\n\n"); err != nil {
					return
				}
				flusher.Flush()
			}
		}
	}
	key := keyEvents(p.TenantID)
	lastID := strings.TrimSpace(c.GetHeader("Last-Event-ID"))
	if lastID == "" {
		// 浏览器只在「同一条 EventSource 自动重连」时带 Last-Event-ID 头；客户端断线后退避
		// 重建的是**新** EventSource（token 短效，旧 URL 重连只会 401），没有头——改由客户端把
		// 收到的最后一个 seq 放进 query 续读，重连间隙的变更不丢（doc/46 §3.3 的承诺）。
		lastID = strings.TrimSpace(c.Query("last_event_id"))
	}
	if lastID == "" {
		lastID = "$" // 只推新事件
	}
	for {
		res, err := s.store.rdb.XRead(ctx, &redis.XReadArgs{
			Streams: []string{key, lastID},
			Count:   100,
			Block:   10 * time.Second,
		}).Result()
		if err != nil {
			if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
				return // 客户端断开 / 请求收尾
			}
			if errors.Is(err, redis.Nil) {
				// BLOCK 超时：本轮无事件。写一行 SSE 注释当心跳再继续挂读——挂读期间零字节的
				// 连接会被中间层当闲置掐掉（2026-11-10 浏览器走查实测：任务页的连接 ~94s 被掐
				// 一次，事件全靠断线窗口漏掉）。注释行 EventSource 不当帧，只让链路上有字节。
				if _, wErr := fmt.Fprintf(w, ": ping\n\n"); wErr != nil {
					return
				}
				flusher.Flush()
				continue
			}
			log.Printf("GET /api/events XREAD: %v", err)
			return
		}
		for _, msg := range res {
			for _, e := range msg.Messages {
				// data 只有审批事件带（95-flow-net-hitl）；缺键时留空，不能让 fmt.Sprint
				// 把缺键变成 "<nil>" 塞进字节。
				data, _ := e.Values["data"].(string)
				b, mErr := json.Marshal(streamEvent{
					Seq:  e.ID,
					Type: fmt.Sprint(e.Values["type"]),
					ID:   fmt.Sprint(e.Values["id"]),
					At:   fmt.Sprint(e.Values["at"]),
					Data: data,
				})
				if mErr != nil {
					continue
				}
				fmt.Fprintf(w, "id: %s\ndata: %s\n\n", e.ID, b)
				lastID = e.ID
			}
		}
		flusher.Flush()
	}
}
