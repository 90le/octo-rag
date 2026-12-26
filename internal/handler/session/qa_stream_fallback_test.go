package session

import (
	"context"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/event"
	"github.com/Tencent/WeKnora/internal/sandbox/admission"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

func TestCompleteStreamAssistantMessage_RespectsCancellationAcrossWithoutCancel(t *testing.T) {
	t.Run("asyncCtx_cancelled_keeps_empty_content", func(t *testing.T) {
		asyncCtx, cancel := context.WithCancel(types.WithExecutionTenant(t.Context(), 1))
		cancel()

		messages := &imageCompletionMessages{}
		stream := &imageCompletionStream{}
		h := &Handler{messageService: messages, streamManager: stream}
		msg := &types.Message{ID: "m-async", SessionID: "s", Role: "assistant"}
		sh := NewAgentStreamHandler(
			types.WithExecutionTenant(t.Context(), 1),
			"s", "m-async", "req", 1, time.Now(), msg, stream, nil, nil, nil, nil,
		)
		sc := &sseStreamContext{
			assistantMessage: msg,
			streamHandler:    sh,
			asyncCtx:         asyncCtx,
		}

		h.completeStreamAssistantMessage(context.WithoutCancel(asyncCtx), sc, "q", "u")
		require.NotNil(t, messages.saved)
		require.Empty(t, messages.saved.Content)
		require.False(t, messages.saved.IsFallback)
	})

	t.Run("streamHandler_ctx_cancelled_keeps_empty_content", func(t *testing.T) {
		handlerCtx, cancel := context.WithCancel(types.WithExecutionTenant(t.Context(), 1))
		cancel()

		messages := &imageCompletionMessages{}
		stream := &imageCompletionStream{}
		h := &Handler{messageService: messages, streamManager: stream}
		msg := &types.Message{ID: "m-sh", SessionID: "s", Role: "assistant"}
		sh := NewAgentStreamHandler(
			handlerCtx, "s", "m-sh", "req", 1, time.Now(), msg, stream, nil, nil, nil, nil,
		)
		sc := &sseStreamContext{
			assistantMessage: msg,
			streamHandler:    sh,
			asyncCtx:         context.Background(),
		}

		h.completeStreamAssistantMessage(context.WithoutCancel(handlerCtx), sc, "q", "u")
		require.NotNil(t, messages.saved)
		require.Empty(t, messages.saved.Content)
		require.False(t, messages.saved.IsFallback)
	})

	t.Run("completeQuickAnswerTurn_cancelled_keeps_empty_content", func(t *testing.T) {
		asyncCtx, cancel := context.WithCancel(types.WithExecutionTenant(t.Context(), 1))
		cancel()

		messages := &imageCompletionMessages{}
		stream := &imageCompletionStream{}
		h := &Handler{messageService: messages, streamManager: stream}
		msg := &types.Message{ID: "m-qa", SessionID: "s", Role: "assistant"}
		bus := event.NewEventBus()
		sh := h.newStreamHandler(asyncCtx, "s", "m-qa", "req", 1, time.Now(), msg, bus)
		sc := &sseStreamContext{
			eventBus:         bus,
			asyncCtx:         asyncCtx,
			streamHandler:    sh,
			assistantMessage: msg,
		}

		h.completeQuickAnswerTurn(asyncCtx, sc, "q", "u")
		require.NotNil(t, messages.saved)
		require.Empty(t, messages.saved.Content)
		require.False(t, messages.saved.IsFallback)
	})

	t.Run("non_cancelled_empty_content_sets_fallback", func(t *testing.T) {
		ctx := types.WithExecutionTenant(t.Context(), 1)
		messages := &imageCompletionMessages{}
		stream := &imageCompletionStream{}
		h := &Handler{messageService: messages, streamManager: stream}
		msg := &types.Message{ID: "m-ok", SessionID: "s", Role: "assistant"}
		sh := NewAgentStreamHandler(ctx, "s", "m-ok", "req", 1, time.Now(), msg, stream, nil, nil, nil, nil)
		sc := &sseStreamContext{
			assistantMessage: msg,
			streamHandler:    sh,
			asyncCtx:         ctx,
		}

		h.completeStreamAssistantMessage(ctx, sc, "q", "u")
		require.NotNil(t, messages.saved)
		require.Equal(t, finalAnswerFallbackText, messages.saved.Content)
		require.True(t, messages.saved.IsFallback)
	})

	t.Run("lease_lost_failure_empty_content_sets_fallback", func(t *testing.T) {
		asyncCtx, lose := context.WithCancelCause(types.WithExecutionTenant(t.Context(), 1))
		lose(admission.ErrLeaseLost)

		messages := &imageCompletionMessages{}
		stream := &imageCompletionStream{}
		h := &Handler{messageService: messages, streamManager: stream}
		msg := &types.Message{
			ID: "m-fail", SessionID: "s", Role: "assistant",
			RunState: types.MessageRunStateFailed,
		}
		sh := NewAgentStreamHandler(asyncCtx, "s", "m-fail", "req", 1, time.Now(), msg, stream, nil, nil, nil, nil)
		sc := &sseStreamContext{
			assistantMessage: msg,
			streamHandler:    sh,
			asyncCtx:         asyncCtx,
		}

		h.completeStreamAssistantMessage(context.WithoutCancel(asyncCtx), sc, "q", "u")
		require.NotNil(t, messages.saved)
		require.Equal(t, finalAnswerFallbackText, messages.saved.Content)
		require.True(t, messages.saved.IsFallback)
	})

	t.Run("awaiting_input_empty_content_stays_empty", func(t *testing.T) {
		ctx := types.WithExecutionTenant(t.Context(), 1)
		messages := &imageCompletionMessages{}
		stream := &imageCompletionStream{}
		h := &Handler{messageService: messages, streamManager: stream}
		msg := &types.Message{
			ID: "m-wait", SessionID: "s", Role: "assistant",
			RunState: types.MessageRunStateAwaitingInput,
		}
		sh := NewAgentStreamHandler(ctx, "s", "m-wait", "req", 1, time.Now(), msg, stream, nil, nil, nil, nil)
		sc := &sseStreamContext{
			assistantMessage: msg,
			streamHandler:    sh,
			asyncCtx:         ctx,
		}

		h.completeStreamAssistantMessage(ctx, sc, "q", "u")
		require.NotNil(t, messages.saved)
		require.Empty(t, messages.saved.Content)
		require.False(t, messages.saved.IsFallback)
	})
}
