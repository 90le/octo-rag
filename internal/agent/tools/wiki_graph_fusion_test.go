package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/Tencent/WeKnora/internal/application/repository"
	"github.com/Tencent/WeKnora/internal/application/repository/retriever/pggraph"
	"github.com/Tencent/WeKnora/internal/octobusiness/delivery"
	"github.com/Tencent/WeKnora/internal/octobusiness/shared"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"github.com/stretchr/testify/require"

	"github.com/Tencent/WeKnora/internal/types"
)

type fusionDocuments struct{ *graphEvidenceKnowledgeService }

func (d fusionDocuments) GetKnowledgeBatch(ctx context.Context, tenant uint64, ids []string) ([]*types.Knowledge, error) {
	return d.GetKnowledgeBatchWithSharedAccess(ctx, tenant, ids)
}

type fusionRepo struct {
	*stubGraphRepo
	pages  []types.GraphWikiPageLink
	uids   []string
	pageID string
	more   bool
	err    error
}

func (r *fusionRepo) LinkedWikiPagesForEntities(ctx context.Context, _ types.NameSpace, uids []string, limit int) ([]types.GraphWikiPageLink, error) {
	r.scope, _ = types.GraphSearchScopeFromContext(ctx)
	r.uids = uids
	if limit > 0 && limit < len(r.pages) {
		return r.pages[:limit], r.err
	}
	return r.pages, r.err
}

func (r *fusionRepo) RelationsForWikiPage(ctx context.Context, _ types.NameSpace, pageID string, _ int) (*types.GraphData, bool, error) {
	r.scope, _ = types.GraphSearchScopeFromContext(ctx)
	r.pageID = pageID
	return r.graph, r.more, r.err
}

func fusionTools() (*fusionRepo, *stubGraphChunkRepo, fusionDocuments, *stubKnowledgeBaseService) {
	graph := graphEvidenceGraph([]string{"chunk"}, []string{"chunk"})
	repo := &fusionRepo{stubGraphRepo: &stubGraphRepo{graph: graph}}
	chunks := &stubGraphChunkRepo{chunks: map[string]*types.Chunk{"chunk": {ID: "chunk", KnowledgeID: "doc", KnowledgeBaseID: "kb-1", IsEnabled: true, Content: "live"}}}
	docs := fusionDocuments{liveGraphEvidenceDocuments()}
	docs.documents["doc"].TenantID = 1
	kb := &types.KnowledgeBase{ID: "kb-1", TenantID: 1, ExtractConfig: &types.ExtractConfig{Enabled: true, Nodes: []*types.GraphNode{{Name: "company"}}}}
	kb.IndexingStrategy.GraphEnabled = true
	kb.IndexingStrategy.WikiEnabled = true
	return repo, chunks, docs, &stubKnowledgeBaseService{kb: kb}
}

func TestWikiReadGraphFusion(t *testing.T) {
	repo, chunks, docs, bases := fusionTools()
	repo.more = true
	page := newTestWikiPage("kb-1", "acme")
	page.ID, page.Status, page.TenantID = "page", "published", 1
	page.SourceRefs = types.StringArray{"doc|evidence"}
	wiki := &fakeWikiPageService{pages: map[string]*types.WikiPage{wikiPageKey("kb-1", "acme"): page}}
	targets := graphEvidenceScopes()[2].targets
	scopes := NewWikiScopesFromSearchTargets(targets, []string{"kb-1"})
	tool := NewWikiReadPageTool(wiki, docs, scopes, nil)
	check := func(want bool) {
		t.Helper()
		repo.pageID = ""
		result, err := tool.Execute(types.WithWikiGraphTrace(t.Context()), json.RawMessage(`{"slugs":["acme"]}`))
		require.NoError(t, err)
		require.True(t, result.Success, result.Error)
		require.Contains(t, result.Output, "content for acme")
		if repo.err != nil {
			require.Contains(t, result.Output, wikiGraphFailureNotice)
			require.NotContains(t, result.Output, "graph offline")
			require.Contains(t, result.Data["partial_failures"], ToolQueryKnowledgeGraph)
		}
		require.Empty(t, result.ResultSources)
		require.Nil(t, result.SourceProof)
		if want {
			require.True(t, result.Data["related_graph_relations_truncated"].(bool))
			refs, ok := result.Data["related_graph_evidence"].(types.References)
			require.True(t, ok)
			require.Len(t, refs, 1)
			require.Equal(t, "chunk", refs[0].ID)
		} else {
			require.NotContains(t, result.Data, "related_graph_evidence")
		}
		if want {
			require.Equal(t, "page", repo.pageID)
			require.True(t, repo.scope.Restricted)
			require.Equal(t, []string{"tag"}, repo.scope.TagIDs)
			require.Contains(t, result.Output, "=== Related Knowledge Graph Relations ===")
			require.Contains(t, result.Output, "HEADQUARTERED_IN")
			require.Contains(t, result.Output, "truncated")
			require.Len(t, result.Data["related_graph_relations"], 1)
		} else {
			require.NotContains(t, result.Output, "HEADQUARTERED_IN")
			require.NotContains(t, result.Data, "related_graph_relations")
		}
	}
	check(false)
	tool = NewWikiReadPageTool(wiki, docs, scopes, nil, WithWikiGraph(repo, chunks, targets, bases))
	check(true)
	bases.kb.IndexingStrategy.GraphEnabled = false
	check(false)
	require.Empty(t, repo.pageID)
	bases.kb.IndexingStrategy.GraphEnabled = true
	chunks.chunks["chunk"].IsEnabled = false
	check(false)
	chunks.chunks["chunk"].IsEnabled = true
	chunks.chunks["chunk"].KnowledgeBaseID = "other"
	check(false)
	chunks.chunks["chunk"].KnowledgeBaseID = "kb-1"
	docs.documents["denied"] = &types.Knowledge{ID: "denied", KnowledgeBaseID: "kb-1", TenantID: 1, EnableStatus: "enabled"}
	chunks.chunks["chunk"].KnowledgeID = "denied"
	for _, node := range repo.graph.Node {
		node.KnowledgeID = "denied"
	}
	check(false)
	docs.tags["denied"] = docs.tags["doc"]
	check(true)
	docs.documents["denied"].EnableStatus = "disabled"
	check(false)
	docs.documents["denied"].EnableStatus = "enabled"
	docs.documents["denied"].KnowledgeBaseID = "foreign"
	check(false)
	docs.documents["denied"].KnowledgeBaseID = "kb-1"
	chunks.chunks["chunk"].IndexStatus = "pending"
	check(false)
	chunks.chunks["chunk"].IndexStatus = "ready"
	repo.err = errors.New("graph offline")
	check(false)
	repo.err = nil
	repo.graph = nil
	check(false)
	page.Slug = "index"
	repo.pageID = ""
	graph, more, err := tool.(*wikiReadPageTool).pageRelations(t.Context(), pendingWikiPage{kbID: "kb-1", page: page}, 10)
	require.NoError(t, err)
	require.Empty(t, graph)
	require.False(t, more)
	require.Empty(t, repo.pageID)
}

type scopedWikiGraph struct{ *fusionRepo }

func (r scopedWikiGraph) RelationsForWikiPage(_ context.Context, ns types.NameSpace, _ string, _ int) (*types.GraphData, bool, error) {
	if ns.KnowledgeBase == "beta" && r.err != nil {
		return nil, false, r.err
	}
	kb := ns.KnowledgeBase
	g := graphEvidenceGraph([]string{kb}, []string{kb})
	for _, n := range g.Node {
		n.KnowledgeID = kb
	}
	g.Relation[0].Type = "relation-" + kb
	return g, false, nil
}

func TestWikiGraphSameSlugKeepsKBAndBudgetedWitnesses(t *testing.T) {
	repo, chunks, docs, _ := fusionTools()
	wiki := &fakeWikiPageService{pages: map[string]*types.WikiPage{}}
	const slug = "entity/acme"
	var targets types.SearchTargets
	var shown []pendingWikiPage
	for _, kb := range []string{"alpha", "beta"} {
		page := newTestWikiPage(kb, slug)
		page.ID, page.TenantID, page.Status = kb, 1, "published"
		wiki.pages[wikiPageKey(kb, slug)] = page
		shown = append(shown, pendingWikiPage{kbID: kb, page: page})
		docs.documents[kb] = &types.Knowledge{ID: kb, KnowledgeBaseID: kb, TenantID: 1, EnableStatus: "enabled"}
		chunks.chunks[kb] = &types.Chunk{ID: kb, KnowledgeBaseID: kb, KnowledgeID: kb, Content: "private", IsEnabled: true}
		targets = append(targets, &types.SearchTarget{Type: types.SearchTargetTypeKnowledgeBase, KnowledgeBaseID: kb, TenantID: 1})
	}
	var recorded []string
	reader := NewWikiReadPageTool(wiki, docs, NewWikiScopesFromSearchTargets(targets, []string{"alpha", "beta"}), nil,
		WithWikiGraph(scopedWikiGraph{repo}, chunks, targets, nil),
		WithWikiGraphEvidenceRecorder(func(_ context.Context, refs types.References) error {
			for _, ref := range refs {
				recorded = append(recorded, ref.ID)
			}
			return nil
		}))
	result, err := reader.Execute(t.Context(), json.RawMessage(`{"slugs":["entity/acme"]}`))
	require.NoError(t, err)
	require.True(t, result.Success, result.Error)
	for _, kb := range []string{"alpha", "beta"} {
		require.Contains(t, result.Output, "<knowledge_base_id>"+kb+"</knowledge_base_id> [[entity/acme]] Acme — relation-"+kb+" → Shanghai")
	}
	require.ElementsMatch(t, []string{"alpha", "beta"}, recorded)
	recorded = nil
	data := map[string]interface{}{}
	output, refs := reader.(*wikiReadPageTool).appendGraphRelations(t.Context(), shown, "", 185, data)
	require.Len(t, refs, 1)
	require.Equal(t, "alpha", refs[0].ID)
	require.Contains(t, output, "relation-alpha")
	require.NotContains(t, output, "relation-beta")
	require.Contains(t, output, "truncated")
	require.Equal(t, []string{"alpha"}, recorded)
	require.Len(t, data["related_graph_relations"], 1)
	repo.err = errors.New("sensitive backend detail")
	output, refs = reader.(*wikiReadPageTool).appendGraphRelations(t.Context(), shown, "verified Wiki 正文", 300, map[string]any{})
	require.Contains(t, output, "verified Wiki 正文")
	require.Contains(t, output, "relation-alpha")
	require.Contains(t, output, wikiGraphFailureNotice)
	require.NotContains(t, output, repo.err.Error())
	require.LessOrEqual(t, utf8.RuneCountInString(output), 300)
	require.Len(t, refs, 1)
	output, refs = reader.(*wikiReadPageTool).appendGraphRelations(t.Context(), shown, "正文", 185, map[string]any{})
	require.Contains(t, output, wikiGraphFailureNotice)
	require.LessOrEqual(t, utf8.RuneCountInString(output), 185)
	require.Empty(t, refs)
}

func TestGraphWikiSummaryStripsInlineChunkCitations(t *testing.T) {
	repo, chunks, docs, bases := fusionTools()
	repo.pages = []types.GraphWikiPageLink{{
		PageID: "page", Version: 1, Content: "Wiki content", Slug: "acme", Title: "Acme", Summary: "One [c001] and two [c002,c003].", PageType: "entity",
		KnowledgeBaseID: "kb-1", TenantID: 1, Status: "published", SourceRefs: types.StringArray{"doc"},
	}}
	targets := graphEvidenceScopes()[1].targets
	tool := NewQueryKnowledgeGraphTool(bases, targets).WithGraph(repo, chunks).WithKnowledgeScope(docs).
		WithWikiScope(NewWikiScopesFromSearchTargets(targets, []string{"kb-1"}))
	result, err := tool.Execute(t.Context(), json.RawMessage(`{"knowledge_base_ids":["kb-1"],"query":"Acme"}`))
	require.NoError(t, err)
	require.True(t, result.Success)
	require.Contains(t, result.Output, "One and two.")
	require.NotContains(t, result.Output, "[c001]")
	pages := result.Data["linked_wiki_pages"].([]types.GraphWikiPageLink)
	require.Len(t, pages, 1)
	require.Equal(t, "One and two.", pages[0].Summary)
}

func TestGraphWikiScopePrecedesLimitAndRecording(t *testing.T) {
	repo, chunks, docs, bases := fusionTools()
	docs.documents["outside"] = &types.Knowledge{ID: "outside", TenantID: 1, KnowledgeBaseID: "kb-1", EnableStatus: "enabled"}
	for i := 1; i <= 12; i++ {
		id := fmt.Sprintf("page-%02d", i)
		source := "outside"
		if i > 10 {
			source = "doc"
		}
		repo.pages = append(repo.pages, types.GraphWikiPageLink{
			PageID: id, Slug: id, Title: id, Status: "published", PageType: "entity", Version: i, Content: "internal " + id,
			KnowledgeBaseID: "kb-1", TenantID: 1, SourceRefs: types.StringArray{source},
		})
		repo.graph.Node = append(repo.graph.Node, &types.GraphNode{ID: id, KnowledgeID: "doc", Chunks: []string{"chunk"}})
	}
	targets := graphEvidenceScopes()[1].targets
	var calls []types.WikiReadEvidence
	reject := false
	tool := NewQueryKnowledgeGraphTool(bases, targets).WithGraph(repo, chunks).WithKnowledgeScope(docs).
		WithWikiScope(NewWikiScopesFromSearchTargets(targets, []string{"kb-1"})).
		WithWikiEvidenceRecorder(func(_ context.Context, ev []types.WikiReadEvidence) error {
			calls = append(calls, ev...)
			if reject && ev[0].Slug == "page-11" {
				return errors.New("stale page")
			}
			return nil
		})
	read := func() *types.ToolResult {
		t.Helper()
		result, err := tool.Execute(t.Context(), json.RawMessage(`{"knowledge_base_ids":["kb-1"],"query":"Acme"}`))
		require.NoError(t, err)
		require.True(t, result.Success)
		require.NotContains(t, result.Output, "page-10")
		require.Contains(t, result.Output, "page-12")
		return result
	}
	result := read()
	require.Len(t, calls, 2)
	require.Equal(t, calls, result.Data["read_evidence"])
	require.Equal(t, types.WikiReadEvidence{
		KnowledgeBaseID: "kb-1", Slug: "page-11", Version: 11,
		ContentDigest: types.WikiContentDigest("internal page-11"),
		SourceDocs:    types.CanonicalWikiSourceDocs([]string{"doc"}),
	}, calls[0])
	require.Len(t, result.Data["linked_wiki_pages"], 2)
	require.Contains(t, result.Output, "page-11")
	raw, err := json.Marshal(result.Data["linked_wiki_pages"])
	require.NoError(t, err)
	require.NotContains(t, string(raw), "internal")
	require.NotContains(t, string(raw), "version")
	reject = true
	result = read()
	require.NotContains(t, result.Output, "page-11")
	require.Len(t, result.Data["linked_wiki_pages"], 1)
	require.Len(t, result.Data["read_evidence"], 1)
	require.Equal(t, map[string][]string{"page-12": {"kb-1"}}, result.Data["found_kbs"])
}

type multiWikiKB struct{ *stubKnowledgeBaseService }

func (b multiWikiKB) GetKnowledgeBaseByIDOnly(_ context.Context, id string) (*types.KnowledgeBase, error) {
	kb := *b.kb
	kb.ID = id
	return &kb, nil
}

func (r scopedWikiGraph) SearchNode(_ context.Context, ns types.NameSpace, _ []string) (*types.GraphData, error) {
	kb := ns.KnowledgeBase
	return &types.GraphData{Node: []*types.GraphNode{{ID: kb, KnowledgeID: kb, Chunks: []string{kb}}}}, nil
}

func (r scopedWikiGraph) LinkedWikiPagesForEntities(_ context.Context, ns types.NameSpace, _ []string, _ int) ([]types.GraphWikiPageLink, error) {
	page := types.GraphWikiPageLink{KnowledgeBaseID: ns.KnowledgeBase, TenantID: 1, Status: "published", Slug: "shared", Title: "Shared", Version: 2}
	other := page
	other.Slug = "only-" + ns.KnowledgeBase
	return []types.GraphWikiPageLink{page, page, other}, nil
}

func TestGraphWikiFoundKBs(t *testing.T) {
	repo, chunks, docs, bases := fusionTools()
	var targets types.SearchTargets
	for _, kb := range []string{"first", "second"} {
		targets = append(targets, &types.SearchTarget{Type: types.SearchTargetTypeKnowledgeBase, KnowledgeBaseID: kb, TenantID: 1})
		docs.documents[kb] = &types.Knowledge{ID: kb, KnowledgeBaseID: kb, TenantID: 1, EnableStatus: "enabled"}
		chunks.chunks[kb] = &types.Chunk{ID: kb, KnowledgeBaseID: kb, KnowledgeID: kb, IsEnabled: true, Content: "evidence"}
	}
	tool := NewQueryKnowledgeGraphTool(multiWikiKB{bases}, targets).WithGraph(scopedWikiGraph{repo}, chunks).WithKnowledgeScope(docs).
		WithWikiScope(NewWikiScopesFromKBIDs([]string{"first", "second"}))
	result, err := tool.Execute(t.Context(), json.RawMessage(`{"knowledge_base_ids":["first","second"],"query":"Acme"}`))
	require.NoError(t, err)
	require.Equal(t, map[string][]string{"shared": {"first", "second"}, "only-first": {"first"}, "only-second": {"second"}}, result.Data["found_kbs"])
	require.Len(t, result.Data["linked_wiki_pages"], 4)
}

type deferredWikiGraph struct {
	*fusionRepo
	batches [][]string
	fail    bool
}

func (r *deferredWikiGraph) WikiPageContents(_ context.Context, pages []types.GraphWikiPageLink) (map[string]string, error) {
	var ids []string
	bodies := map[string]string{}
	for _, p := range pages {
		ids = append(ids, p.PageID)
		bodies[p.PageID] = "body of " + p.PageID
	}
	r.batches = append(r.batches, ids)
	if r.fail {
		return nil, errors.New("backend details")
	}
	return bodies, nil
}

type countedWikiDocuments struct {
	fusionDocuments
	batches, tagReads []int
}

func (d *countedWikiDocuments) GetKnowledgeBatch(ctx context.Context, tenant uint64, ids []string) ([]*types.Knowledge, error) {
	d.batches = append(d.batches, len(ids))
	return d.fusionDocuments.GetKnowledgeBatch(ctx, tenant, ids)
}

func (d *countedWikiDocuments) GetKnowledgeTags(ctx context.Context, ids []string) (map[string][]*types.KnowledgeTag, error) {
	d.tagReads = append(d.tagReads, len(ids))
	return d.fusionDocuments.GetKnowledgeTags(ctx, ids)
}

func TestGraphWikiBatchScopeDeferredContentAndBackfill(t *testing.T) {
	repo, chunks, documents, bases := fusionTools()
	docs := &countedWikiDocuments{fusionDocuments: documents}
	graph := &deferredWikiGraph{fusionRepo: repo}
	// Cross the normal 128-document verification window.
	for i := range 140 {
		id := fmt.Sprintf("page-%d", i)
		source := id
		docs.documents[source] = &types.Knowledge{TenantID: 1, KnowledgeBaseID: "kb-1", ID: source, EnableStatus: "enabled"}
		if i >= 133 {
			docs.tags[source] = []*types.KnowledgeTag{testKnowledgeTag("tag")}
		}
		repo.pages = append(repo.pages, types.GraphWikiPageLink{
			PageID: id, Slug: id, Title: id, Status: "published", PageType: "entity",
			TenantID: 1, KnowledgeBaseID: "kb-1", SourceRefs: types.StringArray{source}, Version: 1,
		})
		repo.graph.Node = append(repo.graph.Node, &types.GraphNode{ID: id, KnowledgeID: "doc", Chunks: []string{"chunk"}})
	}
	targets := graphEvidenceScopes()[0].targets
	tool := NewQueryKnowledgeGraphTool(bases, targets).WithGraph(graph, chunks).WithKnowledgeScope(docs).
		WithWikiScope([]WikiScope{{KnowledgeBaseID: "kb-1", TagIDs: []string{"tag"}}}).
		WithWikiEvidenceRecorder(func(_ context.Context, ev []types.WikiReadEvidence) error {
			if ev[0].Slug == "page-133" {
				return errors.New("revoked")
			}
			return nil
		})
	run := func() *types.ToolResult {
		t.Helper()
		result, err := tool.Execute(t.Context(), json.RawMessage(`{"knowledge_base_ids":["kb-1"],"query":"Acme"}`))
		require.NoError(t, err)
		require.True(t, result.Success)
		require.True(t, result.Data["linked_wiki_pages_failed"].(bool))
		require.Contains(t, result.Output, "lookup or verification failed")
		require.NotContains(t, result.Output, "backend details")
		return result
	}
	result := run()
	require.Equal(t, []int{128, 12}, docs.batches)
	require.Equal(t, []int{128, 12}, docs.tagReads)
	require.Equal(t, [][]string{{"page-133", "page-134", "page-135", "page-136", "page-137"}, {"page-138"}}, graph.batches)
	require.True(t, result.Data["linked_wiki_pages_truncated"].(bool))
	require.True(t, result.Data["truncated"].(bool))
	require.Contains(t, result.Output, "Only the first 5")
	require.NotContains(t, result.Output, "page-133")
	require.NotContains(t, result.Output, "page-139")
	ev := result.Data["read_evidence"].([]types.WikiReadEvidence)
	require.Len(t, ev, 5)
	require.Equal(t, types.WikiContentDigest("body of page-138"), ev[4].ContentDigest)
	graph.fail = true
	result = run()
	require.NotContains(t, result.Data, "linked_wiki_pages")
	require.NotContains(t, result.Data, "linked_wiki_pages_truncated")
	repo.err = errors.New("backend details")
	result = run()
	require.NotContains(t, result.Data, "read_evidence")
}

func TestGraphWikiCurrentnessMatchesWikiSourcePolicy(t *testing.T) {
	repo, chunks, docs, bases := fusionTools()
	pageTime := time.Now().UTC().Add(-time.Minute)
	doc := docs.documents["doc"]
	require.Nil(t, doc.OctoLifecycle)
	doc.UpdatedAt = pageTime.Add(time.Second)
	repo.pages = []types.GraphWikiPageLink{{
		PageID: "p", TenantID: 1, KnowledgeBaseID: "kb-1", Slug: "acme", Title: "Acme",
		PageType: "entity", Status: "published", Version: 1, UpdatedAt: pageTime, SourceRefs: types.StringArray{"doc"}, Summary: "old summary",
	}}
	recorded := 0
	tool := NewQueryKnowledgeGraphTool(bases, graphEvidenceScopes()[1].targets).WithGraph(repo, chunks).WithKnowledgeScope(docs).
		WithWikiScope(NewWikiScopesFromKBIDs([]string{"kb-1"})).WithWikiEvidenceRecorder(func(context.Context, []types.WikiReadEvidence) error { recorded++; return nil })
	args := json.RawMessage(`{"knowledge_base_ids":["kb-1"],"query":"Acme"}`)
	check := func(allowed bool) {
		t.Helper()
		recorded = 0
		result, err := tool.Execute(t.Context(), args)
		require.NoError(t, err)
		require.True(t, result.Success)
		if allowed {
			require.Contains(t, result.Output, "old summary")
			require.Equal(t, 1, recorded)
			return
		}
		require.NotContains(t, result.Output, "old summary")
		for _, key := range []string{"read_evidence", "linked_wiki_pages", "found_kbs"} {
			require.NotContains(t, result.Data, key)
		}
		require.Zero(t, recorded)
	}
	check(true)
	doc.EnableStatus = "disabled"
	check(false)
	doc.EnableStatus = "enabled"
	reviewedAt := pageTime.Add(2 * time.Second)
	approveWikiTestSource(t, doc, reviewedAt)
	check(false)
	repo.pages[0].UpdatedAt = doc.UpdatedAt
	check(false)
	repo.pages[0].UpdatedAt = reviewedAt
	check(true)
}

func TestQueryKnowledgeGraphEdgelessWikiEntity(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"))
	require.NoError(t, err)
	pool, err := db.DB()
	require.NoError(t, err)
	pool.SetMaxOpenConns(1)
	t.Cleanup(func() { require.NoError(t, pool.Close()) })
	require.NoError(t, db.AutoMigrate(&types.WikiPage{}))
	require.NoError(t, db.Exec(`
 CREATE TABLE knowledge_bases(id TEXT PRIMARY KEY,tenant_id INTEGER,deleted_at DATETIME);
 CREATE TABLE knowledges(id TEXT PRIMARY KEY,tenant_id INTEGER,knowledge_base_id TEXT,deleted_at DATETIME,
 enable_status TEXT,parse_status TEXT,type TEXT,metadata TEXT,channel TEXT,updated_at DATETIME,file_hash TEXT,
 octo_content_revision INTEGER,octo_lifecycle TEXT);
 CREATE TABLE chunks(id TEXT PRIMARY KEY,tenant_id INTEGER,knowledge_base_id TEXT,knowledge_id TEXT,
 content TEXT,is_enabled BOOLEAN,content_revision INTEGER,index_status TEXT,deleted_at DATETIME);
 INSERT INTO knowledge_bases VALUES('kb-1',1,NULL);
 INSERT INTO knowledges(id,tenant_id,knowledge_base_id,enable_status,parse_status,type) VALUES('doc',1,'kb-1','enabled','completed','file');
 INSERT INTO chunks VALUES('chunk',1,'kb-1','doc','edgeless evidence',true,0,'ready',NULL);`).Error)
	migration, err := os.ReadFile("../../../migrations/sqlite/000108_knowledge_graph.up.sql")
	require.NoError(t, err)
	require.NoError(t, db.Exec(string(migration)).Error)
	require.NoError(t, db.Create(&types.WikiPage{
		ID: "page", TenantID: 1, KnowledgeBaseID: "kb-1", Slug: "entity/acme", Title: "Acme",
		Status: "published", PageType: "entity", Content: "verified page", Version: 1, SourceRefs: types.StringArray{"doc"},
	}).Error)
	graph := pggraph.New(db)
	require.NoError(t, graph.AddGraph(t.Context(), types.NameSpace{KnowledgeBase: "kb-1", Knowledge: "doc"}, []*types.GraphData{
		{Node: []*types.GraphNode{{Name: "Acme", Chunks: []string{"chunk"}}}},
	}))
	_, _, docs, bases := fusionTools()
	tool := NewQueryKnowledgeGraphTool(bases, graphEvidenceScopes()[1].targets).WithGraph(graph, repository.NewChunkRepository(db)).
		WithKnowledgeScope(docs).WithWikiScope(NewWikiScopesFromKBIDs([]string{"kb-1"}))
	run := func() *types.ToolResult {
		t.Helper()
		result, err := tool.Execute(t.Context(), json.RawMessage(`{"knowledge_base_ids":["kb-1"],"query":"Acme"}`))
		require.NoError(t, err)
		require.True(t, result.Success, result.Error)
		require.Empty(t, result.Data["relations"])
		return result
	}
	result := run()
	require.Contains(t, result.Output, "[[entity/acme|Acme]]")
	require.Contains(t, result.Output, "edgeless evidence")
	require.Len(t, result.Data["read_evidence"], 1)
	pages := result.Data["linked_wiki_pages"].([]types.GraphWikiPageLink)
	require.Nil(t, pages[0].MentionProofs)
	// Edit after the repository has read the matching mention but before
	// the tool accepts the page, even though this chunk was a display hit.
	tool.graphRepo = &editAfterWikiMatch{Repository: graph, db: db}
	changed := run()
	require.NotContains(t, changed.Data, "linked_wiki_pages")
	require.NotContains(t, changed.Data, "read_evidence")
	require.Equal(t, true, changed.Data["linked_wiki_pages_failed"])
	require.NotContains(t, run().Data, "linked_wiki_pages")
}

func TestGraphDisabledDoesNotCompleteRetrieval(t *testing.T) {
	t.Setenv("GRAPH_ENGINE", "disabled")
	for _, backend := range []struct {
		name string
		repo interfaces.RetrieveGraphRepository
	}{
		{"missing", nil},
		{"disabled", &stubGraphRepo{graph: nil}},
		{"missing metadata", nilGraphMetadataRepo{}},
		{"nil metadata graph", cappedGraphRepo{&stubGraphRepo{}}},
	} {
		for _, tc := range []struct {
			name                 string
			vector, keyword, hit bool
		}{
			{"graph only", false, false, false},
			{"no text hits", true, true, false},
			{"text fallback", true, true, true},
		} {
			t.Run(backend.name+"/"+tc.name, func(t *testing.T) {
				_, chunks, docs, bases := fusionTools()
				bases.kb.IndexingStrategy.VectorEnabled = tc.vector
				bases.kb.IndexingStrategy.KeywordEnabled = tc.keyword
				if tc.hit {
					bases.results = []*types.SearchResult{
						{ID: "text", KnowledgeBaseID: "kb-1", KnowledgeID: "doc", Content: "verified passage"},
						{ID: "foreign", KnowledgeBaseID: "kb-1", KnowledgeID: "outside", Content: "ungranted passage"},
					}
				}
				tool := NewQueryKnowledgeGraphTool(bases, graphEvidenceScopes()[1].targets).WithGraph(backend.repo, chunks).WithKnowledgeScope(docs)
				ctx := shared.WithRetrievalTrace(t.Context())
				result, err := delivery.TrackRetrieval(tool).Execute(ctx, json.RawMessage(`{"knowledge_base_ids":["kb-1"],"query":"Acme"}`))
				require.NoError(t, err)
				require.True(t, result.Success)
				require.Equal(t, true, result.Data["graph_unavailable"])
				require.False(t, shared.RetrievalReady(ctx))
				if !tc.hit {
					require.Contains(t, result.Output, "graph backend unavailable")
					require.NotEmpty(t, result.Data["errors"])
					return
				}
				require.Empty(t, result.Data["errors"])
				require.Len(t, result.Data["results"], 1)
				require.Contains(t, result.Output, "verified passage")
				require.NotContains(t, result.Output, "ungranted passage")
				require.Contains(t, result.Output, "text search only")
				require.Contains(t, result.Output, "graph relations were not queried")
			})
		}
	}
}

type nilGraphMetadataRepo struct{ *stubGraphRepo }

func (nilGraphMetadataRepo) SearchNodeWithMetadata(context.Context, types.NameSpace, []string) (*types.GraphSearchCandidates, error) {
	return nil, nil
}

func TestGraphSkippedOrEmptyLookupIsNotUnavailable(t *testing.T) {
	_, _, _, bases := fusionTools()
	tool := NewQueryKnowledgeGraphTool(bases)
	lookup, err := tool.queryGraph(t.Context(), bases.kb, nil)
	require.NoError(t, err)
	require.False(t, lookup.graphUnavailable)

	denied := NewQueryKnowledgeGraphTool(bases, types.SearchTargets{})
	lookup, err = denied.queryGraph(t.Context(), bases.kb, []string{"Acme"})
	require.NoError(t, err)
	require.False(t, lookup.graphUnavailable)

	tool.WithGraph(&stubGraphRepo{graph: &types.GraphData{}}, nil)
	lookup, err = tool.queryGraph(t.Context(), bases.kb, []string{"Acme"})
	require.NoError(t, err)
	require.False(t, lookup.graphUnavailable)
}

func TestGraphSkippedSearchDoesNotCompleteRetrieval(t *testing.T) {
	for _, query := range []string{"   ", "???", " ？！ "} {
		repo, chunks, docs, bases := fusionTools()
		tool := NewQueryKnowledgeGraphTool(bases, graphEvidenceScopes()[0].targets).WithGraph(repo, chunks).WithKnowledgeScope(docs)
		ctx := shared.WithRetrievalTrace(t.Context())
		args, err := json.Marshal(QueryKnowledgeGraphInput{KnowledgeBaseIDs: []string{"kb-1"}, Query: query})
		require.NoError(t, err)
		result, err := delivery.TrackRetrieval(tool).Execute(ctx, args)
		if strings.TrimSpace(query) == "" {
			require.Error(t, err)
			require.False(t, result.Success)
			require.Equal(t, "query is required", result.Error)
		} else {
			require.NoError(t, err)
			require.True(t, result.Success)
			require.Equal(t, true, result.Data["graph_not_queried"])
			require.True(t, strings.HasPrefix(result.Output, "Knowledge graph was not queried because no searchable entity terms were extracted or no authorized graph scope applied. Retry with a specific entity name."))
			require.NotContains(t, result.Output, "No relevant graph information found.")
			bases.results = []*types.SearchResult{{ID: "text", KnowledgeBaseID: "kb-1", KnowledgeID: "doc", Content: "text fallback"}}
			result, err = delivery.TrackRetrieval(tool).Execute(ctx, args)
			require.NoError(t, err)
			require.Contains(t, result.Output, "Graph query skipped: no searchable entity terms were extracted or no authorized graph scope applied; results below come from text search only.")
			require.Contains(t, result.Output, "text fallback")
		}
		require.Empty(t, repo.terms)
		require.False(t, shared.RetrievalReady(ctx))
	}
}

func TestGraphRelationWitnessBeyondDisplayBudget(t *testing.T) {
	for _, drop := range []bool{false, true} {
		chunks := &graphEvidenceChunkRepo{stubGraphChunkRepo: stubGraphChunkRepo{chunks: map[string]*types.Chunk{}}}
		var ids []string
		for i := range 11 {
			id := fmt.Sprintf("chunk-%d", i)
			ids = append(ids, id)
			chunks.chunks[id] = &types.Chunk{ID: id, KnowledgeID: "doc", KnowledgeBaseID: "kb-1", Content: id, ContentRevision: i, IsEnabled: true}
		}
		if drop {
			chunks.beforeContent = func() { delete(chunks.chunks, "chunk-10") }
		}
		graph := graphEvidenceGraph(ids, ids[10:])
		var witnesses types.References
		tool := graphEvidenceTool(graph, chunks, liveGraphEvidenceDocuments(), nil).
			WithGraphEvidenceRecorder(func(_ context.Context, refs types.References) error { witnesses = refs; return nil })
		result := executeGraphEvidenceTool(t, tool)
		require.Len(t, result.Data["results"], 10)
		require.NotContains(t, result.Output, "chunk-10")
		if drop {
			require.Len(t, witnesses, 10)
			require.Empty(t, result.Data["relations"])
		} else {
			require.Len(t, witnesses, 11)
			require.Equal(t, "chunk-10", witnesses[10].ID)
			require.Equal(t, 10, witnesses[10].ContentRevision)
			require.Len(t, result.Data["relations"], 1)
		}
	}
}

func TestGraphRecordingFailureKeepsOnlyVerifiedText(t *testing.T) {
	repo, chunks, docs, bases := fusionTools()
	repo.pages = []types.GraphWikiPageLink{{PageID: "p", TenantID: 1, KnowledgeBaseID: "kb-1", Slug: "acme", Title: "secret", Version: 1, Status: "published"}}
	bases.results = []*types.SearchResult{{ID: "chunk", KnowledgeID: "doc", KnowledgeBaseID: "kb-1", Content: "text fallback"}}
	tool := NewQueryKnowledgeGraphTool(bases, graphEvidenceScopes()[1].targets).WithGraph(repo, chunks).WithKnowledgeScope(docs).
		WithWikiScope(NewWikiScopesFromKBIDs([]string{"kb-1"})).
		WithGraphEvidenceRecorder(func(context.Context, types.References) error { return errors.New("private failure") })
	result := executeGraphEvidenceTool(t, tool)
	require.Contains(t, result.Output, "graph evidence verification failed")
	require.Contains(t, result.Output, "text fallback")
	require.NotContains(t, result.Output, "private failure")
	require.NotContains(t, result.Output, "secret")
	require.Empty(t, result.Data["relations"])
	require.NotContains(t, result.Data, "linked_wiki_pages")
	require.NotContains(t, result.Data, "related_graph_evidence")
}

func TestWikiGraphDropsOverflowAndDuplicateLines(t *testing.T) {
	repo, chunks, docs, bases := fusionTools()
	page := newTestWikiPage("kb-1", "acme")
	page.ID, page.Status, page.TenantID = "page", "published", 1
	wiki := &fakeWikiPageService{pages: map[string]*types.WikiPage{wikiPageKey("kb-1", "acme"): page}}
	tool := NewWikiReadPageTool(wiki, docs, NewWikiScopesFromKBIDs([]string{"kb-1"}), nil, WithWikiGraph(repo, chunks, graphEvidenceScopes()[0].targets, bases))
	edge := repo.graph.Relation[0]
	for _, field := range []string{"source", "target", "type"} {
		bad := *edge
		switch field {
		case "source":
			bad.Node1 = strings.Repeat("名", 513)
		case "target":
			bad.Node2 = strings.Repeat("名", 513)
		case "type":
			bad.Type = strings.Repeat("类", 129)
		}
		repo.graph.Relation = []*types.GraphRelation{&bad}
		only, err := tool.Execute(t.Context(), json.RawMessage(`{"slugs":["acme"]}`))
		require.NoError(t, err)
		require.Equal(t, true, only.Data["related_graph_relations_truncated"])
		require.NotContains(t, only.Data, "related_graph_relations")
		require.Contains(t, only.Output, wikiGraphTruncatedNotice)
		require.NotContains(t, only.Output, "HEADQUARTERED_IN")
		prefix := "正文"
		budget := utf8.RuneCountInString(prefix + wikiGraphTruncatedNotice)
		shown := []pendingWikiPage{{page: page, kbID: "kb-1"}}
		reader := tool.(*wikiReadPageTool)
		exact, _ := reader.appendGraphRelations(t.Context(), shown, prefix, budget, map[string]any{})
		require.Equal(t, prefix+wikiGraphTruncatedNotice, exact)
		short, _ := reader.appendGraphRelations(t.Context(), shown, prefix, budget-1, map[string]any{})
		require.Equal(t, prefix, short)
		repo.graph.Relation = []*types.GraphRelation{&bad, edge, edge}
		result, err := tool.Execute(t.Context(), json.RawMessage(`{"slugs":["acme"]}`))
		require.NoError(t, err)
		require.Equal(t, true, result.Data["related_graph_relations_truncated"])
		require.Len(t, result.Data["related_graph_relations"], 1)
		require.Equal(t, 1, strings.Count(result.Output, "HEADQUARTERED_IN"))
		require.NotContains(t, result.Output, strings.Repeat("名", 513))
		require.NotContains(t, result.Output, strings.Repeat("类", 129))
	}
}

func TestWikiReadGraphRespectsLiveIMScope(t *testing.T) {
	repo, chunks, docs, bases := fusionTools()
	page := newTestWikiPage("kb-1", "acme")
	page.ID, page.Status, page.TenantID = "page", "published", 1
	wiki := &fakeWikiPageService{pages: map[string]*types.WikiPage{wikiPageKey("kb-1", "acme"): page}}
	reader := NewWikiReadPageTool(wiki, docs, NewWikiScopesFromKBIDs([]string{"kb-1"}), nil,
		WithWikiGraph(repo, chunks, graphEvidenceScopes()[0].targets, bases))
	ctx := types.WithWikiGraphTrace(types.WithIMKnowledgeScope(t.Context(), []string{"other"}))
	result, err := reader.Execute(ctx, json.RawMessage(`{"slugs":["acme"]}`))
	require.NoError(t, err)
	require.True(t, result.Success)
	require.Empty(t, repo.pageID)
	require.NotContains(t, result.Output, "HEADQUARTERED_IN")
	require.NotContains(t, result.Data, "related_graph_relations")
	require.NotContains(t, result.Data, "related_graph_evidence")
}

type proofGraphRepo struct {
	*stubGraphRepo
	proofs map[string]types.GraphWikiProof
}

func (r *proofGraphRepo) GraphRelationProofs(context.Context, types.NameSpace, []string) (map[string]types.GraphWikiProof, error) {
	return r.proofs, nil
}

func TestGraphRelationReverificationDropsOnlyUnprovenFacts(t *testing.T) {
	for _, reason := range []string{"partial legacy", "unverified tail", "over budget", "empty ID", "long ID", "long name", "long type", "missing proof", "wrong witness", "revision mismatch"} {
		t.Run(reason, func(t *testing.T) {
			_, chunks, docs, bases := fusionTools()
			graph := graphEvidenceGraph([]string{"chunk"}, []string{"chunk"})
			graph.Relation[0].ID = "good"
			badNode := &types.GraphNode{ID: "third", KnowledgeID: "doc", Name: "Other", Chunks: []string{"chunk"}}
			bad := &types.GraphRelation{ID: "bad", SourceID: "acme-doc", TargetID: "third", Node1: "Acme", Node2: "Other", Type: "UNPROVEN"}
			graph.Node = append(graph.Node, badNode)
			graph.Relation = append(graph.Relation, bad)
			proofs := map[string]types.GraphWikiProof{"good": {ChunkID: "chunk"}, "bad": {ChunkID: "chunk"}}
			switch reason {
			case "partial legacy":
				proofs["bad"] = types.GraphWikiProof{}
				badNode.Chunks = append(badNode.Chunks, "not-live")
			case "unverified tail":
				proofs["bad"] = types.GraphWikiProof{}
				// The first endpoint consumes the candidate budget before the
				// other endpoint's final ID. Neither endpoint exceeds 512 IDs.
				for i := 1; i < types.GraphSearchMaxEvidence; i++ {
					graph.Node[0].Chunks = append(graph.Node[0].Chunks, fmt.Sprintf("pad-%d", i))
				}
				chunks.chunks["tail"] = &types.Chunk{ID: "tail", KnowledgeID: "doc", KnowledgeBaseID: "kb-1", IsEnabled: true, Content: "tail"}
				badNode.Chunks = append(badNode.Chunks, "tail")
			case "over budget":
				proofs["bad"] = types.GraphWikiProof{}
				for range types.GraphSearchMaxEvidence {
					badNode.Chunks = append(badNode.Chunks, "chunk")
				}
			case "empty ID":
				proofs["bad"] = types.GraphWikiProof{}
				badNode.Chunks = append(badNode.Chunks, "")
			case "long ID":
				proofs["bad"] = types.GraphWikiProof{}
				badNode.Chunks = append(badNode.Chunks, strings.Repeat("x", 129))
			case "long name":
				badNode.Name = strings.Repeat("长", 513)
			case "long type":
				bad.Type = strings.Repeat("长", 129)
			case "missing proof":
				delete(proofs, "bad")
			case "wrong witness":
				proofs["bad"] = types.GraphWikiProof{ChunkID: "wrong"}
			case "revision mismatch":
				proofs["bad"] = types.GraphWikiProof{ChunkID: "chunk", ContentRevision: 1}
			}
			repo := &proofGraphRepo{&stubGraphRepo{graph: graph}, proofs}
			tool := NewQueryKnowledgeGraphTool(bases, graphEvidenceScopes()[0].targets).WithGraph(repo, chunks).WithKnowledgeScope(docs)
			ctx := shared.WithRetrievalTrace(t.Context())
			result, err := delivery.TrackRetrieval(tool).Execute(ctx, json.RawMessage(`{"knowledge_base_ids":["kb-1"],"query":"Acme"}`))
			require.NoError(t, err)
			require.True(t, result.Success)
			require.Contains(t, result.Output, "HEADQUARTERED_IN")
			require.NotContains(t, result.Output, bad.Type)
			require.Len(t, result.Data["relations"], 1)
			require.Contains(t, result.Output, "some graph relations could not be reverified")
			require.Contains(t, strings.Join(result.Data["errors"].([]string), " "), "some graph relations could not be reverified")
			require.False(t, shared.RetrievalReady(ctx))
		})
	}
}

func TestGraphWikiMissingMentionRemovesMatch(t *testing.T) {
	repo, _, docs, bases := fusionTools()
	chunks := &graphEvidenceChunkRepo{stubGraphChunkRepo: stubGraphChunkRepo{chunks: make(map[string]*types.Chunk)}}
	repo.graph = &types.GraphData{}
	for i := 1; i <= 11; i++ {
		id := fmt.Sprintf("c-%02d", i)
		chunks.chunks[id] = &types.Chunk{ID: id, KnowledgeID: "doc", KnowledgeBaseID: "kb-1", Content: id, IsEnabled: true}
		repo.graph.Node = append(repo.graph.Node, &types.GraphNode{ID: id, KnowledgeID: "doc", Name: fmt.Sprintf("e-%02d", i), Chunks: []string{id}})
	}
	chunks.beforeContent = func() { delete(chunks.chunks, "c-11") }
	repo.pages = []types.GraphWikiPageLink{{
		PageID: "p", Slug: "one", Title: "kept", Status: "published", Version: 1, TenantID: 1, KnowledgeBaseID: "kb-1", MatchedEntities: types.StringArray{"e-01", "e-11"},
	}, {
		PageID: "q", Slug: "two", Title: "dropped", Status: "published", Version: 1, TenantID: 1, KnowledgeBaseID: "kb-1", MatchedEntities: types.StringArray{"e-11"},
	}}
	tool := NewQueryKnowledgeGraphTool(bases, graphEvidenceScopes()[0].targets).WithGraph(repo, chunks).WithKnowledgeScope(docs).
		WithWikiScope(NewWikiScopesFromKBIDs([]string{"kb-1"}))
	result := executeGraphEvidenceTool(t, tool)
	pages := result.Data["linked_wiki_pages"].([]types.GraphWikiPageLink)
	require.Len(t, pages, 1)
	require.Equal(t, types.StringArray{"e-01"}, pages[0].MatchedEntities)
	require.True(t, result.Data["linked_wiki_pages_failed"].(bool))
	require.NotContains(t, result.Data["found_kbs"], "two")
}

type editAfterWikiMatch struct {
	*pggraph.Repository
	db *gorm.DB
}

func (r *editAfterWikiMatch) LinkedWikiPagesForEntities(ctx context.Context, ns types.NameSpace, ids []string, limit int) ([]types.GraphWikiPageLink, error) {
	pages, err := r.Repository.LinkedWikiPagesForEntities(ctx, ns, ids, limit)
	if err == nil && len(pages) > 0 {
		err = r.db.Exec("UPDATE chunks SET content_revision=content_revision+1").Error
	}
	return pages, err
}

type manyWikiCandidates struct{ *fusionRepo }

func (manyWikiCandidates) SearchNode(_ context.Context, ns types.NameSpace, _ []string) (*types.GraphData, error) {
	graph := &types.GraphData{}
	for i := range 100 {
		id := fmt.Sprintf("%s-%03d", ns.KnowledgeBase, i)
		graph.Node = append(graph.Node, &types.GraphNode{ID: id, Name: id, KnowledgeID: ns.KnowledgeBase, Chunks: []string{id}})
	}
	return graph, nil
}

func (manyWikiCandidates) LinkedWikiPagesForEntities(_ context.Context, ns types.NameSpace, ids []string, _ int) ([]types.GraphWikiPageLink, error) {
	// Reverse candidate order so the first pages use chunks outside the top 10.
	var pages []types.GraphWikiPageLink
	for i := len(ids) - 1; i >= 0; i-- {
		id := ids[i]
		pages = append(pages, types.GraphWikiPageLink{
			PageID: id, Slug: id, Title: id, PageType: "entity", Status: "published", Version: 1, Content: "body",
			KnowledgeBaseID: ns.KnowledgeBase, TenantID: 1, MatchedEntities: types.StringArray{id},
			MentionProofs: map[string]types.GraphWikiProof{id: {ChunkID: id, ContentRevision: 1}},
		})
	}
	return pages, nil
}

func TestGraphWikiDisplayCapBoundsWitnesses(t *testing.T) {
	repo, _, docs, bases := fusionTools()
	var ids []string
	var targets types.SearchTargets
	chunks := &graphEvidenceChunkRepo{stubGraphChunkRepo: stubGraphChunkRepo{chunks: make(map[string]*types.Chunk)}}
	for i := range 6 {
		kb := fmt.Sprintf("kb-%d", i)
		ids = append(ids, kb)
		targets = append(targets, &types.SearchTarget{Type: types.SearchTargetTypeKnowledgeBase, KnowledgeBaseID: kb, TenantID: 1})
		docs.documents[kb] = &types.Knowledge{ID: kb, KnowledgeBaseID: kb, TenantID: 1, EnableStatus: "enabled"}
		for j := range 100 {
			id := fmt.Sprintf("%s-%03d", kb, j)
			chunks.chunks[id] = &types.Chunk{ID: id, KnowledgeBaseID: kb, KnowledgeID: kb, Content: "proof " + id, ContentRevision: 1, IsEnabled: true}
		}
	}
	args, err := json.Marshal(QueryKnowledgeGraphInput{Query: "kb", KnowledgeBaseIDs: ids})
	require.NoError(t, err)
	for _, backfill := range []bool{false, true} {
		t.Run(fmt.Sprintf("backfill=%t", backfill), func(t *testing.T) {
			var recorded []string
			chunks.contentBatches = nil
			if backfill {
				chunks.chunks["kb-0-099"].ContentRevision++
			}
			tool := NewQueryKnowledgeGraphTool(multiWikiKB{bases}, targets).
				WithGraph(manyWikiCandidates{repo}, chunks).WithKnowledgeScope(docs).WithWikiScope(NewWikiScopesFromKBIDs(ids)).
				WithGraphEvidenceRecorder(func(_ context.Context, refs types.References) error {
					if backfill && refs[0].ID == "kb-0-098" {
						return errors.New("failed graph binding")
					}
					for _, ref := range refs {
						recorded = append(recorded, ref.ID)
					}
					return nil
				}).WithWikiEvidenceRecorder(func(_ context.Context, ev []types.WikiReadEvidence) error {
				if backfill && ev[0].Slug == "kb-0-097" {
					return errors.New("revoked")
				}
				return nil
			})
			ctx := shared.WithRetrievalTrace(types.WithIMKnowledgeScope(t.Context(), ids))
			result, err := delivery.TrackRetrieval(tool).Execute(ctx, args)
			require.NoError(t, err)
			require.True(t, result.Success)
			require.NotContains(t, result.Data, "related_graph_evidence")
			pages := result.Data["linked_wiki_pages"].([]types.GraphWikiPageLink)
			require.Len(t, pages, 5)
			require.Equal(t, true, result.Data["linked_wiki_pages_truncated"])
			shared.RecordQualityTurn(ctx, nil, false)
			var turn shared.QualityTurn
			require.NoError(t, json.Unmarshal([]byte(shared.EncodedQualityTurn(ctx)), &turn))
			require.False(t, turn.Truncated)
			require.Len(t, turn.Sources, 70) // 60 shown chunks + 5 extra witnesses + 5 pages
			require.Len(t, recorded, 65)
			first := 99
			if backfill {
				first = 96
				require.Equal(t, true, result.Data["linked_wiki_pages_failed"])
				for _, id := range []string{"kb-0-099", "kb-0-098", "kb-0-097"} {
					require.NotContains(t, recorded, id)
				}
			}
			hydrated := 0
			for _, batch := range chunks.contentBatches {
				hydrated += len(batch)
			}
			require.Equal(t, 65+99-first, hydrated)
			for i, p := range pages {
				id := fmt.Sprintf("kb-0-%03d", first-i)
				require.Equal(t, id, p.Slug)
				require.Nil(t, p.MentionProofs)
				require.Contains(t, recorded, id)
				require.Contains(t, turn.Sources, shared.QualitySource{Library: "kb-0", ChunkID: id, ContentRevision: 1, ContentDigest: types.WikiContentDigest("proof " + id)})
			}
		})
	}
}

type failedGraphQuery struct{ *stubGraphRepo }

func (failedGraphQuery) SearchNode(context.Context, types.NameSpace, []string) (*types.GraphData, error) {
	return nil, context.DeadlineExceeded
}

func TestGraphFailureIsNotSkipped(t *testing.T) {
	_, chunks, docs, bases := fusionTools()
	tool := NewQueryKnowledgeGraphTool(bases, graphEvidenceScopes()[0].targets).
		WithGraph(failedGraphQuery{}, chunks).WithKnowledgeScope(docs)
	for _, text := range []bool{false, true} {
		if text {
			bases.results = []*types.SearchResult{{ID: "text", KnowledgeID: "doc", KnowledgeBaseID: "kb-1", Content: "text fallback"}}
		}
		ctx := shared.WithRetrievalTrace(t.Context())
		result, err := delivery.TrackRetrieval(tool).Execute(ctx, json.RawMessage(`{"knowledge_base_ids":["kb-1"],"query":"Acme"}`))
		require.NoError(t, err)
		require.True(t, result.Success)
		require.Contains(t, strings.Join(result.Data["errors"].([]string), " "), "graph query failed: context deadline exceeded")
		require.Contains(t, result.Output, "graph query failed: context deadline exceeded")
		require.NotContains(t, result.Data, "graph_not_queried")
		require.NotContains(t, result.Output, "no searchable entity terms")
		require.NotContains(t, result.Output, "Retry with a specific entity name")
		require.False(t, shared.RetrievalReady(ctx))
	}
}

func TestGraphWikiOnlyCurrentMentionSurvives(t *testing.T) {
	repo, chunks, docs, bases := fusionTools()
	chunks.chunks["edited"] = &types.Chunk{ID: "edited", KnowledgeID: "doc", KnowledgeBaseID: "kb-1", Content: "revised", ContentRevision: 2, IsEnabled: true}
	repo.graph = graphEvidenceGraph([]string{"chunk"}, []string{"chunk", "edited"})
	repo.graph.Relation = nil
	repo.pages = []types.GraphWikiPageLink{{
		PageID: "p", Slug: "acme", Title: "Acme", Status: "published", Version: 1, TenantID: 1, KnowledgeBaseID: "kb-1",
		MatchedEntities: types.StringArray{"Acme", "Shanghai"},
		MentionProofs:   map[string]types.GraphWikiProof{"Acme": {ChunkID: "chunk"}, "Shanghai": {ChunkID: "edited", ContentRevision: 1}},
	}}
	tool := NewQueryKnowledgeGraphTool(bases, graphEvidenceScopes()[0].targets).WithGraph(repo, chunks).WithKnowledgeScope(docs).
		WithWikiScope(NewWikiScopesFromKBIDs([]string{"kb-1"}))
	result := executeGraphEvidenceTool(t, tool)
	require.Equal(t, true, result.Data["linked_wiki_pages_failed"])
	pages := result.Data["linked_wiki_pages"].([]types.GraphWikiPageLink)
	require.Len(t, pages, 1)
	require.Equal(t, types.StringArray{"Acme"}, pages[0].MatchedEntities)
	require.Nil(t, pages[0].MentionProofs)
}

func TestGraphDenseRelationHydrationBudget(t *testing.T) {
	for _, backfill := range []bool{false, true} {
		t.Run(fmt.Sprintf("backfill=%t", backfill), func(t *testing.T) {
			_, _, docs, bases := fusionTools()
			chunks := &graphEvidenceChunkRepo{stubGraphChunkRepo: stubGraphChunkRepo{chunks: make(map[string]*types.Chunk)}}
			graph := &types.GraphData{}
			proofs := make(map[string]types.GraphWikiProof)
			for i := range 60 {
				id := fmt.Sprintf("chunk-%02d", i)
				name := fmt.Sprintf("target-%02d", i)
				chunks.chunks[id] = &types.Chunk{ID: id, KnowledgeID: "doc", KnowledgeBaseID: "kb-1", IsEnabled: true, Content: id, ContentRevision: 1}
				graph.Node = append(graph.Node,
					&types.GraphNode{ID: "a" + id, Name: "source", KnowledgeID: "doc", Chunks: []string{id}},
					&types.GraphNode{ID: "b" + id, Name: name, KnowledgeID: "doc", Chunks: []string{id}})
				rel := &types.GraphRelation{ID: id, Node1: "source", Type: "links", Node2: name, SourceID: "a" + id, TargetID: "b" + id}
				graph.Relation = append(graph.Relation, rel)
				if i == 2 {
					graph.Relation = append(graph.Relation, rel)
				}
				proofs[id] = types.GraphWikiProof{ChunkID: id, ContentRevision: 1}
			}
			if backfill {
				chunks.chunks["chunk-15"].ContentRevision++
			}
			repo := &proofGraphRepo{&stubGraphRepo{graph: graph}, proofs}
			tool := NewQueryKnowledgeGraphTool(bases, graphEvidenceScopes()[0].targets).WithGraph(repo, chunks).WithKnowledgeScope(docs)
			result := executeGraphEvidenceTool(t, tool)
			require.Len(t, result.Data["relations"], 30)
			expected := 60
			if backfill {
				expected--
				require.Contains(t, result.Output, "some graph relations could not be reverified")
				require.NotContains(t, result.Output, "target-15")
				require.Contains(t, result.Output, "target-30")
			} else {
				require.Empty(t, result.Data["errors"])
			}
			require.Equal(t, expected, result.Data["relations_total"])
			require.Equal(t, expected-30, result.Data["relations_omitted"])
			fetched := 0
			for _, batch := range chunks.contentBatches {
				fetched += len(batch)
			}
			// One distinct proof per fact, with the first ten already displayed.
			require.Equal(t, graphQueryMaxRelations+60-expected, fetched)
			require.LessOrEqual(t, fetched, graphQueryMaxChunks+graphQueryMaxRelations*2)
		})
	}
}

// Feed the final, fully rendered Wiki body to the graph appender with an
// exact remaining budget, independent of the page renderer's trailer reserve.
type tightWikiResult struct {
	types.Tool
	result *types.ToolResult
}

func (t tightWikiResult) Execute(context.Context, json.RawMessage) (*types.ToolResult, error) {
	return t.result, nil
}

func TestWikiGraphTightBudgetWithoutRelationsStaysComplete(t *testing.T) {
	repo, chunks, docs, bases := fusionTools()
	repo.graph = &types.GraphData{}
	page := newTestWikiPage("kb-1", "guide")
	page.ID, page.Status, page.TenantID = "page", "published", 1
	wiki := &fakeWikiPageService{pages: map[string]*types.WikiPage{wikiPageKey("kb-1", "guide"): page}}
	reader := NewWikiReadPageTool(wiki, docs, NewWikiScopesFromKBIDs([]string{"kb-1"}), nil,
		WithWikiGraph(repo, chunks, graphEvidenceScopes()[0].targets, bases)).(*wikiReadPageTool)
	for _, enabled := range []bool{true, false} {
		bases.kb.IndexingStrategy.GraphEnabled = enabled
		ctx := shared.WithRetrievalTrace(t.Context())
		result, err := reader.Execute(ctx, json.RawMessage(`{"slugs":["guide"]}`))
		require.NoError(t, err)
		require.Contains(t, result.Output, page.Content)
		repo.pageID = ""
		shown := []pendingWikiPage{{kbID: "kb-1", page: page}}
		result.Output, _ = reader.appendGraphRelations(ctx, shown, result.Output, utf8.RuneCountInString(result.Output)+1, result.Data)
		result, err = delivery.TrackRetrieval(tightWikiResult{reader, result}).Execute(ctx, nil)
		require.NoError(t, err)
		require.NotContains(t, result.Data, "related_graph_relations_truncated")
		require.NotContains(t, result.Output, wikiGraphTruncatedNotice)
		require.True(t, shared.RetrievalReady(ctx))
		if enabled {
			require.Equal(t, page.ID, repo.pageID)
		} else {
			require.Empty(t, repo.pageID)
		}
	}
}
