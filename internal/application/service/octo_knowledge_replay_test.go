//go:build cgo && sqlite_fts5

package service

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/Tencent/WeKnora/internal/application/repository/retriever/sqlite"
	chatpipeline "github.com/Tencent/WeKnora/internal/application/service/chat_pipeline"
	"github.com/Tencent/WeKnora/internal/config"
	"github.com/Tencent/WeKnora/internal/database"
	"github.com/Tencent/WeKnora/internal/models/chat"
	"github.com/Tencent/WeKnora/internal/models/rerank"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
)

// Deterministic model responses keep this a pipeline contract test. SQLite,
// fusion, publication filtering, rewrite parsing, ranking, deduplication and
// the no-evidence fallback are the production implementations.
type replayKnowledge struct {
	interfaces.KnowledgeBaseService
	index                   interfaces.RetrieveEngineRepository
	docs                    map[string]*types.Knowledge
	chunks                  map[string]*types.Chunk
	query                   string
	vectorHits, keywordHits int
	fail                    error
}

func (s *replayKnowledge) GetKnowledgeBasesByIDsOnly(_ context.Context, ids []string) ([]*types.KnowledgeBase, error) {
	var rows []*types.KnowledgeBase
	for _, id := range ids {
		rows = append(rows, &types.KnowledgeBase{ID: id, Type: types.KnowledgeBaseTypeDocument, EmbeddingModelID: "test", IndexingStrategy: types.DefaultIndexingStrategy()})
	}
	return rows, nil
}

func (*replayKnowledge) ResolveEmbeddingModelKeys(context.Context, []*types.KnowledgeBase) map[string]string {
	return map[string]string{"geo": "demo", "media": "demo"}
}

func (*replayKnowledge) GetQueryEmbedding(context.Context, string, string) ([]float32, error) {
	return []float32{1, 0}, nil
}

func (s *replayKnowledge) HybridSearch(ctx context.Context, kbID string, p types.SearchParams) ([]*types.SearchResult, error) {
	if s.fail != nil {
		return nil, s.fail
	}
	ids := p.KnowledgeBaseIDs
	if len(ids) == 0 {
		ids = []string{kbID}
	}
	s.query = p.QueryText
	params := types.RetrieveParams{Query: p.QueryText, Embedding: p.QueryEmbedding, KnowledgeBaseIDs: ids, TopK: p.MatchCount}
	if p.DisableVectorMatch {
		params.RetrieverType = types.KeywordsRetrieverType
	}
	if p.DisableKeywordsMatch {
		params.RetrieverType = types.VectorRetrieverType
	}
	rows, err := s.index.Retrieve(ctx, params)
	if err != nil {
		return nil, err
	}
	vectors, keywords := classifyRetrievalResults(ctx, rows)
	s.vectorHits, s.keywordHits = len(flattenLists(vectors)), len(flattenLists(keywords))
	hits := fuseOrDeduplicate(ctx, vectors, keywords, nil)
	kb := &knowledgeBaseService{}
	return kb.assembleSearchResults(ctx, hits, s.chunks, s.docs, kb.buildChunkIndex(hits), true), nil
}

type replayModels struct {
	interfaces.ModelService
	rewrite string
	match   string
}
type replayChatBase = chat.Chat

type replayChat struct {
	replayChatBase
	response string
}

func (m *replayModels) GetChatModel(context.Context, string) (chat.Chat, error) {
	return &replayChat{response: m.rewrite}, nil
}

func (m *replayChat) Chat(context.Context, []chat.Message, *chat.ChatOptions) (*types.ChatResponse, error) {
	return &types.ChatResponse{Content: m.response}, nil
}

func (m *replayModels) GetRerankModel(context.Context, string) (rerank.Reranker, error) {
	return m, nil
}
func (*replayModels) GetModelID() string   { return "demo" }
func (*replayModels) GetModelName() string { return "demo" }
func (m *replayModels) Rerank(_ context.Context, _ string, docs []string) ([]rerank.RankResult, error) {
	results := make([]rerank.RankResult, len(docs))
	for i, doc := range docs {
		results[i] = rerank.RankResult{Index: i, RelevanceScore: 0.01}
		if m.match != "" && strings.Contains(doc, m.match) {
			results[i].RelevanceScore = 0.95
		}
	}
	return results, nil
}

func newReplayKnowledge(t *testing.T) *replayKnowledge {
	t.Helper()
	db, err := database.OpenSQLite(":memory:", nil)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, database.CloseDB(db)) })
	svc := &replayKnowledge{index: sqlite.NewSQLiteRetrieveEngineRepository(db), docs: map[string]*types.Knowledge{}, chunks: map[string]*types.Chunk{}}
	for _, kb := range []string{"geo", "media"} {
		raw, err := os.ReadFile("../../../tests/octo-agent-eval/fixtures/" + kb + ".md")
		require.NoError(t, err)
		for _, line := range strings.Split(strings.ReplaceAll(string(raw), "\r\n", "\n"), "\n") {
			cells := strings.Split(line, "|")
			if len(cells) < 5 {
				continue
			}
			id := strings.TrimSpace(cells[1])
			if len(id) != 2 || !strings.ContainsAny(id, "GM") {
				continue
			}
			svc.add(t, kb, id, line)
		}
	}
	require.Len(t, svc.docs, 9)
	// Two stale index entries are still enabled: only the database snapshot
	// knows that one row is a draft and the other has been taken down.
	svc.add(t, "geo", "draft", "基础评估 5 个工作日 草稿")
	doc := svc.docs["draft"]
	doc.Type = types.KnowledgeTypeManual
	require.NoError(t, doc.SetManualMetadata(types.NewManualKnowledgeMetadata("draft", types.ManualKnowledgeStatusDraft, 1)))
	svc.add(t, "geo", "offline", "基础评估 5 个工作日 下架")
	svc.docs["offline"].EnableStatus = "disabled"
	return svc
}

func (s *replayKnowledge) add(t *testing.T, kb, id, body string) {
	t.Helper()
	s.docs[id] = &types.Knowledge{ID: id, KnowledgeBaseID: kb, Type: "file", EnableStatus: "enabled", ParseStatus: types.ParseStatusCompleted}
	s.chunks[id] = &types.Chunk{ID: id, KnowledgeID: id, KnowledgeBaseID: kb, Content: body, ChunkType: types.ChunkTypeText, IsEnabled: true, IndexStatus: "ready"}
	info := &types.IndexInfo{SourceID: id, ChunkID: id, KnowledgeID: id, KnowledgeBaseID: kb, SourceType: types.ChunkSourceType, IsEnabled: true, Content: body}
	require.NoError(t, s.index.Save(t.Context(), info, map[string]any{"embedding": map[string][]float32{id: {1, 0}}}))
}

func TestOctoKnowledgeReplay(t *testing.T) {
	questions := map[string]string{}
	file, err := os.Open("../../../tests/octo-agent-eval/retrieval-cases.jsonl")
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, file.Close()) })
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		var row struct{ ID, Question string }
		require.NoError(t, json.Unmarshal(scanner.Bytes(), &row))
		questions[row.ID] = row.Question
	}
	require.NoError(t, scanner.Err())
	svc := newReplayKnowledge(t)
	const corrected = "基础评估"
	const rewrite = `{"rewrite_query":"基础评估","intent":"kb_search"}`
	const abstain = "当前授权资料不足，请补充信息。"
	outage := errors.New("synthetic retrieval failure")
	for _, tc := range []struct {
		name, id, kb, rewrite, match, want       string
		keywordsOnly, vectorOnly, unranked, fail bool
	}{
		{name: "original", id: "typo", kb: "geo", unranked: true},
		{name: "rewrite_unranked", id: "typo", kb: "geo", rewrite: rewrite, unranked: true},
		{name: "original_ranked", id: "typo", kb: "geo", match: "5 个工作日", want: "G1"},
		{name: "rewrite_and_rank", id: "typo", kb: "geo", rewrite: rewrite, match: "5 个工作日", want: "G1"},
		{name: "keywords", id: "typo", kb: "geo", rewrite: rewrite, match: "5 个工作日", want: "G1", keywordsOnly: true},
		{name: "vector", id: "typo", kb: "geo", rewrite: rewrite, match: "5 个工作日", want: "G1", vectorOnly: true},
		{name: "invalid_rewrite", id: "typo", kb: "geo", rewrite: "invalid", match: "5 个工作日", want: "G1"},
		{name: "granted", id: "authorized", kb: "geo", match: "四周观察", want: "G2"},
		{name: "restricted", id: "blocked", kb: "media", match: "四周观察"},
		{name: "absent", id: "absent", kb: "geo"},
		{name: "outage", id: "absent", kb: "geo", fail: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			query := questions[tc.id]
			require.NotEmpty(t, query)
			kb := *svc
			if tc.fail {
				kb.fail = outage
			}
			models := &replayModels{rewrite: tc.rewrite, match: tc.match}
			manager := chatpipeline.NewEventManager()
			cfg := &config.Config{Conversation: &config.ConversationConfig{RewritePromptUser: "{{query}}"}}
			chatpipeline.NewPluginQueryUnderstand(manager, models, nil, nil, cfg, nil, nil)
			chatpipeline.NewPluginSearch(manager, &kb, nil, nil, cfg, nil, nil, nil, nil, nil)
			chatpipeline.NewPluginRerank(manager, models, nil)
			chatpipeline.NewPluginMerge(manager, nil, nil)
			chatpipeline.NewPluginFilterTopK(manager)
			service := sessionService{eventManager: manager}
			cm := &types.ChatManage{PipelineRequest: types.PipelineRequest{
				Query: query, EnableRewrite: tc.rewrite != "", EmbeddingTopK: 20, RerankModelID: "demo", RerankThreshold: 0.3, RerankTopK: 10,
				DisableVectorMatch: tc.keywordsOnly, DisableKeywordsMatch: tc.vectorOnly,
				SearchTargets:    types.SearchTargets{{KnowledgeBaseID: tc.kb, Type: types.SearchTargetTypeKnowledgeBase}},
				FallbackStrategy: types.FallbackStrategyFixed, FallbackResponse: abstain,
			}, PipelineState: types.PipelineState{HistoryLoaded: true}}
			if tc.unranked {
				cm.RerankModelID = ""
			}
			err := service.KnowledgeQAByEvent(t.Context(), cm, []types.EventType{
				types.QUERY_UNDERSTAND, types.CHUNK_SEARCH, types.CHUNK_RERANK, types.CHUNK_MERGE, types.FILTER_TOP_K,
			})
			if tc.fail {
				require.ErrorIs(t, err, outage)
				require.Nil(t, cm.ChatResponse)
				return
			}
			require.NoError(t, err)
			if tc.rewrite == rewrite {
				require.Equal(t, corrected, kb.query)
			} else {
				require.Equal(t, query, kb.query)
			}
			if tc.keywordsOnly {
				require.Zero(t, kb.vectorHits)
			} else {
				require.Positive(t, kb.vectorHits)
			}
			if tc.vectorOnly {
				require.Zero(t, kb.keywordHits)
			} else if tc.rewrite == rewrite {
				require.Positive(t, kb.keywordHits)
			}
			seen := map[string]bool{}
			for _, hit := range cm.SearchResult {
				require.Equal(t, tc.kb, hit.KnowledgeBaseID)
				require.NotContains(t, []string{"draft", "offline"}, hit.ID)
				require.False(t, seen[hit.ID], "duplicate retrieval result")
				seen[hit.ID] = true
			}
			require.NotNil(t, cm.RerankDiagnostics)
			if tc.unranked {
				require.Equal(t, types.RerankOutcomeNoModel, cm.RerankDiagnostics.Outcome)
				require.Greater(t, len(cm.MergeResult), 1)
			} else if tc.want == "" {
				require.Equal(t, types.RerankOutcomeAllBelowThreshold, cm.RerankDiagnostics.Outcome)
				require.Empty(t, cm.MergeResult)
				require.NotNil(t, cm.ChatResponse)
				require.Equal(t, abstain, cm.ChatResponse.Content)
			} else {
				require.Equal(t, types.RerankOutcomeOK, cm.RerankDiagnostics.Outcome)
				require.Len(t, cm.MergeResult, 1)
				require.Equal(t, tc.want, cm.MergeResult[0].ID)
				require.Nil(t, cm.ChatResponse)
			}
		})
	}
}
