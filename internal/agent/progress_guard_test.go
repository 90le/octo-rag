package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	agenttools "github.com/Tencent/WeKnora/internal/agent/tools"
	"github.com/Tencent/WeKnora/internal/types"
)

func progressCall(id int, name string, args string) mockResponse {
	return mockResponse{chunks: []types.StreamResponse{{
		ResponseType: types.ResponseTypeAnswer, Done: true, FinishReason: "tool_calls",
		ToolCalls: []types.LLMToolCall{{ID: fmt.Sprintf("p-%d", id), Type: "function", Function: types.FunctionCall{Name: name, Arguments: args}}},
	}}}
}

func TestProgressGuardEngineBlocksBeforeInvocation(t *testing.T) {
	model := &mockChat{}
	for i := 0; i < 7; i++ {
		model.responses = append(model.responses, progressCall(i, "repeat", `{"key":"a"}`))
	}
	engine := newTestEngine(t, model)
	tool := newCountingTool("repeat")
	engine.toolRegistry = agenttools.NewToolRegistry()
	engine.toolRegistry.RegisterTool(tool)
	state, err := engine.executeLoop(t.Context(), &types.AgentState{}, "collect the same evidence", emptyMessages(), emptyTools(), "session", "message")
	require.ErrorIs(t, err, types.ErrAgentNoProgress)
	require.False(t, state.IsComplete)
	require.Equal(t, 6, tool.calls)
	require.Len(t, model.calls, 7)
	require.Contains(t, model.opts[4].RuntimeNotice, progressNudge)
	require.Contains(t, model.opts[6].RuntimeNotice, progressBlock)
	require.Equal(t, progressDenied, state.RoundSteps[6].ToolCalls[0].Result.Error)
}

func TestProgressGuardOscillationCanFinishWithEvidence(t *testing.T) {
	model := &mockChat{}
	engine := newTestEngine(t, model)
	engine.toolRegistry = agenttools.NewToolRegistry()
	for _, name := range []string{"first", "second"} {
		engine.toolRegistry.RegisterTool(newCountingTool(name))
	}
	for i := 0; i < 6; i++ {
		model.responses = append(model.responses, progressCall(i, []string{"first", "second"}[i%2], "{}"))
	}
	model.responses = append(model.responses, mockResponse{chunks: []types.StreamResponse{{
		ResponseType: types.ResponseTypeAnswer, Content: "reviewed", Done: true, FinishReason: "stop",
	}}})
	state, err := engine.executeLoop(t.Context(), &types.AgentState{}, "review", emptyMessages(), emptyTools(), "session", "message")
	require.NoError(t, err)
	require.Equal(t, "reviewed", state.FinalAnswer)
	require.Contains(t, model.opts[6].RuntimeNotice, progressBlock)
}

type progressEvidenceTool struct {
	*countingTool
	relevant bool
}

func (t *progressEvidenceTool) Execute(_ context.Context, _ json.RawMessage) (*types.ToolResult, error) {
	t.calls++
	content := fmt.Sprintf("矿物编号 %d", t.calls)
	if t.relevant {
		content = fmt.Sprintf("汽车转化率 %d", t.calls)
	}
	return &types.ToolResult{Success: true, Output: content, Data: map[string]any{"results": []map[string]any{{
		"knowledge_id": fmt.Sprintf("doc-%d", t.calls), "content": content,
	}}}}, nil
}

func TestProgressGuardRewordingAndIrrelevantHits(t *testing.T) {
	for _, relevant := range []bool{true, false} {
		model := &mockChat{}
		engine := newTestEngine(t, model)
		engine.config.MaxIterations = 15
		tool := &progressEvidenceTool{countingTool: newCountingTool(agenttools.ToolSearchKnowledge), relevant: relevant}
		engine.toolRegistry = agenttools.NewToolRegistry()
		engine.toolRegistry.RegisterTool(tool)
		for i := 0; i < 11; i++ {
			model.responses = append(model.responses, progressCall(i, tool.Name(), fmt.Sprintf(`{"query":"汽车检索 %d"}`, i)))
		}
		model.responses = append(model.responses, mockResponse{chunks: []types.StreamResponse{{
			ResponseType: types.ResponseTypeAnswer, Content: "reviewed", Done: true, FinishReason: "stop",
		}}})
		state, err := engine.executeLoop(t.Context(), &types.AgentState{}, "汽车转化率", emptyMessages(), emptyTools(), "session", "message")
		if relevant {
			require.NoError(t, err)
			require.Equal(t, "reviewed", state.FinalAnswer)
			require.Equal(t, 11, tool.calls)
		} else {
			require.ErrorIs(t, err, types.ErrAgentNoProgress)
			require.Equal(t, 10, tool.calls)
			require.Contains(t, model.opts[3].RuntimeNotice, progressNudge)
			require.Contains(t, model.opts[5].RuntimeNotice, progressBlock)
		}
	}
}

func TestProgressGuardWaitsAndUsefulPages(t *testing.T) {
	g := progressGuard{}
	g.reset("evidence")
	for i := 0; i < 30; i++ {
		for _, name := range []string{agenttools.ToolAskUser, "wait_agent", agenttools.ToolWorkWait, agenttools.ToolReadDocument} {
			msg, hold := g.observe([]types.ToolCall{{
				Name: name, Args: map[string]any{"page": i}, Result: &types.ToolResult{Success: true, Output: fmt.Sprintf("page %d", i)},
				Duration: time.Hour.Milliseconds(),
			}})
			require.Empty(t, msg)
			require.False(t, hold)
		}
	}
	require.Zero(t, g.misses)
	suspended := types.ToolCall{Name: "pending", Result: &types.ToolResult{Suspend: &types.PromptSuspension{PromptID: "ask"}}}
	for range 8 {
		g.observe([]types.ToolCall{suspended})
	}
	require.Zero(t, g.misses)
	for i := 0; i < 5; i++ {
		notice, hold := g.observe([]types.ToolCall{{Name: "spawn_agent", Args: map[string]any{"name": strings.Repeat("a", i+1)}, Result: &types.ToolResult{Success: true, Output: fmt.Sprint(i)}}})
		require.False(t, hold)
		if i == 4 {
			require.Equal(t, progressBlock, notice)
		}
	}
}
