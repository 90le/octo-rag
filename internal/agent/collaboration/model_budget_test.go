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
