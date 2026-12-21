package service

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"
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
