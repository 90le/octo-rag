package agent

import (
	"context"
	"testing"

	"github.com/Tencent/WeKnora/internal/agent/collaboration"
	"github.com/Tencent/WeKnora/internal/models/api"
	"github.com/Tencent/WeKnora/internal/models/chat"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

type budgetStartFailure struct {
	*mockChat
	attempts int
}

func (m *budgetStartFailure) ChatStream(context.Context, []chat.Message, *chat.ChatOptions) (<-chan types.StreamResponse, error) {
	m.attempts++
	return nil, &api.HTTPError{StatusCode: 429}
}

func TestTeamModelBudgetRetryBeforeOutputOnly(t *testing.T) {
	m := &budgetStartFailure{mockChat: &mockChat{}}
	e := newTestEngine(t, m)
	original := e.config
	original.MaxIterations = -1
	budget := collaboration.NewModelBudget(3)
	e.SetModelBudget(budget, false)
	require.Equal(t, -1, original.MaxIterations)
	require.Equal(t, collaboration.MaxTeamModelCalls, e.config.MaxIterations)
	_, _, err := e.startModelStream(t.Context(), nil, nil)
	require.Error(t, err)
	require.Equal(t, 2, m.attempts)
	_, err = budget.Reserve("worker", false)
	require.ErrorIs(t, err, collaboration.ErrModelBudget)
	require.True(t, retryableModelStart(&api.HTTPError{StatusCode: 503}))
	require.True(t, retryableModelStart(context.DeadlineExceeded))
	require.False(t, retryableModelStart(&api.HTTPError{StatusCode: 403, Body: "timeout 503"}))
	require.False(t, retryableModelStart(context.Canceled))
}

func TestTeamModelBudgetStopsOnPartialStream(t *testing.T) {
	m := &mockChat{responses: []mockResponse{{chunks: []types.StreamResponse{
		{ResponseType: types.ResponseTypeAnswer, Content: "partial"},
		{ResponseType: types.ResponseTypeError, Content: "upstream 503", Done: true},
	}}}}
	e := newTestEngine(t, m)
	e.SetModelBudget(collaboration.NewModelBudget(6), false)
	msgs := emptyMessages()
	_, err := e.callLLMWithRetry(t.Context(), &msgs, emptyTools(), &types.AgentState{}, "q", 0, "s", false)
	require.Error(t, err)
	require.Equal(t, 1, e.modelCalls)
}

func TestSingleAttemptRejectsProtocolRetry(t *testing.T) {
	m := &mockChat{responses: []mockResponse{artifactResponse(), artifactResponse()}}
	e := newTestEngine(t, m)
	msgs := emptyMessages()
	_, err := e.callLLMWithRetry(t.Context(), &msgs, emptyTools(), &types.AgentState{}, "q", 0, "s", true)
	require.Error(t, err)
	require.Equal(t, 1, m.callCount)
}

func TestTeamModelBudgetPinnedAlternateOnlyBeforeFirstStream(t *testing.T) {
	m := &budgetStartFailure{mockChat: &mockChat{}}
	alt := &mockChat{responses: []mockResponse{{chunks: []types.StreamResponse{{Done: true}}}}}
	e := newTestEngine(t, m)
	e.SetModelBudget(collaboration.NewModelBudget(5), false)
	e.SetTeamFallbacks([]TeamFallback{func(context.Context) (chat.Chat, error) { return alt, nil }})
	ch, call, err := e.startModelStream(t.Context(), nil, nil)
	require.NoError(t, err)
	for item := range ch {
		require.True(t, item.Done)
	}
	require.Equal(t, 3, call)
	require.Equal(t, 2, m.attempts)
	require.Equal(t, 1, alt.callCount)
	require.Same(t, alt, e.chatModel)
}

func TestOptionalSoloEntryRetainsRecoveryAndChargesEachAttempt(t *testing.T) {
	model := &mockChat{responses: []mockResponse{artifactResponse(), {chunks: []types.StreamResponse{
		{ResponseType: types.ResponseTypeAnswer, Content: "ok", Done: true, FinishReason: "stop"},
	}}}}
	engine := newTestEngine(t, model)
	engine.config.MaxIterations = 32
	budget := collaboration.NewModelBudget(2)
	budget.DeferTeamRetries()
	engine.SetCollaboration(&collaboration.Binding{ModelBudget: budget})
	require.Equal(t, 32, engine.config.MaxIterations)
	msgs := emptyMessages()
	answer, err := engine.callLLMWithRetry(t.Context(), &msgs, emptyTools(), &types.AgentState{}, "q", 0, "s", false)
	require.NoError(t, err)
	require.Equal(t, "ok", answer.Content)
	require.Equal(t, 2, model.callCount)
	_, err = budget.Reserve("entry", true)
	require.ErrorIs(t, err, collaboration.ErrModelBudget)
}
