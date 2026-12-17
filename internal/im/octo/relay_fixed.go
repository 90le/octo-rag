package octo

import (
	"context"
	"strconv"
	"time"

	"github.com/Tencent/WeKnora/internal/agent/collaboration"
	oi "github.com/Tencent/WeKnora/internal/octointegration"
)

// A fixed team already owns a parent. Keep the verified split, replacing
// only the synthetic batch scope with the current authenticated binding.
type fixedBatchChannel struct{ *relayChannel }

// LoadRelayBatch loads only the fixed assignment for this parent.
func (f fixedBatchChannel) LoadRelayBatch(ctx context.Context, tenant uint64, o oi.RelayOrigin, original string) (oi.RelayBatchInput, error) {
	in, err := f.relayChannel.LoadRelayBatch(ctx, tenant, o, original)
	if err == nil {
		in.Parent = f.in.Fixed.Parent.Scope
	}
	return in, err
}

func (f *relayChannel) bindFixedProducts(ctx context.Context, deadline time.Time) error {
	p, e := f.in.Fixed, f.source.productExecutor
	if p == nil || p.Parent == nil || p.Team.FixedTeam == nil || p.Grants == nil || len(p.Grants) != 0 || e == nil || e.rt == nil || e.rt != p.Parent.Runtime || len(f.selected) == 0 {
		return collaboration.ErrScope
	}
	b := p.Parent
	if b.Child != nil || b.Closing || b.Scope.TenantID != f.in.TenantID || b.Scope.SessionID != f.origin.SessionID || e.rt.CheckParent(ctx, b.Scope, b.ParentOwner) != nil {
		return collaboration.ErrScope
	}
	var batch *oi.RelayBatch
	if len(f.products) > 0 {
		var err error
		batch, err = f.store.Relay(fixedBatchChannel{f}).PlanFixedProducts(collaboration.WithBinding(ctx, b), f.origin, f.original, deadline)
		if err != nil {
			return err
		}
	} else if len(f.selected) != 1 {
		return collaboration.ErrScope
	}
	for i, t := range f.selected {
		name := ""
		for _, s := range p.Team.FixedTeam.Seats {
			if s.Kind == oi.TeamProduct && s.Ref == t.ID && s.Revision == t.Revision {
				name = s.Name
				break
			}
		}
		if name == "" || p.Grants[name].Ticket != "" {
			return collaboration.ErrScope
		}
		member := *f
		member.selected = []oi.RelayTarget{t}
		member.products = nil
		// A follow-up or evidence check belongs to this seat alone. Never
		// rebuild its question from the complete multi-product receipt.
		if len(f.in.Assignments) > 0 {
			if i >= len(f.in.Assignments) || f.in.Assignments[i].Target != t {
				return collaboration.ErrScope
			}
			member.in.Assignments = f.in.Assignments[i : i+1 : i+1]
		}
		member.in.Recheck = func(check context.Context) error {
			if ctx.Err() != nil || !time.Now().Before(deadline) || f.in.Recheck(check) != nil {
				return collaboration.ErrScope
			}
			return e.rt.CheckParent(check, b.Scope, b.ParentOwner)
		}
		slot, proof, err := member.memberSource(ctx)
		if err != nil {
			return err
		}
		slot.scope = b.Scope
		digest := relayKey("fixed", proof, b.Scope.ID, b.ParentOwner, p.Team.ID, strconv.FormatInt(p.Team.Revision, 10), name)
		grant := &productGrant{batch: batch, f: &member, parent: b, digest: digest, deadline: deadline}
		if _, loaded := e.grants.LoadOrStore(slot, grant); loaded {
			return collaboration.ErrConflict
		}
		check := func(check context.Context) error {
			active, ok := e.grants.Load(slot)
			if !ok || active != grant || member.in.Recheck(check) != nil || member.verifyExpertAccess(check, t) != nil {
				return collaboration.ErrScope
			}
			return nil
		}
		p.Grants[name] = collaboration.FixedProductGrant{
			Ticket: digest, Check: check, Close: func() { e.grants.CompareAndDelete(slot, grant) },
			Read: func(c context.Context, h collaboration.ExecutionHandle) (string, error) {
				if check(c) != nil {
					return "", collaboration.ErrScope
				}
				body, e := member.store.Relay(&member).ReadFixedAnswer(c, member.origin, grant.receipt(h))
				if e != nil || f.in.Cite == nil || len(member.in.Assignments) != 1 {
					return body, e
				}
				marker, e := f.citation(c, t, oi.RelaySummarySource{Text: body, Question: member.in.Assignments[0].Question})
				if e != nil {
					return "", e
				}
				return body + "\n" + marker, nil
			},
		}
	}
	_, err := f.pinPlan(ctx)
	return err
}
