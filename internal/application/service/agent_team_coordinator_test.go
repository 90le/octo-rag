package service

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/agent"
	"github.com/Tencent/WeKnora/internal/agent/collaboration"
	"github.com/Tencent/WeKnora/internal/agent/tools"
	"github.com/Tencent/WeKnora/internal/event"
	"github.com/Tencent/WeKnora/internal/models/chat"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

func TestCoordinatorResultsSourceProofRequiresEveryChildProof(t *testing.T) {
	source := types.ResumeSource{
		Kind: types.ResumeSourceKindChunk, KnowledgeBaseID: "kb-a", KnowledgeID: "doc-a",
		ChunkID: "chunk-a", ContentRevision: 1, Digest: strings.Repeat("a", 64),
	}
	rows := []coordinatorResult{{
		Name: "research", Status: "succeeded", Answer: "child answer",
		sourceProof: &types.ToolSourceProof{Complete: true, Sources: []types.ResumeSource{source}},
	}}
	proof := coordinatorResultsSourceProof(rows)
	require.True(t, proof.Complete)
	require.Equal(t, []types.ResumeSource{source}, proof.Sources)

	rows[0].sourceProof = &types.ToolSourceProof{Complete: false}
	proof = coordinatorResultsSourceProof(rows)
	require.False(t, proof.Complete)
	require.Empty(t, proof.Sources)

	rows[0].sourceProof = nil
	rows[0].Status = "failed"
	rows[0].Answer = ""
	require.True(t, coordinatorResultsSourceProof(rows).Complete,
		"status-only rows without model-visible child content need no knowledge proof")
}

type fixedPlannerModel struct {
	fakeAgentChatModel
	turn  int
	input string
}

func TestFixedIterationLimitKeepsOnlyExplicitBounds(t *testing.T) {
	require.Equal(t, types.UnlimitedMaxIterations, fixedIterationLimit())
	require.Equal(t, types.UnlimitedMaxIterations, fixedIterationLimit(0, -1))
	require.Equal(t, 5, fixedIterationLimit(0, -1, 9, 5))
	require.Equal(t, 3, fixedIterationLimit(3))
}

func (m *fixedPlannerModel) ChatStream(_ context.Context, msgs []chat.Message, _ *chat.ChatOptions) (<-chan types.StreamResponse, error) {
	for _, msg := range msgs {
		m.input += msg.Content
	}
	m.turn++
	resp := types.StreamResponse{ResponseType: types.ResponseTypeAnswer, Done: true, FinishReason: "stop", Content: "combined report"}
	if m.turn <= 2 {
		name, args := "team_assign", `{"members":["research"]}`
		if m.turn == 2 {
			name, args = "team_results", "{}"
		}
		resp.FinishReason = "tool_calls"
		resp.Content = ""
		resp.ToolCalls = []types.LLMToolCall{{ID: name, Type: "function", Function: types.FunctionCall{Name: name, Arguments: args}}}
	}
	out := make(chan types.StreamResponse, 1)
	out <- resp
	close(out)
	return out, nil
}

func TestFixedTeamIndependentCoordinatorHandoff(t *testing.T) {
	f := newChannelTestTurn(t)
	ctx, cancel := context.WithTimeout(f.ctx, 15*time.Second)
	defer cancel()
	rt := collaboration.New(f.service.Runtime.Store, func(_ context.Context, w collaboration.Work) (collaboration.Result, error) {
		if w.Member.Name != "research" || !strings.Contains(w.Run.Query, "verify coverage") {
			return collaboration.Result{}, collaboration.ErrScope
		}
		return collaboration.Result{Answer: "confirmed coverage"}, nil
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
	require.NoError(t, rt.ConfigureLocal(ctx, b.Scope, b.ParentOwner, &types.CollaborationConfig{Mode: types.CollaborationModeAuto, Members: []types.CollaborationMember{{Name: "research"}}}))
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
	model := &fixedPlannerModel{}
	require.NoError(t, c.run(ctx, model, &types.CustomAgent{ID: "planner"}, &types.AgentConfig{MaxIterations: 6}))
	require.Contains(t, model.input, "confirmed coverage")
	g := f.group(t)
	require.Contains(t, g.FixedTeam.Handoff, "combined report")
	require.Contains(t, g.FixedTeam.Handoff, "research")
	require.Len(t, g.Members, 1)
	require.Len(t, g.FixedTeam.Attempts, 3)
	require.NotNil(t, g.FixedTeam.CoordinatorRun)
	require.Equal(t, "succeeded", g.FixedTeam.CoordinatorRun.Status)
	require.False(t, g.FixedTeam.CoordinatorRun.FinishedAt.IsZero())
	require.NotEmpty(t, g.Events)
	conclusion := g.Events[len(g.Events)-1]
	require.Equal(t, "message", conclusion.Kind)
	require.Equal(t, "team_coordinator", conclusion.From)
	require.NotNil(t, conclusion.SourceProof)
	require.False(t, conclusion.SourceProof.Complete,
		"an unproven child result makes the coordinator conclusion non-resumable")
	_, required, proofErr := collaboration.ValidateCollaborationEventProof(conclusion)
	require.True(t, required)
	require.Error(t, proofErr)
}

func TestFixedTeamMemberIntersectsPublishedResources(t *testing.T) {
	f := newChannelTestTurn(t)
	source := f.ctx.Value(childSourceKey{}).(childSource)
	w, err := channelMemberGrant(f.ctx, f.cfg, source, nil, types.CollaborationMember{Name: "research"})
	require.NoError(t, err)
	w.specialist = "specialist"
	w.prompts = map[string]delegatedSkillRef{"approved": {Prompt: true}}
	var saved delegatedConfig
	require.NoError(t, json.Unmarshal([]byte(w.snapshot), &saved))
	thinking := true
	member := &types.CustomAgent{ID: "specialist", TenantID: 7, Config: types.CustomAgentConfig{
		KBSelectionMode: "selected", KnowledgeBases: []string{"kb", "not-admitted"},
		SkillsSelectionMode: "selected", SelectedSkills: []string{"approved", "unapproved"}, MCPSelectionMode: "all",
		Thinking: &thinking, Temperature: 0.25, ReasoningEffort: "high", SystemPrompt: "instructions", MaxCompletionTokens: 300,
	}}
	limits, err := applyFixedMember(f.ctx, &saved, member, &w, source.ModelID, 6)
	require.NoError(t, err)
	require.Equal(t, collaboration.FixedSeatLimits{Instructions: 1, KnowledgeBases: 1, RestrictedSkills: true, RestrictedKnowledge: true, RestrictedMCP: true}, limits)
	require.Equal(t, []string{"kb"}, saved.Limits.KnowledgeBaseIDs)
	require.Len(t, saved.Inherited.SearchTargets, 1)
	require.Equal(t, []string{"document"}, saved.Inherited.SearchTargets[0].KnowledgeIDs)
	require.Equal(t, []string{"tag"}, saved.Inherited.SearchTargets[0].ScopeTagIDs)
	cfg := saved.Inherited.Config
	require.Equal(t, 0.25, cfg.Temperature)
	require.Equal(t, &thinking, cfg.Thinking)
	require.Equal(t, "high", cfg.ReasoningEffort)
	require.Equal(t, "none", cfg.MCPSelectionMode)
	require.Empty(t, cfg.MCPServices)
	require.False(t, cfg.SkillsEnabled)
	require.Empty(t, cfg.SandboxConfigID)
	w.prompts["approved"] = delegatedSkillRef{Prompt: false}
	_, err = applyFixedMember(f.ctx, &saved, member, &w, source.ModelID, 6)
	require.ErrorIs(t, err, errDelegatedSkill)
	member.Config.KnowledgeBases = []string{"revoked"}
	_, err = applyFixedMember(f.ctx, &saved, member, &w, source.ModelID, 6)
	require.ErrorIs(t, err, collaboration.ErrScope)
}

func TestFixedTeamResultsExposeReadySeatWithoutBlockingRoster(t *testing.T) {
	f := newChannelTestTurn(t)
	ctx, cancel := context.WithTimeout(f.ctx, 10*time.Second)
	defer cancel()
	slow := make(chan struct{})
	rt := collaboration.New(f.service.Runtime.Store, func(ctx context.Context, w collaboration.Work) (collaboration.Result, error) {
		if w.Member.Name == "slow" {
			select {
			case <-slow:
			case <-ctx.Done():
				return collaboration.Result{}, ctx.Err()
			}
		}
		return collaboration.Result{Answer: w.Member.Name + " answer"}, nil
	})
	rt.Poll = 10 * time.Millisecond
	rt.Start(ctx)
	defer func() {
		stop, done := context.WithTimeout(context.Background(), 5*time.Second)
		defer done()
		require.NoError(t, rt.Stop(stop))
	}()
	b, err := rt.AcquireLocalParent(ctx, f.scope)
	require.NoError(t, err)
	defer b.End(false)
	cfg := &types.CollaborationConfig{Mode: types.CollaborationModeAuto, Members: []types.CollaborationMember{{Name: "fast"}, {Name: "slow"}}}
	require.NoError(t, rt.ConfigureLocal(ctx, b.Scope, b.ParentOwner, cfg))
	c := &teamCoordinator{parent: b, actor: "planner", team: collaboration.AdmittedTeam{
		ID: "team", Revision: 1, LeadAgentID: "planner", Seats: []collaboration.TeamSeat{
			{Name: "fast", Kind: "local", Ref: "one", Revision: 1}, {Name: "slow", Kind: "local", Ref: "two", Revision: 1},
		},
	}, workers: map[string]channelWorkerGrant{"fast": {ticket: "fast-ticket"}, "slow": {ticket: "slow-ticket"}}, check: func(context.Context) error { return nil }}
	require.NoError(t, b.BindFixedTeam(ctx, c.runtimePlan()))
	tools := c.tools()
	_, err = tools[1].Execute(ctx, json.RawMessage(`{"members":["fast","slow"]}`))
	require.NoError(t, err)
	result, err := tools[2].Execute(ctx, json.RawMessage(`{}`))
	require.NoError(t, err)
	require.Contains(t, result.Output, "fast answer")
	require.NotContains(t, result.Output, "slow answer")
	require.ErrorIs(t, b.ReturnFixedTeam(ctx, collaboration.FixedDecision{Actor: c.actor}, f.group(t).NextSequence, "premature"), collaboration.ErrConflict)
	waiting := make(chan struct{})
	var once sync.Once
	c.check = func(context.Context) error { once.Do(func() { close(waiting) }); return nil }
	ch := make(chan error, 1)
	go func() {
		out, err := tools[2].Execute(ctx, json.RawMessage(`{}`))
		if err == nil && !strings.Contains(out.Output, "slow answer") {
			err = fmt.Errorf("missing final seat")
		}
		ch <- err
	}()
	select {
	case <-waiting:
	case <-ctx.Done():
		t.Fatal("result reader did not start")
	}
	seen := make(chan error, 1)
	go func() { _, err := tools[0].Execute(ctx, json.RawMessage(`{}`)); seen <- err }()
	select {
	case err := <-seen:
		require.NoError(t, err)
	case <-time.After(2 * time.Second):
		t.Fatal("slow member blocked the roster")
	}
	close(slow)
	require.NoError(t, <-ch)
}

func TestFixedTeamErrorsKeepCauseWithoutPrivateText(t *testing.T) {
	cause := fmt.Errorf("private diagnostic: %w", context.DeadlineExceeded)
	wrapped := coordinatorFailure{cause}
	require.ErrorIs(t, wrapped, context.DeadlineExceeded)
	require.NotContains(t, wrapped.Error(), "private")
	require.Contains(t, wrapped.Error(), "timeout")
}

func TestFixedTeamObservationRejectsLateRun(t *testing.T) {
	before := &collaboration.Group{NextSequence: 3, Members: []*collaboration.Member{{ID: "seat", Runs: []*collaboration.Run{{ID: "r1", State: "succeeded"}}}}}
	after := &collaboration.Group{NextSequence: 3, Members: []*collaboration.Member{{ID: "seat", Runs: []*collaboration.Run{{ID: "r1", State: "succeeded"}}}}}
	require.True(t, sameCoordinatorResults(before, after))
	after.Members[0].Runs[0].ID = "r2"
	require.False(t, sameCoordinatorResults(before, after))
	after.Members[0].Runs[0].ID = "r1"
	after.Members[0].Runs[0].CancelRequested = true
	require.False(t, sameCoordinatorResults(before, after))
}

func TestFixedTeamCoordinatorCancelledBeforeModel(t *testing.T) {
	f := newChannelTestTurn(t)
	ctx, cancel := context.WithCancel(f.ctx)
	defer cancel()
	b, err := f.service.Runtime.AcquireLocalParent(ctx, f.scope)
	require.NoError(t, err)
	defer b.End(false)
	cfg := &types.CollaborationConfig{Mode: types.CollaborationModeAuto, Members: []types.CollaborationMember{{Name: "research"}}}
	require.NoError(t, b.Runtime.ConfigureLocal(ctx, b.Scope, b.ParentOwner, cfg))
	c := &teamCoordinator{parent: b, actor: "planner", team: collaboration.AdmittedTeam{
		ID: "team", Revision: 1, LeadAgentID: "planner", Seats: []collaboration.TeamSeat{
			{Name: "research", Kind: "local", Ref: "member", Revision: 1},
		},
	}, check: func(context.Context) error { cancel(); return ctx.Err() }}
	require.NoError(t, b.BindFixedTeam(ctx, c.runtimePlan()))
	model := &fixedPlannerModel{}
	err = c.run(ctx, model, &types.CustomAgent{ID: "planner"}, &types.AgentConfig{MaxIterations: 4})
	require.ErrorIs(t, err, context.Canceled)
	require.Zero(t, model.turn)
	g := f.group(t)
	require.Equal(t, "cancelled", g.FixedTeam.CoordinatorRun.Status)
	require.Equal(t, "cancelled", g.FixedTeam.CoordinatorRun.ErrorCode)
	require.Empty(t, g.FixedTeam.Handoff)
	require.Empty(t, g.Events)
}

func TestFixedTeamPublishedToolsFenceActualWorker(t *testing.T) {
	for _, tc := range []struct {
		name            string
		selection, want []string
	}{
		{"default", nil, []string{tools.ToolSearchKnowledge, tools.ToolReadDocument}},
		{"none", []string{}, []string{}},
		{"search only", []string{tools.ToolSearchKnowledge}, []string{tools.ToolSearchKnowledge}},
		{"legacy name", []string{tools.LegacyToolKnowledgeSearch}, []string{tools.ToolSearchKnowledge}},
		{"absent on parent", []string{tools.ToolListDocuments}, []string{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newChannelTestTurn(t)
			f.cfg.Collaboration.Mode = types.CollaborationModeAuto
			f.cfg.Collaboration.Members = f.cfg.Collaboration.Members[:1]
			ctx := collaboration.WithFixedTeam(f.ctx, &collaboration.FixedTeamAdmission{})
			parent := tools.NewToolRegistry()
			names := []string{tools.ToolSearchKnowledge, tools.ToolReadDocument, tools.ToolTodoWrite}
			for _, name := range names {
				parent.RegisterTool(&collaborationWriteTool{BaseTool: tools.NewBaseTool(name, name, nil)})
			}
			workers := make(chan channelWorkerObservation, 1)
			release := make(chan struct{})
			f.service.Bind(&collaborationSessions{run: func(worker context.Context, req *types.QARequest, _ *event.EventBus) error {
				worker = context.WithValue(worker, childSourceKey{}, childSource{Agent: req.CustomAgent, ModelID: req.SummaryModelID})
				snapshot, err := inheritedConfigFromBinding(worker)
				if err != nil || snapshot == nil {
					return collaboration.ErrScope
				}
				cfg := snapshot.Inherited.Config
				cfg.SearchTargets, cfg.AssistantAccess = snapshot.Inherited.SearchTargets, snapshot.Access
				registry := tools.NewToolRegistry()
				// A newly available implementation must not widen the frozen grant.
				for _, name := range append(names, tools.ToolListDocuments) {
					registry.RegisterTool(&collaborationWriteTool{BaseTool: tools.NewBaseTool(name, name, nil)})
				}
				err = f.service.attach(worker, &agent.AgentEngine{}, registry, types.RestrictIMAgentConfig(worker, &cfg), req.Session.ID, req.AssistantMessageID)
				workers <- channelWorkerObservation{ctx: worker, req: req, registry: registry, err: err}
				select {
				case <-release:
				case <-worker.Done():
				}
				return worker.Err()
			}})
			require.NoError(t, f.service.attach(ctx, &agent.AgentEngine{}, parent, f.cfg, "parent", "message"))
			turn := f.service.channelTurn(f.scope)
			require.NotNil(t, turn)
			defer turn.parent.End(false)
			defer close(release)
			w := turn.workers["research"]
			published := &types.CustomAgent{ID: "specialist", TenantID: 7, Config: types.CustomAgentConfig{
				AgentMode: types.AgentModeSmartReasoning, KBSelectionMode: "selected", KnowledgeBases: []string{"kb"}, AllowedTools: tc.selection,
			}}
			f.service.agents = &collaborationAgents{agent: published}
			seat := collaboration.TeamSeat{Name: "research", Kind: "local", Ref: published.ID, Revision: 1}
			team := collaboration.AdmittedTeam{LeadAgentID: "a", Versions: map[string]int64{"research": 1}, Seats: []collaboration.TeamSeat{seat}}
			w, _, _, err := f.service.fixedWorkerGrant(ctx, team, seat, w, 6)
			require.NoError(t, err)
			turn.workers["research"] = w
			again, _, _, err := f.service.fixedWorkerGrant(ctx, team, seat, w, 6)
			require.NoError(t, err)
			require.Equal(t, w.snapshot, again.snapshot)
			require.Equal(t, w.tools, again.tools)
			var roundTrip delegatedConfig
			require.NoError(t, json.Unmarshal([]byte(w.snapshot), &roundTrip))
			for _, list := range [][]string{w.tools, roundTrip.Agent.Config.AllowedTools, roundTrip.Inherited.Config.AllowedTools, roundTrip.Inherited.ToolNames} {
				require.NotNil(t, list)
				require.ElementsMatch(t, tc.want, list)
			}
			ref := collaboration.MemberRef{Ref: published.ID, Version: 1}
			require.NoError(t, turn.parent.BindFixedTeam(ctx, collaboration.FixedTeamPlan{
				ID: "team", Revision: 1, Entry: "entry", Seats: map[string]collaboration.FixedSeat{"research": {Target: ref}},
			}))
			decision := turn.parent.FixedContext(ctx, collaboration.FixedDecision{Actor: "entry", Revision: f.group(t).PlanRevision})
			_, err = f.service.Runtime.SpawnBatch(decision, f.scope, []collaboration.SpawnRequest{{Name: "research", Key: "fixed:research", Target: ref, Config: w.ticket, Query: "verify"}})
			require.NoError(t, err)
			f.service.Runtime.Tick(ctx)
			got := receiveChannelWorker(t, workers)
			require.ElementsMatch(t, append(tc.want, "send_message"), got.registry.ListTools())
			for _, name := range append(names, tools.ToolListDocuments) {
				result, err := got.registry.ExecuteTool(got.ctx, name, json.RawMessage("{}"))
				if slices.Contains(tc.want, name) {
					require.NoError(t, err)
					require.True(t, result.Success)
				} else {
					require.Error(t, err)
					require.False(t, result.Success)
				}
			}
		})
	}
}
