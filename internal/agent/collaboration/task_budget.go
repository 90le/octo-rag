package collaboration

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
)

var (
	// ErrBudgetExceeded means this turn cannot admit more work.
	ErrBudgetExceeded = errors.New("collaboration task budget exhausted")
	// ErrConcurrencyBusy indicates that no new external dispatch has started.
	ErrConcurrencyBusy = errors.New("all collaboration slots are occupied")
)

type budgetOwnerKey struct{}

// Stored in the root CAS aggregate. Empty external entries are durable
// reservations whose running slots were released. Never persist a prompt.
type taskBudget struct {
	Used     int
	External map[string]externalReservation `json:",omitempty"`
}

type externalReservation struct {
	Owner string `json:",omitempty"`
	Slots int    `json:",omitempty"`
}

func (g *Group) reserveTasks(count int) error {
	if g.RootBudget == nil {
		return nil
	} // Legacy and Web-only groups keep the admission rules they started with.
	if count <= 0 || g.RootBudget.Used < 0 || count > types.MaxCollaborationMembers-g.RootBudget.Used {
		return ErrBudgetExceeded
	}
	g.RootBudget.Used += count
	return nil
}

func (g *Group) reserveExternalTasks(count, limit int) error {
	if g.RootBudget == nil {
		return nil
	}
	if count <= 0 || g.RootBudget.Used < 0 || count > limit-g.RootBudget.Used {
		return ErrBudgetExceeded
	}
	g.RootBudget.Used += count
	return nil
}

func (g *Group) externalSlots() int {
	occupied := 0
	if g.RootBudget != nil {
		for _, claim := range g.RootBudget.External {
			// A superseded parent cannot continue its calls; its task charges remain.
			if claim.Owner == g.ParentOwner {
				occupied += claim.Slots
			}
		}
	}
	return occupied
}

// ReserveExternal admits a direct Lead call to a distinct remote runtime.
// Fixed seats use SpawnBatch instead. No binding means a standalone Lead:
// the channel retains its own existing budget. A slot bounds dispatch, so
// callers can run a larger admitted batch serially, without blocking here.
func ReserveExternal(ctx context.Context, key string, count int) (int, func(), error) {
	if cfg := types.CollaborationConfigFromContext(ctx); cfg != nil && cfg.ExternalMaxTurnCalls > 0 {
		return ReserveExternalWithLimit(ctx, key, count, cfg.ExternalMaxTurnCalls)
	}
	return ReserveExternalWithLimit(ctx, key, count, types.DefaultExternalMaxTurnCalls)
}

// ReserveExternalWithLimit admits a direct Lead call to a distinct remote
// runtime while bounding cumulative turn reservations to maxTurnCalls (1..32,
// defaulting to DefaultExternalMaxTurnCalls).
func ReserveExternalWithLimit(ctx context.Context, key string, count, maxTurnCalls int) (int, func(), error) {
	b, _ := ctx.Value(budgetOwnerKey{}).(*Binding)
	if ctx.Err() != nil {
		return 0, nil, ctx.Err()
	}
	if key == "" || count < 1 {
		return 0, nil, ErrScope
	}
	if b == nil {
		return 0, func() {}, nil
	}
	if b.Runtime == nil || b.Child != nil || b.ParentOwner == "" {
		return 0, nil, ErrScope
	}
	limit := types.NormalizeExternalMaxTurnCalls(maxTurnCalls, 0)
	digest := fmt.Sprintf("%x", sha256.Sum256([]byte(key)))
	owner := b.ParentOwner
	r := b.Runtime
	scope := b.Scope
	slots := 0
	err := r.Store.Change(b.Context(ctx), scope, func(g *Group) error {
		if !r.IsLocal(g) || g.PlanRevision != 0 || g.RootBudget == nil {
			return ErrScope
		}
		if e := r.admission(g); e != nil {
			return e
		}
		budget := g.RootBudget
		if _, dup := budget.External[digest]; dup {
			return ErrConflict
		}
		if err := g.reserveExternalTasks(count, limit); err != nil {
			return err
		}
		available := r.groupLimit(g) - g.externalSlots() - g.activeMemberSlots()
		if available <= 0 {
			return ErrConcurrencyBusy
		}
		slots = min(count, available)
		if budget.External == nil {
			budget.External = make(map[string]externalReservation)
		}
		budget.External[digest] = externalReservation{Owner: owner, Slots: slots}
		return nil
	})
	if err != nil {
		return 0, nil, err
	}
	return slots, func() {
		cleanup, stop := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer stop()
		_ = r.Store.Change(cleanup, scope, func(g *Group) error {
			if g.ParentOwner == owner && g.RootBudget != nil && g.RootBudget.External[digest].Owner == owner {
				g.RootBudget.External[digest] = externalReservation{}
			}
			return nil
		})
	}, nil
}
