package collaboration

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"sync"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
)

// Binding is private runtime authority, never constructed from model arguments.
// Parent event cursors advance only when the engine puts the event into a model
// input. wait_agent has its own cursor and cannot acknowledge model processing.
type Binding struct {
	ModelBudget        *ModelBudget
	Deadline           time.Time
	ParentOwner        string
	plan               *Group
	webParent          bool
	planUnreadable     bool
	restoredSupplement string
	// Closing only authorizes transcript finalization, never model/tool execution.
	Closing   bool
	Recovered bool
	// RequireSelection means the lead must choose from the authorized directory.
	RequireSelection bool
	Runtime          *Runtime
	Scope            Scope
	Child            *Work
	Seen             int64
	WaitCursor       int64
	WaitUntil        time.Time
	// HasInput probes durable steer without consuming it; the engine owns delivery.
	HasInput func(context.Context) (bool, error)
	// OnEnd releases transient channel authority, including on cancellation.
	OnEnd   func()
	endOnce sync.Once
}
type bindingKey struct{}

// WithBinding attaches runtime-owned collaboration authority to the context.
func WithBinding(ctx context.Context, b *Binding) context.Context {
	return context.WithValue(ctx, bindingKey{}, b)
}

// FromContext returns the collaboration authority associated with this execution.
func FromContext(ctx context.Context) *Binding { b, _ := ctx.Value(bindingKey{}).(*Binding); return b }

// RestorePlan refreshes the authenticated parent snapshot before replay.
// Signed provider/tool history remains untouched. Only collaboration events
// and their derived file references are projected through the latest plan.
func (b *Binding) RestorePlan(ctx context.Context) error {
	if b == nil || b.Child != nil || b.Runtime == nil || b.Runtime.Store == nil || b.Scope.ID == "" {
		return nil
	}
	g, err := b.Runtime.Store.Read(ctx, b.Scope)
	if err != nil {
		return err
	}
	if !b.Runtime.canAccess(g) || g.Rebinding || (b.ParentOwner != "" && b.ParentOwner != g.ParentOwner) {
		return ErrScope
	}
	point := g.ExecutionPoint()
	if point.AwaitingReconciliation || point.Legacy {
		return ErrEffectPending
	}
	if g.PlanRevision > 0 {
		b.plan = g
	}
	// Supplement is a user event, not a plan revision. A saved cursor
	// can already cover it, so Poll alone cannot rebuild the evidence fence.
	b.restoredSupplement = ""
	for i := len(g.Events) - 1; i >= 0; i-- {
		ev := g.Events[i]
		if ev.Kind == "supplement" && ev.From == "user" {
			b.restoredSupplement = ev.Content
			break
		}
	}
	return nil
}

// RestoredSupplement returns the latest durable, server-accepted change of
// direction for this authorized parent, never a checkpoint's copy.
func (b *Binding) RestoredSupplement() string { return b.restoredSupplement }

// PlanRevision returns the plan revision observed at the current model
// boundary. Tools pass it to dispatch as a fence: a response produced before
// a newer goal revision cannot create work under the new plan.
func (b *Binding) PlanRevision() int64 {
	if b == nil || b.plan == nil {
		return 0
	}
	return b.plan.PlanRevision
}

// HasRevisedPlan reports whether replay uses a revised parent snapshot.
func (b *Binding) HasRevisedPlan() bool { return b != nil && b.plan != nil }

// ParentTextOnly is a restriction, not a delivery grant. Cancellation or
// lease loss alone does not imply that the user revised the plan.
func (b *Binding) ParentTextOnly() bool {
	if b == nil || b.Child != nil {
		return false
	}
	if b.webParent && b.planUnreadable {
		return true
	}
	return b.plan != nil && b.plan.LocalOwner == "" && b.plan.Goals != nil && b.plan.Goals.NoFiles
}

// PlanEvent never accepts a checkpoint's copy in preference to the durable
// event. An old checkpoint may contain a superseded answer or file.
func (b *Binding) PlanEvent(e Event) (Event, bool) {
	if !b.HasRevisedPlan() {
		return e, true
	}
	g := b.plan
	if !g.visibleEvent(e) {
		return Event{}, false
	}
	for _, recorded := range g.Events {
		if recorded.Sequence != e.Sequence || recorded.RunID != e.RunID || recorded.Kind != e.Kind || recorded.From != e.From {
			continue
		}
		if g.FilesAllowed() || e.Kind != "succeeded" {
			return recorded, true
		}
		var data struct {
			SessionID string `json:"session_id"`
			Result    Result `json:"result"`
		}
		if json.Unmarshal([]byte(recorded.Content), &data) != nil {
			return Event{}, false
		}
		data.Result.Artifacts = nil
		SealResultSourceProof(&data.Result, e.Kind, data.SessionID)
		raw, err := json.Marshal(data)
		if err != nil {
			return Event{}, false
		}
		recorded.Content = string(raw)
		return recorded, true
	}
	return Event{}, false
}

// Poll reads unseen mailbox events and advances the model-delivery cursor.
func (b *Binding) Poll(ctx context.Context) ([]Event, error) {
	if b.Child != nil {
		// Inbox checks ownership on the same snapshot as the mailbox.
		events, err := b.Runtime.Inbox(ctx, *b.Child, b.Seen)
		if err == nil {
			for _, e := range events {
				b.Seen = max(b.Seen, e.Sequence)
			}
		}
		return events, err
	}
	g, err := b.Runtime.Store.Read(ctx, b.Scope)
	if err != nil {
		return nil, err
	}
	if !b.Runtime.canAccess(g) || g.Rebinding {
		return nil, ErrScope
	}
	if g.Status != "active" || localParentExpired(g, time.Now()) {
		return nil, ErrClosed
	}
	if b.ParentOwner != "" && (g.ParentOwner != b.ParentOwner || time.Now().After(g.ParentLease)) {
		return nil, ErrConflict
	}
	if g.PlanRevision > 0 {
		b.plan = g
	}
	var out []Event
	if b.Recovered {
		out = append(
			out,
			Event{
				From: "runtime",
				Kind: "recovered",
				Content: "Recovered an unfinished delegation. Original task: " + g.CurrentGoal() +
					". Review its durable results and current states before continuing. Uncertain " +
					"executions must be checked before repeating actions.",
			},
		)
		b.Recovered = false
	}
	for _, e := range g.Events {
		if e.Sequence > b.Seen {
			if event, ok := b.PlanEvent(e); ok {
				out = append(out, event)
			}
		}
	}
	b.Seen = g.NextSequence
	return out, nil
}

// BeforeFinish either atomically closes the group, or delivers unseen results
// so the engine must call the model again. Polling always checks durable state
// first; events committed before waiting are not lost.
func (b *Binding) BeforeFinish(ctx context.Context) ([]Event, error) {
	return b.BeforeReviewedFinish(ctx, false)
}

// BeforeReviewedFinish lets the lead close from independently verified
// evidence for this plan. It never marks a blocked member as successful.
func (b *Binding) BeforeReviewedFinish(ctx context.Context, verified bool) ([]Event, error) {
	var reviewed *int64
	if verified && b.Child == nil && b.ParentOwner != "" {
		var revision int64
		if b.plan != nil {
			revision = b.plan.PlanRevision
		}
		reviewed = &revision
	}
	if b.Child != nil {
		return b.Poll(ctx)
	}
	for {
		if b.HasInput != nil {
			ready, err := b.HasInput(ctx)
			if err != nil {
				return nil, err
			}
			if ready {
				return nil, ErrInput
			}
		}
		done, err := b.Runtime.finish(b.Context(ctx), b.Scope, b.Seen, reviewed)
		if err != nil {
			return nil, err
		}
		if done {
			return nil, nil
		}
		events, err := b.Poll(ctx)
		if err != nil {
			return nil, err
		}
		if len(events) > 0 {
			return events, nil
		}
		_, err = b.Wait(ctx, b.Seen, time.Second)
		if err != nil {
			return nil, err
		}
	}
}

// End owns cleanup, including unexpected engine exits and user cancellation.
// A durable prompt suspension keeps the group open for the resumed engine.
func (b *Binding) End(suspended bool) {
	if b.Child != nil {
		return
	}
	if b.OnEnd != nil {
		defer b.endOnce.Do(b.OnEnd)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	g, err := b.Runtime.Store.Read(ctx, b.Scope)
	// Completion follows End. A final read also covers a revision committed
	// after the last successful poll, including the error/stop path. Never
	// replace an observed restriction with a failed read.
	b.planUnreadable = err != nil
	if err == nil && g.LocalOwner == "" && g.PlanRevision > 0 && g.Goals == nil {
		b.planUnreadable = true
	}
	if err == nil && g.LocalOwner == "" && g.Goals != nil && g.Goals.NoFiles {
		b.plan = g
	}
	if err == nil && g.LocalOwner != "" {
		if suspended && g.recoverableWait(time.Now()) {
			return
		}
		if b.Runtime.IsLocal(g) && g.Status == "active" {
			_ = b.Runtime.Cancel(b.Context(ctx), b.Scope)
		}
		return
	}
	if err == nil && g.Status == "active" && g.ParentWait != nil {
		return
	} // retain lease until the old stream has settled
	if suspended {
		_ = b.Runtime.Store.Change(
			b.Context(ctx),
			b.Scope,
			func(g *Group) error { g.ParentOwner = ""; g.ParentLease = time.Time{}; return nil },
		)
		return
	}
	// A turn that never delegated has nothing to cancel. Completing it keeps
	// idle children from earlier turns addressable by the next human turn.
	if delegated, err := b.HasDelegatedWork(ctx); err == nil && !delegated {
		if done, err := b.Runtime.Finish(b.Context(ctx), b.Scope, b.Seen); err == nil && done {
			return
		}
	}
	_ = b.Runtime.Cancel(b.Context(ctx), b.Scope)
}

// MessageParent publishes an idempotent child message while its execution lease remains valid.
func (b *Binding) MessageParent(ctx context.Context, key, content string) error {
	return b.MessageParentWithSourceProof(ctx, key, content, nil)
}

// MessageParentWithSourceProof persists server provenance beside the exact
// mailbox message. A nil proof is kept nil so legacy/unprovable content fails
// closed before replay.
func (b *Binding) MessageParentWithSourceProof(
	ctx context.Context, key, content string, proof *types.ResultSourceProof,
) error {
	if b.Child == nil {
		return errors.New("only child agents can address /root")
	}
	if key == "" || len(key) > 512 || len(content) == 0 || len(content) > 16000 {
		return errors.New("invalid message")
	}
	return b.Runtime.changeWhenResumed(ctx, *b.Child, func(g *Group) error {
		if g.Requests[key] != "" {
			return nil
		}
		if g.Status != "active" {
			return ErrClosed
		}
		m, err := b.Runtime.ownedMember(g, *b.Child)
		if err != nil {
			return err
		}
		r := current(m)
		if r.Paused {
			return errPaused
		}
		if len(g.Requests) >= 512 {
			return errors.New("message budget exhausted")
		}
		if err := reserveInput(g, len(content)); err != nil {
			return err
		}
		g.NextSequence++
		r.ToolStarted = true
		event := Event{
			Sequence: g.NextSequence, From: m.Name, RunID: r.ID, Kind: "message", Content: content,
		}
		event.SourceProof = SealEventSourceProof(proof, event)
		g.Events = append(g.Events, event)
		g.Requests[key] = r.ID
		return nil
	})
}

// MemberView is the model-visible snapshot of a child and its current execution.
type MemberView struct {
	PreviousTurn    bool      `json:"previous_turn,omitempty"`
	Progress        *Progress `json:"progress,omitempty"`
	PromptID        string    `json:"prompt_id,omitempty"`
	ID              string    `json:"member_id"`
	Name            string    `json:"task_name"`
	AgentID         string    `json:"agent_id"`
	SessionID       string    `json:"session_id"`
	RunID           string    `json:"run_id"`
	Status          string    `json:"status"`
	CancelRequested bool      `json:"cancel_requested"`
	StepID          string    `json:"step_id,omitempty"`
	DependsOn       []string  `json:"depends_on,omitempty"`
	WaitingFor      []string  `json:"waiting_for,omitempty"`
	Review          bool      `json:"review,omitempty"`
	PlanRevision    int64     `json:"plan_revision,omitempty"`
}

// List lists child states, optionally filtered by task path.
func (b *Binding) List(ctx context.Context, prefix string) ([]MemberView, error) {
	g, err := b.Runtime.Store.Read(ctx, b.Scope)
	if err != nil {
		return nil, err
	}
	if !b.Runtime.canAccess(g) || localParentExpired(g, time.Now()) {
		return nil, ErrScope
	}
	out := []MemberView{}
	for _, m := range g.Members {
		if prefix != "" && prefix != "/root" && prefix != m.Name && prefix != "/root/"+m.Name {
			continue
		}
		r := current(m)
		if g.PlanRevision > 0 && (r == nil || !g.AcceptsRun(m.ID, r.ID)) {
			continue
		}
		view := MemberView{
			PreviousTurn:    m.Inherited,
			ID:              m.ID,
			Name:            m.Name,
			AgentID:         m.AgentID,
			SessionID:       m.SessionID,
			RunID:           r.ID,
			Status:          r.displayStatus(),
			CancelRequested: r.CancelRequested,
			Progress:        r.Progress,
			PromptID:        r.PromptID,
			PlanRevision:    g.PlanRevision,
		}
		if step := g.planStepForRun(m, r); step != nil {
			view.StepID = step.ID
			view.DependsOn = slices.Clone(step.Dependencies)
			view.WaitingFor = g.planStepStatus(step, r)
			view.Review = step.Review
		}
		out = append(out, view)
	}
	return out, nil
}

// ErrInput is a wake reason, never an execution failure. The engine drains the
// input through its ordinary persistence path before calling the model again.
var ErrInput = errors.New("wait interrupted by new user input")

// Wait waits for mailbox changes while allowing user steering to interrupt the wait.
func (b *Binding) Wait(ctx context.Context, after int64, duration time.Duration) (bool, error) {
	return b.Runtime.wait(ctx, b.Scope, after, duration, b.HasInput)
}

// PendingAnswer prevents an optimistic final answer while delegated work or
// unseen results still need review. Approval visibility is owned by the UI.
func (b *Binding) PendingAnswer(ctx context.Context) (bool, error) {
	if b.Child != nil {
		return false, nil
	}
	g, err := b.Runtime.Store.Read(ctx, b.Scope)
	if err != nil {
		return false, err
	}
	if b.RequireSelection && currentTurnMemberCount(g) == 0 {
		return true, nil
	}
	for _, m := range g.Members {
		if active(current(m)) {
			return true, nil
		}
	}
	for _, e := range g.Events {
		if e.Sequence > b.Seen {
			return true, nil
		}
	}
	return false, nil
}

// HasDelegatedWork reports whether this execution owns delegated work whose
// failure must be propagated instead of replaced by a fallback answer. Every
// child does. Parents must also propagate failure when selection is required,
// even if the model stopped before committing the first assignment.
func (b *Binding) HasDelegatedWork(ctx context.Context) (bool, error) {
	if b.Child != nil || b.RequireSelection {
		return true, nil
	}
	g, err := b.Runtime.Store.Read(ctx, b.Scope)
	if err != nil {
		return false, err
	}
	return currentTurnMemberCount(g) > 0 || g.NextSequence > 0, nil
}

// DeliveredEvents recovers input omitted by legacy parent snapshots without
// advancing the cursor or granting execution authority to a cancelled owner.
func (b *Binding) DeliveredEvents(ctx context.Context) ([]Event, error) {
	if err := b.Runtime.CheckParent(ctx, b.Scope, b.ParentOwner); err != nil {
		return nil, err
	}
	g, err := b.Runtime.Store.Read(ctx, b.Scope)
	if err != nil {
		return nil, err
	}
	return g.DeliveredEventsThrough(b.Seen), nil
}
