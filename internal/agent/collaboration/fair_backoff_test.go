package collaboration

import (
	"context"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
)

func TestFairCooldownYieldsSlotAndResumesWhileOtherTenantsQueue(t *testing.T) {
	s, web := testStore(t)
	ctx, stop := context.WithCancel(t.Context())
	local := Scope{TenantID: web.TenantID + 1, UserID: "imc:backoff", SessionID: "session", ID: "cooling"}
	other := Scope{TenantID: web.TenantID + 2, UserID: "other", SessionID: "second", ID: "second"}
	require.NoError(t, s.Ensure(ctx, other))
	entered := make(chan Scope, 10)
	grant := make(chan struct{})
	var starts atomic.Int32
	r := New(s, func(ctx context.Context, w Work) (Result, error) {
		if w.Scope == local {
			starts.Add(1)
			if err := WaitProviderRetry(ctx, 2*time.Second); err != nil {
				return Result{}, err
			}
		}
		select {
		case entered <- w.Scope:
		case <-ctx.Done():
			return Result{}, ctx.Err()
		}
		select {
		case <-grant:
			return Result{Answer: "done"}, nil
		case <-ctx.Done():
			return Result{}, ctx.Err()
		}
	})
	r.MaxRunning = 1
	defer func() { stop(); r.workers.Wait() }()
	parent, err := r.AcquireLocalParent(ctx, local)
	require.NoError(t, err)
	require.NoError(t, r.ConfigureLocal(ctx, local, parent.ParentOwner, nil))
	_, err = r.Spawn(parent.Context(ctx), local, "key", "cooling", "", "", "work")
	require.NoError(t, err)
	for _, sc := range []Scope{web, other} {
		for _, name := range []string{"one", "two", "three"} {
			_, err = r.Spawn(ctx, sc, name, name, "", "", "work")
			require.NoError(t, err)
		}
	}
	r.TickLocal(ctx, local)
	require.Eventually(t, func() bool { return starts.Load() == 1 && r.running.Load() == 0 }, time.Second, 5*time.Millisecond)
	take := func() Scope {
		t.Helper()
		select {
		case got := <-entered:
			return got
		case <-time.After(5 * time.Second):
			t.Fatal("starved")
			return Scope{}
		}
	}
	// The admitted IM execution is cooling; a Web worker takes its place.
	r.tickScopes(ctx, []Scope{web, other, local}, false)
	require.Equal(t, web, take())
	require.Eventually(t, func() bool {
		r.fair.mu.Lock()
		defer r.fair.mu.Unlock()
		return len(r.fair.retries) == 1
	}, 5*time.Second, 10*time.Millisecond)
	for range 3 {
		r.Tick(ctx)
	}
	require.Empty(t, entered)
	require.EqualValues(t, 1, r.running.Load())
	grant <- struct{}{}
	require.Equal(t, local, take())
	require.EqualValues(t, 1, r.running.Load())
	require.EqualValues(t, 1, starts.Load())
	require.Equal(t, 1, current(read(t, s, local).Members[0]).Attempt)
	grant <- struct{}{}
	r.workers.Wait()
	for _, expected := range []Scope{other, web, other, web, other} {
		r.Tick(ctx)
		require.Equal(t, expected, take())
		grant <- struct{}{}
		r.workers.Wait()
	}
	require.Zero(t, r.running.Load())
}

func TestFairRetryCancellationAndIndependentRuntimes(t *testing.T) {
	for _, queued := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			r := New(nil, nil)
			r.MaxRunning = 1
			r.running.Store(1)
			slot := &workerSlot{runtime: r, held: true, done: make(chan struct{})}
			ctx, cancel := context.WithCancel(context.WithValue(t.Context(), workerSlotKey{}, slot))
			ended := make(chan error, 1)
			// Keep the only permit occupied by a peer while the retry is ready.
			go func() { ended <- WaitProviderRetry(ctx, time.Hour) }()
			synctest.Wait()
			require.False(t, slot.held)
			require.Zero(t, r.running.Load())
			if queued {
				require.Equal(t, 1, r.reserveSlots(fairKey{}, true, false))
				time.Sleep(time.Hour)
				synctest.Wait()
				require.Len(t, r.fair.retries, 1)
			}
			other := New(nil, nil)
			other.MaxRunning = 1
			require.Equal(t, 1, other.reserveSlots(fairKey{}, true, false))
			other.settleSlots(fairKey{}, 1, 0, false, false)
			cancel()
			require.ErrorIs(t, <-ended, context.Canceled)
			slot.close()
			if queued {
				r.settleSlots(fairKey{}, 1, 0, false, false)
			}
			require.Zero(t, r.running.Load())
			require.Empty(t, r.fair.retries)
		})
	}
}
