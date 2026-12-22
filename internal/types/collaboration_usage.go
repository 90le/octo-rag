package types

// CollaborationUsage is a redacted owner-only projection. Retry is a subset
// of Business and Summary. Legacy contains calls without a recorded purpose.
type CollaborationUsage struct {
	Business AttemptTotals `json:"business"`
	Summary  AttemptTotals `json:"summary"`
	Legacy   AttemptTotals `json:"legacy"`
	Retry    AttemptTotals `json:"retry"`
	Total    AttemptTotals `json:"total"`
}

// AttemptTotals sums reported usage only. Missing / pending calls do not
// contribute a fabricated zero usage or the reserved upper bound.
type AttemptTotals struct {
	Calls            int64 `json:"calls"`
	Pending          int64 `json:"pending"`
	Unknown          int64 `json:"unknown"`
	PromptTokens     int64 `json:"prompt_tokens"`
	CompletionTokens int64 `json:"completion_tokens"`
	TotalTokens      int64 `json:"total_tokens"`
	CacheReadTokens  int64 `json:"cache_read_tokens"`
	CacheWriteTokens int64 `json:"cache_write_tokens"`
	CacheMissTokens  int64 `json:"cache_miss_tokens"`
	CacheReported    int64 `json:"cache_reported"`
	CacheUnsupported int64 `json:"cache_unsupported"`
	Unsplit          int64 `json:"unsplit"`
}
