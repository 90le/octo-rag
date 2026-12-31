package im

import (
	"context"
	"sync"

	"github.com/Tencent/WeKnora/internal/event"
	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/types"
)

// beginPlatformWriteBoundary opens a single-write-boundary scope so back-to-back
// completion-evidence and auth checks leading into one external write execute
// live once instead of repeating across every wrapper layer.
func beginPlatformWriteBoundary(ctx context.Context) context.Context {
	if ctx == nil {
		return nil
	}
	ctx = event.WithCompletionWriteBoundary(ctx)
	ctx = withAuthWriteBoundary(ctx)
	return ctx
}

// authorizeIMPlatformWrite is the common last check before content that may
// carry an answer, a progress fragment or a derived file reaches an IM
// adapter. It deliberately checks cancellation as well as source evidence:
// imOutboundContext drops cancellation for safe terminal notices, so every
// caller must choose that context explicitly after classifying the fallback.
func authorizeIMPlatformWrite(ctx context.Context) error {
	if ctx == nil {
		return ErrScopeDenied
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := authorizeOctoTaskSideEffect(ctx); err != nil {
		return err
	}
	return authorizeIMSources(ctx)
}

// guardedIMStreamSender preserves the existing adapter interface while
// putting the live authorization check immediately in front of every
// content-bearing stream write. StartStream is intentionally excluded: it
// only creates the platform's neutral placeholder before QA starts.
type guardedIMStreamSender struct {
	next StreamSender
}

func (s guardedIMStreamSender) StartStream(ctx context.Context, incoming *IncomingMessage) (string, error) {
	return s.next.StartStream(ctx, incoming)
}

func (s guardedIMStreamSender) UpdateStreamContent(
	ctx context.Context, incoming *IncomingMessage, streamID string, fullContent string,
) error {
	if err := authorizeIMPlatformWrite(ctx); err != nil {
		return err
	}
	return s.next.UpdateStreamContent(ctx, incoming, streamID, fullContent)
}

func (s guardedIMStreamSender) FinalizeStream(
	ctx context.Context, incoming *IncomingMessage, streamID string, finalContent string,
) error {
	if err := authorizeIMPlatformWrite(ctx); err != nil {
		return err
	}
	return s.next.FinalizeStream(ctx, incoming, streamID, finalContent)
}

func (s guardedIMStreamSender) EndStream(
	ctx context.Context, incoming *IncomingMessage, streamID string,
) error {
	if err := authorizeIMPlatformWrite(ctx); err != nil {
		return err
	}
	return s.next.EndStream(ctx, incoming, streamID)
}

func sendIMFinalReply(
	ctx context.Context, adapter Adapter, incoming *IncomingMessage, reply *ReplyMessage,
) error {
	if !event.HasCompletionWriteBoundary(ctx) {
		ctx = beginPlatformWriteBoundary(ctx)
	}
	if err := authorizeIMPlatformWrite(ctx); err != nil {
		return err
	}
	return adapter.SendReply(ctx, incoming, reply)
}

// withFinalDeliveryCommit installs a server-only persistence step that owns
// the local completion transition after the platform acknowledges a reply.
func withFinalDeliveryCommit(ctx context.Context, commit func(context.Context) error) context.Context {
	if ctx == nil || commit == nil {
		return ctx
	}
	return withIMTurnState(ctx, func(s *imTurnState) {
		s.finalDeliveryCommit = commit
	})
}

// CommitPlatformDelivery runs the server-installed post-acknowledgement
// persistence step before an adapter publishes a durable delivered receipt.
// It is intentionally not exposed through any request or model message field.
func CommitPlatformDelivery(ctx context.Context) error {
	if ctx == nil {
		return ErrScopeDenied
	}
	st := imTurnStateFromContext(ctx)
	if st == nil || st.finalDeliveryCommit == nil {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return st.finalDeliveryCommit(ctx)
}

// imCompletionState remembers the latest final assistant write made by runQA.
// A later transport-boundary denial can therefore clear the persisted derived
// answer and its text artifacts instead of leaving them readable in history.
// It is scoped to one server-side request context and never serialized.
type imCompletionState struct {
	mu       sync.Mutex
	message  *types.Message
	files    []types.MessageArtifact
	withheld bool
}

func ensureIMCompletionState(ctx context.Context) (context.Context, *imCompletionState) {
	if st := imTurnStateFromContext(ctx); st != nil && st.completionState != nil {
		return ctx, st.completionState
	}
	state := &imCompletionState{}
	return withIMTurnState(ctx, func(s *imTurnState) {
		s.completionState = state
	}), state
}

func (s *imCompletionState) record(msg *types.Message, files []types.MessageArtifact) {
	if s == nil || msg == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.withheld {
		return
	}
	copyMsg := *msg
	s.message = &copyMsg
	s.files = append([]types.MessageArtifact(nil), files...)
}

// withholdIMCompletion clears only the derived assistant write produced by
// this live execution. It never touches earlier delivered answers or source
// objects; cleanup is attempted only after the message update succeeds.
func (s *Service) withholdIMCompletion(ctx context.Context) {
	if s == nil || s.messageService == nil || ctx == nil {
		return
	}
	st := imTurnStateFromContext(ctx)
	if st == nil || st.completionState == nil {
		return
	}
	state := st.completionState
	state.mu.Lock()
	if state.withheld || state.message == nil {
		state.mu.Unlock()
		return
	}
	msg := *state.message
	files := append([]types.MessageArtifact(nil), state.files...)
	state.mu.Unlock()

	msg.WithholdDerivedOutput()
	outCtx := imOutboundContext(ctx)
	if err := s.messageService.UpdateMessage(outCtx, &msg); err != nil {
		logger.Warnf(ctx, "[IM] Failed to withhold revoked or stopped completion: %v", err)
		return
	}
	state.mu.Lock()
	state.withheld = true
	state.mu.Unlock()
	if len(files) > 0 {
		s.cleanupIMDeliveredText(outCtx, &msg, files)
	}
}
