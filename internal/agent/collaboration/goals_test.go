package collaboration

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

func goalFixture(t *testing.T, names ...string) (*Runtime, Scope, []RunRef) {
	t.Helper()
	s, scope := testStore(t)
	r := New(s, nil)
	var reqs []SpawnRequest
	for _, name := range names {
		reqs = append(reqs, SpawnRequest{Key: name, Name: name, Query: "assignment " + name})
	}
	_, err := r.SpawnBatch(t.Context(), scope, reqs)
	require.NoError(t, err)
	var refs []RunRef
	for _, m := range read(t, s, scope).Members {
		refs = append(refs, RunRef{TaskID: m.ID, RunID: current(m).ID})
	}
	return r, scope, refs
}

func goalResult(g *Group, m *Member, hashes ...string) {
	v := current(m)
	v.State = "succeeded"
	v.Result = Result{Answer: "verified " + m.Name, MessageID: v.ID}
	for _, hash := range hashes {
		v.Result.Artifacts = append(v.Result.Artifacts, types.MessageArtifact{
			FileName: "example.pdf", URL: "resource://" + hash[:22], ContentHash: hash, FileSize: 42,
		})
	}
	publish(g, m, v)
	v.Result.Answer = ""
}

func TestGoalRevisionNarrowsAndSurvivesRestart(t *testing.T) {
	ctx := t.Context()
	r, scope, refs := goalFixture(t, "first", "second", "table", "export")
	s := r.Store
	require.NoError(t, s.Change(ctx, scope, func(g *Group) error {
		g.RootQuery = "compare and export"
		goalResult(g, g.Members[0], strings.Repeat("a", 64))
		goalResult(g, g.Members[1])
		pending := current(g.Members[2])
		pending.State, pending.PromptID = "waiting", "prior-approval"
		pending.Prompt = &PromptState{ID: pending.PromptID, Kind: "tool_approval"}
		return nil
	}))
	before := read(t, s, scope)
	require.Equal(t, "tool_approval", before.StatusView().Tasks[2].WaitReason)
	before.Members[2].Runs[0].Prompt.ID = "another"
	require.Empty(t, before.StatusView().Tasks[2].WaitReason)
	cmd := GoalRevision{RequestID: "change", Goal: "three points only", Keep: refs[:1], NoFiles: true}
	foreign := scope
	foreign.UserID = "other"
	require.ErrorIs(t, r.ReviseGoals(ctx, foreign, cmd), ErrScope)
	for range 2 {
		require.NoError(t, r.ReviseGoals(ctx, scope, cmd))
	}
	g := read(t, s, scope)
	require.Equal(t, before.RootQuery, g.RootQuery)
	require.Equal(t, before.Deadline, g.Deadline)
	require.Equal(t, before.InputBytes+len(cmd.Goal), g.InputBytes)
	require.EqualValues(t, 1, g.PlanRevision)
	require.EqualValues(t, before.Revision+1, g.Revision)
	require.Equal(t, cmd.Goal, g.CurrentGoal())
	require.False(t, g.FilesAllowed())
	require.True(t, g.AcceptsRun(refs[0].TaskID, refs[0].RunID))
	for i, ref := range refs[1:] {
		require.False(t, g.AcceptsRun(ref.TaskID, ref.RunID))
		task := g.StatusView().Tasks[i+1]
		require.Equal(t, "cancelled", task.Status)
		require.Empty(t, task.Actions)
		require.Empty(t, task.PromptID)
		require.Empty(t, task.WaitReason)
		require.ErrorIs(t, r.ControlAtVersion(ctx, scope, ref.TaskID, ref.RunID, "pause", "", 0), ErrConflict)
	}
	// Approval cancellation is durable and must be acknowledged by the broker.
	require.Equal(t, "prior-approval", current(g.Members[2]).PromptID)
	done, err := r.Finish(ctx, scope, g.NextSequence)
	require.NoError(t, err)
	require.False(t, done)
	_, err = r.Spawn(ctx, scope, "new", "extra", "", "", "replay")
	require.ErrorIs(t, err, ErrConflict)
	_, err = r.Send(ctx, scope, "send", refs[1].TaskID, "charge again", refs[1].RunID, true)
	require.ErrorIs(t, err, ErrConflict)
	b := &Binding{Runtime: New(NewStore(s.db), nil), Scope: scope, Recovered: true}
	events, err := b.Poll(ctx)
	require.NoError(t, err)
	require.Len(t, events, 3)
	require.Contains(t, events[0].Content, cmd.Goal)
	require.Contains(t, events[1].Content, "verified first")
	require.NotContains(t, events[1].Content, "example.pdf")
	require.Contains(t, events[2].Content, cmd.Goal)
	require.Equal(t, g.NextSequence, b.Seen)
	// Same key with new content and new key with stale revision both fail.
	cmd.Goal = "different"
	require.ErrorIs(t, r.ReviseGoals(ctx, scope, cmd), ErrConflict)
	cmd.RequestID = "new"
	require.ErrorIs(t, r.ReviseGoals(ctx, scope, cmd), ErrConflict)
	cmd.Expected = 1
	cmd.Keep = refs[1:2]
	require.ErrorIs(t, r.ReviseGoals(ctx, scope, cmd), ErrConflict)
	cmd.Keep = nil
	cmd.NoFiles = false
	require.NoError(t, r.ReviseGoals(ctx, scope, cmd))
	require.False(t, read(t, s, scope).FilesAllowed())
}

func TestGoalRevisionRejectsStaleEvidenceAndDetachedDependencies(t *testing.T) {
	ctx := t.Context()
	r, scope, refs := goalFixture(t, "one", "two")
	s := r.Store
	require.NoError(t, s.Change(ctx, scope, func(g *Group) error {
		goalResult(g, g.Members[0])
		goalResult(g, g.Members[1])
		return nil
	}))
	id, err := r.Spawn(ctx, scope, "derived", "derived", "", "", "compare the two reports")
	require.NoError(t, err)
	g := read(t, s, scope)
	third := RunRef{TaskID: id, RunID: current(g.Members[2]).ID}
	cmd := GoalRevision{RequestID: "edit", Goal: "comparison", Keep: []RunRef{third}}
	require.ErrorIs(t, r.ReviseGoals(ctx, scope, cmd), ErrConflict)
	cmd.Keep = []RunRef{refs[0], refs[0]}
	require.ErrorIs(t, r.ReviseGoals(ctx, scope, cmd), ErrInvalidControl)
	cmd.Keep = append(refs, third)
	require.NoError(t, r.ReviseGoals(ctx, scope, cmd))
	g = read(t, s, scope)
	require.True(t, g.AcceptsRun(id, third.RunID))
	g.Members[2].ConfigJSON = "other authority"
	require.False(t, g.AcceptsRun(id, third.RunID))
	g.Events = append(g.Events, g.Events[0])
	require.False(t, g.AcceptsRun(refs[0].TaskID, refs[0].RunID))
}

func TestGoalRevisionAndFinishCannotBothWin(t *testing.T) {
	ctx := t.Context()
	r, scope, refs := goalFixture(t, "one")
	s := r.Store
	require.NoError(t, s.Change(ctx, scope, func(g *Group) error { goalResult(g, g.Members[0]); return nil }))
	before := read(t, s, scope)
	cmd := GoalRevision{RequestID: "race", Goal: "text", Keep: refs, NoFiles: true}
	body := GoalReceipt{Ordinal: -1, Digest: strings.Repeat("f", 64)}
	require.ErrorIs(t, s.ClaimDelivery(ctx, scope, 0, body), ErrConflict)
	change := make(chan error, 1)
	go func() { change <- r.ReviseGoals(ctx, scope, cmd) }()
	won, err := r.Finish(ctx, scope, before.NextSequence)
	require.NoError(t, err)
	revisionErr := <-change
	if won {
		require.ErrorIs(t, revisionErr, ErrClosed)
	} else {
		require.NoError(t, revisionErr)
		require.ErrorIs(t, s.ClaimDelivery(ctx, scope, 0, body), ErrConflict)
		done, err := r.Finish(ctx, scope, read(t, s, scope).NextSequence)
		require.NoError(t, err)
		require.True(t, done)
	}
	g := read(t, s, scope)
	require.NoError(t, s.ClaimDelivery(ctx, scope, g.PlanRevision, body))
	body.Digest = strings.Repeat("0", 64)
	require.ErrorIs(t, NewStore(s.db).ClaimDelivery(ctx, scope, g.PlanRevision, body), ErrConflict)
	require.False(t, read(t, s, scope).ReviewGoals(nil).Complete)
}

func TestGoalRevisionFencesLateChildAndOldApproval(t *testing.T) {
	ctx := t.Context()
	r, scope, refs := goalFixture(t, "first", "obsolete")
	var w Work
	require.NoError(t, r.Store.Change(ctx, scope, func(g *Group) error {
		m := g.Members[1]
		v := current(m)
		v.Owner, v.State, v.Lease = "original", "running", time.Now().Add(time.Minute)
		w = Work{Scope: scope, Member: *m, Run: *v}
		return nil
	}))
	cmd := GoalRevision{Goal: "first only", RequestID: uuid.NewString(), Keep: refs[:1]}
	require.NoError(t, r.ReviseGoals(ctx, scope, cmd))
	err := r.GuardTool(ctx, w, func(context.Context) error { t.Fatal("obsolete tool permitted"); return nil })
	require.Error(t, err)
	require.NoError(t, r.commitResult(ctx, w, Result{Answer: "stale answer"}, nil))
	g := read(t, r.Store, scope)
	require.Equal(t, "interrupted", current(g.Members[1]).State)
	events, err := (&Binding{Runtime: r, Scope: scope}).Poll(ctx)
	require.NoError(t, err)
	require.Len(t, events, 1)
	require.Contains(t, events[0].Content, cmd.Goal)
	require.NotContains(t, events[0].Content, "stale answer")
}

func TestGoalRevisionRejectsDependencyCycles(t *testing.T) {
	ctx := t.Context()
	r, scope, refs := goalFixture(t, "one", "two")
	s := r.Store
	require.NoError(t, s.Change(ctx, scope, func(g *Group) error {
		current(g.Members[0]).InputRuns = []string{refs[1].RunID}
		current(g.Members[1]).InputRuns = []string{refs[0].RunID}
		return nil
	}))
	cmd := GoalRevision{RequestID: uuid.NewString(), Goal: "cycle", Keep: refs}
	require.ErrorIs(t, r.ReviseGoals(ctx, scope, cmd), ErrConflict)
	g := read(t, s, scope)
	require.Zero(t, g.PlanRevision)
	require.Nil(t, g.Goals)

	require.NoError(t, s.Change(ctx, scope, func(g *Group) error {
		current(g.Members[0]).InputRuns = []string{refs[0].RunID}
		current(g.Members[1]).InputRuns = nil
		return nil
	}))
	cmd.RequestID = uuid.NewString()
	require.ErrorIs(t, r.ReviseGoals(ctx, scope, cmd), ErrConflict)
	require.Zero(t, read(t, s, scope).PlanRevision)

	require.NoError(t, s.Change(ctx, scope, func(g *Group) error {
		current(g.Members[0]).InputRuns = nil
		current(g.Members[1]).InputRuns = []string{refs[0].RunID}
		return nil
	}))
	cmd.RequestID = uuid.NewString()
	require.NoError(t, r.ReviseGoals(ctx, scope, cmd))
	require.EqualValues(t, 1, read(t, s, scope).PlanRevision)
}

func TestGoalRevisionKeepsUnrelatedPausedWorkAndClearsRemovedPending(t *testing.T) {
	ctx := t.Context()
	r, scope, refs := goalFixture(t, "keep", "drop")
	s := r.Store
	now := time.Now()
	lease := now.Add(time.Minute)
	deadline := now.Add(time.Hour)
	started := now.Add(-time.Minute)
	require.NoError(t, s.Change(ctx, scope, func(g *Group) error {
		g.Deadline = deadline
		keep := g.Members[0]
		kv := current(keep)
		kv.State, kv.Owner, kv.Lease, kv.Attempt, kv.Paused = "running", "owner-a", lease, 1, true
		keep.Clock = &TaskClock{TaskID: keep.ID, StartedAt: started, Deadline: deadline, Source: TaskClockSourceGroupDeadline}
		keep.syncRunClock(kv)
		drop := g.Members[1]
		dv := current(drop)
		dv.State = "waiting"
		dv.Remote = &ExecutionHandle{
			MemberID: drop.ID, RunID: dv.ID, Attempt: 1, PlanRevision: g.PlanRevision,
			RequestID: "remote-request", TurnID: "remote-turn", Deadline: now.Add(time.Minute),
		}
		dv.PendingRemote = &remoteEnvelope{Handle: *dv.Remote}
		return nil
	}))
	before := read(t, s, scope)
	keepClock := *before.Members[0].Clock
	cmd := GoalRevision{RequestID: uuid.NewString(), Goal: "keep only", Keep: refs[:1]}
	require.NoError(t, r.ReviseGoals(ctx, scope, cmd))

	g := read(t, s, scope)
	kept := current(g.Members[0])
	require.True(t, kept.Paused)
	require.Equal(t, "running", kept.State)
	require.Equal(t, "owner-a", kept.Owner)
	require.True(t, kept.Lease.Equal(lease))
	require.EqualValues(t, 1, kept.AcceptedPlanRevision)
	require.Equal(t, before.Members[0].Runs[0].ControlVersion+1, kept.ControlVersion)
	require.Equal(t, keepClock, *g.Members[0].Clock)
	require.True(t, g.Deadline.Equal(deadline))
	require.Contains(t, g.StatusView().Tasks[0].Actions, "resume")

	removed := current(g.Members[1])
	require.True(t, removed.CancelRequested)
	require.Equal(t, "interrupted", removed.State)
	require.Nil(t, removed.PendingRemote)
	require.False(t, removed.Paused)
	require.Empty(t, g.Members[1].Mail)
	require.Equal(t, before.Members[1].Runs[0].ControlVersion+1, removed.ControlVersion)
	require.Empty(t, g.StatusView().Tasks[1].Actions)
}
