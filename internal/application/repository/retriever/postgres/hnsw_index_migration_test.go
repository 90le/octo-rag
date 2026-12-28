package postgres

import (
	"os"
	"testing"

	"github.com/Tencent/WeKnora/migrations"
	"github.com/stretchr/testify/require"
	gormpostgres "gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// Exercise the embedded migration twice on a populated table, with and
// without the optional search extension. All fixture DDL is rolled back.
func TestHNSW2560Migration(t *testing.T) {
	sql, err := migrations.VersionedFS.ReadFile("versioned/000191_ensure_embeddings_2560_hnsw_and_bm25.up.sql")
	require.NoError(t, err)
	for _, tc := range []struct {
		name, env            string
		bm25, wrongTokenizer bool
	}{
		{"pgvector", "WEKNORA_RETRIEVER_TEST_POSTGRES_DSN", false, false},
		{"paradedb", "WEKNORA_RETRIEVER_TEST_PARADEDB_DSN", true, false},
		{"incompatible_tokenizer", "WEKNORA_RETRIEVER_TEST_PARADEDB_DSN", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dsn := os.Getenv(tc.env)
			if dsn == "" {
				t.Skip("disposable database not configured")
			}
			db, err := gorm.Open(gormpostgres.Open(dsn), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
			require.NoError(t, err)
			pool, err := db.DB()
			require.NoError(t, err)
			t.Cleanup(func() { _ = pool.Close() })
			tx := db.Begin()
			require.NoError(t, tx.Error)
			t.Cleanup(func() { require.NoError(t, tx.Rollback().Error) })
			require.NoError(t, tx.Exec("CREATE EXTENSION IF NOT EXISTS vector").Error)
			require.NoError(t, tx.Exec("CREATE SCHEMA hnsw_migration_test").Error)
			require.NoError(t, tx.Exec("SET LOCAL search_path = hnsw_migration_test, public").Error)
			require.NoError(t, tx.Exec(`CREATE TABLE embeddings (
				id serial PRIMARY KEY, knowledge_base_id text, content text, knowledge_id text,
				chunk_id text, dimension integer, embedding halfvec)`).Error)
			require.NoError(t, tx.Exec(`INSERT INTO embeddings (dimension, embedding, content)
				VALUES (2560, array_fill(1::real, ARRAY[2560])::halfvec, 'sample'),
				       (2, '[1,2]', 'other')`).Error)
			if tc.wrongTokenizer {
				require.NoError(t, tx.Exec(`CREATE INDEX embeddings_search_idx ON embeddings
					USING bm25 (id, knowledge_base_id, content, knowledge_id, chunk_id)
					WITH (key_field = 'id', text_fields = '{
						"content": {"tokenizer": {"type": "raw"}}
					}')`).Error)
				require.ErrorContains(t, tx.Exec(string(sql)).Error, "expected chinese_lindera")
				return
			}
			// Same access method, opclass and predicate, but not the raw
			// embedding expression used in the retrieval query.
			require.NoError(t, tx.Exec(`CREATE INDEX normalized_hnsw ON embeddings
				USING hnsw ((l2_normalize(embedding)::halfvec(2560)) halfvec_cosine_ops)
				WHERE dimension = 2560`).Error)
			if tc.bm25 {
				// A same-named index later in search_path must not suppress creation.
				require.NoError(t, tx.Exec("CREATE SCHEMA search_idx_decoy").Error)
				require.NoError(t, tx.Exec("CREATE TABLE search_idx_decoy.unrelated (id integer)").Error)
				require.NoError(t, tx.Exec("CREATE INDEX embeddings_search_idx ON search_idx_decoy.unrelated (id)").Error)
				require.NoError(t, tx.Exec("SET LOCAL search_path = hnsw_migration_test, search_idx_decoy, public").Error)
			}
			require.NoError(t, tx.Exec(string(sql)).Error)
			// Simulate a concurrently prebuilt index under an operator's name.
			require.NoError(t, tx.Exec(`ALTER INDEX hnsw_migration_test.embeddings_embedding_idx_2560
				RENAME TO operator_hnsw_2560`).Error)
			require.NoError(t, tx.Exec(string(sql)).Error)
			var names []string
			require.NoError(t, tx.Raw(`SELECT c.relname FROM pg_index i JOIN pg_class c ON i.indexrelid = c.oid
				WHERE i.indrelid = 'embeddings'::regclass AND i.indisvalid AND i.indisready AND NOT i.indisprimary`).Scan(&names).Error)
			want := []string{"normalized_hnsw", "operator_hnsw_2560"}
			if tc.bm25 {
				want = append(want, "embeddings_search_idx")
			}
			require.ElementsMatch(t, want, names)
		})
	}
}
