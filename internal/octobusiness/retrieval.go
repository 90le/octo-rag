package octobusiness

import (
	"context"
	"encoding/json"
	"slices"
	"sort"
	"sync"

	"github.com/Tencent/WeKnora/internal/agent/retrieval"
	"github.com/Tencent/WeKnora/internal/types"
)

type (
	retrievalTraceKey struct{}
	// RetrievalTrace tracks trusted retrieval outcomes for one request.
	RetrievalTrace struct {
		mu                sync.Mutex
		succeeded, failed bool
		sources           []SourceCitation
		citationsEnabled  bool
		quality           *QualityTurn
		wikiRead          []QualitySource
		documentRead      []QualitySource
	}
)

// SourceCitation is turn-local transport metadata derived only from trusted
// tool provenance. It is not a model-provided citation tag and is never stored
// with chat history. OfficialRelease tells IM rendering that the release URL
// was system-retrieved for this turn and may therefore be appended even when a
// model forgot to render an inline source handle.
type SourceCitation struct {
	KnowledgeBaseID string
	Repository      string
	URL             string
	Path            string
	Revision        string
	Citable         bool
	Title           string
	OfficialRelease bool
}

func SourceCitations(ctx context.Context) []SourceCitation {
	trace, ok := ctx.Value(retrievalTraceKey{}).(*RetrievalTrace)
	if !ok {
		return nil
	}
	trace.mu.Lock()
	defer trace.mu.Unlock()
	return append([]SourceCitation(nil), trace.sources...)
}

// WithRetrievalTrace starts a turn-local trace. This is never persisted to chat
// history and model text cannot mark a failed retrieval as successful.
func WithRetrievalTrace(ctx context.Context) context.Context {
	return context.WithValue(ctx, retrievalTraceKey{}, &RetrievalTrace{citationsEnabled: true})
}

// EnsureRetrievalTrace preserves the trace opened by the request owner and
// starts one only for a top-level turn that does not have it yet.
func EnsureRetrievalTrace(ctx context.Context) context.Context {
	if trace, ok := ctx.Value(retrievalTraceKey{}).(*RetrievalTrace); ok && trace != nil {
		return ctx
	}
	return WithRetrievalTrace(ctx)
}

// SetCitationRenderingEnabled records the resolved agent setting on the
// existing turn trace. IM owns the trace for the entire delivery lifecycle,
// while AgentQA resolves the effective setting later in the pipeline.
func SetCitationRenderingEnabled(ctx context.Context, enabled bool) {
	trace, ok := ctx.Value(retrievalTraceKey{}).(*RetrievalTrace)
	if !ok || trace == nil {
		return
	}
	trace.mu.Lock()
	trace.citationsEnabled = enabled
	trace.mu.Unlock()
}

// CitationRenderingEnabled defaults to true to preserve existing Octo source
// rendering for contexts that do not carry an IM retrieval trace.
func CitationRenderingEnabled(ctx context.Context) bool {
	trace, ok := ctx.Value(retrievalTraceKey{}).(*RetrievalTrace)
	if !ok || trace == nil {
		return true
	}
	trace.mu.Lock()
	defer trace.mu.Unlock()
	return trace.citationsEnabled
}

func retrievalReady(ctx context.Context) bool {
	trace, ok := ctx.Value(retrievalTraceKey{}).(*RetrievalTrace)
	if !ok {
		return false
	}
	trace.mu.Lock()
	defer trace.mu.Unlock()
	return trace.succeeded && !trace.failed
}

type trackedRetrieval struct {
	types.Tool
	kind string
}

// ToolRegistry checks this optional capability on the registered tool. Keep a
// wrapped source_browse read's larger, tool-enforced JSON budget intact.
func (t *trackedRetrieval) OutputLimitChars(args json.RawMessage) int {
	if provider, ok := t.Tool.(interface{ OutputLimitChars(json.RawMessage) int }); ok {
		return provider.OutputLimitChars(args)
	}
	return 0
}

func TrackRetrieval(tool types.Tool) types.Tool {
	if tool == nil {
		return nil
	}
	// Registration may call this for every tool. Business/thinking/formatting
	// results are not evidence of knowledge retrieval and retain their original
	// optional capabilities without wrapping.
	kind := retrieval.SuccessorToolName(tool.Name())
	switch kind {
	case retrieval.ToolSearchKnowledge, retrieval.ToolReadDocument, retrieval.ToolSourceBrowse,
		retrieval.ToolWikiSearch, retrieval.ToolWikiReadPage, retrieval.ToolGitHubReleaseLookup:
		return &trackedRetrieval{Tool: tool, kind: kind}
	default:
		return tool
	}
}

// RecordWikiEvidence adds server-verified Wiki reads discovered from shared
// team evidence to the current turn trace. This keeps durable child reads in
// QualityTurn even when the parent did not execute wiki_read_page itself.
func RecordWikiEvidence(ctx context.Context, evidence []types.WikiReadEvidence) {
	trace, ok := ctx.Value(retrievalTraceKey{}).(*RetrievalTrace)
	if !ok || trace == nil {
		return
	}
	trace.mu.Lock()
	defer trace.mu.Unlock()
	for _, ev := range evidence {
		recordWikiQualitySource(&trace.wikiRead, QualitySource{
			Library: ev.KnowledgeBaseID, WikiSlug: ev.Slug,
			Version: ev.Version, Digest: ev.ContentDigest,
		})
	}
}

func recordWikiQualitySource(sources *[]QualitySource, item QualitySource) {
	if !slices.Contains(*sources, item) {
		*sources = append(*sources, item)
	}
}

func (t *trackedRetrieval) Cleanup(ctx context.Context) {
	if cleanable, ok := t.Tool.(types.Cleanable); ok {
		cleanable.Cleanup(ctx)
	}
}

func (t *trackedRetrieval) Execute(ctx context.Context, args json.RawMessage) (result *types.ToolResult, err error) {
	if trace, ok := ctx.Value(retrievalTraceKey{}).(*RetrievalTrace); ok {
		// If execution panics, the registry recovers it as a failed call.
		// Record the missing result here without intercepting that recovery.
		defer func() { t.record(trace, args, result, err) }()
	}
	return t.Tool.Execute(ctx, args)
}

func (t *trackedRetrieval) record(trace *RetrievalTrace, args json.RawMessage, result *types.ToolResult, err error) {
	trace.mu.Lock()
	defer trace.mu.Unlock()

	succeeded := err == nil && result != nil && result.Success
	if t.kind != retrieval.ToolGitHubReleaseLookup {
		switch {
		case !succeeded || hasPartialFailures(result.Data):
			trace.failed = true
		case t.countsAsCompletedSearch(result):
			trace.succeeded = true
		}
	}
	if !succeeded {
		return
	}
	switch t.kind {
	case retrieval.ToolWikiReadPage:
		if evidence, ok := result.Data["read_evidence"].([]types.WikiReadEvidence); ok && len(evidence) > 0 {
			for _, ev := range evidence {
				item := QualitySource{Library: ev.KnowledgeBaseID, WikiSlug: ev.Slug, Version: ev.Version, Digest: ev.ContentDigest}
				recordWikiQualitySource(&trace.wikiRead, item)
			}
			break
		}
		read, _ := result.Data["read_kbs"].(map[string][]string)
		slugs := make([]string, 0, len(read))
		for slug := range read {
			slugs = append(slugs, slug)
		}
		sort.Strings(slugs)
		for _, slug := range slugs {
			for _, id := range read[slug] {
				item := QualitySource{Library: id, WikiSlug: slug}
				recordWikiQualitySource(&trace.wikiRead, item)
			}
		}
	case retrieval.ToolSourceBrowse:
		var input struct {
			Action string `json:"action"`
		}
		if json.Unmarshal(args, &input) == nil && input.Action == "read" {
			citation, ok := result.Data[types.SourceBrowseCitationDataKey].(types.SourceBrowseCitation)
			if ok && citation.KnowledgeBaseID != "" && citation.URL != "" && citation.Path != "" {
				trace.sources = append(trace.sources, SourceCitation{
					KnowledgeBaseID: citation.KnowledgeBaseID,
					Repository:      citation.Repository,
					URL:             citation.URL,
					Path:            citation.Path,
					Revision:        citation.Revision,
					Citable:         citation.Citable,
				})
			}
		}
	case retrieval.ToolGitHubReleaseLookup:
		if citation, ok := githubReleaseCitation(result); ok {
			trace.sources = append(trace.sources, SourceCitation{
				KnowledgeBaseID: citation.KnowledgeBaseID,
				URL:             citation.URL,
				Title:           citation.Repository + " · " + citation.TagName,
				OfficialRelease: true,
			})
		}
	case retrieval.ToolReadDocument:
		for _, ref := range result.ResultSources {
			if ref == nil || ref.KnowledgeBaseID == "" || ref.KnowledgeID == "" ||
				ref.ResultDocumentVersion == "" || ref.ResultDocumentDigest == "" ||
				!types.ValidateDocumentPages(ref.ResultDocumentPages) {
				continue
			}
			recordDocumentQualitySource(&trace.documentRead, QualitySource{
				Library: ref.KnowledgeBaseID, DocumentID: ref.KnowledgeID,
				DocumentVersion: ref.ResultDocumentVersion, DocumentDigest: ref.ResultDocumentDigest,
				DocumentPages: ref.ResultDocumentPages,
			})
		}
	}
}

// A search can return useful passages from some targets while others failed.
// Preserve its successful result for the caller, but latch the trace failure.
func hasPartialFailures(data map[string]any) bool {
	// Older tools omit this field. Once supplied, only a non-empty set of
	// completed searches can support an absence claim, including after JSON replay.
	if raw, exists := data["retrieval_status"]; exists {
		switch statuses := raw.(type) {
		case map[string]string:
			if !completeSources(statuses) {
				return true
			}
		case map[string]any:
			if !completeSources(statuses) {
				return true
			}
		default:
			return true
		}
	}
	// An embedding outage can degrade hybrid retrieval to keyword-only.
	// Explicit keyword/semantic requests on single-index KBs are normal.
	if data["requested_mode"] == "hybrid" && data["mode_fallbacks"] != nil {
		return true
	}
	if complete, ok := data["complete"].(bool); ok && !complete {
		return true
	}
	if truncated, _ := data["truncated"].(bool); truncated {
		return true
	}
	if omitted, _ := data["omitted_for_budget"].(int); omitted > 0 {
		return true
	}
	for _, key := range []string{"truncated_slugs", "omitted_slugs"} {
		if pages, _ := data[key].([]string); len(pages) > 0 {
			return true
		}
	}
	switch audit := data[types.SourceBrowseSearchDataKey].(type) {
	case types.SourceBrowseSearchAudit:
		if !audit.Complete {
			return true
		}
	case *types.SourceBrowseSearchAudit:
		if audit == nil || !audit.Complete {
			return true
		}
	}
	switch failures := data["partial_failures"].(type) {
	case nil:
		return false
	case []string:
		return len(failures) > 0
	case []any:
		return len(failures) > 0
	default:
		return true
	}
}

func completeSources[T any](statuses map[string]T) bool {
	for id, value := range statuses {
		status, _ := any(value).(string)
		if id == "" || (status != "ok" && status != "empty") {
			return false
		}
	}
	return len(statuses) > 0
}

func (t *trackedRetrieval) countsAsCompletedSearch(result *types.ToolResult) bool {
	switch t.kind {
	case retrieval.ToolSearchKnowledge, retrieval.ToolWikiSearch:
		// Zero hits still establish that the query ran.
		return true
	case retrieval.ToolReadDocument, retrieval.ToolWikiReadPage:
		return retrieval.HasDocumentEvidence(t.Name(), result.Output, result.Data)
	case retrieval.ToolSourceBrowse:
		// Only a trusted audit of a complete search qualifies. Catalog,
		// tree and single-file reads are navigation, even with citations.
		switch audit := result.Data[types.SourceBrowseSearchDataKey].(type) {
		case types.SourceBrowseSearchAudit:
			return audit.Complete
		case *types.SourceBrowseSearchAudit:
			return audit != nil && audit.Complete
		}
	}
	return false
}

func githubReleaseCitation(result *types.ToolResult) (types.GitHubReleaseCitation, bool) {
	if result == nil || !result.Success || result.Data == nil {
		return types.GitHubReleaseCitation{}, false
	}
	raw, ok := result.Data[types.GitHubReleaseCitationDataKey]
	if !ok {
		return types.GitHubReleaseCitation{}, false
	}
	var citation types.GitHubReleaseCitation
	switch value := raw.(type) {
	case types.GitHubReleaseCitation:
		citation = value
	case *types.GitHubReleaseCitation:
		if value == nil {
			return types.GitHubReleaseCitation{}, false
		}
		citation = *value
	default:
		return types.GitHubReleaseCitation{}, false
	}
	if citation.KnowledgeBaseID == "" || citation.DataSourceID == "" || citation.Repository == "" || citation.TagName == "" || citation.URL == "" ||
		citation.PublishedAt.IsZero() || citation.CheckedAt.IsZero() {
		return types.GitHubReleaseCitation{}, false
	}
	return citation, true
}
