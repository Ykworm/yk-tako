// 本文件：Bifrost 管理 API 封装（doc/112 M2）——开/改/禁/查虚拟 key、拉用量。
//
// 形状全部来自 2026-12-09 真机探针（tmp/109-tm4网关/阶段0-P1/P3/P4/P5）：
// 管理头是 X-Bifrost-Setup-Token；VK 授权三层 deny-by-default（provider/allowed_models/key_ids）；
// 预算 {max_limit 美元, reset_duration}；用量走 /api/logs?virtual_key_id= 列表行（token_usage+cost）。
// 密钥纪律：setup token 与 VK 明文永不进日志、永不进错误文案（错误只带状态码与网关 type）。
package runengine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// 网关侧错误分类（宿主翻成 121014/121015/121016）。
var (
	// errGatewayUnavailable 是连不上、超时、5xx、凭证无效（401/403 管理面）。
	errGatewayUnavailable = errors.New("网关连不上或凭证无效")
	// errGatewayRejected 是网关 4xx 拒绝（参数非法、VK 状态不允许）。
	errGatewayRejected = errors.New("网关拒绝了这次管理调用")
	// errGatewayProviderUnknown 是网关侧没有这家 provider（模型未登记）。
	errGatewayProviderUnknown = errors.New("网关侧没有这家供应商")
)

// gatewayHTTPError 带状态码与网关 type（不进密钥）。
type gatewayHTTPError struct {
	Status  int
	Type    string
	Message string
}

func (e *gatewayHTTPError) Error() string {
	return fmt.Sprintf("网关回 %d（%s）", e.Status, e.Type)
}

// GatewayClient 是 Bifrost 管理 API 的客户端。token 是 setup token（明文只在内存）。
type GatewayClient struct {
	base  string
	token string
	hc    *http.Client
}

// NewGatewayClient 造客户端。base 不带尾斜杠。
func NewGatewayClient(base, token string) *GatewayClient {
	return &GatewayClient{
		base:  strings.TrimRight(strings.TrimSpace(base), "/"),
		token: token,
		hc:    &http.Client{Timeout: 15 * time.Second},
	}
}

// GatewayBudget 是一条预算（美元）。
type GatewayBudget struct {
	ID            string  `json:"id,omitempty"`
	MaxLimit      float64 `json:"max_limit"`
	ResetDuration string  `json:"reset_duration"`
	CurrentUsage  float64 `json:"current_usage,omitempty"`
}

// GatewayVK 是一把虚拟 key。Value 明文只在创建响应里出现一次。
type GatewayVK struct {
	ID           string            `json:"id"`
	Name         string            `json:"name"`
	Value        string            `json:"value,omitempty"`
	IsActive     bool              `json:"is_active"`
	Metadata     map[string]string `json:"metadata,omitempty"`
	Budgets      []GatewayBudget   `json:"budgets,omitempty"`
	ProviderCfgs []struct {
		Provider      string   `json:"provider"`
		AllowedModels []string `json:"allowed_models,omitempty"`
	} `json:"provider_configs,omitempty"`
}

// gatewayErrorBody 是网关错误体的最小形状（is_bifrost_error 系列）。
type gatewayErrorBody struct {
	Type   string `json:"type"`
	Error  struct {
		Message string `json:"message"`
		Type    string `json:"type"`
	} `json:"error"`
	ExtraFields struct {
		ErrorType string `json:"error_type"`
	} `json:"extra_fields"`
}

// do 发一次管理调用。out 非 nil 时把 2xx 响应解进去。
func (c *GatewayClient) do(ctx context.Context, method, path string, body any, out any) error {
	var reader io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return err
		}
		reader = strings.NewReader(string(data))
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, reader)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Bifrost-Setup-Token", c.token)
	resp, err := c.hc.Do(req)
	if err != nil {
		return fmt.Errorf("%w：%v", errGatewayUnavailable, err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return fmt.Errorf("%w：读响应失败", errGatewayUnavailable)
	}
	if resp.StatusCode == http.StatusNotFound && strings.Contains(string(raw), "Provider not found") {
		return fmt.Errorf("%w：%s", errGatewayProviderUnknown, path)
	}
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return fmt.Errorf("%w：管理面回 %d（setup token 无效或权限不够）", errGatewayUnavailable, resp.StatusCode)
	}
	if resp.StatusCode >= 500 {
		return fmt.Errorf("%w：管理面回 %d", errGatewayUnavailable, resp.StatusCode)
	}
	if resp.StatusCode >= 400 {
		var eb gatewayErrorBody
		_ = json.Unmarshal(raw, &eb)
		msg := eb.Error.Message
		if len(msg) > 160 {
			msg = msg[:160]
		}
		return fmt.Errorf("%w：%s（%s）", errGatewayRejected, msg, eb.Type)
	}
	if out != nil {
		if err := json.Unmarshal(raw, out); err != nil {
			return fmt.Errorf("%w：响应不是合法 JSON", errGatewayUnavailable)
		}
	}
	return nil
}

// Health 探活（GET /health，不要凭证——连通校验的第一段）。
func (c *GatewayClient) Health(ctx context.Context) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base+"/health", nil)
	if err != nil {
		return err
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return fmt.Errorf("%w：%v", errGatewayUnavailable, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%w：/health 回 %d", errGatewayUnavailable, resp.StatusCode)
	}
	return nil
}

// Ping 连通校验（M1 PUT 用）：/health + 一次管理面只读调用（凭证对不对在这一步见分晓）。
func (c *GatewayClient) Ping(ctx context.Context) error {
	if err := c.Health(ctx); err != nil {
		return err
	}
	_, err := c.ListVirtualKeys(ctx)
	return err
}

// ListVirtualKeys 全量拉 VK（查重复用与列表用；网关侧 VK 数量级小）。
func (c *GatewayClient) ListVirtualKeys(ctx context.Context) ([]GatewayVK, error) {
	var out struct {
		VirtualKeys []GatewayVK `json:"virtual_keys"`
	}
	if err := c.do(ctx, http.MethodGet, "/api/governance/virtual-keys", nil, &out); err != nil {
		return nil, err
	}
	return out.VirtualKeys, nil
}

// FindVirtualKeyByName 按名字查重（代配幂等：同名复用，不重复开）。
func (c *GatewayClient) FindVirtualKeyByName(ctx context.Context, name string) (*GatewayVK, error) {
	vks, err := c.ListVirtualKeys(ctx)
	if err != nil {
		return nil, err
	}
	for i := range vks {
		if vks[i].Name == name {
			return &vks[i], nil
		}
	}
	return nil, nil
}

// GatewayVKCreate 是开 VK 的入参。
type GatewayVKCreate struct {
	Name          string
	Description   string
	Provider      string   // ref 的厂商（授权这一家）
	AllowedModels []string // 空 = ["*"]
	KeyIDs        []string // 空 = ["*"]
	Budget        *GatewayBudget
	Metadata      map[string]string
}

// CreateVirtualKey 开一把 VK。返回的 Value 是明文（只这一次）。
func (c *GatewayClient) CreateVirtualKey(ctx context.Context, in GatewayVKCreate) (*GatewayVK, error) {
	allowed := in.AllowedModels
	if len(allowed) == 0 {
		allowed = []string{"*"}
	}
	keyIDs := in.KeyIDs
	if len(keyIDs) == 0 {
		keyIDs = []string{"*"}
	}
	body := map[string]any{
		"name":        in.Name,
		"description": in.Description,
		"provider_configs": []map[string]any{{
			"provider":       in.Provider,
			"allowed_models": allowed,
			"key_ids":        keyIDs,
		}},
		"metadata": in.Metadata,
	}
	if in.Budget != nil {
		body["budgets"] = []GatewayBudget{*in.Budget}
	}
	var out struct {
		VirtualKey GatewayVK `json:"virtual_key"`
	}
	if err := c.do(ctx, http.MethodPost, "/api/governance/virtual-keys", body, &out); err != nil {
		return nil, err
	}
	if out.VirtualKey.ID == "" || out.VirtualKey.Value == "" {
		return nil, fmt.Errorf("%w：创建响应缺 id 或 value", errGatewayUnavailable)
	}
	return &out.VirtualKey, nil
}

// UpdateVirtualKeyBudget 改预算（整组替换，网关语义）。
func (c *GatewayClient) UpdateVirtualKeyBudget(ctx context.Context, id string, budget GatewayBudget) error {
	return c.do(ctx, http.MethodPut, "/api/governance/virtual-keys/"+url.PathEscape(id),
		map[string]any{"budgets": []GatewayBudget{budget}}, nil)
}

// SetVirtualKeyActive 禁/启。
func (c *GatewayClient) SetVirtualKeyActive(ctx context.Context, id string, active bool) error {
	return c.do(ctx, http.MethodPut, "/api/governance/virtual-keys/"+url.PathEscape(id),
		map[string]any{"is_active": active}, nil)
}

// ReplaceVirtualKeyProviders 整体替换 VK 的 provider 授权集（复用时并厂商用——
// UpdateVirtualKeyRequest 的 provider_configs 是全量替换语义，调用方给全量）。
func (c *GatewayClient) ReplaceVirtualKeyProviders(ctx context.Context, id string, providerConfigs []map[string]any) error {
	return c.do(ctx, http.MethodPut, "/api/governance/virtual-keys/"+url.PathEscape(id),
		map[string]any{"provider_configs": providerConfigs}, nil)
}

// RotateVirtualKey 换一把新明文（旧值立即作废）。只在「没人持有旧明文」时用（代配恢复路径）。
func (c *GatewayClient) RotateVirtualKey(ctx context.Context, id string) (*GatewayVK, error) {
	var out struct {
		VirtualKey GatewayVK `json:"virtual_key"`
	}
	if err := c.do(ctx, http.MethodPost, "/api/governance/virtual-keys/"+url.PathEscape(id)+"/rotate", nil, &out); err != nil {
		return nil, err
	}
	if out.VirtualKey.Value == "" {
		return nil, fmt.Errorf("%w：rotate 响应缺 value", errGatewayUnavailable)
	}
	return &out.VirtualKey, nil
}

// GatewayUsage 是一个时间窗内按 VK 聚合的用量。
type GatewayUsage struct {
	PromptTokens     int     `json:"prompt"`
	CompletionTokens int     `json:"completion"`
	TotalTokens      int     `json:"total"`
	Cost             float64 `json:"cost"`
	Calls            int     `json:"calls"`
}

// UsageByKey 拉一个 VK 在 [from,to] 的用量（/api/logs 翻页累加；from/to 是 RFC3339，空串不带）。
// 错误行（status!=success）不计 token/cost，但计入 calls 之外的 errorCalls 不需要——对账只看成功用量。
func (c *GatewayClient) UsageByKey(ctx context.Context, vkID, from, to string) (GatewayUsage, error) {
	var usage GatewayUsage
	offset := 0
	for {
		q := url.Values{}
		q.Set("virtual_key_id", vkID)
		q.Set("limit", "200")
		q.Set("offset", fmt.Sprintf("%d", offset))
		if from != "" {
			q.Set("from", from)
		}
		if to != "" {
			q.Set("to", to)
		}
		var out struct {
			Logs []struct {
				Status    string `json:"status"`
				TokenUsage struct {
					PromptTokens     int `json:"prompt_tokens"`
					CompletionTokens int `json:"completion_tokens"`
					TotalTokens      int `json:"total_tokens"`
				} `json:"token_usage"`
				Cost float64 `json:"cost"`
			} `json:"logs"`
			Pagination struct {
				TotalCount int `json:"total_count"`
			} `json:"pagination"`
		}
		if err := c.do(ctx, http.MethodGet, "/api/logs?"+q.Encode(), nil, &out); err != nil {
			return GatewayUsage{}, err
		}
		for _, row := range out.Logs {
			if row.Status != "success" {
				continue
			}
			usage.PromptTokens += row.TokenUsage.PromptTokens
			usage.CompletionTokens += row.TokenUsage.CompletionTokens
			usage.TotalTokens += row.TokenUsage.TotalTokens
			usage.Cost += row.Cost
			usage.Calls++
		}
		offset += len(out.Logs)
		if len(out.Logs) == 0 || offset >= out.Pagination.TotalCount {
			break
		}
	}
	return usage, nil
}