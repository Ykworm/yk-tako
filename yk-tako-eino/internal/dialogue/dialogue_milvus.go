package dialogue

// 本文件是历史对话向量索引的 Milvus 客户端（doc/84 §5.2）：collection 创建（维度由
// 真实 embedding 探针确定）、幂等 upsert/delete、标量过滤向量检索。
//
// **2026-12-08 迁到新客户端 `github.com/milvus-io/milvus/client/v2`**（用户拍板「有新的就用新的」）：
// 旧 SDK `milvus-sdk-go/v2` 停在 v2.4.2 已 EOL，且与新客户端共享的 `milvus-proto/go-api/v2`
// 全图只能选一个版本——两代 SDK 在同一构建里编译不过（证据 tmp/109-第三包/阶段0-D1共存冲突.md）。
// 行为口径一字未改：collection 形状、HNSW M=16 efConstruction=200、查询 ef=64、
// 冷启动重试、维度不符 = 永久错误。
//
// Zilliz Cloud serverless 的冷启动（P0 实测）会让首批调用偶发超时——重试 2 次内嵌在
// doTransient 里；连续失败按 milvus_unavailable 瞬时分类走退避。
//
// 维度纪律（doc/84 §5.2）：EnsureCollection 用 DescribeCollection 的真实 schema 比对
// 维度，不符 = 永久错误（milvus_dimension_mismatch → 119004，必须显式重建，不混写）。
// 本期固定 embedding 模型，不做模型迁移。

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/milvus-io/milvus/client/v2/column"
	"github.com/milvus-io/milvus/client/v2/entity"
	"github.com/milvus-io/milvus/client/v2/index"
	"github.com/milvus-io/milvus/client/v2/milvusclient"
)

// dialogueVecHit 是向量检索的一条命中（doc/84 §5.5：run_id、距离分数、index_version、
// 脱敏 passage、来源会话与时间元数据；不再逐条回 PG）。
type dialogueVecHit struct {
	RunID string
	Score        float64
	IndexVersion int64
	SessionID string
	Passage      string
	FinishedAt   *time.Time
	IndexedAt    *time.Time
}

// dialogueMilvusRow 是一次 upsert 的一行（doc/84 §5.2 字段词表）。
// 时间列 INT64 存 unix 秒（0 = 无值）；embedding 由调用方填（Milvus 消费者批量生成）。
type dialogueMilvusRow struct {
	RunID string
	SessionID string
	TenantID       string
	UserID         string
	WorkspaceID    string
	Passage        string
	IndexVersion   int64
	EmbeddingModel string
	RunFinishedAt  int64
	IndexedAt      int64
	Embedding      []float32
}

// dialogueMilvusClient 是 Milvus 客户端（单进程一份，绑定一个 collection 与锁定维度）。
type dialogueMilvusClient struct {
	coll string
	dim  int
	cli  *milvusclient.Client
}

// newDialogueMilvusClient 建 gRPC 客户端（懒连接：首轮真实调用才连上；serverless
// 冷启动的偶发超时由各方法的 doTransient 兜）。
func newDialogueMilvusClient(uri, token, db, collection string, useTLS bool, dim int) (*dialogueMilvusClient, error) {
	if uri == "" || collection == "" {
		return nil, fmt.Errorf("milvus 配置不全：uri 或 collection 为空")
	}
	cli, err := milvusclient.New(context.Background(), &milvusclient.ClientConfig{
		Address:       uri,
		APIKey:        token,
		DBName:        db,
		EnableTLSAuth: useTLS,
	})
	if err != nil {
		return nil, &dialogueClientError{Class: dlgErrMilvusUnavailable, Cause: err}
	}
	return &dialogueMilvusClient{coll: collection, dim: dim, cli: cli}, nil
}

// dialogueMilvusSchema 建 collection schema（doc/84 §5.2 字段词表；P0 探针逐字验证过
// 的建法）。passage 16384 同时覆盖「4000 rune ≤ 16384 字节/字符」两种计量口径。
func dialogueMilvusSchema(collection string, dim int) *entity.Schema {
	return entity.NewSchema().WithName(collection).
		WithField(entity.NewField().WithName("run_id").WithDataType(entity.FieldTypeVarChar).WithIsPrimaryKey(true).WithMaxLength(64)).
		WithField(entity.NewField().WithName("session_id").WithDataType(entity.FieldTypeVarChar).WithMaxLength(64)).
		WithField(entity.NewField().WithName("tenant_id").WithDataType(entity.FieldTypeVarChar).WithMaxLength(64)).
		WithField(entity.NewField().WithName("user_id").WithDataType(entity.FieldTypeVarChar).WithMaxLength(64)).
		WithField(entity.NewField().WithName("workspace_id").WithDataType(entity.FieldTypeVarChar).WithMaxLength(64)).
		WithField(entity.NewField().WithName("passage").WithDataType(entity.FieldTypeVarChar).WithMaxLength(16384)).
		WithField(entity.NewField().WithName("index_version").WithDataType(entity.FieldTypeInt64)).
		WithField(entity.NewField().WithName("embedding_model").WithDataType(entity.FieldTypeVarChar).WithMaxLength(256)).
		WithField(entity.NewField().WithName("run_finished_at").WithDataType(entity.FieldTypeInt64)).
		WithField(entity.NewField().WithName("indexed_at").WithDataType(entity.FieldTypeInt64)).
		WithField(entity.NewField().WithName("embedding").WithDataType(entity.FieldTypeFloatVector).WithDim(int64(dim)))
}

// doTransient 给 SDK 调用加两次重试（serverless 冷启动偶发超时，P0 实测 2 次内稳定）。
func doTransient(ctx context.Context, fn func() error) error {
	var err error
	for attempt := 0; attempt < 3; attempt++ {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(time.Duration(attempt) * time.Second):
			}
		}
		err = fn()
		if err == nil {
			return nil
		}
		if strings.Contains(strings.ToLower(err.Error()), "dimension") {
			return &dialogueClientError{Class: dlgErrMilvusDimMismatch, Permanent: true, Cause: err}
		}
	}
	return &dialogueClientError{Class: dlgErrMilvusUnavailable, Cause: err}
}

// dialogueSchemaDim 从 DescribeCollection 的真实 schema 里读 embedding 字段维度
// （SDK 把维度放在 TypeParams["dim"]，DescribeCollection 回的是服务端真实值）。
func dialogueSchemaDim(coll *entity.Collection) (int, bool) {
	if coll == nil || coll.Schema == nil {
		return 0, false
	}
	for _, f := range coll.Schema.Fields {
		if f.Name == "embedding" && f.DataType == entity.FieldTypeFloatVector {
			d, perr := strconv.ParseInt(f.TypeParams["dim"], 10, 64)
			if perr != nil || d <= 0 {
				return 0, false
			}
			return int(d), true
		}
	}
	return 0, false
}

// EnsureCollection 幂等建 collection（doc/84 §5.2）：已存在则用真实 schema 比对维度
// （不符 = 永久错 119004 类）；不存在则按锁定维度建（HNSW COSINE M=16 efConstruction=200）
// 并 load。启动预检调用；进程内后续调用直接返回。
func (c *dialogueMilvusClient) EnsureCollection(ctx context.Context) error {
	if c.dim <= 0 {
		return &dialogueClientError{Class: dlgErrMilvusPermanent, Permanent: true,
			Cause: fmt.Errorf("milvus 客户端未携带锁定维度（embedding 预检未跑？）")}
	}
	has, err := c.cli.HasCollection(ctx, milvusclient.NewHasCollectionOption(c.coll))
	if err != nil {
		return &dialogueClientError{Class: dlgErrMilvusUnavailable, Cause: err}
	}
	if has {
		coll, err := c.cli.DescribeCollection(ctx, milvusclient.NewDescribeCollectionOption(c.coll))
		if err != nil {
			return &dialogueClientError{Class: dlgErrMilvusUnavailable, Cause: err}
		}
		d, ok := dialogueSchemaDim(coll)
		if !ok {
			return &dialogueClientError{Class: dlgErrMilvusPermanent, Permanent: true,
				Cause: fmt.Errorf("collection %s 缺 embedding FLOAT_VECTOR 字段", c.coll)}
		}
		if d != c.dim {
			return &dialogueClientError{Class: dlgErrMilvusDimMismatch, Permanent: true,
				Cause: fmt.Errorf("collection %s 维度 %d ≠ embedding 指纹 %d（模型或维度已变，请重建索引）", c.coll, d, c.dim)}
		}
		return nil
	}
	if err := doTransient(ctx, func() error {
		return c.cli.CreateCollection(ctx, milvusclient.NewCreateCollectionOption(c.coll, dialogueMilvusSchema(c.coll, c.dim)).
			WithIndexOptions(milvusclient.NewCreateIndexOption(c.coll, "embedding", index.NewHNSWIndex(entity.COSINE, 16, 200))))
	}); err != nil {
		return err
	}
	if err := doTransient(ctx, func() error {
		task, lerr := c.cli.LoadCollection(ctx, milvusclient.NewLoadCollectionOption(c.coll))
		if lerr != nil {
			return lerr
		}
		return task.Await(ctx)
	}); err != nil {
		return err
	}
	return nil
}

// milvusTimePtr 把 unix 秒转回 *time.Time（0 = 无值）。
func milvusTimePtr(sec int64) *time.Time {
	if sec <= 0 {
		return nil
	}
	t := time.Unix(sec, 0)
	return &t
}

// Upsert 幂等批量写行（单次调用带全部行；serverless 对批量大小另有服务端上限，
// 调用方批次受 BATCH_SIZE 与 token 上限约束，规模有限）。
func (c *dialogueMilvusClient) Upsert(ctx context.Context, rows []dialogueMilvusRow) error {
	if len(rows) == 0 {
		return nil
	}
	runIDs := make([]string, 0, len(rows))
	sessionIDs := make([]string, 0, len(rows))
	tenantIDs := make([]string, 0, len(rows))
	userIDs := make([]string, 0, len(rows))
	workspaceIDs := make([]string, 0, len(rows))
	passages := make([]string, 0, len(rows))
	indexVersions := make([]int64, 0, len(rows))
	models := make([]string, 0, len(rows))
	finishedAts := make([]int64, 0, len(rows))
	indexedAts := make([]int64, 0, len(rows))
	vecs := make([][]float32, 0, len(rows))
	for _, r := range rows {
		if len(r.Embedding) != c.dim {
			return &dialogueClientError{Class: dlgErrMilvusDimMismatch, Permanent: true,
				Cause: fmt.Errorf("run %s 向量维度 %d ≠ 锁定维度 %d", r.RunID, len(r.Embedding), c.dim)}
		}
		runIDs = append(runIDs, r.RunID)
		sessionIDs = append(sessionIDs, r.SessionID)
		tenantIDs = append(tenantIDs, r.TenantID)
		userIDs = append(userIDs, r.UserID)
		workspaceIDs = append(workspaceIDs, r.WorkspaceID)
		passages = append(passages, r.Passage)
		indexVersions = append(indexVersions, r.IndexVersion)
		models = append(models, r.EmbeddingModel)
		finishedAts = append(finishedAts, r.RunFinishedAt)
		indexedAts = append(indexedAts, r.IndexedAt)
		vecs = append(vecs, r.Embedding)
	}
	cols := []column.Column{
		column.NewColumnVarChar("run_id", runIDs),
		column.NewColumnVarChar("session_id", sessionIDs),
		column.NewColumnVarChar("tenant_id", tenantIDs),
		column.NewColumnVarChar("user_id", userIDs),
		column.NewColumnVarChar("workspace_id", workspaceIDs),
		column.NewColumnVarChar("passage", passages),
		column.NewColumnInt64("index_version", indexVersions),
		column.NewColumnVarChar("embedding_model", models),
		column.NewColumnInt64("run_finished_at", finishedAts),
		column.NewColumnInt64("indexed_at", indexedAts),
		column.NewColumnFloatVector("embedding", c.dim, vecs),
	}
	return doTransient(ctx, func() error {
		_, err := c.cli.Upsert(ctx, milvusclient.NewColumnBasedInsertOption(c.coll, cols...))
		return err
	})
}

// DeleteByRunIDs 按主键删行（run_id VarChar PK）。空列表直接返回。
func (c *dialogueMilvusClient) DeleteByRunIDs(ctx context.Context, runIDs []string) error {
	if len(runIDs) == 0 {
		return nil
	}
	return doTransient(ctx, func() error {
		_, err := c.cli.Delete(ctx, milvusclient.NewDeleteOption(c.coll).WithExpr(dialogueBrowseInExpr(runIDs)))
		return err
	})
}

// GetVector 回读一行已存的向量（move 语义专用：doc/84 §6.3 只更新 workspace_id 元数据、
// 不重新 embedding——用原向量重写行）。行不存在返回 (nil, false, nil)。
func (c *dialogueMilvusClient) GetVector(ctx context.Context, runID string) ([]float32, bool, error) {
	expr := fmt.Sprintf(`run_id == "%s"`, milvusQuoteExpr(runID))
	var rs milvusclient.ResultSet
	if err := doTransient(ctx, func() error {
		var qerr error
		rs, qerr = c.query(ctx, expr, []string{"embedding"}, 0, 0)
		return qerr
	}); err != nil {
		return nil, false, err
	}
	col, ok := rs.GetColumn("embedding").(*column.ColumnFloatVector)
	if !ok || col == nil {
		return nil, false, nil
	}
	data := col.Data()
	if len(data) == 0 {
		return nil, false, nil
	}
	return data[0], true, nil
}

// milvusQuoteExpr 转义标量表达式里的字符串字面量（id 来自内部 ULID，防御性处理）。
func milvusQuoteExpr(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	return strings.ReplaceAll(s, `"`, `\"`)
}

// dialogueMilvusFilter 组标量过滤表达式（doc/84 §5.5：tenant/user/workspace 等值 +
// 活跃代次）。userID 为空 = 不限用户（tenant 级可见）；indexVersion<=0 不过代次
// （仅限诊断用例；召回链永远带指针的真源值）。
func dialogueMilvusFilter(tenantID, workspaceID, userID, sessionID string, indexVersion int64) string {
	parts := []string{
		fmt.Sprintf(`tenant_id == "%s"`, milvusQuoteExpr(tenantID)),
		fmt.Sprintf(`workspace_id == "%s"`, milvusQuoteExpr(workspaceID)),
	}
	if userID != "" {
		parts = append(parts, fmt.Sprintf(`user_id == "%s"`, milvusQuoteExpr(userID)))
	}
	if sessionID != "" {
		parts = append(parts, fmt.Sprintf(`session_id == "%s"`, milvusQuoteExpr(sessionID)))
	}
	if indexVersion > 0 {
		parts = append(parts, fmt.Sprintf(`index_version == %d`, indexVersion))
	}
	return strings.Join(parts, " && ")
}

// dialogueMilvusBrowseScanCap 是浏览模式第一段扫描的行数上限（doc/84 §8.3，长期契约）：
// Milvus Query 没有 ORDER BY，「最近 N 条」的保证范围 = 过滤集前 1000 条——
// 第一段 Query 只取元数据，客户端排序截断；过滤集超过 1000 行时更旧的行不参与排序。
const dialogueMilvusBrowseScanCap = 1000

// dialogueBrowseMetaRow 是浏览第一段（元数据扫描）的一行。
type dialogueBrowseMetaRow struct {
	RunID      string
	FinishedAt int64 // unix 秒，0 = 无值
	IndexedAt  int64
}

// dialogueBrowseSortRows 按 run_finished_at 降序（0 = 无值排最后）、indexed_at 降序排序，
// 截前 topK 行——与 ES 浏览的 sort 语义同尺（doc/84 §8.3：浏览排序 = 对话完成时间倒序）。
func dialogueBrowseSortRows(rows []dialogueBrowseMetaRow, topK int) []dialogueBrowseMetaRow {
	sort.SliceStable(rows, func(i, j int) bool {
		if rows[i].FinishedAt != rows[j].FinishedAt {
			return rows[i].FinishedAt > rows[j].FinishedAt
		}
		return rows[i].IndexedAt > rows[j].IndexedAt
	})
	if len(rows) > topK {
		rows = rows[:topK]
	}
	return rows
}

// dialogueBrowseInExpr 组第二段的主键 in 表达式（run_id 逐项过 milvusQuoteExpr）。
func dialogueBrowseInExpr(runIDs []string) string {
	quoted := make([]string, 0, len(runIDs))
	for _, id := range runIDs {
		quoted = append(quoted, fmt.Sprintf(`"%s"`, milvusQuoteExpr(id)))
	}
	return fmt.Sprintf(`run_id in [%s]`, strings.Join(quoted, ","))
}

// dialogueMilvusQueryFunc 是 Milvus Query 的执行面（两段浏览逻辑的可注入桩，单测打桩不触网）。
// limit<=0 = 不带上限。
type dialogueMilvusQueryFunc func(ctx context.Context, expr string, outputFields []string, limit, offset int) (milvusclient.ResultSet, error)

// query 是真执行面（c.cli.Query 的选项拼装）。
func (c *dialogueMilvusClient) query(ctx context.Context, expr string, outputFields []string, limit, offset int) (milvusclient.ResultSet, error) {
	opt := milvusclient.NewQueryOption(c.coll).WithFilter(expr).WithOutputFields(outputFields...)
	if limit > 0 {
		opt = opt.WithLimit(limit)
	}
	if offset > 0 {
		opt = opt.WithOffset(offset)
	}
	return c.cli.Query(ctx, opt)
}

// varColumnStrings 取 VarChar/String 列的全部值（类型不符回 nil）。
func varColumnStrings(col column.Column) []string {
	switch v := col.(type) {
	case *column.ColumnVarChar:
		return v.Data()
	case *column.ColumnString:
		return v.Data()
	default:
		return nil
	}
}

// int64ColumnValues 取 Int64 列的全部值（类型不符回 nil）。
func int64ColumnValues(col column.Column) []int64 {
	if v, ok := col.(*column.ColumnInt64); ok {
		return v.Data()
	}
	return nil
}

// BrowseLatest 浏览模式检索（空查询诊断用，doc/84 §8.3）：两段 Query（Milvus Query 无
// ORDER BY）。第一段 Query 元数据至多 dialogueMilvusBrowseScanCap 行；第二段按
// 第一段顺序取 passage。Score 一律 0（浏览没有相关性分数）。
func (c *dialogueMilvusClient) BrowseLatest(ctx context.Context, tenantID, workspaceID, userID, sessionID string, indexVersion int64, topK int) ([]dialogueVecHit, error) {
	return browseLatestWith(ctx, c.query,
		dialogueMilvusFilter(tenantID, workspaceID, userID, sessionID, indexVersion), topK)
}

// browseLatestWith 是 BrowseLatest 的两段执行体（Query 执行面可注入，单测打桩不触网）。
// 第一段：Query 元数据（run_id/run_finished_at/indexed_at），扫描上限
// dialogueMilvusBrowseScanCap，doTransient 兜 serverless 冷启动；客户端按
// dialogueBrowseSortRows 排序截前 topK 个 run_id；第一段空集 → 直接返回空集，不发第二段。
// 第二段：`run_id in [...]` 取 passage 等字段（Query in 不保序，用 map 按第一段顺序重组）。
func browseLatestWith(ctx context.Context, query dialogueMilvusQueryFunc, expr string, topK int) ([]dialogueVecHit, error) {
	var rs milvusclient.ResultSet
	if err := doTransient(ctx, func() error {
		var qerr error
		rs, qerr = query(ctx, expr, []string{"run_id", "run_finished_at", "indexed_at"}, dialogueMilvusBrowseScanCap, 0)
		return qerr
	}); err != nil {
		return nil, err
	}
	runIDs1 := varColumnStrings(rs.GetColumn("run_id"))
	fin1 := int64ColumnValues(rs.GetColumn("run_finished_at"))
	idx1 := int64ColumnValues(rs.GetColumn("indexed_at"))
	rows := make([]dialogueBrowseMetaRow, 0, len(runIDs1))
	for i, id := range runIDs1 {
		if id == "" {
			continue
		}
		row := dialogueBrowseMetaRow{RunID: id}
		if i < len(fin1) {
			row.FinishedAt = fin1[i]
		}
		if i < len(idx1) {
			row.IndexedAt = idx1[i]
		}
		rows = append(rows, row)
	}
	rows = dialogueBrowseSortRows(rows, topK)
	if len(rows) == 0 {
		return []dialogueVecHit{}, nil
	}
	runIDs := make([]string, 0, len(rows))
	for _, r := range rows {
		runIDs = append(runIDs, r.RunID)
	}
	var rs2 milvusclient.ResultSet
	if err := doTransient(ctx, func() error {
		var qerr error
		rs2, qerr = query(ctx, dialogueBrowseInExpr(runIDs),
			[]string{"run_id", "session_id", "passage", "run_finished_at", "indexed_at"}, topK, 0)
		return qerr
	}); err != nil {
		return nil, err
	}
	type browseRow struct {
		sessionID  string
		passage    string
		finishedAt int64
		indexedAt  int64
	}
	byRun := make(map[string]browseRow, len(runIDs))
	ids2 := varColumnStrings(rs2.GetColumn("run_id"))
	ses2 := varColumnStrings(rs2.GetColumn("session_id"))
	pas2 := varColumnStrings(rs2.GetColumn("passage"))
	fin2 := int64ColumnValues(rs2.GetColumn("run_finished_at"))
	idx2 := int64ColumnValues(rs2.GetColumn("indexed_at"))
	for i, id := range ids2 {
		if id == "" {
			continue
		}
		var row browseRow
		if i < len(ses2) {
			row.sessionID = ses2[i]
		}
		if i < len(pas2) {
			row.passage = pas2[i]
		}
		if i < len(fin2) {
			row.finishedAt = fin2[i]
		}
		if i < len(idx2) {
			row.indexedAt = idx2[i]
		}
		byRun[id] = row
	}
	hits := make([]dialogueVecHit, 0, len(runIDs))
	for _, id := range runIDs {
		row, ok := byRun[id]
		if !ok {
			// 第二段丢行（不该发生：in 的键集就是第一段的 run_id）——保序跳过，不虚构。
			continue
		}
		hits = append(hits, dialogueVecHit{
			RunID:      id,
			Score:      0,
			SessionID:  row.sessionID,
			Passage:    row.passage,
			FinishedAt: milvusTimePtr(row.finishedAt),
			IndexedAt:  milvusTimePtr(row.indexedAt),
		})
	}
	return hits, nil
}

// Search 向量检索（doc/84 §5.5：COSINE + HNSW 查询 ef=64，Top-10；expr 为标量过滤）。
func (c *dialogueMilvusClient) Search(ctx context.Context, vec []float32, expr string, topK int) ([]dialogueVecHit, error) {
	if len(vec) != c.dim {
		return nil, &dialogueClientError{Class: dlgErrMilvusDimMismatch, Permanent: true,
			Cause: fmt.Errorf("查询向量维度 %d ≠ 锁定维度 %d", len(vec), c.dim)}
	}
	outFields := []string{"run_id", "session_id", "passage", "index_version", "embedding_model", "run_finished_at", "indexed_at"}
	var rs []milvusclient.ResultSet
	if err := doTransient(ctx, func() error {
		var serr error
		rs, serr = c.cli.Search(ctx, milvusclient.NewSearchOption(c.coll, topK, []entity.Vector{entity.FloatVector(vec)}).
			WithANNSField("embedding").
			WithFilter(expr).
			WithOutputFields(outFields...).
			WithSearchParam("ef", "64"))
		return serr
	}); err != nil {
		return nil, err
	}
	hits := make([]dialogueVecHit, 0, topK)
	for _, set := range rs {
		if set.Err != nil {
			return nil, &dialogueClientError{Class: dlgErrMilvusUnavailable, Cause: set.Err}
		}
		ids := varColumnStrings(set.IDs)
		ses := varColumnStrings(set.GetColumn("session_id"))
		pas := varColumnStrings(set.GetColumn("passage"))
		vers := int64ColumnValues(set.GetColumn("index_version"))
		fin := int64ColumnValues(set.GetColumn("run_finished_at"))
		idx := int64ColumnValues(set.GetColumn("indexed_at"))
		for i, id := range ids {
			hit := dialogueVecHit{RunID: id}
			if i < len(set.Scores) {
				hit.Score = float64(set.Scores[i])
			}
			if i < len(ses) {
				hit.SessionID = ses[i]
			}
			if i < len(pas) {
				hit.Passage = pas[i]
			}
			if i < len(vers) {
				hit.IndexVersion = vers[i]
			}
			if i < len(fin) {
				hit.FinishedAt = milvusTimePtr(fin[i])
			}
			if i < len(idx) {
				hit.IndexedAt = milvusTimePtr(idx[i])
			}
			hits = append(hits, hit)
		}
	}
	return hits, nil
}

// Dim 返回锁定维度（启动预检探针写入；status 诊断端点报给操作员）。
func (c *dialogueMilvusClient) Dim() int { return c.dim }

// Healthy 向量臂健康探测（status 诊断端点用，doc/84 §6.3）：collection 可查即健康。
// CountDocs 对缺失 collection / 连接失败都报错——这里不虚构健康状态。
func (c *dialogueMilvusClient) Healthy(ctx context.Context) error {
	_, err := c.CountDocs(ctx)
	return err
}

// Flush 触发一次同步 flush（重建校验计数前用，让 row_count 尽量收敛）。
// 共享实例上它是幂等维护操作，只影响本 collection。
func (c *dialogueMilvusClient) Flush(ctx context.Context) error {
	return doTransient(ctx, func() error {
		task, err := c.cli.Flush(ctx, milvusclient.NewFlushOption(c.coll))
		if err != nil {
			return err
		}
		return task.Await(ctx)
	})
}

// CountDocs 计数当前 collection 行数（GetCollectionStats 的 row_count）。
// collection 不在时报错（与 ES 不同：Milvus 消费者写入路径没有建 collection 的自愈，
// 缺 collection 必须人工/重启预检介入，对账跳过该臂而不是当 0 处理）。
func (c *dialogueMilvusClient) CountDocs(ctx context.Context) (int64, error) {
	var stats map[string]string
	if err := doTransient(ctx, func() error {
		var err error
		stats, err = c.cli.GetCollectionStats(ctx, milvusclient.NewGetCollectionStatsOption(c.coll))
		return err
	}); err != nil {
		return 0, err
	}
	raw, ok := stats["row_count"]
	if !ok {
		return 0, &dialogueClientError{Class: dlgErrMilvusPermanent, Permanent: true,
			Cause: fmt.Errorf("collection %s 统计缺 row_count", c.coll)}
	}
	n, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		return 0, &dialogueClientError{Class: dlgErrMilvusPermanent, Permanent: true,
			Cause: fmt.Errorf("collection %s row_count=%q 解析失败: %w", c.coll, raw, err)}
	}
	return n, nil
}

// ListAllRunIDs 枚举当前 collection 全部 run_id（对账用：Query 全量 + offset/limit
// 分页；不按 index_version 过滤——旧版本残留行按缺失/孤儿自然收敛）。
// collection 不在时 Query 报错（milvus_unavailable），由调用方跳过本臂。
func (c *dialogueMilvusClient) ListAllRunIDs(ctx context.Context, maxRuns int) (map[string]bool, bool, error) {
	const page = dialogueReconcileListPage
	out := make(map[string]bool)
	for offset := 0; ; offset += page {
		var rs milvusclient.ResultSet
		if err := doTransient(ctx, func() error {
			var qerr error
			rs, qerr = c.query(ctx, "index_version >= 0", []string{"run_id"}, page, offset)
			return qerr
		}); err != nil {
			return nil, false, err
		}
		ids := varColumnStrings(rs.GetColumn("run_id"))
		n := 0
		for _, id := range ids {
			if id != "" {
				out[id] = true
				n++
			}
		}
		if n < page || len(out) >= maxRuns {
			break
		}
	}
	return out, len(out) >= maxRuns, nil
}

// Close 收连接。
func (c *dialogueMilvusClient) Close() {
	if c != nil && c.cli != nil {
		_ = c.cli.Close(context.Background())
	}
}