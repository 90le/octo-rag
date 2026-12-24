package collaboration

import (
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

func fixedRevisionTestGroup(t *testing.T, seats map[string]FixedSeat) (*Runtime, *Binding, Scope, FixedTeamPlan) {
	t.Helper()
	store, scope := testStore(t)
	scope.ID, scope.SessionID = "fixed-revision", "fixed-revision-parent"
	ctx := t.Context()
	rt := New(store, nil)
	b, err := rt.AcquireLocalParent(ctx, scope)
	require.NoError(t, err)
	t.Cleanup(func() { b.End(false) })
	members := make([]types.CollaborationMember, 0, len(seats))
	for name := range seats {
		members = append(members, types.CollaborationMember{Name: name})
	}
	require.NoError(t, rt.ConfigureLocal(ctx, scope, b.ParentOwner,
		&types.CollaborationConfig{Mode: types.CollaborationModeAuto, Members: members}))
	plan := FixedTeamPlan{ID: "team", Revision: 1, Entry: "entry", Seats: seats}
	require.NoError(t, b.BindFixedTeam(ctx, plan))
	return rt, b, scope, plan
}

func fixedRevisionSeatRequest(plan FixedTeamPlan, name, query string) SpawnRequest {
	seat := plan.Seats[name]
	return SpawnRequest{
		Name: name, Key: "fixed:" + name, Target: seat.Target, Query: query,
		DependsOn: seat.Dependencies, ExplicitPlan: true,
	}
}

func TestT0451FixedTeamAffectedRevisionReopensOnlyInvalidatedSeats(t *testing.T) {
	rt, b, scope, plan := fixedRevisionTestGroup(t, map[string]FixedSeat{
		"research": {Target: MemberRef{Ref: "research", Version: 1}},
		"extra":    {Target: MemberRef{Ref: "extra", Version: 1}},
		"review":   {Target: MemberRef{Ref: "review", Version: 1}, Dependencies: []string{"research"}},
	})
	ctx := t.Context()
	store := rt.Store
	d0 := FixedDecision{Actor: "entry", Revision: read(t, store, scope).PlanRevision, CoordinatorRunID: "coord-0"}
	require.NoError(t, b.StartFixedCoordinator(ctx, d0, nil))
	spawn := func(d FixedDecision, name, query string) (SpawnReceipt, error) {
		out, err := rt.SpawnBatchWithReceipts(b.FixedContext(ctx, d), scope, []SpawnRequest{fixedRevisionSeatRequest(plan, name, query)})
		if err != nil {
			return SpawnReceipt{}, err
		}
		return out[0], nil
	}
	research, err := spawn(d0, "research", "research v1")
	require.NoError(t, err)
	extra, err := spawn(d0, "extra", "extra v1")
	require.NoError(t, err)
	require.NoError(t, store.Change(ctx, scope, func(g *Group) error {
		for _, name := range []string{"research", "extra"} {
			m, _ := member(g, name)
			completePlanTestRun(g, m, name+" v1")
		}
		return nil
	}))
	before := read(t, store, scope)
	require.Equal(t, 2, before.FixedTeam.Used, "two seat assignments are charged")
	require.Equal(t, "succeeded", current(mustMember(t, before, "research")).State)

	require.NoError(t, rt.ReviseGoals(b.Context(ctx), scope, GoalRevision{
		RequestID: "redo-research", Expected: 0, Goal: "redo research for the revised goal",
		Affected: []string{"research"},
	}))
	revised := read(t, store, scope)
	require.EqualValues(t, 1, revised.PlanRevision)
	require.False(t, revised.AcceptsRun(research.MemberID, research.RunID))
	require.True(t, revised.AcceptsRun(extra.MemberID, extra.RunID), "an unrelated seat keeps its run")
	require.Equal(t, 2, revised.FixedTeam.Used, "a revision never resets cumulative assignment usage")

	d1 := FixedDecision{Actor: "entry", Revision: 1, CoordinatorRunID: "coord-1"}
	require.NoError(t, b.StartFixedCoordinator(ctx, d1, nil))
	_, err = spawn(d1, "extra", "extra v2")
	require.ErrorIs(t, err, ErrConflict, "a retained seat cannot change its assignment in the same revision")

	reopened, err := spawn(d1, "research", "research v2")
	require.NoError(t, err)
	require.False(t, reopened.Reused)
	require.Equal(t, research.MemberID, reopened.MemberID, "the logical role keeps its member id")
	require.NotEqual(t, research.RunID, reopened.RunID)
	afterReopen := read(t, store, scope)
	require.Equal(t, 3, afterReopen.FixedTeam.Used, "the revised assignment is charged once")
	require.True(t, afterReopen.AcceptsRun(reopened.MemberID, reopened.RunID))
	require.False(t, afterReopen.AcceptsRun(research.MemberID, research.RunID))

	require.NoError(t, store.Change(ctx, scope, func(g *Group) error {
		completePlanTestRun(g, mustMember(t, g, "research"), "research v2")
		return nil
	}))
	d1.Inputs = map[string]string{"research": reopened.RunID}
	review, err := spawn(d1, "review", "review v2")
	require.NoError(t, err)
	require.False(t, review.Reused)
	final := read(t, store, scope)
	require.Equal(t, 4, final.FixedTeam.Used)
	reviewStep := final.PlanSteps[review.StepID]
	require.NotNil(t, reviewStep)
	require.Equal(t, []string{reopened.StepID}, reviewStep.Dependencies)
	require.Equal(t, "research", mustMember(t, final, "research").Name)
}

func TestT0451RunningInvalidatedFixedSeatRestartsUnderNewRevision(t *testing.T) {
	rt, b, scope, plan := fixedRevisionTestGroup(t, map[string]FixedSeat{
		"research": {Target: MemberRef{Ref: "research", Version: 1}},
	})
	ctx := t.Context()
	store := rt.Store
	d0 := FixedDecision{Actor: "entry", Revision: 0, CoordinatorRunID: "coord-0"}
	require.NoError(t, b.StartFixedCoordinator(ctx, d0, nil))
	first, err := rt.SpawnBatchWithReceipts(b.FixedContext(ctx, d0), scope, []SpawnRequest{fixedRevisionSeatRequest(plan, "research", "research v1")})
	require.NoError(t, err)
	require.NoError(t, store.Change(ctx, scope, func(g *Group) error {
		m := mustMember(t, g, "research")
		v := current(m)
		now := time.Now()
		v.State, v.Owner, v.Lease = "running", "worker-old", now.Add(time.Minute)
		m.Clock = &TaskClock{TaskID: m.ID, StartedAt: now, Source: TaskClockSourceUnlimited}
		return nil
	}))
	require.NoError(t, rt.ReviseGoals(b.Context(ctx), scope, GoalRevision{
		RequestID: "redo-running", Expected: 0, Goal: "redo while the old attempt is still draining",
		Affected: []string{"research"},
	}))
	draining := read(t, store, scope)
	oldMember := mustMember(t, draining, "research")
	old := current(oldMember)
	require.Equal(t, "interrupted", old.State, "the displaced attempt gets an explicit terminal state")
	require.True(t, old.CancelRequested, "the revision fences the old run before it drains")
	require.Equal(t, "worker-old", old.DrainingOwner)
	require.Empty(t, old.Owner)
	require.Contains(t, old.Result.Error, "invalidated by goal revision 1")
	require.NotNil(t, oldMember.Clock)
	require.Equal(t, "interrupted", oldMember.Clock.Terminal)
	require.False(t, oldMember.Clock.EndedAt.IsZero())
	interrupted := 0
	for _, event := range draining.Events {
		if event.RunID == first[0].RunID && event.Kind == "interrupted" {
			interrupted++
		}
	}
	require.Equal(t, 1, interrupted, "the old run publishes one terminal interrupted event")
	require.False(t, draining.AcceptsRun(first[0].MemberID, first[0].RunID))

	d1 := FixedDecision{Actor: "entry", Revision: 1, CoordinatorRunID: "coord-1"}
	require.NoError(t, b.StartFixedCoordinator(ctx, d1, nil))
	restarted, err := rt.SpawnBatchWithReceipts(b.FixedContext(ctx, d1), scope, []SpawnRequest{fixedRevisionSeatRequest(plan, "research", "research v2")})
	require.NoError(t, err)
	require.False(t, restarted[0].Reused)
	require.Equal(t, first[0].MemberID, restarted[0].MemberID)
	require.NotEqual(t, first[0].RunID, restarted[0].RunID)
	latest := read(t, store, scope)
	require.True(t, latest.AcceptsRun(restarted[0].MemberID, restarted[0].RunID))
	require.False(t, latest.AcceptsRun(first[0].MemberID, first[0].RunID), "the drained attempt can never write into the revised plan")
	require.Empty(t, mustMember(t, latest, "research").Clock.Terminal, "reopening the logical member restarts its timer for the new attempt")
	require.True(t, mustMember(t, latest, "research").Clock.EndedAt.IsZero())
}

func mustMember(t *testing.T, g *Group, name string) *Member {
	t.Helper()
	m, err := member(g, name)
	require.NoError(t, err)
	return m
}
