package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"

	agenttools "github.com/Tencent/WeKnora/internal/agent/tools"
	"github.com/Tencent/WeKnora/internal/answerevidence"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

func TestOutcomeProgressWrapUp(t *testing.T) {
	for _, ids := range [][]string{nil, {"same-section"}} {
		t.Run(fmt.Sprintf("hits-%d", len(ids)), func(t *testing.T) {
			model := &mockChat{}
			rounds := 8 + len(ids)
			for i := range rounds {
				model.responses = append(model.responses, progressCall(i, agenttools.ToolSearchWeKnoraDocs, fmt.Sprintf(`{"query":"variant %d"}`, i)))
			}
			model.responses = append(model.responses, mockResponse{chunks: []types.StreamResponse{{ResponseType: types.ResponseTypeAnswer, Content: "未找到进一步说明。", Done: true, FinishReason: "stop"}}})
			engine := newTestEngine(t, model)
			engine.config.MaxIterations = 20
			tool := newScriptedPreflightTool(agenttools.ToolSearchWeKnoraDocs, func(args map[string]any) *types.ToolResult {
				return &types.ToolResult{Success: true, Output: fmt.Sprint(args["query"]), Outcome: &types.ToolOutcome{NewEvidenceIDs: ids, Exhausted: true}}
			})
			engine.toolRegistry = agenttools.NewToolRegistry()
			engine.toolRegistry.RegisterTool(tool)
			state, err := engine.executeLoop(t.Context(), &types.AgentState{}, "find setting", emptyMessages(), emptyTools(), "session", "message")
			require.NoError(t, err)
			require.True(t, state.IsComplete)
			require.NotEmpty(t, state.FinalAnswer)
			require.Len(t, model.calls, rounds+1)
			require.Contains(t, model.opts[3+len(ids)].RuntimeNotice, progressNudge)
			require.Contains(t, model.opts[5+len(ids)].RuntimeNotice, progressBlock)
			require.Contains(t, model.opts[rounds].RuntimeNotice, progressWrapUpNotice)
			require.Empty(t, model.opts[rounds].Tools)
			require.Equal(t, 8, engine.restoreProgressGuard("find setting", state).progress.unproductiveSearchCalls)
		})
	}
}

func TestOutcomeProgressCallBudget(t *testing.T) {
	// Two searches per round reach the ten-call cap before the eight-round cap.
	model := &mockChat{}
	const rounds = 5
	for i := range rounds {
		response := progressCall(2*i, agenttools.ToolSearchKnowledge, fmt.Sprintf(`{"query":"variant %d"}`, 2*i))
		second := progressCall(2*i+1, agenttools.ToolSearchKnowledge, fmt.Sprintf(`{"query":"variant %d"}`, 2*i+1))
		response.chunks[0].ToolCalls = append(response.chunks[0].ToolCalls, second.chunks[0].ToolCalls...)
		model.responses = append(model.responses, response)
	}
	model.responses = append(model.responses, mockResponse{chunks: []types.StreamResponse{{
		ResponseType: types.ResponseTypeAnswer, Content: "未查到可核实的资料。", Done: true, FinishReason: "stop",
	}}})
	engine := newTestEngine(t, model)
	engine.config.MaxIterations = 20
	engine.toolRegistry = agenttools.NewToolRegistry()
	engine.toolRegistry.RegisterTool(newScriptedPreflightTool(agenttools.ToolSearchKnowledge, func(args map[string]any) *types.ToolResult {
		return &types.ToolResult{Success: true, Output: fmt.Sprint(args["query"]), Outcome: &types.ToolOutcome{Exhausted: true}}
	}))
	state, err := engine.executeLoop(t.Context(), &types.AgentState{}, "find setting", emptyMessages(), emptyTools(), "session", "message")
	require.NoError(t, err)
	require.True(t, state.IsComplete)
	require.NotEmpty(t, state.FinalAnswer)
	require.Len(t, model.calls, rounds+1)
	require.Contains(t, model.opts[rounds].RuntimeNotice, progressWrapUpNotice)
	require.Empty(t, model.opts[rounds].Tools)
	require.Equal(t, 10, engine.restoreProgressGuard("find setting", state).progress.unproductiveSearchCalls)
}

func TestOutcomeProgressPagination(t *testing.T) {
	for _, name := range []string{agenttools.ToolReadDocument, agenttools.ToolListDocuments, agenttools.ToolSearchKnowledge, agenttools.ToolReadWeKnoraDoc, agenttools.ToolWikiSearch, agenttools.ToolWikiReadPage, agenttools.ToolWebFetch} {
		t.Run(name, func(t *testing.T) {
			var g progressGuard
			g.reset("goal")
			call := types.ToolCall{Name: name, Result: &types.ToolResult{Success: true, Outcome: &types.ToolOutcome{CursorAdvanced: true, HasDocumentEvidence: true}}}
			for i := range 14 {
				call.Args = map[string]any{"offset": i}
				notice, hold := g.observe([]types.ToolCall{call})
				require.Empty(t, notice)
				require.False(t, hold)
				require.Zero(t, g.misses)
			}
			require.Equal(t, name != agenttools.ToolListDocuments, g.verified)
			call.Args["query"] = "different words"
			require.False(t, g.advancedWithSearchState(call, false))
			for i := range 14 {
				call.Result.Outcome.NewEvidenceIDs = []string{fmt.Sprintf("doc:%d", i)}
				notice, hold := g.observe([]types.ToolCall{call})
				require.Empty(t, notice)
				require.False(t, hold)
				require.Zero(t, g.misses)
			}
			for i := range 6 {
				call.Args = map[string]any{"page": i % 2}
				call.Result.Output = fmt.Sprint(i)
				call.Result.Outcome.NewEvidenceIDs = []string{fmt.Sprintf("doc:%d", i%2)}
				notice, _ := g.observe([]types.ToolCall{call})
				if i == 4 {
					require.Equal(t, progressBlock, notice)
				}
			}
		})
	}
}

func TestOutcomeCursorDistinguishesActions(t *testing.T) {
	var g progressGuard
	g.reset("browse")
	call := types.ToolCall{
		Name:   agenttools.ToolSourceBrowse,
		Args:   map[string]any{"action": "list", "offset": 0},
		Result: &types.ToolResult{Success: true, Outcome: &types.ToolOutcome{CursorAdvanced: true}},
	}
	require.True(t, g.advancedWithSearchState(call, false))
	call.Args["action"] = "search"
	require.True(t, g.advancedWithSearchState(call, false))
	call.Args["query"] = "rephrased"
	require.False(t, g.advancedWithSearchState(call, false))
	call.Args["action"] = "list"
	require.False(t, g.advancedWithSearchState(call, false))
}

func TestOutcomeSearchRelevanceAndHistory(t *testing.T) {
	var g progressGuard
	g.reset("refund")
	r := &types.ToolResult{Success: true, Outcome: &types.ToolOutcome{NewEvidenceIDs: []string{"new"}, CursorAdvanced: true}}
	call := types.ToolCall{Name: agenttools.ToolSearchKnowledge, Result: r}
	row := map[string]any{"content": "unrelated"}
	r.Data = map[string]any{"results": []any{row}}
	require.False(t, g.advancedWithSearchState(call, false))
	row["content"] = "refund details"
	require.True(t, g.advancedWithSearchState(call, false))
	row["score"] = 1
	require.False(t, g.advancedWithSearchState(call, false))
	g.reset("")
	for i := range maxEvidenceHistory {
		require.True(t, g.remember(fmt.Sprint(i)))
	}
	require.False(t, g.remember("0"))
	require.True(t, g.remember("new"))
	require.True(t, g.remember("0"))
	require.Len(t, g.evidenceSet, maxEvidenceHistory)
}

func TestOutcomeLegacyReplay(t *testing.T) {
	var state types.AgentState
	require.NoError(t, json.Unmarshal([]byte(`[{"tool_calls":[{"name":"read_document","result":{"success":true,"output":"<chunk id","data":{"fetched_chunks":1}}},{"name":"wiki_search","result":{"success":true,"output":"[[foo|title]] [[bar|]]"}},{"name":"mcp","result":{"success":true,"output":"body"}}]}]`), &state.RoundSteps))
	g := (&AgentEngine{}).restoreProgressGuard("goal", &state)
	require.True(t, g.progress.verified)
	for _, call := range state.RoundSteps[0].ToolCalls {
		require.Nil(t, call.Result.Outcome)
		if call.Name == agenttools.ToolWikiSearch {
			call.Result.Output = "[[bar|new]] [[foo|another]]"
		}
		require.False(t, g.progress.advancedWithSearchState(call, false))
	}
}

func TestOutcomeAnswerEvidence(t *testing.T) {
	for _, want := range []bool{true, false} {
		ctx := answerevidence.WithContract(t.Context(), "https://github.com/example/plugin 支持接入 Octo IM Bot 吗？")
		r := &types.ToolResult{Success: true, Output: "scrambled", Outcome: &types.ToolOutcome{HasDocumentEvidence: want}}
		if !want {
			r.Output = "<chunk id"
			r.Data = map[string]any{"fetched_chunks": 1}
		}
		require.Equal(t, want, hasDocumentEvidence(agenttools.ToolReadDocument, r))
		recordAnswerEvidenceFromStep(ctx, types.AgentStep{ToolCalls: []types.ToolCall{{Name: agenttools.ToolReadDocument, Result: r}}})
		require.Equal(t, want, answerevidence.DocumentOrSourceEvidenceObserved(ctx))
	}
}

type failingOutcomeTool struct{ agenttools.BaseTool }

func (*failingOutcomeTool) Execute(context.Context, json.RawMessage) (*types.ToolResult, error) {
	err := errors.New("transient db error")
	return &types.ToolResult{Success: false, Error: err.Error(), Outcome: &types.ToolOutcome{Retryable: true}}, err
}

func TestOutcomeSurvivesRunToolCallError(t *testing.T) {
	engine := newTestEngine(t, &mockChat{})
	engine.toolRegistry = agenttools.NewToolRegistry()
	tool := &failingOutcomeTool{agenttools.NewBaseTool("transient_failure", "test", json.RawMessage(`{"type":"object"}`))}
	engine.toolRegistry.RegisterTool(tool)
	call := engine.runToolCall(t.Context(), types.LLMToolCall{ID: "failure", Function: types.FunctionCall{Name: tool.Name(), Arguments: "{}"}}, 0, 0, 1, "session", "message")
	require.NotNil(t, call.Result)
	require.False(t, call.Result.Success)
	require.Equal(t, "transient db error", call.Result.Error)
	require.Equal(t, &types.ToolOutcome{Retryable: true}, call.Result.Outcome)
}

func TestOutcomeShrinkingWindows(t *testing.T) {
	for _, name := range []string{agenttools.ToolReadDocument, agenttools.ToolListDocuments} {
		t.Run(name, func(t *testing.T) {
			var g progressGuard
			g.reset("read")
			ids := make([]string, 20)
			for i := range ids {
				if name == agenttools.ToolReadDocument {
					ids[i] = fmt.Sprintf("chunk:kb:doc:%d:0", i)
				} else {
					ids[i] = fmt.Sprintf("doc:kb:%d", i)
				}
			}
			out := &types.ToolOutcome{CursorAdvanced: true}
			call := types.ToolCall{Name: name, Result: &types.ToolResult{Success: true, Outcome: out}}
			for size := 20; size >= 10; size-- {
				call.Args = map[string]any{"id": "doc", "offset": 0, "limit": size}
				if name == agenttools.ToolListDocuments {
					call.Args = map[string]any{"knowledge_base_id": "kb", "page": 1, "page_size": size}
				}
				out.NewEvidenceIDs = ids[:size]
				require.Equal(t, size == 20, g.advancedWithSearchState(call, false), "size %d", size)
			}
			if name == agenttools.ToolReadDocument {
				out.NewEvidenceIDs = []string{"chunk:kb:doc:0:1"}
				require.True(t, g.advancedWithSearchState(call, false))
				call.Args["offset"] = 20
				out.NewEvidenceIDs = []string{"chunk:kb:doc:20:0"}
			} else {
				call.Args["page"] = 3
				out.NewEvidenceIDs = []string{"doc:kb:20"}
			}
			require.True(t, g.advancedWithSearchState(call, false))
			require.False(t, g.advancedWithSearchState(call, false))
		})
	}
}

func TestOutcomeEmptySourcePagesDoNotAdvance(t *testing.T) {
	var g progressGuard
	g.reset("browse")
	for _, offset := range []int{10, 20, 30} {
		call := types.ToolCall{
			Name: agenttools.ToolSourceBrowse, Args: map[string]any{"action": "search", "offset": offset},
			Result: &types.ToolResult{Success: true, Output: fmt.Sprint(offset), Outcome: &types.ToolOutcome{Exhausted: true}},
		}
		require.False(t, g.advancedWithSearchState(call, false))
	}
}

func TestOutcomeMixedReplay(t *testing.T) {
	const docs = agenttools.ToolSearchWeKnoraDocs
	const wiki = agenttools.ToolWikiSearch
	var steps []types.AgentStep
	require.NoError(t, json.Unmarshal([]byte(`[{"tool_calls":[
 {"name":"search_weknora_docs","result":{"success":true,"output":"scrambled","data":{"results":[{"path":"guide","anchor":"setup","section":"Setup","url":"url","snippet":"old"}]}}},
 {"name":"search_weknora_docs","result":{"success":true,"output":"{\"pages\":[{\"path\":\"guide\",\"url\":\"url\",\"title\":\"Guide\"}]}"}},
 {"name":"search_weknora_docs","result":{"success":true,"output":"scrambled","data":{"pages":[{"path":"info","url":"url","title":"Info"}]}}},
 {"name":"wiki_search","result":{"success":true,"output":"scrambled","data":{"found_kbs":{"concept/a":["kb"]}}}}
 ]}]`), &steps))
	g := (&AgentEngine{}).restoreProgressGuard("goal", &types.AgentState{RoundSteps: steps})
	for _, tc := range []struct{ name, id string }{
		{docs, "product_doc:guide#setup|Setup|url"},
		{docs, "product_doc_page:guide|url|Guide"},
		{docs, "product_doc_page:info|url|Info"},
		{wiki, "wiki_hit:kb:concept/a"},
	} {
		outcome := &types.ToolOutcome{NewEvidenceIDs: []string{tc.id}}
		call := types.ToolCall{Name: tc.name, Result: &types.ToolResult{Success: true, Output: "different", Outcome: outcome}}
		require.False(t, g.progress.advancedWithSearchState(call, false), tc.id)
		outcome.NewEvidenceIDs = []string{tc.id + "-new"}
		require.True(t, g.progress.advancedWithSearchState(call, false), tc.id)
	}
}
