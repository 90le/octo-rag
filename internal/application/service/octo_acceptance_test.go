//go:build cgo && sqlite_fts5

package service

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	chatpipeline "github.com/Tencent/WeKnora/internal/application/service/chat_pipeline"
	"github.com/Tencent/WeKnora/internal/config"
	"github.com/Tencent/WeKnora/internal/types"
)

// Replay the same question against the same physical index. Only the source
// review window changes. The second turn must not cite the stale index hit.
func TestOctoAcceptanceExpiry(t *testing.T) {
	kb := newReplayKnowledge(t)
	doc := kb.docs["G2"]
	require.NotNil(t, doc)
	now := time.Now().UTC()
	review := types.KnowledgeLifecycle{
		Revision: 1, State: "approved", Product: "demo", Owner: "owner", Version: "1",
		SourceRef: "geo", SubmittedBy: "author", ReviewedBy: "reviewer", ReviewedAt: now.Add(-time.Hour),
		ValidFrom: now.Add(-time.Hour), Fingerprint: types.KnowledgeFingerprint(doc),
	}
	const abstain = "当前授权资料不足，请补充信息。"
	ask := func(until time.Time) *types.ChatManage {
		t.Helper()
		review.ValidUntil = until
		raw, err := json.Marshal(review)
		require.NoError(t, err)
		lifecycle := string(raw)
		doc.OctoLifecycle = &lifecycle
		manager := chatpipeline.NewEventManager()
		cfg := &config.Config{Conversation: &config.ConversationConfig{}}
		models := &replayModels{match: "四周观察"}
		chatpipeline.NewPluginQueryUnderstand(manager, models, nil, nil, cfg, nil, nil)
		chatpipeline.NewPluginSearch(manager, kb, nil, nil, cfg, nil, nil, nil, nil, nil)
		chatpipeline.NewPluginRerank(manager, models, nil)
		chatpipeline.NewPluginMerge(manager, nil, nil)
		chatpipeline.NewPluginFilterTopK(manager)
		svc := sessionService{eventManager: manager}
		cm := &types.ChatManage{PipelineRequest: types.PipelineRequest{
			Query: "搜索优化试点周期多久？", EmbeddingTopK: 20, RerankModelID: "demo",
			RerankThreshold: 0.3, RerankTopK: 10,
			SearchTargets:    types.SearchTargets{{KnowledgeBaseID: "geo", Type: types.SearchTargetTypeKnowledgeBase}},
			FallbackStrategy: types.FallbackStrategyFixed, FallbackResponse: abstain,
		}, PipelineState: types.PipelineState{HistoryLoaded: true}}
		require.NoError(t, svc.KnowledgeQAByEvent(t.Context(), cm, []types.EventType{
			types.QUERY_UNDERSTAND, types.CHUNK_SEARCH, types.CHUNK_RERANK, types.CHUNK_MERGE, types.FILTER_TOP_K,
		}))
		require.Equal(t, cm.Query, kb.query)
		return cm
	}
	current := ask(now.Add(time.Hour))
	require.True(t, types.IsPublishedKnowledgeForAnswer(doc))
	require.Len(t, current.MergeResult, 1)
	require.Equal(t, doc.ID, current.MergeResult[0].ID)
	expired := ask(now.Add(-time.Minute))
	require.False(t, types.IsPublishedKnowledgeForAnswer(doc))
	for _, hit := range expired.SearchResult {
		require.NotEqual(t, doc.ID, hit.KnowledgeID)
	}
	require.Empty(t, expired.MergeResult)
	require.NotNil(t, expired.ChatResponse)
	require.Equal(t, abstain, expired.ChatResponse.Content)
}
