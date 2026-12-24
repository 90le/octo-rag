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
		StepID: "alpha", Key: "research_key", Name: "research", Query: "research v1",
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
		{"historical key", "research_key"},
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
	for _, collision := range []struct{ name, key, step string }{
		{"other_key_name", "research", ""},                  // new key equals historical step name
		{"research_key", "other_name_key", ""},              // new name equals historical step key
		{"other_member_key", memberID, ""},                  // new key equals historical member id
		{"other_run_key", oldRun, ""},                       // new key equals historical run id
		{"other_id_key", "alpha", ""},                       // new key equals historical step id
		{"alpha", "new_alpha_key", ""},                      // new name equals historical step id
		{"new_explicit_step", "other_explicit_key", oldRun}, // new step id equals historical run id
	} {
		_, err := r.SpawnBatchWithReceipts(ctx, scope, []SpawnRequest{{
			StepID: collision.step, Key: collision.key, Name: collision.name, Query: "collision",
			ExplicitPlan: true, ExpectedPlanRevision: rev0,
		}})
		require.ErrorIs(t, err, ErrConflict, collision.name)
	}
	sameStep, err := r.SpawnBatchWithReceipts(ctx, scope, []SpawnRequest{{
		StepID: "shared_name", Key: "shared_name", Name: "shared_name", Query: "same step aliases",
		ExplicitPlan: true, ExpectedPlanRevision: rev0,
	}})
	require.NoError(t, err, "fields of the same new step may share a value")
	require.Equal(t, "shared_name", sameStep[0].StepID)
	sameReplay, err := r.SpawnBatchWithReceipts(ctx, scope, []SpawnRequest{{
		StepID: "shared_name", Key: "shared_name", Name: "shared_name", Query: "same step aliases",
		ExplicitPlan: true, ExpectedPlanRevision: rev0,
	}})
	require.NoError(t, err)
	require.True(t, sameReplay[0].Reused)
	_, err = r.SpawnBatchWithReceipts(ctx, scope, []SpawnRequest{
		{StepID: "batch_one", Key: "batch_one_key", Name: "batch_first", Query: "a", ExplicitPlan: true, ExpectedPlanRevision: rev0},
		{StepID: "batch_two", Key: "batch_two_key", Name: "batch_one", Query: "b", ExplicitPlan: true, ExpectedPlanRevision: rev0},
	})
	require.ErrorIs(t, err, ErrConflict, "a sibling name must not alias another explicit step id in the same batch")

	replay, err := r.SpawnBatchWithReceipts(ctx, scope, []SpawnRequest{{
		StepID: "alpha", Key: "research_key", Name: "research", Query: "research v1",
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
		{"old key after revision", "research_key"},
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

func TestT0451PreExistingAliasConflictFailsClosed(t *testing.T) {
	g := &Group{PlanSteps: map[string]*PlanStep{
		"step-a": {ID: "step-a", Key: "dup", Name: "first", MemberID: "m-a", RunID: "r-a"},
		"step-b": {ID: "step-b", Key: "key-b", Name: "dup", MemberID: "m-b", RunID: "r-b"},
	}}
	for _, tc := range []struct {
		name   string
		req    SpawnRequest
		stepID string
		ownID  string
	}{
		{"new key touches ambiguous alias", SpawnRequest{Key: "dup", Name: "third"}, "step-c", ""},
		{"new name touches ambiguous alias", SpawnRequest{Key: "key-c", Name: "dup"}, "step-c", ""},
		{"reactivation cannot trust ambiguous own alias", SpawnRequest{Key: "dup", Name: "first"}, "step-a", "step-a"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require.ErrorIs(t, g.checkPlanStepAliasAdmission(tc.req, tc.stepID, tc.ownID), ErrConflict)
		})
	}
	require.NoError(t, g.checkPlanStepAliasAdmission(SpawnRequest{Key: "fresh", Name: "fresh"}, "fresh", ""))
}
