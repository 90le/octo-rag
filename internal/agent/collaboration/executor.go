package collaboration

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
)

// MemberKind identifies a registered execution path, not a model-supplied tool.
type MemberKind string

const (
	// MemberLocal keeps existing assignments on their original runner.
	MemberLocal MemberKind = ""
	// MemberOctoProduct routes to the authorized Octo channel executor.
	MemberOctoProduct MemberKind = "octo_product"
)

const (
	// DefaultRemoteRequestTimeout bounds a single remote transport request
	// when the runtime was not given a shorter positive timeout.
	DefaultRemoteRequestTimeout = 10 * time.Minute
	// MaxRemoteRequestTimeout prevents a malformed runtime override from
	// turning the fail-closed fallback into an open-ended wait. Product relay
	// turns use this ceiling for their unconfirmed envelope so a confirmed
	// per-request wait (up to one hour plus send latency) never becomes an
	// implicit earlier transport cutoff.
	MaxRemoteRequestTimeout = 2 * time.Hour
)

var (
	// ErrCancelUnsupported means the adapter cannot retract a remote request.
	ErrCancelUnsupported = errors.New("remote cancellation is unavailable")
	// ErrRemoteUnknown requires reconciliation before any further action.
	ErrRemoteUnknown = errors.New("remote outcome requires reconciliation")
)

// MemberRef pins the authorized destination; AgentID remains the local template.
type MemberRef struct {
	Kind    MemberKind `json:"kind"`
	Ref     string     `json:"ref"`
	Version int64      `json:"version"`
}

func (v MemberRef) valid() bool {
	if v == (MemberRef{}) {
		return true
	}
	return (v.Kind == MemberLocal || v.Kind == MemberOctoProduct) && v.Version > 0 && boundedRef(v.Ref)
}

func boundedRef(ref string) bool {
	return len(ref) > 0 && len(ref) <= 512 && strings.TrimSpace(ref) == ref && !strings.ContainsAny(ref, "\n\r\x00")
}

// ExecutionHandle is private transport state. Receipt and TurnID are
// correlation references only; neither carries authorization.
type ExecutionHandle struct {
	RequestID, MemberID, RunID string
	Attempt                    int
	PlanRevision               int64
	TurnID, Receipt, Digest    string
	Cursor                     uint32
	// Deadline bounds this one remote request. It is independent of the
	// member's logical task clock and must always be non-zero.
	Deadline time.Time
}

func (r *Runtime) remoteRequestTimeout() time.Duration {
	limit := r.RemoteRequestTimeout
	if limit <= 0 {
		limit = DefaultRemoteRequestTimeout
	}
	return min(limit, MaxRemoteRequestTimeout)
}

func (r *Runtime) newExecutionHandle(g *Group, m *Member, v *Run, now time.Time) *ExecutionHandle {
	limit := r.remoteRequestTimeout()
	if m.Target.Kind == MemberOctoProduct && r.RemoteRequestTimeout == DefaultRemoteRequestTimeout {
		// The executor replaces this envelope with the persisted
		// confirmation+wait deadline after the native send succeeds.
		limit = MaxRemoteRequestTimeout
	}
	until := now.Add(limit)
	until = earlierDeadline(until, g.Deadline)
	until = earlierDeadline(until, taskDeadlineOfMember(m, v))
	return &ExecutionHandle{
		RequestID: uuid.NewString(), MemberID: m.ID, RunID: v.ID,
		Attempt: v.Attempt, PlanRevision: g.PlanRevision, Deadline: until,
	}
}

// MemberExecutor receives server-owned work only. Capabilities checks the
// current authority of this assignment. Lookup must never send a question.
type MemberExecutor interface {
	Kind() MemberKind
	Capabilities(context.Context, Work) error
	Execute(context.Context, Work) (Result, error)
	Followup(context.Context, ExecutionHandle, Work) (Result, error)
	Cancel(context.Context, Work) error
	Lookup(context.Context, Work) (Result, error)
}

// LocalAgentExecutor preserves the Web and IM agent worker, including its
// existing runtime guards and durable broker approval flow.
type LocalAgentExecutor struct{ Run Runner }

// Kind identifies internal agent work.
func (LocalAgentExecutor) Kind() MemberKind { return MemberLocal }

// Capabilities rejects remote handles and missing internal runners.
func (l LocalAgentExecutor) Capabilities(_ context.Context, w Work) error {
	if l.Run == nil {
		return errors.New("executor is unavailable")
	}
	if w.Member.Target.Kind != MemberLocal || w.Run.Remote != nil {
		return ErrScope
	}
	return nil
}

// Execute runs the existing local worker under its lease.
func (l LocalAgentExecutor) Execute(ctx context.Context, w Work) (Result, error) {
	return l.Run(ctx, w)
}

// Followup delegates a subsequent turn to the same worker path.
func (l LocalAgentExecutor) Followup(ctx context.Context, _ ExecutionHandle, w Work) (Result, error) {
	return l.Execute(ctx, w)
}

// Cancel leaves local cancellation to the scheduler and its context.
func (LocalAgentExecutor) Cancel(context.Context, Work) error { return ErrCancelUnsupported }

// Lookup rejects remote receipt lookup for a local agent.
func (LocalAgentExecutor) Lookup(context.Context, Work) (Result, error) { return Result{}, ErrScope }

// RegisterExecutor never replaces a live adapter or overrides local workers.
func (r *Runtime) RegisterExecutor(e MemberExecutor) error {
	if e == nil || e.Kind() != MemberOctoProduct {
		return ErrScope
	}
	if _, loaded := r.executors.LoadOrStore(e.Kind(), e); loaded {
		return ErrConflict
	}
	return nil
}

func (r *Runtime) executor(kind MemberKind) MemberExecutor {
	if kind == MemberLocal {
		return LocalAgentExecutor{Run: r.Run}
	}
	e, _ := r.executors.Load(kind)
	handler, _ := e.(MemberExecutor)
	return handler
}

func (r *Runtime) runMember(ctx context.Context, w Work) (Result, error) {
	ex := r.executor(w.Member.Target.Kind)
	if ex == nil || !w.Member.Target.valid() {
		return Result{}, ErrScope
	}
	if w.Member.Target.Kind == MemberLocal {
		if err := ex.Capabilities(ctx, w); err != nil {
			return Result{}, err
		}
		return ex.Execute(ctx, w)
	}
	if w.Run.Remote == nil {
		return Result{}, ErrScope
	}
	// Mark the dispatch intent under the current owner before any I/O.
	// A pause during reauthorization must restart the check, not the send.
	if err := r.GuardTool(ctx, w, func(ctx context.Context) error { return ex.Capabilities(ctx, w) }); err != nil {
		return Result{}, ErrScope
	}
	if h := w.Run.PreviousRemote; h != nil {
		return ex.Followup(ctx, *h, w)
	}
	return ex.Execute(ctx, w)
}
