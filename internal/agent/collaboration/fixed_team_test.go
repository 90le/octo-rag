package collaboration

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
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

func TestFixedTeamRejectsTransitiveCyclesAndUnsatisfiablePlans(t *testing.T) {
	plan := FixedTeamPlan{ID: "team", Revision: 1, Entry: "entry", Seats: map[string]FixedSeat{}}
	for _, name := range []string{"writer", "reviewer", "checker"} {
		plan.Seats[name] = FixedSeat{Target: MemberRef{Ref: name, Version: 1}, Optional: true}
	}
	deps := func(name string, depends ...string) {
		seat := plan.Seats[name]
		seat.Dependencies = depends
		plan.Seats[name] = seat
	}
	deps("writer", "checker")
	deps("reviewer", TeamSeat{ReviewOf: "writer"}.Dependencies()...)
	require.True(t, plan.valid())
	deps("checker", "reviewer")
	require.False(t, plan.valid(), "an optional cycle must fail too")
	deps("checker", "missing")
	require.False(t, plan.valid())
	deps("checker")
	deps("writer", "checker", "checker")
	require.False(t, plan.valid())
	deps("writer", "checker")
	for i := 0; i < 4; i++ {
		name := fmt.Sprintf("vendor_%d", i)
		plan.Seats[name] = FixedSeat{Target: MemberRef{Kind: MemberOctoProduct, Ref: name, Version: 1}}
	}
	require.False(t, plan.valid(), "a fourth mandatory product cannot be bound")
}

func TestFixedTeamCoordinatorRunFencesFailureAndProjection(t *testing.T) {
	store, scope := testStore(t)
	scope.ID = "fixed-run"
	scope.SessionID = "fixed-parent"
	ctx := t.Context()
	rt := New(store, nil)
	b, err := rt.AcquireLocalParent(ctx, scope)
	require.NoError(t, err)
	defer b.End(false)
	require.NoError(t, rt.ConfigureLocal(ctx, scope, b.ParentOwner, &types.CollaborationConfig{Mode: types.CollaborationModeAuto, Members: []types.CollaborationMember{{Name: "work"}}}))
	plan := FixedTeamPlan{ID: "team", Revision: 1, Entry: "entry", Seats: map[string]FixedSeat{"work": {Target: MemberRef{Ref: "member", Version: 1}}}}
	require.NoError(t, b.BindFixedTeam(ctx, plan))
	d := FixedDecision{Actor: "entry", Revision: read(t, store, scope).PlanRevision, CoordinatorRunID: "private-run"}
	require.NoError(t, b.StartFixedCoordinator(ctx, d, nil))
	other := d
	other.CoordinatorRunID = "stale"
	require.ErrorIs(t, b.FailFixedCoordinator(ctx, other, context.Canceled), ErrConflict)
	require.ErrorIs(t, b.ReturnFixedTeam(ctx, other, 0, "stale"), ErrConflict)
	require.NoError(t, b.FailFixedCoordinator(ctx, d, fmt.Errorf("private upstream details: %w", ErrModelBudget)))
	g := read(t, store, scope)
	record := g.FixedTeam.CoordinatorRun
	require.Equal(t, "failed", record.Status)
	require.Equal(t, "model_budget", record.ErrorCode)
	require.False(t, record.FinishedAt.IsZero())
	require.Empty(t, g.Members)
	require.Empty(t, g.Events)
	data, err := json.Marshal(g)
	require.NoError(t, err)
	require.NotContains(t, string(data), "private upstream details")
	data, err = json.Marshal(g.StatusView())
	require.NoError(t, err)
	require.NotContains(t, string(data), d.CoordinatorRunID)
	require.ErrorIs(t, b.ReturnFixedTeam(ctx, d, g.NextSequence, "late"), ErrConflict)
}

func TestFixedTeamConclusionPersistsCoordinatorSourceProof(t *testing.T) {
	store, scope := testStore(t)
	scope.ID, scope.SessionID = "fixed-proof", "fixed-proof-parent"
	ctx := t.Context()
	rt := New(store, nil)
	b, err := rt.AcquireLocalParent(ctx, scope)
	require.NoError(t, err)
	defer b.End(false)
	require.NoError(t, rt.ConfigureLocal(ctx, scope, b.ParentOwner,
		&types.CollaborationConfig{Mode: types.CollaborationModeAuto, Members: []types.CollaborationMember{{Name: "work"}}}))
	plan := FixedTeamPlan{
		ID: "team", Revision: 1, Entry: "entry",
		Seats: map[string]FixedSeat{"work": {Target: MemberRef{Ref: "member", Version: 1}}},
	}
	require.NoError(t, b.BindFixedTeam(ctx, plan))
	d := FixedDecision{Actor: "entry", Revision: read(t, store, scope).PlanRevision, CoordinatorRunID: "coordinator-run"}
	require.NoError(t, b.StartFixedCoordinator(ctx, d, nil))
	source := types.ResumeSource{
		Kind: types.ResumeSourceKindChunk, KnowledgeBaseID: "kb-a", KnowledgeID: "doc-a",
		ChunkID: "chunk-a", ContentRevision: 1, Digest: strings.Repeat("c", 64),
	}
	proof := &types.ResultSourceProof{
		Version: types.ResultSourceProofVersion, Complete: true,
		Authority: types.SourceProofAuthorityRuntime, Sources: []types.ResumeSource{source},
	}
	g := read(t, store, scope)
	require.NoError(t, b.ReturnFixedTeam(ctx, d, g.NextSequence, "verified coordinator conclusion", proof))
	g = read(t, store, scope)
	require.Len(t, g.Events, 1)
	event := g.Events[0]
	require.Equal(t, "message", event.Kind)
	require.Equal(t, "team_coordinator", event.From)
	sources, required, err := ValidateCollaborationEventProof(event)
	require.NoError(t, err)
	require.True(t, required)
	require.Equal(t, []types.ResumeSource{source}, sources)

	changed := event
	changed.Content = "tampered conclusion"
	_, _, err = ValidateCollaborationEventProof(changed)
	require.ErrorIs(t, err, errInvalidEventProof)
}

func TestFixedTeamDistinctProductLimitSpansBatches(t *testing.T) {
	ref := MemberRef{Ref: "next", Version: 1, Kind: MemberOctoProduct}
	team := &FixedTeamState{Plan: FixedTeamPlan{Entry: "entry", Seats: map[string]FixedSeat{"new": {Target: ref, Optional: true}}}, SharedBudget: true}
	g := &Group{Status: "active", ParentOwner: "owner", ParentLease: time.Now().Add(time.Minute), FixedTeam: team}
	for i := 0; i < FixedProductLimit; i++ {
		g.Members = append(g.Members, &Member{Name: fmt.Sprintf("product_%d", i), Target: MemberRef{Kind: MemberOctoProduct, Ref: fmt.Sprintf("bound%d", i), Version: 1}})
	}
	ctx := context.WithValue(t.Context(), parentOwnerKey{}, "owner")
	ctx = context.WithValue(ctx, fixedDecisionKey{}, FixedDecision{Actor: "entry"})
	require.ErrorIs(t, g.guardFixedBatch(ctx, []SpawnRequest{{Name: "new", Target: ref}}), ErrBudgetExceeded)
}
