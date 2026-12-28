package service

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/hibiken/asynq"
	"github.com/stretchr/testify/require"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
)

type revisionChunkRepo struct {
	interfaces.ChunkRepository
	reads  int
	revise bool
}

func (r *revisionChunkRepo) GetChunkByID(context.Context, uint64, string) (*types.Chunk, error) {
	r.reads++
	c := &types.Chunk{ID: "c1", KnowledgeBaseID: "kb", KnowledgeID: "doc", Content: "Alpha", ContentRevision: 4}
	if r.revise && r.reads > 1 {
		c.ContentRevision++
		c.Content = "changed"
	}
	return c, nil
}

type revisionGraphRepo struct {
	interfaces.RetrieveGraphRepository
	writes int
}

func (r *revisionGraphRepo) AddGraph(_ context.Context, _ types.NameSpace, _ []*types.GraphData) error {
	r.writes++
	return nil
}

func TestChunkExtractRevisionChangedDuringModelCall(t *testing.T) {
	payload, err := json.Marshal(types.ExtractChunkPayload{TenantID: 1, ChunkID: "c1", ModelID: "model"})
	require.NoError(t, err)
	for _, tc := range []struct {
		name   string
		revise bool
		writes int
	}{{"unchanged", false, 1}, {"edited before second read", true, 0}} {
		t.Run(tc.name, func(t *testing.T) {
			chunks := &revisionChunkRepo{revise: tc.revise}
			graph := &revisionGraphRepo{}
			svc := &ChunkExtractService{
				template:          &types.PromptTemplateStructured{Description: "extract"},
				modelService:      &stubModelService{chatModel: graphReplyChat{resp: &types.ChatResponse{Content: `[{"entity":"Alpha"}]`, FinishReason: "stop"}}},
				knowledgeBaseRepo: graphKBRepo{kb: &types.KnowledgeBase{ID: "kb", ExtractConfig: &types.ExtractConfig{Enabled: true}}},
				chunkRepo:         chunks, graphEngine: graph,
			}
			require.NoError(t, svc.Handle(t.Context(), asynq.NewTask(types.TypeChunkExtract, payload)))
			require.Equal(t, 2, chunks.reads)
			require.Equal(t, tc.writes, graph.writes)
		})
	}
}
