package service

import (
	"context"
	"strings"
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
}
