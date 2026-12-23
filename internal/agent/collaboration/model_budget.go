package collaboration

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"

	"github.com/Tencent/WeKnora/internal/types"
)

// MaxTeamModelCalls is the retired v1.3 per-engine ceiling. It remains as an
// exported compatibility constant; new work has no implicit call cap and
// finite limits come from explicit root policy.
const MaxTeamModelCalls = 16

// DefaultWebModelLimit is the retired v1.3 implicit Web ceiling. It is kept
// as an exported compatibility constant and is not applied to new tasks.
const DefaultWebModelLimit = types.MaxCollaborationConcurrency * MaxTeamModelCalls

// DefaultEntryReserve is the minimum final-response slot for an explicitly
// finite model-call limit when no larger reserve was configured. Unlimited
// tasks retain no reserve.
const DefaultEntryReserve = 2

// ModelAccount is the durable Web ledger and the pre-admission ledger for an
// optional fixed team. Its attempts are stored in the existing runtime column.
type ModelAccount struct {
	Limit    int
	Attempts []ModelAttempt
}

// ErrModelBudget indicates that no authorized model slot remains.
var ErrModelBudget = errors.New("collaboration model call budget exhausted")

// ModelBudget belongs to one root turn. Admission and settlement
// are serialized across the planner, all workers and the final entry.
type ModelBudget struct {
	parent   *Binding
	web      bool
	channel  bool
	tickets  sync.Map
	reserved int
	optional bool
	engaged  atomic.Bool
	mu       sync.Mutex
	limit    int
	calls    []ModelAttempt
}

// ModelAttempt is private accounting. Missing provider usage is unknown.
type ModelAttempt struct {
	Purpose        string          `json:",omitempty"`
	Retry          bool            `json:",omitempty"`
	Cache          *cacheCounters  `json:",omitempty"`
	Rate           types.ModelRate `json:",omitzero"`
	Ticket         string          `json:",omitempty"`
	ReservedTokens int64           `json:",omitempty"`
	ModelID        string
	Usage          *Usage
	Finished       bool
}

// NewModelBudget creates a shared in-memory budget for an ephemeral turn. A
// limit of zero or less allows provider starts without an implicit cap while
// retaining per-attempt accounting.
func NewModelBudget(limit int) *ModelBudget {
	return &ModelBudget{limit: limit, reserved: entrySlots(limit, 1)}
}

// Reserve never refunds failed or cancelled requests. For a finite budget,
// workers must leave its reserved slots available for the entry's final response.
func (b *ModelBudget) Reserve(modelID string, entry bool) (int, error) {
	return b.ReserveContext(context.Background(), modelID, entry)
}

// FixedModelBudget binds call accounting to the durable parent task.
func (p *Binding) FixedModelBudget(limit int) *ModelBudget {
	return p.FixedModelBudgetWithReserve(limit, 1)
}

// FixedModelBudgetWithReserve charges both sides of lazy team admission
// against the same durable group. The original constructor retains its ABI.
func (p *Binding) FixedModelBudgetWithReserve(limit, reserved int) *ModelBudget {
	return &ModelBudget{limit: limit, parent: p, reserved: entrySlots(limit, reserved)}
}

// DeferTeamRetries keeps the regular entry retry policy until a team forms.
// Call during setup, before publishing a binding to any engine.
func (b *ModelBudget) DeferTeamRetries() { b.optional = true }

// Solo reports whether an entry has yet to launch any team work.
func (b *ModelBudget) Solo() bool { return b != nil && b.optional && !b.engaged.Load() }

func entrySlots(limit, reserved int) int {
	if limit <= 0 {
		return 0
	}
	if reserved <= 0 {
		reserved = DefaultEntryReserve
	}
	return min(reserved, max(1, limit-1))
}

func (r *Runtime) webLimit() int {
	if r.WebModelLimit <= 0 {
		return 0
	}
	return r.WebModelLimit
}

// WebModelBudget is bound separately on every replica. Reservations compete
// on the group version, never on a process-local counter or client input. An
// unset runtime limit meters calls without imposing a server-wide call cap.
func (p *Binding) WebModelBudget() *ModelBudget {
	limit := p.Runtime.webLimit()
	return &ModelBudget{parent: p, web: true, optional: p.Child == nil, limit: limit, reserved: entrySlots(limit, p.Runtime.EntryReserve)}
}

func (g *Group) adoptModelBudget() {
	if g.ModelAccount != nil {
		g.FixedTeam.ModelLimit = g.ModelAccount.Limit
		g.FixedTeam.Attempts = g.ModelAccount.Attempts
		g.ModelAccount = nil
	}
}

func (g *Group) tightenModelBudget(limit, reserved int) {
	if g.FixedTeam != nil {
		if limit > 0 && (g.FixedTeam.ModelLimit == 0 || limit < g.FixedTeam.ModelLimit) {
			g.FixedTeam.ModelLimit = limit
		}
	} else {
		if g.ModelAccount == nil {
			g.ModelAccount = &ModelAccount{}
		}
		if limit > 0 && (g.ModelAccount.Limit == 0 || limit < g.ModelAccount.Limit) {
			g.ModelAccount.Limit = limit
		}
	}
	if limit > 0 {
		g.EntryReserve = max(g.EntryReserve, entrySlots(limit, reserved))
	}
}

func (g *Group) modelLedger() (int, *[]ModelAttempt) {
	if g.FixedTeam != nil {
		return g.FixedTeam.ModelLimit, &g.FixedTeam.Attempts
	}
	if g.ModelAccount != nil {
		return g.ModelAccount.Limit, &g.ModelAccount.Attempts
	}
	return 0, nil
}

func (b *ModelBudget) authorize(g *Group, entry bool) error {
	p := b.parent
	if err := p.Runtime.admission(g); err != nil {
		return err
	}
	if b.web && (g.LocalOwner != "" || g.FixedTeam != nil) {
		return ErrScope
	}
	if b.channel && (!p.Runtime.IsLocal(g) || g.FixedTeam != nil || (p.Child == nil && !entry)) {
		return ErrScope
	}
	if p.Child != nil {
		return b.authorizeMember(g, entry)
	}
	if p.ParentOwner == "" || p.ParentOwner != g.ParentOwner || !time.Now().Before(g.ParentLease) {
		return ErrConflict
	}
	if !b.channel && !b.web && g.FixedTeam == nil && (!b.optional || !entry || !p.Runtime.IsLocal(g)) {
		return ErrScope
	}
	return nil
}

// ReserveContext commits the slot before contacting the provider. Interrupted
// calls stay charged even when the previous process never recorded usage.
func (b *ModelBudget) ReserveContext(ctx context.Context, modelID string, entry bool) (int, error) {
	return b.ReserveBound(ctx, modelID, entry, 0)
}

// ReserveBound charges one provider start, including retries and summaries.
func (b *ModelBudget) ReserveBound(ctx context.Context, modelID string, entry bool, bound int64) (int, error) {
	return b.ReservePriced(ctx, modelID, entry, bound, types.ModelRate{})
}

// ReservePriced freezes the provider tariff with the same atomic attempt.
func (b *ModelBudget) ReservePriced(ctx context.Context, modelID string, entry bool, bound int64, rate types.ModelRate) (int, error) {
	return b.ReserveAttempt(ctx, modelID, entry, bound, rate, false, false)
}

// ReserveAttempt binds server-only classification to the same admission CAS.
func (b *ModelBudget) ReserveAttempt(ctx context.Context, modelID string, entry bool, bound int64, rate types.ModelRate, summary, retry bool) (int, error) {
	a := ModelAttempt{ModelID: modelID, ReservedTokens: bound, Rate: rate, Purpose: "business", Retry: retry}
	if summary {
		a.Purpose = "summary"
	}
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if p := b.parent; p != nil {
		var id int
		var engaged bool
		ticket := uuid.NewString()
		err := p.Runtime.Store.changeRuntime(p.Context(ctx), p.Scope, func(g *Group) error {
			if err := b.authorize(g, entry); err != nil {
				return err
			}
			engaged = g.FixedTeam != nil || currentTurnMemberCount(g) > 0
			if b.channel {
				if g.ModelAccount == nil {
					g.ModelAccount = &ModelAccount{}
				}
			} else {
				g.tightenModelBudget(b.limit, b.reserved)
			}
			if err := g.admitModel(entry, bound); err != nil {
				return err
			}
			_, attempts := g.modelLedger()
			id = g.ModelSettled.Calls + len(*attempts) + 1
			a.Ticket = ticket
			if err := g.admitCost(a, *attempts); err != nil {
				return err
			}
			*attempts = append(*attempts, a)
			return nil
		})
		if err != nil {
			return 0, err
		}
		b.tickets.Store(id, ticket)
		if engaged {
			b.engaged.Store(true)
		}
		return id, nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.limit > 0 && (len(b.calls) >= b.limit || (!entry && len(b.calls) >= b.limit-b.reserved)) {
		return 0, ErrModelBudget
	}
	b.calls = append(b.calls, a)
	return len(b.calls), nil
}

// Settle uses a one-based call identifier. Late duplicates cannot overwrite
// actual usage or charge a second time.
func (b *ModelBudget) Settle(id int, usage *types.TokenUsage) {
	if p := b.parent; p != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		// A failed settlement leaves the charge in place with unknown usage.
		// After lease loss, allow only the holder of this exact outstanding
		// reservation to record its usage. No new work or authority is granted.
		ticket, ok := b.tickets.LoadAndDelete(id)
		if !ok {
			return
		}
		_ = p.Runtime.Store.changeRuntime(ctx, p.Scope, func(g *Group) error {
			_, attempts := g.modelLedger()
			if attempts != nil {
				for i := range *attempts {
					attempt := &(*attempts)[i]
					if attempt.Ticket != ticket || attempt.Finished {
						continue
					}
					attempt.Ticket = ""
					settleAttempt(attempt, usage)
					if b.channel {
						g.foldAttempt(attempt)
						g.ModelSettled.absorb(*attempt)
						*attempts = append((*attempts)[:i], (*attempts)[i+1:]...)
					}
					return nil
				}
			}
			return ErrConflict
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
		a.Cache = cacheReport(usage)
		a.Usage = (&Usage{PromptTokens: usage.PromptTokens, CompletionTokens: usage.CompletionTokens, TotalTokens: usage.TotalTokens}).counts()
	}
}
