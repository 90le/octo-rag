package agent

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	agenttools "github.com/Tencent/WeKnora/internal/agent/tools"
	"github.com/Tencent/WeKnora/internal/models/chat"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type echoArgsTool struct {
	agenttools.BaseTool
}

func (e *echoArgsTool) Execute(_ context.Context, _ json.RawMessage) (*types.ToolResult, error) {
	return &types.ToolResult{Success: true, Output: "ok"}, nil
}

func TestRawModelArgumentsReplayedByteExactThroughModelContext(t *testing.T) {
	reg := agenttools.NewToolRegistry()
	reg.RegisterTool(&echoArgsTool{
		BaseTool: agenttools.NewBaseTool("write_sandbox_file", "write", json.RawMessage(`{"type":"object"}`)),
	})
	engine := NewAgentEngine(&types.AgentConfig{MaxIterations: 3}, nil, reg, nil, nil, nil, "sess-raw", "")
	require.NotNil(t, engine)

	// Deliberately non-alphabetical key order + whitespace that json.Marshal(map) would destroy.
	rawModelJSON := `{"path": "/workspace/report.py", "content": "print(1)", "overwrite": true}`
	calls := []types.LLMToolCall{{
		ID:   "call_exact_1",
		Type: "function",
		Function: types.FunctionCall{
			Name:      "write_sandbox_file",
			Arguments: rawModelJSON,
		},
	}}
	engine.modelContext.DecodeToolCalls(calls)

	toolCall := engine.runToolCall(context.Background(), calls[0], 0, 0, 1, "sess-raw", "msg-1")
	require.Equal(t, rawModelJSON, toolCall.RawModelArguments)

	messages := engine.appendToolResults(
		[]chat.Message{{Role: "user", Content: "create script"}},
		types.AgentStep{ToolCalls: []types.ToolCall{toolCall}},
	)
	encoded := engine.modelContext.EncodeMessages(messages)
	require.Len(t, encoded, 3)
	require.Len(t, encoded[1].ToolCalls, 1)
	assert.Equal(t, rawModelJSON, encoded[1].ToolCalls[0].Function.Arguments,
		"replayed tool call arguments must remain byte-exact through appendToolResults and EncodeMessages")
}

func TestRawModelArgumentsFallsBackOnRepairedOrDurableArguments(t *testing.T) {
	reg := agenttools.NewToolRegistry()
	reg.RegisterTool(&echoArgsTool{
		BaseTool: agenttools.NewBaseTool("list_documents", "list", json.RawMessage(`{"type":"object"}`)),
	})
	engine := NewAgentEngine(&types.AgentConfig{MaxIterations: 3}, nil, reg, nil, nil, nil, "sess-fb", "")
	require.NotNil(t, engine)

	// 1. Repaired trailing-comma JSON must not retain broken raw syntax for replay.
	repairedCall := types.LLMToolCall{
		ID:   "call_repaired",
		Type: "function",
		Function: types.FunctionCall{
			Name:      "list_documents",
			Arguments: `{"query":"hello",}`,
		},
	}
	tc := engine.runToolCall(context.Background(), repairedCall, 0, 0, 1, "sess-fb", "msg-1")
	assert.Empty(t, tc.RawModelArguments, "repaired JSON must not be replayed verbatim")

	// 2. Model-emitted handle arguments in non-alphabetical key order survive byte-exact.
	kbID := "11111111-2222-3333-4444-555555555555"
	kbHandle := engine.modelContext.RegisterKnowledgeBase(kbID)
	rawHandleArgs := `{"page": 1, "knowledge_base_id": "` + kbHandle + `"}`
	handleCalls := []types.LLMToolCall{{
		ID:   "call_handle_exact",
		Type: "function",
		Function: types.FunctionCall{
			Name:      "list_documents",
			Arguments: rawHandleArgs,
		},
	}}
	engine.modelContext.DecodeToolCalls(handleCalls)
	handleTC := engine.runToolCall(context.Background(), handleCalls[0], 0, 0, 1, "sess-fb", "msg-1")
	require.Equal(t, rawHandleArgs, handleTC.RawModelArguments)
	encodedHandle := engine.modelContext.EncodeMessages(engine.appendToolResults(
		nil,
		types.AgentStep{ToolCalls: []types.ToolCall{handleTC}},
	))
	require.Len(t, encodedHandle, 2)
	assert.Equal(t, rawHandleArgs, encodedHandle[0].ToolCalls[0].Function.Arguments)

	// 3. Durable UUIDs inside historical tool calls (without RawModelArguments) must still be encoded.
	messages := engine.appendToolResults(
		nil,
		types.AgentStep{ToolCalls: []types.ToolCall{{
			ID:   "call_kb",
			Name: "list_documents",
			Args: map[string]any{"knowledge_base_id": kbID, "page": 1},
		}}},
	)
	encoded := engine.modelContext.EncodeMessages(messages)
	require.Len(t, encoded, 2)
	assert.NotContains(t, encoded[0].ToolCalls[0].Function.Arguments, kbID)
	assert.Contains(t, encoded[0].ToolCalls[0].Function.Arguments, "kb://")
}

func TestHarnessMetricsSnapshotAndCacheDrift(t *testing.T) {
	var m harnessMetrics
	m.reset()
	m.recordLLMDuration(120 * time.Millisecond)
	m.recordToolRound(45 * time.Millisecond)
	m.recordParallelRound()
	m.recordCompaction(30 * time.Millisecond)

	ctx := context.Background()
	m.observePrefixFingerprint(ctx, "abcdef0123456789")
	m.observePrefixFingerprint(ctx, "abcdef0123456789")
	m.markPrefixChangeReason("compaction")
	m.observePrefixFingerprint(ctx, "9999999999999999")

	m.observeCacheHitRate(ctx, 1, types.TokenUsage{PromptTokens: 1000, CacheReadTokens: 900, TotalTokens: 1100})
	m.observeCacheHitRate(ctx, 2, types.TokenUsage{PromptTokens: 1000, CacheReadTokens: 200, TotalTokens: 1100})

	state := &types.AgentState{
		TurnUsage: types.TokenUsage{
			PromptTokens:    2000,
			CacheReadTokens: 1100,
			TotalTokens:     2200,
		},
	}
	snap := m.snapshot(state, 250*time.Millisecond)
	assert.Equal(t, int64(250), snap.TotalDurationMs)
	assert.Equal(t, int64(120), snap.LLMDurationMs)
	assert.Equal(t, int64(45), snap.ToolDurationMs)
	assert.Equal(t, int64(30), snap.CompactionDurationMs)
	assert.Equal(t, 1, snap.CompactionCount)
	assert.Equal(t, 1, snap.ToolRounds)
	assert.Equal(t, 1, snap.ParallelToolRounds)
	assert.Equal(t, 1, snap.PrefixChanges)
	assert.Equal(t, 2, snap.CacheDriftEvents)
	assert.InDelta(t, 55.0, snap.AvgCacheHitRate, 0.01)
}
