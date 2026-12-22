package collaboration

import (
	"context"
	"errors"
	"time"
)

var (
	// ErrCoordinatorModel indicates that the authorized coordinator model is unavailable.
	ErrCoordinatorModel = errors.New("team coordinator model unavailable")
	// ErrCoordinatorIncomplete means the model returned no usable handoff.
	ErrCoordinatorIncomplete = errors.New("team coordinator did not produce a complete answer")
)

// FixedCoordinatorRun is private diagnostic state, not a member, authorization
// credential, transcript or delivery target. The plan pins the actor identity.
type FixedCoordinatorRun struct {
	ID                    string
	PlanRevision          int64
	StartedAt, FinishedAt time.Time
	Status, ErrorCode     string
	Limits                map[string]FixedSeatLimits
}

// FixedSeatLimits describes the effective read surface without disclosing
// resource IDs, grant contents, skill names or service endpoints.
type FixedSeatLimits struct {
	KnowledgeBases      int
	Instructions        int
	RestrictedKnowledge bool
	RestrictedSkills    bool
	RestrictedMCP       bool
}

// StartFixedCoordinator records the model invocation before any team tool can run.
func (b *Binding) StartFixedCoordinator(ctx context.Context, d FixedDecision, limits map[string]FixedSeatLimits) error {
	if b.Child != nil || !boundedRef(d.CoordinatorRunID) {
		return ErrScope
	}
	ctx = b.FixedContext(ctx, d)
	return b.Runtime.Store.Change(ctx, b.Scope, func(g *Group) error {
		if _, err := g.checkFixedDecision(ctx); err != nil {
			return err
		}
		if !b.Runtime.IsLocal(g) || g.Rebinding {
			return ErrScope
		}
		if prior := g.FixedTeam.CoordinatorRun; prior != nil && prior.PlanRevision == d.Revision {
			return ErrConflict
		}
		for name := range limits {
			if _, ok := g.FixedTeam.Plan.Seats[name]; !ok {
				return ErrScope
			}
		}
		g.FixedTeam.CoordinatorRun = &FixedCoordinatorRun{
			ID: d.CoordinatorRunID, PlanRevision: d.Revision, StartedAt: time.Now().UTC(), Status: "running", Limits: limits,
		}
		return nil
	})
}

// FixedFailureCode exposes only a bounded error category. Unknown provider
// errors and private grant failures never enter the durable record verbatim.
func FixedFailureCode(err error) string {
	switch {
	case errors.Is(err, context.Canceled):
		return "cancelled"
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case errors.Is(err, ErrCoordinatorModel):
		return "model_unavailable"
	case errors.Is(err, ErrCoordinatorIncomplete):
		return "incomplete"
	case errors.Is(err, ErrModelBudget):
		return "model_budget"
	case errors.Is(err, ErrBudgetExceeded):
		return "task_budget"
	case errors.Is(err, ErrConcurrencyBusy):
		return "busy"
	case errors.Is(err, ErrConflict):
		return "conflict"
	case errors.Is(err, ErrClosed):
		return "closed"
	case errors.Is(err, ErrScope):
		return "scope"
	case errors.Is(err, ErrRemoteUnknown):
		return "delivery_unknown"
	case errors.Is(err, ErrHistoryLimit):
		return "history_limit"
	case errors.Is(err, ErrInput):
		return "interrupted"
	default:
		return "execution_failed"
	}
}

// FailFixedCoordinator never appends mailbox events or revives cancelled work.
// The exact owner, lease, plan and run must still match after a late return.
func (b *Binding) FailFixedCoordinator(ctx context.Context, d FixedDecision, cause error) error {
	if b.Child != nil || cause == nil || d.CoordinatorRunID == "" {
		return ErrScope
	}
	return b.Runtime.Store.Change(b.Context(ctx), b.Scope, func(g *Group) error {
		if !b.Runtime.IsLocal(g) || g.Rebinding || g.FixedTeam == nil || g.PlanRevision != d.Revision || g.ParentOwner == "" || g.ParentOwner != b.ParentOwner || !time.Now().Before(g.ParentLease) {
			return ErrConflict
		}
		run := g.FixedTeam.CoordinatorRun
		if run == nil || run.ID != d.CoordinatorRunID || run.PlanRevision != d.Revision || run.Status != "running" {
			return ErrConflict
		}
		g.noteIssue(issueCode(cause), "coordinator", "")
		run.Status, run.ErrorCode, run.FinishedAt = "failed", FixedFailureCode(cause), time.Now().UTC()
		if errors.Is(cause, context.Canceled) {
			run.Status = "cancelled"
		}
		return nil
	})
}
