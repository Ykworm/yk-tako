package runengine

// 本文件：记忆线的 embedding 客户端（OpenAI 兼容 /embeddings）——标准库 HTTP，
// 不引第三方库（施工包 §4）。
//
// **必须真调外部端点**：随机向量／桩端点能让召回"命中"，但什么都不证明——
// 本文件里没有任何桩路径，调用失败就是失败。
//
// 维度指纹：首次真实调用把返回维度**锁进进程**；之后每次校验每条向量长度，
// 不符 = 永久错误（模型或维度变了必须显式重建侧表，不能让同一张表里混写两种维度）。

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"
)

const (
	// memoryEmbeddingBatchSize 是单次 /embeddings 请求的条数上限（分批，不是截断）。
	memoryEmbeddingBatchSize = 8
	// memoryEmbeddingTimeout 是 embedding 请求超时。
	memoryEmbeddingTimeout = 30 * time.Second
)

// memoryEmbedder 是记忆线的 embedding 客户端。
type memoryEmbedder struct {
	cfg MemoryVectorConfig
	hc  *http.Client

	mu  sync.Mutex
	dim int // 维度指纹：首次真实调用锁定；0 = 未锁定
}

func newMemoryEmbedder(cfg MemoryVectorConfig) *memoryEmbedder {
	timeout := cfg.Timeout
	if timeout <= 0 {
		timeout = memoryEmbeddingTimeout
	}
	return &memoryEmbedder{cfg: cfg, hc: &http.Client{Timeout: timeout}}
}

// Dim 返回已锁定的维度（0 = 未锁定）。
func (e *memoryEmbedder) Dim() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.dim
}

// lockDim 锁定维度指纹；与已锁值不符报永久错（模型或维度变了必须显式重建向量表）。
func (e *memoryEmbedder) lockDim(d int) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.dim == 0 {
		e.dim = d
		return nil
	}
	if e.dim != d {
		return fmt.Errorf("embedding 维度指纹 %d ≠ 本次响应维度 %d（模型或维度变了，必须重建向量表）", e.dim, d)
	}
	return nil
}

// memoryEmbeddingRequest / memoryEmbeddingResponse 是 OpenAI 兼容 /embeddings 的形状
// （P0 实测：qwen3.7-text-embedding，dim=1024，data[i].index 与输入顺序对应）。
type memoryEmbeddingRequest struct {
	Model string   `json:"model"`
	Input []string `json:"input"`
}

type memoryEmbeddingResponse struct {
	Data []struct {
		Index     int       `json:"index"`
		Embedding []float32 `json:"embedding"`
	} `json:"data"`
}

// EmbedBatch 批量取向量：返回与 texts 等长同序的向量切片。
//
// 校验链（任一不过 = 永久错误）：
//   - data 长度 == 输入长度且 index 顺序对应（乱序/缺条 = 非法响应）；
//   - 每条向量维度 == 锁定指纹（首次调用锁定）。
func (e *memoryEmbedder) EmbedBatch(ctx context.Context, texts []string) ([][]float32, error) {
	if len(texts) == 0 {
		return nil, nil
	}
	if len(texts) > memoryEmbeddingBatchSize {
		return nil, fmt.Errorf("一次请求 %d 条超过批次上限 %d（调用方必须先分批）", len(texts), memoryEmbeddingBatchSize)
	}
	payload, err := json.Marshal(memoryEmbeddingRequest{Model: e.cfg.Model, Input: texts})
	if err != nil {
		return nil, fmt.Errorf("embeddings 请求体序列化: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		strings.TrimRight(e.cfg.BaseURL, "/")+"/embeddings", bytes.NewReader(payload))
	if err != nil {
		return nil, fmt.Errorf("embeddings 请求构造: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	if e.cfg.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+e.cfg.APIKey)
	}
	resp, err := e.hc.Do(req)
	if err != nil {
		return nil, fmt.Errorf("embeddings 请求失败: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil {
		return nil, fmt.Errorf("embeddings 响应读取: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("embeddings http %d: %s", resp.StatusCode, truncateForRecallLog(string(body), 200))
	}
	var parsed memoryEmbeddingResponse
	if err := json.Unmarshal(body, &parsed); err != nil {
		return nil, fmt.Errorf("embeddings 响应解析: %w", err)
	}
	if len(parsed.Data) != len(texts) {
		return nil, fmt.Errorf("embeddings 返回 %d 条，输入 %d 条", len(parsed.Data), len(texts))
	}
	out := make([][]float32, len(texts))
	for i, d := range parsed.Data {
		if d.Index != i {
			return nil, fmt.Errorf("embeddings data[%d].index=%d 与顺序不符", i, d.Index)
		}
		if len(d.Embedding) == 0 {
			return nil, fmt.Errorf("embeddings data[%d] 空向量", i)
		}
		if err := e.lockDim(len(d.Embedding)); err != nil {
			return nil, err
		}
		out[i] = d.Embedding
	}
	return out, nil
}

// embedChunked 把 texts 分批调 EmbedBatch（批大小 memoryEmbeddingBatchSize），
// 返回与输入等长同序的向量。任一批失败 = 整批失败（调用方决定要不要阻塞写入）。
func (rt *MemoryVectorRuntime) embedChunked(ctx context.Context, texts []string) ([][]float32, error) {
	out := make([][]float32, 0, len(texts))
	for start := 0; start < len(texts); start += memoryEmbeddingBatchSize {
		end := start + memoryEmbeddingBatchSize
		if end > len(texts) {
			end = len(texts)
		}
		vecs, err := rt.emb.EmbedBatch(ctx, texts[start:end])
		if err != nil {
			return nil, err
		}
		out = append(out, vecs...)
	}
	return out, nil
}

// Probe 打一次最小真实调用，锁定维度指纹（启动预检——**每次都是真请求**，
// 不用已锁指纹短路：预检的价值就在「服务真的在、维度真的对」）。
func (rt *MemoryVectorRuntime) Probe(ctx context.Context) (int, error) {
	vecs, err := rt.emb.EmbedBatch(ctx, []string{"维度探针"})
	if err != nil {
		return 0, err
	}
	if len(vecs) != 1 || len(vecs[0]) == 0 {
		return 0, fmt.Errorf("维度探针返回 %d 条向量", len(vecs))
	}
	return len(vecs[0]), nil
}
