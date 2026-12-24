package collaboration

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
)

func legacyPlanGroup(t *testing.T) (*Store, Scope, *Runtime, SpawnReceipt, SpawnReceipt) {
	t.Helper()
	s, scope := testStore(t)
	r := New(s, nil)
	ctx := context.Background()
	rev0 := planRevisionPointer(0)
	research, err := r.SpawnBatchWithReceipts(ctx, scope, []SpawnRequest{{
		Key: "research_key", Name: "research", Query: "research v1", ExplicitPlan: true, ExpectedPlanRevision: rev0,
	}})
	require.NoError(t, err)
	extra, err := r.SpawnBatchWithReceipts(ctx, scope, []SpawnRequest{{
		Key: "extra_key", Name: "extra", Query: "extra v1", ExplicitPlan: true, ExpectedPlanRevision: rev0,
	}})
	require.NoError(t, err)
	// Simulate an aggregate persisted before PlanSteps existed.
	require.NoError(t, s.Change(ctx, scope, func(g *Group) error {
		g.PlanSteps = nil
		return nil
	}))
	return s, scope, r, research[0], extra[0]
}

func TestT0451AffectedRunsResolveInsideRevisionCASMaterializesLegacyGroup(t *testing.T) {
	s, scope, r, research, extra := legacyPlanGroup(t)
	ctx := context.Background()
	require.NoError(t, r.ReviseGoals(ctx, scope, GoalRevision{
		RequestID: "legacy-redo", Expected: 0, Goal: "redo research",
		AffectedRuns: []RunRef{{TaskID: research.MemberID, RunID: research.RunID}},
	}))
	revised := read(t, s, scope)
	require.EqualValues(t, 1, revised.PlanRevision)
	require.NotEmpty(t, revised.PlanSteps, "legacy plan steps are materialized inside the revision CAS")
	require.False(t, revised.AcceptsRun(research.MemberID, research.RunID))
	require.True(t, revised.AcceptsRun(extra.MemberID, extra.RunID))
}

func TestT0451AffectedRunsRejectMismatchedAndStaleReferences(t *testing.T) {
	s, scope, r, research, extra := legacyPlanGroup(t)
	ctx := context.Background()
	for _, ref := range []RunRef{
		{TaskID: research.MemberID, RunID: extra.RunID},
		{TaskID: extra.MemberID, RunID: research.RunID},
		{TaskID: "", RunID: research.RunID},
		{TaskID: research.MemberID, RunID: "missing-run"},
	} {
		require.Error(t, r.ReviseGoals(ctx, scope, GoalRevision{
			RequestID: "bad-" + ref.TaskID + ref.RunID, Expected: 0, Goal: "bad ref",
			AffectedRuns: []RunRef{ref},
		}))
		require.EqualValues(t, 0, read(t, s, scope).PlanRevision)
	}
	require.NoError(t, r.ReviseGoals(ctx, scope, GoalRevision{
		RequestID: "redo-research", Expected: 0, Goal: "redo research",
		AffectedRuns: []RunRef{{TaskID: research.MemberID, RunID: research.RunID}},
	}))
	revised := read(t, s, scope)
	require.EqualValues(t, 1, revised.PlanRevision)
	rev1 := planRevisionPointer(1)
	reopened, err := r.SpawnBatchWithReceipts(ctx, scope, []SpawnRequest{{
		Key: "research_key", Name: "research", Query: "research v2", ExplicitPlan: true, ExpectedPlanRevision: rev1,
	}})
	require.NoError(t, err)
	require.NotEqual(t, research.RunID, reopened[0].RunID)
	// The old exact run cannot be replayed against the newer attempt.
	require.ErrorIs(t, r.ReviseGoals(ctx, scope, GoalRevision{
		RequestID: "stale-old-run", Expected: 1, Goal: "redo old run",
		AffectedRuns: []RunRef{{TaskID: research.MemberID, RunID: research.RunID}},
	}), ErrConflict)
	require.EqualValues(t, 1, read(t, s, scope).PlanRevision)
	// The rewritten exact run can be revised and the same request is idempotent.
	cmd := GoalRevision{
		RequestID: "redo-new-run", Expected: 1, Goal: "redo new run",
		AffectedRuns: []RunRef{{TaskID: research.MemberID, RunID: reopened[0].RunID}},
	}
	require.NoError(t, r.ReviseGoals(ctx, scope, cmd))
	require.NoError(t, r.ReviseGoals(ctx, scope, cmd))
	require.EqualValues(t, 2, read(t, s, scope).PlanRevision)
	changed := cmd
	changed.Goal = "different payload for the same request id"
	require.ErrorIs(t, r.ReviseGoals(ctx, scope, changed), ErrConflict)
}

func TestT0451ConcurrentAffectedRevisionsHaveOneWinner(t *testing.T) {
	s, scope, r, research, extra := legacyPlanGroup(t)
	ctx := context.Background()
	start := make(chan struct{})
	var wg sync.WaitGroup
	results := make([]error, 2)
	refs := [][]RunRef{
		{{TaskID: research.MemberID, RunID: research.RunID}},
		{{TaskID: extra.MemberID, RunID: extra.RunID}},
	}
	for i := range results {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			results[i] = r.ReviseGoals(ctx, scope, GoalRevision{
				RequestID: "concurrent-" + string(rune('a'+i)), Expected: 0, Goal: "redo concurrently",
				AffectedRuns: refs[i],
			})
		}(i)
	}
	close(start)
	wg.Wait()
	winners := 0
	for _, err := range results {
		if err == nil {
			winners++
		} else {
			require.True(t, errors.Is(err, ErrConflict), "unexpected error: %v", err)
		}
	}
	require.Equal(t, 1, winners)
	require.EqualValues(t, 1, read(t, s, scope).PlanRevision)
}
