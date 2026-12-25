package collaboration

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestRetireRunningChildrenPreservesLiveLeaseAndRetiresExpired(t *testing.T) {
	now := time.Now()
	live := &Member{
		ID:   "m-live",
		Name: "alpha_bot",
		Runs: []*Run{{ID: "r-live", State: "running", Owner: "o-live", Lease: now.Add(time.Minute)}},
	}
	expired := &Member{
		ID:   "m-expired",
		Name: "beta_bot",
		Runs: []*Run{{ID: "r-expired", State: "running", Owner: "o-expired", Lease: now.Add(-time.Second)}},
	}
	g := &Group{Status: "active", Members: []*Member{live, expired}}
	g.retireRunningChildren(now)

	require.Equal(t, "running", current(live).State)
	require.Equal(t, "o-live", current(live).Owner)
	require.Empty(t, current(live).DrainingOwner)

	require.Equal(t, "needs_attention", current(expired).State)
	require.Empty(t, current(expired).Owner)
	require.False(t, current(expired).RetrySafe)
}

func TestPureReadChildLeaseExpiryAutoRetriesOnce(t *testing.T) {
	s, scope := testStore(t)
	ctx := context.Background()
	r := New(s, func(context.Context, Work) (Result, error) {
		return Result{Answer: "ok"}, nil
	})
	r.Poll = time.Hour
	r.Lease = time.Hour

	_, err := r.Spawn(ctx, scope, "spawn-pure", "alpha_bot", "a", "{}", "read only task")
	require.NoError(t, err)

	// Simulate an in-flight Attempt 1 child whose lease expired before any tool started.
	require.NoError(t, s.Change(ctx, scope, func(g *Group) error {
		v := current(g.Members[0])
		v.State = "running"
		v.Owner = "dead-worker"
		v.Attempt = 1
		v.ToolStarted = false
		v.Lease = time.Now().Add(-time.Second)
		return nil
	}))

	// Tick re-queues as Attempt 2 and dispatches it immediately.
	r.Tick(ctx)
	r.workers.Wait()
	g := read(t, s, scope)
	v := current(g.Members[0])
	// After Attempt 2 is queued and claimed, claim increments Attempt or runs cleanly.
	require.Equal(t, "succeeded", v.State)
	require.NotEmpty(t, g.Events)
	require.Contains(t, g.Events[len(g.Events)-1].Content, `"ok"`)

	// Now verify that a second lease expiry when Attempt >= 2 does NOT retry again.
	require.NoError(t, s.Change(ctx, scope, func(g *Group) error {
		v := current(g.Members[0])
		v.State = "running"
		v.Owner = "dead-worker-2"
		v.Attempt = 2
		v.ToolStarted = false
		v.Lease = time.Now().Add(-time.Second)
		return nil
	}))
	r.Tick(ctx)
	r.workers.Wait()
	g = read(t, s, scope)
	v = current(g.Members[0])
	require.Equal(t, "needs_attention", v.State)
	require.False(t, v.RetrySafe)
}

func TestErrStorageContentionWrapsErrConflict(t *testing.T) {
	require.True(t, errors.Is(ErrStorageContention, ErrConflict))
	require.True(t, errors.Is(ErrStorageContention, ErrStorageContention))
}

func TestHotOnlyChangeRuntimePreservesPayloadAndChildren(t *testing.T) {
	s, scope := testStore(t)
	ctx := context.Background()
	r := New(s, nil)
	_, err := r.Spawn(ctx, scope, "spawn-hot", "alpha_bot", "a", `{"agent":{"name":"alpha-bot"}}`, "question")
	require.NoError(t, err)

	before, gBefore, err := s.read(ctx, scope)
	require.NoError(t, err)
	require.Positive(t, before.payloadBytes)

	err = s.changeRuntime(ctx, scope, func(g *Group) error {
		v := current(g.Members[0])
		v.Progress = &Progress{Phase: "thinking", Iteration: 2, UpdatedAt: time.Now()}
		return nil
	})
	require.NoError(t, err)

	after, gAfter, err := s.read(ctx, scope)
	require.NoError(t, err)
	require.Equal(t, before.payloadBytes, after.payloadBytes)
	require.Equal(t, gBefore.Members[0].ConfigJSON, gAfter.Members[0].ConfigJSON)
	require.Equal(t, "thinking", current(gAfter.Members[0]).Progress.Phase)
}

func TestRemoteWakeupFanoutAndUnsubscribe(t *testing.T) {
	const key = "subarea-alpha-test"
	ch1, unsub1 := SubscribeRemoteWakeup(key)
	ch2, unsub2 := SubscribeRemoteWakeup(key)
	defer unsub2()

	// Empty key is a safe no-op.
	emptyCh, emptyUnsub := SubscribeRemoteWakeup("")
	defer emptyUnsub()
	NotifyRemoteWakeup("")
	select {
	case <-emptyCh:
		t.Fatal("empty key must not fire")
	default:
	}

	// Unsubscribe is idempotent and stops notifications.
	unsub1()
	unsub1()

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		NotifyRemoteWakeup(key)
	}()
	go func() {
		defer wg.Done()
		NotifyRemoteWakeup(key)
	}()
	wg.Wait()

	select {
	case <-ch2:
	case <-time.After(time.Second):
		t.Fatal("expected active subscriber to be woken")
	}
	select {
	case <-ch1:
		t.Fatal("unsubscribed channel must not be woken")
	default:
	}
}

func TestRemoteBackoffDelayExponentialCap(t *testing.T) {
	require.Equal(t, 500*time.Millisecond, remoteBackoffDelay(0))
	require.Equal(t, time.Second, remoteBackoffDelay(1))
	require.Equal(t, 2*time.Second, remoteBackoffDelay(2))
	require.Equal(t, 4*time.Second, remoteBackoffDelay(3))
	require.Equal(t, 8*time.Second, remoteBackoffDelay(4))
	require.Equal(t, 8*time.Second, remoteBackoffDelay(99))
}
