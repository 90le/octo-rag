package service

import (
	"context"
	"testing"

	"github.com/Tencent/WeKnora/internal/application/service/retriever"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func TestDeleteKnowledgeRejectsRetiredEnginesBeforeWrites(t *testing.T) {
	for _, tc := range []struct {
		name  string
		bound bool
		batch bool
	}{
		{"single bound", true, false},
		{"batch bound", true, true},
		{"single tenant", false, false},
		{"batch tenant", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newDocumentWriteFixture(t)
			ctx := f.ctx
			stores := &mockVectorStoreRepo{}
			if tc.bound {
				id := validKBStoreUUID
				f.kbs.values["kb"].VectorStoreID = &id
				stores.stores = []*types.VectorStore{{ID: id, TenantID: 7, EngineType: types.MilvusRetrieverEngineType}}
			} else {
				empty := ""
				f.kbs.values["kb"].VectorStoreID = &empty
				ctx = context.WithValue(ctx, types.TenantInfoContextKey, &types.Tenant{
					ID: 7, RetrieverEngines: types.RetrieverEngines{Engines: []types.RetrieverEngineParams{
						{RetrieverEngineType: types.PostgresRetrieverEngineType, RetrieverType: types.KeywordsRetrieverType},
						{RetrieverEngineType: types.QdrantRetrieverEngineType, RetrieverType: types.VectorRetrieverType},
					}},
				})
			}
			f.svc.kbService = &knowledgeBaseService{repo: documentKBRepo{lookup: f.kbs}, vectorStoreRepo: stores}
			f.svc.ownership = retriever.NewVectorStoreRepoOwnership(stores)
			f.svc.retrieveEngine = &fakeFanoutRegistry{}
			require.NoError(t, f.db.Create(&types.Knowledge{
				ID: "indexed", TenantID: 7, KnowledgeBaseID: "kb", EmbeddingModelID: "embed", ParseStatus: types.ParseStatusCompleted,
			}).Error)
			// Detect even transient status changes that a later rollback could hide.
			updates := 0
			require.NoError(t, f.db.Callback().Update().Before("gorm:update").Register("test:count_updates", func(*gorm.DB) {
				updates++
			}))
			var err error
			if tc.batch {
				// The first row in this KB needs no embedding cleanup.
				err = f.svc.DeleteKnowledgeList(ctx, []string{"doc", "indexed"})
			} else {
				err = f.svc.DeleteKnowledge(ctx, "indexed")
			}
			requireRetiredBindingError(t, err)
			require.Zero(t, updates)
			f.requireNoWrites(t)
			for id, status := range map[string]string{"doc": types.ManualKnowledgeStatusDraft, "indexed": types.ParseStatusCompleted} {
				row, err := f.repo.GetKnowledgeByID(ctx, 7, id)
				require.NoError(t, err)
				require.NotNil(t, row)
				require.Equal(t, status, row.ParseStatus)
			}
		})
	}
}

func TestDeleteKnowledgeWithoutEmbeddingsSkipsRetiredStore(t *testing.T) {
	f := newDocumentWriteFixture(t)
	id := validKBStoreUUID
	f.kbs.values["kb"].VectorStoreID = &id
	require.NoError(t, f.svc.DeleteKnowledge(f.ctx, "doc"))
	require.Equal(t, 1, f.graph.calls)
}

func TestPlanKnowledgeDeleteExplicitStoreOverridesRetiredTenantEngine(t *testing.T) {
	f := newDocumentWriteFixture(t)
	id := validKBStoreUUID
	f.kbs.values["kb"].VectorStoreID = &id
	f.svc.kbService = &knowledgeBaseService{
		repo: documentKBRepo{lookup: f.kbs},
		vectorStoreRepo: &mockVectorStoreRepo{stores: []*types.VectorStore{{
			ID: id, TenantID: 7, EngineType: types.PostgresRetrieverEngineType,
		}}},
	}
	require.NoError(t, f.db.Model(&types.Knowledge{}).Where("id = ?", "doc").Update("embedding_model_id", "embed").Error)
	ctx := types.WithTenantScope(f.ctx, 7, &types.Tenant{
		ID: 7, RetrieverEngines: types.RetrieverEngines{Engines: []types.RetrieverEngineParams{
			{RetrieverEngineType: types.MilvusRetrieverEngineType, RetrieverType: types.VectorRetrieverType},
		}},
	}, "")
	plan, err := f.svc.planKnowledgeDelete(ctx, []string{"doc"})
	require.NoError(t, err)
	require.Len(t, plan.knowledge, 1)
	require.Equal(t, "embed", plan.knowledge[0].EmbeddingModelID)
	f.requireNoWrites(t)
}
