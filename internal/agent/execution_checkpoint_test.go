package agent

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/agent/approval"
	"github.com/Tencent/WeKnora/internal/agent/operations"
	"github.com/Tencent/WeKnora/internal/event"
	"github.com/Tencent/WeKnora/internal/types"

	"github.com/Tencent/WeKnora/internal/agent/collaboration"
	"github.com/Tencent/WeKnora/internal/agent/compaction"
	agenttools "github.com/Tencent/WeKnora/internal/agent/tools"
	"github.com/stretchr/testify/require"
)

type checkpointGate struct {
	approval.BuiltinApproval
	approved bool
}

func (g checkpointGate) RequestBuiltinApproval(context.Context, approval.PendingRequest) (approval.Decision, error) {
	return approval.Decision{Approved: g.approved, Reason: "declined by user"}, nil
}
func (checkpointGate) MarkExecuted(context.Context, string) {}

type checkpointUnknownTool struct{ *countingTool }

func (t *checkpointUnknownTool) Execute(context.Context, json.RawMessage) (*types.ToolResult, error) {
	t.calls++
	return nil, errors.New("connection lost after submission")
}

func TestEngineCheckpointApprovalAndUnknownRecovery(t *testing.T) {
	for _, phase := range []string{"guard", "invalid", "declined", "unknown"} {
		t.Run(phase, func(t *testing.T) {
			r, b := engineCollaboration(t)
			ctx := t.Context()
			owner, err := r.AcquireParent(ctx, b.Scope)
			require.NoError(t, err)
			e := newTestEngine(t, nil)
			e.SetCollaboration(owner)
			e.toolRegistry = agenttools.NewToolRegistry()
			write := &checkpointUnknownTool{newCountingTool(agenttools.ToolWikiWritePage)}
			write.BaseTool = agenttools.NewBaseTool(write.Name(), "test", json.RawMessage(`{"type":"object","properties":{"slug":{"type":"string"}},"required":["slug"]}`))
			e.toolRegistry.RegisterTool(agenttools.NewConfirmedTool(write, operations.RiskWrite,
				operations.Access{Level: types.AssistantAccessConfirm}, checkpointGate{approved: phase != "declined"}))
			if phase == "guard" {
				e.toolRegistry.SetExecutionGuard(func(context.Context, types.Tool) error { return collaboration.ErrScope })
			}
			meta := &agenttools.ToolExecContext{ApprovalCtx: ctx, EventBus: event.NewEventBus(), Mode: types.RunModeAttended}
			args := json.RawMessage(`{"slug":"subject"}`)
			if phase == "invalid" {
				args = json.RawMessage("{}")
			}
			result, err := e.executeCheckpointed(agenttools.WithToolExecContext(ctx, meta), "same", write.Name(), args)
			require.True(t, err != nil || result != nil && !result.Success)
			if phase == "declined" {
				require.Contains(t, result.Error, "declined by user")
			}
			require.NoError(t, r.Store.Change(ctx, b.Scope, func(g *collaboration.Group) error {
				g.ParentLease = time.Now().Add(-time.Second)
				return nil
			}))
			restarted := collaboration.New(r.Store, nil)
			resumed, err := restarted.AcquireParent(ctx, b.Scope)
			require.NoError(t, err)
			group, err := r.Store.Read(ctx, b.Scope)
			require.NoError(t, err)
			point := group.ExecutionPoint()
			if phase == "unknown" {
				require.Equal(t, 1, write.calls)
				require.ErrorIs(t, resumed.RestorePlan(ctx), collaboration.ErrEffectPending)
				require.Len(t, point.Uncertain, 1)
				e.SetCollaboration(resumed)
				_, err = e.executeCheckpointed(agenttools.WithToolExecContext(ctx, meta), "other", write.Name(), args)
				require.ErrorIs(t, err, collaboration.ErrEffectPending)
				require.Equal(t, 1, write.calls)
			} else {
				require.Zero(t, write.calls)
				require.Empty(t, point.Uncertain)
				require.Empty(t, point.Completed)
				require.NoError(t, resumed.RestorePlan(ctx))
			}
		})
	}
}

func TestEngineExecutionCheckpointNoReplay(t *testing.T) {
	r, b := engineCollaboration(t)
	ctx := t.Context()
	owner, err := r.AcquireParent(ctx, b.Scope)
	require.NoError(t, err)
	e := newTestEngine(t, nil)
	e.SetCollaboration(owner)
	e.toolRegistry = agenttools.NewToolRegistry()
	write := newCountingTool(agenttools.ToolWriteSandboxFile)
	read := newCountingTool(agenttools.ToolReadFile)
	e.toolRegistry.RegisterTool(write)
	e.toolRegistry.RegisterTool(read)
	for range 2 {
		_, err := e.executeCheckpointed(ctx, "read", read.Name(), []byte("{}"))
		require.NoError(t, err)
	}
	require.Equal(t, 2, read.calls)
	result, err := e.executeCheckpointed(ctx, "write", write.Name(), []byte("{}"))
	require.NoError(t, err)
	require.True(t, result.Success)
	_, err = e.executeCheckpointed(ctx, "write", write.Name(), []byte("{}"))
	require.ErrorIs(t, err, collaboration.ErrEffectCompleted)
	require.Equal(t, 1, write.calls)
	point := func() collaboration.ExecutionPoint {
		g, err := r.Store.Read(ctx, owner.Scope)
		require.NoError(t, err)
		return g.ExecutionPoint()
	}
	require.Len(t, point().Completed, 1)
	sink := &recordingCheckpointSink{err: errors.New("sink failed")}
	e.SetContextCheckpointSink(sink)
	cp := &compaction.Checkpoint{TurnID: "turn-1", Summary: "must not enter metadata"}
	e.saveContextCheckpoint(ctx, cp, 1)
	require.Empty(t, point().Summaries)
	sink.err = nil
	e.saveContextCheckpoint(ctx, cp, 2)
	require.Len(t, point().Summaries, 1)
	require.NoError(t, r.Cancel(ctx, owner.Scope))
	_, err = e.executeCheckpointed(ctx, "new", write.Name(), []byte("{}"))
	require.Error(t, err)
	require.Equal(t, 1, write.calls)
}
