package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"testing"
	"testing/synctest"
	"time"
	"unicode/utf8"

	"github.com/stretchr/testify/require"

	"github.com/Tencent/WeKnora/internal/agent/collaboration"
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
	base, meta := pageTestContext(t)
	ctx := types.WithIMOriginals(base, "release")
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
	wrong = *meta
	wrong.UserID = "other"
	require.False(t, read(ctx, &wrong).Success)
	require.False(t, read(base, meta).Success)
	require.False(t, read(types.WithIMOriginals(ctx, "other"), meta).Success)
	allowed = false
	require.False(t, read(ctx, meta).Success)
	allowed = true
	e.SetContextGuard(func(context.Context) error { return types.ErrIMSandboxDenied })
	require.False(t, read(ctx, meta).Success)
	_, _, err = e.startModelStream(ctx, history, nil)
	require.ErrorIs(t, err, types.ErrIMSandboxDenied)
	e.SetContextGuard(nil)
	obj := e.resultPages.items[key]
	obj.body += "corrupt"
	require.False(t, read(ctx, meta).Success)
	obj.body = body
	require.True(t, read(ctx, meta).Success)
	e.toolRegistry = agenttools.NewToolRegistry()
	e.toolRegistry.RegisterTool(reader)
	require.False(t, read(ctx, meta).Success)
}

func newPageTestEngine(ctx context.Context, t *testing.T, model chat.Chat) (*AgentEngine, *agenttools.ReadFileTool) {
	t.Helper()
	e := newTestEngine(t, model, withMaxContextTokens(64000), withMaxCompletionTokens(2048))
	e.toolRegistry = agenttools.NewToolRegistry()
	reader := agenttools.NewReadFileTool(nil)
	e.toolRegistry.RegisterTool(reader)
	e.toolRegistry.RegisterTool(newCountingTool(agenttools.ToolSearchKnowledge))
	e.EnableResultPages(ctx, "s", "msg", func(context.Context, []agenttools.ResultPageProof) bool { return true })
	return e, reader
}

func readPageForTest(ctx context.Context, t *testing.T, reader *agenttools.ReadFileTool, key string) *types.ToolResult {
	t.Helper()
	res, err := reader.Execute(ctx, json.RawMessage(fmt.Sprintf(`{"path":%q,"line_offset":100}`, key)))
	require.NoError(t, err)
	if !res.Success {
		require.Equal(t, "result page unavailable; run the original query again", res.Error)
		require.Empty(t, res.ResultPage)
	}
	return res
}

func TestResultPagesLongTurnKeepsPromptAndFinalSynthesis(t *testing.T) {
	model := &providerStartScript{mockChat: &mockChat{}}
	synctest.Test(t, func(t *testing.T) {
		ctx, meta := pageTestContext(t)
		ctx = agenttools.WithToolExecContext(ctx, meta)
		e, reader := newPageTestEngine(ctx, t, model)
		call := types.ToolCall{ID: "a", Name: agenttools.ToolSearchKnowledge, Result: pageTestSource(strings.Repeat("text", 5000))}
		msgs := e.appendToolResults(emptyMessages(), types.AgentStep{ToolCalls: []types.ToolCall{call}})
		key := msgs[len(msgs)-1].ResultHandle
		require.NotEmpty(t, key)
		page := readPageForTest(ctx, t, reader, key)
		require.True(t, page.Success)
		msgs = e.appendToolResults(msgs, types.AgentStep{ToolCalls: []types.ToolCall{{
			Name: agenttools.ToolReadFile, ID: "b", Args: map[string]any{"path": key}, Result: page,
		}}})
		before := append([]chat.Message(nil), msgs...)
		time.Sleep(11 * time.Minute)
		e.prepareRoundContext(ctx, &msgs, len(msgs), 2, "")
		require.NoError(t, e.contextFailure)
		require.Equal(t, before, msgs)
		require.True(t, readPageForTest(ctx, t, reader, key).Success)
		for range resultStoreEntries {
			require.NotEmpty(t, e.resultPages.store(agenttools.ToolSearchKnowledge, "other", pageTestSource("other").ResultSources))
		}
		require.False(t, readPageForTest(ctx, t, reader, key).Success)
		time.Sleep(12 * time.Minute)
		e.prepareRoundContext(ctx, &msgs, len(msgs), 3, "")
		require.Equal(t, before, msgs)
		_, _, err := e.startModelStream(ctx, msgs, nil)
		require.NoError(t, err)
		summary, err := e.summaryModel().ChatStream(ctx, msgs, nil)
		require.NoError(t, err)
		for chunk := range summary {
			_ = chunk
		}
		state := &types.AgentState{}
		require.NoError(t, e.streamFinalAnswerToEventBus(ctx, "q", state, "s", msgs))
		require.Equal(t, "recovered", state.FinalAnswer)
		require.Len(t, model.starts, 3)
		require.Equal(t, before, msgs)
	})
}

func TestPagedPreviewAuthoritySurvivesEviction(t *testing.T) {
	for _, mode := range []string{"source", "originals", "tool", "tenant", "owner", "auth"} {
		t.Run(mode, func(t *testing.T) {
			ctx, _ := pageTestContext(t)
			ctx = types.WithIMOriginals(ctx, "release")
			model := &guardCountingChat{}
			e, _ := newPageTestEngine(ctx, t, model)
			e.toolRegistry.RegisterTool(newCountingTool(agenttools.ToolReadDocument))
			allowed := true
			e.resultPages.current = func(_ context.Context, refs []agenttools.ResultPageProof) bool {
				for _, ref := range refs {
					if ref.ID == "original" && !allowed {
						return false
					}
				}
				return true
			}
			first := pageTestSource(strings.Repeat("text", 3000))
			first.ResultSources[0].ID = "original"
			msgs := e.appendToolResults(nil, types.AgentStep{ToolCalls: []types.ToolCall{{
				Name: agenttools.ToolReadDocument, ID: "preview", Result: first,
			}}})
			key := msgs[1].ResultHandle
			require.NotEmpty(t, key)
			for range resultStoreEntries {
				require.NotEmpty(t, e.resultPages.store(agenttools.ToolSearchKnowledge, "other", pageTestSource("other").ResultSources))
			}
			require.NotContains(t, e.resultPages.items, key)
			_, _, err := e.startModelStream(ctx, msgs, nil)
			require.NoError(t, err)
			switch mode {
			case "source":
				allowed = false
			case "originals":
				ctx = types.WithIMOriginals(ctx, "changed")
			case "tool":
				e.toolRegistry = agenttools.NewToolRegistry()
				e.toolRegistry.RegisterTool(newCountingTool(agenttools.ToolSearchKnowledge))
			case "tenant":
				ctx = context.WithValue(ctx, types.TenantIDContextKey, uint64(8))
			case "owner":
				ctx = types.WithPrincipal(ctx, types.Principal{Type: types.PrincipalIMUser, ID: "other"})
			case "auth":
				ctx = types.WithPrincipalAuthSource(ctx, types.AuthSourceWeb)
			}
			_, _, err = e.startModelStream(ctx, msgs, nil)
			require.ErrorIs(t, err, errExpiredPage)
			_, err = e.summaryModel().ChatStream(ctx, msgs, nil)
			require.ErrorIs(t, err, errExpiredPage)
			require.True(t, e.authorityRevoked.Load())
			require.EqualValues(t, 1, model.calls.Load())
		})
	}
}

func TestResultPageProofLimitCountsDistinctSources(t *testing.T) {
	ctx, _ := pageTestContext(t)
	model := &guardCountingChat{}
	e, _ := newPageTestEngine(ctx, t, model)
	s := e.resultPages
	refs := pageTestSource("content").ResultSources
	for i := range resultProofLimit {
		refs[0].ID = fmt.Sprint(i)
		require.NotEmpty(t, s.store(agenttools.ToolSearchKnowledge, "preview", refs))
	}
	require.NotEmpty(t, s.store(agenttools.ToolSearchKnowledge, "duplicate", refs))
	require.Len(t, s.seenProofs, 8192)
	require.NoError(t, e.recheckContext(ctx))
	refs[0].ID = "overflow"
	require.Empty(t, s.store(agenttools.ToolSearchKnowledge, "preview", refs))
	_, _, err := e.startModelStream(ctx, nil, nil)
	require.ErrorIs(t, err, errExpiredPage)
	require.Zero(t, model.calls.Load())
	e.closeResultPages()
	require.Nil(t, s.seenProofs)
	require.Nil(t, s.seenTools)
}

func TestPagedPreviewRechecksNewProofDuringVerification(t *testing.T) {
	ctx, _ := pageTestContext(t)
	model := &guardCountingChat{}
	e, _ := newPageTestEngine(ctx, t, model)
	s := e.resultPages
	require.NotEmpty(t, s.store(agenttools.ToolSearchKnowledge, "first", pageTestSource("first").ResultSources))
	checks := 0
	s.current = func(_ context.Context, refs []agenttools.ResultPageProof) bool {
		checks++
		if checks == 1 {
			require.Len(t, refs, 1)
			require.NotEmpty(t, s.store(agenttools.ToolSearchKnowledge, "next", pageTestSource("next").ResultSources))
			return true
		}
		require.Len(t, refs, 2)
		return false
	}
	_, _, err := e.startModelStream(ctx, nil, nil)
	require.ErrorIs(t, err, errExpiredPage)
	require.Equal(t, 2, checks)
	require.Zero(t, model.calls.Load())
}

func TestResultPageEntryLRUAndHistory(t *testing.T) {
	ctx, meta := pageTestContext(t)
	ctx = agenttools.WithToolExecContext(ctx, meta)
	model := &guardCountingChat{}
	e, reader := newPageTestEngine(ctx, t, model)
	require.Equal(t, 64, resultStoreEntries)
	require.Equal(t, 8<<10, resultPageBytes)
	keys := make([]string, resultStoreEntries+1)
	var evicted []chat.Message
	for i := range keys {
		if i == resultStoreEntries {
			require.True(t, readPageForTest(ctx, t, reader, keys[0]).Success)
			// A denied read must not promote the next eviction candidate.
			require.False(t, readPageForTest(types.WithIMOriginals(ctx, ""), t, reader, keys[1]).Success)
		}
		live := pageTestSource(strings.Repeat("text", 3000))
		live.ResultPage = "temporary"
		step := types.AgentStep{ToolCalls: []types.ToolCall{{Name: agenttools.ToolSearchKnowledge, ID: fmt.Sprint(i), Result: live}}}
		messages := e.appendToolResults(nil, step)
		if i == 1 {
			evicted = messages
		}
		keys[i] = messages[1].ResultHandle
		require.Contains(t, messages[1].Content, "text")
		require.NotEmpty(t, keys[i])
		result := historyStep(step).ToolCalls[0].Result
		require.Nil(t, result.ResultSources)
		require.Empty(t, result.ResultPage)
		require.NotNil(t, live.ResultSources)
		require.Equal(t, "temporary", live.ResultPage)
	}
	require.Len(t, e.resultPages.items, resultStoreEntries)
	require.False(t, readPageForTest(ctx, t, reader, keys[1]).Success)
	require.True(t, readPageForTest(ctx, t, reader, keys[0]).Success)
	require.True(t, readPageForTest(ctx, t, reader, keys[resultStoreEntries]).Success)
	before := append([]chat.Message(nil), evicted...)
	e.prepareRoundContext(ctx, &evicted, len(evicted), 2, "")
	require.Equal(t, before, evicted)
	_, _, err := e.startModelStream(ctx, evicted, nil)
	require.NoError(t, err)
	e.closeResultPages()
	require.Zero(t, e.resultPages.used)
	require.Nil(t, e.resultPages.items)
	require.False(t, readPageForTest(ctx, t, reader, keys[0]).Success)
	require.Empty(t, e.resultPages.store(agenttools.ToolSearchKnowledge, "text", pageTestSource("text").ResultSources))
	_, _, err = e.startModelStream(ctx, evicted, nil)
	require.ErrorIs(t, err, errExpiredPage, "a closed turn cannot reauthorize its prior preview")
}

func TestResultPageUnavailableWhenRemovedDuringVerification(t *testing.T) {
	for _, mode := range []string{"evict", "close"} {
		t.Run(mode, func(t *testing.T) {
			ctx, meta := pageTestContext(t)
			ctx = agenttools.WithToolExecContext(ctx, meta)
			e, reader := newPageTestEngine(ctx, t, &mockChat{})
			started, resume := make(chan struct{}), make(chan struct{})
			s := e.resultPages
			s.current = func(context.Context, []agenttools.ResultPageProof) bool {
				select {
				case <-resume:
				default:
					close(started)
					<-resume
				}
				return true
			}
			source := pageTestSource("content").ResultSources
			key := s.store(agenttools.ToolSearchKnowledge, strings.Repeat("x", 200), source)
			go func() {
				<-started
				defer close(resume)
				if mode == "close" {
					e.closeResultPages()
					return
				}
				for range resultStoreEntries {
					s.store(agenttools.ToolSearchKnowledge, "other", source)
				}
			}()
			require.False(t, readPageForTest(ctx, t, reader, key).Success)
			require.NotContains(t, s.items, key)
		})
	}
}

func TestResultPageByteLRU(t *testing.T) {
	ctx, meta := pageTestContext(t)
	ctx = agenttools.WithToolExecContext(ctx, meta)
	e, reader := newPageTestEngine(ctx, t, &mockChat{})
	require.Equal(t, 16<<20, resultStoreBytes)
	s := e.resultPages
	store := func(size int) string {
		return s.store(agenttools.ToolSearchKnowledge, strings.Repeat("x", size), pageTestSource("content").ResultSources)
	}
	a, b, c := store(3<<20), store(3<<20), store(3<<20)
	require.Len(t, s.items, 3)
	require.True(t, readPageForTest(ctx, t, reader, a).Success)
	d := store(10 << 20)
	require.NotEmpty(t, d)
	require.Len(t, s.items, 2)
	require.NotContains(t, s.items, b)
	require.NotContains(t, s.items, c)
	require.Equal(t, s.items[a].bytes+s.items[d].bytes, s.used)
	require.LessOrEqual(t, s.used, resultStoreBytes)
	require.Empty(t, store(resultStoreBytes), "proof bytes must also fit")
	require.Len(t, s.items, 2)
}

func TestModelCallGuardOncePerStreamAttempt(t *testing.T) {
	t.Run("revoked before dispatch", func(t *testing.T) {
		for _, mode := range []string{"standalone", "solo", "team", "summary"} {
			t.Run(mode, func(t *testing.T) {
				ctx := t.Context()
				model := &guardCountingChat{}
				e := newTestEngine(t, model)
				r, base := engineCollaboration(t)
				root, err := r.AcquireParent(ctx, base.Scope)
				require.NoError(t, err)
				require.NoError(t, r.Configure(ctx, root.Scope, root.ParentOwner, nil))
				if mode != "standalone" {
					e.SetModelBudget(root.WebModelBudget(), mode != "team")
				}
				e.contextRewrites = 1
				rechecked := false
				e.SetContextGuard(func(context.Context) error { rechecked = true; return nil })
				checks := 0
				ctx = agenttools.WithModelCallGuard(ctx, func(call context.Context) error {
					checks++
					require.True(t, rechecked)
					if mode != "standalone" {
						g, err := r.Store.Read(call, root.Scope)
						require.NoError(t, err)
						require.Len(t, g.ModelAccount.Attempts, 1)
						require.NotEmpty(t, g.ModelAccount.Attempts[0].Ticket)
					}
					return collaboration.ErrScope
				})
				if mode == "summary" {
					_, err = e.summaryModel().ChatStream(ctx, nil, nil)
				} else {
					_, _, err = e.startModelStream(ctx, nil, nil)
				}
				require.ErrorIs(t, err, collaboration.ErrScope)
				require.Equal(t, 1, checks)
				require.Zero(t, model.calls.Load())
				require.Zero(t, e.modelCalls)
				if mode != "standalone" {
					g, err := r.Store.Read(ctx, root.Scope)
					require.NoError(t, err)
					require.Len(t, g.ModelAccount.Attempts, 1)
					require.True(t, g.ModelAccount.Attempts[0].Finished)
					require.Empty(t, g.ModelAccount.Attempts[0].Ticket)
				}
			})
		}
	})
	for _, mode := range []string{"standalone", "solo", "team retry", "business retry"} {
		t.Run(mode, func(t *testing.T) {
			model := &providerStartScript{mockChat: &mockChat{}}
			e := newTestEngine(t, model)
			synctest.Test(t, func(t *testing.T) {
				checks := 0
				ctx := agenttools.WithModelCallGuard(t.Context(), func(context.Context) error { checks++; return nil })
				attempts := 1
				budget := collaboration.NewModelBudget(5)
				switch mode {
				case "solo":
					budget.DeferTeamRetries()
					e.SetModelBudget(budget, true)
				case "team retry":
					e.SetModelBudget(budget, false)
					model.steps = []error{providerBusy("1")}
					attempts++
				case "business retry":
					e.SetModelBudget(budget, false)
					ctx = context.WithValue(ctx, businessRetryKey{}, true)
				}
				_, err := e.streamThinkingToEventBus(ctx, emptyMessages(), nil, 0, "s")
				require.NoError(t, err)
				require.Len(t, model.starts, attempts)
				require.Equal(t, attempts, checks)
			})
		})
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
