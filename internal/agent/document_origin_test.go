package agent

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"

	agenttools "github.com/Tencent/WeKnora/internal/agent/tools"
	"github.com/Tencent/WeKnora/internal/answerevidence"
	"github.com/Tencent/WeKnora/internal/event"
	"github.com/Tencent/WeKnora/internal/types"
)

func TestDocumentOriginKeepsRetrievedAnswer(t *testing.T) {
	for _, tc := range []struct {
		name             string
		ingress, enabled bool
	}{
		{"direct-enabled", false, true},
		{"direct-disabled", false, false},
		{"im-enabled", true, true},
		{"im-disabled", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			question := "提到旧版指标对比的是哪个文件，文件叫什么名字？"
			ctx := context.Background()
			if tc.ingress {
				ctx = answerevidence.WithContract(ctx, question)
				question += "\n\n[quoted] 源码函数、最新版本与发布说明"
			}
			answer := "《指标对比.pptx》第 14 页。"
			query := toolCallChunk("tool_calls", `{"query":"指标对比"}`)
			query.ToolCalls[0].Function.Name = agenttools.ToolSearchKnowledge
			model := &mockChat{responses: []mockResponse{
				{chunks: []types.StreamResponse{query}},
				{chunks: []types.StreamResponse{{ResponseType: types.ResponseTypeAnswer, Content: answer, Done: true, FinishReason: "stop"}}},
			}}
			engine := newTestEngine(t, model)
			registry := agenttools.NewToolRegistry()
			engine.toolRegistry = registry
			search := newCountingTool(agenttools.ToolSearchKnowledge)
			registry.RegisterTool(search)
			source := newCountingTool(agenttools.ToolSourceBrowse)
			release := newCountingTool(agenttools.ToolGitHubReleaseLookup)
			if tc.enabled {
				registry.RegisterTool(source)
				registry.RegisterTool(release)
			}
			var delivered string
			engine.eventBus.On(event.EventAgentFinalAnswer, func(_ context.Context, ev event.Event) error {
				data := ev.Data.(event.AgentFinalAnswerData)
				if !data.Done {
					delivered += data.Content
				}
				return nil
			})
			state, err := engine.Execute(ctx, "session", "message", question, nil)
			require.NoError(t, err)
			require.Equal(t, answer, state.FinalAnswer)
			require.Equal(t, answer, delivered)
			require.Equal(t, 1, search.calls)
			require.Zero(t, source.calls)
			require.Zero(t, release.calls)
			require.Equal(t, 2, model.callCount)
			require.Same(t, registry, engine.toolRegistry)
			require.Equal(t, tc.enabled, hasRegisteredTool(engine, agenttools.ToolSourceBrowse))
			for i, msg := range model.calls {
				prompt := systemMessage(t, msg)
				require.NotContains(t, prompt, "source_browse")
				require.NotContains(t, prompt, "github_release_lookup")
				names := listToolNames(model.opts[i].Tools)
				require.Contains(t, names, agenttools.ToolSearchKnowledge)
				require.NotContains(t, names, agenttools.ToolSourceBrowse)
				require.NotContains(t, names, agenttools.ToolGitHubReleaseLookup)
			}
		})
	}
}

func TestDisabledProofToolsKeepKnowledgeAnswer(t *testing.T) {
	for _, question := range []string{
		"根据知识库解释 SDK 函数、错误码和接口实现",
		"产品文档里写的最新版本号是多少？",
		"产品 X 的最新版本是什么？",
	} {
		t.Run(question, func(t *testing.T) {
			const answer = "手册 v2 中，登录函数返回的错误码 403 表示权限不足。"
			search := toolCallChunk("tool_calls", `{"query":"产品 X"}`)
			search.ToolCalls[0].Function.Name = agenttools.ToolSearchKnowledge
			model := &mockChat{responses: []mockResponse{
				{chunks: []types.StreamResponse{search}}, answerResponse(answer),
			}}
			engine := newTestEngine(t, model)
			engine.toolRegistry = agenttools.NewToolRegistry()
			engine.toolRegistry.RegisterTool(newScriptedPreflightTool(agenttools.ToolSearchKnowledge,
				func(map[string]interface{}) *types.ToolResult {
					return &types.ToolResult{
						Success: true, Output: "<content>" + answer + "</content>",
						Data: map[string]interface{}{"count": 1},
					}
				}))
			var delivered string
			engine.eventBus.On(event.EventAgentFinalAnswer, func(_ context.Context, ev event.Event) error {
				data := ev.Data.(event.AgentFinalAnswerData)
				require.False(t, data.IsFallback)
				delivered += data.Content
				return nil
			})
			state, err := engine.Execute(t.Context(), "session", "message", question, nil)
			require.NoError(t, err)
			require.Equal(t, answer, state.FinalAnswer)
			require.Equal(t, answer, delivered)
			require.Equal(t, 2, model.callCount)
		})
	}
}

func TestDocumentOriginRefusesStaleRepositoryCall(t *testing.T) {
	engine := newTestEngine(t, &mockChat{})
	engine.toolRegistry = agenttools.NewToolRegistry()
	tool := newCountingTool(agenttools.ToolSourceBrowse)
	engine.toolRegistry.RegisterTool(tool)
	ctx, restore := engine.bindEvidenceTools(answerevidence.WithContract(context.Background(), "那句话出自哪个文件？"))
	defer restore()
	_, err := engine.toolRegistry.ExecuteTool(ctx, tool.Name(), nil)
	require.Error(t, err)
	require.Zero(t, tool.calls)
}

func TestUnavailableReaderCannotReplayOldEvidence(t *testing.T) {
	engine := newTestEngine(t, &mockChat{})
	engine.toolRegistry = agenttools.NewToolRegistry()
	engine.toolRegistry.RegisterTool(newCountingTool(agenttools.ToolGitHubReleaseLookup))
	parent := answerevidence.WithContract(context.Background(), "这个函数如何实现？")
	ctx, restore := engine.bindEvidenceTools(parent)
	defer restore()
	require.True(t, answerevidence.ToolUnavailable(ctx, answerevidence.IntentSource))
	require.False(t, answerevidence.ToolUnavailable(ctx, answerevidence.IntentRelease))
	recordAnswerEvidenceFromStep(ctx, types.AgentStep{ToolCalls: []types.ToolCall{{
		Name: agenttools.ToolSourceBrowse,
		Result: &types.ToolResult{Success: true, Data: map[string]interface{}{
			types.SourceBrowseCitationDataKey: types.SourceBrowseCitation{
				KnowledgeBaseID: "kb", Repository: "example/project", Path: "main.go", Revision: "old",
			},
		}},
	}}})
	require.False(t, answerevidence.SourceReadObserved(parent))
	require.True(t, answerevidence.ShouldHoldStreamingAnswer(parent))
	require.False(t, answerevidence.CanRetryEvidence(ctx))
	require.False(t, answerevidence.AllowsMissingIssue(parent))
}

func TestResumeHidesDisabledEvidenceFromModel(t *testing.T) {
	snap, err := DecodeRunSnapshot(suspendedSnapshot(t))
	require.NoError(t, err)
	snap.Query = "上面的内容出自哪个文件？"
	first := &snap.PendingRound.Step.ToolCalls[0]
	first.Name = agenttools.ToolSourceBrowse
	first.Args = map[string]interface{}{"path": "private-old-path"}
	first.Result = &types.ToolResult{Success: true, Output: "private-old-body"}
	snapshot, err := json.Marshal(snap)
	require.NoError(t, err)
	f := newSuspendFixture(t, "first_tool", false)
	model := f.engine.chatModel.(*mockChat)
	model.responses = []mockResponse{answerResponse("done")}
	state, err := f.engine.Resume(context.Background(), "sess-1", "msg-1", nil, snapshot, answeredPrompt("call-b"))
	require.NoError(t, err)
	require.True(t, state.IsComplete)
	require.Equal(t, "private-old-body", state.RoundSteps[0].ToolCalls[0].Result.Output)
	transcript, err := json.Marshal(model.calls)
	require.NoError(t, err)
	require.NotContains(t, string(transcript), "private-old-")
	require.Contains(t, string(transcript), "call-a")
}

func TestDisabledProofToolDoesNotRetryOrStreamUnverifiedClaims(t *testing.T) {
	for _, test := range []struct{ query, missing, finish string }{
		{"这个函数在源码里如何实现？", "源码", "stop"},
		{"这个函数在源码里如何实现？", "源码", "length"},
		{"项目的最新版本是什么？", "官方发布记录", "stop"},
	} {
		t.Run(test.query+test.finish, func(t *testing.T) {
			model := &mockChat{responses: []mockResponse{{chunks: []types.StreamResponse{{ResponseType: types.ResponseTypeAnswer, Content: "made-up fact", Done: true, FinishReason: test.finish}}}}}
			engine := newTestEngine(t, model)
			engine.toolRegistry = agenttools.NewToolRegistry()
			var delivered string
			engine.eventBus.On(event.EventAgentFinalAnswer, func(_ context.Context, ev event.Event) error {
				delivered += ev.Data.(event.AgentFinalAnswerData).Content
				return nil
			})
			state, err := engine.Execute(context.Background(), "session", "message", test.query, nil)
			require.NoError(t, err)
			require.Equal(t, 1, model.callCount)
			require.Contains(t, state.FinalAnswer, test.missing)
			require.NotContains(t, delivered, "made-up fact")
			require.NotContains(t, state.FinalAnswer, "仓库")
			prompt := systemMessage(t, model.calls[0])
			require.NotContains(t, prompt, "source_browse")
			require.NotContains(t, prompt, "github_release_lookup")
		})
	}
}

func TestEvidenceGuardsOtherTerminalReplies(t *testing.T) {
	const invented = "made-up release"
	cut := mockResponse{chunks: []types.StreamResponse{{
		ResponseType: types.ResponseTypeAnswer, Content: invented, Done: true, FinishReason: "length",
	}}}
	for name, responses := range map[string][]mockResponse{
		"length limit": {cut, cut, cut},
		"page button":  {pageToolResponse(invented, agenttools.ToolOpenPage)},
		"filtered": {{chunks: []types.StreamResponse{{
			ResponseType: types.ResponseTypeAnswer, Content: invented, Done: true, FinishReason: "content_filter",
		}}}},
	} {
		t.Run(name, func(t *testing.T) {
			model := &mockChat{responses: responses}
			engine := newTestEngine(t, model)
			engine.toolRegistry = agenttools.NewToolRegistry()
			engine.toolRegistry.RegisterTool(newCountingTool(agenttools.ToolGitHubReleaseLookup))
			button := newCountingTool(agenttools.ToolOpenPage)
			engine.toolRegistry.RegisterTool(button)
			var delivered string
			engine.eventBus.On(event.EventAgentFinalAnswer, func(_ context.Context, ev event.Event) error {
				delivered += ev.Data.(event.AgentFinalAnswerData).Content
				return nil
			})
			state, err := engine.Execute(context.Background(), "session", "message", "项目的最新版本是什么？", nil)
			require.NoError(t, err)
			require.Zero(t, button.calls)
			require.Len(t, state.RoundSteps, len(responses))
			require.NotContains(t, delivered, invented)
			require.Contains(t, state.FinalAnswer, "发布")
		})
	}
}
