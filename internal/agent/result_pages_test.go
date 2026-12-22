package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/stretchr/testify/require"

	agenttools "github.com/Tencent/WeKnora/internal/agent/tools"
	"github.com/Tencent/WeKnora/internal/models/chat"
	"github.com/Tencent/WeKnora/internal/types"
)

func pageTestContext(t *testing.T) (context.Context, *agenttools.ToolExecContext) {
	p := types.Principal{Type: types.PrincipalIMUser, ID: "synthetic"}
	ctx := context.WithValue(t.Context(), types.TenantIDContextKey, uint64(7))
	ctx = types.WithIMKnowledgeScope(types.WithPrincipal(ctx, p), []string{"kb"})
	ctx = types.WithPrincipalAuthSource(ctx, types.AuthSourceIM)
	return ctx, &agenttools.ToolExecContext{SessionID: "s", AssistantMessageID: "msg", UserID: p.StorageID()}
}

func pageTestSource(body string) *types.ToolResult {
	return &types.ToolResult{Success: true, Output: body, ResultSources: types.References{{
		ID: "chunk", KnowledgeID: "doc", KnowledgeBaseID: "kb", Content: body, ContentRevision: 7,
	}}}
}

func TestTurnResultPagesAreBoundedAndAuthorized(t *testing.T) {
	ctx, meta := pageTestContext(t)
	e := newTestEngine(t, &mockChat{}, withMaxContextTokens(64000))
	e.toolRegistry = agenttools.NewToolRegistry()
	reader := agenttools.NewReadFileTool(nil)
	e.toolRegistry.RegisterTool(reader)
	e.toolRegistry.RegisterTool(newCountingTool(agenttools.ToolSearchKnowledge))
	allowed := true
	e.EnableResultPages(ctx, "s", "msg", func(_ context.Context, refs []agenttools.ResultPageProof) bool {
		return allowed && len(refs) == 1 && refs[0].ContentRevision == 7
	})
	body := strings.Repeat("业问资料", 4000)
	result := pageTestSource(body)
	call := types.ToolCall{ID: "a", Name: agenttools.ToolSearchKnowledge, Result: result}
	history := e.appendToolResults(nil, types.AgentStep{ToolCalls: []types.ToolCall{call}})
	require.Len(t, history, 2)
	require.Equal(t, history[0].ToolCalls[0].ID, history[1].ToolCallID)
	require.Less(t, len(history[1].Content), 5000)
	require.True(t, utf8.ValidString(history[1].Content))
	key := regexp.MustCompile("result://[a-z0-9-]+").FindString(history[1].Content)
	require.NotEmpty(t, key)
	read := func(c context.Context, m *agenttools.ToolExecContext) *types.ToolResult {
		res, err := reader.Execute(agenttools.WithToolExecContext(c, m), json.RawMessage(fmt.Sprintf(`{"path":%q,"line_offset":15000,"max_bytes":101}`, key)))
		require.NoError(t, err)
		return res
	}
	u := read(ctx, meta)
	require.True(t, u.Success)
	require.Contains(t, u.ResultPage, "业问资料")
	require.Contains(t, u.ResultPage, "next_line_offset=15033")
	require.True(t, utf8.ValidString(u.ResultPage))
	raw, err := json.Marshal(u)
	require.NoError(t, err)
	require.NotContains(t, string(raw), "业问资料")
	require.False(t, read(types.WithPrincipalAuthSource(ctx, types.AuthSourceWeb), meta).Success)
	wrong := *meta
	wrong.SessionID = "other"
	require.False(t, read(ctx, &wrong).Success)
	wrong = *meta
	wrong.AssistantMessageID = "other"
	require.False(t, read(ctx, &wrong).Success)
	require.False(t, read(context.WithValue(ctx, types.TenantIDContextKey, uint64(8)), meta).Success)
	require.False(t, read(types.WithPrincipal(ctx, types.Principal{Type: types.PrincipalIMUser, ID: "someone"}), meta).Success)
	allowed = false
	require.False(t, read(ctx, meta).Success)
	_, _, err = e.startModelStream(ctx, history, nil)
	require.ErrorContains(t, err, "paged evidence is no longer available")
	allowed = true
	obj := e.resultPages.items[key]
	obj.body += "corrupt"
	require.False(t, read(ctx, meta).Success)
	obj.body = body
	obj.expires = time.Now().Add(-time.Second)
	require.False(t, read(ctx, meta).Success)
	e.closeResultPages()
	require.False(t, read(ctx, meta).Success)
	require.Empty(t, e.resultPages.items)
}

func TestFirstPreviewAndExpiredPagesCannotReachProvider(t *testing.T) {
	for _, scenario := range []string{"revoke", "revision", "expire", "release"} {
		t.Run(scenario, func(t *testing.T) {
			ctx, meta := pageTestContext(t)
			model := &mockChat{}
			e := newTestEngine(t, model, withMaxContextTokens(64000))
			e.toolRegistry = agenttools.NewToolRegistry()
			reader := agenttools.NewReadFileTool(nil)
			e.toolRegistry.RegisterTool(reader)
			e.toolRegistry.RegisterTool(newCountingTool(agenttools.ToolSearchKnowledge))
			allowed, revision := true, 7
			e.EnableResultPages(ctx, "s", "msg", func(_ context.Context, refs []agenttools.ResultPageProof) bool {
				return allowed && len(refs) == 1 && refs[0].ContentRevision == revision
			})
			body := strings.Repeat("PRIVATE", 3000)
			call := types.ToolCall{ID: "call", Name: agenttools.ToolSearchKnowledge, Result: pageTestSource(body)}
			messages := e.appendToolResults(nil, types.AgentStep{ToolCalls: []types.ToolCall{call}})
			require.Contains(t, messages[1].Content, "PRIVATE")
			require.NoError(t, e.checkPagedEvidence(ctx))
			switch scenario {
			case "revoke":
				allowed = false
			case "revision":
				revision++
			case "expire":
				for key, page := range e.resultPages.items {
					part, err := reader.Execute(agenttools.WithToolExecContext(ctx, meta), json.RawMessage(fmt.Sprintf(`{"path":%q,"line_offset":4500}`, key)))
					require.NoError(t, err)
					require.True(t, part.Success)
					page.expires = time.Now().Add(-time.Second)
				}
			case "release":
				e.closeResultPages()
			}
			_, _, err := e.startModelStream(ctx, messages, nil)
			require.ErrorIs(t, err, errExpiredPage)
			_, err = e.summaryModel().ChatStream(ctx, messages, &chat.ChatOptions{})
			require.ErrorIs(t, err, errExpiredPage)
			require.Zero(t, model.callCount)
			if scenario == "expire" || scenario == "release" {
				require.Zero(t, e.resultPages.used)
				require.Empty(t, e.resultPages.items)
			}
		})
	}
}

func TestExpiredPageRefreshesOnlyAfterCurrentProof(t *testing.T) {
	ctx, meta := pageTestContext(t)
	ctx = types.WithIMOriginals(ctx, "release")
	model := &mockChat{responses: []mockResponse{{chunks: []types.StreamResponse{{Content: "ok", Done: true}}}}}
	e := newTestEngine(t, model, withMaxContextTokens(64000))
	e.toolRegistry = agenttools.NewToolRegistry()
	reader := agenttools.NewReadFileTool(nil)
	e.toolRegistry.RegisterTool(reader)
	e.toolRegistry.RegisterTool(newCountingTool(agenttools.ToolSearchKnowledge))
	allowed := true
	e.EnableResultPages(ctx, "s", "msg", func(_ context.Context, refs []agenttools.ResultPageProof) bool {
		return allowed && len(refs) == 1 && refs[0].ContentRevision == 7
	})
	call := types.ToolCall{ID: "a", Name: agenttools.ToolSearchKnowledge, Result: pageTestSource(strings.Repeat("PRIVATE", 3000))}
	msgs := e.appendToolResults(nil, types.AgentStep{ToolCalls: []types.ToolCall{call}})
	key := msgs[1].ResultHandle
	require.NotEmpty(t, key)
	page, err := reader.Execute(agenttools.WithToolExecContext(ctx, meta), json.RawMessage(fmt.Sprintf(`{"path":%q,"line_offset":5000}`, key)))
	require.NoError(t, err)
	require.True(t, page.Success)
	msgs = e.appendToolResults(msgs, types.AgentStep{ToolCalls: []types.ToolCall{{Name: agenttools.ToolReadFile, ID: "b", Args: map[string]any{"path": key}, Result: page}}})
	e.resultPages.items[key].expires = time.Now().Add(-time.Second)
	require.ErrorIs(t, e.checkPagedEvidence(ctx), errExpiredPage)
	require.Zero(t, e.resultPages.used)
	allowed = false
	require.ErrorIs(t, e.refreshExpiredPages(ctx, msgs), errExpiredPage)
	allowed = true
	require.ErrorIs(t, e.refreshExpiredPages(types.WithIMOriginals(ctx, "other"), msgs), errExpiredPage)
	e.prepareRoundContext(ctx, &msgs, len(msgs), 2, "")
	require.NoError(t, e.contextFailure)
	for _, i := range []int{1, 3} {
		require.Contains(t, msgs[i].Content, "expired")
		require.NotContains(t, msgs[i].Content, "PRIVATE")
		require.Equal(t, msgs[i-1].ToolCalls[0].ID, msgs[i].ToolCallID)
	}
	_, _, err = e.startModelStream(ctx, msgs, nil)
	require.NoError(t, err)
	require.Equal(t, 1, model.callCount)
	lost, err := reader.Execute(agenttools.WithToolExecContext(ctx, meta), json.RawMessage(fmt.Sprintf(`{"path":%q}`, key)))
	require.NoError(t, err)
	require.False(t, lost.Success)
	allowed = false
	require.ErrorIs(t, e.checkPagedEvidence(ctx), errExpiredPage)
}

func TestResultQuotaNeverRetainsLiveFieldsInHistory(t *testing.T) {
	ctx, _ := pageTestContext(t)
	e := newTestEngine(t, &mockChat{})
	e.toolRegistry = agenttools.NewToolRegistry()
	e.toolRegistry.RegisterTool(agenttools.NewReadFileTool(nil))
	e.toolRegistry.RegisterTool(newCountingTool(agenttools.ToolSearchKnowledge))
	e.EnableResultPages(ctx, "s", "msg", func(_ context.Context, _ []agenttools.ResultPageProof) bool { return true })
	var steps []types.AgentStep
	for i := range resultStoreEntries + 4 {
		body := strings.Repeat("PRIVATE", 3000)
		live := pageTestSource(body)
		live.ResultPage = "TEMPORARY"
		step := types.AgentStep{ToolCalls: []types.ToolCall{{Name: agenttools.ToolSearchKnowledge, ID: fmt.Sprint(i), Result: live}}}
		messages := e.appendToolResults(nil, step)
		if i >= resultStoreEntries {
			require.NotContains(t, messages[1].Content, "PRIVATE")
			require.NotContains(t, messages[1].Content, "result://")
		}
		steps = append(steps, historyStep(step))
		require.NotNil(t, live.ResultSources)
		require.Equal(t, "TEMPORARY", live.ResultPage)
	}
	require.Len(t, e.resultPages.items, resultStoreEntries)
	require.LessOrEqual(t, e.resultPages.used, resultStoreBytes)
	for _, item := range e.resultPages.items {
		item.expires = time.Now().Add(-time.Second)
	}
	require.ErrorIs(t, e.checkPagedEvidence(ctx), errExpiredPage)
	require.Zero(t, e.resultPages.used)
	require.Empty(t, e.resultPages.items)
	e.closeResultPages()
	for _, step := range steps {
		result := step.ToolCalls[0].Result
		require.Nil(t, result.ResultSources)
		require.Empty(t, result.ResultPage)
	}
}

type pageSearch struct{ agenttools.BaseTool }

func (p *pageSearch) Execute(_ context.Context, _ json.RawMessage) (*types.ToolResult, error) {
	return pageTestSource(strings.Repeat("甲", 12000) + "EVIDENCE_42"), nil
}

type pagingChat struct {
	mockChat
	t    *testing.T
	turn int
}

func (m *pagingChat) ChatStream(_ context.Context, msgs []chat.Message, _ *chat.ChatOptions) (<-chan types.StreamResponse, error) {
	m.turn++
	var chunk types.StreamResponse
	switch m.turn {
	case 1:
		chunk = toolCallChunk("tool_calls", "{}")
		chunk.ToolCalls[0].Function.Name = agenttools.ToolSearchKnowledge
	case 2:
		last := msgs[len(msgs)-1]
		require.Equal(m.t, "tool", last.Role)
		require.Equal(m.t, msgs[len(msgs)-2].ToolCalls[0].ID, last.ToolCallID)
		require.NotContains(m.t, last.Content, "EVIDENCE_42")
		key := regexp.MustCompile("result://[a-z0-9-]+").FindString(last.Content)
		require.NotEmpty(m.t, key)
		chunk = toolCallChunk("tool_calls", fmt.Sprintf(`{"path":%q,"line_offset":12000}`, key))
		chunk.ToolCalls[0].ID = "read-slice"
		chunk.ToolCalls[0].Function.Name = agenttools.ToolReadFile
	default:
		last := msgs[len(msgs)-1]
		require.Equal(m.t, "read-slice", last.ToolCallID)
		require.Contains(m.t, last.Content, "EVIDENCE_42")
		chunk = types.StreamResponse{ResponseType: types.ResponseTypeAnswer, Content: "done", Done: true, FinishReason: "stop"}
	}
	ch := make(chan types.StreamResponse, 1)
	ch <- chunk
	close(ch)
	return ch, nil
}

func TestIMTurnFetchesLargeResultThroughToolLoop(t *testing.T) {
	ctx, _ := pageTestContext(t)
	model := &pagingChat{t: t}
	e := newTestEngine(t, model, withMaxContextTokens(64000), withMaxCompletionTokens(2048))
	e.toolRegistry = agenttools.NewToolRegistry()
	e.toolRegistry.RegisterTool(&pageSearch{BaseTool: agenttools.NewBaseTool(agenttools.ToolSearchKnowledge, "search", json.RawMessage(`{"type":"object"}`))})
	e.toolRegistry.RegisterTool(agenttools.NewReadFileTool(nil))
	e.EnableResultPages(ctx, "s", "msg", func(context.Context, []agenttools.ResultPageProof) bool { return true })
	state, err := e.Execute(ctx, "s", "msg", "查阅资料", nil)
	require.NoError(t, err)
	require.Equal(t, 3, model.turn)
	require.True(t, state.IsComplete)
	for _, step := range state.RoundSteps {
		for _, call := range step.ToolCalls {
			if call.Result != nil {
				require.Nil(t, call.Result.ResultSources)
				require.Empty(t, call.Result.ResultPage)
			}
		}
	}
	require.Zero(t, e.resultPages.used)
	require.Empty(t, e.resultPages.items)
}
