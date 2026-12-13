// 本文件：模型调用日志（doc/109 第一包 M7）在组合根这一侧的装配。
//
// 三个写入点各自把一行交过来，这一侧把它们**落库**：
//
//	run 的每一次模型调用 —— 引擎侧的 runengine.ModelCallSink（本文件指过去）；
//	记忆抽取             —— 抽取用的模型客户端由宿主包了一层，包里那一层交给同一个口；
//	向量化               —— 记忆内核的 Deps.Calls（app/memory.go 里转接）。
//
// 落库是**尽力而为**：写失败只打一条错误日志，**绝不影响调用方**。
// 保留 180 天，每天清一次（PurgeBefore）。

package app

import (
	"context"
	"log"
	"time"

	"github.com/Ykworm/yk-tako-mem/calllog"
	"github.com/Ykworm/yk-tako-mem/memory"
	"gorm.io/gorm"

	"yk-tako-eino/internal/runengine"
	"yk-tako-eino/internal/tenant"
)

// callLogSchema 是 PG 形态的 schema 前缀（tm 第二包 M2：模型调用日志随记忆产品搬进 tm schema，
// doc/109 §9.5；搬迁由 ApplyMemorySchema 里的 MigrateTablesToSchema 一并做）。
// durable（SQLite）用空串 = 裸表名。
const callLogSchema = memorySchema

// CallLogRuntime 是装好的模型调用日志。
type CallLogRuntime struct {
	store  *calllog.Store
	schema string
}

func init() {
	// 模型调用日志那张表。PG 形态带 public 前缀；durable（SQLite）不带前缀。
	runengine.ApplyCallLogSchema = func(db *gorm.DB) error { return calllog.Migrate(db, callLogSchema) }
	runengine.ApplyDurableCallLogSchema = func(db *gorm.DB) error { return calllog.Migrate(db, "") }
}

// ComposeCallLog 装配模型调用日志，并把落库口指给引擎。
//
// durable = true 时用 SQLite 形态（不带 schema 前缀）。
// 返回 nil = 没装配（没有连接）——调用方自己决定要不要起清理循环。
func ComposeCallLog(store *runengine.Store, durable bool) *CallLogRuntime {
	if store == nil {
		return nil
	}
	db := store.Postgres()
	if db == nil {
		return nil
	}
	schema := callLogSchema
	if durable {
		schema = ""
	}
	rt := &CallLogRuntime{store: calllog.New(db, schema), schema: schema}
	// 引擎那一侧（run 的每一次模型调用、记忆抽取）都走这个口。
	runengine.ModelCallSink = rt.Sink
	// 对账右表（doc/112 M4）：本地 model_call_logs 按 key_fp 聚合。SQL 直查——
	// 表在 tm schema（durable 裸表名），schema 知识只在这一层。
	tenant.ModelCallUsageByKeyFP = func(ctx context.Context, tenantID string, keyFPs []string, from, to string) (map[string]tenant.GatewayLocalUsage, error) {
		out := map[string]tenant.GatewayLocalUsage{}
		if len(keyFPs) == 0 {
			return out, nil
		}
		table := "model_call_logs"
		if schema != "" {
			table = schema + ".model_call_logs"
		}
		query := `SELECT key_fp,
			COALESCE(SUM(prompt_tokens),0), COALESCE(SUM(completion_tokens),0),
			COALESCE(SUM(total_tokens),0), COUNT(*)
		  FROM ` + table + `
		  WHERE tenant_id = ? AND key_fp IN ?`
		args := []any{tenantID, keyFPs}
		if from != "" {
			query += ` AND created_at >= ?`
			args = append(args, from)
		}
		if to != "" {
			query += ` AND created_at < ?`
			args = append(args, to)
		}
		query += ` GROUP BY key_fp`
		rows, err := db.WithContext(ctx).Raw(query, args...).Rows()
		if err != nil {
			return nil, err
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			var fp string
			var u tenant.GatewayLocalUsage
			if err := rows.Scan(&fp, &u.Prompt, &u.Completion, &u.Total, &u.Calls); err != nil {
				return nil, err
			}
			out[fp] = u
		}
		return out, rows.Err()
	}
	return rt
}

// Sink 把一行模型调用落库。
//
// 写失败**只打一条日志**：调用方的成败不受影响（这一层是尽力而为的）。
func (r *CallLogRuntime) Sink(ctx context.Context, rec calllog.Record) error {
	if r == nil || r.store == nil {
		return nil
	}
	if err := r.store.Write(ctx, rec); err != nil {
		log.Printf("model call log: 写不进去（不影响这次调用）：%v", err)
		return err
	}
	return nil
}

// Store 返回底下的门面（查询用：第二包的控制台按租户／用户／格汇总）。
func (r *CallLogRuntime) Store() *calllog.Store {
	if r == nil {
		return nil
	}
	return r.store
}

// callRecordFrom 把内核交出来的那一行（memory.ModelCall）翻成落库用的一行（calllog.Record）。
//
// 两边字段一一对应：内核那一侧是「内核向外面要的东西」的口，
// 这一侧是「表的一行」的口。转换只搬字段，不改口径。
func callRecordFrom(c memory.ModelCall) calllog.Record {
	return calllog.Record{
		TenantID:         c.TenantID,
		UserID:           c.UserID,
		Purpose:          c.Purpose,
		Origin:           c.Origin,
		Ref:              c.Ref,
		KeyFP:            c.KeyFP,
		Level:            c.Level,
		RunID:            c.RunID,
		JobID:            c.JobID,
		PromptTokens:     c.PromptTokens,
		CompletionTokens: c.CompletionTokens,
		TotalTokens:      c.TotalTokens,
		DurationMS:       c.DurationMS,
		OK:               c.OK,
		ErrCode:          c.ErrCode,
	}
}

// PurgeInterval 是清理循环的周期（一天一次）。
const PurgeInterval = 24 * time.Hour

// StartPurgeLoop 起每天一次的清理循环（保留 180 天）。
//
// 起法照现有的后台循环（一个 goroutine + 一个 ticker）：进程活着的每一天清一次。
// 多个副本各清各的——删的是同一批过期行，重复删不出错。
func (r *CallLogRuntime) StartPurgeLoop(ctx context.Context) func() {
	if r == nil || r.store == nil {
		return func() {}
	}
	stop := make(chan struct{})
	go func() {
		ticker := time.NewTicker(PurgeInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-stop:
				return
			case <-ticker.C:
				r.purgeOnce(ctx)
			}
		}
	}()
	return func() { close(stop) }
}

// purgeOnce 清一遍过期行。失败只打日志（清理失败不影响业务）。
func (r *CallLogRuntime) purgeOnce(ctx context.Context) {
	cutoff := time.Now().UTC().Add(-calllog.RetentionDays * 24 * time.Hour)
	n, err := r.store.PurgeBefore(ctx, cutoff)
	if err != nil {
		log.Printf("model call log: 清过期行失败：%v", err)
		return
	}
	if n > 0 {
		log.Printf("model call log: 清掉 %d 行早于 %s 的记录", n, cutoff.Format(time.RFC3339))
	}
}
