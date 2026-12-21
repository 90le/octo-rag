package session

import (
	"context"
	"strings"
	"sync"

	"github.com/Tencent/WeKnora/internal/event"
	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/types"
)

// A quick answer has exactly one terminal event. Providers, errors and user
// stops can race. Serialize live delivery and accumulation together so a late
// chunk cannot reach either SSE or the stored message after completion.
type quickAnswerTurn struct {
	bus  *event.EventBus
	mu   sync.Mutex
	done bool
}

// On keeps references and retrieval steps in the same ordering as answers.
// Completion is dispatched after claiming the terminal state. An asynchronous
// title belongs to the session and may legitimately arrive after the answer.
func (turn *quickAnswerTurn) On(kind event.EventType, handler event.EventHandler) {
	if kind == event.EventAgentComplete || kind == event.EventSessionTitle {
		turn.bus.On(kind, handler)
		return
	}
	turn.bus.On(kind, func(ctx context.Context, evt event.Event) error {
		var err error
		turn.accept(false, func() { err = handler(ctx, evt) })
		return err
	})
}

func (turn *quickAnswerTurn) accept(terminal bool, apply func()) bool {
	turn.mu.Lock()
	defer turn.mu.Unlock()
	if turn.done {
		return false
	}
	turn.done = terminal
	if apply != nil {
		apply()
	}
	return true
}

// registerQuickAnswerHandlers owns the live and persisted answer together.
// Claim the terminal state before emitting complete, then release the lock
// before persistence and the nested event dispatch.
func (h *Handler) registerQuickAnswerHandlers(
	streamCtx *sseStreamContext, query, userMessageID string, sessionTenantID uint64,
) *quickAnswerTurn {
	turn := &quickAnswerTurn{bus: streamCtx.eventBus}
	stream := streamCtx.streamHandler
	stream.subscribeCommon(turn)
	bus, msg := streamCtx.eventBus, streamCtx.assistantMessage
	registerQuickAnswerTimelineRecorder(turn, msg)
	turn.On(event.EventAgentThought, func(ctx context.Context, evt event.Event) error {
		if data, ok := evt.Data.(event.AgentThoughtData); ok && data.Content != "" {
			appendQuickAnswerReasoning(msg, data.Content)
		}
		return stream.handleThought(ctx, evt)
	})
	bus.On(event.EventAgentFinalAnswer, func(ctx context.Context, evt event.Event) error {
		data, ok := evt.Data.(event.AgentFinalAnswerData)
		if !ok {
			return nil
		}
		accepted := turn.accept(data.Done, func() {
			_ = stream.handleFinalAnswer(ctx, evt)
			msg.Content += data.Content
			if data.Truncated {
				markQuickAnswerTruncated(msg)
			}
			if usage, ok := data.Usage.(*types.TokenUsage); ok && usage != nil {
				streamCtx.turnUsage = usage
			}
		})
		if accepted && data.Done {
			logger.Info(streamCtx.asyncCtx, "Knowledge QA service completed")
			updateCtx := context.WithValue(streamCtx.asyncCtx, types.TenantIDContextKey, sessionTenantID)
			h.completeQuickAnswerTurn(updateCtx, streamCtx, query, userMessageID)
		}
		return nil
	})
	bus.On(event.EventError, func(ctx context.Context, evt event.Event) error {
		data, ok := evt.Data.(event.ErrorData)
		if !ok {
			return nil
		}
		accepted := turn.accept(true, func() {
			_ = stream.appendError(evt, data, false)
			msg.IsFallback = true
			text := strings.TrimSpace(data.Error)
			if text == "" {
				text = quickAnswerFailureContent
			}
			if strings.TrimSpace(msg.Content) != "" {
				msg.Content += "\n\n" + text
			} else {
				msg.Content = text
			}
		})
		if accepted {
			// An empty query keeps a failed answer out of indexing, memory
			// and suggestions while preserving any partial text on reload.
			updateCtx := context.WithValue(context.WithoutCancel(ctx), types.TenantIDContextKey, sessionTenantID)
			h.completeQuickAnswerTurn(updateCtx, streamCtx, "", "")
		}
		return nil
	})
	return turn
}
