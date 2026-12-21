package im

import (
	"context"
	"errors"
	"time"
)

// ErrOctoMembershipUnavailable marks a transport interruption or server
// failure, never a rejected membership, malformed response or storage error.
var ErrOctoMembershipUnavailable = errors.New("octo membership temporarily unavailable")

// On a short watch deadline reserve time for exactly one fresh attempt.
// A retry always reloads the channel; no successful check is cached.
func retryOctoMembership(ctx context.Context, check func(context.Context) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	const backoff = 75 * time.Millisecond
	first := ctx
	if deadline, ok := ctx.Deadline(); ok && time.Until(deadline) <= 2*time.Second {
		remaining := time.Until(deadline)
		if remaining > 2*backoff {
			var cancel context.CancelFunc
			first, cancel = context.WithTimeout(ctx, (remaining-backoff)/2)
			defer cancel()
		}
	}
	err := check(first)
	if !errors.Is(err, ErrOctoMembershipUnavailable) {
		return err
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(backoff):
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return check(ctx)
}
