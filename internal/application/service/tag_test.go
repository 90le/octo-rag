package service

import (
	"context"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/stretchr/testify/require"
)

type faqDeleteChunkSpy struct {
	interfaces.ChunkRepository
	called bool
}

func (s *faqDeleteChunkSpy) DeleteChunksByTagID(ctx context.Context, tenantID uint64, kbID, tagID string, excludeIDs []string) ([]string, error) {
	s.called = true
	return s.ChunkRepository.DeleteChunksByTagID(ctx, tenantID, kbID, tagID, excludeIDs)
}

func TestDeleteTagPreflightsTaggedChunks(t *testing.T) {
	for _, tc := range []struct {
		name                         string
		contentOnly, bound, document bool
	}{
		{"force bound", false, true, false},
		{"content only bound", true, true, false},
		{"force tenant", false, false, false},
		{"content only tenant", true, false, false},
		{"legacy document chunk", false, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newDocumentWriteFixture(t)
			ctx := f.ctx
			kb := f.kbs.values["kb"]
			kb.Type = types.KnowledgeBaseTypeFAQ
			chunkType := types.ChunkTypeFAQ
			if tc.document {
				kb.Type = types.KnowledgeBaseTypeDocument
				chunkType = types.ChunkTypeText
			}
			kb.EmbeddingModelID = "embed"
			stores := &mockVectorStoreRepo{}
			if tc.bound {
				id := validKBStoreUUID
				kb.VectorStoreID = &id
				stores.stores = []*types.VectorStore{{ID: id, TenantID: 7, EngineType: types.MilvusRetrieverEngineType}}
			} else {
				ctx = types.WithTenantScope(ctx, 7, &types.Tenant{
					ID: 7, RetrieverEngines: types.RetrieverEngines{Engines: []types.RetrieverEngineParams{
						{RetrieverEngineType: types.QdrantRetrieverEngineType, RetrieverType: types.VectorRetrieverType},
					}},
				}, "")
			}
			require.NoError(t, f.db.Model(&types.Chunk{}).Where("id = ?", "chunk").Updates(map[string]any{
				"tag_id": "tag", "chunk_type": chunkType,
			}).Error)
			queue := &kbDeletePayloadEnqueuer{}
			chunks := &faqDeleteChunkSpy{ChunkRepository: f.chunkRepo}
			svc := &knowledgeTagService{
				kbService: &knowledgeBaseService{repo: documentKBRepo{lookup: f.kbs}, vectorStoreRepo: stores},
				repo:      f.svc.tagRepo, chunkRepo: chunks, task: queue,
			}
			requireRetiredBindingError(t, svc.DeleteTag(ctx, "tag", !tc.contentOnly, tc.contentOnly, nil))
			require.False(t, chunks.called)
			require.Empty(t, queue.tasks)
			tag, err := svc.repo.GetByID(ctx, 7, "tag")
			require.NoError(t, err)
			require.NotNil(t, tag)
			docs, count, err := svc.repo.CountReferences(ctx, 7, "kb", "tag")
			require.NoError(t, err)
			require.Zero(t, docs)
			require.EqualValues(t, 1, count)
		})
	}
}

func TestDeleteTagPreflightsIndexedDocuments(t *testing.T) {
	for _, tc := range []struct {
		name                        string
		contentOnly, bound, indexed bool
	}{
		{"force bound", false, true, true},
		{"content only bound", true, true, true},
		{"force tenant", false, false, true},
		{"content only tenant", true, false, true},
		{"no embeddings", true, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newDocumentWriteFixture(t)
			ctx := f.ctx
			queue := &kbDeletePayloadEnqueuer{}
			stores := &mockVectorStoreRepo{}
			if tc.bound {
				id := validKBStoreUUID
				f.kbs.values["kb"].VectorStoreID = &id
				stores.stores = []*types.VectorStore{{ID: id, TenantID: 7, EngineType: types.MilvusRetrieverEngineType}}
			} else {
				ctx = types.WithTenantScope(ctx, 7, &types.Tenant{
					ID: 7, RetrieverEngines: types.RetrieverEngines{Engines: []types.RetrieverEngineParams{
						{RetrieverEngineType: types.PostgresRetrieverEngineType, RetrieverType: types.KeywordsRetrieverType},
						{RetrieverEngineType: types.QdrantRetrieverEngineType, RetrieverType: types.VectorRetrieverType},
					}},
				}, "")
			}
			svc := &knowledgeTagService{
				kbService: &knowledgeBaseService{repo: documentKBRepo{lookup: f.kbs}, vectorStoreRepo: stores},
				repo:      f.svc.tagRepo, knowledgeRepo: f.repo, task: queue,
			}
			require.NoError(t, f.repo.SetKnowledgeTags(ctx, "doc", []string{"tag"}))
			if tc.indexed {
				require.NoError(t, f.db.Create(&types.Knowledge{
					ID: "indexed", TenantID: 7, KnowledgeBaseID: "kb", EmbeddingModelID: "embed", ParseStatus: types.ParseStatusCompleted,
				}).Error)
				require.NoError(t, f.repo.SetKnowledgeTags(ctx, "indexed", []string{"tag"}))
			}
			err := svc.DeleteTag(ctx, "tag", !tc.contentOnly, tc.contentOnly, nil)
			if tc.indexed {
				requireRetiredBindingError(t, err)
				require.Empty(t, queue.tasks)
				ids, err := f.repo.ListIDsByTagIDs(ctx, 7, "kb", []string{"tag"})
				require.NoError(t, err)
				require.ElementsMatch(t, []string{"doc", "indexed"}, ids)
			} else {
				require.NoError(t, err)
				require.Len(t, queue.tasks, 1)
				require.Equal(t, types.TypeKnowledgeListDelete, queue.tasks[0].Type())
			}
			tag, err := svc.repo.GetByID(ctx, 7, "tag")
			require.NoError(t, err)
			require.NotNil(t, tag)
		})
	}
}
