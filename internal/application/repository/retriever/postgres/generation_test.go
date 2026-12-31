package postgres

import (
	"fmt"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func TestGenerationChunkBatchActivationAndRetirement(t *testing.T) {
	// Exercise the portable DML against a real table, including rollback of
	// the first batch if a later one fails.
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, sqlDB.Close()) })
	require.NoError(t, db.Exec("CREATE TABLE embeddings (chunk_id TEXT, is_enabled BOOLEAN, updated_at DATETIME)").Error)
	repo := &pgRepository{db: db}
	ctx := t.Context()
	row := toDBVectorEmbedding(&types.IndexInfo{ChunkID: "active", IsEnabled: false}, nil)
	require.False(t, row.IsEnabled)
	require.NoError(t, db.Exec("INSERT INTO embeddings(chunk_id,is_enabled) VALUES (?,?),('retired',1)", row.ChunkID, row.IsEnabled).Error)
	visible := func(want string) {
		t.Helper()
		var ids []string
		require.NoError(t, db.Table("embeddings").Where("is_enabled IS NULL OR is_enabled = ?", true).Pluck("chunk_id", &ids).Error)
		require.Equal(t, []string{want}, ids)
	}
	visible("retired")
	enabled := map[string]bool{"active": true, "retired": false}
	ids := make([]string, 1001)
	for i := range 1000 {
		ids[i] = fmt.Sprint(i)
		enabled[ids[i]] = true
	}
	require.NoError(t, repo.BatchUpdateChunkEnabledStatus(ctx, enabled))
	visible("active")
	require.NoError(t, repo.DeleteByChunkIDList(ctx, nil, 0, ""))
	ids[0] = "retired"
	ids[1000] = "active"
	require.NoError(t, db.Exec("CREATE TRIGGER guard BEFORE DELETE ON embeddings WHEN old.chunk_id='active' BEGIN SELECT RAISE(ABORT, 'protected'); END").Error)
	require.ErrorContains(t, repo.DeleteByChunkIDList(ctx, ids, 0, ""), "protected")
	var count int64
	require.NoError(t, db.Table("embeddings").Count(&count).Error)
	require.EqualValues(t, 2, count)
	ids[1000] = "unused"
	require.NoError(t, repo.DeleteByChunkIDList(ctx, ids, 0, ""))
	require.NoError(t, db.Table("embeddings").Count(&count).Error)
	require.EqualValues(t, 1, count)
	visible("active")
}

func TestGenerationPostgresSearchRequiresEnabled(t *testing.T) {
	repo, mock := newKeywordTestRepository(t)
	repo.keywordScoreFunction = "paradedb.score"
	ctx := t.Context()
	for _, id := range []string{"old", "new"} {
		rows := func() *sqlmock.Rows { return sqlmock.NewRows([]string{"id", "chunk_id", "score"}).AddRow(1, id, 0.9) }
		mock.ExpectQuery("SELECT .*is_enabled IS NULL OR is_enabled = ").WithArgs("term", true, 3).WillReturnRows(rows())
		mock.ExpectBegin()
		mock.ExpectExec("SET LOCAL hnsw.ef_search = 100").WillReturnResult(sqlmock.NewResult(0, 0))
		mock.ExpectExec("SET LOCAL hnsw.iterative_scan = strict_order").WillReturnResult(sqlmock.NewResult(0, 0))
		mock.ExpectQuery("SELECT .*is_enabled IS NULL OR is_enabled = ").WithArgs(sqlmock.AnyArg(), 2, true, 100, 0.5, 3).WillReturnRows(rows())
		mock.ExpectCommit()
		for _, mode := range []types.RetrieverType{types.KeywordsRetrieverType, types.VectorRetrieverType} {
			got, err := repo.Retrieve(ctx, types.RetrieveParams{Query: "term", Embedding: []float32{1, 0}, RetrieverType: mode, TopK: 3, Threshold: 0.5})
			require.NoError(t, err)
			require.Len(t, got, 1)
			require.Len(t, got[0].Results, 1)
			require.Equal(t, id, got[0].Results[0].ChunkID)
		}
	}
}
