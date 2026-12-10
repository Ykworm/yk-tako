package flow

// flowNetOutbound 是 Flow 子代理侧的通用出站客户端（95-flow-net-hitl §4.7）：
// web_search / web_fetch 不直连厂商，而是把查询交给本 call 的出站代理（同一 unix socket、
// 同一张 call ticket，按路径区分模型 relay 与通用出站）。真实网络与厂商密钥都在 Driver
// 进程一侧；放行判定（含挂起审批）由代理的 NetGate 完成。

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"time"
	"yk-tako-eino/internal/runengine"
)

type flowNetOutbound struct {
	client *http.Client
}

// newFlowNetOutbound 造一个走 unix socket 的出站客户端。Authorization 是 call ticket，
// 代理用它核对 call 身份（与模型 relay 同一把）。
func newFlowNetOutbound(socket, ticket string) *flowNetOutbound {
	dialer := &net.Dialer{Timeout: 10 * time.Second}
	transport := &http.Transport{Proxy: nil, DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return dialer.DialContext(ctx, "unix", socket)
	}}
	return &flowNetOutbound{client: &http.Client{Transport: &flowNetTicketTransport{base: transport, ticket: ticket}, Timeout: 0}}
}

type flowNetTicketTransport struct {
	base   http.RoundTripper
	ticket string
}

func (t *flowNetTicketTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	clone := req.Clone(req.Context())
	clone.Header.Set("Authorization", "Bearer "+t.ticket)
	return t.base.RoundTrip(clone)
}

// flowNetSearchResult 是一次代理搜索的归一结果：Denied/UpstreamError 分支优先。
type flowNetSearchResult struct {
	Denied        bool
	DenyText      string
	UpstreamError string
	Source        string
	Note          string
	Hits          []runengine.SearchHit
}

type flowNetFetchResult struct {
	Denied        bool
	DenyText      string
	UpstreamError string
	URL           string
	Title         string
	Content       string
}

func (g *flowNetOutbound) post(ctx context.Context, path string, payload any) (int, []byte, error) {
	raw, err := json.Marshal(payload)
	if err != nil {
		return 0, nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://localhost"+path, bytes.NewReader(raw))
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := g.client.Do(req)
	if err != nil {
		return 0, nil, fmt.Errorf("出站代理不可达: %w", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return resp.StatusCode, nil, err
	}
	return resp.StatusCode, body, nil
}

// classifyNetError 把代理的非 200 状态归一成结果分支：403 = 用户拒绝（回原句），
// 其余 = 上游失败（文本进 UpstreamError）。审批挂起没有超时分支（「一个提示一直等」），
// 504 net_timeout 已随超时路径一起删除。
func classifyNetError(status int, body []byte) (denied bool, denyText, upstreamError string) {
	switch status {
	case http.StatusForbidden:
		return true, netDenyTextFromBody(body, flowNetDenyText), ""
	default:
		return false, "", "web 出站失败（代理 " + fmt.Sprintf("%d", status) + "）：" + netDenyTextFromBody(body, "原因未知")
	}
}

// netDenyTextFromBody 从代理错误体里取 message；解析不出就用 fallback 原句。
func netDenyTextFromBody(body []byte, fallback string) string {
	var payload struct {
		Message string `json:"message"`
	}
	if len(body) > 0 && json.Unmarshal(body, &payload) == nil && payload.Message != "" {
		return payload.Message
	}
	return fallback
}

func (g *flowNetOutbound) search(ctx context.Context, query string) (flowNetSearchResult, error) {
	if g == nil || g.client == nil {
		return flowNetSearchResult{}, errors.New("出站代理未配置")
	}
	status, body, err := g.post(ctx, flowNetSearchPath, map[string]any{"query": query})
	if err != nil {
		return flowNetSearchResult{}, err
	}
	if status != http.StatusOK {
		denied, denyText, upstream := classifyNetError(status, body)
		return flowNetSearchResult{Denied: denied, DenyText: denyText, UpstreamError: upstream}, nil
	}
	var payload struct {
		Source string `json:"source"`
		Note   string `json:"note"`
		Hits   []struct {
			Title   string `json:"title"`
			URL     string `json:"url"`
			Snippet string `json:"snippet"`
		} `json:"hits"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return flowNetSearchResult{}, errors.New("出站代理响应不是合法 JSON")
	}
	hits := make([]runengine.SearchHit, 0, len(payload.Hits))
	for _, h := range payload.Hits {
		hits = append(hits, runengine.SearchHit{Title: h.Title, URL: h.URL, Snippet: h.Snippet})
	}
	return flowNetSearchResult{Source: payload.Source, Note: payload.Note, Hits: hits}, nil
}

func (g *flowNetOutbound) fetch(ctx context.Context, target string) (flowNetFetchResult, error) {
	if g == nil || g.client == nil {
		return flowNetFetchResult{}, errors.New("出站代理未配置")
	}
	status, body, err := g.post(ctx, flowNetFetchPath, map[string]any{"url": target})
	if err != nil {
		return flowNetFetchResult{}, err
	}
	if status != http.StatusOK {
		denied, denyText, upstream := classifyNetError(status, body)
		return flowNetFetchResult{Denied: denied, DenyText: denyText, UpstreamError: upstream}, nil
	}
	var payload struct {
		URL     string `json:"url"`
		Title   string `json:"title"`
		Content string `json:"content"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return flowNetFetchResult{}, errors.New("出站代理响应不是合法 JSON")
	}
	if payload.Content == "" {
		return flowNetFetchResult{UpstreamError: "响应里没有正文"}, nil
	}
	return flowNetFetchResult{URL: payload.URL, Title: payload.Title, Content: payload.Content}, nil
}
