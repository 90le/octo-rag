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

// imTurnLocks supplies the single-process fallback. A reference count removes
// idle session entries while concurrent callers inspect the same semaphore.
type imTurnLocks struct {
	mu      sync.Mutex
	entries map[string]*imTurnLockEntry
}

type imTurnLockEntry struct {
	semaphore chan struct{}
	refs      int
}

func (l *imTurnLocks) withLock(ctx context.Context, key string, fn func(context.Context) error) error {
	l.mu.Lock()
	if l.entries == nil {
		l.entries = map[string]*imTurnLockEntry{}
	}
	entry := l.entries[key]
	if entry == nil {
		entry = &imTurnLockEntry{semaphore: make(chan struct{}, 1)}
		l.entries[key] = entry
	}
	entry.refs++
	l.mu.Unlock()
	defer func() {
		l.mu.Lock()
		entry.refs--
		if entry.refs == 0 {
			delete(l.entries, key)
		}
		l.mu.Unlock()
	}()
	if err := ctx.Err(); err != nil {
		return err
	}
	select {
	case entry.semaphore <- struct{}{}:
		defer func() { <-entry.semaphore }()
		if err := ctx.Err(); err != nil {
			return err
		}
		return fn(ctx)
	default:
		return redislock.ErrLockBusy
	}
}

func imTurnKey(session *types.Session) string {
	return fmt.Sprintf("weknora:im:sandbox-turn:%d:%s", session.TenantID, session.ID)
}

// Serializing sandbox-capable turns prevents two messages in one session from
// collecting each other's files. A concurrent request for the same session is
// rejected promptly, so it cannot occupy a worker or overwrite the active
// request's /stop entry. A lost Redis lease cancels the current turn.
func (s *Service) withIMSessionTurnLock(
	ctx context.Context, session *types.Session, fn func(context.Context) error,
) error {
	key := imTurnKey(session)
	guarded := func(locked context.Context) error {
		if _, blocked := s.quarantinedTurns.Load(key); blocked {
			return redislock.ErrLockBusy
		}
		if s.redis != nil {
			blocked, err := s.redis.Exists(locked, key+":drain").Result()
			if err != nil {
				return err
			}
			if blocked != 0 {
				return redislock.ErrLockBusy
			}
		}
		return fn(locked)
	}
	if s.redis == nil {
		return s.localTurnLocks.withLock(ctx, key, guarded)
	}
	return redislock.TryWithRenewableLock(ctx, s.redis, key, 30*time.Second, 10*time.Second, guarded)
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
// cleanup. Only the request runs on the shared worker. The private channels
// transfer ownership after all delivery, progress and inflight defers run.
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
		err := s.withIMSessionTurnLock(ctx, session, func(locked context.Context) error {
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
