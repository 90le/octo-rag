package collaboration

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

func localBudgetFixture(t *testing.T, concurrency int) (context.Context, *Binding) {
	t.Helper()
	s, base := testStore(t)
	scope := Scope{base.TenantID, "imc:direct", base.SessionID, uuid.NewString()}
	r := New(s, func(context.Context, Work) (Result, error) { return Result{Answer: "done"}, nil })
	b, e := r.AcquireLocalParent(t.Context(), scope)
	require.NoError(t, e)
	require.NoError(t, r.ConfigureLocal(t.Context(), scope, b.ParentOwner, &types.CollaborationConfig{MaxConcurrency: concurrency}))
	ctx, stop := b.Start(t.Context())
	t.Cleanup(stop)
	require.Nil(t, FromContext(ctx))
	return ctx, b
}

func TestRootBudgetLocalAndExternal(t *testing.T) {
	ctx, b := localBudgetFixture(t, 1)
	r, s := b.Runtime, b.Scope
	slots, release, e := ReserveExternal(ctx, "opaque", 2)
	require.NoError(t, e)
	require.Equal(t, 1, slots)
	_, _, e = ReserveExternal(ctx, "opaque", 2)
	require.ErrorIs(t, e, ErrConflict)
	_, _, e = ReserveExternal(ctx, "next", 1)
	require.ErrorIs(t, e, ErrConcurrencyBusy)
	for range 2 {
		_, e = r.Spawn(ctx, s, "create", "local", "", "", "work")
		require.NoError(t, e)
	}
	r.TickLocal(ctx, s)
	r.workers.Wait()
	g := read(t, r.Store, s)
	require.Equal(t, 3, g.RootBudget.Used)
	require.Equal(t, "queued", current(g.Members[0]).State)
	release()
	release()
	_, _, e = ReserveExternal(ctx, "opaque", 2)
	require.ErrorIs(t, e, ErrConflict)
	_, free, e := ReserveExternal(ctx, "next", 1)
	require.NoError(t, e)
	free()
	for range 2 {
		_, e = r.Send(ctx, s, "supplement", "local", "extra", "", true)
		require.NoError(t, e)
	}
	require.Equal(t, 5, read(t, r.Store, s).RootBudget.Used)
	r.TickLocal(ctx, s)
	r.workers.Wait()
	require.NotEqual(t, "queued", read(t, r.Store, s).Members[0].Runs[0].State)
	for i := 5; i < types.MaxCollaborationMembers; i++ {
		_, done, err := ReserveExternal(ctx, fmt.Sprint(i), 1)
		require.NoError(t, err)
		done()
	}
	_, _, e = ReserveExternal(ctx, "overflow", 1)
	require.ErrorIs(t, e, ErrBudgetExceeded)
	_, e = r.Spawn(ctx, s, "another", "another", "", "", "extra")
	require.ErrorIs(t, e, ErrBudgetExceeded)
	require.Equal(t, types.MaxCollaborationMembers, read(t, r.Store, s).RootBudget.Used)
}

func TestRootBudgetRecoveryAndCancellation(t *testing.T) {
	ctx, b := localBudgetFixture(t, 2)
	r, s := b.Runtime, b.Scope
	_, err := r.Spawn(ctx, s, "first", "running", "", "", "work")
	require.NoError(t, err)
	require.NoError(t, r.Store.Change(ctx, s, func(g *Group) error {
		current(g.Members[0]).State = "running"
		return nil
	}))
	slots, release, err := ReserveExternal(ctx, "once", 2)
	require.NoError(t, err)
	require.Equal(t, 1, slots)
	require.NoError(t, r.Store.Change(ctx, s, func(g *Group) error {
		g.ParentOwner = "new-parent"
		g.ParentLease = time.Now().Add(time.Minute)
		return nil
	}))
	release()
	restored := &Binding{Runtime: r, Scope: s, ParentOwner: "new-parent"}
	live, cancel := restored.Start(t.Context())
	defer cancel()
	_, _, err = ReserveExternal(live, "once", 2)
	require.ErrorIs(t, err, ErrConflict)
	_, _, err = ReserveExternal(ctx, "stale", 1)
	require.ErrorIs(t, err, ErrConflict)
	_, free, err := ReserveExternal(live, "new", 1)
	require.NoError(t, err)
	cancelLive, stop := context.WithCancel(live)
	stop()
	_, _, err = ReserveExternal(cancelLive, "cancelled", 1)
	require.ErrorIs(t, err, context.Canceled)
	free()
	g := read(t, r.Store, s)
	require.Equal(t, 4, g.RootBudget.Used)
	require.Zero(t, g.externalSlots())
}

func TestRootBudgetStandaloneLead(t *testing.T) {
	slots, done, err := ReserveExternal(t.Context(), "direct", 1)
	require.NoError(t, err)
	require.Zero(t, slots)
	done()
}

func TestRootBudgetRetryChargesOnlyFreshExecution(t *testing.T) {
	ctx, b := localBudgetFixture(t, 2)
	r, s := b.Runtime, b.Scope
	_, err := r.Spawn(ctx, s, "create", "local", "", "", "query")
	require.NoError(t, err)
	markFailed := func() (*Member, *Run) {
		require.NoError(t, r.Store.Change(ctx, s, func(g *Group) error {
			v := current(g.Members[0])
			v.State, v.RetrySafe, v.Attempt = "failed", true, 1
			return nil
		}))
		g := read(t, r.Store, s)
		return g.Members[0], current(g.Members[0])
	}
	_, done, err := ReserveExternal(ctx, "peer", types.MaxCollaborationMembers-2)
	require.NoError(t, err)
	done()
	m, old := markFailed()
	require.NoError(t, r.Control(ctx, s, m.ID, old.ID, "retry", ""))
	require.ErrorIs(t, r.Control(ctx, s, m.ID, old.ID, "retry", ""), ErrConflict)
	m, next := markFailed()
	require.ErrorIs(t, r.Control(ctx, s, m.ID, next.ID, "retry", ""), ErrConflict)
	require.Equal(t, types.MaxCollaborationMembers, read(t, r.Store, s).RootBudget.Used)
}

func TestRootBudgetExternalWithLimitAndSpawnCap(t *testing.T) {
	t.Run("ReserveExternalWithLimit admits 17..24 and rejects 25 while SpawnBatch stays capped at 16", func(t *testing.T) {
		ctx, b := localBudgetFixture(t, 1)
		for i := 0; i < 24; i++ {
			slots, done, err := ReserveExternalWithLimit(ctx, fmt.Sprintf("ext-%d", i), 1, 24)
			require.NoError(t, err, "call %d", i+1)
			require.Equal(t, 1, slots)
			done()
		}
		require.Equal(t, 24, read(t, b.Runtime.Store, b.Scope).RootBudget.Used)

		_, _, err := ReserveExternalWithLimit(ctx, "ext-overflow", 1, 24)
		require.ErrorIs(t, err, ErrBudgetExceeded)

		_, err = b.Runtime.SpawnBatch(ctx, b.Scope, []SpawnRequest{
			{Key: "child-over", Name: "local", Query: "work"},
		})
		require.ErrorIs(t, err, ErrBudgetExceeded)
	})

	t.Run("ReserveExternal uses CollaborationConfigFromContext ExternalMaxTurnCalls", func(t *testing.T) {
		ctx, b := localBudgetFixture(t, 1)
		ctx = types.WithCollaborationConfig(ctx, &types.CollaborationConfig{ExternalMaxTurnCalls: 24})
		for i := 0; i < 24; i++ {
			slots, done, err := ReserveExternal(ctx, fmt.Sprintf("cfg-%d", i), 1)
			require.NoError(t, err, "call %d", i+1)
			require.Equal(t, 1, slots)
			done()
		}
		require.Equal(t, 24, read(t, b.Runtime.Store, b.Scope).RootBudget.Used)

		_, _, err := ReserveExternal(ctx, "cfg-overflow", 1)
		require.ErrorIs(t, err, ErrBudgetExceeded)
	})

	t.Run("SpawnBatch remains capped at MaxCollaborationMembers even when ExternalMaxTurnCalls is 32", func(t *testing.T) {
		ctx, b := localBudgetFixture(t, 1)
		ctx = types.WithCollaborationConfig(ctx, &types.CollaborationConfig{ExternalMaxTurnCalls: 32})
		reqs := make([]SpawnRequest, 0, types.MaxCollaborationMembers)
		for i := 0; i < types.MaxCollaborationMembers; i++ {
			reqs = append(reqs, SpawnRequest{
				Key:   fmt.Sprintf("k-%d", i),
				Name:  fmt.Sprintf("worker_%d", i),
				Query: "work",
			})
		}
		ids, err := b.Runtime.SpawnBatch(ctx, b.Scope, reqs)
		require.NoError(t, err)
		require.Len(t, ids, types.MaxCollaborationMembers)

		_, err = b.Runtime.SpawnBatch(ctx, b.Scope, []SpawnRequest{
			{Key: "k-17", Name: "worker_17", Query: "work"},
		})
		require.ErrorIs(t, err, ErrBudgetExceeded)
	})
}
