package service

import (
	"context"
	"errors"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Tencent/WeKnora/internal/agent/collaboration"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/stretchr/testify/require"
)

type childRecallKBs struct {
	interfaces.KnowledgeBaseRepository
	kb types.KnowledgeBase
}

func (r *childRecallKBs) GetKnowledgeBaseByIDs(context.Context, []string) ([]*types.KnowledgeBase, error) {
	kb := r.kb
	return []*types.KnowledgeBase{&kb}, nil
}

type childRecallDocuments struct {
	interfaces.KnowledgeRepository
	doc *types.Knowledge
}

func (r *childRecallDocuments) GetKnowledgeBatch(context.Context, uint64, []string) ([]*types.Knowledge, error) {
	return []*types.Knowledge{r.doc}, nil
}

type childRecallChunks struct {
	*tenantScopedFAQChunkRepo
}

func (r *childRecallChunks) ListChunksByParentIDsOnly(context.Context, []string) ([]*types.Chunk, error) {
	return nil, nil
}

func childRecallFixture() (*knowledgeBaseService, *fakeRetrieveEngineService) {
	sid := "test-store"
	kb := types.KnowledgeBase{
		ID: "kb", Type: types.KnowledgeBaseTypeDocument, TenantID: 1, VectorStoreID: &sid,
		IndexingStrategy: types.IndexingStrategy{KeywordEnabled: true},
	}
	hit := &types.IndexWithScore{ChunkID: "chunk", KnowledgeID: "doc", KnowledgeBaseID: "kb", Content: "current answer", Score: 0.8, IsEnabled: true}
	chunk := &types.Chunk{ID: "chunk", KnowledgeID: "doc", KnowledgeBaseID: "kb", Content: hit.Content, ChunkType: types.ChunkTypeText, TenantID: 1, IsEnabled: true}
	engine := &fakeRetrieveEngineService{engineType: types.PostgresRetrieverEngineType, support: []types.RetrieverType{types.KeywordsRetrieverType}, canned: []*types.IndexWithScore{hit}}
	svc := &knowledgeBaseService{
		childRecall:    &childRecallCache{},
		repo:           &childRecallKBs{kb: kb},
		kgRepo:         &childRecallDocuments{doc: &types.Knowledge{ID: "doc", KnowledgeBaseID: "kb", EnableStatus: "enabled", TenantID: 1}},
		chunkRepo:      &childRecallChunks{&tenantScopedFAQChunkRepo{chunks: map[string]*types.Chunk{"chunk": chunk}}},
		ownership:      &fakeOwnership{owned: map[string]uint64{sid: 1}},
		retrieveEngine: &fakeFanoutRegistry{byStore: map[string]interfaces.RetrieveEngineService{sid: engine}},
	}
	return svc, engine
}

func childRecallContext(ctx context.Context, root, child string) context.Context {
	scope := collaboration.Scope{ID: root, TenantID: 1, UserID: "viewer", SessionID: "parent"}
	ctx = types.WithExecutionTenant(ctx, 1)
	ctx = types.WithCaller(ctx, types.Caller{TenantID: 1, UserID: "viewer", Role: types.TenantRoleViewer})
	ctx = types.WithPrincipal(ctx, types.Principal{Type: types.PrincipalWebUser, ID: scope.UserID})
	ctx = collaboration.WithBinding(ctx, &collaboration.Binding{Scope: scope, Child: &collaboration.Work{Scope: scope, Member: collaboration.Member{SessionID: child}}})
	return withChildSearchScope(ctx, types.SearchTargets{{Type: types.SearchTargetTypeKnowledgeBase, TenantID: 1, KnowledgeBaseID: "kb"}})
}

func TestChildRecallHybridSearchRechecksAuthorityAndPublication(t *testing.T) {
	s, engine := childRecallFixture()
	first := childRecallContext(t.Context(), "root", "first")
	second := childRecallContext(t.Context(), "root", "second")
	q := types.SearchParams{QueryText: "lookup", MatchCount: 2, SkipContextEnrichment: true}
	hits, err := s.HybridSearch(first, "kb", q)
	require.NoError(t, err)
	require.Len(t, hits, 1)
	hits[0].Content = "changed by first child"
	hits, err = s.HybridSearch(second, "kb", q)
	require.NoError(t, err)
	require.Len(t, hits, 1)
	require.Equal(t, "current answer", hits[0].Content)
	require.Equal(t, "current answer", hits[0].MatchedContent)
	require.EqualValues(t, 1, engine.retrieveCalls.Load())
	for _, entry := range s.childRecall.entries {
		require.NotContains(t, string(entry.data), "current answer")
	}

	owner := s.ownership.(*fakeOwnership)
	delete(owner.owned, "test-store")
	_, err = s.HybridSearch(second, "kb", q)
	require.Error(t, err, "the store must be resolved on every cache hit")
	owner.owned["test-store"] = 1
	denied := types.WithTenantAPIKeyScope(second, types.TenantAPIKeyScope{KeyID: 10, KnowledgeBaseIDs: types.StringArray{"other"}})
	_, err = s.HybridSearch(denied, "kb", q)
	require.Error(t, err)
	require.EqualValues(t, 1, engine.retrieveCalls.Load())
	doc := s.kgRepo.(*childRecallDocuments).doc
	doc.EnableStatus = "disabled"
	hits, err = s.HybridSearch(second, "kb", q)
	require.NoError(t, err)
	require.Empty(t, hits)
	require.EqualValues(t, 1, engine.retrieveCalls.Load())
	doc.EnableStatus = "enabled"
	s.chunkRepo.(*childRecallChunks).chunks["chunk"].IsEnabled = false
	hits, err = s.HybridSearch(second, "kb", q)
	require.NoError(t, err)
	require.Empty(t, hits)
	require.EqualValues(t, 2, engine.retrieveCalls.Load())
}

func TestChildRecallPartitionsRootsScopesAndFilters(t *testing.T) {
	s, engine := childRecallFixture()
	ctx := childRecallContext(t.Context(), "root", "one")
	base := types.SearchParams{QueryText: "lookup", MatchCount: 2, SkipContextEnrichment: true}
	calls := int64(0)
	miss := func(ctx context.Context, q types.SearchParams) {
		t.Helper()
		_, err := s.HybridSearch(ctx, "kb", q)
		require.NoError(t, err)
		calls++
		require.Equal(t, calls, engine.retrieveCalls.Load())
	}
	miss(ctx, base)
	miss(childRecallContext(t.Context(), "other", "two"), base)
	miss(types.WithCaller(ctx, types.Caller{TenantID: 1, UserID: "viewer", Role: types.TenantRoleAdmin}), base)
	miss(types.WithPrincipal(ctx, types.Principal{Type: types.PrincipalWebUser, ID: "viewer", ActingVia: "automation"}), base)
	miss(withChildSearchScope(ctx, types.SearchTargets{{KnowledgeBaseID: "kb", TenantID: 1, KnowledgeIDs: []string{"doc"}}}), base)
	miss(types.WithIMKnowledgeScope(ctx, []string{"kb"}), base)
	miss(types.WithRequireCompleteRetrieval(ctx), base)
	miss(withChildSearchScope(ctx, nil), base)
	miss(collaboration.WithBinding(ctx, nil), base)
	for _, change := range []func(*types.SearchParams){
		func(q *types.SearchParams) { q.QueryText = "other" },
		func(q *types.SearchParams) { q.KnowledgeIDs = []string{"doc"} },
		func(q *types.SearchParams) { q.TagIDs = []string{"tag"} },
		func(q *types.SearchParams) { q.ScopeTagIDs = []string{"scope"} },
		func(q *types.SearchParams) { q.KeywordThreshold = 0.1 },
	} {
		query := base
		change(&query)
		miss(ctx, query)
	}
}

func TestChildRecallBoundsFailuresAndCancellation(t *testing.T) {
	s, engine := childRecallFixture()
	ctx := childRecallContext(t.Context(), "root", "one")
	q := types.SearchParams{QueryText: "lookup", MatchCount: 2, SkipContextEnrichment: true}
	engine.cannedResultErr = errors.New("incomplete")
	_, _ = s.HybridSearch(ctx, "kb", q)
	require.Empty(t, s.childRecall.entries)
	engine.cannedResultErr = nil
	engine.canned[0].SourceID = strings.Repeat("a", maxChildRecallBytes)
	_, err := s.HybridSearch(ctx, "kb", q)
	require.NoError(t, err)
	require.Empty(t, s.childRecall.entries)
	c := s.childRecall
	now := time.Now()
	for i := 0; i < maxChildRecallEntries; i++ {
		_, owner := c.acquire([32]byte{byte(i)}, now)
		require.True(t, owner)
	}
	entry, ok := c.acquire([32]byte{255}, now)
	require.Nil(t, entry)
	require.False(t, ok)
	entry, owner := c.acquire([32]byte{}, now.Add(childRecallTTL))
	require.True(t, owner)
	require.NotNil(t, entry)
	require.Len(t, c.entries, 1)
	g := &storeGroup{childRecall: &childRecallQuery{service: s}}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	_, err = g.retrievePool(cancelled, nil, "initial")
	require.ErrorIs(t, err, context.Canceled)
}

func TestChildRecallConcurrentFillIndependentCancellation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, engine := childRecallFixture()
		engine.sleep = time.Second
		g := &storeGroup{KBIDs: []string{"kb"}, OwnerTenantID: 1, Engine: buildBoundComposite(t, engine), childRecall: &childRecallQuery{service: s}}
		p := []types.RetrieveParams{{Query: "q", RetrieverType: types.KeywordsRetrieverType, KnowledgeBaseIDs: g.KBIDs, TopK: 1}}
		type response struct {
			hits []*types.RetrieveResult
			err  error
		}
		start := func(ctx context.Context) <-chan response {
			result := make(chan response, 1)
			go func() {
				hits, err := g.retrievePool(ctx, p, "initial")
				result <- response{hits, err}
			}()
			return result
		}
		first := start(t.Context())
		synctest.Wait()
		second := start(t.Context())
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		third := start(ctx)
		synctest.Wait()
		cancel()
		require.ErrorIs(t, (<-third).err, context.Canceled)
		a, b := <-first, <-second
		require.NoError(t, a.err)
		require.NoError(t, b.err)
		require.EqualValues(t, 1, engine.retrieveCalls.Load())
		require.Equal(t, a.hits, b.hits)
		a.hits[0].Results[0].Score = 0
		require.Equal(t, 0.8, b.hits[0].Results[0].Score)
	})
}

func TestChildRecallRejectsCrossTenantAndUnboundQueries(t *testing.T) {
	s, _ := childRecallFixture()
	ctx := childRecallContext(t.Context(), "root", "member")
	kb := s.repo.(*childRecallKBs).kb
	group := &storeGroup{KBIDs: []string{kb.ID}, OwnerTenantID: kb.TenantID}
	q := types.SearchParams{QueryText: "lookup"}
	require.NotNil(t, s.childRecallQuery(ctx, &kb, q, group))
	require.Nil(t, s.childRecallQuery(types.WithExecutionTenant(ctx, 2), &kb, q, group))
	require.Nil(t, s.childRecallQuery(types.WithCaller(ctx, types.Caller{TenantID: 2, UserID: "viewer"}), &kb, q, group))
	require.Nil(t, s.childRecallQuery(types.WithIMKnowledgeScope(ctx, nil), &kb, q, group))
	require.Nil(t, s.childRecallQuery(withChildSearchScope(ctx, types.SearchTargets{{KnowledgeBaseID: "kb", TenantID: 2}}), &kb, q, group))
	require.Nil(t, s.childRecallQuery(withChildSearchScope(ctx, types.SearchTargets{{KnowledgeBaseID: "other", TenantID: 1}}), &kb, q, group))
	kb.TenantID = 2
	require.Nil(t, s.childRecallQuery(ctx, &kb, q, group))
}
