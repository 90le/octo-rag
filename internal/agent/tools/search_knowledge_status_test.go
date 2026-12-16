package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	apperrors "github.com/Tencent/WeKnora/internal/errors"
	"github.com/Tencent/WeKnora/internal/modelcontext"
	"github.com/Tencent/WeKnora/internal/reranking"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

type statusSearchService struct {
	stubKnowledgeBaseService
	lookedUp []string
	hits     map[string][]*types.SearchResult
}

func (s *statusSearchService) GetKnowledgeBasesByIDsOnly(_ context.Context, ids []string) ([]*types.KnowledgeBase, error) {
	s.lookedUp = ids
	kbs := make([]*types.KnowledgeBase, 0, len(ids))
	for _, id := range ids {
		kbs = append(kbs, kbWithIndexes(id, true, true, ""))
	}
	return kbs, nil
}

func (s *statusSearchService) ResolveEmbeddingModelKeys(_ context.Context, kbs []*types.KnowledgeBase) map[string]string {
	keys := make(map[string]string)
	for _, kb := range kbs {
		keys[kb.ID] = kb.ID
	}
	return keys
}

func (s *statusSearchService) HybridSearch(_ context.Context, id string, _ types.SearchParams) ([]*types.SearchResult, error) {
	switch id {
	case "timeout":
		return nil, context.DeadlineExceeded
	case "revoked":
		return nil, apperrors.NewForbiddenError("classified title, secret document ID, hidden contents")
	}
	return s.hits[id], nil
}

func statusTargets(ids ...string) types.SearchTargets {
	var targets types.SearchTargets
	for _, id := range ids {
		targets = append(targets, &types.SearchTarget{Type: types.SearchTargetTypeKnowledgeBase, KnowledgeBaseID: id, TenantID: 1})
	}
	return targets
}

func TestSearchPerSourceStatus(t *testing.T) {
	for _, tc := range []struct {
		name   string
		ids    []string
		want   map[string]string
		limit  int
		budget int
	}{
		{"ok and empty", []string{"good", "none"}, map[string]string{"good": "ok", "none": "empty"}, 5, 0},
		{"ok and error", []string{"good", "timeout"}, map[string]string{"good": "ok", "timeout": "error"}, 5, 0},
		{"empty and error", []string{"none", "timeout"}, map[string]string{"none": "empty", "timeout": "error"}, 5, 0},
		{"ok and denied", []string{"good", "kb://987"}, map[string]string{"good": "ok", "kb://987": "denied"}, 5, 0},
		{"revoked", []string{"good", "revoked"}, map[string]string{"good": "ok", "revoked": "denied"}, 5, 0},
		{"limit drops source", []string{"good", "long"}, map[string]string{"good": "ok", "long": "truncated"}, 1, 0},
		{"budget drops source", []string{"good", "long"}, map[string]string{"good": "ok", "long": "truncated"}, 5, 1800},
		{"limit drops part", []string{"long"}, map[string]string{"long": "truncated"}, 1, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc := &statusSearchService{hits: map[string][]*types.SearchResult{
				"good": {{ID: "good-row", KnowledgeID: "good-doc", KnowledgeBaseID: "good", Content: "verified policy", Score: 1}},
				"long": {
					{ID: "long-one", KnowledgeID: "long-doc", KnowledgeBaseID: "long", Content: strings.Repeat("lengthy evidence ", 500), Score: .6},
					{ID: "long-two", KnowledgeID: "long-doc", KnowledgeBaseID: "long", ChunkIndex: 1, Content: "extra paragraph", Score: .5},
				},
				"kb://987": {{ID: "secret document ID", KnowledgeBaseID: "kb://987", KnowledgeTitle: "classified title", Content: "hidden contents"}},
			}}
			tool := NewSearchKnowledgeTool(svc, nil, nil, statusTargets("good", "none", "timeout", "revoked", "long"), nil, nil)
			args, err := json.Marshal(SearchKnowledgeInput{Query: "policy", Mode: "keyword", KnowledgeBaseIDs: tc.ids, Limit: tc.limit})
			require.NoError(t, err)
			ctx := context.Background()
			if tc.budget > 0 {
				ctx = WithOutputBudget(ctx, tc.budget)
			}
			res, err := tool.Execute(ctx, args)
			require.NoError(t, err)
			require.True(t, res.Success)
			require.Equal(t, tc.want, res.Data["retrieval_status"])
			require.NotContains(t, svc.lookedUp, "kb://987")
			encoded, err := json.Marshal(res)
			require.NoError(t, err)
			for _, secret := range []string{"classified title", "hidden contents", "secret document ID"} {
				require.NotContains(t, string(encoded), secret)
			}
			view := modelcontext.NewRegistry(true).ModelToolResultForTool("search_knowledge", res)
			for _, status := range tc.want {
				require.Contains(t, res.Output, `status="`+status+`"`)
				require.Contains(t, view, `status="`+status+`"`)
				if status != "ok" && status != "empty" {
					require.Contains(t, view, "only from verified passages")
					require.NotContains(t, view, "No chunk contains these exact terms")
				}
			}
			if tc.budget > 0 {
				require.Equal(t, 2, res.Data["omitted_for_budget"])
				require.Equal(t, map[string]int{"good": 1}, res.Data["kb_counts"])
			}
		})
	}
}

func TestSearchDeniedOnlyAndMisroutedRows(t *testing.T) {
	svc := &statusSearchService{hits: map[string][]*types.SearchResult{
		"allowed": {{KnowledgeBaseID: "private-id", KnowledgeID: "secret-doc", KnowledgeTitle: "secret title", Content: "secret text"}},
	}}
	tool := NewSearchKnowledgeTool(svc, nil, nil, statusTargets("allowed"), nil, nil)
	denied, err := tool.Execute(context.Background(), json.RawMessage(`{"query":"q","knowledge_base_ids":["kb://44"]}`))
	require.Error(t, err)
	require.False(t, denied.Success)
	require.Empty(t, svc.lookedUp)
	require.Equal(t, map[string]string{"kb://44": "denied"}, denied.Data["retrieval_status"])
	require.NotContains(t, denied.Output, "allowed")
	res, err := tool.Execute(context.Background(), json.RawMessage(`{"query":"q","mode":"keyword"}`))
	require.NoError(t, err)
	require.Equal(t, map[string]string{"allowed": "error"}, res.Data["retrieval_status"])
	require.Empty(t, res.Data["results"])
	raw, err := json.Marshal(res)
	require.NoError(t, err)
	require.NotContains(t, string(raw), "secret")
	require.NotContains(t, string(raw), "private-id")
}

func TestSearchRerankCandidateCapIsPerSource(t *testing.T) {
	tool := newRerankTestTool(&stubReranker{})
	tool.statuses = map[string]string{"scored": "empty", "skipped": "empty"}
	var rows []*searchResultWithMeta
	for i := 0; i <= reranking.DefaultMaxCandidates; i++ {
		id := "scored"
		if i == reranking.DefaultMaxCandidates {
			id = "skipped"
		}
		rows = append(rows, &searchResultWithMeta{KnowledgeBaseID: id, SearchResult: &types.SearchResult{
			Content: fmt.Sprintf("passage %d", i), Score: 1 - float64(i)/1000,
		}})
	}
	_, err := tool.rerankResults(context.Background(), "q", rows, false)
	require.NoError(t, err)
	require.Equal(t, map[string]string{"scored": "empty", "skipped": "truncated"}, tool.statuses)
}

func TestSearchImageStatusAndProvenance(t *testing.T) {
	svc := &statusSearchService{hits: map[string][]*types.SearchResult{
		"one": {{
			ID: "image-a", KnowledgeID: "doc", KnowledgeBaseID: "one", KnowledgeFilename: "chart.pdf", Score: 1,
			KnowledgeCustomMetadata: "status: expired", ImageInfo: `[{"url":"resource://ChartImageHandle123456","caption":"chart"}]`,
		}},
		"two": {{
			ID: "image-b", KnowledgeID: "other", KnowledgeBaseID: "two", Score: .5,
			ImageInfo: `[{"url":"resource://ProductUIHandle1234567","caption":"product"}]`,
		}},
	}}
	tool := NewSearchKnowledgeTool(svc, nil, nil, statusTargets("one", "two"), nil, nil)
	res, err := tool.Execute(context.Background(), json.RawMessage(`{"query":"chart","mode":"keyword","asset_type":"image","limit":1}`))
	require.NoError(t, err)
	require.Equal(t, map[string]string{"one": "ok", "two": "truncated"}, res.Data["retrieval_status"])
	require.Equal(t, 1, res.Data["count"])
	require.Contains(t, res.Output, `effective_status="expired"`)
	require.Contains(t, res.Output, "chart.pdf")
	require.NotContains(t, res.Output, "ProductUIHandle")
	require.Len(t, res.Data["results"], 1)
}

func TestSearchDocumentProvenance(t *testing.T) {
	for _, tc := range []struct {
		meta, version, updated, status string
	}{
		{"version: v3\nupdated_at: 2025-02-10\nstatus: active", "v3", "2025-02-10", "active"},
		{`{"version":2,"updated_at":"2024-01-01","effective_status":"expired"}`, "2", "2024-01-01", "expired"},
		{"status: expired", "unknown", "unknown", "expired"},
		{"status: superseded", "unknown", "unknown", "expired"},
		{"status: deprecated", "unknown", "unknown", "expired"},
		{"status: invalidated", "unknown", "unknown", "expired"},
		{"effective_status: active\nsuperseded_by: v3", "unknown", "unknown", "expired"},
		{"status: active\nvalid_until: 2001-01-01", "unknown", "unknown", "expired"},
		{`{"expires_at":"2001-01-01T12:00:00+08:00"}`, "unknown", "unknown", "expired"},
		{"", "unknown", "unknown", "unknown"},
	} {
		t.Run(tc.meta, func(t *testing.T) {
			hit := &types.SearchResult{
				ID: "chunk-a", KnowledgeID: "doc-a", KnowledgeTitle: "Terms", KnowledgeFilename: "terms.pdf",
				ChunkIndex: 72, KnowledgeCustomMetadata: tc.meta, Content: "Terms and conditions",
			}
			if tc.status == "active" {
				hit.SourceLocators = types.SourceLocators{{Type: "pdf", Page: 6, SourceID: "internal-block"}}
			}
			result := (&SearchKnowledgeTool{}).formatOutput(context.Background(), []*searchResultWithMeta{
				{SearchResult: hit, KnowledgeBaseID: "library"},
			}, []string{"library"}, "terms", "hybrid")
			row := result.Data["results"].([]map[string]any)[0]
			require.Equal(t, tc.version, row["version"])
			require.Equal(t, tc.updated, row["updated_at"])
			require.Equal(t, tc.status, row["effective_status"])
			require.Equal(t, "terms.pdf", row["knowledge_filename"])
			require.Contains(t, result.Output, `effective_status="`+tc.status+`"`)
			if tc.status == "active" {
				require.Equal(t, hit.SourceLocators, row["source_locators"])
				require.Contains(t, result.Output, "page")
				require.NotContains(t, result.Output, "internal-block")
			} else {
				require.NotContains(t, row, "source_locators")
				require.Contains(t, result.Output, `source_locators="unknown"`)
				require.NotContains(t, result.Output, "page")
			}
		})
	}
}
