package service

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"strings"
	"sync"
	"sync/atomic"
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
	var queryMu sync.Mutex
	var workerQueries []string
	rt := collaboration.New(f.service.Runtime.Store, func(_ context.Context, w collaboration.Work) (collaboration.Result, error) {
		queryMu.Lock()
		workerQueries = append(workerQueries, w.Run.Query)
		queryMu.Unlock()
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
	requireRecordedWorkerQuery(t, workerQueries,
		`"question":"verify coverage"`, `"goal_revision":1`, `"revision_goal":"redo research for the revised goal"`)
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
	var queryMu sync.Mutex
	var workerQueries []string
	rt := collaboration.New(f.service.Runtime.Store, func(_ context.Context, w collaboration.Work) (collaboration.Result, error) {
		queryMu.Lock()
		workerQueries = append(workerQueries, w.Run.Query)
		queryMu.Unlock()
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
			Goal: fmt.Sprintf("redo research round %d", expected+1), Affected: []string{"research"},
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
	requireRecordedWorkerQuery(t, workerQueries,
		`"question":"verify coverage"`, `"goal_revision":6`, `"revision_goal":"redo research round 6"`)
}

func requireRecordedWorkerQuery(t *testing.T, queries []string, wants ...string) {
	t.Helper()
	for _, query := range queries {
		matched := true
		for _, want := range wants {
			if !strings.Contains(query, want) {
				matched = false
				break
			}
		}
		if matched {
			return
		}
	}
	t.Fatalf("no worker Work.Run.Query contained %v; recorded %v", wants, queries)
}

type fixedProductTestExecutor struct{}

func (*fixedProductTestExecutor) Kind() collaboration.MemberKind {
	return collaboration.MemberOctoProduct
}

func (*fixedProductTestExecutor) Capabilities(_ context.Context, w collaboration.Work) error {
	if w.Member.Target.Kind != collaboration.MemberOctoProduct {
		return collaboration.ErrScope
	}
	return nil
}

func (*fixedProductTestExecutor) Execute(_ context.Context, w collaboration.Work) (collaboration.Result, error) {
	handle := *w.Run.Remote
	handle.TurnID, handle.Receipt, handle.Digest, handle.Cursor = "turn-"+w.Run.ID, "receipt-"+w.Run.ID, "digest-"+w.Run.ID, 1
	return collaboration.Result{Remote: &handle}, nil
}

func (*fixedProductTestExecutor) Followup(context.Context, collaboration.ExecutionHandle, collaboration.Work) (collaboration.Result, error) {
	return collaboration.Result{}, collaboration.ErrScope
}

func (*fixedProductTestExecutor) Cancel(context.Context, collaboration.Work) error { return nil }

func (*fixedProductTestExecutor) Lookup(context.Context, collaboration.Work) (collaboration.Result, error) {
	return collaboration.Result{}, collaboration.ErrScope
}

func TestT0451FixedTeamRevisionRetainsRunningProductAndAdoptsReceipt(t *testing.T) {
	f := newChannelTestTurn(t)
	ctx, cancel := context.WithTimeout(f.ctx, 20*time.Second)
	defer cancel()
	rt := collaboration.New(f.service.Runtime.Store, nil)
	require.NoError(t, rt.RegisterExecutor(&fixedProductTestExecutor{}))
	b, err := rt.AcquireLocalParent(ctx, f.scope)
	require.NoError(t, err)
	defer b.End(false)
	require.NoError(t, rt.ConfigureLocal(ctx, b.Scope, b.ParentOwner, &types.CollaborationConfig{
		Mode: types.CollaborationModeAuto, MaxConcurrency: 4,
		Members: []types.CollaborationMember{{Name: "product_a"}, {Name: "product_b"}},
	}))
	targetA := collaboration.MemberRef{Kind: collaboration.MemberOctoProduct, Ref: "vendor-a", Version: 1}
	targetB := collaboration.MemberRef{Kind: collaboration.MemberOctoProduct, Ref: "vendor-b", Version: 1}
	c := &teamCoordinator{
		parent: b, actor: "planner", query: "original question", check: func(context.Context) error { return nil },
		team: collaboration.AdmittedTeam{
			ID: "team", Revision: 1, LeadAgentID: "entry",
			Versions: map[string]int64{"team_coordinator": 1}, CoordinatorAgentID: "planner",
			Seats: []collaboration.TeamSeat{
				{Name: "product_a", Ref: "vendor-a", Revision: 1, Kind: "octo_product", Role: "external"},
				{Name: "product_b", Ref: "vendor-b", Revision: 1, Kind: "octo_product", Role: "external"},
			},
		},
	}
	require.NoError(t, b.BindFixedTeam(ctx, c.runtimePlan()))

	var closedA, closedB, closedB2, readsA atomic.Int32
	newGrant := func(ticket string, closed *atomic.Int32, read func(collaboration.ExecutionHandle) (string, error)) collaboration.FixedProductGrant {
		return collaboration.FixedProductGrant{
			Ticket: ticket,
			Check:  func(context.Context) error { return nil },
			Close:  func() { closed.Add(1) },
			Read: func(_ context.Context, handle collaboration.ExecutionHandle) (string, error) {
				if read != nil {
					return read(handle)
				}
				return "unused " + handle.RunID, nil
			},
		}
	}
	c.products = map[string]collaboration.FixedProductGrant{
		"product_a": newGrant("ticket-a", &closedA, func(handle collaboration.ExecutionHandle) (string, error) {
			readsA.Add(1)
			return "A adopted for " + handle.RunID, nil
		}),
		"product_b": newGrant("ticket-b", &closedB, nil),
	}
	c.productTasks = map[string]string{"product_a": "ask A", "product_b": "ask B"}
	c.roster = map[string]string{"product_a": "A summary", "product_b": "B summary"}

	d0 := collaboration.FixedDecision{Actor: "planner", Revision: 0, CoordinatorRunID: "seed"}
	require.NoError(t, b.StartFixedCoordinator(ctx, d0, nil))
	seed, err := rt.SpawnBatchWithReceipts(b.FixedContext(ctx, d0), f.scope, []collaboration.SpawnRequest{
		{Name: "product_a", Key: "fixed:product_a", Target: targetA, Config: "ticket-a", Query: "ticket-a", Role: "external", ExplicitPlan: true},
		{Name: "product_b", Key: "fixed:product_b", Target: targetB, Config: "ticket-b", Query: "ticket-b", Role: "external", ExplicitPlan: true},
	})
	require.NoError(t, err)
	rt.TickLocal(ctx, f.scope)
	require.Eventually(t, func() bool {
		g := f.group(t)
		if len(g.Members) != 2 {
			return false
		}
		for _, m := range g.Members {
			if len(m.Runs) == 0 || m.Runs[len(m.Runs)-1].State != "waiting" {
				return false
			}
		}
		return true
	}, 5*time.Second, 10*time.Millisecond, "both product requests must be running externally")
	running := f.group(t)
	var memberA, memberB *collaboration.Member
	for _, m := range running.Members {
		switch m.Name {
		case "product_a":
			memberA = m
		case "product_b":
			memberB = m
		}
	}
	require.NotNil(t, memberA)
	require.NotNil(t, memberB)
	runA := seed[0].RunID
	runB := seed[1].RunID
	require.Equal(t, runA, memberA.Runs[len(memberA.Runs)-1].ID)
	require.Equal(t, "waiting", memberA.Runs[len(memberA.Runs)-1].State)
	require.Equal(t, runB, memberB.Runs[len(memberB.Runs)-1].ID)

	require.NoError(t, rt.ReviseGoals(b.Context(ctx), f.scope, collaboration.GoalRevision{
		RequestID: "redo-b", Expected: 0, Goal: "only product B changed",
		AffectedRuns: []collaboration.RunRef{{TaskID: memberB.ID, RunID: runB}},
	}))
	revised := f.group(t)
	require.EqualValues(t, 1, revised.PlanRevision)
	require.True(t, revised.AcceptsRun(memberA.ID, runA), "the running unaffected product stays retained")
	require.False(t, revised.AcceptsRun(memberB.ID, runB))
	var revisedB *collaboration.Member
	for _, m := range revised.Members {
		if m.ID == memberB.ID {
			revisedB = m
		}
	}
	require.NotNil(t, revisedB)
	require.Equal(t, "interrupted", revisedB.Runs[len(revisedB.Runs)-1].State)

	c.plan = 1
	c.releaseInvalidatedProducts(ctx)
	require.Zero(t, closedA.Load(), "an unaffected running product grant must not be closed")
	require.Equal(t, int32(1), closedB.Load(), "only the invalidated product grant is released")
	require.Contains(t, c.products, "product_a")
	require.NotContains(t, c.products, "product_b")
	require.Equal(t, "ticket-a", c.products["product_a"].Ticket)

	// Adopt the still-running product A receipt after the revision.
	handleA := *memberA.Runs[len(memberA.Runs)-1].Remote
	require.NoError(t, rt.ResolveRemote(ctx, b.Scope, handleA, collaboration.Result{Answer: "external A answer"}))
	tools := c.tools()
	results, err := tools[2].Execute(ctx, json.RawMessage(`{}`))
	require.NoError(t, err)
	require.True(t, results.Success)
	require.Contains(t, results.Output, "A adopted for "+runA)
	require.Equal(t, int32(1), readsA.Load())
	require.Equal(t, runA, c.observed["product_a"])
	require.NotContains(t, c.observed, "product_b")
	require.Zero(t, closedA.Load())
	require.Contains(t, c.products, "product_a")

	// Reassigning the invalidated product asks only for product B and binds a
	// fresh grant while leaving A untouched.
	assignCalls := 0
	var assigned map[string]string
	c.assignProducts = func(_ context.Context, _ *collaboration.Binding, questions map[string]string) (map[string]collaboration.FixedProductGrant, error) {
		assignCalls++
		assigned = maps.Clone(questions)
		return map[string]collaboration.FixedProductGrant{
			"product_b": newGrant("ticket-b2", &closedB2, nil),
		}, nil
	}
	assignedResult, err := tools[1].Execute(ctx, json.RawMessage(`{"members":["product_b"],"questions":{"product_b":"ask B v2"}}`))
	require.NoError(t, err)
	require.True(t, assignedResult.Success)
	require.Equal(t, 1, assignCalls)
	require.Equal(t, map[string]string{"product_b": "ask B v2"}, assigned)
	require.Equal(t, "ticket-a", c.products["product_a"].Ticket)
	require.Equal(t, "ticket-b2", c.products["product_b"].Ticket)
	require.Equal(t, "ask A", c.productTasks["product_a"])
	require.Equal(t, "ask B v2", c.productTasks["product_b"])
	require.Zero(t, closedA.Load())
	require.Equal(t, int32(1), closedB.Load())
	require.Zero(t, closedB2.Load())

	final := f.group(t)
	require.Equal(t, 4, final.FixedTeam.Used, "coordinator reservation, two seed assignments and the single revised assignment")
	require.Equal(t, 3, final.FixedTeam.Questions, "seed product A, seed product B and the revised product B question")
	for _, m := range final.Members {
		switch m.Name {
		case "product_a":
			require.Len(t, m.Runs, 1)
			require.Equal(t, runA, m.Runs[0].ID)
			require.Equal(t, "succeeded", m.Runs[0].State)
			require.Equal(t, "ticket-a", m.ConfigJSON)
		case "product_b":
			require.Len(t, m.Runs, 2)
			require.Equal(t, runB, m.Runs[0].ID)
			require.Equal(t, "interrupted", m.Runs[0].State)
			require.NotEqual(t, runB, m.Runs[1].ID)
			require.Equal(t, "queued", m.Runs[1].State)
			require.Equal(t, "ticket-b2", m.Runs[1].Query)
			require.Equal(t, "ticket-b2", m.ConfigJSON)
			require.EqualValues(t, 1, m.Runs[1].AcceptedPlanRevision)
		}
	}
}
