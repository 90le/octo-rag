package collaboration

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/Tencent/WeKnora/internal/types"
)

var clockBase = time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)

func TestZeroDeadlineMeansUnlimitedNotExpired(t *testing.T) {
	now := clockBase
	fresh := &Group{RootStartedAt: now}
	require.True(t, fresh.Deadline.IsZero())
	require.False(t, fresh.DeadlineReached(now))
	require.False(t, fresh.DeadlineReached(now.Add(1000*time.Hour)))

	legacy := &Group{Deadline: now.Add(-time.Second)}
	require.True(t, legacy.DeadlineReached(now))
	require.True(t, legacy.HasDeadline())
	require.False(t, (&Group{}).HasDeadline())
	require.False(t, (&Group{Deadline: now.Add(time.Second)}).DeadlineReached(now))
}

func TestMembersStartIndependentLogicalClocks(t *testing.T) {
	g := &Group{Config: &types.CollaborationConfig{TimeoutSeconds: 300}}
	a := &Member{ID: "a", Runs: []*Run{{ID: "ra", State: "running"}}}
	b := &Member{ID: "b", Runs: []*Run{{ID: "rb", State: "running"}}}
	c := &Member{ID: "c", Runs: []*Run{{ID: "rc", State: "running"}}}
	queued := &Member{ID: "q", Runs: []*Run{{ID: "rq", State: "queued"}}}

	// A, B and C are claimed at staggered times. Queueing alone never starts a
	// clock; each timer begins at its own first actual execution.
	a.startLogicalClock(g, a.Runs[0], clockBase)
	b.startLogicalClock(g, b.Runs[0], clockBase.Add(120*time.Second))
	c.startLogicalClock(g, c.Runs[0], clockBase.Add(240*time.Second))
	require.Nil(t, queued.Clock)
	require.Nil(t, queued.Runs[0].StartedAt)
	require.Nil(t, queued.Runs[0].Deadline)

	require.Equal(t, clockBase.Add(300*time.Second), a.Clock.Deadline)
	require.Equal(t, clockBase.Add(420*time.Second), b.Clock.Deadline)
	require.Equal(t, clockBase.Add(540*time.Second), c.Clock.Deadline)
	require.Equal(t, TaskClockSourcePolicy, a.Clock.Source)
	require.Equal(t, a.Clock.Deadline, *a.Runs[0].Deadline)

	require.False(t, a.expired(a.Runs[0], clockBase.Add(299*time.Second)))
	require.True(t, a.expired(a.Runs[0], clockBase.Add(300*time.Second)))
	require.False(t, b.expired(b.Runs[0], clockBase.Add(300*time.Second)))
	require.False(t, c.expired(c.Runs[0], clockBase.Add(300*time.Second)))
	require.True(t, b.expired(b.Runs[0], clockBase.Add(420*time.Second)))
	require.False(t, c.expired(c.Runs[0], clockBase.Add(420*time.Second)))
	require.True(t, c.expired(c.Runs[0], clockBase.Add(540*time.Second)))
}

func TestThirdPartyRelayUsesConfirmedErrorNotMemberPolicyClock(t *testing.T) {
	external := &Member{
		ID:     "product",
		Target: MemberRef{Kind: MemberOctoProduct, Ref: "vendor", Version: 1},
		Runs:   []*Run{{ID: "external-run", State: "running"}},
	}
	g := &Group{Config: &types.CollaborationConfig{TimeoutSeconds: 300}}
	external.startLogicalClock(g, external.Runs[0], clockBase.Add(300*time.Second))
	require.True(t, external.Clock.Deadline.IsZero(), "third-party wait starts at trusted confirmation, not member policy start")
	require.Equal(t, TaskClockSourceUnlimited, external.Clock.Source)

	// A real explicit root deadline still propagates downward.
	rootEnd := clockBase.Add(time.Hour)
	g.Deadline = rootEnd
	external.startLogicalClock(g, external.Runs[0], clockBase.Add(360*time.Second))
	require.Equal(t, rootEnd, external.Clock.Deadline)
	require.Equal(t, TaskClockSourceGroupDeadline, external.Clock.Source)
}

func TestContinuationNeverRefreshesLogicalClock(t *testing.T) {
	m := &Member{ID: "m"}
	run := &Run{ID: "r0"}
	m.Runs = []*Run{run}
	g := &Group{Config: &types.CollaborationConfig{TimeoutSeconds: 300}}
	m.startLogicalClock(g, run, clockBase)
	first := *m.Clock

	// Retry, followup and recovery all reuse the same logical task clock.
	// Re-claiming at a much later time cannot move the start.
	for _, next := range []*Run{{ID: "retry"}, {ID: "followup"}, {ID: "recovery"}} {
		m.Runs = append(m.Runs, next)
		m.inheritClock(next)
		m.startLogicalClock(g, next, clockBase.Add(30*time.Minute))
		require.Equal(t, first.StartedAt, m.Clock.StartedAt)
		require.Equal(t, first.Deadline, m.Clock.Deadline)
		require.Equal(t, first.TimeoutSeconds, m.Clock.TimeoutSeconds)
		require.Equal(t, first.Source, m.Clock.Source)
		require.NotNil(t, next.Deadline)
		require.Equal(t, first.Deadline, *next.Deadline)
	}

	// A tightened policy is measured from the original start and may only
	// shrink the deadline. A later wider policy never extends it.
	m.tightenLogicalClock(&Group{Config: &types.CollaborationConfig{TimeoutSeconds: 60}})
	require.Equal(t, clockBase.Add(60*time.Second), m.Clock.Deadline)
	require.Equal(t, first.StartedAt, m.Clock.StartedAt)
	require.Equal(t, TaskClockSourcePolicyTightened, m.Clock.Source)
	m.tightenLogicalClock(&Group{Config: &types.CollaborationConfig{TimeoutSeconds: 1200}})
	require.Equal(t, clockBase.Add(60*time.Second), m.Clock.Deadline)

	// An expired task stays closed even if a late execution asks to inherit it.
	m.closeLogicalClock("expired", clockBase.Add(60*time.Second))
	late := &Run{ID: "late"}
	m.Runs = append(m.Runs, late)
	m.inheritClock(late)
	require.Equal(t, "expired", m.Clock.Terminal)
}

func TestA07QueuedPast300SecondsAndModelSwitchKeepOriginalClock(t *testing.T) {
	g := &Group{
		Config:   &types.CollaborationConfig{TimeoutSeconds: 300},
		Deadline: time.Time{},
	}
	queued := &Member{ID: "queued", Runs: []*Run{{ID: "r0", State: "queued"}}}
	require.True(t, g.Deadline.IsZero(), "collaboration timeout must not become a root deadline")
	require.False(t, queued.expired(queued.Runs[0], clockBase.Add(310*time.Second)),
		"queued work has not started and cannot expire before its first execution")
	require.Nil(t, queued.Clock)
	require.Nil(t, queued.Runs[0].Deadline)

	queued.startLogicalClock(g, queued.Runs[0], clockBase.Add(360*time.Second))
	require.Equal(t, clockBase.Add(660*time.Second), queued.Clock.Deadline,
		"the wait starts only on the first actual execution after queueing")
	first := *queued.Clock

	// A model switch is a new attempt on the same logical task, not a new timer.
	for i, model := range []string{"model-a", "model-b"} {
		run := &Run{ID: "model-" + model, State: "running", Query: "same task"}
		queued.Runs = append(queued.Runs, run)
		queued.inheritClock(run)
		queued.startLogicalClock(g, run, clockBase.Add(360*time.Second+time.Duration(i+1)*time.Minute))
		run.Result.ModelID = model
		require.Equal(t, first.StartedAt, queued.Clock.StartedAt)
		require.Equal(t, first.Deadline, queued.Clock.Deadline)
		require.Equal(t, first.TimeoutSeconds, queued.Clock.TimeoutSeconds)
		require.Equal(t, first.Source, queued.Clock.Source)
		require.NotNil(t, run.Deadline)
		require.Equal(t, first.Deadline, *run.Deadline)
	}
}

func TestLegacyRunClockMaterializesWithoutRefreshingStart(t *testing.T) {
	started := clockBase
	legacyDeadline := started.Add(300 * time.Second)

	// Pre-upgrade aggregate: only Run.StartedAt / Run.Deadline exist.
	m := &Member{ID: "m", Runs: []*Run{{ID: "r", StartedAt: &started, Deadline: &legacyDeadline}}}
	m.inheritClock(m.Runs[0])
	require.NotNil(t, m.Clock)
	require.Equal(t, started, m.Clock.StartedAt)
	require.Equal(t, legacyDeadline, m.Clock.Deadline)
	require.Equal(t, TaskClockSourceLegacy, m.Clock.Source)

	// A later tighter policy applies from the original start, not from now.
	m.tightenLogicalClock(&Group{Config: &types.CollaborationConfig{TimeoutSeconds: 10}})
	require.Equal(t, started.Add(10*time.Second), m.Clock.Deadline)
	require.Equal(t, started, m.Clock.StartedAt)
	require.Equal(t, TaskClockSourcePolicyTightened, m.Clock.Source)

	// A legacy run that only recorded a start gains a tightened policy timer
	// from that start and is flagged as materialized after execution began.
	m2 := &Member{ID: "m2", Runs: []*Run{{ID: "r2", StartedAt: &started}}}
	g2 := &Group{Config: &types.CollaborationConfig{TimeoutSeconds: 15}}
	m2.startLogicalClock(g2, m2.Runs[0], clockBase.Add(time.Hour))
	require.Equal(t, started, m2.Clock.StartedAt)
	require.Equal(t, started.Add(15*time.Second), m2.Clock.Deadline)
	require.Equal(t, TaskClockSourcePolicyTightened, m2.Clock.Source)
}

func TestExecutionContextHandlesZeroDeadline(t *testing.T) {
	ctx, cancel := executionContext(t.Context(), Run{})
	defer cancel()
	_, ok := ctx.Deadline()
	require.False(t, ok, "an unlimited run has no context deadline")
	require.Nil(t, ctx.Err())

	past := clockBase.Add(-time.Second)
	expiredCtx, stop := executionContext(t.Context(), Run{Deadline: &past})
	defer stop()
	require.ErrorIs(t, expiredCtx.Err(), context.DeadlineExceeded)

	remoteUntil := clockBase.Add(time.Minute)
	remoteCtx, remoteStop := executionContext(t.Context(), Run{Remote: &ExecutionHandle{Deadline: remoteUntil}})
	defer remoteStop()
	until, ok := remoteCtx.Deadline()
	require.True(t, ok, "a running remote request is always bounded")
	require.Equal(t, remoteUntil, until)
}

func TestMemberClockPersistsAndLegacyAggregateStillDecodes(t *testing.T) {
	m := &Member{
		ID: "m", Name: "worker",
		Clock: &TaskClock{
			TaskID: "m", StartedAt: clockBase, TimeoutSeconds: 300, Source: TaskClockSourcePolicy,
			Deadline: clockBase.Add(300 * time.Second),
		},
		Runs: []*Run{{ID: "r", State: "running", Query: "task"}},
	}
	raw, err := json.Marshal(m)
	require.NoError(t, err)
	var decoded Member
	require.NoError(t, json.Unmarshal(raw, &decoded))
	require.NotNil(t, decoded.Clock)
	require.Equal(t, *m.Clock, *decoded.Clock)
	var legacy Member
	require.NoError(t, json.Unmarshal([]byte(`{"member_id":"old","task_name":"legacy","runs":[{"run_id":"r","status":"queued","query":"q"}]}`), &legacy))
	require.Nil(t, legacy.Clock)
}

func TestIndependentMemberTimeoutDoesNotCancelSiblingsOrRoot(t *testing.T) {
	s, scope := testStore(t)
	ctx := t.Context()
	r := New(s, nil)
	b, err := r.AcquireParent(ctx, scope)
	require.NoError(t, err)
	require.NoError(t, r.Configure(ctx, scope, b.ParentOwner, &types.CollaborationConfig{MaxConcurrency: 4, TimeoutSeconds: 300}))
	_, err = r.SpawnBatch(ctx, scope, []SpawnRequest{
		{Key: "a", Name: "first", Query: "one"},
		{Key: "b", Name: "second", Query: "two"},
	})
	require.NoError(t, err)

	now := time.Now()
	require.NoError(t, s.Change(ctx, scope, func(g *Group) error {
		require.True(t, g.Deadline.IsZero(), "team timeout is never a root deadline")
		first, second := g.Members[0], g.Members[1]
		v1, v2 := current(first), current(second)
		v1.Attempt, v1.State, v1.Owner, v1.Lease = 1, "running", "owner-a", now.Add(time.Minute)
		first.startLogicalClock(g, v1, now.Add(-301*time.Second))
		v2.Attempt, v2.State, v2.Owner, v2.Lease = 1, "running", "owner-b", now.Add(time.Minute)
		second.startLogicalClock(g, v2, now.Add(-time.Second))
		return nil
	}))
	r.Tick(ctx)
	g := read(t, s, scope)
	require.Equal(t, "active", g.Status)
	require.True(t, g.Deadline.IsZero())
	require.Equal(t, "timed_out", current(g.Members[0]).State)
	require.Equal(t, "running", current(g.Members[1]).State)
	require.Equal(t, "expired", g.Members[0].Clock.Terminal)
	require.Empty(t, g.Members[1].Clock.Terminal)
	require.Len(t, g.Events, 1)
	require.Equal(t, "timed_out", g.Events[0].Kind)
	require.Equal(t, g.Members[0].Name, g.Events[0].From,
		"member events identify the sender by role name")
	require.Equal(t, current(g.Members[0]).ID, g.Events[0].RunID,
		"RunID binds the event to the timed-out execution")
}

func TestLegacyRootDeadlineSurvivesUnlimitedReconfigure(t *testing.T) {
	s, scope := testStore(t)
	ctx := t.Context()
	r := New(s, nil)
	b, err := r.AcquireParent(ctx, scope)
	require.NoError(t, err)
	legacy := time.Now().Add(time.Hour)
	require.NoError(t, s.Change(ctx, scope, func(g *Group) error {
		g.Deadline = legacy
		return nil
	}))
	require.NoError(t, r.Configure(ctx, scope, b.ParentOwner, &types.CollaborationConfig{MaxConcurrency: 2}))
	g := read(t, s, scope)
	require.Equal(t, 0, g.Config.TimeoutSeconds)
	require.True(t, g.Deadline.Equal(legacy), "an existing legacy root deadline is never relaxed")
}

func TestNewParentTurnStartsFreshClockForInheritedChild(t *testing.T) {
	s, scope := testStore(t)
	ctx := t.Context()
	r := New(s, nil)
	started := time.Now().Add(-time.Hour)
	deadline := started.Add(10 * time.Second)
	require.NoError(t, s.Change(ctx, scope, func(g *Group) error {
		m := &Member{
			ID: "child", Name: "worker",
			Clock: &TaskClock{TaskID: "child", StartedAt: started, Deadline: deadline, Source: TaskClockSourcePolicy, Terminal: "succeeded"},
			Runs:  []*Run{{ID: "run-1", State: "succeeded", Query: "old", StartedAt: &started, Deadline: &deadline}},
		}
		g.Members = []*Member{m}
		g.Status = "completed"
		return nil
	}))
	next := Scope{TenantID: scope.TenantID, UserID: scope.UserID, SessionID: scope.SessionID, ID: uuid.NewString()}
	members, err := r.previousChildren(ctx, &next)
	require.NoError(t, err)
	require.Len(t, members, 1)
	m := members[0]
	require.True(t, m.Inherited)
	require.Nil(t, m.Clock, "a new human turn is a new logical task")
	require.Nil(t, m.Runs[0].StartedAt, "old start must not leak into the fresh task")
	require.Nil(t, m.Runs[0].Deadline, "old deadline must not block the fresh task")

	// The fresh task starts its own clock on first actual execution.
	fresh := &Group{Config: &types.CollaborationConfig{TimeoutSeconds: 300}}
	m.startLogicalClock(fresh, m.Runs[0], clockBase)
	require.Equal(t, clockBase, m.Clock.StartedAt)
	require.False(t, m.expired(m.Runs[0], clockBase.Add(time.Minute)))
}

func TestTightenedPolicyAlsoClosesCompletedLogicalTaskForFollowup(t *testing.T) {
	s, scope := testStore(t)
	ctx := t.Context()
	r := New(s, nil)
	parent, err := r.AcquireParent(ctx, scope)
	require.NoError(t, err)
	require.NoError(t, r.Configure(ctx, scope, parent.ParentOwner,
		&types.CollaborationConfig{MaxConcurrency: 2, TimeoutSeconds: 300}))
	_, err = r.Spawn(ctx, scope, "member", "worker", "agent", "{}", "one")
	require.NoError(t, err)

	started := time.Now().Add(-30 * time.Second)
	deadline := started.Add(300 * time.Second)
	require.NoError(t, s.Change(ctx, scope, func(g *Group) error {
		m := g.Members[0]
		m.Clock = &TaskClock{
			TaskID: m.ID, StartedAt: started, TimeoutSeconds: 300,
			Source: TaskClockSourcePolicy, Deadline: deadline, Terminal: "succeeded",
		}
		v := current(m)
		v.State, v.RetrySafe = "succeeded", true
		v.StartedAt, v.Deadline = &started, &deadline
		return nil
	}))

	require.NoError(t, r.Configure(ctx, scope, parent.ParentOwner,
		&types.CollaborationConfig{MaxConcurrency: 2, TimeoutSeconds: 10}))
	g := read(t, s, scope)
	member := g.Members[0]
	require.True(t, member.Clock.Deadline.Equal(started.Add(10*time.Second)))
	require.Equal(t, TaskClockSourcePolicyTightened, member.Clock.Source)
	require.Equal(t, "succeeded", member.Clock.Terminal,
		"tightening must not rewrite the already completed execution")
	_, err = r.Send(ctx, scope, "too-late-followup", member.ID, "continue", "", true)
	require.ErrorIs(t, err, ErrClosed)
}
