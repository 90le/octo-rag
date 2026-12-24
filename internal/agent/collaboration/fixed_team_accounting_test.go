package collaboration

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func fixedAccountingFixture(t *testing.T) (*Group, context.Context, map[string]FixedSeat) {
	t.Helper()
	seats := map[string]FixedSeat{
		"retained": {Target: MemberRef{Ref: "local", Version: 1}},
		"released": {Target: MemberRef{Kind: MemberOctoProduct, Ref: "vendor", Version: 1}},
	}
	plan := FixedTeamPlan{ID: "team", Revision: 1, Entry: "planner", Seats: seats}
	retained := &Member{
		ID: "m-retained", Name: "retained", ConfigJSON: "ticket-r1", Target: seats["retained"].Target,
		Runs: []*Run{{ID: "run-r2", State: "succeeded", Query: "q-retained", StepID: "step-r", AcceptedPlanRevision: 2}},
	}
	released := &Member{
		ID: "m-released", Name: "released", ConfigJSON: "ticket-p1", Target: seats["released"].Target,
		Runs: []*Run{{ID: "run-p1", State: "interrupted", Query: "q-same", StepID: "step-p", AcceptedPlanRevision: 1, CancelRequested: true}},
	}
	g := &Group{
		Status: "active", ParentOwner: "owner", ParentLease: time.Now().Add(time.Minute),
		PlanRevision: 2, Members: []*Member{retained, released},
		PlanSteps: map[string]*PlanStep{
			"step-r": {ID: "step-r", Key: "fixed:retained", Name: "retained", Target: seats["retained"].Target, Revision: 2, Explicit: true, MemberID: "m-retained", RunID: "run-r2"},
			"step-p": {ID: "step-p", Key: "fixed:released", Name: "released", Target: seats["released"].Target, Revision: 0, Explicit: true, MemberID: "m-released", RunID: "run-p1"},
		},
		Requests:  map[string]string{"fixed:retained": "m-retained", "fixed:released": "m-released"},
		Goals:     &GoalPlan{Keep: map[string]retainedRun{"m-retained": {RunID: "run-r2"}}},
		FixedTeam: &FixedTeamState{Plan: plan, SharedBudget: true, Used: 10, Questions: 4},
	}
	ctx := context.WithValue(context.Background(), parentOwnerKey{}, "owner")
	ctx = context.WithValue(ctx, fixedDecisionKey{}, FixedDecision{Actor: "planner", Revision: 2})
	return g, ctx, seats
}

func TestT0451FixedTeamGuardChargesRedoAndReplaysByIdentity(t *testing.T) {
	t.Run("retained replay is free", func(t *testing.T) {
		g, ctx, seats := fixedAccountingFixture(t)
		req := SpawnRequest{Name: "retained", Key: "fixed:retained", Target: seats["retained"].Target, Query: "q-retained", Config: "ticket-r1", ExplicitPlan: true}
		require.NoError(t, g.guardFixedBatch(ctx, []SpawnRequest{req}))
		require.Equal(t, 10, g.FixedTeam.Used)
		require.Equal(t, 4, g.FixedTeam.Questions)
	})
	t.Run("retained changed query conflicts", func(t *testing.T) {
		g, ctx, seats := fixedAccountingFixture(t)
		req := SpawnRequest{Name: "retained", Key: "fixed:retained", Target: seats["retained"].Target, Query: "q-new", Config: "ticket-r1", ExplicitPlan: true}
		require.ErrorIs(t, g.guardFixedBatch(ctx, []SpawnRequest{req}), ErrConflict)
		require.Equal(t, 10, g.FixedTeam.Used)
		require.Equal(t, 4, g.FixedTeam.Questions)
	})
	t.Run("released same query redo charges", func(t *testing.T) {
		g, ctx, seats := fixedAccountingFixture(t)
		req := SpawnRequest{Name: "released", Key: "fixed:released", Target: seats["released"].Target, Query: "q-same", Config: "ticket-p1", ExplicitPlan: true}
		require.NoError(t, g.guardFixedBatch(ctx, []SpawnRequest{req}))
		require.Equal(t, 11, g.FixedTeam.Used)
		require.Equal(t, 5, g.FixedTeam.Questions)
	})
	t.Run("released changed query redo charges", func(t *testing.T) {
		g, ctx, seats := fixedAccountingFixture(t)
		req := SpawnRequest{Name: "released", Key: "fixed:released", Target: seats["released"].Target, Query: "q-new", Config: "ticket-p2", ExplicitPlan: true}
		require.NoError(t, g.guardFixedBatch(ctx, []SpawnRequest{req}))
		require.Equal(t, 11, g.FixedTeam.Used)
		require.Equal(t, 5, g.FixedTeam.Questions)
	})
	t.Run("reopened step replays current query and rejects old query", func(t *testing.T) {
		g, ctx, seats := fixedAccountingFixture(t)
		m := groupMemberByID(g, "m-released")
		m.ConfigJSON = "ticket-p2"
		m.Runs = append(m.Runs, &Run{ID: "run-p2", State: "succeeded", Query: "q-new", StepID: "step-p", AcceptedPlanRevision: 2})
		step := g.PlanSteps["step-p"]
		step.Revision, step.RunID = 2, "run-p2"
		g.Goals.Keep["m-released"] = retainedRun{RunID: "run-p2"}
		currentReq := SpawnRequest{Name: "released", Key: "fixed:released", Target: seats["released"].Target, Query: "q-new", Config: "ticket-p2", ExplicitPlan: true}
		require.NoError(t, g.guardFixedBatch(ctx, []SpawnRequest{currentReq}))
		require.Equal(t, 10, g.FixedTeam.Used)
		require.Equal(t, 4, g.FixedTeam.Questions)
		oldReq := SpawnRequest{Name: "released", Key: "fixed:released", Target: seats["released"].Target, Query: "q-same", Config: "ticket-p1", ExplicitPlan: true}
		require.ErrorIs(t, g.guardFixedBatch(ctx, []SpawnRequest{oldReq}), ErrConflict)
		require.Equal(t, 10, g.FixedTeam.Used)
		require.Equal(t, 4, g.FixedTeam.Questions)
	})
	t.Run("followup current replays the retained spawn request", func(t *testing.T) {
		g, ctx, seats := fixedAccountingFixture(t)
		m := groupMemberByID(g, "m-retained")
		m.Runs = append(m.Runs, &Run{ID: "run-r3", State: "succeeded", Query: "followup question", StepID: "step-r", AcceptedPlanRevision: 2})
		g.PlanSteps["step-r"].RunID = "run-r3"
		g.Goals.Keep["m-retained"] = retainedRun{RunID: "run-r3"}
		req := SpawnRequest{Name: "retained", Key: "fixed:retained", Target: seats["retained"].Target, Query: "q-retained", Config: "ticket-r1", ExplicitPlan: true}
		require.NoError(t, g.guardFixedBatch(ctx, []SpawnRequest{req}))
		require.Equal(t, 10, g.FixedTeam.Used)
		require.Equal(t, 4, g.FixedTeam.Questions)
	})
	t.Run("redo cannot bypass shared task limit", func(t *testing.T) {
		g, ctx, seats := fixedAccountingFixture(t)
		g.FixedTeam.Used = FixedTeamTaskLimit
		req := SpawnRequest{Name: "released", Key: "fixed:released", Target: seats["released"].Target, Query: "q-same", Config: "ticket-p1", ExplicitPlan: true}
		require.ErrorIs(t, g.guardFixedBatch(ctx, []SpawnRequest{req}), ErrBudgetExceeded)
	})
	t.Run("redo cannot bypass legacy product question limit", func(t *testing.T) {
		g, ctx, seats := fixedAccountingFixture(t)
		g.FixedTeam.SharedBudget = false
		g.FixedTeam.Questions = 5
		req := SpawnRequest{Name: "released", Key: "fixed:released", Target: seats["released"].Target, Query: "q-same", Config: "ticket-p1", ExplicitPlan: true}
		require.ErrorIs(t, g.guardFixedBatch(ctx, []SpawnRequest{req}), ErrScope)
	})
}
