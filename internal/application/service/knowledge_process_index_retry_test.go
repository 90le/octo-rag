package service

import (
	"context"
	"errors"
	"testing"

	werrors "github.com/Tencent/WeKnora/internal/errors"
	"github.com/Tencent/WeKnora/internal/models/embedding"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

type indexRetryKnowledgeRepo struct {
	parentChildKnowledgeRepo
	updates []types.Knowledge
}

func (r *indexRetryKnowledgeRepo) UpdateKnowledge(_ context.Context, k *types.Knowledge) error {
	r.updates = append(r.updates, *k)
	return nil
}

type indexRetryChunkRepo struct {
	parentChildChunkService
	deletes int
}

func (s *indexRetryChunkRepo) DeleteChunksByKnowledgeID(context.Context, uint64, string) error {
	s.deletes++
	return nil
}

type failingIndexEngine struct {
	parentChildRetrieveEngine
	err          error
	indexDeletes int
}

func (e *failingIndexEngine) BatchIndex(
	context.Context, embedding.Embedder, []*types.IndexInfo, []types.RetrieverType,
) error {
	return e.err
}

func (e *failingIndexEngine) DeleteByKnowledgeIDList(context.Context, []string, int, string) error {
	e.indexDeletes++
	return nil
}

func runProcessChunksWithFailingIndex(
	ctx context.Context, t *testing.T, tracker SpanTracker,
) (*indexRetryKnowledgeRepo, *indexRetryChunkRepo, *failingIndexEngine, error) {
	t.Helper()
	knowledge := &types.Knowledge{
		ID:              "knowledge-1",
		TenantID:        1,
		KnowledgeBaseID: "kb-1",
		ParseStatus:     types.ParseStatusProcessing,
	}
	repo := &indexRetryKnowledgeRepo{parentChildKnowledgeRepo: parentChildKnowledgeRepo{knowledge: knowledge}}
	chunks := &indexRetryChunkRepo{}
	engine := &failingIndexEngine{err: errors.New("embedding endpoint unavailable")}
	tenant := &types.Tenant{
		ID: 1,
		RetrieverEngines: types.RetrieverEngines{Engines: []types.RetrieverEngineParams{{
			RetrieverType:       types.VectorRetrieverType,
			RetrieverEngineType: types.PostgresRetrieverEngineType,
		}}},
	}
	ctx = context.WithValue(ctx, types.TenantInfoContextKey, tenant)
	svc := &knowledgeService{
		repo:           repo,
		spanTracker:    tracker,
		chunkRepo:      chunks,
		modelService:   parentChildModelService{embedder: parentChildEmbedder{}},
		retrieveEngine: parentChildRetrieveRegistry{engine: engine},
		graphEngine:    parentChildGraphRepo{},
		tenantRepo:     parentChildTenantRepo{},
		task:           parentChildTaskEnqueuer{},
	}
	kb := &types.KnowledgeBase{
		ID:               "kb-1",
		TenantID:         1,
		EmbeddingModelID: "embedding-1",
		IndexingStrategy: types.IndexingStrategy{VectorEnabled: true},
	}
	err := svc.processChunks(ctx, kb, knowledge, []types.ParsedChunk{
		{Content: "document body", Seq: 0, Start: 0, End: 13, ParentIndex: -1},
	})
	return repo, chunks, engine, err
}

// A transient embedding or vector-store outage must reach the task queue while
// retries remain. Acking it here would mark the document failed after the
// first attempt and leave the configured document-task retries unused.
func TestProcessChunksRetriesBatchIndexFailureBeforeLastAttempt(t *testing.T) {
	ctx := types.WithTaskRetryMetadata(context.Background(), 0, 3)

	tracker, db := setupSpanTrackerTest(t)
	_, attempt, err := tracker.OpenAttempt(ctx, "knowledge-1", "")
	require.NoError(t, err)
	ctx = withAttempt(ctx, attempt)
	repo, chunks, engine, err := runProcessChunksWithFailingIndex(ctx, t, tracker)

	require.ErrorContains(t, err, "embedding endpoint unavailable")
	status, code, message := rootSpan(t, db, "knowledge-1", attempt)
	require.Equal(t, types.SpanStatusRunning, status)
	require.Empty(t, code)
	require.Empty(t, message)
	for _, update := range repo.updates {
		require.NotEqual(t, types.ParseStatusFailed, update.ParseStatus)
	}
	// Partial chunks and vectors are still removed; the retry rebuilds them.
	require.Equal(t, 2, chunks.deletes)
	require.Equal(t, 2, engine.indexDeletes)
	require.Zero(t, chunks.purges, "a failed index must retain soft-deleted history for recovery")
}

func TestProcessChunksFailsKnowledgeOnLastBatchIndexAttempt(t *testing.T) {
	ctx := types.WithTaskRetryMetadata(context.Background(), 3, 3)

	tracker, db := setupSpanTrackerTest(t)
	_, attempt, err := tracker.OpenAttempt(ctx, "knowledge-1", "")
	require.NoError(t, err)
	ctx = withAttempt(ctx, attempt)
	repo, chunks, engine, err := runProcessChunksWithFailingIndex(ctx, t, tracker)

	require.NoError(t, err)
	status, code, message := rootSpan(t, db, "knowledge-1", attempt)
	require.Equal(t, types.SpanStatusFailed, status)
	require.Equal(t, werrors.ErrCodeVectorStoreWriteFailed, code)
	require.Equal(t, "batch index failed", message)
	require.NotEmpty(t, repo.updates)
	last := repo.updates[len(repo.updates)-1]
	require.Equal(t, types.ParseStatusFailed, last.ParseStatus)
	require.Equal(t, "embedding endpoint unavailable", last.ErrorMessage)
	require.Equal(t, 2, chunks.deletes)
	require.Equal(t, 2, engine.indexDeletes)
	require.Zero(t, chunks.purges, "a terminal index failure must retain soft-deleted history for recovery")
}

func TestProcessChunksDoesNotRollBackReplacementOnBatchIndexFailure(t *testing.T) {
	for _, retried := range []int{0, 3} {
		ctx := withAttempt(types.WithTaskRetryMetadata(t.Context(), retried, 3), 1)
		// Attempt 1 owns the initial swap. Attempt 2 takes over during indexing.
		repo, chunks, engine, err := runProcessChunksWithFailingIndex(ctx, t, newAttemptTracker(1, 2))

		require.NoError(t, err)
		require.Empty(t, repo.updates)
		require.Equal(t, 1, chunks.deletes, "only the initial swap may delete chunks")
		require.Equal(t, 1, engine.indexDeletes, "the replacement owns the new vectors")
		require.Zero(t, chunks.purges)
	}
}

func TestProcessChunksUnavailableVectorStoreFollowsRetryBudget(t *testing.T) {
	k := processingKnowledge()
	storeID := "store-1"
	kb := &types.KnowledgeBase{
		ID: k.KnowledgeBaseID, TenantID: k.TenantID, EmbeddingModelID: "embedding-1", VectorStoreID: &storeID,
		IndexingStrategy: types.IndexingStrategy{VectorEnabled: true},
	}
	tracker, db := setupSpanTrackerTest(t)
	ctx := context.WithValue(t.Context(), types.TenantInfoContextKey, &types.Tenant{ID: k.TenantID})
	_, attempt, err := tracker.OpenAttempt(ctx, k.ID, "")
	require.NoError(t, err)
	repo := &embedFailureKnowledgeRepo{knowledge: k}
	chunks := &deleteCountingChunkRepo{}
	svc := &knowledgeService{
		repo:         repo,
		spanTracker:  tracker,
		chunkRepo:    chunks,
		modelService: parentChildModelService{embedder: parentChildEmbedder{}},
		ownership:    vectorStoreOwnership{err: errors.New("store lookup interrupted")},
	}

	for _, retried := range []int{0, 3} {
		delivery := withAttempt(types.WithTaskRetryMetadata(ctx, retried, 3), attempt)
		err = svc.processChunks(delivery, kb, k, []types.ParsedChunk{{Content: "body"}})
		require.Error(t, err)
		require.Empty(t, repo.updates)
		require.Zero(t, chunks.deletes)
		status, code, _ := rootSpan(t, db, k.ID, attempt)
		if retried == 0 {
			require.Equal(t, types.SpanStatusRunning, status)
			require.Empty(t, code)
		} else {
			require.Equal(t, types.SpanStatusFailed, status)
			require.Equal(t, werrors.ErrCodeVectorStoreWriteFailed, code)
		}
	}
}
