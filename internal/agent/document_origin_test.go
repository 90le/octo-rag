package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	agenttools "github.com/Tencent/WeKnora/internal/agent/tools"
	"github.com/Tencent/WeKnora/internal/answerevidence"
	"github.com/Tencent/WeKnora/internal/event"
	"github.com/Tencent/WeKnora/internal/types"
)

type evidenceSurface struct {
	im, source, release bool
}

func eachEvidenceSurface(t *testing.T, check func(*testing.T, evidenceSurface)) {
	t.Helper()
	for _, im := range []bool{false, true} {
		for _, source := range []bool{false, true} {
			for _, release := range []bool{false, true} {
				name := fmt.Sprintf("im=%t/source=%t/release=%t", im, source, release)
				t.Run(name, func(t *testing.T) { check(t, evidenceSurface{im, source, release}) })
			}
		}
	}
}

func (s evidenceSurface) request(ctx context.Context, question string) (context.Context, string) {
	if s.im {
		// The channel classifies the addressed question before adding quoted
		// context. A direct Web execution classifies the question in Execute.
		ctx = types.WithIMKnowledgeScope(ctx, []string{"kb"})
		ctx = answerevidence.WithContract(ctx, question)
		question += "\n\n[quoted] 源码函数、最新版本与发布说明"
	}
	return ctx, question
}

func TestDocumentOriginKeepsRetrievedAnswer(t *testing.T) {
	for _, tc := range []struct{ question, answer string }{
		{"提到旧版指标对比的是哪个文件，文件叫什么名字？", "《指标对比.pptx》第 14 页。"},
		{"错误码 5002 怎么处理", "《操作手册》建议校正时区后再试。"},
		{"文档里的函数叫什么", "《接口手册》记载的函数名为 fetchSample。"},
		{"最新合同版本在哪个文件", "《采购合同修订稿.pdf》第 3 版。"},
	} {
		t.Run(tc.question, func(t *testing.T) {
			eachEvidenceSurface(t, func(t *testing.T, s evidenceSurface) {
				ctx, question := s.request(t.Context(), tc.question)
				query := toolCallChunk("tool_calls", `{"query":"`+tc.question+`"}`)
				query.ToolCalls[0].Function.Name = agenttools.ToolSearchKnowledge
				model := &mockChat{responses: []mockResponse{
					{chunks: []types.StreamResponse{query}},
					{chunks: []types.StreamResponse{{ResponseType: types.ResponseTypeAnswer, Content: tc.answer, Done: true, FinishReason: "stop"}}},
				}}
				engine := newTestEngine(t, model)
				registry := agenttools.NewToolRegistry()
				engine.toolRegistry = registry
				search := newScriptedPreflightTool(agenttools.ToolSearchKnowledge, func(map[string]any) *types.ToolResult {
					return &types.ToolResult{Success: true, Output: "<content>" + tc.answer + "</content>", Data: map[string]any{"count": 1}}
				})
				registry.RegisterTool(search)
				source := newCountingTool(agenttools.ToolSourceBrowse)
				release := newCountingTool(agenttools.ToolGitHubReleaseLookup)
				if s.source {
					registry.RegisterTool(source)
				}
				if s.release {
					registry.RegisterTool(release)
				}
				recorder := &terminalAnswerRecorder{}
				recorder.attach(engine.eventBus)
				state, err := engine.Execute(ctx, "session", "message", question, nil)
				require.NoError(t, err)
				done, delivered := recorder.snapshot()
				require.Equal(t, 1, done)
				require.Equal(t, tc.answer, state.FinalAnswer)
				require.Equal(t, tc.answer, delivered)
				require.Len(t, search.calls, 1)
				require.Equal(t, tc.question, search.calls[0]["query"])
				require.Zero(t, source.calls)
				require.Zero(t, release.calls)
				require.Equal(t, 2, model.callCount)
				require.Same(t, registry, engine.toolRegistry)
				require.Equal(t, s.source, hasRegisteredTool(engine, agenttools.ToolSourceBrowse))
				require.Equal(t, s.release, hasRegisteredTool(engine, agenttools.ToolGitHubReleaseLookup))
				for i, msg := range model.calls {
					prompt := systemMessage(t, msg)
					require.NotContains(t, prompt, "source_browse")
					require.NotContains(t, prompt, "github_release_lookup")
					names := listToolNames(model.opts[i].Tools)
					require.Contains(t, names, agenttools.ToolSearchKnowledge)
					require.NotContains(t, names, agenttools.ToolSourceBrowse)
					require.NotContains(t, names, agenttools.ToolGitHubReleaseLookup)
				}
				transcript, err := json.Marshal(model.calls[1])
				require.NoError(t, err)
				require.Contains(t, string(transcript), tc.answer)
			})
		})
	}
}

func TestExplicitProofRequiresEnabledReaderAndProvenance(t *testing.T) {
	checked := time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC)
	for _, tc := range []proofSample{
		{
			"请核实 sample.go 源码里这个函数的确切实现", agenttools.ToolSourceBrowse,
			`{"action":"read","source_ref":"s1","path":"sample.go","start_line":1,"end_line":2}`,
			"实现调用 verifySample。", "源码",
			map[string]any{
				types.SourceBrowseCitationDataKey: types.SourceBrowseCitation{KnowledgeBaseID: "kb", Repository: "example/sample", Path: "sample.go", Revision: "commit"},
			},
			1,
		},
		{
			"请用 github_release_lookup 核实项目的最新官方发布", agenttools.ToolGitHubReleaseLookup,
			`{"action":"latest","release_ref":"r1"}`,
			"最近一次发布为 v3.1.0。", "发布记录",
			map[string]any{
				types.GitHubReleaseLookupDataKey: types.GitHubReleaseLookupAudit{Repository: "example/sample"},
				types.GitHubReleaseCitationDataKey: types.GitHubReleaseCitation{
					KnowledgeBaseID: "kb", DataSourceID: "ds", Repository: "example/sample", TagName: "v3.1.0",
					URL: "https://github.com/example/sample/releases/tag/v3.1.0", PublishedAt: checked, CheckedAt: checked,
				},
			},
			2,
		},
	} {
		t.Run(tc.tool, func(t *testing.T) {
			eachEvidenceSurface(t, func(t *testing.T, s evidenceSurface) {
				for _, trusted := range []bool{false, true} {
					if trusted && !s.enabled(tc.tool) {
						continue
					}
					t.Run(fmt.Sprintf("trusted=%t", trusted), func(t *testing.T) {
						tc.check(t, s, trusted)
					})
				}
			})
		})
	}
}

type proofSample struct {
	question, tool, args, answer, missing string
	proof                                 map[string]any
	retries                               int
}

func (s evidenceSurface) enabled(tool string) bool {
	if tool == agenttools.ToolSourceBrowse {
		return s.source
	}
	return s.release
}

// The visible tool output is identical with and without trusted provenance.
// Only the matching reader's private marker can clear its own obligation.
func (tc proofSample) check(t *testing.T, s evidenceSurface, trusted bool) {
	t.Helper()
	enabled := s.enabled(tc.tool)
	other := agenttools.ToolGitHubReleaseLookup
	if tc.tool == other {
		other = agenttools.ToolSourceBrowse
	}
	ctx, question := s.request(t.Context(), tc.question)
	registry := agenttools.NewToolRegistry()
	var replies []mockResponse
	opposite := newCountingTool(other)
	if s.enabled(other) {
		registry.RegisterTool(opposite)
	}
	reader := newScriptedPreflightTool(tc.tool, func(map[string]any) *types.ToolResult {
		r := &types.ToolResult{Success: true, Output: tc.answer}
		if trusted {
			r.Data = tc.proof
		}
		return r
	})
	if enabled {
		registry.RegisterTool(reader)
		query := toolCallChunk("tool_calls", tc.args)
		query.ToolCalls[0].Function.Name = tc.tool
		replies = append(replies, mockResponse{chunks: []types.StreamResponse{query}})
	}
	retries := 0
	if enabled && !trusted {
		retries = tc.retries
	}
	for range retries + 1 {
		replies = append(replies, mockResponse{chunks: []types.StreamResponse{{
			ResponseType: types.ResponseTypeAnswer, Content: tc.answer, Done: true, FinishReason: "stop",
		}}})
	}
	model := &mockChat{responses: replies}
	engine := newTestEngine(t, model)
	engine.toolRegistry = registry
	recorder := &terminalAnswerRecorder{}
	recorder.attach(engine.eventBus)
	state, err := engine.Execute(ctx, "session", "message", question, nil)
	require.NoError(t, err)
	require.Equal(t, len(replies), model.callCount)
	require.Zero(t, opposite.calls)
	if enabled {
		require.Len(t, reader.calls, 1)
	} else {
		require.Empty(t, reader.calls)
		require.NotContains(t, listToolNames(model.opts[0].Tools), tc.tool)
		require.NotContains(t, systemMessage(t, model.calls[0]), tc.tool)
	}
	done, delivered := recorder.snapshot()
	require.Equal(t, 1, done)
	require.Equal(t, state.FinalAnswer, delivered)
	if trusted {
		require.Equal(t, tc.answer, delivered)
	} else {
		require.NotContains(t, delivered, tc.answer)
		require.Contains(t, delivered, tc.missing)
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
	parent := answerevidence.WithContract(context.Background(), "main.go 里这个函数如何实现？")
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
		{"sample.go 里这个函数在源码里如何实现？", "源码", "stop"},
		{"sample.go 里这个函数在源码里如何实现？", "源码", "length"},
		{"https://github.com/example/sample 最新版本是什么？", "官方发布记录", "stop"},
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
			state, err := engine.Execute(context.Background(), "session", "message", "请用 github_release_lookup 核实最新版本是什么？", nil)
			require.NoError(t, err)
			require.Zero(t, button.calls)
			require.Len(t, state.RoundSteps, len(responses))
			require.NotContains(t, delivered, invented)
			require.Contains(t, state.FinalAnswer, "发布")
		})
	}
}
