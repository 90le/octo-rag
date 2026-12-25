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

	"github.com/Tencent/WeKnora/migrations"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

func TestSQLiteTaskControlMigrationIsAdditiveAndIdempotent(t *testing.T) {
	live := filepath.Join(t.TempDir(), "task-controls.db")
	migrate := func(version int) {
		t.Helper()
		require.NoError(t, RunMigrationsWithOptions("sqlite3://unused", MigrationOptions{
			SQLiteDBPath: live, MigrationsDir: stageSQLiteMigrationsUpTo(t, version),
		}))
	}
	migrate(105)
	db := openSQLiteDB(t, live)
	require.False(t, sqliteTableExists(t, db, "octo_task_refs"))
	require.False(t, sqliteTableExists(t, db, "octo_task_controls"))
	_, err := db.Exec(`INSERT INTO octo_message_inbox(channel_id,message_id,tenant_id,input,state)
		VALUES ('channel','legacy-message',7,'{}','delivered')`)
	require.NoError(t, err)

	migrate(106)
	migrate(106)
	version, dirty := sqliteMigrationState(t, db)
	require.EqualValues(t, 106, version)
	require.False(t, dirty)
	for _, table := range []string{"octo_task_refs", "octo_task_controls"} {
		require.True(t, sqliteTableExists(t, db, table), table)
	}
	for _, index := range []string{
		"octo_task_refs_source_unique", "octo_task_refs_owner_candidates",
		"octo_task_refs_room_candidates", "octo_task_refs_source_lookup",
		"octo_task_refs_progress_lookup", "octo_task_refs_recovery",
		"octo_task_controls_task", "octo_task_controls_actor",
		"octo_task_controls_pending", "octo_task_controls_pending_apply",
	} {
		require.True(t, sqliteIndexExists(t, db, index), index)
	}
	var inboxCount int
	require.NoError(t, db.QueryRow(`SELECT COUNT(*) FROM octo_message_inbox WHERE message_id='legacy-message'`).Scan(&inboxCount))
	require.Equal(t, 1, inboxCount)

	_, err = db.Exec(`INSERT INTO octo_task_refs(tenant_id,channel_id,task_id,source_message_id)
		VALUES(7,'channel','task-a','message-a')`)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO octo_task_refs(tenant_id,channel_id,task_id,source_message_id)
		VALUES(7,'channel','task-a','message-a')`)
	require.Error(t, err, "task reference primary key must be unique")
	_, err = db.Exec(`INSERT INTO octo_task_refs(tenant_id,channel_id,bot_id,task_id,source_message_id)
		VALUES(7,'channel','bot-b','task-b','message-a')`)
	require.NoError(t, err, "the same source message is isolated per Bot identity")
	_, err = db.Exec(`INSERT INTO octo_task_refs(tenant_id,channel_id,bot_id,task_id,source_message_id)
		VALUES(7,'channel','bot-b','task-a','message-b')`)
	require.NoError(t, err, "task reference primary key is isolated per Bot identity")
	_, err = db.Exec(`INSERT INTO octo_task_refs(tenant_id,channel_id,bot_id,task_id,source_message_id)
		VALUES(7,'channel','bot-b','task-c','message-a')`)
	require.Error(t, err, "source message uniqueness must not depend on task_id")

	_, err = db.Exec(`INSERT INTO octo_task_controls(tenant_id,channel_id,bot_id,request_message_id,task_id,action,request_digest,state)
		VALUES(7,'channel','bot','request-1','task-a','stop','digest-1','accepted')`)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO octo_task_controls(tenant_id,channel_id,bot_id,request_message_id,task_id,action,request_digest,state)
		VALUES(7,'channel','bot','request-1','task-a','resume','digest-2','accepted')`)
	require.Error(t, err, "control request message must be unique per Bot and channel")
	_, err = db.Exec(`INSERT INTO octo_task_controls(tenant_id,channel_id,bot_id,request_message_id,task_id,action,request_digest,state)
		VALUES(7,'channel','bot-b','request-1','task-b','stop','digest-3','accepted')`)
	require.NoError(t, err, "control request primary key must include the Bot identity")

	// Symmetry-only down/up check; production rollback uses a consistency point.
	tx, err := db.Begin()
	require.NoError(t, err)
	t.Cleanup(func() { _ = tx.Rollback() })
	read := func(name string) string {
		t.Helper()
		raw, err := os.ReadFile(filepath.Join(sqliteRepoRoot(t), "migrations", "sqlite", name))
		require.NoError(t, err)
		return string(raw)
	}
	_, err = tx.Exec(read("000106_octo_task_controls.down.sql"))
	require.NoError(t, err)
	var preserved int
	require.NoError(t, tx.QueryRow(`SELECT COUNT(*) FROM octo_message_inbox WHERE message_id='legacy-message'`).Scan(&preserved))
	require.Equal(t, 1, preserved)
	_, err = tx.Exec(read("000106_octo_task_controls.up.sql"))
	require.NoError(t, err)
	require.NoError(t, tx.Rollback())
}

func TestPostgresTaskControlMigrationIsAdditiveAndIdempotent(t *testing.T) {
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
	schema := "task_controls_" + strings.ReplaceAll(uuid.NewString(), "-", "")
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
	up := read("versioned/000190_octo_task_controls.up.sql")
	down := read("versioned/000190_octo_task_controls.down.sql")
	exec(up)
	exec(up)
	var indexes int
	require.NoError(t, tx.QueryRow(`SELECT COUNT(*) FROM pg_indexes WHERE schemaname = $1 AND indexname IN
		('octo_task_refs_source_unique','octo_task_refs_owner_candidates','octo_task_refs_room_candidates',
		 'octo_task_refs_source_lookup','octo_task_refs_progress_lookup','octo_task_refs_recovery',
		 'octo_task_controls_task','octo_task_controls_actor','octo_task_controls_pending',
		 'octo_task_controls_pending_apply')`, schema).Scan(&indexes))
	require.Equal(t, 10, indexes)

	exec(`INSERT INTO octo_task_refs(tenant_id,channel_id,task_id,source_message_id)
		VALUES(7,'channel','task-a','message-a')`)
	exec(`SAVEPOINT duplicate_task`)
	_, err = tx.Exec(`INSERT INTO octo_task_refs(tenant_id,channel_id,task_id,source_message_id)
		VALUES(7,'channel','task-a','message-a')`)
	require.Error(t, err)
	exec(`ROLLBACK TO SAVEPOINT duplicate_task`)
	exec(`RELEASE SAVEPOINT duplicate_task`)
	exec(`INSERT INTO octo_task_refs(tenant_id,channel_id,bot_id,task_id,source_message_id)
		VALUES(7,'channel','bot-b','task-b','message-a')`)
	exec(`INSERT INTO octo_task_refs(tenant_id,channel_id,bot_id,task_id,source_message_id)
		VALUES(7,'channel','bot-b','task-a','message-b')`)
	exec(`SAVEPOINT duplicate_source`)
	_, err = tx.Exec(`INSERT INTO octo_task_refs(tenant_id,channel_id,bot_id,task_id,source_message_id)
		VALUES(7,'channel','bot-b','task-c','message-a')`)
	require.Error(t, err)
	exec(`ROLLBACK TO SAVEPOINT duplicate_source`)
	exec(`RELEASE SAVEPOINT duplicate_source`)

	exec(`INSERT INTO octo_task_controls(tenant_id,channel_id,bot_id,request_message_id,task_id,action,request_digest,state)
		VALUES(7,'channel','bot','request-1','task-a','stop','digest-1','accepted')`)
	exec(`SAVEPOINT duplicate_control`)
	_, err = tx.Exec(`INSERT INTO octo_task_controls(tenant_id,channel_id,bot_id,request_message_id,task_id,action,request_digest,state)
		VALUES(7,'channel','bot','request-1','task-a','resume','digest-2','accepted')`)
	require.Error(t, err)
	exec(`ROLLBACK TO SAVEPOINT duplicate_control`)
	exec(`RELEASE SAVEPOINT duplicate_control`)

	exec(down)
	var count int
	require.NoError(t, tx.QueryRow(`SELECT COUNT(*) FROM pg_tables WHERE schemaname = $1 AND tablename IN
		('octo_task_refs','octo_task_controls')`, schema).Scan(&count))
	require.Zero(t, count)
	exec(up)
	require.NoError(t, tx.Rollback())
}

func stagePostgresMigrationsUpTo(t *testing.T, maxVersion int) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "versioned_staged")
	require.NoError(t, os.MkdirAll(dir, 0o755))
	entries, err := migrations.VersionedFS.ReadDir("versioned")
	require.NoError(t, err)
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		prefix, _, ok := strings.Cut(entry.Name(), "_")
		if !ok {
			continue
		}
		version, err := strconv.Atoi(prefix)
		if err != nil || version > maxVersion {
			continue
		}
		data, err := migrations.VersionedFS.ReadFile("versioned/" + entry.Name())
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(filepath.Join(dir, entry.Name()), data, 0o600))
	}
	return dir
}

func TestPostgresTaskControlUpgradeFrom189PreservesLegacyData(t *testing.T) {
	dsn := os.Getenv("WEKNORA_MIGRATION_TEST_POSTGRES_DSN")
	if dsn == "" {
		if os.Getenv("WEKNORA_REQUIRE_INTEGRATION") == "1" {
			t.Fatal("missing isolated PostgreSQL migration DSN")
		}
		t.Skip("disposable PostgreSQL DSN not configured")
	}
	u, err := url.Parse(dsn)
	require.NoError(t, err)
	admin, err := sql.Open("postgres", dsn)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, admin.Close()) })
	name := fmt.Sprintf("weknora_task_control_upgrade_%d", time.Now().UnixNano())
	_, err = admin.Exec("CREATE DATABASE " + name + " TEMPLATE template1")
	require.NoError(t, err)
	t.Cleanup(func() {
		_, dropErr := admin.Exec("DROP DATABASE IF EXISTS " + name)
		require.NoError(t, dropErr)
	})
	copyURL := *u
	copyURL.Path = "/" + name
	copyURL.RawPath = ""
	target := copyURL.String()

	opts := MigrationOptions{MigrationsDir: stagePostgresMigrationsUpTo(t, 189), StopOnMigrationError: true}
	require.NoError(t, RunMigrationsWithOptions(target, opts))
	db, err := sql.Open("postgres", target)
	require.NoError(t, err)
	defer func() { require.NoError(t, db.Close()) }()
	_, err = db.Exec(`INSERT INTO octo_message_inbox(channel_id,message_id,tenant_id,input,state)
		VALUES ('channel','legacy-message',7,'{}','delivered')`)
	require.NoError(t, err)
	var exists bool
	require.NoError(t, db.QueryRow(`SELECT to_regclass('octo_task_refs') IS NOT NULL OR to_regclass('octo_task_controls') IS NOT NULL`).Scan(&exists))
	require.False(t, exists)

	opts.MigrationsDir = stagePostgresMigrationsUpTo(t, 190)
	require.NoError(t, RunMigrationsWithOptions(target, opts))
	require.NoError(t, RunMigrationsWithOptions(target, opts))
	var version int
	var dirty bool
	require.NoError(t, db.QueryRow(`SELECT version, dirty FROM schema_migrations`).Scan(&version, &dirty))
	require.Equal(t, 190, version)
	require.False(t, dirty)
	var inboxCount int
	require.NoError(t, db.QueryRow(`SELECT COUNT(*) FROM octo_message_inbox WHERE channel_id='channel' AND message_id='legacy-message'`).Scan(&inboxCount))
	require.Equal(t, 1, inboxCount)
	_, err = db.Exec(`INSERT INTO octo_task_refs(tenant_id,channel_id,bot_id,task_id,source_message_id)
		VALUES(7,'channel','bot-a','task-a','message-a'),
		      (7,'channel','bot-b','task-a','message-a')`)
	require.NoError(t, err, "the task reference key must isolate Bot identity")
	_, err = db.Exec(`INSERT INTO octo_task_refs(tenant_id,channel_id,bot_id,task_id,source_message_id)
		VALUES(7,'channel','bot-a','task-a','message-b')`)
	require.Error(t, err)
}
