package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"unicode/utf8"

	milvusRepo "github.com/Tencent/WeKnora/internal/application/repository/retriever/milvus"
	pgRepo "github.com/Tencent/WeKnora/internal/application/repository/retriever/postgres"
	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/milvus-io/milvus/client/v2/entity"
	client "github.com/milvus-io/milvus/client/v2/milvusclient"
	"github.com/pgvector/pgvector-go"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	gormlog "gorm.io/gorm/logger"
)

type pgOptions struct {
	source                    string
	dimension, batch, samples int
	dryRun, verify            bool
}

// Keep the Milvus wire types, including int64 and a real bool (false is data).
type sourceRow struct {
	SourceID    string             `milvus:"name:source_id"`
	SourceType  int64              `milvus:"name:source_type"`
	ChunkID     string             `milvus:"name:chunk_id"`
	KnowledgeID string             `milvus:"name:knowledge_id"`
	KB          string             `milvus:"name:knowledge_base_id"`
	TagID       string             `milvus:"name:tag_id"`
	Enabled     bool               `milvus:"name:is_enabled"`
	Content     string             `milvus:"name:content"`
	Vector      entity.FloatVector `milvus:"name:embedding"`
}

var sourceFields = []string{
	"source_id", "source_type", "chunk_id", "knowledge_id",
	"knowledge_base_id", "tag_id", "is_enabled", "content", "embedding",
}

func decodeBatch(rs client.ResultSet, dim int) ([]*sourceRow, error) {
	if rs.Err != nil {
		return nil, rs.Err
	}
	for _, field := range sourceFields {
		col := rs.GetColumn(field)
		if col == nil || col.Len() != rs.ResultCount {
			return nil, fmt.Errorf("missing or incomplete Milvus field %s", field)
		}
	}
	var rows []*sourceRow
	if err := rs.Fields.Unmarshal(&rows); err != nil || len(rows) != rs.ResultCount {
		return nil, errors.New("incompatible Milvus output fields")
	}
	for i, row := range rows {
		if row.SourceID == "" || row.KB == "" || len(row.Vector) != dim {
			return nil, fmt.Errorf("invalid source key, KB or vector dimension at batch offset %d", i)
		}
		// Match VARCHAR(n) in 000002 and 000007 even in read-only modes.
		for _, field := range [...]struct {
			name, value string
			limit       int
		}{
			{"source_id", row.SourceID, 64},
			{"chunk_id", row.ChunkID, 64},
			{"knowledge_id", row.KnowledgeID, 64},
			{"knowledge_base_id", row.KB, 64},
			{"tag_id", row.TagID, 36},
		} {
			if utf8.RuneCountInString(field.value) > field.limit {
				return nil, fmt.Errorf("%s exceeds varchar(%d) at batch offset %d", field.name, field.limit, i)
			}
		}
	}
	return rows, nil
}

func runPostgres(ctx context.Context, c *client.Client, opts pgOptions) error {
	dsn := os.Getenv("DB_URL")
	if !strings.HasPrefix(dsn, "postgres://") && !strings.HasPrefix(dsn, "postgresql://") {
		return errors.New("set DB_URL to a PostgreSQL URL")
	}
	// Never print SQL parameters, text samples, vectors or connection strings.
	logger.SetOutput(io.Discard)
	db, err := gorm.Open(postgres.Open(dsn), &gorm.Config{Logger: gormlog.Default.LogMode(gormlog.Silent)})
	if err != nil {
		return errors.New("postgres connection failed, check DB_URL")
	}
	pool, err := db.DB()
	if err != nil {
		return errors.New("postgres pool unavailable")
	}
	defer func() { _ = pool.Close() }()
	var ready bool
	if err := db.WithContext(ctx).Raw(`SELECT version >= 191 AND NOT dirty AND
        to_regclass('embeddings') IS NOT NULL FROM schema_migrations`).Scan(&ready).Error; err != nil || !ready {
		return errors.New("check schema_migrations (>=191, clean) and embeddings, see docs/ops/deploy.md")
	}

	name := fmt.Sprintf("%s_%d", opts.source, opts.dimension)
	it, err := c.QueryIterator(ctx, client.NewQueryIteratorOption(name).
		WithOutputFields(append([]string{"id"}, sourceFields...)...).
		WithConsistencyLevel(entity.ClStrong).WithBatchSize(opts.batch))
	if err != nil {
		return fmt.Errorf("cannot read Milvus collection %s, check name and load state", name)
	}
	src := milvusRepo.NewMilvusRetrieveEngineRepository(c, &types.IndexConfig{CollectionName: opts.source})
	dst := pgRepo.NewPostgresRetrieveEngineRepository(db)
	return transfer(ctx, opts, it, pgStore{db}, src, dst, os.Stdout)
}

type pgStore struct{ db *gorm.DB }

type difference struct {
	KB               string
	Missing, Changed int64
}

// A statement is one atomic batch. The anti-join avoids consuming serial IDs
// on every restart. The unique index handles racing inserts after the snapshot.
func (p pgStore) batch(ctx context.Context, rows []*sourceRow, write bool) (int64, []difference, error) {
	args := make([]any, 0, len(rows)*10)
	values := make([]string, len(rows))
	for i, row := range rows {
		values[i] = "(?,?::integer,?,?,?,?,?::boolean,?,?::halfvec,?::integer)"
		args = append(args, row.SourceID, row.SourceType, row.ChunkID, row.KnowledgeID,
			row.KB, row.TagID, row.Enabled, row.Content, pgvector.NewHalfVector(row.Vector).String(), len(row.Vector))
	}
	fields := strings.Join(sourceFields, ",") + ",dimension"
	cte := "WITH src (" + fields + ") AS (VALUES " + strings.Join(values, ",") + ") "
	if write {
		result := p.db.WithContext(ctx).Exec(cte+"INSERT INTO embeddings ("+fields+`) SELECT s.* FROM src s
            WHERE NOT EXISTS (SELECT 1 FROM embeddings e WHERE e.source_id=s.source_id AND e.source_type=s.source_type)
            ON CONFLICT (source_id, source_type) DO NOTHING`, args...)
		return result.RowsAffected, nil, result.Error
	}
	var diff []difference
	err := p.db.WithContext(ctx).Raw(cte+`
        SELECT s.knowledge_base_id AS kb, count(*) FILTER (WHERE e.id IS NULL) AS missing,
          count(*) FILTER (WHERE e.id IS NOT NULL AND
            (e.chunk_id,e.knowledge_id,e.knowledge_base_id,e.tag_id,e.is_enabled,e.content,e.dimension,e.embedding)
            IS DISTINCT FROM
            (s.chunk_id,s.knowledge_id,s.knowledge_base_id,s.tag_id,s.is_enabled,s.content,s.dimension,s.embedding)
          ) AS changed
        FROM src s LEFT JOIN embeddings e USING (source_id,source_type)
        GROUP BY s.knowledge_base_id`, args...).Scan(&diff).Error
	return 0, diff, err
}

func (p pgStore) counts(ctx context.Context, dim int) (map[string]int64, error) {
	var rows []struct {
		KB    string
		Total int64
	}
	err := p.db.WithContext(ctx).Raw(`SELECT knowledge_base_id AS kb, count(*) AS total
        FROM embeddings WHERE dimension = ? GROUP BY knowledge_base_id`, dim).Scan(&rows).Error
	counts := make(map[string]int64)
	for _, r := range rows {
		counts[r.KB] = r.Total
	}
	return counts, err
}
