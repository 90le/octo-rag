package agent

import (
	"errors"
	"testing"

	"github.com/Tencent/WeKnora/internal/agent/collaboration"
	"github.com/Tencent/WeKnora/internal/agent/compaction"
	agenttools "github.com/Tencent/WeKnora/internal/agent/tools"
	"github.com/stretchr/testify/require"
)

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
