package sqlite

import (
	"fmt"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

func TestGenerationVisibilityAndRetiredChunkDeletion(t *testing.T) {
	repo := newSQLiteRetrieverTestRepository(t)
	ctx := t.Context()
	for _, id := range []string{"retired", "active"} {
		info := sqliteTestIndex(id, "kb", "doc", "", id == "retired")
		info.Content = "sharedtoken"
		saveSQLiteTestVector(t, repo, info, []float32{1, 0})
	}
	check := func(id string) {
		t.Helper()
		for _, mode := range []types.RetrieverType{types.VectorRetrieverType, types.KeywordsRetrieverType} {
			if mode == types.KeywordsRetrieverType && repo.ftsUnavailable {
				continue
			}
			results, err := repo.Retrieve(ctx, types.RetrieveParams{Query: "sharedtoken", Embedding: []float32{1, 0}, TopK: 10, RetrieverType: mode})
			require.NoError(t, err)
			require.Len(t, results, 1)
			require.Len(t, results[0].Results, 1)
			require.Equal(t, id, results[0].Results[0].ChunkID)
		}
	}
	check("retired")
	require.NoError(t, repo.BatchUpdateChunkEnabledStatus(ctx, map[string]bool{"retired": false, "active": true}))
	check("active")
	require.NoError(t, repo.DeleteByChunkIDList(ctx, nil, 2, "file"))
	ids := make([]string, 501)
	for i := range ids {
		ids[i] = fmt.Sprint(i)
	}
	ids[500] = "retired"
	require.NoError(t, repo.DeleteByChunkIDList(ctx, ids, 2, "file"))
	check("active")
	var count int64
	for _, table := range []string{"lite_embeddings", "vec_embeddings_2", "lite_embeddings_fts"} {
		if table == "lite_embeddings_fts" && repo.ftsUnavailable {
			continue
		}
		require.NoError(t, repo.db.Table(table).Count(&count).Error)
		require.EqualValues(t, 1, count)
	}
}
