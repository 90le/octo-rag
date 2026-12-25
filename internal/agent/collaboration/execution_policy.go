package collaboration

import (
	"math"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
)

type modelPolicyError string

// Error returns the stable policy code.
func (e modelPolicyError) Error() string { return string(e) }

// Unwrap preserves the shared budget sentinel for older callers.
func (e modelPolicyError) Unwrap() error { return ErrModelBudget }

// ReasonCode supports channel-specific error presentation.
func (e modelPolicyError) ReasonCode() string { return string(e) }

const (
	// ErrModelCostBound denies a request with an unknown or incompatible tariff.
	ErrModelCostBound modelPolicyError = "model_cost_bound"
	// ErrModelCostBudget indicates insufficient unreserved cost.
	ErrModelCostBudget modelPolicyError = "model_cost_budget"
	// ErrModelTokenBound indicates a missing provider ceiling.
	ErrModelTokenBound modelPolicyError = "model_token_bound"
	// ErrModelTokenBudget indicates insufficient unreserved tokens.
	ErrModelTokenBudget modelPolicyError = "model_token_budget"
)

// ModelTotals is the settled prefix of the same ledger. Ordinary IM turns
// keep only in-flight tickets and these counters, not one row per completion.
type ModelTotals struct {
	CostMicros int64
	Currency   string
	Unpriced   bool
	Calls      int
	Tokens     int64
	Unknown    int
	Unbounded  bool
}

func (totals *ModelTotals) absorb(a ModelAttempt) {
	totals.Calls++
	cost, ok := a.costMicros()
	if !ok || (totals.Currency != "" && totals.Currency != a.Rate.Currency) || cost > math.MaxInt64-totals.CostMicros {
		totals.Unpriced = true
	} else {
		totals.Currency = a.Rate.Currency
		totals.CostMicros += cost
	}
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
	CostLimitMicros int64
	CostCurrency    string
	Version         int
	Source          string
	// Sources keeps the per-field origin chosen by the shared policy resolver
	// when a group is created. It is copied from CollaborationConfig and
	// survives retries, model switches and lease handover.
	Sources        map[string]string `json:",omitempty"`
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
	if p.Version != 1 || p.ModelCallLimit < 0 || p.TokenLimit < 0 || p.CostLimitMicros < 0 {
		return ErrScope
	}
	if p.Sources == nil {
		p.Sources = map[string]string{}
	}
	if cfg != nil {
		for field, source := range cfg.PolicySources {
			if _, exists := p.Sources[field]; !exists && source != "" {
				p.Sources[field] = source
			}
		}
	}
	for _, c := range []*types.CollaborationConfig{g.Config, cfg} {
		if c == nil {
			continue
		}
		if n := c.CostLimitMicros; n > 0 {
			if p.CostLimitMicros > 0 && c.CostCurrency != p.CostCurrency {
				return ErrModelCostBound
			}
			if p.CostLimitMicros == 0 || n < p.CostLimitMicros {
				p.CostLimitMicros, p.CostCurrency = n, c.CostCurrency
			}
		}
		if n := c.ModelCallLimit; n > 0 && (p.ModelCallLimit == 0 || n < p.ModelCallLimit) {
			p.ModelCallLimit = n
		}
		if n := c.TokenLimit; n > 0 && (p.TokenLimit == 0 || n < p.TokenLimit) {
			p.TokenLimit = n
		}
	}
	cfg.CostLimitMicros, cfg.CostCurrency = p.CostLimitMicros, p.CostCurrency
	cfg.ModelCallLimit, cfg.TokenLimit = p.ModelCallLimit, p.TokenLimit
	if g.Config != nil {
		g.Config.CostLimitMicros, g.Config.CostCurrency = p.CostLimitMicros, p.CostCurrency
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
		if p.Version != 1 || p.ModelCallLimit < 0 || p.TokenLimit < 0 || p.CostLimitMicros < 0 {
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

// costMicros rounds up once per attempt. If only a total is known use
// the larger rate. Missing usage keeps the full reservation.
func (a ModelAttempt) costMicros() (int64, bool) {
	r := a.Rate
	if (r.Currency != "USD" && r.Currency != "CNY") || r.InputNanos <= 0 || r.OutputNanos <= 0 {
		return 0, false
	}
	total := a.ReservedTokens
	if a.Finished && a.Usage != nil && a.Usage.TotalTokens > 0 {
		total = int64(a.Usage.TotalTokens)
	}
	rate := max(r.InputNanos, r.OutputNanos)
	if total <= 0 || total > math.MaxInt64/rate {
		return 0, false
	}
	nanos := total * rate
	if a.Finished && a.Usage != nil && total == int64(a.Usage.PromptTokens+a.Usage.CompletionTokens) {
		nanos = int64(a.Usage.PromptTokens)*r.InputNanos + int64(a.Usage.CompletionTokens)*r.OutputNanos
	}
	return (nanos-1)/1000 + 1, true
}

func (g *Group) admitCost(a ModelAttempt, attempts []ModelAttempt) error {
	p := g.ExecutionPolicy
	if p == nil || p.CostLimitMicros == 0 {
		return nil
	}
	if g.ModelSettled.Unpriced || (g.ModelSettled.Calls > 0 && g.ModelSettled.Currency != p.CostCurrency) {
		return ErrModelCostBound
	}
	remaining := p.CostLimitMicros - g.ModelSettled.CostMicros
	if a.Rate.Currency != p.CostCurrency {
		return ErrModelCostBound
	}
	cost, ok := a.costMicros()
	if !ok {
		return ErrModelCostBound
	}
	if cost > remaining {
		return ErrModelCostBudget
	}
	remaining -= cost
	for _, prev := range attempts {
		cost, ok = prev.costMicros()
		if !ok || prev.Rate.Currency != p.CostCurrency {
			return ErrModelCostBound
		}
		if cost > remaining {
			return ErrModelCostBudget
		}
		remaining -= cost
	}
	return nil
}

// ChannelModelBudget meters an ordinary IM collaboration without introducing
// the legacy Web pool or a fixed-team engine ceiling.
func (p *Binding) ChannelModelBudget() *ModelBudget {
	return &ModelBudget{parent: p, channel: true}
}

// ChannelOnly identifies a non-fixed IM turn with ordinary retry semantics.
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

// A parent waiting on children may yield its Web lease. Only the same
// generation can continue until the durable owner actually rotates.
func (g *Group) claimCurrent(w Work, now time.Time) bool {
	if w.Run.claimParent == "" && g.ExecutionPolicy == nil {
		return true
	}
	return w.Run.claimParent != "" && w.Run.claimParent == g.ParentOwner &&
		(now.Before(g.ParentLease) || (g.LocalOwner == "" && g.ParentWait != nil))
}

// On takeover a running tool may already have produced a side effect. Never
// silently replay it. Keep children whose own lease is still live so a parent
// takeover does not kill healthy in-flight workers, and leave queued work intact.
func (g *Group) retireRunningChildren(now time.Time) {
	for _, m := range g.Members {
		v := current(m)
		if v == nil || v.State != "running" {
			continue
		}
		if now.Before(v.Lease) {
			continue
		}
		v.State, v.Owner, v.RetrySafe = "needs_attention", "", false
		v.PendingRemote = nil
		v.Result.Error = "parent ownership changed; execution was not replayed"
		publish(g, m, v)
	}
}

func (b *ModelBudget) authorizeMember(g *Group, entry bool) error {
	p := b.parent
	w := p.Child
	if entry || w.Scope != p.Scope || (!b.web && !p.Runtime.IsLocal(g)) {
		return ErrScope
	}
	if !g.claimCurrent(*w, time.Now()) {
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
