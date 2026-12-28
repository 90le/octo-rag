package chatpipeline

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/Tencent/WeKnora/internal/types"
)

func TestSearchParallelPreservesGraphTriples(t *testing.T) {
	graph := &types.GraphData{
		Node:     []*types.GraphNode{{Name: "source", Chunks: []string{"evidence"}}, {Name: "target", Chunks: []string{"evidence"}}},
		Relation: []*types.GraphRelation{{Node1: "source", Node2: "target", Type: "links"}},
	}
	plugin := &PluginSearchParallel{
		searchPlugin: &PluginSearch{knowledgeBaseService: &degradingSearchKnowledgeBaseService{
			embedErr: errors.New("offline"), searchResult: []*types.SearchResult{{ID: "keyword", Content: "keyword result", KnowledgeID: "doc"}},
		}},
		searchEntityPlugin: &PluginSearchEntity{
			graphRepo: &entityGraphRepo{graph: graph},
			chunkRepo: &expandChunkRepo{chunks: map[string]*types.Chunk{"evidence": entityChunk("evidence", 1, "kb-1", "doc")}},
			knowledgeRepo: &entityKnowledgeRepo{knowledge: map[string]*types.Knowledge{
				"doc": {ID: "doc", KnowledgeBaseID: "kb-1", EnableStatus: "enabled"},
			}},
		},
	}
	cm := &types.ChatManage{
		PipelineRequest: types.PipelineRequest{SearchTargets: types.SearchTargets{
			{Type: types.SearchTargetTypeKnowledgeBase, KnowledgeBaseID: "kb-1"},
		}, EmbeddingTopK: 10},
		PipelineState: types.PipelineState{RewriteQuery: "source", Entity: []string{"source"}, EntityKBIDs: []string{"kb-1"}},
	}
	ctx := context.WithValue(context.Background(), types.TenantIDContextKey, uint64(1))
	require.Nil(t, plugin.OnEvent(ctx, types.CHUNK_SEARCH, cm, func() *PluginError { return nil }))
	require.Len(t, cm.SearchResult, 2)
	require.Equal(t, graph, cm.GraphResult)
}
