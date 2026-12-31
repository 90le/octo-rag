package service

import (
	"context"
	"errors"
	"testing"

	"github.com/Tencent/WeKnora/internal/models/embedding"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/stretchr/testify/require"
)

// quotaChunkRepo records whether chunks were deleted after processChunks
// wrote them. Document-wide deletion is never expected.
type quotaChunkRepo struct {
	interfaces.ChunkRepository
	created             bool
	deletesAfterCreated int
}

func (r *quotaChunkRepo) DeleteChunks(context.Context, uint64, []string) error {
	if r.created {
		r.deletesAfterCreated++
	}
	return nil
}

func (r *quotaChunkRepo) CreateChunks(context.Context, []*types.Chunk) error {
	r.created = true
	return nil
}

type quotaRetrieveEngine struct {
	parentChildRetrieveEngine
	estimate int64
}

func (e *quotaRetrieveEngine) EstimateStorageSize(
	context.Context, embedding.Embedder, []*types.IndexInfo, []types.RetrieverType,
) int64 {
	return e.estimate
}

type quotaTenantRepo struct {
	parentChildTenantRepo
	tenant *types.Tenant
	err    error
}

func (r quotaTenantRepo) GetTenantByID(context.Context, uint64) (*types.Tenant, error) {
	return r.tenant, r.err
}

// A knowledge that fails the storage quota check (or cannot re-read the
// tenant for it) must not leave the chunks written just before the check
// active under a failed knowledge — the BatchIndex failure path already
// removes them, and the quota branches have to do the same.
func TestProcessChunksDeletesChunksWhenStorageQuotaCheckFails(t *testing.T) {
	for _, tc := range []struct {
		name      string
		tenant    *types.Tenant
		tenantErr error
	}{
		{
			name:   "quota exceeded",
			tenant: &types.Tenant{ID: 1, StorageQuota: 100, StorageUsed: 90},
		},
		{
			name:      "tenant re-read fails",
			tenantErr: errors.New("tenant lookup failed"),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			knowledge := &types.Knowledge{
				ID:              "knowledge-1",
				TenantID:        1,
				KnowledgeBaseID: "kb-1",
				ParseStatus:     types.ParseStatusProcessing,
			}
			chunkRepo := &quotaChunkRepo{}
			retrieveEngine := &quotaRetrieveEngine{estimate: 50}
			tenant := &types.Tenant{
				ID:           1,
				StorageQuota: 100,
				RetrieverEngines: types.RetrieverEngines{Engines: []types.RetrieverEngineParams{
					{
						RetrieverType:       types.VectorRetrieverType,
						RetrieverEngineType: types.PostgresRetrieverEngineType,
					},
				}},
			}
			ctx := context.WithValue(context.Background(), types.TenantInfoContextKey, tenant)
			svc := &knowledgeService{
				repo:           &parentChildKnowledgeRepo{knowledge: knowledge},
				chunkRepo:      chunkRepo,
				modelService:   parentChildModelService{embedder: parentChildEmbedder{}},
				retrieveEngine: parentChildRetrieveRegistry{engine: retrieveEngine},
				graphEngine:    parentChildGraphRepo{},
				tenantRepo:     quotaTenantRepo{tenant: tc.tenant, err: tc.tenantErr},
				task:           parentChildTaskEnqueuer{},
			}
			kb := &types.KnowledgeBase{
				ID:               "kb-1",
				TenantID:         1,
				EmbeddingModelID: "embedding-1",
				IndexingStrategy: types.IndexingStrategy{VectorEnabled: true},
			}

			// Terminal for this attempt: the failure is recorded, nothing to retry.
			require.NoError(t, svc.processChunks(ctx, kb, knowledge,
				[]types.ParsedChunk{{Content: "body", Seq: 0, Start: 0, End: 4}}))

			require.Equal(t, types.ParseStatusFailed, knowledge.ParseStatus)
			require.True(t, chunkRepo.created, "the quota check runs after the chunks are written")
			require.Equal(t, 1, chunkRepo.deletesAfterCreated,
				"the chunks written for this attempt must be deleted when it fails")
			require.Empty(t, retrieveEngine.indexed, "a failed quota check must not index anything")
		})
	}
}

// recordingSpanTracker keeps the FailSpan calls the service makes, so a test can
// assert a stage was closed rather than left running.
type recordingSpanTracker struct {
	noopSpanTracker
	failed []struct{ stage, code string }
}

func (r *recordingSpanTracker) LookupStage(
	_ context.Context, _ string, _ int, stage string,
) *Span {
	return &Span{Name: stage}
}

func (r *recordingSpanTracker) FailSpan(
	_ context.Context, span *Span, code, _ string, _ error,
) {
	r.failed = append(r.failed, struct{ stage, code string }{span.Name, code})
}

// 配额拒绝时 embedding stage 已经打开。两个分支都必须把它关掉，否则时间线会一直显示
// "运行中"，直到清理器把它标成 TASK_STALLED——用户看到的是"卡住"，而真相是配额不足。
func TestProcessChunksClosesEmbeddingSpanWhenQuotaCheckFails(t *testing.T) {
	for _, tc := range []struct {
		name      string
		tenant    *types.Tenant
		tenantErr error
		wantCode  string
	}{
		{
			name:     "quota exceeded",
			tenant:   &types.Tenant{ID: 1, StorageQuota: 100, StorageUsed: 90},
			wantCode: "STORAGE_QUOTA_EXCEEDED",
		},
		{
			name:      "tenant re-read fails",
			tenantErr: errors.New("tenant lookup failed"),
			wantCode:  "UNKNOWN",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			knowledge := &types.Knowledge{
				ID:              "knowledge-1",
				TenantID:        1,
				KnowledgeBaseID: "kb-1",
				ParseStatus:     types.ParseStatusProcessing,
			}
			tracker := &recordingSpanTracker{}
			tenant := &types.Tenant{
				ID:           1,
				StorageQuota: 100,
				RetrieverEngines: types.RetrieverEngines{Engines: []types.RetrieverEngineParams{
					{
						RetrieverType:       types.VectorRetrieverType,
						RetrieverEngineType: types.PostgresRetrieverEngineType,
					},
				}},
			}
			ctx := context.WithValue(context.Background(), types.TenantInfoContextKey, tenant)
			// failStage anchors on the attempt in the context; without one it
			// records nothing and this test would pass for the wrong reason.
			ctx = withAttempt(ctx, 1)
			svc := &knowledgeService{
				repo:           &parentChildKnowledgeRepo{knowledge: knowledge},
				chunkRepo:      &quotaChunkRepo{},
				modelService:   parentChildModelService{embedder: parentChildEmbedder{}},
				retrieveEngine: parentChildRetrieveRegistry{engine: &quotaRetrieveEngine{estimate: 50}},
				graphEngine:    parentChildGraphRepo{},
				tenantRepo:     quotaTenantRepo{tenant: tc.tenant, err: tc.tenantErr},
				task:           parentChildTaskEnqueuer{},
				spanTracker:    tracker,
			}
			kb := &types.KnowledgeBase{
				ID:               "kb-1",
				TenantID:         1,
				EmbeddingModelID: "embedding-1",
				IndexingStrategy: types.IndexingStrategy{VectorEnabled: true},
			}

			require.NoError(t, svc.processChunks(ctx, kb, knowledge,
				[]types.ParsedChunk{{Content: "body", Seq: 0, Start: 0, End: 4}}))

			require.Len(t, tracker.failed, 1, "the embedding stage must be closed exactly once")
			require.Equal(t, types.StageEmbedding, tracker.failed[0].stage)
			require.Equal(t, tc.wantCode, tracker.failed[0].code)
		})
	}
}
