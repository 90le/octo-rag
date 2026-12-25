package service

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/agent/collaboration"
	agenttools "github.com/Tencent/WeKnora/internal/agent/tools"
	"github.com/Tencent/WeKnora/internal/event"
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

func TestChannelWorkerRuntimeStartCarriesAdmittedTaskAuthorityGuards(t *testing.T) {
	f := newChannelTestTurn(t)
	f.cfg.Collaboration.MaxConcurrency = 1
	denied := errors.New("task authority lost")
	admitted := agenttools.WithModelCallGuard(f.ctx, func(context.Context) error { return denied })
	admitted = agenttools.WithSideEffectGuard(admitted, func(context.Context) error { return denied })
	admitted = agenttools.WithToolExecutionGuard(admitted, func(context.Context, types.Tool) error { return denied })
	workers := make(chan channelWorkerObservation, 1)
	f.service.Bind(&collaborationSessions{run: func(ctx context.Context, req *types.QARequest, _ *event.EventBus) error {
		workers <- f.observe(ctx, req)
		<-ctx.Done()
		return ctx.Err()
	}})
	f.attachWithContext(admitted, t)
	f.service.Runtime.Poll = 5 * time.Millisecond
	// The production scheduler starts from Background, not from the admitted
	// channel request, yet the worker must still receive the frozen guards.
	f.service.Runtime.Start(context.Background())
	t.Cleanup(func() {
		stopCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		require.NoError(t, f.service.Runtime.Stop(stopCtx))
	})

	worker := receiveChannelWorker(t, workers)
	require.NoError(t, worker.err)
	require.ErrorIs(t, agenttools.CheckModelCallGuard(worker.ctx), denied)
	require.ErrorIs(t, agenttools.CheckSideEffectGuard(worker.ctx), denied)
	_, err := worker.registry.ExecuteTool(worker.ctx, agenttools.ToolTodoWrite, json.RawMessage(`{}`))
	require.ErrorIs(t, err, denied)
	require.Nil(t, worker.ctx.Value(channelTestSecret{}),
		"opaque guards may cross the scheduling boundary, but parent values must not")
}
