package chatpipeline

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
)

type scopedEntityGraph struct {
	interfaces.RetrieveGraphRepository
	graph     *types.GraphData
	scope     types.GraphSearchScope
	namespace types.NameSpace
}

func (r *scopedEntityGraph) SearchNode(ctx context.Context, ns types.NameSpace, _ []string) (*types.GraphData, error) {
	r.scope, _ = types.GraphSearchScopeFromContext(ctx)
	r.namespace = ns
	return r.graph, nil
}

type failedEntityChunks struct{ interfaces.ChunkRepository }

func (failedEntityChunks) ListChunksByIDOnly(context.Context, []string) ([]*types.Chunk, error) {
	return nil, errors.New("cannot read chunks")
}

type failedEntityKnowledge struct{ interfaces.KnowledgeRepository }

func (failedEntityKnowledge) GetKnowledgeBatchByIDOnly(context.Context, []string) ([]*types.Knowledge, error) {
	return nil, errors.New("cannot read documents")
}

func runParallelEntitySearch(t *testing.T, entity *PluginSearchEntity, target *types.SearchTarget) *types.ChatManage {
	t.Helper()
	plugin := &PluginSearchParallel{
		searchPlugin: &PluginSearch{knowledgeBaseService: &degradingSearchKnowledgeBaseService{
			embedErr: errors.New("offline"), searchResult: []*types.SearchResult{{ID: "keyword", Content: "keyword result", KnowledgeID: "doc"}},
		}},
		searchEntityPlugin: entity,
	}
	cm := &types.ChatManage{
		PipelineRequest: types.PipelineRequest{SearchTargets: types.SearchTargets{target}, EmbeddingTopK: 10},
		PipelineState: types.PipelineState{
			RewriteQuery: "source", Entity: []string{"source"}, EntityKBIDs: []string{"kb-1"},
			GraphResult: &types.GraphData{Node: []*types.GraphNode{{Name: "previous turn"}}},
		},
	}
	ctx := context.WithValue(t.Context(), types.TenantIDContextKey, uint64(1))
	require.Nil(t, plugin.OnEvent(ctx, types.CHUNK_SEARCH_PARALLEL, cm, func() *PluginError { return nil }))
	require.NotEmpty(t, cm.SearchResult)
	return cm
}

func TestSearchParallelFiltersUnverifiedEndpoints(t *testing.T) {
	chunks := map[string]*types.Chunk{}
	docs := map[string]*types.Knowledge{}
	for _, id := range []string{"source", "target", "out", "disabled", "draft", "unpublished", "withdrawn", "pending"} {
		chunks[id] = entityChunk(id, 1, "kb-1", id)
		chunks[id].TagID = "allowed"
		docs[id] = &types.Knowledge{ID: id, KnowledgeBaseID: "kb-1", TenantID: 1, EnableStatus: "enabled", ParseStatus: "completed"}
	}
	chunks["out"].TagID = "other"
	chunks["disabled"].IsEnabled = false
	chunks["pending"].IndexStatus = "pending"
	docs["draft"].Type = types.KnowledgeTypeManual
	docs["draft"].Metadata = types.JSON(`{"status":"draft"}`)
	docs["unpublished"].EnableStatus = "disabled"
	state := `{"state":"withdrawn"}`
	docs["withdrawn"].OctoLifecycle = &state
	g := &types.GraphData{
		Node: []*types.GraphNode{
			{ID: "s", Name: "source", Chunks: []string{"source", "out"}, Attributes: []string{"private"}},
			{ID: "t", Name: "target", Chunks: []string{"target"}},
		},
		Relation: []*types.GraphRelation{
			{Node1: "source", Node2: "target", SourceID: "s", TargetID: "t", Type: "valid"},
			{Node1: "target", Node2: "source", Type: "valid by name"},
		},
	}
	for _, id := range []string{"out", "disabled", "draft", "unpublished", "withdrawn", "pending", "missing"} {
		g.Node = append(g.Node, &types.GraphNode{ID: id, Name: id, Chunks: []string{id}})
		g.Relation = append(g.Relation,
			&types.GraphRelation{SourceID: "s", TargetID: id, Node1: "source", Node2: "target", Type: "must not fall back to name"},
			&types.GraphRelation{Node1: id, Node2: "target", Type: "hidden source"})
	}
	repo := &scopedEntityGraph{graph: g}
	plugin := &PluginSearchEntity{graphRepo: repo, chunkRepo: &expandChunkRepo{chunks: chunks}, knowledgeRepo: &entityKnowledgeRepo{knowledge: docs}}
	cm := runParallelEntitySearch(t, plugin, &types.SearchTarget{Type: types.SearchTargetTypeKnowledgeBase, KnowledgeBaseID: "kb-1", TagIDs: []string{"allowed"}})
	require.Equal(t, types.GraphSearchScope{Restricted: true, TagIDs: []string{"allowed"}}, repo.scope)
	require.NotNil(t, cm.GraphResult)
	require.Len(t, cm.GraphResult.Node, 2)
	require.Equal(t, []string{"source"}, cm.GraphResult.Node[0].Chunks)
	require.Empty(t, cm.GraphResult.Node[0].Attributes)
	require.Equal(t, g.Relation[:2], cm.GraphResult.Relation)
	require.Len(t, g.Node[0].Chunks, 2, "filtering must not modify the repository result")
	require.Len(t, cm.SearchResult, 3)
}

func TestSearchParallelDropsUnvalidatedGraphs(t *testing.T) {
	for _, test := range []string{"chunk read fails", "document read fails", "disabled", "outside document", "empty graph"} {
		t.Run(test, func(t *testing.T) {
			repo := &scopedEntityGraph{graph: &types.GraphData{Node: []*types.GraphNode{{Name: "source", Chunks: []string{"c"}}}}}
			c := entityChunk("c", 1, "kb-1", "doc")
			plugin := &PluginSearchEntity{
				graphRepo: repo, chunkRepo: &expandChunkRepo{chunks: map[string]*types.Chunk{"c": c}},
				knowledgeRepo: &entityKnowledgeRepo{knowledge: map[string]*types.Knowledge{"doc": {ID: "doc", KnowledgeBaseID: "kb-1", EnableStatus: "enabled"}}},
			}
			switch test {
			case "chunk read fails":
				plugin.chunkRepo = failedEntityChunks{}
			case "document read fails":
				plugin.knowledgeRepo = failedEntityKnowledge{}
			case "disabled":
				c.IsEnabled = false
			case "outside document":
				c.KnowledgeID = "another"
			case "empty graph":
				repo.graph = &types.GraphData{}
			}
			cm := runParallelEntitySearch(t, plugin, &types.SearchTarget{Type: types.SearchTargetTypeKnowledge, KnowledgeBaseID: "kb-1", KnowledgeIDs: []string{"doc"}})
			require.Equal(t, types.NameSpace{KnowledgeBase: "kb-1", Knowledge: "doc"}, repo.namespace)
			require.Equal(t, types.GraphSearchScope{Restricted: true, KnowledgeIDs: []string{"doc"}}, repo.scope)
			require.Nil(t, cm.GraphResult)
			require.Len(t, cm.SearchResult, 1)
		})
	}
}

func TestEntityScopeIntersectsDocumentAndTag(t *testing.T) {
	repo := &scopedEntityGraph{}
	plugin := &PluginSearchEntity{graphRepo: repo}
	runParallelEntitySearch(t, plugin, &types.SearchTarget{Type: types.SearchTargetTypeKnowledge, KnowledgeBaseID: "kb-1", KnowledgeIDs: []string{"doc"}, TagIDs: []string{"allowed"}})
	require.Equal(t, "doc", repo.namespace.Knowledge)
	require.Equal(t, types.GraphSearchScope{Restricted: true, TagIDs: []string{"allowed"}}, repo.scope)
}
