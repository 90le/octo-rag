package service

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

func TestIMWatchRevocationCancelsWithoutRetry(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	revoked := errors.New("revoked")
	calls := 0
	err := watchIMAuthorization(ctx, time.Millisecond, time.Second, cancel, func(context.Context) error { calls++; return revoked })
	if !errors.Is(err, revoked) || calls != 1 || ctx.Err() == nil {
		t.Fatalf("check count=%d cause=%v canceled=%v", calls, err, ctx.Err())
	}
}

func TestIMWatchDeadlineJoinsProbeAndInterruptsCommand(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var live atomic.Int32
	err := watchIMAuthorization(ctx, time.Millisecond, 20*time.Millisecond, cancel, func(check context.Context) error {
		live.Add(1)
		defer live.Add(-1)
		<-check.Done()
		select {
		case <-ctx.Done():
		case <-time.After(time.Second):
			t.Fatal("command not cancelled while probe unwinding")
		}
		return check.Err()
	})
	if !errors.Is(err, context.DeadlineExceeded) || live.Load() != 0 {
		t.Fatalf("watch result=%v active=%d", err, live.Load())
	}
}

func TestIMWatchFinishingCommandJoinsActiveCheck(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	started, done := make(chan struct{}), make(chan error, 1)
	go func() {
		done <- watchIMAuthorization(ctx, time.Millisecond, time.Second, cancel, func(check context.Context) error {
			close(started)
			<-check.Done()
			return check.Err()
		})
	}()
	<-started
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("authorization did not return")
	}
}

func TestIMWatchTransientTimeoutsResetOnSuccess(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	calls := 0
	err := watchIMAuthorizationWithRetries(ctx, time.Millisecond, 15*time.Millisecond, 2, cancel, func(check context.Context) error {
		calls++
		switch calls {
		case 2, 5:
			if ctx.Err() != nil || check.Err() != nil {
				t.Fatal("healthy check was cancelled")
			}
			return nil
		case 6:
			cancel() // command finished after recovery
			return nil
		default:
			<-check.Done()
			return check.Err()
		}
	})
	if err != nil || calls != 6 {
		t.Fatalf("calls=%d err=%v", calls, err)
	}
}

func TestIMWatchThirdTimeoutInterruptsCommand(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	calls := 0
	err := watchIMAuthorizationWithRetries(ctx, time.Millisecond, 15*time.Millisecond, 2, cancel, func(check context.Context) error {
		calls++
		<-check.Done()
		if calls == 3 {
			select {
			case <-ctx.Done():
			case <-time.After(time.Second):
				t.Fatal("third deadline did not interrupt command")
			}
		}
		return check.Err()
	})
	if !errors.Is(err, context.DeadlineExceeded) || ctx.Err() == nil || calls != 3 {
		t.Fatalf("calls=%d err=%v cancelled=%v", calls, err, ctx.Err())
	}
}

func TestIMWatchExplicitDenialNeverRetries(t *testing.T) {
	for _, atDeadline := range []bool{false, true} {
		ctx, cancel := context.WithCancel(t.Context())
		denied := errors.New("revoked")
		calls := 0
		err := watchIMAuthorizationWithRetries(ctx, time.Millisecond, 15*time.Millisecond, 2, cancel, func(check context.Context) error {
			calls++
			if atDeadline {
				<-check.Done()
			}
			return denied
		})
		if !errors.Is(err, denied) || calls != 1 || ctx.Err() == nil {
			t.Errorf("atDeadline=%v calls=%d err=%v cancelled=%v", atDeadline, calls, err, ctx.Err())
		}
		cancel()
	}
}

func TestIMWatchHungFirstProbeBoundedByTotalBudget(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	const interval, timeout = 5 * time.Millisecond, 30 * time.Millisecond
	const budget = 3*timeout + 2*interval
	calls := 0
	err := watchIMAuthorizationWithRetries(ctx, interval, timeout, 2, cancel, func(context.Context) error {
		calls++
		start := time.Now()
		// A slow driver ignores the probe deadline. Only command cancellation
		// lets it unwind, and the watcher must still join it.
		select {
		case <-ctx.Done():
			require.GreaterOrEqual(t, time.Since(start), budget-10*time.Millisecond)
		case <-time.After(budget + 500*time.Millisecond):
			t.Fatal("hung first probe left command running past the total budget")
		}
		return nil
	})
	require.ErrorIs(t, err, context.DeadlineExceeded)
	require.Equal(t, 1, calls)
}

func TestIMWatchLateSuccessConsumesTimeoutBudget(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	calls := 0
	err := watchIMAuthorizationWithRetries(ctx, time.Millisecond, 20*time.Millisecond, 2, cancel, func(check context.Context) error {
		calls++
		require.LessOrEqual(t, calls, 3)
		<-check.Done()
		return nil
	})
	require.ErrorIs(t, err, context.DeadlineExceeded)
	require.ErrorIs(t, ctx.Err(), context.Canceled)
	require.Equal(t, 3, calls)
}

func TestIMWatchSandboxRevalidationPreservesTimeoutAndDenial(t *testing.T) {
	db := newPinTestDB(t)
	require.NoError(t, db.AutoMigrate(&types.TenantSandboxConfigEntity{}))
	require.NoError(t, db.Create(&types.TenantSandboxConfigEntity{
		ID: "cfg", TenantID: 7, Name: "test", SandboxType: "docker",
		Config: &types.TenantSandboxConfig{SandboxType: "docker"},
	}).Error)
	pinner := NewSessionSandboxPinner(db)
	_, err := pinner.Pin(t.Context(), "s-1", SandboxPin{ConfigID: "cfg", TenantID: 7})
	require.NoError(t, err)
	base := context.WithValue(t.Context(), types.TenantIDContextKey, uint64(7))
	base = types.WithSessionID(types.WithIMKnowledgeScope(base, []string{"kb"}), "s-1")
	grant := types.IMSandboxGrant{
		SessionID: "s-1", TenantID: 7, ConfigID: "cfg", AllowShell: true,
		Revalidate: func(context.Context) error { return nil },
	}
	pin, err := validateIMSandboxPin(types.WithIMSandboxGrant(base, grant), pinner, "s-1", false)
	require.NoError(t, err)
	hash, err := pin.fingerprint()
	require.NoError(t, err)
	guard := &imGuardedSandbox{pinner: pinner, configFingerprint: hash}
	t.Run("SQL deadline and recovery", func(t *testing.T) {
		ctx := types.WithIMSandboxGrant(base, grant)
		pool, err := db.DB()
		require.NoError(t, err)
		pool.SetMaxOpenConns(1)
		conn, err := pool.Conn(ctx)
		require.NoError(t, err)
		check, stop := context.WithTimeout(ctx, 30*time.Millisecond)
		defer stop()
		err = guard.revalidate(check, "s-1")
		require.NoError(t, conn.Close())
		require.ErrorIs(t, err, types.ErrIMSandboxDenied)
		require.ErrorIs(t, err, context.DeadlineExceeded)
		require.NoError(t, guard.revalidate(ctx, "s-1"))
	})
	t.Run("explicit denial at deadline", func(t *testing.T) {
		revoked := grant
		revoked.Revalidate = func(ctx context.Context) error {
			<-ctx.Done()
			return types.ErrIMSandboxDenied
		}
		ctx, cancel := context.WithTimeout(types.WithIMSandboxGrant(base, revoked), 15*time.Millisecond)
		defer cancel()
		err := guard.revalidate(ctx, "s-1")
		require.ErrorIs(t, err, types.ErrIMSandboxDenied)
		require.NotErrorIs(t, err, context.DeadlineExceeded)
	})
	for _, denied := range []bool{false, true} {
		calls := 0
		grant.Revalidate = func(check context.Context) error {
			calls++
			if denied {
				return types.ErrIMSandboxDenied
			}
			if calls <= 2 {
				<-check.Done()
				return errors.Join(types.ErrIMSandboxDenied, check.Err())
			}
			return nil
		}
		ctx, cancel := context.WithCancel(types.WithIMSandboxGrant(base, grant))
		err := watchIMAuthorizationWithRetries(ctx, time.Millisecond, 50*time.Millisecond, 2, cancel, func(check context.Context) error {
			err := guard.revalidate(check, "s-1")
			if denied {
				require.NotErrorIs(t, err, context.DeadlineExceeded)
			} else if calls <= 2 {
				require.ErrorIs(t, err, types.ErrIMSandboxDenied)
				require.ErrorIs(t, err, context.DeadlineExceeded)
			} else {
				require.NoError(t, err)
				require.NoError(t, ctx.Err())
				cancel()
			}
			return err
		})
		if denied {
			require.ErrorIs(t, err, types.ErrIMSandboxDenied)
			require.ErrorIs(t, ctx.Err(), context.Canceled)
			require.Equal(t, 1, calls)
		} else {
			require.NoError(t, err)
			require.Equal(t, 3, calls)
		}
		cancel()
	}
}
