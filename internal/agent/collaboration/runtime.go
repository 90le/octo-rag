package collaboration

import (
	"context"
	"errors"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/google/uuid"
)

var taskName = regexp.MustCompile(`^[a-z][a-z0-9_]{0,47}$`)

const (
	closedBeforeExecutionError = "child prompt closed before the tool ran; followup_task can continue this child"
	uncertainExecutionError    = "child prompt closed or execution outcome uncertain; not replayed"
)

// heartbeatInterval is how often an owner checks for cancellation. Checks read
// the aggregate; renewals write it only when renewalDue.
func (r *Runtime) heartbeatInterval() time.Duration {
	return min(max(r.Poll, time.Second), r.Lease/3)
}

// renewalDue reports whether a lease has used a third of its duration.
func (r *Runtime) renewalDue(lease, now time.Time) bool {
	return lease.Sub(now) < r.Lease*2/3
}

// promptClosedBeforeExecution reports a prompt that ended while the tool had
// not started. A running turn can still have an uncertain side effect.
func promptClosedBeforeExecution(status, runState string) bool {
	switch status {
	case "expired", "canceled", "superseded":
		return runState != "running"
	default:
		return false
	}
}

// Work is a claimed child execution with its scope and ownership lease.
type Work struct {
	Scope  Scope
	Member Member
	Run    Run
}

// Runner executes claimed child work and returns its durable outcome.
type Runner func(context.Context, Work) (Result, error)

// Runtime schedules durable child work and recovers waiting parent executions.
type Runtime struct {
	Store       *Store
	Run         Runner
	WakeParent  func(context.Context, *Binding, []byte) error
	Reconcile   func(context.Context, *Group) error
	ParentInput func(context.Context, Scope, string) (bool, error)
	// Prune bounds durable storage; it runs every PruneInterval.
	Prune         func(context.Context) error
	PruneInterval time.Duration
	WebModelLimit int
	EntryReserve  int
	Poll          time.Duration
	Lease         time.Duration
	// RemoteRequestTimeout bounds one remote transport request. It is
	// independent of the member's logical task clock.
	RemoteRequestTimeout time.Duration
	// Concurrency bounds running children per group; MaxRunning bounds the
	// child executions in this Runtime across groups, excluding provider
	// cooldowns. Durable run leases still bound group-level concurrency.
	Concurrency int
	MaxRunning  int
	// SchedulingUser optionally supplies a stable opaque actor for a native
	// scope. It must not grant permissions or change the scope used for I/O.
	SchedulingUser func(Scope) string
	fair           fairScheduler
	mu             sync.Mutex
	cancel         context.CancelFunc
	done           chan struct{}
	workers        sync.WaitGroup
	running        atomic.Int64
	instanceID     string
	executors      sync.Map // MemberKind -> MemberExecutor, registered once at startup
	lookups        atomic.Int64
}

// New constructs a runtime with bounded concurrency and lease defaults.
func New(store *Store, run Runner) *Runtime {
	return &Runtime{
		Store: store, Run: run, Poll: 250 * time.Millisecond, Lease: 30 * time.Second,
		Concurrency: types.MaxCollaborationConcurrency, MaxRunning: 32, PruneInterval: 10 * time.Minute,
		RemoteRequestTimeout: DefaultRemoteRequestTimeout,
		instanceID:           uuid.NewString(),
	}
}

// SpawnRequest is one already authorized delegation. Config is the existing
// private child snapshot, not the per-group scheduling policy.
type SpawnRequest struct {
	Key, Name, AgentID, Config, Query string
	Target                            MemberRef
}

// Spawn idempotently enqueues a new child task in the parent group.
func (r *Runtime) Spawn(ctx context.Context, s Scope, key, name, agentID, config, query string) (string, error) {
	ids, err := r.SpawnBatch(ctx, s, []SpawnRequest{
		{Key: key, Name: name, AgentID: agentID, Config: config, Query: query},
	})
	if err != nil {
		return "", err
	}
	return ids[0], nil
}

// SpawnBatch atomically admits a team. A failed preset never leaves runnable
// siblings behind. Retried requests reuse the committed member IDs in order.
func (r *Runtime) SpawnBatch(ctx context.Context, s Scope, requests []SpawnRequest) ([]string, error) {
	if len(requests) == 0 || len(requests) > types.MaxCollaborationMembers {
		return nil, errors.New("expected 1 to 16 child agents")
	}
	keys := make(map[string]bool, len(requests))
	for _, req := range requests {
		if !req.Target.valid() {
			return nil, ErrScope
		}
		if req.Key == "" || len(req.Key) > 512 || keys[req.Key] || len(req.Config) > 65536 ||
			len(req.AgentID) > 64 || !taskName.MatchString(req.Name) || strings.TrimSpace(req.Query) == "" ||
			len(req.Query) > 16000 {
			return nil, errors.New("invalid task name, request id or task (maximum 16000 bytes)")
		}
		keys[req.Key] = true
	}
	ids := make([]string, len(requests))
	err := r.Store.Change(ctx, s, func(g *Group) error {
		if !r.canAccess(g) {
			return ErrScope
		}
		if err := g.guardFixedBatch(ctx, requests); err != nil {
			return err
		}
		for i, req := range requests {
			if req.Target.Kind != MemberLocal && (!r.IsLocal(g) || g.Rebinding || r.executor(req.Target.Kind) == nil) {
				return ErrScope
			}
			if id := g.Requests[req.Key]; id != "" {
				previous, err := member(g, id)
				if err != nil || previous.ID != id || previous.Name != req.Name || previous.AgentID != req.AgentID ||
					previous.Target != req.Target || (req.Target.Kind != MemberLocal && (previous.ConfigJSON != req.Config ||
					len(previous.Runs) == 0 || previous.Runs[0].Query != req.Query)) {
					return ErrConflict
				}
				ids[i] = id
				continue
			}
			if err := r.admission(g); err != nil {
				return err
			}
			if g.PlanRevision > 0 {
				return ErrConflict
			} // A narrowing control cannot authorize a fresh delegation.
			if g.Config != nil && len(g.Config.Members) > 0 {
				profile := g.profile(req.Name)
				if profile.Name != req.Name || profile.AgentID != req.AgentID {
					return ErrScope
				}
			}
			if currentTurnMemberCount(g) >= types.MaxCollaborationMembers {
				if g.RootBudget != nil {
					return ErrBudgetExceeded
				}
				return errors.New("maximum 16 child agents per task")
			}
			if _, err := member(g, req.Name); err == nil {
				return errors.New("task name already exists")
			}
			if len(g.Requests) >= 512 {
				return errors.New("message budget exhausted")
			}
			if err := reserveInput(g, len(req.Query)+len(req.Config)); err != nil {
				return err
			}
			if err := g.reserveTasks(1); err != nil {
				return err
			}
			ids[i] = uuid.NewString()
			g.Members = append(g.Members, &Member{
				ID: ids[i], Name: req.Name, AgentID: req.AgentID, SessionID: uuid.NewString(), Target: req.Target,
				ConfigJSON: req.Config, Runs: []*Run{{ID: uuid.NewString(), State: "queued", Query: req.Query}},
			})
			current(g.Members[len(g.Members)-1]).InputRuns = g.publishedInputs("")
			g.Requests[req.Key] = ids[i]
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return ids, nil
}

// Send queues guidance or creates a follow-up turn for an idle child.
func (r *Runtime) Send(
	ctx context.Context,
	s Scope,
	key, target, query, expected string,
	followup bool,
) (string, error) {
	return r.SendWithSourceProof(ctx, s, key, target, query, expected, followup, nil)
}

// SendWithSourceProof queues guidance or a follow-up while binding any
// model-authored mailbox event to the sender's live knowledge sources.
func (r *Runtime) SendWithSourceProof(
	ctx context.Context,
	s Scope,
	key, target, query, expected string,
	followup bool,
	proof *types.ResultSourceProof,
) (string, error) {
	if key == "" || len(key) > 512 || strings.TrimSpace(query) == "" || len(query) > 16000 {
		return "", errors.New("message is empty or too large")
	}
	newRunID := uuid.NewString()
	id := newRunID
	err := r.Store.Change(ctx, s, func(g *Group) error {
		id = newRunID
		if !r.canAccess(g) {
			return ErrScope
		}
		if err := g.guardFixedFollowup(ctx, key, target, expected, query, followup); err != nil {
			return err
		}
		if v := g.Requests[key]; v != "" {
			id = v
			return nil
		}
		if err := r.admission(g); err != nil {
			return err
		}
		m, err := member(g, target)
		if err != nil {
			return err
		}
		run := current(m)
		// A product can only receive a newly authorized question after the
		// previous request was verified. Its mailbox is not a polling queue.
		if m.Target.Kind != MemberLocal && (!followup || run.State != "succeeded" || run.Remote == nil || run.ID != expected) {
			return ErrConflict
		}
		if expected != "" && expected != run.ID {
			return ErrConflict
		}
		if g.PlanRevision > 0 {
			return ErrConflict
		}
		if run.State == "needs_attention" || run.State == "taken_over" ||
			(run.State == "timed_out" && (run.ToolStarted || run.PromptID != "" || !run.RetrySafe)) {
			return errors.New("execution outcome is uncertain; create a new task only after checking its effects")
		}
		if followup && g.RootBudget == nil && len(m.Runs) >= 8 {
			return errors.New("maximum 8 turns per child")
		}
		if run.CancelRequested && active(run) {
			return errors.New("child is stopping; wait for its terminal state")
		}
		if len(m.Mail) >= 64 || len(g.Requests) >= 512 {
			return errors.New("message budget exhausted")
		}
		if err := reserveInput(g, len(query)); err != nil {
			return err
		}
		if followup {
			if err := g.reserveTasks(1); err != nil {
				return err
			}
		}
		if followup && !active(run) {
			if m.expired(run, time.Now()) {
				return ErrClosed
			}
			if m.Inherited && currentTurnMemberCount(g) >= 16 {
				if g.RootBudget != nil {
					return ErrBudgetExceeded
				}
				return errors.New("maximum 16 child agents per task")
			}
			m.Inherited = false
			nextRun := &Run{ID: id, State: "queued", Query: query, PreviousRemote: run.Remote}
			m.Runs = append(m.Runs, nextRun)
			m.inheritClock(nextRun)
		} else {
			g.NextSequence++
			kind := "message"
			if followup {
				kind = "followup"
			}
			event := Event{
				Sequence: g.NextSequence, From: "root", RunID: run.ID, Kind: kind, Content: query,
			}
			event.SourceProof = SealEventSourceProof(proof, event)
			m.Mail = append(m.Mail, event)
			id = run.ID
		}
		next := current(m)
		for _, input := range g.publishedInputs(next.ID) {
			if !slices.Contains(next.InputRuns, input) {
				next.InputRuns = append(next.InputRuns, input)
			}
		}
		g.Requests[key] = id
		return nil
	})
	return id, err
}

// Interrupt requests cancellation of the selected child execution.
func (r *Runtime) Interrupt(ctx context.Context, s Scope, target, expected string) error {
	var stop *Work
	err := r.Store.Change(ctx, s, func(g *Group) error {
		stop = nil
		if !r.canAccess(g) {
			return ErrScope
		}
		m, err := member(g, target)
		if err != nil {
			return err
		}
		run := current(m)
		if expected != "" && expected != run.ID {
			return ErrConflict
		}
		if !active(run) {
			return nil
		}
		run.CancelRequested = true
		if run.Remote != nil && run.Remote.Receipt != "" && !g.Rebinding {
			w := remoteWork(g, m, run)
			stop = &w
		}
		if run.State == "queued" || run.State == "waiting" {
			run.State = "interrupted"
			run.PendingRemote = nil
			publish(g, m, run)
		}
		return nil
	})
	if err == nil && stop != nil {
		r.cancelRemote(ctx, *stop)
	}
	return err
}

// Cancel closes a group and cancels its unfinished child executions.
func (r *Runtime) Cancel(ctx context.Context, s Scope) error {
	return r.cancelMessage(ctx, s, "", nil, "interrupted")
}

// DrainLocal finishes cancellation for a channel-owned group whose executors
// did not acknowledge the stop within the caller's grace period. A live lease
// is retained as a drain window for late provider accounting, while all
// remaining local work is fenced as cancelled and can never publish results.
func (r *Runtime) DrainLocal(ctx context.Context, s Scope) error {
	now := time.Now()
	return r.Store.Change(ctx, s, func(g *Group) error {
		if !r.IsLocal(g) {
			return ErrScope
		}
		switch g.Status {
		case "completed":
			return ErrClosed
		case "active":
			return ErrConflict
		case "cancelled":
			return nil
		}
		for _, m := range g.Members {
			v := current(m)
			if v == nil || v.State != "running" {
				continue
			}
			if v.Owner != "" && now.Before(v.Lease) {
				v.DrainingOwner = v.Owner
			}
			v.Owner = ""
			v.CancelRequested = true
			v.PendingRemote = nil
			v.PromptID = ""
			v.Prompt = nil
			v.State = "cancelled"
			v.Failure = ""
			v.Result = Result{
				Usage: v.Result.Usage, ModelID: v.Result.ModelID,
				ConsumedSequence: v.Result.ConsumedSequence, MessageID: v.Result.MessageID,
			}
			m.closeLogicalClock("cancelled", now)
			publish(g, m, v)
		}
		settle(g)
		return nil
	})
}

// CancelMessage ignores a stale stop for the previous parent turn after takeover.
func (r *Runtime) CancelMessage(ctx context.Context, s Scope, messageID string) error {
	return r.cancelMessage(ctx, s, messageID, nil, "interrupted")
}

// CancelAtRevision fences a Web command to the exact observed group.
// Redis or worker callbacks must not be made from a retried mutation.
func (r *Runtime) CancelAtRevision(ctx context.Context, s Scope, expected int64) error {
	if expected < 0 {
		return ErrInvalidControl
	}
	return r.cancelMessage(ctx, s, "", &expected, "user_stop")
}

func (r *Runtime) cancelMessage(ctx context.Context, s Scope, messageID string, expected *int64, reason string) error {
	var stops []Work
	err := r.Store.Change(ctx, s, func(g *Group) error {
		stops = nil
		if !r.canAccess(g) {
			return ErrScope
		}
		if expected != nil {
			if g.LocalOwner != "" {
				return ErrScope
			}
			if g.CancelExpected != nil && *g.CancelExpected == *expected &&
				(g.Status == "cancelling" || g.Status == "cancelled") {
				return nil
			}
			if g.Revision != *expected {
				return ErrConflict
			}
			if !g.canCancelWeb() {
				return ErrClosed
			}
			expectedCopy := *expected
			g.CancelExpected = &expectedCopy
			// The worker owning a parked parent may already be gone.
			// Keep its transcript close pending across cancellation and restarts.
			if r.WakeParent != nil && g.ParentMessageID != "" {
				g.ParentClosePending = true
				g.ParentCancelRequested = true
			}
		}
		if messageID != "" && messageID != g.ParentMessageID && (g.ParentMessageID != "" || messageID != g.Scope.ID) {
			return nil
		}
		if g.Status == "completed" || g.Status == "cancelled" {
			return nil
		}
		for _, m := range g.Members {
			if v := current(m); active(v) && v.Remote != nil && v.Remote.Receipt != "" && !v.CancelRequested && !g.Rebinding {
				stops = append(stops, remoteWork(g, m, v))
			}
		}
		g.noteStop(reason)
		cancelGroup(g)
		return nil
	})
	if err == nil {
		for _, w := range stops {
			r.cancelRemote(ctx, w)
		}
	}
	return err
}

func cancelGroup(g *Group) {
	g.Status = "cancelling"
	g.ParentWait = nil
	for _, m := range g.Members {
		v := current(m)
		if active(v) {
			m.closeLogicalClock("cancelled", time.Now())
			v.CancelRequested = true
			v.PendingRemote = nil
			if v.State == "queued" || v.State == "waiting" {
				v.State = "cancelled"
				publish(g, m, v)
			}
		}
		m.Mail = nil
	}
	settle(g)
}

// Compact drops bulky history from a terminal group.
func (r *Runtime) Compact(ctx context.Context, s Scope) error {
	return r.Store.Change(ctx, s, compactTerminal)
}

func compactTerminal(g *Group) error {
	if g.Status == "completed" || g.Status == "cancelled" {
		compactClosed(g)
		g.compacted = true
	}
	return nil
}

// PruneRecord loads only one aggregate per iteration, including for legacy
// groups without child lookup keys. A concurrent writer wins the version race
// and the newer record is reconsidered on a later sweep.
func (r *Runtime) PruneRecord(ctx context.Context, candidate Record) error {
	scope := Scope{candidate.TenantID, candidate.UserID, candidate.SessionID, candidate.ID}
	row, g, err := r.Store.read(ctx, scope)
	if err != nil {
		return err
	}
	if row.Version != candidate.Version || row.Compacted || (row.Status != "completed" && row.Status != "cancelled") {
		return nil
	}
	if len(g.Members) == 0 {
		return r.Store.db.WithContext(ctx).Where("id = ? AND version = ? AND status = ?", row.ID, row.Version, row.Status).Delete(&Record{}).Error
	}
	return r.Store.change(ctx, scope, func(current *Group) error {
		if current.Revision != candidate.Version {
			return ErrConflict
		}
		return compactTerminal(current)
	}, &groupSnapshot{row: row, group: g}, false)
}

func closeForHistoryLimit(g *Group) {
	if g.Status == "active" {
		g.noteStop("history_limit")
		cancelGroup(g)
	}
}

// compactedResult keeps FINAL_ANSWER envelopes decodable after compaction.
const compactedResult = `{"result":{"error":"collaboration history limit reached; ` +
	`the complete result is in the child conversation"}}`

// compactClosed drops bulky history from a group that no longer runs model
// turns. Child conversations retain the complete transcripts.
func compactClosed(g *Group) {
	g.ParentWait = nil
	for _, m := range g.Members {
		m.Mail = nil
		for _, v := range m.Runs {
			v.Result.Answer, v.Result.Evidence = "", ""
			v.Query = truncate(v.Query, 2000)
		}
	}
	for i := range g.Events {
		e := &g.Events[i]
		if len(e.Content) <= 4096 {
			continue
		}
		if strings.HasPrefix(e.Content, `{"result"`) {
			e.Content = compactedResult
		} else {
			e.Content = truncate(e.Content, 2000)
		}
	}
}

func settle(g *Group) {
	if g.Status != "cancelling" || g.ParentClosePending {
		return
	}
	for _, m := range g.Members {
		if active(current(m)) {
			return
		}
		for _, v := range m.Runs {
			if v.PromptID != "" {
				return
			}
		}
	}
	g.Status = "cancelled"
}

// ErrExpertSelectionRequired rejects an attempted solo completion of a required dynamic turn.
var ErrExpertSelectionRequired = errors.New("required collaboration needs an authorized expert assignment")

// Finish uses the last sequence actually observed by the parent, not a cursor
// advanced by a background delivery worker. A racing result prevents completion.
func (r *Runtime) Finish(ctx context.Context, s Scope, observed int64) (bool, error) {
	return r.finish(ctx, s, observed, nil)
}

func (r *Runtime) finish(ctx context.Context, s Scope, observed int64, reviewed *int64) (bool, error) {
	finished, blocked := false, false
	err := r.Store.Change(ctx, s, func(g *Group) error {
		finished, blocked = false, false
		if !r.canAccess(g) {
			return ErrScope
		}
		if g.Status != "active" || g.Rebinding || g.DeadlineReached(time.Now()) || localParentExpired(g, time.Now()) {
			return ErrClosed
		}
		if g.NextSequence != observed {
			return nil
		}
		// A required, unbound channel directory is deliberately not
		// persisted as a configured roster. Only committed assignments count.
		if g.LocalOwner != "" && g.Config != nil && g.Config.Mode == types.CollaborationModeRequired &&
			len(g.Config.Members) == 0 && currentTurnMemberCount(g) == 0 {
			return ErrExpertSelectionRequired
		}
		for _, m := range g.Members {
			if active(current(m)) {
				return nil
			}
			for _, v := range m.Runs {
				if v.CancelRequested && v.PromptID != "" {
					return nil
				}
			}
		}
		if g.allPathsBlocked() && (reviewed == nil || *reviewed != g.PlanRevision) {
			g.noteStop("no_progress")
			cancelGroup(g)
			blocked = true
			return nil
		}
		g.Status = "completed"
		g.ParentWait = nil
		finished = true
		return nil
	})
	if err == nil && blocked {
		return false, types.ErrAgentNoProgress
	}
	return finished, err
}

// Wait waits for an event newer than the supplied mailbox sequence.
func (r *Runtime) Wait(ctx context.Context, s Scope, after int64, d time.Duration) (bool, error) {
	return r.wait(ctx, s, after, d, nil)
}

// Inbox retains mail for snapshot reconstruction, but durably acknowledges its
// delivery before execution. A panic or failed approval continuation must never
// turn already delivered guidance into an automatic new execution.
func (r *Runtime) Inbox(ctx context.Context, w Work, after int64) ([]Event, error) {
	m, err := r.runnable(ctx, w)
	if err != nil {
		return nil, err
	}
	hasMail := false
	for _, e := range m.Mail {
		if e.Sequence > after {
			hasMail = true
			break
		}
	}
	if !hasMail {
		return nil, nil
	}
	var out []Event
	err = r.changeRunnable(ctx, w, func(_ *Group, m *Member, v *Run) error {
		out = nil
		for _, e := range m.Mail {
			if e.Sequence > after {
				out = append(out, e)
				v.DeliveredSequence = max(v.DeliveredSequence, e.Sequence)
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// Start starts the scheduling and recovery loop once.
func (r *Runtime) Start(ctx context.Context) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.cancel != nil {
		return
	}
	ctx, r.cancel = context.WithCancel(ctx)
	r.done = make(chan struct{})
	go func() {
		defer close(r.done)
		tick := time.NewTicker(r.Poll)
		defer tick.Stop()
		if r.Prune != nil && r.PruneInterval > 0 {
			r.workers.Add(1)
			go r.pruneLoop(ctx)
		}
		for {
			r.Tick(ctx)
			select {
			case <-ctx.Done():
				r.workers.Wait()
				return
			case <-tick.C:
			}
		}
	}()
}

// A single cancellable worker drains maintenance pages. Schedule the next
// run from completion so a backlog cannot overlap or delay any scheduler tick.
func (r *Runtime) pruneLoop(ctx context.Context) {
	defer r.workers.Done()
	for ctx.Err() == nil {
		if err := r.Prune(ctx); err != nil && ctx.Err() == nil {
			logger.Warnf(ctx, "Collaboration prune failed: %v", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(r.PruneInterval):
		}
	}
}

// Stop cancels scheduling and waits for workers to finish.
func (r *Runtime) Stop(ctx context.Context) error {
	r.mu.Lock()
	cancel, done := r.cancel, r.done
	r.mu.Unlock()
	if cancel == nil {
		return nil
	}
	cancel()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-done:
		return nil
	}
}

// Tick is also the restart recovery path. Never replay an uncertain running
// turn: expire its lease into needs_attention. Queued work is safe to claim.
func (r *Runtime) Tick(ctx context.Context) {
	scopes, err := r.Store.Pending(ctx)
	if err != nil {
		return
	}
	r.tickScopes(ctx, scopes, false)
}

// TickLocal schedules one channel-owned parent only. A turn-local runner
// must never claim pending Web work, even if the caller supplies a Web ID.
func (r *Runtime) TickLocal(ctx context.Context, scope Scope) {
	r.tickScopes(ctx, []Scope{scope}, true)
}

func (r *Runtime) tickScopes(ctx context.Context, scopes []Scope, localOnly bool) {
	q := r.fairOrder(scopes, localOnly)
	requeue := false
	for ; len(q.tenants) > 0; q.advance(requeue) {
		requeue = false
		item, single := q.pop()
		s := item.scope
		if ctx.Err() != nil {
			return
		}
		// Local groups have no Web broker or replayable parent context. For
		// live Web parents avoid another read/CAS just to recheck their lease.
		var initial *groupSnapshot
		if item.passes == 0 && !localOnly && (r.Reconcile != nil || r.WakeParent != nil) {
			row, g, err := r.Store.read(ctx, s)
			if err != nil {
				continue
			}
			initial = &groupSnapshot{row: row, group: g}
			if g.LocalOwner == "" {
				if r.Reconcile != nil {
					if err = r.Reconcile(ctx, g); err != nil {
						logger.Warnf(ctx, "Collaboration %s reconciliation failed: %v", s.ID, err)
						continue
					}
					// Broker decisions may have committed transitions. Re-read
					// only when a prompt was present in this snapshot.
					for _, m := range g.Members {
						for _, v := range m.Runs {
							if v.PromptID != "" {
								initial = nil
							}
						}
					}
				}
				if r.WakeParent != nil && (g.ParentOwner == "" || !time.Now().Before(g.ParentLease)) {
					r.wakeParent(ctx, s)
					initial = nil
				}
			}
		}
		capacity := r.reserveSlots(item.key, single, localOnly)
		var waiting bool
		var work []Work
		var lookups []Work
		err := r.Store.change(ctx, s, func(g *Group) error {
			if localOnly && !r.IsLocal(g) {
				return ErrScope
			}
			work = nil
			lookups = nil
			waiting = false
			now := time.Now()
			running := g.externalSlots()
			if g.LocalOwner != "" {
				if (localParentExpired(g, now) || g.Rebinding) && g.recoverableWait(now) {
					return nil
				}
				if localParentExpired(g, now) || g.Rebinding || g.DeadlineReached(now) {
					if g.Status == "active" {
						g.noteStop(g.expiryReason(now))
						cancelGroup(g)
					}
				} else if !r.IsLocal(g) {
					return nil
				}
			} else if g.DeadlineReached(now) && g.Status == "active" {
				g.noteStop("deadline")
				g.Status = "cancelling"
				g.ParentClosePending = r.WakeParent != nil && g.ParentMessageID != ""
				g.ParentWait = nil
				for _, m := range g.Members {
					current(m).CancelRequested = true
				}
			}
			for _, m := range g.Members {
				v := current(m)
				if v == nil {
					continue
				}
				// Fence even a non-cooperative worker at its deadline. A lease
				// lost before the deadline remains an uncertain execution.
				effectiveDeadline := taskDeadlineOfMember(m, v)
				if active(v) && m.expired(v, now) && !v.CancelRequested && g.Status == "active" &&
					(v.State != "running" || !v.Lease.Before(effectiveDeadline)) {
					if v.State == "running" && now.Before(v.Lease) {
						v.DrainingOwner = v.Owner
					}
					timeoutRun(g, m, v, now)
				}
				if (v.State == "running" || v.State == "waiting") && v.Remote != nil &&
					!v.CancelRequested && g.Status == "active" {
					switch {
					case v.Remote.Deadline.IsZero():
						if v.State == "running" && now.Before(v.Lease) {
							v.DrainingOwner = v.Owner
						}
						stopRemoteRequest(g, m, v, "needs_attention", ErrRemoteUnknown.Error())
					case !now.Before(v.Remote.Deadline):
						if v.State == "running" && now.Before(v.Lease) {
							v.DrainingOwner = v.Owner
						}
						expireRemoteRequest(g, m, v)
					}
				}
				if v.DrainingOwner != "" && !now.Before(v.Lease) {
					v.DrainingOwner = ""
					m.Mail = nil
				}
				if v.State == "running" && now.After(v.Lease) {
					v.State = "needs_attention"
					v.PendingRemote = nil
					v.Result.Error = "executor lease expired; execution was not replayed"
					m.closeLogicalClock("needs_attention", now)
					publish(g, m, v)
				}
				if v.State == "running" || v.DrainingOwner != "" {
					running++
				}
			}
			for _, m := range g.Members {
				v := current(m)
				if v == nil {
					continue
				}
				if v.State == "waiting" && (g.Status != "active" || v.CancelRequested) {
					v.State = "cancelled"
					publish(g, m, v)
				}
				if v.State == "waiting" && v.Remote != nil && !v.Paused && !now.Before(v.Lease) &&
					len(lookups)+int(r.lookups.Load()) < max(1, r.MaxRunning) && r.admission(g) == nil {
					v.Owner = uuid.NewString()
					v.Lease = now.Add(r.Lease)
					lookups = append(lookups, remoteWork(g, m, v))
				}
				if v.State != "queued" {
					continue
				}
				if g.Status != "active" || v.CancelRequested {
					v.State = "cancelled"
					publish(g, m, v)
					continue
				}
				if g.ExecutionPolicy != nil && (g.ParentOwner == "" || (!now.Before(g.ParentLease) && g.ParentWait == nil)) {
					continue
				}
				if v.Paused || running >= r.groupLimit(g) || r.admission(g) != nil {
					continue
				}
				if len(work) == capacity {
					waiting = true
					continue
				}
				v.State = "running"
				v.Owner = uuid.NewString()
				v.Lease = now.Add(r.Lease)
				m.startLogicalClock(g, v, now)
				v.Attempt++
				if m.Target.Kind != MemberLocal {
					v.Remote = r.newExecutionHandle(g, m, v, now)
				}
				running++
				copyMember := *m
				copyMember.Clock = cloneTaskClock(m.Clock)
				copyMember.Runs = nil
				copyMember.Mail = nil
				claimed := *v
				claimed.claimParent = g.ParentOwner
				work = append(work, Work{s, copyMember, claimed})
			}
			settle(g)
			return nil
		}, initial, false)
		if err != nil {
			r.settleSlots(item.key, capacity, 0, false, localOnly)
			continue
		}
		r.settleSlots(item.key, capacity, len(work), waiting, localOnly)
		requeue = waiting && len(work) > 0 && !single && item.passes+1 < types.MaxCollaborationConcurrency
		for _, w := range lookups {
			r.workers.Add(1)
			r.lookups.Add(1)
			go func() {
				defer r.workers.Done()
				defer r.lookups.Add(-1)
				r.lookup(ctx, w)
			}()
		}
		for _, w := range work {
			r.workers.Add(1)
			go func() {
				defer r.workers.Done()
				slot := &workerSlot{runtime: r, owner: w.Run.Owner, held: true, done: make(chan struct{})}
				defer slot.close()
				r.execute(context.WithValue(ctx, workerSlotKey{}, slot), w)
			}()
		}
	}
}

func (r *Runtime) execute(serverCtx context.Context, w Work) {
	ctx, cancel := executionContext(serverCtx, w.Run)
	defer cancel()
	wake, stopWatching := r.Store.wakeups.listen(w.Scope, w.Run.Owner)
	heartbeatDone := make(chan struct{})
	stopHeartbeat := make(chan struct{})
	defer func() {
		close(stopHeartbeat)
		<-heartbeatDone
		stopWatching()
	}()
	go func() {
		defer close(heartbeatDone)
		tick := time.NewTicker(r.heartbeatInterval())
		defer tick.Stop()
		lease := w.Run.Lease
		for {
			select {
			case <-stopHeartbeat:
				return
			case <-ctx.Done():
				return
			case <-wake:
				// Recheck rather than trusting a possibly stale hint. A
				// transient read failure falls back to the next heartbeat.
				if isFenceError(r.CheckOwner(ctx, w)) {
					cancel()
					return
				}
			case <-tick.C:
				stop := false
				err := r.Store.changeRuntime(ctx, w.Scope, func(g *Group) error {
					m, e := member(g, w.Member.ID)
					if e != nil {
						return e
					}
					v := current(m)
					if !g.claimCurrent(w, time.Now()) || v.ID != w.Run.ID || v.Owner != w.Run.Owner || v.State != "running" || time.Now().After(v.Lease) {
						return ErrConflict
					}
					now := time.Now()
					if g.Status != "active" || v.CancelRequested || m.expired(v, now) || localParentExpired(g, now) || g.DeadlineReached(now) {
						stop = true
						return nil
					}
					if r.renewalDue(v.Lease, now) {
						v.Lease = now.Add(r.Lease)
					}
					lease = v.Lease
					return nil
				})
				// A transient store error is retried while the lease still fences
				// this owner; fencing errors and cancellation stop the run.
				if err != nil && !isFenceError(err) && time.Now().Before(lease) && ctx.Err() == nil {
					continue
				}
				if err != nil || stop {
					cancel()
					return
				}
			}
		}
	}()
	result, err := func() (out Result, err error) {
		defer func() {
			if recover() != nil {
				out.Uncertain = true
			}
		}()
		// Cancellation may have committed after the claim but before this
		// worker registered for hints. Do not enter the runner in that case.
		if err := r.CheckOwner(ctx, w); err != nil {
			return out, err
		}
		return r.runMember(ctx, w)
	}()
	if result.Uncertain {
		// Adapter panics may contain raw channel or provider data. Keep
		// accounting and delivery cursors, not the original panic payload.
		result = Result{
			Uncertain: true, Usage: result.Usage, ModelID: result.ModelID,
			ConsumedSequence: result.ConsumedSequence, MessageID: result.MessageID,
		}
		err = errors.New("agent executor failed; execution outcome is uncertain")
	}
	// A control can race the last model return. Keep the lease alive while
	// paused and recheck terminal ownership in the same CAS as publication.
	result.Usage = result.Usage.counts()
	for serverCtx.Err() == nil {
		finishCtx, finishCancel := context.WithTimeout(serverCtx, 5*time.Second)
		commitErr := r.commitResult(finishCtx, w, result, err)
		finishCancel()
		if commitErr == errPaused {
			commitErr = r.CheckOwner(serverCtx, w)
			if commitErr == nil || isFenceError(commitErr) {
				continue // a timeout or interruption also needs its terminal CAS
			}
		}
		if commitErr != nil && !isFenceError(commitErr) && serverCtx.Err() == nil {
			logger.Warnf(serverCtx, "Collaboration %s run %s result commit failed: %v", w.Scope.ID, w.Run.ID, commitErr)
		}
		return
	}
}

func executionContext(ctx context.Context, v Run) (context.Context, context.CancelFunc) {
	deadline := time.Time{}
	if v.Deadline != nil {
		deadline = *v.Deadline
	}
	if v.Remote != nil {
		deadline = earlierDeadline(deadline, v.Remote.Deadline)
	}
	if !deadline.IsZero() {
		return context.WithDeadline(ctx, deadline)
	}
	return context.WithCancel(ctx)
}

func (r *Runtime) commitResult(ctx context.Context, w Work, result Result, err error) error {
	return r.Store.Change(ctx, w.Scope, func(g *Group) error {
		m, e := member(g, w.Member.ID)
		if e != nil {
			return e
		}
		v := current(m)
		now := time.Now()
		if !g.claimCurrent(w, now) || v.ID != w.Run.ID || !now.Before(v.Lease) || !r.canAccess(g) {
			return ErrConflict
		}
		retrySafe := !result.Uncertain && !v.ToolStarted && v.PromptID == "" && !result.Suspended
		if v.DrainingOwner != "" && v.DrainingOwner == w.Run.Owner {
			// The terminal event has already been delivered. Keep only
			// accounting that the same attempt can prove and that cannot
			// replace the terminal outcome or create delivery.
			mergeLateAccounting(&v.Result, result)
			v.DrainingOwner = ""
			v.RetrySafe = v.State == "timed_out" && retrySafe && len(m.Mail) == 0 &&
				v.Result.ConsumedSequence == 0 && g.Status == "active"
			m.Mail = nil
			return nil
		}
		if v.Owner != w.Run.Owner || v.State != "running" {
			return ErrConflict
		}
		if (localParentExpired(g, now) || g.DeadlineReached(now)) && g.Status == "active" {
			if g.recoverableWait(now) {
				return ErrConflict
			}
			g.noteStop(g.expiryReason(now))
			cancelGroup(g)
		}
		if m.Target.Kind != MemberLocal {
			return applyDispatch(g, m, v, result, err, now)
		}
		if result.Usage == nil && v.Result.Usage != nil {
			// A failed continuation can end before the model reports its
			// latest cumulative usage. Preserve the last known count.
			result.Usage, result.ModelID = v.Result.Usage, v.Result.ModelID
		}
		if g.Status == "active" && !v.CancelRequested {
			if m.expired(v, now) {
				v.RetrySafe = retrySafe && len(m.Mail) == 0
				v.Result = result
				timeoutRun(g, m, v, now)
				return nil
			}
			if v.Paused {
				return errPaused
			}
		}
		if result.Suspended && err == nil && g.Status == "active" && !v.CancelRequested && v.PromptID != "" {
			v.State = "waiting"
			v.Owner = ""
			v.Result.Usage, v.Result.ModelID = result.Usage, result.ModelID
			publishPromptState(g, m, v, "waiting")
			return nil
		}
		result.ConsumedSequence = max(result.ConsumedSequence, v.DeliveredSequence)
		v.Result = result
		v.Result.Error = truncate(v.Result.Error, 1000)
		v.State = "succeeded"
		if errors.Is(err, ErrStoppedBeforeDispatch) {
			v.State = "cancelled"
			v.Result.Error = ""
		} else {
			if result.Truncated {
				v.State = "failed"
				v.Result.Error = "Child answer reached its output limit; " +
					"the attached answer is partial, not a complete deliverable."
			}
			if err != nil {
				v.State = "failed"
				if errors.Is(err, errRemoteDeadline) {
					v.State = "timed_out"
				}
				v.Failure = issueCode(err)
				v.Result.Error = truncate(err.Error(), 1000)
				if errors.Is(err, ErrModelBudget) {
					v.Result.Error = ErrModelBudget.Error()
				}
			}
		}
		if errors.Is(err, types.ErrAgentNoProgress) {
			v.State = "needs_attention"
			v.Result.Answer, v.Result.Evidence, v.Result.Artifacts = "", "", nil
		}
		v.RetrySafe = (v.State == "failed" || v.State == "timed_out") && retrySafe
		if v.CancelRequested || g.Status != "active" {
			v.State = "interrupted"
			v.Failure = ""
			// A canceled executor cannot deliver a late answer or artifacts.
			v.Result = Result{
				MessageID: result.MessageID, ConsumedSequence: result.ConsumedSequence,
				ModelID: result.ModelID, Usage: result.Usage,
			}
			if g.Status != "active" {
				v.State = "cancelled"
			}
		}
		m.closeLogicalClock(v.State, now)
		publish(g, m, v)
		// The published event is the only reader of the answer; the complete text
		// also stays in the child conversation. Do not store it twice.
		v.Result.Answer = ""
		// A followup accepted at the finishing boundary must have a consumer.
		var followups []string
		for _, mail := range m.Mail {
			if mail.Kind == "followup" && mail.RunID == v.ID &&
				mail.Sequence > result.ConsumedSequence {
				followups = append(followups, mail.Content)
			}
		}
		if len(followups) > 0 && v.State != "needs_attention" && v.State != "cancelled" && g.Status == "active" && !v.CancelRequested && (g.RootBudget != nil || len(m.Runs) < 8) {
			nextRun := &Run{ID: uuid.NewString(), State: "queued", Query: strings.Join(followups, "\n\n"), InputRuns: v.InputRuns}
			m.Runs = append(m.Runs, nextRun)
			m.inheritClock(nextRun)
		}
		// Plain messages remain available to subsequent turns. Followup messages
		// have now been converted into work and must not create another turn.
		kept := m.Mail[:0]
		for _, mail := range m.Mail {
			if mail.Kind != "followup" && mail.Sequence > result.ConsumedSequence {
				kept = append(kept, mail)
			}
		}
		m.Mail = kept
		settle(g)
		return nil
	})
}

func truncate(s string, n int) string {
	r := []rune(s)
	if len(r) > n {
		return string(r[:n]) + "\n[truncated; full result is in the child conversation]"
	}
	return s
}

// mergeLateAccounting accepts only monotonic, provider-reported counters and a
// concrete model identifier from a known drained attempt. The business answer,
// evidence, artifacts and message identity belong to the rejected late result
// and must never replace the already published terminal event.
func mergeLateAccounting(dst *Result, late Result) {
	if dst == nil {
		return
	}
	if observed := late.Usage.counts(); observed != nil && observed.TotalTokens > 0 {
		if prior := dst.Usage.counts(); prior == nil || observed.TotalTokens >= prior.TotalTokens {
			dst.Usage = observed
		}
	}
	if boundedRef(late.ModelID) {
		dst.ModelID = late.ModelID
	}
	if late.ConsumedSequence > dst.ConsumedSequence {
		dst.ConsumedSequence = late.ConsumedSequence
	}
}

// CheckOwner validates that a child execution still owns its live lease.
func (r *Runtime) CheckOwner(ctx context.Context, w Work) error {
	_, err := r.runnable(ctx, w)
	return err
}

func (r *Runtime) ownedMember(g *Group, w Work) (*Member, error) {
	m, err := member(g, w.Member.ID)
	if err != nil {
		return nil, err
	}
	v := current(m)
	now := time.Now()
	if !g.claimCurrent(w, now) || g.Status != "active" || !r.canAccess(g) || g.Rebinding || g.DeadlineReached(now) || localParentExpired(g, now) || m.ID != w.Member.ID ||
		v == nil || v.State != "running" || v.Owner == "" ||
		v.CancelRequested || v.ID != w.Run.ID || v.Owner != w.Run.Owner || !now.Before(v.Lease) || m.expired(v, now) {
		return nil, ErrConflict
	}
	return m, nil
}

func currentTurnMemberCount(g *Group) int {
	count := 0
	for _, m := range g.Members {
		if !m.Inherited {
			count++
		}
	}
	return count
}
