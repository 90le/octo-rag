package pggraph

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/postgres"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"github.com/Tencent/WeKnora/internal/types"
)

func testDatabase(t *testing.T, pg bool) *gorm.DB {
	t.Helper()
	driver := sqlite.Open(":memory:?_foreign_keys=on")
	path := "sqlite/000108_knowledge_graph"
	if pg {
		dsn := os.Getenv("PGGRAPH_TEST_DSN")
		if dsn == "" {
			t.Skip("set PGGRAPH_TEST_DSN to an isolated PostgreSQL database")
		}
		driver = postgres.Open(dsn)
		path = "versioned/000192_knowledge_graph"
	}
	db, err := gorm.Open(driver)
	require.NoError(t, err)
	pool, err := db.DB()
	require.NoError(t, err)
	pool.SetMaxOpenConns(1)
	t.Cleanup(func() { require.NoError(t, pool.Close()) })
	if pg {
		schema := "pggraph_" + strings.ReplaceAll(uuid.NewString(), "-", "")
		require.NoError(t, db.Exec("CREATE SCHEMA "+schema).Error)
		t.Cleanup(func() { require.NoError(t, db.Exec("DROP SCHEMA "+schema+" CASCADE").Error) })
		require.NoError(t, db.Exec("SET search_path TO "+schema).Error)
	}
	require.NoError(t, db.Exec(`
 CREATE TABLE knowledge_bases(id TEXT PRIMARY KEY,tenant_id BIGINT,deleted_at TIMESTAMP, im_visibility TEXT NOT NULL DEFAULT 'restricted', is_temporary BOOLEAN NOT NULL DEFAULT FALSE);
 CREATE TABLE knowledges(id TEXT PRIMARY KEY,knowledge_base_id TEXT DEFAULT 'kb',tenant_id BIGINT DEFAULT 1,
 deleted_at TIMESTAMP,enable_status TEXT DEFAULT 'enabled',parse_status TEXT DEFAULT 'completed',
 type TEXT DEFAULT 'file',metadata TEXT,channel TEXT,updated_at TIMESTAMP,file_hash TEXT,
 octo_content_revision BIGINT DEFAULT 0,octo_lifecycle TEXT);
 CREATE TABLE knowledge_tags(id TEXT PRIMARY KEY,knowledge_base_id TEXT DEFAULT 'kb',tenant_id BIGINT DEFAULT 1,deleted_at TIMESTAMP);
 CREATE TABLE knowledge_tag_relations(knowledge_id TEXT,tag_id TEXT,PRIMARY KEY(knowledge_id,tag_id));
 CREATE TABLE chunks(id TEXT PRIMARY KEY,knowledge_id TEXT,knowledge_base_id TEXT DEFAULT 'kb',tag_id TEXT,content_revision INTEGER NOT NULL DEFAULT 0,
 tenant_id BIGINT DEFAULT 1,is_enabled BOOLEAN DEFAULT true,deleted_at TIMESTAMP,index_status TEXT DEFAULT 'ready');
 INSERT INTO knowledge_bases(id,tenant_id) VALUES ('kb',1),('other',2);`).Error)
	if pg {
		require.NoError(t, db.Exec("ALTER TABLE knowledges ALTER COLUMN metadata TYPE JSONB USING metadata::jsonb").Error)
	}
	migration := func(direction string) {
		content, err := os.ReadFile(filepath.Join("../../../../../migrations", path+"."+direction+".sql"))
		require.NoError(t, err)
		require.NoError(t, db.Exec(string(content)).Error)
	}
	migration("up")
	t.Cleanup(func() {
		if pg {
			// A timed out test can discard its connection and lose search_path.
			var current string
			require.NoError(t, db.Raw("SELECT current_schema()").Row().Scan(&current))
			require.True(t, strings.HasPrefix(current, "pggraph_"))
		}
		migration("down")
	})
	return db
}

func document(t *testing.T, db *gorm.DB, id string) {
	t.Helper()
	require.NoError(t, db.Exec("INSERT INTO knowledges(id) VALUES (?)", id).Error)
	require.NoError(t, db.Exec("INSERT INTO chunks(id,knowledge_id) VALUES (?,?)", "c"+id, id).Error)
}

func pair(doc, a, b, kind string) *types.GraphData {
	return &types.GraphData{
		Node: []*types.GraphNode{
			{Name: a, Chunks: []string{"c" + doc}, Attributes: []string{"from-" + doc}},
			{Name: b, Chunks: []string{"c" + doc}},
		},
		Relation: []*types.GraphRelation{{Node1: a, Node2: b, Type: kind}},
	}
}

func write(t *testing.T, r *Repository, doc string, g *types.GraphData) {
	t.Helper()
	require.NoError(t, r.AddGraph(t.Context(), types.NameSpace{KnowledgeBase: "kb", Knowledge: doc}, []*types.GraphData{g}))
}

var kbScope = types.NameSpace{KnowledgeBase: "kb"}

func TestRepository(t *testing.T) {
	for _, pg := range []bool{false, true} {
		name := "sqlite"
		if pg {
			name = "postgres"
		}
		for _, tc := range []struct {
			name string
			run  func(*testing.T, *gorm.DB)
		}{
			{"visibility", testVisibility},
			{"traversal", testTraversal},
			{"bounds", testBounds},
			{"scope", testScopeBeforeTraversal},
			{"legacy", testLegacyEvidence},
			{"ranking", testWalkRanking},
			{"batch-delete", testBatchDelete},
			{"revision", testRevision},
			{"legacy-revision", testLegacyRevision},
			{"spelling", testMentionSpelling},
			{"aliases", testAliases},
			{"publication", testPublicationProjection},
			{"deleted", testDeleteFence},
			{"evidence", testEvidenceOrder},
			{"truncation", testTraversalCaps},
			{"hub", testParallelHub},
		} {
			t.Run(name+"/"+tc.name, func(t *testing.T) { tc.run(t, testDatabase(t, pg)) })
		}
	}
}

func testVisibility(t *testing.T, db *gorm.DB) {
	ctx := t.Context()
	r := New(db)
	document(t, db, "live")
	write(t, r, "live", pair("live", "Shared", "Public", "visible"))
	for i, condition := range []string{
		"knowledges SET enable_status='disabled'", "knowledges SET parse_status='draft'",
		"knowledges SET deleted_at=CURRENT_TIMESTAMP", "knowledges SET type='manual',metadata='{\"status\":\"draft\"}'",
		"knowledges SET octo_lifecycle='{}'", "knowledges SET channel='github',metadata='{\"sync_target_external_id\":\"pending\"}'",
		"chunks SET is_enabled=false", "chunks SET deleted_at=CURRENT_TIMESTAMP", "chunks SET index_status='pending'",
		"chunks SET tenant_id=2", "chunks SET knowledge_base_id='other'", "knowledges SET tenant_id=2",
	} {
		id := fmt.Sprintf("hidden%d", i)
		document(t, db, id)
		write(t, r, id, pair(id, "Shared", "Secret", "hidden"))
		key := id
		if strings.HasPrefix(condition, "chunks") {
			key = "c" + id
		}
		require.NoError(t, db.Exec("UPDATE "+condition+" WHERE id=?", key).Error)
		for _, req := range []types.GraphSearchRequest{
			{Query: "Secret"},
			{Mode: "overview"},
			{Mode: "suggest", Query: "secret"},
			{Mode: "focus", KnowledgeID: id, Query: "Secret"},
			{Mode: "detail", KnowledgeID: id, Query: "Secret", RelatedName: "Shared"},
			{Mode: "frontier", Anchors: []types.GraphAnchor{{KnowledgeID: id, Name: "Secret"}}},
		} {
			got, err := r.BrowseGraph(ctx, kbScope, req)
			require.NoError(t, err)
			if req.Mode == "overview" {
				require.Len(t, got.Graph.Node, 2)
				require.Len(t, got.Graph.Relation, 1)
				for _, n := range got.Graph.Node {
					require.Equal(t, "live", n.KnowledgeID)
				}
			} else {
				require.Empty(t, got.Graph.Node, condition)
				require.Empty(t, got.Graph.Relation)
			}
		}
		got, err := r.SearchGraph(ctx, kbScope, "Secret")
		require.NoError(t, err)
		require.Empty(t, got.Graph.Node, condition)
		g, err := r.SearchNode(ctx, kbScope, []string{"Secret"})
		require.NoError(t, err)
		require.Empty(t, g.Node, condition)
		require.Empty(t, g.Relation, condition)
	}
	g, err := r.SearchNode(ctx, kbScope, []string{"Shared"})
	require.NoError(t, err)
	require.Len(t, g.Relation, 1)
	for _, n := range g.Node {
		require.Equal(t, []string{"clive"}, n.Chunks)
		if n.Name == "Shared" {
			require.Equal(t, []string{"from-live"}, n.Attributes)
		}
	}
	require.NoError(t, db.Exec("UPDATE knowledge_bases SET deleted_at=CURRENT_TIMESTAMP").Error)
	got, err := r.SearchGraph(ctx, kbScope, "Shared")
	require.NoError(t, err)
	require.Empty(t, got.Graph.Node)
}

func testDeleteFence(t *testing.T, db *gorm.DB) {
	ctx := t.Context()
	r := New(db)
	document(t, db, "doc")
	ns := types.NameSpace{KnowledgeBase: "kb", Knowledge: "doc"}
	chunk := &types.Chunk{ID: "cdoc", KnowledgeBaseID: "kb", KnowledgeID: "doc", TenantID: 1}
	g := pair("doc", "Alpha", "Beta", "link")
	for _, status := range []string{"", "pending", "processing", "completed"} {
		require.NoError(t, db.Exec("UPDATE knowledges SET parse_status=?", status).Error)
		ok, err := r.AddGraphForChunk(ctx, chunk, g)
		require.NoError(t, err)
		require.True(t, ok)
	}
	counts(t, db, 2, 2, 1, 1)
	// A task started before the status change can finish after DelGraph,
	// while its original chunk and revision are still present.
	require.NoError(t, db.Exec("UPDATE knowledges SET parse_status='deleting'").Error)
	require.NoError(t, r.DelGraph(ctx, []types.NameSpace{ns}))
	for _, state := range []string{
		"UPDATE knowledges SET parse_status='deleting'",
		"UPDATE knowledges SET parse_status='cancelled'",
		"UPDATE knowledges SET parse_status='completed',deleted_at=CURRENT_TIMESTAMP",
		"UPDATE knowledges SET deleted_at=NULL,tenant_id=2",
		"UPDATE knowledges SET tenant_id=1,knowledge_base_id='other'",
		"DELETE FROM knowledges",
	} {
		require.NoError(t, db.Exec(state).Error)
		require.NoError(t, r.AddGraph(ctx, ns, []*types.GraphData{g}))
		current, err := r.AddGraphForChunk(ctx, chunk, g)
		require.NoError(t, err)
		require.False(t, current, state)
		require.NoError(t, r.ImportLegacyGraph(ctx, ns, g))
		counts(t, db, 0, 0, 0, 0)
	}
}

func testEvidenceOrder(t *testing.T, db *gorm.DB) {
	r := New(db)
	document(t, db, "35")
	for i := 1; i < 35; i++ {
		require.NoError(t, db.Exec("INSERT INTO chunks(id,knowledge_id) VALUES(?,'35')", fmt.Sprintf("c%02d", i)).Error)
	}
	a := &types.GraphNode{Name: "A"}
	for i := 1; i <= 35; i++ {
		a.Chunks = append(a.Chunks, fmt.Sprintf("c%02d", i))
	}
	write(t, r, "35", &types.GraphData{Node: []*types.GraphNode{a}})
	write(t, r, "35", pair("35", "A", "B", "supports"))
	ctx := t.Context()
	walk, err := r.SearchNode(ctx, kbScope, []string{"A"})
	require.NoError(t, err)
	browse, err := r.SearchGraph(ctx, kbScope, "A")
	require.NoError(t, err)
	for _, g := range []*types.GraphData{walk, browse.Graph} {
		require.Len(t, g.Relation, 1)
		require.Len(t, g.Node, 2)
		require.Equal(t, "A", g.Node[0].Name)
		require.Len(t, g.Node[0].Chunks, 35)
		require.Equal(t, []string{"c35", "c01"}, g.Node[0].Chunks[:2])
	}
	without, err := r.BrowseGraph(ctx, kbScope, types.GraphSearchRequest{Query: "A", RelationType: "not-selected"})
	require.NoError(t, err)
	require.Empty(t, without.Graph.Relation)
	require.Equal(t, "c01", without.Graph.Node[0].Chunks[0])
}

func testTraversalCaps(t *testing.T, db *gorm.DB) {
	ctx := t.Context()
	r := New(db)
	document(t, db, "x")
	g := &types.GraphData{}
	for i := range types.GraphSearchMaxSeeds + 1 {
		name := fmt.Sprintf("seed%03d", i)
		leaf := fmt.Sprintf("leaf%03d", i)
		p := pair("x", name, leaf, "link")
		g.Node = append(g.Node, p.Node...)
		g.Relation = append(g.Relation, p.Relation...)
	}
	write(t, r, "x", g)
	got, err := r.SearchNodeWithMetadata(ctx, kbScope, []string{"seed"})
	require.NoError(t, err)
	require.Equal(t, []string{"candidate_seeds"}, got.TruncationReasons)
	require.Len(t, got.Graph.Relation, types.GraphSearchMaxSeeds)

	// With exactly 512 physical first-hop edges, a seed-to-seed edge
	// contributes two frontier entities. Only the frontier cap should fire.
	require.NoError(t, r.DelGraph(ctx, []types.NameSpace{kbScope}))
	group := pair("x", "start1", "start2", "both")
	for i := range types.GraphSearchMaxRows - 1 {
		name := fmt.Sprintf("end%03d", i)
		group.Node = append(group.Node, &types.GraphNode{Name: name, Chunks: []string{"cx"}})
		group.Relation = append(group.Relation, &types.GraphRelation{Node1: "start1", Node2: name, Type: "points"})
	}
	write(t, r, "x", group)
	got, err = r.SearchNodeWithMetadata(ctx, kbScope, []string{"start"})
	require.NoError(t, err)
	require.Len(t, got.Graph.Relation, types.GraphSearchMaxRows)
	require.Equal(t, []string{"candidate_frontier"}, got.TruncationReasons)
	got, err = r.SearchNodeWithMetadata(ctx, kbScope, []string{"start1"})
	require.NoError(t, err)
	require.Len(t, got.Graph.Relation, types.GraphSearchMaxRows)
	require.Empty(t, got.TruncationReasons)

	// A single physical edge can have more document instances than the
	// entire response budget. This is distinct from the physical edge cap.
	require.NoError(t, r.DelGraph(ctx, []types.NameSpace{kbScope}))
	write(t, r, "x", pair("x", "A", "B", "link"))
	for i := range types.GraphSearchMaxRows {
		id := fmt.Sprintf("copy%d", i)
		document(t, db, id)
		write(t, r, id, pair(id, "A", "B", "link"))
	}
	got, err = r.SearchNodeWithMetadata(ctx, kbScope, []string{"A"})
	require.NoError(t, err)
	require.Equal(t, []string{"candidate_instances"}, got.TruncationReasons)
	require.Len(t, got.Graph.Relation, types.GraphSearchMaxRows)
}

func testParallelHub(t *testing.T, db *gorm.DB) {
	r := New(db)
	document(t, db, "x")
	g := pair("x", "Root", "Hub", "first")
	for i := range 1000 {
		name := fmt.Sprintf("leaf%d", i)
		g.Node = append(g.Node, &types.GraphNode{Name: name, Chunks: []string{"cx"}})
		g.Relation = append(g.Relation, &types.GraphRelation{Node1: "Root", Node2: "Hub", Type: fmt.Sprint(i)},
			&types.GraphRelation{Node1: "Hub", Node2: name, Type: "next"})
	}
	write(t, r, "x", g)
	got, err := r.SearchNodeWithMetadata(t.Context(), kbScope, []string{"Root"})
	require.NoError(t, err)
	require.Equal(t, []string{"candidate_relations"}, got.TruncationReasons)
	require.Len(t, got.Graph.Relation, types.GraphSearchMaxRows)
	for _, edge := range got.Graph.Relation {
		require.Equal(t, "Root", edge.Node1)
	}
	// From a leaf the first hop fits, and only the second hop overflows.
	got, err = r.SearchNodeWithMetadata(t.Context(), kbScope, []string{"leaf999"})
	require.NoError(t, err)
	require.Equal(t, []string{"candidate_relations"}, got.TruncationReasons)
	require.Len(t, got.Graph.Relation, types.GraphSearchMaxRows)
	require.Equal(t, "leaf999", got.Graph.Relation[0].Node2)
}

func testScopeBeforeTraversal(t *testing.T, db *gorm.DB) {
	ctx := t.Context()
	r := New(db)
	document(t, db, "private")
	document(t, db, "allowed")
	write(t, r, "private", pair("private", "Secret", "Bridge", "secret-edge"))
	write(t, r, "allowed", pair("allowed", "Bridge", "Public", "public-edge"))
	require.NoError(t, db.Exec(`INSERT INTO knowledge_tags(id) VALUES ('grant');
 INSERT INTO knowledge_tag_relations VALUES ('allowed','grant');
 UPDATE chunks SET tag_id='grant'`).Error)
	// A stale physical tag on the private document must never grant access.
	all, err := r.SearchNode(ctx, kbScope, []string{"Secret"})
	require.NoError(t, err)
	require.Len(t, all.Relation, 2)
	for _, scope := range []types.GraphSearchScope{
		{Restricted: true, KnowledgeIDs: []string{"allowed"}},
		{Restricted: true, TagIDs: []string{"grant"}},
		{Restricted: true, KnowledgeIDs: []string{"other"}, TagIDs: []string{"grant"}},
	} {
		scoped := types.WithGraphSearchScope(ctx, scope)
		hidden, err := r.SearchNode(scoped, kbScope, []string{"Secret"})
		require.NoError(t, err)
		require.Empty(t, hidden.Node)
		require.Empty(t, hidden.Relation)
		hit, err := r.SearchNode(scoped, kbScope, []string{"Bridge"})
		require.NoError(t, err)
		require.Len(t, hit.Relation, 1)
		require.Equal(t, "public-edge", hit.Relation[0].Type)
		overview, err := r.BrowseGraph(scoped, kbScope, types.GraphSearchRequest{Mode: "overview"})
		require.NoError(t, err)
		require.Len(t, overview.Graph.Node, 2)
	}
	require.NoError(t, db.Exec("UPDATE chunks SET tag_id='other' WHERE knowledge_id='allowed'").Error)
	for _, scope := range []types.GraphSearchScope{{Restricted: true}, {Restricted: true, TagIDs: []string{"grant"}}} {
		got, err := r.SearchNode(types.WithGraphSearchScope(ctx, scope), kbScope, []string{"Bridge"})
		require.NoError(t, err)
		require.Empty(t, got.Relation)
	}
}

func testLegacyEvidence(t *testing.T, db *gorm.DB) {
	ctx := t.Context()
	r := New(db)
	document(t, db, "a")
	require.NoError(t, db.Exec("INSERT INTO chunks(id,knowledge_id) VALUES ('c1','a'),('c2','a')").Error)
	g := pair("a", "Alpha", "Beta", "legacy")
	for _, node := range g.Node {
		node.Chunks = []string{"c1", "c2"}
	}
	g.Node[0].Attributes = []string{"fact-from-c1"}
	for range 2 {
		require.NoError(t, r.ImportLegacyGraph(ctx, types.NameSpace{KnowledgeBase: "kb", Knowledge: "a"}, g))
	}
	counts(t, db, 2, 5, 1, 1)
	check := func(complete bool) {
		t.Helper()
		got, err := r.SearchGraph(ctx, kbScope, "Alpha")
		require.NoError(t, err)
		require.NotEmpty(t, got.Graph.Node)
		n := got.Graph.Node[0]
		require.NotContains(t, n.Chunks, "")
		walk, err := r.SearchNode(ctx, kbScope, []string{"Alpha"})
		require.NoError(t, err)
		if complete {
			require.ElementsMatch(t, []string{"c1", "c2"}, n.Chunks)
			require.Equal(t, []string{"fact-from-c1"}, n.Attributes)
			require.Len(t, got.Graph.Relation, 1)
			require.Len(t, walk.Relation, 1)
		} else {
			require.Equal(t, []string{"c2"}, n.Chunks)
			require.Empty(t, n.Attributes)
			require.Empty(t, got.Graph.Relation)
			require.Empty(t, walk.Relation)
		}
	}
	check(true)
	for _, state := range []string{"is_enabled=false", "deleted_at=CURRENT_TIMESTAMP", "index_status='pending'"} {
		require.NoError(t, db.Exec("UPDATE chunks SET "+state+" WHERE id='c1'").Error)
		check(false)
		require.NoError(t, db.Exec("UPDATE chunks SET is_enabled=true,deleted_at=NULL,index_status='ready' WHERE id='c1'").Error)
		check(true)
	}
	// A hidden mention on the target alone suppresses legacy evidence,
	// while an independently extracted live edge retains its exact source.
	write(t, r, "a", &types.GraphData{Node: []*types.GraphNode{{Name: "Beta", Chunks: []string{"missing"}}}})
	write(t, r, "a", pair("a", "Alpha", "Beta", "exact"))
	hit, err := r.SearchGraph(ctx, kbScope, "Alpha")
	require.NoError(t, err)
	require.Len(t, hit.Graph.Relation, 1)
	require.Equal(t, "exact", hit.Graph.Relation[0].Type)
}

func testWalkRanking(t *testing.T, db *gorm.DB) {
	r := New(db)
	document(t, db, "a")
	write(t, r, "a", pair("a", "Root", "Middle", "direct"))
	write(t, r, "a", pair("a", "RootSuffix", "Else", "substring"))
	write(t, r, "a", pair("a", "Middle", "End", "second"))
	got, err := r.SearchNode(t.Context(), kbScope, []string{"Root"})
	require.NoError(t, err)
	var order []string
	for _, e := range got.Relation {
		order = append(order, e.Type)
	}
	require.Equal(t, []string{"direct", "substring", "second"}, order)
	// An intermediate self-loop is not a second hop. The reverse edge
	// back to a sole root must not consume a second slot.
	write(t, r, "a", pair("a", "Middle", "Middle", "loop"))
	got, err = r.SearchNode(t.Context(), kbScope, []string{"Root"})
	require.NoError(t, err)
	require.Len(t, got.Relation, 3)
	write(t, r, "a", pair("a", "Elsewhere", "Middle", "second-root"))
	got, err = r.SearchNode(t.Context(), kbScope, []string{"Root", "Elsewhere"})
	require.NoError(t, err)
	var cross []string
	for _, rel := range got.Relation {
		cross = append(cross, rel.Type)
	}
	require.ElementsMatch(t, []string{"direct", "substring", "second", "second-root"}, cross)
	require.Equal(t, "second", cross[len(cross)-1])
	// 496 distinct edges, each traversable from both seeds and via 30 intermediates.
	g := &types.GraphData{}
	for i := range 32 {
		name := fmt.Sprintf("seed%02d", i)
		for _, n := range g.Node {
			g.Relation = append(g.Relation, &types.GraphRelation{Node1: n.Name, Node2: name, Type: "link"})
		}
		g.Node = append(g.Node, &types.GraphNode{Name: name, Chunks: []string{"ca"}})
	}
	write(t, r, "a", g)
	got, err = r.SearchNode(t.Context(), kbScope, []string{"seed", "seed01"})
	require.NoError(t, err)
	unique := map[string]bool{}
	for _, edge := range got.Relation {
		unique[edge.ID] = true
	}
	require.Len(t, unique, 496)
	require.Len(t, got.Relation, 496)
	uncapped, err := r.SearchNodeWithMetadata(t.Context(), kbScope, []string{"seed"})
	require.NoError(t, err)
	require.Empty(t, uncapped.TruncationReasons)
}

func testBatchDelete(t *testing.T, db *gorm.DB) {
	r := New(db)
	for _, doc := range []string{"a", "b", "keep"} {
		document(t, db, doc)
		write(t, r, doc, pair(doc, "Shared", doc, "link"))
	}
	var scopes []types.NameSpace
	for i := range 505 {
		scopes = append(scopes, types.NameSpace{KnowledgeBase: "kb", Knowledge: fmt.Sprintf("d%d", i)})
	}
	for _, doc := range []string{"a", "b", "a"} {
		scopes = append(scopes, types.NameSpace{KnowledgeBase: "kb", Knowledge: doc})
	}
	// Count actual statements so a return to per-document pruning fails
	// even if the final table contents happen to match.
	prunes := 0
	require.NoError(t, db.Callback().Raw().Before("gorm:raw").Register("test:orphan_prunes", func(tx *gorm.DB) {
		query := tx.Statement.SQL.String()
		if strings.HasPrefix(query, "DELETE FROM graph_relations ") || strings.HasPrefix(query, "DELETE FROM graph_entities ") {
			prunes++
		}
	}))
	require.NoError(t, r.DelGraph(t.Context(), scopes))
	require.Equal(t, 2, prunes)
	counts(t, db, 2, 2, 1, 1)
	got, err := r.SearchNode(t.Context(), kbScope, []string{"Shared"})
	require.NoError(t, err)
	require.Len(t, got.Relation, 1)
	require.Equal(t, "keep", got.Relation[0].Node2)
	require.NoError(t, r.DelGraph(t.Context(), append(scopes, kbScope)))
	require.Equal(t, 4, prunes)
	counts(t, db, 0, 0, 0, 0)
}

func counts(t *testing.T, db *gorm.DB, want ...int64) {
	t.Helper()
	for i, table := range []string{"graph_entities", "graph_entity_mentions", "graph_relations", "graph_relation_evidence"} {
		var count int64
		require.NoError(t, db.Table(table).Count(&count).Error)
		require.Equal(t, want[i], count, table)
	}
}

func testTraversal(t *testing.T, db *gorm.DB) {
	r := New(db)
	ctx := t.Context()
	for _, edge := range [][4]string{{"a", "Alpha", "Beta", "first"}, {"b", " beta ", "Gamma", "next"}, {"c", "Gamma", "Delta", "third"}, {"d", "Alpha", "Beta", "first"}} {
		document(t, db, edge[0])
		for range 2 {
			write(t, r, edge[0], pair(edge[0], edge[1], edge[2], edge[3]))
		}
	}
	counts(t, db, 4, 8, 3, 4)
	g, err := r.SearchNode(ctx, kbScope, []string{"Alpha"})
	require.NoError(t, err)
	require.Len(t, g.Node, 6)
	require.Len(t, g.Relation, 3)
	for _, n := range g.Node {
		require.NotEqual(t, "Delta", n.Name)
		require.NotEmpty(t, n.KnowledgeID)
	}
	doc := types.NameSpace{KnowledgeBase: "kb", Knowledge: "a"}
	g, err = r.SearchNode(ctx, doc, []string{"Beta"})
	require.NoError(t, err)
	require.Len(t, g.Relation, 1)
	require.Equal(t, "Alpha", g.Relation[0].Node1)
	require.Equal(t, "Beta", g.Relation[0].Node2)
	for _, n := range g.Node {
		require.Equal(t, []string{"ca"}, n.Chunks)
	}
	for _, tc := range []struct {
		req          types.GraphSearchRequest
		nodes, edges int
	}{
		{types.GraphSearchRequest{Query: "beta"}, 2, 1},
		{types.GraphSearchRequest{Query: "Bet", SourceDocument: "a"}, 2, 1},
		{types.GraphSearchRequest{Mode: "suggest", Query: "bet"}, 3, 0},
		{types.GraphSearchRequest{Mode: "focus", Query: "Beta", KnowledgeID: "a"}, 2, 1},
		{types.GraphSearchRequest{Mode: "detail", Query: "Beta", KnowledgeID: "a"}, 1, 0},
		{types.GraphSearchRequest{Mode: "detail", Query: "Beta", KnowledgeID: "a", RelatedName: "Alpha"}, 2, 1},
		{types.GraphSearchRequest{Mode: "overview", RelationType: "first"}, 4, 2},
		{types.GraphSearchRequest{Mode: "frontier", Anchors: []types.GraphAnchor{{Name: "beta", KnowledgeID: "b"}}}, 2, 1},
		{types.GraphSearchRequest{Mode: "frontier", Anchors: []types.GraphAnchor{{Name: "Beta", KnowledgeID: "b"}}}, 0, 0},
	} {
		got, err := r.BrowseGraph(ctx, kbScope, tc.req)
		require.NoError(t, err)
		require.Len(t, got.Graph.Node, tc.nodes, tc.req)
		require.Len(t, got.Graph.Relation, tc.edges, tc.req)
		for _, n := range got.Graph.Node {
			if tc.req.LayoutOnly() {
				require.Empty(t, n.Attributes)
			}
		}
	}
	write(t, r, "b", pair("b", "Gamma", "Beta", "cycle"))
	g, err = r.SearchNode(ctx, kbScope, []string{"Beta"})
	require.NoError(t, err)
	require.Len(t, g.Relation, 5)
	require.Error(t, r.DelGraph(ctx, []types.NameSpace{doc, {}}))
	// Force the second delete to fail after graph_relation_evidence was
	// removed. The transaction must restore the first table as well.
	require.NoError(t, db.Exec(`CREATE TABLE guard_mentions (
		entity_id TEXT,knowledge_id TEXT,chunk_id TEXT,
		FOREIGN KEY(entity_id,knowledge_id,chunk_id)
		REFERENCES graph_entity_mentions(entity_id,knowledge_id,chunk_id))`).Error)
	require.NoError(t, db.Exec(`INSERT INTO guard_mentions SELECT entity_id,knowledge_id,chunk_id
		FROM graph_entity_mentions WHERE knowledge_id='a'`).Error)
	require.Error(t, r.DelGraph(ctx, []types.NameSpace{doc}))
	counts(t, db, 4, 8, 4, 5)
	require.NoError(t, db.Exec("DROP TABLE guard_mentions").Error)
	require.NoError(t, r.DelGraph(ctx, []types.NameSpace{doc}))
	counts(t, db, 4, 6, 4, 4)
	require.NoError(t, r.DelGraph(ctx, []types.NameSpace{{KnowledgeBase: "kb", Knowledge: "d"}}))
	counts(t, db, 3, 4, 3, 3)
	require.NoError(t, r.DelGraph(ctx, []types.NameSpace{kbScope}))
	counts(t, db, 0, 0, 0, 0)
}

func testBounds(t *testing.T, db *gorm.DB) {
	r := New(db)
	document(t, db, "a")
	g := pair("a", "hub", strings.Repeat("字", 520), strings.Repeat("边", 140))
	g.Node[0].Attributes = []string{strings.Repeat("属", 1010)}
	for i := range 24 {
		g.Node[0].Attributes = append(g.Node[0].Attributes, fmt.Sprint(i))
	}
	write(t, r, "a", g)
	got, err := r.SearchGraph(t.Context(), kbScope, "hub")
	require.NoError(t, err)
	require.Len(t, got.Graph.Node[0].Attributes, 21)
	require.Len(t, []rune(got.Graph.Node[0].Attributes[0]), 1001)
	require.Len(t, []rune(got.Graph.Node[1].Name), 513)
	require.Len(t, []rune(got.Graph.Relation[0].Type), 129)
	_, err = r.BrowseGraph(t.Context(), kbScope, types.GraphSearchRequest{Mode: "frontier", Anchors: make([]types.GraphAnchor, 25)})
	require.Error(t, err)
	g = &types.GraphData{Node: []*types.GraphNode{{Name: "hub", Chunks: []string{"ca"}}}}
	for i := range types.GraphBrowseMaxNodes + 1 {
		g.Node = append(g.Node, &types.GraphNode{Name: fmt.Sprintf("leaf%d", i), Chunks: []string{"ca"}})
	}
	for i := range types.GraphBrowseMaxRows + 1 {
		g.Relation = append(g.Relation, &types.GraphRelation{Node1: "hub", Node2: "leaf0", Type: fmt.Sprint(i)})
	}
	write(t, r, "a", g)
	got, err = r.SearchGraph(t.Context(), kbScope, "leaf")
	require.NoError(t, err)
	require.ElementsMatch(t, []string{"candidate_seeds", "candidate_relations"}, got.TruncationReasons)
	require.Len(t, got.Graph.Relation, types.GraphSearchMaxRows)
	got, err = r.BrowseGraph(t.Context(), kbScope, types.GraphSearchRequest{Mode: "overview"})
	require.NoError(t, err)
	require.ElementsMatch(t, []string{"candidate_seeds", "candidate_relations"}, got.TruncationReasons)
	require.Len(t, got.Graph.Node, types.GraphBrowseMaxNodes)
	require.Len(t, got.Graph.Relation, types.GraphBrowseMaxRows)
	walk, err := r.SearchNode(t.Context(), kbScope, []string{"hub"})
	require.NoError(t, err)
	require.Len(t, walk.Relation, types.GraphSearchMaxRows)
}

func TestEvidenceRecheckedAfterExtraction(t *testing.T) {
	db := testDatabase(t, false)
	r := New(db)
	document(t, db, "a")
	ctx := t.Context()
	write(t, r, "a", pair("a", "Alpha", "Beta", "hidden"))
	require.NoError(t, db.Exec("INSERT INTO chunks(id,knowledge_id) VALUES('live','a')").Error)
	write(t, r, "a", &types.GraphData{Node: []*types.GraphNode{
		{Name: "Alpha", Chunks: []string{"live"}}, {Name: "Beta", Chunks: []string{"live"}},
	}})
	require.NoError(t, db.Exec("UPDATE chunks SET is_enabled=false WHERE id='ca'").Error)
	got, err := r.BrowseGraph(ctx, kbScope, types.GraphSearchRequest{Mode: "overview"})
	require.NoError(t, err)
	require.Len(t, got.Graph.Node, 2)
	require.Empty(t, got.Graph.Relation)
	walk, err := r.SearchNode(ctx, kbScope, []string{"Alpha"})
	require.NoError(t, err)
	require.Empty(t, walk.Relation)
	got, err = r.SearchGraph(ctx, kbScope, "Alpha")
	require.NoError(t, err)
	require.Empty(t, got.Graph.Node[0].Attributes)
	require.Equal(t, []string{"live"}, got.Graph.Node[0].Chunks)
}

func TestDelayedGenerationGraphCleanup(t *testing.T) {
	db := testDatabase(t, false)
	repo := New(db)
	document(t, db, "doc")
	ns := types.NameSpace{KnowledgeBase: "kb", Knowledge: "doc"}
	write(t, repo, "doc", pair("doc", "Shared", "Old", "old"))
	require.NoError(t, db.Exec("INSERT INTO chunks(id,knowledge_id) VALUES ('fresh','doc')").Error)
	fresh := pair("doc", "Shared", "New", "new")
	for _, node := range fresh.Node {
		node.Chunks = []string{"fresh"}
	}
	write(t, repo, "doc", fresh)
	assertRows := func(table string, n int64, filter string, args ...any) {
		t.Helper()
		var count int64
		require.NoError(t, db.Table(table).Where(filter, args...).Count(&count).Error)
		require.Equal(t, n, count, table)
	}
	assertRows("graph_relation_evidence", 2, "knowledge_id=?", "doc")
	ids := make([]string, 501)
	for i := range ids {
		ids[i] = fmt.Sprint(i)
	}
	ids[500] = "cdoc"
	for range 2 {
		require.NoError(t, repo.DelGraphByChunkIDs(t.Context(), ns, ids, false))
	}
	assertRows("graph_relation_evidence", 1, "chunk_id=?", "fresh")
	assertRows("graph_entity_mentions", 2, "chunk_id=?", "fresh")
	assertRows("graph_relation_evidence", 0, "chunk_id=?", "cdoc")
	assertRows("graph_entity_mentions", 0, "chunk_id=?", "cdoc")
	assertRows("graph_entities", 2, "knowledge_base_id=?", "kb")
	assertRows("graph_relations", 1, "knowledge_base_id=?", "kb")
}
