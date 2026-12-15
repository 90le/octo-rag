package collaboration

import (
	"context"
	"encoding/json"
	"strings"
	"time"
)

// GoalChange points to the original user event in the durable mailbox.
// Reusing a run never grants new data or renews the original deadline.
type GoalChange struct {
	Sequence       int64
	Revision       int64
	RetainedRun    string   `json:",omitempty"`
	ReusedEvidence int64    `json:",omitempty"`
	Invalidated    []string `json:",omitempty"`
	NoFiles        bool     `json:",omitempty"`
}

type forbidGoalFilesKey struct{}

// WithoutGoalFiles narrows delivery for this turn only. No text or model
// output can turn a previously blocked channel into an allowed destination.
func WithoutGoalFiles(ctx context.Context) context.Context {
	return context.WithValue(ctx, forbidGoalFilesKey{}, true)
}

// A terminal run can only be reused when its unique success event carries
// a result tied to its own child session. No answer is copied into the plan.
func (g *Group) reusableEvent(m *Member, v *Run) (int64, error) {
	var seq int64
	for _, e := range g.Events {
		if e.RunID != v.ID || e.Kind != "succeeded" {
			continue
		}
		var payload struct {
			SessionID string `json:"session_id"`
			Result    Result `json:"result"`
		}
		if seq != 0 || e.From != m.Name || e.Sequence <= 0 || e.Sequence > g.NextSequence || json.Unmarshal([]byte(e.Content), &payload) != nil ||
			m.SessionID == "" || payload.SessionID != m.SessionID || !payload.Result.CanDeliverArtifacts(e.Kind) ||
			(strings.TrimSpace(payload.Result.Answer) == "" && len(payload.Result.Artifacts) == 0) {
			return 0, ErrConflict
		}
		seq = e.Sequence
	}
	if seq == 0 {
		return 0, ErrConflict
	}
	return seq, nil
}

type goalSelection struct {
	revision int64
	id, run  string
}

// WithRetainedRun binds an authenticated channel selection to its displayed
// execution snapshot. It supplies no authorization on its own.
func WithRetainedRun(ctx context.Context, revision int64, id, run string) context.Context {
	return context.WithValue(ctx, goalSelection{}, goalSelection{revision, id, run})
}

func (g *Group) narrowed() bool {
	return len(g.Changes) > 0 && g.Changes[len(g.Changes)-1].RetainedRun != ""
}

func (g *Group) retained(run string) bool {
	return run == "" || !g.narrowed() || g.Changes[len(g.Changes)-1].RetainedRun == run
}

func (g *Group) revise(ctx context.Context) error {
	next := GoalChange{Revision: int64(len(g.Changes)) + 1}
	if len(g.Changes) > 0 {
		prev := g.Changes[len(g.Changes)-1]
		next.NoFiles = prev.NoFiles
		next.RetainedRun = prev.RetainedRun
		next.ReusedEvidence = prev.ReusedEvidence
	}
	if denied, _ := ctx.Value(forbidGoalFilesKey{}).(bool); denied {
		next.NoFiles = true
	}
	if sel, ok := ctx.Value(goalSelection{}).(goalSelection); ok {
		if sel.revision <= 0 || sel.revision > g.Revision || sel.revision < g.GoalFence || sel.run == "" || !g.retained(sel.run) {
			return ErrConflict
		}
		keep, err := member(g, sel.id)
		if err != nil || keep.ID != sel.id || keep.Inherited || current(keep) == nil || current(keep).ID != sel.run || current(keep).CancelRequested {
			return ErrConflict
		}
		kept := current(keep)
		if !active(kept) && !kept.Result.CanDeliverArtifacts(kept.State) {
			return ErrConflict
		}
		if kept.Inherited || (active(kept) && kept.expired(time.Now())) {
			return ErrConflict
		}
		if !active(kept) {
			seq, err := g.reusableEvent(keep, kept)
			if err != nil {
				return err
			}
			next.ReusedEvidence = seq
		}
		next.RetainedRun = sel.run
		for _, m := range g.Members {
			v := current(m)
			if m == keep || m.Inherited || v == nil || v.CancelRequested {
				continue
			}
			next.Invalidated = append(next.Invalidated, v.ID)
			v.ControlVersion++
			v.CancelRequested = true
			if v.State == "queued" || v.State == "waiting" {
				v.State = "interrupted"
				publish(g, m, v)
			}
		}
	}
	next.Sequence = g.NextSequence + 1
	g.Changes = append(g.Changes, next)
	return nil
}
