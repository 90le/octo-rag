package collaboration

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestFixedTeamOnlyCurrentPlannerCanSpawn(t *testing.T) {
	target := MemberRef{Kind: MemberOctoProduct, Ref: "vendor", Version: 3}
	plan := FixedTeamPlan{ID: "test", Revision: 1, Entry: "entry", Coordinator: "planner", CoordinatorRevision: 1, Seats: map[string]FixedSeat{"external": {Target: target}}}
	require.True(t, plan.valid())
	g := &Group{ParentOwner: "owner", ParentLease: time.Now().Add(time.Minute), Status: "active", FixedTeam: &FixedTeamState{Plan: plan, Used: 1}}
	requests := []SpawnRequest{{Name: "external", Target: target, Key: "fixed:external", Query: "ticket", Config: "ticket"}}
	owner := context.WithValue(t.Context(), parentOwnerKey{}, "owner")
	decision := func(actor string, rev int64) context.Context {
		return context.WithValue(owner, fixedDecisionKey{}, FixedDecision{Actor: actor, Revision: rev})
	}
	require.ErrorIs(t, g.guardFixedBatch(owner, requests), ErrConflict)
	require.ErrorIs(t, g.guardFixedBatch(decision("entry", 0), requests), ErrScope)
	require.ErrorIs(t, g.guardFixedBatch(decision("planner", 1), requests), ErrConflict)
	requests[0].Target.Version++
	require.ErrorIs(t, g.guardFixedBatch(decision("planner", 0), requests), ErrScope)
	requests[0].Target = target
	require.NoError(t, g.guardFixedBatch(decision("planner", 0), requests))
	require.Equal(t, 2, g.FixedTeam.Used)
	require.Equal(t, 1, g.FixedTeam.Questions)
	g.FixedTeam.Questions = 5
	require.ErrorIs(t, g.guardFixedBatch(decision("planner", 0), requests), ErrScope)
	g.FixedTeam.SharedBudget = true
	require.NoError(t, g.guardFixedBatch(decision("planner", 0), requests))
	require.Greater(t, g.FixedTeam.Questions, 5)
	g.FixedTeam.Used = FixedTeamTaskLimit
	require.ErrorIs(t, g.guardFixedBatch(decision("planner", 0), requests), ErrBudgetExceeded)
	g.FixedTeam.Handoff = "done"
	require.ErrorIs(t, g.guardFixedBatch(decision("planner", 0), requests), ErrConflict)
}
