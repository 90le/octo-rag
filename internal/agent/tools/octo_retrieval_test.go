package tools

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/Tencent/WeKnora/internal/agent/retrieval"
	"github.com/Tencent/WeKnora/internal/config"
	"github.com/Tencent/WeKnora/internal/octobusiness"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

type octoRetrievalKB struct{ stubKnowledgeBaseService }

func (*octoRetrievalKB) HybridSearch(_ context.Context, kb string, _ types.SearchParams) ([]*types.SearchResult, error) {
	switch kb {
	case "offline":
		return nil, errors.New("index unavailable")
	case "hit":
		return []*types.SearchResult{{
			ID: "chunk-1", KnowledgeID: "doc-1", KnowledgeBaseID: kb, Content: "refund policy", Score: 1,
		}}, nil
	}
	return nil, nil
}

func TestOctoRegisteredRetrieval(t *testing.T) {
	// Distinct tag-scoped targets force the real search tool to make two
	// independent calls even when their embedding models are identical.
	target := func(kb string) *types.SearchTarget {
		return &types.SearchTarget{
			Type: types.SearchTargetTypeKnowledgeBase, KnowledgeBaseID: kb, TenantID: 1, TagIDs: []string{"tag"},
		}
	}
	for _, tc := range []struct {
		name                   string
		targets                types.SearchTargets
		success, partial, body bool
		status                 string
	}{
		{"zero hits", types.SearchTargets{target("online")}, true, false, false, "retrieved"},
		{"all failed", types.SearchTargets{target("offline")}, false, false, false, "retrieval_warning"},
		{"partial", types.SearchTargets{target("online"), target("offline")}, true, true, false, "retrieval_warning"},
		{"partial with body", types.SearchTargets{target("hit"), target("offline")}, true, true, true, "retrieval_warning"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tool := NewSearchKnowledgeTool(
				&octoRetrievalKB{}, nil, nil, tc.targets, nil,
				&config.Config{Conversation: &config.ConversationConfig{}},
			)
			registry := NewToolRegistry()
			registry.RegisterTool(octobusiness.TrackRetrieval(tool))
			ctx := octobusiness.WithRetrievalTrace(context.Background())
			result, err := registry.ExecuteTool(ctx, ToolSearchKnowledge, json.RawMessage(`{"query":"refund policy"}`))
			require.NoError(t, err)
			require.Equal(t, tc.success, result.Success, result.Error)
			if tc.partial {
				require.NotEmpty(t, result.Data["partial_failures"])
			} else if tc.success {
				require.Equal(t, 0, result.Data["count"])
			}
			require.Equal(t, tc.body, retrieval.HasDocumentEvidence(ToolSearchKnowledge, result.Output, result.Data))
			assertOctoQualityStatus(ctx, t, tc.status)
		})
	}

	t.Run("registry recovery", func(t *testing.T) {
		registry := NewToolRegistry()
		tool := &panickingTool{BaseTool: NewBaseTool(ToolSearchKnowledge, "", json.RawMessage(`{"type":"object"}`))}
		registry.RegisterTool(octobusiness.TrackRetrieval(tool))
		ctx := octobusiness.WithRetrievalTrace(context.Background())
		result, err := registry.ExecuteTool(ctx, ToolSearchKnowledge, json.RawMessage(`{}`))
		require.Error(t, err)
		require.False(t, result.Success)
		assertOctoQualityStatus(ctx, t, "retrieval_warning")
	})

	t.Run("read document", func(t *testing.T) {
		tool, _ := newReadDocumentFixture(3)
		registry := NewToolRegistry()
		registry.RegisterTool(octobusiness.TrackRetrieval(tool))
		ctx := octobusiness.WithRetrievalTrace(context.Background())
		result, err := registry.ExecuteTool(ctx, ToolReadDocument, json.RawMessage(`{"id":"doc-1","offset":0,"limit":1}`))
		require.NoError(t, err)
		require.True(t, result.Success, result.Error)
		require.Equal(t, 1, result.Data["fetched_chunks"])
		assertOctoQualityStatus(ctx, t, "retrieved")
	})
}

func TestOctoRegisteredRetrievalWikiPartialResults(t *testing.T) {
	const slug = "concept/a"
	page := newTestWikiPage("online", slug)
	unavailable := errors.New("backend unavailable")
	service := &fakeWikiPageService{
		pages:         map[string]*types.WikiPage{wikiPageKey("online", slug): page},
		getErrors:     map[string]error{wikiPageKey("offline", slug): unavailable},
		searchResults: map[string][]*types.WikiPage{"online": {page}},
		searchErrors:  map[string]error{"offline": unavailable},
	}
	scopes := NewWikiScopesFromKBIDs([]string{"online", "offline"})
	routes := NewWikiRouteResolver()
	registry := NewToolRegistry()
	registry.RegisterTool(octobusiness.TrackRetrieval(NewWikiSearchTool(service, nil, scopes, routes)))
	registry.RegisterTool(octobusiness.TrackRetrieval(NewWikiReadPageTool(service, nil, scopes, routes)))

	for _, tc := range []struct{ name, args string }{
		{ToolWikiSearch, `{"query":"concept"}`},
		{ToolWikiReadPage, `{"slugs":["concept/a"]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := octobusiness.WithRetrievalTrace(context.Background())
			result, err := registry.ExecuteTool(ctx, tc.name, json.RawMessage(tc.args))
			require.NoError(t, err)
			require.True(t, result.Success, result.Error)
			require.Contains(t, result.Output, slug)
			require.Equal(t, []string{tc.name}, result.Data["partial_failures"], "do not copy backend errors into metadata")
			turn := assertOctoQualityStatus(ctx, t, "retrieval_warning")
			if tc.name == ToolWikiReadPage {
				require.True(t, retrieval.HasDocumentEvidence(tc.name, result.Output, result.Data))
				require.Equal(t, []octobusiness.QualitySource{{
					Library: "online", WikiSlug: slug, Version: page.Version,
					Digest:     types.WikiContentDigest(page.Content),
					SourceDocs: types.WikiSourceDocsNone,
				}}, turn.Sources)
			}
		})
	}
}

func assertOctoQualityStatus(ctx context.Context, t *testing.T, status string) octobusiness.QualityTurn {
	t.Helper()
	octobusiness.RecordQualityTurn(ctx, nil, false)
	var turn octobusiness.QualityTurn
	require.NoError(t, json.Unmarshal([]byte(octobusiness.EncodedQualityTurn(ctx)), &turn))
	require.Equal(t, status, turn.Status)
	return turn
}
