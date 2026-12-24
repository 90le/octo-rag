package collaboration

import (
	"context"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/Tencent/WeKnora/internal/types"
)

const (
	maxControlReceipts       = 256
	maxControlRequestIDBytes = 512
)

// ControlCommand is one authenticated task control intent. RequestID makes
// transport retries idempotent; reusing it with different parameters conflicts.
type ControlCommand struct {
	RequestID string `json:"request_id"`
	TaskID    string `json:"task_id"`
	RunID     string `json:"run_id"`
	Action    string `json:"action"`
	Content   string `json:"content,omitempty"`
	Expected  int64  `json:"expected"`
}

// Control accepts a command from an already authenticated, deduplicated
// channel. Web requests must use ControlAtVersion or ApplyControl to fence
// stale clicks.
func (r *Runtime) Control(ctx context.Context, s Scope, taskID, runID, action, content string) error {
	return r.control(ctx, s, taskID, runID, action, content, nil, "")
}

// ControlAtVersion atomically fences both the execution and the user command.
// A delayed pause cannot stop the same run again after a later resume.
func (r *Runtime) ControlAtVersion(ctx context.Context, s Scope, taskID, runID, action, content string, version int64) error {
	if version < 0 {
		return ErrInvalidControl
	}
	return r.control(ctx, s, taskID, runID, action, content, &version, "")
}

// ApplyControl executes one version-fenced task command at most once per
// RequestID. A retry returns the already-executed result without mutating the
// run or its clocks; reusing the ID with different parameters is a conflict.
func (r *Runtime) ApplyControl(ctx context.Context, s Scope, cmd ControlCommand) error {
	if !validControlRequestID(cmd.RequestID) || cmd.Expected < 0 {
		return ErrInvalidControl
	}
	return r.control(ctx, s, cmd.TaskID, cmd.RunID, cmd.Action, cmd.Content, &cmd.Expected, cmd.RequestID)
}

func validControlRequestID(s string) bool {
	return len(s) > 0 && len(s) <= maxControlRequestIDBytes && utf8.ValidString(s) &&
		strings.TrimSpace(s) != "" && !strings.ContainsRune(s, 0)
}

// rememberControl keeps the newest receipts while bounding the aggregate.
// Eviction is safe: only a recent retry is idempotent, while a new request
// still has to pass its live control-version fence.
func (g *Group) rememberControl(key, digest string) {
	if key == "" {
		return
	}
	if g.ControlReceipts == nil {
		g.ControlReceipts = make(map[string]controlReceipt)
	}
	g.ControlOrder++
	_, exists := g.ControlReceipts[key]
	if !exists && len(g.ControlReceipts) >= maxControlReceipts {
		oldest := ""
		var order int64
		for candidate, receipt := range g.ControlReceipts {
			if oldest == "" || receipt.Order < order {
				oldest, order = candidate, receipt.Order
			}
		}
		if oldest != "" {
			delete(g.ControlReceipts, oldest)
		}
	}
	g.ControlReceipts[key] = controlReceipt{Digest: digest, Order: g.ControlOrder}
}

func validContent(s string) bool {
	return len(s) <= 16000 && utf8.ValidString(s) && strings.TrimSpace(s) != "" && !strings.ContainsRune(s, 0)
}

// ValidateControl checks the payload independently of the target's state.
func ValidateControl(action, content string) error {
	switch action {
	case "pause", "resume", "retry":
		if content != "" {
			return ErrInvalidControl
		}
	case "takeover":
		if !validContent(content) {
			return ErrInvalidControl
		}
	default:
		return ErrInvalidControl
	}
	return nil
}

func (r *Runtime) control(ctx context.Context, s Scope, taskID, runID, action, content string, version *int64, requestID string) error {
	if err := ValidateControl(action, content); err != nil {
		return err
	}
	receiptKey, receiptDigest := "", ""
	if requestID != "" {
		// Never persist the raw caller identifier. The digest binds one request
		// ID to one exact task, run, action, payload and expected version.
		receiptKey = goalDigest(requestID)
		receiptDigest = goalDigest([]any{taskID, runID, action, content, version})
	}
	return r.Store.Change(ctx, s, func(g *Group) error {
		if !r.canAccess(g) {
			return ErrScope
		}
		// Replay an already executed intent even if the group has since
		// advanced or closed. This never mutates state, while a new request
		// still has to pass the admission and version fences below.
		if receiptKey != "" {
			if previous, ok := g.ControlReceipts[receiptKey]; ok {
				if previous.Digest != receiptDigest {
					return ErrConflict
				}
				return nil
			}
		}
		if err := r.admission(g); err != nil {
			return err
		}
		m, err := member(g, taskID)
		if err != nil || m.ID != taskID {
			return ErrScope
		}
		v := current(m)
		if v == nil || v.ID != runID || (version != nil && v.ControlVersion != *version) ||
			!slices.Contains(g.actions(m, v), action) {
			return ErrConflict
		}
		step := g.planStepForRun(m, v)
		if step != nil && (action == "retry" || action == "takeover") && g.stepHasActiveDependents(step.ID) {
			return ErrConflict
		}
		switch action {
		case "pause", "resume":
			v.Paused = action == "pause"
			v.ControlVersion++
		case "retry":
			// Replaying the old control loses its run-ID check. A newly accepted
			// retry is a new execution and consumes the original turn's allowance.
			if err := g.reserveTasks(1); err != nil {
				return err
			}
			if g.FixedTeam != nil && g.FixedTeam.SharedBudget {
				if g.FixedTeam.Used >= FixedTeamTaskLimit {
					return ErrBudgetExceeded
				}
				g.FixedTeam.Used++
			}
			if err := reserveInput(g, len(v.Query)); err != nil {
				return ErrHistoryLimit
			}
			nextRun := &Run{
				ID: uuid.NewString(), State: "queued", Query: v.Query, InputRuns: v.InputRuns,
				StepID: v.StepID, AcceptedPlanRevision: g.PlanRevision,
			}
			m.Runs = append(m.Runs, nextRun)
			m.inheritClock(nextRun)
			if step != nil {
				step.RunID = nextRun.ID
				g.replacePlanKeep(m, nextRun)
			}
		case "takeover":
			if err := reserveInput(g, len(content)); err != nil {
				return ErrHistoryLimit
			}
			if !active(v) {
				// Keep the original terminal run and event immutable.
				next := &Run{ID: uuid.NewString(), StepID: v.StepID, AcceptedPlanRevision: g.PlanRevision}
				v = next
				m.Runs = append(m.Runs, v)
				m.inheritClock(v)
				if step != nil {
					step.RunID = v.ID
					g.replacePlanKeep(m, v)
				}
			} else {
				if v.State == "running" {
					v.DrainingOwner = v.Owner
				}
				v.ControlVersion++
			}
			v.State, v.Owner, v.Paused = "taken_over", "", false
			v.PendingRemote = nil
			v.Result = Result{
				Answer: content, Usage: v.Result.Usage, ModelID: v.Result.ModelID,
				SourceProof: &types.ResultSourceProof{
					Version: types.ResultSourceProofVersion, Complete: true,
					Authority: types.SourceProofAuthorityUser,
				},
			}
			m.closeLogicalClock("taken_over", time.Now())
			m.Mail = nil
			publish(g, m, v)
			v.Result.Answer = ""
		}
		if receiptKey != "" {
			g.rememberControl(receiptKey, receiptDigest)
		}
		return nil
	})
}

// actions is also checked inside the CAS. The UI never grants authority.
func (g *Group) actions(m *Member, v *Run) []string {
	out := []string{}
	now := time.Now()
	if g.Status != "active" || m.Inherited || v.Inherited || v.PromptID != "" || v.DrainingOwner != "" ||
		(g.Config != nil && g.Config.Mode == types.CollaborationModeOff) ||
		localParentExpired(g, now) || g.DeadlineReached(now) ||
		m.expired(v, now) || (active(v) && v.CancelRequested) ||
		(v.State == "running" && !now.Before(v.Lease)) {
		return out
	}
	if g.PlanRevision > 0 && (!g.AcceptsRun(m.ID, v.ID) || !active(v)) {
		return out
	}
	consumed := false
	if step := g.planStepForRun(m, v); step != nil {
		consumed = g.stepHasActiveDependents(step.ID)
	}
	switch v.State {
	case "waiting":
		if v.Remote == nil {
			return out
		}
		if v.Paused {
			return []string{"resume"}
		}
		return []string{"pause"}
	case "queued", "running":
		if v.Paused {
			out = append(out, "resume")
		} else {
			out = append(out, "pause")
		}
		// A started tool may already be creating a prompt or performing an
		// operation. A manual answer must not imply that it was revoked.
		if v.ToolStarted || m.Target.Kind != MemberLocal {
			return out
		}
	case "failed", "timed_out":
		if m.Target.Kind != MemberLocal {
			return out
		}
		if consumed {
			return out
		}
		if (g.RootBudget == nil && len(m.Runs) >= 8) || (g.RootBudget != nil && g.RootBudget.Used >= types.MaxCollaborationMembers) ||
			(g.FixedTeam != nil && g.FixedTeam.SharedBudget && g.FixedTeam.Used >= FixedTeamTaskLimit) {
			return out
		}
		if publicRunError(v) == "access_changed" {
			return out
		}
		if v.RetrySafe && !v.ToolStarted && v.Attempt == 1 && v.DeliveredSequence == 0 &&
			v.Result.ConsumedSequence == 0 && v.Query != "" && len(m.Mail) == 0 &&
			g.InputBytes+len(v.Query) <= 512<<10 {
			out = append(out, "retry")
		}
	default:
		return out
	}
	if !consumed && g.InputBytes < 512<<10 {
		out = append(out, "takeover")
	}
	return out
}

func (v *Run) displayStatus() string {
	if v.CancelRequested && active(v) {
		return "cancelling"
	}
	if v.Paused && active(v) {
		return "paused"
	}
	return v.State
}

// Supplement addresses the parent only. Never broadcast human guidance to
// children, revive a terminal turn, or let duplicate channel events repeat it.
func (r *Runtime) Supplement(ctx context.Context, s Scope, key, content string) error {
	if key == "" || len(key) > 500 || !validContent(content) {
		return ErrInvalidControl
	}
	owner, _ := ctx.Value(parentOwnerKey{}).(string)
	if owner == "" {
		return ErrScope
	}
	key = "supplement:" + key
	return r.Store.Change(ctx, s, func(g *Group) error {
		if !r.IsLocal(g) {
			return ErrScope
		}
		if err := r.admission(g); err != nil {
			return err
		}
		if g.Requests[key] != "" {
			return nil
		}
		if len(g.Requests) >= 512 {
			return ErrHistoryLimit
		}
		if err := reserveInput(g, len(content)); err != nil {
			return ErrHistoryLimit
		}
		g.NextSequence++
		g.Events = append(g.Events, Event{Sequence: g.NextSequence, From: "user", Kind: "supplement", Content: content})
		g.Requests[key] = g.ParentMessageID
		return nil
	})
}
