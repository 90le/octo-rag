package tools

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"

	"github.com/Tencent/WeKnora/internal/config"
	apperrors "github.com/Tencent/WeKnora/internal/errors"
	"github.com/Tencent/WeKnora/internal/octobusiness"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

type sharedModelKB struct {
	statusSearchService
	mu         sync.Mutex
	requests   map[string]types.SearchParams
	embeddings []string
}

func (s *sharedModelKB) ResolveEmbeddingModelKeys(_ context.Context, kbs []*types.KnowledgeBase) map[string]string {
	keys := make(map[string]string)
	for _, kb := range kbs {
		keys[kb.ID] = "shared"
	}
	return keys
}

func (s *sharedModelKB) GetQueryEmbedding(_ context.Context, id, _ string) ([]float32, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.embeddings = append(s.embeddings, id)
	if id == "lost" {
		return nil, apperrors.NewForbiddenError("hidden document")
	}
	if id == "degraded" {
		return nil, context.DeadlineExceeded
	}
	return []float32{1, 0}, nil
}

func (s *sharedModelKB) HybridSearch(ctx context.Context, id string, p types.SearchParams) ([]*types.SearchResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.requests == nil {
		s.requests = map[string]types.SearchParams{}
	}
	s.requests[id] = p
	if len(p.KnowledgeBaseIDs) > 1 {
		// This adapter rejects the entire group when one grant is revoked.
		for _, kb := range p.KnowledgeBaseIDs {
			if kb == "revoked" {
				return nil, apperrors.NewForbiddenError("hidden document")
			}
		}
	}
	if id == "masked" || (len(p.KnowledgeIDs) > 0 && p.KnowledgeIDs[0] == "withdrawn") {
		return nil, apperrors.NewNotFoundError("hidden document")
	}
	if id == "panic" {
		panic("hidden document")
	}
	return s.statusSearchService.HybridSearch(ctx, id, p)
}

func TestSearchSharedModelIsolation(t *testing.T) {
	for _, tc := range []struct {
		name          string
		ids           []string
		want          map[string]string
		limit, embeds int
	}{
		{"one denied", []string{"current", "revoked"}, map[string]string{"current": "ok", "revoked": "denied"}, 3, 1},
		{"denied embedding owner", []string{"lost", "current"}, map[string]string{"current": "ok", "lost": "denied"}, 3, 2},
		{"partial", []string{"timeout", "current", "none", "panic"}, map[string]string{"timeout": "error", "current": "ok", "none": "empty", "panic": "error"}, 3, 1},
		{"same wording", []string{"archive", "current"}, map[string]string{"archive": "ok", "current": "ok"}, 3, 1},
		{"shared result limit", []string{"archive", "current"}, map[string]string{"archive": "ok", "current": "truncated"}, 1, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc := &sharedModelKB{}
			svc.hits = map[string][]*types.SearchResult{
				"current": {{ID: "same", KnowledgeID: "current-doc", KnowledgeBaseID: "current", Score: .8, Content: "same terms", KnowledgeCustomMetadata: "version: v2\nstatus: active"}},
				"archive": {{ID: "same", KnowledgeID: "old-doc", KnowledgeBaseID: "archive", Score: .9, Content: "same terms", KnowledgeCustomMetadata: "version: v1\nstatus: expired"}},
			}
			tool := NewSearchKnowledgeTool(svc, nil, nil, statusTargets(tc.ids...), nil, &config.Config{Conversation: &config.ConversationConfig{EmbeddingTopK: 1}})
			registry := NewToolRegistry()
			registry.RegisterTool(octobusiness.TrackRetrieval(tool))
			ctx := octobusiness.WithRetrievalTrace(t.Context())
			args, err := json.Marshal(SearchKnowledgeInput{Query: "terms", Mode: "hybrid", Limit: tc.limit})
			require.NoError(t, err)
			result, err := registry.ExecuteTool(ctx, ToolSearchKnowledge, args)
			require.NoError(t, err)
			require.True(t, result.Success)
			require.Equal(t, tc.want, result.Data["retrieval_status"])
			require.Len(t, svc.embeddings, tc.embeds)
			for id, status := range tc.want {
				if id == "lost" {
					require.NotContains(t, svc.requests, id)
					continue
				}
				req := svc.requests[id]
				require.Equal(t, []string{id}, req.KnowledgeBaseIDs)
				require.Equal(t, []float32{1, 0}, req.QueryEmbedding)
				if status == "ok" {
					require.Contains(t, result.Output, "same terms")
				}
			}
			raw, err := json.Marshal(result)
			require.NoError(t, err)
			require.NotContains(t, string(raw), "hidden document")
			if tc.name == "same wording" {
				require.Contains(t, result.Output, "current-doc")
				require.Contains(t, result.Output, "old-doc")
				require.Contains(t, result.Output, "effective_status=\"expired\"")
				require.Contains(t, result.Output, "effective_status=\"active\"")
				require.Contains(t, result.Output, "source_locators=\"unknown\"")
				assertOctoQualityStatus(ctx, t, "retrieved")
			} else {
				assertOctoQualityStatus(ctx, t, "retrieval_warning")
			}
		})
	}
}

func TestSearchScopedTargetPreservesDocumentFilter(t *testing.T) {
	svc := &sharedModelKB{}
	svc.hits = map[string][]*types.SearchResult{
		"one": {{ID: "bad", KnowledgeID: "other", KnowledgeBaseID: "one", Content: "hidden document"}},
	}
	targets := statusTargets("one", "two")
	targets[0].KnowledgeIDs = []string{"document"}
	targets[0].ScopeTagIDs = []string{"tag"}
	targets[1].ScopeTagIDs = []string{"other-tag"}
	tool := NewSearchKnowledgeTool(svc, nil, nil, targets, nil, nil)
	out, err := tool.Execute(t.Context(), json.RawMessage(`{"query":"terms","mode":"keyword"}`))
	require.NoError(t, err)
	require.Empty(t, svc.embeddings)
	require.Empty(t, svc.requests["one"].KnowledgeBaseIDs)
	require.Empty(t, svc.requests["two"].KnowledgeBaseIDs)
	require.Equal(t, []string{"document"}, svc.requests["one"].KnowledgeIDs)
	require.Equal(t, []string{"tag"}, svc.requests["one"].ScopeTagIDs)
	require.Equal(t, []string{"other-tag"}, svc.requests["two"].TagIDs)
	require.NotContains(t, out.Output, "hidden document")
	require.Equal(t, map[string]string{"one": "error", "two": "empty"}, out.Data["retrieval_status"])
}

func TestSearchCopiesRemainSeparateAcrossVersions(t *testing.T) {
	tool := &SearchKnowledgeTool{}
	hit := func(doc, version string) *searchResultWithMeta {
		return &searchResultWithMeta{KnowledgeBaseID: "one", SearchResult: &types.SearchResult{
			KnowledgeBaseID: "one", KnowledgeID: doc, ID: doc, Content: "same terms", Metadata: map[string]string{"version": version},
		}}
	}
	a, b, c := hit("doc", "1"), hit("doc", "2"), hit("other", "2")
	rows := tool.deduplicateResultsForRerank([]*searchResultWithMeta{a, b, c, a})
	require.Equal(t, []*searchResultWithMeta{a, b, c}, tool.deduplicateResults(rows))
}

type galleryLookup struct {
	fakeImageSearchKnowledgeSvc
	err error
}

func (s *galleryLookup) GetKnowledgeByIDOnly(ctx context.Context, id string) (*types.Knowledge, error) {
	if id == "lost" && s.err != nil {
		return nil, s.err
	}
	return s.fakeImageSearchKnowledgeSvc.GetKnowledgeByIDOnly(ctx, id)
}

func TestSearchGalleryDocumentLookup(t *testing.T) {
	for _, tc := range []struct {
		name   string
		err    error
		doc    *types.Knowledge
		status string
	}{
		{"timeout", errors.New("hidden title"), nil, "error"},
		{"permission", apperrors.NewForbiddenError("hidden title"), nil, "denied"},
		{"missing", nil, nil, "error"},
		{"wrong library", nil, &types.Knowledge{ID: "lost", KnowledgeBaseID: "wrong", TenantID: 1, Title: "hidden title", EnableStatus: "enabled"}, "error"},
		{"draft", nil, &types.Knowledge{ID: "lost", KnowledgeBaseID: "one", TenantID: 1, Type: types.KnowledgeTypeManual, Title: "hidden title", EnableStatus: "enabled"}, "empty"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc := &sharedModelKB{}
			repo := &fakeImageSearchChunkRepo{rows: []types.ImageAssetRow{
				{KnowledgeID: "lost", ChunkID: "broken", URL: "resource://HiddenHandle1234567", Caption: "hidden title"},
			}}
			docs := &galleryLookup{err: tc.err}
			docs.docs = map[string]*types.Knowledge{"lost": tc.doc}
			tool := NewSearchKnowledgeTool(svc, docs, &fakeImageSearchChunkSvc{repo: repo}, statusTargets("one"), nil, nil)
			result, err := tool.Execute(t.Context(), json.RawMessage(`{"query":"chart","mode":"keyword","asset_type":"image"}`))
			require.NoError(t, err)
			require.Equal(t, map[string]string{"one": tc.status}, result.Data["retrieval_status"])
			raw, err := json.Marshal(result)
			require.NoError(t, err)
			require.NotContains(t, string(raw), "hidden title")
			require.NotContains(t, string(raw), "HiddenHandle")
			if tc.status != "empty" {
				require.Contains(t, result.Output, "incomplete search")
			}
		})
	}
}

func TestSearchDenialSurvivesSiblingFallback(t *testing.T) {
	svc := &sharedModelKB{}
	svc.hits = map[string][]*types.SearchResult{
		"degraded": {{ID: "c", KnowledgeID: "visible", KnowledgeBaseID: "degraded", Content: "hidden document"}},
	}
	targets := statusTargets("degraded", "degraded")
	targets[0].KnowledgeIDs = []string{"withdrawn"}
	targets[1].KnowledgeIDs = []string{"visible"}
	result, err := NewSearchKnowledgeTool(svc, nil, nil, targets, nil, nil).Execute(t.Context(), json.RawMessage(`{"query":"terms","mode":"hybrid"}`))
	require.NoError(t, err)
	require.True(t, svc.requests["degraded"].DisableVectorMatch)
	require.Equal(t, map[string]string{"degraded": "denied"}, result.Data["retrieval_status"])
	raw, err := json.Marshal(result)
	require.NoError(t, err)
	require.NotContains(t, string(raw), "hidden document")
}

type scopedGalleryRepo struct {
	fakeImageSearchChunkRepo
	queries []string
}

func (s *scopedGalleryRepo) ListImageAssets(ctx context.Context, tid uint64, id string, q *types.ImageAssetQuery) ([]types.ImageAssetRow, int64, error) {
	s.queries = append(s.queries, id)
	return s.fakeImageSearchChunkRepo.ListImageAssets(ctx, tid, id, q)
}

func (s *galleryLookup) GetKnowledgeTags(_ context.Context, _ []string) (map[string][]*types.KnowledgeTag, error) {
	return map[string][]*types.KnowledgeTag{"visible": {{ID: "tag"}}, "excluded": {{ID: "other"}}}, nil
}

func TestSearchGalleryRequiresSuccessfulScope(t *testing.T) {
	svc := &sharedModelKB{}
	repo := &scopedGalleryRepo{}
	repo.rows = []types.ImageAssetRow{
		{KnowledgeID: "visible", ChunkID: "chart", URL: "resource://VisibleHandle1234567", Caption: "chart"},
		{KnowledgeID: "excluded", ChunkID: "sheet", URL: "resource://HiddenHandle1234567", Caption: "hidden document"},
	}
	docs := &galleryLookup{}
	docs.docs = map[string]*types.Knowledge{
		"visible":  {ID: "visible", KnowledgeBaseID: "shared", TenantID: 1, Title: "published chart", EnableStatus: "enabled", ParseStatus: "completed"},
		"excluded": {ID: "excluded", KnowledgeBaseID: "shared", TenantID: 1, Title: "hidden title", EnableStatus: "enabled", ParseStatus: "completed"},
	}
	targets := statusTargets("shared", "masked", "timeout", "revoked")
	targets[0].ScopeTagIDs = []string{"tag"}
	tool := NewSearchKnowledgeTool(svc, docs, &fakeImageSearchChunkSvc{repo: repo}, targets, nil, nil)
	result, err := tool.Execute(t.Context(), json.RawMessage(`{"query":"chart","mode":"keyword","asset_type":"image"}`))
	require.NoError(t, err)
	require.Equal(t, []string{"shared"}, repo.queries)
	require.Equal(t, map[string]string{"shared": "ok", "masked": "denied", "timeout": "error", "revoked": "denied"}, result.Data["retrieval_status"])
	raw, err := json.Marshal(result)
	require.NoError(t, err)
	require.Contains(t, string(raw), "VisibleHandle")
	require.NotContains(t, string(raw), "hidden document")
	require.NotContains(t, string(raw), "hidden title")
	require.NotContains(t, string(raw), "HiddenHandle")
}
