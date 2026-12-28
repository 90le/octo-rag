// Command neo4j-to-pg copies legacy graph evidence into an already migrated database.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"

	"github.com/neo4j/neo4j-go-driver/v6/neo4j"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

type options struct {
	kb             string
	dryRun, verify bool
}

func main() {
	var opt options
	flag.StringVar(&opt.kb, "kb", "", "only this live knowledge base (default: all live KBs)")
	flag.BoolVar(&opt.dryRun, "dry-run", false, "compute source counts without writing")
	flag.BoolVar(&opt.verify, "verify", false, "compare all four counts after import (existing counts with --dry-run)")
	flag.Parse()
	if flag.NArg() != 0 {
		flag.Usage()
		os.Exit(2)
	}
	if err := run(opt); err != nil {
		if _, writeErr := fmt.Fprintln(os.Stderr, err); writeErr != nil {
			os.Exit(2)
		}
		os.Exit(1)
	}
}

func run(opt options) (err error) {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	dsn, uri, user, pass := os.Getenv("DB_URL"), os.Getenv("NEO4J_URI"), os.Getenv("NEO4J_USERNAME"), os.Getenv("NEO4J_PASSWORD")
	if dsn == "" || uri == "" || user == "" || pass == "" {
		return errors.New("set DB_URL, NEO4J_URI, NEO4J_USERNAME and NEO4J_PASSWORD")
	}
	db, err := gorm.Open(postgres.Open(dsn), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		return errors.New("cannot connect to target database")
	}
	pool, err := db.DB()
	if err != nil {
		return errors.New("cannot open target pool")
	}
	defer func() { err = errors.Join(err, pool.Close()) }()
	driver, err := neo4j.NewDriver(uri, neo4j.BasicAuth(user, pass, ""))
	if err != nil {
		return errors.New("cannot open source driver")
	}
	defer func() { err = errors.Join(err, driver.Close(context.Background())) }()
	return migrate(ctx, db, boltSource{driver}, opt, os.Stdout)
}

type counts struct{ Entities, Mentions, Relations, Evidence int64 }

func targetCounts(db *gorm.DB, kb string) (counts, error) {
	var result counts
	err := db.Raw(`SELECT
 (SELECT count(*) FROM graph_entities WHERE knowledge_base_id=?) AS entities,
 (SELECT count(*) FROM graph_entity_mentions WHERE knowledge_base_id=?) AS mentions,
 (SELECT count(*) FROM graph_relations WHERE knowledge_base_id=?) AS relations,
 (SELECT count(*) FROM graph_relation_evidence WHERE knowledge_base_id=?) AS evidence`, kb, kb, kb, kb).Scan(&result).Error
	return result, err
}

func migrate(ctx context.Context, db *gorm.DB, source graphSource, opt options, w io.Writer) error {
	db = db.WithContext(ctx)
	q := db.Table("knowledge_bases").Where("deleted_at IS NULL")
	if opt.kb != "" {
		q = q.Where("id=?", opt.kb)
	}
	var ids []string
	if err := q.Order("id").Pluck("id", &ids).Error; err != nil {
		return fmt.Errorf("list live knowledge bases: %w", err)
	}
	if len(ids) == 0 {
		_, err := fmt.Fprintln(w, "no live knowledge bases in scope; skipped")
		return err
	}
	var mismatch bool
	for _, id := range ids {
		expected, err := importKB(ctx, db, source, id, opt.dryRun)
		if err != nil {
			return fmt.Errorf("import kb %q: %w", id, err)
		}
		if _, err := fmt.Fprintf(w, "kb=%q dry_run=%t source_normalized=%+v\n", id, opt.dryRun, expected); err != nil {
			return err
		}
		if opt.verify {
			actual, err := targetCounts(db, id)
			if err != nil {
				return fmt.Errorf("count target: %w", err)
			}
			if _, err := fmt.Fprintf(w, "kb=%q target=%+v match=%t\n", id, actual, expected == actual); err != nil {
				return err
			}
			mismatch = mismatch || actual != expected
		}
	}
	if mismatch {
		return errors.New("graph parity mismatch")
	}
	return nil
}
