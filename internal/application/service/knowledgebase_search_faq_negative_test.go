package service

import (
	"context"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/stretchr/testify/require"
)

// tenantScopedFAQChunkRepo mimics the SQL repository: ListChunksByID filters
// on the caller's tenant, ListChunksByIDOnly does not.
type tenantScopedFAQChunkRepo struct {
	interfaces.ChunkRepository
	chunks map[string]*types.Chunk
}

func (r *tenantScopedFAQChunkRepo) ListChunksByID(
	_ context.Context, tenantID uint64, ids []string,
) ([]*types.Chunk, error) {
	var out []*types.Chunk
	for _, id := range ids {
		if c := r.chunks[id]; c != nil && c.TenantID == tenantID {
			out = append(out, c)
		}
	}
	return out, nil
}

func (r *tenantScopedFAQChunkRepo) ListChunksByIDOnly(_ context.Context, ids []string) ([]*types.Chunk, error) {
	var out []*types.Chunk
	for _, id := range ids {
		if c := r.chunks[id]; c != nil {
			out = append(out, c)
		}
	}
	return out, nil
}

func faqChunkWithNegative(t *testing.T, id string, tenantID uint64, kbID, negative string) *types.Chunk {
	t.Helper()
	c := &types.Chunk{ID: id, TenantID: tenantID, KnowledgeBaseID: kbID, ChunkType: types.ChunkTypeFAQ}
	require.NoError(t, c.SetFAQMetadata(&types.FAQChunkMetadata{
		StandardQuestion:  "How do refunds work?",
		Answers:           []string{"Within 7 days."},
		NegativeQuestions: []string{negative},
	}))
	return c
}

// An FAQ KB searched together with a document KB (document KB primary), and
// an FAQ KB shared from another workspace, must both honour negative
// questions. Before, the filter ran only when the primary KB was an FAQ KB and
// looked chunks up in the caller's workspace only; a chunk it could not find
// was kept.
func TestApplyFAQPostProcessingFiltersNegativeQuestionsAcrossScope(t *testing.T) {
	repo := &tenantScopedFAQChunkRepo{chunks: map[string]*types.Chunk{
		"own-faq":    faqChunkWithNegative(t, "own-faq", 1, "kb-faq", "refund for gift cards"),
		"shared-faq": faqChunkWithNegative(t, "shared-faq", 2, "kb-shared-faq", "refund for gift cards"),
		"doc":        {ID: "doc", TenantID: 1, KnowledgeBaseID: "kb-doc", ChunkType: types.ChunkTypeText},
	}}
	s := &knowledgeBaseService{
		chunkRepo:      repo,
		kbShareService: &fakeKBShareService{allowedKBs: map[string]bool{"kb-shared-faq": true}},
	}
	docKB := &types.KnowledgeBase{ID: "kb-doc", TenantID: 1, Type: types.KnowledgeBaseTypeDocument}
	scope := []*types.KnowledgeBase{
		docKB,
		{ID: "kb-faq", TenantID: 1, Type: types.KnowledgeBaseTypeFAQ},
		{ID: "kb-shared-faq", TenantID: 2, Type: types.KnowledgeBaseTypeFAQ},
	}
	chunks := []*types.IndexWithScore{
		{ChunkID: "own-faq", Score: 0.9},
		{ChunkID: "shared-faq", Score: 0.8},
		{ChunkID: "doc", Score: 0.7},
	}

	out, err := s.applyFAQPostProcessing(newSharedAccessContext(), docKB, scope, chunks, nil, nil,
		types.SearchParams{QueryText: "Refund for gift cards", MatchCount: 10}, 50)
	require.NoError(t, err)
	require.Len(t, out, 1)
	require.Equal(t, "doc", out[0].ChunkID)
}

func TestApplyFAQPostProcessingSkipsScopeWithoutFAQ(t *testing.T) {
	s := &knowledgeBaseService{}
	docKB := &types.KnowledgeBase{ID: "kb-doc", Type: types.KnowledgeBaseTypeDocument}
	chunks := []*types.IndexWithScore{{ChunkID: "doc", Score: 0.7}}

	scope := []*types.KnowledgeBase{docKB}
	out, err := s.applyFAQPostProcessing(newSharedAccessContext(), docKB, scope, chunks, nil, nil,
		types.SearchParams{QueryText: "anything", MatchCount: 10}, 50)
	require.NoError(t, err)
	require.Equal(t, chunks, out)
}

type failingFAQChunkRepo struct{ tenantScopedFAQChunkRepo }

func (*failingFAQChunkRepo) ListChunksByID(context.Context, uint64, []string) ([]*types.Chunk, error) {
	return nil, context.DeadlineExceeded
}

func TestApplyFAQPostProcessingStrictCoverage(t *testing.T) {
	kb := &types.KnowledgeBase{ID: "faq", TenantID: 1, Type: types.KnowledgeBaseTypeFAQ}
	hits := []*types.IndexWithScore{{ChunkID: "c", KnowledgeID: "doc", KnowledgeBaseID: "faq", Score: .8}}
	params := types.SearchParams{QueryText: "question", MatchCount: 2}
	for _, tc := range []struct {
		name        string
		depth       int
		retrieveErr error
		repo        interfaces.ChunkRepository
	}{
		{"single store plain error", 1, context.DeadlineExceeded, nil},
		{"deeper chunk read failed", 1, nil, &failingFAQChunkRepo{}},
		{"initial chunk read failed", 2, nil, &failingFAQChunkRepo{}},
		{"deeper chunk disappeared", 1, nil, &tenantScopedFAQChunkRepo{}},
		{"initial chunk disappeared", 2, nil, &tenantScopedFAQChunkRepo{}},
		{"malformed metadata", 1, nil, &tenantScopedFAQChunkRepo{chunks: map[string]*types.Chunk{
			"c": {ID: "c", TenantID: 1, KnowledgeBaseID: "faq", ChunkType: types.ChunkTypeFAQ, Metadata: types.JSON("{")},
		}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			engine := &fakeRetrieveEngineService{engineType: types.PostgresRetrieverEngineType, support: []types.RetrieverType{types.VectorRetrieverType}, canned: hits, cannedErr: tc.retrieveErr}
			groups := []*storeGroup{{KBIDs: []string{kb.ID}, BaseParams: vectorParams("question"), Engine: buildBoundComposite(t, engine)}}
			s := &knowledgeBaseService{chunkRepo: tc.repo, kgRepo: &faqPublicationRepo{}}
			ctx := newSharedAccessContext()
			lookup := func(ctx context.Context) ([]*types.IndexWithScore, error) {
				return s.applyFAQPostProcessing(ctx, kb, []*types.KnowledgeBase{kb}, hits, [][]*types.IndexWithScore{hits}, groups, params, tc.depth)
			}
			result, err := lookup(types.WithRequireCompleteRetrieval(ctx))
			require.ErrorIs(t, err, types.ErrIncompleteRetrieval)
			require.Nil(t, result)
			// A regular search keeps its existing best-effort semantics.
			result, err = lookup(ctx)
			require.NoError(t, err)
			if tc.retrieveErr == nil {
				require.Len(t, result, 1)
			}
		})
	}
}

type faqPublicationRepo struct{ interfaces.KnowledgeRepository }

func (*faqPublicationRepo) GetKnowledgeBatch(_ context.Context, tenant uint64, ids []string) ([]*types.Knowledge, error) {
	var rows []*types.Knowledge
	for _, id := range ids {
		row := &types.Knowledge{ID: id, TenantID: tenant, KnowledgeBaseID: "faq", EnableStatus: "enabled"}
		if id == "draft" {
			row.Type = types.KnowledgeTypeManual
			if err := row.SetManualMetadata(types.NewManualKnowledgeMetadata("draft", types.ManualKnowledgeStatusDraft, 1)); err != nil {
				return nil, err
			}
		}
		rows = append(rows, row)
	}
	return rows, nil
}

func TestFAQDraftCannotStopIterativeRetrieval(t *testing.T) {
	ctx := newSharedAccessContext()
	svc := &knowledgeBaseService{kgRepo: &faqPublicationRepo{}, chunkRepo: &tenantScopedFAQChunkRepo{}}
	hits := []*types.IndexWithScore{
		{KnowledgeID: "draft", ChunkID: "a", Score: .9},
		{KnowledgeID: "draft", ChunkID: "b", Score: .8},
		{KnowledgeID: "draft", ChunkID: "c", Score: .7},
	}
	engine := &fakeRetrieveEngineService{engineType: types.PostgresRetrieverEngineType, support: []types.RetrieverType{types.VectorRetrieverType}, canned: hits}
	groups := []*storeGroup{{KBIDs: []string{"faq"}, BaseParams: vectorParams("q"), Engine: buildBoundComposite(t, engine)}}
	result, err := svc.iterativeRetrieveWithDeduplication(ctx, groups, 1, "q", 1, false)
	require.NoError(t, err)
	require.Empty(t, result)
	require.Equal(t, int64(2), engine.retrieveCalls.Load())
}

func TestFAQRecommendedFilterReadsCurrentFlags(t *testing.T) {
	first := faqChunkWithNegative(t, "first", 1, "faq", "other")
	second := faqChunkWithNegative(t, "second", 1, "faq", "other")
	first.IsEnabled, second.IsEnabled = true, true
	second.Flags = types.ChunkFlagRecommended
	svc := &knowledgeBaseService{chunkRepo: &tenantScopedFAQChunkRepo{chunks: map[string]*types.Chunk{"first": first, "second": second}}}
	hits := []*types.IndexWithScore{{ChunkID: "first", Score: .9}, {ChunkID: "second", Score: .8}}
	kb := &types.KnowledgeBase{ID: "faq", TenantID: 1, Type: types.KnowledgeBaseTypeFAQ}
	result, err := svc.applyFAQPostProcessing(newSharedAccessContext(), kb, nil, hits, nil, nil, types.SearchParams{OnlyRecommended: true, QueryText: "q", MatchCount: 1}, 5)
	require.NoError(t, err)
	require.Len(t, result, 1)
	require.Equal(t, "second", result[0].ChunkID)
}
