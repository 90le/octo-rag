package service

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/Tencent/WeKnora/internal/agent/collaboration"
	"github.com/Tencent/WeKnora/internal/application/repository"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
)

func webCollaborationFixture(t *testing.T) (
	*WebCollaborationControls, context.Context, collaboration.Scope, collaboration.TaskStatus,
) {
	t.Helper()
	s, _, _, ctx := collaborationService(t)
	ctx = types.WithPrincipalAuthSource(ctx, types.AuthSourceWeb)
	require.NoError(t, s.db.Exec(
		"CREATE TABLE im_channel_sessions (session_id TEXT, platform TEXT, deleted_at DATETIME)",
	).Error)
	parent := &types.Session{TenantID: 7, UserID: "u", OwnerAuthSource: types.AuthSourceWeb}
	require.NoError(t, s.db.Create(parent).Error)
	scope := collaboration.Scope{TenantID: 7, UserID: "u", SessionID: parent.ID, ID: uuid.NewString()}
	require.NoError(t, s.Runtime.Store.Ensure(ctx, scope))
	config := `{"agent":{"name":"Reader","system_prompt":"PRIVATE_PROMPT"}}`
	task, err := s.Runtime.Spawn(ctx, scope, "spawn", "reader", "a", config, "PRIVATE_QUERY")
	require.NoError(t, err)
	w := NewWebCollaborationControls(s, repository.NewSessionRepository(s.db))
	view, err := w.CollaborationSnapshot(ctx, parent.ID, scope.ID)
	require.NoError(t, err)
	require.Len(t, view.Tasks, 1)
	require.Equal(t, task, view.Tasks[0].ID)
	require.Equal(t, "Reader", view.Tasks[0].DisplayName)
	return w, ctx, scope, view.Tasks[0]
}

func webTaskAction(task collaboration.TaskStatus, action string) CollaborationTaskControl {
	return CollaborationTaskControl{RunID: task.RunID, Action: action, ControlVersion: &task.ControlVersion}
}

func TestWebGroupCancelFencesSnapshotAndStopsAllMembers(t *testing.T) {
	w, ctx, scope, _ := webCollaborationFixture(t)
	view, err := w.CollaborationSnapshot(ctx, scope.SessionID, scope.ID)
	require.NoError(t, err)
	require.True(t, view.CanCancel)
	_, err = w.service.Runtime.Spawn(ctx, scope, "second", "reviewer", "b", "{}", "review")
	require.NoError(t, err)
	_, err = w.CancelCollaborationGroup(ctx, scope.SessionID, scope.ID, view.Revision)
	require.ErrorIs(t, err, collaboration.ErrConflict)
	current, err := w.CollaborationSnapshot(ctx, scope.SessionID, scope.ID)
	require.NoError(t, err)
	require.True(t, current.CanCancel)
	result, err := w.CancelCollaborationGroup(ctx, scope.SessionID, scope.ID, current.Revision)
	require.NoError(t, err)
	require.Equal(t, "cancelled", result.Status)
	require.False(t, result.CanCancel)
	require.False(t, result.CanReviseGoals)
	require.Len(t, result.Tasks, 2)
	for _, task := range result.Tasks {
		require.Equal(t, "cancelled", task.Status)
		require.Empty(t, task.Actions)
	}
	repeated, err := w.CancelCollaborationGroup(ctx, scope.SessionID, scope.ID, current.Revision)
	require.NoError(t, err)
	require.Equal(t, result.Revision, repeated.Revision)
	require.Equal(t, "cancelled", repeated.Status)
}

func TestCollaborationControlsFenceCommandsAndPublishCommittedState(t *testing.T) {
	w, ctx, scope, task := webCollaborationFixture(t)
	streams := &statusStreams{}
	w.service.BindRecovery(nil, nil, streams)
	apply := func(cmd CollaborationTaskControl) (collaboration.StatusSnapshot, error) {
		return w.ControlCollaborationTask(ctx, scope.SessionID, scope.ID, task.ID, cmd)
	}
	pause := webTaskAction(task, "pause")
	view, err := apply(pause)
	require.NoError(t, err)
	require.Equal(t, "paused", view.Tasks[0].Status)
	require.Equal(t, task.RunID, view.Tasks[0].RunID)
	require.Len(t, streams.events, 1)
	require.Equal(t, view.Status, streams.events[0].Data["status"])
	require.Equal(t, view.Revision, streams.events[0].Data["revision"])
	require.Equal(t, view.Tasks, streams.events[0].Data["tasks"])
	_, err = apply(pause)
	require.ErrorIs(t, err, collaboration.ErrConflict)

	view, err = apply(webTaskAction(view.Tasks[0], "resume"))
	require.NoError(t, err)
	require.Equal(t, "queued", view.Tasks[0].Status)
	_, err = apply(pause) // stale despite the same status and run ID
	require.ErrorIs(t, err, collaboration.ErrConflict)
	require.Len(t, streams.events, 2)

	require.NoError(t, w.service.Runtime.Store.Change(ctx, scope, func(g *collaboration.Group) error {
		run := g.Members[0].Runs[0]
		run.State, run.RetrySafe, run.Attempt = "failed", true, 1
		return nil
	}))
	retry := webTaskAction(view.Tasks[0], "retry")
	view, err = apply(retry)
	require.NoError(t, err)
	require.NotEqual(t, task.RunID, view.Tasks[0].RunID)
	require.Equal(t, "queued", view.Tasks[0].Status)
	_, err = apply(retry)
	require.ErrorIs(t, err, collaboration.ErrConflict)

	takeover := webTaskAction(view.Tasks[0], "takeover")
	takeover.Content = "PRIVATE_MANUAL_RESULT"
	view, err = apply(takeover)
	require.NoError(t, err)
	require.Equal(t, "taken_over", view.Tasks[0].Status)
	_, err = apply(takeover)
	require.ErrorIs(t, err, collaboration.ErrConflict)
	g, err := w.service.Runtime.Store.Read(ctx, scope)
	require.NoError(t, err)
	require.Len(t, g.Events, 1)
	require.Contains(t, g.Events[0].Content, takeover.Content)
	require.Len(t, g.Members[0].Runs, 2)
	data, err := json.Marshal(streams.events)
	require.NoError(t, err)
	require.NotContains(t, string(data), "PRIVATE_")
}

func TestCollaborationControlsRequestIDReplaysAndRechecksPermission(t *testing.T) {
	w, ctx, scope, task := webCollaborationFixture(t)
	streams := &statusStreams{}
	w.service.BindRecovery(nil, nil, streams)
	cmd := webTaskAction(task, "pause")
	cmd.RequestID = uuid.NewString()
	first, err := w.ControlCollaborationTask(ctx, scope.SessionID, scope.ID, task.ID, cmd)
	require.NoError(t, err)
	require.Equal(t, "paused", first.Tasks[0].Status)
	require.Len(t, streams.events, 1)

	second, err := w.ControlCollaborationTask(ctx, scope.SessionID, scope.ID, task.ID, cmd)
	require.NoError(t, err)
	require.Equal(t, first.Revision, second.Revision)
	require.Equal(t, first.Tasks[0].ControlVersion, second.Tasks[0].ControlVersion)
	require.Len(t, streams.events, 1)

	changed := cmd
	changed.Action = "resume"
	_, err = w.ControlCollaborationTask(ctx, scope.SessionID, scope.ID, task.ID, changed)
	require.ErrorIs(t, err, collaboration.ErrConflict)

	for _, requestID := range []string{" ", strings.Repeat("x", 513), "a\x00b"} {
		bad := webTaskAction(first.Tasks[0], "resume")
		bad.RequestID = requestID
		_, err = w.ControlCollaborationTask(ctx, scope.SessionID, scope.ID, task.ID, bad)
		require.ErrorIs(t, err, collaboration.ErrInvalidControl)
	}

	w.service.members = &collaborationMembers{active: false}
	_, err = w.ControlCollaborationTask(ctx, scope.SessionID, scope.ID, task.ID, cmd)
	require.ErrorIs(t, err, collaboration.ErrScope)
	_, err = w.ReviseCollaborationGoals(ctx, scope.SessionID, scope.ID, collaboration.GoalRevision{
		RequestID: uuid.NewString(), Expected: first.PlanRevision, Goal: "narrow",
		Keep: []collaboration.RunRef{{TaskID: task.ID, RunID: task.RunID}}, NoFiles: true,
	})
	require.ErrorIs(t, err, collaboration.ErrScope)
	w.service.members = &collaborationMembers{active: true}
}

func TestCollaborationControlsRejectForeignAndRevokedScopes(t *testing.T) {
	w, ctx, scope, task := webCollaborationFixture(t)
	pause := webTaskAction(task, "pause")
	denied := func(ctx context.Context, sessionID, groupID string) {
		t.Helper()
		view, err := w.CollaborationSnapshot(ctx, sessionID, groupID)
		require.ErrorIs(t, err, collaboration.ErrScope)
		require.Empty(t, view.Tasks)
		_, err = w.CancelCollaborationGroup(ctx, sessionID, groupID, 1)
		require.ErrorIs(t, err, collaboration.ErrScope)
		_, err = w.ControlCollaborationTask(ctx, sessionID, groupID, task.ID, pause)
		require.ErrorIs(t, err, collaboration.ErrScope)
	}
	denied(ctx, uuid.NewString(), scope.ID)
	denied(ctx, scope.SessionID, uuid.NewString())
	otherAdmin := types.WithPrincipal(ctx, types.Principal{Type: types.PrincipalWebUser, ID: "other"})
	otherAdmin = context.WithValue(otherAdmin, types.UserIDContextKey, "other")
	otherAdmin = context.WithValue(otherAdmin, types.TenantRoleContextKey, types.TenantRoleOwner)
	otherAdmin = types.WithCaller(otherAdmin, types.Caller{TenantID: 7, UserID: "other", Role: types.TenantRoleOwner})
	for _, other := range []context.Context{
		otherAdmin,
		types.WithExecutionTenant(ctx, 8),
		types.WithCaller(ctx, types.Caller{TenantID: 8, UserID: "u", Role: types.TenantRoleOwner}),
		types.WithPrincipal(ctx, types.Principal{Type: types.PrincipalWebUser, ID: "other"}),
		types.WithPrincipal(ctx, types.Principal{Type: types.PrincipalIMUser, ID: "u"}),
		types.WithPrincipal(ctx, types.Principal{Type: types.PrincipalWebUser, ID: "u", ActingVia: "automation:a"}),
		types.WithPrincipalAuthSource(ctx, types.AuthSourceIM),
		types.WithIMKnowledgeScope(ctx, nil),
		types.WithTenantAPIKeyScope(ctx, types.TenantAPIKeyScope{KeyID: 7, FullAccess: true}),
		types.WithAuditAgentAction(ctx, types.AuditAgentAction{SessionID: scope.SessionID}),
		context.WithValue(ctx, types.UserIDContextKey, "other"),
		context.WithValue(ctx, types.PrincipalContextKey, types.Principal{}),
	} {
		denied(other, scope.SessionID, scope.ID)
		rows, err := w.service.HistoryStatuses(other, scope.SessionID, []string{scope.ID})
		require.NoError(t, err)
		require.Empty(t, rows)
	}
	_, err := w.ControlCollaborationTask(ctx, scope.SessionID, scope.ID, uuid.NewString(), pause)
	require.ErrorIs(t, err, collaboration.ErrScope)
	missing := pause
	missing.ControlVersion = nil
	_, err = w.ControlCollaborationTask(ctx, scope.SessionID, scope.ID, task.ID, missing)
	require.ErrorIs(t, err, collaboration.ErrInvalidControl)

	w.service.users = &collaborationUsers{active: false}
	denied(ctx, scope.SessionID, scope.ID)
	w.service.users = &collaborationUsers{active: true}
	w.service.members = &collaborationMembers{active: false}
	denied(ctx, scope.SessionID, scope.ID)
	w.service.members = &collaborationMembers{active: true}

	for _, tc := range []struct{ column, value, original string }{
		{"user_id", "", "u"},
		{"user_id", "other", "u"},
		{"owner_auth_source", types.AuthSourceIM, types.AuthSourceWeb},
		{"owner_auth_source", types.AuthSourceInternal, types.AuthSourceWeb},
		{"kind", types.SessionKindAutomation, ""},
		{"kind", types.SessionKindAgentDelegated, ""},
		{"description", types.EmbedSessionMarkerPrefix + "x", ""},
	} {
		db := w.service.db.Model(&types.Session{}).Where("id = ?", scope.SessionID)
		require.NoError(t, db.UpdateColumn(tc.column, tc.value).Error)
		denied(ctx, scope.SessionID, scope.ID)
		require.NoError(t, db.UpdateColumn(tc.column, tc.original).Error)
	}
	_, err = w.CollaborationSnapshot(ctx, scope.SessionID, scope.ID)
	require.NoError(t, err)
	require.NoError(t, w.service.db.Exec(
		"INSERT INTO im_channel_sessions VALUES (?, 'octo', CURRENT_TIMESTAMP)", scope.SessionID,
	).Error)
	denied(ctx, scope.SessionID, scope.ID)
	g, err := w.service.Runtime.Store.Read(ctx, scope)
	require.NoError(t, err)
	require.Equal(t, "queued", g.StatusView().Tasks[0].Status)
}

func TestCollaborationControlsConcurrentTakeoverPublishesOnce(t *testing.T) {
	w, ctx, scope, task := webCollaborationFixture(t)
	cmd := webTaskAction(task, "takeover")
	cmd.Content = "manual result"
	start := make(chan struct{})
	results := make(chan error, 2)
	for range 2 {
		go func() {
			<-start
			_, err := w.ControlCollaborationTask(ctx, scope.SessionID, scope.ID, task.ID, cmd)
			results <- err
		}()
	}
	close(start)
	first, second := <-results, <-results
	if first != nil {
		first, second = second, first
	}
	require.NoError(t, first)
	require.ErrorIs(t, second, collaboration.ErrConflict)
	g, err := w.service.Runtime.Store.Read(ctx, scope)
	require.NoError(t, err)
	require.Len(t, g.Events, 1)
	require.Equal(t, "taken_over", g.Events[0].Kind)
}

func TestCollaborationControlsDoNotSupersedeApprovalsOrReplayTools(t *testing.T) {
	w, ctx, scope, task := webCollaborationFixture(t)
	change := func(fn func(*collaboration.Group, *collaboration.Run)) {
		t.Helper()
		require.NoError(t, w.service.Runtime.Store.Change(ctx, scope, func(g *collaboration.Group) error {
			fn(g, g.Members[0].Runs[0])
			return nil
		}))
	}
	denied := func(action string, want error) {
		t.Helper()
		cmd := webTaskAction(task, action)
		if action == "takeover" {
			cmd.Content = "manual answer"
		}
		_, err := w.ControlCollaborationTask(ctx, scope.SessionID, scope.ID, task.ID, cmd)
		require.ErrorIs(t, err, want)
	}
	change(func(_ *collaboration.Group, run *collaboration.Run) { run.PromptID = "open-approval" })
	for _, action := range []string{"pause", "resume", "retry", "takeover"} {
		denied(action, collaboration.ErrConflict)
	}
	change(func(_ *collaboration.Group, run *collaboration.Run) {
		run.PromptID, run.ToolStarted = "", true
	})
	denied("takeover", collaboration.ErrConflict)
	change(func(_ *collaboration.Group, run *collaboration.Run) {
		run.State, run.Attempt, run.RetrySafe = "failed", 1, true
	})
	denied("retry", collaboration.ErrConflict)
	change(func(g *collaboration.Group, _ *collaboration.Run) { g.InputBytes = (512 << 10) - 1 })
	denied("takeover", collaboration.ErrHistoryLimit)
	g, err := w.service.Runtime.Store.Read(ctx, scope)
	require.NoError(t, err)
	require.Empty(t, g.Events)
	require.Len(t, g.Members[0].Runs, 1)
}

type webControlAdminMembers struct{ interfaces.TenantMemberService }

func (webControlAdminMembers) GetMembership(context.Context, string, uint64) (*types.TenantMember, error) {
	return &types.TenantMember{Status: types.TenantMemberStatusActive, Role: types.TenantRoleAdmin}, nil
}

func TestOwnerCollaborationTotalsStayOutOfHistory(t *testing.T) {
	w, ctx, scope, _ := webCollaborationFixture(t)
	require.NoError(t, w.service.Runtime.Store.Change(ctx, scope, func(g *collaboration.Group) error {
		g.ModelAccount = &collaboration.ModelAccount{Limit: 10, Attempts: []collaboration.ModelAttempt{
			{Purpose: "summary", ModelID: "PRIVATE_MODEL", Finished: true, Usage: &collaboration.Usage{TotalTokens: 70}},
		}}
		return nil
	}))
	view, err := w.CollaborationSnapshot(ctx, scope.SessionID, scope.ID)
	require.NoError(t, err)
	require.NotNil(t, view.ModelUsage)
	require.EqualValues(t, 70, view.ModelUsage.Summary.TotalTokens)
	require.Nil(t, view.Tasks[0].Usage)
	rows, err := w.service.HistoryStatuses(ctx, scope.SessionID, []string{scope.ID})
	require.NoError(t, err)
	raw, err := json.Marshal(rows)
	require.NoError(t, err)
	require.NotContains(t, string(raw), "model_usage")
	other := types.WithCaller(ctx, types.Caller{UserID: "other", TenantID: scope.TenantID, Role: types.TenantRoleViewer})
	other = context.WithValue(other, types.UserIDContextKey, "other")
	_, err = w.CollaborationSnapshot(other, scope.SessionID, scope.ID)
	require.Error(t, err)
}

func TestCollaborationControlsUsageOnlyForCurrentWorkspaceAdmin(t *testing.T) {
	w, ctx, scope, task := webCollaborationFixture(t)
	admin := types.WithCaller(ctx, types.Caller{UserID: "u", TenantID: 7, Role: types.TenantRoleAdmin})
	admin = context.WithValue(admin, types.TenantRoleContextKey, types.TenantRoleAdmin)
	require.NoError(t, w.service.Runtime.Store.Change(ctx, scope, func(g *collaboration.Group) error {
		g.Config = &types.CollaborationConfig{Members: []types.CollaborationMember{{
			Name: "reader", Pricing: &types.CollaborationPricing{Currency: "CNY", InputPerMillion: 2, OutputPerMillion: 4},
		}}}
		g.Members[0].Runs[0].Result.Usage = &collaboration.Usage{PromptTokens: 30, CompletionTokens: 10}
		return nil
	}))
	snapshot := func(ctx context.Context) collaboration.TaskStatus {
		t.Helper()
		view, err := w.CollaborationSnapshot(ctx, scope.SessionID, scope.ID)
		require.NoError(t, err)
		require.Len(t, view.Tasks, 1)
		return view.Tasks[0]
	}
	require.Nil(t, snapshot(admin).Usage, "request role alone cannot elevate current membership")
	w.service.members = webControlAdminMembers{}
	require.Nil(t, snapshot(ctx).Usage, "membership alone cannot elevate request role")
	usage := snapshot(admin).Usage
	require.NotNil(t, usage)
	require.Equal(t, 40, usage.TotalTokens)
	require.NotNil(t, usage.EstimatedCost)
	require.InDelta(t, 0.0001, *usage.EstimatedCost, 1e-10)
	require.Equal(t, "CNY", usage.Currency)

	streams := &statusStreams{}
	w.service.BindRecovery(nil, nil, streams)
	view, err := w.ControlCollaborationTask(admin, scope.SessionID, scope.ID, task.ID, webTaskAction(task, "pause"))
	require.NoError(t, err)
	require.Equal(t, usage, view.Tasks[0].Usage)
	require.Len(t, streams.events, 1)
	rows, err := w.service.HistoryStatuses(admin, scope.SessionID, []string{scope.ID})
	require.NoError(t, err)
	require.Contains(t, rows, scope.ID)
	for _, projected := range []any{streams.events[0].Data, rows[scope.ID], snapshot(ctx)} {
		data, err := json.Marshal(projected)
		require.NoError(t, err)
		require.Contains(t, string(data), "paused")
		for _, private := range []string{"PRIVATE_", "usage", "tokens", "estimated_cost", "pricing", "CNY"} {
			require.NotContains(t, string(data), private)
		}
	}
}

func TestCollaborationControlsDoNotReplayChannelGroupsOrCrossScopes(t *testing.T) {
	for _, mode := range []string{"channel", "foreign"} {
		t.Run(mode, func(t *testing.T) {
			w, ctx, scope, task := webCollaborationFixture(t)
			streams := &statusStreams{}
			w.service.BindRecovery(nil, nil, streams)
			old, err := w.service.Runtime.Store.Read(ctx, scope)
			require.NoError(t, err)
			require.NoError(t, w.service.Runtime.Store.Change(ctx, scope, func(g *collaboration.Group) error {
				if mode == "channel" {
					g.LocalOwner = "another-runtime"
				} else {
					g.Scope.SessionID = "other-session"
				}
				g.ParentMessageID = "recovered"
				return nil
			}))
			_, err = w.CollaborationSnapshot(ctx, scope.SessionID, scope.ID)
			require.ErrorIs(t, err, collaboration.ErrScope)
			_, err = w.ControlCollaborationTask(ctx, scope.SessionID, scope.ID, task.ID, webTaskAction(task, "pause"))
			require.ErrorIs(t, err, collaboration.ErrScope)
			w.service.publishStatus(ctx, old)
			require.Empty(t, streams.events)
			rows, err := w.service.HistoryStatuses(ctx, scope.SessionID, []string{scope.ID, "recovered"})
			require.NoError(t, err)
			require.Empty(t, rows)
		})
	}
}
