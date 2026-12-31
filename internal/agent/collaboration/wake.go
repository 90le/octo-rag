package collaboration

import (
	"context"
	"sync"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
)

// A notification never conveys an event or grants ownership. Each waiter
// rechecks durable state, including when another replica made the change.
type localWakeups struct {
	mu sync.Mutex
	// The empty owner watches the parent mailbox. Each claimed child gets a
	// fresh, private execution owner, even when a previous turn is resumed.
	scopes map[Scope]map[chan struct{}]string
}

func (w *localWakeups) listen(scope Scope, owner string) (<-chan struct{}, func()) {
	ch := make(chan struct{}, 1)
	w.mu.Lock()
	if w.scopes == nil {
		w.scopes = make(map[Scope]map[chan struct{}]string)
	}
	if w.scopes[scope] == nil {
		w.scopes[scope] = make(map[chan struct{}]string)
	}
	w.scopes[scope][ch] = owner
	w.mu.Unlock()
	return ch, func() {
		w.mu.Lock()
		defer w.mu.Unlock()
		delete(w.scopes[scope], ch)
		if len(w.scopes[scope]) == 0 {
			delete(w.scopes, scope)
		}
	}
}

// committed only runs after a successful CAS. Progress, lease renewals and
// messages addressed to children must not wake a waiting parent. Coalescing
// hints is safe because the mailbox and cancellation flags are durable.
func (w *localWakeups) committed(scope Scope, g *Group, previousEvents int) {
	w.mu.Lock()
	defer w.mu.Unlock()
	for ch, owner := range w.scopes[scope] {
		if g.Status == "active" {
			if owner == "" {
				if len(g.Events) == previousEvents {
					continue
				}
			} else if runningOwner(g, owner) {
				continue
			}
		}
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}

func runningOwner(g *Group, owner string) bool {
	for _, m := range g.Members {
		if v := current(m); v != nil && v.Owner == owner {
			return v.State == "running" && !v.CancelRequested
		}
	}
	return false
}

func (r *Runtime) wait(
	ctx context.Context, s Scope, after int64, d time.Duration,
	hasInput func(context.Context) (bool, error),
) (bool, error) {
	// Release the QA worker compute slot while waiting on multi-agent or
	// external collaboration events so long waits never starve fast QA.
	resumeSlot := types.ParkWorkerSlot(ctx)
	defer resumeSlot()
	// Subscribe before the first read to cover commits between reading and
	// sleeping. The ticker also checks user input and other replicas.
	wake, stop := r.Store.wakeups.listen(s, "")
	defer stop()
	deadline := time.NewTimer(d)
	defer deadline.Stop()
	tick := time.NewTicker(r.Poll)
	defer tick.Stop()
	var version int64
	for {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		if hasInput != nil {
			ready, err := hasInput(ctx)
			if err != nil {
				return false, err
			}
			if ready {
				return false, ErrInput
			}
		}
		_, g, err := r.Store.readChanged(ctx, s, version)
		if err != nil {
			return false, err
		}
		if g != nil {
			if !r.canAccess(g) {
				return false, ErrScope
			}
			if g.Status != "active" || localParentExpired(g, time.Now()) {
				return false, ErrClosed
			}
			for _, evt := range g.Events {
				if evt.Sequence > after {
					return true, nil
				}
			}
			version = g.Revision
		}
		select {
		case <-ctx.Done():
			return false, ctx.Err()
		case <-deadline.C:
			return false, nil
		case <-wake:
		case <-tick.C:
		}
	}
}

var (
	remoteWakeMu           sync.Mutex
	remoteWakeSubs         = make(map[string]map[chan struct{}]struct{})
	remoteWakeBroadcasters = make(map[uint64]func(key string))
	remoteWakeNextID       uint64
)

// NotifyRemoteWakeupLocal wakes only in-process Runtime waiters for key
// without invoking cross-instance broadcasters (used by Redis Pub/Sub bridges
// to avoid echo loops). Wakeups are strictly untrusted hints.
func NotifyRemoteWakeupLocal(key string) {
	if key == "" {
		return
	}
	remoteWakeMu.Lock()
	defer remoteWakeMu.Unlock()
	for ch := range remoteWakeSubs[key] {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}

// NotifyRemoteWakeup wakes any local Runtime waiting on an external/remote key
// (e.g., subareaID) without trusting payload, and broadcasts the untrusted hint
// to any registered cross-instance publishers (e.g., Redis Pub/Sub).
func NotifyRemoteWakeup(key string) {
	if key == "" {
		return
	}
	NotifyRemoteWakeupLocal(key)
	remoteWakeMu.Lock()
	var fns []func(string)
	if len(remoteWakeBroadcasters) > 0 {
		fns = make([]func(string), 0, len(remoteWakeBroadcasters))
		for _, fn := range remoteWakeBroadcasters {
			fns = append(fns, fn)
		}
	}
	remoteWakeMu.Unlock()
	for _, fn := range fns {
		fn(key)
	}
}

// RegisterRemoteWakeupBroadcaster installs a cross-instance hint publisher
// invoked by NotifyRemoteWakeup. Passing nil is a no-op. Returns an idempotent
// unregister function.
func RegisterRemoteWakeupBroadcaster(fn func(key string)) func() {
	if fn == nil {
		return func() {}
	}
	remoteWakeMu.Lock()
	remoteWakeNextID++
	id := remoteWakeNextID
	remoteWakeBroadcasters[id] = fn
	remoteWakeMu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			remoteWakeMu.Lock()
			delete(remoteWakeBroadcasters, id)
			remoteWakeMu.Unlock()
		})
	}
}

// SubscribeRemoteWakeup registers a bounded notification channel for key.
// Callers must invoke unsubscribe when finished waiting.
func SubscribeRemoteWakeup(key string) (<-chan struct{}, func()) {
	ch := make(chan struct{}, 1)
	if key == "" {
		return ch, func() {}
	}
	remoteWakeMu.Lock()
	if remoteWakeSubs[key] == nil {
		remoteWakeSubs[key] = make(map[chan struct{}]struct{})
	}
	remoteWakeSubs[key][ch] = struct{}{}
	remoteWakeMu.Unlock()
	var once sync.Once
	return ch, func() {
		once.Do(func() {
			remoteWakeMu.Lock()
			defer remoteWakeMu.Unlock()
			delete(remoteWakeSubs[key], ch)
			if len(remoteWakeSubs[key]) == 0 {
				delete(remoteWakeSubs, key)
			}
		})
	}
}
