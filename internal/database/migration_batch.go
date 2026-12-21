package database

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/Tencent/WeKnora/migrations"
	migratedb "github.com/golang-migrate/migrate/v4/database"
	postgresmigrate "github.com/golang-migrate/migrate/v4/database/postgres"
	"github.com/lib/pq"
)

// golang-migrate calls SetVersion(dirty), Run, SetVersion(clean) for each
// file while holding the driver lock. Stage just this pair in memory so no
// intermediate version or DDL is ever published, even on source read errors.
// Other migrations (including CREATE INDEX CONCURRENTLY) keep their driver.
type batchDriver struct {
	migratedb.Driver
	db      transactionStarter
	table   string
	first   int
	timeout time.Duration
	pending int
	scripts []string
}

type transactionStarter interface {
	BeginTx(context.Context, *sql.TxOptions) (*sql.Tx, error)
}

func postgresVersionTable(cfg *postgresmigrate.Config) (string, error) {
	schema, table := cfg.SchemaName, cfg.MigrationsTable
	if cfg.MigrationsTableQuoted {
		parts := strings.Split(strings.Trim(table, `"`), `"."`)
		if len(parts) == 2 {
			schema = parts[0]
		}
		table = parts[len(parts)-1]
		if len(parts) > 2 || strings.ContainsAny(schema+table, `"`) {
			return "", errors.New("unsupported quoted migration table")
		}
	}
	return pq.QuoteIdentifier(schema) + "." + pq.QuoteIdentifier(table), nil
}

func (d *batchDriver) SetVersion(version int, dirty bool) error {
	if version != d.first && version != d.first+1 && d.pending == 0 && len(d.scripts) == 0 {
		return d.Driver.SetVersion(version, dirty)
	}
	if dirty {
		if version != d.first+len(d.scripts) || d.pending != 0 {
			return fmt.Errorf("incomplete migration batch %d-%d: verify the pre-upgrade restore point", d.first, d.first+1)
		}
		d.pending = version
		return nil
	}
	if version != d.pending || len(d.scripts) != version-d.first+1 {
		return fmt.Errorf("missing migration body for version %d", version)
	}
	d.pending = 0
	if version == d.first {
		return nil
	}
	scripts := d.scripts
	d.scripts = nil
	return d.apply(scripts)
}

func (d *batchDriver) Run(r io.Reader) error {
	if d.pending == 0 {
		return d.Driver.Run(r)
	}
	fs, dir := migrations.VersionedFS, "versioned"
	if d.first == 96 {
		fs, dir = migrations.SQLiteFS, "sqlite"
	}
	suffix := "sync_running_unique"
	if d.pending != d.first {
		suffix = "collaboration_storage"
	}
	name := fmt.Sprintf("%s/%06d_%s.up.sql", dir, d.pending, suffix)
	expected, err := fs.ReadFile(name)
	if err != nil {
		return err
	}
	// Never execute a partial stream, an accidental renumbering or a file
	// containing its own transaction control in the protected batch.
	body, err := io.ReadAll(io.LimitReader(r, int64(2*len(expected)+1)))
	if err != nil {
		return err
	}
	if !bytes.Equal(bytes.ReplaceAll(body, []byte("\r\n"), []byte("\n")), bytes.ReplaceAll(expected, []byte("\r\n"), []byte("\n"))) {
		return fmt.Errorf("migration does not match embedded %s", name)
	}
	d.scripts = append(d.scripts, string(expected))
	return nil
}

func (d *batchDriver) Unlock() error {
	err := d.Driver.Unlock()
	if d.pending != 0 || len(d.scripts) != 0 {
		d.pending = 0
		d.scripts = nil
		return errors.Join(errors.New("incomplete atomic migration batch; no batch SQL was applied"), err)
	}
	return err
}

func (d *batchDriver) apply(scripts []string) error {
	ctx := context.Background()
	if d.timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, d.timeout)
		defer cancel()
	}
	tx, err := d.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	// Claim the exact clean predecessor under the write lock, using the same
	// connection as the advisory lock on PostgreSQL. SQLite takes its writer
	// lock here too. The update is invisible to other connections until commit.
	claim := fmt.Sprintf("UPDATE %s SET version=%d WHERE version=%d AND NOT dirty AND (SELECT count(*) FROM %s)=1", d.table, d.first+1, d.first-1, d.table)
	result, err := tx.ExecContext(ctx, claim)
	if err != nil {
		return fmt.Errorf("claim migration predecessor: %w", err)
	}
	if n, err := result.RowsAffected(); err != nil || n != 1 {
		return fmt.Errorf("expected exactly one clean migration record at version %d", d.first-1)
	}
	if d.first == 180 {
		if _, err := tx.ExecContext(ctx, "LOCK TABLE sync_logs, agent_collaborations IN SHARE ROW EXCLUSIVE MODE"); err != nil {
			return err
		}
	}
	for i, script := range scripts {
		if _, err := tx.ExecContext(ctx, script); err != nil {
			return fmt.Errorf("atomic migration %d: %w", d.first+i, err)
		}
	}
	if err := checkLegacyGroups(ctx, tx); err != nil {
		return fmt.Errorf("check collaboration backfill: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("migration commit not confirmed; check version and objects before retry: %w", err)
	}
	return nil
}

// The SQL JSON functions accept null members and unscoped objects that
// cannot be safely read back or compacted. Never log the private aggregate.
func checkLegacyGroups(ctx context.Context, tx *sql.Tx) error {
	rows, err := tx.QueryContext(ctx, "SELECT id,tenant_id,user_id,session_id,status,parent_message_id,data FROM agent_collaborations")
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	type scope struct {
		ID        string
		TenantID  uint64
		UserID    string
		SessionID string
	}
	for rows.Next() {
		var owner scope
		var status, parent string
		var raw []byte
		if err := rows.Scan(&owner.ID, &owner.TenantID, &owner.UserID, &owner.SessionID, &status, &parent, &raw); err != nil {
			return err
		}
		var group struct {
			Scope           scope
			Status          string
			ParentMessageID string
			Members         []*struct {
				Runs []*struct{} `json:"runs"`
			}
		}
		if json.Unmarshal(raw, &group) != nil || group.Scope != owner || group.Status != status || group.ParentMessageID != parent {
			return errors.New("invalid legacy group or owner mismatch")
		}
		for _, member := range group.Members {
			if member == nil {
				return errors.New("invalid legacy member")
			}
			for _, run := range member.Runs {
				if run == nil {
					return errors.New("invalid legacy run")
				}
			}
		}
	}
	return rows.Err()
}
