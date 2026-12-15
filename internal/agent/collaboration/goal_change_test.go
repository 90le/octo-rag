package collaboration

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

func TestGoalChangeKeepsOneVersionedExecution(t *testing.T) {
	store, base := testStore(t)
	s := Scope{base.TenantID, "imc:revisions", base.SessionID, uuid.NewString()}
	r := New(store, nil)
	parent, err := r.AcquireLocalParent(t.Context(), s)
	require.NoError(t, err)
	defer parent.End(false)
	ctx := parent.Context(t.Context())
	require.NoError(t, r.ConfigureLocal(ctx, s, parent.ParentOwner, nil))
	_, err = r.SpawnBatch(ctx, s, []SpawnRequest{{Name: "alpha", Key: "one", Query: "first"}, {Name: "beta", Key: "two", Query: "second"}, {Name: "gamma", Key: "three", Query: "third"}})
	require.NoError(t, err)
	require.NoError(t, store.Change(ctx, s, func(g *Group) error {
		m := g.Members[2]
		v := current(m)
		v.State = "succeeded"
		v.Result.Answer = "discarded"
		publish(g, m, v)
		return nil
	}))
	before := read(t, store, s)
	tasks := before.StatusView().Tasks
	require.NoError(t, store.Change(ctx, s, func(g *Group) error {
		current(g.Members[1]).State = "failed"
		return nil
	}))
	before = read(t, store, s)
	failed := WithRetainedRun(ctx, before.Revision, tasks[1].ID, tasks[1].RunID)
	require.ErrorIs(t, r.Supplement(failed, s, "failed", "只保留第二项"), ErrConflict)
	require.False(t, current(read(t, store, s).Members[0]).CancelRequested)
	require.NoError(t, store.Change(ctx, s, func(g *Group) error {
		current(g.Members[1]).State = "queued"
		return nil
	}))
	before = read(t, store, s)
	stale := WithRetainedRun(ctx, before.Revision-1, tasks[0].ID, tasks[0].RunID)
	require.ErrorIs(t, r.Supplement(stale, s, "first", "只保留第一项"), ErrConflict)
	require.NoError(t, store.Change(ctx, s, func(g *Group) error { g.ParentLease = g.ParentLease.Add(1); return nil }))
	revision := WithRetainedRun(ctx, before.Revision, tasks[0].ID, tasks[0].RunID)
	for range 2 {
		require.NoError(t, r.Supplement(revision, s, "first", "只保留第一项"))
	}
	after := read(t, NewStore(store.db), s)
	require.Len(t, after.Changes, 1)
	require.Equal(t, before.Deadline, after.Deadline)
	require.Equal(t, before.RootQuery, after.RootQuery)
	require.Equal(t, tasks[0].RunID, after.Changes[0].RetainedRun)
	require.Equal(t, tasks[0], after.StatusView().Tasks[0])
	require.Equal(t, "cancelled", after.StatusView().Tasks[1].Status)
	require.True(t, current(after.Members[2]).CancelRequested)
	events, err := parent.Poll(ctx)
	require.NoError(t, err)
	require.Len(t, events, 1)
	require.Equal(t, "只保留第一项", events[0].Content)
	_, err = r.Send(ctx, s, "send", tasks[1].ID, "retry", tasks[1].RunID, true)
	require.ErrorIs(t, err, ErrConflict)
	_, err = r.Spawn(ctx, s, "again", "other", "", "", "again")
	require.ErrorIs(t, err, ErrConflict)
	require.ErrorIs(t, r.ControlAtVersion(ctx, s, tasks[1].ID, tasks[1].RunID, "resume", "", 0), ErrConflict)
	require.NoError(t, r.Supplement(ctx, s, "new", "请使用清晰文字"))
	require.Equal(t, tasks[0].RunID, read(t, store, s).Changes[1].RetainedRun)
}

func TestGoalChangeReusesOnlyVerifiedEvidence(t *testing.T) {
	g := &Group{Revision: 4, Members: []*Member{
		{ID: "first", Name: "alpha", SessionID: "session", Runs: []*Run{{ID: "run", State: "succeeded", Result: Result{Answer: "done"}}}},
		{ID: "second", Name: "beta", SessionID: "session2", Runs: []*Run{{ID: "other", State: "queued"}}},
	}}
	ctx := WithoutGoalFiles(WithRetainedRun(t.Context(), 4, "first", "run"))
	require.ErrorIs(t, g.revise(ctx), ErrConflict)
	require.False(t, current(g.Members[1]).CancelRequested)
	publish(g, g.Members[0], current(g.Members[0]))
	require.NoError(t, g.revise(ctx))
	require.Len(t, g.Changes, 1)
	require.Equal(t, int64(1), g.Changes[0].ReusedEvidence)
	require.True(t, g.Changes[0].NoFiles)
	require.Equal(t, []string{"other"}, g.Changes[0].Invalidated)
	require.NoError(t, g.revise(t.Context()))
	require.True(t, g.Changes[1].NoFiles)
	require.Equal(t, int64(1), g.Changes[1].ReusedEvidence)
}
