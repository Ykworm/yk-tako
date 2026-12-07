package runengine

// 本文件：记忆**向量召回**的实验实现（tmp/记忆向量召回实验/施工包.md）。
//
// 定位：一次**可证伪的实测**，不是产品化落地。回答的唯一问题是——
// 「英文终问能不能命中中文记忆条目」（LongMemEval 129d1232）。
//
// 三件事：
//   - 写入：batch 写完 memory_items 行后算 embedding，落**侧表** memory_vec_exp；
//   - 读出：RecallMemoryItems 里加一路向量候选（vector 档只走向量；hybrid 档两路 RRF 合并）；
//   - 观测：向量命中日志（序号、相似度、id、content 摘要）。
//
// 真源仍是 memory_items 行——向量只是**附属数据**，不是新的真源。
// 侧表按 id 与真源行对齐（memory_vec_exp.item_id = memory_items.id）。
//
// 默认档位 off：这时**一行向量代码都不执行**，召回输出与今天逐字节一致。

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"gorm.io/gorm"
)

const (
	// memoryVectorTable 是侧表名（与 memory_items.id 对齐）。
	memoryVectorTable = "memory_vec_exp"
	// memoryVectorDim 是向量维度（写死：qwen3.7-text-embedding 实测 1024 维，doc/84 §5.1／§6.2）。
	memoryVectorDim = 1024
	// memoryVectorRRFConst 是 RRF 常数（doc/109 §9.4）。
	memoryVectorRRFConst = 60
	// memoryVectorTopK 是向量路的候选上限（doc/109 §9.4：向量路取前 50）。
	memoryVectorTopK = 50
	// memoryVectorDefaultThreshold 是余弦相似度阈值默认值（doc/109 §9.4）。
	memoryVectorDefaultThreshold = 0.1
)

// 召回档位。
const (
	// memoryVectorModeOff = 今天的行为（只打 BM25），逐字节一致。
	memoryVectorModeOff = "off"
	// memoryVectorModeVector = 只走向量路。
	memoryVectorModeVector = "vector"
	// memoryVectorModeHybrid = 向量与词面两路并集，按名次合并（RRF）。
	memoryVectorModeHybrid = "hybrid"
)

// embed 输入口径（判红时的分叉点：embed 哪段文本）。
const (
	// memoryVectorEmbedContent = 只 embed content（抽取后的中文摘要）。
	memoryVectorEmbedContent = "content"
	// memoryVectorEmbedContentQuote = content ＋ quote 拼接（补上英文原话里的数字信息）。
	memoryVectorEmbedContentQuote = "content+quote"
)

// MemoryVectorConfig 是向量召回的运行配置（凭据只从环境读，不进日志）。
type MemoryVectorConfig struct {
	// Enabled 是总开关（TAKO_MEMORY_VECTOR=on 才开）。
	Enabled bool
	// Mode 是档位（off|vector|hybrid）。
	Mode string
	// BaseURL / APIKey / Model 是 embedding 端点（OpenAI 兼容 /embeddings）。
	BaseURL string
	APIKey  string
	Model   string
	// Dim 是向量维度（写死 1024）。
	Dim int
	// Threshold 是余弦相似度阈值（默认 0.1）。
	Threshold float64
	// EmbedText 是 embed 输入口径（content|content+quote）。
	EmbedText string
	// Timeout 是 embedding 请求超时。
	Timeout time.Duration
}

// EffectiveMode 返回**生效**档位：总开关关、或档位不是 vector/hybrid 时一律 off。
//
// 口径（施工包 §4）：`TAKO_MEMORY_VECTOR=on` ＋ `TAKO_MEMORY_VECTOR_MODE=vector|hybrid`
// 两个都设才生效；任一没设 = off = 今天的字节完全一致。
// 漏配一个档位变量就把召回行为改掉，这种半状态不能留。
func (c MemoryVectorConfig) EffectiveMode() string {
	if !c.Enabled {
		return memoryVectorModeOff
	}
	switch c.Mode {
	case memoryVectorModeVector, memoryVectorModeHybrid:
		return c.Mode
	default:
		return memoryVectorModeOff
	}
}

// ParseMemoryVectorConfig 从环境读向量召回配置（getenv 可注入，单测用）。
//
// 环境变量：
//
//	TAKO_MEMORY_VECTOR            字面 "on" 才开（默认关）。
//	TAKO_MEMORY_VECTOR_MODE       off|vector|hybrid（未设 = off）。
//	TAKO_MEMORY_VECTOR_EMBED_TEXT content（默认）|content+quote。
//	TAKO_MEMORY_VECTOR_THRESHOLD  余弦相似度阈值（默认 0.1）。
//
// 维度写死 1024（不读环境变量）：换模型＝加表＋补算＋切换（doc/109 §9.3）。
func ParseMemoryVectorConfig(getenv func(string) string) (MemoryVectorConfig, error) {
	if getenv == nil {
		getenv = os.Getenv
	}
	cfg := MemoryVectorConfig{
		Mode:      memoryVectorModeOff,
		Dim:       memoryVectorDim,
		Threshold: memoryVectorDefaultThreshold,
		EmbedText: memoryVectorEmbedContent,
		Timeout:   memoryEmbeddingTimeout,
	}
	cfg.Enabled = strings.EqualFold(strings.TrimSpace(getenv("TAKO_MEMORY_VECTOR")), "on")

	mode := strings.ToLower(strings.TrimSpace(getenv("TAKO_MEMORY_VECTOR_MODE")))
	switch mode {
	case "":
		cfg.Mode = memoryVectorModeOff
	case memoryVectorModeOff, memoryVectorModeVector, memoryVectorModeHybrid:
		cfg.Mode = mode
	default:
		return cfg, fmt.Errorf("TAKO_MEMORY_VECTOR_MODE=%q 不是 off|vector|hybrid", mode)
	}

	embedText := strings.ToLower(strings.TrimSpace(getenv("TAKO_MEMORY_VECTOR_EMBED_TEXT")))
	switch embedText {
	case "":
		cfg.EmbedText = memoryVectorEmbedContent
	case memoryVectorEmbedContent, memoryVectorEmbedContentQuote:
		cfg.EmbedText = embedText
	default:
		return cfg, fmt.Errorf("TAKO_MEMORY_VECTOR_EMBED_TEXT=%q 不是 content|content+quote", embedText)
	}

	if raw := strings.TrimSpace(getenv("TAKO_MEMORY_VECTOR_THRESHOLD")); raw != "" {
		t, err := strconv.ParseFloat(raw, 64)
		if err != nil {
			return cfg, fmt.Errorf("TAKO_MEMORY_VECTOR_THRESHOLD=%q 不是合法浮点数", raw)
		}
		cfg.Threshold = t
	}

	cfg.BaseURL = strings.TrimRight(strings.TrimSpace(getenv("TAKO_DIALOGUE_EMBEDDING_BASE_URL")), "/")
	cfg.APIKey = strings.TrimSpace(getenv("TAKO_DIALOGUE_EMBEDDING_API_KEY"))
	cfg.Model = strings.TrimSpace(getenv("TAKO_DIALOGUE_EMBEDDING_MODEL"))
	return cfg, nil
}

// MemoryVectorRuntime 是向量召回的运行期装配（配置 ＋ embedding 客户端）。
type MemoryVectorRuntime struct {
	cfg MemoryVectorConfig
	emb *memoryEmbedder
}

// NewMemoryVectorRuntime 造向量召回运行时。生效档位是 off 时返回 (nil, nil)——
// 不建客户端、不发请求、不碰侧表。
func NewMemoryVectorRuntime(cfg MemoryVectorConfig) (*MemoryVectorRuntime, error) {
	if cfg.EffectiveMode() == memoryVectorModeOff {
		return nil, nil
	}
	if strings.TrimSpace(cfg.BaseURL) == "" {
		return nil, errors.New("向量召回需要 TAKO_DIALOGUE_EMBEDDING_BASE_URL")
	}
	if strings.TrimSpace(cfg.Model) == "" {
		return nil, errors.New("向量召回需要 TAKO_DIALOGUE_EMBEDDING_MODEL")
	}
	if cfg.Dim <= 0 {
		cfg.Dim = memoryVectorDim
	}
	if cfg.Threshold <= 0 {
		cfg.Threshold = memoryVectorDefaultThreshold
	}
	if cfg.EmbedText == "" {
		cfg.EmbedText = memoryVectorEmbedContent
	}
	return &MemoryVectorRuntime{cfg: cfg, emb: newMemoryEmbedder(cfg)}, nil
}

// Config 返回运行配置（只读快照）。
func (rt *MemoryVectorRuntime) Config() MemoryVectorConfig { return rt.cfg }

// SetMemoryVectorRuntime 注入向量召回运行时（启动装配期调一次；nil = 关）。
func (s *Store) SetMemoryVectorRuntime(rt *MemoryVectorRuntime) {
	s.memoryVec = rt
}

// memoryVectorMode 返回本进程生效的向量召回档位（off 时不做任何向量事）。
func (s *Store) memoryVectorMode() string {
	if s.memoryVec == nil {
		return memoryVectorModeOff
	}
	return s.memoryVec.cfg.EffectiveMode()
}

// memoryVectorTableDDL 是侧表与 HNSW 索引的建表语句（**建表同一步建索引**——doc/109 §9.3）。
//
// 维度写死在表定义里（vector(1024)）：换模型＝加表＋补算＋切换，不在原表上混写。
func memoryVectorTableDDL(dim int) []string {
	if dim <= 0 {
		dim = memoryVectorDim
	}
	return []string{
		`CREATE EXTENSION IF NOT EXISTS vector`,
		fmt.Sprintf(`CREATE TABLE IF NOT EXISTS %s (
	item_id   text PRIMARY KEY,
	embedding vector(%d)
)`, memoryVectorTable, dim),
		fmt.Sprintf(`CREATE INDEX IF NOT EXISTS %s_hnsw ON %s USING hnsw (embedding vector_cosine_ops)`,
			memoryVectorTable, memoryVectorTable),
	}
}

// EnsureMemoryVectorIndex 建侧表与 HNSW 索引（生效档位是 off 时什么都不做）。
func (s *Store) EnsureMemoryVectorIndex(ctx context.Context) error {
	if s.memoryVectorMode() == memoryVectorModeOff {
		return nil
	}
	return withStartupDDLLock(s.db.WithContext(ctx), func(db *gorm.DB) error {
		for _, ddl := range memoryVectorTableDDL(s.memoryVec.cfg.Dim) {
			if err := db.Exec(ddl).Error; err != nil {
				return err
			}
		}
		return nil
	})
}

// ── 写入侧 ────────────────────────────────────────────────────────────────────

// memoryVectorSource 是要算向量的一条记忆行（内容 ＋ 原话）。
type memoryVectorSource struct {
	ID      string
	Content string
	Quote   string
}

// memoryEmbedText 决定「**哪段文本进 embedding**」（判红时的关键分叉之一）。
//
// 默认只 embed content（抽取后的中文摘要）；口径 content+quote 时拼上 quote
// （英文原话——数字信息常只在原话里，中文摘要可能把金额说圆了）。
func memoryEmbedText(cfg MemoryVectorConfig, content, quote string) string {
	content = strings.TrimSpace(content)
	quote = strings.TrimSpace(quote)
	if cfg.EmbedText == memoryVectorEmbedContentQuote {
		switch {
		case quote == "":
			return content
		case content == "":
			return quote
		default:
			return content + "\n" + quote
		}
	}
	return content
}

// memoryVectorSources 按 id 取记忆行（内容 ＋ 原话）。
func (s *Store) memoryVectorSources(ctx context.Context, ids []string) ([]memoryVectorSource, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",")
	args := make([]any, 0, len(ids))
	for _, id := range ids {
		args = append(args, id)
	}
	var rows []memoryVectorSource
	err := s.db.WithContext(ctx).Raw(
		`SELECT id, content, quote FROM memory_items WHERE id IN (`+placeholders+`)`, args...).
		Scan(&rows).Error
	if err != nil {
		return nil, err
	}
	return rows, nil
}

// writeMemoryVectors 给刚写好的记忆行补向量（落侧表）。
//
// **失败不阻塞写入**（施工包 §4「写入点」行）：embedding 失败或写侧表失败都只记日志——
// 该行向量留空，召回时 JOIN 不到就自然被跳过（不会把一行记忆藏起来）。
//
// 顺序：**先算向量（外部 HTTP，不在事务里）→ 再写侧表**。
func (s *Store) writeMemoryVectors(ctx context.Context, ids []string) {
	rt := s.memoryVec
	if rt == nil || len(ids) == 0 {
		return
	}
	srcs, err := s.memoryVectorSources(ctx, ids)
	if err != nil {
		log.Printf("memory vector write: 取源行失败（不阻塞写入，%d 行向量留空）: %v", len(ids), err)
		return
	}
	if len(srcs) == 0 {
		return
	}
	texts := make([]string, 0, len(srcs))
	for _, src := range srcs {
		texts = append(texts, memoryEmbedText(rt.cfg, src.Content, src.Quote))
	}
	vecs, err := rt.embedChunked(ctx, texts)
	if err != nil {
		log.Printf("memory vector write: embedding 失败（不阻塞写入，%d 行向量留空）: %v", len(srcs), err)
		return
	}
	written := 0
	for i, src := range srcs {
		if err := s.upsertMemoryVector(ctx, src.ID, vecs[i]); err != nil {
			log.Printf("memory vector write: 写侧表失败 id=%s（不阻塞写入）: %v", src.ID, err)
			continue
		}
		written++
	}
	log.Printf("memory vector write: items=%d vectors=%d dim=%d model=%s embedText=%s",
		len(srcs), written, rt.cfg.Dim, rt.cfg.Model, rt.cfg.EmbedText)
}

// upsertMemoryVector 写一行向量（id 已有则覆盖）。
func (s *Store) upsertMemoryVector(ctx context.Context, id string, vec []float32) error {
	if strings.TrimSpace(id) == "" {
		return errors.New("空 id")
	}
	if len(vec) == 0 {
		return errors.New("空向量")
	}
	return s.db.WithContext(ctx).Exec(
		`INSERT INTO `+memoryVectorTable+` (item_id, embedding) VALUES (?, ?::vector)
		 ON CONFLICT (item_id) DO UPDATE SET embedding = EXCLUDED.embedding`,
		id, formatVectorLiteral(vec)).Error
}

// pruneMemoryVectors 清掉「真源表里已没有对应行」的向量行（孤儿）。
//
// 真源是 memory_items 行——真源行没了，向量就是孤儿。口径按**行是否还在真源表**判，
// 不按当前召回档位分叉：档位从 vector 切回 off 时，遗留的向量行也该被清掉。
//
// 侧表不存在（向量召回没开过）＝什么都不用做，不报错。
// 规模说明：这条是全表扫（实验侧表，量级小）；正式形态要按索引空间分别清理（doc/109 第一包）。
func (s *Store) pruneMemoryVectors(ctx context.Context, tx *gorm.DB) error {
	var exists int
	if err := tx.WithContext(ctx).Raw(
		`SELECT count(*) FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
		  WHERE c.relname = ? AND n.nspname = current_schema()`, memoryVectorTable).
		Scan(&exists).Error; err != nil {
		return err
	}
	if exists == 0 {
		return nil
	}
	return tx.WithContext(ctx).Exec(
		`DELETE FROM `+memoryVectorTable+` v
		  WHERE NOT EXISTS (SELECT 1 FROM memory_items m WHERE m.id = v.item_id)`).Error
}

// formatVectorLiteral 把 float32 切片转成 pgvector 的文本输入（"[0.1,0.2]"）。
func formatVectorLiteral(vec []float32) string {
	parts := make([]string, len(vec))
	for i, v := range vec {
		parts[i] = strconv.FormatFloat(float64(v), 'g', -1, 32)
	}
	return "[" + strings.Join(parts, ",") + "]"
}

// ── 读出侧 ────────────────────────────────────────────────────────────────────

// memoryVectorRow 是一条向量候选（与真源行对齐）。
type memoryVectorRow struct {
	ID        string
	Content   string
	CreatedAt time.Time
	// FactAt 是事实时间：COALESCE(evidence_at, valid_from, created_at)——与 BM25 路同源。
	FactAt    time.Time
	Distance  float64
	Similarity float64
}

// vectorMemoryRows 取向量候选：JOIN memory_items 套用与 BM25 路**同一套**可见性谓词
//（tenant / scope+user_id+workspace / state=active / expires_at）。
//
// 相似度 = 1 - 余弦距离（pgvector 的 <=> 是 cosine distance）。
// 只靠 item_id 把行端出来就是跨租户泄露——所以必须 JOIN 回真源表并套谓词。
func (s *Store) vectorMemoryRows(ctx context.Context, qvec []float32, limit int, threshold float64) ([]memoryVectorRow, error) {
	if len(qvec) == 0 {
		return nil, errors.New("查询向量为空")
	}
	if limit <= 0 {
		limit = memoryVectorTopK
	}
	tenantID, userID, workspaceID := s.memoryRecallIdentity(ctx)
	lit := formatVectorLiteral(qvec)
	var rows []memoryVectorRow
	err := s.db.WithContext(ctx).Raw(`
SELECT m.id, m.content, m.created_at,
       COALESCE(m.evidence_at, m.valid_from, m.created_at) AS fact_at,
       (v.embedding <=> ?::vector) AS distance
  FROM `+memoryVectorTable+` v
  JOIN memory_items m ON m.id = v.item_id
 WHERE m.layer = 'recall'
   AND `+memoryRecallVisibilitySQL+`
   AND (m.expires_at IS NULL OR m.expires_at > now())
   AND m.state = 'active'
   AND (1 - (v.embedding <=> ?::vector)) >= ?
 ORDER BY distance ASC, m.created_at DESC, m.id DESC
 LIMIT ?`, lit, tenantID, userID, userID, workspaceID, lit, threshold, limit).Scan(&rows).Error
	if err != nil {
		return nil, err
	}
	for i := range rows {
		rows[i].Similarity = 1 - rows[i].Distance
	}
	return rows, nil
}

// recallVectorRows 走向量路：embed 整条 query（**与 BM25 路同一个串**——不改写不截断）
// → 向量候选 → 命中日志（序号、相似度、id、content 摘要）。
func (s *Store) recallVectorRows(ctx context.Context, query string) ([]memoryVectorRow, error) {
	rt := s.memoryVec
	if rt == nil {
		return nil, errors.New("向量召回运行时未装配")
	}
	vecs, err := rt.emb.EmbedBatch(ctx, []string{query})
	if err != nil {
		return nil, err
	}
	if len(vecs) != 1 || len(vecs[0]) == 0 {
		return nil, errors.New("查询向量为空")
	}
	rows, err := s.vectorMemoryRows(ctx, vecs[0], memoryVectorTopK, rt.cfg.Threshold)
	if err != nil {
		return nil, err
	}
	q := strings.TrimSpace(query)
	if len(q) > 160 {
		q = q[:160] + "…"
	}
	log.Printf("memory recall vector query=%q candidates=%d (threshold=%.4f model=%s dim=%d embedText=%s)",
		q, len(rows), rt.cfg.Threshold, rt.cfg.Model, len(vecs[0]), rt.cfg.EmbedText)
	for i, r := range rows {
		log.Printf("memory recall vector[%d] sim=%.4f dist=%.4f id=%s content=%q",
			i, r.Similarity, r.Distance, r.ID, truncateForRecallLog(r.Content, 240))
	}
	return rows, nil
}

// rrfMerge 把两路候选取并集、按名次合并（RRF，常数 60、两路等权）。
//
// doc/109 §9.4 整句：「检索候选取向量与词面两路并集，按名次合并（RRF）」。
// 同分时按提交时间倒序、id 倒序兜底（与 BM25 路的排序口径一致，保证结果可复现）。
func rrfMerge(bm25 []memoryBM25Row, vec []memoryVectorRow) ([]MemoryCandidate, []float64) {
	type entry struct {
		content   string
		createdAt time.Time
		factAt    time.Time
		score     float64
	}
	entries := map[string]*entry{}
	var order []string
	add := func(id, content string, createdAt time.Time, factAt time.Time, rank int) {
		e, ok := entries[id]
		if !ok {
			e = &entry{content: content, createdAt: createdAt, factAt: factAt}
			entries[id] = e
			order = append(order, id)
		}
		e.score += 1.0 / float64(memoryVectorRRFConst+rank)
	}
	for i, r := range bm25 {
		add(r.ID, r.Content, r.CreatedAt, r.FactAt, i+1)
	}
	for i, r := range vec {
		add(r.ID, r.Content, r.CreatedAt, r.FactAt, i+1)
	}
	sort.SliceStable(order, func(a, b int) bool {
		ea, eb := entries[order[a]], entries[order[b]]
		if ea.score != eb.score {
			return ea.score > eb.score
		}
		if !ea.createdAt.Equal(eb.createdAt) {
			return ea.createdAt.After(eb.createdAt)
		}
		return order[a] > order[b]
	})
	out := make([]MemoryCandidate, 0, len(order))
	scores := make([]float64, 0, len(order))
	for _, id := range order {
		e := entries[id]
		out = append(out, MemoryCandidate{ID: id, Content: e.content, CreatedAt: e.createdAt, FactAt: e.factAt})
		scores = append(scores, e.score)
	}
	return out, scores
}
