package pggraph

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	"github.com/Tencent/WeKnora/internal/types"
)

func TestWikiFusion(t *testing.T) {
	for _, pg := range []bool{false, true} {
		name, path := "sqlite", "sqlite/000109_graph_wiki_fusion"
		if pg {
			name, path = "postgres", "versioned/000193_graph_wiki_fusion"
		}
		t.Run(name, func(t *testing.T) {
			db := testDatabase(t, pg)
			document(t, db, "doc")
			r := New(db)
			write(t, r, "doc", &types.GraphData{Node: []*types.GraphNode{{Name: "Äcme", Chunks: []string{"cdoc"}}}})
			migrate := func(direction string) {
				raw, err := os.ReadFile(filepath.Join("../../../../../migrations", path+"."+direction+".sql"))
				require.NoError(t, err)
				require.NoError(t, db.Exec(string(raw)).Error)
			}
			require.NoError(t, db.AutoMigrate(&types.WikiPage{}))
			migrate("up")
			migrate("up")
			require.True(t, db.Migrator().HasIndex("graph_entities", "graph_entities_wiki_page"))
			for _, idx := range []string{"idx_wiki_pages_fusion_title", "idx_wiki_pages_fusion_slug", "idx_wiki_pages_fusion_unicode_title", "idx_wiki_pages_fusion_unicode_slug"} {
				require.True(t, db.Migrator().HasIndex("wiki_pages", idx))
			}
			testWikiLinks(t, db, r)
			testWikiVisibility(t, db, r)
			testWikiCandidatePlan(t, db, pg)
			testWikiAllMatchedPages(t, db, r)
			testWikiMentionRevision(t, db, r)
			require.NoError(t, db.Create(&types.WikiPage{ID: "unlinked", Slug: "unlinked", Title: "unlinked", Status: "published", KnowledgeBaseID: "kb", TenantID: 1}).Error)
			// An unlinked page must not even read the publication source, regardless
			// of other graph data. Make the heavy path deterministically fail.
			require.NoError(t, db.Exec("ALTER TABLE knowledges RENAME TO hidden_docs").Error)
			empty, more, err := r.RelationsForWikiPage(t.Context(), kbScope, "unlinked", 10)
			require.NoError(t, err)
			require.False(t, more)
			require.Equal(t, &types.GraphData{}, empty)
			require.NoError(t, db.Exec("ALTER TABLE hidden_docs RENAME TO knowledges").Error)
			migrate("down")
			require.False(t, db.Migrator().HasIndex("graph_entities", "graph_entities_wiki_page"))
		})
	}
}

// Use a populated KB so a regression to fetching every published row
// cannot pass on the basis of correct winners alone.
func testWikiCandidatePlan(t *testing.T, db *gorm.DB, pg bool) {
	require.NoError(t, db.Exec(`WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i<5000)
 INSERT INTO wiki_pages (id,tenant_id,knowledge_base_id,title,slug,status,page_type)
 SELECT 'sample-'||i,1,'kb',CASE WHEN i%10=0 THEN '【资料】' ELSE '资料' END||i,'sample/'||i,'published','entity' FROM n`).Error)
	require.NoError(t, db.Exec("ANALYZE wiki_pages").Error)
	args := slices.Repeat([]any{1, "kb", `["资料123","sample/999"]`}, 4)
	query := wikiCandidateQuery(pg)
	var hits int
	require.NoError(t, db.Raw("SELECT count(*) FROM ("+query+") candidates", args...).Row().Scan(&hits))
	require.Equal(t, 2, hits)
	var plan []string
	if pg {
		require.NoError(t, db.Raw("EXPLAIN "+query, args...).Scan(&plan).Error)
	} else {
		var lines []struct{ Detail string }
		require.NoError(t, db.Raw("EXPLAIN QUERY PLAN "+query, args...).Scan(&lines).Error)
		for _, line := range lines {
			plan = append(plan, line.Detail)
		}
	}
	details := strings.Join(plan, "\n")
	t.Log("candidate-plan", details)
	require.Contains(t, details, "idx_wiki_pages_fusion_title")
	require.Contains(t, details, "idx_wiki_pages_fusion_slug")
	require.NotContains(t, details, "Seq Scan on wiki_pages")
	require.NotContains(t, details, "SCAN w ")
}

func testWikiAllMatchedPages(t *testing.T, db *gorm.DB, r *Repository) {
	var nodes []*types.GraphNode
	for i := 1; i <= 12; i++ {
		name := fmt.Sprintf("sample/%d", i)
		nodes = append(nodes, &types.GraphNode{Name: name, Chunks: []string{"cdoc"}})
	}
	require.NoError(t, db.Exec("UPDATE wiki_pages SET version=4,content='wiki body' WHERE slug LIKE 'sample/%'").Error)
	write(t, r, "doc", &types.GraphData{Node: nodes})
	var ids []string
	require.NoError(t, db.Raw("SELECT id||':doc' FROM graph_entities WHERE canonical_name LIKE 'sample/%'").Scan(&ids).Error)
	require.Len(t, ids, 12)
	pages, err := r.LinkedWikiPagesForEntities(t.Context(), kbScope, ids, 0)
	require.NoError(t, err)
	require.Len(t, pages, 12)
	seeds, more, err := r.WikiSeedNodes(t.Context(), kbScope, []string{"sample/12"})
	require.NoError(t, err)
	require.False(t, more)
	require.Len(t, seeds, 1)
	require.Equal(t, []string{"cdoc"}, seeds[0].Chunks)
	denied := types.WithGraphSearchScope(t.Context(), types.GraphSearchScope{Restricted: true, KnowledgeIDs: []string{"forbidden"}})
	seeds, _, err = r.WikiSeedNodes(denied, kbScope, []string{"sample/12"})
	require.NoError(t, err)
	require.Empty(t, seeds)
	for _, p := range pages {
		require.Equal(t, 4, p.Version)
		require.Empty(t, p.Content)
	}
	bodies, err := r.WikiPageContents(t.Context(), pages[:5])
	require.NoError(t, err)
	require.Len(t, bodies, 5)
	require.Equal(t, "wiki body", bodies[pages[0].PageID])
	require.NoError(t, db.Exec("UPDATE wiki_pages SET status='draft' WHERE id=?", pages[0].PageID).Error)
	require.NoError(t, db.Exec("UPDATE wiki_pages SET version=5 WHERE id=?", pages[1].PageID).Error)
	require.NoError(t, db.Exec("UPDATE wiki_pages SET source_refs=? WHERE id=?", `["replaced"]`, pages[2].PageID).Error)
	bodies, err = r.WikiPageContents(t.Context(), pages[:5])
	require.NoError(t, err)
	require.Len(t, bodies, 2)
	_, err = r.WikiPageContents(t.Context(), pages)
	require.Error(t, err)
}

func testWikiLinks(t *testing.T, db *gorm.DB, r *Repository) {
	add := func(id, slug, kind, status, kb string, tenant uint64) {
		t.Helper()
		require.NoError(t, db.Create(&types.WikiPage{ID: id, Slug: slug, Title: "  ÄCME ", PageType: kind, Status: status, KnowledgeBaseID: kb, TenantID: tenant, SourceRefs: types.StringArray{"doc|file"}}).Error)
	}
	check := func(key, want string) {
		t.Helper()
		var id string
		require.NoError(t, db.Raw("SELECT COALESCE(wiki_page_id,'') FROM graph_entities WHERE knowledge_base_id='kb' AND canonical_name=?", key).Row().Scan(&id))
		require.Equal(t, want, id)
	}
	update := func(id, sql string) {
		t.Helper()
		require.NoError(t, db.Transaction(func(tx *gorm.DB) error {
			if err := tx.Exec(sql, id).Error; err != nil {
				return err
			}
			return SyncWikiPageLink(tx, id)
		}))
	}
	add("0", "index", "entity", "published", "kb", 1)
	add("00", "overview", "index", "published", "kb", 1)
	add("01", "synthesis", "synthesis", "published", "kb", 1)
	keys := map[string]string{"äcme": "", "overview": ""}
	require.NoError(t, wikiWinners(db, 1, "kb", keys))
	require.Equal(t, "01", keys["äcme"])
	require.Empty(t, keys["overview"])
	require.NoError(t, db.Exec("UPDATE wiki_pages SET status='archived' WHERE id='01'").Error)
	add("1", "draft", "entity", "draft", "kb", 1)
	add("2", "foreign", "entity", "published", "kb", 2)
	add("3", "elsewhere", "entity", "published", "other", 1)
	write(t, r, "doc", &types.GraphData{Node: []*types.GraphNode{{Name: "Äcme", Chunks: []string{"cdoc"}}}})
	check("äcme", "")
	add("s", "beta", "summary", "published", "kb", 1)
	write(t, r, "doc", pair("doc", "Äcme", "Beta", "knows"))
	check("äcme", "s")
	check("beta", "s")
	require.NoError(t, db.Exec("UPDATE wiki_pages SET title=? WHERE id='s'", "\u3000ÄcME\u00a0").Error)
	write(t, r, "doc", pair("doc", "Äcme", "Beta", "knows"))
	check("äcme", "s")
	add("c", "concept", "concept", "published", "kb", 1)
	ok, err := r.AddGraphForChunk(t.Context(), &types.Chunk{ID: "cdoc", KnowledgeID: "doc", KnowledgeBaseID: "kb"}, pair("doc", "Äcme", "Beta", "knows"))
	require.NoError(t, err)
	require.True(t, ok)
	check("äcme", "c")
	add("e", "entity", "entity", "published", "kb", 1)
	update("1", "UPDATE wiki_pages SET status='published' WHERE id=?")
	check("äcme", "1")
	update("1", "UPDATE wiki_pages SET title='Beta' WHERE id=?")
	check("äcme", "e")
	check("beta", "1")
	update("1", "UPDATE wiki_pages SET status='draft' WHERE id=?")
	check("beta", "s")
	update("e", "UPDATE wiki_pages SET deleted_at=CURRENT_TIMESTAMP WHERE id=?")
	check("äcme", "c")
	update("c", "UPDATE wiki_pages SET status='archived' WHERE id=?")
	check("äcme", "s")
	update("s", "UPDATE wiki_pages SET status='draft' WHERE id=?")
	check("äcme", "")
	check("beta", "")
	update("s", "UPDATE wiki_pages SET status='published' WHERE id=?")
}

func testWikiVisibility(t *testing.T, db *gorm.DB, r *Repository) {
	var uids []string
	require.NoError(t, db.Raw("SELECT id||':doc' FROM graph_entities").Scan(&uids).Error)
	require.Len(t, uids, 2)
	check := func(ctx context.Context, want bool) {
		t.Helper()
		links, err := r.LinkedWikiPagesForEntities(ctx, kbScope, uids, 1)
		require.NoError(t, err)
		graph, more, err := r.RelationsForWikiPage(ctx, kbScope, "s", 1)
		require.NoError(t, err)
		require.False(t, more)
		if !want {
			require.Empty(t, links)
			require.Empty(t, graph.Node)
			require.Empty(t, graph.Relation)
			return
		}
		require.Len(t, links, 1)
		require.Equal(t, "s", links[0].PageID)
		require.Equal(t, map[string]types.GraphWikiProof{
			"Äcme": {ChunkID: "cdoc"}, "Beta": {ChunkID: "cdoc"},
		}, links[0].MentionProofs)
		require.ElementsMatch(t, []string{"Äcme", "Beta"}, links[0].MatchedEntities)
		require.Equal(t, types.StringArray{"doc|file"}, links[0].SourceRefs)
		require.Len(t, graph.Relation, 1)
		require.Equal(t, "knows", graph.Relation[0].Type)
		require.Len(t, graph.Node, 2)
		for _, n := range graph.Node {
			require.Equal(t, []string{"cdoc"}, n.Chunks)
		}
	}
	ctx := t.Context()
	check(ctx, true)
	_, proofs, _, err := r.RelationsForWikiPageWithEvidence(ctx, kbScope, "s", 1)
	require.NoError(t, err)
	require.Len(t, proofs, 1)
	for _, p := range proofs {
		require.Equal(t, "cdoc", p.ChunkID)
	}
	hidden, err := r.LinkedWikiPagesForEntities(ctx, kbScope, []string{uids[0] + "-other"}, 10)
	require.NoError(t, err)
	require.Empty(t, hidden)
	check(types.WithGraphSearchScope(ctx, types.GraphSearchScope{Restricted: true, KnowledgeIDs: []string{"other"}}), false)
	check(types.WithGraphSearchScope(ctx, types.GraphSearchScope{Restricted: true, KnowledgeIDs: []string{"doc"}}), true)
	tag := types.WithGraphSearchScope(ctx, types.GraphSearchScope{Restricted: true, TagIDs: []string{"allowed"}})
	check(tag, false)
	require.NoError(t, db.Exec("INSERT INTO knowledge_tags(id) VALUES('allowed'); INSERT INTO knowledge_tag_relations VALUES('doc','allowed')").Error)
	check(tag, true)
	require.NoError(t, db.Exec("UPDATE chunks SET tag_id='other'").Error)
	check(tag, false)
	// Leave stale foreign keys deliberately: the read side must independently reject them.
	for _, sql := range []string{
		"UPDATE wiki_pages SET status='draft' WHERE id='s'",
		"UPDATE wiki_pages SET deleted_at=CURRENT_TIMESTAMP WHERE id='s'",
		"UPDATE wiki_pages SET tenant_id=2 WHERE id='s'",
		"UPDATE wiki_pages SET knowledge_base_id='other' WHERE id='s'",
		"UPDATE knowledges SET type='manual',metadata='{\"status\":\"draft\"}'",
		"UPDATE knowledges SET enable_status='disabled'",
		"UPDATE chunks SET is_enabled=false",
		"UPDATE chunks SET index_status='pending'",
		"UPDATE chunks SET content_revision=1",
	} {
		require.NoError(t, db.Exec(sql).Error)
		check(ctx, false)
		require.NoError(t, db.Exec(`UPDATE wiki_pages SET status='published',deleted_at=NULL,tenant_id=1,knowledge_base_id='kb' WHERE id='s';
 UPDATE knowledges SET type='file',metadata=NULL,enable_status='enabled';
 UPDATE chunks SET is_enabled=true,index_status='ready',content_revision=0`).Error)
	}
	write(t, r, "doc", pair("doc", "Beta", "Gamma", "second"))
	write(t, r, "doc", pair("doc", "Gamma", "Delta", "distant"))
	graph, more, err := r.RelationsForWikiPage(ctx, kbScope, "s", 1)
	require.NoError(t, err)
	require.True(t, more)
	require.Len(t, graph.Relation, 1)
	graph, more, err = r.RelationsForWikiPage(ctx, kbScope, "s", 0)
	require.NoError(t, err)
	require.False(t, more)
	require.Len(t, graph.Relation, 2)
	for _, rel := range graph.Relation {
		require.NotEqual(t, "distant", rel.Type)
	}
}

func TestWikiDistinctRelationsAndOverflow(t *testing.T) {
	for _, postgres := range []bool{false, true} {
		t.Run(fmt.Sprintf("postgres=%t", postgres), func(t *testing.T) {
			db := testDatabase(t, postgres)
			require.NoError(t, db.AutoMigrate(&types.WikiPage{}))
			require.NoError(t, db.Create(&types.WikiPage{ID: "page", TenantID: 1, KnowledgeBaseID: "kb", Slug: "acme", Title: "Acme", PageType: "entity", Status: "published"}).Error)
			repo := New(db)
			add := func(doc, a, b, kind string) {
				document(t, db, doc)
				write(t, repo, doc, pair(doc, a, b, kind))
			}
			for i := range 12 {
				add(fmt.Sprintf("doc-%02d", i), "Acme", "Shanghai", "HEADQUARTERED_IN")
			}
			add("partner", "Acme", "Beta", "PARTNERED_WITH")
			check := func(truncated bool) {
				t.Helper()
				g, proofs, more, err := repo.RelationsForWikiPageWithEvidence(t.Context(), kbScope, "page", 10)
				require.NoError(t, err)
				require.Equal(t, truncated, more)
				require.Len(t, g.Relation, 2)
				require.Len(t, proofs, 2)
				var ids, kinds []string
				for _, edge := range g.Relation {
					ids = append(ids, edge.ID)
					kinds = append(kinds, edge.Type)
					_, doc, ok := strings.Cut(edge.ID, ":")
					require.True(t, ok)
					require.Equal(t, "c"+doc, proofs[edge.ID].ChunkID)
				}
				require.ElementsMatch(t, []string{"HEADQUARTERED_IN", "PARTNERED_WITH"}, kinds)
				actual, err := repo.GraphRelationProofs(t.Context(), kbScope, ids)
				require.NoError(t, err)
				require.Equal(t, proofs, actual)
			}
			check(false)
			add("long-target", "Acme", strings.Repeat("名", 513), "related")
			add("long-source", strings.Repeat("名", 513), "Acme", "related")
			add("long-kind", "Acme", "Beta", strings.Repeat("类", 129))
			check(true)
			for _, doc := range []string{"long-source", "long-target", "long-kind"} {
				ctx := types.WithGraphSearchScope(t.Context(), types.GraphSearchScope{Restricted: true, KnowledgeIDs: []string{doc}})
				graph, proofs, more, err := repo.RelationsForWikiPageWithEvidence(ctx, kbScope, "page", 10)
				require.NoError(t, err)
				require.True(t, more)
				require.Empty(t, graph.Relation)
				require.Empty(t, proofs)
			}
		})
	}
}

func testWikiMentionRevision(t *testing.T, db *gorm.DB, r *Repository) {
	document(t, db, "fresh")
	require.NoError(t, db.Exec("UPDATE chunks SET content_revision=7 WHERE id='cfresh'").Error)
	write(t, r, "fresh", pair("fresh", "Äcme", "Other", "related"))
	var uid string
	require.NoError(t, db.Raw("SELECT id||':fresh' FROM graph_entities WHERE canonical_name='äcme'").Row().Scan(&uid))
	links, err := r.LinkedWikiPagesForEntities(t.Context(), kbScope, []string{uid}, 1)
	require.NoError(t, err)
	require.Len(t, links, 1)
	proof := links[0].MentionProofs["Äcme"]
	require.Equal(t, types.GraphWikiProof{ChunkID: "cfresh", ContentRevision: 7}, proof)
	require.NoError(t, db.Exec("UPDATE chunks SET content_revision=8 WHERE id='cfresh'").Error)
	var current int
	require.NoError(t, db.Raw("SELECT content_revision FROM chunks WHERE id=?", proof.ChunkID).Row().Scan(&current))
	require.NotEqual(t, proof.ContentRevision, current)
	stale, err := r.LinkedWikiPagesForEntities(t.Context(), kbScope, []string{uid}, 1)
	require.NoError(t, err)
	require.Empty(t, stale)
}
