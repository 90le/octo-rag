package service

import (
	"context"
	"errors"
	"strings"

	"github.com/Tencent/WeKnora/internal/agent/collaboration"
	"github.com/Tencent/WeKnora/internal/agent/tools"
	apperrors "github.com/Tencent/WeKnora/internal/errors"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
)

// WebCollaborationControls is deliberately separate from the runtime controls
// for trusted channels. The parent must still be the caller's own web session.
type WebCollaborationControls struct {
	service  *AgentCollaboration
	sessions interfaces.SessionRepository
}

// NewWebCollaborationControls binds the owner-scoped repository, avoiding the
// admin-console read fallback and best-effort IM lookup on normal detail reads.
func NewWebCollaborationControls(s *AgentCollaboration, sessions interfaces.SessionRepository) *WebCollaborationControls {
	return &WebCollaborationControls{service: s, sessions: sessions}
}

// CollaborationTaskControl identifies a specific run and the last observed
// user action. Progress updates can advance group revision independently.
type CollaborationTaskControl struct {
	RequestID      string `json:"request_id,omitempty"`
	RunID          string `json:"run_id"`
	ControlVersion *int64 `json:"control_version"`
	Action         string `json:"action"`
	Content        string `json:"content,omitempty"`
}

func collaborationWebCaller(ctx context.Context) (types.Caller, bool) {
	if !types.HasDirectWebPrincipal(ctx) || types.PrincipalAuthSourceFromContext(ctx) != types.AuthSourceWeb {
		return types.Caller{}, false
	}
	id, ok := tools.OperationIdentityFromContext(ctx)
	tenantID, _ := types.TenantIDFromContext(ctx)
	userID, _ := types.UserIDFromContext(ctx)
	if !ok || id.TenantID != tenantID || id.UserID != userID || strings.Contains(userID, ":") {
		return types.Caller{}, false
	}
	return types.CallerFromContext(ctx), true
}

// load checks both permission and provenance on every request. A workspace
// admin sees usage only on their own tasks, after rechecking live membership.
func (w *WebCollaborationControls) load(
	ctx context.Context, sessionID, groupID string,
) (*collaboration.Group, bool, error) {
	caller, ok := collaborationWebCaller(ctx)
	if !ok || sessionID == "" || groupID == "" {
		return nil, false, collaboration.ErrScope
	}
	scope := collaboration.Scope{
		TenantID: caller.TenantID, UserID: caller.UserID, SessionID: sessionID, ID: groupID,
	}
	if isChannelCollaborationScope(scope) {
		return nil, false, collaboration.ErrScope
	}
	session, err := w.sessions.Get(ctx, scope.TenantID, scope.UserID, sessionID)
	if err != nil && !errors.Is(err, apperrors.ErrSessionNotFound) {
		return nil, false, err
	}
	if session == nil || err != nil || session.ID != sessionID || session.TenantID != scope.TenantID ||
		session.UserID != scope.UserID || !types.IsValidSessionKind(session.Kind) || session.IMPlatform != "" ||
		(session.OwnerAuthSource != "" && session.OwnerAuthSource != types.AuthSourceWeb) {
		return nil, false, collaboration.ErrScope
	}
	platform, err := w.sessions.GetIMPlatform(ctx, scope.TenantID, sessionID)
	if err != nil {
		return nil, false, err
	}
	if types.SessionRequiresAdminConsoleRead(session, platform) {
		return nil, false, collaboration.ErrScope
	}
	fresh, err := w.service.workerContext(ctx, scope)
	if err != nil || !types.CallerFromContext(fresh).Role.HasPermission(types.TenantRoleViewer) {
		return nil, false, collaboration.ErrScope
	}
	g, err := w.service.Runtime.Store.Read(ctx, scope)
	if err != nil {
		return nil, false, err
	}
	if g.Scope != scope || g.LocalOwner != "" {
		return nil, false, collaboration.ErrScope
	}
	admin := caller.Role.HasPermission(types.TenantRoleAdmin) &&
		types.TenantRoleFromContext(ctx).HasPermission(types.TenantRoleAdmin) &&
		types.CallerFromContext(fresh).Role.HasPermission(types.TenantRoleAdmin)
	return g, admin, nil
}

// CollaborationSnapshot returns the latest safe view even after a stream ends.
func (w *WebCollaborationControls) CollaborationSnapshot(
	ctx context.Context, sessionID, groupID string,
) (collaboration.StatusSnapshot, error) {
	g, admin, err := w.load(ctx, sessionID, groupID)
	if err != nil {
		return collaboration.StatusSnapshot{}, err
	}
	view := collaborationStatusView(g)
	if admin {
		view = g.NamedStatus(g.StatusViewForAdmin())
	}
	// The load above is scoped to the original owner. Do not add these
	// figures to the shared SSE projection or administrator history.
	view.ModelUsage = g.OwnerUsage()
	return view, nil
}

// CancelCollaborationGroup checks the live session owner both before the
// conditional mutation and before returning a fresh public projection.
func (w *WebCollaborationControls) CancelCollaborationGroup(ctx context.Context, sessionID, groupID string, expected int64) (collaboration.StatusSnapshot, error) {
	g, _, err := w.load(ctx, sessionID, groupID)
	if err != nil {
		return collaboration.StatusSnapshot{}, err
	}
	if err := w.service.Runtime.CancelAtRevision(ctx, g.Scope, expected); err != nil {
		return collaboration.StatusSnapshot{}, err
	}
	return w.CollaborationSnapshot(ctx, sessionID, groupID)
}

// ReviseCollaborationGoals never accepts scope, authority, delivery address
// or new members from the caller. Recheck the owner again before returning.
func (w *WebCollaborationControls) ReviseCollaborationGoals(ctx context.Context, sessionID, groupID string, cmd collaboration.GoalRevision) (collaboration.StatusSnapshot, error) {
	g, _, err := w.load(ctx, sessionID, groupID)
	if err != nil {
		return collaboration.StatusSnapshot{}, err
	}
	if err := w.service.Runtime.ReviseGoals(ctx, g.Scope, cmd); err != nil {
		return collaboration.StatusSnapshot{}, err
	}
	return w.CollaborationSnapshot(ctx, sessionID, groupID)
}

// ControlCollaborationTask cannot answer an approval or start a new group.
// The runtime revalidates action, run and control version inside its CAS.
func (w *WebCollaborationControls) ControlCollaborationTask(
	ctx context.Context, sessionID, groupID, taskID string, cmd CollaborationTaskControl,
) (collaboration.StatusSnapshot, error) {
	if cmd.ControlVersion == nil || *cmd.ControlVersion < 0 || taskID == "" || cmd.RunID == "" ||
		(cmd.RequestID != "" && (len(cmd.RequestID) > 512 || strings.TrimSpace(cmd.RequestID) == "" || strings.ContainsRune(cmd.RequestID, 0))) {
		return collaboration.StatusSnapshot{}, collaboration.ErrInvalidControl
	}
	g, _, err := w.load(ctx, sessionID, groupID)
	if err != nil {
		return collaboration.StatusSnapshot{}, err
	}
	if cmd.RequestID != "" {
		err = w.service.Runtime.ApplyControl(ctx, g.Scope, collaboration.ControlCommand{
			RequestID: cmd.RequestID, TaskID: taskID, RunID: cmd.RunID, Action: cmd.Action, Content: cmd.Content, Expected: *cmd.ControlVersion,
		})
	} else {
		err = w.service.Runtime.ControlAtVersion(ctx, g.Scope, taskID, cmd.RunID, cmd.Action, cmd.Content, *cmd.ControlVersion)
	}
	if err != nil {
		return collaboration.StatusSnapshot{}, err
	}
	return w.CollaborationSnapshot(ctx, sessionID, groupID)
}
