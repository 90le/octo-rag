package service

import (
	"context"
	"time"
)

// Run the check in the watcher itself. Never leave an unjoined check behind
// when a command ends. The deadline cancels the command independently while
// context-aware SQL and HTTP clients unwind.
func watchIMAuthorization(ctx context.Context, interval, timeout time.Duration, cancel context.CancelFunc, check func(context.Context) error) error {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
		if ctx.Err() != nil {
			return nil
		}
		checkCtx, stop := context.WithTimeout(ctx, timeout)
		interrupt := context.AfterFunc(checkCtx, func() {
			if checkCtx.Err() == context.DeadlineExceeded {
				cancel()
			}
		})
		err := check(checkCtx)
		interrupt()
		cause := checkCtx.Err()
		stop()
		if cause == context.DeadlineExceeded {
			cancel()
			return cause
		}
		if ctx.Err() != nil {
			return nil
		}
		if err != nil {
			cancel()
			return err
		}
	}
}
