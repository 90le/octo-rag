package collaboration

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/Tencent/WeKnora/internal/types"
)

func TestChannelModelPolicyClaimGenerationAndLateSettlement(t *testing.T) {
	s, scope := testStore(t)
	scope.UserID, scope.ID = "local", "team"
	ctx := t.Context()
	claimed := make(chan Work, 1)
	done := make(chan struct{})
	defer close(done)
	r := New(s, func(ctx context.Context, w Work) (Result, error) {
		claimed <- w
		select {
		case <-done:
		case <-ctx.Done():
		}
		return Result{Answer: "done"}, nil
	})
	parent, err := r.AcquireLocalParent(ctx, scope)
	require.NoError(t, err)
	require.NoError(t, r.ConfigureLocal(ctx, scope, parent.ParentOwner, &types.CollaborationConfig{
		Mode: types.CollaborationModeAuto, ModelCallLimit: 5, TokenLimit: 100, PolicyOrigin: "agent",
	}))
	budget := parent.ChannelModelBudget()
	_, err = budget.ReserveContext(ctx, "unknown", true)
	require.ErrorIs(t, err, ErrModelTokenBound)
	require.ErrorIs(t, err, ErrModelBudget)
	id, err := budget.ReserveBound(ctx, "primary", true, 80)
	require.NoError(t, err)
	_, err = r.Spawn(parent.Context(ctx), scope, "spawn", "review", "", "", "read")
	require.NoError(t, err)
	r.TickLocal(ctx, scope)
	var work Work
	select {
	case work = <-claimed:
	case <-time.After(5 * time.Second):
		t.Fatal("worker was not claimed")
	}
	member := &Binding{Runtime: r, Scope: scope, Child: &work}
	worker, err := budget.BindChannelMember(member)
	require.NoError(t, err)
	_, err = worker.ReserveBound(ctx, "child", true, 1)
	require.ErrorIs(t, err, ErrScope)
	_, err = worker.ReserveBound(ctx, "child", false, 21)
	require.ErrorIs(t, err, ErrModelTokenBudget)
	// Even if it knows the index, the child cannot settle its parent's call.
	worker.Settle(id, &types.TokenUsage{TotalTokens: 1})
	_, err = worker.ReserveBound(ctx, "child", false, 21)
	require.ErrorIs(t, err, ErrModelTokenBudget)
	budget.Settle(id, &types.TokenUsage{TotalTokens: 30})
	childID, err := worker.ReserveBound(ctx, "child", false, 70)
	require.NoError(t, err)
	require.NoError(t, s.Change(ctx, scope, func(g *Group) error {
		g.ParentOwner = "next-generation"
		return nil
	}))
	_, err = worker.ReserveBound(ctx, "child", false, 1)
	require.ErrorIs(t, err, ErrConflict)
	worker.Settle(childID, &types.TokenUsage{TotalTokens: 12})
	worker.Settle(childID, &types.TokenUsage{TotalTokens: 99})
	g := read(t, s, scope)
	require.Equal(t, ModelTotals{Calls: 2, Tokens: 42, Unpriced: true}, g.ModelSettled)
	require.Empty(t, g.ModelAccount.Attempts)
	require.Equal(t, "agent", g.ExecutionPolicy.Source)
	require.Equal(t, 1, g.ExecutionPolicy.Version)
	unknown := (&Binding{Runtime: r, Scope: scope, ParentOwner: "next-generation"}).ChannelModelBudget()
	extra, err := unknown.ReserveBound(ctx, "unknown", true, 58)
	require.NoError(t, err)
	unknown.Settle(extra, nil)
	_, err = unknown.ReserveBound(ctx, "over", true, 1)
	require.ErrorIs(t, err, ErrModelTokenBudget)
	require.Equal(t, ModelTotals{Calls: 3, Tokens: 100, Unknown: 1, Unpriced: true}, read(t, s, scope).ModelSettled)
}

func TestRootPolicyAtomicFinalSlotAndUnknownUsage(t *testing.T) {
	s, scope := testStore(t)
	ctx := t.Context()
	r := New(s, nil)
	r.WebModelLimit = 100
	p, err := r.AcquireParent(ctx, scope)
	require.NoError(t, err)
	require.NoError(t, r.Configure(ctx, scope, p.ParentOwner, &types.CollaborationConfig{ModelCallLimit: 100, TokenLimit: 1000}))
	b := p.WebModelBudget()
	for range 99 {
		id, e := b.ReserveBound(ctx, "entry", true, 10)
		require.NoError(t, e)
		b.Settle(id, nil)
	}
	_, err = b.ReserveBound(ctx, "larger-fallback", true, 11)
	require.ErrorIs(t, err, ErrModelTokenBudget)
	var success, denied atomic.Int32
	var wg sync.WaitGroup
	for range 5 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			id, e := b.ReserveBound(ctx, "fallback", true, 10)
			if e == nil {
				success.Add(1)
				b.Settle(id, &types.TokenUsage{TotalTokens: 1})
			} else if e == ErrModelBudget {
				denied.Add(1)
			}
		}()
	}
	wg.Wait()
	require.EqualValues(t, 1, success.Load())
	require.EqualValues(t, 4, denied.Load())
	require.NoError(t, s.Change(ctx, scope, func(g *Group) error {
		g.ParentLease = time.Now().Add(-time.Minute)
		return nil
	}))
	other := New(NewStore(s.db), nil)
	other.WebModelLimit = 200
	next, err := other.AcquireParent(ctx, scope)
	require.NoError(t, err)
	require.NoError(t, other.Configure(ctx, scope, next.ParentOwner, &types.CollaborationConfig{ModelCallLimit: 200, TokenLimit: 2000}))
	_, err = next.WebModelBudget().ReserveBound(ctx, "retry", true, 1)
	require.ErrorIs(t, err, ErrModelBudget)
	g := read(t, s, scope)
	require.Len(t, g.ModelAccount.Attempts, 100)
	require.EqualValues(t, 1000, g.ExecutionPolicy.TokenLimit)
	require.Equal(t, 100, g.ExecutionPolicy.ModelCallLimit)
}

func TestRootModelCostReservationAndCurrency(t *testing.T) {
	s, scope := testStore(t)
	ctx := t.Context()
	r := New(s, nil)
	p, err := r.AcquireParent(ctx, scope)
	require.NoError(t, err)
	require.NoError(t, r.Configure(ctx, scope, p.ParentOwner, &types.CollaborationConfig{
		CostCurrency: "CNY", CostLimitMicros: 10,
	}))
	b := p.WebModelBudget()
	_, err = b.ReserveBound(ctx, "missing", true, 5)
	require.ErrorIs(t, err, ErrModelCostBound)
	rate := types.ModelRate{Currency: "USD", InputNanos: 500, OutputNanos: 2000}
	_, err = b.ReservePriced(ctx, "mismatch", true, 5, rate)
	require.ErrorIs(t, err, ErrModelCostBound)
	rate.Currency = "CNY"
	id, err := b.ReservePriced(ctx, "primary", true, 5, rate)
	require.NoError(t, err)
	_, err = b.ReservePriced(ctx, "retry", true, 1, rate)
	require.ErrorIs(t, err, ErrModelCostBudget)
	b.Settle(id, &types.TokenUsage{PromptTokens: 3, CompletionTokens: 1})
	// 3500 nanos rounds up to 4 micros. A missing usage report
	// retains all 6 remaining micros reserved for the alternate.
	id, err = b.ReservePriced(ctx, "fallback", true, 3, rate)
	require.NoError(t, err)
	b.Settle(id, nil)
	_, err = b.ReservePriced(ctx, "retry", true, 1, rate)
	require.ErrorIs(t, err, ErrModelCostBudget)
	require.ErrorIs(t, err, ErrModelBudget)
	require.Len(t, read(t, s, scope).ModelAccount.Attempts, 2)
}

func TestRootPolicyMemberRaceAndParentTakeover(t *testing.T) {
	s, scope := testStore(t)
	ctx := t.Context()
	claimed := make(chan Work, 3)
	release := make(chan struct{})
	r := New(s, func(_ context.Context, w Work) (Result, error) {
		claimed <- w
		<-release
		return Result{Answer: "stale"}, nil
	})
	defer func() { close(release); r.workers.Wait() }()
	r.WebModelLimit = 100
	p, err := r.AcquireParent(ctx, scope)
	require.NoError(t, err)
	require.NoError(t, r.Configure(ctx, scope, p.ParentOwner, &types.CollaborationConfig{ModelCallLimit: 100}))
	entry := p.WebModelBudget()
	for range 97 {
		id, e := entry.Reserve("entry", true)
		require.NoError(t, e)
		entry.Settle(id, nil)
	}
	for _, name := range []string{"alpha", "beta", "gamma"} {
		_, err = r.Spawn(p.Context(ctx), scope, name, name, "a", "{}", "review")
		require.NoError(t, err)
	}
	r.Tick(ctx)
	members := make([]*Binding, 0, 3)
	for range 3 {
		select {
		case w := <-claimed:
			member := &Binding{Runtime: r, Child: &w, Scope: scope}
			member.ModelBudget = member.WebModelBudget()
			members = append(members, member)
		case <-time.After(5 * time.Second):
			t.Fatal("worker missing")
		}
	}
	var wg sync.WaitGroup
	winners := make(chan *Binding, 3)
	for _, member := range members {
		wg.Add(1)
		go func() {
			defer wg.Done()
			id, e := member.ModelBudget.ReserveContext(ctx, "member", false)
			if e == nil && id == 98 {
				winners <- member
			} else if e != ErrModelBudget {
				t.Errorf("unexpected member reservation %d: %v", id, e)
			}
		}()
	}
	wg.Wait()
	require.Len(t, winners, 1)
	winner := <-winners
	require.NoError(t, s.Change(ctx, scope, func(g *Group) error {
		g.ParentLease = time.Now().Add(-time.Second)
		return nil
	}))
	other := New(NewStore(s.db), nil)
	other.WebModelLimit = 100
	next, err := other.AcquireParent(ctx, scope)
	require.NoError(t, err)
	work := *winner.Child
	require.ErrorIs(t, r.CheckOwner(ctx, work), ErrConflict)
	require.ErrorIs(t, r.GuardTool(ctx, work, func(context.Context) error { return nil }), ErrConflict)
	require.ErrorIs(t, winner.MessageParent(ctx, "late", "stale"), ErrConflict)
	require.ErrorIs(t, r.commitResult(ctx, work, Result{Answer: "late"}, nil), ErrConflict)
	_, err = winner.ModelBudget.ReserveContext(ctx, "late", false)
	require.ErrorIs(t, err, ErrConflict)
	winner.ModelBudget.Settle(98, &types.TokenUsage{TotalTokens: 42})
	ledger := next.WebModelBudget()
	for range 2 {
		_, err = ledger.ReserveContext(ctx, "final", true)
		require.NoError(t, err)
	}
	_, err = ledger.ReserveContext(ctx, "extra", true)
	require.ErrorIs(t, err, ErrModelBudget)
	g := read(t, s, scope)
	require.Len(t, g.ModelAccount.Attempts, 100)
	require.Equal(t, 42, g.ModelAccount.Attempts[97].Usage.TotalTokens)
	for _, m := range g.Members {
		require.Equal(t, "needs_attention", current(m).State)
		require.Empty(t, current(m).Result.Answer)
	}
}

func TestRootPolicySmallLimitReservesOnlyOneFinalSlot(t *testing.T) {
	g := &Group{EntryReserve: 10, ModelAccount: &ModelAccount{Limit: 64}, ExecutionPolicy: &ExecutionPolicy{Version: 1, ModelCallLimit: 2}}
	require.NoError(t, g.admitModel(false, 0))
	g.ModelAccount.Attempts = append(g.ModelAccount.Attempts, ModelAttempt{})
	require.ErrorIs(t, g.admitModel(false, 0), ErrModelBudget)
	require.NoError(t, g.admitModel(true, 0))
	g.ExecutionPolicy.TokenLimit = 10
	require.ErrorIs(t, g.admitModel(true, 1), ErrModelTokenBound)
}
