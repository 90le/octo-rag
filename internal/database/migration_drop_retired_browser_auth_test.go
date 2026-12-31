package database

import (
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/golang-migrate/migrate/v4"
	sqlite3migrate "github.com/golang-migrate/migrate/v4/database/sqlite3"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/Tencent/WeKnora/migrations"
)

var retiredBrowserAuthTables = []string{"browser_devices", "browser_pairings", "browser_task_interruptions"}

const retiredBrowserAuthSeed = `
INSERT INTO browser_devices
    (scope_key, id, tenant, "user", label, token_hash, previous_hash, previous_until, expires_at,
     renew_after, created_at, last_seen_at, revoked_at, owner, owner_url, lease_key, lease_until)
VALUES ('scope', 'device', 7, 'employee', 'fixture', 'device-hash', 'previous', CURRENT_TIMESTAMP,
        CURRENT_TIMESTAMP, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP, NULL,
        'owner', 'https://example.invalid', 'lease', CURRENT_TIMESTAMP);
INSERT INTO browser_pairings (scope_key, token_hash, tenant, "user", expires_at)
VALUES ('scope', 'pairing-hash', 7, 'employee', CURRENT_TIMESTAMP);
INSERT INTO browser_task_interruptions (scope_key, session) VALUES ('scope', 'session');`

func requireBrowserAuthRows(t *testing.T, db interface {
	QueryRow(string, ...any) *sql.Row
},
) {
	t.Helper()
	var count int
	require.NoError(t, db.QueryRow(`
		SELECT count(*) FROM browser_devices d
		JOIN browser_pairings p USING (scope_key, tenant, "user")
		JOIN browser_task_interruptions i USING (scope_key)
		WHERE d.scope_key = 'scope' AND d.tenant = 7 AND d."user" = 'employee'
		  AND d.id = 'device' AND d.token_hash = 'device-hash' AND d.lease_key = 'lease'
		  AND p.token_hash = 'pairing-hash' AND i.session = 'session'`).Scan(&count))
	require.Equal(t, 1, count)
}

func TestSQLiteMigrationsDropRetiredBrowserAuthTables(t *testing.T) {
	dir := t.TempDir()
	live := filepath.Join(dir, "candidate.db")
	backup := filepath.Join(dir, "before.db")
	opts := MigrationOptions{SQLiteDBPath: live, MigrationsDir: stageSQLiteMigrationsUpTo(t, 112)}
	db := openSQLiteDB(t, live)
	driver, err := sqlite3migrate.WithInstance(db, &sqlite3migrate.Config{})
	require.NoError(t, err)
	m, err := migrate.NewWithDatabaseInstance("file://"+filepath.ToSlash(opts.MigrationsDir), "sqlite3", driver)
	require.NoError(t, err)
	t.Cleanup(func() { _, _ = m.Close() })

	check := func(db *sql.DB, wantVersion int, present bool) {
		t.Helper()
		version, dirty := sqliteMigrationState(t, db)
		require.Equal(t, wantVersion, version)
		require.False(t, dirty)
		for _, table := range retiredBrowserAuthTables {
			require.Equal(t, present, sqliteTableExists(t, db, table), "table %s at %d", table, version)
		}
		require.Equal(t, present, sqliteIndexExists(t, db, "browser_pairings_expiry"))
	}
	require.NoError(t, m.Migrate(111))
	check(db, 111, true)
	_, err = db.Exec(retiredBrowserAuthSeed)
	require.NoError(t, err)
	_, err = db.Exec("INSERT INTO tenants (id, name, business) VALUES (7, 'sentinel', 'migration-test')")
	require.NoError(t, err)
	_, err = db.Exec("VACUUM INTO ?", backup)
	require.NoError(t, err)

	require.NoError(t, m.Steps(1))
	check(db, 112, false)
	var business string
	require.NoError(t, db.QueryRow("SELECT business FROM tenants WHERE id = 7 AND name = 'sentinel'").Scan(&business))
	require.Equal(t, "migration-test", business)
	require.NoError(t, RunMigrationsWithOptions("sqlite3://unused", opts))
	check(db, 112, false)

	// Down restores only the schema. The same keys must be insertable again.
	require.NoError(t, m.Steps(-1))
	check(db, 111, true)
	_, err = db.Exec(retiredBrowserAuthSeed)
	require.NoError(t, err)
	requireBrowserAuthRows(t, db)
	require.NoError(t, m.Steps(1))
	check(db, 112, false)

	restored := openSQLiteDB(t, backup)
	check(restored, 111, true)
	requireBrowserAuthRows(t, restored)
}

func TestPostgresMigrationsDropRetiredBrowserAuthTables(t *testing.T) {
	dsn := os.Getenv("WEKNORA_MIGRATION_TEST_POSTGRES_DSN")
	if dsn == "" {
		if os.Getenv("WEKNORA_REQUIRE_INTEGRATION") == "1" {
			t.Fatal("missing isolated PostgreSQL migration DSN")
		}
		t.Skip("disposable PostgreSQL DSN not configured")
	}
	root := sqliteRepoRoot(t)
	require.NoError(t, RunMigrationsWithOptions(dsn, MigrationOptions{}))
	db, err := sql.Open("postgres", dsn)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	var version int
	var dirty bool
	require.NoError(t, db.QueryRow("SELECT version, dirty FROM public.schema_migrations").Scan(&version, &dirty))
	require.Equal(t, latestVersionedMigration(t, root), version)
	require.False(t, dirty)

	tx, err := db.Begin()
	require.NoError(t, err)
	t.Cleanup(func() { _ = tx.Rollback() })
	check := func(schema string, present bool) {
		t.Helper()
		relations := append(append([]string(nil), retiredBrowserAuthTables...), "browser_pairings_expiry")
		for _, name := range relations {
			relation := schema + "." + name
			var missing bool
			require.NoError(t, tx.QueryRow("SELECT to_regclass($1) IS NULL", relation).Scan(&missing))
			require.Equal(t, !present, missing, "relation %s", relation)
		}
	}
	check("public", false)

	exec := func(statement string) {
		t.Helper()
		_, err := tx.Exec(statement)
		require.NoError(t, err)
	}
	read := func(name string) string {
		t.Helper()
		data, err := migrations.VersionedFS.ReadFile("versioned/" + name)
		require.NoError(t, err)
		return string(data)
	}
	schema := "browser_auth_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	exec("CREATE SCHEMA " + schema)
	exec("SET LOCAL search_path = " + schema)
	exec(read("000093_browser_authorization.up.sql"))
	check(schema, true)
	exec(retiredBrowserAuthSeed)
	exec("SAVEPOINT before_drop")
	up := read("000196_drop_retired_browser_auth_tables.up.sql")
	exec(up)
	check(schema, false)
	exec("ROLLBACK TO SAVEPOINT before_drop")
	check(schema, true)
	requireBrowserAuthRows(t, tx)

	exec(up)
	check(schema, false)
	exec(read("000196_drop_retired_browser_auth_tables.down.sql"))
	check(schema, true)
	exec(retiredBrowserAuthSeed)
	requireBrowserAuthRows(t, tx)
	exec(up)
	check(schema, false)
}
