package types

import (
	"context"
	"errors"
	"fmt"
	"sync"
)

var (
	// ErrIMSandboxProjectUnbound means no project container identity was
	// captured before the final read phase.
	ErrIMSandboxProjectUnbound = errors.New("IM project sandbox is not bound")
	// ErrIMSandboxProjectBinding means a project operation attempted to switch
	// containers after the turn already bound one.
	ErrIMSandboxProjectBinding = errors.New("IM project sandbox binding changed")
	// ErrIMSandboxProjectClosed means SealAndStop closed the turn before its
	// single project commit callback was admitted.
	ErrIMSandboxProjectClosed = errors.New("IM project commit is already closed")
)

// IMSandboxTurnBarrier is shared by all contexts in one admitted IM turn.
// Sealing denies new sandbox operations, waits for in-flight operations, then
// confirms every affected container is stopped. It is not a distributed lock:
// the lock owner must retain or quarantine its lease until SealAndStop succeeds.
type IMSandboxTurnBarrier struct {
	mu               sync.Mutex
	closeMu          sync.Mutex
	waitMu           sync.Mutex
	projectWaitMu    sync.Mutex
	workerStop       context.Context
	cancelWorkers    context.CancelFunc
	sealed           bool
	projectSealed    bool
	projectQuiesced  bool
	projectFrozen    bool
	projectSandbox   string
	projectVerify    func(context.Context) error
	leaseFence       func(context.Context) error
	projectCommitRan bool
	projectCommitErr error
	projectTurn      bool
	projectHydration bool
	projectStarted   bool
	projectStartUsed bool
	projectStarting  bool
	active           int
	idle             chan struct{}
	stops            map[string]func(context.Context) error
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

// ClaimProjectTurn gives the main turn exclusive publication rights for
// this barrier's lifetime, including after abort. Standalone writers take
// an active ticket before checking ownership, so neither can overtake the other.
func (b *IMSandboxTurnBarrier) ClaimProjectTurn() error {
	return b.claimProjectTurn(false)
}

// ClaimLazyProjectTurn atomically reserves publication and startup for
// callers carrying the overlay installed by the main turn's Apply.
func (b *IMSandboxTurnBarrier) ClaimLazyProjectTurn() error {
	return b.claimProjectTurn(true)
}

// RequiresProjectHydration is visible even through the pre-Apply grant.
func (b *IMSandboxTurnBarrier) RequiresProjectHydration() bool {
	if b == nil {
		return false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.projectHydration
}

func (b *IMSandboxTurnBarrier) claimProjectTurn(lazy bool) error {
	if b == nil {
		return ErrIMSandboxProjectClosed
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.sealed || b.projectSealed || b.projectTurn || b.active != 0 || lazy && b.projectSandbox != "" {
		return ErrIMSandboxProjectClosed
	}
	b.projectTurn = true
	b.projectHydration = lazy
	return nil
}

// HasProjectTurn also covers callers still holding the pre-Apply context.
func (b *IMSandboxTurnBarrier) HasProjectTurn() bool {
	if b == nil {
		return false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.projectTurn
}

// BindProjectSandbox records the single container identity that owns this
// turn's project working copy. The verifier is rerun after quiescence before
// any final read or commit is allowed.
func (b *IMSandboxTurnBarrier) BindProjectSandbox(id string, verify func(context.Context) error) error {
	if b == nil {
		return errors.New("IM sandbox turn barrier unavailable")
	}
	if id == "" || verify == nil {
		return errors.New("IM project sandbox binding invalid")
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.sealed || b.projectSealed || b.projectFrozen {
		return ErrIMSandboxProjectBinding
	}
	if b.projectSandbox != "" && b.projectSandbox != id {
		return ErrIMSandboxProjectBinding
	}
	b.projectSandbox = id
	b.projectVerify = verify
	return nil
}

// BeginProjectWriteStart tracks a project write and reports whether this is
// the unique first operation that may start a container left stopped by turn
// preparation. While that start is in progress, other operations cannot begin;
// after it returns, every later operation must require a running container.
func (b *IMSandboxTurnBarrier) BeginProjectWriteStart(ctx context.Context) (
	func(string, func(context.Context) error), func(), bool, error,
) {
	return b.BeginGuardedProjectStart(ctx, true)
}

// BeginGuardedProjectStart checks the caller's overlay while taking the
// startup ticket. A concurrent lazy claim cannot consume the ticket for a
// context that was admitted before the claim.
func (b *IMSandboxTurnBarrier) BeginGuardedProjectStart(ctx context.Context, hasOverlay bool) (
	func(string, func(context.Context) error), func(), bool, error,
) {
	if b == nil {
		return nil, nil, false, errors.New("IM sandbox turn barrier unavailable")
	}
	if ctx == nil {
		return nil, nil, false, errors.New("IM project start context unavailable")
	}
	if err := ctx.Err(); err != nil {
		return nil, nil, false, err
	}
	b.mu.Lock()
	if b.sealed || b.projectSealed {
		b.mu.Unlock()
		return nil, nil, false, errors.New("IM sandbox turn is closing")
	}
	if b.projectHydration && !hasOverlay {
		b.mu.Unlock()
		return nil, nil, false, ErrIMSandboxDenied
	}
	if b.projectStarting {
		b.mu.Unlock()
		return nil, nil, false, errors.New("IM project start is in progress")
	}
	starter := false
	if b.projectSandbox == "" && !b.projectStartUsed && b.active == 0 && len(b.stops) == 0 {
		starter = true
		b.projectStartUsed = true
		b.projectStarting = true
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
			if starter {
				b.projectStarting = false
			}
			if b.active == 0 {
				close(b.idle)
			}
			b.mu.Unlock()
		})
	}
	return track, done, starter, nil
}

// CancelProjectAdmission releases the unique starter's unused ticket. Only
// the guard owning that ticket may call this, before EnsureIMSession and done.
func (b *IMSandboxTurnBarrier) CancelProjectAdmission() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.projectStarting && b.projectSandbox == "" && b.active == 1 && len(b.stops) == 0 {
		b.projectStartUsed = false
	}
}

// ProjectSandboxID returns the container identity frozen for project reads.
func (b *IMSandboxTurnBarrier) ProjectSandboxID() (string, bool) {
	if b == nil {
		return "", false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.projectSandbox, b.projectSandbox != ""
}

// MarkProjectSandboxStarted permits hydration only after the first caller
// has started the bound container or verified that it is already running.
func (b *IMSandboxTurnBarrier) MarkProjectSandboxStarted(id string) error {
	if b == nil {
		return ErrIMSandboxProjectBinding
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if id == "" || b.projectSandbox != id || b.sealed || b.projectFrozen {
		return ErrIMSandboxProjectBinding
	}
	b.projectStarted = true
	return nil
}

// ProjectSandboxStarted distinguishes a running working copy from a binding
// still waiting for StartIMSession.
func (b *IMSandboxTurnBarrier) ProjectSandboxStarted() (string, bool) {
	if b == nil {
		return "", false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.projectStarted || b.sealed {
		return "", false
	}
	return b.projectSandbox, true
}

// BindLeaseCheck installs one immutable server-owned lease/fencing verifier.
// The main turn binds it once; project quiescence and the commit boundary
// recheck it independently of context cancellation.
func (b *IMSandboxTurnBarrier) BindLeaseCheck(check func(context.Context) error) error {
	if b == nil {
		return errors.New("IM sandbox turn barrier unavailable")
	}
	if check == nil {
		return errors.New("IM sandbox lease check invalid")
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.sealed || b.projectSealed {
		return errors.New("IM sandbox turn is closing")
	}
	if b.leaseFence != nil {
		return errors.New("IM sandbox lease check already bound")
	}
	b.leaseFence = check
	return nil
}

// CheckLease runs the bound lease/fencing guard. A missing guard preserves
// compatibility for callers without a distributed lease; bound failures are
// always returned before a project read or commit.
func (b *IMSandboxTurnBarrier) CheckLease(ctx context.Context) error {
	if b == nil {
		return errors.New("IM sandbox turn barrier unavailable")
	}
	b.mu.Lock()
	check := b.leaseFence
	b.mu.Unlock()
	if check == nil {
		return nil
	}
	if ctx == nil {
		return errors.New("IM sandbox lease context unavailable")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return check(ctx)
}

// verifyFrozenProject rechecks both the bound container verifier and the lease
// before a commit callback runs. A container that disappeared or was replaced
// after SealProjectWrites must prevent committing cached project data.
func (b *IMSandboxTurnBarrier) verifyFrozenProject(ctx context.Context) error {
	if b == nil {
		return errors.New("IM sandbox turn barrier unavailable")
	}
	b.mu.Lock()
	if !b.projectQuiesced || !b.projectFrozen || b.projectSandbox == "" || b.projectVerify == nil {
		b.mu.Unlock()
		return ErrIMSandboxProjectUnbound
	}
	id, verify := b.projectSandbox, b.projectVerify
	b.mu.Unlock()
	if ctx == nil {
		return errors.New("IM project sandbox verification context unavailable")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := verify(ctx); err != nil {
		return err
	}
	if err := b.CheckLease(ctx); err != nil {
		return err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.projectSandbox != id || !b.projectFrozen {
		return ErrIMSandboxProjectBinding
	}
	return nil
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
	if b.projectStarting {
		b.mu.Unlock()
		return nil, nil, errors.New("IM project start is in progress")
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
	// Close admission first. Cancelling a live helper would stop the
	// container whose working copy we still need to verify.
	b.projectSealed = true
	idle := b.idle
	b.mu.Unlock()
	select {
	case <-idle:
	case <-ctx.Done():
		b.mu.Lock()
		b.stopWorkersLocked()
		b.mu.Unlock()
		return ctx.Err()
	}
	b.mu.Lock()
	b.stopWorkersLocked()
	if b.active != 0 {
		b.mu.Unlock()
		return errors.New("IM project operations did not quiesce")
	}
	id := b.projectSandbox
	verify := b.projectVerify
	b.mu.Unlock()
	if id == "" || verify == nil {
		return ErrIMSandboxProjectUnbound
	}
	if err := verify(ctx); err != nil {
		return err
	}
	if err := b.CheckLease(ctx); err != nil {
		return err
	}
	b.mu.Lock()
	if b.active != 0 || b.projectSandbox != id {
		b.mu.Unlock()
		return ErrIMSandboxProjectBinding
	}
	b.projectFrozen = true
	b.projectQuiesced = true
	b.mu.Unlock()
	return nil
}

// SealProject performs the two-phase turn close: it first closes writes and
// waits for in-flight operations, then runs the bounded read/verify/commit
// callback while mutations stay closed, and finally seals and stops every
// tracked container. If quiescence fails, neither callback nor stop runs.
func (b *IMSandboxTurnBarrier) SealProject(ctx context.Context, commit func(context.Context) error) error {
	return b.sealProject(ctx, commit, false)
}

// SealProjectDirect serializes the single unbound commit with SealAndStop.
// An already bound project must use the frozen-container verification path.
func (b *IMSandboxTurnBarrier) SealProjectDirect(ctx context.Context, commit func(context.Context) error) error {
	return b.sealProject(ctx, commit, true)
}

func (b *IMSandboxTurnBarrier) sealProject(ctx context.Context, commit func(context.Context) error, direct bool) error {
	if b == nil {
		return errors.New("IM sandbox turn barrier unavailable")
	}
	b.closeMu.Lock()
	defer b.closeMu.Unlock()
	if b.projectCommitRan {
		return errors.Join(b.projectCommitErr, b.sealAndStop(ctx))
	}
	if b.sealed {
		return errors.Join(ErrIMSandboxProjectClosed, b.sealAndStop(ctx))
	}
	err := b.sealProjectWrites(ctx)
	if direct {
		if err == nil {
			return ErrIMSandboxProjectBinding
		}
		if !errors.Is(err, ErrIMSandboxProjectUnbound) {
			return err
		}
		if err = ctx.Err(); err != nil {
			return err
		}
		if err = b.CheckLease(ctx); err != nil {
			return err
		}
		if _, bound := b.ProjectSandboxID(); bound {
			return ErrIMSandboxProjectBinding
		}
	} else {
		if err != nil {
			return err
		}
		if err = b.verifyFrozenProject(ctx); err != nil {
			return err
		}
	}
	b.projectCommitRan = true
	var commitErr error
	if commit != nil {
		commitErr = commit(ctx)
	}
	b.projectCommitErr = commitErr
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
	b.stopWorkersLocked()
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

func (b *IMSandboxTurnBarrier) stopWorkersLocked() {
	if b.workerStop == nil {
		b.workerStop, b.cancelWorkers = context.WithCancel(context.Background())
	}
	b.cancelWorkers()
}

// WorkerStop signals after a project drain, or immediately on abort or timeout.
// Existing backend Begin/done accounting still fences the actual drain.
func (b *IMSandboxTurnBarrier) WorkerStop() context.Context {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.workerStop == nil {
		b.workerStop, b.cancelWorkers = context.WithCancel(context.Background())
	}
	return b.workerStop
}
