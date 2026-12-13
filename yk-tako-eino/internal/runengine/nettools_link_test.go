package runengine_test

import (
	"yk-tako-eino/internal/nettools"
	"yk-tako-eino/internal/runengine"
)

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
