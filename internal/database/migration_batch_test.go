package database

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestSQLiteSyncAndCollaborationCommitTogether(t *testing.T) {
	path := filepath.Join(t.TempDir(), "prior.db")
	opts := MigrationOptions{SQLiteDBPath: path, MigrationsDir: stageSQLiteMigrationsUpTo(t, 95)}
	upgrade := func() error { return RunMigrationsWithOptions("sqlite3://unused", opts) }
	require.NoError(t, upgrade())
	db := openSQLiteDB(t, path)
	exec := func(q string) {
		t.Helper()
		_, err := db.Exec(q)
		require.NoError(t, err)
	}
	unchanged := func() {
		t.Helper()
		version, dirty := sqliteMigrationState(t, db)
		require.Equal(t, 95, version)
		require.False(t, dirty)
		require.False(t, sqliteIndexExists(t, db, "idx_sync_logs_one_running"))
		require.False(t, sqliteTableExists(t, db, "agent_collaboration_children"))
		require.False(t, sqliteTableExists(t, db, "agent_collaboration_payloads"))
		require.False(t, sqliteColumnExists(t, db, "agent_collaborations", "runtime_data"))
	}
	opts.MigrationsDir = stageSQLiteMigrationsUpTo(t, 96)
	require.ErrorContains(t, upgrade(), "incomplete atomic migration batch")
	unchanged()
	opts.MigrationsDir = ""
	exec(`INSERT INTO data_sources(id,tenant_id,knowledge_base_id,name,type) VALUES('source',1,'kb','test','local');
 INSERT INTO sync_logs(id,data_source_id,tenant_id,status) VALUES ('one','source',1,'running'),('two','source',1,'running')`)
	require.ErrorContains(t, upgrade(), "atomic migration 96")
	unchanged()
	exec(`UPDATE sync_logs SET status='completed';
 INSERT INTO agent_collaborations(id,tenant_id,user_id,session_id,status,version,data,updated_at)
 VALUES ('group',1,'user','parent','completed',4,'not-json',CURRENT_TIMESTAMP)`)
	require.ErrorContains(t, upgrade(), "atomic migration 97")
	unchanged()
	exec(`UPDATE agent_collaborations SET data='{"Scope":{"ID":"group","TenantID":1,"UserID":"user","SessionID":"parent"},"Status":"completed","ParentMessageID":"prior","Members":[null]}'`)
	require.ErrorContains(t, upgrade(), "invalid legacy member")
	unchanged()
	exec(`UPDATE agent_collaborations SET data=replace(data,'[null]','[{"session_id":"child","runs":[]}]');
 CREATE INDEX idx_agent_collab_cleanup ON agent_collaborations(version)`)
	require.ErrorContains(t, upgrade(), "atomic migration 97")
	unchanged()
	exec("DROP INDEX idx_agent_collab_cleanup")
	require.NoError(t, upgrade())
	require.NoError(t, upgrade())
	version, dirty := sqliteMigrationState(t, db)
	require.Equal(t, expectedSQLiteMigrationVersion, version)
	require.False(t, dirty)
	var key string
	require.NoError(t, db.QueryRow(`SELECT parent_message_id||'/'||child_session_id FROM agent_collaborations a JOIN agent_collaboration_children c ON a.id=c.group_id`).Scan(&key))
	require.Equal(t, "prior/child", key)
	require.True(t, sqliteIndexExists(t, db, "idx_sync_logs_one_running"))
	exec("UPDATE schema_migrations SET version=96,dirty=1")
	opts.AutoRecoverDirty = true
	require.ErrorContains(t, upgrade(), "dirty SQLite migration 96")
	version, dirty = sqliteMigrationState(t, db)
	require.Equal(t, 96, version)
	require.True(t, dirty)
}
