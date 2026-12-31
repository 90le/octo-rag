package event

import (
	"context"
	"database/sql/driver"
	"errors"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
)

func TestCompletionEvidenceIsPerRunAndDenialIsTerminal(t *testing.T) {
	ctx := WithCompletionEvidence(t.Context())
	out := context.WithoutCancel(ctx)
	require.False(t, HasCompletionEvidence(out))
	require.True(t, HasCompletionEvidenceGuard(out))
	allowed := true
	BindCompletionEvidence(ctx, AgentCompleteData{RequiresEvidence: true, RecheckEvidence: func(context.Context) error {
		if !allowed {
			return errors.New("private failure")
		}
		return nil
	}})
	require.True(t, HasCompletionEvidence(out))
	require.NoError(t, CheckCompletionEvidence(out))
	child := WithCompletionEvidence(ctx)
	BindCompletionEvidence(child, AgentCompleteData{RequiresEvidence: true})
	require.ErrorIs(t, CheckCompletionEvidence(child), ErrCompletionEvidence)
	require.NoError(t, CheckCompletionEvidence(out))
	allowed = false
	require.ErrorIs(t, CheckCompletionEvidence(out), ErrCompletionEvidence)
	allowed = true
	require.ErrorIs(t, CheckCompletionEvidence(ctx), ErrCompletionEvidence)
}

func TestEnsureCompletionEvidenceDoesNotArmAnExplicitBoundary(t *testing.T) {
	direct := EnsureCompletionEvidence(t.Context())
	require.False(t, HasCompletionEvidenceGuard(direct))
	require.False(t, AwaitingCompletionEvent(direct))

	guarded := GuardCompletionEvidence(direct)
	require.True(t, HasCompletionEvidenceGuard(guarded))
	require.False(t, AwaitingCompletionEvent(guarded))

	required := RequireCompletionEvidence(direct)
	require.True(t, HasCompletionEvidenceGuard(required))
	require.True(t, AwaitingCompletionEvent(required))

	nested := EnsureCompletionEvidence(WithCompletionEvidence(t.Context()))
	require.True(t, HasCompletionEvidenceGuard(nested))
	require.True(t, AwaitingCompletionEvent(nested))

	DenyCompletionEvidence(nested)
	require.ErrorIs(t, CheckCompletionEvidence(nested), ErrCompletionEvidence)
}

func TestCompletionEvidenceTransientAndCanceled(t *testing.T) {
	ctx, cancel := context.WithCancel(WithCompletionEvidence(t.Context()))
	defer cancel()
	calls := 0
	BindCompletionEvidence(ctx, AgentCompleteData{RecheckEvidence: func(context.Context) error {
		calls++
		if calls == 1 {
			return driver.ErrBadConn
		}
		return nil
	}})
	require.NoError(t, CheckCompletionEvidence(ctx))
	require.Equal(t, 2, calls)
	cancel()
	require.ErrorIs(t, CheckCompletionEvidence(ctx), ErrCompletionEvidence)
	require.ErrorIs(t, CheckCompletionEvidence(context.WithoutCancel(ctx)), ErrCompletionEvidence)
	require.Equal(t, 2, calls)
}

// TestCompletionEvidenceDenialDuringBackoff ensures a successful retry cannot
// reopen the run if it was stopped while the verifier slept.
func TestCompletionEvidenceDenialDuringBackoff(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := WithCompletionEvidence(t.Context())
		var calls atomic.Int32
		BindCompletionEvidence(ctx, AgentCompleteData{RecheckEvidence: func(context.Context) error {
			if calls.Add(1) == 1 {
				return driver.ErrBadConn
			}
			return nil
		}})
		result := make(chan error, 1)
		go func() { result <- CheckCompletionEvidence(ctx) }()
		synctest.Wait()
		require.Equal(t, int32(1), calls.Load())
		start := time.Now()
		DenyCompletionEvidence(ctx)
		require.Zero(t, time.Since(start), "denial must not wait for the retry timer")
		require.ErrorIs(t, <-result, ErrCompletionEvidence)
		require.Equal(t, int32(2), calls.Load())
		require.ErrorIs(t, CheckCompletionEvidence(ctx), ErrCompletionEvidence)
		require.Equal(t, int32(2), calls.Load())
	})
}

// TestCompletionEvidenceReentrantRead checks that verifiers can inspect the
// bound evidence without waiting on their own lock.
func TestCompletionEvidenceReentrantRead(t *testing.T) {
	ctx := WithCompletionEvidence(t.Context())
	BindCompletionEvidence(ctx, AgentCompleteData{RecheckEvidence: func(call context.Context) error {
		if !HasCompletionEvidence(call) {
			return errors.New("missing evidence")
		}
		return nil
	}})
	result := make(chan error, 1)
	go func() { result <- CheckCompletionEvidence(ctx) }()
	select {
	case err := <-result:
		require.NoError(t, err)
	case <-time.After(2 * time.Second):
		t.Fatal("reentrant evidence check blocked")
	}
}

// TestRetryEvidenceCheckInvalidInputs rejects incomplete verification requests.
func TestRetryEvidenceCheckInvalidInputs(t *testing.T) {
	var missing context.Context
	require.ErrorIs(t, RetryEvidenceCheck(missing, func(context.Context) error { return nil }), ErrCompletionEvidence)
	require.ErrorIs(t, RetryEvidenceCheck(t.Context(), nil), ErrCompletionEvidence)
}
