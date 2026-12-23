package collaboration

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"strconv"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
)

// ExecutionJournal extends the existing CAS row. The group still owns plan,
// runs, receipts, events and accounting; only missing cursors live here.
type ExecutionJournal struct {
	Version   int                      `json:"version"`
	Summaries map[string]summaryCursor `json:"summaries,omitempty"`
	Effects   map[string]effectState   `json:"effects,omitempty"`
}

type summaryCursor struct {
	Plan  int64
	Turn  string
	Event int64
}

type effectState struct {
	Plan        int64
	Step        string
	Epoch       string
	Fingerprint string
	Confirmed   bool
}

// ErrEffectPending blocks replay even if the caller got no response.
var ErrEffectPending = errors.New("execution outcome unknown; reconcile the existing action before continuing")

// ErrEffectCompleted marks an already confirmed execution, not a new result.
var ErrEffectCompleted = errors.New("action already completed; use the stored outcome instead of replaying it")

func checkpointKey(parts ...string) string {
	h := sha256.New()
	for _, part := range parts {
		h.Write([]byte(strconv.Itoa(len(part)) + ":"))
		h.Write([]byte(part))
	}
	return hex.EncodeToString(h.Sum(nil))
}

func (b *Binding) checkpointStep() string {
	if b.Child != nil {
		return checkpointKey("member", b.Child.Run.ID)
	}
	return checkpointKey("parent", b.Scope.ID)
}

// Never trust persisted cursors as authorization. A recovered binding must
// have its own live parent lease or a current child ticket.
func (b *Binding) updateExecution(ctx context.Context, begin bool, change func(*Group, *ExecutionJournal) error) error {
	if b == nil || b.Runtime == nil || b.Runtime.Store == nil || b.Scope.ID == "" || b.Closing {
		return ErrScope
	}
	return b.Runtime.Store.changeRuntime(b.Context(ctx), b.Scope, func(g *Group) error {
		if err := b.Runtime.admission(g); err != nil {
			return err
		}
		if b.Child != nil {
			if b.Child.Scope != b.Scope {
				return ErrScope
			}
			m, err := b.Runtime.ownedMember(g, *b.Child)
			if err != nil {
				return err
			}
			v := current(m)
			if v.ModelGeneration != b.Child.Run.ModelGeneration {
				return ErrConflict
			}
			if begin && v.Paused {
				return ErrConflict
			}
		} else if b.ParentOwner == "" || b.ParentOwner != g.ParentOwner || !time.Now().Before(g.ParentLease) {
			return ErrConflict
		}
		if g.Execution == nil {
			return ErrEffectPending
		}
		if g.Execution.Version != 1 {
			return ErrConflict
		}
		return change(g, g.Execution)
	})
}

// RecordSummary records a reference only after the normal summary sink
// persisted it. The turn ID itself never gets copied to the journal.
func (b *Binding) RecordSummary(ctx context.Context, turn string, seen int64) error {
	if turn == "" || seen < 0 {
		return ErrInput
	}
	return b.updateExecution(ctx, false, func(g *Group, j *ExecutionJournal) error {
		step := b.checkpointStep()
		old := j.Summaries[step]
		if b.Child == nil && (seen > g.NextSequence || b.plan == nil && g.PlanRevision != 0 || b.plan != nil && b.plan.PlanRevision != g.PlanRevision) {
			return ErrConflict
		}
		if old.Plan == g.PlanRevision && old.Event > seen {
			return ErrConflict
		}
		if j.Summaries == nil {
			j.Summaries = make(map[string]summaryCursor)
		}
		j.Summaries[step] = summaryCursor{Plan: g.PlanRevision, Turn: checkpointKey("summary", turn), Event: seen}
		return nil
	})
}

// EffectClaim is a process-local token. The caller must not perform the
// external action until the reservation CAS succeeds.
type EffectClaim struct {
	binding *Binding
	key     string
	state   effectState
}

// Normalize object-key order and whitespace without rounding large IDs.
func effectFingerprint(scope, name string, args []byte) string {
	d := json.NewDecoder(bytes.NewReader(args))
	d.UseNumber()
	var value any
	if err := d.Decode(&value); err == nil && d.Decode(new(any)) == io.EOF {
		if normalized, e := json.Marshal(value); e == nil {
			args = normalized
		}
	}
	return checkpointKey(scope, name, string(args))
}

// BeginEffect fences the original call across restarts. A provider changing
// only its call ID cannot resubmit a matching unresolved operation.
func (b *Binding) BeginEffect(ctx context.Context, callID, name string, args []byte) (*EffectClaim, error) {
	if b == nil {
		return nil, ErrScope
	}
	if callID == "" || name == "" {
		return nil, ErrInput
	}
	step := b.checkpointStep()
	key := checkpointKey(step, callID)
	claim := &EffectClaim{binding: b, key: key}
	fingerprint := effectFingerprint(b.Scope.ID, name, args)
	epoch := checkpointKey("owner", b.ParentOwner)
	if b.Child != nil {
		epoch = checkpointKey("child", b.Child.Run.Owner)
	}
	err := b.updateExecution(ctx, true, func(g *Group, j *ExecutionJournal) error {
		if b.Child == nil {
			var plan int64
			if b.plan != nil {
				plan = b.plan.PlanRevision
			}
			if plan != g.PlanRevision {
				return ErrConflict
			}
		}
		if prev, ok := j.Effects[key]; ok {
			if prev.Fingerprint != fingerprint || prev.Step != step || prev.Plan != g.PlanRevision {
				return ErrConflict
			}
			if prev.Confirmed {
				return ErrEffectCompleted
			}
			return ErrEffectPending
		}
		for _, prev := range j.Effects {
			if !prev.Confirmed && prev.Fingerprint == fingerprint {
				return ErrEffectPending
			}
			if prev.Confirmed && prev.Epoch != epoch && prev.Plan == g.PlanRevision && prev.Step == step && prev.Fingerprint == fingerprint {
				return ErrEffectCompleted
			}
		}
		if j.Effects == nil {
			j.Effects = make(map[string]effectState)
		}
		claim.state = effectState{Plan: g.PlanRevision, Step: step, Epoch: epoch, Fingerprint: fingerprint}
		j.Effects[key] = claim.state
		return nil
	})
	if err != nil {
		return nil, err
	}
	return claim, nil
}

// Finish marks only a confirmed execution. All ambiguous outcomes remain pending.
func (c *EffectClaim) Finish(ctx context.Context) error {
	return c.binding.updateExecution(ctx, false, func(g *Group, j *ExecutionJournal) error {
		old, ok := j.Effects[c.key]
		if !ok || old != c.state || old.Plan != g.PlanRevision {
			return ErrConflict
		}
		old.Confirmed = true
		j.Effects[c.key] = old
		return nil
	})
}

// RunClock copies persisted run metadata, never a lease, relative timeout
// or timer restarted from the time of recovery. StartedAt is the recorded
// claim time. Only LocalStart permits treating it as an execution start.
// A remote receipt proves dispatch, not the timestamp of dispatch.
type RunClock struct {
	StartedAt, Deadline                   time.Time
	LocalStart, Remote, DispatchConfirmed bool
}

func runClock(m *Member, v *Run) RunClock {
	c := RunClock{Remote: m.Target.Kind != MemberLocal}
	if m.Clock != nil {
		c.StartedAt = m.Clock.StartedAt
		c.Deadline = m.Clock.Deadline
	}
	if c.StartedAt.IsZero() && v.StartedAt != nil {
		c.StartedAt = *v.StartedAt
	}
	if v.Deadline != nil && !v.Deadline.IsZero() {
		c.Deadline = earlierDeadline(c.Deadline, *v.Deadline)
	}
	if c.Remote {
		h := v.Remote
		c.DispatchConfirmed = h != nil && h.MemberID == m.ID && h.RunID == v.ID && h.Attempt == v.Attempt &&
			v.Attempt > 0 && boundedRef(h.RequestID) && boundedRef(h.TurnID) && boundedRef(h.Receipt)
	} else {
		c.LocalStart = v.Attempt > 0 && v.State != "queued" && !c.StartedAt.IsZero()
	}
	return c
}

// ExecutionPoint is a private recovery projection. It is not a delivery
// grant, a project version, a terminal transcript or an executable snapshot.
type ExecutionPoint struct {
	Usage                           *types.CollaborationUsage
	Revision, Plan, Event, Consumed int64
	// RootDeadline retains only the stored group deadline (including legacy limits).
	// Do not synthesize it from a member timeout or infer a new root policy.
	RootStartedAt, RootDeadline   time.Time
	RunClocks                     map[string]RunClock
	Phase                         string
	Legacy                        bool
	Completed, Pending, Uncertain []string
	Summaries                     map[string]string
	SummaryCursors                map[string]int64
	AwaitingReconciliation        bool
	TotalTokens                   int64
	MissingUsage                  int
	Saved                         []string
	Attempts, Unsettled           int
}

// ExecutionPoint projects one consistent group revision. Rebuild the view
// from durable facts rather than writing another task graph on each heartbeat.
func (g *Group) ExecutionPoint() ExecutionPoint {
	p := ExecutionPoint{Revision: g.Revision, Plan: g.PlanRevision, Event: g.NextSequence, Phase: g.Status, RootStartedAt: g.RootStartedAt, RootDeadline: g.Deadline}
	if g.StopReason == "no_progress" {
		p.Phase = "needs_attention"
	}
	if g.Execution == nil || g.Execution.Version != 1 {
		p.Legacy = true
	}
	if g.ParentWait != nil {
		p.Consumed = g.ParentWait.After
		if g.Status == "active" {
			p.Phase = "waiting"
		}
	}
	if g.Execution != nil && g.Execution.Version == 1 {
		for step, cursor := range g.Execution.Summaries {
			if cursor.Plan == p.Plan && validDeliveryDigest(step) && validDeliveryDigest(cursor.Turn) {
				if p.Summaries == nil {
					p.Summaries = map[string]string{}
				}
				if p.SummaryCursors == nil {
					p.SummaryCursors = make(map[string]int64)
				}
				p.Summaries[step] = cursor.Turn
				p.SummaryCursors[step] = cursor.Event
			}
		}
		for key, action := range g.Execution.Effects {
			if !validDeliveryDigest(key) || !validDeliveryDigest(action.Fingerprint) || !validDeliveryDigest(action.Epoch) || !validDeliveryDigest(action.Step) {
				p.Legacy = true
				continue
			}
			if action.Confirmed {
				if action.Plan == p.Plan {
					p.Completed = append(p.Completed, key)
				}
			} else {
				p.Uncertain = append(p.Uncertain, key)
				// Only fence parent replay here. Live children already have
				// independent lease fences and their own tool retry rules.
				if action.Step == checkpointKey("parent", g.Scope.ID) || g.Status != "active" {
					p.AwaitingReconciliation = true
				}
			}
		}
	}
	for _, m := range g.Members {
		if m.Inherited {
			continue
		}
		// Clock history also covers terminal attempts. It grants no execution
		// rights. Only the current accepted run enters the work sets below.
		for _, run := range m.Runs {
			if run == nil || run.Inherited || run.ID == "" {
				continue
			}
			if p.RunClocks == nil {
				p.RunClocks = make(map[string]RunClock)
			}
			p.RunClocks[checkpointKey("member", run.ID)] = runClock(m, run)
		}
		v := current(m)
		if v == nil || !g.AcceptsRun(m.ID, v.ID) {
			continue
		}
		step := checkpointKey("member", v.ID)
		switch v.displayStatus() {
		case "succeeded", "taken_over":
			p.Completed = append(p.Completed, step)
		case "queued", "waiting", "paused":
			p.Pending = append(p.Pending, step)
		case "running", "needs_attention", "cancelling":
			p.Uncertain = append(p.Uncertain, step)
		}
	}
	for _, ref := range g.DeliveryReceipts() {
		if !validDeliveryDigest(ref.Digest) {
			p.Legacy = true
			continue
		}
		if !g.validDelivery(ref) {
			p.Legacy = true
			continue
		}
		switch ref.State {
		case "saved", "sent":
			if ref.Ordinal >= 0 {
				p.Saved = append(p.Saved, ref.Digest)
			}
		case "unknown":
			p.Uncertain = append(p.Uncertain, ref.Digest)
			p.AwaitingReconciliation = true
		}
	}
	// Reuse the measured ledger: legacy reservations must not become
	// reported tokens, and retry totals are already part of the total.
	p.Usage = g.OwnerUsage()
	if p.Usage != nil {
		p.Attempts = int(p.Usage.Total.Calls)
		p.Unsettled = int(p.Usage.Total.Pending)
		p.TotalTokens = p.Usage.Total.TotalTokens
		p.MissingUsage = int(p.Usage.Total.Unknown)
	}
	slices.Sort(p.Completed)
	slices.Sort(p.Uncertain)
	slices.Sort(p.Pending)
	slices.Sort(p.Saved)
	return p
}
