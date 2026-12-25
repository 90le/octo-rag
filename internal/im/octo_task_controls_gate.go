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

type octoTaskExecutionStateKey struct{}

func withOctoTaskExecutionState(ctx context.Context, state *octoTaskExecutionState) context.Context {
	if ctx == nil || state == nil {
		return ctx
	}
	return context.WithValue(ctx, octoTaskExecutionStateKey{}, state)
}

func octoTaskExecutionStateFromContext(ctx context.Context) *octoTaskExecutionState {
	if ctx == nil {
		return nil
	}
	state, _ := ctx.Value(octoTaskExecutionStateKey{}).(*octoTaskExecutionState)
	return state
}

// octoTaskGate is the last server-side authority fence before any side effect
// performed by a tracked Octo task. It requires the exact task, owner scope,
// lease owner/token, unexpired lease, no durable stop barrier and an active
// execution state. Database failures fail closed.
func (s *Service) octoTaskGate(ctx context.Context, b *octoExecutionBinding) error {
	if ctx == nil {
		return ErrScopeDenied
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if b == nil || !b.teamOrigin() {
		return nil
	}
	if s == nil || s.db == nil {
		return errors.Join(ErrScopeDenied, errOctoTaskLeaseHeld)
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
			return errors.Join(ErrScopeDenied, err)
		}
		return errors.Join(ErrScopeDenied, errOctoTaskLeaseLost)
	}
	var ref struct {
		State           string
		StopRequestedAt *time.Time
		LeaseOwner      string
		LeaseToken      int64
		LeaseExpiresAt  *time.Time
	}
	err := s.db.WithContext(ctx).Model(&OctoTaskRef{}).
		Select("state", "stop_requested_at", "lease_owner", "lease_token", "lease_expires_at").
		Where("tenant_id = ? AND channel_id = ? AND bot_id = ? AND task_id = ?",
			b.tenantID, b.channelID, b.octoBotID(), b.teamID()).Take(&ref).Error
	if isOctoTaskStorageMissing(err) {
		return nil
	}
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return errors.Join(ErrScopeDenied, errOctoTaskLeaseLost)
	}
	if err != nil {
		return errors.Join(ErrScopeDenied, err)
	}
	now := s.octoTaskNow()
	if ref.StopRequestedAt != nil || ref.State == octoTaskStateStopping ||
		ref.State == octoTaskStateStopped || ref.State == octoTaskStateCancelled {
		return errors.Join(ErrScopeDenied, errOctoTaskStopped)
	}
	if (ref.State != octoTaskStateRunning && ref.State != octoTaskStateWaiting) ||
		ref.LeaseOwner != b.octoLeaseOwner || ref.LeaseToken != b.octoLeaseToken ||
		ref.LeaseExpiresAt == nil || !ref.LeaseExpiresAt.After(now) {
		return errors.Join(ErrScopeDenied, errOctoTaskLeaseLost)
	}
	return nil
}

// authorizeOctoTaskSideEffect enforces the request-scoped Octo task gate when
// the caller is a tracked task execution. Non-task turns have no gate value.
func authorizeOctoTaskSideEffect(ctx context.Context) error {
	if ctx == nil {
		return ErrScopeDenied
	}
	if err := ctx.Err(); err != nil {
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
	gate := func(gateCtx context.Context) error {
		return s.octoTaskGate(gateCtx, b)
	}
	ctx = agenttools.WithSideEffectGuard(ctx, gate)
	ctx = agenttools.WithToolExecutionGuard(ctx, func(toolCtx context.Context, _ types.Tool) error {
		return gate(toolCtx)
	})
	ctx = agenttools.WithModelCallGuard(ctx, gate)
	return ctx
}
