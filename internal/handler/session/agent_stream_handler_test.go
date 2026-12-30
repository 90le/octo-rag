package session

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/Tencent/WeKnora/internal/application/service"
	"github.com/Tencent/WeKnora/internal/event"
	"github.com/Tencent/WeKnora/internal/sandbox/admission"
	"github.com/Tencent/WeKnora/internal/stream"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
)

// capturingStreamManager records every appended event so a handler's output
// can be asserted without a real stream backend. Embedding the interface keeps
// everything else nil-panicky so an un-stubbed call fails loudly.
type capturingStreamManager struct {
	interfaces.StreamManager
	events []interfaces.StreamEvent
}

func (s *capturingStreamManager) AppendEvent(
	_ context.Context, _, _ string, evt interfaces.StreamEvent,
) error {
	s.events = append(s.events, evt)
	return nil
}

// A failed tool execution is still a tool result: the SSE event must keep
// response_type=tool_result with success=false in its metadata, because
// response_type=error is reserved for internal agent failures (handleError).
func TestAgentStreamHandlerToolResultFailureKeepsToolResultType(t *testing.T) {
	streams := &capturingStreamManager{}
	h := NewAgentStreamHandler(
		context.Background(), "sess-1", "msg-1", "req-1", 1, time.Now(),
		&types.Message{}, streams, nil, nil, nil, nil,
	)

	err := h.handleToolResult(context.Background(), event.Event{
		ID: "evt-1", Type: event.EventAgentToolResult,
		Data: event.AgentToolResultData{
			ToolName:   "shell_exec",
			ToolCallID: "call-1",
			Success:    false,
			Error:      "exit status 1",
		},
	})
	require.NoError(t, err)
	require.Len(t, streams.events, 1)

	evt := streams.events[0]
	require.Equal(t, types.ResponseTypeToolResult, evt.Type)
	require.Equal(t, false, evt.Data["success"])
	require.Equal(t, "exit status 1", evt.Data["error"])
	require.Equal(t, "call-1", evt.Data["tool_call_id"])
}

// Internal error events keep response_type=error with done=true, so clients
// can still distinguish a crashed run from a failed tool call.
func TestAgentStreamHandlerInternalErrorKeepsErrorType(t *testing.T) {
	streams := &capturingStreamManager{}
	h := NewAgentStreamHandler(
		context.Background(), "sess-1", "msg-1", "req-1", 1, time.Now(),
		&types.Message{}, streams, nil, nil, nil, nil,
	)

	err := h.handleError(context.Background(), event.Event{
		ID: "evt-err", Type: event.EventError,
		Data: event.ErrorData{Stage: "think", Error: "llm unavailable"},
	})
	require.NoError(t, err)
	require.Len(t, streams.events, 1)

	evt := streams.events[0]
	require.Equal(t, types.ResponseTypeError, evt.Type)
	require.True(t, evt.Done)
}

func TestAgentStreamHandlerForwardsOperationDataChange(t *testing.T) {
	streams := &capturingStreamManager{}
	h := NewAgentStreamHandler(
		context.Background(), "sess-1", "msg-1", "req-1", 1, time.Now(),
		&types.Message{}, streams, nil, nil, nil, nil,
	)
	marker := map[string]any{"operation": "agent.delete", "area": "agent"}
	err := h.handleToolResult(context.Background(), event.Event{
		Type: event.EventAgentToolResult,
		Data: event.AgentToolResultData{
			ToolName: "run_operation", Success: true, Data: map[string]any{"data_change": marker},
		},
	})
	require.NoError(t, err)
	require.Len(t, streams.events, 1)
	require.Equal(t, types.ResponseTypeToolResult, streams.events[0].Type)
	require.Equal(t, marker, streams.events[0].Data["data_change"])
}

func TestAgentStreamHandlerProgressIsSeparateFromReasoningAndFinalAnswer(t *testing.T) {
	streams := &capturingStreamManager{}
	bus := event.NewEventBus()
	h := NewAgentStreamHandler(
		context.Background(),
		"s",
		"m",
		"r",
		1,
		time.Now(),
		&types.Message{},
		streams,
		bus,
		nil,
		nil,
		nil,
	)
	h.Subscribe()
	require.NoError(
		t,
		bus.Emit(
			t.Context(),
			event.Event{
				ID:   "progress-1",
				Type: event.EventAgentProgress,
				Data: event.AgentProgressData{Content: "Two tasks finished; one awaits approval.", Iteration: 3},
			},
		),
	)
	require.Len(t, streams.events, 1)
	e := streams.events[0]
	require.Equal(t, types.ResponseTypeProgress, e.Type)
	require.Equal(t, "progress-1", e.Data["event_id"])
	require.Equal(t, 3, e.Data["iteration"])
	require.True(t, e.Done)
	require.Empty(t, h.finalAnswer)
	require.Empty(t, h.answerSegments)
	require.Empty(t, h.eventStartTimes)
}

func TestPageButtonKeepsTheAnswerBeforeIt(t *testing.T) {
	h := NewAgentStreamHandler(
		context.Background(), "s", "m", "r", 1, time.Now(), &types.Message{},
		&capturingStreamManager{}, nil, nil, nil, nil,
	)
	ctx := context.Background()
	answer := func(id, content string) {
		require.NoError(t, h.handleFinalAnswer(ctx, event.Event{
			ID: id, Type: event.EventAgentFinalAnswer, Data: event.AgentFinalAnswerData{Content: content},
		}))
	}
	call := func(name string, args map[string]any) {
		require.NoError(t, h.handleToolCall(ctx, event.Event{
			ID: "call", Type: event.EventAgentToolCall,
			Data: event.AgentToolCallData{ToolCallID: "c-" + name, ToolName: name, Arguments: args},
		}))
	}

	answer("a1", "the report")
	call("open_page", nil)
	call("open_page", map[string]any{"page": "agents"})
	require.Equal(t, "the report", h.finalAnswer, "a page button follows the answer")

	call("view_page", map[string]any{"page": "settings"})
	require.Empty(t, h.finalAnswer, "viewing a page is more work, so the text was a preamble")

	answer("a2", "second report")
	require.NoError(t, h.handleProgress(ctx, event.Event{
		ID: "a2", Type: event.EventAgentProgress, Data: event.AgentProgressData{Content: "second report"},
	}))
	require.Empty(t, h.finalAnswer, "progress with the answer's id retracts it")
}

func TestProtocolAnswerReplacementOnlyResetsMatchingSegment(t *testing.T) {
	streams := &capturingStreamManager{}
	h := NewAgentStreamHandler(
		context.Background(),
		"s",
		"m",
		"r",
		1,
		time.Now(),
		&types.Message{},
		streams,
		nil,
		nil,
		nil,
		nil,
	)
	send := func(id, content string, replace bool) {
		require.NoError(
			t,
			h.handleFinalAnswer(context.Background(), event.Event{
				ID: id, Type: event.EventAgentFinalAnswer,
				Data: event.AgentFinalAnswerData{Content: content, Replace: replace},
			}),
		)
	}
	send("prior", "Earlier legitimate answer.", false)
	send("current", "refs\nprivate prefix", false)
	send("current", "", true)
	send("current", "## 进展\ncomplete report", false)
	require.Equal(t, "Earlier legitimate answer.", h.findAnswerSegment("prior").content)
	require.Equal(t, "## 进展\ncomplete report", h.findAnswerSegment("current").content)
	require.NotContains(t, h.finalAnswer, "private prefix")
	require.Equal(t, true, streams.events[2].Data["replace"])
	require.Equal(t, "current", streams.events[2].Data["event_id"])
}

func TestAgentStreamFailureReplacesPreamble(t *testing.T) {
	for _, aborted := range []bool{false, true} {
		h := &AgentStreamHandler{
			ctx: t.Context(), assistantMessageID: "m", aborted: aborted,
			assistantMessage: &types.Message{Content: "我先查看资料。"},
		}
		msg := h.snapshotCompletion(&event.AgentCompleteData{
			MessageID: "m", Failed: !aborted, FinalAnswer: finalAnswerFallbackText,
			AgentSteps: []types.AgentStep{{Thought: "step"}},
		}, nil)
		require.Equal(t, finalAnswerFallbackText, msg.Content)
		require.Equal(t, types.MessageRunStateFailed, msg.RunState)
		require.Len(t, msg.AgentSteps, 1)
	}
}

func TestAgentTerminalSnapshotDoesNotCompleteFailedTurn(t *testing.T) {
	for _, outcome := range []string{"failure", "cancelled", "startup", "late error"} {
		t.Run(outcome, func(t *testing.T) {
			ctx, cancel := context.WithCancel(types.WithExecutionTenant(t.Context(), 1))
			defer cancel()
			bus := event.NewEventBus()
			msg := &types.Message{ID: "m", SessionID: "s", Role: "assistant"}
			messages := &imageCompletionMessages{}
			stream := &imageCompletionStream{}
			h := &Handler{messageService: messages, streamManager: stream}
			handler := h.setupStreamHandler(ctx, "s", "m", "req", 1, time.Now(), msg, bus)
			sc := &sseStreamContext{assistantMessage: msg, streamHandler: handler, eventBus: bus, asyncCtx: ctx}
			h.setupStopEventHandler(bus, "s", 1, msg, cancel, nil)
			errors := 0
			bus.On(event.EventError, func(context.Context, event.Event) error { errors++; return nil })
			if outcome == "cancelled" {
				require.NoError(t, bus.Emit(ctx, event.Event{Type: event.EventStop}))
				require.Nil(t, messages.saved, "stop must not race the final agent write")
			}
			if outcome != "startup" {
				require.NoError(t, bus.Emit(ctx, event.Event{
					Type: event.EventAgentFinalAnswer, Data: event.AgentFinalAnswerData{Content: "partial"},
				}))
				snap := event.AgentCompleteData{
					MessageID: "m", Failed: outcome == "failure", Cancelled: outcome == "cancelled",
					AgentSteps: []types.AgentStep{{Thought: "step"}},
					Usage:      &types.TokenUsage{TotalTokens: 12},
				}
				if outcome == "late error" {
					snap.FinalAnswer = "partial"
				}
				require.NoError(t, bus.Emit(ctx, event.Event{Type: event.EventAgentComplete, Data: snap}))
			}
			if outcome == "failure" || outcome == "late error" {
				require.NoError(t, bus.Emit(ctx, event.Event{Type: event.EventError, Data: event.ErrorData{
					Error: "failed", Stage: "agent_execution",
				}}))
				require.NoError(t, handler.handleError(ctx, event.Event{Data: event.ErrorData{Error: "duplicate"}}))
			}
			sc.failAgentTurn("s")
			h.completeStreamAssistantMessage(context.WithoutCancel(ctx), sc, "query", "user")
			require.NotNil(t, messages.saved)
			require.False(t, messages.saved.IsCompleted)
			require.True(t, messages.saved.RunEnded())
			if outcome == "cancelled" {
				require.Equal(t, types.MessageRunStateCancelled, messages.saved.RunState)
			} else {
				require.Equal(t, types.MessageRunStateFailed, messages.saved.RunState)
			}
			if outcome != "startup" {
				require.Equal(t, "partial", messages.saved.Content)
				require.Len(t, messages.saved.AgentSteps, 1)
				require.Equal(t, 12, messages.saved.Usage.TotalTokens)
			}
			count := 0
			for _, e := range stream.events {
				require.NotEqual(t, types.ResponseTypeComplete, e.Type)
				if e.Type == types.ResponseTypeError {
					count++
					require.True(t, isTerminalStreamEvent(e))
				}
			}
			if outcome == "cancelled" {
				require.Zero(t, count)
			} else {
				require.Equal(t, 1, count)
			}
			require.Equal(t, count, errors)
		})
	}
}

type completionLookup struct {
	entered, release chan struct{}
}

func (l completionLookup) BoundSandboxID(context.Context, string) (string, bool) {
	close(l.entered)
	<-l.release
	return "", false
}

func TestTurnSetupCheckpointDoesNotBlockAbort(t *testing.T) {
	lookup := completionLookup{entered: make(chan struct{}), release: make(chan struct{})}
	ctx := t.Context()
	msg := &types.Message{ID: "m"}
	stream := &capturingStreamManager{}
	h := NewAgentStreamHandler(ctx, "s", "m", "req", 1, time.Now(), msg, stream, nil, nil, service.NewWorkspaceCheckpointer(nil), lookup)
	completed := make(chan error, 1)
	go func() {
		completed <- h.handleComplete(ctx, event.Event{Data: event.AgentCompleteData{MessageID: "m", FinalAnswer: "partial"}})
	}()
	select {
	case <-lookup.entered:
	case <-time.After(5 * time.Second):
		close(lookup.release)
		t.Fatal("checkpoint lookup did not start")
	}
	aborted := make(chan struct{})
	go func() { h.abort(true); close(aborted) }()
	select {
	case <-aborted:
	case <-time.After(5 * time.Second):
		close(lookup.release)
		t.Fatal("stop waited on checkpoint I/O")
	}
	close(lookup.release)
	require.NoError(t, <-completed)
	require.Equal(t, "partial", msg.Content)
	require.False(t, msg.IsCompleted)
	require.Equal(t, types.MessageRunStateCancelled, msg.RunState)
	require.NoError(t, h.publishCompletion(ctx))
	require.Empty(t, stream.events)
}

type checkpointSessionService struct {
	interfaces.SessionService
	running chan context.Context
}

func (s *checkpointSessionService) UpdateSessionLastRequestState(context.Context, string, *types.SessionLastRequestState) error {
	return nil
}

func (s *checkpointSessionService) AgentQA(ctx context.Context, _ *types.QARequest, bus *event.EventBus) error {
	s.running <- ctx
	// Model generation is already successful. The stream handler runs
	// checkpoint collection synchronously inside this emit.
	return bus.Emit(context.WithoutCancel(ctx), event.Event{Type: event.EventAgentComplete, Data: event.AgentCompleteData{
		MessageID: "m", FinalAnswer: "partial", AgentSteps: []types.AgentStep{{Thought: "step"}},
	}})
}

type checkpointMessages struct {
	imageCompletionMessages
	indexed chan struct{}
}

func (m *checkpointMessages) IndexMessageToKB(context.Context, string, string, string, string) {
	m.indexed <- struct{}{}
}

func TestAgentInterruptedDuringCheckpoint(t *testing.T) {
	for _, state := range []string{types.MessageRunStateCancelled, types.MessageRunStateFailed} {
		t.Run(state, func(t *testing.T) {
			ctx := context.WithValue(types.WithExecutionTenant(t.Context(), 7), types.TenantInfoContextKey, &types.Tenant{ID: 7})
			ctx, lose := context.WithCancelCause(ctx)
			defer lose(nil)
			lookup := completionLookup{entered: make(chan struct{}), release: make(chan struct{})}
			sessions := &checkpointSessionService{running: make(chan context.Context, 1)}
			messages := &checkpointMessages{indexed: make(chan struct{}, 1)}
			streams := stream.NewMemoryStreamManager()
			h := &Handler{
				sessionService: sessions, messageService: messages, streamManager: streams,
				workspaceCheckpointer: service.NewWorkspaceCheckpointer(nil), sandboxIDLookup: lookup,
			}
			done := make(chan struct{})
			go func() {
				defer close(done)
				h.executeQA(&qaRequestContext{
					ctx: ctx, skipSSE: true, sessionID: "s", session: &types.Session{ID: "s", TenantID: 7},
					userMessageID: "u", requestID: "r", query: "question", customAgent: &types.CustomAgent{ID: "agent"},
					assistantMessage: &types.Message{ID: "m", SessionID: "s", Role: "assistant"},
				}, qaModeAgent, false)
			}()
			select {
			case <-lookup.entered:
			case <-time.After(5 * time.Second):
				close(lookup.release)
				t.Fatal("checkpoint did not start")
			}
			running := <-sessions.running
			if state == types.MessageRunStateCancelled {
				// Exercise the stop watcher and its real EventStop callback, not abort().
				require.NoError(t, streams.AppendEvent(t.Context(), "s", "m", interfaces.StreamEvent{
					Type: types.ResponseType(event.EventStop), Done: true, Timestamp: time.Now(),
				}))
			} else {
				lose(admission.ErrLeaseLost)
			}
			select {
			case <-running.Done():
			case <-time.After(5 * time.Second):
				close(lookup.release)
				t.Fatal("interrupt not observed")
			}
			close(lookup.release)
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				t.Fatal("completion stalled")
			}
			require.NotNil(t, messages.saved)
			require.Equal(t, "partial", messages.saved.Content)
			require.Len(t, messages.saved.AgentSteps, 1)
			require.False(t, messages.saved.IsCompleted)
			require.Equal(t, state, messages.saved.RunState)
			events, _, err := streams.GetEvents(t.Context(), "s", "m", 0)
			require.NoError(t, err)
			failures := 0
			for _, evt := range events {
				require.NotEqual(t, types.ResponseTypeComplete, evt.Type)
				require.NotEqual(t, types.ResponseTypeAnswer, evt.Type)
				if evt.Type == types.ResponseTypeError {
					failures++
				}
			}
			if state == types.MessageRunStateFailed {
				require.Equal(t, 1, failures)
			} else {
				require.Zero(t, failures)
			}
			select {
			case <-messages.indexed:
				t.Fatal("interrupted reply indexed")
			case <-time.After(30 * time.Millisecond):
			}
		})
	}
}
