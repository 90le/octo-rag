package database

import (
	"database/sql"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func seedWorkspaceWrites(t *testing.T, db *sql.DB, version int) {
	t.Helper()
	assertWorkspaceState(t, db, version)
	_, err := db.Exec(`INSERT INTO octo_workspace_heads(scope_key,tenant_id,identity_json,current_id,sequence_no)
 VALUES ('before-writes',7,'{}','old-revision',1);
 INSERT INTO octo_workspace_revisions(id,scope_key,sequence_no,operation_id,payload_hash,manifest_json,created_at)
 VALUES ('old-revision','before-writes',1,'prior','hash','{}',CURRENT_TIMESTAMP);
 INSERT INTO octo_original_batches(tenant_id,channel_id,source_message_id,root_message_id,active_message_id,manifest_hash,manifest,created_at)
 VALUES (7,'channel','original','original','original','digest','{}',CURRENT_TIMESTAMP)`)
	require.NoError(t, err)
}

func checkWorkspaceWrites(t *testing.T, dsn string, opts MigrationOptions, db *sql.DB, version int) {
	t.Helper()
	for range 2 {
		require.NoError(t, RunMigrationsWithOptions(dsn, opts))
		assertWorkspaceState(t, db, version)
	}
	name := "versioned/000188_workspace_writes"
	if version == 104 {
		name = "sqlite/000104_workspace_writes"
		db.SetMaxOpenConns(1)
		_, err := db.Exec("PRAGMA foreign_keys=ON")
		require.NoError(t, err)
	}
	tx, err := db.Begin()
	require.NoError(t, err)
	t.Cleanup(func() { _ = tx.Rollback() })
	count := func(query string, want int) {
		t.Helper()
		var n int
		require.NoError(t, tx.QueryRow(query).Scan(&n))
		require.Equal(t, want, n)
	}
	exec := func(stmt string) {
		t.Helper()
		_, err := tx.Exec(stmt)
		require.NoError(t, err)
	}
	deny := func(stmt string) {
		t.Helper()
		exec("SAVEPOINT invalid_write")
		_, err := tx.Exec(stmt)
		require.Error(t, err)
		exec("ROLLBACK TO SAVEPOINT invalid_write")
		exec("RELEASE SAVEPOINT invalid_write")
	}
	retained := func() {
		t.Helper()
		count("SELECT COUNT(*) FROM octo_workspace_heads h JOIN octo_workspace_revisions r ON h.current_id=r.id AND h.scope_key=r.scope_key WHERE h.tenant_id=7 AND r.operation_id='prior'", 1)
		count("SELECT COUNT(*) FROM octo_original_batches WHERE tenant_id=7 AND manifest_hash='digest'", 1)
	}
	retained()
	count("SELECT COUNT(*) FROM octo_workspace_usage", 0)
	count("SELECT COUNT(*) FROM octo_workspace_writes", 0)
	indexTable := "pg_indexes WHERE schemaname=current_schema() AND indexname"
	if version == 104 {
		indexTable = "sqlite_master WHERE type='index' AND name"
	}
	count("SELECT COUNT(*) FROM "+indexTable+" IN ('idx_workspace_heads_scope_tenant','idx_workspace_writes_tenant_state_expiry','idx_workspace_writes_state_expiry','idx_workspace_writes_store_state_expiry')", 4)
	exec("INSERT INTO octo_workspace_usage VALUES (7,'tenant',0),(8,'tenant',0)")
	deny("INSERT INTO octo_workspace_usage VALUES (7,'tenant',1)")
	deny("UPDATE octo_workspace_usage SET used_bytes=-1")
	const write = `INSERT INTO octo_workspace_writes(scope_key,operation_id,tenant_id,session_key,subject_key,lease_id,request_hash,store_key,reserved_bytes,state,expires_at,staged_json)
 VALUES ('before-writes','op',7,'session','owner','lease','digest','aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa',123,'active',CURRENT_TIMESTAMP,'[]')`
	exec(write)
	count("SELECT COUNT(*) FROM octo_workspace_writes WHERE landed_bytes=0 AND length(store_key)=64", 1)
	deny("UPDATE octo_workspace_writes SET store_key=NULL")
	deny("UPDATE octo_workspace_writes SET store_key='short'")
	deny("UPDATE octo_workspace_writes SET landed_bytes=-1")
	deny("UPDATE octo_workspace_writes SET landed_bytes=124")
	exec("UPDATE octo_workspace_writes SET landed_bytes=123")
	deny("UPDATE octo_workspace_writes SET reserved_bytes=122")
	exec("UPDATE octo_workspace_writes SET landed_bytes=0")
	deny(write)
	deny("UPDATE octo_workspace_writes SET tenant_id=8")
	deny("UPDATE octo_workspace_writes SET reserved_bytes=-1")
	deny("UPDATE octo_workspace_writes SET state='unknown'")
	deny("UPDATE octo_workspace_writes SET lease_id=NULL")
	exec("UPDATE octo_workspace_writes SET state='aborted'")
	exec("UPDATE octo_workspace_writes SET state='committed'")
	count("SELECT COUNT(*) FROM octo_workspace_writes WHERE tenant_id=7 AND state='committed' AND reserved_bytes=123", 1)
	// Only test DDL symmetry inside the disposable transaction. Recovery uses
	// the intact prior database, never the down script.
	down, err := os.ReadFile(filepath.Join(sqliteRepoRoot(t), "migrations", name+".down.sql"))
	require.NoError(t, err)
	exec(string(down))
	retained()
	require.NoError(t, tx.Rollback())
	assertWorkspaceState(t, db, version)
}
