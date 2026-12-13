package service

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/Tencent/WeKnora/internal/agent/collaboration"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
)

// Reuse the same stored pointers to catch accidental redaction in place.
type collaborationHistoryRepo struct {
	interfaces.MessageRepository
	rows []*types.Message
}

func (r *collaborationHistoryRepo) GetMessage(context.Context, string, string) (*types.Message, error) {
	return r.rows[0], nil
}

func (r *collaborationHistoryRepo) GetMessagesBySession(context.Context, string, int, int) ([]*types.Message, error) {
	return r.rows, nil
}

func (r *collaborationHistoryRepo) GetRecentMessagesBySession(context.Context, string, int) ([]*types.Message, error) {
	return r.rows, nil
}

func (r *collaborationHistoryRepo) GetRecentUserMessages(context.Context, string, int) ([]*types.Message, error) {
	return r.rows, nil
}

func (r *collaborationHistoryRepo) GetMessagesBySessionBeforeTime(
	context.Context, string, time.Time, int,
) ([]*types.Message, error) {
	return r.rows, nil
}

func TestCollaborationHistoryProtectsChildUsageAndPreservesWorkerAccounting(t *testing.T) {
	w, ctx, scope, _ := webCollaborationFixture(t)
	child := &types.Session{Kind: types.SessionKindAgentDelegated, UserID: scope.UserID, TenantID: scope.TenantID}
	require.NoError(t, w.service.db.Create(child).Error)
	usage := &types.TokenUsage{PromptTokens: 8, CompletionTokens: 2, TotalTokens: 10}
	stored := &types.Message{ID: "answer", Content: "report", SessionID: child.ID, Usage: usage}
	repo := &collaborationHistoryRepo{rows: []*types.Message{stored}}
	s := &messageService{sessionRepo: w.sessions, messageRepo: repo}

	checkPage := func(rows []*types.Message, err error) {
		t.Helper()
		require.NoError(t, err)
		require.Len(t, rows, 1)
		data, err := json.Marshal(rows)
		require.NoError(t, err)
		require.Contains(t, string(data), "report")
		require.NotContains(t, string(data), `"usage"`)
		require.NotContains(t, string(data), "tokens")
		require.Same(t, stored, repo.rows[0])
		require.Same(t, usage, stored.Usage)
	}
	checkPage(s.GetRecentMessagesBySession(ctx, child.ID, 10))
	checkPage(s.GetMessagesBySession(ctx, child.ID, 1, 10))
	checkPage(s.GetMessagesBySessionBeforeTime(ctx, child.ID, time.Now(), 10))
	checkPage(s.GetRecentUserMessages(ctx, child.ID, 10))
	get := func(ctx context.Context, id string) *types.TokenUsage {
		t.Helper()
		m, err := s.GetMessage(ctx, id, stored.ID)
		require.NoError(t, err)
		return m.Usage
	}
	require.Nil(t, get(ctx, child.ID))
	worker := func(sessionID string) context.Context {
		return collaboration.WithBinding(ctx, &collaboration.Binding{
			Scope: scope, Child: &collaboration.Work{Scope: scope, Member: collaboration.Member{SessionID: sessionID}},
		})
	}
	require.Nil(t, get(worker("unrelated"), child.ID))
	require.Same(t, usage, get(worker(child.ID), child.ID))
	stored.SessionID = scope.SessionID
	require.Same(t, usage, get(ctx, scope.SessionID), "parent accounting is unchanged")
}
