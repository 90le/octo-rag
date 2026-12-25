package collaboration

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"time"
)

const (
	remoteBackoffBase = 500 * time.Millisecond
	remoteBackoffMax  = 8 * time.Second
)

func remoteBackoffDelay(attempt int) time.Duration {
	if attempt <= 0 {
		return remoteBackoffBase
	}
	if attempt >= 4 {
		return remoteBackoffMax
	}
	return min(remoteBackoffBase<<attempt, remoteBackoffMax)
}

func remotePollKey(h ExecutionHandle) string {
	return fmt.Sprintf("%s:%d", h.RunID, h.Attempt)
}

func (r *Runtime) nextRemoteBackoff(h ExecutionHandle) time.Duration {
	key := remotePollKey(h)
	counter := &atomic.Int64{}
	if actual, loaded := r.remotePolls.LoadOrStore(key, counter); loaded {
		counter = actual.(*atomic.Int64)
	}
	step := int(counter.Add(1) - 1)
	return remoteBackoffDelay(step)
}

func (r *Runtime) clearRemoteBackoff(h ExecutionHandle) {
	r.remotePolls.Delete(remotePollKey(h))
}

// A receipt can arrive between native submission and the worker's wait CAS.
// Keep it private until the sender confirms the exact same turn and receipt.
type remoteEnvelope struct {
	Handle ExecutionHandle
	Result Result
}

func remoteWork(g *Group, m *Member, v *Run) Work {
	memberCopy := *m
	memberCopy.Runs, memberCopy.Mail = nil, nil
	run := *v
	run.PendingRemote = nil
	if v.Remote != nil {
		h := *v.Remote
		run.Remote = &h
	}
	return Work{Scope: g.Scope, Member: memberCopy, Run: run}
}

func validRemotePlan(g *Group, v *Run) bool {
	return v.Remote != nil && (g.PlanRevision == v.Remote.PlanRevision ||
		g.PlanRevision > 0 && v.AcceptedPlanRevision == g.PlanRevision)
}

// A transport can supply a receipt and shorten the deadline but cannot
// replace a previously confirmed destination, attempt, question or cursor.
func (h ExecutionHandle) matches(base *ExecutionHandle) bool {
	return base != nil && h.RequestID == base.RequestID && h.MemberID == base.MemberID && h.RunID == base.RunID &&
		h.Attempt == base.Attempt && h.PlanRevision == base.PlanRevision && h.Cursor >= base.Cursor &&
		!base.Deadline.IsZero() && !h.Deadline.IsZero() && !h.Deadline.After(base.Deadline) &&
		boundedRef(h.TurnID) && boundedRef(h.Receipt) &&
		(h.Digest == "" || boundedRef(h.Digest)) &&
		(base.Receipt == "" || (h.TurnID == base.TurnID && h.Receipt == base.Receipt && (base.Digest == "" || base.Digest == h.Digest)))
}

// A verified member answer and a fixed-team handoff share the native
// aggregate envelope, independent of ordinary tool output limits.
const memberAnswerBytes = 256 << 10

// An adapter can return text and evidence. It has no artifact, prompt,
// approval, accounting or final-delivery authority.
func remoteAnswer(value Result) Result {
	if value.Truncated || len(value.Answer) > memberAnswerBytes || len(value.Evidence) > 64<<10 {
		return Result{Truncated: true}
	}
	return Result{Answer: value.Answer, Evidence: value.Evidence}
}

func finishRemote(g *Group, m *Member, v *Run, status string, reply Result, reason string) {
	v.State, v.Owner, v.RetrySafe, v.PendingRemote = status, "", false, nil
	v.Result = remoteAnswer(reply)
	v.Result.Error = reason
	m.closeLogicalClock(status, time.Now())
	publish(g, m, v)
	v.Result.Answer = ""
	if status != "succeeded" && v.StepID != "" && g.Status == "active" {
		g.failPlanDependents(v.StepID, time.Now())
	}
	settle(g)
}

// stopRemoteRequest ends only the single remote request. It deliberately
// leaves Member.Clock untouched: the remote transport deadline is not a
// logical task limit and must neither expire nor extend that timer.
func stopRemoteRequest(g *Group, m *Member, v *Run, status, reason string) {
	v.PendingRemote = nil
	v.State, v.Owner, v.Paused, v.CancelRequested, v.RetrySafe = status, "", false, true, false
	v.Result = Result{
		Error:            reason,
		Usage:            v.Result.Usage,
		ModelID:          v.Result.ModelID,
		ConsumedSequence: v.Result.ConsumedSequence,
		MessageID:        v.Result.MessageID,
	}
	if v.DrainingOwner == "" {
		m.Mail = nil
	}
	publish(g, m, v)
	v.Result.Answer = ""
	if v.StepID != "" && g.Status == "active" {
		g.failPlanDependents(v.StepID, time.Now())
	}
	settle(g)
}

func expireRemoteRequest(g *Group, m *Member, v *Run) {
	stopRemoteRequest(g, m, v, "timed_out",
		"remote request reached its time limit; outcome requires reconciliation")
}

var errRemoteDeadline = errors.New("remote request reached its confirmed deadline")

type remoteDeadlineError struct{}

func (remoteDeadlineError) Error() string { return errRemoteDeadline.Error() }

func (remoteDeadlineError) Unwrap() []error {
	return []error{errRemoteDeadline, context.DeadlineExceeded}
}

// RemoteDeadlineExceeded marks a timeout proven by a persisted third-party
// request deadline. It is distinct from an ordinary local model, provider or
// tool timeout and may be classified as a timed-out delegation.
func RemoteDeadlineExceeded() error { return remoteDeadlineError{} }

type preSendStopped interface {
	StoppedBeforeDispatch() bool
}

func stoppedBeforeDispatch(err error) bool {
	var stopped preSendStopped
	return errors.Is(err, ErrStoppedBeforeDispatch) || errors.As(err, &stopped) && stopped.StoppedBeforeDispatch()
}

func applyDispatch(g *Group, m *Member, v *Run, result Result, err error, now time.Time) error {
	if v.CancelRequested || g.Status != "active" || !validRemotePlan(g, v) {
		status := "interrupted"
		if g.Status != "active" {
			status = "cancelled"
		}
		finishRemote(g, m, v, status, Result{}, "")
		return nil
	}
	if m.expired(v, now) {
		timeoutRun(g, m, v, now)
		return nil
	}
	// Tick may not have persisted the remote timeout before the executor
	// returns. The durable absolute remote deadline is authoritative, so a
	// deadline/cancellation race is classified as the request timing out,
	// not as an ordinary failed delegation.
	if v.Remote != nil && !v.Remote.Deadline.IsZero() && !now.Before(v.Remote.Deadline) &&
		(errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled)) &&
		!v.CancelRequested && g.Status == "active" {
		expireRemoteRequest(g, m, v)
		return nil
	}
	if result.Uncertain || errors.Is(err, ErrRemoteUnknown) {
		finishRemote(g, m, v, "needs_attention", Result{}, ErrRemoteUnknown.Error())
		return nil
	}
	if stoppedBeforeDispatch(err) {
		finishRemote(g, m, v, "cancelled", Result{}, "")
		return nil
	}
	if err != nil {
		finishRemote(g, m, v, "failed", Result{}, "product delegation unavailable")
		return nil
	}
	if result.Remote == nil || !result.Remote.matches(v.Remote) || result.Suspended || result.Error != "" {
		finishRemote(g, m, v, "needs_attention", Result{}, ErrRemoteUnknown.Error())
		return nil
	}
	h := *result.Remote
	v.Remote = &h
	if !now.Before(h.Deadline) {
		expireRemoteRequest(g, m, v)
		return nil
	}
	v.State, v.Owner, v.Lease = "waiting", "", time.Time{}
	if early := v.PendingRemote; early != nil && !early.Handle.matches(&h) {
		v.PendingRemote = nil
	}
	if strings.TrimSpace(result.Answer) != "" {
		v.PendingRemote = &remoteEnvelope{h, remoteAnswer(result)}
	}
	return nil
}

func (r *Runtime) remoteRun(g *Group, h ExecutionHandle) (*Member, *Run, error) {
	m, err := member(g, h.MemberID)
	if err != nil || m.ID != h.MemberID || m.Target.Kind != MemberOctoProduct ||
		!r.IsLocal(g) || g.Rebinding || g.Status != "active" || localParentExpired(g, time.Now()) {
		return nil, nil, ErrScope
	}
	v := current(m)
	now := time.Now()
	if v == nil || v.ID != h.RunID || v.Attempt != h.Attempt || !validRemotePlan(g, v) ||
		(v.State != "waiting" && v.State != "running") || v.CancelRequested || g.DeadlineReached(now) ||
		m.expired(v, now) || !h.matches(v.Remote) ||
		h.Deadline.IsZero() || !now.Before(h.Deadline) {
		return nil, nil, ErrConflict
	}
	return m, v, nil
}

// ResolveRemote accepts an authenticated, normalized native result. Late
// callbacks cannot create a follow-up, change a plan or replace an earlier
// completion. A paused result is checked again on resume.
func (r *Runtime) ResolveRemote(ctx context.Context, s Scope, h ExecutionHandle, reply Result) error {
	if reply.Suspended || reply.Uncertain || reply.Error != "" || strings.TrimSpace(reply.Answer) == "" {
		return ErrScope
	}
	g, err := r.Store.Read(ctx, s)
	if err != nil {
		return err
	}
	m, v, err := r.remoteRun(g, h)
	if err != nil {
		return err
	}
	ex := r.executor(m.Target.Kind)
	if ex == nil || ex.Capabilities(ctx, remoteWork(g, m, v)) != nil || ctx.Err() != nil {
		return ErrScope
	}
	return r.storeReply(ctx, s, g.ParentOwner, g.PlanRevision, h, reply, "")
}

func (r *Runtime) storeReply(ctx context.Context, s Scope, parent string, plan int64, h ExecutionHandle, reply Result, lookupOwner string) error {
	return r.Store.Change(ctx, s, func(g *Group) error {
		m, v, err := r.remoteRun(g, h)
		if err != nil {
			return err
		}
		if g.ParentOwner != parent || g.PlanRevision != plan || (lookupOwner != "" &&
			(v.Owner != lookupOwner || !time.Now().Before(v.Lease))) {
			return ErrConflict
		}
		if v.State == "running" || v.Paused {
			if v.State == "running" && !time.Now().Before(v.Lease) {
				return ErrConflict
			}
			if v.PendingRemote == nil {
				v.PendingRemote = &remoteEnvelope{h, remoteAnswer(reply)}
			}
			if v.State == "waiting" {
				v.Owner, v.Lease = "", time.Time{}
			}
			return nil
		}
		if queued := v.PendingRemote; queued != nil {
			h, reply = queued.Handle, queued.Result
			if !h.matches(v.Remote) || h.Deadline.IsZero() || !time.Now().Before(h.Deadline) {
				return ErrConflict
			}
		}
		v.Remote = &h
		if remoteAnswer(reply).Truncated {
			finishRemote(g, m, v, "failed", Result{}, "incomplete product response")
		} else {
			finishRemote(g, m, v, "succeeded", reply, "")
		}
		return nil
	})
}

// Lookup has its own read lease; a waiting child never occupies an execution
// slot. A failed read can be repeated, a send never can. Wakeup notifications
// stay continuously subscribed across backoff intervals so pushes never hit a
// blind unsubscribed sleep window.
func (r *Runtime) lookup(ctx context.Context, w Work) {
	if w.Run.Remote == nil {
		return
	}
	h := *w.Run.Remote
	if h.Deadline.IsZero() || w.Run.Lease.IsZero() {
		return
	}
	limit := h.Deadline
	ctx, cancel := context.WithDeadline(ctx, limit)
	defer cancel()
	g, err := r.Store.Read(ctx, w.Scope)
	if err != nil {
		return
	}
	m, v, err := r.remoteRun(g, h)
	if err != nil || v.State != "waiting" || v.Owner != w.Run.Owner || ctx.Err() != nil {
		return
	}
	clearLookupLease := func() {
		_ = r.Store.Change(ctx, w.Scope, func(now *Group) error {
			_, run, check := r.remoteRun(now, h)
			if check != nil || now.ParentOwner != g.ParentOwner || run.Owner != w.Run.Owner {
				return ErrConflict
			}
			run.Owner, run.Lease = "", time.Time{}
			return nil
		})
	}
	if v.Paused {
		clearLookupLease()
		return
	}
	ex := r.executor(m.Target.Kind)
	currentParent, currentPlan := g.ParentOwner, g.PlanRevision
	lease := w.Run.Lease
	early := v.PendingRemote
	w.Run.Remote = &h
	// Only subscribe to keys actively published by the inbound WS adapter
	// (h.TurnID is published by octo inbox for waiting turns).
	wakeCh, stopWake := SubscribeRemoteWakeup(h.TurnID)
	defer stopWake()
	groupWake, stopGroupWake := r.Store.wakeups.listen(w.Scope, w.Run.Owner)
	defer stopGroupWake()

	renewLease := func() bool {
		if r.Lease <= 0 || !r.renewalDue(lease, time.Now()) {
			return true
		}
		paused := false
		renewErr := r.Store.changeRuntime(ctx, w.Scope, func(now *Group) error {
			_, run, e := r.remoteRun(now, h)
			if e != nil {
				return e
			}
			if now.ParentOwner != currentParent || now.PlanRevision != currentPlan ||
				run.Owner != w.Run.Owner || run.State != "waiting" || !time.Now().Before(run.Lease) {
				return ErrConflict
			}
			if run.Paused {
				paused = true
				return errRuntimeNoChange
			}
			at := time.Now()
			if !r.renewalDue(run.Lease, at) {
				lease = run.Lease
				return errRuntimeNoChange
			}
			run.Lease = at.Add(r.Lease)
			lease = run.Lease
			return nil
		})
		if errors.Is(renewErr, errRuntimeNoChange) {
			renewErr = nil
		}
		if paused {
			clearLookupLease()
			return false
		}
		return renewErr == nil
	}

	var (
		result  Result
		backoff time.Duration
	)
pollLoop:
	for {
		result, err = lookupResult(ctx, ex, w, early)
		if ctx.Err() != nil {
			r.clearRemoteBackoff(h)
			if !h.Deadline.IsZero() && !time.Now().Before(h.Deadline) {
				r.expireRemoteLookup(w, h, currentParent, currentPlan)
			}
			return
		}
		if err == nil && !result.Uncertain && strings.TrimSpace(result.Answer) != "" && result.Error == "" && !result.Suspended {
			r.clearRemoteBackoff(h)
			if result.Remote != nil {
				h = *result.Remote
			}
			_ = r.storeReply(ctx, w.Scope, currentParent, currentPlan, h, result, w.Run.Owner)
			return
		}
		// Terminal lookup outcomes finish immediately without backing off.
		if errors.Is(err, ErrScope) || result.Uncertain || errors.Is(err, ErrRemoteUnknown) ||
			(err == nil && (result.Remote == nil || !result.Remote.matches(w.Run.Remote) || result.Suspended || result.Error != "")) {
			r.clearRemoteBackoff(h)
			break
		}
		// Persist a cursor advance only when the handle actually changed.
		if err == nil && result.Remote != nil && w.Run.Remote != nil && *result.Remote != *w.Run.Remote && early == nil {
			nextHandle := *result.Remote
			persistErr := r.Store.Change(ctx, w.Scope, func(now *Group) error {
				_, run, e := r.remoteRun(now, nextHandle)
				if e != nil {
					return e
				}
				if now.ParentOwner != currentParent || now.PlanRevision != currentPlan ||
					run.Owner != w.Run.Owner || run.State != "waiting" || !time.Now().Before(run.Lease) {
					return ErrConflict
				}
				if run.PendingRemote == nil {
					run.Remote = &nextHandle
				}
				return nil
			})
			if persistErr != nil {
				r.clearRemoteBackoff(h)
				if !h.Deadline.IsZero() && !time.Now().Before(h.Deadline) {
					r.expireRemoteLookup(w, h, currentParent, currentPlan)
				}
				return
			}
			h = nextHandle
			w.Run.Remote = &h
		}
		backoff = r.nextRemoteBackoff(h)
		remaining := time.Until(limit)
		if remaining <= 0 {
			break
		}
		waitFor := min(backoff, remaining)
		if r.Lease > 0 {
			if r.renewalDue(lease, time.Now()) && !renewLease() {
				r.clearRemoteBackoff(h)
				if !h.Deadline.IsZero() && !time.Now().Before(h.Deadline) {
					r.expireRemoteLookup(w, h, currentParent, currentPlan)
				}
				return
			}
			if untilRenew := time.Until(lease.Add(-r.Lease * 2 / 3)); untilRenew > 0 && untilRenew < waitFor {
				waitFor = untilRenew
			}
		}
		waitEnd := time.Now().Add(waitFor)
		for {
			left := time.Until(waitEnd)
			if left <= 0 {
				if !renewLease() {
					r.clearRemoteBackoff(h)
					if !h.Deadline.IsZero() && !time.Now().Before(h.Deadline) {
						r.expireRemoteLookup(w, h, currentParent, currentPlan)
					}
					return
				}
				continue pollLoop
			}
			timer := time.NewTimer(left)
			select {
			case <-ctx.Done():
				timer.Stop()
				r.clearRemoteBackoff(h)
				if !h.Deadline.IsZero() && !time.Now().Before(h.Deadline) {
					r.expireRemoteLookup(w, h, currentParent, currentPlan)
				}
				return
			case <-wakeCh:
				timer.Stop()
				// An external wakeup hint arrived; re-check lookupResult immediately.
				r.clearRemoteBackoff(h)
				continue pollLoop
			case <-groupWake:
				timer.Stop()
				_, cur, readErr := r.Store.readParts(ctx, w.Scope, 0, true)
				if readErr != nil {
					r.clearRemoteBackoff(h)
					return
				}
				_, run, checkErr := r.remoteRun(cur, h)
				if checkErr != nil || cur.ParentOwner != currentParent || cur.PlanRevision != currentPlan ||
					run.State != "waiting" || run.Owner != w.Run.Owner {
					r.clearRemoteBackoff(h)
					if !h.Deadline.IsZero() && !time.Now().Before(h.Deadline) {
						r.expireRemoteLookup(w, h, currentParent, currentPlan)
					}
					return
				}
				if run.Paused {
					r.clearRemoteBackoff(h)
					clearLookupLease()
					return
				}
				lease = run.Lease
				if run.PendingRemote != nil {
					early = run.PendingRemote
					continue pollLoop
				}
			case <-timer.C:
				if !renewLease() {
					r.clearRemoteBackoff(h)
					if !h.Deadline.IsZero() && !time.Now().Before(h.Deadline) {
						r.expireRemoteLookup(w, h, currentParent, currentPlan)
					}
					return
				}
				continue pollLoop
			}
		}
	}
	_ = r.Store.Change(ctx, w.Scope, func(now *Group) error {
		m, v, e := r.remoteRun(now, h)
		if e != nil {
			return e
		}
		if now.ParentOwner != currentParent || now.PlanRevision != currentPlan || v.Owner != w.Run.Owner ||
			v.State != "waiting" || !time.Now().Before(v.Lease) {
			return ErrConflict
		}
		nextDelay := backoff
		if nextDelay <= 0 {
			nextDelay = remoteBackoffBase
		}
		v.Owner, v.Lease = "", time.Now().Add(nextDelay)
		if v.Remote != nil && !v.Remote.Deadline.IsZero() && !time.Now().Before(v.Remote.Deadline) &&
			!v.CancelRequested && now.Status == "active" {
			expireRemoteRequest(now, m, v)
			return nil
		}
		switch {
		case v.Paused:
			v.Lease = time.Time{}
			return nil
		case errors.Is(err, ErrScope):
			finishRemote(now, m, v, "failed", Result{}, "product authorization no longer valid")
		case result.Uncertain || errors.Is(err, ErrRemoteUnknown):
			finishRemote(now, m, v, "needs_attention", Result{}, ErrRemoteUnknown.Error())
		case err != nil: // transient read errors retain the confirmed cursor.
			return nil
		case result.Remote == nil || !result.Remote.matches(v.Remote) || result.Suspended || result.Error != "":
			finishRemote(now, m, v, "needs_attention", Result{}, ErrRemoteUnknown.Error())
		default:
			if v.PendingRemote == nil {
				v.Remote = result.Remote
			}
		}
		return nil
	})
}

// expireRemoteLookup records the durable request timeout even when the read
// context ended before Tick could run. A short fresh context preserves the
// terminal CAS without extending the remote deadline.
func (r *Runtime) expireRemoteLookup(w Work, h ExecutionHandle, parent string, plan int64) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(context.Background()), 5*time.Second)
	defer cancel()
	_ = r.Store.Change(ctx, w.Scope, func(g *Group) error {
		m, err := member(g, h.MemberID)
		if err != nil || g.ParentOwner != parent || g.PlanRevision != plan || g.Status != "active" {
			return ErrConflict
		}
		v := current(m)
		if v == nil || v.ID != h.RunID || v.Attempt != h.Attempt || v.State != "waiting" ||
			v.Owner != w.Run.Owner || v.Paused || v.CancelRequested || v.Remote == nil ||
			!h.matches(v.Remote) || h.Deadline.IsZero() || time.Now().Before(v.Remote.Deadline) {
			return ErrConflict
		}
		expireRemoteRequest(g, m, v)
		return nil
	})
}

func lookupResult(ctx context.Context, ex MemberExecutor, w Work, early *remoteEnvelope) (reply Result, err error) {
	defer func() {
		if recover() != nil {
			reply, err = Result{}, ErrRemoteUnknown
		}
	}()
	// Pre-lookup capability check blocks invoking Lookup after revocation.
	if ex == nil || ex.Capabilities(ctx, w) != nil {
		return Result{}, ErrScope
	}
	if early != nil {
		reply = early.Result
		reply.Remote = &early.Handle
		return reply, nil
	}
	reply, err = ex.Lookup(ctx, w)
	// Post-lookup capability verification guards any answer or handle update
	// before trusting it, while skipping the duplicate call on unchanged empty polls.
	handleChanged := reply.Remote != nil && (w.Run.Remote == nil || *reply.Remote != *w.Run.Remote)
	if err == nil && (strings.TrimSpace(reply.Answer) != "" || handleChanged) && ex.Capabilities(ctx, w) != nil {
		return Result{}, ErrScope
	}
	return reply, err
}

// Never report a remote recall merely because a local run was stopped.
func (r *Runtime) cancelRemote(ctx context.Context, w Work) {
	if w.Run.Remote == nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	g, err := r.Store.Read(ctx, w.Scope)
	if err != nil || !r.IsLocal(g) || g.Rebinding || localParentExpired(g, time.Now()) {
		return
	}
	outcome := "unknown"
	ex := r.executor(w.Member.Target.Kind)
	if ex != nil && ex.Capabilities(ctx, w) == nil {
		if err := ex.Cancel(ctx, w); err == nil {
			outcome = "cancelled"
		} else if errors.Is(err, ErrCancelUnsupported) {
			outcome = "local_only"
		}
	}
	_ = r.Store.Change(ctx, w.Scope, func(now *Group) error {
		m, err := member(now, w.Member.ID)
		if err != nil || now.ParentOwner != g.ParentOwner {
			return ErrConflict
		}
		v := current(m)
		if v == nil || v.ID != w.Run.ID {
			// The revision may already have reopened this member. Record the
			// cancel outcome on the exact displaced attempt for accounting.
			v = findRun(m, w.Run.ID)
		}
		if v == nil || !v.CancelRequested || v.RemoteCancel != "" {
			return ErrConflict
		}
		v.RemoteCancel = outcome
		return nil
	})
}
