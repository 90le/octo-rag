package collaboration

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

func TestModelBudgetSharedAdmissionAndSettlement(t *testing.T) {
	b := NewModelBudget(4)
	var wg sync.WaitGroup
	var admitted atomic.Int32
	for range 32 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if id, err := b.Reserve("worker", false); err == nil {
				admitted.Add(1)
				b.Settle(id, &types.TokenUsage{PromptTokens: 3, CompletionTokens: 2})
				b.Settle(id, nil)
			}
		}()
	}
	wg.Wait()
	require.Equal(t, int32(3), admitted.Load())
	id, err := b.Reserve("entry", true)
	require.NoError(t, err)
	b.Settle(id, nil)
	_, err = b.Reserve("entry", true)
	require.ErrorIs(t, err, ErrModelBudget)
	for _, a := range b.calls[:3] {
		require.True(t, a.Finished)
		require.Equal(t, 5, a.Usage.TotalTokens)
	}
	require.Nil(t, b.calls[3].Usage)
}

func TestDefaultUnlimitedBudgetHasNoRetiredCaps(t *testing.T) {
	b := NewModelBudget(0)
	require.Zero(t, b.limit)
	require.Zero(t, b.reserved)
	for i := range 500 {
		id, err := b.ReserveAttempt(
			t.Context(), "model", true, 0, types.ModelRate{},
			i%10 == 0, i%5 == 0,
		)
		require.NoError(t, err)
		b.Settle(id, &types.TokenUsage{PromptTokens: 10000, CompletionTokens: 1, TotalTokens: 10001})
	}
	require.Len(t, b.calls, 500)
	var totalTokens int64
	summary, retries := 0, 0
	for _, attempt := range b.calls {
		require.True(t, attempt.Finished)
		require.NotNil(t, attempt.Usage)
		totalTokens += int64(attempt.Usage.TotalTokens)
		if attempt.Purpose == "summary" {
			summary++
		}
		if attempt.Retry {
			retries++
		}
	}
	require.EqualValues(t, 5_000_500, totalTokens)
	require.Equal(t, 50, summary)
	require.Equal(t, 100, retries)

	id, err := b.Reserve("after-legacy-thresholds", true)
	require.NoError(t, err)
	require.Equal(t, 501, id)
	b.Settle(id, nil)
}

func TestWebBudgetDefaultsUnlimitedAndHonorsExplicitServerValues(t *testing.T) {
	runtime := New(nil, nil)
	budget := (&Binding{Runtime: runtime}).WebModelBudget()
	require.Zero(t, budget.limit)
	require.Zero(t, budget.reserved)

	runtime.WebModelLimit = 1000
	runtime.EntryReserve = 7
	budget = (&Binding{Runtime: runtime}).WebModelBudget()
	require.Equal(t, 1000, budget.limit)
	require.Equal(t, 7, budget.reserved)

	runtime.WebModelLimit = 100
	runtime.EntryReserve = 0
	budget = (&Binding{Runtime: runtime}).WebModelBudget()
	require.Equal(t, 100, budget.limit)
	require.Equal(t, DefaultEntryReserve, budget.reserved)

	require.Zero(t, entrySlots(0, 10))
	require.Zero(t, (&Binding{}).FixedModelBudgetWithReserve(0, 0).reserved)
}

func TestLegacyStoredModelLimitsAreNotRelaxedByUnlimitedDefaults(t *testing.T) {
	account := &Group{ModelAccount: &ModelAccount{Limit: 64}, EntryReserve: 2}
	account.tightenModelBudget(0, 0)
	require.Equal(t, 64, account.ModelAccount.Limit)
	require.Equal(t, 2, account.EntryReserve)
	account.tightenModelBudget(100, 1)
	require.Equal(t, 64, account.ModelAccount.Limit)
	require.Equal(t, 2, account.EntryReserve)
	account.tightenModelBudget(9, 3)
	require.Equal(t, 9, account.ModelAccount.Limit)
	require.Equal(t, 3, account.EntryReserve)

	team := &Group{FixedTeam: &FixedTeamState{ModelLimit: 64}, EntryReserve: 2}
	team.tightenModelBudget(0, 0)
	require.Equal(t, 64, team.FixedTeam.ModelLimit)
	require.Equal(t, 2, team.EntryReserve)

	policy := &Group{
		ExecutionPolicy: &ExecutionPolicy{
			Version: 1, ModelCallLimit: 100, TokenLimit: 5_000_000,
			CostLimitMicros: 500, CostCurrency: "USD",
		},
		ModelAccount: &ModelAccount{Limit: 64},
	}
	cfg := &types.CollaborationConfig{
		ModelCallLimit: 200, TokenLimit: 9_000_000,
		CostLimitMicros: 800, CostCurrency: "USD",
	}
	require.NoError(t, policy.applyExecutionPolicy(cfg))
	require.Equal(t, 100, policy.ExecutionPolicy.ModelCallLimit)
	require.EqualValues(t, 5_000_000, policy.ExecutionPolicy.TokenLimit)
	require.EqualValues(t, 500, policy.ExecutionPolicy.CostLimitMicros)
	require.Equal(t, 100, cfg.ModelCallLimit)
	require.EqualValues(t, 5_000_000, cfg.TokenLimit)
	require.EqualValues(t, 500, cfg.CostLimitMicros)
}

func TestUpgradeDoesNotRelaxStoredPositiveModelBudget(t *testing.T) {
	s, scope := testStore(t)
	ctx := t.Context()
	r := New(s, nil)
	r.Lease = time.Hour
	r.WebModelLimit = 64
	p, err := r.AcquireParent(ctx, scope)
	require.NoError(t, err)
	require.NoError(t, r.Configure(ctx, scope, p.ParentOwner, &types.CollaborationConfig{
		Mode: types.CollaborationModeAuto, ModelCallLimit: 64,
	}))
	initial := read(t, s, scope)
	require.Equal(t, 64, initial.ModelAccount.Limit)
	require.Equal(t, 2, initial.EntryReserve)
	require.Equal(t, 64, initial.ExecutionPolicy.ModelCallLimit)

	// A new runtime with the unlimited default must keep the stored finite
	// Web pool and root policy when it takes over the same task lease.
	upgraded := New(NewStore(s.db), nil)
	upgraded.Lease = time.Hour
	require.Zero(t, upgraded.webLimit())
	require.NoError(t, upgraded.Configure(ctx, scope, p.ParentOwner, &types.CollaborationConfig{
		Mode: types.CollaborationModeAuto,
	}))
	next := &Binding{Runtime: upgraded, Scope: scope, ParentOwner: p.ParentOwner}
	budget := next.WebModelBudget()
	for range 64 {
		id, err := budget.ReserveBound(ctx, "seed", true, 1)
		require.NoError(t, err)
		budget.Settle(id, nil)
	}
	_, err = budget.ReserveBound(ctx, "over", true, 1)
	require.Equal(t, ErrModelBudget, err)

	g := read(t, NewStore(s.db), scope)
	require.Equal(t, 64, g.ModelAccount.Limit)
	require.Equal(t, 2, g.EntryReserve)
	require.Equal(t, 64, g.ExecutionPolicy.ModelCallLimit)
	require.Len(t, g.ModelAccount.Attempts, 64)
}

func TestOwnerUsageKeepsFiveMillionTokensAnd500Calls(t *testing.T) {
	g := &Group{ModelAccount: &ModelAccount{}}
	for i := range 500 {
		a := ModelAttempt{
			Purpose:  "business",
			Retry:    i%7 == 0,
			Finished: true,
			Usage:    &Usage{PromptTokens: 10000, CompletionTokens: 1, TotalTokens: 10001},
		}
		if i%10 == 0 {
			a.Purpose = "summary"
		}
		g.foldAttempt(&a)
		g.ModelSettled.absorb(a)
	}
	require.Equal(t, 500, g.ModelSettled.Calls)
	require.EqualValues(t, 5_000_500, g.ModelSettled.Tokens)
	require.Zero(t, g.ModelSettled.Unknown)
	require.False(t, g.ModelSettled.Unbounded)
	usage := g.OwnerUsage()
	require.NotNil(t, usage)
	require.EqualValues(t, 500, usage.Total.Calls)
	require.EqualValues(t, 5_000_500, usage.Total.TotalTokens)
	require.EqualValues(t, 450, usage.Business.Calls)
	require.EqualValues(t, 4_500_450, usage.Business.TotalTokens)
	require.EqualValues(t, 50, usage.Summary.Calls)
	require.EqualValues(t, 500_050, usage.Summary.TotalTokens)
	require.EqualValues(t, 72, usage.Retry.Calls)
	require.EqualValues(t, 720_072, usage.Retry.TotalTokens)
	require.Equal(t, usage.Total.TotalTokens, usage.Business.TotalTokens+usage.Summary.TotalTokens)
}

func TestWebUnlimitedBudgetMetersPastLegacyLimit(t *testing.T) {
	s, scope := testStore(t)
	ctx := t.Context()
	r := New(s, nil)
	r.Lease = time.Hour
	p, err := r.AcquireParent(ctx, scope)
	require.NoError(t, err)
	require.NoError(t, r.Configure(ctx, scope, p.ParentOwner, &types.CollaborationConfig{
		Mode: types.CollaborationModeAuto,
	}))
	b := p.WebModelBudget()
	for i := range 65 {
		id, err := b.ReserveAttempt(
			ctx, "model", true, 1000, types.ModelRate{},
			i%10 == 0, i%7 == 0,
		)
		require.NoError(t, err)
		b.Settle(id, &types.TokenUsage{PromptTokens: 10000, CompletionTokens: 1, TotalTokens: 10001})
	}
	g := read(t, s, scope)
	require.NotNil(t, g.ModelAccount)
	require.Zero(t, g.ModelAccount.Limit)
	require.Zero(t, g.EntryReserve)
	require.Len(t, g.ModelAccount.Attempts, 65)
	usage := g.OwnerUsage()
	require.NotNil(t, usage)
	require.EqualValues(t, 65, usage.Total.Calls)
	require.EqualValues(t, 650_065, usage.Total.TotalTokens)
	require.EqualValues(t, 7, usage.Summary.Calls)
	require.EqualValues(t, 10, usage.Retry.Calls)
	require.EqualValues(t, 58, usage.Business.Calls)
	require.Equal(t, usage.Total.TotalTokens, usage.Business.TotalTokens+usage.Summary.TotalTokens)

	reopened := read(t, NewStore(s.db), scope)
	require.Len(t, reopened.ModelAccount.Attempts, 65)
	require.EqualValues(t, usage.Total.TotalTokens, reopened.OwnerUsage().Total.TotalTokens)
}

func TestModelBudgetRecoveredParentCannotResetOrRefund(t *testing.T) {
	s, scope := testStore(t)
	ctx := t.Context()
	r := New(s, nil)
	p, err := r.AcquireParent(ctx, scope)
	require.NoError(t, err)
	require.NoError(t, s.Change(ctx, scope, func(g *Group) error { g.FixedTeam = &FixedTeamState{}; return nil }))
	b := p.FixedModelBudget(3)
	id, err := b.ReserveContext(ctx, "first", false)
	require.NoError(t, err)
	b.Settle(id, &types.TokenUsage{PromptTokens: 4})
	b.Settle(id, nil)
	_, err = b.ReserveContext(ctx, "second", false)
	require.NoError(t, err)
	recovered := &Binding{ParentOwner: p.ParentOwner, Runtime: New(NewStore(s.db), nil), Scope: scope}
	next := recovered.FixedModelBudget(30)
	_, err = next.ReserveContext(ctx, "second", false)
	require.ErrorIs(t, err, ErrModelBudget)
	_, err = next.ReserveContext(ctx, "entry", true)
	require.NoError(t, err)
	_, err = b.ReserveContext(ctx, "entry", true)
	require.ErrorIs(t, err, ErrModelBudget)
	state := read(t, s, scope).FixedTeam
	require.Len(t, state.Attempts, 3)
	require.Equal(t, 4, state.Attempts[0].Usage.PromptTokens)
	require.False(t, state.Attempts[1].Finished)
}

func TestWebModelBudgetSharedAcrossLeasedWorkersAndRecovery(t *testing.T) {
	s, scope := testStore(t)
	ctx := t.Context()
	r := New(s, nil)
	r.WebModelLimit = 6
	p, err := r.AcquireParent(ctx, scope)
	require.NoError(t, err)
	require.NoError(t, r.Configure(ctx, scope, p.ParentOwner, nil))
	initial := read(t, s, scope)
	require.Equal(t, types.CollaborationModeAuto, initial.Config.Mode)
	require.Equal(t, 0, initial.Config.TimeoutSeconds, "omitted team timeout is unlimited")
	require.True(t, initial.Deadline.IsZero(), "root group has no implicit deadline")
	require.Nil(t, initial.FixedTeam)
	require.Nil(t, initial.RootBudget)
	entry := p.WebModelBudget()
	require.True(t, entry.Solo())
	id, err := entry.ReserveContext(ctx, "entry", true)
	require.NoError(t, err)
	entry.Settle(id, nil)
	_, err = r.Spawn(ctx, scope, "spawn", "worker", "a", "{}", "q")
	require.NoError(t, err)
	var work Work
	require.NoError(t, s.Change(ctx, scope, func(g *Group) error {
		m := g.Members[0]
		v := current(m)
		v.State, v.Owner, v.Lease = "running", "owner", time.Now().Add(time.Minute)
		work = Work{scope, *m, *v}
		work.Run.claimParent = g.ParentOwner
		return nil
	}))
	other := New(NewStore(s.db), nil)
	child := (&Binding{Runtime: other, Child: &work, Scope: scope}).WebModelBudget()
	_, err = child.ReserveContext(ctx, "worker", true)
	require.ErrorIs(t, err, ErrScope)
	var wg sync.WaitGroup
	var admitted atomic.Int32
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			n, e := child.ReserveContext(ctx, "worker", false)
			if e == nil {
				admitted.Add(1)
				child.Settle(n, &types.TokenUsage{PromptTokens: 3})
			}
		}()
	}
	wg.Wait()
	require.EqualValues(t, 3, admitted.Load())
	_, err = child.ReserveContext(ctx, "worker", false)
	require.ErrorIs(t, err, ErrModelBudget)
	require.NoError(t, s.Change(ctx, scope, func(g *Group) error {
		g.ParentLease = time.Now().Add(-time.Second)
		current(g.Members[0]).Owner = "replacement"
		return nil
	}))
	_, err = child.ReserveContext(ctx, "worker", false)
	require.ErrorIs(t, err, ErrConflict)
	recovered, err := other.AcquireParent(ctx, scope)
	require.NoError(t, err)
	require.NoError(t, other.Configure(ctx, scope, recovered.ParentOwner, &types.CollaborationConfig{TimeoutSeconds: 1200}))
	_, err = entry.ReserveContext(ctx, "stale", true)
	require.ErrorIs(t, err, ErrConflict)
	next := recovered.WebModelBudget()
	for range 2 {
		_, err = next.ReserveContext(ctx, "final", true)
		require.NoError(t, err)
	}
	require.False(t, next.Solo())
	_, err = next.ReserveContext(ctx, "extra", true)
	require.ErrorIs(t, err, ErrModelBudget)
	final := read(t, s, scope)
	require.Equal(t, initial.Deadline, final.Deadline)
	require.Equal(t, 6, final.ModelAccount.Limit)
	require.Len(t, final.ModelAccount.Attempts, 6)
}

func TestDeferredFixedBudgetRetainsEntryAttemptsAndReservedSteps(t *testing.T) {
	s, scope := testStore(t)
	ctx := t.Context()
	scope.UserID = "local"
	scope.ID = "team"
	r := New(s, nil)
	p, err := r.AcquireLocalParent(ctx, scope)
	require.NoError(t, err)
	require.NoError(t, r.ConfigureLocal(ctx, scope, p.ParentOwner, &types.CollaborationConfig{
		Mode: types.CollaborationModeAuto, Members: []types.CollaborationMember{{Name: "external"}},
	}))
	b := p.FixedModelBudgetWithReserve(5, 2)
	b.DeferTeamRetries()
	id, err := b.ReserveContext(ctx, "entry", true)
	require.NoError(t, err)
	b.Settle(id, &types.TokenUsage{PromptTokens: 9})
	g := read(t, s, scope)
	require.Nil(t, g.FixedTeam)
	require.True(t, b.Solo())
	require.Len(t, g.ModelAccount.Attempts, 1)
	plan := FixedTeamPlan{ID: "plan", Revision: 1, Entry: "entry", Coordinator: "entry", Seats: map[string]FixedSeat{
		"external": {Target: MemberRef{Kind: MemberOctoProduct, Ref: "vendor", Version: 3}},
	}}
	require.NoError(t, p.BindFixedTeam(ctx, plan))
	for range 2 {
		_, err = b.ReserveContext(ctx, "planner", false)
		require.NoError(t, err)
	}
	require.False(t, b.Solo())
	_, err = b.ReserveContext(ctx, "worker", false)
	require.ErrorIs(t, err, ErrModelBudget)
	// A resumed budget with a higher ceiling and a smaller reserve may
	// neither erase a charge nor spend the final review and synthesis slots.
	b = p.FixedModelBudget(30)
	_, err = b.ReserveContext(ctx, "planner", false)
	require.ErrorIs(t, err, ErrModelBudget)
	for range 2 {
		_, err = b.ReserveContext(ctx, "entry", true)
		require.NoError(t, err)
	}
	_, err = b.ReserveContext(ctx, "extra", true)
	require.ErrorIs(t, err, ErrModelBudget)
	g = read(t, s, scope)
	require.Nil(t, g.ModelAccount)
	require.Len(t, g.FixedTeam.Attempts, 5)
	require.Equal(t, 9, g.FixedTeam.Attempts[0].Usage.PromptTokens)
}

func TestWrappedBudgetErrorPublishesStableReason(t *testing.T) {
	s, scope := testStore(t)
	r := New(s, func(context.Context, Work) (Result, error) {
		return Result{}, fmt.Errorf("private transport details: %w", ErrModelBudget)
	})
	_, err := r.Spawn(t.Context(), scope, "spawn", "worker", "a", "{}", "work")
	require.NoError(t, err)
	r.Tick(t.Context())
	r.workers.Wait()
	g := read(t, s, scope)
	require.Equal(t, ErrModelBudget.Error(), current(g.Members[0]).Result.Error)
	require.Equal(t, "budget_exhausted", g.StatusView().Tasks[0].Error)
}
