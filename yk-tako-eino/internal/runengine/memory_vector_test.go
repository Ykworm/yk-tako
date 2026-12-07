package runengine

// 记忆向量召回（实验档位）的**纯函数**单测。
//
// 覆盖范围：配置解析、档位判定、运行时构造、embed 输入口径、向量字面量格式、
// RRF 合并、建表 DDL。**不打网络、不连 PG、不打模型**——需要外部依赖的路径
// （真调 embedding 端点、pgvector 侧表的写入与检索）不在这里造：
// 真调端点的证据在 tmp/记忆向量召回实验/ 的活体日志里，PG 侧的字节由
// 活体验收钉——单测跑不起来比没有更糟。

import (
	"strings"
	"testing"
	"time"
)

// vecEnv 造一个「查表式」的环境读取函数（配置解析的入参可注入）。
func vecEnv(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

// TestParseMemoryVectorConfigDefaults：什么都不设时全部落默认值——
// 关（Enabled=false）、档位 off、embed 只用 content、阈值 0.1、维度 1024。
func TestParseMemoryVectorConfigDefaults(t *testing.T) {
	cfg, err := ParseMemoryVectorConfig(vecEnv(map[string]string{}))
	if err != nil {
		t.Fatalf("ParseMemoryVectorConfig: %v", err)
	}
	if cfg.Enabled {
		t.Errorf("Enabled = true, want false（默认关：召回字节与今天一致）")
	}
	if cfg.Mode != memoryVectorModeOff {
		t.Errorf("Mode = %q, want %q", cfg.Mode, memoryVectorModeOff)
	}
	if cfg.EmbedText != memoryVectorEmbedContent {
		t.Errorf("EmbedText = %q, want %q", cfg.EmbedText, memoryVectorEmbedContent)
	}
	if cfg.Threshold != memoryVectorDefaultThreshold {
		t.Errorf("Threshold = %v, want %v", cfg.Threshold, memoryVectorDefaultThreshold)
	}
	if cfg.Dim != 1024 {
		t.Errorf("Dim = %d, want 1024（维度写死，不读环境变量）", cfg.Dim)
	}
}

// TestParseMemoryVectorConfigEnabled：总开关只有字面 on 才开（大小写不敏感）。
func TestParseMemoryVectorConfigEnabled(t *testing.T) {
	cases := []struct {
		raw  string
		want bool
	}{
		{"on", true},
		{"ON", true},
		{"On", true},
		{" on ", true},
		{"off", false},
		{"", false},
		{"1", false},
		{"true", false},
	}
	for _, c := range cases {
		cfg, err := ParseMemoryVectorConfig(vecEnv(map[string]string{"TAKO_MEMORY_VECTOR": c.raw}))
		if err != nil {
			t.Fatalf("TAKO_MEMORY_VECTOR=%q: %v", c.raw, err)
		}
		if cfg.Enabled != c.want {
			t.Errorf("TAKO_MEMORY_VECTOR=%q → Enabled=%v, want %v", c.raw, cfg.Enabled, c.want)
		}
	}
}

// TestParseMemoryVectorConfigMode：档位只收 off|vector|hybrid；非法值启动即报错
// （「以为切了档位、其实没切」这种半状态不能活到线上）。
func TestParseMemoryVectorConfigMode(t *testing.T) {
	for _, raw := range []string{"off", "vector", "hybrid", "VECTOR", " hybrid "} {
		cfg, err := ParseMemoryVectorConfig(vecEnv(map[string]string{"TAKO_MEMORY_VECTOR_MODE": raw}))
		if err != nil {
			t.Fatalf("TAKO_MEMORY_VECTOR_MODE=%q: %v", raw, err)
		}
		want := strings.ToLower(strings.TrimSpace(raw))
		if cfg.Mode != want {
			t.Errorf("TAKO_MEMORY_VECTOR_MODE=%q → Mode=%q, want %q", raw, cfg.Mode, want)
		}
	}
	for _, raw := range []string{"vec", "bm25", "true", "1"} {
		if _, err := ParseMemoryVectorConfig(vecEnv(map[string]string{"TAKO_MEMORY_VECTOR_MODE": raw})); err == nil {
			t.Errorf("TAKO_MEMORY_VECTOR_MODE=%q 应当报错（非法档位）", raw)
		}
	}
}

// TestParseMemoryVectorConfigEmbedText：embed 输入口径只收 content|content+quote。
func TestParseMemoryVectorConfigEmbedText(t *testing.T) {
	for _, raw := range []string{"content", "content+quote", "CONTENT+QUOTE"} {
		cfg, err := ParseMemoryVectorConfig(vecEnv(map[string]string{"TAKO_MEMORY_VECTOR_EMBED_TEXT": raw}))
		if err != nil {
			t.Fatalf("TAKO_MEMORY_VECTOR_EMBED_TEXT=%q: %v", raw, err)
		}
		want := strings.ToLower(strings.TrimSpace(raw))
		if cfg.EmbedText != want {
			t.Errorf("TAKO_MEMORY_VECTOR_EMBED_TEXT=%q → EmbedText=%q, want %q", raw, cfg.EmbedText, want)
		}
	}
	for _, raw := range []string{"quote", "both", "content+quotes"} {
		if _, err := ParseMemoryVectorConfig(vecEnv(map[string]string{"TAKO_MEMORY_VECTOR_EMBED_TEXT": raw})); err == nil {
			t.Errorf("TAKO_MEMORY_VECTOR_EMBED_TEXT=%q 应当报错（非法口径）", raw)
		}
	}
}

// TestParseMemoryVectorConfigThreshold：阈值是浮点数，解析不了就报错。
func TestParseMemoryVectorConfigThreshold(t *testing.T) {
	cfg, err := ParseMemoryVectorConfig(vecEnv(map[string]string{"TAKO_MEMORY_VECTOR_THRESHOLD": "0.35"}))
	if err != nil {
		t.Fatalf("THRESHOLD=0.35: %v", err)
	}
	if cfg.Threshold != 0.35 {
		t.Errorf("Threshold = %v, want 0.35", cfg.Threshold)
	}
	for _, raw := range []string{"abc", "0.1.2", "低"} {
		if _, err := ParseMemoryVectorConfig(vecEnv(map[string]string{"TAKO_MEMORY_VECTOR_THRESHOLD": raw})); err == nil {
			t.Errorf("TAKO_MEMORY_VECTOR_THRESHOLD=%q 应当报错（不是合法浮点数）", raw)
		}
	}
}

// TestParseMemoryVectorConfigEmbeddingEndpoint：embedding 端点从对话线那三个变量读，
// BaseURL 的尾斜杠要去掉（客户端自己拼 /embeddings）。
func TestParseMemoryVectorConfigEmbeddingEndpoint(t *testing.T) {
	cfg, err := ParseMemoryVectorConfig(vecEnv(map[string]string{
		"TAKO_DIALOGUE_EMBEDDING_BASE_URL": "https://example.invalid/v1/",
		"TAKO_DIALOGUE_EMBEDDING_API_KEY":  "sk-test",
		"TAKO_DIALOGUE_EMBEDDING_MODEL":    "qwen3.7-text-embedding",
	}))
	if err != nil {
		t.Fatalf("ParseMemoryVectorConfig: %v", err)
	}
	if cfg.BaseURL != "https://example.invalid/v1" {
		t.Errorf("BaseURL = %q, want 去掉尾斜杠", cfg.BaseURL)
	}
	if cfg.APIKey != "sk-test" {
		t.Errorf("APIKey = %q, want sk-test", cfg.APIKey)
	}
	if cfg.Model != "qwen3.7-text-embedding" {
		t.Errorf("Model = %q", cfg.Model)
	}
}

// TestMemoryVectorConfigEffectiveMode：半状态不能变成生效。
// 总开关关 → 无论档位写什么都 off；总开关开 → 只认 vector/hybrid；
// 档位是 off 或空 → 仍然 off（漏配一个档位变量就把召回行为改掉，这种半状态不能留）。
func TestMemoryVectorConfigEffectiveMode(t *testing.T) {
	cases := []struct {
		name    string
		enabled bool
		mode    string
		want    string
	}{
		{"开关关＋档位 vector", false, memoryVectorModeVector, memoryVectorModeOff},
		{"开关关＋档位 hybrid", false, memoryVectorModeHybrid, memoryVectorModeOff},
		{"开关关＋档位乱写", false, "vec", memoryVectorModeOff},
		{"开关开＋档位 vector", true, memoryVectorModeVector, memoryVectorModeVector},
		{"开关开＋档位 hybrid", true, memoryVectorModeHybrid, memoryVectorModeHybrid},
		{"开关开＋档位 off", true, memoryVectorModeOff, memoryVectorModeOff},
		{"开关开＋档位空", true, "", memoryVectorModeOff},
		{"开关开＋档位乱写", true, "vec", memoryVectorModeOff},
	}
	for _, c := range cases {
		cfg := MemoryVectorConfig{Enabled: c.enabled, Mode: c.mode}
		if got := cfg.EffectiveMode(); got != c.want {
			t.Errorf("%s：EffectiveMode() = %q, want %q", c.name, got, c.want)
		}
	}
}

// TestNewMemoryVectorRuntimeOff：生效档位是 off 时返回 (nil, nil)——
// 不建客户端、不发请求、不碰侧表。这里把 BaseURL 指到不可达地址：
// 若它去连了地址就会出错，返回 nil 说明连都没连。
func TestNewMemoryVectorRuntimeOff(t *testing.T) {
	cfg := MemoryVectorConfig{
		Enabled: false,
		Mode:    memoryVectorModeHybrid,
		BaseURL: "http://127.0.0.1:1/v1",
		Model:   "",
	}
	rt, err := NewMemoryVectorRuntime(cfg)
	if err != nil {
		t.Fatalf("off 档不该报错：%v", err)
	}
	if rt != nil {
		t.Fatalf("off 档的运行时 = %v, want nil", rt)
	}
}

// TestNewMemoryVectorRuntimeRequiresEndpoint：开了档位就必须有端点与模型名，
// 缺一个就报错（启动即退，不静默降级）。
func TestNewMemoryVectorRuntimeRequiresEndpoint(t *testing.T) {
	base := MemoryVectorConfig{Enabled: true, Mode: memoryVectorModeVector}

	noURL := base
	noURL.Model = "qwen3.7-text-embedding"
	if _, err := NewMemoryVectorRuntime(noURL); err == nil {
		t.Error("缺 BaseURL 应当报错")
	}

	noModel := base
	noModel.BaseURL = "https://example.invalid/v1"
	if _, err := NewMemoryVectorRuntime(noModel); err == nil {
		t.Error("缺 Model 应当报错")
	}

	ok := base
	ok.BaseURL = "https://example.invalid/v1"
	ok.Model = "qwen3.7-text-embedding"
	rt, err := NewMemoryVectorRuntime(ok)
	if err != nil {
		t.Fatalf("端点齐备时不该报错：%v", err)
	}
	if rt == nil {
		t.Fatal("端点齐备时运行时 = nil, want 非 nil")
	}
	if rt.Config().Model != "qwen3.7-text-embedding" {
		t.Errorf("Config().Model = %q", rt.Config().Model)
	}
	if rt.emb == nil {
		t.Error("运行时没装 embedding 客户端")
	}
}

// TestNewMemoryVectorRuntimeFillsDefaults：档位开着时，维度／阈值／口径的兜底值生效。
func TestNewMemoryVectorRuntimeFillsDefaults(t *testing.T) {
	cfg := MemoryVectorConfig{
		Enabled: true,
		Mode:    memoryVectorModeVector,
		BaseURL: "https://example.invalid/v1",
		Model:   "qwen3.7-text-embedding",
	}
	rt, err := NewMemoryVectorRuntime(cfg)
	if err != nil {
		t.Fatalf("NewMemoryVectorRuntime: %v", err)
	}
	got := rt.Config()
	if got.Dim != memoryVectorDim {
		t.Errorf("Dim = %d, want %d", got.Dim, memoryVectorDim)
	}
	if got.Threshold != memoryVectorDefaultThreshold {
		t.Errorf("Threshold = %v, want %v", got.Threshold, memoryVectorDefaultThreshold)
	}
	if got.EmbedText != memoryVectorEmbedContent {
		t.Errorf("EmbedText = %q, want %q", got.EmbedText, memoryVectorEmbedContent)
	}
}

// TestMemoryEmbedText：embed 哪段文本是判红时的分叉点——
// content 档只送中文摘要；content+quote 档补上英文原话；任一为空时回落。
func TestMemoryEmbedText(t *testing.T) {
	contentOnly := MemoryVectorConfig{EmbedText: memoryVectorEmbedContent}
	contentQuote := MemoryVectorConfig{EmbedText: memoryVectorEmbedContentQuote}

	if got := memoryEmbedText(contentOnly, "用户组织过慈善瑜伽，筹集 600 美元。", "I helped organize a charity yoga event that raised $600 for"); got != "用户组织过慈善瑜伽，筹集 600 美元。" {
		t.Errorf("content 档 = %q，want 只有 content（quote 不进 embedding）", got)
	}
	if got := memoryEmbedText(contentQuote, "用户组织过慈善瑜伽，筹集 600 美元。", "I helped organize a charity yoga event"); got != "用户组织过慈善瑜伽，筹集 600 美元。\nI helped organize a charity yoga event" {
		t.Errorf("content+quote 档 = %q，want content\\nquote", got)
	}
	if got := memoryEmbedText(contentQuote, "用户组织过慈善瑜伽，筹集 600 美元。", "   "); got != "用户组织过慈善瑜伽，筹集 600 美元。" {
		t.Errorf("quote 为空时 = %q，want 只有 content", got)
	}
	if got := memoryEmbedText(contentQuote, "", "I helped organize a charity yoga event"); got != "I helped organize a charity yoga event" {
		t.Errorf("content 为空时 = %q, want 只有 quote", got)
	}
}

// TestFormatVectorLiteral：pgvector 的文本输入格式（"[0.5,-0.25]"）。
func TestFormatVectorLiteral(t *testing.T) {
	if got := formatVectorLiteral([]float32{0.5, -0.25}); got != "[0.5,-0.25]" {
		t.Errorf("formatVectorLiteral = %q, want [0.5,-0.25]", got)
	}
	if got := formatVectorLiteral([]float32{1, 0}); got != "[1,0]" {
		t.Errorf("formatVectorLiteral = %q, want [1,0]", got)
	}
	if got := formatVectorLiteral(nil); got != "[]" {
		t.Errorf("formatVectorLiteral(nil) = %q, want []", got)
	}
}

// TestRRFMergeUnion：两路候选取并集，同一个 id 只出现一次。
func TestRRFMergeUnion(t *testing.T) {
	now := time.Now()
	bm25 := []memoryBM25Row{
		{ID: "mem_a", Content: "A", CreatedAt: now},
		{ID: "mem_b", Content: "B", CreatedAt: now},
	}
	vec := []memoryVectorRow{
		{ID: "mem_b", Content: "B", CreatedAt: now},
		{ID: "mem_c", Content: "C", CreatedAt: now},
	}
	merged, scores := rrfMerge(bm25, vec)
	if len(merged) != 3 {
		t.Fatalf("合并后 %d 条, want 3（并集）", len(merged))
	}
	if len(scores) != len(merged) {
		t.Fatalf("分数条数 %d != 候选条数 %d", len(scores), len(merged))
	}
	seen := map[string]int{}
	for _, c := range merged {
		seen[c.ID]++
	}
	for id, n := range seen {
		if n != 1 {
			t.Errorf("id %s 出现 %d 次, want 1（并集去重）", id, n)
		}
	}
	for _, c := range merged {
		if c.ID == "mem_b" && c.Content != "B" {
			t.Errorf("mem_b 的正文 = %q, want B", c.Content)
		}
	}
}

// TestRRFMergeBothListsFirst：两路都命中的条目分数相加，排在只被一路命中的前面
// （doc/109 §9.4：两路并集、按名次合并）。
func TestRRFMergeBothListsFirst(t *testing.T) {
	now := time.Now()
	bm25 := []memoryBM25Row{
		{ID: "mem_a", Content: "A", CreatedAt: now},
		{ID: "mem_b", Content: "B", CreatedAt: now},
		{ID: "mem_c", Content: "C", CreatedAt: now},
	}
	vec := []memoryVectorRow{
		{ID: "mem_c", Content: "C", CreatedAt: now},
		{ID: "mem_d", Content: "D", CreatedAt: now},
		{ID: "mem_e", Content: "E", CreatedAt: now},
	}
	merged, scores := rrfMerge(bm25, vec)
	if len(merged) != 5 {
		t.Fatalf("合并后 %d 条, want 5", len(merged))
	}
	if merged[0].ID != "mem_c" {
		t.Fatalf("第 1 名 = %q, want mem_c（两路都命中：1/63+1/61 最大）", merged[0].ID)
	}
	wantScore := 1.0/63 + 1.0/61
	if diff := scores[0] - wantScore; diff > 1e-12 || diff < -1e-12 {
		t.Errorf("mem_c 的 RRF 分 = %v, want %v（两路名次相加）", scores[0], wantScore)
	}
	// 只被一路命中的条目分数是单份 1/(60+名次)，必须小于两路相加的 mem_c。
	for i, c := range merged[1:] {
		if scores[i+1] >= scores[0] {
			t.Errorf("%q 的分 %v 不该 ≥ mem_c 的 %v", c.ID, scores[i+1], scores[0])
		}
	}
}

// TestRRFMergeTieBreak：同分时按 createdAt 倒序、再按 id 倒序兜底（与 BM25 路排序口径一致）。
//
// 两个用例都刻意让「正确顺序」与「首次出现顺序」「id 顺序」三者互相矛盾——
// 否则测试分不清「按 createdAt 排」和「按首次出现顺序排」，是假绿。
func TestRRFMergeTieBreak(t *testing.T) {
	base := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
	newer := base.Add(time.Hour)

	// 一、createdAt 决定：mem_z 更旧但 id 更大、且在 BM25 路先出现；
	//    只有「createdAt 倒序优先」才会把更新的 mem_a 排到前面。
	byTime, _ := rrfMerge(
		[]memoryBM25Row{{ID: "mem_z", Content: "Z", CreatedAt: base}},
		[]memoryVectorRow{{ID: "mem_a", Content: "A", CreatedAt: newer}},
	)
	if byTime[0].ID != "mem_a" {
		t.Errorf("同分时第 1 名 = %q, want mem_a（createdAt 新的在前；id 与首次出现顺序都指向 mem_z）", byTime[0].ID)
	}

	// 二、createdAt 相同 → id 倒序：mem_z 在向量路，id 比先出现的 mem_a 大。
	byID, _ := rrfMerge(
		[]memoryBM25Row{{ID: "mem_a", Content: "A", CreatedAt: base}},
		[]memoryVectorRow{{ID: "mem_z", Content: "Z", CreatedAt: base}},
	)
	if byID[0].ID != "mem_z" {
		t.Errorf("同分同时间时第 1 名 = %q, want mem_z（id 倒序）", byID[0].ID)
	}
}

// TestMemoryVectorTableDDL：建表同一步建 HNSW；维度参数生效（换模型＝加表，不在原表混写）。
func TestMemoryVectorTableDDL(t *testing.T) {
	ddl := memoryVectorTableDDL(1024)
	if len(ddl) != 3 {
		t.Fatalf("DDL %d 条, want 3（extension + 建表 + 索引）", len(ddl))
	}
	joined := strings.Join(ddl, "\n")
	if !strings.Contains(joined, "CREATE EXTENSION IF NOT EXISTS vector") {
		t.Error("DDL 缺 CREATE EXTENSION vector")
	}
	if !strings.Contains(joined, "CREATE TABLE IF NOT EXISTS "+memoryVectorTable) {
		t.Errorf("DDL 缺建表语句（表名 %s）", memoryVectorTable)
	}
	if !strings.Contains(joined, "embedding vector(1024)") {
		t.Error("DDL 里维度不是 vector(1024)")
	}
	if !strings.Contains(joined, "item_id   text PRIMARY KEY") {
		t.Error("DDL 里 item_id 不是 text PRIMARY KEY（要与 memory_items.id 对齐）")
	}
	if !strings.Contains(joined, "USING hnsw (embedding vector_cosine_ops)") {
		t.Error("DDL 缺 HNSW 索引（建表同一步建索引）")
	}

	// 维度参数生效：换模型＝换一张表。
	other := strings.Join(memoryVectorTableDDL(768), "\n")
	if !strings.Contains(other, "embedding vector(768)") {
		t.Error("维度参数没生效：DDL 里不是 vector(768)")
	}
	if strings.Contains(other, "vector(1024)") {
		t.Error("维度参数没生效：DDL 里还留着 vector(1024)")
	}

	// 维度参数非法 → 回落默认 1024。
	def := strings.Join(memoryVectorTableDDL(0), "\n")
	if !strings.Contains(def, "embedding vector(1024)") {
		t.Error("维度参数 ≤0 时应当回落成 vector(1024)")
	}
}

// TestMemoryVectorModeWithoutRuntime：没挂运行时的 Store 一律 off（不跑任何向量代码）。
func TestMemoryVectorModeWithoutRuntime(t *testing.T) {
	s := &Store{}
	if got := s.memoryVectorMode(); got != memoryVectorModeOff {
		t.Errorf("未装配运行时时的档位 = %q, want off", got)
	}
}
