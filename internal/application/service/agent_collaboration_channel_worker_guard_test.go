package service

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/Tencent/WeKnora/internal/agent/collaboration"
	agenttools "github.com/Tencent/WeKnora/internal/agent/tools"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

type workerGuardTool struct{}

func (*workerGuardTool) Name() string        { return "guard_tool" }
func (*workerGuardTool) Description() string { return "guard test tool" }
func (*workerGuardTool) Parameters() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{}}`)
}

func (*workerGuardTool) Execute(context.Context, json.RawMessage) (*types.ToolResult, error) {
	return &types.ToolResult{Success: true}, nil
}

func TestChannelWorkerContextCarriesTaskAuthorityGuards(t *testing.T) {
	live, cancelLive := context.WithCancel(context.Background())
	defer cancelLive()
	turn := &channelCollaborationTurn{
		live: live,
		principal: types.Principal{
			Type: types.PrincipalIMUser, ID: "1:channel:octo:owner",
		},
		language: "zh",
	}
	scope := collaboration.Scope{TenantID: 1, UserID: "imc:owner", SessionID: "parent"}
	b := &collaboration.Binding{
		Scope: scope,
		Child: &collaboration.Work{
			Scope:  scope,
			Member: collaboration.Member{Name: "worker", SessionID: "child-session"},
		},
	}
	denied := errors.New("task authority lost")
	parent := agenttools.WithModelCallGuard(context.Background(), func(context.Context) error { return denied })
	parent = agenttools.WithSideEffectGuard(parent, func(context.Context) error { return denied })
	parent = agenttools.WithToolExecutionGuard(parent, func(context.Context, types.Tool) error { return denied })

	worker, stop := turn.workerContext(parent, b, []string{"kb"})
	defer stop()
	require.ErrorIs(t, agenttools.CheckModelCallGuard(worker), denied)
	require.ErrorIs(t, agenttools.CheckSideEffectGuard(worker), denied)
	registry := agenttools.NewToolRegistry()
	registry.RegisterTool(&workerGuardTool{})
	_, err := registry.ExecuteTool(worker, "guard_tool", json.RawMessage(`{}`))
	require.ErrorIs(t, err, denied)
}
