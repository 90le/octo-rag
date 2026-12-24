package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"strings"

	"github.com/Tencent/WeKnora/internal/agent/collaboration"
	"github.com/Tencent/WeKnora/internal/types"
)

// The adapter validates the native actor and conversation before invoking
// these callbacks. A retained callback cannot re-open an ended delegation or
// target a new one in the same chat.
func (s *AgentCollaboration) channelControl(scope collaboration.Scope) types.ChannelCollaborationControl {
	stop := func(ctx context.Context, cause error) error {
		t := s.channelTurn(scope)
		if err := s.authorizeChannel(ctx, t); err != nil {
			return err
		}
		return s.releaseChannel(t, true, cause)
	}
	control := func(ctx context.Context, requestID, taskID, runID, action string, version int64, idempotent bool) error {
		if action != "pause" && action != "resume" && action != "retry" {
			return collaboration.ErrInvalidControl
		}
		if idempotent && (strings.TrimSpace(requestID) == "" || len(requestID) > 512 || strings.ContainsRune(requestID, 0)) {
			return collaboration.ErrInvalidControl
		}
		t := s.channelTurn(scope)
		if err := s.authorizeChannel(ctx, t); err != nil {
			return err
		}
		if idempotent {
			return s.Runtime.ApplyControl(t.parent.Context(ctx), scope, collaboration.ControlCommand{
				RequestID: requestID, TaskID: taskID, RunID: runID, Action: action, Expected: version,
			})
		}
		return s.Runtime.ControlAtVersion(t.parent.Context(ctx), scope, taskID, runID, action, "", version)
	}
	return types.ChannelCollaborationControl{
		ReadUsage: func(ctx context.Context) *types.CollaborationUsage {
			g, err := s.Runtime.Store.Read(ctx, scope)
			if err != nil || g.Scope != scope || !s.Runtime.IsLocal(g) {
				return nil
			}
			return g.OwnerUsage()
		},
		Control: func(ctx context.Context, taskID, runID, action string, version int64) error {
			return control(ctx, "", taskID, runID, action, version, false)
		},
		ControlWithRequestID: func(ctx context.Context, requestID, taskID, runID, action string, version int64) error {
			return control(ctx, requestID, taskID, runID, action, version, true)
		},
		Stop:      func(ctx context.Context) error { return stop(ctx, nil) },
		AdminStop: func(ctx context.Context) error { return stop(ctx, collaboration.ErrChannelAdminStop) },
		Revise: func(ctx context.Context, cmd types.ChannelGoalRevision) error {
			if strings.TrimSpace(cmd.RequestID) == "" || len(cmd.RequestID) > 512 || len(cmd.Keep) > types.MaxCollaborationMembers ||
				len(cmd.Affected) > 64 || len(cmd.Keep) > 0 && len(cmd.Affected) > 0 {
				return collaboration.ErrInvalidControl
			}
			t := s.channelTurn(scope)
			if err := s.authorizeChannel(ctx, t); err != nil {
				return err
			}
			parentCtx := t.parent.Context(ctx)
			digest := sha256.Sum256([]byte(cmd.RequestID))
			revision := collaboration.GoalRevision{
				RequestID: hex.EncodeToString(digest[:]), Expected: cmd.Expected, Goal: cmd.Goal, NoFiles: cmd.NoFiles,
			}
			for _, ref := range cmd.Keep {
				revision.Keep = append(revision.Keep, collaboration.RunRef{TaskID: ref.TaskID, RunID: ref.RunID})
			}
			if len(cmd.Affected) > 0 {
				g, err := s.Runtime.ReadParent(parentCtx, scope, t.parent.ParentOwner)
				if err != nil {
					return err
				}
				seen := make(map[string]bool, len(cmd.Affected))
				for _, ref := range cmd.Affected {
					if ref.TaskID == "" || ref.RunID == "" {
						return collaboration.ErrInvalidControl
					}
					stepID := ""
					for id, step := range g.PlanSteps {
						if step != nil && step.MemberID == ref.TaskID && step.RunID == ref.RunID {
							if stepID != "" && stepID != id {
								return collaboration.ErrConflict
							}
							stepID = id
						}
					}
					if stepID == "" {
						return collaboration.ErrConflict
					}
					if !seen[stepID] {
						seen[stepID] = true
						revision.Affected = append(revision.Affected, stepID)
					}
				}
			}
			return s.Runtime.ReviseGoals(parentCtx, scope, revision)
		},
		Supplement: func(ctx context.Context, requestID, content string) error {
			if strings.TrimSpace(requestID) == "" {
				return collaboration.ErrInvalidControl
			}
			t := s.channelTurn(scope)
			if err := s.authorizeChannel(ctx, t); err != nil {
				return err
			}
			digest := sha256.Sum256([]byte(requestID))
			return s.Runtime.Supplement(t.parent.Context(ctx), scope, hex.EncodeToString(digest[:]), content)
		},
	}
}

// Return true even for a lost capability so no native status ever falls
// through to Web SSE. An adapter may further coalesce and redact updates.
func (s *AgentCollaboration) publishChannelStatus(_ context.Context, g *collaboration.Group) bool {
	if g == nil || (g.LocalOwner == "" && !isChannelCollaborationScope(g.Scope)) {
		return false
	}
	t := s.channelTurn(g.Scope)
	if t == nil || !s.Runtime.IsLocal(g) || t.parent.ParentOwner != g.ParentOwner ||
		t.capability.Progress == nil || (len(g.Members) == 0 && g.StopReason != "no_progress") {
		return true
	}
	for {
		seen := t.revision.Load()
		if g.Revision <= seen {
			return true
		}
		if t.revision.CompareAndSwap(seen, g.Revision) {
			break
		}
	}
	status := types.ChannelCollaborationStatus{GroupID: g.Scope.ID, Revision: g.Revision, PlanRevision: g.PlanRevision}
	started := make(map[string]bool, len(g.Members))
	for _, member := range g.Members {
		for _, run := range member.Runs {
			if run.Attempt > 0 {
				started[member.ID] = true
				break
			}
		}
	}
	view := g.StatusView()
	if view.FirstIssue != nil {
		status.FirstIssue = view.FirstIssue.Code
	}
	status.StopReason = view.StopReason
	for _, task := range view.Tasks {
		item := types.ChannelCollaborationTask{
			ID: task.ID, RunID: task.RunID, Failure: task.Error, Name: task.Name, Started: started[task.ID], Status: task.Status,
		}
		for _, action := range task.Actions {
			if action == "pause" || action == "resume" || action == "retry" {
				item.ControlVersion = task.ControlVersion
				item.ControlAction = action
				break
			}
		}
		if task.Progress != nil {
			item.Phase = task.Progress.Phase
			item.ToolName = task.Progress.ToolName
		}
		status.Tasks = append(status.Tasks, item.Public(t.capability.RoleLabel))
	}
	if (len(status.Tasks) > 0 || status.StopReason == "no_progress") && t.live.Err() == nil {
		t.capability.Progress(status)
	}
	return true
}
