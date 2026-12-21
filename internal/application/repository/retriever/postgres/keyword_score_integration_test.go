package postgres

import (
	"context"
	"os"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
	gormpostgres "gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// TestKeywordScoreCatalogCompatibility checks the actual PostgreSQL catalog
// query, including preference and signatures, rather than mocking its result.
// Set WEKNORA_RETRIEVER_TEST_POSTGRES_DSN to a disposable PostgreSQL database
// without pg_search installed. Fixtures are rolled back after each subtest;
// existing scoring schemas are never replaced or dropped.
func TestKeywordScoreCatalogCompatibility(t *testing.T) {
	dsn := os.Getenv("WEKNORA_RETRIEVER_TEST_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("set WEKNORA_RETRIEVER_TEST_POSTGRES_DSN to run PostgreSQL catalog tests")
	}
	db, err := gorm.Open(gormpostgres.Open(dsn), &gorm.Config{
		Logger: logger.Default.LogMode(logger.Silent),
	})
	require.NoError(t, err)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	t.Cleanup(func() { _ = sqlDB.Close() })

	var existing int
	require.NoError(t, db.Raw(`SELECT count(*) FROM pg_catalog.pg_namespace
		WHERE nspname IN ('paradedb', 'pgsearch', 'unrelated_score_test')`).Scan(&existing).Error)
	require.Zero(t, existing, "use a disposable database without existing scoring schemas")

	paradedb := "CREATE FUNCTION paradedb.score(anyelement) RETURNS real LANGUAGE sql AS 'SELECT 1::real'"
	pgsearch := "CREATE FUNCTION pgsearch.score(anyelement) RETURNS real LANGUAGE sql AS 'SELECT 1::real'"
	for _, tc := range []struct {
		name      string
		functions []string
		want      string
	}{
		{name: "ParadeDB", functions: []string{paradedb}, want: "paradedb.score"},
		{name: "PolarDB_layout", functions: []string{pgsearch}, want: "pgsearch.score"},
		{name: "prefer_ParadeDB", functions: []string{pgsearch, paradedb}, want: "paradedb.score"},
		{name: "missing_functions"},
		{
			name: "incompatible_argument_falls_back",
			functions: []string{
				"CREATE FUNCTION paradedb.score(integer) RETURNS real LANGUAGE sql AS 'SELECT 1::real'",
				pgsearch,
			},
			want: "pgsearch.score",
		},
		{
			name: "incompatible_result_falls_back",
			functions: []string{
				"CREATE FUNCTION paradedb.score(anyelement) RETURNS double precision LANGUAGE sql AS 'SELECT 1::real'",
				pgsearch,
			},
			want: "pgsearch.score",
		},
		{
			name: "reject_wrong_arity",
			functions: []string{
				"CREATE FUNCTION pgsearch.score(anyelement, integer) RETURNS real LANGUAGE sql AS 'SELECT 1::real'",
			},
		},
		{
			name: "reject_unlisted_schema",
			functions: []string{
				"CREATE FUNCTION unrelated_score_test.score(anyelement) RETURNS real LANGUAGE sql AS 'SELECT 1::real'",
			},
		},
		{
			name: "reject_wrong_result",
			functions: []string{
				"CREATE FUNCTION pgsearch.score(anyelement) RETURNS double precision LANGUAGE sql AS 'SELECT 1::real'",
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tx := db.Begin()
			require.NoError(t, tx.Error)
			t.Cleanup(func() { require.NoError(t, tx.Rollback().Error) })
			for _, schema := range []string{"paradedb", "pgsearch", "unrelated_score_test"} {
				require.NoError(t, tx.Exec("CREATE SCHEMA "+schema).Error)
			}
			for _, ddl := range tc.functions {
				require.NoError(t, tx.Exec(ddl).Error)
			}
			repo := &pgRepository{db: tx}
			function, err := repo.resolveKeywordScoreFunction(context.Background())
			if tc.want == "" {
				require.ErrorContains(t, err, "check pg_search extension compatibility")
				require.Empty(t, function)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tc.want, function)
		})
	}
}

func TestKeywordOnlyNullableVector(t *testing.T) {
	info := &types.IndexInfo{ChunkID: "c", SourceID: "c-q"}
	for _, params := range []map[string]any{nil, {"embedding": map[string][]float32{"c": {1}, "c-q": {}}}} {
		row := toDBVectorEmbedding(info, params)
		require.Nil(t, row.Embedding)
		require.Zero(t, row.Dimension)
	}
	row := toDBVectorEmbedding(info, map[string]any{"embedding": map[string][]float32{"c-q": {1, 2}}})
	require.NotNil(t, row.Embedding)
	require.Equal(t, 2, row.Dimension)
}

func TestKeywordOnlyPostgresSaveCopyAndScopedDelete(t *testing.T) {
	dsn := os.Getenv("WEKNORA_RETRIEVER_TEST_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("disposable PostgreSQL DSN not configured")
	}
	db, err := gorm.Open(gormpostgres.Open(dsn), &gorm.Config{})
	require.NoError(t, err)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	t.Cleanup(func() { _ = sqlDB.Close() })
	tx := db.Begin()
	require.NoError(t, tx.Error)
	t.Cleanup(func() { _ = tx.Rollback() })
	require.NoError(t, tx.Exec("CREATE EXTENSION IF NOT EXISTS vector").Error)
	require.NoError(t, tx.Exec(`CREATE TEMP TABLE embeddings (
		id bigserial primary key, created_at timestamp, updated_at timestamp, source_id text, source_type int,
		chunk_id text,knowledge_id text,knowledge_base_id text,tag_id text,content text,dimension int,
		embedding halfvec,is_enabled bool, UNIQUE(source_id,source_type))`).Error)
	repo := &pgRepository{db: tx}
	ctx := context.Background()
	info := &types.IndexInfo{ChunkID: "c", SourceID: "c-q", KnowledgeID: "doc", KnowledgeBaseID: "kb", TagID: "tag", Content: "text", IsEnabled: true}
	require.NoError(t, repo.Save(ctx, info, nil))
	require.NoError(t, repo.BatchSave(ctx, []*types.IndexInfo{info}, nil))
	require.NoError(t, repo.CopyIndices(ctx, "kb", map[string]string{"doc": "target"}, map[string]string{"c": "copy"}, "other", 0, "faq"))
	var count int64
	countRows := func(want int64) {
		t.Helper()
		require.NoError(t, tx.Model(&pgVector{}).Where("embedding IS NULL AND dimension = 0 AND tag_id = ?", "tag").Count(&count).Error)
		require.Equal(t, want, count)
	}
	countRows(2)
	ids := []string{"c-q", "copy-q"}
	require.Error(t, repo.DeleteBySourceIDList(ctx, ids, 0, "faq"))
	require.NoError(t, repo.DeleteBySourceIDList(types.WithIndexDeleteScope(ctx, "kb"), ids, 0, "faq"))
	countRows(1)
	var remaining pgVector
	require.NoError(t, tx.First(&remaining).Error)
	require.Equal(t, "other", remaining.KnowledgeBaseID)
}
