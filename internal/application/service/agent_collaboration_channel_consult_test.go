package service

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/Tencent/WeKnora/internal/agent"
	"github.com/Tencent/WeKnora/internal/agent/collaboration"
	"github.com/Tencent/WeKnora/internal/agent/tools"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

func TestConsultTeamScopedAndSingleUse(t *testing.T) {
	fixed := &collaboration.FixedTeamAdmission{Team: collaboration.AdmittedTeam{Seats: []collaboration.TeamSeat{{Role: "核对数据", Ref: "private-ref"}}}}
	calls := 0
	tool := newConsultTeam(fixed, "session", "message", func(context.Context) error { calls++; return nil })
	require.Contains(t, tool.Description(), "核对数据")
	require.NotContains(t, tool.Description(), "private-ref")
	meta := &tools.ToolExecContext{SessionID: "session", AssistantMessageID: "message"}
	ctx := tools.WithToolExecContext(collaboration.WithFixedTeam(t.Context(), fixed), meta)
	empty := json.RawMessage(`{}`)
	_, err := tool.Execute(collaboration.WithFixedTeam(ctx, nil), empty)
	require.ErrorIs(t, err, collaboration.ErrScope)
	_, err = tool.Execute(ctx, json.RawMessage(`{"recipient":"peer"}`))
	require.ErrorIs(t, err, collaboration.ErrScope)
	require.Zero(t, calls)
	_, err = tool.Execute(ctx, empty)
	require.NoError(t, err)
	_, err = tool.Execute(ctx, empty)
	require.ErrorIs(t, err, collaboration.ErrScope)
	require.Equal(t, 1, calls)
}

func TestConsultTeamAutomaticBindingDefersCoordinator(t *testing.T) {
	for _, mode := range []string{types.CollaborationModeAuto, types.CollaborationModeRequired} {
		t.Run(mode, func(t *testing.T) {
			f := newChannelTestTurn(t)
			f.cfg.Collaboration.Mode = mode
			// Missing seats deliberately make coordination impossible. Only explicit
			// required mode should attempt to coordinate before the entry has decided.
			ctx := collaboration.WithFixedTeam(f.ctx, &collaboration.FixedTeamAdmission{})
			engine := &agent.AgentEngine{}
			registry := tools.NewToolRegistry()
			err := f.service.attach(ctx, engine, registry, f.cfg, "parent", "message")
			if mode == types.CollaborationModeRequired {
				require.Error(t, err)
				require.NotContains(t, registry.ListTools(), "consult_team")
				return
			}
			require.NoError(t, err)
			turn := f.service.channelTurn(f.scope)
			require.NotNil(t, turn)
			defer turn.parent.End(false)
			require.Contains(t, registry.ListTools(), "consult_team")
			require.Contains(t, registry.ListTools(), "spawn_agent")
			g := f.group(t)
			require.Empty(t, g.Members)
			require.Nil(t, g.FixedTeam)
			require.NotNil(t, turn.parent.ModelBudget)
			require.Equal(t, g.Deadline, turn.parent.Deadline)
			require.True(t, turn.parent.ModelBudget.Solo())
			id, err := turn.parent.ModelBudget.ReserveContext(ctx, "entry", true)
			require.NoError(t, err)
			turn.parent.ModelBudget.Settle(id, nil)
			g = f.group(t)
			require.Nil(t, g.FixedTeam)
			require.Len(t, g.ModelAccount.Attempts, 1)
			require.True(t, g.ModelAccount.Attempts[0].Finished)
			require.Zero(t, g.ModelAccount.Limit)
			require.Zero(t, g.EntryReserve)
		})
	}
}

func TestConsultTeamExplicitIterationKeepsFiniteReservation(t *testing.T) {
	f := newChannelTestTurn(t)
	f.cfg.MaxIterations = 5
	f.cfg.Collaboration.Mode = types.CollaborationModeAuto
	ctx := collaboration.WithFixedTeam(f.ctx, &collaboration.FixedTeamAdmission{})
	engine := &agent.AgentEngine{}
	require.NoError(t, f.service.attach(ctx, engine, tools.NewToolRegistry(), f.cfg, "parent", "message"))
	turn := f.service.channelTurn(f.scope)
	require.NotNil(t, turn)
	defer turn.parent.End(false)

	id, err := turn.parent.ModelBudget.ReserveContext(ctx, "entry", true)
	require.NoError(t, err)
	turn.parent.ModelBudget.Settle(id, nil)
	g := f.group(t)
	require.NotNil(t, g.ModelAccount)
	require.Equal(t, (collaboration.FixedTeamTaskLimit+2)*5, g.ModelAccount.Limit)
	require.Equal(t, collaboration.DefaultEntryReserve, g.EntryReserve)
	require.Len(t, g.ModelAccount.Attempts, 1)
}

func TestConsultTeamOptionalAllowsDynamicSpawnAndHandlesPreDispatchFailure(t *testing.T) {
	f := newChannelTestTurn(t)
	f.cfg.Collaboration.Mode = types.CollaborationModeAuto
	fixed := &collaboration.FixedTeamAdmission{
		RequireInternal: false,
		Team: collaboration.AdmittedTeam{
			ID: "team-auto", Revision: 1, LeadAgentID: "agent",
			Seats: []collaboration.TeamSeat{
				{Name: "research", Kind: "local", Ref: "worker-research", Revision: 1},
				{Name: "review", Kind: "local", Ref: "worker-review", Revision: 1},
			},
		},
	}
	ctx := collaboration.WithFixedTeam(f.ctx, fixed)
	engine := &agent.AgentEngine{}
	registry := tools.NewToolRegistry()
	registry.RegisterTool(tools.NewTodoWriteTool())
	require.NoError(t, f.service.attach(ctx, engine, registry, f.cfg, "parent", "message"))
	turn := f.service.channelTurn(f.scope)
	require.NotNil(t, turn)
	defer turn.parent.End(false)

	// Both consult_team and dynamic spawn_agent are exposed for optional fixed teams.
	require.Contains(t, registry.ListTools(), "consult_team")
	require.Contains(t, registry.ListTools(), "spawn_agent")

	// Spawning a dynamic subagent works without triggering the fixed team.
	callCtx := tools.WithToolExecContext(ctx, &tools.ToolExecContext{
		SessionID: "parent", AssistantMessageID: "message", ToolCallID: "call-1",
	})
	res, err := registry.ExecuteTool(callCtx, "spawn_agent", json.RawMessage(`{"task_name":"editor_alpha","message":"revise draft"}`))
	require.NoError(t, err)
	require.True(t, res.Success, "%+v", res)
	g := f.group(t)
	require.Nil(t, g.FixedTeam)
	require.Len(t, g.Members, 1)
	require.Equal(t, "editor_alpha", g.Members[0].Name)

	// Colliding with a fixed seat name or supplying an arbitrary agent_id fails closed.
	badSeat, err := registry.ExecuteTool(callCtx, "spawn_agent", json.RawMessage(`{"task_name":"research","message":"bypass"}`))
	require.NoError(t, err)
	require.False(t, badSeat.Success)
	badAgent, err := registry.ExecuteTool(callCtx, "spawn_agent", json.RawMessage(`{"task_name":"editor_beta","agent_id":"other","message":"bypass"}`))
	require.NoError(t, err)
	require.False(t, badAgent.Success)

	// Calling consult_team pre-dispatch failure when optional returns a structured tool error
	// instead of crashing the parent turn.
	consultRes, err := registry.ExecuteTool(callCtx, "consult_team", json.RawMessage(`{}`))
	require.NoError(t, err)
	require.NotNil(t, consultRes)
	require.False(t, consultRes.Success)
	require.Equal(t, "team_unavailable", consultRes.Data["code"])
}

func TestCoordinateChannelTeamToleratesAlreadyConfiguredRuntime(t *testing.T) {
	f := newChannelTestTurn(t)
	f.cfg.Collaboration.Mode = types.CollaborationModeAuto
	f.cfg.Collaboration.Members = []types.CollaborationMember{{Name: "research"}}
	fixed := &collaboration.FixedTeamAdmission{
		RequireInternal: false,
		Team: collaboration.AdmittedTeam{
			ID: "team-auto", Revision: 1, LeadAgentID: "a",
			Seats: []collaboration.TeamSeat{
				{Name: "research", Kind: "local", Ref: "a", Revision: 1},
			},
		},
	}
	ctx := collaboration.WithFixedTeam(f.ctx, fixed)
	require.NoError(t, f.service.attach(ctx, &agent.AgentEngine{}, tools.NewToolRegistry(), f.cfg, "parent", "message"))
	turn := f.service.channelTurn(f.scope)
	require.NotNil(t, turn)
	defer turn.parent.End(false)
	budgetBefore := turn.parent.ModelBudget
	require.NotNil(t, budgetBefore)
	require.True(t, f.group(t).Configured)

	// coordinateChannelTeam runs against the already-configured parent without failing on
	// duplicate ConfigureLocal and preserves b.ModelBudget.
	err := f.service.coordinateChannelTeam(ctx, turn, fixed, f.cfg)
	require.Error(t, err) // stops at nil sessionService.modelService after ReadParent/ConfigureLocal check
	require.NotContains(t, err.Error(), "configure")
	require.Same(t, budgetBefore, turn.parent.ModelBudget)
}
