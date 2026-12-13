// 本文件：联网工具域（internal/nettools）的注入点。
//
// 内核不 import 域。组合根 internal/app/nettools.go 装配。
// search_history（同会话历史查找）有意留内核：深耦 *Store + noteBox（同 fileops）。
package runengine

import (
	"context"
	"errors"

	"github.com/cloudwego/eino/adk"
	"github.com/cloudwego/eino/components/tool"
)

var errNettoolsNotWired = errors.New("联网工具域未装配")

var (
	NewWebSearchToolAt     func(workspace string, counter TokenCounter, resolver WebKeyResolver) (tool.BaseTool, error)
	NewWebFetchToolAt      func(workspace string, counter TokenCounter, resolver WebKeyResolver) (tool.BaseTool, error)
	NewReadPDFTextToolAt   func(resolve func(context.Context, string) (string, error)) (tool.BaseTool, error)
	NewToolSearchHandlerAt func() adk.ChatModelAgentMiddleware

	SearchExecuteAt          func(ctx context.Context, query, vendor string, wk WebToolKey) (source, note string, hits []SearchHit, err error)
	FetchExecuteAt           func(ctx context.Context, target, vendor string, wk WebToolKey) (FetchedPage, error)
	FinalizeSearchResultAt   func(ctx context.Context, query, workspace string, counter TokenCounter, source, note string, hits []SearchHit) string
	FinalizeFetchResultAt    func(ctx context.Context, target, workspace string, counter TokenCounter, page FetchedPage) string
	ValidateWebFetchTargetAt func(in WebFetchInput) (target string, errMsg string)
	ClipRunesAt              func(s string, n int) string
	IsDeferredToolAt         func(name string) bool
)

// AttachNettools 由组合根赋成 WireNettools。
var AttachNettools func(store *Store, srv *Server)

// ── 薄封装：flow / worker / 契约快闸旧名零改动 ─────────────────────────────

func newWebSearchTool(workspace string, counter TokenCounter, resolver webKeyResolver) (tool.BaseTool, error) {
	if NewWebSearchToolAt == nil {
		return nil, errNettoolsNotWired
	}
	return NewWebSearchToolAt(workspace, counter, WebKeyResolver(resolver))
}

func newWebFetchTool(workspace string, counter TokenCounter, resolver webKeyResolver) (tool.BaseTool, error) {
	if NewWebFetchToolAt == nil {
		return nil, errNettoolsNotWired
	}
	return NewWebFetchToolAt(workspace, counter, WebKeyResolver(resolver))
}

// NewReadPDFTextTool 造 read_pdf_text；路径闸与 read_media_file 同一把。
func NewReadPDFTextTool(store *Store, root string) (tool.BaseTool, error) {
	if NewReadPDFTextToolAt == nil {
		return nil, errNettoolsNotWired
	}
	return NewReadPDFTextToolAt(readMediaPathResolver(store, root, root))
}

func newToolSearchHandler() adk.ChatModelAgentMiddleware {
	if NewToolSearchHandlerAt == nil {
		return &adk.BaseChatModelAgentMiddleware{}
	}
	return NewToolSearchHandlerAt()
}

// SearchExecute 见域实现；flow 出站与普通 run 共用。
func SearchExecute(ctx context.Context, query, vendor string, wk WebToolKey) (source, note string, hits []SearchHit, err error) {
	if SearchExecuteAt == nil {
		return "", "", nil, errNettoolsNotWired
	}
	return SearchExecuteAt(ctx, query, vendor, wk)
}

// FetchExecute 见域实现。
func FetchExecute(ctx context.Context, target, vendor string, wk WebToolKey) (FetchedPage, error) {
	if FetchExecuteAt == nil {
		return FetchedPage{}, errNettoolsNotWired
	}
	return FetchExecuteAt(ctx, target, vendor, wk)
}

// FinalizeSearchResult 见域实现。
func FinalizeSearchResult(ctx context.Context, query, workspace string, counter TokenCounter, source, note string, hits []SearchHit) string {
	if FinalizeSearchResultAt == nil {
		return ""
	}
	return FinalizeSearchResultAt(ctx, query, workspace, counter, source, note, hits)
}

// FinalizeFetchResult 见域实现。
func FinalizeFetchResult(ctx context.Context, target, workspace string, counter TokenCounter, page FetchedPage) string {
	if FinalizeFetchResultAt == nil {
		return ""
	}
	return FinalizeFetchResultAt(ctx, target, workspace, counter, page)
}

// ValidateWebFetchTarget 见域实现。
func ValidateWebFetchTarget(in WebFetchInput) (string, string) {
	if ValidateWebFetchTargetAt == nil {
		return "", "联网工具域未装配"
	}
	return ValidateWebFetchTargetAt(in)
}

// ClipRunes 见域实现。
func ClipRunes(s string, n int) string {
	if ClipRunesAt == nil {
		return s
	}
	return ClipRunesAt(s, n)
}

func isDeferredTool(name string) bool {
	if IsDeferredToolAt == nil {
		return len(name) >= len(deferredToolPrefix) && name[:len(deferredToolPrefix)] == deferredToolPrefix
	}
	return IsDeferredToolAt(name)
}
