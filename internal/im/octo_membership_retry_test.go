package im

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestMembershipRetriesOnlyTemporaryFailures(t *testing.T) {
	denied := errors.New("denied")
	for _, tc := range []struct {
		name                string
		first, second, want error
		count               int
	}{
		{"allowed", nil, nil, nil, 1},
		{"revoked", denied, nil, denied, 1},
		{"recovered", ErrOctoMembershipUnavailable, nil, nil, 2},
		{"revoked during retry", ErrOctoMembershipUnavailable, denied, denied, 2},
		{"persistent failure", ErrOctoMembershipUnavailable, ErrOctoMembershipUnavailable, ErrOctoMembershipUnavailable, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			err := retryOctoMembership(context.Background(), func(context.Context) error {
				calls++
				if calls == 1 {
					return tc.first
				}
				return tc.second
			})
			if !errors.Is(err, tc.want) || calls != tc.count {
				t.Fatalf("calls=%d error=%v", calls, err)
			}
		})
	}
}

func TestMembershipDeadlineAndCancellation(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	calls := 0
	err := retryOctoMembership(ctx, func(attempt context.Context) error {
		calls++
		if calls == 1 {
			<-attempt.Done()
			return ErrOctoMembershipUnavailable
		}
		return attempt.Err()
	})
	if err != nil || calls != 2 {
		t.Fatalf("timeout recovery: %v after %d checks", err, calls)
	}
	calls = 0
	err = retryOctoMembership(ctx, func(context.Context) error {
		calls++
		cancel()
		return ErrOctoMembershipUnavailable
	})
	if !errors.Is(err, context.Canceled) || calls != 1 {
		t.Fatalf("late retry: %v after %d checks", err, calls)
	}
}
