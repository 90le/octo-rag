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
			require.NotContains(t, registry.ListTools(), "spawn_agent")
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
