package pggraph

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	"github.com/Tencent/WeKnora/internal/types"
)

func TestPostgresOverviewPlan(t *testing.T) {
	db := testDatabase(t, true)
	// Fifty document-local rings. Each entity has two live mentions, and
	// every edge requires proof of completeness at both ends.
	require.NoError(t, db.Exec(`
 INSERT INTO knowledges(id) SELECT 'd'||i FROM generate_series(0,49) i;
 INSERT INTO chunks(id,knowledge_id) SELECT id||suffix,id FROM knowledges CROSS JOIN (VALUES ('a'),('b')) c(suffix);
 INSERT INTO graph_entities(id,tenant_id,knowledge_base_id,name,canonical_name)
 SELECT 'e'||i,1,'kb',lpad(i::text,4,'0'),lpad(i::text,4,'0') FROM generate_series(0,2499) i;
 INSERT INTO graph_entity_mentions(entity_id,knowledge_base_id,knowledge_id,chunk_id)
 SELECT 'e'||i,'kb',c.knowledge_id,c.id FROM generate_series(0,2499) i JOIN chunks c ON c.knowledge_id='d'||(i/50);
 INSERT INTO graph_relations(id,tenant_id,knowledge_base_id,source_entity_id,target_entity_id,relation_type)
 SELECT 'r'||i,1,'kb','e'||i,'e'||(i/50*50+(i+1)%50),'link' FROM generate_series(0,2499) i;
 INSERT INTO graph_relation_evidence(relation_id,knowledge_base_id,knowledge_id)
 SELECT 'r'||i,'kb','d'||(i/50) FROM generate_series(0,2499) i;
 ANALYZE knowledge_bases,knowledges,chunks,graph_entities,graph_entity_mentions,graph_relations,graph_relation_evidence;
 `).Error)
	r := New(db)
	req := types.GraphSearchRequest{Mode: "overview"}
	start := time.Now()
	got, err := r.BrowseGraph(t.Context(), kbScope, req)
	elapsed := time.Since(start)
	t.Logf("overview (2500 entities, 5000 mentions, 2500 legacy relations): %s", elapsed)
	require.NoError(t, err)
	require.Len(t, got.Graph.Node, types.GraphBrowseMaxNodes)
	require.Len(t, got.Graph.Relation, 500)
	require.Equal(t, []string{"candidate_seeds"}, got.TruncationReasons)
	require.Less(t, elapsed, time.Second)

	require.NoError(t, r.read(t.Context(), kbScope, nil, func(tx *gorm.DB, s scope) error {
		query, args := s.overviewQuery(req)
		checkPostgresPlan(t, tx, query, args)
		return nil
	}))
}

func TestScopedWalk(t *testing.T) {
	for _, dialect := range []string{"sqlite", "postgres"} {
		t.Run(dialect, func(t *testing.T) {
			db := testDatabase(t, dialect == "postgres")
			// Shared physical entities make every ungranted document a
			// possible second hop if the scope is applied too late.
			require.NoError(t, db.Exec(`
 WITH RECURSIVE docs(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM docs WHERE i<5000)
 INSERT INTO knowledges(id) SELECT 'd'||i FROM docs;
 INSERT INTO chunks(id,knowledge_id) SELECT 'c'||id,id FROM knowledges;
 WITH RECURSIVE entities(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM entities WHERE i<20)
 INSERT INTO graph_entities(id,tenant_id,knowledge_base_id,name,canonical_name)
 SELECT 'e'||i,1,'kb','Entity'||i,'entity'||i FROM entities;
 INSERT INTO graph_entity_mentions(entity_id,knowledge_base_id,knowledge_id,chunk_id)
 SELECT e.id,'kb',c.knowledge_id,c.id FROM graph_entities e CROSS JOIN chunks c;
 INSERT INTO graph_relations(id,tenant_id,knowledge_base_id,source_entity_id,target_entity_id,relation_type)
 SELECT 'r'||id,1,'kb','e1',id,'link' FROM graph_entities WHERE id<>'e1';
 INSERT INTO graph_relation_evidence(relation_id,knowledge_base_id,knowledge_id,chunk_id)
 SELECT r.id,'kb',c.knowledge_id,c.id FROM graph_relations r CROSS JOIN chunks c;
 INSERT INTO knowledge_tags(id) VALUES ('allowed');
 INSERT INTO knowledge_tag_relations VALUES ('d123','allowed');
 ANALYZE graph_entity_mentions; ANALYZE graph_relation_evidence; ANALYZE chunks; ANALYZE knowledges;`).Error)
			r := New(db)
			for _, grant := range []types.GraphSearchScope{
				{Restricted: true, KnowledgeIDs: []string{"d123"}},
				{Restricted: true, TagIDs: []string{"allowed"}},
			} {
				ctx := types.WithGraphSearchScope(t.Context(), grant)
				var samples []time.Duration
				for range 5 {
					start := time.Now()
					got, err := r.SearchNodeWithMetadata(ctx, kbScope, []string{"Entity1"})
					samples = append(samples, time.Since(start))
					require.NoError(t, err)
					require.Empty(t, got.TruncationReasons)
					require.Len(t, got.Graph.Node, 20)
					require.Len(t, got.Graph.Relation, 19)
					for _, n := range got.Graph.Node {
						require.Equal(t, "d123", n.KnowledgeID)
						require.Equal(t, []string{"cd123"}, n.Chunks)
					}
				}
				t.Logf("%s scoped walk (5000 docs, 100000 mentions, tag=%t): %v", dialect, len(grant.TagIDs) > 0, samples)
				if dialect == "sqlite" {
					require.NoError(t, r.read(ctx, kbScope, nil, func(tx *gorm.DB, s scope) error {
						query, args := s.visibleEvidence(s.sql, s.args, "")
						var steps []struct{ Detail string }
						require.NoError(t, tx.Raw("EXPLAIN QUERY PLAN "+query+" SELECT * FROM evidence", args...).Scan(&steps).Error)
						plan := fmt.Sprint(steps)
						require.Contains(t, plan, "SEARCH m USING INDEX graph_mentions_document")
						require.Contains(t, plan, "SEARCH v USING INDEX graph_evidence_document")
						return nil
					}))
				}
			}
		})
	}
}

func TestSparseSuggestions(t *testing.T) {
	for _, pg := range []bool{false, true} {
		name := "sqlite"
		if pg {
			name = "postgres"
		}
		t.Run(name, func(t *testing.T) {
			db := testDatabase(t, pg)
			// Keep all chunks in one live document. Filtering by document alone
			// would still read every chunk, even to hydrate a single match.
			require.NoError(t, db.Exec(`
 INSERT INTO knowledges(id) VALUES ('doc');
 WITH RECURSIVE series(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM series WHERE i<101000)
 INSERT INTO chunks(id,knowledge_id) SELECT 'c'||i,'doc' FROM series;
 WITH RECURSIVE series(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM series WHERE i<1000)
 INSERT INTO graph_entities(id,tenant_id,knowledge_base_id,name,canonical_name)
 SELECT 'e'||i,1,'kb','Entity'||i,'entity'||i FROM series;
 INSERT INTO graph_entity_mentions(entity_id,knowledge_base_id,knowledge_id,chunk_id)
 SELECT id,'kb','doc','c'||substr(id,2) FROM graph_entities;
 ANALYZE chunks; ANALYZE graph_entities; ANALYZE graph_entity_mentions;`).Error)
			r := New(db)
			req := types.GraphSearchRequest{Mode: "suggest", Query: "Entity999"}
			start := time.Now()
			got, err := r.BrowseGraph(t.Context(), kbScope, req)
			elapsed := time.Since(start)
			t.Logf("suggest (100000 unmentioned chunks, 1000 mentions): %s", elapsed)
			require.NoError(t, err)
			require.Len(t, got.Graph.Node, 1)
			require.Equal(t, []string{"c999"}, got.Graph.Node[0].Chunks)
			require.NoError(t, r.read(t.Context(), kbScope, nil, func(tx *gorm.DB, s scope) error {
				query, args, _, _ := s.seeds(req)
				checkSparsePlan(t, tx, query, append(s.args, args...), 1000)
				wanted, err := instancePairs([]string{got.Graph.Node[0].ID})
				require.NoError(t, err)
				query, args = s.visibleNodes(wanted)
				checkSparsePlan(t, tx, query+" SELECT uid FROM nodes", args, 1)
				return nil
			}))
		})
	}
}

func checkSparsePlan(t *testing.T, tx *gorm.DB, query string, args []any, wantLookups int) {
	t.Helper()
	if tx.Name() == "postgres" {
		require.Equal(t, wantLookups, checkPostgresPlan(t, tx, query, args), "chunk primary-key probes")
		return
	}
	var steps []struct{ Detail string }
	require.NoError(t, tx.Raw("EXPLAIN QUERY PLAN "+query, args...).Scan(&steps).Error)
	var lookup bool
	for _, step := range steps {
		require.NotRegexp(t, `^SCAN c\b`, step.Detail)
		if strings.HasPrefix(step.Detail, "SEARCH c ") && strings.Contains(step.Detail, "(id=?)") {
			t.Log(step.Detail)
			lookup = true
		}
	}
	require.True(t, lookup, "expected indexed chunk lookup: %v", steps)
}

func checkPostgresPlan(t *testing.T, tx *gorm.DB, query string, args []any) int {
	t.Helper()
	var raw []byte
	require.NoError(t, tx.Raw("EXPLAIN (ANALYZE, BUFFERS, FORMAT JSON) "+query, args...).Row().Scan(&raw))
	var plans []struct {
		Plan      planNode
		Execution float64 `json:"Execution Time"`
	}
	require.NoError(t, json.Unmarshal(raw, &plans))
	require.Len(t, plans, 1)
	lookups := checkPlanNode(t, plans[0].Plan)
	t.Logf("EXPLAIN ANALYZE: %.2f ms, %d chunk primary-key probes", plans[0].Execution, lookups)
	return lookups
}

type planNode struct {
	Type  string `json:"Node Type"`
	CTE   string `json:"CTE Name"`
	Index string `json:"Index Name"`
	Loops int    `json:"Actual Loops"`
	Plans []planNode
}

func checkPlanNode(t *testing.T, n planNode) int {
	if n.Type == "Nested Loop" {
		var scans []string
		for _, child := range n.Plans {
			if child.Type == "CTE Scan" {
				scans = append(scans, child.CTE)
			}
		}
		require.Less(t, len(scans), 2, "nested loop over %v", scans)
	}
	lookups := 0
	if n.Index == "chunks_pkey" {
		lookups = n.Loops
	}
	for _, child := range n.Plans {
		lookups += checkPlanNode(t, child)
	}
	return lookups
}

func TestOverviewParity(t *testing.T) {
	for _, pg := range []bool{false, true} {
		name := "sqlite"
		if pg {
			name = "postgres"
		}
		t.Run(name+"/caps", func(t *testing.T) { testOverviewCaps(t, testDatabase(t, pg)) })
		t.Run(name+"/proof", func(t *testing.T) { testOverviewProof(t, testDatabase(t, pg)) })
	}
}

func testOverviewCaps(t *testing.T, db *gorm.DB) {
	// A hub with 500 neighbours. The last neighbour is the seed probe.
	// Among the 499 active neighbours, 499*3+4 edges overflow by one.
	document(t, db, "d:1")
	require.NoError(t, db.Exec(`
 WITH RECURSIVE series(i) AS (SELECT 0 UNION ALL SELECT i+1 FROM series WHERE i<500)
 INSERT INTO graph_entities(id,tenant_id,knowledge_base_id,name,canonical_name)
 SELECT 'e'||i,1,'kb',substr('000'||i,length('000'||i)-2,3),'n'||i FROM series;
 INSERT INTO graph_entity_mentions(entity_id,knowledge_base_id,knowledge_id,chunk_id)
 SELECT id,'kb','d:1','cd:1' FROM graph_entities;
 WITH kinds(kind) AS (VALUES ('a'),('b'),('c'),('d'))
 INSERT INTO graph_relations(id,tenant_id,knowledge_base_id,source_entity_id,target_entity_id,relation_type)
 SELECT 'r'||name||kind,1,'kb','e0',id,kind FROM graph_entities CROSS JOIN kinds
 WHERE id<>'e0' AND (kind<>'d' OR id IN ('e1','e2','e3','e4'));
 INSERT INTO graph_relation_evidence(relation_id,knowledge_base_id,knowledge_id)
 SELECT id,'kb','d:1' FROM graph_relations;`).Error)
	r := New(db)
	for _, kind := range []string{"", "a"} {
		req := types.GraphSearchRequest{Mode: "overview", RelationType: kind}
		got, err := r.BrowseGraph(t.Context(), kbScope, req)
		require.NoError(t, err)
		// More than 512 visible edges must bypass the small SQLite projection
		// without changing ordering or either truncation probe.
		ctx := types.WithGraphSearchScope(t.Context(), types.GraphSearchScope{Restricted: true, KnowledgeIDs: []string{"d:1"}})
		scoped, err := r.BrowseGraph(ctx, kbScope, req)
		require.NoError(t, err)
		require.Equal(t, got, scoped)
		require.Len(t, got.Graph.Node, 500)
		for i, n := range got.Graph.Node {
			require.Equal(t, fmt.Sprintf("e%d:d:1", i), n.ID)
		}
		want := []string{"candidate_seeds"}
		if kind == "" {
			want = append(want, "candidate_relations")
			require.Len(t, got.Graph.Relation, 1500)
			require.Equal(t, "r499b:d:1", got.Graph.Relation[1499].ID)
		} else {
			require.Len(t, got.Graph.Relation, 499)
			require.Equal(t, "r499a:d:1", got.Graph.Relation[498].ID)
		}
		require.Equal(t, want, got.TruncationReasons)
		require.Equal(t, "r001a:d:1", got.Graph.Relation[0].ID)
	}
}

func testOverviewProof(t *testing.T, db *gorm.DB) {
	r := New(db)
	for _, doc := range []string{"doc:1", "other", "draft", "hidden"} {
		document(t, db, doc)
		write(t, r, doc, pair(doc, "Alpha", "Beta", "direct"))
	}
	require.NoError(t, db.Exec(`
 INSERT INTO chunks(id,knowledge_id,tag_id) VALUES ('a','doc:1','outside');
 INSERT INTO knowledge_tags(id) VALUES ('grant');
 INSERT INTO knowledge_tag_relations VALUES ('doc:1','grant');
 UPDATE chunks SET tag_id='grant' WHERE knowledge_id='hidden';
 UPDATE knowledges SET type='manual',metadata='{"content":42}' WHERE id='draft';`).Error)
	legacy := pair("doc:1", "Alpha", "Gamma", "legacy")
	for _, n := range legacy.Node {
		n.Chunks = []string{"a", "cdoc:1"}
	}
	legacy.Node[0].Attributes = []string{"legacy-only"}
	require.NoError(t, r.ImportLegacyGraph(t.Context(), types.NameSpace{KnowledgeBase: "kb", Knowledge: "doc:1"}, legacy))
	grants := types.GraphSearchScope{Restricted: true, KnowledgeIDs: []string{"other", "draft"}, TagIDs: []string{"grant"}}
	ctx := types.WithGraphSearchScope(t.Context(), grants)
	all, err := r.BrowseGraph(ctx, kbScope, types.GraphSearchRequest{Mode: "overview"})
	require.NoError(t, err)
	require.Len(t, all.Graph.Node, 5)
	require.Len(t, all.Graph.Relation, 2)
	require.Empty(t, all.TruncationReasons)
	for _, n := range all.Graph.Node {
		require.Contains(t, []string{"doc:1", "other"}, n.KnowledgeID)
		require.Equal(t, []string{"c" + n.KnowledgeID}, n.Chunks)
		require.Empty(t, n.Attributes)
	}
	req := types.GraphSearchRequest{Mode: "overview", RelationType: "legacy", SourceDocument: "doc:1"}
	blocked, err := r.BrowseGraph(ctx, kbScope, req)
	require.NoError(t, err)
	require.Empty(t, blocked.Graph.Node)
	require.Empty(t, blocked.Graph.Relation)
	detail, err := r.SearchGraph(ctx, kbScope, "Alpha")
	require.NoError(t, err)
	require.NotContains(t, detail.Graph.Node[0].Attributes, "legacy-only")
	// A document grant overrides the narrower tag. Direct evidence must
	// precede the lexically earlier co-mention in the hydrated layout.
	grants.KnowledgeIDs = append(grants.KnowledgeIDs, "doc:1")
	ctx = types.WithGraphSearchScope(t.Context(), grants)
	req.RelationType = ""
	complete, err := r.BrowseGraph(ctx, kbScope, req)
	require.NoError(t, err)
	require.Len(t, complete.Graph.Node, 3)
	require.Len(t, complete.Graph.Relation, 2)
	require.Equal(t, "Alpha", complete.Graph.Node[0].Name)
	require.Equal(t, []string{"cdoc:1", "a"}, complete.Graph.Node[0].Chunks)
	require.Empty(t, complete.Graph.Node[0].Attributes)
	detail, err = r.SearchGraph(ctx, kbScope, "Alpha")
	require.NoError(t, err)
	require.Contains(t, detail.Graph.Node[0].Attributes, "legacy-only")
	require.NoError(t, db.Exec("UPDATE chunks SET content_revision=1 WHERE id='a'").Error)
	req.RelationType = "legacy"
	stale, err := r.BrowseGraph(ctx, kbScope, req)
	require.NoError(t, err)
	require.Empty(t, stale.Graph.Node)
	require.Empty(t, stale.Graph.Relation)
}

func TestInstancePairs(t *testing.T) {
	pairs, err := instancePairs([]string{"e:d:1", "e:d:1", "e:d:2"})
	require.NoError(t, err)
	require.JSONEq(t, `[["e","d:1"],["e","d:2"]]`, pairs)
	for _, bad := range []string{"missing", ":doc", "id:"} {
		_, err = instancePairs([]string{"id:ok", bad})
		require.Error(t, err)
	}
}
