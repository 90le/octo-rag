package tools

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type stubGraphRepo struct {
	interfaces.RetrieveGraphRepository
	graph *types.GraphData
	terms []string
	scope types.GraphSearchScope
}

type cappedGraphRepo struct{ *stubGraphRepo }

func (r cappedGraphRepo) SearchNodeWithMetadata(context.Context, types.NameSpace, []string) (*types.GraphSearchCandidates, error) {
	return &types.GraphSearchCandidates{Graph: r.graph, TruncationReasons: []string{"candidate_relations"}}, nil
}

func TestQueryKnowledgeGraphBackendCap(t *testing.T) {
	for _, empty := range []bool{true, false} {
		graph := &types.GraphData{}
		if !empty {
			graph.Node = []*types.GraphNode{
				{ID: "a", Name: "Alpha", Chunks: []string{"chunk"}},
				{ID: "b", Name: "Beta", Chunks: []string{"chunk"}},
			}
			graph.Relation = []*types.GraphRelation{{SourceID: "a", TargetID: "b", Node1: "Alpha", Node2: "Beta", Type: "link"}}
		}
		tool := NewQueryKnowledgeGraphTool(&stubKnowledgeBaseService{kb: &types.KnowledgeBase{
			ID: "kb-1", ExtractConfig: &types.ExtractConfig{Enabled: true, Nodes: []*types.GraphNode{{Name: "test"}}},
		}}).WithGraph(cappedGraphRepo{&stubGraphRepo{graph: graph}}, &stubGraphChunkRepo{chunks: map[string]*types.Chunk{
			"chunk": {ID: "chunk", KnowledgeID: "doc", KnowledgeBaseID: "kb-1", IsEnabled: true, Content: "evidence"},
		}}).WithKnowledgeScope(liveGraphEvidenceDocuments())
		args, err := json.Marshal(QueryKnowledgeGraphInput{KnowledgeBaseIDs: []string{"kb-1"}, Query: "Alpha"})
		require.NoError(t, err)
		result, err := tool.Execute(t.Context(), args)
		require.NoError(t, err)
		require.Contains(t, result.Output, "=== ⚠️ Truncated ===")
		require.Contains(t, result.Output, "graph backend stopped at its candidate cap")
		if !empty {
			require.Contains(t, result.Output, "at least 1 supported relations")
		}
		require.Equal(t, true, result.Data["graph_backend_truncated"])
		require.Equal(t, true, result.Data["relations_total_is_lower_bound"])
		require.Equal(t, true, result.Data["graph_chunks_total_is_lower_bound"])
		require.NotContains(t, result.Data, "graph_validation_truncated")
	}
}

func (s *stubGraphRepo) SearchNode(ctx context.Context, _ types.NameSpace, nodes []string) (*types.GraphData, error) {
	s.terms = nodes
	s.scope, _ = types.GraphSearchScopeFromContext(ctx)
	return s.graph, nil
}

func TestQueryGraphScopesBeforeTraversal(t *testing.T) {
	doc := &types.SearchTarget{Type: types.SearchTargetTypeKnowledge, KnowledgeBaseID: "kb", KnowledgeIDs: []string{"allowed"}, ScopeTagIDs: []string{"resolved"}}
	tag := &types.SearchTarget{Type: types.SearchTargetTypeKnowledgeBase, KnowledgeBaseID: "kb", TagIDs: []string{"physical"}, ScopeTagIDs: []string{"logical"}}
	all := &types.SearchTarget{Type: types.SearchTargetTypeKnowledgeBase, KnowledgeBaseID: "kb"}
	other := &types.SearchTarget{Type: types.SearchTargetTypeKnowledgeBase, KnowledgeBaseID: "other"}
	for _, tc := range []struct {
		name               string
		targets            types.SearchTargets
		called, restricted bool
	}{
		{"empty", nil, false, false},
		{"wrong KB", types.SearchTargets{nil, other}, false, false},
		{"empty document list", types.SearchTargets{{Type: types.SearchTargetTypeKnowledge, KnowledgeBaseID: "kb"}}, false, false},
		{"restricted", types.SearchTargets{doc, other, tag, doc}, true, true},
		{"whole KB", types.SearchTargets{doc, all}, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := &stubGraphRepo{}
			tool := NewQueryKnowledgeGraphTool(nil, tc.targets)
			tool.graphRepo = repo
			_, err := tool.queryGraph(t.Context(), &types.KnowledgeBase{ID: "kb"}, []string{"Secret"})
			require.NoError(t, err)
			require.Equal(t, tc.called, repo.terms != nil)
			require.Equal(t, tc.restricted, repo.scope.Restricted)
			if tc.restricted {
				require.Equal(t, []string{"allowed"}, repo.scope.KnowledgeIDs)
				require.ElementsMatch(t, []string{"physical", "logical"}, repo.scope.TagIDs)
			}
		})
	}
}

type stubGraphChunkRepo struct {
	interfaces.ChunkRepository
	chunks map[string]*types.Chunk
}

func (s *stubGraphChunkRepo) ListChunksByIDOnly(_ context.Context, ids []string) ([]*types.Chunk, error) {
	var out []*types.Chunk
	for _, id := range ids {
		if c := s.chunks[id]; c != nil {
			out = append(out, c)
		}
	}
	return out, nil
}

func (s *stubGraphChunkRepo) ListChunkEvidenceByIDOnly(_ context.Context, ids []string) ([]*types.Chunk, error) {
	var out []*types.Chunk
	for _, id := range ids {
		if c := s.chunks[id]; c != nil {
			out = append(out, &types.Chunk{
				ID: c.ID, KnowledgeBaseID: c.KnowledgeBaseID, KnowledgeID: c.KnowledgeID, IsEnabled: c.IsEnabled,
			})
		}
	}
	return out, nil
}

// The tool used to run plain text search only. It now looks the entities up
// in the graph, returns their relations, and puts the chunks they came from
// first — only chunks of the queried, authorized knowledge base.
func TestQueryKnowledgeGraph_QueriesTheGraph(t *testing.T) {
	graphRepo := &stubGraphRepo{graph: &types.GraphData{
		Node: []*types.GraphNode{
			{Name: "Docker", ID: "docker-doc", Chunks: []string{"c-docker", "c-foreign", "c-disabled"}},
			{Name: "Kubernetes", ID: "k8s-doc", Chunks: []string{"c-k8s"}},
		},
		Relation: []*types.GraphRelation{{
			Node1: "Kubernetes", Node2: "Docker", Type: "orchestrates", SourceID: "k8s-doc", TargetID: "docker-doc",
		}},
	}}
	chunkRepo := &stubGraphChunkRepo{chunks: map[string]*types.Chunk{
		"c-docker": {
			ID: "c-docker", KnowledgeBaseID: "kb-1", KnowledgeID: "doc",
			Content: "Docker runs containers", IsEnabled: true,
		},
		"c-k8s": {
			ID: "c-k8s", KnowledgeBaseID: "kb-1", KnowledgeID: "doc",
			Content: "Kubernetes schedules pods", IsEnabled: true,
		},
		"c-foreign":  {ID: "c-foreign", KnowledgeBaseID: "kb-other", Content: "foreign", IsEnabled: true},
		"c-disabled": {ID: "c-disabled", KnowledgeBaseID: "kb-1", Content: "disabled", IsEnabled: false},
	}}
	tool := NewQueryKnowledgeGraphTool(&stubKnowledgeBaseService{
		kb: &types.KnowledgeBase{ID: "kb-1", ExtractConfig: &types.ExtractConfig{
			Enabled: true, Nodes: []*types.GraphNode{{Name: "技术"}},
		}},
		results: []*types.SearchResult{{ID: "c-text", KnowledgeID: "doc", Content: "text hit", Score: 0.9}},
	}).WithGraph(graphRepo, chunkRepo).WithKnowledgeScope(liveGraphEvidenceDocuments())

	args, err := json.Marshal(QueryKnowledgeGraphInput{KnowledgeBaseIDs: []string{"kb-1"}, Query: "Docker Kubernetes"})
	require.NoError(t, err)
	result, err := tool.Execute(context.Background(), args)
	require.NoError(t, err)

	assert.Equal(t, []string{"Docker Kubernetes", "Kubernetes", "Docker"}, graphRepo.terms,
		"terms keep case: Neo4j CONTAINS is case-sensitive")
	rows, ok := result.Data["results"].([]map[string]interface{})
	require.True(t, ok)
	ids := make([]interface{}, 0, len(rows))
	for _, row := range rows {
		ids = append(ids, row["chunk_id"])
	}
	assert.Equal(t, []interface{}{"c-docker", "c-k8s", "c-text"}, ids,
		"graph evidence first, foreign and disabled chunks dropped")
	relations, ok := result.Data["relations"].([]map[string]interface{})
	require.True(t, ok)
	require.Len(t, relations, 1)
	assert.Equal(t, "orchestrates", relations[0]["type"])
	assert.Contains(t, result.Output, "Kubernetes --[orchestrates]--> Docker")
}

// The graph namespace is the whole knowledge base. Under a document scope,
// relations between entities from out-of-scope documents must not reach the
// model, and a failed text search is reported next to the graph evidence.
func TestQueryKnowledgeGraph_ScopesRelationsToDocuments(t *testing.T) {
	graphRepo := &stubGraphRepo{graph: &types.GraphData{
		Node: []*types.GraphNode{
			{Name: "Docker", ID: "docker-a", Chunks: []string{"c-a"}},
			{Name: "Kubernetes", ID: "k8s-a", Chunks: []string{"c-a"}},
			{Name: "Secret", ID: "secret-b", Chunks: []string{"c-b"}},
		},
		Relation: []*types.GraphRelation{
			{Node1: "Kubernetes", Node2: "Docker", Type: "orchestrates", SourceID: "k8s-a", TargetID: "docker-a"},
			{Node1: "Secret", Node2: "Docker", Type: "leaks", SourceID: "secret-b", TargetID: "docker-a"},
		},
	}}
	chunkRepo := &stubGraphChunkRepo{chunks: map[string]*types.Chunk{
		"c-a": {ID: "c-a", KnowledgeBaseID: "kb-1", KnowledgeID: "doc-a", Content: "in scope", IsEnabled: true},
		"c-b": {ID: "c-b", KnowledgeBaseID: "kb-1", KnowledgeID: "doc-b", Content: "out of scope", IsEnabled: true},
	}}
	tool := NewQueryKnowledgeGraphTool(&stubKnowledgeBaseService{
		kb: &types.KnowledgeBase{ID: "kb-1", ExtractConfig: &types.ExtractConfig{
			Enabled: true, Nodes: []*types.GraphNode{{Name: "技术"}},
		}},
		err: assert.AnError,
	}, types.SearchTargets{{
		Type: types.SearchTargetTypeKnowledge, KnowledgeBaseID: "kb-1", KnowledgeIDs: []string{"doc-a"},
	}}).WithGraph(graphRepo, chunkRepo).WithKnowledgeScope(&graphEvidenceKnowledgeService{
		documents: map[string]*types.Knowledge{
			"doc-a": {ID: "doc-a", Title: "doc-a", KnowledgeBaseID: "kb-1", EnableStatus: "enabled"},
			"doc-b": {ID: "doc-b", Title: "doc-b", KnowledgeBaseID: "kb-1", EnableStatus: "enabled"},
		},
	})

	args, err := json.Marshal(QueryKnowledgeGraphInput{KnowledgeBaseIDs: []string{"kb-1"}, Query: "Docker"})
	require.NoError(t, err)
	result, err := tool.Execute(context.Background(), args)
	require.NoError(t, err)

	relations, ok := result.Data["relations"].([]map[string]interface{})
	require.True(t, ok)
	require.Len(t, relations, 1)
	assert.Equal(t, "orchestrates", relations[0]["type"])
	assert.NotContains(t, result.Output, "Secret")
	errs, _ := result.Data["errors"].([]string)
	require.Len(t, errs, 1, "the failed text search is reported beside the graph hits")
	assert.Contains(t, errs[0], "text search failed")
}

type graphScopeKnowledgeService struct {
	scopeKnowledgeService
}

func (*graphScopeKnowledgeService) GetKnowledgeBatchWithSharedAccess(
	_ context.Context, _ uint64, ids []string,
) ([]*types.Knowledge, error) {
	var documents []*types.Knowledge
	for _, id := range ids {
		documents = append(documents, &types.Knowledge{ID: id, Title: id, KnowledgeBaseID: "kb-1", EnableStatus: "enabled"})
	}
	return documents, nil
}

func TestQueryKnowledgeGraph_SameNamedDocumentInstances(t *testing.T) {
	graph := &types.GraphData{
		Node: []*types.GraphNode{
			{Name: "Acme", ID: "acme-a", KnowledgeID: "doc-a", Chunks: []string{"c-a"}},
			{Name: "Shanghai", ID: "city-a", KnowledgeID: "doc-a", Chunks: []string{"c-a"}},
			{Name: "Acme", ID: "acme-b", KnowledgeID: "doc-b", Chunks: []string{"c-b"}},
			{Name: "Shanghai", ID: "city-b", KnowledgeID: "doc-b", Chunks: []string{"c-b"}},
		},
		Relation: []*types.GraphRelation{
			{Node1: "Acme", Node2: "Shanghai", Type: "HEADQUARTERED_IN", SourceID: "acme-a", TargetID: "city-a"},
			{Node1: "Acme", Node2: "Shanghai", Type: "HAS_BRANCH_IN", SourceID: "acme-b", TargetID: "city-b"},
		},
	}
	chunks := &stubGraphChunkRepo{chunks: map[string]*types.Chunk{
		"c-a": {ID: "c-a", KnowledgeID: "doc-a", KnowledgeBaseID: "kb-1", Content: "doc a", IsEnabled: true},
		"c-b": {ID: "c-b", KnowledgeID: "doc-b", KnowledgeBaseID: "kb-1", Content: "doc b", IsEnabled: true},
	}}
	service := &graphScopeKnowledgeService{scopeKnowledgeService: scopeKnowledgeService{
		tags: map[string][]*types.KnowledgeTag{
			"doc-a": {testKnowledgeTag("tag-a")},
			"doc-b": {testKnowledgeTag("tag-b")},
		},
	}}
	for _, tt := range []struct {
		name      string
		target    *types.SearchTarget
		chunks    []string
		relations []string
	}{
		{
			"whole KB", &types.SearchTarget{Type: types.SearchTargetTypeKnowledgeBase, KnowledgeBaseID: "kb-1"},
			[]string{"c-a", "c-b"},
			[]string{"HEADQUARTERED_IN", "HAS_BRANCH_IN"},
		},
		{"first document", &types.SearchTarget{
			Type: types.SearchTargetTypeKnowledge, KnowledgeBaseID: "kb-1",
			KnowledgeIDs: []string{"doc-a"},
		}, []string{"c-a"}, []string{"HEADQUARTERED_IN"}},
		{"second document", &types.SearchTarget{
			Type: types.SearchTargetTypeKnowledge, KnowledgeBaseID: "kb-1",
			KnowledgeIDs: []string{"doc-b"},
		}, []string{"c-b"}, []string{"HAS_BRANCH_IN"}},
		{"tag scope", &types.SearchTarget{
			Type: types.SearchTargetTypeKnowledgeBase, KnowledgeBaseID: "kb-1",
			TagIDs: []string{"tag-b"},
		}, []string{"c-b"}, []string{"HAS_BRANCH_IN"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			tool := NewQueryKnowledgeGraphTool(&stubKnowledgeBaseService{
				kb: &types.KnowledgeBase{ID: "kb-1", ExtractConfig: &types.ExtractConfig{
					Enabled: true, Nodes: []*types.GraphNode{{Name: "company"}},
				}},
			}, types.SearchTargets{tt.target}).WithGraph(&stubGraphRepo{graph: graph}, chunks).
				WithKnowledgeScope(service)
			args, err := json.Marshal(QueryKnowledgeGraphInput{KnowledgeBaseIDs: []string{"kb-1"}, Query: "Shanghai"})
			require.NoError(t, err)
			result, err := tool.Execute(context.Background(), args)
			require.NoError(t, err)
			require.True(t, result.Success)
			rows := result.Data["results"].([]map[string]interface{})
			var ids []string
			for _, row := range rows {
				ids = append(ids, row["chunk_id"].(string))
			}
			assert.ElementsMatch(t, tt.chunks, ids)
			var relationTypes []string
			for _, relation := range result.Data["relations"].([]map[string]interface{}) {
				assert.Equal(t, "Acme", relation["source"])
				assert.Equal(t, "Shanghai", relation["target"])
				relationTypes = append(relationTypes, relation["type"].(string))
			}
			assert.ElementsMatch(t, tt.relations, relationTypes,
				"each relation must be supported by its own endpoint instances")
		})
	}
}

func TestRelationsBackedByRejectsMissingOrForeignEndpointIdentities(t *testing.T) {
	graph := &types.GraphData{
		Node: []*types.GraphNode{
			{Name: "Acme", ID: "acme-a", Chunks: []string{"c-a"}},
			{Name: "Shanghai", ID: "city-a", Chunks: []string{"c-a"}},
			{Name: "Acme", ID: "acme-b", Chunks: []string{"c-b"}},
			{Name: "Shanghai", ID: "city-b", Chunks: []string{"c-b"}},
		},
		Relation: []*types.GraphRelation{
			{Node1: "Acme", Node2: "Shanghai", SourceID: "acme-a", TargetID: "city-a"},
			{Node1: "Acme", Node2: "Shanghai", SourceID: "acme-b", TargetID: "city-b"},
			{Node1: "Acme", Node2: "Shanghai", SourceID: "acme-a", TargetID: "city-b"},
			{Node1: "Acme", Node2: "Shanghai"},
			nil,
		},
	}
	got := relationsBackedBy(graph, []*types.SearchResult{nil, {ID: "c-a"}})
	require.Len(t, got, 1)
	assert.Same(t, graph.Relation[0], got[0])
}

func TestQueryKnowledgeGraphWikiFusion(t *testing.T) {
	repo, chunks, docs, bases := fusionTools()
	docs.documents["other"] = &types.Knowledge{ID: "other", TenantID: 1, KnowledgeBaseID: "kb-1", EnableStatus: "enabled"}
	repo.graph.Node = append(repo.graph.Node, &types.GraphNode{ID: "unchecked", Chunks: []string{"missing"}})
	valid := types.GraphWikiPageLink{
		PageID: "p", Version: 1, Content: "Wiki content", TenantID: 1, KnowledgeBaseID: "kb-1", Status: "published",
		Slug: "acme", Title: "Acme", PageType: "entity", Summary: "verified", SourceRefs: types.StringArray{"doc|secret provenance"},
	}
	draft, foreign, index, unrelated := valid, valid, valid, valid
	draft.Status, draft.Title = "draft", "hidden draft"
	foreign.TenantID, foreign.Title = 2, "hidden foreign"
	index.Slug, index.Title = "index", "hidden index"
	unrelated.SourceRefs, unrelated.Title = types.StringArray{"other"}, "hidden unrelated"
	repo.pages = []types.GraphWikiPageLink{draft, foreign, index, unrelated, valid}
	for _, tc := range graphEvidenceScopes()[1:3] {
		t.Run(tc.name, func(t *testing.T) {
			tool := NewQueryKnowledgeGraphTool(bases, tc.targets).WithGraph(repo, chunks).WithKnowledgeScope(docs)
			check := func(want bool) {
				t.Helper()
				repo.uids = nil
				result, err := tool.Execute(t.Context(), json.RawMessage(`{"knowledge_base_ids":["kb-1"],"query":"Acme"}`))
				require.NoError(t, err)
				require.True(t, result.Success)
				require.NotContains(t, result.Output, "hidden")
				require.NotContains(t, result.Output, "secret provenance")
				if want {
					require.ElementsMatch(t, []string{"acme-doc", "city-doc"}, repo.uids)
					require.True(t, repo.scope.Restricted)
					require.Contains(t, result.Output, "=== Linked Wiki Pages ===")
					require.Contains(t, result.Output, "[[acme|Acme]] (entity) — verified")
					require.Len(t, result.Data["linked_wiki_pages"], 1)
				} else {
					require.Empty(t, repo.uids)
					require.NotContains(t, result.Data, "linked_wiki_pages")
					require.NotContains(t, result.Output, "Linked Wiki Pages")
				}
			}
			check(false)
			tool.WithWikiScope(NewWikiScopesFromSearchTargets(tc.targets, []string{"kb-1"}))
			check(true)
			bases.kb.IndexingStrategy.WikiEnabled = false
			check(false)
			bases.kb.IndexingStrategy.WikiEnabled = true
			chunks.chunks["chunk"].IsEnabled = false
			check(false)
			chunks.chunks["chunk"].IsEnabled = true
		})
	}
}
