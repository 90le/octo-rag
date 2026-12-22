package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/agent/collaboration"
	"github.com/Tencent/WeKnora/internal/answerevidence"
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
		content = fmt.Sprintf("Automotive conversions %d", 3100+t.calls)
	}
	position, title := 0, "汽车转化率"
	if t.relevant {
		position = t.calls - 1
		title = "Report"
	}
	return &types.ToolResult{Success: true, Output: content, Data: map[string]any{"results": []map[string]any{{
		"knowledge_id": "manual", "chunk_id": fmt.Sprintf("chunk-%d", t.calls), "knowledge_title": title, "chunk_index": position, "content": content,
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

func TestProgressGuardEmptyOrFinishedWaitCannotReset(t *testing.T) {
	for _, name := range []string{"wait_agent", agenttools.ToolWorkWait} {
		for _, body := range []string{"", `{"updated":false,"timed_out":true}`, `{"items":[{"state":"completed"}]}`} {
			g := progressGuard{}
			g.reset("work")
			wait := types.ToolCall{Name: name, Result: &types.ToolResult{Success: true, Output: body}}
			for range 6 {
				g.observe([]types.ToolCall{wait})
			}
			require.NotEmpty(t, g.blocked)
			_, hold := g.observe([]types.ToolCall{wait, {Name: "wait_agent", Result: &types.ToolResult{Success: true}}})
			require.True(t, hold)
		}
	}
}

func TestProgressGuardRerankingDoesNotCreateEvidence(t *testing.T) {
	var g progressGuard
	g.reset("汽车转化率")
	rows := []map[string]any{
		{"knowledge_id": "a", "content": "汽车同比 12%", "rank": 1},
		{"knowledge_id": "b", "content": "汽车同比 15%", "rank": 2},
	}
	data := map[string]any{"results": rows}
	require.True(t, g.searchProgress(data))
	rows[1], rows[0] = rows[0], rows[1]
	rows[0]["rank"], rows[0]["score"] = 1, 0.99
	require.False(t, g.searchProgress(data))
}

func TestProgressGuardSnapshotKeepsOnlyRuntimeVerifiedWaits(t *testing.T) {
	snap := RunSnapshot{Version: RunSnapshotVersion}
	for i := 0; i < 6; i++ {
		snap.CompletedSteps = append(snap.CompletedSteps, types.AgentStep{ToolCalls: []types.ToolCall{{Name: "wait_agent", Result: &types.ToolResult{Success: true, RuntimeWait: true}}}})
	}
	snap.PendingRound.Step.ToolCalls = []types.ToolCall{
		{Name: "work_wait", Result: &types.ToolResult{Success: true, RuntimeWait: true}},
		{Name: "work_wait", Result: &types.ToolResult{Success: true, Output: `{"runtime_wait":true}`, Data: map[string]any{"runtime_wait": true}}},
	}
	raw, err := json.Marshal(snap)
	require.NoError(t, err)
	recovered, err := DecodeRunSnapshot(raw)
	require.NoError(t, err)
	var guard progressGuard
	guard.reset("wait")
	for _, step := range recovered.CompletedSteps {
		require.True(t, step.ToolCalls[0].Result.RuntimeWait)
		guard.observe(step.ToolCalls)
	}
	require.Zero(t, guard.misses)
	require.Empty(t, guard.blocked)
	require.True(t, recovered.PendingRound.Step.ToolCalls[0].Result.RuntimeWait)
	require.False(t, recovered.PendingRound.Step.ToolCalls[1].Result.RuntimeWait)
}

func TestProgressGuardOldEvidenceCannotCloseRevisedGoal(t *testing.T) {
	ctx := answerevidence.WithContract(t.Context(), "这个函数在源码哪里实现？")
	answerevidence.RecordDocumentEvidence(ctx)
	g := &loopGuards{}
	g.progress.verified = true
	require.True(t, g.progress.reviewed(ctx, false))
	g.observeChildResults(&collaboration.Binding{Seen: 1}, []collaboration.Event{{Sequence: 1, From: "user", Kind: "supplement", Content: "改为研究客户转化率"}})
	require.True(t, answerevidence.VerifiedEvidenceObserved(ctx))
	require.False(t, g.progress.reviewed(ctx, true))
	g.progress.observe([]types.ToolCall{{Name: agenttools.ToolSearchKnowledge, Result: &types.ToolResult{
		Success: true, Output: "<content>客户转化率 20%</content>", Data: map[string]any{"count": 1, "results": []map[string]any{{"content": "客户转化率 20%"}}},
	}}})
	require.True(t, g.progress.reviewed(ctx, true))
}

func TestProgressGuardWaitsAndUsefulPages(t *testing.T) {
	g := progressGuard{}
	g.reset("evidence")
	for i := 0; i < 30; i++ {
		for _, name := range []string{agenttools.ToolAskUser, "wait_agent", agenttools.ToolWorkWait, agenttools.ToolReadDocument} {
			msg, hold := g.observe([]types.ToolCall{{
				Name: name, Args: map[string]any{"page": i}, Result: &types.ToolResult{Success: true, RuntimeWait: name == "wait_agent" || name == agenttools.ToolWorkWait, Output: fmt.Sprintf("page %d", i)},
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
