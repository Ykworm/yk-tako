package app

import (
	"context"

	"github.com/cloudwego/eino/adk"
	"github.com/cloudwego/eino/components/tool"

	"yk-tako-eino/internal/nettools"
	"yk-tako-eino/internal/runengine"
)

func init() {
	wireNettoolsFuncs()
}

func wireNettoolsFuncs() {
	runengine.NewWebSearchToolAt = nettools.NewWebSearchTool
	runengine.NewWebFetchToolAt = nettools.NewWebFetchTool
	runengine.NewReadPDFTextToolAt = nettools.NewReadPDFTextTool
	runengine.NewToolSearchHandlerAt = nettools.NewToolSearchHandler
	runengine.SearchExecuteAt = nettools.SearchExecute
	runengine.FetchExecuteAt = nettools.FetchExecute
	runengine.FinalizeSearchResultAt = nettools.FinalizeSearchResult
	runengine.FinalizeFetchResultAt = nettools.FinalizeFetchResult
	runengine.ValidateWebFetchTargetAt = nettools.ValidateWebFetchTarget
	runengine.ClipRunesAt = nettools.ClipRunes
	runengine.IsDeferredToolAt = nettools.IsDeferredTool
	runengine.AttachNettools = WireNettools
}

func WireNettools(store *runengine.Store, srv *runengine.Server) {
	_ = store
	_ = srv
	wireNettoolsFuncs()
}

var (
	_ func(string, runengine.TokenCounter, runengine.WebKeyResolver) (tool.BaseTool, error) = nettools.NewWebSearchTool
	_ func(func(context.Context, string) (string, error)) (tool.BaseTool, error)            = nettools.NewReadPDFTextTool
	_ func() adk.ChatModelAgentMiddleware                                                   = nettools.NewToolSearchHandler
)
