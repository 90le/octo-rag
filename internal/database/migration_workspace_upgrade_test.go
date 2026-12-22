package database

import (
	"database/sql"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/Tencent/WeKnora/migrations"
)

// Keep the old database intact as a recovery point. Exercise the actual
// migration runner only on synthetic, disposable copies of that database.
func TestWorkspacePolicyMigrationFromV130(t *testing.T) {
	t.Run("sqlite", func(t *testing.T) {
		dir := t.TempDir()
		prev := filepath.Join(dir, "prior.db")
		candidate := filepath.Join(dir, "candidate.db")
		opts := MigrationOptions{SQLiteDBPath: prev, MigrationsDir: stageSQLiteMigrationsUpTo(t, 97), StopOnMigrationError: true}
		require.NoError(t, RunMigrationsWithOptions("sqlite3://unused", opts))
		old := openSQLiteDB(t, prev)
		seedPriorWorkspace(t, old, 97)
		// Use SQLite's snapshot, including all committed WAL data.
		_, err := old.Exec("VACUUM INTO ?", candidate)
		require.NoError(t, err)
		opts.SQLiteDBPath = candidate
		opts.MigrationsDir = stageSQLiteMigrationsUpTo(t, 98)
		priorOpen := openSQLiteDB(t, candidate)
		checkWorkspaceUpgrade(t, "sqlite3://unused", opts, priorOpen, 98)
		seedOpenConnection(t, priorOpen)
		next := filepath.Join(dir, "open.db")
		_, err = priorOpen.Exec("VACUUM INTO ?", next)
		require.NoError(t, err)
		opts.SQLiteDBPath = next
		opts.MigrationsDir = stageSQLiteMigrationsUpTo(t, 99)
		beforeSuite := openSQLiteDB(t, next)
		checkOpenUpgrade(t, "sqlite3://unused", opts, beforeSuite, 99)
		seedSuiteGrants(t, beforeSuite)
		suite := filepath.Join(dir, "suite.db")
		_, err = beforeSuite.Exec("VACUUM INTO ?", suite)
		require.NoError(t, err)
		opts.SQLiteDBPath = suite
		opts.MigrationsDir = stageSQLiteMigrationsUpTo(t, 100)
		beforeWrites := openSQLiteDB(t, suite)
		checkSuiteUpgrade(t, "sqlite3://unused", opts, beforeWrites, 100)
		opts.MigrationsDir = stageSQLiteMigrationsUpTo(t, 103)
		require.NoError(t, RunMigrationsWithOptions("sqlite3://unused", opts))
		seedWorkspaceWrites(t, beforeWrites, 103)
		writes := filepath.Join(dir, "writes.db")
		_, err = beforeWrites.Exec("VACUUM INTO ?", writes)
		require.NoError(t, err)
		opts.SQLiteDBPath = writes
		opts.MigrationsDir = stageSQLiteMigrationsUpTo(t, 104)
		checkWorkspaceWrites(t, "sqlite3://unused", opts, openSQLiteDB(t, writes), 104)
		assertWorkspaceState(t, beforeWrites, 103)
		require.False(t, sqliteTableExists(t, beforeWrites, "octo_workspace_writes"))
		require.False(t, sqliteTableExists(t, beforeWrites, "octo_workspace_usage"))
		assertWorkspaceState(t, beforeSuite, 99)
		_, err = beforeSuite.Exec("SELECT suite_sources FROM octo_skill_grants")
		require.Error(t, err)
		assertWorkspaceState(t, priorOpen, 98)
		require.False(t, sqliteTableExists(t, priorOpen, "octo_open_knowledge_files"))
		assertWorkspaceState(t, old, 97)
		require.False(t, sqliteTableExists(t, old, "workspace_policies"))
	})
	t.Run("postgres", testWorkspacePostgresUpgrade)
}

func testWorkspacePostgresUpgrade(t *testing.T) {
	dsn := os.Getenv("WEKNORA_MIGRATION_TEST_POSTGRES_DSN")
	if dsn == "" {
		require.NotEqual(t, "1", os.Getenv("WEKNORA_REQUIRE_INTEGRATION"))
		t.Skip("requires a disposable migration database")
	}
	u, err := url.Parse(dsn)
	require.NoError(t, err)
	admin, err := sql.Open("postgres", dsn)
	require.NoError(t, err)
	t.Cleanup(func() { _ = admin.Close() })
	create := func(name, template string) string {
		_, err := admin.Exec("CREATE DATABASE " + name + " TEMPLATE " + template)
		require.NoError(t, err)
		t.Cleanup(func() {
			_, err := admin.Exec("DROP DATABASE " + name)
			require.NoError(t, err)
		})
		copyURL := *u
		copyURL.Path = "/" + name
		copyURL.RawPath = ""
		return copyURL.String()
	}
	priorName := fmt.Sprintf("weknora_test_policy_%d", time.Now().UnixNano())
	priorDSN := create(priorName, "template1")
	dir := t.TempDir()
	entries, err := migrations.VersionedFS.ReadDir("versioned")
	require.NoError(t, err)
	stage := func(minimum, maximum int) {
		for _, entry := range entries {
			prefix, _, _ := strings.Cut(entry.Name(), "_")
			version, err := strconv.Atoi(prefix)
			if err != nil || version < minimum || version > maximum {
				continue
			}
			data, err := migrations.VersionedFS.ReadFile("versioned/" + entry.Name())
			require.NoError(t, err)
			require.NoError(t, os.WriteFile(filepath.Join(dir, entry.Name()), data, 0o600))
		}
	}
	stage(0, 181)
	opts := MigrationOptions{MigrationsDir: dir, StopOnMigrationError: true}
	require.NoError(t, RunMigrationsWithOptions(priorDSN, opts))
	open := func(target string) *sql.DB {
		db, err := sql.Open("postgres", target)
		require.NoError(t, err)
		t.Cleanup(func() { _ = db.Close() })
		return db
	}
	old := open(priorDSN)
	seedPriorWorkspace(t, old, 181)
	require.NoError(t, old.Close())
	candidate := create(priorName+"_copy", priorName)
	stage(182, 182)
	priorOpen := open(candidate)
	checkWorkspaceUpgrade(t, candidate, opts, priorOpen, 182)
	seedOpenConnection(t, priorOpen)
	require.NoError(t, priorOpen.Close())
	next := create(priorName+"_open", priorName+"_copy")
	stage(183, 183)
	beforeSuite := open(next)
	checkOpenUpgrade(t, next, opts, beforeSuite, 183)
	seedSuiteGrants(t, beforeSuite)
	require.NoError(t, beforeSuite.Close())
	suite := create(priorName+"_suite", priorName+"_open")
	stage(184, 184)
	beforeWrites := open(suite)
	checkSuiteUpgrade(t, suite, opts, beforeWrites, 184)
	stage(185, 187)
	require.NoError(t, RunMigrationsWithOptions(suite, opts))
	seedWorkspaceWrites(t, beforeWrites, 187)
	require.NoError(t, beforeWrites.Close())
	writes := create(priorName+"_writes", priorName+"_suite")
	stage(188, 188)
	checkWorkspaceWrites(t, writes, opts, open(writes), 188)
	original := open(suite)
	assertWorkspaceState(t, original, 187)
	var missing bool
	require.NoError(t, original.QueryRow("SELECT to_regclass('octo_workspace_writes') IS NULL AND to_regclass('octo_workspace_usage') IS NULL").Scan(&missing))
	require.True(t, missing)
	recovery := open(next)
	assertWorkspaceState(t, recovery, 183)
	_, err = recovery.Exec("SELECT suite_sources FROM octo_skill_grants")
	require.Error(t, err)
	untouched := open(candidate)
	assertWorkspaceState(t, untouched, 182)
	var unmodified bool
	require.NoError(t, untouched.QueryRow("SELECT to_regclass('octo_open_knowledge_files') IS NULL").Scan(&unmodified))
	require.True(t, unmodified)
	prior := open(priorDSN)
	assertWorkspaceState(t, prior, 181)
	var absent bool
	require.NoError(t, prior.QueryRow("SELECT to_regclass('workspace_policies') IS NULL").Scan(&absent))
	require.True(t, absent)
}

func seedSuiteGrants(t *testing.T, db *sql.DB) {
	t.Helper()
	_, err := db.Exec(`INSERT INTO octo_skill_grants(tenant_id,agent_id,catalog_id,bundle_sha256,execution,name,updated_at)
	VALUES (7,'old-a','c1','v1','prompt','summary',CURRENT_TIMESTAMP),
	(7,'old-b','c1','v2','revoked','summary',CURRENT_TIMESTAMP)`)
	require.NoError(t, err)
}

func checkSuiteUpgrade(t *testing.T, dsn string, opts MigrationOptions, db *sql.DB, version int) {
	t.Helper()
	for range 2 {
		require.NoError(t, RunMigrationsWithOptions(dsn, opts))
		assertWorkspaceState(t, db, version)
		var count int
		require.NoError(t, db.QueryRow(`SELECT COUNT(*) FROM octo_skill_grants
		WHERE tenant_id=7 AND catalog_id='c1' AND suite_sources='' AND
		((agent_id='old-a' AND execution='prompt' AND bundle_sha256='v1') OR
		(agent_id='old-b' AND execution='revoked' AND bundle_sha256='v2'))`).Scan(&count))
		require.Equal(t, 2, count)
	}
}

func seedOpenConnection(t *testing.T, db *sql.DB) {
	t.Helper()
	_, err := db.Exec("INSERT INTO octo_connections(tenant_id,account_id,token,updated_at) VALUES (7,'test','fixture',CURRENT_TIMESTAMP)")
	require.NoError(t, err)
}

func checkOpenUpgrade(t *testing.T, dsn string, opts MigrationOptions, db *sql.DB, version int) {
	t.Helper()
	for range 2 {
		require.NoError(t, RunMigrationsWithOptions(dsn, opts))
		assertWorkspaceState(t, db, version)
		var marker string
		require.NoError(t, db.QueryRow("SELECT open_knowledge_revision FROM octo_connections WHERE tenant_id=7 AND account_id='test'").Scan(&marker))
		require.Empty(t, marker)
		var rows int
		require.NoError(t, db.QueryRow("SELECT COUNT(*) FROM octo_open_knowledge_policies").Scan(&rows))
		require.Zero(t, rows)
		require.NoError(t, db.QueryRow("SELECT COUNT(*) FROM octo_open_knowledge_files").Scan(&rows))
		require.Zero(t, rows)
		require.NoError(t, db.QueryRow("SELECT COUNT(*) FROM workspace_policies WHERE tenant_id=7 AND revision=1").Scan(&rows))
		require.Equal(t, 1, rows)
	}
}

func seedPriorWorkspace(t *testing.T, db *sql.DB, version int) {
	t.Helper()
	_, err := db.Exec("INSERT INTO tenant_sandbox_configs(id,tenant_id,name,sandbox_type,config) VALUES ('before',7,'prior','disabled','{}')")
	require.NoError(t, err)
	assertWorkspaceState(t, db, version)
}

func assertWorkspaceState(t *testing.T, db *sql.DB, version int) {
	t.Helper()
	var actual int
	var dirty bool
	require.NoError(t, db.QueryRow("SELECT version,dirty FROM schema_migrations").Scan(&actual, &dirty))
	require.Equal(t, version, actual)
	require.False(t, dirty)
	var config string
	require.NoError(t, db.QueryRow("SELECT config FROM tenant_sandbox_configs WHERE id='before' AND tenant_id=7 AND name='prior'").Scan(&config))
	require.JSONEq(t, "{}", config)
}

func checkWorkspaceUpgrade(t *testing.T, dsn string, opts MigrationOptions, db *sql.DB, version int) {
	t.Helper()
	for range 2 {
		require.NoError(t, RunMigrationsWithOptions(dsn, opts))
		assertWorkspaceState(t, db, version)
		var count int
		require.NoError(t, db.QueryRow("SELECT COUNT(*) FROM workspace_policies").Scan(&count))
		require.Zero(t, count, "upgrading must not opt existing tenants in")
	}
	_, err := db.Exec("INSERT INTO workspace_policies(tenant_id,revision,settings,updated_by,reason,updated_at) VALUES (7,1,'{}','test','test',CURRENT_TIMESTAMP)")
	require.NoError(t, err)
}
