package im

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/Tencent/WeKnora/internal/common/redislock"
	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/types"
)

const (
	// maxSessionLanePending bounds how many follow-up turns may wait in a
	// single session's FIFO lane before overflow rejects with ErrLockBusy.
	maxSessionLanePending = 8
	// sessionLaneRemoteRetryInterval bounds fallback polling when another
	// replica holds the distributed session lock without Pub/Sub delivery.
	sessionLaneRemoteRetryInterval = 150 * time.Millisecond
)

// imTurnLocks serializes same-session turns in strict FIFO order while
// remaining non-blocking for callers of try-lock withLock. A reference count
// removes idle session entries once no holder or waiter remains.
type imTurnLocks struct {
	mu      sync.Mutex
	entries map[string]*imTurnLockEntry
}

type imTurnLockEntry struct {
	held    bool
	waiters []*imTurnLaneWaiter
	refs    int
}

type imTurnLaneWaiter struct {
	ready   chan struct{}
	aborted bool
	granted bool
	cancel  context.CancelFunc
}

func (l *imTurnLocks) getOrCreateLocked(key string) *imTurnLockEntry {
	if l.entries == nil {
		l.entries = map[string]*imTurnLockEntry{}
	}
	entry := l.entries[key]
	if entry == nil {
		entry = &imTurnLockEntry{}
		l.entries[key] = entry
	}
	return entry
}

func (l *imTurnLocks) cleanupLocked(key string, entry *imTurnLockEntry) {
	if entry.refs <= 0 && !entry.held && len(entry.waiters) == 0 {
		delete(l.entries, key)
	}
}

// releaseHolderLocked passes ownership to the oldest queued waiter (FIFO) or
// marks the entry idle. Returns the updated pending count.
func (l *imTurnLocks) releaseHolderLocked(key string, entry *imTurnLockEntry) int {
	for len(entry.waiters) > 0 {
		next := entry.waiters[0]
		entry.waiters[0] = nil
		entry.waiters = entry.waiters[1:]
		if next.aborted {
			continue
		}
		next.granted = true
		close(next.ready)
		return len(entry.waiters)
	}
	entry.held = false
	l.cleanupLocked(key, entry)
	return 0
}

func (l *imTurnLocks) pendingCount(key string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	if entry := l.entries[key]; entry != nil {
		return len(entry.waiters)
	}
	return 0
}

// isBusy reports whether key currently has an active holder or queued waiters.
func (l *imTurnLocks) isBusy(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	entry := l.entries[key]
	return entry != nil && (entry.held || len(entry.waiters) > 0)
}

// abortWaiters wakes every queued waiter for key with aborted=true so they fail
// closed immediately (e.g. when sandbox seal fails and quarantines the session).
func (l *imTurnLocks) abortWaiters(key string) int {
	l.mu.Lock()
	entry := l.entries[key]
	if entry == nil || len(entry.waiters) == 0 {
		l.mu.Unlock()
		return 0
	}
	waiters := entry.waiters
	entry.waiters = nil
	for _, w := range waiters {
		w.aborted = true
		close(w.ready)
	}
	l.cleanupLocked(key, entry)
	l.mu.Unlock()
	return len(waiters)
}

// cancelWaiters cancels contexts of queued waiters in a cleared session.
func (l *imTurnLocks) cancelWaiters(key string) bool {
	l.mu.Lock()
	entry := l.entries[key]
	if entry == nil || len(entry.waiters) == 0 {
		l.mu.Unlock()
		return false
	}
	cancels := make([]context.CancelFunc, 0, len(entry.waiters))
	for _, w := range entry.waiters {
		if w.cancel != nil {
			cancels = append(cancels, w.cancel)
		}
	}
	l.mu.Unlock()
	for _, fn := range cancels {
		fn()
	}
	return len(cancels) > 0
}

func (l *imTurnLocks) withLock(ctx context.Context, key string, fn func(context.Context) error) error {
	l.mu.Lock()
	entry := l.getOrCreateLocked(key)
	if err := ctx.Err(); err != nil {
		l.cleanupLocked(key, entry)
		l.mu.Unlock()
		return err
	}
	if entry.held || len(entry.waiters) > 0 {
		l.cleanupLocked(key, entry)
		l.mu.Unlock()
		return redislock.ErrLockBusy
	}
	entry.held = true
	entry.refs++
	l.mu.Unlock()
	defer func() {
		l.mu.Lock()
		entry.refs--
		l.releaseHolderLocked(key, entry)
		l.mu.Unlock()
	}()
	return fn(ctx)
}

// acquireLane acquires the per-session FIFO lane. When another healthy turn is
// active on the same session, the caller queues in FIFO order and parks its QA
// worker slot so unrelated sessions are never starved. Quarantined sessions or
// a saturated lane fail closed immediately with redislock.ErrLockBusy.
func (l *imTurnLocks) acquireLane(
	ctx context.Context,
	key string,
	onPending func(int),
	isQuarantined func(context.Context) (bool, error),
) (func(), error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if isQuarantined != nil {
		blocked, err := isQuarantined(ctx)
		if err != nil {
			return nil, err
		}
		if blocked {
			return nil, redislock.ErrLockBusy
		}
	}

	waitCtx, cancelWait := context.WithCancel(ctx)
	l.mu.Lock()
	entry := l.getOrCreateLocked(key)
	if !entry.held && len(entry.waiters) == 0 {
		entry.held = true
		entry.refs++
		l.mu.Unlock()
		cancelWait()
		return l.makeReleaser(key, entry, onPending), nil
	}
	if len(entry.waiters) >= maxSessionLanePending {
		l.cleanupLocked(key, entry)
		l.mu.Unlock()
		cancelWait()
		return nil, redislock.ErrLockBusy
	}
	w := &imTurnLaneWaiter{
		ready:  make(chan struct{}),
		cancel: cancelWait,
	}
	entry.waiters = append(entry.waiters, w)
	entry.refs++
	pending := len(entry.waiters)
	l.mu.Unlock()

	if onPending != nil {
		onPending(pending)
	}

	// Park the QA worker compute slot while waiting in the per-session lane.
	resumeWorker := types.ParkWorkerSlot(waitCtx)
	var waitErr error
	select {
	case <-w.ready:
		l.mu.Lock()
		aborted := w.aborted
		granted := w.granted
		remaining := len(entry.waiters)
		if aborted {
			entry.refs--
			l.cleanupLocked(key, entry)
		}
		l.mu.Unlock()
		if onPending != nil {
			onPending(remaining)
		}
		if aborted || !granted {
			resumeWorker()
			cancelWait()
			return nil, redislock.ErrLockBusy
		}
	case <-waitCtx.Done():
		waitErr = waitCtx.Err()
		var grantedWhileCancelling bool
		l.mu.Lock()
		idx := -1
		for i, candidate := range entry.waiters {
			if candidate == w {
				idx = i
				break
			}
		}
		if idx >= 0 {
			entry.waiters = append(entry.waiters[:idx], entry.waiters[idx+1:]...)
			entry.refs--
			remaining := len(entry.waiters)
			l.cleanupLocked(key, entry)
			l.mu.Unlock()
			if onPending != nil {
				onPending(remaining)
			}
		} else {
			grantedWhileCancelling = w.granted && !w.aborted
			entry.refs--
			if grantedWhileCancelling {
				remaining := l.releaseHolderLocked(key, entry)
				l.mu.Unlock()
				if onPending != nil {
					onPending(remaining)
				}
			} else {
				l.cleanupLocked(key, entry)
				l.mu.Unlock()
			}
		}
		resumeWorker()
		cancelWait()
		if waitErr == nil {
			waitErr = context.Canceled
		}
		return nil, waitErr
	}

	resumeWorker()
	cancelWait()

	release := l.makeReleaser(key, entry, onPending)
	if err := ctx.Err(); err != nil {
		release()
		return nil, err
	}
	if isQuarantined != nil {
		blocked, err := isQuarantined(ctx)
		if err != nil {
			release()
			return nil, err
		}
		if blocked {
			release()
			return nil, redislock.ErrLockBusy
		}
	}
	return release, nil
}

func (l *imTurnLocks) makeReleaser(key string, entry *imTurnLockEntry, onPending func(int)) func() {
	var once sync.Once
	return func() {
		once.Do(func() {
			l.mu.Lock()
			entry.refs--
			remaining := l.releaseHolderLocked(key, entry)
			l.mu.Unlock()
			if onPending != nil {
				onPending(remaining)
			}
		})
	}
}

func imTurnKey(session *types.Session) string {
	return fmt.Sprintf("weknora:im:sandbox-turn:%d:%s", session.TenantID, session.ID)
}

func (s *Service) isSessionQuarantined(ctx context.Context, key string) (bool, error) {
	if _, blocked := s.quarantinedTurns.Load(key); blocked {
		return true, nil
	}
	if s.redis != nil {
		blocked, err := s.redis.Exists(ctx, key+":drain").Result()
		if err != nil {
			return false, err
		}
		if blocked != 0 {
			return true, nil
		}
	}
	return false, nil
}

func (s *Service) registerSessionProgress(session *types.Session, card ProcessingProgress) func() {
	if s == nil || session == nil || card == nil {
		return nil
	}
	queueCard, ok := card.(SessionQueueProgress)
	if !ok {
		return nil
	}
	key := imTurnKey(session)
	s.sessionProgressMu.Lock()
	if s.sessionProgress == nil {
		s.sessionProgress = make(map[string]SessionQueueProgress)
	}
	s.sessionProgress[key] = queueCard
	s.sessionProgressMu.Unlock()

	if pending := s.localTurnLocks.pendingCount(key); pending > 0 {
		queueCard.ReportSessionPending(pending)
	}

	var once sync.Once
	return func() {
		once.Do(func() {
			s.sessionProgressMu.Lock()
			if s.sessionProgress[key] == queueCard {
				delete(s.sessionProgress, key)
			}
			s.sessionProgressMu.Unlock()
			queueCard.ReportSessionPending(0)
		})
	}
}

func (s *Service) notifySessionPending(key string, count int) {
	if s == nil || key == "" {
		return
	}
	s.sessionProgressMu.RLock()
	card := s.sessionProgress[key]
	s.sessionProgressMu.RUnlock()
	if card != nil {
		card.ReportSessionPending(count)
	}
}

func (s *Service) publishSessionTurnRelease(key string) {
	if s == nil || s.redis == nil || key == "" || s.stopped.Load() {
		return
	}
	pubCtx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	_ = s.redis.Publish(pubCtx, RedisChannelTurnReleasePrefix+key, "1").Err()
}

// withIMSessionTurnLock is the non-blocking try-lock primitive used when the
// caller requires an immediate ErrLockBusy on any contention or quarantine.
func (s *Service) withIMSessionTurnLock(
	ctx context.Context, session *types.Session, fn func(context.Context) error,
) error {
	key := imTurnKey(session)
	guarded := func(locked context.Context) error {
		blocked, err := s.isSessionQuarantined(locked, key)
		if err != nil {
			return err
		}
		if blocked {
			return redislock.ErrLockBusy
		}
		return fn(locked)
	}
	if s.redis == nil {
		return s.localTurnLocks.withLock(ctx, key, guarded)
	}
	return redislock.TryWithRenewableLock(ctx, s.redis, key, 30*time.Second, 10*time.Second, guarded)
}

// withIMSessionTurnLane serializes same-session turns in strict FIFO order
// instead of immediately rejecting concurrent healthy turns with ErrLockBusy.
// Quarantined sessions (failed SealIMSandboxTurn) still fail closed immediately.
func (s *Service) withIMSessionTurnLane(
	ctx context.Context, session *types.Session, fn func(context.Context) error,
) error {
	key := imTurnKey(session)
	onPending := func(count int) {
		s.notifySessionPending(key, count)
	}
	releaseLane, err := s.localTurnLocks.acquireLane(ctx, key, onPending, func(checkCtx context.Context) (bool, error) {
		return s.isSessionQuarantined(checkCtx, key)
	})
	if err != nil {
		return err
	}
	defer releaseLane()

	guarded := func(locked context.Context) error {
		blocked, qErr := s.isSessionQuarantined(locked, key)
		if qErr != nil {
			return qErr
		}
		if blocked {
			return redislock.ErrLockBusy
		}
		return fn(locked)
	}
	if s.redis == nil {
		return guarded(ctx)
	}

	defer s.publishSessionTurnRelease(key)

	// Fast path: acquire distributed lock immediately if free.
	err = redislock.TryWithRenewableLock(ctx, s.redis, key, 30*time.Second, 10*time.Second, guarded)
	if !errors.Is(err, redislock.ErrLockBusy) {
		return err
	}
	// If another replica holds the lock (not a quarantine marker), park our QA
	// worker slot and wait for release via Redis Pub/Sub + short fallback poll.
	blocked, qErr := s.isSessionQuarantined(ctx, key)
	if qErr != nil {
		return qErr
	}
	if blocked {
		return redislock.ErrLockBusy
	}

	resumeWorker := types.ParkWorkerSlot(ctx)
	pubsub := s.redis.Subscribe(ctx, RedisChannelTurnReleasePrefix+key)
	msgCh := pubsub.Channel()
	ticker := time.NewTicker(sessionLaneRemoteRetryInterval)
	var closeWaitOnce sync.Once
	closeWait := func() {
		closeWaitOnce.Do(func() {
			ticker.Stop()
			_ = pubsub.Close()
		})
	}
	defer func() {
		closeWait()
		resumeWorker()
	}()

	// Close the wait subscription & ticker immediately once lock acquisition
	// succeeds so they are never leaked across the full turn duration (up to 600s).
	guardedAcquired := func(locked context.Context) error {
		closeWait()
		return guarded(locked)
	}

	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case _, ok := <-msgCh:
			if !ok {
				msgCh = nil
				continue
			}
		case <-ticker.C:
		}
		blocked, qErr := s.isSessionQuarantined(ctx, key)
		if qErr != nil {
			return qErr
		}
		if blocked {
			return redislock.ErrLockBusy
		}
		resumeWorker()
		err = redislock.TryWithRenewableLock(ctx, s.redis, key, 30*time.Second, 10*time.Second, guardedAcquired)
		if !errors.Is(err, redislock.ErrLockBusy) {
			return err
		}
		// Still held by another replica; park again before next wait.
		resumeWorker = types.ParkWorkerSlot(ctx)
	}
}

// Bound outstanding lock owners even if a whole Docker host is down.
// Saturation rejects new sandbox turns without queuing unrelated requests.
const maxIMTurnOwners = 128

var errIMTurnNotStarted = errors.New("im turn did not start")

// withIMTurnQuiescence reports whether the admitted turn reached a confirmed
// quiescent state. A sandbox turn reports only after SealAndStop confirms every
// affected container stopped; a turn without a sandbox reports lock release.
func withIMTurnQuiescence(ctx context.Context, notify func(error)) context.Context {
	if ctx == nil || notify == nil {
		return ctx
	}
	return withIMTurnState(ctx, func(s *imTurnState) {
		s.turnQuiescence = notify
	})
}

// runLockedIMTurn keeps the original renewable lock callback alive throughout
// cleanup. Same-session concurrent turns queue in strict FIFO order and park
// their QA worker slot while waiting, while quarantined sessions fail closed.
func (s *Service) runLockedIMTurn(ctx context.Context, session *types.Session, run func(context.Context, *context.Context)) (err error) {
	var notifyOnce sync.Once
	notify := func(err error) {
		notifyOnce.Do(func() {
			if st := imTurnStateFromContext(ctx); st != nil && st.turnQuiescence != nil {
				st.turnQuiescence(err)
			}
		})
	}
	launched := false
	defer func() {
		if r := recover(); r != nil {
			notify(fmt.Errorf("im turn panic: %v", r))
			panic(r)
		}
		if !launched {
			notify(fmt.Errorf("%w: %v", errIMTurnNotStarted, err))
		}
	}()
	if s.sandboxDrains.Add(1) > maxIMTurnOwners {
		s.sandboxDrains.Add(-1)
		return redislock.ErrLockBusy
	}
	ready := make(chan context.Context)
	drain := make(chan context.Context)
	done := make(chan error, 1)
	key := imTurnKey(session)
	launched = true
	go func() {
		defer s.sandboxDrains.Add(-1)
		acquired := false
		err := s.withIMSessionTurnLane(ctx, session, func(locked context.Context) error {
			acquired = true
			ready <- locked
			turn := <-drain
			if turn == nil {
				return nil
			}
			err := s.waitForIMSandboxQuiescence(turn, key)
			notify(err)
			return err
		})
		if acquired {
			notify(err)
		} else {
			notify(fmt.Errorf("%w: %v", errIMTurnNotStarted, err))
		}
		if err != nil && !errors.Is(err, context.Canceled) && !errors.Is(err, redislock.ErrLockBusy) {
			logger.Warnf(ctx, "[IM] session turn lock or cleanup failed: %v", err)
		}
		done <- err
	}()
	select {
	case err := <-done:
		return err
	case locked := <-ready:
		var turn context.Context
		var drainTurn context.Context
		func() {
			defer func() {
				// Even when the callback intentionally leaves *turn nil (or
				// strips the grant before returning), retain the original
				// barrier so lock release still quiesces and stops any
				// container started during preparation.
				drainTurn = preferredIMSandboxTurn(turn, locked)
				drain <- drainTurn
			}()
			run(locked, &turn)
		}()
		if drainTurn == nil {
			return <-done
		}
	}
	// Fast successful drains normally finish before the next queued turn.
	// Never tie the worker to a blocked operation or Docker retry loop.
	select {
	case err := <-done:
		return err
	case <-time.After(50 * time.Millisecond):
		return nil
	}
}

// A failed seal keeps the renewable lock and adds a durable quarantine.
// On shutdown a marker continues to exclude the session across lease expiry.
// A later owner must never clear another owner's marker.
func (s *Service) waitForIMSandboxQuiescence(ctx context.Context, key string) error {
	base := context.WithoutCancel(ctx)
	var token string
	marked := false
	delay := time.Second
	for attempt := 1; ; attempt++ {
		cleanup, cancel := context.WithTimeout(base, 15*time.Second)
		err := types.SealIMSandboxTurn(cleanup)
		cancel()
		if err == nil {
			if token != "" {
				err = s.clearIMDrainMarker(base, key, token)
			}
			if err == nil {
				s.quarantinedTurns.Delete(key)
				return nil
			}
		}
		s.quarantinedTurns.Store(key, true)
		s.sealActiveSteer(key)
		// Fail-closed: immediately abort any follow-up turns waiting in this
		// session's FIFO lane so they never wait behind an unconfirmed seal.
		if aborted := s.localTurnLocks.abortWaiters(key); aborted > 0 {
			s.notifySessionPending(key, 0)
		}
		stopCh := s.stopCh
		if s.redis != nil && !marked {
			var markErr error
			if token == "" {
				token, markErr = redislock.NewToken()
			}
			if markErr == nil {
				mark, cancelMark := context.WithTimeout(base, 5*time.Second)
				marked, markErr = s.redis.SetNX(mark, key+":drain", token, 0).Result()
				if !marked && markErr == nil {
					// A reply can be lost after SET NX succeeds.
					var current string
					current, markErr = s.redis.Get(mark, key+":drain").Result()
					marked = markErr == nil && current == token
				}
				cancelMark()
			}
			if !marked {
				// Shutdown is not permission to release an unconfirmed turn.
				// Keep renewing until either seal or quarantine succeeds.
				stopCh = nil
				logger.Errorf(base, "[IM] sandbox quarantine not confirmed; retaining original lease: %v", markErr)
			}
		}
		logger.Warnf(base, "[IM] sandbox cleanup unconfirmed; retaining turn lock, attempt=%d retry=%s: %v", attempt, delay, err)
		select {
		case <-stopCh:
			return fmt.Errorf("sandbox quarantined during shutdown: %w", err)
		case <-time.After(delay):
			delay = min(2*delay, time.Minute)
		}
	}
}

func (s *Service) clearIMDrainMarker(ctx context.Context, key, token string) error {
	release, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	cleared, err := redislock.Release(release, s.redis, key+":drain", token)
	if cleared || err != nil {
		return err
	}
	// The release reply may have been lost, or the initial SET never
	// committed. Both are safe after a successful seal if the key is absent.
	n, err := s.redis.Exists(release, key+":drain").Result()
	if err != nil {
		return err
	}
	if n != 0 {
		return redislock.ErrLockOwnershipLost
	}
	return nil
}

func preferredIMSandboxTurn(turn, locked context.Context) context.Context {
	if turn != nil {
		if grant, ok := types.IMSandboxGrantFromContext(turn); ok && grant.TurnBarrier != nil {
			return turn
		}
	}
	if locked != nil {
		if grant, ok := types.IMSandboxGrantFromContext(locked); ok && grant.TurnBarrier != nil {
			return locked
		}
	}
	return nil
}
