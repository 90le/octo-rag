package im

import (
	"context"
	"errors"
	"sync"
	"time"

	agenttools "github.com/Tencent/WeKnora/internal/agent/tools"
	"github.com/Tencent/WeKnora/internal/types"
	"gorm.io/gorm"
)

var (
	errOctoTaskStopped   = errors.New("octo task stopped")
	errOctoTaskLeaseLost = errors.New("octo task lease lost")
)

type octoTaskExecutionState struct {
	mu            sync.Mutex
	stopObserved  bool
	failureReason string
}

func (s *octoTaskExecutionState) observeStop() {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.stopObserved = true
	s.mu.Unlock()
}

func (s *octoTaskExecutionState) observeFailure(reason string) {
	if s == nil || reason == "" {
		return
	}
	s.mu.Lock()
	if s.failureReason == "" {
		s.failureReason = reason
	}
	s.mu.Unlock()
}

func (s *octoTaskExecutionState) stopped() bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.stopObserved
}

func (s *octoTaskExecutionState) failure() string {
	if s == nil {
		return ""
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.failureReason
}

type octoTaskTerminalWriteKind string

const (
	octoTaskTerminalWriteProgress        octoTaskTerminalWriteKind = "progress"
	octoTaskTerminalWriteProgressStopped octoTaskTerminalWriteKind = "progress_stopped"
	octoTaskTerminalWriteConfirmation    octoTaskTerminalWriteKind = "confirmation"
)

// WithOctoTaskProgressTerminalWrite marks a fixed terminal progress-card edit.
// The gate still requires the same execution generation, matching owner and
// no stop barrier; only the already-finished completed/failed state is
// accepted for this presentation write.
func WithOctoTaskProgressTerminalWrite(ctx context.Context) context.Context {
	if ctx == nil {
		return nil
	}
	return withIMTurnState(ctx, func(s *imTurnState) {
		s.octoTaskTerminalWrite = octoTaskTerminalWriteProgress
	})
}

// WithOctoTaskProgressStoppedWrite marks the fixed stopped-state progress card
// edit. It permits only the original task's stopped/stopping row to close with
// public status data and no model or user content.
func WithOctoTaskProgressStoppedWrite(ctx context.Context) context.Context {
	if ctx == nil {
		return nil
	}
	return withIMTurnState(ctx, func(s *imTurnState) {
		s.octoTaskTerminalWrite = octoTaskTerminalWriteProgressStopped
	})
}

// WithOctoTaskConfirmationAuxiliaryWrite marks the fixed auxiliary
// confirmation card sent after a successfully delivered task reply. The gate
// accepts it only after normal completion, with the same generation and no
// stop barrier.
func WithOctoTaskConfirmationAuxiliaryWrite(ctx context.Context) context.Context {
	if ctx == nil {
		return nil
	}
	return withIMTurnState(ctx, func(s *imTurnState) {
		s.octoTaskTerminalWrite = octoTaskTerminalWriteConfirmation
	})
}

func octoTaskTerminalWriteFromContext(ctx context.Context) octoTaskTerminalWriteKind {
	st := imTurnStateFromContext(ctx)
	if st == nil {
		return ""
	}
	return st.octoTaskTerminalWrite
}

func withOctoTaskExecutionState(ctx context.Context, state *octoTaskExecutionState) context.Context {
	if ctx == nil || state == nil {
		return ctx
	}
	return withIMTurnState(ctx, func(s *imTurnState) {
		s.octoTaskExecutionState = state
	})
}

func octoTaskExecutionStateFromContext(ctx context.Context) *octoTaskExecutionState {
	st := imTurnStateFromContext(ctx)
	if st == nil {
		return nil
	}
	return st.octoTaskExecutionState
}

// octoTaskGate is the last server-side authority fence before any side effect
// performed by a tracked Octo task. It requires the exact task, owner scope,
// lease owner/token, unexpired lease, no durable stop barrier and an active
// execution state. Database failures fail closed.
func (s *Service) octoTaskGate(ctx context.Context, b *octoExecutionBinding) error {
	if ctx == nil {
		return ErrScopeDenied
	}
	kind := octoTaskTerminalWriteFromContext(ctx)
	if err := ctx.Err(); err != nil && kind != octoTaskTerminalWriteProgressStopped {
		return err
	}
	if b == nil || !b.teamOrigin() {
		return nil
	}
	state := octoTaskExecutionStateFromContext(ctx)
	leaseLost := func() error {
		state.observeFailure("lease_lost")
		return errors.Join(ErrScopeDenied, errOctoTaskLeaseLost)
	}
	controlUnavailable := func(err error) error {
		state.observeFailure("control_plane_unavailable")
		return errors.Join(ErrScopeDenied, err)
	}
	if s == nil || s.db == nil {
		return controlUnavailable(errOctoTaskLeaseHeld)
	}
	if b.octoLeaseOwner == "" || b.octoLeaseToken == 0 {
		var count int64
		err := s.db.WithContext(ctx).Model(&OctoTaskRef{}).
			Where("tenant_id = ? AND channel_id = ? AND bot_id = ? AND task_id = ?",
				b.tenantID, b.channelID, b.octoBotID(), b.teamID()).Count(&count).Error
		if isOctoTaskStorageMissing(err) {
			return nil
		}
		if err != nil {
			return controlUnavailable(err)
		}
		return leaseLost()
	}
	var ref struct {
		State           string
		StopRequestedAt *time.Time
		LeaseOwner      string
		LeaseToken      int64
		LeaseExpiresAt  *time.Time
		OwnerDigest     string
	}
	queryCtx := ctx
	if kind == octoTaskTerminalWriteProgressStopped {
		var cancel context.CancelFunc
		queryCtx, cancel = context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		defer cancel()
	}
	err := s.db.WithContext(queryCtx).Model(&OctoTaskRef{}).
		Select("state", "stop_requested_at", "lease_owner", "lease_token", "lease_expires_at", "owner_digest").
		Where("tenant_id = ? AND channel_id = ? AND bot_id = ? AND task_id = ?",
			b.tenantID, b.channelID, b.octoBotID(), b.teamID()).Take(&ref).Error
	if isOctoTaskStorageMissing(err) {
		return nil
	}
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return leaseLost()
	}
	if err != nil {
		return controlUnavailable(err)
	}
	now := s.octoTaskNow()
	if ref.StopRequestedAt != nil || ref.State == octoTaskStateStopping ||
		ref.State == octoTaskStateStopped || ref.State == octoTaskStateCancelled {
		if kind == octoTaskTerminalWriteProgressStopped && ref.StopRequestedAt != nil &&
			(ref.State == octoTaskStateStopping || ref.State == octoTaskStateStopped) &&
			b.octoLeaseToken > 0 && ref.OwnerDigest == b.ownerDigest() &&
			(ref.LeaseToken == b.octoLeaseToken || ref.LeaseToken == b.octoLeaseToken+1) &&
			(ref.LeaseOwner == "" || ref.LeaseOwner == b.octoLeaseOwner) {
			return nil
		}
		state.observeStop()
		return errors.Join(ErrScopeDenied, errOctoTaskStopped)
	}
	if kind != "" {
		if ref.State == octoTaskStateCompleted ||
			(kind == octoTaskTerminalWriteProgress && ref.State == octoTaskStateFailed) {
			if kind == octoTaskTerminalWriteProgressStopped {
				return leaseLost()
			}
			if b.octoLeaseOwner == "" || b.octoLeaseToken == 0 ||
				ref.LeaseToken != b.octoLeaseToken || ref.OwnerDigest != b.ownerDigest() ||
				(ref.LeaseOwner != "" && ref.LeaseOwner != b.octoLeaseOwner) {
				return leaseLost()
			}
			return nil
		}
		if kind == octoTaskTerminalWriteProgressStopped {
			return leaseLost()
		}
	}
	if (ref.State != octoTaskStateRunning && ref.State != octoTaskStateWaiting) ||
		ref.LeaseOwner != b.octoLeaseOwner || ref.LeaseToken != b.octoLeaseToken ||
		ref.LeaseExpiresAt == nil || !ref.LeaseExpiresAt.After(now) {
		return leaseLost()
	}
	return nil
}

// authorizeOctoTaskSideEffect enforces the request-scoped Octo task gate when
// the caller is a tracked task execution. Non-task turns have no gate value.
func authorizeOctoTaskSideEffect(ctx context.Context) error {
	if ctx == nil {
		return ErrScopeDenied
	}
	if octoTaskTerminalWriteFromContext(ctx) == octoTaskTerminalWriteProgressStopped {
		checkCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		defer cancel()
		return agenttools.CheckSideEffectGuard(checkCtx)
	}
	if err := ctx.Err(); err != nil {
		if state := octoTaskExecutionStateFromContext(ctx); state != nil && state.stopped() {
			return errors.Join(ErrScopeDenied, errOctoTaskStopped, err)
		}
		return err
	}
	return agenttools.CheckSideEffectGuard(ctx)
}

func (s *Service) octoTaskGateFailureResult(ctx context.Context, cause error) ProcessingResult {
	state := octoTaskExecutionStateFromContext(ctx)
	if errors.Is(cause, errOctoTaskStopped) || state.stopped() {
		state.observeStop()
		return ProcessingStopped
	}
	reason := "control_plane_unavailable"
	if errors.Is(cause, errOctoTaskLeaseLost) {
		reason = "lease_lost"
	}
	state.observeFailure(reason)
	return ProcessingFailed
}

func withOctoTaskControlContext(
	ctx context.Context,
	s *Service,
	b *octoExecutionBinding,
) context.Context {
	if ctx == nil || b == nil || !b.teamOrigin() {
		return ctx
	}
	state := octoTaskExecutionStateFromContext(ctx)
	gate := func(gateCtx context.Context) error {
		if state != nil && octoTaskExecutionStateFromContext(gateCtx) == nil {
			gateCtx = withOctoTaskExecutionState(gateCtx, state)
		}
		return s.octoTaskGate(gateCtx, b)
	}
	ctx = agenttools.WithSideEffectGuard(ctx, gate)
	ctx = agenttools.WithToolExecutionGuard(ctx, func(toolCtx context.Context, _ types.Tool) error {
		return gate(toolCtx)
	})
	ctx = agenttools.WithModelCallGuard(ctx, gate)
	return ctx
}
