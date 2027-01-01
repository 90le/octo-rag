package im

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/redis/go-redis/v9"
)

const (
	// defaultMaxQueueSize is the maximum number of pending QA requests in the queue.
	defaultMaxQueueSize = 50
	// defaultMaxPerUser limits how many requests a single user can have queued.
	defaultMaxPerUser = 3
	// defaultWorkers is the default number of concurrent QA compute slots.
	defaultWorkers = 5
	// defaultMinAsyncWaits is the minimum capacity of the dedicated async-wait pool
	// for parked remote relay / collaboration / session-lane waits.
	defaultMinAsyncWaits = 64
	// queueTimeout is how long a request can wait in the queue before being discarded.
	queueTimeout = 60 * time.Second
	// defaultDrainTimeout is how long Service.Stop waits for in-flight QA turns
	// to finish gracefully before cancelling contexts and releasing WS leader locks.
	defaultDrainTimeout = 25 * time.Second
	// redisQueueUserTTL is the TTL for per-user queue counters in Redis.
	redisQueueUserTTL = 5 * time.Minute
	// globalGateTTL is the TTL for the global active-worker counter in Redis.
	// Acts as a safety net: if all instances crash without decrementing, the
	// counter self-heals after this duration.
	globalGateTTL = 5 * time.Minute
	// globalGateRetryInterval is how long a worker waits before retrying when the
	// global concurrency limit is reached.
	globalGateRetryInterval = 500 * time.Millisecond
)

// qaRequest represents a QA request waiting in the queue.
type qaRequest struct {
	sources             *externalSources
	ctx                 context.Context
	cancel              context.CancelFunc
	msg                 *IncomingMessage
	session             *types.Session
	agent               *types.CustomAgent
	adapter             Adapter
	channel             *IMChannel
	channelID           string
	scope               *ExecutionScope
	octoBinding         *octoExecutionBinding
	teamFollowup        *octoTeamFollowup
	productCapabilities []ProductCapability
	productUnavailable  []UnavailableProductMember
	teamNotice          string // fixed channel notice when requested collaboration is unavailable
	sessionIdleNotice   string // minimal single-line notice when idle expiry opened a fresh Octo session
	replayed            bool   // a different worker already owns the durable input

	// tenant is used to resolve provider:// URLs in outbound replies (scheme-aware).
	tenant *types.Tenant

	// userKey is "channelID:userID:chatID", used for per-user limits and /stop.
	userKey    string
	enqueuedAt time.Time
	// releaseUser owns this request's confirmed Redis reservation, or is a
	// no-op when reservation was bypassed. Assigned by Enqueue.
	releaseUser func()
}

// QueueMetrics exposes observable queue state.
type QueueMetrics struct {
	// Depth is the current number of requests waiting in the queue.
	Depth int
	// ActiveWorkers is the number of workers currently occupying a compute slot.
	ActiveWorkers int64
	// ParkedWorkers is the number of requests currently parked in the async-wait pool
	// (e.g., waiting on a 600s remote relay or session FIFO lane) without holding a compute slot.
	ParkedWorkers int64
	// TotalEnqueued is the cumulative number of requests enqueued.
	TotalEnqueued int64
	// TotalProcessed is the cumulative number of requests dequeued and executed.
	TotalProcessed int64
	// TotalRejected is the cumulative number of requests rejected (queue full / per-user limit).
	TotalRejected int64
	// TotalTimeout is the cumulative number of requests discarded due to queue timeout.
	TotalTimeout int64
}

// qaQueue is a bounded, per-user-limited request queue with separated active
// compute slots and a bounded async-wait pool. Long remote waits park their
// compute slot via types.ParkWorkerSlot(ctx) so fast QA turns are never starved.
type qaQueue struct {
	mu              sync.Mutex
	cond            *sync.Cond
	queue           []*qaRequest
	maxSize         int
	maxPerUser      int
	workers         int
	maxAsyncWaits   int
	activeCompute   int
	parkedCount     int
	resumingWaiters int
	perUser         map[string]int // userKey → queued count
	closed          bool

	// redis is the optional Redis client for global per-user counting.
	// When nil, only local per-user limits are enforced.
	redis *redis.Client

	// globalMaxWorkers is the maximum number of QA requests executing
	// concurrently across all instances. 0 means no global limit.
	// A renewable owner lease backs each slot in the shared Redis counter.
	globalMaxWorkers int

	// metrics
	activeWorkers  atomic.Int64
	parkedWorkers  atomic.Int64
	totalEnqueued  atomic.Int64
	totalProcessed atomic.Int64
	totalRejected  atomic.Int64
	totalTimeout   atomic.Int64

	// drain synchronization
	dispatchWg sync.WaitGroup
	wg         sync.WaitGroup

	// handler is called by workers to execute the QA request.
	handler func(req *qaRequest)
}

// newQAQueue creates a new bounded queue with the given compute worker count.
// globalMaxWorkers controls cross-instance concurrency (0 = no limit).
// redisClient may be nil for single-instance mode.
func newQAQueue(workers, maxSize, maxPerUser, globalMaxWorkers int, handler func(req *qaRequest), redisClient *redis.Client) *qaQueue {
	if workers <= 0 {
		workers = 1
	}
	maxWaits := max(defaultMinAsyncWaits, workers*16)
	q := &qaQueue{
		queue:            make([]*qaRequest, 0, maxSize),
		maxSize:          maxSize,
		maxPerUser:       maxPerUser,
		workers:          workers,
		maxAsyncWaits:    maxWaits,
		globalMaxWorkers: globalMaxWorkers,
		perUser:          make(map[string]int),
		redis:            redisClient,
		handler:          handler,
	}
	q.cond = sync.NewCond(&q.mu)
	return q
}

// Start launches the slot dispatcher and the metrics reporter. Call Stop to shut down.
func (q *qaQueue) Start(stopCh <-chan struct{}) {
	q.dispatchWg.Add(1)
	go func() {
		defer q.dispatchWg.Done()
		q.dispatchLoop()
	}()
	go q.metricsLoop(stopCh)
}

// Stop signals the dispatcher and parked waiters to exit after draining.
func (q *qaQueue) Stop() {
	q.mu.Lock()
	q.closed = true
	q.mu.Unlock()
	q.cond.Broadcast()
}

// StopWithTimeout closes the queue to new admissions and waits up to timeout
// for the dispatcher and all in-flight QA tasks to finish gracefully.
// Returns true if all in-flight work drained before the timeout elapsed.
func (q *qaQueue) StopWithTimeout(timeout time.Duration) bool {
	if q == nil {
		return true
	}
	q.Stop()
	done := make(chan struct{})
	go func() {
		q.dispatchWg.Wait()
		q.wg.Wait()
		close(done)
	}()
	if timeout <= 0 {
		select {
		case <-done:
			return true
		default:
			return false
		}
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-done:
		return true
	case <-timer.C:
		return false
	}
}

// cancelQueued cancels contexts of any requests still waiting in the queue.
func (q *qaQueue) cancelQueued() {
	if q == nil {
		return
	}
	q.mu.Lock()
	for _, req := range q.queue {
		if req != nil && req.cancel != nil {
			req.cancel()
		}
	}
	q.cond.Broadcast()
	q.mu.Unlock()
}

// Enqueue adds a request to the queue. Returns the queue position (0-based)
// or an error if the queue is full or per-user limit is reached.
func (q *qaQueue) Enqueue(req *qaRequest) (position int, err error) {
	// Check global per-user limit via Redis before acquiring local lock.
	releaseUser, err := q.redisCheckAndIncrUser(req.ctx, req.userKey, req.cancel)
	if err != nil {
		q.totalRejected.Add(1)
		return 0, err
	}
	req.releaseUser = releaseUser

	q.mu.Lock()
	defer q.mu.Unlock()

	if q.closed {
		req.releaseUser()
		return 0, fmt.Errorf("queue is closed")
	}

	if len(q.queue) >= q.maxSize {
		req.releaseUser()
		q.totalRejected.Add(1)
		return 0, fmt.Errorf("queue full (%d/%d)", len(q.queue), q.maxSize)
	}

	// Local per-user check: only useful when Redis is nil (single-instance mode).
	// When Redis is available, redisCheckAndIncrUser already enforces the global
	// per-user limit across all instances, making this local check redundant.
	if q.redis == nil && q.perUser[req.userKey] >= q.maxPerUser {
		q.totalRejected.Add(1)
		return 0, fmt.Errorf("per-user queue limit reached (%d/%d)", q.perUser[req.userKey], q.maxPerUser)
	}

	req.enqueuedAt = time.Now()
	q.queue = append(q.queue, req)
	if q.redis == nil {
		q.perUser[req.userKey]++
	}
	q.totalEnqueued.Add(1)
	pos := len(q.queue) - 1

	q.cond.Signal()
	return pos, nil
}

// Remove cancels and removes a queued request by userKey.
// Returns true if a request was found and removed.
func (q *qaQueue) Remove(userKey string) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.removeLocked(userKey)
}

func (q *qaQueue) removeLocked(userKey string) bool {
	return q.removeMatchingLocked(userKey, nil)
}

func (q *qaQueue) removeSession(userKey, sessionID string) bool {
	if q == nil || sessionID == "" {
		return false
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	removed := false
	for i := 0; i < len(q.queue); {
		req := q.queue[i]
		if req.userKey == userKey && req.session != nil && req.session.ID == sessionID {
			req.cancel()
			q.queue = append(q.queue[:i], q.queue[i+1:]...)
			if q.redis == nil {
				q.perUser[userKey]--
				if q.perUser[userKey] <= 0 {
					delete(q.perUser, userKey)
				}
			}
			req.releaseUser()
			removed = true
			continue
		}
		i++
	}
	return removed
}

func (q *qaQueue) removeMatchingLocked(userKey string, match *qaRequest) bool {
	for i, req := range q.queue {
		if req.userKey == userKey && (match == nil || match == req) {
			req.cancel()
			q.queue = append(q.queue[:i], q.queue[i+1:]...)
			if q.redis == nil {
				q.perUser[userKey]--
				if q.perUser[userKey] <= 0 {
					delete(q.perUser, userKey)
				}
			}
			req.releaseUser()
			return true
		}
	}
	return false
}

// Metrics returns a snapshot of the queue's observable state.
func (q *qaQueue) Metrics() QueueMetrics {
	q.mu.Lock()
	depth := len(q.queue)
	q.mu.Unlock()

	return QueueMetrics{
		Depth:          depth,
		ActiveWorkers:  q.activeWorkers.Load(),
		ParkedWorkers:  q.parkedWorkers.Load(),
		TotalEnqueued:  q.totalEnqueued.Load(),
		TotalProcessed: q.totalProcessed.Load(),
		TotalRejected:  q.totalRejected.Load(),
		TotalTimeout:   q.totalTimeout.Load(),
	}
}

func (q *qaQueue) dispatchLoop() {
	var seq int
	for {
		req := q.dequeueForSlot()
		if req == nil {
			return
		}
		workerID := seq % q.workers
		seq++
		q.wg.Add(1)
		go func(id int, r *qaRequest) {
			defer q.wg.Done()
			q.executeWithSlot(id, r)
		}(workerID, req)
	}
}

func (q *qaQueue) runWorker(id int) {
	for {
		req := q.dequeueForSlot()
		if req == nil {
			return
		}
		q.executeWithSlot(id, req)
	}
}

func (q *qaQueue) dequeueForSlot() *qaRequest {
	q.mu.Lock()
	defer q.mu.Unlock()

	for {
		if q.closed && len(q.queue) == 0 {
			return nil
		}
		// Prioritize resuming parked waiters over new queue admissions so
		// already-completed remote relays deliver promptly without starvation.
		if len(q.queue) > 0 && q.activeCompute < q.workers && (q.resumingWaiters == 0 || q.closed) {
			break
		}
		q.cond.Wait()
	}

	req := q.queue[0]
	q.queue[0] = nil
	q.queue = q.queue[1:]
	if q.redis == nil {
		q.perUser[req.userKey]--
		if q.perUser[req.userKey] <= 0 {
			delete(q.perUser, req.userKey)
		}
	}
	q.activeCompute++
	return req
}

func (q *qaQueue) releaseComputeSlot() {
	q.mu.Lock()
	q.activeCompute--
	q.cond.Broadcast()
	q.mu.Unlock()
}

type qaWorkerSlot struct {
	q           *qaQueue
	reqCtx      context.Context
	mu          sync.Mutex
	parkDepth   int
	parked      bool
	holdingSlot bool
	releaseGate func()
	onGateLoss  context.CancelFunc
}

func (s *qaWorkerSlot) park(_ context.Context) func() {
	s.mu.Lock()
	if !s.holdingSlot {
		s.mu.Unlock()
		return func() {}
	}
	s.parkDepth++
	if s.parkDepth > 1 {
		s.mu.Unlock()
		var once sync.Once
		return func() {
			once.Do(func() {
				s.mu.Lock()
				if s.parkDepth > 0 {
					s.parkDepth--
				}
				s.mu.Unlock()
			})
		}
	}

	s.q.mu.Lock()
	if s.q.parkedCount < s.q.maxAsyncWaits {
		s.q.activeCompute--
		s.q.activeWorkers.Add(-1)
		s.q.parkedCount++
		s.q.parkedWorkers.Add(1)
		s.parked = true
		s.q.cond.Broadcast()
	}
	s.q.mu.Unlock()

	var releaseGate func()
	if s.parked && s.releaseGate != nil {
		releaseGate = s.releaseGate
		s.releaseGate = nil
	}
	s.mu.Unlock()

	if releaseGate != nil {
		releaseGate()
	}

	var once sync.Once
	return func() {
		once.Do(func() {
			s.resume()
		})
	}
}

func (s *qaWorkerSlot) resume() {
	s.mu.Lock()
	if s.parkDepth > 0 {
		s.parkDepth--
	}
	if s.parkDepth > 0 || !s.parked {
		s.mu.Unlock()
		return
	}
	s.parked = false
	reqCtx := s.reqCtx
	s.mu.Unlock()

	var stopWake func() bool
	if reqCtx != nil && reqCtx.Done() != nil {
		stopWake = context.AfterFunc(reqCtx, func() {
			s.q.mu.Lock()
			s.q.cond.Broadcast()
			s.q.mu.Unlock()
		})
	}

	s.q.mu.Lock()
	s.q.parkedCount--
	s.q.parkedWorkers.Add(-1)

	if reqCtx != nil && reqCtx.Err() != nil {
		s.q.cond.Broadcast()
		s.q.mu.Unlock()
		if stopWake != nil {
			stopWake()
		}
		s.mu.Lock()
		s.holdingSlot = false
		s.mu.Unlock()
		return
	}

	s.q.resumingWaiters++
	for s.q.activeCompute >= s.q.workers && !s.q.closed && (reqCtx == nil || reqCtx.Err() == nil) {
		s.q.cond.Wait()
	}
	s.q.resumingWaiters--

	if reqCtx != nil && reqCtx.Err() != nil {
		s.q.cond.Broadcast()
		s.q.mu.Unlock()
		if stopWake != nil {
			stopWake()
		}
		s.mu.Lock()
		s.holdingSlot = false
		s.mu.Unlock()
		return
	}

	s.q.activeCompute++
	s.q.activeWorkers.Add(1)
	s.q.cond.Broadcast()
	s.q.mu.Unlock()
	if stopWake != nil {
		stopWake()
	}

	if s.q.globalMaxWorkers > 0 && s.q.redis != nil && reqCtx != nil && reqCtx.Err() == nil {
		if release, ok := s.q.acquireGlobalGate(reqCtx, s.onGateLoss); ok {
			s.mu.Lock()
			if s.holdingSlot && !s.parked {
				s.releaseGate = release
			} else {
				s.mu.Unlock()
				release()
				return
			}
			s.mu.Unlock()
		}
	}
}

func (s *qaWorkerSlot) finish() {
	s.mu.Lock()
	releaseGate := s.releaseGate
	s.releaseGate = nil
	holding := s.holdingSlot
	parked := s.parked
	s.holdingSlot = false
	s.parked = false
	s.parkDepth = 0
	s.mu.Unlock()

	if releaseGate != nil {
		releaseGate()
	}
	if !holding {
		return
	}
	s.q.mu.Lock()
	if parked {
		s.q.parkedCount--
		s.q.parkedWorkers.Add(-1)
	} else {
		s.q.activeCompute--
		s.q.activeWorkers.Add(-1)
	}
	s.q.cond.Broadcast()
	s.q.mu.Unlock()
}

func (q *qaQueue) executeWithSlot(id int, req *qaRequest) {
	// Skip requests that have been cancelled or timed out while queued.
	if req.ctx.Err() != nil {
		q.releaseComputeSlot()
		q.totalTimeout.Add(1)
		req.releaseUser()
		discardQueuedOctoRequest(req, "cancelled")
		return
	}

	waitDuration := time.Since(req.enqueuedAt)
	if waitDuration > queueTimeout {
		q.releaseComputeSlot()
		q.totalTimeout.Add(1)
		req.releaseUser()
		suppressReply := discardQueuedOctoRequest(req, "timeout")
		logger.Warnf(req.ctx, "[IM] Queue timeout: user=%s waited=%s, discarding", req.msg.UserID, waitDuration)
		if !suppressReply {
			_ = req.adapter.SendReply(req.ctx, req.msg, &ReplyMessage{
				Content: "您的消息等待超时，请重新发送。",
				IsFinal: true,
			})
		}
		req.cancel()
		return
	}

	logger.Infof(req.ctx, "[IM] Dequeued: worker=%d user=%s waited=%s depth=%d",
		id, req.msg.UserID, waitDuration, q.Metrics().Depth)

	// Acquire global concurrency slot (blocks until a slot opens or request is cancelled).
	releaseGate, proceed := q.acquireGlobalGate(req.ctx, req.cancel)
	if !proceed {
		q.releaseComputeSlot()
		q.totalTimeout.Add(1)
		req.releaseUser()
		discardQueuedOctoRequest(req, "cancelled")
		logger.Warnf(req.ctx, "[IM] Global gate wait cancelled: worker=%d user=%s", id, req.msg.UserID)
		req.cancel()
		return
	}

	if req.ctx.Err() != nil {
		releaseGate()
		q.releaseComputeSlot()
		req.releaseUser()
		return
	}

	q.activeWorkers.Add(1)
	slot := &qaWorkerSlot{
		q:           q,
		reqCtx:      req.ctx,
		holdingSlot: true,
		releaseGate: releaseGate,
		onGateLoss:  req.cancel,
	}
	req.ctx = types.WithWorkerSlotParker(req.ctx, slot.park)

	defer req.releaseUser()
	defer slot.finish()
	q.handler(req)
	q.totalProcessed.Add(1)
}

func (q *qaQueue) dequeue() *qaRequest {
	q.mu.Lock()
	defer q.mu.Unlock()

	for len(q.queue) == 0 && !q.closed {
		q.cond.Wait()
	}

	if q.closed && len(q.queue) == 0 {
		return nil
	}

	req := q.queue[0]
	q.queue[0] = nil
	q.queue = q.queue[1:]
	if q.redis == nil {
		q.perUser[req.userKey]--
		if q.perUser[req.userKey] <= 0 {
			delete(q.perUser, req.userKey)
		}
	}

	return req
}

// ── Redis global concurrency gate ────────────────────────────────────────────

// acquireGlobalGate blocks until a global concurrency slot is available.
// The returned release function decrements only a confirmed Redis acquisition;
// bypassed limits and fail-open Redis errors return a no-op release. A canceled
// request returns false and must not run.
func (q *qaQueue) acquireGlobalGate(ctx context.Context, onLoss context.CancelFunc) (release func(), ok bool) {
	if ctx.Err() != nil {
		return nil, false
	}
	if q.globalMaxWorkers <= 0 || q.redis == nil {
		return func() {}, true
	}

	for {
		release, err := reserveSlot(ctx, q.redis, RedisKeyGlobalGate, q.globalMaxWorkers, globalGateTTL, onLoss)
		if err != nil {
			if ctx.Err() != nil {
				return nil, false
			}
			// Redis error — skip global check to avoid blocking the worker.
			logger.Warnf(ctx, "[IM] Global gate Redis error (proceeding without limit): %v", err)
			return func() {}, true
		}
		if release != nil {
			return release, true
		}

		// Global limit reached — wait and retry.
		select {
		case <-ctx.Done():
			return nil, false
		case <-time.After(globalGateRetryInterval):
		}
	}
}

func (q *qaQueue) redisCheckAndIncrUser(ctx context.Context, userKey string, onLoss context.CancelFunc) (func(), error) {
	if q.redis == nil {
		return func() {}, nil
	}
	release, err := reserveSlot(ctx, q.redis, RedisKeyQueueUser+userKey, q.maxPerUser, redisQueueUserTTL, onLoss)
	if err != nil {
		return func() {}, nil
	}
	if release == nil {
		return nil, fmt.Errorf("global per-user queue limit reached (%d)", q.maxPerUser)
	}
	return release, nil
}

// ── Metrics logging ─────────────────────────────────────────────────────────

const metricsLogInterval = 30 * time.Second

// metricsLoop periodically logs queue metrics for operational visibility.
func (q *qaQueue) metricsLoop(stopCh <-chan struct{}) {
	ticker := time.NewTicker(metricsLogInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ticker.C:
			m := q.Metrics()
			// Only log when there is activity to avoid noise.
			if m.Depth > 0 || m.ActiveWorkers > 0 || m.ParkedWorkers > 0 {
				logger.Infof(context.Background(),
					"[IM] Queue metrics: depth=%d active_workers=%d parked_workers=%d enqueued=%d processed=%d rejected=%d timeout=%d",
					m.Depth, m.ActiveWorkers, m.ParkedWorkers, m.TotalEnqueued, m.TotalProcessed, m.TotalRejected, m.TotalTimeout)
			}
		case <-stopCh:
			return
		}
	}
}
