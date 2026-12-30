package service

import (
	"context"
	"errors"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

func imProbeError(err error) error {
	if errors.Is(err, context.DeadlineExceeded) && !errors.Is(err, types.ErrIMSandboxDenied) {
		return errors.Join(types.ErrIMSandboxDenied, err)
	}
	return err
}

// validateIMSandboxPin intentionally exposes only a denial to its callers.
// Retain timeout evidence for this synchronous probe alone. Never infer it
// from an expired parent after a missing row or a rejected grant.
func revalidateIMSandboxPin(ctx context.Context, pinner *SessionSandboxPinner, sessionID string) (validatedIMPin, error) {
	grant, ok := types.IMSandboxGrantFromContext(ctx)
	if !ok || pinner == nil || pinner.db == nil {
		return validatedIMPin{}, types.ErrIMSandboxDenied
	}
	probe := &imPinProbe{Interface: pinner.db.Logger}
	check := grant.Revalidate
	if check != nil {
		grant.Revalidate = func(context.Context) error {
			// Keep the original callback and its context out of the observer.
			err := check(ctx)
			probe.timedOut = errors.Is(err, context.DeadlineExceeded)
			return err
		}
	}
	db := pinner.db.Session(&gorm.Session{Logger: probe})
	pin, err := validateIMSandboxPin(types.WithIMSandboxGrant(ctx, grant), NewSessionSandboxPinner(db), sessionID, false)
	if err != nil {
		if probe.timedOut {
			return validatedIMPin{}, errors.Join(types.ErrIMSandboxDenied, context.DeadlineExceeded)
		}
		return validatedIMPin{}, err
	}
	pin.grant.Revalidate = check
	return pin, nil
}

// imPinProbe observes the database error before pin validation masks it.
// Only the private DB session uses it. Preserve the caller's SQL redaction.
type imPinProbe struct {
	logger.Interface
	timedOut bool
}

// Trace records only the timeout classification and forwards the SQL trace.
func (p *imPinProbe) Trace(ctx context.Context, start time.Time, sql func() (string, int64), err error) {
	p.timedOut = err != nil && !errors.Is(err, gorm.ErrRecordNotFound) &&
		(errors.Is(err, context.DeadlineExceeded) || ctx.Err() == context.DeadlineExceeded)
	p.Interface.Trace(ctx, start, sql, err)
}

// ParamsFilter preserves the configured database logger's parameter filtering.
func (p *imPinProbe) ParamsFilter(ctx context.Context, sql string, params ...any) (string, []any) {
	if filter, ok := p.Interface.(gorm.ParamsFilter); ok {
		return filter.ParamsFilter(ctx, sql, params...)
	}
	return sql, params
}

// watchIMAuthorization interrupts the command on the first missed deadline.
func watchIMAuthorization(ctx context.Context, interval, timeout time.Duration, cancel context.CancelFunc, check func(context.Context) error) error {
	return watchIMAuthorizationWithRetries(ctx, interval, timeout, 0, cancel, check)
}

// Run probes synchronously so the command always joins the last check.
// Only deadlines are retryable. A denial remains definitive
// even if it arrives while the deadline is expiring.
func watchIMAuthorizationWithRetries(ctx context.Context, interval, timeout time.Duration, maxTransientTimeouts int,
	cancel context.CancelFunc, check func(context.Context) error,
) error {
	// Keep the original first probe for revocation during workspace restore.
	// Only subsequent probes use the longer steady-state interval.
	first := interval
	if maxTransientTimeouts > 0 {
		first = min(interval, time.Second)
	}
	ticker := time.NewTicker(first)
	defer ticker.Stop()
	// One timer spans all probes and tick waits since the last healthy check.
	// It must run independently of a driver that ignores checkCtx.Done().
	budget := time.Duration(maxTransientTimeouts+1)*timeout + time.Duration(maxTransientTimeouts)*interval
	var overallTimer *time.Timer
	defer func() {
		if overallTimer != nil {
			overallTimer.Stop()
		}
	}()
	consecutiveTimeouts := 0
	for {
		select {
		case <-ctx.Done():
		case <-ticker.C:
		}
		if ctx.Err() != nil {
			if overallTimer != nil && !overallTimer.Stop() {
				return context.DeadlineExceeded
			}
			return nil
		}
		if first != interval {
			ticker.Reset(interval)
			first = interval
		}
		if overallTimer == nil && maxTransientTimeouts > 0 {
			overallTimer = time.AfterFunc(budget, cancel)
		}
		checkCtx, stop := context.WithTimeout(ctx, timeout)
		var interrupt func() bool
		if consecutiveTimeouts >= maxTransientTimeouts {
			// Stop the command even while the final probe is unwinding.
			interrupt = context.AfterFunc(checkCtx, func() {
				if checkCtx.Err() == context.DeadlineExceeded {
					cancel()
				}
			})
		}
		err := check(checkCtx)
		if interrupt != nil {
			interrupt()
		}
		cause := checkCtx.Err()
		stop()
		if cause == context.DeadlineExceeded || (maxTransientTimeouts > 0 && errors.Is(err, context.DeadlineExceeded)) {
			if err != nil && !errors.Is(err, context.DeadlineExceeded) {
				cancel()
				return err
			}
			consecutiveTimeouts++
			if consecutiveTimeouts <= maxTransientTimeouts && ctx.Err() == nil {
				continue
			}
			cancel()
			return context.DeadlineExceeded
		}
		if err != nil && ctx.Err() == nil {
			cancel()
			return err
		}
		if overallTimer != nil {
			if !overallTimer.Stop() {
				cancel()
				return context.DeadlineExceeded
			}
			overallTimer = nil
		}
		if ctx.Err() != nil {
			return nil
		}
		consecutiveTimeouts = 0
	}
}
