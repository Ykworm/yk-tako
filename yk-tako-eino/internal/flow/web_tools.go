package flow

// web_tools.go — Flow call 的 web_search/web_fetch（95-flow-net-hitl §4.7）：
// 出站经 call 代理。拆包第 1 拆 D-B 从 runengine 的 webfetch.go/websearch.go
// 迁入（这两个函数只被 flow_v2_agent.go 调用）；函数体逐字未动。

import (
	"context"
	"errors"
	"strings"
	"unicode/utf8"

	"github.com/cloudwego/eino/components/tool"
	"github.com/cloudwego/eino/components/tool/utils"

	"yk-tako-eino/internal/runengine"
)

// newFlowWebFetchTool 造 Flow call 的 web_fetch（95-flow-net-hitl §4.7）：出站经 call 代理。
func newFlowWebFetchTool(workspace string, counter runengine.TokenCounter, gateway *flowNetOutbound, vendor string) (tool.BaseTool, error) {
	return utils.InferTool("web_fetch", runengine.WebFetchDesc, func(ctx context.Context, in runengine.WebFetchInput) (string, error) {
		return flowWebFetchFn(ctx, in, workspace, counter, gateway, vendor)
	})
}

// flowWebFetchFn 是 Flow call 的 web_fetch 实现（95-flow-net-hitl §4.7）：抓取请求经 call
// 出站代理；拒绝/超时按工具结果原句回给模型，上游失败按工具错误上抛。
func flowWebFetchFn(ctx context.Context, in runengine.WebFetchInput, workspace string, counter runengine.TokenCounter, gateway *flowNetOutbound, vendor string) (string, error) {
	target, errMsg := runengine.ValidateWebFetchTarget(in)
	if errMsg != "" {
		return "", errors.New(errMsg)
	}
	result, err := gateway.fetch(ctx, target)
	if err != nil {
		return "", err
	}
	if result.Denied {
		return result.DenyText, nil
	}
	if result.UpstreamError != "" {
		return "", errors.New(result.UpstreamError)
	}
	page := runengine.FetchedPage{URL: target, Title: result.Title, Content: result.Content}
	return runengine.FinalizeFetchResult(ctx, target, workspace, counter, page), nil
}

// newFlowWebSearchTool 造 Flow call 的 web_search（95-flow-net-hitl §4.7）：出站经 call
// 代理，厂商用冻结模型 ref 的前缀。其余行为（落盘形状、描述段）与普通 run 同一份。
func newFlowWebSearchTool(workspace string, counter runengine.TokenCounter, gateway *flowNetOutbound, vendor string) (tool.BaseTool, error) {
	return utils.InferTool("web_search", runengine.WebSearchDesc, func(ctx context.Context, in runengine.WebSearchInput) (string, error) {
		return flowWebSearchFn(ctx, in, workspace, counter, gateway, vendor)
	})
}

// flowWebSearchFn 是 Flow call 的 web_search 实现（95-flow-net-hitl §4.7）：出站请求经
// call 出站代理（同一 unix socket、按路径区分），放行判定（含挂起审批）在代理侧。
// 厂商选择用冻结模型 ref 的厂商 id；代理侧密钥与真实网络都不进沙箱子进程。
func flowWebSearchFn(ctx context.Context, in runengine.WebSearchInput, workspace string, counter runengine.TokenCounter, gateway *flowNetOutbound, vendor string) (string, error) {
	query := strings.TrimSpace(in.Query)
	if query == "" {
		return "", errors.New("查询是空的")
	}
	if utf8.RuneCountInString(query) > runengine.WebSearchQueryMaxRunes {
		query = string([]rune(query)[:runengine.WebSearchQueryMaxRunes])
	}
	result, err := gateway.search(ctx, query)
	if err != nil {
		return "", err
	}
	if result.Denied {
		// 拒绝是工具结果不是工具错误：模型按「错误：」开头的原句照实写未能查证（施工包 §4.7）。
		return result.DenyText, nil
	}
	if result.UpstreamError != "" {
		return "", errors.New(result.UpstreamError)
	}
	source, note, hits := result.Source, result.Note, result.Hits
	return runengine.FinalizeSearchResult(ctx, query, workspace, counter, source, note, hits), nil
}
