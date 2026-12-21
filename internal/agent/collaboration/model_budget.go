package collaboration

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
)

// MaxTeamModelCalls caps calls for a single team engine.
const MaxTeamModelCalls = 16

// ErrModelBudget indicates that no authorized model slot remains.
var ErrModelBudget = errors.New("collaboration model call budget exhausted")

// ModelBudget belongs to one live channel turn. Admission and settlement
// are serialized across the planner, all workers and the final entry.
type ModelBudget struct {
	parent *Binding
	mu     sync.Mutex
	limit  int
	calls  []ModelAttempt
}

// ModelAttempt is private accounting. Missing provider usage is unknown.
type ModelAttempt struct {
	ModelID  string
	Usage    *Usage
	Finished bool
}

// NewModelBudget creates a shared in-memory limit for an ephemeral turn.
func NewModelBudget(limit int) *ModelBudget {
	return &ModelBudget{limit: limit}
}

// Reserve never refunds failed or cancelled requests. Workers must leave
// the last slot available for the entry's final response.
func (b *ModelBudget) Reserve(modelID string, entry bool) (int, error) {
	return b.ReserveContext(context.Background(), modelID, entry)
}

// FixedModelBudget binds call accounting to the durable parent task.
func (p *Binding) FixedModelBudget(limit int) *ModelBudget {
	return &ModelBudget{limit: limit, parent: p}
}

// ReserveContext commits the slot before contacting the provider. Interrupted
// calls stay charged even when the previous process never recorded usage.
func (b *ModelBudget) ReserveContext(ctx context.Context, modelID string, entry bool) (int, error) {
	if p := b.parent; p != nil {
		var id int
		err := p.Runtime.Store.changeRuntime(p.Context(ctx), p.Scope, func(g *Group) error {
			f := g.FixedTeam
			if f == nil || g.Status != "active" || p.ParentOwner == "" || g.ParentOwner != p.ParentOwner || ctx.Err() != nil {
				return ErrScope
			}
			if f.ModelLimit == 0 || f.ModelLimit > b.limit {
				f.ModelLimit = b.limit
			}
			id = len(f.Attempts) + 1
			if id > f.ModelLimit || (!entry && id == f.ModelLimit) {
				return ErrModelBudget
			}
			f.Attempts = append(f.Attempts, ModelAttempt{ModelID: modelID})
			return nil
		})
		if err != nil {
			return 0, err
		}
		return id, nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.calls) >= b.limit || (!entry && len(b.calls)+1 >= b.limit) {
		return 0, ErrModelBudget
	}
	b.calls = append(b.calls, ModelAttempt{ModelID: modelID})
	return len(b.calls), nil
}

// Settle uses a one-based call identifier. Late duplicates cannot overwrite
// actual usage or charge a second time.
func (b *ModelBudget) Settle(id int, usage *types.TokenUsage) {
	if p := b.parent; p != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		// A failed settlement leaves the charge in place with unknown usage.
		_ = p.Runtime.Store.changeRuntime(p.Context(ctx), p.Scope, func(g *Group) error {
			f := g.FixedTeam
			if f == nil || id < 1 || id > len(f.Attempts) || f.Attempts[id-1].Finished {
				return ErrConflict
			}
			settleAttempt(&f.Attempts[id-1], usage)
			return nil
		})
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if id < 1 || id > len(b.calls) || b.calls[id-1].Finished {
		return
	}
	settleAttempt(&b.calls[id-1], usage)
}

func settleAttempt(a *ModelAttempt, usage *types.TokenUsage) {
	a.Finished = true
	if usage != nil {
		a.Usage = (&Usage{PromptTokens: usage.PromptTokens, CompletionTokens: usage.CompletionTokens, TotalTokens: usage.TotalTokens}).counts()
	}
}
