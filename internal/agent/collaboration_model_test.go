package agent

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/agent/collaboration"
	"github.com/Tencent/WeKnora/internal/agent/compaction"
	agenttools "github.com/Tencent/WeKnora/internal/agent/tools"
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
	require.Equal(t, -1, e.config.MaxIterations)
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

func TestSetModelBudgetPreservesExplicitIterationPolicy(t *testing.T) {
	engine := newTestEngine(t, &mockChat{}, withMaxIterations(5))
	engine.SetModelBudget(collaboration.NewModelBudget(0), false)
	require.Equal(t, 5, engine.config.MaxIterations)
	require.Equal(t, 5, engine.teamIterationLimit())
}

func TestSingleMemberContinuesBeyondLegacyCallCaps(t *testing.T) {
	for _, iterations := range []int{17, 100} {
		t.Run(fmt.Sprintf("tool_rounds_%d", iterations), func(t *testing.T) {
			model := &mockChat{}
			tool := &progressEvidenceTool{
				countingTool: newCountingTool(agenttools.ToolSearchKnowledge),
				relevant:     true,
			}
			engine := newTestEngine(
				t, model,
				withMaxIterations(types.UnlimitedMaxIterations),
				withMaxContextTokens(128000),
				withMaxCompletionTokens(2048),
			)
			engine.toolRegistry = agenttools.NewToolRegistry()
			engine.toolRegistry.RegisterTool(tool)
			for i := range iterations {
				model.responses = append(model.responses,
					progressCall(i, tool.Name(), fmt.Sprintf(`{"query":"Automotive conversions %d"}`, i)))
			}
			model.responses = append(model.responses, mockResponse{chunks: []types.StreamResponse{{
				ResponseType: types.ResponseTypeAnswer,
				Content:      "completed after every round",
				Done:         true,
				FinishReason: "stop",
				Usage:        &types.TokenUsage{PromptTokens: 100, CompletionTokens: 10},
			}}})

			budget := collaboration.NewModelBudget(0)
			engine.SetModelBudget(budget, false)
			state, err := engine.executeLoop(
				t.Context(), &types.AgentState{}, "Automotive conversions",
				emptyMessages(), emptyTools(), "session", "message",
			)
			require.NoError(t, err)
			require.True(t, state.IsComplete)
			require.Equal(t, "completed after every round", state.FinalAnswer)
			require.Equal(t, iterations, tool.calls)
			require.Equal(t, iterations+1, model.callCount)
			require.Equal(t, iterations+1, engine.modelCalls)
			require.Equal(t, types.UnlimitedMaxIterations, engine.config.MaxIterations)

			// The unlimited budget still accepts and settles another provider start.
			id, err := budget.Reserve("probe", true)
			require.NoError(t, err)
			budget.Settle(id, &types.TokenUsage{PromptTokens: 3, CompletionTokens: 2})
		})
	}
}

func TestUnlimitedBudgetPreservesNoProgressGuard(t *testing.T) {
	model := &mockChat{}
	for i := range 8 {
		model.responses = append(model.responses, progressCall(i, "repeat", `{"key":"a"}`))
	}
	engine := newTestEngine(t, model, withMaxIterations(types.UnlimitedMaxIterations))
	tool := newCountingTool("repeat")
	engine.toolRegistry = agenttools.NewToolRegistry()
	engine.toolRegistry.RegisterTool(tool)
	engine.SetModelBudget(collaboration.NewModelBudget(0), false)

	state, err := engine.executeLoop(
		t.Context(), &types.AgentState{}, "collect the same evidence",
		emptyMessages(), emptyTools(), "session", "message",
	)
	require.ErrorIs(t, err, types.ErrAgentNoProgress)
	require.NotNil(t, state)
	require.False(t, state.IsComplete)
	require.Equal(t, 6, tool.calls)
	require.Len(t, model.calls, 8) // 7 tool calls + 1 failed tool-less wrap-up attempt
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

func TestSuccessfulOverflowResponseUsesOneBusinessRetry(t *testing.T) {
	first := mockResponse{chunks: []types.StreamResponse{{
		ResponseType: types.ResponseTypeAnswer, Content: "partial", Done: true, FinishReason: "length",
		Usage: &types.TokenUsage{PromptTokens: 8000, CompletionTokens: 1, TotalTokens: 8001},
	}}}
	second := mockResponse{chunks: []types.StreamResponse{{
		ResponseType: types.ResponseTypeAnswer, Content: "corrected", Done: true, FinishReason: "stop",
		Usage: &types.TokenUsage{PromptTokens: 4000, CompletionTokens: 8, TotalTokens: 4008},
	}}}
	model := &mockChat{responses: []mockResponse{first, second}}
	e := newTestEngine(t, model, withMaxContextTokens(64000), withMaxCompletionTokens(2048))
	state := &types.AgentState{}
	_, err := e.executeLoop(t.Context(), state, "test query", emptyMessages(), emptyTools(), "session", "message")
	require.NoError(t, err)
	require.Equal(t, "corrected", state.FinalAnswer)
	require.True(t, e.overflowRecovered)
	require.NotNil(t, state.StandaloneUsage)
	require.EqualValues(t, 2, state.StandaloneUsage.Business.Calls)
	require.EqualValues(t, 1, state.StandaloneUsage.Retry.Calls)
	require.EqualValues(t, 4008, state.StandaloneUsage.Retry.TotalTokens)
	require.EqualValues(t, 12009, state.StandaloneUsage.Total.TotalTokens)
}

func TestStandaloneModelUsageSeparatesSummaryAndBusinessRetry(t *testing.T) {
	summary := mockResponse{chunks: []types.StreamResponse{{Content: "summary", Done: true, Usage: &types.TokenUsage{PromptTokens: 11, CompletionTokens: 2}}}}
	business := mockResponse{chunks: []types.StreamResponse{{Content: "ok", ResponseType: types.ResponseTypeAnswer, Done: true, FinishReason: "stop", Usage: &types.TokenUsage{PromptTokens: 4, CompletionTokens: 1}}}}
	model := &mockChat{responses: []mockResponse{summary, artifactResponse(), business}}
	e := newTestEngine(t, model)
	stream, err := e.summaryModel().ChatStream(t.Context(), nil, nil)
	require.NoError(t, err)
	var received string
	for chunk := range stream {
		received += chunk.Content
	}
	require.Equal(t, "summary", received)
	messages := emptyMessages()
	_, err = e.callLLMWithRetry(t.Context(), &messages, emptyTools(), &types.AgentState{}, "q", 0, "s", false)
	require.NoError(t, err)
	u := e.StandaloneUsage()
	require.NotNil(t, u)
	require.EqualValues(t, 3, u.Total.Calls)
	require.EqualValues(t, 2, u.Business.Calls)
	require.EqualValues(t, 1, u.Summary.Calls)
	require.EqualValues(t, 13, u.Summary.TotalTokens)
	require.EqualValues(t, 1, u.Retry.Calls)
	require.EqualValues(t, 5, u.Retry.TotalTokens)
	require.Equal(t, u.Business.TotalTokens+u.Summary.TotalTokens, u.Total.TotalTokens)
	require.False(t, e.HasCollaboration())
}

func TestSummaryAndMainModelShareEveryProviderAttempt(t *testing.T) {
	for _, tc := range []struct {
		name      string
		limit     int
		stale     bool
		wantCalls int
	}{
		{"one_shared_slot", 1, false, 1},
		{"retry_and_split_prefix", 3, false, 3},
		{"lost_parent_lease", 4, true, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, base := engineCollaboration(t)
			ctx := t.Context()
			r.WebModelLimit = tc.limit
			p, err := r.AcquireParent(ctx, base.Scope)
			require.NoError(t, err)
			require.NoError(t, r.Configure(ctx, p.Scope, p.ParentOwner, nil))
			p.ModelBudget = p.WebModelBudget()
			summary := mockResponse{chunks: []types.StreamResponse{
				{Content: "summary", ResponseType: types.ResponseTypeAnswer, Done: true, FinishReason: "stop"},
				{Usage: &types.TokenUsage{PromptTokens: 9, CompletionTokens: 2}},
			}}
			model := &mockChat{responses: []mockResponse{
				{chunks: []types.StreamResponse{{ResponseType: types.ResponseTypeError, Content: "fixture failure"}}},
				summary, summary, summary,
			}}
			engine := newTestEngine(t, model, withMaxContextTokens(40000), withMaxCompletionTokens(4000))
			engine.SetCollaboration(p)
			if tc.stale {
				require.NoError(t, r.Store.Change(ctx, p.Scope, func(g *collaboration.Group) error {
					g.ParentLease = time.Now().Add(-time.Second)
					return nil
				}))
			}
			history := []chat.Message{{Role: "system", Content: "instructions"}, {Role: "user", Content: "previous question", TurnID: "previous"}, {Role: "assistant", Content: "previous answer", TurnID: "previous"}}
			messages := append(history, overflowMessages(false)[1:]...)
			result, err := engine.compactor.Compact(ctx, messages, compaction.ReasonThreshold)
			require.NoError(t, err)
			require.True(t, result.SplitTurn)
			require.Equal(t, tc.wantCalls, model.callCount)
			_, _, err = engine.startModelStream(ctx, nil, nil)
			if tc.stale {
				require.ErrorIs(t, err, collaboration.ErrConflict)
			} else {
				require.ErrorIs(t, err, collaboration.ErrModelBudget)
			}
			require.Equal(t, tc.wantCalls, model.callCount)
			g, err := r.Store.Read(ctx, p.Scope)
			require.NoError(t, err)
			require.Len(t, g.ModelAccount.Attempts, tc.wantCalls)
			require.Zero(t, engine.modelCalls, "summaries must not consume business iteration slots")
			if tc.wantCalls == 3 {
				view := g.OwnerUsage()
				require.EqualValues(t, 3, view.Summary.Calls)
				require.EqualValues(t, 1, view.Retry.Calls)
				require.EqualValues(t, 1, view.Total.Unknown)
				require.EqualValues(t, 22, view.Total.TotalTokens)
				require.Zero(t, view.Business.Calls)
			}
			for i, a := range g.ModelAccount.Attempts {
				require.True(t, a.Finished)
				if i == 0 {
					require.Nil(t, a.Usage)
				} else {
					require.NotNil(t, a.Usage)
					require.Equal(t, 11, a.Usage.TotalTokens)
				}
			}
		})
	}
}
