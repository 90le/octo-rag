package delivery

import (
	"context"
	"encoding/json"
	"sort"

	"github.com/Tencent/WeKnora/internal/agent/retrieval"
	"github.com/Tencent/WeKnora/internal/octobusiness/shared"
	"github.com/Tencent/WeKnora/internal/types"
)

const toolQueryKnowledgeGraph = "query_knowledge_graph"

type trackedRetrieval struct {
	types.Tool
	kind string
}

// OutputLimitChars executes the OutputLimitChars operation on trackedRetrieval.
func (t *trackedRetrieval) OutputLimitChars(args json.RawMessage) int {
	if provider, ok := t.Tool.(interface{ OutputLimitChars(json.RawMessage) int }); ok {
		return provider.OutputLimitChars(args)
	}
	return 0
}

// TrackRetrieval implements the TrackRetrieval operation.
func TrackRetrieval(tool types.Tool) types.Tool {
	if tool == nil {
		return nil
	}
	kind := retrieval.SuccessorToolName(tool.Name())
	switch kind {
	case retrieval.ToolSearchKnowledge, retrieval.ToolReadDocument, retrieval.ToolSourceBrowse,
		retrieval.ToolWikiSearch, retrieval.ToolWikiReadPage, retrieval.ToolGitHubReleaseLookup, toolQueryKnowledgeGraph:
		return &trackedRetrieval{Tool: tool, kind: kind}
	default:
		return tool
	}
}

// Cleanup executes the Cleanup operation on trackedRetrieval.
func (t *trackedRetrieval) Cleanup(ctx context.Context) {
	if cleanable, ok := t.Tool.(types.Cleanable); ok {
		cleanable.Cleanup(ctx)
	}
}

// Execute runs the tool with the supplied arguments.
func (t *trackedRetrieval) Execute(ctx context.Context, args json.RawMessage) (result *types.ToolResult, err error) {
	if trace, ok := shared.RetrievalTraceFromContext(ctx); ok && trace != nil {
		if t.kind == retrieval.ToolWikiReadPage || t.kind == toolQueryKnowledgeGraph {
			ctx = types.WithWikiGraphTrace(ctx)
		}
		defer func() { t.record(trace, args, result, err) }()
	}
	return t.Tool.Execute(ctx, args)
}

func (t *trackedRetrieval) record(trace *shared.RetrievalTrace, args json.RawMessage, result *types.ToolResult, err error) {
	succeeded := err == nil && result != nil && result.Success
	if t.kind != retrieval.ToolGitHubReleaseLookup {
		incomplete := !succeeded || hasPartialFailures(result.Data)
		if succeeded && t.kind == toolQueryKnowledgeGraph {
			failures, _ := result.Data["errors"].([]string)
			incomplete = incomplete || result.Data["graph_not_queried"] == true || result.Data["graph_unavailable"] == true || len(failures) > 0 || result.Data["graph_backend_truncated"] == true || result.Data["graph_validation_truncated"] == true
		}
		trace.RecordOutcome(succeeded, incomplete, succeeded && t.countsAsCompletedSearch(result))
	}
	if !succeeded {
		return
	}
	switch t.kind {
	case retrieval.ToolWikiSearch:
		if evidence, ok := result.Data["read_evidence"].([]types.WikiReadEvidence); ok && len(evidence) > 0 {
			for _, ev := range evidence {
				trace.AddWikiRead(shared.QualitySource{
					Library: ev.KnowledgeBaseID, WikiSlug: ev.Slug,
					Version: ev.Version, Digest: ev.ContentDigest, SourceDocs: ev.SourceDocs,
				})
			}
		}
	case retrieval.ToolWikiReadPage, toolQueryKnowledgeGraph:
		refs, ok := result.Data["related_graph_evidence"].(types.References)
		delete(result.Data, "related_graph_evidence")
		if ok || (t.kind == retrieval.ToolWikiReadPage && result.Data["related_graph_relations"] != nil) {
			trace.AddGraphWitnesses(refs)
		}
		if evidence, ok := result.Data["read_evidence"].([]types.WikiReadEvidence); ok && len(evidence) > 0 {
			for _, ev := range evidence {
				trace.AddWikiRead(shared.QualitySource{
					Library: ev.KnowledgeBaseID, WikiSlug: ev.Slug,
					Version: ev.Version, Digest: ev.ContentDigest, SourceDocs: ev.SourceDocs,
				})
			}
			break
		}
		if t.kind != retrieval.ToolWikiReadPage {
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
				trace.AddWikiRead(shared.QualitySource{Library: id, WikiSlug: slug})
			}
		}
	case retrieval.ToolSourceBrowse:
		var input struct {
			Action string `json:"action"`
		}
		if json.Unmarshal(args, &input) == nil && input.Action == "read" {
			citation, ok := result.Data[types.SourceBrowseCitationDataKey].(types.SourceBrowseCitation)
			if ok && citation.KnowledgeBaseID != "" && citation.URL != "" && citation.Path != "" {
				trace.AddSourceCitation(shared.SourceCitation{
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
			trace.AddSourceCitation(shared.SourceCitation{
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
			trace.AddDocumentRead(shared.QualitySource{
				Library: ref.KnowledgeBaseID, DocumentID: ref.KnowledgeID,
				DocumentVersion: ref.ResultDocumentVersion, DocumentDigest: ref.ResultDocumentDigest,
				DocumentPages: ref.ResultDocumentPages,
			})
		}
	}
}

func hasPartialFailures(data map[string]any) bool {
	for _, key := range []string{"query_terms_omitted", "relations_omitted", "graph_chunks_omitted"} {
		switch n := data[key].(type) {
		case int:
			if n > 0 {
				return true
			}
		case float64:
			if n > 0 {
				return true
			}
		}
	}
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
	if data["requested_mode"] == "hybrid" && data["mode_fallbacks"] != nil {
		return true
	}
	if complete, ok := data["complete"].(bool); ok && !complete {
		return true
	}
	if truncated, _ := data["related_graph_relations_truncated"].(bool); truncated {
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
	case toolQueryKnowledgeGraph:
		return result.Data["graph_unavailable"] != true && result.Data["graph_not_queried"] != true
	case retrieval.ToolSearchKnowledge, retrieval.ToolWikiSearch:
		return true
	case retrieval.ToolReadDocument, retrieval.ToolWikiReadPage:
		return retrieval.HasDocumentEvidence(t.Name(), result.Output, result.Data)
	case retrieval.ToolSourceBrowse:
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
