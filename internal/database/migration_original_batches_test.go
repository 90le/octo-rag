package database

import (
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

// Probe only synthetic, per-test data. Restoring a savepoint or a SQLite
// backup demonstrates recovery; the down script is tested only for symmetry.
const batchLegacySeed = `
INSERT INTO octo_original_pickups
    (id, tenant_id, channel_id, account_id, source_message_id, file_key, client_msg_no, snapshot, expires_at)
    VALUES ('pickup', 7, 'channel', 'account', 'source', 'file', 'client', '{}', CURRENT_TIMESTAMP);
INSERT INTO octo_original_pickup_users (pickup_id,user_id,native_uid,streamed)
    VALUES ('pickup','employee','native',123);`

func TestSQLiteOriginalBatchMigration(t *testing.T) {
	root := t.TempDir()
	live := filepath.Join(root, "candidate.db")
	backup := filepath.Join(root, "before.db")
	migrate := func(version int) {
		t.Helper()
		require.NoError(t, RunMigrationsWithOptions("sqlite3://unused", MigrationOptions{SQLiteDBPath: live, MigrationsDir: stageSQLiteMigrationsUpTo(t, version)}))
	}
	migrate(102)
	db := openSQLiteDB(t, live)
	_, err := db.Exec(batchLegacySeed)
	require.NoError(t, err)
	_, err = db.Exec("VACUUM INTO ?", backup)
	require.NoError(t, err)
	migrate(103)
	migrate(103)
	version, dirty := sqliteMigrationState(t, db)
	require.EqualValues(t, 103, version)
	require.False(t, dirty)
	require.True(t, sqliteIndexExists(t, db, "idx_octo_original_batches_root"))
	tx, err := db.Begin()
	require.NoError(t, err)
	t.Cleanup(func() { _ = tx.Rollback() })
	checkOriginalBatchSchema(t, tx)
	_, err = tx.Exec(originalBatchSQL(t, "sqlite/000103_octo_original_batches.down.sql"))
	require.NoError(t, err)
	require.NoError(t, tx.Rollback())

	restored := openSQLiteDB(t, backup)
	version, dirty = sqliteMigrationState(t, restored)
	require.EqualValues(t, 102, version)
	require.False(t, dirty)
	require.False(t, sqliteTableExists(t, restored, "octo_original_batches"))
	var streamed int64
	require.NoError(t, restored.QueryRow("SELECT streamed FROM octo_original_pickup_users WHERE pickup_id='pickup'").Scan(&streamed))
	require.EqualValues(t, 123, streamed)
}

func TestPostgresOriginalBatchMigration(t *testing.T) {
	dsn := os.Getenv("WEKNORA_MIGRATION_TEST_POSTGRES_DSN")
	if dsn == "" {
		if os.Getenv("WEKNORA_REQUIRE_INTEGRATION") == "1" {
			t.Fatal("missing isolated PostgreSQL migration DSN")
		}
		t.Skip("disposable PostgreSQL DSN not configured")
	}
	db, err := sql.Open("postgres", dsn)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	tx, err := db.Begin()
	require.NoError(t, err)
	t.Cleanup(func() { _ = tx.Rollback() })
	schema := "batch_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	exec := func(statement string) { t.Helper(); _, err := tx.Exec(statement); require.NoError(t, err) }
	exec("CREATE SCHEMA " + schema)
	exec("SET LOCAL search_path = " + schema)
	exec(originalBatchSQL(t, "versioned/000186_octo_original_pickups.up.sql"))
	exec(batchLegacySeed)
	exec("SAVEPOINT legacy")
	up := originalBatchSQL(t, "versioned/000187_octo_original_batches.up.sql")
	exec(up)
	var valid bool
	require.NoError(t, tx.QueryRow("SELECT indisvalid FROM pg_index WHERE indexrelid = 'idx_octo_original_batches_root'::regclass").Scan(&valid))
	require.True(t, valid)
	checkOriginalBatchSchema(t, tx)
	exec("ROLLBACK TO SAVEPOINT legacy")
	var missing bool
	require.NoError(t, tx.QueryRow("SELECT to_regclass('octo_original_batches') IS NULL").Scan(&missing))
	require.True(t, missing)
	exec(up)
	exec(originalBatchSQL(t, "versioned/000187_octo_original_batches.down.sql"))
	var streamed int64
	require.NoError(t, tx.QueryRow("SELECT streamed FROM octo_original_pickup_users WHERE pickup_id='pickup'").Scan(&streamed))
	require.EqualValues(t, 123, streamed)
}

func originalBatchSQL(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(sqliteRepoRoot(t), "migrations", name))
	require.NoError(t, err)
	return string(b)
}

func checkOriginalBatchSchema(t *testing.T, tx *sql.Tx) {
	t.Helper()
	var n int
	require.NoError(t, tx.QueryRow("SELECT COUNT(*) FROM octo_original_batches").Scan(&n))
	require.Zero(t, n, "old pickups must not be converted into new sends")
	require.NoError(t, tx.QueryRow("SELECT streamed FROM octo_original_pickup_users WHERE pickup_id='pickup'").Scan(&n))
	require.Equal(t, 123, n)
	const insert = `INSERT INTO octo_original_batches
    (tenant_id,channel_id,source_message_id,root_message_id,active_message_id,manifest_hash,manifest,created_at)
    VALUES (7,'channel','source','root','active','digest','[]',CURRENT_TIMESTAMP)`
	for _, statement := range []string{
		insert,
		strings.Replace(insert, "(7,", "(8,", 1),
		strings.Replace(insert, "'channel'", "'other'", 1),
		strings.Replace(insert, "'source'", "'follow-up'", 1),
	} {
		_, err := tx.Exec(statement)
		require.NoError(t, err)
	}
	// The same source remains idempotent even if a new manifest is proposed.
	for _, statement := range []string{
		strings.Replace(insert, "'digest'", "'replaced'", 1),
		strings.Replace(strings.Replace(insert, "'source'", "'missing'", 1), "'[]'", "NULL", 1),
	} {
		_, err := tx.Exec("SAVEPOINT rejected_batch")
		require.NoError(t, err)
		_, err = tx.Exec(statement)
		require.Error(t, err)
		_, err = tx.Exec("ROLLBACK TO SAVEPOINT rejected_batch")
		require.NoError(t, err)
	}
	require.NoError(t, tx.QueryRow(`SELECT COUNT(*) FROM octo_original_batches
        WHERE tenant_id=7 AND channel_id='channel' AND root_message_id='root' AND manifest_hash='digest'`).Scan(&n))
	require.Equal(t, 2, n)
}
