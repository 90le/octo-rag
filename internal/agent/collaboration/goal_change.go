package collaboration

import (
	"context"
)

// GoalChange points to the original user event in the durable mailbox.
// Reusing a run never grants new data or renews the original deadline.
type GoalChange struct {
	Sequence    int64
	Revision    int64
	RetainedRun string `json:",omitempty"`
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
	if g.narrowed() {
		next.RetainedRun = g.Changes[len(g.Changes)-1].RetainedRun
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
		next.RetainedRun = sel.run
		for _, m := range g.Members {
			v := current(m)
			if m == keep || m.Inherited || v == nil || v.CancelRequested {
				continue
			}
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
