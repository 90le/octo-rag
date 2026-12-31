package service

import (
	"context"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/Tencent/WeKnora/internal/models/rerank"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/stretchr/testify/require"
)

func TestGroupByRequestIDKeepsSessionsApart(t *testing.T) {
	items := []*types.MessageSearchResultItem{
		{MessageWithSession: types.MessageWithSession{Message: types.Message{
			ID: "p-u", SessionID: "parent", RequestID: "req", Role: "user", Content: "q-parent",
		}}},
		{MessageWithSession: types.MessageWithSession{Message: types.Message{
			ID: "f-u", SessionID: "fork", RequestID: "req", Role: "user", Content: "q-fork",
		}}},
	}

	got := groupByRequestID(items)

	require.Len(t, got, 2)
	bySession := map[string]string{}
	for _, g := range got {
		bySession[g.SessionID] = g.QueryContent
	}
	require.Equal(t, "q-parent", bySession["parent"])
	require.Equal(t, "q-fork", bySession["fork"])
}

type partnerLookupRepo struct {
	interfaces.MessageRepository
	calls []partnerLookupCall
}

type partnerLookupCall struct {
	sessionID  string
	requestIDs []string
}

func (r *partnerLookupRepo) GetMessagesByRequestIDs(
	_ context.Context, sessionID string, requestIDs []string,
) ([]*types.MessageWithSession, error) {
	copied := append([]string(nil), requestIDs...)
	r.calls = append(r.calls, partnerLookupCall{sessionID: sessionID, requestIDs: copied})
	return nil, nil
}

func TestFetchPartnerMessagesQueriesEachSessionSeparately(t *testing.T) {
	repo := &partnerLookupRepo{}
	svc := &messageService{messageRepo: repo}
	items := []*types.MessageSearchResultItem{
		{MessageWithSession: types.MessageWithSession{Message: types.Message{
			ID: "p-u", SessionID: "parent", RequestID: "req", Role: "user",
		}}},
		{MessageWithSession: types.MessageWithSession{Message: types.Message{
			ID: "f-u", SessionID: "fork", RequestID: "req", Role: "user",
		}}},
	}

	got := svc.fetchPartnerMessages(context.Background(), items)

	require.Equal(t, items, got)
	require.Len(t, repo.calls, 2)
	bySession := map[string][]string{}
	for _, call := range repo.calls {
		bySession[call.sessionID] = call.requestIDs
	}
	require.Equal(t, []string{"req"}, bySession["parent"])
	require.Equal(t, []string{"req"}, bySession["fork"])
}

type stubRerankModelService struct {
	interfaces.ModelService
	reranker rerank.Reranker
}

func (s *stubRerankModelService) GetRerankModel(_ context.Context, _ string) (rerank.Reranker, error) {
	return s.reranker, nil
}

type capturingReranker struct {
	received []string
}

func (r *capturingReranker) Rerank(_ context.Context, _ string, documents []string) ([]rerank.RankResult, error) {
	r.received = append([]string(nil), documents...)
	out := make([]rerank.RankResult, len(documents))
	for i := range documents {
		out[i] = rerank.RankResult{Index: i, RelevanceScore: 0.9 - float64(i)*0.1}
	}
	return out, nil
}

func (r *capturingReranker) GetModelName() string { return "test-rerank" }
func (r *capturingReranker) GetModelID() string   { return "rerank-1" }

func TestRerankResultsTruncatesLongDocumentsWithoutMutatingContent(t *testing.T) {
	// 6500 multi-byte Chinese runes (> 4000 rune rerank cap and > 4096 provider limit).
	longContent := strings.Repeat("业问知识库检索测试内容", 650)
	require.Greater(t, utf8.RuneCountInString(longContent), 6000)
	shortContent := "短文本内容"

	origLong := &types.SearchResult{
		ID: "c1", KnowledgeID: "k1", KnowledgeBaseID: "kb1",
		Content: longContent, Score: 0.5,
	}
	origShort := &types.SearchResult{
		ID: "c2", KnowledgeID: "k2", KnowledgeBaseID: "kb1",
		Content: shortContent, Score: 0.4,
	}

	rr := &capturingReranker{}
	svc := &messageService{modelService: &stubRerankModelService{reranker: rr}}
	rc := &types.RetrievalConfig{
		RerankModelID:   "rerank-1",
		RerankThreshold: 0.1,
		RerankTopK:      5,
	}

	got := svc.rerankResults(context.Background(), rc, "检索测试", []*types.SearchResult{origLong, origShort})
	require.Len(t, got, 2)
	require.Len(t, rr.received, 2)

	// Sent document was safely truncated to <= 4000 valid UTF-8 runes.
	require.Equal(t, maxRerankDocumentRunes, utf8.RuneCountInString(rr.received[0]))
	require.True(t, utf8.ValidString(rr.received[0]))
	require.Equal(t, shortContent, rr.received[1])

	// Original SearchResult.Content and returned SearchResult.Content remain intact (unmutated).
	require.Equal(t, longContent, origLong.Content)
	require.Equal(t, longContent, got[0].Content)
	require.Equal(t, shortContent, got[1].Content)
}
