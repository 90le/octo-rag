package service

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/Tencent/WeKnora/internal/agent/collaboration"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

func TestWebGoalRevisionChecksOwnerAndPublishesVersion(t *testing.T) {
	w, ctx, s, task := webCollaborationFixture(t)
	streams := &statusStreams{}
	w.service.BindRecovery(nil, nil, streams)
	cmd := collaboration.GoalRevision{
		RequestID: uuid.NewString(), Goal: "PRIVATE_REVISED_GOAL",
		Keep: []collaboration.RunRef{{TaskID: task.ID, RunID: task.RunID}}, NoFiles: true,
	}
	for _, other := range []context.Context{
		types.WithExecutionTenant(ctx, 8),
		types.WithPrincipal(ctx, types.Principal{Type: types.PrincipalWebUser, ID: "other"}),
		types.WithPrincipalAuthSource(ctx, types.AuthSourceIM),
	} {
		_, err := w.ReviseCollaborationGoals(other, s.SessionID, s.ID, cmd)
		require.ErrorIs(t, err, collaboration.ErrScope)
	}
	for range 2 {
		view, err := w.ReviseCollaborationGoals(ctx, s.SessionID, s.ID, cmd)
		require.NoError(t, err)
		require.EqualValues(t, 1, view.PlanRevision)
		require.Equal(t, task.RunID, view.Tasks[0].RunID)
	}
	require.Len(t, streams.events, 1)
	require.EqualValues(t, 1, streams.events[0].Data["plan_revision"])
	payload, err := json.Marshal(streams.events)
	require.NoError(t, err)
	require.NotContains(t, string(payload), cmd.Goal)
	_, err = w.ControlCollaborationTask(ctx, s.SessionID, s.ID, task.ID, webTaskAction(task, "pause"))
	require.ErrorIs(t, err, collaboration.ErrConflict)
}

func TestChannelGoalRevisionAndDeliveryShareAuthoritativeScope(t *testing.T) {
	f := newChannelTestTurn(t)
	turn := f.attach(t)
	s := f.scope
	db := f.service.db
	require.NotNil(t, f.control.Revise)
	cmd := types.ChannelGoalRevision{RequestID: "source-message", Goal: "private update", NoFiles: true}
	require.NoError(t, f.control.Revise(f.ctx, cmd))
	require.NoError(t, f.control.Revise(f.ctx, cmd))
	g, err := ReadChannelGoals(f.ctx, db, s.SessionID, s.ID)
	require.NoError(t, err)
	require.EqualValues(t, 1, g.PlanRevision)
	require.False(t, g.FilesAllowed())
	before := *f.capability
	before.ThreadID = "another"
	foreign := types.WithChannelCollaboration(f.ctx, &before)
	_, err = ReadChannelGoals(foreign, db, s.SessionID, s.ID)
	require.ErrorIs(t, err, collaboration.ErrScope)
	reply := collaboration.GoalReceipt{Ordinal: -1, Digest: strings.Repeat("b", 64)}
	_, err = ClaimChannelDelivery(f.ctx, db, s.SessionID, s.ID, 1, reply)
	require.ErrorIs(t, err, collaboration.ErrConflict)
	events, err := turn.parent.Poll(f.ctx)
	require.NoError(t, err)
	require.Len(t, events, 1)
	require.Contains(t, events[0].Content, cmd.Goal)
	done, err := f.service.Runtime.Finish(turn.parent.Context(f.ctx), s, g.NextSequence)
	require.NoError(t, err)
	require.True(t, done)
	_, err = ClaimChannelDelivery(f.ctx, db, s.SessionID, s.ID, 0, reply)
	require.ErrorIs(t, err, collaboration.ErrConflict)
	closeClaim, err := ClaimChannelDelivery(f.ctx, db, s.SessionID, s.ID, 1, reply)
	require.NoError(t, err)
	require.NoError(t, closeClaim("sent"))
	_, err = ClaimChannelDelivery(f.ctx, db, s.SessionID, s.ID, 1, reply)
	require.ErrorIs(t, err, collaboration.ErrConflict)
	require.True(t, f.group(t).ReviewGoals(nil).Complete)
	f.revoked.Store(true)
	_, err = ReadChannelGoals(f.ctx, db, s.SessionID, s.ID)
	require.ErrorIs(t, err, collaboration.ErrScope)
	require.ErrorIs(t, ReconcileChannelDelivery(f.ctx, db, s.SessionID, s.ID, reply), collaboration.ErrScope)
}

func TestChannelGoalRevisionRechecksPermissionBeforeMutation(t *testing.T) {
	f := newChannelTestTurn(t)
	f.attach(t)
	m := f.group(t).Members[0]
	cmd := types.ChannelGoalRevision{
		RequestID: "question", Goal: "narrow",
		Keep: []types.ChannelRunRef{{TaskID: m.ID, RunID: m.Runs[0].ID}},
	}
	require.NoError(t, f.control.Revise(f.ctx, cmd))
	g := f.group(t)
	require.True(t, g.AcceptsRun(m.ID, m.Runs[0].ID))
	// A new ticket after authorized restart does not invalidate the same assignment.
	g.Members[0].ConfigJSON = "replacement"
	require.True(t, g.AcceptsRun(m.ID, m.Runs[0].ID))
	f.revoked.Store(true)
	cmd.RequestID, cmd.Expected = "again", 1
	require.ErrorIs(t, f.control.Revise(f.ctx, cmd), collaboration.ErrScope)
	require.EqualValues(t, 1, f.group(t).PlanRevision)
}
