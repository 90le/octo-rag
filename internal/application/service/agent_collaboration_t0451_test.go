package service

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/agent/collaboration"
	"github.com/Tencent/WeKnora/internal/models/chat"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

func TestT0451ChannelGoalRevisionAffectedMapsExactCurrentRuns(t *testing.T) {
	f := newChannelTestTurn(t)
	f.attach(t)
	group := f.group(t)
	require.GreaterOrEqual(t, len(group.Members), 2)
	kept, changed := group.Members[0], group.Members[1]
	keptRun, changedRun := kept.Runs[0].ID, changed.Runs[0].ID
	ctx := f.ctx

	for _, cmd := range []types.ChannelGoalRevision{
		{RequestID: "mixed", Goal: "both", Keep: []types.ChannelRunRef{{TaskID: kept.ID, RunID: keptRun}}, Affected: []types.ChannelRunRef{{TaskID: changed.ID, RunID: changedRun}}},
		{RequestID: "empty-ref", Goal: "empty", Affected: []types.ChannelRunRef{{}}},
	} {
		require.ErrorIs(t, f.control.Revise(ctx, cmd), collaboration.ErrInvalidControl)
	}
	for _, ref := range []types.ChannelRunRef{
		{TaskID: changed.ID, RunID: "missing-run"},
		{TaskID: "missing-member", RunID: changedRun},
		{TaskID: kept.ID, RunID: changedRun},
	} {
		require.ErrorIs(t, f.control.Revise(ctx, types.ChannelGoalRevision{RequestID: "bad-" + ref.TaskID, Goal: "bad", Affected: []types.ChannelRunRef{ref}}), collaboration.ErrConflict)
	}
	require.EqualValues(t, 0, f.group(t).PlanRevision)

	cmd := types.ChannelGoalRevision{
		RequestID: "redo-second", Expected: 0, Goal: "redo the changed step",
		Affected: []types.ChannelRunRef{{TaskID: changed.ID, RunID: changedRun}},
	}
	require.NoError(t, f.control.Revise(ctx, cmd))
	require.NoError(t, f.control.Revise(ctx, cmd), "the same request replays without a second revision")
	revised := f.group(t)
	require.EqualValues(t, 1, revised.PlanRevision)
	require.True(t, revised.AcceptsRun(kept.ID, keptRun))
	require.False(t, revised.AcceptsRun(changed.ID, changedRun))
	step := revised.PlanSteps[changed.ID]
	if step == nil {
		for _, candidate := range revised.PlanSteps {
			if candidate != nil && candidate.MemberID == changed.ID {
				step = candidate
			}
		}
	}
	require.NotNil(t, step)
	require.EqualValues(t, 0, step.Revision, "the affected step is invalidated under the new revision")

	stale := types.ChannelGoalRevision{RequestID: "stale", Expected: 0, Goal: "stale", Affected: []types.ChannelRunRef{{TaskID: kept.ID, RunID: keptRun}}}
	require.ErrorIs(t, f.control.Revise(ctx, stale), collaboration.ErrConflict)
	require.EqualValues(t, 1, f.group(t).PlanRevision)
}

type revisingPlannerModel struct {
	fakeAgentChatModel
	mu      sync.Mutex
	turn    int
	input   string
	revise  func()
	revised bool
}

func (m *revisingPlannerModel) ChatStream(_ context.Context, msgs []chat.Message, _ *chat.ChatOptions) (<-chan types.StreamResponse, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.turn++
	for _, msg := range msgs {
		m.input += msg.Content
	}
	if !m.revised {
		m.revised = true
		if m.revise != nil {
			m.revise()
		}
		// A revision landed under the running planner, fencing its decision.
		return nil, collaboration.ErrConflict
	}
	resp := types.StreamResponse{ResponseType: types.ResponseTypeAnswer, Done: true, FinishReason: "stop", Content: "revised combined report"}
	switch m.turn {
	case 2:
		resp.FinishReason, resp.Content = "tool_calls", ""
		resp.ToolCalls = []types.LLMToolCall{{ID: "team_assign", Type: "function", Function: types.FunctionCall{Name: "team_assign", Arguments: `{"members":["research"]}`}}}
	case 3:
		resp.FinishReason, resp.Content = "tool_calls", ""
		resp.ToolCalls = []types.LLMToolCall{{ID: "team_results", Type: "function", Function: types.FunctionCall{Name: "team_results", Arguments: `{}`}}}
	}
	ch := make(chan types.StreamResponse, 1)
	ch <- resp
	close(ch)
	return ch, nil
}

func TestT0451FixedCoordinatorRebuildsOnAffectedRevision(t *testing.T) {
	f := newChannelTestTurn(t)
	ctx, cancel := context.WithTimeout(f.ctx, 20*time.Second)
	defer cancel()
	rt := collaboration.New(f.service.Runtime.Store, func(_ context.Context, w collaboration.Work) (collaboration.Result, error) {
		if w.Member.Name != "research" {
			return collaboration.Result{}, collaboration.ErrScope
		}
		return collaboration.Result{Answer: "confirmed revised coverage"}, nil
	})
	rt.Poll = 20 * time.Millisecond
	rt.Start(ctx)
	defer func() {
		stop, done := context.WithTimeout(context.Background(), 5*time.Second)
		defer done()
		require.NoError(t, rt.Stop(stop))
	}()
	b, err := rt.AcquireLocalParent(ctx, f.scope)
	require.NoError(t, err)
	defer b.End(false)
	require.NoError(t, rt.ConfigureLocal(ctx, b.Scope, b.ParentOwner,
		&types.CollaborationConfig{Mode: types.CollaborationModeAuto, Members: []types.CollaborationMember{{Name: "research"}}}))
	c := &teamCoordinator{
		parent: b, actor: "planner", query: "verify coverage", check: func(context.Context) error { return nil },
		workers: map[string]channelWorkerGrant{"research": {ticket: "local-ticket"}},
		team: collaboration.AdmittedTeam{
			ID: "team", Revision: 1, LeadAgentID: "entry",
			Versions: map[string]int64{"team_coordinator": 1}, CoordinatorAgentID: "planner",
			Seats: []collaboration.TeamSeat{{Name: "research", Ref: "researcher", Revision: 2, Kind: "local", Role: "review"}},
		},
	}
	require.NoError(t, b.BindFixedTeam(ctx, c.runtimePlan()))
	b.ModelBudget = b.FixedModelBudget(8)
	seed := collaboration.FixedDecision{Actor: "planner", Revision: 0, CoordinatorRunID: "seed"}
	_, err = rt.SpawnBatch(b.FixedContext(ctx, seed), f.scope, []collaboration.SpawnRequest{{
		Name: "research", Key: "fixed:research", Target: collaboration.MemberRef{Ref: "researcher", Version: 2},
		Query: "verify coverage", Config: "local-ticket", Role: "review", ExplicitPlan: true,
	}})
	require.NoError(t, err)
	require.Eventually(t, func() bool {
		g := f.group(t)
		return len(g.Members) == 1 && len(g.Members[0].Runs) == 1 && g.Members[0].Runs[0].State == "succeeded"
	}, 5*time.Second, 20*time.Millisecond, "the first assignment must complete before the user revises it")
	var reviseErr error
	model := &revisingPlannerModel{revise: func() {
		reviseErr = rt.ReviseGoals(b.Context(ctx), f.scope, collaboration.GoalRevision{
			RequestID: "redo-research", Expected: 0, Goal: "redo research for the revised goal",
			Affected: []string{"research"},
		})
	}}
	require.NoError(t, c.run(ctx, model, &types.CustomAgent{ID: "planner"}, &types.AgentConfig{MaxIterations: 6}))
	require.NoError(t, reviseErr)

	g := f.group(t)
	require.EqualValues(t, 1, g.PlanRevision)
	require.EqualValues(t, 1, g.FixedTeam.Plan.Revision, "the fixed team template itself is not rebound")
	require.NotNil(t, g.FixedTeam.CoordinatorRun)
	require.EqualValues(t, 1, g.FixedTeam.CoordinatorRun.PlanRevision)
	require.Equal(t, "succeeded", g.FixedTeam.CoordinatorRun.Status)
	require.Contains(t, g.FixedTeam.Handoff, "revised combined report")
	require.Contains(t, g.FixedTeam.Handoff, "research")
	require.Contains(t, model.input, "confirmed revised coverage", "the rebuilt coordinator reads the revised worker result")
	require.Equal(t, 3, g.FixedTeam.Used, "coordinator reservation, the seed assignment and the revised assignment accumulate")
	require.Contains(t, model.input, `"plan_revision":1`)
	require.Contains(t, model.input, "redo research for the revised goal")
	require.NotContains(t, g.FixedTeam.Handoff, "private")
}

type repeatedRevisionPlanner struct {
	fakeAgentChatModel
	revisions int
	calls     int
	revise    func(expected int64) error
	reviseErr error
}

func toolCallResponse(name, args string) (<-chan types.StreamResponse, error) {
	ch := make(chan types.StreamResponse, 1)
	ch <- types.StreamResponse{
		Done: true, FinishReason: "tool_calls",
		ToolCalls: []types.LLMToolCall{{ID: name, Type: "function", Function: types.FunctionCall{Name: name, Arguments: args}}},
	}
	close(ch)
	return ch, nil
}

func (m *repeatedRevisionPlanner) ChatStream(_ context.Context, _ []chat.Message, _ *chat.ChatOptions) (<-chan types.StreamResponse, error) {
	m.calls++
	if m.revisions < 6 {
		if m.calls%2 == 1 {
			return toolCallResponse("team_assign", `{"members":["research"]}`)
		}
		m.reviseErr = m.revise(int64(m.revisions))
		m.revisions++
		// The accepted revision fences this coordinator decision.
		return nil, collaboration.ErrConflict
	}
	switch m.calls {
	case 13:
		return toolCallResponse("team_assign", `{"members":["research"]}`)
	case 14:
		return toolCallResponse("team_results", `{}`)
	}
	ch := make(chan types.StreamResponse, 1)
	ch <- types.StreamResponse{ResponseType: types.ResponseTypeAnswer, Done: true, FinishReason: "stop", Content: "revised after six revisions"}
	close(ch)
	return ch, nil
}

// TestT0451CoordinatorRebuildsAcrossRepeatedRevisions proves there is no
// implicit rebuild cap: six consecutive valid user revisions each refresh the
// coordinator decision and the last round produces the handoff.
func TestT0451CoordinatorRebuildsAcrossRepeatedRevisions(t *testing.T) {
	f := newChannelTestTurn(t)
	ctx, cancel := context.WithTimeout(f.ctx, 25*time.Second)
	defer cancel()
	rt := collaboration.New(f.service.Runtime.Store, func(_ context.Context, w collaboration.Work) (collaboration.Result, error) {
		if w.Member.Name != "research" {
			return collaboration.Result{}, collaboration.ErrScope
		}
		return collaboration.Result{Answer: "round answer"}, nil
	})
	rt.Poll = 20 * time.Millisecond
	rt.Start(ctx)
	defer func() {
		stop, done := context.WithTimeout(context.Background(), 5*time.Second)
		defer done()
		require.NoError(t, rt.Stop(stop))
	}()
	b, err := rt.AcquireLocalParent(ctx, f.scope)
	require.NoError(t, err)
	defer b.End(false)
	require.NoError(t, rt.ConfigureLocal(ctx, b.Scope, b.ParentOwner,
		&types.CollaborationConfig{Mode: types.CollaborationModeAuto, Members: []types.CollaborationMember{{Name: "research"}}}))
	c := &teamCoordinator{
		parent: b, actor: "planner", query: "verify coverage", check: func(context.Context) error { return nil },
		workers: map[string]channelWorkerGrant{"research": {ticket: "local-ticket"}},
		team: collaboration.AdmittedTeam{
			ID: "team", Revision: 1, LeadAgentID: "entry",
			Versions: map[string]int64{"team_coordinator": 1}, CoordinatorAgentID: "planner",
			Seats: []collaboration.TeamSeat{{Name: "research", Ref: "researcher", Revision: 2, Kind: "local", Role: "review"}},
		},
	}
	require.NoError(t, b.BindFixedTeam(ctx, c.runtimePlan()))
	b.ModelBudget = b.FixedModelBudget(32)
	var requested []int64
	model := &repeatedRevisionPlanner{revise: func(expected int64) error {
		requested = append(requested, expected)
		return rt.ReviseGoals(b.Context(ctx), f.scope, collaboration.GoalRevision{
			RequestID: fmt.Sprintf("redo-%d", expected), Expected: expected,
			Goal: "redo research for revision", Affected: []string{"research"},
		})
	}}
	require.NoError(t, c.run(ctx, model, &types.CustomAgent{ID: "planner"}, &types.AgentConfig{MaxIterations: 40}))
	require.NoError(t, model.reviseErr)
	require.Equal(t, []int64{0, 1, 2, 3, 4, 5}, requested)
	g := f.group(t)
	require.EqualValues(t, 6, g.PlanRevision)
	require.NotNil(t, g.FixedTeam.CoordinatorRun)
	require.EqualValues(t, 6, g.FixedTeam.CoordinatorRun.PlanRevision)
	require.Equal(t, "succeeded", g.FixedTeam.CoordinatorRun.Status)
	require.Contains(t, g.FixedTeam.Handoff, "revised after six revisions")
	require.GreaterOrEqual(t, g.FixedTeam.Used, 2)
}
