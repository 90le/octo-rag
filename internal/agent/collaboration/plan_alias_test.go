package collaboration

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestT0451ExplicitStepIDRejectsCurrentAndHistoricalAliasCollisions(t *testing.T) {
	s, scope := testStore(t)
	r := New(s, nil)
	ctx := context.Background()
	rev0 := planRevisionPointer(0)
	first, err := r.SpawnBatchWithReceipts(ctx, scope, []SpawnRequest{{
		StepID: "alpha", Key: "key:research", Name: "research", Query: "research v1",
		ExplicitPlan: true, ExpectedPlanRevision: rev0,
	}})
	require.NoError(t, err)
	require.Equal(t, "alpha", first[0].StepID)
	g := read(t, s, scope)
	m := g.Members[0]
	oldRun := current(m).ID
	memberID := m.ID

	for _, tc := range []struct{ name, ref string }{
		{"historical id", "alpha"},
		{"historical key", "key:research"},
		{"historical name", "research"},
		{"historical member id", memberID},
		{"historical run id", oldRun},
	} {
		t.Run(tc.name, func(t *testing.T) {
			name := "other_" + strings.ReplaceAll(tc.name, " ", "_")
			_, err := r.SpawnBatchWithReceipts(ctx, scope, []SpawnRequest{{
				StepID: tc.ref, Key: "alias-" + name, Name: name, Query: "x",
				ExplicitPlan: true, ExpectedPlanRevision: rev0,
			}})
			require.ErrorIs(t, err, ErrConflict)
		})
	}
	for _, shadow := range []struct{ name, key string }{
		{"alpha", "shadow-name"},
		{"shadow_step", "alpha"},
	} {
		_, err := r.SpawnBatchWithReceipts(ctx, scope, []SpawnRequest{{
			Key: shadow.key, Name: shadow.name, Query: "shadow an explicit step id",
			ExplicitPlan: true, ExpectedPlanRevision: rev0,
		}})
		require.ErrorIs(t, err, ErrConflict, "a new key or name must not shadow an existing step id")
	}
	_, err = r.SpawnBatchWithReceipts(ctx, scope, []SpawnRequest{
		{StepID: "batch_one", Key: "batch_one_key", Name: "batch_first", Query: "a", ExplicitPlan: true, ExpectedPlanRevision: rev0},
		{StepID: "batch_two", Key: "batch_two_key", Name: "batch_one", Query: "b", ExplicitPlan: true, ExpectedPlanRevision: rev0},
	})
	require.ErrorIs(t, err, ErrConflict, "a sibling name must not alias another explicit step id in the same batch")

	replay, err := r.SpawnBatchWithReceipts(ctx, scope, []SpawnRequest{{
		StepID: "alpha", Key: "key:research", Name: "research", Query: "research v1",
		ExplicitPlan: true, ExpectedPlanRevision: rev0,
	}})
	require.NoError(t, err)
	require.True(t, replay[0].Reused)
	require.Equal(t, "alpha", replay[0].StepID)

	require.NoError(t, r.ReviseGoals(ctx, scope, GoalRevision{
		RequestID: "reopen-research", Expected: 0, Goal: "redo research",
		Affected: []string{"research"},
	}))
	rev1 := planRevisionPointer(1)
	for _, tc := range []struct{ name, ref string }{
		{"old id after revision", "alpha"},
		{"old key after revision", "key:research"},
		{"old name after revision", "research"},
		{"old member after revision", memberID},
		{"old run after revision", oldRun},
	} {
		t.Run(tc.name, func(t *testing.T) {
			name := "after_" + strings.ReplaceAll(tc.name, " ", "_")
			_, err := r.SpawnBatchWithReceipts(ctx, scope, []SpawnRequest{{
				StepID: tc.ref, Key: "after-" + name, Name: name, Query: "x",
				ExplicitPlan: true, ExpectedPlanRevision: rev1,
			}})
			require.ErrorIs(t, err, ErrConflict)
		})
	}
	fresh, err := r.SpawnBatchWithReceipts(ctx, scope, []SpawnRequest{{
		StepID: "beta", Key: "key:beta", Name: "beta", Query: "beta work",
		ExplicitPlan: true, ExpectedPlanRevision: rev1,
	}})
	require.NoError(t, err)
	require.Equal(t, "beta", fresh[0].StepID)
}
