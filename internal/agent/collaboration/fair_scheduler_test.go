package collaboration

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestFairScheduleInterleavesTenantsActorsAndGroups(t *testing.T) {
	r := New(nil, nil)
	scopes := []Scope{
		{1, "a", "a1", "a1"},
		{1, "a", "a2", "a2"},
		{1, "b", "b1", "b1"},
		{2, "c", "c1", "c1"},
	}
	q := r.fairOrder(scopes, false)
	var got []string
	for i := 0; i < 8; i++ {
		item, _ := q.pop()
		got = append(got, item.scope.ID)
		q.advance(true)
	}
	require.Equal(t, []string{"a1", "c1", "b1", "c1", "a2", "c1", "b1", "c1"}, got)
}

// A single slot forces the runtime to carry the cursor over multiple scans.
// All groups remain present, and the busiest user has a second session.
func TestFairScheduleOneSlotNoQueueLoss(t *testing.T) {
	s, first := testStore(t)
	scopes := []Scope{first, {first.TenantID, first.UserID, "a2", "a2"}, {first.TenantID, "b", "b", "b"}, {first.TenantID + 1, "c", "c", "c"}}
	entered := make(chan Scope, 1)
	release := make(chan struct{})
	ctx, stop := context.WithCancel(t.Context())
	r := New(s, func(ctx context.Context, w Work) (Result, error) {
		select {
		case entered <- w.Scope:
		case <-ctx.Done():
			return Result{}, ctx.Err()
		}
		select {
		case <-release:
			return Result{Answer: "ok"}, nil
		case <-ctx.Done():
			return Result{}, ctx.Err()
		}
	})
	defer func() { stop(); r.workers.Wait() }()
	r.MaxRunning = 1
	for i, scope := range scopes {
		if i != 0 {
			require.NoError(t, s.Ensure(ctx, scope))
		}
		for j := 0; j < 3; j++ {
			key := fmt.Sprintf("step%d", j)
			_, err := r.Spawn(ctx, scope, key, key, "", "", "work")
			require.NoError(t, err)
		}
	}
	for _, idx := range []int{0, 3, 2, 3, 1, 3} {
		r.tickScopes(ctx, scopes, false)
		select {
		case actual := <-entered:
			require.Equal(t, scopes[idx], actual)
		case <-time.After(5 * time.Second):
			t.Fatal("runnable work starved")
		}
		r.Tick(ctx)
		require.EqualValues(t, 1, r.running.Load())
		for _, scope := range scopes {
			for _, member := range read(t, s, scope).Members {
				if v := current(member); v.State == "queued" {
					require.Zero(t, v.Attempt)
					require.Nil(t, v.StartedAt)
				}
			}
		}
		release <- struct{}{}
		r.workers.Wait()
	}
	r.fairOrder(nil, false)
	require.Empty(t, r.fair.tickets)
}

func TestFairLocalAdmissionPreservesOtherScopesAndCancellation(t *testing.T) {
	s, web := testStore(t)
	ctx, stop := context.WithCancel(t.Context())
	entered := make(chan Scope, 4)
	r := New(s, func(ctx context.Context, w Work) (Result, error) {
		entered <- w.Scope
		<-ctx.Done()
		return Result{}, ctx.Err()
	})
	defer func() { stop(); r.workers.Wait() }()
	r.MaxRunning = 1
	_, err := r.Spawn(ctx, web, "web", "web", "", "", "work")
	require.NoError(t, err)
	a := Scope{1, "imc:1", "1", "1"}
	b := Scope{2, "imc:2", "2", "2"}
	for _, scope := range []Scope{a, b} {
		parent, err := r.AcquireLocalParent(ctx, scope)
		require.NoError(t, err)
		require.NoError(t, r.ConfigureLocal(ctx, scope, parent.ParentOwner, nil))
		for _, name := range []string{"one", "two"} {
			_, err = r.Spawn(parent.Context(ctx), scope, name, name, "", "", "question")
			require.NoError(t, err)
		}
	}
	// While saturated both enter the local rotation; the later caller
	// cannot jump the queue just by polling first when the slot opens.
	r.running.Add(1)
	r.TickLocal(ctx, a)
	r.TickLocal(ctx, b)
	r.running.Add(-1)
	r.TickLocal(ctx, b)
	require.Empty(t, entered)
	r.TickLocal(ctx, a)
	select {
	case got := <-entered:
		require.Equal(t, a, got)
	case <-time.After(5 * time.Second):
		t.Fatal("channel did not run")
	}
	require.NoError(t, r.Cancel(ctx, b))
	r.TickLocal(ctx, b)
	require.Equal(t, "cancelled", read(t, s, b).Status)
	require.Equal(t, "queued", read(t, s, web).StatusView().Tasks[0].Status)
}

func TestFairSlotReservationConcurrentTicks(t *testing.T) {
	r := New(nil, nil)
	r.MaxRunning = 3
	key := fairKey{tenant: 1, user: "u", group: "g"}
	var wg sync.WaitGroup
	var got [16]int
	for i := range got {
		wg.Add(1)
		go func() { defer wg.Done(); got[i] = r.reserveSlots(key, false, false) }()
	}
	wg.Wait()
	var total int
	for _, n := range got {
		total += n
		r.settleSlots(key, n, 0, false, false)
	}
	require.Equal(t, 3, total)
	require.Zero(t, r.running.Load())
}
