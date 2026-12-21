// Package drill exercises the release gates on an isolated, temporary PostgreSQL.
package drill

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/database"
	"github.com/golang-migrate/migrate/v4"
	_ "github.com/golang-migrate/migrate/v4/database/postgres"
	_ "github.com/golang-migrate/migrate/v4/source/file"
	"github.com/stretchr/testify/require"
)

// No database URL, operator credentials or data directory are accepted.
func newCluster(t *testing.T) (string, []string) {
	t.Helper()
	dir := t.TempDir()
	data := filepath.Join(dir, "cluster")
	password := rand.Text()
	pwfile := filepath.Join(dir, "secret")
	require.NoError(t, os.WriteFile(pwfile, []byte(password), 0o600))
	for _, pair := range os.Environ() {
		name, _, _ := strings.Cut(pair, "=")
		if strings.HasPrefix(strings.ToUpper(name), "PG") {
			t.Setenv(name, "")
		}
	}
	run := func(name string, args ...string) {
		ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, name, args...)
		// pg_ctl must not hand the Go test pipe to the background server.
		cmd.Dir = dir
		log, err := os.CreateTemp(dir, "control-*")
		require.NoError(t, err)
		cmd.Stdout, cmd.Stderr = log, log
		err = cmd.Run()
		require.NoError(t, log.Close())
		if err != nil {
			body, _ := os.ReadFile(log.Name())
			t.Fatalf("%s failed: %v %s", name, err, body)
		}
	}
	run("initdb", "-D", data, "-U", "drill", "--pwfile", pwfile, "--no-locale", "-E", "UTF8", "--auth=scram-sha-256")
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	require.NoError(t, err)
	port := strconv.Itoa(listener.Addr().(*net.TCPAddr).Port)
	require.NoError(t, listener.Close())
	t.Cleanup(func() {
		if _, err := os.Stat(filepath.Join(data, "postmaster.pid")); err == nil {
			run("pg_ctl", "-D", data, "-m", "fast", "-w", "stop")
		}
	})
	opts := "-h 127.0.0.1 -p " + port
	if runtime.GOOS != "windows" {
		opts += " -c unix_socket_directories="
	}
	run("pg_ctl", "-D", data, "-l", filepath.Join(dir, "pg.log"), "-w", "-o", opts, "start")
	t.Setenv("PGPASSWORD", password)
	return "postgres://drill@127.0.0.1:" + port + "/", []string{"-w", "-h", "127.0.0.1", "-p", port, "-U", "drill"}
}

func TestReleaseRecovery(t *testing.T) {
	if os.Getenv("OCTO_ISOLATED_DRILL") != "1" {
		t.Skip("opt in with OCTO_ISOLATED_DRILL=1 and PostgreSQL tools on PATH")
	}
	base, args := newCluster(t)
	dsn := func(name string) string { return base + name + "?sslmode=disable&options=-c+app.skip_embedding%3Dtrue" }
	connect := func(name string) *sql.DB {
		db, err := sql.Open("postgres", dsn(name))
		require.NoError(t, err)
		t.Cleanup(func() { _ = db.Close() })
		return db
	}
	execute := func(db *sql.DB, q string) {
		_, err := db.Exec(q)
		require.NoError(t, err)
	}
	read := func(db *sql.DB, q string) string {
		var result string
		require.NoError(t, db.QueryRow(q).Scan(&result))
		return result
	}
	tool := func(binary string, flags ...string) {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		out, err := exec.CommandContext(ctx, binary, append(args, flags...)...).CombinedOutput()
		require.NoError(t, err, "%s", out)
	}
	old := connect("postgres")
	const path = "../../../migrations/versioned"
	files, err := filepath.Glob(path + "/*.up.sql")
	require.NoError(t, err)
	require.Greater(t, len(files), 1)
	prefix, _, _ := strings.Cut(filepath.Base(files[len(files)-1]), "_")
	latest, err := strconv.Atoi(prefix)
	require.NoError(t, err)
	const state = "SELECT version||'|'||dirty::text FROM schema_migrations"
	const prior = "179|false"
	current := fmt.Sprintf("%d|false", latest)
	migrator := func(name, source string) *migrate.Migrate {
		m, err := migrate.New("file://"+filepath.ToSlash(source), dsn(name))
		require.NoError(t, err)
		t.Cleanup(func() { _, _ = m.Close() })
		return m
	}
	require.NoError(t, migrator("postgres", path).Migrate(179))
	require.Equal(t, prior, read(old, state))
	execute(old, `CREATE TABLE drill_docs(id int PRIMARY KEY, content text);
 CREATE TABLE drill_refs(doc int REFERENCES drill_docs(id));
 INSERT INTO drill_docs VALUES (1,'before');
 INSERT INTO drill_refs VALUES (1);
 INSERT INTO agent_collaborations(id,tenant_id,user_id,session_id,status,version,data,updated_at)
 VALUES ('group',1,'user','parent','completed',3,
 '{"Scope":{"ID":"group","TenantID":1,"UserID":"user","SessionID":"parent"},"Status":"completed","ParentMessageID":"prior","Members":[{"session_id":"child","runs":[]}]}',CURRENT_TIMESTAMP);
 INSERT INTO data_sources(id,tenant_id,knowledge_base_id,name,type)
 VALUES ('fixture',1,'kb','sample','local');
 INSERT INTO sync_logs(id,data_source_id,tenant_id,status) VALUES ('job','fixture',1,'running')`)
	const busy = `SELECT (SELECT count(*) FROM octo_message_inbox WHERE state IN ('queued','processing','reply_pending'))
 + (SELECT count(*) FROM sync_logs WHERE status='running')
 + (SELECT count(*) FROM github_document_sync_runs WHERE status='running')
 + (SELECT count(*) FROM knowledges WHERE parse_status IN ('pending','processing','finalizing'))`
	require.Equal(t, "1", read(old, busy))
	require.Equal(t, prior, read(old, state))
	execute(old, "UPDATE sync_logs SET status='completed' WHERE id='job'")
	require.Equal(t, "0", read(old, busy))
	backup := filepath.Join(t.TempDir(), "prior.dump")
	tool("pg_dump", "-Fc", "-f", backup, "postgres")
	checksum := func() [32]byte {
		body, err := os.ReadFile(backup)
		require.NoError(t, err)
		require.NotEmpty(t, body)
		return sha256.Sum256(body)
	}
	digest := checksum()
	t.Logf("prior %s, recovery point sha256 %x", prior, digest)
	const doc = "SELECT content FROM drill_docs JOIN drill_refs ON id=doc"
	restore := func(name string) *sql.DB {
		require.Equal(t, digest, checksum())
		tool("createdb", name)
		tool("pg_restore", "--exit-on-error", "-d", name, backup)
		db := connect(name)
		require.Equal(t, prior, read(db, state))
		require.Equal(t, "before", read(db, doc))
		return db
	}
	upgrade := func(name string) error {
		return database.RunMigrationsWithOptions(dsn(name), database.MigrationOptions{StopOnMigrationError: true})
	}
	failed := restore("failed")
	for _, tc := range []struct{ name, inject, repair string }{
		{"duplicate", `UPDATE sync_logs SET status='running'; INSERT INTO sync_logs(id,data_source_id,tenant_id,status) VALUES ('other','fixture',1,'running')`, `DELETE FROM sync_logs WHERE id='other'; UPDATE sync_logs SET status='completed'`},
		{"invalid JSON", `INSERT INTO agent_collaborations SELECT 'bad',tenant_id,user_id,session_id,status,version,'broken',updated_at FROM agent_collaborations`, `DELETE FROM agent_collaborations WHERE id='bad'`},
		{"null member", `UPDATE agent_collaborations SET data=replace(data, '[{"session_id":"child","runs":[]}]','[null]')`, `UPDATE agent_collaborations SET data=replace(data, '[null]','[{"session_id":"child","runs":[]}]')`},
		{"last index collision", `CREATE INDEX idx_agent_collab_cleanup ON agent_collaborations(version)`, `DROP INDEX idx_agent_collab_cleanup`},
	} {
		execute(failed, tc.inject)
		require.Error(t, upgrade("failed"), tc.name)
		require.Equal(t, prior, read(failed, state), tc.name)
		require.Equal(t, "true", read(failed, `SELECT (to_regclass('idx_sync_logs_one_running') IS NULL AND to_regclass('agent_collaboration_children') IS NULL AND to_regclass('agent_collaboration_payloads') IS NULL AND NOT EXISTS (SELECT 1 FROM information_schema.columns WHERE table_name='agent_collaborations' AND column_name='runtime_data'))::text`))
		execute(failed, tc.repair)
		t.Logf("%s: both upgrades rolled back to %s", tc.name, prior)
	}
	// Even if an earlier tool left a dirty database, do not force or retry it.
	execute(failed, "UPDATE schema_migrations SET version=181, dirty=true")
	require.Error(t, upgrade("failed"))
	require.Equal(t, "181|true", read(failed, state))
	require.Equal(t, prior, read(old, state))
	candidate := restore("candidate")
	require.NoError(t, upgrade("candidate"))
	require.Equal(t, current, read(candidate, state))
	require.NoError(t, upgrade("candidate"))
	require.Equal(t, "prior/child", read(candidate, `SELECT parent_message_id||'/'||child_session_id FROM agent_collaborations a JOIN agent_collaboration_children c ON a.id=c.group_id`))
	require.Equal(t, "before", read(candidate, doc))
	// Simulate cutover by changing the reader, retaining the new writes for review.
	active := candidate
	execute(active, "INSERT INTO drill_docs VALUES (2,'after'); UPDATE drill_docs SET content='fault' WHERE id=1")
	require.NotEqual(t, "before", read(active, doc))
	active = restore("rollback")
	require.Equal(t, prior, read(active, state))
	require.Equal(t, "before", read(active, doc))
	require.Equal(t, "after", read(candidate, "SELECT content FROM drill_docs WHERE id=2"))
	t.Logf("candidate %s, old reader restored, candidate-only write accounted for", current)
}
