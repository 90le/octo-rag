package collaboration

import (
	"context"
	"slices"
	"time"
)

type workerSlotKey struct{}

// workerSlot lives only for the running call. runtime.fair.mu guards the
// active permit and retry queue, never a timer, model call or transaction.
type workerSlot struct {
	runtime *Runtime
	owner   string
	held    bool
	ready   chan struct{}
	done    chan struct{}
}

// WithWorkerSlot transfers only this child's process-local scheduling permit.
// It never propagates request identity, channel authority or tool context.
func (b *Binding) WithWorkerSlot(dst, source context.Context) context.Context {
	slot, _ := source.Value(workerSlotKey{}).(*workerSlot)
	if slot == nil || b.Child == nil || slot.runtime != b.Runtime || slot.owner == "" || slot.owner != b.Child.Run.Owner || b.Scope != b.Child.Scope {
		return dst
	}
	return context.WithValue(dst, workerSlotKey{}, slot)
}

func (s *workerSlot) close() {
	r := s.runtime
	r.fair.mu.Lock()
	defer r.fair.mu.Unlock()
	close(s.done)
	s.dequeueLocked()
	if s.held {
		s.held = false
		r.running.Add(-1)
		r.resumeReadyLocked()
	}
}

func (s *workerSlot) dequeueLocked() {
	if s.ready == nil {
		return
	}
	q := &s.runtime.fair.retries
	if i := slices.Index(*q, s); i >= 0 {
		*q = slices.Delete(*q, i, i+1)
	}
	s.ready = nil
}

// Transfer a released permit directly to the oldest ready continuation.
// Fresh Tick/TickLocal reservations cannot repeatedly beat a retrying worker.
func (r *Runtime) resumeReadyLocked() {
	q := &r.fair.retries
	for len(*q) > 0 && (r.MaxRunning <= 0 || r.running.Load() < int64(r.MaxRunning)) {
		s := (*q)[0]
		(*q)[0] = nil
		*q = (*q)[1:]
		r.running.Add(1)
		s.held = true
		close(s.ready)
		s.ready = nil
	}
}

// WaitProviderRetry yields a child worker permit during an upstream cooldown,
// without creating a second claim or stopping the lease heartbeat. Callers
// must still recheck live authority after this wait. Standalone calls have
// no scheduler permit and only need a cancellable timer.
func WaitProviderRetry(ctx context.Context, delay time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	slot, _ := ctx.Value(workerSlotKey{}).(*workerSlot)
	var done <-chan struct{}
	if slot != nil {
		r := slot.runtime
		r.fair.mu.Lock()
		if !slot.held {
			r.fair.mu.Unlock()
			return ErrConflict
		}
		done = slot.done
		slot.held = false
		r.running.Add(-1)
		r.resumeReadyLocked()
		r.fair.mu.Unlock()
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-done:
		return ErrClosed
	case <-timer.C:
	}
	if slot == nil {
		return ctx.Err()
	}
	r := slot.runtime
	r.fair.mu.Lock()
	select {
	case <-done:
		r.fair.mu.Unlock()
		return ErrClosed
	default:
	}
	ready := make(chan struct{})
	slot.ready = ready
	r.fair.retries = append(r.fair.retries, slot)
	r.resumeReadyLocked()
	r.fair.mu.Unlock()
	select {
	case <-ctx.Done():
		r.fair.mu.Lock()
		slot.dequeueLocked()
		r.fair.mu.Unlock()
		return ctx.Err()
	case <-done:
		return ErrClosed
	case <-ready:
		return ctx.Err()
	}
}
