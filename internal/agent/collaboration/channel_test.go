package collaboration

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/Tencent/WeKnora/internal/types"
)

func TestChannelParentCannotBeReplayedOrClaimedByAnotherRuntime(t *testing.T) {
	s, base := testStore(t)
	ctx := t.Context()
	scope := Scope{base.TenantID, "imc:isolated-message", base.SessionID, uuid.NewString()}
	var workers, webCallbacks, released atomic.Int32
	run := func(_ context.Context, _ Work) (Result, error) {
		workers.Add(1)
		return Result{Answer: "done"}, nil
	}
	r, other := New(s, run), New(NewStore(s.db), run)
	for _, instance := range []*Runtime{r, other} {
		instance.Reconcile = func(_ context.Context, g *Group) error {
			if g.Scope == scope {
				webCallbacks.Add(1)
			}
			return nil
		}
		instance.WakeParent = func(_ context.Context, b *Binding, _ []byte) error {
			if b.Scope == scope {
				webCallbacks.Add(1)
			}
			return nil
		}
	}
	b, err := r.AcquireLocalParent(ctx, scope)
	require.NoError(t, err)
	b.OnEnd = func() { released.Add(1) }
	other.Tick(ctx)
	require.NoError(t, r.ConfigureLocal(ctx, scope, b.ParentOwner, nil))
	g := read(t, s, scope)
	require.True(t, r.IsLocal(g))
	require.False(t, other.IsLocal(g))
	require.Equal(t, 4, g.Config.MaxConcurrency)
	require.Equal(t, 0, g.Config.TimeoutSeconds, "channel default no longer adds a hidden timeout")
	require.ErrorIs(t, other.ConfigureLocal(ctx, scope, b.ParentOwner, nil), ErrScope)
	require.ErrorIs(t, other.CheckParent(ctx, scope, b.ParentOwner), ErrConflict)
	_, err = r.AcquireParent(ctx, scope)
	require.ErrorIs(t, err, ErrScope)
	_, err = other.AcquireLocalParent(ctx, scope)
	require.ErrorIs(t, err, ErrConflict)

	id, err := r.Spawn(b.Context(ctx), scope, "spawn", "review", "", "", "read")
	require.NoError(t, err)
	runID := read(t, s, scope).StatusView().Tasks[0].RunID
	require.ErrorIs(t, other.Control(ctx, scope, id, runID, "pause", ""), ErrScope)
	require.ErrorIs(t, other.Cancel(ctx, scope), ErrScope)
	_, err = other.Finish(ctx, scope, 0)
	require.ErrorIs(t, err, ErrScope)
	require.NoError(t, b.SaveWait(ctx, []byte("never store a channel snapshot"), time.Now()))
	require.Nil(t, read(t, s, scope).ParentWait)
	require.ErrorIs(t, r.Supplement(ctx, scope, "event", "extra context"), ErrScope)
	for range 2 {
		require.NoError(t, r.Supplement(b.Context(ctx), scope, "event", "extra context"))
	}
	events, err := b.Poll(ctx)
	require.NoError(t, err)
	require.Len(t, events, 1)
	require.Equal(t, Event{Sequence: 1, From: "user", Kind: "supplement", Content: "extra context"}, events[0])
	require.Empty(t, read(t, s, scope).Members[0].Mail)
	other.Tick(ctx)
	other.workers.Wait()
	require.Zero(t, workers.Load())
	r.Tick(ctx)
	r.workers.Wait()
	require.Equal(t, int32(1), workers.Load())
	require.Zero(t, webCallbacks.Load())
	b.End(true)
	b.End(false)
	require.Equal(t, int32(1), released.Load())
	require.Equal(t, "cancelled", read(t, s, scope).Status)
	_, err = r.AcquireLocalParent(ctx, scope)
	require.ErrorIs(t, err, ErrConflict)
}

func TestChannelParentExpiryCancelsWithoutWebRecovery(t *testing.T) {
	s, base := testStore(t)
	ctx := t.Context()
	scope := Scope{base.TenantID, "imc:isolated-context", base.SessionID, uuid.NewString()}
	r := New(s, nil)
	b, err := r.AcquireLocalParent(ctx, scope)
	require.NoError(t, err)
	require.NoError(t, r.ConfigureLocal(ctx, scope, b.ParentOwner, &types.CollaborationConfig{MaxConcurrency: 2}))
	_, err = r.Spawn(b.Context(ctx), scope, "key", "review", "", "", "read")
	require.NoError(t, err)
	require.NoError(t, s.Change(ctx, scope, func(g *Group) error {
		g.ParentLease = time.Now().Add(-time.Second)
		g.ParentWait = &ParentWait{Snapshot: []byte("orphaned")}
		return nil
	}))
	var callbacks atomic.Int32
	restarted := New(NewStore(s.db), func(context.Context, Work) (Result, error) {
		callbacks.Add(1)
		return Result{}, nil
	})
	restarted.WakeParent = func(context.Context, *Binding, []byte) error {
		callbacks.Add(1)
		return nil
	}
	restarted.Tick(ctx)
	restarted.workers.Wait()
	require.Zero(t, callbacks.Load())
	g := read(t, s, scope)
	require.Nil(t, g.ParentWait)
	require.Equal(t, "cancelled", g.Status)
	require.Equal(t, "cancelled", current(g.Members[0]).State)
	require.False(t, g.ParentClosePending)
}

func TestTickLocalCannotClaimWebOrForeignWork(t *testing.T) {
	store, web := testStore(t)
	ctx := t.Context()
	var runs atomic.Int32
	run := func(context.Context, Work) (Result, error) {
		runs.Add(1)
		return Result{Answer: "done"}, nil
	}
	runtime, other := New(store, run), New(store, run)
	_, err := other.Spawn(ctx, web, "web", "web", "", "", "web")
	require.NoError(t, err)
	foreign := Scope{web.TenantID, "imc:other", web.SessionID, uuid.NewString()}
	parent, err := other.AcquireLocalParent(ctx, foreign)
	require.NoError(t, err)
	defer parent.End(false)
	require.NoError(t, other.ConfigureLocal(ctx, foreign, parent.ParentOwner, nil))
	_, err = other.Spawn(parent.Context(ctx), foreign, "other", "other", "", "", "other")
	require.NoError(t, err)
	for _, scope := range []Scope{web, foreign} {
		runtime.TickLocal(ctx, scope)
		require.Equal(t, "queued", read(t, store, scope).StatusView().Tasks[0].Status)
	}
	require.Zero(t, runs.Load())
}
