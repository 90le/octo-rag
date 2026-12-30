package delivery

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/Tencent/WeKnora/internal/agent/retrieval"
	"github.com/Tencent/WeKnora/internal/agent/tools"
	"github.com/Tencent/WeKnora/internal/octobusiness/shared"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
)

type fusionTraceTool struct {
	types.Tool
	name   string
	result *types.ToolResult
}

func (t fusionTraceTool) Name() string { return t.name }
func (t fusionTraceTool) Execute(context.Context, json.RawMessage) (*types.ToolResult, error) {
	return t.result, nil
}

func TestGraphLinkedWikiTrace(t *testing.T) {
	ctx := shared.WithRetrievalTrace(t.Context())
	ev := types.WikiReadEvidence{KnowledgeBaseID: "kb", Slug: "acme", Version: 3, ContentDigest: types.WikiContentDigest("private")}
	tool := TrackRetrieval(fusionTraceTool{name: toolQueryKnowledgeGraph, result: &types.ToolResult{
		Success: true, Data: map[string]interface{}{"read_evidence": []types.WikiReadEvidence{ev, ev}, "found_kbs": map[string][]string{"untrusted": {"kb"}}},
	}})
	_, err := tool.Execute(ctx, nil)
	require.NoError(t, err)
	shared.RecordQualityTurn(ctx, nil, false)
	var turn shared.QualityTurn
	require.NoError(t, json.Unmarshal([]byte(shared.EncodedQualityTurn(ctx)), &turn))
	require.Equal(t, []shared.QualitySource{{Library: "kb", WikiSlug: "acme", Version: 3, Digest: ev.ContentDigest}}, turn.Sources)
}

func TestWikiSearchRecordsReadEvidence(t *testing.T) {
	ctx := shared.WithRetrievalTrace(t.Context())
	ev := types.WikiReadEvidence{KnowledgeBaseID: "kb", Slug: "guide", Version: 2, ContentDigest: types.WikiContentDigest("summary body")}
	tool := TrackRetrieval(fusionTraceTool{name: retrieval.ToolWikiSearch, result: &types.ToolResult{
		Success: true, Data: map[string]interface{}{"read_evidence": []types.WikiReadEvidence{ev, ev}},
	}})
	_, err := tool.Execute(ctx, nil)
	require.NoError(t, err)
	shared.RecordQualityTurn(ctx, nil, false)
	var turn shared.QualityTurn
	require.NoError(t, json.Unmarshal([]byte(shared.EncodedQualityTurn(ctx)), &turn))
	require.Equal(t, []shared.QualitySource{{Library: "kb", WikiSlug: "guide", Version: 2, Digest: ev.ContentDigest}}, turn.Sources)
}

func TestWikiGraphIncompleteRetrievalKeepsPage(t *testing.T) {
	for name, data := range map[string]map[string]interface{}{
		"lookup-error": {"partial_failures": []string{toolQueryKnowledgeGraph}},
		"truncated":    {"related_graph_relations_truncated": true},
	} {
		t.Run(name, func(t *testing.T) {
			data["found_kbs"] = map[string][]string{"guide": {"kb"}}
			require.True(t, hasPartialFailures(data))
			ctx := shared.WithRetrievalTrace(t.Context())
			result, err := TrackRetrieval(fusionTraceTool{name: retrieval.ToolWikiReadPage, result: &types.ToolResult{
				Success: true, Output: "<wiki_page>verified body</wiki_page>", Data: data,
			}}).Execute(ctx, nil)
			require.NoError(t, err)
			require.True(t, result.Success)
			require.Contains(t, result.Output, "verified body")
			shared.RecordQualityTurn(ctx, nil, false)
			require.Contains(t, shared.EncodedQualityTurn(ctx), "retrieval_warning")
		})
	}
}

func TestWikiGraphMissingWitnessMarksTruncation(t *testing.T) {
	ctx := shared.WithRetrievalTrace(t.Context())
	_, err := TrackRetrieval(fusionTraceTool{name: retrieval.ToolWikiReadPage, result: &types.ToolResult{
		Success: true, Data: map[string]interface{}{"related_graph_relations": []map[string]string{{"source": "A", "target": "B"}}},
	}}).Execute(ctx, nil)
	require.NoError(t, err)
	shared.RecordQualityTurn(ctx, nil, false)
	var turn shared.QualityTurn
	require.NoError(t, json.Unmarshal([]byte(shared.EncodedQualityTurn(ctx)), &turn))
	require.True(t, turn.Truncated)
}

func TestWikiGraphWitnessBudget(t *testing.T) {
	for _, tc := range []struct {
		name        string
		count, size int
		overflow    bool
	}{
		{"ordinary citations yield to graph proofs", 1, 1, false},
		{"count overflow", shared.QualityTurnMaxSources + 1, 1, true},
		{"byte overflow", 150, 500, true},
		{"invalid witness", 1, 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := shared.WithRetrievalTrace(t.Context())
			trace, ok := shared.RetrievalTraceFromContext(ctx)
			require.True(t, ok)
			for i := range tc.count {
				ref := &types.SearchResult{ID: fmt.Sprintf("w-%d-%s", i, strings.Repeat("x", tc.size)), KnowledgeID: "doc", KnowledgeBaseID: "kb", Content: "witness"}
				if tc.size == 0 {
					ref.Content = ""
				}
				trace.AddGraphWitnesses(types.References{ref, ref})
			}
			var citations types.References
			if !tc.overflow {
				for i := range shared.QualityTurnMaxSources {
					citations = append(citations, &types.SearchResult{ID: fmt.Sprintf("citation-%d", i), KnowledgeBaseID: "kb"})
				}
			}
			shared.RecordQualityTurn(ctx, citations, false)
			raw := shared.EncodedQualityTurn(ctx)
			require.LessOrEqual(t, len(raw), shared.QualityTurnMaxBytes)
			var turn shared.QualityTurn
			require.NoError(t, json.Unmarshal([]byte(raw), &turn))
			require.LessOrEqual(t, len(turn.Sources), shared.QualityTurnMaxSources)
			require.Equal(t, tc.overflow, turn.Truncated)
			if tc.overflow {
				require.ErrorIs(t, VerifyIMSourceEvidence(ctx, nil, shared.SourceEvidenceCheck{TenantID: 1, QualityJSON: raw, RequireSources: true}), shared.ErrSourceEvidenceDenied)
			} else {
				require.Contains(t, raw, "w-0-x")
			}
		})
	}
}

func TestGraphOmissionsPreventRetrievalReady(t *testing.T) {
	for _, key := range []string{"query_terms_omitted", "relations_omitted", "graph_chunks_omitted"} {
		t.Run(key, func(t *testing.T) {
			for _, n := range []any{1, float64(2), 0, float64(0)} {
				ctx := shared.WithRetrievalTrace(t.Context())
				data := map[string]any{key: n}
				_, err := TrackRetrieval(fusionTraceTool{name: toolQueryKnowledgeGraph, result: &types.ToolResult{Success: true, Data: data}}).Execute(ctx, nil)
				require.NoError(t, err)
				omitted := n == 1 || n == float64(2)
				require.Equal(t, omitted, hasPartialFailures(data))
				require.Equal(t, !omitted, shared.RetrievalReady(ctx))
			}
		})
	}
}

func TestGraphNotQueriedIsIncomplete(t *testing.T) {
	ctx := shared.WithRetrievalTrace(t.Context())
	result := &types.ToolResult{Success: true, Data: map[string]any{"graph_not_queried": true}}
	tool := TrackRetrieval(fusionTraceTool{name: toolQueryKnowledgeGraph, result: result})
	_, err := tool.Execute(ctx, nil)
	require.NoError(t, err)
	require.False(t, shared.RetrievalReady(ctx))
	require.False(t, tool.(*trackedRetrieval).countsAsCompletedSearch(result))
	shared.RecordQualityTurn(ctx, nil, false)
	require.Contains(t, shared.EncodedQualityTurn(ctx), "retrieval_warning")
}

type traceWikiPages struct {
	interfaces.WikiPageService
	page *types.WikiPage
}

func (w traceWikiPages) GetPageBySlug(context.Context, string, string) (*types.WikiPage, error) {
	return w.page, nil
}

func (w traceWikiPages) SearchPages(context.Context, string, string, int) ([]*types.WikiPage, error) {
	return []*types.WikiPage{w.page}, nil
}

type traceWikiDocs struct{ interfaces.KnowledgeService }

func (traceWikiDocs) GetKnowledgeBatch(context.Context, uint64, []string) ([]*types.Knowledge, error) {
	return []*types.Knowledge{{ID: "doc", TenantID: 1, KnowledgeBaseID: "kb", EnableStatus: "enabled"}}, nil
}

func TestWikiToolTraceCarriesSourceIDsAcrossRefresh(t *testing.T) {
	page := &types.WikiPage{
		ID: "wiki", TenantID: 1, KnowledgeBaseID: "kb", Slug: "guide", Title: "guide", PageType: "concept", Status: types.WikiPageStatusPublished,
		Version: 2, Content: "guide content", SourceRefs: types.StringArray{"doc|label"},
	}
	pages := traceWikiPages{page: page}
	scopes := tools.NewWikiScopesFromKBIDs([]string{"kb"})
	for _, tc := range []struct {
		tool types.Tool
		args string
	}{
		{tools.NewWikiReadPageTool(pages, traceWikiDocs{}, scopes, nil), "{\"slugs\":[\"guide\"]}"},
		{tools.NewWikiSearchTool(pages, traceWikiDocs{}, scopes, nil), "{\"query\":\"guide\"}"},
	} {
		t.Run(tc.tool.Name(), func(t *testing.T) {
			ctx := shared.WithRetrievalTrace(t.Context())
			got, err := TrackRetrieval(tc.tool).Execute(ctx, json.RawMessage(tc.args))
			require.NoError(t, err)
			require.True(t, got.Success, got.Error)
			shared.RecordQualityTurn(ctx, nil, false)
			var turn shared.QualityTurn
			require.NoError(t, json.Unmarshal([]byte(shared.EncodedQualityTurn(ctx)), &turn))
			require.Len(t, turn.Sources, 1)
			require.Equal(t, "[\"doc\"]", turn.Sources[0].SourceDocs)
		})
	}
}
