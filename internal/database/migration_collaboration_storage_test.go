package database

import (
	"database/sql"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestSQLiteCollaborationStorageMigration(t *testing.T) {
	db := openSQLiteDB(t, filepath.Join(t.TempDir(), "collaboration.db")+"?_foreign_keys=on")
	testCollaborationStorageMigration(t, db, false)
}

func TestPostgresCollaborationStorageMigration(t *testing.T) {
	dsn := os.Getenv("WEKNORA_MIGRATION_TEST_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("disposable PostgreSQL DSN not configured")
	}
	db, err := sql.Open("postgres", dsn)
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	testCollaborationStorageMigration(t, db, true)
}

func testCollaborationStorageMigration(t *testing.T, db *sql.DB, pg bool) {
	t.Helper()
	tx, err := db.Begin()
	require.NoError(t, err)
	t.Cleanup(func() { _ = tx.Rollback() })
	exec := func(query string) {
		t.Helper()
		_, err := tx.Exec(query)
		require.NoError(t, err)
	}
	script := func(name string) string {
		t.Helper()
		b, err := os.ReadFile(filepath.Join(sqliteRepoRoot(t), "migrations", name+".sql"))
		require.NoError(t, err)
		return string(b)
	}
	baseline, next := "sqlite/000066_agent_collaborations", "sqlite/000097_collaboration_storage"
	if pg {
		baseline, next = "versioned/000150_agent_collaborations", "versioned/000181_collaboration_storage"
		exec("CREATE SCHEMA collaboration_storage_fixture")
		exec("SET LOCAL search_path=collaboration_storage_fixture")
	}
	exec(script(baseline + ".up"))
	exec(`INSERT INTO agent_collaborations (id,tenant_id,user_id,session_id,status,version,data,updated_at)
VALUES ('a',7,'owner','parent','completed',12,'{"ParentMessageID":"new","Members":[{"session_id":"one"},{"session_id":"two"},{"session_id":"one"}]}',CURRENT_TIMESTAMP),
('b',8,'owner','other','active',4,'{"Members":null}',CURRENT_TIMESTAMP)`)
	exec(script(next + ".up"))
	var count int
	require.NoError(t, tx.QueryRow(`SELECT count(*) FROM agent_collaboration_children c JOIN agent_collaborations g
ON c.group_id=g.id WHERE g.parent_message_id='new' AND g.version=12 AND g.runtime_data='' AND g.tenant_id=7`).Scan(&count))
	require.Equal(t, 2, count)
	exec(script(next + ".down"))
	exec(script(next + ".up"))
	exec("INSERT INTO agent_collaboration_payloads(group_id,body) VALUES ('a','{}')")
	exec("UPDATE agent_collaborations SET runtime_data='{}' WHERE id='a'")
	exec("SAVEPOINT protect_split")
	_, err = tx.Exec(script(next + ".down"))
	require.Error(t, err)
	exec("ROLLBACK TO SAVEPOINT protect_split")
	exec("DELETE FROM agent_collaborations WHERE id='a'")
	for _, table := range []string{"agent_collaboration_children", "agent_collaboration_payloads"} {
		require.NoError(t, tx.QueryRow("SELECT count(*) FROM "+table).Scan(&count))
		require.Zero(t, count)
	}
}
