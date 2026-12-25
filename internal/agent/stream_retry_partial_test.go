package agent

import (
	"context"
	"testing"

	"github.com/Tencent/WeKnora/internal/agent/collaboration"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

func TestStreamRetryReplacesFailedPartialAnswer(t *testing.T) {
	model := &mockChat{responses: []mockResponse{
		{chunks: []types.StreamResponse{
			{ResponseType: types.ResponseTypeAnswer, Content: "partial draft"},
			{ResponseType: types.ResponseTypeError, Content: "upstream 503", Done: true},
		}},
		{chunks: []types.StreamResponse{
			{ResponseType: types.ResponseTypeAnswer, Content: "final answer"},
			{ResponseType: types.ResponseTypeAnswer, Done: true, FinishReason: "stop"},
		}},
	}}
	engine := newTestEngine(t, model)
	recorder := &truncationRecorder{}
	recorder.attach(engine.eventBus)

	state := &types.AgentState{}
	messages := emptyMessages()
	_, err := engine.callLLMWithRetry(
		context.Background(), &messages, emptyTools(), state, "question", 0, "session", false,
	)
	require.NoError(t, err)

	var rendered string
	replaces := 0
	for _, data := range recorder.snapshot() {
		if data.Replace {
			rendered = ""
			replaces++
		}
		rendered += data.Content
	}
	require.Equal(t, "final answer", rendered)
	require.Equal(t, 1, replaces)
}

func TestStreamFailureWithoutAnswerDoesNotEmitReplace(t *testing.T) {
	model := &mockChat{responses: []mockResponse{{chunks: []types.StreamResponse{
		{ResponseType: types.ResponseTypeError, Content: "upstream 503", Done: true},
	}}}}
	engine := newTestEngine(t, model)
	recorder := &truncationRecorder{}
	recorder.attach(engine.eventBus)

	messages := emptyMessages()
	_, err := engine.callLLMWithRetry(
		context.Background(), &messages, emptyTools(), &types.AgentState{}, "question", 0, "session", false,
	)
	require.Error(t, err)
	for _, data := range recorder.snapshot() {
		require.False(t, data.Replace, "a failed attempt with no visible answer has nothing to replace")
	}
}

func TestStreamCancellationKeepsPartialAnswer(t *testing.T) {
	model := &mockChat{responses: []mockResponse{{chunks: []types.StreamResponse{
		{ResponseType: types.ResponseTypeAnswer, Content: "partial draft"},
		{ResponseType: types.ResponseTypeError, Content: "context canceled", Done: true},
	}}}}
	engine := newTestEngine(t, model)
	recorder := &truncationRecorder{}
	recorder.attach(engine.eventBus)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	messages := emptyMessages()
	_, err := engine.callLLMWithRetry(
		ctx, &messages, emptyTools(), &types.AgentState{}, "question", 0, "session", false,
	)
	require.Error(t, err)
	for _, data := range recorder.snapshot() {
		require.False(t, data.Replace, "cancellation has no retry; keep the partial answer")
	}
}

func TestStreamSuccessDoesNotEmitReplace(t *testing.T) {
	model := &mockChat{responses: []mockResponse{{chunks: []types.StreamResponse{
		{ResponseType: types.ResponseTypeAnswer, Content: "final answer"},
		{ResponseType: types.ResponseTypeAnswer, Done: true, FinishReason: "stop"},
	}}}}
	engine := newTestEngine(t, model)
	recorder := &truncationRecorder{}
	recorder.attach(engine.eventBus)

	messages := emptyMessages()
	response, err := engine.callLLMWithRetry(
		context.Background(), &messages, emptyTools(), &types.AgentState{}, "question", 0, "session", false,
	)
	require.NoError(t, err)
	require.Equal(t, "final answer", response.Content)
	for _, data := range recorder.snapshot() {
		require.False(t, data.Replace)
	}
}

func TestHeldStreamPartialOutputBlocksReplay(t *testing.T) {
	model := &mockChat{responses: []mockResponse{
		{chunks: []types.StreamResponse{
			{ResponseType: types.ResponseTypeThinking, Content: "working on it"},
			{ResponseType: types.ResponseTypeError, Content: "upstream 503", Done: true},
		}},
		{chunks: []types.StreamResponse{
			{ResponseType: types.ResponseTypeAnswer, Content: "should not replay", Done: true, FinishReason: "stop"},
		}},
	}}
	engine := newTestEngine(t, model)
	engine.holdCollaborationAnswer = true
	engine.SetModelBudget(collaboration.NewModelBudget(6), false)

	messages := emptyMessages()
	_, err := engine.callLLMWithRetry(
		context.Background(), &messages, emptyTools(), &types.AgentState{}, "question", 0, "session", false,
	)
	require.Error(t, err)
	var partial partialStreamError
	require.ErrorAs(t, err, &partial)
	require.Equal(t, 1, model.callCount)
}

func TestRetractedProtocolArtifactAllowsSafeRetry(t *testing.T) {
	cases := []struct {
		name         string
		first        []types.StreamResponse
		wantReplaces int
	}{
		{
			name: "orphan_think_retracted_by_replace",
			first: []types.StreamResponse{
				{ResponseType: types.ResponseTypeAnswer, Content: "transient draft"},
				{ResponseType: types.ResponseTypeAnswer, Content: "</think:6124c78e>"},
				{ResponseType: types.ResponseTypeError, Content: "upstream 503", Done: true},
			},
			wantReplaces: 1,
		},
		{
			name:         "protocol_artifact_without_surviving_answer",
			first:        artifactResponse().chunks,
			wantReplaces: 0,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			model := &mockChat{responses: []mockResponse{
				{chunks: tc.first},
				{chunks: []types.StreamResponse{
					{ResponseType: types.ResponseTypeAnswer, Content: "recovered answer", Done: true, FinishReason: "stop"},
				}},
			}}
			engine := newTestEngine(t, model)
			engine.SetModelBudget(collaboration.NewModelBudget(6), false)
			recorder := &truncationRecorder{}
			recorder.attach(engine.eventBus)

			messages := emptyMessages()
			resp, err := engine.callLLMWithRetry(
				context.Background(), &messages, emptyTools(), &types.AgentState{}, "question", 0, "session", false,
			)
			require.NoError(t, err)
			require.Equal(t, "recovered answer", resp.Content)
			require.Equal(t, 2, model.callCount)

			var rendered string
			replaces := 0
			for _, data := range recorder.snapshot() {
				if data.Replace {
					rendered = ""
					replaces++
				}
				rendered += data.Content
			}
			require.Equal(t, "recovered answer", rendered)
			require.Equal(t, tc.wantReplaces, replaces)
		})
	}
}
