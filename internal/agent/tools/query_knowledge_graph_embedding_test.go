package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/application/access"
	"github.com/Tencent/WeKnora/internal/application/repository"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

type graphEmbeddingProbe struct {
	interfaces.KnowledgeBaseService
	mu       sync.Mutex
	loaded   []string
	resolved [][]string
	embedded []string
	searched map[string][]types.SearchParams
}

func (p *graphEmbeddingProbe) GetKnowledgeBaseByIDOnly(_ context.Context, id string) (*types.KnowledgeBase, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.loaded = append(p.loaded, id)
	return &types.KnowledgeBase{
		ID: id, EmbeddingModelID: "binding-" + id,
		IndexingStrategy: types.IndexingStrategy{
			VectorEnabled: id != "keyword", KeywordEnabled: id == "keyword" || id == "hybrid",
		},
		ExtractConfig: &types.ExtractConfig{Nodes: []*types.GraphNode{{Name: "Acme"}}},
	}, nil
}

func (p *graphEmbeddingProbe) ResolveEmbeddingModelKeys(
	_ context.Context, kbs []*types.KnowledgeBase,
) map[string]string {
	var ids []string
	keys := make(map[string]string)
	for _, kb := range kbs {
		ids = append(ids, kb.ID)
		switch kb.ID {
		case "unknown1", "unknown2":
			keys[kb.ID] = ""
		case "d", "e":
			keys[kb.ID] = "second"
		default:
			keys[kb.ID] = "first"
		}
	}
	p.resolved = append(p.resolved, ids)
	return keys
}

func (p *graphEmbeddingProbe) GetQueryEmbedding(_ context.Context, id, query string) ([]float32, error) {
	p.mu.Lock()
	p.embedded = append(p.embedded, id+":"+query)
	p.mu.Unlock()
	switch id {
	case "denied":
		return nil, access.ErrForbidden
	case "deleted":
		return nil, repository.ErrKnowledgeBaseNotFound
	case "missing":
		return nil, fmt.Errorf("reload KB: %w", gorm.ErrRecordNotFound)
	case "broken":
		return nil, errors.New("embedding unavailable")
	case "panic":
		panic("embedding panic")
	case "d", "e":
		return []float32{2, 3}, nil
	}
	return []float32{1}, nil
}

func (p *graphEmbeddingProbe) HybridSearch(
	_ context.Context, id string, params types.SearchParams,
) ([]*types.SearchResult, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.searched[id] = append(p.searched[id], params)
	return []*types.SearchResult{{
		ID: "hit-" + id, KnowledgeID: "doc-" + id, Content: "healthy result " + id, Score: 0.9,
	}}, nil
}

func TestQueryKnowledgeGraphSharedEmbedding(t *testing.T) {
	first, second := []float32{1}, []float32{2, 3}
	for _, tc := range []struct {
		name                    string
		ids, resolved, embedded []string
		vectors                 map[string][]float32
		warning                 string
	}{
		{
			"single vector KB",
			[]string{"a"},
			nil,
			[]string{"a:Acme"},
			map[string][]float32{"a": first},
			"",
		},
		{
			"same model",
			[]string{"b", "a", "b", "c"},
			[]string{"b", "a", "c"},
			[]string{"b:Acme"},
			map[string][]float32{"a": first, "b": first, "c": first},
			"",
		},
		{
			"two models",
			[]string{"a", "e", "b", "d"},
			[]string{"a", "e", "b", "d"},
			[]string{"a:Acme", "e:Acme"},
			map[string][]float32{"a": first, "b": first, "d": second, "e": second},
			"",
		},
		{
			"denied representative",
			[]string{"denied", "a"},
			[]string{"denied", "a"},
			[]string{"denied:Acme", "a:Acme"},
			map[string][]float32{"a": first},
			"KB denied: text search failed: " + access.ErrForbidden.Error(),
		},
		{
			"deleted representative",
			[]string{"deleted", "a", "b"},
			[]string{"deleted", "a", "b"},
			[]string{"deleted:Acme", "a:Acme"},
			map[string][]float32{"a": first, "b": first},
			"KB deleted: text search failed: " + repository.ErrKnowledgeBaseNotFound.Error(),
		},
		{
			"wrapped record not found",
			[]string{"missing", "a"},
			[]string{"missing", "a"},
			[]string{"missing:Acme", "a:Acme"},
			map[string][]float32{"a": first},
			"KB missing: text search failed: reload KB: " + gorm.ErrRecordNotFound.Error(),
		},
		{
			"provider error",
			[]string{"broken", "b", "hybrid"},
			[]string{"broken", "b", "hybrid"},
			[]string{"broken:Acme"},
			map[string][]float32{"hybrid": nil},
			"text search vector match failed: embedding unavailable",
		},
		{
			"panic",
			[]string{"panic", "a", "d"},
			[]string{"panic", "a", "d"},
			[]string{"panic:Acme", "d:Acme"},
			map[string][]float32{"d": second},
			errGraphQueryPanicked.Error(),
		},
		{
			"unresolved and keyword",
			[]string{"keyword", "unknown1", "unknown2"},
			[]string{"unknown1", "unknown2"},
			nil,
			map[string][]float32{"keyword": nil, "unknown1": nil, "unknown2": nil},
			"",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := &graphEmbeddingProbe{searched: make(map[string][]types.SearchParams)}
			args, err := json.Marshal(QueryKnowledgeGraphInput{KnowledgeBaseIDs: tc.ids, Query: " Acme "})
			require.NoError(t, err)
			var result *types.ToolResult
			done := make(chan struct{})
			go func() {
				defer close(done)
				result, err = NewQueryKnowledgeGraphTool(p).Execute(t.Context(), args)
			}()
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				t.Fatal("graph workers blocked waiting for embedding")
			}
			require.NoError(t, err)
			require.True(t, result.Success)
			if tc.resolved == nil {
				require.Empty(t, p.resolved)
			} else {
				require.Equal(t, [][]string{tc.resolved}, p.resolved)
			}
			require.ElementsMatch(t, tc.embedded, p.embedded)
			require.Len(t, p.searched, len(tc.vectors))
			for id, vec := range tc.vectors {
				require.Len(t, p.searched[id], 1, id)
				params := p.searched[id][0]
				require.Equal(t, vec, params.QueryEmbedding, id)
				require.Equal(t, id == "hybrid", params.DisableVectorMatch, id)
				require.Contains(t, result.Output, "healthy result "+id)
			}
			if tc.warning != "" {
				require.Contains(t, result.Output, tc.warning)
			}
		})
	}
}

func TestQueryKnowledgeGraphScopeBeforeEmbedding(t *testing.T) {
	for _, im := range []bool{false, true} {
		p := &graphEmbeddingProbe{}
		ctx := t.Context()
		tool := NewQueryKnowledgeGraphTool(p, types.SearchTargets{{
			Type: types.SearchTargetTypeKnowledgeBase, KnowledgeBaseID: "a",
		}})
		if im {
			ctx = types.WithIMKnowledgeScope(ctx, []string{"a"})
			tool = NewQueryKnowledgeGraphTool(p)
		}
		result, err := tool.Execute(ctx, []byte(`{"knowledge_base_ids":["a","b"],"query":"Acme"}`))
		require.Error(t, err)
		require.False(t, result.Success)
		require.Empty(t, p.loaded)
		require.Empty(t, p.resolved)
		require.Empty(t, p.embedded)
	}
}

// Each operation waits for the other to start. Serial execution cannot pass.
type overlappingGraphQuery struct {
	*graphEmbeddingProbe
	interfaces.RetrieveGraphRepository
	graphStarted, embeddingStarted chan struct{}
}

func (p *overlappingGraphQuery) SearchNode(
	ctx context.Context, _ types.NameSpace, _ []string,
) (*types.GraphData, error) {
	close(p.graphStarted)
	select {
	case <-p.embeddingStarted:
		return nil, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (p *overlappingGraphQuery) GetQueryEmbedding(ctx context.Context, id, query string) ([]float32, error) {
	close(p.embeddingStarted)
	select {
	case <-p.graphStarted:
		return p.graphEmbeddingProbe.GetQueryEmbedding(ctx, id, query)
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func TestQueryKnowledgeGraphOverlapsEmbedding(t *testing.T) {
	p := &overlappingGraphQuery{
		graphEmbeddingProbe: &graphEmbeddingProbe{searched: make(map[string][]types.SearchParams)},
		graphStarted:        make(chan struct{}), embeddingStarted: make(chan struct{}),
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	tool := NewQueryKnowledgeGraphTool(p).WithGraph(p, nil)
	result, err := tool.Execute(ctx, []byte(`{"knowledge_base_ids":["a"],"query":"Acme"}`))
	require.NoError(t, err)
	require.NoError(t, ctx.Err())
	require.True(t, result.Success)
	require.Empty(t, p.resolved)
	require.Equal(t, []string{"a:Acme"}, p.embedded)
}
