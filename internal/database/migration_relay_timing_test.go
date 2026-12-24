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

const relayTimingSeed = `
INSERT INTO octo_connections(tenant_id,account_id,token,verified_identity,updated_at)
VALUES (7,'relay','cipher','{}',CURRENT_TIMESTAMP);
INSERT INTO octo_relay_targets(tenant_id,id,account_id,group_id,bot_uid,connection_revision,enabled,revision)
VALUES (7,'target','relay','group','bot','revision',true,1);
INSERT INTO octo_relay_threads(tenant_id,id,target_id,target_revision,channel_id,scope_id,session_id,user_id,generation,group_id,subarea_id)
VALUES (7,'thread','target',1,'channel','scope','session','employee',1,'group','child');
INSERT INTO octo_relay_threads(tenant_id,id,target_id,target_revision,channel_id,scope_id,session_id,user_id,generation,group_id,subarea_id)
VALUES (7,'thread2','target',1,'channel','scope','session','employee2',1,'group','child2');
INSERT INTO octo_relay_turns(tenant_id,id,thread_id,request_key,original_id,deadline,state)
VALUES (7,'legacy-turn','thread','legacy-key','original',1234567890,'waiting');
INSERT INTO octo_relay_claims(tenant_id,kind,request_key,target_id,revision,child,receipt,seq)
VALUES (7,'question','legacy-claim','target',1,'child','received',1);`

func TestSQLiteRelayTimingMigrationPreservesLegacyRows(t *testing.T) {
	live := filepath.Join(t.TempDir(), "relay.db")
	migrate := func(version int) {
		t.Helper()
		require.NoError(t, RunMigrationsWithOptions("sqlite3://unused", MigrationOptions{
			SQLiteDBPath: live, MigrationsDir: stageSQLiteMigrationsUpTo(t, version),
		}))
	}
	migrate(104)
	db := openSQLiteDB(t, live)
	_, err := db.Exec(relayTimingSeed)
	require.NoError(t, err)

	for range 2 {
		migrate(105)
	}
	version, dirty := sqliteMigrationState(t, db)
	require.EqualValues(t, 105, version)
	require.False(t, dirty)
	for table, columns := range map[string][]string{
		"octo_relay_claims": {"confirmed_at"},
		"octo_relay_turns":  {"wait_seconds", "confirmed_at"},
	} {
		for _, column := range columns {
			require.True(t, sqliteColumnExists(t, db, table, column), "%s.%s", table, column)
		}
	}
	require.True(t, sqliteIndexExists(t, db, "octo_relay_claims_confirmed"))
	require.True(t, sqliteIndexExists(t, db, "octo_relay_turns_wait_confirmed"))

	var deadline, waitSeconds, confirmedAt int64
	require.NoError(t, db.QueryRow(`SELECT deadline,wait_seconds,confirmed_at FROM octo_relay_turns WHERE id='legacy-turn'`).
		Scan(&deadline, &waitSeconds, &confirmedAt))
	require.EqualValues(t, 1234567890, deadline)
	require.Zero(t, waitSeconds)
	require.Zero(t, confirmedAt)
	require.NoError(t, db.QueryRow(`SELECT confirmed_at FROM octo_relay_claims WHERE request_key='legacy-claim'`).Scan(&confirmedAt))
	require.Zero(t, confirmedAt)

	// An older image selects and inserts using only the pre-105 columns.
	var legacyDeadline int64
	require.NoError(t, db.QueryRow(`SELECT deadline FROM octo_relay_turns WHERE id='legacy-turn'`).Scan(&legacyDeadline))
	require.EqualValues(t, 1234567890, legacyDeadline)
	_, err = db.Exec(`INSERT INTO octo_relay_turns(tenant_id,id,thread_id,request_key,original_id,deadline,state)
VALUES (7,'old-image-row','thread2','old-image-key','old-image',2222222222,'pending')`)
	require.NoError(t, err)
	require.NoError(t, db.QueryRow(`SELECT wait_seconds,confirmed_at FROM octo_relay_turns WHERE id='old-image-row'`).
		Scan(&waitSeconds, &confirmedAt))
	require.Zero(t, waitSeconds)
	require.Zero(t, confirmedAt)

	for _, invalid := range []string{
		`UPDATE octo_relay_turns SET wait_seconds=-1 WHERE id='legacy-turn'`,
		`UPDATE octo_relay_turns SET confirmed_at=-1 WHERE id='legacy-turn'`,
		`UPDATE octo_relay_claims SET confirmed_at=-1 WHERE request_key='legacy-claim'`,
	} {
		_, err = db.Exec(invalid)
		require.Error(t, err, invalid)
	}

	tx, err := db.Begin()
	require.NoError(t, err)
	t.Cleanup(func() { _ = tx.Rollback() })
	raw, err := os.ReadFile(filepath.Join(sqliteRepoRoot(t), "migrations", "sqlite", "000105_octo_relay_request_timing.down.sql"))
	require.NoError(t, err)
	_, err = tx.Exec(string(raw))
	require.NoError(t, err)
	var count int
	require.NoError(t, tx.QueryRow(`SELECT COUNT(*) FROM octo_relay_turns WHERE id='legacy-turn' AND deadline=1234567890`).Scan(&count))
	require.Equal(t, 1, count, "schema symmetry rollback must retain legacy rows")
	up, err := os.ReadFile(filepath.Join(sqliteRepoRoot(t), "migrations", "sqlite", "000105_octo_relay_request_timing.up.sql"))
	require.NoError(t, err)
	_, err = tx.Exec(string(up))
	require.NoError(t, err, "down followed by up must remain valid")
	require.NoError(t, tx.QueryRow(`SELECT wait_seconds,confirmed_at FROM octo_relay_turns WHERE id='legacy-turn'`).
		Scan(&waitSeconds, &confirmedAt))
	require.Zero(t, waitSeconds)
	require.Zero(t, confirmedAt)
	require.NoError(t, tx.Rollback())
}

func TestPostgresRelayTimingMigrationPreservesLegacyRows(t *testing.T) {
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
	schema := "relay_timing_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	exec := func(statement string) {
		t.Helper()
		_, err := tx.Exec(statement)
		require.NoError(t, err)
	}
	read := func(name string) string {
		t.Helper()
		raw, err := os.ReadFile(filepath.Join(sqliteRepoRoot(t), "migrations", name))
		require.NoError(t, err)
		return string(raw)
	}
	exec("CREATE SCHEMA " + schema)
	exec("SET LOCAL search_path = " + schema)
	// 000119/000120 alter the real Octo scope schema; only the unrelated
	// knowledge-base parent needed by its foreign key is stubbed.
	exec("CREATE TABLE knowledge_bases (id VARCHAR(36) PRIMARY KEY)")
	exec(read("versioned/000119_octo_scopes.up.sql"))
	exec(read("versioned/000120_octo_connections.up.sql"))
	exec(read("versioned/000127_octo_verified_identity.up.sql"))
	exec(read("versioned/000168_octo_relay.up.sql"))
	exec(read("versioned/000171_octo_relay_runtime.up.sql"))
	exec(relayTimingSeed)
	up := read("versioned/000189_octo_relay_request_timing.up.sql")
	exec(up)

	var deadline, waitSeconds, confirmedAt int64
	require.NoError(t, tx.QueryRow(`SELECT deadline,wait_seconds,confirmed_at FROM octo_relay_turns WHERE id='legacy-turn'`).
		Scan(&deadline, &waitSeconds, &confirmedAt))
	require.EqualValues(t, 1234567890, deadline)
	require.Zero(t, waitSeconds)
	require.Zero(t, confirmedAt)
	require.NoError(t, tx.QueryRow(`SELECT confirmed_at FROM octo_relay_claims WHERE request_key='legacy-claim'`).Scan(&confirmedAt))
	require.Zero(t, confirmedAt)

	// An older image selects and inserts using only pre-189 columns.
	var legacyDeadline int64
	require.NoError(t, tx.QueryRow(`SELECT deadline FROM octo_relay_turns WHERE id='legacy-turn'`).Scan(&legacyDeadline))
	require.EqualValues(t, 1234567890, legacyDeadline)
	exec(`INSERT INTO octo_relay_turns(tenant_id,id,thread_id,request_key,original_id,deadline,state)
		VALUES (7,'pg-old-image','thread2','pg-old-image-key','pg-old-image',2222222222,'pending')`)
	require.NoError(t, tx.QueryRow(`SELECT wait_seconds,confirmed_at FROM octo_relay_turns WHERE id='pg-old-image'`).
		Scan(&waitSeconds, &confirmedAt))
	require.Zero(t, waitSeconds)
	require.Zero(t, confirmedAt)

	var indexes int
	require.NoError(t, tx.QueryRow(`SELECT COUNT(*) FROM pg_indexes WHERE schemaname = $1 AND indexname IN
		('octo_relay_claims_confirmed','octo_relay_turns_wait_confirmed')`, schema).Scan(&indexes))
	require.Equal(t, 2, indexes)
	exec(`SAVEPOINT invalid_timing`)
	_, err = tx.Exec(`UPDATE octo_relay_turns SET wait_seconds=-1 WHERE id='legacy-turn'`)
	require.Error(t, err)
	exec(`ROLLBACK TO SAVEPOINT invalid_timing`)
	exec(`RELEASE SAVEPOINT invalid_timing`)

	exec(read("versioned/000189_octo_relay_request_timing.down.sql"))
	var count int
	require.NoError(t, tx.QueryRow(`SELECT COUNT(*) FROM octo_relay_turns WHERE id='legacy-turn' AND deadline=1234567890`).Scan(&count))
	require.Equal(t, 1, count)
	exec(up)
	require.NoError(t, tx.QueryRow(`SELECT wait_seconds,confirmed_at FROM octo_relay_turns WHERE id='legacy-turn'`).
		Scan(&waitSeconds, &confirmedAt))
	require.Zero(t, waitSeconds)
	require.Zero(t, confirmedAt)

	// The real PostgreSQL migration runner must accept repeated upgrades after
	// the additive round trip; this is not a production down-migration.
	require.NoError(t, tx.Rollback())
	require.NoError(t, RunMigrationsWithOptions(dsn, MigrationOptions{}))
	require.NoError(t, RunMigrationsWithOptions(dsn, MigrationOptions{}))
}
