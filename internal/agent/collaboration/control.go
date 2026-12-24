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

// Control accepts a command from an already authenticated, deduplicated
// channel. Web requests must use ControlAtVersion to reject stale clicks.
func (r *Runtime) Control(ctx context.Context, s Scope, taskID, runID, action, content string) error {
	return r.control(ctx, s, taskID, runID, action, content, nil)
}

// ControlAtVersion atomically fences both the execution and the user command.
// A delayed pause cannot stop the same run again after a later resume.
func (r *Runtime) ControlAtVersion(ctx context.Context, s Scope, taskID, runID, action, content string, version int64) error {
	if version < 0 {
		return ErrInvalidControl
	}
	return r.control(ctx, s, taskID, runID, action, content, &version)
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

func (r *Runtime) control(ctx context.Context, s Scope, taskID, runID, action, content string, version *int64) error {
	if err := ValidateControl(action, content); err != nil {
		return err
	}
	return r.Store.Change(ctx, s, func(g *Group) error {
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
			m.Runs = append(m.Runs, &Run{ID: uuid.NewString(), State: "queued", Query: v.Query, InputRuns: v.InputRuns})
		case "takeover":
			if err := reserveInput(g, len(content)); err != nil {
				return ErrHistoryLimit
			}
			if !active(v) {
				// Keep the original terminal run and event immutable.
				v = &Run{ID: uuid.NewString()}
				m.Runs = append(m.Runs, v)
			} else if v.State == "running" {
				v.DrainingOwner = v.Owner
			}
			v.State, v.Owner, v.Paused = "taken_over", "", false
			v.Result = Result{
				Answer: content, Usage: v.Result.Usage, ModelID: v.Result.ModelID,
				SourceProof: &types.ResultSourceProof{
					Version: types.ResultSourceProofVersion, Complete: true,
					Authority: types.SourceProofAuthorityUser,
				},
			}
			m.Mail = nil
			publish(g, m, v)
			v.Result.Answer = ""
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
		localParentExpired(g, now) || (active(v) && (v.CancelRequested || v.expired(now))) ||
		(v.State == "running" && !now.Before(v.Lease)) {
		return out
	}
	if g.PlanRevision > 0 && (!g.AcceptsRun(m.ID, v.ID) || !active(v)) {
		return out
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
	if g.InputBytes < 512<<10 {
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
