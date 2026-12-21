package session

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/event"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/stretchr/testify/require"
)

// The KnowledgeQA complete event must report the provider's token usage both
// inside the data payload and on the typed event field, and the persisted
// message must keep it, matching the agent path (issue #3865).
func TestQuickAnswerCompleteCarriesUsage(t *testing.T) {
	messages := &imageCompletionMessages{}
	stream := &imageCompletionStream{}
	h := &Handler{messageService: messages, streamManager: stream}
	bus := event.NewEventBus()
	msg := &types.Message{ID: "m", SessionID: "s", Role: "assistant"}
	ctx := types.WithExecutionTenant(context.Background(), 1)
	handler := h.newStreamHandler(ctx, "s", "m", "req", 1, time.Now(), msg, bus)
	streamCtx := &sseStreamContext{
		eventBus:         bus,
		streamHandler:    handler,
		assistantMessage: msg,
		asyncCtx:         ctx,
	}
	h.registerQuickAnswerHandlers(streamCtx, "question", "u", 1)

	usage := &types.TokenUsage{PromptTokens: 21203, CompletionTokens: 27, TotalTokens: 21230}
	require.NoError(t, bus.Emit(ctx, event.Event{
		ID:   "answer",
		Type: event.EventAgentFinalAnswer,
		Data: event.AgentFinalAnswerData{Content: "DONE", Done: true, Usage: usage},
	}))

	var complete *interfaces.StreamEvent
	for i := range stream.events {
		if stream.events[i].Type == types.ResponseTypeComplete {
			complete = &stream.events[i]
		}
	}
	require.NotNil(t, complete, "completion must publish a complete stream event")
	require.Equal(t, usage, complete.Usage, "complete event must carry usage at top level")
	require.Equal(t, usage, complete.Data["usage"], "complete event must carry usage inside data")
	require.NotNil(t, messages.saved, "assistant message must be persisted")
	// The persistence path may re-read the message; assert by value.
	require.Equal(t, "DONE", messages.saved.Content)
	require.Equal(t, usage, messages.saved.Usage, "persisted message must keep the turn usage")
}

// A turn that never receives usage (stop, failure, usage-less provider) must
// not manufacture a zero usage: the complete event and the message keep the
// previous behavior.
func TestQuickAnswerCompleteWithoutUsageUnchanged(t *testing.T) {
	messages := &imageCompletionMessages{}
	stream := &imageCompletionStream{}
	h := &Handler{messageService: messages, streamManager: stream}
	bus := event.NewEventBus()
	msg := &types.Message{ID: "m", SessionID: "s", Role: "assistant"}
	ctx := types.WithExecutionTenant(context.Background(), 1)
	handler := h.newStreamHandler(ctx, "s", "m", "req", 1, time.Now(), msg, bus)
	streamCtx := &sseStreamContext{
		eventBus:         bus,
		streamHandler:    handler,
		assistantMessage: msg,
		asyncCtx:         ctx,
	}
	h.registerQuickAnswerHandlers(streamCtx, "question", "u", 1)

	require.NoError(t, bus.Emit(ctx, event.Event{
		ID:   "answer",
		Type: event.EventAgentFinalAnswer,
		Data: event.AgentFinalAnswerData{Content: "DONE", Done: true},
	}))

	var complete *interfaces.StreamEvent
	for i := range stream.events {
		if stream.events[i].Type == types.ResponseTypeComplete {
			complete = &stream.events[i]
		}
	}
	require.NotNil(t, complete)
	require.Nil(t, complete.Usage)
	_, hasUsage := complete.Data["usage"]
	require.False(t, hasUsage, "usage key must stay absent when the provider sent none")
	require.NotNil(t, messages.saved)
	require.Nil(t, messages.saved.Usage)
}

// A second provider EOF or a simultaneous failure must not append text, flip
// the fallback flag, write another message, or send anything after complete.
func TestQuickAnswerOnlyOneTerminalEventWins(t *testing.T) {
	for _, scenario := range []string{"success", "failure", "stop", "concurrent"} {
		t.Run(scenario, func(t *testing.T) {
			messages := &imageCompletionMessages{}
			stream := &imageCompletionStream{}
			h := &Handler{messageService: messages, streamManager: stream}
			bus := event.NewEventBus()
			msg := &types.Message{ID: "answer", SessionID: "session", Role: "assistant"}
			ctx, cancel := context.WithCancel(types.WithExecutionTenant(t.Context(), 2))
			defer cancel()
			var saves, releases atomic.Int32
			messages.beforeSave = func() { saves.Add(1) }
			sc := &sseStreamContext{
				eventBus: bus, asyncCtx: ctx, assistantMessage: msg,
				streamHandler: h.newStreamHandler(ctx, msg.SessionID, msg.ID, "req", 1, time.Now(), msg, bus),
				releaseTurn:   func() { releases.Add(1) },
			}
			turn := h.registerQuickAnswerHandlers(sc, "", "", 1)
			h.setupStopEventHandler(bus, msg.SessionID, 1, msg, cancel, turn)
			require.NoError(t, bus.Emit(ctx, event.Event{
				ID: "chunk", Type: event.EventAgentFinalAnswer,
				Data: event.AgentFinalAnswerData{Content: "partial"},
			}))

			usage := &types.TokenUsage{TotalTokens: 10}
			success := event.Event{
				ID: "chunk", Type: event.EventAgentFinalAnswer,
				Data: event.AgentFinalAnswerData{Done: true, Content: " text", Usage: usage},
			}
			failure := event.Event{Type: event.EventError, Data: event.ErrorData{Error: "failed"}}
			stop := event.Event{Type: event.EventStop}
			if scenario == "concurrent" {
				emitQuickAnswerRace(ctx, t, bus, success, failure, stop)
			} else {
				outcomes := map[string]event.Event{"success": success, "failure": failure, "stop": stop}
				require.NoError(t, bus.Emit(ctx, outcomes[scenario]))
			}
			require.Equal(t, uint64(1), messages.tenant, "save in the session's tenant")
			require.NotNil(t, messages.saved)
			count := len(stream.events)
			for _, late := range []event.Event{
				success, failure, stop,
				{Type: event.EventAgentThought, Data: event.AgentThoughtData{Content: "late thought"}},
				{Type: event.EventAgentToolResult, Data: event.AgentToolResultData{
					ToolName: "knowledge_search", ToolCallID: "late", Success: true,
				}},
				{Type: event.EventAgentReferences, Data: event.AgentReferencesData{
					References: []*types.SearchResult{{KnowledgeID: "late"}},
				}},
				{Type: event.EventAgentFinalAnswer, Data: event.AgentFinalAnswerData{
					Content: "late", IsFallback: true, Truncated: true, Usage: &types.TokenUsage{TotalTokens: 100},
				}},
			} {
				require.NoError(t, bus.Emit(ctx, late))
			}
			require.Len(t, stream.events, count)
			require.EqualValues(t, 1, saves.Load())
			require.Equal(t, messages.saved.Content, msg.Content)
			require.Equal(t, messages.saved.IsFallback, msg.IsFallback)
			require.Empty(t, msg.AgentSteps)
			require.Empty(t, msg.KnowledgeReferences)
			winner := map[string]string{"partial text": "success", "partial\n\nfailed": "failure", "partial": "stop"}[msg.Content]
			require.Equal(t, winner == "failure", msg.IsFallback)
			require.NotEmpty(t, winner, "the stored answer must match exactly one terminal event")
			if scenario != "concurrent" {
				require.Equal(t, scenario, winner)
			}
			switch winner {
			case "success":
				require.Equal(t, usage, messages.saved.Usage)
				require.Equal(t, usage, sc.turnUsage)
			case "failure":
				require.Nil(t, messages.saved.Usage)
			case "stop":
				require.Len(t, stream.events, 1, "a stop must not also publish a complete event")
				require.ErrorIs(t, ctx.Err(), context.Canceled)
				require.Nil(t, messages.saved.Usage)
			}
			if winner != "stop" {
				require.EqualValues(t, 1, releases.Load())
				require.Len(t, stream.events, 3, "only the partial, terminal answer or error, and completion")
				require.Equal(t, types.ResponseTypeComplete, stream.events[count-1].Type)
				require.NoError(t, ctx.Err())
				require.NoError(t, bus.Emit(ctx, event.Event{
					Type: event.EventSessionTitle, Data: event.SessionTitleData{SessionID: msg.SessionID, Title: "late title"},
				}))
				require.Len(t, stream.events, count+1, "the session title can follow completion")
				require.Equal(t, types.ResponseTypeSessionTitle, stream.events[count].Type)
			}
		})
	}
}

func emitQuickAnswerRace(ctx context.Context, t *testing.T, bus *event.EventBus, outcomes ...event.Event) {
	t.Helper()
	start := make(chan struct{})
	errs := make(chan error, 24)
	for i := range cap(errs) {
		go func() {
			<-start
			errs <- bus.Emit(ctx, outcomes[i%len(outcomes)])
		}()
	}
	close(start)
	for range cap(errs) {
		require.NoError(t, <-errs)
	}
}
