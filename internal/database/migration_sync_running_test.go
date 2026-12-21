package database

import (
	"database/sql"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestSQLiteRunningSyncMigration(t *testing.T) {
	testRunningSyncMigration(t, openSQLiteDB(t, filepath.Join(t.TempDir(), "sync.db")), "sqlite/000096_sync_running_unique")
}

func TestPostgresRunningSyncMigration(t *testing.T) {
	dsn := os.Getenv("WEKNORA_MIGRATION_TEST_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("disposable PostgreSQL DSN not configured")
	}
	db, err := sql.Open("postgres", dsn)
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	testRunningSyncMigration(t, db, "versioned/000180_sync_running_unique")
}

func testRunningSyncMigration(t *testing.T, db *sql.DB, name string) {
	t.Helper()
	tx, err := db.Begin()
	require.NoError(t, err)
	t.Cleanup(func() { _ = tx.Rollback() })
	exec := func(statement string) {
		t.Helper()
		_, err := tx.Exec(statement)
		require.NoError(t, err)
	}
	script := func(kind string) string {
		t.Helper()
		raw, err := os.ReadFile(filepath.Join(sqliteRepoRoot(t), "migrations", name+"."+kind+".sql"))
		require.NoError(t, err)
		return string(raw)
	}
	exec("CREATE TEMP TABLE sync_logs(data_source_id text NOT NULL, status text NOT NULL)")
	exec("INSERT INTO sync_logs VALUES ('source','running'),('source','failed'),('other','running')")
	const duplicate = "INSERT INTO sync_logs VALUES ('source','running')"
	exec("SAVEPOINT legacy_conflict")
	exec(duplicate)
	_, err = tx.Exec(script("up"))
	require.Error(t, err)
	exec("ROLLBACK TO SAVEPOINT legacy_conflict")
	exec(script("up"))
	exec("SAVEPOINT concurrent_start")
	_, err = tx.Exec(duplicate)
	require.Error(t, err)
	exec("ROLLBACK TO SAVEPOINT concurrent_start")
	exec("UPDATE sync_logs SET status = 'failed' WHERE data_source_id = 'source'")
	exec(duplicate)
	exec(script("down"))
	exec(duplicate)
}
