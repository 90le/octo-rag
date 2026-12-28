package octointegration

import (
	"context"
	"errors"
	"strconv"
	"sync"
	"time"

	"github.com/Tencent/WeKnora/internal/agent/collaboration"
	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/google/uuid"
	"golang.org/x/sync/errgroup"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// RelayBatchParent identifies one logical thread of work across recoveries.
// It conveys no authority. Each execution must obtain a fresh local binding.
func RelayBatchParent(tenant uint64, o RelayOrigin, original string) collaboration.Scope {
	key := relayDigest(singleRelayKey("batch", tenant, o, original), o.SessionID, strconv.FormatInt(o.Generation, 10))
	return collaboration.Scope{TenantID: tenant, UserID: "imc:" + key[:32], SessionID: o.SessionID, ID: uuid.NewSHA1(uuid.NameSpaceOID, []byte(key)).String()}
}

// Only opaque references survive restart. Never persist a question, answer,
// access token or channel authority in the scheduler or batch table.
type relayBatchRecord struct {
	TenantID                             uint64
	RequestKey, PlanDigest, Owner, State string
	Deadline, Lease                      int64
}

func (relayBatchRecord) TableName() string { return "octo_relay_batches" }

func (b *RelayBatch) planDigest() string {
	values := []string{RelayBatchParent(b.channel.TenantID, b.origin, b.original).ID, b.agent, b.channel.AccountID, b.channel.ChatID, b.channel.ThreadID}
	for _, job := range b.jobs {
		values = append(values, job.target.ID, strconv.FormatInt(job.target.Revision, 10), job.target.ConnectionRevision, job.question)
	}
	return relayDigest(values...)
}

// A takeover never resets the deadline or accepts a new team. A missing
// delivery receipt requires reconciliation even if no child had an answer.
func (r *relayBatchRecord) claim(ctx context.Context, db *gorm.DB) (bool, error) {
	now := time.Now().Unix()
	r.Lease = now + 30
	q := db.WithContext(ctx).Clauses(clause.OnConflict{DoNothing: true}).Create(r)
	if q.Error != nil || q.RowsAffected == 1 {
		return false, q.Error
	}
	var old relayBatchRecord
	if err := db.WithContext(ctx).Where("tenant_id = ? AND request_key = ?", r.TenantID, r.RequestKey).Take(&old).Error; err != nil {
		return false, err
	}
	if old.PlanDigest != r.PlanDigest {
		return false, ErrRelayDenied
	}
	if old.State != "running" {
		switch old.State {
		case "delivered", "unknown", "cancelled", "failed", "timeout":
			r.State = old.State
		default:
			r.State = "unknown"
		}
		return false, nil
	}
	if old.Deadline > 0 && old.Deadline <= now {
		r.State = "timeout"
		return false, nil
	}
	if old.Lease > now {
		return false, ErrRelayInFlight
	}
	r.Deadline = old.Deadline
	changed := db.WithContext(ctx).Model(&relayBatchRecord{}).
		Where("tenant_id = ? AND request_key = ? AND owner = ? AND state = 'running' AND lease <= ?", r.TenantID, r.RequestKey, old.Owner, now).
		Updates(map[string]any{"owner": r.Owner, "lease": r.Lease})
	if changed.Error != nil {
		return false, changed.Error
	}
	if changed.RowsAffected != 1 {
		return false, ErrRelayInFlight
	}
	return true, nil
}

func (r *relayBatchRecord) live(ctx context.Context, db *gorm.DB) *gorm.DB {
	now := time.Now().Unix()
	return db.WithContext(ctx).Model(&relayBatchRecord{}).
		Where("tenant_id = ? AND request_key = ? AND owner = ? AND state = 'running' AND lease > ? AND (deadline = 0 OR deadline > ?)", r.TenantID, r.RequestKey, r.Owner, now, now)
}

func (r *relayBatchRecord) watch(ctx context.Context, db *gorm.DB, cancel context.CancelFunc) {
	tick := time.NewTicker(8 * time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			if relayChanged(r.live(ctx, db).UpdateColumn("lease", time.Now().Unix()+30)) != nil && ctx.Err() == nil {
				cancel()
				return
			}
		}
	}
}

func (b *RelayBatch) openTurns(ctx context.Context, deadline time.Time, wait time.Duration, recovering bool) error {
	waitSeconds, err := relayWaitSeconds(wait)
	if err != nil {
		return ErrRelayDenied
	}
	var hardMu sync.Mutex
	eg, egCtx := errgroup.WithContext(ctx)
	eg.SetLimit(4)
	for i := range b.jobs {
		eg.Go(func() error {
			j := &b.jobs[i]
			t := j.target
			if recovering {
				var old RelayTurn
				key := relayDigest(t.ID, b.origin.ChannelID, b.origin.ScopeID, b.origin.UserID, b.original)
				err := b.store.db.WithContext(egCtx).Where("tenant_id = ? AND request_key = ?", t.TenantID, key).Take(&old).Error
				if err == nil {
					turn, thread, err := b.store.lookup(egCtx, t.TenantID, b.origin, old.ID)
					legacyTiming := waitSeconds > 0 && turn.WaitSeconds == 0
					if err != nil || turn.OriginalID != b.original ||
						(!legacyTiming && turn.Deadline != unixOrZero(deadline)) ||
						(waitSeconds > 0 && turn.WaitSeconds != 0 && turn.WaitSeconds != waitSeconds) || thread.TargetID != t.ID ||
						thread.TargetRevision != t.Revision || b.store.authorize(egCtx, thread) != nil {
						return ErrRelayDenied
					}
					if legacyTiming {
						if oldDeadline := turn.DeadlineTime(); !oldDeadline.IsZero() {
							hardMu.Lock()
							if b.hard.IsZero() || oldDeadline.Before(b.hard) {
								b.hard = oldDeadline
							}
							hardMu.Unlock()
						}
					}
					switch turn.State {
					case "pending", "waiting", "ready", "asking", "unknown":
						// execute never resends asking/unknown. Confirmed waiting and ready
						// turns retain the native question, cursor and original history.
						j.turn, j.child = turn, thread.SubareaID
						return nil
					default:
						return ErrRelayDenied
					}
				}
				if !errors.Is(err, gorm.ErrRecordNotFound) {
					return err
				}
			}
			var turn RelayTurn
			var child string
			var openErr error
			if waitSeconds > 0 {
				turn, child, openErr = b.store.OpenRelayTurnWithWait(egCtx, t.TenantID, t.ID, t.Revision, b.origin, b.original, deadline, wait)
			} else {
				turn, child, openErr = b.store.OpenRelayTurn(egCtx, t.TenantID, t.ID, t.Revision, b.origin, b.original, deadline)
			}
			if openErr != nil {
				return openErr
			}
			j.turn, j.child = turn, child
			return nil
		})
	}
	return eg.Wait()
}

// Each local collaboration is one-shot. Rebuild it from a newly authenticated
// channel after a crash, without adopting an expired parent lease or grant.
type relayBatchAttempt struct {
	MultiRelayAdapter
	parent, local collaboration.Scope
}

func (a *relayBatchAttempt) RelayConfirmationTime(ctx context.Context, t RelayTarget, questionID string) (time.Time, bool, error) {
	if clock, ok := a.MultiRelayAdapter.(RelayConfirmationClock); ok {
		return clock.RelayConfirmationTime(ctx, t, questionID)
	}
	return time.Time{}, false, nil
}

func (a *relayBatchAttempt) LoadRelayBatch(ctx context.Context, tenant uint64, o RelayOrigin, original string) (RelayBatchInput, error) {
	input, err := a.MultiRelayAdapter.LoadRelayBatch(ctx, tenant, o, original)
	if err != nil || input.Parent != a.parent {
		return RelayBatchInput{}, ErrRelayDenied
	}
	input.Parent = a.local
	return input, nil
}

// RunRelayBatch executes a verified product roster and local retrieval on a
// single channel parent. Re-entry by the trusted inbox uses the original ID,
// a refreshed grant and the existing send claims. No polling daemon is started.
func (s *RelayStore) RunRelayBatch(ctx context.Context, o RelayOrigin, original string, deadline time.Time) (state string, err error) {
	return s.RunRelayBatchWithWait(ctx, o, original, deadline, nil)
}

// RelayBatchWait receives a bitmap of verified task completions in plan
// order, starting with the local retrieval. It may narrow, never expand,
// the set eligible for delivery.
type RelayBatchWait func(context.Context, uint32, int, bool) (uint32, bool, error)

// RunRelayBatchWithWait supports native controls on a live entry-owned batch.
func (s *RelayStore) RunRelayBatchWithWait(ctx context.Context, o RelayOrigin, original string, deadline time.Time, wait RelayBatchWait) (state string, err error) {
	return s.RunRelayBatchWithWaitPolicy(ctx, o, original, deadline, 0, wait)
}

// RunRelayBatchWithWaitPolicy assigns each product request its own wait clock.
// hardDeadline may be zero: no root or batch duration is inferred from it.
func (s *RelayStore) RunRelayBatchWithWaitPolicy(ctx context.Context, o RelayOrigin, original string, hardDeadline time.Time, waitDuration time.Duration, wait RelayBatchWait) (state string, err error) {
	channel := types.ChannelCollaborationFromContext(ctx)
	adapter, ok := s.auth.(MultiRelayAdapter)
	cfg := types.CollaborationConfigFromContext(ctx)
	waitSeconds, waitErr := relayWaitSeconds(waitDuration)
	if !ok || channel == nil || channel.TenantID == 0 || channel.Platform != "octo" || channel.Reauthorize == nil ||
		channel.ChannelID != o.ChannelID || channel.ScopeID != o.ScopeID || channel.SessionID != o.SessionID || channel.SenderID != o.UserID ||
		collaboration.FromContext(ctx) != nil || !validID(original) || (cfg != nil && (cfg.Mode == types.CollaborationModeOff || len(cfg.Members) > 0)) ||
		!validID(o.ChannelID) || !validID(o.ScopeID) || !validID(o.UserID) || !validID(o.SessionID) || o.Generation < 1 ||
		waitErr != nil || (hardDeadline.IsZero() && waitSeconds == 0) ||
		(!hardDeadline.IsZero() && (hardDeadline.Unix() <= time.Now().Unix() || hardDeadline.After(time.Now().Add(types.MaxCollaborationTimeoutSeconds*time.Second)))) ||
		ctx.Err() != nil || channel.Reauthorize(ctx) != nil {
		return "", ErrRelayDenied
	}
	deadline := hardDeadline
	tenant := channel.TenantID
	parent := RelayBatchParent(tenant, o, original)
	local := parent
	local.ID = uuid.NewString()
	local.UserID = "imc:" + relayDigest(parent.UserID, local.ID)[:32]
	attempt := &relayBatchAttempt{MultiRelayAdapter: adapter, parent: parent, local: local}
	scoped := &RelayStore{db: s.db, auth: attempt}
	var batch *RelayBatch
	var workDeadline time.Time
	collection, stopCollection := context.WithCancel(ctx)
	defer stopCollection()
	rt := collaboration.New(collaboration.NewStore(s.db), func(ctx context.Context, w collaboration.Work) (collaboration.Result, error) {
		var cancel context.CancelFunc
		if workDeadline.IsZero() {
			ctx, cancel = context.WithCancel(ctx)
		} else {
			ctx, cancel = context.WithDeadline(ctx, workDeadline)
		}
		defer cancel()
		if collection.Err() != nil {
			return collaboration.Result{}, collection.Err()
		}
		detach := context.AfterFunc(collection, cancel)
		defer detach()
		return batch.Run(ctx, w)
	})
	binding, err := rt.AcquireLocalParent(ctx, local)
	if err != nil {
		return "", err
	}
	defer binding.End(false)
	runCfg := cfg
	if waitDuration > 0 && cfg != nil {
		copyCfg := *cfg
		// The per-request external wait is not the internal team's execution
		// timeout. Internal members follow the root policy independently.
		copyCfg.TimeoutSeconds = 0
		runCfg = &copyCfg
	}
	if err = rt.ConfigureLocal(ctx, local, binding.ParentOwner, runCfg); err != nil {
		return "", err
	}
	ctx, stop := binding.Start(collaboration.WithBinding(ctx, binding))
	defer stop()
	batch, err = scoped.planRelayBatch(ctx, o, original, hardDeadline, waitDuration)
	if err != nil {
		return "", err
	}
	record := relayBatchRecord{TenantID: tenant, RequestKey: singleRelayKey("batch", tenant, o, original), PlanDigest: batch.planDigest(), Deadline: unixOrZero(hardDeadline), State: "running", Owner: local.ID}
	recovering, err := record.claim(ctx, s.db)
	if err != nil {
		return "", err
	}
	if record.State != "running" {
		return record.State, nil
	}
	if record.Deadline > 0 {
		deadline = time.Unix(record.Deadline, 0)
		batch.hard = deadline
	} else {
		deadline = time.Time{}
	}
	// Reserve time to reread native evidence, reauthorize and deliver a partial
	// answer even when the local retriever or a product misses its deadline.
	if !deadline.IsZero() {
		workDeadline = deadline.Add(-max(time.Second, time.Until(deadline)/10))
	}
	// Stop cancels both the collection phase and any in-progress Lead delivery.
	deliveryParent, stopParent := context.WithCancelCause(ctx)
	defer stopParent(nil)
	var cancel context.CancelFunc
	if deadline.IsZero() {
		ctx, cancel = context.WithCancel(deliveryParent)
	} else {
		ctx, cancel = context.WithDeadline(deliveryParent, deadline)
	}
	defer cancel()
	if channel.Bind != nil {
		channel.Bind(types.ChannelCollaborationControl{Stop: func(context.Context) error { stopParent(NewRelayNotSent("stop")); return nil }})
	}
	monitor, halt := context.WithCancel(ctx)
	stopped := make(chan struct{})
	stopping := false
	finished := false
	go func() {
		defer close(stopped)
		record.watch(monitor, s.db, cancel)
	}()
	defer func() {
		halt()
		<-stopped
		// Delivery may have returned early with other members still running.
		// Only a successful Finish proves the whole local group is settled.
		if !finished || err != nil {
			stopCollection()
			final, done := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			cause := err
			if cause == nil {
				cause = context.Cause(ctx)
			}
			switch {
			case stopping || relayStoppedBeforeDispatch(cause) || relayStoppedBeforeDispatch(context.Cause(ctx)):
				cause = nil
			case cause == nil && state == "unknown":
				cause = collaboration.ErrRemoteUnknown
			case cause == nil:
				// Early delivery can leave unselected work to interrupt.
				cause = context.Canceled
			}
			cancelErr := rt.CancelChannel(final, local, cause)
			drainErr := rt.DrainLocal(final, local)
			done()
			state, err = relayBatchCleanupResult(ctx, state, err, cancelErr, drainErr)
		}
		if state == "" {
			var notSent *RelayNotSentError
			switch {
			case errors.As(err, &notSent) && notSent.StoppedBeforeDispatch():
				state = "cancelled"
			case ctx.Err() == context.DeadlineExceeded:
				state = "timeout"
			case ctx.Err() == context.Canceled:
				state = "cancelled"
			default:
				state = "failed"
			}
		}
		cancel()
		final, done := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer done()
		result := s.db.WithContext(final).Model(&relayBatchRecord{}).
			Where("tenant_id = ? AND request_key = ? AND owner = ? AND state IN ?", tenant, record.RequestKey, record.Owner, []string{"running", "sending"}).
			UpdateColumn("state", state)
		if e := relayChanged(result); e != nil {
			state, err = "unknown", e
			return
		}
		cancelReady := errors.Is(err, ErrRelayRevoked) ||
			(errors.Is(err, ErrRelayDenied) && !errors.Is(err, ErrRelayNotSent)) ||
			stopping || relayStoppedBeforeDispatch(err)
		batch.close(final, cancelReady)
	}()
	if progress := channel.Progress; progress != nil {
		batch.channel.Progress = func(v types.ChannelCollaborationStatus) {
			v.GroupID = parent.ID
			progress(v)
		}
	}
	if err = batch.openTurns(ctx, deadline, waitDuration, recovering); err != nil {
		return "", err
	}
	if err = batch.Spawn(ctx); err != nil {
		return "", err
	}
	ticker := time.NewTicker(rt.Poll)
	defer ticker.Stop()
	var revision int64
	var states map[string]string
	var selected map[string]string
	var complete bool
	stopGrace := min(2*time.Second, max(500*time.Millisecond, 4*rt.Poll))
	var lastReady uint32
	var lastComplete bool
	var lastWaitCheck time.Time
	requests := batch.requests()
	for {
		rt.TickLocal(ctx, local)
		g, e := rt.Store.Read(ctx, local)
		if e != nil {
			return "", e
		}
		if g.Revision != revision {
			revision = g.Revision
			states, complete, e = batch.snapshot(ctx)
			if e != nil {
				return "", e
			}
			if complete && wait == nil {
				break
			}
		}
		if wait != nil {
			var ready uint32
			for i, req := range requests {
				if states[req.Name] == "succeeded" {
					ready |= 1 << i
				}
			}
			// Throttle idle inbox/window reads to 1s while reacting immediately
			// to readiness or completion transitions.
			if lastWaitCheck.IsZero() || ready != lastReady || complete != lastComplete || time.Since(lastWaitCheck) >= time.Second {
				lastReady, lastComplete, lastWaitCheck = ready, complete, time.Now()
				mask, finish, e := wait(ctx, ready, len(batch.jobs), complete)
				if e != nil {
					if relayStoppedBeforeDispatch(e) {
						stopping = true
						stopCollection()
						if e = waitRelayBatchStop(ctx, rt, local, stopGrace, ticker.C); e != nil {
							return "", e
						}
						return "cancelled", nil
					}
					if errors.Is(e, context.Canceled) {
						stopParent(e)
					}
					return "", e
				}
				if mask&^ready != 0 {
					return "", ErrRelayDenied
				}
				if finish {
					stopCollection()
					selected = make(map[string]string, len(requests))
					for i, r := range requests {
						if mask&(1<<i) != 0 {
							selected[r.Name] = "succeeded"
						}
					}
					break
				}
			}
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-ticker.C:
		}
	}
	halt()
	<-stopped
	if err = relayChanged(record.live(ctx, s.db).UpdateColumn("state", "sending")); err != nil {
		return "", err
	}
	// The persisted sending claim is single-use. A takeover cannot enter
	// this branch for a batch which has already begun final delivery.
	if selected != nil && !recovering {
		state, err = batch.deliverSelected(ctx, deliveryParent, selected)
	} else if !recovering {
		state, err = batch.deliver(ctx, deliveryParent)
	} else {
		state, err = batch.Deliver(ctx)
	}
	if state == "delivered" {
		if group, e := rt.Store.Read(ctx, local); e == nil {
			finished, _ = rt.Finish(ctx, local, group.NextSequence)
		}
	}
	return state, err
}

// Background cleanup cannot invalidate a confirmed delivery receipt.
func relayBatchCleanupResult(ctx context.Context, state string, err error, cleanupErrors ...error) (string, error) {
	for _, cleanupErr := range cleanupErrors {
		if cleanupErr == nil || errors.Is(cleanupErr, collaboration.ErrClosed) {
			continue
		}
		if state == "delivered" {
			logger.Warnf(ctx, "[Relay] local worker cleanup failed after confirmed delivery: %v", cleanupErr)
			continue
		}
		state = "unknown"
		err = errors.Join(err, cleanupErr)
	}
	return state, err
}

func relayGroupSettled(g *collaboration.Group) bool {
	tasks := g.StatusView().Tasks
	if len(tasks) == 0 {
		return false
	}
	for _, task := range tasks {
		switch task.Status {
		case "succeeded", "failed", "cancelled", "timed_out", "interrupted", "taken_over":
		default:
			return false
		}
	}
	return true
}

// Allow cooperative workers a short grace period. The caller always fences
// remaining local work in its cleanup, even if the parent has been cancelled.
func waitRelayBatchStop(ctx context.Context, rt *collaboration.Runtime, local collaboration.Scope, grace time.Duration, ticks <-chan time.Time) error {
	deadline := time.Now().Add(grace)
	stopCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), grace+5*time.Second)
	defer cancel()
	if err := rt.CancelChannel(stopCtx, local, nil); err != nil {
		return err
	}
	for {
		rt.TickLocal(stopCtx, local)
		group, err := rt.Store.Read(stopCtx, local)
		if err != nil {
			return err
		}
		if relayGroupSettled(group) || !time.Now().Before(deadline) {
			return nil
		}
		select {
		case <-stopCtx.Done():
			return stopCtx.Err()
		case <-ticks:
		}
	}
}
