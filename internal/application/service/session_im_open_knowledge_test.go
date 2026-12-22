package service

import (
	"context"
	"testing"

	chatpipeline "github.com/Tencent/WeKnora/internal/application/service/chat_pipeline"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/stretchr/testify/require"
)

type openTextKnowledge struct{ interfaces.KnowledgeService }

func (*openTextKnowledge) GetKnowledgeBatch(context.Context, uint64, []string) ([]*types.Knowledge, error) {
	return []*types.Knowledge{{ID: "doc", TenantID: 7, KnowledgeBaseID: "open", Title: "approved", EnableStatus: "enabled"}}, nil
}

type openTextRepo struct{ interfaces.ChunkRepository }

func (*openTextRepo) ListChunksByID(context.Context, uint64, []string) ([]*types.Chunk, error) {
	return []*types.Chunk{{ID: "body", TenantID: 7, KnowledgeID: "doc", KnowledgeBaseID: "open", IsEnabled: true, ChunkType: types.ChunkTypeText, Content: "clean<image_ocr>secret</image_ocr>", ContentRevision: 2}}, nil
}

type openTextChunks struct{ interfaces.ChunkService }

func (*openTextChunks) GetRepository() interfaces.ChunkRepository { return &openTextRepo{} }

type openStageSpy struct {
	rerank, answer string
}

func (*openStageSpy) ActivationEvents() []types.EventType {
	return []types.EventType{types.CHUNK_SEARCH, types.CHUNK_RERANK, types.CHAT_COMPLETION_STREAM}
}

func (p *openStageSpy) OnEvent(_ context.Context, event types.EventType, cm *types.ChatManage, next func() *chatpipeline.PluginError) *chatpipeline.PluginError {
	switch event {
	case types.CHUNK_SEARCH:
		cm.SearchResult = []*types.SearchResult{
			{ID: "body", KnowledgeID: "doc", KnowledgeBaseID: "open", ChunkType: types.ChunkTypeText, Content: "clean<image_ocr>secret</image_ocr>", ContentRevision: 2, KnowledgeTitle: "secret"},
			{ID: "body", KnowledgeID: "doc", KnowledgeBaseID: "open", ChunkType: types.ChunkTypeText, Content: "secret", ContentRevision: 1},
		}
	case types.CHUNK_RERANK:
		for _, r := range cm.SearchResult {
			p.rerank += r.Content + r.KnowledgeTitle
		}
	case types.CHAT_COMPLETION_STREAM:
		p.answer = cm.RenderedContexts
	}
	return next()
}

func TestIMOpenKnowledgePipelineVerifiesBeforeRerank(t *testing.T) {
	ctx := types.WithIMOriginals(context.WithValue(t.Context(), types.TenantIDContextKey, uint64(7)), "release")
	ctx = types.WithIMKnowledgeScope(ctx, []string{"open"})
	for _, entry := range []types.EventType{types.CHUNK_SEARCH, types.CHUNK_SEARCH_PARALLEL} {
		t.Run(string(entry), func(t *testing.T) {
			manager := chatpipeline.NewEventManager()
			spy := &openStageSpy{}
			manager.Register(spy)
			chatpipeline.NewPluginMerge(manager, nil, nil)
			chatpipeline.NewPluginIntoChatMessage(manager, nil, nil)
			s := sessionService{eventManager: manager, knowledgeService: &openTextKnowledge{}, chunkService: &openTextChunks{}}
			cm := &types.ChatManage{}
			cm.Query = "question"
			cm.Intent = types.IntentKBSearch
			cm.SummaryConfig.ContextTemplate = "{{contexts}}"
			cm.ChatModelSupportsVision = true
			cm.ContextImages = []string{"secret"}
			cm.SearchTargets = types.SearchTargets{{Type: types.SearchTargetTypeKnowledgeBase, KnowledgeBaseID: "open", TenantID: 7}}
			for _, stage := range []types.EventType{entry, types.CHUNK_RERANK, types.CHUNK_MERGE} {
				require.Nil(t, s.triggerKnowledgeStage(ctx, stage, cm))
			}
			require.Equal(t, "cleanapproved", spy.rerank)
			require.Len(t, cm.MergeResult, 1)
			require.Equal(t, "clean", cm.MergeResult[0].Content)
			if entry == types.CHUNK_SEARCH_PARALLEL {
				require.Nil(t, s.triggerKnowledgeStage(ctx, types.INTO_CHAT_MESSAGE, cm))
				require.Nil(t, s.triggerKnowledgeStage(ctx, types.CHAT_COMPLETION_STREAM, cm))
				require.Contains(t, spy.answer, "clean")
				require.NotContains(t, spy.answer, "secret")
				require.Empty(t, cm.ContextImages)
			}
		})
	}
}
