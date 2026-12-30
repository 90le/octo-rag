package service

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/Tencent/WeKnora/internal/agent/collaboration"
	"github.com/Tencent/WeKnora/internal/agent/tools"
	"github.com/Tencent/WeKnora/internal/octobusiness"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
)

type fusionRegistryKB struct {
	*countingAgentKnowledgeBaseService
}

func (fusionRegistryKB) HybridSearch(context.Context, string, types.SearchParams) ([]*types.SearchResult, error) {
	return nil, nil
}

type fusionRegistryGraph struct {
	sharedWikiGraph
	page *types.WikiPage
}

func (g fusionRegistryGraph) SearchNode(ctx context.Context, ns types.NameSpace, _ []string) (*types.GraphData, error) {
	graph, _, _, err := g.RelationsForWikiPageWithEvidence(ctx, ns, "", 1)
	return graph, err
}

func (g fusionRegistryGraph) LinkedWikiPagesForEntities(context.Context, types.NameSpace, []string, int) ([]types.GraphWikiPageLink, error) {
	p := g.page
	return []types.GraphWikiPageLink{{
		PageID: p.ID, KnowledgeBaseID: p.KnowledgeBaseID, TenantID: p.TenantID, Slug: p.Slug, Title: p.Title, PageType: p.PageType,
		Status: p.Status, Version: p.Version, Content: p.Content, SourceRefs: p.SourceRefs, Summary: "linked summary",
	}}, nil
}

func fusionRegistryFixture(t *testing.T, allowed []string) (context.Context, *agentHistoryEvidence, *types.WikiPage, *tools.ToolRegistry) {
	t.Helper()
	ctx, h, _ := historyEvidenceFixture()
	page := &types.WikiPage{ID: "page", TenantID: 7, KnowledgeBaseID: "kb", Slug: "guide", Title: "Guide", Content: "private wiki body", Version: 3, Status: "published", PageType: "entity", SourceRefs: types.StringArray{"doc"}}
	h.wikiPages = &sharedEvidenceWikiPages{page: page}
	h.documents = sharedGraphDocuments{h.documents.(*historyEvidenceDocuments), &types.Knowledge{ID: "B", TenantID: 7, KnowledgeBaseID: "kb", EnableStatus: "enabled"}}
	c := &types.Chunk{ID: "block", KnowledgeID: "B", KnowledgeBaseID: "kb", TenantID: 7, IsEnabled: true, ContentRevision: 4, Content: "graph evidence"}
	h.chunks = sharedEvidenceChunks{repo: &sharedGraphChunks{directEvidenceRepo: directEvidenceRepo{pageEvidenceChunkRepo{chunk: c}}}}
	kb := &types.KnowledgeBase{ID: "kb", TenantID: 7, ExtractConfig: &types.ExtractConfig{Enabled: true, Nodes: []*types.GraphNode{{Name: "company"}}}}
	kb.IndexingStrategy.WikiEnabled = true
	kb.IndexingStrategy.GraphEnabled = true
	require.False(t, kb.IsVectorEnabled() || kb.IsKeywordEnabled())
	svc := &agentService{
		knowledgeService: h.documents, chunkService: h.chunks, wikiPageService: h.wikiPages,
		graphRepo: fusionRegistryGraph{page: page}, knowledgeBaseService: fusionRegistryKB{&countingAgentKnowledgeBaseService{kbs: map[string]*types.KnowledgeBase{"kb": kb}}},
	}
	cfg := &types.AgentConfig{AllowedTools: allowed, SearchTargets: h.targets}
	registry := tools.NewToolRegistry()
	require.NoError(t, svc.registerTools(ctx, registry, cfg, nil, nil, "session", nil))
	return withChildSearchScope(ctx, h.targets), h, page, registry
}

func TestAgentToolRegistryWikiGraphAllowedTools(t *testing.T) {
	const wiki, graph = tools.ToolWikiReadPage, tools.ToolQueryKnowledgeGraph
	for _, tc := range []struct {
		name    string
		allowed []string
		fusion  bool
	}{
		{"wiki-only", []string{wiki}, false}, {"graph-only", []string{graph}, false}, {"both-without-vector", []string{wiki, graph}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, _, _, registry := fusionRegistryFixture(t, tc.allowed)
			for _, name := range tc.allowed {
				tool, err := registry.GetTool(name)
				require.NoError(t, err)
				args, field := `{"slugs":["guide"]}`, "related_graph_relations"
				if name == graph {
					args, field = `{"knowledge_base_ids":["kb"],"query":"Acme"}`, "linked_wiki_pages"
				}
				result, err := tool.Execute(ctx, json.RawMessage(args))
				require.NoError(t, err)
				require.True(t, result.Success, result.Error)
				if tc.fusion {
					require.Len(t, result.Data[field], 1, result.Output)
				} else {
					require.NotContains(t, result.Data, field)
				}
			}
		})
	}
}

func TestSharedEvidenceLinkedWikiPageRetracted(t *testing.T) {
	base, h, page, registry := fusionRegistryFixture(t, []string{tools.ToolQueryKnowledgeGraph, tools.ToolWikiReadPage})
	coordinator, _, _, _ := collaborationService(t)
	runtime := coordinator.Runtime
	parent, err := runtime.AcquireParent(base, collaboration.Scope{TenantID: 7, UserID: "u", SessionID: "parent", ID: "root"})
	require.NoError(t, err)
	ctx, stop := parent.Start(base)
	defer stop()
	require.NoError(t, runtime.Configure(ctx, parent.Scope, parent.ParentOwner, nil))
	tool, err := registry.GetTool(tools.ToolQueryKnowledgeGraph)
	require.NoError(t, err)
	result, err := tool.Execute(ctx, json.RawMessage(`{"knowledge_base_ids":["kb"],"query":"Acme"}`))
	require.NoError(t, err)
	require.Contains(t, result.Output, "linked summary")
	require.NotContains(t, result.Output, page.Content)
	refs, err := parent.EvidenceSources(ctx)
	require.NoError(t, err)
	require.Len(t, refs, 2)
	var wiki, block bool
	for _, ref := range refs {
		wiki = wiki || ref.WikiSlug == page.Slug
		block = block || ref.Chunk == "block" && ref.Document == "B"
	}
	require.True(t, wiki && block)
	require.True(t, h.currentShared(ctx, refs))
	doc := h.documents.(sharedGraphDocuments).backing
	chunk := h.chunks.(sharedEvidenceChunks).repo.(*sharedGraphChunks).chunk
	doc.EnableStatus = "disabled"
	require.False(t, h.currentShared(ctx, refs))
	doc.EnableStatus = "enabled"
	doc.OctoContentRevision++
	require.False(t, h.currentShared(ctx, refs))
	doc.OctoContentRevision--
	chunk.ContentRevision++
	require.False(t, h.currentShared(ctx, refs))
	chunk.ContentRevision--
	original := chunk.Content
	chunk.Content = "edited without revision"
	require.False(t, h.currentShared(ctx, refs))
	chunk.Content = original
	require.True(t, h.currentShared(ctx, refs))
	page.Status = "draft"
	require.False(t, h.currentShared(ctx, refs))
	page.Status = "published"
	page.Content = "changed without version bump"
	require.False(t, h.currentShared(ctx, refs))
}

func TestAgentToolRegistryWikiGraphUnboundIMPreservesPage(t *testing.T) {
	ctx, _, _, registry := fusionRegistryFixture(t, []string{tools.ToolWikiReadPage, tools.ToolQueryKnowledgeGraph})
	ctx = types.WithIMKnowledgeScope(ctx, []string{"kb"})
	tool, err := registry.GetTool(tools.ToolWikiReadPage)
	require.NoError(t, err)
	result, err := tool.Execute(ctx, json.RawMessage(`{"slugs":["guide"]}`))
	require.NoError(t, err)
	require.True(t, result.Success)
	require.Contains(t, result.Output, "private wiki body")
	require.NotContains(t, result.Output, "BACKED_BY_B")
	require.NotContains(t, result.Data, "related_graph_relations")
	require.Empty(t, result.ResultSources)
	require.Contains(t, result.Data["partial_failures"], tools.ToolQueryKnowledgeGraph)

	ctx = octobusiness.WithRetrievalTrace(ctx)
	result, err = octobusiness.TrackRetrieval(tool).Execute(ctx, json.RawMessage(`{"slugs":["guide"]}`))
	require.NoError(t, err)
	require.True(t, result.Success)
	require.Contains(t, result.Output, "BACKED_BY_B")
	require.NotContains(t, result.Output, "graph evidence")
	require.Empty(t, result.ResultSources)
	require.Nil(t, result.SourceProof)
	require.NotContains(t, result.Data, "related_graph_evidence")
	raw, err := json.Marshal(result)
	require.NoError(t, err)
	require.NotContains(t, string(raw), "graph evidence")
	octobusiness.RecordQualityTurn(ctx, nil, false)
	var turn octobusiness.QualityTurn
	require.NoError(t, json.Unmarshal([]byte(octobusiness.EncodedQualityTurn(ctx)), &turn))
	require.Len(t, turn.Sources, 2)
	require.Contains(t, turn.Sources, octobusiness.QualitySource{Library: "kb", ChunkID: "block", ContentRevision: 4, ContentDigest: types.WikiContentDigest("graph evidence")})
}

func TestAgentToolRegistryGraphIMRequiresTrace(t *testing.T) {
	ctx, _, page, registry := fusionRegistryFixture(t, []string{tools.ToolQueryKnowledgeGraph, tools.ToolWikiReadPage})
	ctx = types.WithIMKnowledgeScope(ctx, []string{"kb"})
	tool, err := registry.GetTool(tools.ToolQueryKnowledgeGraph)
	require.NoError(t, err)
	args := json.RawMessage(`{"knowledge_base_ids":["kb"],"query":"Acme"}`)
	result, err := tool.Execute(ctx, args)
	require.NoError(t, err)
	require.Contains(t, result.Output, "graph evidence verification failed")
	require.Empty(t, result.Data["results"])
	require.Empty(t, result.Data["relations"])
	require.NotContains(t, result.Data, "linked_wiki_pages")
	require.NotContains(t, result.Data, "read_evidence")
	require.NotContains(t, result.Output, "BACKED_BY_B")
	ctx = octobusiness.WithRetrievalTrace(ctx)
	denied, err := octobusiness.TrackRetrieval(tool).Execute(types.WithIMKnowledgeScope(ctx, []string{"other"}), args)
	require.Error(t, err)
	require.False(t, denied.Success)
	require.Empty(t, denied.Data)
	ctx = octobusiness.WithRetrievalTrace(ctx)
	result, err = octobusiness.TrackRetrieval(tool).Execute(ctx, args)
	require.NoError(t, err)
	require.True(t, result.Success)
	require.Contains(t, result.Output, "BACKED_BY_B")
	require.Contains(t, result.Output, "linked summary")
	require.NotContains(t, result.Data, "related_graph_evidence")
	require.Empty(t, result.ResultSources)
	octobusiness.RecordQualityTurn(ctx, nil, false)
	var turn octobusiness.QualityTurn
	require.NoError(t, json.Unmarshal([]byte(octobusiness.EncodedQualityTurn(ctx)), &turn))
	require.ElementsMatch(t, []octobusiness.QualitySource{
		{Library: "kb", ChunkID: "block", ContentRevision: 4, ContentDigest: types.WikiContentDigest("graph evidence")},
		{Library: "kb", WikiSlug: page.Slug, Version: page.Version, Digest: types.WikiContentDigest(page.Content), SourceDocs: types.CanonicalWikiSourceDocs(page.SourceRefs)},
	}, turn.Sources)
}

func TestSharedEvidenceGraphOnlyRecorder(t *testing.T) {
	base, _, _, registry := fusionRegistryFixture(t, []string{tools.ToolQueryKnowledgeGraph})
	coordinator, _, _, _ := collaborationService(t)
	runtime := coordinator.Runtime
	parent, err := runtime.AcquireParent(base, collaboration.Scope{TenantID: 7, UserID: "u", SessionID: "parent", ID: "root"})
	require.NoError(t, err)
	ctx, stop := parent.Start(base)
	defer stop()
	require.NoError(t, runtime.Configure(ctx, parent.Scope, parent.ParentOwner, nil))
	tool, err := registry.GetTool(tools.ToolQueryKnowledgeGraph)
	require.NoError(t, err)
	result, err := tool.Execute(ctx, json.RawMessage(`{"knowledge_base_ids":["kb"],"query":"Acme"}`))
	require.NoError(t, err)
	require.Contains(t, result.Output, "BACKED_BY_B")
	require.NotContains(t, result.Data, "linked_wiki_pages")
	refs, err := parent.EvidenceSources(ctx)
	require.NoError(t, err)
	require.Len(t, refs, 1)
	require.Equal(t, "block", refs[0].Chunk)
}

type edgelessWikiGraph struct {
	fusionRegistryGraph
	nodes []*types.GraphNode
}

func (g edgelessWikiGraph) SearchNode(context.Context, types.NameSpace, []string) (*types.GraphData, error) {
	return &types.GraphData{Node: g.nodes}, nil
}

func (g edgelessWikiGraph) LinkedWikiPagesForEntities(ctx context.Context, ns types.NameSpace, ids []string, limit int) ([]types.GraphWikiPageLink, error) {
	links, err := g.fusionRegistryGraph.LinkedWikiPagesForEntities(ctx, ns, ids, limit)
	links[0].MatchedEntities = types.StringArray{"e-11"}
	return links, err
}

type edgelessChunks struct {
	interfaces.ChunkRepository
	rows map[string]*types.Chunk
}

func (r edgelessChunks) ListChunksByID(_ context.Context, tenant uint64, ids []string) ([]*types.Chunk, error) {
	var out []*types.Chunk
	for _, id := range ids {
		if c := r.rows[id]; c != nil && c.TenantID == tenant {
			out = append(out, c)
		}
	}
	return out, nil
}

func (r edgelessChunks) ListChunkEvidenceByIDOnly(ctx context.Context, ids []string) ([]*types.Chunk, error) {
	return r.ListChunksByID(ctx, 7, ids)
}

func (r edgelessChunks) ListChunksByIDOnly(ctx context.Context, ids []string) ([]*types.Chunk, error) {
	return r.ListChunksByID(ctx, 7, ids)
}

// Simulate a revocation between hydration and the owner-scoped evidence check.
type recheckedWikiChunks struct {
	edgelessChunks
	rejectExclusive bool
}

func (r *recheckedWikiChunks) ListChunksByID(ctx context.Context, tenant uint64, ids []string) ([]*types.Chunk, error) {
	if r.rejectExclusive && len(ids) == 1 && ids[0] == "c-11" {
		return nil, collaboration.ErrScope
	}
	return r.edgelessChunks.ListChunksByID(ctx, tenant, ids)
}

type edgelessDocuments struct{ sharedGraphDocuments }

func (d edgelessDocuments) GetKnowledgeBatchWithSharedAccess(context.Context, uint64, []string) ([]*types.Knowledge, error) {
	return []*types.Knowledge{d.doc, d.backing}, nil
}

func TestSharedEvidenceLinkedWikiBeyondGraphDisplayBudget(t *testing.T) {
	base, h, page, _ := fusionRegistryFixture(t, []string{tools.ToolQueryKnowledgeGraph, tools.ToolWikiReadPage})
	docs := edgelessDocuments{h.documents.(sharedGraphDocuments)}
	h.documents = docs
	require.Equal(t, types.StringArray{docs.doc.ID}, page.SourceRefs)
	graph := edgelessWikiGraph{fusionRegistryGraph: fusionRegistryGraph{page: page}}
	chunks := edgelessChunks{rows: make(map[string]*types.Chunk)}
	for i := 1; i <= 11; i++ {
		eid, id := fmt.Sprintf("e-%02d", i), fmt.Sprintf("c-%02d", i)
		doc := docs.doc.ID
		if i == 11 {
			doc = docs.backing.ID
		}
		graph.nodes = append(graph.nodes, &types.GraphNode{ID: eid, Name: eid, KnowledgeID: doc, Chunks: []string{id}})
		chunks.rows[id] = &types.Chunk{ID: id, KnowledgeID: doc, KnowledgeBaseID: "kb", TenantID: 7, IsEnabled: true, Content: "body-" + id}
	}
	checked := &recheckedWikiChunks{edgelessChunks: chunks}
	h.chunks = sharedEvidenceChunks{repo: checked}
	kb := &types.KnowledgeBase{ID: "kb", TenantID: 7, ExtractConfig: &types.ExtractConfig{Enabled: true, Nodes: []*types.GraphNode{{Name: "company"}}}}
	kb.IndexingStrategy.WikiEnabled = true
	kb.IndexingStrategy.GraphEnabled = true
	bases := fusionRegistryKB{&countingAgentKnowledgeBaseService{kbs: map[string]*types.KnowledgeBase{"kb": kb}}}
	svc := &agentService{knowledgeService: docs, chunkService: h.chunks, wikiPageService: h.wikiPages, graphRepo: graph, knowledgeBaseService: bases}
	cfg := &types.AgentConfig{SearchTargets: h.targets, AllowedTools: []string{tools.ToolQueryKnowledgeGraph, tools.ToolWikiReadPage}}
	registry := tools.NewToolRegistry()
	require.NoError(t, svc.registerTools(base, registry, cfg, nil, nil, "session", nil))
	tool, err := registry.GetTool(tools.ToolQueryKnowledgeGraph)
	require.NoError(t, err)
	run := func(ctx context.Context) {
		t.Helper()
		result, err := octobusiness.TrackRetrieval(tool).Execute(ctx, json.RawMessage(`{"knowledge_base_ids":["kb"],"query":"e-"}`))
		require.NoError(t, err)
		require.True(t, result.Success)
		require.Len(t, result.Data["results"], 10)
		require.NotContains(t, result.Output, "body-c-11")
		require.NotContains(t, result.Data, "related_graph_evidence")
		pages := result.Data["linked_wiki_pages"].([]types.GraphWikiPageLink)
		require.Len(t, pages, 1)
		require.Equal(t, page.ID, pages[0].PageID)
		require.Equal(t, types.StringArray{"e-11"}, pages[0].MatchedEntities)
	}
	coordinator, _, _, _ := collaborationService(t)
	runtime := coordinator.Runtime
	parent, err := runtime.AcquireParent(base, collaboration.Scope{TenantID: 7, UserID: "u", SessionID: "parent", ID: "root"})
	require.NoError(t, err)
	ctx, stop := parent.Start(base)
	defer stop()
	require.NoError(t, runtime.Configure(ctx, parent.Scope, parent.ParentOwner, nil))
	t.Run("rejected exclusive witness leaves no orphan page", func(t *testing.T) {
		checked.rejectExclusive = true
		defer func() { checked.rejectExclusive = false }()
		result, err := tool.Execute(ctx, json.RawMessage(`{"knowledge_base_ids":["kb"],"query":"e-"}`))
		require.NoError(t, err)
		require.True(t, result.Success)
		require.Equal(t, true, result.Data["linked_wiki_pages_failed"])
		require.NotContains(t, result.Data, "linked_wiki_pages")
		require.NotContains(t, result.Data, "read_evidence")
		require.NotContains(t, result.Output, "linked summary")
		refs, err := parent.EvidenceSources(ctx)
		require.NoError(t, err)
		for _, ref := range refs {
			require.Empty(t, ref.WikiSlug)
			require.NotEqual(t, "c-11", ref.Chunk)
		}
		require.Len(t, refs, 10, "only independently displayed chunks should remain")
	})
	run(ctx)
	refs, err := parent.EvidenceSources(ctx)
	require.NoError(t, err)
	require.Len(t, refs, 12)
	var found bool
	for _, ref := range refs {
		found = found || ref.Document == "B" && ref.Chunk == "c-11"
	}
	require.True(t, found)
	require.True(t, h.currentShared(ctx, refs))
	im := octobusiness.WithRetrievalTrace(types.WithIMKnowledgeScope(base, []string{"kb"}))
	run(im)
	octobusiness.RecordQualityTurn(im, nil, false)
	var turn octobusiness.QualityTurn
	require.NoError(t, json.Unmarshal([]byte(octobusiness.EncodedQualityTurn(im)), &turn))
	require.Len(t, turn.Sources, 12)
	require.Contains(t, turn.Sources, octobusiness.QualitySource{Library: "kb", ChunkID: "c-11", ContentDigest: types.WikiContentDigest("body-c-11")})
	docs.backing.EnableStatus = "disabled"
	require.False(t, h.currentShared(ctx, refs))
	docs.backing.EnableStatus = "enabled"
	docs.backing.OctoContentRevision++
	require.False(t, h.currentShared(ctx, refs))
	docs.backing.OctoContentRevision--
	require.True(t, h.currentShared(ctx, refs))
	chunks.rows["c-11"].Content = "changed"
	require.False(t, h.currentShared(ctx, refs))
}
