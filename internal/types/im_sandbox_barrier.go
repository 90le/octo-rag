package types

import (
	"context"
	"errors"
	"fmt"
	"sync"
)

// IMSandboxTurnBarrier is shared by all contexts in one admitted IM turn.
// Sealing denies new sandbox operations, waits for in-flight operations, then
// confirms every affected container is stopped. It is not a distributed lock:
// the lock owner must retain or quarantine its lease until SealAndStop succeeds.
type IMSandboxTurnBarrier struct {
	mu              sync.Mutex
	closeMu         sync.Mutex
	waitMu          sync.Mutex
	projectWaitMu   sync.Mutex
	sealed          bool
	projectSealed   bool
	projectQuiesced bool
	active          int
	idle            chan struct{}
	stops           map[string]func(context.Context) error
}

// NewIMSandboxTurnBarrier creates a barrier for an admitted IM turn.
func NewIMSandboxTurnBarrier() *IMSandboxTurnBarrier {
	idle := make(chan struct{})
	close(idle)
	return &IMSandboxTurnBarrier{idle: idle, stops: make(map[string]func(context.Context) error)}
}

// Begin returns a per-operation tracker and idempotent completion callback.
func (b *IMSandboxTurnBarrier) Begin() (func(string, func(context.Context) error), func(), error) {
	return b.begin()
}

// BeginProjectWrite returns a tracker for one controlled project write. Once
// project quiescence starts, no new project or general sandbox operation may
// begin until SealAndStop completes.
func (b *IMSandboxTurnBarrier) BeginProjectWrite() (func(string, func(context.Context) error), func(), error) {
	return b.begin()
}

// BeginProjectRead is available only after project writes are quiesced. It
// permits the final bounded manifest/file read before SealAndStop while
// keeping every mutation closed.
func (b *IMSandboxTurnBarrier) BeginProjectRead() (func(string, func(context.Context) error), func(), error) {
	if b == nil {
		return nil, nil, errors.New("IM sandbox turn barrier unavailable")
	}
	b.mu.Lock()
	if b.sealed {
		b.mu.Unlock()
		return nil, nil, errors.New("IM sandbox turn is closing")
	}
	if !b.projectQuiesced {
		b.mu.Unlock()
		return nil, nil, errors.New("IM project writes are not quiescent")
	}
	if b.active == 0 {
		b.idle = make(chan struct{})
	}
	b.active++
	b.mu.Unlock()
	var once sync.Once
	track := func(id string, stop func(context.Context) error) {
		if id == "" || stop == nil {
			return
		}
		b.mu.Lock()
		b.stops[id] = stop
		b.mu.Unlock()
	}
	done := func() {
		once.Do(func() {
			b.mu.Lock()
			b.active--
			if b.active == 0 {
				close(b.idle)
			}
			b.mu.Unlock()
		})
	}
	return track, done, nil
}

func (b *IMSandboxTurnBarrier) begin() (func(string, func(context.Context) error), func(), error) {
	if b == nil {
		return nil, nil, errors.New("IM sandbox turn barrier unavailable")
	}
	b.mu.Lock()
	if b.sealed || b.projectSealed {
		b.mu.Unlock()
		return nil, nil, errors.New("IM sandbox turn is closing")
	}
	if b.active == 0 {
		b.idle = make(chan struct{})
	}
	b.active++
	b.mu.Unlock()
	var once sync.Once
	track := func(id string, stop func(context.Context) error) {
		if id == "" || stop == nil {
			return
		}
		b.mu.Lock()
		b.stops[id] = stop
		b.mu.Unlock()
	}
	done := func() {
		once.Do(func() {
			b.mu.Lock()
			b.active--
			if b.active == 0 {
				close(b.idle)
			}
			b.mu.Unlock()
		})
	}
	return track, done, nil
}

// SealProjectWrites closes all new sandbox operations, waits until every
// in-flight operation is quiescent, and leaves only bounded project reads
// available for final verification and commit.
func (b *IMSandboxTurnBarrier) SealProjectWrites(ctx context.Context) error {
	return b.sealProjectWrites(ctx)
}

func (b *IMSandboxTurnBarrier) sealProjectWrites(ctx context.Context) error {
	if b == nil {
		return errors.New("IM sandbox turn barrier unavailable")
	}
	b.projectWaitMu.Lock()
	defer b.projectWaitMu.Unlock()
	b.mu.Lock()
	if b.projectQuiesced {
		b.mu.Unlock()
		return nil
	}
	b.projectSealed = true
	idle := b.idle
	b.mu.Unlock()
	select {
	case <-idle:
	case <-ctx.Done():
		return ctx.Err()
	}
	b.mu.Lock()
	if b.active == 0 {
		b.projectQuiesced = true
	}
	b.mu.Unlock()
	return nil
}

// SealProject performs the two-phase turn close: it first closes writes and
// waits for in-flight operations, then runs the bounded read/verify/commit
// callback while mutations stay closed, and finally seals and stops every
// tracked container. If quiescence fails, neither callback nor stop runs.
func (b *IMSandboxTurnBarrier) SealProject(ctx context.Context, commit func(context.Context) error) error {
	if b == nil {
		return errors.New("IM sandbox turn barrier unavailable")
	}
	b.closeMu.Lock()
	defer b.closeMu.Unlock()
	if err := b.sealProjectWrites(ctx); err != nil {
		return err
	}
	var commitErr error
	if commit != nil {
		commitErr = commit(ctx)
	}
	return errors.Join(commitErr, b.sealAndStop(ctx))
}

// SealAndStop must complete successfully before a session lock is released.
// On cancellation, uncertain status or stop failure the barrier remains sealed
// and the caller must retain/quarantine the session and retry reconciliation.
func (b *IMSandboxTurnBarrier) SealAndStop(ctx context.Context) error {
	if b == nil {
		return errors.New("IM sandbox turn barrier unavailable")
	}
	b.closeMu.Lock()
	defer b.closeMu.Unlock()
	return b.sealAndStop(ctx)
}

func (b *IMSandboxTurnBarrier) sealAndStop(ctx context.Context) error {
	b.waitMu.Lock()
	defer b.waitMu.Unlock()
	b.mu.Lock()
	b.sealed = true
	b.projectSealed = true
	idle := b.idle
	b.mu.Unlock()
	select {
	case <-idle:
	case <-ctx.Done():
		return ctx.Err()
	}
	b.mu.Lock()
	stops := make(map[string]func(context.Context) error, len(b.stops))
	for id, fn := range b.stops {
		stops[id] = fn
	}
	b.mu.Unlock()
	for id, stop := range stops {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := stop(ctx); err != nil {
			return fmt.Errorf("IM sandbox container stop unconfirmed: %w", err)
		}
		b.mu.Lock()
		delete(b.stops, id)
		b.mu.Unlock()
	}
	return nil
}

// SealIMSandboxTurn is read-only with respect to the DB pin and session files.
// It may stop containers, and must use a live cleanup context carrying the grant.
func SealIMSandboxTurn(ctx context.Context) error {
	grant, ok := IMSandboxGrantFromContext(ctx)
	if !ok || grant.TurnBarrier == nil {
		return nil
	}
	return grant.TurnBarrier.SealAndStop(ctx)
}
