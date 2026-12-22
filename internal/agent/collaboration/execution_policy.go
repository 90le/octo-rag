package collaboration

import (
	"math"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
)

type modelPolicyError string

func (e modelPolicyError) Error() string      { return string(e) }
func (e modelPolicyError) Unwrap() error      { return ErrModelBudget }
func (e modelPolicyError) ReasonCode() string { return string(e) }

const (
	ErrModelTokenBound  modelPolicyError = "model_token_bound"
	ErrModelTokenBudget modelPolicyError = "model_token_budget"
)

// ModelTotals is the settled prefix of the same ledger. Ordinary IM turns
// keep only in-flight tickets and these counters, not one row per completion.
type ModelTotals struct {
	Calls     int
	Tokens    int64
	Unknown   int
	Unbounded bool
}

func (totals *ModelTotals) absorb(a ModelAttempt) {
	totals.Calls++
	charge := a.ReservedTokens
	if a.Usage != nil && a.Usage.TotalTokens > 0 {
		charge = int64(a.Usage.TotalTokens)
	} else {
		totals.Unknown++
	}
	if charge <= 0 || charge > math.MaxInt64-totals.Tokens {
		totals.Unbounded = true
		return
	}
	totals.Tokens += charge
}

// ExecutionPolicy is a root-only snapshot. The attempts remain the sole ledger
// when an optional entry becomes a fixed team, or when a lease is replaced.
type ExecutionPolicy struct {
	Version        int
	Source         string
	ModelCallLimit int
	TokenLimit     int64
}

func (g *Group) applyExecutionPolicy(cfg *types.CollaborationConfig) error {
	if g.ExecutionPolicy == nil {
		source := cfg.PolicyOrigin
		if g.Configured {
			source = "legacy"
		}
		if source == "" {
			source = "runtime"
		}
		g.ExecutionPolicy = &ExecutionPolicy{Version: 1, Source: source}
	}
	p := g.ExecutionPolicy
	if p.Version != 1 || p.ModelCallLimit < 0 || p.TokenLimit < 0 {
		return ErrScope
	}
	for _, c := range []*types.CollaborationConfig{g.Config, cfg} {
		if c == nil {
			continue
		}
		if n := c.ModelCallLimit; n > 0 && (p.ModelCallLimit == 0 || n < p.ModelCallLimit) {
			p.ModelCallLimit = n
		}
		if n := c.TokenLimit; n > 0 && (p.TokenLimit == 0 || n < p.TokenLimit) {
			p.TokenLimit = n
		}
	}
	cfg.ModelCallLimit, cfg.TokenLimit = p.ModelCallLimit, p.TokenLimit
	if g.Config != nil {
		g.Config.ModelCallLimit, g.Config.TokenLimit = p.ModelCallLimit, p.TokenLimit
	}
	return nil
}

// admitModel runs inside the same CAS that appends the attempt. Only a
// trustworthy upper bound can authorize a finite token policy. An unanswered
// call retains its reservation; an unbounded legacy charge of unknown size
// precludes further finite work until reconciled.
func (g *Group) admitModel(entry bool, bound int64) error {
	limit, attempts := g.modelLedger()
	if attempts == nil {
		return ErrScope
	}
	var tokens int64
	if p := g.ExecutionPolicy; p != nil {
		if p.Version != 1 || p.ModelCallLimit < 0 || p.TokenLimit < 0 {
			return ErrScope
		}
		if p.ModelCallLimit > 0 && (limit == 0 || p.ModelCallLimit < limit) {
			limit = p.ModelCallLimit
		}
		tokens = p.TokenLimit
	}
	used := g.ModelSettled.Calls + len(*attempts)
	if limit > 0 {
		reserved := min(max(g.EntryReserve, 1), max(limit-1, 1))
		if used >= limit || (!entry && used >= limit-reserved) {
			return ErrModelBudget
		}
	}
	if tokens == 0 {
		return nil
	}
	if bound <= 0 || g.ModelSettled.Unbounded {
		return ErrModelTokenBound
	}
	if bound > tokens || g.ModelSettled.Tokens > tokens-bound {
		return ErrModelTokenBudget
	}
	remaining := tokens - bound - g.ModelSettled.Tokens
	for _, a := range *attempts {
		charge := a.ReservedTokens
		if a.Finished && a.Usage != nil && a.Usage.TotalTokens > 0 {
			charge = int64(a.Usage.TotalTokens)
		}
		if charge <= 0 {
			return ErrModelTokenBound
		}
		if charge > remaining {
			return ErrModelTokenBudget
		}
		remaining -= charge
	}
	return nil
}

// ChannelModelBudget meters an ordinary IM collaboration without introducing
// the legacy Web pool or a fixed-team engine ceiling.
func (p *Binding) ChannelModelBudget() *ModelBudget {
	return &ModelBudget{parent: p, channel: true}
}

func (b *ModelBudget) ChannelOnly() bool { return b != nil && b.channel }

// BindChannelMember uses the parent's policy, never its execution authority.
func (b *ModelBudget) BindChannelMember(member *Binding) (*ModelBudget, error) {
	if b == nil || b.parent == nil || b.web || b.parent.Child != nil || member == nil || member.Child == nil ||
		member.Runtime != b.parent.Runtime || member.Scope != b.parent.Scope || member.Child.Scope != member.Scope ||
		b.parent.ParentOwner == "" || member.Child.Run.claimParent != b.parent.ParentOwner {
		return nil, ErrScope
	}
	return &ModelBudget{parent: member, channel: b.channel, limit: b.limit, reserved: b.reserved}, nil
}

func (b *ModelBudget) authorizeMember(g *Group, entry bool) error {
	p := b.parent
	w := p.Child
	if entry || w.Scope != p.Scope || (!b.web && !p.Runtime.IsLocal(g)) {
		return ErrScope
	}
	if w.Run.claimParent != g.ParentOwner ||
		(g.ParentOwner != "" && !time.Now().Before(g.ParentLease)) ||
		(g.ExecutionPolicy != nil && g.ParentOwner == "") {
		return ErrConflict
	}
	m, err := p.Runtime.ownedMember(g, *w)
	if err != nil {
		return err
	}
	if current(m).Paused {
		return ErrConflict
	}
	return nil
}
