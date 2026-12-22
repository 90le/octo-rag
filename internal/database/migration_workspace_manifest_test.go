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

func TestSQLiteWorkspaceManifestMigration(t *testing.T) {
	legacy := filepath.Join(t.TempDir(), "legacy.db")
	require.NoError(t, RunMigrationsWithOptions("sqlite3://unused", MigrationOptions{SQLiteDBPath: legacy, MigrationsDir: stageSQLiteMigrationsUpTo(t, 100)}))
	db := openSQLiteDB(t, legacy)
	_, err := db.Exec("INSERT INTO sessions(id,tenant_id) VALUES ('old-web',7)")
	require.NoError(t, err)
	restore := filepath.Join(t.TempDir(), "restore.db")
	_, err = db.Exec("VACUUM INTO ?", restore)
	require.NoError(t, err)
	require.NoError(t, RunMigrationsWithOptions("sqlite3://unused", MigrationOptions{SQLiteDBPath: legacy, MigrationsDir: stageSQLiteMigrationsUpTo(t, 101)}))
	for _, sample := range []struct {
		db      *sql.DB
		version int
	}{{db, 101}, {openSQLiteDB(t, restore), 100}} {
		version, dirty := sqliteMigrationState(t, sample.db)
		require.EqualValues(t, sample.version, version)
		require.False(t, dirty)
		var count int
		require.NoError(t, sample.db.QueryRow("SELECT COUNT(*) FROM sessions WHERE id='old-web' AND tenant_id=7").Scan(&count))
		require.Equal(t, 1, count)
		require.Equal(t, sample.version == 101, sqliteTableExists(t, sample.db, "octo_workspace_heads"))
	}
	testWorkspaceManifestMigration(t, openSQLiteDB(t, filepath.Join(t.TempDir(), "manifest.db")), "sqlite/000101_workspace_manifest", false)
}

func TestPostgresWorkspaceManifestMigration(t *testing.T) {
	dsn := os.Getenv("WEKNORA_MIGRATION_TEST_POSTGRES_DSN")
	if dsn == "" {
		if os.Getenv("WEKNORA_REQUIRE_INTEGRATION") == "1" {
			t.Fatal("missing isolated migration database")
		}
		t.Skip("disposable PostgreSQL DSN not configured")
	}
	db, err := sql.Open("postgres", dsn)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	testWorkspaceManifestMigration(t, db, "versioned/000185_workspace_manifest", true)
}

func testWorkspaceManifestMigration(t *testing.T, db *sql.DB, name string, pg bool) {
	t.Helper()
	tx, err := db.Begin()
	require.NoError(t, err)
	t.Cleanup(func() { _ = tx.Rollback() })
	exec := func(stmt string) {
		t.Helper()
		_, err := tx.Exec(stmt)
		require.NoError(t, err)
	}
	script := func(kind string) string {
		t.Helper()
		raw, err := os.ReadFile(filepath.Join(sqliteRepoRoot(t), "migrations", name+"."+kind+".sql"))
		require.NoError(t, err)
		return string(raw)
	}
	if pg {
		schema := "manifest_" + strings.ReplaceAll(uuid.NewString(), "-", "")
		exec("CREATE SCHEMA " + schema)
		exec("SET LOCAL search_path = " + schema)
	}
	exec("CREATE TABLE resources (id VARCHAR(36) PRIMARY KEY)")
	exec("INSERT INTO resources VALUES ('original')")
	exec("CREATE TABLE octo_skill_grants (agent_id VARCHAR(36) PRIMARY KEY)")
	exec("INSERT INTO octo_skill_grants VALUES ('agent')")
	parent := "sqlite/000100"
	if pg {
		parent = "versioned/000184"
	}
	matches, err := filepath.Glob(filepath.Join(sqliteRepoRoot(t), "migrations", parent+"_*.up.sql"))
	require.NoError(t, err)
	require.Len(t, matches, 1)
	previous, err := os.ReadFile(matches[0])
	require.NoError(t, err)
	exec(string(previous))
	exec("UPDATE octo_skill_grants SET suite_sources='existing'")
	exec("SAVEPOINT prior_schema")
	exec(script("up"))
	exec("INSERT INTO octo_workspace_heads(scope_key,tenant_id,identity_json) VALUES ('s',7,'{}')")
	exec("INSERT INTO octo_workspace_revisions VALUES ('r','s',1,'op','hash','{}',CURRENT_TIMESTAMP,NULL)")
	exec("INSERT INTO octo_workspace_claims VALUES ('s','r','file','version','original','hash',4)")
	exec("INSERT INTO octo_workspace_deliveries VALUES ('s','r','message',0,'hash')")
	exec("SAVEPOINT failed_action")
	_, err = tx.Exec("INSERT INTO octo_workspace_revisions VALUES ('r2','s',2,'op','hash','{}',CURRENT_TIMESTAMP,NULL)")
	require.Error(t, err)
	exec("ROLLBACK TO SAVEPOINT failed_action")
	exec("ROLLBACK TO SAVEPOINT prior_schema")
	var sources string
	require.NoError(t, tx.QueryRow("SELECT suite_sources FROM octo_skill_grants WHERE agent_id='agent'").Scan(&sources))
	require.Equal(t, "existing", sources)
	exec(script("up"))
	var count int
	require.NoError(t, tx.QueryRow("SELECT COUNT(*) FROM octo_workspace_heads").Scan(&count))
	require.Zero(t, count)
	exec(script("down"))
	require.NoError(t, tx.QueryRow("SELECT COUNT(*) FROM resources WHERE id='original'").Scan(&count))
	require.Equal(t, 1, count)
}
