package collaboration

import (
	"context"
	"time"
)

func (g *Group) allPathsBlocked() bool {
	anyBlocked := false
	for _, m := range g.Members {
		if m.Inherited {
			continue
		}
		v := current(m)
		if v == nil || v.CancelRequested {
			continue
		}
		if v.State != "needs_attention" || v.Failure != "no_progress" {
			return false
		}
		anyBlocked = true
	}
	return anyBlocked
}

// HoldForProgress records a review boundary only after all independent work
// has settled. Keep the durable events and receipts. The old owner must not
// automatically replay work after a hold.
func (b *Binding) HoldForProgress(ctx context.Context) (bool, error) {
	if b.Child != nil || b.Runtime == nil || b.ParentOwner == "" {
		return false, ErrScope
	}
	paused := false
	err := b.Runtime.Store.Change(b.Context(ctx), b.Scope, func(g *Group) error {
		paused = false
		if g.Status != "active" || g.Rebinding || !b.Runtime.canAccess(g) || g.ParentOwner != b.ParentOwner || g.deadlineReached(time.Now()) {
			return ErrClosed
		}
		if g.NextSequence > b.Seen {
			return nil
		}
		for _, m := range g.Members {
			if !m.Inherited && active(current(m)) {
				return nil
			}
		}
		g.noteStop("no_progress")
		cancelGroup(g)
		paused = true
		return nil
	})
	return paused, err
}
