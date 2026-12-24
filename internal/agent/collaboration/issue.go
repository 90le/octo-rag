package collaboration

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
)

// Issue records the first committed incident in a plan, independent of the
// eventual stop request. Neither identities nor provider text are public.
type Issue struct {
	Code         string    `json:"code"`
	Actor        string    `json:"actor"`
	PolicySource string    `json:"policy_source,omitempty"`
	Step         string    `json:"step"`
	RunID        string    `json:"run_id,omitempty"`
	At           time.Time `json:"at"`
	PlanRevision int64     `json:"plan_revision"`
}

func (g *Group) noteIssue(code, step, id string) {
	if types.PublicTeamIssue(code) == "" || (g.FirstIssue != nil && g.FirstIssue.PlanRevision == g.PlanRevision) {
		return
	}
	actor := "system"
	switch code {
	case "user_stop":
		actor = "user"
	case "admin_stop":
		actor = "admin"
	}
	g.FirstIssue = &Issue{
		Code: code, Actor: actor, PolicySource: g.policyIssueSource(code),
		Step: step, RunID: id, At: time.Now().UTC(), PlanRevision: g.PlanRevision,
	}
}

func (g *Group) policyIssueSource(code string) string {
	if g == nil || g.ExecutionPolicy == nil {
		return ""
	}
	field := ""
	switch code {
	case "budget_exhausted":
		field = types.CollaborationFieldModelCallLimit
	case "model_token_bound", "model_token_budget":
		field = types.CollaborationFieldTokenLimit
	case "model_cost_bound", "model_cost_budget":
		field = types.CollaborationFieldCostLimit
	case "deadline", "timed_out", "task_budget":
		field = types.CollaborationFieldTimeoutSeconds
	}
	if field == "" {
		return ""
	}
	return sanitizePolicyIssueSource(g.ExecutionPolicy.Sources[field])
}

// sanitizePolicyIssueSource keeps the public incident projection bounded to
// the resolver's own provenance labels. Corrupt or future values fail closed
// instead of exposing arbitrary strings persisted in a group snapshot.
func sanitizePolicyIssueSource(raw string) string {
	if raw == "" || len(raw) > 96 {
		return ""
	}
	parts := strings.Split(raw, "+")
	if len(parts) > 4 {
		return ""
	}
	seen := make(map[string]bool, len(parts))
	for _, part := range parts {
		if !allowedPolicyIssueSourceToken(part) || seen[part] {
			return ""
		}
		seen[part] = true
	}
	return raw
}

func allowedPolicyIssueSourceToken(token string) bool {
	switch token {
	case types.PolicySourceSystemDefault, types.PolicySourceDeployment, types.PolicySourceChannel,
		types.PolicySourceAgent, types.PolicySourceTurn, types.PolicySourceLegacy,
		types.PolicySourceLegacyAuto, types.PolicySourceLegacyFallback:
		return true
	default:
		return false
	}
}

func (g *Group) noteStop(code string) {
	if g.StopReason != "" || g.Status != "active" {
		return
	}
	g.StopReason = code
	g.noteIssue(code, "group", "")
}

func (g *Group) expiryReason(now time.Time) string {
	if g.deadlineReached(now) {
		return "deadline"
	}
	return "lease_lost"
}

func issueCode(err error) string {
	switch {
	case errors.Is(err, types.ErrAgentNoProgress):
		return "no_progress"
	case errors.Is(err, ErrScope):
		return "access_changed"
	case errors.Is(err, ErrRemoteUnknown):
		return "uncertain"
	case errors.Is(err, ErrModelBudget):
		var reason interface{ ReasonCode() string }
		if errors.As(err, &reason) {
			switch code := reason.ReasonCode(); code {
			case "model_token_bound", "model_token_budget", "model_cost_bound", "model_cost_budget":
				return code
			}
		}
		return "budget_exhausted"
	case errors.Is(err, ErrBudgetExceeded):
		return "task_budget"
	case errors.Is(err, ErrHistoryLimit):
		return "history_limit"
	case errors.Is(err, context.DeadlineExceeded):
		return "timed_out"
	case errors.Is(err, context.Canceled):
		return "interrupted"
	default:
		return "failed"
	}
}

// ChannelStopReason distinguishes an authenticated stop from an expired or
// revoked channel. A bare context cancellation is not evidence of user intent.
func ChannelStopReason(cause error) string {
	if errors.Is(cause, ErrChannelAdminStop) {
		return "admin_stop"
	}
	code := "user_stop"
	if cause != nil {
		code = issueCode(cause)
		if code == "timed_out" {
			code = "deadline"
		}
	}
	return code
}

// CancelUserMessage preserves the stale-message fence for an explicit HTTP stop.
func (r *Runtime) CancelUserMessage(ctx context.Context, s Scope, messageID string) error {
	return r.cancelMessage(ctx, s, messageID, nil, "user_stop")
}

// ErrChannelAdminStop denotes an independently authorized channel administrator stop.
var ErrChannelAdminStop = errors.New("channel administrator stop")

// CancelChannel applies the channel stop reason in the same transaction as the stop.
func (r *Runtime) CancelChannel(ctx context.Context, s Scope, cause error) error {
	return r.cancelMessage(ctx, s, "", nil, ChannelStopReason(cause))
}
