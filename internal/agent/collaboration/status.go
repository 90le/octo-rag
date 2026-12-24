package collaboration

import (
	"encoding/json"
	"slices"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
)

// StatusSnapshot is the public projection of a durable collaboration. It never
// includes assignment text, provider configuration, leases or raw tool results.
type StatusSnapshot struct {
	ModelUsage     *types.CollaborationUsage `json:"model_usage,omitempty"`
	FirstIssue     *Issue                    `json:"first_issue,omitempty"`
	StopReason     string                    `json:"stop_reason,omitempty"`
	CanCancel      bool                      `json:"can_cancel"`
	CanReviseGoals bool                      `json:"can_revise_goals"`
	NoFiles        bool                      `json:"no_files"`
	GroupID        string                    `json:"group_id"`
	Revision       int64                     `json:"revision"`
	PlanRevision   int64                     `json:"plan_revision"`
	Status         string                    `json:"status"`
	Tasks          []TaskStatus              `json:"tasks"`
}

// TaskStatus is the public current-run status of one child task.
type TaskStatus struct {
	ID             string    `json:"id"`
	Name           string    `json:"name"`
	DisplayName    string    `json:"display_name,omitempty"`
	AgentID        string    `json:"agent_id"`
	SessionID      string    `json:"session_id"`
	RunID          string    `json:"run_id"`
	Status         string    `json:"status"`
	Progress       *Progress `json:"progress,omitempty"`
	PromptID       string    `json:"prompt_id,omitempty"`
	WaitReason     string    `json:"wait_reason,omitempty"`
	LatestMessage  string    `json:"latest_message,omitempty"`
	Error          string    `json:"error,omitempty"`
	ControlVersion int64     `json:"control_version"`
	Actions        []string  `json:"actions"`
	StepID         string    `json:"step_id,omitempty"`
	DependsOn      []string  `json:"depends_on,omitempty"`
	WaitingFor     []string  `json:"waiting_for,omitempty"`
	Review         bool      `json:"review,omitempty"`
	Role           string    `json:"role,omitempty"`
	ModelID        string    `json:"model_id,omitempty"`
	Usage          *Usage    `json:"usage,omitempty"`
}

// StatusView projects durable state into a public snapshot without private execution fields.
func (g *Group) StatusView() StatusSnapshot {
	return g.statusView(false)
}

// StatusViewForAdmin includes accounting only for a caller whose privileges
// have been independently checked by the transport. Never persist this in chat.
func (g *Group) StatusViewForAdmin() StatusSnapshot {
	return g.statusView(true)
}

func (g *Group) canCancelWeb() bool {
	return g.LocalOwner == "" && g.Status == "active" && !g.Rebinding && !g.ParentClosePending && currentTurnMemberCount(g) > 0
}

// Only publish stable reasons. Raw errors can contain credentials, tool
// arguments or internal addresses and are never part of a public snapshot.
func publicRunError(v *Run) string {
	switch v.State {
	case "needs_attention":
		if v.Failure == "no_progress" {
			return "no_progress"
		}
		if v.Result.Error == "executor lease expired; execution was not replayed" {
			return "lease_lost"
		}
		return "uncertain"
	case "cancelled", "timed_out":
		return v.State
	case "failed":
		switch {
		case v.Result.Uncertain:
			return "uncertain"
		case v.Result.Truncated:
			return "output_limit"
		case v.Failure == "model_token_bound" || v.Failure == "model_token_budget" || v.Failure == "model_cost_bound" || v.Failure == "model_cost_budget":
			return v.Failure
		case v.Result.Error == ErrModelBudget.Error():
			return "budget_exhausted"
		case v.Result.Error == uncertainExecutionError || v.Result.Error == "executor lease expired; execution was not replayed":
			return "uncertain"
		case types.PublicTeamIssue(v.Failure) != "":
			return v.Failure
		default:
			return "failed"
		}
	}
	return ""
}

func (g *Group) statusView(includeUsage bool) StatusSnapshot {
	out := StatusSnapshot{
		GroupID: g.Scope.ID, Revision: g.Revision, PlanRevision: g.PlanRevision, Status: g.Status, Tasks: make([]TaskStatus, 0, len(g.Members)),
	}
	out.StopReason = types.PublicTeamIssue(g.StopReason)
	if issue := g.FirstIssue; issue != nil && issue.PlanRevision == g.PlanRevision && types.PublicTeamIssue(issue.Code) != "" {
		copyIssue := *issue
		out.FirstIssue = &copyIssue
	}
	out.CanCancel = g.canCancelWeb()
	out.CanReviseGoals = out.CanCancel && !g.DeadlineReached(time.Now()) &&
		(g.Config == nil || g.Config.Mode != types.CollaborationModeOff) &&
		(g.Goals == nil || (len(g.Goals.Delivery) == 0 && len(g.Goals.Changes) < 32))
	out.NoFiles = g.Goals != nil && g.Goals.NoFiles
	for _, m := range g.Members {
		if m.Inherited {
			continue
		}
		r := current(m)
		if r == nil {
			continue
		}
		task := TaskStatus{
			ID:             m.ID,
			Name:           m.Name,
			AgentID:        m.AgentID,
			SessionID:      m.SessionID,
			RunID:          r.ID,
			Status:         r.displayStatus(),
			Error:          publicRunError(r),
			PromptID:       r.PromptID,
			ControlVersion: r.ControlVersion,
			Actions:        g.actions(m, r),
		}
		if step := g.planStepForRun(m, r); step != nil {
			task.StepID = step.ID
			task.DependsOn = slices.Clone(step.Dependencies)
			task.WaitingFor = g.planStepStatus(step, r)
			task.Review = step.Review
		}
		profile := g.profile(m.Name)
		task.Role, task.ModelID = profile.Role, profile.ModelID
		if r.Result.ModelID != "" {
			task.ModelID = r.Result.ModelID
		}
		if includeUsage {
			task.Usage = taskUsage(m, profile)
		}
		if r.Progress != nil {
			p := *r.Progress
			task.Progress = &p
		}
		for i := len(g.Events) - 1; i >= 0; i-- {
			e := g.Events[i]
			if e.From == m.Name && e.RunID == r.ID && e.Kind == "message" {
				task.LatestMessage = e.Content
				break
			}
		}
		if g.PlanRevision > 0 && !g.AcceptsRun(m.ID, r.ID) {
			task.Status, task.PromptID, task.LatestMessage, task.Progress, task.Error = "cancelled", "", "", nil, "cancelled"
		} else if task.Status == "waiting" && g.Status == "active" {
			if r.Remote != nil && r.Remote.RunID == r.ID && r.Remote.MemberID == m.ID && r.Remote.Attempt == r.Attempt &&
				r.Remote.Receipt != "" && validRemotePlan(g, r) {
				task.WaitReason = "product_reply"
			} else if r.Prompt != nil && r.PromptID != "" && r.Prompt.ID == r.PromptID {
				switch r.Prompt.Kind {
				case "ask_user", "tool_approval", "mcp_oauth":
					task.WaitReason = r.Prompt.Kind
				}
			}
		}
		out.Tasks = append(out.Tasks, task)
	}
	return out
}

// PromptState is an allowlisted projection of a broker record, never model text.
// It deliberately excludes arguments, user answers, credentials and descriptions.
type PromptState struct {
	ID         string `json:"id"`
	Kind       string `json:"kind,omitempty"`
	Status     string `json:"status,omitempty"`
	ToolCallID string `json:"tool_call_id,omitempty"`
	Service    string `json:"service,omitempty"`
	Tool       string `json:"tool,omitempty"`
	Decision   string `json:"decision,omitempty"`
}

// RuntimeNotice is internal model context, separate from tool output and final answers.
type RuntimeNotice struct {
	Type           string `json:"type"`
	Source         string `json:"source"`
	Task           string `json:"task,omitempty"`
	RunID          string `json:"run_id,omitempty"`
	Sequence       int64  `json:"sequence"`
	PromptID       string `json:"prompt_id,omitempty"`
	PromptKind     string `json:"prompt_kind,omitempty"`
	ToolCallID     string `json:"tool_call_id,omitempty"`
	Service        string `json:"service,omitempty"`
	Tool           string `json:"tool,omitempty"`
	Decision       string `json:"decision,omitempty"`
	ExecutionState string `json:"execution_state,omitempty"`
	Message        string `json:"message,omitempty"`
}

// Prompt transitions enter the mailbox exactly once per state change. A resolved
// prompt only queues a continuation; it does not establish tool or task success.
func publishPromptState(g *Group, m *Member, r *Run, kind string) {
	g.NextSequence++
	notice := RuntimeNotice{
		Type: "prompt_required", Source: "runtime", Task: m.Name,
		RunID: r.ID, Sequence: g.NextSequence, PromptID: r.PromptID, ExecutionState: "waiting",
	}
	if kind == "resumed" {
		notice.Type, notice.ExecutionState = "prompt_resolved", "queued"
	}
	if p := r.Prompt; p != nil && p.ID == r.PromptID {
		notice.PromptKind, notice.ToolCallID, notice.Service, notice.Tool = p.Kind, p.ToolCallID, p.Service, p.Tool
		if p.Kind == "tool_approval" {
			notice.Type = "approval_required"
			if kind == "resumed" {
				notice.Type = "approval_resolved"
			}
		}
		if kind == "resumed" {
			notice.Decision = p.Decision
		}
	}
	content, _ := json.Marshal(notice)
	g.Events = append(
		g.Events,
		Event{Sequence: g.NextSequence, From: m.Name, RunID: r.ID, Kind: kind, Content: string(content)},
	)
}
