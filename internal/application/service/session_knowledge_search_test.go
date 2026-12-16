package service

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	chatpipeline "github.com/Tencent/WeKnora/internal/application/service/chat_pipeline"
	"github.com/Tencent/WeKnora/internal/config"
	"github.com/Tencent/WeKnora/internal/models/rerank"
	"github.com/Tencent/WeKnora/internal/reranking"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
)

type searchTenantService struct {
	interfaces.TenantService
	rc *types.RetrievalConfig
}

func (s *searchTenantService) GetTenantByID(context.Context, uint64) (*types.Tenant, error) {
	return &types.Tenant{ID: 1, RetrievalConfig: s.rc}, nil
}

type searchKBService struct {
	interfaces.KnowledgeBaseService
}

func (s *searchKBService) GetKnowledgeBasesByIDsOnly(_ context.Context, ids []string) ([]*types.KnowledgeBase, error) {
	kbs := make([]*types.KnowledgeBase, len(ids))
	for i, id := range ids {
		kbs[i] = &types.KnowledgeBase{ID: id, TenantID: 1}
	}
	return kbs, nil
}

// fakeRetrieval stands in for CHUNK_SEARCH and CHUNK_MERGE: it records the
// pipeline request it saw and serves canned retrieval results.
type fakeRetrieval struct {
	results []*types.SearchResult
	seen    types.PipelineRequest
}

func (f *fakeRetrieval) ActivationEvents() []types.EventType {
	return []types.EventType{types.CHUNK_SEARCH, types.CHUNK_MERGE}
}

func (f *fakeRetrieval) OnEvent(
	_ context.Context, event types.EventType, cm *types.ChatManage, next func() *chatpipeline.PluginError,
) *chatpipeline.PluginError {
	switch event {
	case types.CHUNK_SEARCH:
		f.seen = cm.PipelineRequest
		if len(f.results) == 0 {
			return chatpipeline.ErrSearchNothing
		}
		cm.SearchResult = f.results
	case types.CHUNK_MERGE:
		cm.MergeResult = cm.RerankResult
		if len(cm.MergeResult) == 0 {
			cm.MergeResult = cm.SearchResult
		}
	}
	return next()
}

func newSearchKnowledgeService(
	t *testing.T, rc *types.RetrievalConfig, models *rerankModelService, retrieval *fakeRetrieval,
) *sessionService {
	t.Helper()
	events := chatpipeline.NewEventManager()
	events.Register(retrieval)
	chatpipeline.NewPluginRerank(events, models, nil)
	chatpipeline.NewPluginFilterTopK(events)
	return &sessionService{
		cfg:                  &config.Config{Conversation: &config.ConversationConfig{}},
		tenantService:        &searchTenantService{rc: rc},
		knowledgeBaseService: &searchKBService{},
		modelService:         models,
		eventManager:         events,
	}
}

func searchKnowledgeCtx() context.Context {
	return types.WithCaller(context.WithValue(context.Background(), types.TenantIDContextKey, uint64(1)),
		types.Caller{TenantID: 1, UserID: "u-1"})
}

func threeHits() []*types.SearchResult {
	return []*types.SearchResult{
		{ID: "c1", Content: "first", Score: 0.9, KnowledgeID: "k1"},
		{ID: "c2", Content: "second", Score: 0.8, KnowledgeID: "k2"},
		{ID: "c3", Content: "third", Score: 0.7, KnowledgeID: "k3"},
	}
}

func TestSearchKnowledge_defaultRerankReportsTenantModel(t *testing.T) {
	models := newRerankModelService()
	models.reranker = &scoredReranker{scores: []float64{0.1, 0.9, 0.6}}
	retrieval := &fakeRetrieval{results: threeHits()}
	svc := newSearchKnowledgeService(t, &types.RetrievalConfig{RerankModelID: "rr-1", RerankThreshold: 0.3},
		models, retrieval)

	got, err := svc.SearchKnowledge(searchKnowledgeCtx(), []string{"kb-1"}, nil, nil, "q", nil)
	require.NoError(t, err)

	require.Len(t, got.Results, 2)
	assert.Equal(t, "c2", got.Results[0].ID)
	d := got.Meta.Rerank
	require.NotNil(t, d)
	assert.Equal(t, types.RerankOutcomeOK, d.Outcome)
	assert.Equal(t, "rr-1", d.ModelID)
	assert.Equal(t, types.RerankModelSourceTenant, d.ModelSource)
	assert.Equal(t, 3, d.CandidateCount)
	assert.Equal(t, 2, d.ResultCount)
}

func TestSearchKnowledge_overridesReachThePipeline(t *testing.T) {
	models := newRerankModelService()
	retrieval := &fakeRetrieval{results: threeHits()}
	svc := newSearchKnowledgeService(t, nil, models, retrieval)
	vector := 0.42
	disabled := false

	got, err := svc.SearchKnowledge(searchKnowledgeCtx(), []string{"kb-1"}, nil, nil, "q",
		&types.KnowledgeSearchOptions{
			VectorThreshold: &vector, MatchCount: 2, DisableKeywordsMatch: true,
			Rerank: &types.RerankOptions{Enabled: &disabled},
		})
	require.NoError(t, err)

	assert.Equal(t, 0.42, retrieval.seen.VectorThreshold)
	assert.True(t, retrieval.seen.DisableKeywordsMatch)
	assert.Empty(t, retrieval.seen.RerankModelID, "a disabled rerank must not reach the pipeline")
	require.Len(t, got.Results, 2, "match_count cuts the final results")
	assert.Equal(t, types.RerankOutcomeDisabled, got.Meta.Rerank.Outcome)
}

func TestSearchKnowledge_explainsEmptyResults(t *testing.T) {
	models := newRerankModelService()
	models.reranker = &scoredReranker{scores: []float64{0.01, 0.02, 0.03}}
	svc := newSearchKnowledgeService(t, nil, models, &fakeRetrieval{results: threeHits()})

	got, err := svc.SearchKnowledge(searchKnowledgeCtx(), []string{"kb-1"}, nil, nil, "q",
		&types.KnowledgeSearchOptions{Rerank: &types.RerankOptions{ModelID: "rr-1"}})
	require.NoError(t, err)
	assert.Empty(t, got.Results)
	assert.Equal(t, types.RerankOutcomeAllBelowThreshold, got.Meta.Rerank.Outcome)
	assert.Equal(t, types.RerankModelSourceRequest, got.Meta.Rerank.ModelSource)
	assert.InDelta(t, 0.03, got.Meta.Rerank.TopScore, 1e-9)

	svc = newSearchKnowledgeService(t, nil, models, &fakeRetrieval{})
	got, err = svc.SearchKnowledge(searchKnowledgeCtx(), []string{"kb-1"}, nil, nil, "q", nil)
	require.NoError(t, err)
	assert.Empty(t, got.Results)
	assert.Equal(t, types.RerankOutcomeNoCandidates, got.Meta.Rerank.Outcome)
}

func TestSearchKnowledge_unavailableModelDegradesToRetrievalOrder(t *testing.T) {
	models := newRerankModelService()
	models.loadErr = errors.New("bad credentials")
	svc := newSearchKnowledgeService(t, &types.RetrievalConfig{RerankModelID: "rr-1"}, models,
		&fakeRetrieval{results: threeHits()})

	got, err := svc.SearchKnowledge(searchKnowledgeCtx(), []string{"kb-1"}, nil, nil, "q", nil)
	require.NoError(t, err)
	require.Len(t, got.Results, 3)
	assert.Equal(t, "c1", got.Results[0].ID)
	d := got.Meta.Rerank
	assert.Equal(t, types.RerankOutcomeModelUnavailable, d.Outcome)
	assert.Equal(t, "bad credentials", d.Error)
	assert.Equal(t, types.RerankModelSourceTenant, d.ModelSource)
}

func TestSearchKnowledge_rejectsUnknownRequestedModel(t *testing.T) {
	svc := newSearchKnowledgeService(t, nil, newRerankModelService(), &fakeRetrieval{results: threeHits()})
	_, err := svc.SearchKnowledge(searchKnowledgeCtx(), []string{"kb-1"}, nil, nil, "q",
		&types.KnowledgeSearchOptions{Rerank: &types.RerankOptions{ModelID: "missing"}})
	require.Error(t, err)
}

// Exercise SearchKnowledge and its actual pipeline, replacing only the stores
// and models. The two libraries deliberately share a vector space.
type guardedKBSearch struct {
	searchKBService
	fault string
}

func (s *guardedKBSearch) GetKnowledgeBasesByIDsOnly(ctx context.Context, ids []string) ([]*types.KnowledgeBase, error) {
	rows, _ := s.searchKBService.GetKnowledgeBasesByIDsOnly(ctx, ids)
	for _, kb := range rows {
		kb.EmbeddingModelID = "shared"
		kb.IndexingStrategy = types.DefaultIndexingStrategy()
		if kb.ID == "second" {
			switch s.fault {
			case "partial metadata":
				return rows, context.DeadlineExceeded
			case "missing":
				return rows[:1], nil
			case "revoked":
				kb.TenantID = 2
			case "wiki only":
				kb.IndexingStrategy = types.IndexingStrategy{WikiEnabled: true}
			}
		}
	}
	return rows, nil
}

func (s *guardedKBSearch) ResolveEmbeddingModelKeys(context.Context, []*types.KnowledgeBase) map[string]string {
	return map[string]string{"first": "shared", "second": "shared"}
}

func (s *guardedKBSearch) GetQueryEmbedding(context.Context, string, string) ([]float32, error) {
	if s.fault == "embedding" {
		return nil, context.DeadlineExceeded
	}
	return []float32{1}, nil
}

func (s *guardedKBSearch) HybridSearch(ctx context.Context, id string, p types.SearchParams) ([]*types.SearchResult, error) {
	if types.RequiresCompleteRetrieval(ctx) && !slices.Equal(p.KnowledgeBaseIDs, []string{id}) {
		return nil, errors.New("cannot attest to combined coverage")
	}
	if id == "second" && s.fault == "partial hits" {
		return nil, errors.New("private endpoint details")
	}
	if id == "first" && (s.fault == "hit" || s.fault == "wrong source" || s.fault == "partial hits") {
		if s.fault == "wrong source" {
			id = "other"
		}
		return []*types.SearchResult{{ID: "chunk", KnowledgeBaseID: id, KnowledgeID: "doc", Content: "current guidance", Score: 0.9}}, nil
	}
	return nil, nil
}

func TestSearchKnowledgeRequiresCompleteRetrieval(t *testing.T) {
	ids := []string{"first", "second"}
	base := types.WithIMKnowledgeScope(searchKnowledgeCtx(), ids)
	strict := types.WithRequireCompleteRetrieval(base)
	require.False(t, types.RequiresCompleteRetrieval(base))
	for _, tc := range []struct {
		fault string
		want  int
	}{
		{"empty", 0},
		{"hit", 1},
		{"partial metadata", -1},
		{"missing", -1},
		{"revoked", -1},
		{"wiki only", -1},
		{"embedding", -1},
		{"partial hits", -1},
		{"wrong source", -1},
	} {
		t.Run(tc.fault, func(t *testing.T) {
			models := newRerankModelService()
			models.availableModels = nil // No configured model is a valid setup.
			kbs := &guardedKBSearch{fault: tc.fault}
			svc := newSearchKnowledgeService(t, nil, models, &fakeRetrieval{})
			svc.knowledgeBaseService = kbs
			svc.kbShareService = &fakeKBShareForAuth{}
			events := chatpipeline.NewEventManager()
			chatpipeline.NewPluginSearch(events, kbs, nil, nil, nil, nil, nil, nil, nil, nil)
			chatpipeline.NewPluginRerank(events, models, nil)
			chatpipeline.NewPluginMerge(events, nil, nil)
			chatpipeline.NewPluginFilterTopK(events)
			svc.eventManager = events
			result, err := svc.SearchKnowledge(strict, ids, nil, nil, "guide", nil)
			if tc.want < 0 {
				require.ErrorIs(t, err, types.ErrIncompleteRetrieval)
				require.Nil(t, result)
			} else {
				require.NoError(t, err)
				require.Len(t, result.Results, tc.want)
			}
			if tc.fault == "embedding" {
				// Normal session search still degrades after the same failure.
				result, err = svc.SearchKnowledge(base, ids, nil, nil, "guide", nil)
				require.NoError(t, err)
				require.Empty(t, result.Results)
			}
		})
	}
}

type incompleteRanking struct {
	scoredReranker
	indices []int
}

func (r *incompleteRanking) Rerank(context.Context, string, []string) ([]rerank.RankResult, error) {
	rows := make([]rerank.RankResult, len(r.indices))
	for i, idx := range r.indices {
		rows[i] = rerank.RankResult{Index: idx, RelevanceScore: .01}
	}
	return rows, nil
}

func TestSearchKnowledgeStrictRerank(t *testing.T) {
	ctx := types.WithRequireCompleteRetrieval(searchKnowledgeCtx())
	for _, tc := range []struct {
		name    string
		model   rerank.Reranker
		loadErr error
		pass    bool
	}{
		{"unavailable", nil, errors.New("private error"), false},
		{"provider failure", &scoredReranker{err: context.DeadlineExceeded}, nil, false},
		{"unscored results", &incompleteRanking{indices: []int{0}}, nil, false},
		{"duplicate index", &incompleteRanking{indices: []int{0, 0, 2}}, nil, false},
		{"invalid index", &incompleteRanking{indices: []int{0, 1, 3}}, nil, false},
		{"all below threshold", &scoredReranker{scores: []float64{.01, .02, .03}}, nil, true},
		{"candidate budget", &scoredReranker{scores: make([]float64, reranking.DefaultMaxCandidates)}, nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			models := newRerankModelService()
			models.reranker, models.loadErr = tc.model, tc.loadErr
			hits := threeHits()
			if tc.name == "candidate budget" {
				hits = slices.Repeat(hits, reranking.DefaultMaxCandidates/len(hits)+1)
			}
			svc := newSearchKnowledgeService(t, nil, models, &fakeRetrieval{results: hits})
			got, err := svc.SearchKnowledge(ctx, []string{"kb-1"}, nil, nil, "guide", nil)
			if tc.pass {
				require.NoError(t, err)
				require.Empty(t, got.Results)
				require.Equal(t, types.RerankOutcomeAllBelowThreshold, got.Meta.Rerank.Outcome)
			} else {
				require.ErrorIs(t, err, types.ErrIncompleteRetrieval)
				require.Nil(t, got)
			}
		})
	}
}

func TestSearchKnowledgeStrictScopeAndCancellation(t *testing.T) {
	ctx := types.WithRequireCompleteRetrieval(types.WithIMKnowledgeScope(searchKnowledgeCtx(), []string{"allowed"}))
	models := newRerankModelService()
	models.availableModels = nil
	svc := newSearchKnowledgeService(t, nil, models, &fakeRetrieval{})
	for _, ids := range [][]string{nil, {"allowed", "other"}} {
		got, err := svc.SearchKnowledge(ctx, ids, nil, nil, "guide", nil)
		require.ErrorIs(t, err, types.ErrIncompleteRetrieval)
		require.Nil(t, got)
	}
	ctx, cancel := context.WithCancel(ctx)
	cancel()
	got, err := svc.SearchKnowledge(ctx, []string{"allowed"}, nil, nil, "guide", nil)
	require.ErrorIs(t, err, context.Canceled)
	require.Nil(t, got)
}
