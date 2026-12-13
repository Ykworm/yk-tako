package flow

import (
	"yk-tako-eino/internal/nettools"
	"yk-tako-eino/internal/runengine"
)

// flow 测试二进制不含 app / runengine_test 的 init：自装联网工具注入点。
func init() {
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
}
