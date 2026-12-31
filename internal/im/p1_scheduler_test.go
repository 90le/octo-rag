package im

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/agent/collaboration"
	"github.com/Tencent/WeKnora/internal/common/redislock"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

// TestP1FastSlowWorkerSeparationNoStarvation proves that 5 concurrent long
// remote waits (simulating 600s relay turns) release their QA worker compute
// slots via types.ParkWorkerSlot so 50 fast QA requests enqueue in <50ms with
// 0 rejections and 0 timeouts.
func TestP1FastSlowWorkerSeparationNoStarvation(t *testing.T) {
	const (
		longCount = 5
		fastCount = 50
	)
	longParked := make(chan struct{}, longCount)
	releaseLong := make(chan struct{})
	var fastDone atomic.Int64
	var longDone atomic.Int64
	allFastDone := make(chan struct{})
	allLongDone := make(chan struct{})

	stopCh := make(chan struct{})
	defer close(stopCh)

	q := newQAQueue(5, 50, 50, 0, func(req *qaRequest) {
		if req.msg != nil && req.msg.MessageID == "long" {
			resume := types.ParkWorkerSlot(req.ctx)
			longParked <- struct{}{}
			<-releaseLong
			resume()
			if longDone.Add(1) == longCount {
				close(allLongDone)
			}
			return
		}
		// Fast QA request.
		time.Sleep(1 * time.Millisecond)
		if fastDone.Add(1) == fastCount {
			close(allFastDone)
		}
	}, nil)
	q.Start(stopCh)
	defer q.Stop()

	// 1. Start 5 concurrent long waits occupying all 5 initial workers.
	for i := range longCount {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		_, err := q.Enqueue(&qaRequest{
			ctx:     ctx,
			cancel:  cancel,
			userKey: fmt.Sprintf("long-user-%d", i),
			msg:     &IncomingMessage{UserID: fmt.Sprintf("long-%d", i), MessageID: "long"},
		})
		require.NoError(t, err)
	}
	for range longCount {
		select {
		case <-longParked:
		case <-time.After(3 * time.Second):
			t.Fatal("long waits did not park their compute slots")
		}
	}
	require.Eventually(t, func() bool {
		m := q.Metrics()
		return m.ParkedWorkers == longCount && m.ActiveWorkers == 0
	}, 2*time.Second, 5*time.Millisecond)

	// 2. Enqueue 50 fast QA requests while all 5 long waits remain parked.
	enqueueStart := time.Now()
	for i := range fastCount {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		_, err := q.Enqueue(&qaRequest{
			ctx:     ctx,
			cancel:  cancel,
			userKey: fmt.Sprintf("fast-user-%d", i),
			msg:     &IncomingMessage{UserID: fmt.Sprintf("fast-%d", i), MessageID: "fast"},
		})
		require.NoError(t, err)
	}
	enqueueElapsed := time.Since(enqueueStart)
	require.Less(t, enqueueElapsed, 50*time.Millisecond, "50 fast QA enqueues must complete in <50ms")

	// 3. All 50 fast QA requests must finish BEFORE the long waits are released.
	select {
	case <-allFastDone:
	case <-time.After(5 * time.Second):
		t.Fatalf("fast QA starved behind long waits: completed=%d/%d", fastDone.Load(), fastCount)
	}

	// 4. Release the 5 long waits and confirm clean resumption & zero leaks.
	close(releaseLong)
	select {
	case <-allLongDone:
	case <-time.After(5 * time.Second):
		t.Fatalf("parked long waits did not resume cleanly: completed=%d/%d", longDone.Load(), longCount)
	}
	require.Eventually(t, func() bool {
		m := q.Metrics()
		return m.ActiveWorkers == 0 && m.ParkedWorkers == 0 && m.TotalProcessed == longCount+fastCount
	}, 2*time.Second, 5*time.Millisecond)
	m := q.Metrics()
	require.Zero(t, m.TotalRejected)
	require.Zero(t, m.TotalTimeout)
}

func BenchmarkP1FastQAUnderConcurrentLongWaits(b *testing.B) {
	const (
		longCount = 5
		batchSize = 50
	)
	longParked := make(chan struct{}, longCount)
	releaseLong := make(chan struct{})
	stopCh := make(chan struct{})
	var fastWG sync.WaitGroup

	q := newQAQueue(5, 128, 128, 0, func(req *qaRequest) {
		if req.msg != nil && req.msg.MessageID == "long" {
			resume := types.ParkWorkerSlot(req.ctx)
			longParked <- struct{}{}
			<-releaseLong
			resume()
			return
		}
		req.cancel()
		fastWG.Done()
	}, nil)
	q.Start(stopCh)

	for i := range longCount {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		_, err := q.Enqueue(&qaRequest{
			ctx: ctx, cancel: cancel, userKey: fmt.Sprintf("bench-long-%d", i),
			msg: &IncomingMessage{UserID: "long", MessageID: "long"},
		})
		if err != nil {
			b.Fatal(err)
		}
	}
	for range longCount {
		<-longParked
	}

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		fastWG.Add(batchSize)
		for j := range batchSize {
			ctx, cancel := context.WithCancel(context.Background())
			_, err := q.Enqueue(&qaRequest{
				ctx: ctx, cancel: cancel, userKey: fmt.Sprintf("bench-fast-%d", j),
				msg: &IncomingMessage{UserID: "fast", MessageID: "fast"},
			})
			if err != nil {
				cancel()
				b.Fatal(err)
			}
		}
		fastWG.Wait()
	}
	b.StopTimer()

	close(releaseLong)
	q.Stop()
	close(stopCh)
}

type recordingSessionQueueCard struct {
	mu     sync.Mutex
	counts []int
}

func (c *recordingSessionQueueCard) Report(string)           {}
func (c *recordingSessionQueueCard) Finish(ProcessingResult) {}
func (c *recordingSessionQueueCard) ReportSessionPending(n int) {
	c.mu.Lock()
	c.counts = append(c.counts, n)
	c.mu.Unlock()
}

func (c *recordingSessionQueueCard) snapshot() []int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]int(nil), c.counts...)
}

// TestP1PerSessionFIFOLaneQueueAndProgressPendingCount verifies that concurrent
// turns in the same session queue strictly FIFO instead of rejecting with
// ErrLockBusy, expose only the bounded pending integer count to the active
// progress card, and still fail closed immediately on sandbox quarantine (#8/#9).
func TestP1PerSessionFIFOLaneQueueAndProgressPendingCount(t *testing.T) {
	t.Run("same-session turns serialize FIFO and update progress pending count", func(t *testing.T) {
		s := &Service{stopCh: make(chan struct{})}
		session := &types.Session{ID: "fifo-sess", TenantID: 7}
		card := &recordingSessionQueueCard{}
		unreg := s.registerSessionProgress(session, card)
		defer unreg()

		firstEntered := make(chan struct{})
		releaseFirst := make(chan struct{})
		var (
			mu    sync.Mutex
			order []int
			wg    sync.WaitGroup
		)

		wg.Add(1)
		go func() {
			defer wg.Done()
			err := s.runLockedIMTurn(context.Background(), session, func(_ context.Context, _ *context.Context) {
				mu.Lock()
				order = append(order, 1)
				mu.Unlock()
				close(firstEntered)
				<-releaseFirst
			})
			require.NoError(t, err)
		}()
		<-firstEntered

		// Launch turn 2, wait until queued (pending=1), then launch turn 3 (pending=2).
		wg.Add(1)
		go func() {
			defer wg.Done()
			err := s.runLockedIMTurn(context.Background(), session, func(_ context.Context, _ *context.Context) {
				mu.Lock()
				order = append(order, 2)
				mu.Unlock()
			})
			require.NoError(t, err)
		}()
		require.Eventually(t, func() bool {
			return s.localTurnLocks.pendingCount(imTurnKey(session)) == 1
		}, 2*time.Second, 5*time.Millisecond)

		wg.Add(1)
		go func() {
			defer wg.Done()
			err := s.runLockedIMTurn(context.Background(), session, func(_ context.Context, _ *context.Context) {
				mu.Lock()
				order = append(order, 3)
				mu.Unlock()
			})
			require.NoError(t, err)
		}()
		require.Eventually(t, func() bool {
			return s.localTurnLocks.pendingCount(imTurnKey(session)) == 2
		}, 2*time.Second, 5*time.Millisecond)

		close(releaseFirst)
		wg.Wait()

		mu.Lock()
		gotOrder := append([]int(nil), order...)
		mu.Unlock()
		require.Equal(t, []int{1, 2, 3}, gotOrder, "same-session turns must execute strictly FIFO without ErrLockBusy")
		counts := card.snapshot()
		require.Contains(t, counts, 1)
		require.Contains(t, counts, 2)
		require.Equal(t, 0, counts[len(counts)-1], "pending count must return to 0 after lane drains")
	})

	t.Run("sandbox seal failure quarantines session and aborts FIFO waiters fail-closed", func(t *testing.T) {
		s := &Service{stopCh: make(chan struct{})}
		defer close(s.stopCh)
		session := &types.Session{ID: "quarantine-fifo", TenantID: 7}

		turn1Entered := make(chan struct{})
		releaseTurn1 := make(chan struct{})
		sealRecovered := make(chan struct{})
		sealFailedOnce := make(chan struct{}, 1)

		turn1Done := make(chan error, 1)
		go func() {
			turn1Done <- s.runLockedIMTurn(context.Background(), session, func(locked context.Context, turn *context.Context) {
				close(turn1Entered)
				<-releaseTurn1
				*turn = failingDrainTurn(locked, session, func(context.Context) error {
					select {
					case <-sealRecovered:
						return nil
					default:
						select {
						case sealFailedOnce <- struct{}{}:
						default:
						}
						return errors.New("container stop failed")
					}
				})
			})
		}()
		<-turn1Entered

		turn2Err := make(chan error, 1)
		go func() {
			turn2Err <- s.runLockedIMTurn(context.Background(), session, func(_ context.Context, _ *context.Context) {
				t.Error("turn 2 must never enter a quarantined session")
			})
		}()
		require.Eventually(t, func() bool {
			return s.localTurnLocks.pendingCount(imTurnKey(session)) == 1
		}, 2*time.Second, 5*time.Millisecond)

		close(releaseTurn1)
		require.NoError(t, <-turn1Done)
		<-sealFailedOnce

		// Waiting turn 2 must wake immediately and fail closed with ErrLockBusy!
		select {
		case err := <-turn2Err:
			require.ErrorIs(t, err, redislock.ErrLockBusy)
		case <-time.After(3 * time.Second):
			t.Fatal("FIFO waiter did not fail closed on sandbox quarantine")
		}

		close(sealRecovered)
		require.Eventually(t, func() bool { return s.sandboxDrains.Load() == 0 }, 5*time.Second, 10*time.Millisecond)
	})
}

// TestP1EventDrivenStopSignalingUnder50ms verifies that watchOctoTaskStop wakes
// in <50ms via both in-process signaling and cross-instance Redis Pub/Sub
// (im:octo:task:stop:{id}), performs ZERO 200ms DB polling during quiet windows,
// and still treats DB stop_requested_at as the sole authoritative gate.
func TestP1EventDrivenStopSignalingUnder50ms(t *testing.T) {
	t.Run("in-process event wakes <50ms without 200ms DB polling", func(t *testing.T) {
		f := newBridgeFixture(t)
		msg := f.input(t, "owner", "group", "长时间执行任务")
		f.send(t, msg)
		req := dequeueBridgeRequest(t, f)
		ref := octoTaskRefBySource(t, f, msg.MessageID)

		var stopPolls atomic.Int64
		require.NoError(t, f.service.db.Callback().Query().Before("gorm:query").Register("count_stop_polls", func(tx *gorm.DB) {
			if tx.Statement != nil && tx.Statement.Table == "octo_task_refs" {
				for _, col := range tx.Statement.Selects {
					if col == "stop_requested_at" {
						stopPolls.Add(1)
						return
					}
				}
			}
		}))

		cleanup, _, started, err := f.service.startOctoTaskExecution(context.Background(), req)
		require.NoError(t, err)
		require.True(t, started)
		defer cleanup()

		// Wait 450ms: old 200ms polling would fire 2-3+ DB queries; event-driven
		// with 5s fallback must only execute the initial check (<= 1 query).
		time.Sleep(450 * time.Millisecond)
		require.LessOrEqual(t, stopPolls.Load(), int64(1), "watchOctoTaskStop must not poll DB every 200ms")

		stopAt := time.Now()
		decision, err := f.service.acceptOctoTaskControl(context.Background(), req.octoBinding, req.scope,
			DefaultOctoTeamPolicy(), octoTaskControlInput{
				RequestMessageID: "octo:bot:fast-stop-local", TaskID: ref.TaskID,
				SourceKind: octoSourceExplicit, Action: octoActionStop, ExpectedVersion: 0,
			})
		require.NoError(t, err)
		require.True(t, decision.Accepted)

		select {
		case <-req.ctx.Done():
			elapsed := time.Since(stopAt)
			require.Less(t, elapsed, 50*time.Millisecond, "local stop signaling must cancel in <50ms, took %v", elapsed)
		case <-time.After(2 * time.Second):
			t.Fatal("watchOctoTaskStop did not cancel on local stop event")
		}
	})

	t.Run("cross-instance Redis Pub/Sub stop wakes <50ms and rejects spoofed hint without DB barrier", func(t *testing.T) {
		mr := miniredis.RunT(t)
		rdbA := redis.NewClient(&redis.Options{Addr: mr.Addr()})
		rdbB := redis.NewClient(&redis.Options{Addr: mr.Addr()})
		defer func() { _ = rdbA.Close(); _ = rdbB.Close() }()

		f := newBridgeFixture(t)
		f.service.redis = rdbA
		f.service.instanceID = "instance-a"

		peer := &Service{
			db:         f.service.db,
			redis:      rdbB,
			instanceID: "instance-b",
			stopCh:     make(chan struct{}),
		}
		defer close(peer.stopCh)

		msg := f.input(t, "owner", "group", "跨副本停止任务")
		f.send(t, msg)
		req := dequeueBridgeRequest(t, f)
		ref := octoTaskRefBySource(t, f, msg.MessageID)

		cleanup, _, started, err := f.service.startOctoTaskExecution(context.Background(), req)
		require.NoError(t, err)
		require.True(t, started)
		defer cleanup()

		// 1. Spoofed Redis Pub/Sub publish WITHOUT DB stop_requested_at must NOT cancel the task.
		require.NoError(t, rdbB.Publish(context.Background(), RedisChannelOctoTaskStopPrefix+ref.TaskID, "1").Err())
		time.Sleep(40 * time.Millisecond)
		require.NoError(t, req.ctx.Err(), "untrusted Pub/Sub signal without DB stop_requested_at must never cancel task")

		// 2. Peer instance commits durable stop_requested_at + publishes im:octo:task:stop:{id}.
		stopAt := time.Now()
		decision, err := peer.acceptOctoTaskControl(context.Background(), req.octoBinding, req.scope,
			DefaultOctoTeamPolicy(), octoTaskControlInput{
				RequestMessageID: "octo:bot:fast-stop-redis", TaskID: ref.TaskID,
				SourceKind: octoSourceExplicit, Action: octoActionStop, ExpectedVersion: 0,
			})
		require.NoError(t, err)
		require.True(t, decision.Accepted)

		select {
		case <-req.ctx.Done():
			elapsed := time.Since(stopAt)
			require.Less(t, elapsed, 50*time.Millisecond, "Redis Pub/Sub stop signaling must cancel in <50ms, took %v", elapsed)
		case <-time.After(2 * time.Second):
			t.Fatal("watchOctoTaskStop did not cancel on Redis Pub/Sub stop event")
		}
	})
}

// TestP1RecoveryLoopRedisLeaderLeasePreventsStampede verifies that only one
// replica acquires the Redis leader lease for octoTaskRecoveryLoop while peers
// skip redundant DB scans, and another replica takes over cleanly on release.
func TestP1RecoveryLoopRedisLeaderLeasePreventsStampede(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	defer func() { _ = rdb.Close() }()

	replicas := []*Service{
		{redis: rdb, instanceID: "replica-1", octoRecoveryTTL: 5 * time.Second},
		{redis: rdb, instanceID: "replica-2", octoRecoveryTTL: 5 * time.Second},
		{redis: rdb, instanceID: "replica-3", octoRecoveryTTL: 5 * time.Second},
	}

	winners := 0
	var leader *Service
	for _, r := range replicas {
		if r.tryAcquireOctoTaskRecoveryLeader(context.Background()) {
			winners++
			leader = r
		}
	}
	require.Equal(t, 1, winners, "exactly one replica must hold the recovery leader lease")
	require.NotNil(t, leader)
	// Same leader renews cleanly; peers remain excluded.
	require.True(t, leader.tryAcquireOctoTaskRecoveryLeader(context.Background()))
	for _, r := range replicas {
		if r != leader {
			require.False(t, r.tryAcquireOctoTaskRecoveryLeader(context.Background()))
		}
	}

	// Graceful release allows a peer to take over immediately.
	leader.releaseOctoTaskRecoveryLeader()
	require.True(t, replicas[1].tryAcquireOctoTaskRecoveryLeader(context.Background()))
	replicas[1].releaseOctoTaskRecoveryLeader()
}

// TestP1CrossInstanceRelayWakeupBridgeViaRedis verifies that WS relay wakeup
// hints published on one instance wake subscribers on another instance via
// Redis Pub/Sub while preserving pure zero-Redis in-process behavior.
func TestP1CrossInstanceRelayWakeupBridgeViaRedis(t *testing.T) {
	// Zero-Redis in-process behavior stays intact.
	localCh, unsubLocal := collaboration.SubscribeRemoteWakeup("local-only-key")
	defer unsubLocal()
	collaboration.NotifyRemoteWakeup("local-only-key")
	select {
	case <-localCh:
	case <-time.After(time.Second):
		t.Fatal("in-process NotifyRemoteWakeup failed")
	}

	mr := miniredis.RunT(t)
	rdbA := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	rdbB := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	defer func() { _ = rdbA.Close(); _ = rdbB.Close() }()

	svcA := &Service{redis: rdbA, instanceID: "replica-a", stopCh: make(chan struct{})}
	svcB := &Service{redis: rdbB, instanceID: "replica-b", stopCh: make(chan struct{})}
	svcA.startRelayWakeupBridge()
	svcB.startRelayWakeupBridge()
	defer func() {
		svcA.Stop()
		svcB.Stop()
	}()

	// Subscribe for a remote wakeup key and simulate a peer publishing to Redis.
	wakeCh, unsub := collaboration.SubscribeRemoteWakeup("subarea-cross-1")
	defer unsub()

	payload, err := json.Marshal(relayWakeupEvent{Key: "subarea-cross-1", SourceInstance: "remote-leader"})
	require.NoError(t, err)
	start := time.Now()
	require.NoError(t, rdbA.Publish(context.Background(), RedisChannelRelayWakeup, payload).Err())

	select {
	case <-wakeCh:
		require.Less(t, time.Since(start), 100*time.Millisecond)
	case <-time.After(2 * time.Second):
		t.Fatal("cross-instance Redis relay wakeup did not wake subscriber")
	}
}

// TestP1ChildWaitTimeoutStillReacquiresComputeSlotAndGlobalGate verifies that
// when an inner wait context (e.g. a per-member relay timeout) expires while
// the outer req.ctx is still live, qaWorkerSlot.resume() still re-acquires both
// the local compute slot and the Redis globalMaxWorkers gate before continuing.
func TestP1ChildWaitTimeoutStillReacquiresComputeSlotAndGlobalGate(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	defer func() { _ = rdb.Close() }()

	stopCh := make(chan struct{})
	defer close(stopCh)

	parkedCh := make(chan struct{})
	resumedCh := make(chan struct{})
	releaseFinish := make(chan struct{})
	doneCh := make(chan struct{})

	var q *qaQueue
	q = newQAQueue(1, 4, 4, 1, func(req *qaRequest) {
		defer close(doneCh)
		// Inner child context times out while outer req.ctx stays active.
		childCtx, childCancel := context.WithTimeout(req.ctx, 20*time.Millisecond)
		defer childCancel()
		resume := types.ParkWorkerSlot(childCtx)
		close(parkedCh)
		<-childCtx.Done()
		resume()
		close(resumedCh)
		<-releaseFinish
	}, rdb)
	q.Start(stopCh)
	defer q.Stop()

	reqCtx, reqCancel := context.WithCancel(context.Background())
	defer reqCancel()
	_, err := q.Enqueue(&qaRequest{
		ctx:     reqCtx,
		cancel:  reqCancel,
		userKey: "child-timeout-user",
		msg:     &IncomingMessage{UserID: "u1", MessageID: "m1"},
	})
	require.NoError(t, err)

	<-parkedCh
	require.Eventually(t, func() bool {
		m := q.Metrics()
		return m.ParkedWorkers == 1 && m.ActiveWorkers == 0
	}, 2*time.Second, 5*time.Millisecond)

	<-resumedCh
	// Outer req.ctx is still alive -> both local compute slot and global gate
	// must be held during post-wait synthesis.
	m := q.Metrics()
	require.EqualValues(t, 1, m.ActiveWorkers, "compute slot must be re-acquired after inner childCtx timeout")
	require.EqualValues(t, 0, m.ParkedWorkers)
	gateVal, err := mr.Get(RedisKeyGlobalGate)
	require.NoError(t, err)
	require.Equal(t, "1", gateVal, "global gate must be re-acquired after inner childCtx timeout")

	close(releaseFinish)
	<-doneCh
	require.Eventually(t, func() bool {
		m := q.Metrics()
		return m.ActiveWorkers == 0 && m.ParkedWorkers == 0
	}, 2*time.Second, 5*time.Millisecond)
}

// TestP1RemoteSessionLaneClosesPubSubBeforeTurnAndNoSpinOnDisconnect verifies
// that withIMSessionTurnLane closes its Redis Pub/Sub subscription immediately
// upon lock acquisition (never leaking it across a 600s turn) and never
// busy-spins when Redis closes the subscription channel.
func TestP1RemoteSessionLaneClosesPubSubBeforeTurnAndNoSpinOnDisconnect(t *testing.T) {
	t.Run("closes PubSub immediately upon lock acquisition", func(t *testing.T) {
		mr := miniredis.RunT(t)
		rdbA := redis.NewClient(&redis.Options{Addr: mr.Addr()})
		rdbB := redis.NewClient(&redis.Options{Addr: mr.Addr()})
		defer func() { _ = rdbA.Close(); _ = rdbB.Close() }()

		svcA := &Service{redis: rdbA, instanceID: "a", stopCh: make(chan struct{})}
		svcB := &Service{redis: rdbB, instanceID: "b", stopCh: make(chan struct{})}
		defer func() {
			close(svcA.stopCh)
			close(svcB.stopCh)
		}()

		session := &types.Session{ID: "remote-fifo-1", TenantID: 7}
		key := imTurnKey(session)
		channel := RedisChannelTurnReleasePrefix + key

		held := make(chan struct{})
		releaseA := make(chan struct{})
		doneA := make(chan error, 1)
		go func() {
			doneA <- svcA.withIMSessionTurnLane(context.Background(), session, func(context.Context) error {
				close(held)
				<-releaseA
				return nil
			})
		}()
		<-held

		enteredB := make(chan struct{})
		releaseB := make(chan struct{})
		doneB := make(chan error, 1)
		go func() {
			doneB <- svcB.withIMSessionTurnLane(context.Background(), session, func(context.Context) error {
				close(enteredB)
				<-releaseB
				return nil
			})
		}()

		// Wait until svcB is subscribed to the release channel.
		require.Eventually(t, func() bool {
			counts, err := rdbA.PubSubNumSub(context.Background(), channel).Result()
			return err == nil && counts[channel] == 1
		}, 2*time.Second, 10*time.Millisecond)

		close(releaseA)
		require.NoError(t, <-doneA)

		select {
		case <-enteredB:
		case <-time.After(2 * time.Second):
			t.Fatal("svcB did not acquire remote session lock after svcA released")
		}

		// While svcB is STILL executing fn(locked), its wait Pub/Sub must already be closed.
		require.Eventually(t, func() bool {
			counts, err := rdbA.PubSubNumSub(context.Background(), channel).Result()
			return err == nil && counts[channel] == 0
		}, 2*time.Second, 10*time.Millisecond, "wait PubSub must close before running the turn")

		close(releaseB)
		require.NoError(t, <-doneB)
	})

	t.Run("closed msgCh does not busy-spin on Redis disconnect", func(t *testing.T) {
		mr := miniredis.RunT(t)
		rdbA := redis.NewClient(&redis.Options{Addr: mr.Addr()})
		rdbB := redis.NewClient(&redis.Options{Addr: mr.Addr()})
		defer func() { _ = rdbA.Close(); _ = rdbB.Close() }()

		var existsCalls atomic.Int64
		rdbB.AddHook(countingRedisHook{onCmd: func(name string) {
			if name == "exists" {
				existsCalls.Add(1)
			}
		}})

		svcA := &Service{redis: rdbA, instanceID: "a", stopCh: make(chan struct{})}
		svcB := &Service{redis: rdbB, instanceID: "b", stopCh: make(chan struct{})}
		defer func() {
			close(svcA.stopCh)
			close(svcB.stopCh)
		}()

		session := &types.Session{ID: "remote-fifo-disc", TenantID: 7}
		key := imTurnKey(session)
		channel := RedisChannelTurnReleasePrefix + key

		held := make(chan struct{})
		releaseA := make(chan struct{})
		go func() {
			_ = svcA.withIMSessionTurnLane(context.Background(), session, func(context.Context) error {
				close(held)
				<-releaseA
				return nil
			})
		}()
		<-held

		ctxB, cancelB := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancelB()
		doneB := make(chan error, 1)
		go func() {
			doneB <- svcB.withIMSessionTurnLane(ctxB, session, func(context.Context) error { return nil })
		}()

		require.Eventually(t, func() bool {
			counts, err := rdbA.PubSubNumSub(context.Background(), channel).Result()
			return err == nil && counts[channel] == 1
		}, 2*time.Second, 10*time.Millisecond)

		// Close Redis server while svcB is waiting -> msgCh closes cleanly;
		// svcB must exit on Redis error without busy-spinning.
		mr.Close()
		close(releaseA)

		select {
		case err := <-doneB:
			require.Error(t, err)
		case <-time.After(2 * time.Second):
			t.Fatal("svcB did not exit after Redis disconnect")
		}
		require.Less(t, existsCalls.Load(), int64(20), "closed msgCh must not busy-spin Redis EXISTS calls")
	})
}

type countingRedisHook struct {
	onCmd func(string)
}

func (h countingRedisHook) DialHook(next redis.DialHook) redis.DialHook { return next }
func (h countingRedisHook) ProcessHook(next redis.ProcessHook) redis.ProcessHook {
	return func(ctx context.Context, cmd redis.Cmder) error {
		if h.onCmd != nil {
			h.onCmd(cmd.Name())
		}
		return next(ctx, cmd)
	}
}

func (h countingRedisHook) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return next
}
