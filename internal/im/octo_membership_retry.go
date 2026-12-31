package im

import (
	"context"
	"errors"
	"time"
)

// ErrOctoMembershipUnavailable marks a transport interruption or server
// failure, never a rejected membership, malformed response or storage error.
var ErrOctoMembershipUnavailable = errors.New("octo membership temporarily unavailable")

var octoMembershipRetryBackoffs = []time.Duration{
	200 * time.Millisecond,
	500 * time.Millisecond,
	1000 * time.Millisecond,
}

func retryOctoMembership(ctx context.Context, check func(context.Context) error) error {
	return RetryOctoMembership(ctx, check)
}

// RetryOctoMembership retries transient ErrOctoMembershipUnavailable failures
// with 3-attempt exponential backoff (200ms -> 500ms -> 1000ms). Definitive
// rejections (such as ErrScopeDenied) and context cancellations return
// immediately without retrying.
func RetryOctoMembership(ctx context.Context, check func(context.Context) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	backoffs := octoMembershipRetryBackoffs
	for attempt := 0; ; attempt++ {
		attemptCtx := ctx
		var cancel context.CancelFunc
		if attempt < len(backoffs) {
			if deadline, ok := ctx.Deadline(); ok {
				remaining := time.Until(deadline)
				if remaining <= 2*time.Second && remaining > 2*backoffs[attempt] {
					attemptCtx, cancel = context.WithTimeout(ctx, (remaining-backoffs[attempt])/2)
				}
			}
		}
		err := check(attemptCtx)
		if cancel != nil {
			cancel()
		}
		if !errors.Is(err, ErrOctoMembershipUnavailable) {
			return err
		}
		if attempt >= len(backoffs) {
			return err
		}
		timer := time.NewTimer(backoffs[attempt])
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
		if err := ctx.Err(); err != nil {
			return err
		}
	}
}
