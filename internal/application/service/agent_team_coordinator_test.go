package service

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/agent/collaboration"
	"github.com/Tencent/WeKnora/internal/models/chat"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

type fixedPlannerModel struct {
	fakeAgentChatModel
	turn  int
	input string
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
	limits, err := applyFixedMember(f.ctx, &saved, member, w, source.ModelID, 6)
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
	_, err = applyFixedMember(f.ctx, &saved, member, w, source.ModelID, 6)
	require.ErrorIs(t, err, errDelegatedSkill)
	member.Config.KnowledgeBases = []string{"revoked"}
	_, err = applyFixedMember(f.ctx, &saved, member, w, source.ModelID, 6)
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
