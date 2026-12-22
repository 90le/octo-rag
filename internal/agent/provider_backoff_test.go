package agent

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Tencent/WeKnora/internal/agent/collaboration"
	"github.com/Tencent/WeKnora/internal/models/api"
	"github.com/Tencent/WeKnora/internal/models/chat"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

type providerStartScript struct {
	*mockChat
	steps  []error
	starts []time.Time
}

func (m *providerStartScript) ChatStream(_ context.Context, _ []chat.Message, _ *chat.ChatOptions) (<-chan types.StreamResponse, error) {
	i := len(m.starts)
	m.starts = append(m.starts, time.Now())
	if i < len(m.steps) {
		return nil, m.steps[i]
	}
	ch := make(chan types.StreamResponse, 1)
	ch <- types.StreamResponse{ResponseType: types.ResponseTypeAnswer, Content: "recovered", FinishReason: "stop", Done: true}
	close(ch)
	return ch, nil
}

func providerBusy(seconds string) error {
	return fmt.Errorf("limited: %w", &api.HTTPError{StatusCode: http.StatusTooManyRequests, Header: http.Header{"Retry-After": []string{seconds}}})
}

func TestProviderBackoffDelay(t *testing.T) {
	for attempt := 1; attempt <= 3; attempt++ {
		d, ok := providerRetryDelay(providerBusy("1"), attempt)
		require.True(t, ok)
		base := time.Second << (attempt - 1)
		require.GreaterOrEqual(t, d, base)
		require.Less(t, d, base+base/4)
	}
	_, ok := providerRetryDelay(providerBusy("2"), 4)
	require.False(t, ok)
}

func TestProviderBackoffTeamRespectsCooldownWithoutStall(t *testing.T) {
	model := &providerStartScript{mockChat: &mockChat{}, steps: []error{providerBusy("3")}}
	e := newTestEngine(t, model)
	e.config.LLMCallTimeout = 1
	e.SetModelBudget(collaboration.NewModelBudget(3), false)
	synctest.Test(t, func(t *testing.T) {
		msgs := emptyMessages()
		res, err := e.callLLMWithRetry(t.Context(), &msgs, nil, &types.AgentState{}, "q", 0, "session", false)
		require.NoError(t, err)
		require.Equal(t, "recovered", res.Content)
		require.Len(t, model.starts, 2)
		require.GreaterOrEqual(t, model.starts[1].Sub(model.starts[0]), 3*time.Second)
		require.Equal(t, 2, e.modelCalls)
	})
}

func TestProviderBackoffPermanentAndExcessiveWait(t *testing.T) {
	for _, failure := range []error{
		&api.HTTPError{StatusCode: 403, Body: "503 timeout"},
		&api.HTTPError{StatusCode: 403, Body: "prompt is too long"},
		&api.HTTPError{StatusCode: 503, Body: "prompt is too long", Header: http.Header{"Retry-After": []string{"3600"}}},
		&api.HTTPError{StatusCode: 501},
		&api.RejectedError{Reason: "unsupported request with 429"},
		&api.HTTPError{StatusCode: 429, Body: `{"error":{"type":"insufficient_quota"}}`},
		providerBusy("3600"),
		errors.New("invalid api key: connection timeout"),
	} {
		model := &providerStartScript{mockChat: &mockChat{}, steps: []error{failure}}
		e := newTestEngine(t, model)
		msgs := emptyMessages()
		state := &types.AgentState{RoundSteps: []types.AgentStep{{ToolCalls: []types.ToolCall{{ID: "already-done"}}}}}
		_, err := e.callLLMWithRetry(t.Context(), &msgs, nil, state, "q", 0, "session", false)
		require.ErrorIs(t, err, failure)
		require.False(t, e.overflowRecovered)
		require.Len(t, model.starts, 1, "no immediate synthesis after refusal")
	}
}

func TestProviderBackoffStopAndRevocation(t *testing.T) {
	for _, mode := range []string{"stop", "revoke", "exhaust"} {
		t.Run(mode, func(t *testing.T) {
			model := &providerStartScript{mockChat: &mockChat{}, steps: []error{providerBusy("3"), providerBusy("3"), providerBusy("3")}}
			e := newTestEngine(t, model)
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				switch mode {
				case "stop":
					time.AfterFunc(time.Second, cancel)
				case "revoke":
					e.SetContextGuard(func(context.Context) error { return collaboration.ErrScope })
				}
				msgs := emptyMessages()
				_, err := e.callLLMWithRetry(ctx, &msgs, nil, &types.AgentState{}, "q", 0, "session", false)
				switch mode {
				case "stop":
					require.ErrorIs(t, err, context.Canceled)
				case "revoke":
					require.ErrorIs(t, err, collaboration.ErrScope)
				case "exhaust":
					require.Error(t, err)
					require.Len(t, model.starts, 1+maxLLMRetries)
					require.EqualValues(t, maxLLMRetries, e.StandaloneUsage().Retry.Calls)
					return
				}
				require.Len(t, model.starts, 1)
			})
		})
	}
}

// Tool-call deltas may live entirely in Data. Empty stream keepalives have
// no such evidence and must not conceal a stalled model.
type heartbeatScript struct {
	*mockChat
	kind string
}

func (m *heartbeatScript) ChatStream(ctx context.Context, _ []chat.Message, _ *chat.ChatOptions) (<-chan types.StreamResponse, error) {
	out := make(chan types.StreamResponse)
	go func() {
		defer close(out)
		for range 12 {
			select {
			case <-ctx.Done():
				return
			case <-time.After(250 * time.Millisecond):
			}
			chunk := types.StreamResponse{}
			switch m.kind {
			case "usage":
				chunk.Usage = &types.TokenUsage{TotalTokens: 10}
			case "source":
				chunk.ResponseType = types.ResponseTypeAnswer
				chunk.Content = "metadata"
				chunk.Data = map[string]any{"source": "citation"}
			case "empty-call":
				chunk.ToolCalls = []types.LLMToolCall{{ID: "same"}}
			case "tool-marker":
				chunk.ResponseType = types.ResponseTypeToolCall
				chunk.Data = map[string]any{"tool_name": "write_sandbox_file", "tool_call_id": "same"}
			case "unchanged":
				chunk.ResponseType = types.ResponseTypeToolCall
				chunk.Data = map[string]any{"arguments": map[string]any{"bytes": 100}}
			case "progress":
				chunk.ResponseType = types.ResponseTypeToolCall
				chunk.Data = map[string]any{"tool_name": "write_sandbox_file", "arguments": map[string]any{"bytes": time.Now().UnixNano()}}
			}
			select {
			case out <- chunk:
			case <-ctx.Done():
				return
			}
		}
		select {
		case out <- types.StreamResponse{ResponseType: types.ResponseTypeAnswer, Content: "complete", Done: true, FinishReason: "stop"}:
		case <-ctx.Done():
		}
	}()
	return out, nil
}

func TestProviderBackoffHeartbeat(t *testing.T) {
	for _, kind := range []string{"progress", "empty", "usage", "source", "empty-call", "tool-marker", "unchanged"} {
		e := newTestEngine(t, &heartbeatScript{mockChat: &mockChat{}, kind: kind})
		e.config.LLMCallTimeout = 1
		synctest.Test(t, func(t *testing.T) {
			res, err := e.streamLLMToEventBus(t.Context(), emptyMessages(), &chat.ChatOptions{}, nil)
			if kind == "progress" {
				require.NoError(t, err)
				require.Equal(t, "complete", res.Content)
			} else {
				require.ErrorContains(t, err, "stalled", kind)
				require.NoError(t, t.Context().Err())
			}
		})
	}
}

func TestProviderOverflowNeedsCompatibleStatus(t *testing.T) {
	for _, code := range []int{400, 413, 422} {
		require.True(t, providerOverflow(&api.HTTPError{StatusCode: code, Body: "prompt is too long"}))
	}
	for _, code := range []int{401, 403, 429, 503} {
		require.False(t, providerOverflow(&api.HTTPError{StatusCode: code, Body: "prompt is too long"}))
	}
}

func TestProviderCooldownOverridesOverflowMessage(t *testing.T) {
	err := &api.HTTPError{StatusCode: 503, Body: "prompt is too long", Header: http.Header{"Retry-After": []string{"3"}}}
	model := &providerStartScript{mockChat: &mockChat{}, steps: []error{err}}
	e := newTestEngine(t, model)
	synctest.Test(t, func(t *testing.T) {
		msgs := emptyMessages()
		response, callErr := e.callLLMWithRetry(t.Context(), &msgs, nil, &types.AgentState{}, "q", 0, "session", false)
		require.NoError(t, callErr)
		require.Equal(t, "recovered", response.Content)
		require.False(t, e.overflowRecovered)
		require.Len(t, model.starts, 2)
		require.GreaterOrEqual(t, model.starts[1].Sub(model.starts[0]), 3*time.Second)
	})
}
