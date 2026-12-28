package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"testing"

	"github.com/neo4j/neo4j-go-driver/v6/neo4j"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"github.com/Tencent/WeKnora/internal/application/repository/retriever/pggraph"
	"github.com/Tencent/WeKnora/internal/types"
)

type fixtureSource struct {
	calls []string
	fail  bool
}

func (f *fixtureSource) read(_ context.Context, kb string, consume func(string, *types.GraphData) error) error {
	f.calls = append(f.calls, kb)
	for _, doc := range []string{"one", "two", "deleting", "deleted"} {
		name := " Alpha "
		if doc == "two" {
			name = "alpha"
		}
		g := &types.GraphData{Node: []*types.GraphNode{
			{Name: name, Chunks: []string{doc, doc}, Attributes: []string{"attr"}},
			{Name: "B", Chunks: []string{doc}},
			{Name: "unreferenced"},
		}, Relation: []*types.GraphRelation{
			{Node1: name, Node2: "B", Type: "points"},
			{Node1: name, Node2: "B", Type: "points"},
		}}
		if err := consume(doc, g); err != nil {
			return err
		}
		if f.fail {
			return errors.New("interrupted")
		}
	}
	return nil
}

func backfillDB(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:?_foreign_keys=on"))
	require.NoError(t, err)
	pool, err := db.DB()
	require.NoError(t, err)
	pool.SetMaxOpenConns(1)
	t.Cleanup(func() { require.NoError(t, pool.Close()) })
	sql, err := os.ReadFile("../../migrations/sqlite/000108_knowledge_graph.up.sql")
	require.NoError(t, err)
	require.NoError(t, db.Exec(string(sql)).Error)
	require.NoError(t, db.Exec(`CREATE TABLE knowledge_bases(id TEXT PRIMARY KEY,tenant_id INTEGER,deleted_at DATETIME);
 INSERT INTO knowledge_bases VALUES('live',12,NULL),('gone',13,CURRENT_TIMESTAMP);
 CREATE TABLE knowledges(id TEXT PRIMARY KEY,tenant_id INTEGER,knowledge_base_id TEXT,parse_status TEXT,deleted_at DATETIME);
 INSERT INTO knowledges VALUES
  ('one',12,'live','completed',NULL),
  ('two',12,'live','completed',NULL),
  ('doc',12,'live','completed',NULL),
  ('deleting',12,'live','deleting',NULL),
  ('deleted',12,'live','completed',CURRENT_TIMESTAMP)`).Error)
	return db
}

func TestBackfill(t *testing.T) {
	ctx := t.Context()
	db := backfillDB(t)
	src := &fixtureSource{}
	var out bytes.Buffer
	for _, id := range []string{"gone", "missing"} {
		require.NoError(t, migrate(ctx, db, src, options{kb: id}, &out))
	}
	require.Empty(t, src.calls)
	require.NoError(t, migrate(ctx, db, src, options{dryRun: true}, &out))
	require.Equal(t, []string{"live"}, src.calls)
	require.Contains(t, out.String(), "Entities:2 Mentions:4 Relations:1 Evidence:2")
	actual, err := targetCounts(db, "live")
	require.NoError(t, err)
	require.Zero(t, actual)
	require.ErrorContains(t, migrate(ctx, db, src, options{dryRun: true, verify: true}, io.Discard), "parity mismatch")
	src.fail = true
	require.ErrorContains(t, migrate(ctx, db, src, options{}, io.Discard), "interrupted")
	src.fail = false
	for range 2 {
		require.NoError(t, migrate(ctx, db, src, options{verify: true}, io.Discard))
	}
	actual, err = targetCounts(db, "live")
	require.NoError(t, err)
	require.Equal(t, counts{2, 4, 1, 2}, actual)
	var tenant int
	require.NoError(t, db.Raw("SELECT tenant_id FROM graph_entities LIMIT 1").Row().Scan(&tenant))
	require.Equal(t, 12, tenant)
	require.NoError(t, db.Exec("DELETE FROM graph_relation_evidence WHERE knowledge_id='one'").Error)
	require.ErrorContains(t, migrate(ctx, db, src, options{dryRun: true, verify: true}, io.Discard), "parity mismatch")
}

func TestSourceProjection(t *testing.T) {
	require.Contains(t, sourceQuery("k-b`x"), "`ENTITYk_b``x`")
	rec := &neo4j.Record{
		Keys:   []string{"name", "chunks", "attrs", "outgoing"},
		Values: []any{"A", []any{"c"}, []any{"prop"}, []any{[]any{"B", "owns"}, []any{nil, nil}}},
	}
	g := &types.GraphData{}
	require.NoError(t, appendRecord(g, rec))
	require.Equal(t, []string{"prop"}, g.Node[0].Attributes)
	require.Equal(t, []*types.GraphRelation{{Node1: "A", Node2: "B", Type: "owns"}}, g.Relation)
	rec.Values[1] = []any{42}
	require.Error(t, appendRecord(g, rec))
}

type multiChunkSource struct{}

type aliasSource struct{}

func (aliasSource) read(_ context.Context, _ string, consume func(string, *types.GraphData) error) error {
	return consume("doc", &types.GraphData{Node: []*types.GraphNode{
		{Name: " Alpha ", Chunks: []string{"c1", "c1"}, Attributes: []string{"a1"}},
		{Name: "alpha", Chunks: []string{"c1"}},
		{Name: "ALPHA", Chunks: []string{"c1", "c2"}, Attributes: []string{"old", "old"}},
		{Name: "alpha", Chunks: []string{"c2", "c3"}, Attributes: []string{"old", "other"}},
	}})
}

func TestBackfillOverlappingAliases(t *testing.T) {
	db := backfillDB(t)
	ctx := t.Context()
	var out bytes.Buffer
	for _, opt := range []options{{dryRun: true}, {verify: true}, {verify: true}, {dryRun: true, verify: true}} {
		require.NoError(t, migrate(ctx, db, aliasSource{}, opt, &out))
	}
	require.Contains(t, out.String(), "Entities:1 Mentions:4 Relations:0 Evidence:0")
	type mention struct {
		EntityName, ChunkID, Attributes string
		ChunkContentRevision            int
	}
	var rows []mention
	require.NoError(t, db.Table("graph_entity_mentions").Order("chunk_id").Find(&rows).Error)
	require.Len(t, rows, 4)
	require.Empty(t, rows[0].ChunkID)
	require.Empty(t, rows[0].EntityName)
	require.JSONEq(t, `["old","other"]`, rows[0].Attributes)
	require.Equal(t, "Alpha", rows[1].EntityName)
	require.JSONEq(t, `["a1"]`, rows[1].Attributes)
	for _, m := range rows {
		require.Zero(t, m.ChunkContentRevision)
	}
	require.NoError(t, db.Exec(`CREATE TABLE chunks(id TEXT PRIMARY KEY,knowledge_base_id TEXT,knowledge_id TEXT,
 tenant_id INTEGER,content_revision INTEGER,deleted_at DATETIME);
 INSERT INTO chunks VALUES('c1','live','doc',12,1,NULL)`).Error)
	fresh := &types.GraphData{Node: []*types.GraphNode{{Name: "ALPHA", Chunks: []string{"c1"}, Attributes: []string{"updated"}}}}
	require.NoError(t, pggraph.New(db).AddGraph(ctx, types.NameSpace{KnowledgeBase: "live", Knowledge: "doc"}, []*types.GraphData{fresh}))
	var updated mention
	require.NoError(t, db.Table("graph_entity_mentions").Where("chunk_id='c1'").Take(&updated).Error)
	require.Equal(t, 1, updated.ChunkContentRevision)
	require.Equal(t, "ALPHA", updated.EntityName)
	require.JSONEq(t, `["updated"]`, updated.Attributes)
}

func (multiChunkSource) read(_ context.Context, _ string, consume func(string, *types.GraphData) error) error {
	return consume("doc", &types.GraphData{
		Node: []*types.GraphNode{
			{Name: "A", Chunks: []string{"c1", "c2"}, Attributes: []string{"fact-from-c1"}},
			{Name: "B", Chunks: []string{"c1", "c2"}},
			{Name: "C", Chunks: []string{"c2"}, Attributes: []string{"single"}},
		},
		Relation: []*types.GraphRelation{{Node1: "A", Node2: "B", Type: "link"}},
	})
}

func TestBackfillNeverInfersChunkProvenance(t *testing.T) {
	db := backfillDB(t)
	ctx := t.Context()
	var out bytes.Buffer
	for _, opt := range []options{{dryRun: true}, {verify: true}, {verify: true}, {dryRun: true, verify: true}} {
		require.NoError(t, migrate(ctx, db, multiChunkSource{}, opt, &out))
	}
	require.Contains(t, out.String(), "Entities:3 Mentions:6 Relations:1 Evidence:1")
	var evidence string
	require.NoError(t, db.Raw("SELECT chunk_id FROM graph_relation_evidence").Row().Scan(&evidence))
	require.Empty(t, evidence)
	var mentions []struct{ Name, ChunkID, Attributes string }
	require.NoError(t, db.Raw(`SELECT e.name,m.chunk_id,m.attributes FROM graph_entity_mentions m
		JOIN graph_entities e ON e.id=m.entity_id ORDER BY e.name,m.chunk_id`).Scan(&mentions).Error)
	require.Len(t, mentions, 6)
	require.Empty(t, mentions[0].ChunkID)
	require.JSONEq(t, `["fact-from-c1"]`, mentions[0].Attributes)
	for _, m := range mentions[1:5] {
		require.JSONEq(t, "[]", m.Attributes)
	}
	require.Equal(t, "c2", mentions[5].ChunkID)
	require.JSONEq(t, `["single"]`, mentions[5].Attributes)
}

type recordStream struct {
	rows []*neo4j.Record
	err  error
}

func (s *recordStream) Next(context.Context) bool { return len(s.rows) > 0 }
func (s *recordStream) Record() *neo4j.Record {
	row := s.rows[0]
	s.rows = s.rows[1:]
	return row
}
func (s *recordStream) Err() error { return s.err }

func TestSourceDocumentBoundaries(t *testing.T) {
	row := func(doc, name string) *neo4j.Record {
		return &neo4j.Record{
			Keys:   []string{"doc", "name", "chunks", "attrs", "outgoing"},
			Values: []any{doc, name, []any{doc}, []any{}, []any{[]any{nil, nil}}},
		}
	}
	for _, failed := range []bool{false, true} {
		stream := &recordStream{rows: []*neo4j.Record{row("a", "Alpha"), row("a", "Beta"), row("b", "Gamma")}}
		if failed {
			stream.err = errors.New("source interrupted")
		}
		var docs []string
		err := consumeRecords(t.Context(), stream, func(id string, g *types.GraphData) error {
			docs = append(docs, id)
			if id == "a" {
				require.Len(t, g.Node, 2)
			} else {
				require.Len(t, g.Node, 1)
			}
			return nil
		})
		if failed {
			require.ErrorIs(t, err, stream.err)
			require.Equal(t, []string{"a"}, docs, "an interrupted document must not be committed")
		} else {
			require.NoError(t, err)
			require.Equal(t, []string{"a", "b"}, docs)
		}
	}
}
