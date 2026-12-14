package background

import (
	"context"
	"errors"
	"sync"

	"github.com/Tencent/WeKnora/internal/types/interfaces"
)

// Listeners is the ordered set of session lifecycle listeners. Feature
// listeners run in registration order; on delete the shared activity
// registry and inbox are cleared after all of them have run.
type Listeners struct {
	registry interfaces.ActivityRegistry
	inbox    interfaces.NoticeInbox
	logf     func(ctx context.Context, format string, args ...any)

	mu        sync.RWMutex
	listeners []interfaces.SessionLifecycleListener
}

// NewListeners returns an empty listener set. A nil logf discards warnings.
func NewListeners(
	registry interfaces.ActivityRegistry,
	inbox interfaces.NoticeInbox,
	logf func(ctx context.Context, format string, args ...any),
) *Listeners {
	if logf == nil {
		logf = func(context.Context, string, ...any) {}
	}
	return &Listeners{registry: registry, inbox: inbox, logf: logf}
}

// Register appends a listener.
func (l *Listeners) Register(listener interfaces.SessionLifecycleListener) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.listeners = append(l.listeners, listener)
}

func (l *Listeners) snapshot() []interfaces.SessionLifecycleListener {
	l.mu.RLock()
	defer l.mu.RUnlock()
	return append([]interfaces.SessionLifecycleListener(nil), l.listeners...)
}

// invoke isolates extension failures. A panic is a failed stop, never a signal
// to clear work. Neither panic values nor arbitrary provider errors are logged.
func (l *Listeners) invoke(
	ctx context.Context, s interfaces.SessionRef, phase string,
	listener interfaces.SessionLifecycleListener, call func() error,
) (err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			err = errors.New("background: lifecycle listener panicked")
			l.logf(ctx, "[Background] %s panic tenant=%d session=%q listener=%T panic_type=%T",
				phase, s.TenantID, s.SessionID, listener, recovered)
		} else if err != nil {
			l.logf(ctx, "[Background] %s failed tenant=%d session=%q listener=%T error_type=%T",
				phase, s.TenantID, s.SessionID, listener, err)
		}
	}()
	return call()
}

// NotifyStop calls OnStop on every listener. Errors are logged, never returned.
func (l *Listeners) NotifyStop(ctx context.Context, s interfaces.SessionRef) {
	for _, listener := range l.snapshot() {
		_ = l.invoke(ctx, s, "OnStop", listener, func() error { return listener.OnStop(ctx, s) })
	}
}

// NotifyDelete is the one-step API for callers without a repository transaction.
func (l *Listeners) NotifyDelete(ctx context.Context, s interfaces.SessionRef) error {
	if err := l.PrepareDelete(ctx, s); err != nil {
		return err
	}
	l.CommitDelete(ctx, s)
	return nil
}

// PrepareDelete stops producers while leaving activity and pending notices
// intact until the caller knows whether deletion was committed.
func (l *Listeners) PrepareDelete(ctx context.Context, s interfaces.SessionRef) error {
	var failures []error
	for _, listener := range l.snapshot() {
		if err := l.invoke(ctx, s, "OnDelete", listener, func() error { return listener.OnDelete(ctx, s) }); err != nil {
			failures = append(failures, err)
		}
	}
	return errors.Join(failures...)
}

// CommitDelete clears shared state only for a confirmed deleted session.
// A cleanup failure cannot undo the repository commit; leases and notices expire.
func (l *Listeners) CommitDelete(ctx context.Context, s interfaces.SessionRef) {
	if l.registry != nil {
		items, err := l.registry.List(ctx, s)
		if err != nil {
			l.logf(ctx, "[Background] list activity on delete failed tenant=%d session=%q error_type=%T", s.TenantID, s.SessionID, err)
		}
		for _, it := range items {
			if err := l.registry.Remove(ctx, s, it.ID); err != nil {
				l.logf(ctx, "[Background] remove activity on delete failed tenant=%d session=%q id=%q error_type=%T",
					s.TenantID, s.SessionID, it.ID, err)
			}
		}
	}
	if l.inbox != nil {
		if err := l.inbox.Clear(ctx, s); err != nil {
			l.logf(ctx, "[Background] clear inbox on delete failed tenant=%d session=%q error_type=%T", s.TenantID, s.SessionID, err)
		}
	}
}

// NotifyDeleteAborted reopens submission gates when a listener or the session
// repository rejected deletion. Already stopped jobs remain stopped.
func (l *Listeners) NotifyDeleteAborted(ctx context.Context, s interfaces.SessionRef) {
	for _, listener := range l.snapshot() {
		if rollback, ok := listener.(interface {
			OnDeleteAborted(context.Context, interfaces.SessionRef) error
		}); ok {
			_ = l.invoke(ctx, s, "OnDeleteAborted", listener, func() error {
				return rollback.OnDeleteAborted(ctx, s)
			})
		}
	}
}
