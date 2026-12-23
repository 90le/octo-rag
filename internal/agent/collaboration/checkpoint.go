package collaboration

import (
	"context"
	"errors"
	"time"
)

var errPaused = errors.New("child execution is paused")

// GuardTool performs dynamic authorization outside the CAS. If a human pauses
// the run during that check, re-evaluate the grant after resume. No external
// permission check is hidden inside a retried store mutation.
func (r *Runtime) GuardTool(ctx context.Context, w Work, authorize func(context.Context) error) error {
	if authorize == nil {
		return ErrScope
	}
	for {
		m, err := r.runnable(ctx, w)
		if err != nil {
			return err
		}
		version := current(m).ControlVersion
		if err = authorize(ctx); err != nil {
			return err
		}
		err = r.Store.Change(ctx, w.Scope, func(g *Group) error {
			owned, err := r.ownedMember(g, w)
			if err != nil {
				return err
			}
			v := current(owned)
			if owned.Target.Kind != MemberLocal && !validRemotePlan(g, v) {
				return ErrConflict
			}
			if v.Paused || v.ControlVersion != version {
				return errPaused
			}
			if v.ModelGeneration != w.Run.ModelGeneration {
				return ErrConflict
			}
			v.ToolStarted = true
			return nil
		})
		if err != errPaused {
			return err
		}
	}
}

// Pausing is cooperative. The current model call/tool can finish but the next
// checkpoint waits with the same owner, lease and budget. No replay is needed.
// The fast path (including an empty mailbox) performs one read.
func (r *Runtime) runnable(ctx context.Context, w Work) (*Member, error) {
	var seen int64
	var validUntil time.Time
	var tick *time.Ticker
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		_, g, err := r.Store.readChanged(ctx, w.Scope, seen)
		if err != nil {
			return nil, err
		}
		if g != nil {
			m, err := r.ownedMember(g, w)
			if err != nil {
				return nil, err
			}
			v := current(m)
			if !v.Paused {
				return m, nil
			}
			// Retain just the fences, not a copy of the full group history
			// for every worker paused on the same revision.
			seen, validUntil = g.Revision, v.Lease
			if v.Deadline != nil && !v.Deadline.IsZero() && v.Deadline.Before(validUntil) {
				validUntil = *v.Deadline
			}
			if !g.Deadline.IsZero() && g.Deadline.Before(validUntil) {
				validUntil = g.Deadline
			}
			if g.LocalOwner != "" && g.ParentLease.Before(validUntil) {
				validUntil = g.ParentLease
			}
		} else if !time.Now().Before(validUntil) {
			return nil, ErrConflict
		}
		if tick == nil {
			tick = time.NewTicker(min(max(r.Poll, 5*time.Millisecond), 250*time.Millisecond))
			defer tick.Stop()
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-tick.C:
		}
	}
}

// A pause can race an earlier read. Never block inside a CAS callback.
func (r *Runtime) changeWhenResumed(ctx context.Context, w Work, change func(*Group) error) error {
	return r.applyWhenResumed(ctx, w, r.Store.Change, change)
}

type groupMutation func(context.Context, Scope, func(*Group) error) error

func (r *Runtime) applyWhenResumed(ctx context.Context, w Work, apply groupMutation, change func(*Group) error) error {
	for {
		err := apply(ctx, w.Scope, change)
		if err != errPaused {
			return err
		}
		if err = r.CheckOwner(ctx, w); err != nil {
			return err
		}
	}
}

func (r *Runtime) changeRunnable(ctx context.Context, w Work, change func(*Group, *Member, *Run) error) error {
	return r.applyRunnable(ctx, w, r.Store.Change, change)
}

func (r *Runtime) applyRunnable(ctx context.Context, w Work, apply groupMutation, change func(*Group, *Member, *Run) error) error {
	return r.applyWhenResumed(ctx, w, apply, func(g *Group) error {
		m, err := r.ownedMember(g, w)
		if err != nil {
			return err
		}
		v := current(m)
		if v.Paused {
			return errPaused
		}
		if v.ModelGeneration != w.Run.ModelGeneration {
			return ErrConflict
		}
		return change(g, m, v)
	})
}

func timeoutRun(g *Group, m *Member, v *Run, now time.Time) {
	v.PendingRemote = nil
	v.State, v.Owner, v.Paused, v.CancelRequested = "timed_out", "", false, true
	v.Result = Result{
		Error: "child execution reached its time limit", Usage: v.Result.Usage, ModelID: v.Result.ModelID,
		ConsumedSequence: v.Result.ConsumedSequence, MessageID: v.Result.MessageID,
	}
	m.closeLogicalClock("expired", now)
	if v.DrainingOwner == "" {
		m.Mail = nil
	}
	publish(g, m, v)
}
