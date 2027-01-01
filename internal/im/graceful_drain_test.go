package im

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestQAQueueStopWithTimeoutDrainsInFlightTask(t *testing.T) {
	t.Parallel()
	started := make(chan struct{})
	release := make(chan struct{})
	var completed atomic.Bool

	q := newQAQueue(2, 10, 3, 0, func(_ *qaRequest) {
		close(started)
		<-release
		completed.Store(true)
	}, nil)
	stopCh := make(chan struct{})
	defer close(stopCh)
	q.Start(stopCh)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	_, err := q.Enqueue(&qaRequest{
		ctx:     ctx,
		cancel:  cancel,
		msg:     &IncomingMessage{UserID: "u1"},
		userKey: "ch1:u1:",
	})
	require.NoError(t, err)
	<-started

	doneStop := make(chan bool, 1)
	go func() {
		doneStop <- q.StopWithTimeout(2 * time.Second)
	}()

	// Wait until StopWithTimeout has marked the queue closed, then verify
	// new admissions are rejected immediately.
	require.Eventually(t, func() bool {
		q.mu.Lock()
		closed := q.closed
		q.mu.Unlock()
		return closed
	}, time.Second, 5*time.Millisecond)
	_, enqErr := q.Enqueue(&qaRequest{
		ctx:     ctx,
		cancel:  cancel,
		msg:     &IncomingMessage{UserID: "u2"},
		userKey: "ch1:u2:",
	})
	require.Error(t, enqErr)

	// In-flight task completes cleanly before drain timeout.
	close(release)
	require.True(t, <-doneStop, "StopWithTimeout should report clean drain")
	require.True(t, completed.Load())
	require.Equal(t, int64(1), q.Metrics().TotalProcessed)
}

func TestQAQueueStopWithTimeoutReturnsFalseOnTimeout(t *testing.T) {
	t.Parallel()
	started := make(chan struct{})
	unblock := make(chan struct{})
	defer close(unblock)

	q := newQAQueue(1, 10, 3, 0, func(req *qaRequest) {
		close(started)
		select {
		case <-req.ctx.Done():
		case <-unblock:
		}
	}, nil)
	stopCh := make(chan struct{})
	defer close(stopCh)
	q.Start(stopCh)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	_, err := q.Enqueue(&qaRequest{
		ctx:     ctx,
		cancel:  cancel,
		msg:     &IncomingMessage{UserID: "u1"},
		userKey: "ch1:u1:",
	})
	require.NoError(t, err)
	<-started

	start := time.Now()
	drained := q.StopWithTimeout(60 * time.Millisecond)
	elapsed := time.Since(start)
	require.False(t, drained)
	require.GreaterOrEqual(t, elapsed, 50*time.Millisecond)
	require.Less(t, elapsed, time.Second)
	cancel()
}

type drainOrderAdapter struct {
	lifecycleTestAdapter
	onStopInbound func()
}

func (a *drainOrderAdapter) StopInbound() {
	if a.onStopInbound != nil {
		a.onStopInbound()
	}
}

func TestServiceStopDrainsQAQueueBeforeCancellingRunCtxAndLeader(t *testing.T) {
	t.Parallel()
	var (
		mu     sync.Mutex
		events []string
	)
	record := func(evt string) {
		mu.Lock()
		events = append(events, evt)
		mu.Unlock()
	}

	taskStarted := make(chan struct{})
	allowFinish := make(chan struct{})
	runCtxCancelled := atomic.Bool{}

	s := &Service{
		channels:      make(map[string]*channelState),
		leaderRetries: make(map[string]*leaderRetryState),
		stopCh:        make(chan struct{}),
		drainTimeout:  2 * time.Second,
	}
	s.qaQueue = newQAQueue(2, 10, 3, 0, func(_ *qaRequest) {
		close(taskStarted)
		<-allowFinish
		require.False(t, runCtxCancelled.Load(), "runCtx must stay alive during graceful QA drain")
		record("qa_finished")
	}, nil)
	s.qaQueue.Start(s.stopCh)

	adapter := &drainOrderAdapter{
		onStopInbound: func() { record("stop_inbound") },
	}
	s.channels["ch-1"] = &channelState{
		Channel: &IMChannel{ID: "ch-1", Platform: "octo", Mode: "websocket", Enabled: true},
		Adapter: adapter,
		Cancel: func() {
			runCtxCancelled.Store(true)
			record("run_ctx_cancelled")
		},
		leaderCancel: func() {
			record("leader_released")
		},
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	_, err := s.qaQueue.Enqueue(&qaRequest{
		ctx:     ctx,
		cancel:  cancel,
		msg:     &IncomingMessage{UserID: "u1"},
		userKey: "ch-1:u1:",
	})
	require.NoError(t, err)
	<-taskStarted

	stopDone := make(chan struct{})
	go func() {
		s.Stop()
		close(stopDone)
	}()

	// StopInbound must fire immediately while runCtx remains alive.
	require.Eventually(t, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(events) >= 1 && events[0] == "stop_inbound"
	}, time.Second, 5*time.Millisecond)
	require.False(t, runCtxCancelled.Load())

	// Release the in-flight QA task and verify exact shutdown ordering.
	close(allowFinish)
	<-stopDone

	mu.Lock()
	defer mu.Unlock()
	require.Equal(t, []string{"stop_inbound", "qa_finished", "leader_released", "run_ctx_cancelled"}, events)
}

func TestServiceStopCancelsInFlightOnDrainTimeout(t *testing.T) {
	t.Parallel()
	taskStarted := make(chan struct{})
	taskCancelled := make(chan struct{})
	runCtxCancelled := atomic.Bool{}

	s := &Service{
		channels:      make(map[string]*channelState),
		leaderRetries: make(map[string]*leaderRetryState),
		stopCh:        make(chan struct{}),
		drainTimeout:  60 * time.Millisecond,
	}
	s.qaQueue = newQAQueue(1, 10, 3, 0, func(req *qaRequest) {
		close(taskStarted)
		<-req.ctx.Done()
		close(taskCancelled)
	}, nil)
	s.qaQueue.Start(s.stopCh)

	s.channels["ch-2"] = &channelState{
		Channel: &IMChannel{ID: "ch-2", Platform: "octo", Mode: "websocket", Enabled: true},
		Adapter: &drainOrderAdapter{},
		Cancel:  func() { runCtxCancelled.Store(true) },
	}

	ctx, cancel := context.WithCancel(context.Background())
	s.inflight.Store("ch-2:u1:", &inflightEntry{cancel: cancel})
	_, err := s.qaQueue.Enqueue(&qaRequest{
		ctx:     ctx,
		cancel:  cancel,
		msg:     &IncomingMessage{UserID: "u1"},
		userKey: "ch-2:u1:",
	})
	require.NoError(t, err)
	<-taskStarted

	s.Stop()
	require.True(t, runCtxCancelled.Load(), "runCtx must be cancelled after drain timeout")
	select {
	case <-taskCancelled:
	case <-time.After(time.Second):
		t.Fatal("in-flight task context was not cancelled after drain timeout")
	}
}
