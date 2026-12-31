package im

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Tencent/WeKnora/internal/agent"
	agenttools "github.com/Tencent/WeKnora/internal/agent/tools"
	"github.com/Tencent/WeKnora/internal/answerevidence"
	appservice "github.com/Tencent/WeKnora/internal/application/service"
	"github.com/Tencent/WeKnora/internal/event"
	"github.com/Tencent/WeKnora/internal/models/chat"
	"github.com/Tencent/WeKnora/internal/sandbox"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

func TestIMStability(t *testing.T) {
	t.Run("text without attachments", func(t *testing.T) {
		f := newBridgeFixture(t)
		msg := f.input(t, "owner", "group", "请解释这个概念")
		f.sessions.run = func(ctx context.Context, req *types.QARequest, bus *event.EventBus) error {
			if len(req.Attachments) != 0 || len(req.ImageURLs) != 0 {
				return errors.New("unexpected attachment staging")
			}
			return bus.Emit(ctx, event.Event{Type: event.EventAgentComplete, Data: event.AgentCompleteData{FinalAnswer: "文字答复"}})
		}
		f.send(t, msg)
		require.Len(t, f.service.qaQueue.queue, 1)
		req := f.service.qaQueue.dequeue()
		f.service.executeQARequest(req)
		require.Contains(t, f.reply(t, msg), "文字答复")
		require.Empty(t, FailureCodeFromContext(req.ctx))

		// Even with shell authority, finalizing an unbound project must not
		// probe its output directory (which would start the container).
		ctx, project, turn, assistant, _ := workspaceDeliveryFor(t, msg.Content)
		grant, ok := types.IMSandboxGrantFromContext(ctx)
		require.True(t, ok)
		grant.AllowShell = true
		collector := &selectedOutputCollector{versionedOutputCollector: project.service.artifactCollector.(*versionedOutputCollector)}
		project.service.artifactCollector = collector
		turn.finishChanged, turn.finishReceipt = false, nil
		_, answer, err := project.service.finishIMProjectTurn(types.WithIMSandboxGrant(ctx, grant), turn, assistant, "文字答复")
		require.NoError(t, err)
		require.Equal(t, "文字答复", answer)
		require.Zero(t, collector.stageCalls)
	})

	t.Run("live scope", func(t *testing.T) {
		f := newResendFixture(t)
		req := f.admit(t, "owner", "group", "query", "")
		check := func() error {
			_, err := req.octoBinding.recheck(req.ctx)
			return err
		}
		require.NoError(t, check())
		f.adapter.setKnowledgeBaseIDs([]string{"kb", "extra"})
		cfg := &f.service.agentService.(*stubIMAgentService).agent.Config
		cfg.SystemPrompt, cfg.Temperature = "updated", 0.3
		require.NoError(t, check())
		require.Equal(t, []string{"kb"}, req.octoBinding.admittedScope.KnowledgeBaseIDs)
		f.adapter.setKnowledgeBaseIDs([]string{"extra"})
		require.ErrorIs(t, check(), ErrScopeDenied)
		f.adapter.setKnowledgeBaseIDs([]string{"kb"})
		require.NoError(t, check())
		require.NoError(t, f.service.db.Exec("UPDATE im_channels SET enabled = ? WHERE id = ?", false, req.channel.ID).Error)
		require.ErrorIs(t, check(), ErrScopeDenied)
	})

	t.Run("sanitized failures", func(t *testing.T) {
		replies := make(map[string]string)
		for _, tc := range []struct {
			err  error
			code string
		}{
			{ErrScopeDenied, "scope_revoked"},
			{event.ErrCompletionEvidence, "scope_revoked"},
			{errors.Join(appservice.ErrWorkspaceUnavailable, appservice.ErrWorkspaceSourceProvenance), "scope_revoked"},
			{context.DeadlineExceeded, "llm_timeout"},
			{context.Canceled, "task_cancelled"},
			{sandbox.ErrIMDiskLimitUnavailable, "sandbox_unavailable"},
			{errors.New("octo sandbox: Skill authorization changed"), "sandbox_unavailable"},
			{errors.New("im artifact listing failed"), "sandbox_unavailable"},
			{errors.Join(appservice.ErrWorkspaceUnavailable, context.Canceled), "task_cancelled"},
			{errors.Join(appservice.ErrWorkspaceUnavailable, context.DeadlineExceeded), "llm_timeout"},
			{appservice.ErrWorkspaceConflict, "sandbox_unavailable"},
			{types.ErrIMWorkspaceContainerLost, "sandbox_container_lost"},
			{types.ErrIMWorkspaceLeaseLost, "workspace_lease_lost"},
			{errors.Join(types.ErrIMSandboxDenied, appservice.ErrWorkspaceUnavailable, types.ErrIMWorkspaceContainerLost), "sandbox_container_lost"},
			{errors.Join(appservice.ErrWorkspaceConflict, appservice.ErrWorkspaceUnavailable, types.ErrIMWorkspaceLeaseLost), "workspace_lease_lost"},
			{errors.Join(ErrScopeDenied, types.ErrIMWorkspaceContainerLost), "scope_revoked"},
			{errors.Join(event.ErrCompletionEvidence, types.ErrIMWorkspaceLeaseLost), "scope_revoked"},
			{errors.Join(appservice.ErrWorkspaceSourceProvenance, types.ErrIMWorkspaceContainerLost), "scope_revoked"},
			{errors.Join(context.Canceled, types.ErrIMWorkspaceLeaseLost), "task_cancelled"},
			{errors.Join(context.DeadlineExceeded, types.ErrIMWorkspaceContainerLost), "llm_timeout"},
			{appservice.ErrWorkspaceManifest, "sandbox_unavailable"},
			{sandbox.ErrIMProjectInvalid, "sandbox_unavailable"},
			{sandbox.ErrIMProjectCapacity, "workspace_quota"},
			{types.NewStorageQuotaExceededError(), "workspace_quota"},
			{errors.New("attachment exceeds the 20 MiB limit"), "attachment_limit"},
			{errors.New("IM attachment limit exceeded"), "attachment_limit"},
			{errors.New("upstream HTTP 502"), "provider_error"},
			{errors.New("HTTP 429"), "provider_error"},
			{errors.New("status code: 503"), "provider_error"},
			{errors.New("provider 504"), "provider_error"},
			{types.ErrAgentNoProgress, "no_progress"},
		} {
			err := fmt.Errorf("private-marker SQL: %w", tc.err)
			code, reply := ClassifyIMFailure(err)
			require.Equal(t, tc.code, code)
			require.NotContains(t, reply, "private-marker")
			require.NotEqual(t, imErrorFallback, reply)
			if previous := replies[reply]; previous != "" {
				require.Equal(t, previous, code)
			}
			replies[reply] = code
			s, _, _, _ := newFullOutputHarness("")
			ctx := WithIMFailure(t.Context(), nil)
			msg := &types.Message{AgentSteps: types.AgentSteps{{Thought: "step"}}}
			require.Error(t, s.failIMReply(withIMTurnState(ctx, nil), msg, err))
			require.Equal(t, code, FailureCodeFromContext(ctx))
			require.Equal(t, reply, msg.Content)
			if code == "scope_revoked" {
				require.Empty(t, msg.AgentSteps)
			} else {
				require.Len(t, msg.AgentSteps, 1)
			}
		}
		require.Len(t, replies, 10)
		provenanceCtx := WithIMFailure(t.Context(), errors.New("im artifact listing failed"))
		require.Equal(t, FailureCodeSandboxUnavailable, FailureCodeFromContext(provenanceCtx))
		recordIMFailure(provenanceCtx, appservice.ErrWorkspaceSourceProvenance)
		require.Equal(t, FailureCodeScopeRevoked, FailureCodeFromContext(provenanceCtx))
		code, reply := ClassifyIMFailure(errors.New("unexpected request id 50291 private-marker"))
		require.Empty(t, code)
		require.Equal(t, imErrorFallback, reply)
	})

	t.Run("tool stages and failure history", func(t *testing.T) {
		bus := event.NewEventBus()
		var stages stageRecorder
		watchToolProgress(bus, &stages, true)
		for _, tool := range []string{"write_sandbox_file", "edit_sandbox_file", "deliver_artifact"} {
			require.NoError(t, bus.Emit(t.Context(), event.Event{Type: event.EventAgentToolCall, Data: event.AgentToolCallData{ToolCallID: tool, ToolName: tool}}))
		}
		require.Equal(t, stageRecorder{"workspace_edit", "workspace_edit", "save"}, stages)
		for _, cause := range []error{context.Canceled, errors.New("upstream HTTP 502")} {
			s, _, _, _ := newFullOutputHarness("")
			s.sessionService = &exitSessionService{run: func(ctx context.Context, bus *event.EventBus) error {
				for _, evt := range []event.Event{
					{Type: event.EventAgentFinalAnswer, Data: event.AgentFinalAnswerData{Content: "我先查看资料。"}},
					{Type: event.EventAgentToolCall, Data: event.AgentToolCallData{ToolName: "edit_sandbox_file", ToolCallID: "edit"}},
					{Type: event.EventAgentComplete, Data: event.AgentCompleteData{Failed: true, AgentSteps: []types.AgentStep{{Thought: "step"}}}},
				} {
					if err := bus.Emit(ctx, evt); err != nil {
						return err
					}
				}
				return cause
			}}
			a := &types.CustomAgent{Config: types.CustomAgentConfig{AgentMode: types.AgentModeSmartReasoning}}
			_, err := s.runQA(t.Context(), &types.Session{ID: "s"}, "编辑文档", a, nil, nil, nil, "u", nil)
			require.ErrorIs(t, err, cause)
			stored := s.messageService.(*fullOutputMessageService).latestUpdate()
			require.Equal(t, imQAFailureReply(cause), stored.Content)
			require.Len(t, stored.AgentSteps, 1)
		}
	})

	t.Run("business versions", func(t *testing.T) {
		const answer = "已按要求补充说明。"
		for _, query := range []string{"润色 v0.1 草稿", "把文档改成 v0.2 版本", "魔方2.0中都哪些平台有IP属地这个标签？"} {
			require.Equal(t, answerevidence.IntentNone, answerevidence.Classify(query))
			ctx := answerevidence.WithContract(t.Context(), query)
			s, _, _, _ := newFullOutputHarness(answer)
			got, err := s.runQA(ctx, &types.Session{ID: "s"}, query, nil, nil, nil, nil, "u", nil)
			require.NoError(t, err)
			require.Equal(t, answer, got)
		}
	})

	t.Run("long paginated turn", func(t *testing.T) {
		synctest.Test(t, testIMLongPaginatedTurn)
	})
}

const stabilityPages = 18

type stabilitySearch struct{ agenttools.BaseTool }

func (*stabilitySearch) Execute(_ context.Context, args json.RawMessage) (*types.ToolResult, error) {
	body := string(args) + strings.Repeat("sample data ", 700) + "page-end"
	return &types.ToolResult{Success: true, Output: body, ResultSources: types.References{{
		ID: string(args), KnowledgeID: "doc", KnowledgeBaseID: "kb", Content: body, ContentRevision: 1,
	}}}, nil
}

// Exercise the real turn cache, prompt assembly and read_file tool offline.
type stabilityModel struct {
	previews  []string
	firstPath string
}

func (*stabilityModel) Chat(context.Context, []chat.Message, *chat.ChatOptions) (*types.ChatResponse, error) {
	return nil, errors.New("unexpected non-streaming call")
}

func (*stabilityModel) GetModelName() string { return "fixture" }
func (*stabilityModel) GetModelID() string   { return "fixture" }

func (m *stabilityModel) ChatStream(_ context.Context, msgs []chat.Message, _ *chat.ChatOptions) (<-chan types.StreamResponse, error) {
	var tools []chat.Message
	for _, msg := range msgs {
		if msg.Role == "tool" {
			tools = append(tools, msg)
		}
	}
	for i, preview := range m.previews {
		if i >= len(tools) || tools[i].Content != preview {
			return nil, fmt.Errorf("tool preview %d changed", i)
		}
	}
	n := len(tools)
	if n > 0 && n <= stabilityPages {
		last := tools[n-1]
		if !strings.HasPrefix(last.ResultHandle, "result://") || !strings.Contains(last.Content, last.ResultHandle) {
			return nil, fmt.Errorf("missing page handle %d", n)
		}
		if n == 1 {
			m.firstPath = last.ResultHandle
		}
		m.previews = append(m.previews, last.Content)
		// Keep each model call below the independent stream stall timeout.
		time.Sleep(40 * time.Second)
	}
	chunk := types.StreamResponse{ResponseType: types.ResponseTypeAnswer, Done: true, FinishReason: "tool_calls"}
	call := types.LLMToolCall{ID: fmt.Sprintf("call-%d", n), Type: "function"}
	switch {
	case n < stabilityPages:
		call.Function = types.FunctionCall{Name: agenttools.ToolSearchKnowledge, Arguments: fmt.Sprintf(`{"query":"page-%d"}`, n)}
	case n == stabilityPages:
		call.Function = types.FunctionCall{Name: agenttools.ToolReadFile, Arguments: fmt.Sprintf(`{"path":%q,"line_offset":8200}`, m.firstPath)}
	default:
		if !strings.Contains(tools[n-1].Content, "page-end") {
			return nil, errors.New("first page expired")
		}
		chunk.FinishReason, chunk.Content = "stop", "已核对首条资料。"
	}
	if chunk.FinishReason == "tool_calls" {
		chunk.ToolCalls = []types.LLMToolCall{call}
	}
	out := make(chan types.StreamResponse, 1)
	out <- chunk
	close(out)
	return out, nil
}

func testIMLongPaginatedTurn(t *testing.T) {
	ctx := context.WithValue(t.Context(), types.TenantIDContextKey, uint64(7))
	ctx = types.WithPrincipal(ctx, types.Principal{Type: types.PrincipalIMUser, ID: "synthetic"})
	ctx = types.WithPrincipalAuthSource(types.WithIMKnowledgeScope(ctx, []string{"kb"}), types.AuthSourceIM)
	reg := agenttools.NewToolRegistry()
	reg.RegisterTool(&stabilitySearch{agenttools.NewBaseTool(agenttools.ToolSearchKnowledge, "search", json.RawMessage(`{"type":"object"}`))})
	reg.RegisterTool(agenttools.NewReadFileTool(nil))
	model := &stabilityModel{}
	engine := agent.NewAgentEngine(&types.AgentConfig{MaxIterations: 24, MaxContextTokens: 256000, MaxCompletionTokens: 2048}, model, reg, event.NewEventBus(), nil, nil, "s", "")
	require.NotNil(t, engine)
	engine.EnableResultPages(ctx, "s", "m", func(context.Context, []agenttools.ResultPageProof) bool { return true })
	started := time.Now()
	state, err := engine.Execute(ctx, "s", "m", "请核对 v0.1 的资料并更新到 v0.2", nil)
	require.NoError(t, err)
	require.Len(t, model.previews, stabilityPages)
	require.Greater(t, time.Since(started), 10*time.Minute)
	require.True(t, state.IsComplete)
	require.Equal(t, "已核对首条资料。", state.FinalAnswer)
}

func TestIMStoppedReceiptRequiresLiveAuthority(t *testing.T) {
	f := newBridgeFixture(t)
	msg, req, call, done := startBlockedOctoTask(t, f, "核对资料")
	defer func() {
		close(call.release)
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Error("worker did not stop")
		}
	}()
	ctx := context.WithoutCancel(call.ctx)
	event.DenyCompletionEvidence(ctx)
	require.Error(t, CheckIMStopReceipt(ctx), "missing durable stop")
	ref := octoTaskRefBySource(t, f, msg.MessageID)
	accepted, err := f.service.acceptOctoTaskControl(t.Context(), req.octoBinding, req.scope, DefaultOctoTeamPolicy(), octoTaskControlInput{
		RequestMessageID: "stop", TaskID: ref.TaskID, SourceKind: octoSourceExplicit, Action: octoActionStop,
	})
	require.NoError(t, err)
	require.True(t, accepted.Accepted)
	require.NoError(t, CheckIMStopReceipt(ctx))
	require.Error(t, CheckPlatformWrite(ctx))
	require.ErrorIs(t, event.CheckCompletionEvidence(ctx), event.ErrCompletionEvidence)
	f.adapter.revoked.Store(true)
	require.ErrorIs(t, CheckIMStopReceipt(ctx), ErrScopeDenied)
}

func TestIMDeniedStreamNeverFlushesDraft(t *testing.T) {
	for _, cause := range []error{ErrScopeDenied, event.ErrCompletionEvidence} {
		t.Run(cause.Error(), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s, a, _, order := newFullOutputHarness("")
				ctx := event.EnsureCompletionEvidence(t.Context())
				s.sessionService = &exitSessionService{run: func(ctx context.Context, bus *event.EventBus) error {
					if err := bus.EmitAndWait(ctx, event.Event{
						Type: event.EventAgentFinalAnswer,
						Data: event.AgentFinalAnswerData{Content: "intermediate draft"},
					}); err != nil {
						return err
					}
					time.Sleep(2 * streamFlushInterval)
					return cause
				}}
				err := s.handleMessageStream(ctx, &IncomingMessage{Content: "q"}, &types.Session{ID: "s"}, nil, nil, nil, nil, a, a, "u", nil)
				require.ErrorIs(t, err, ErrScopeDenied)
				require.Equal(t, []string{"start", "update"}, order.snapshot())
				require.ErrorIs(t, event.CheckCompletionEvidence(ctx), event.ErrCompletionEvidence)
				require.NotContains(t, s.messageService.(*fullOutputMessageService).latestUpdate().Content, "intermediate draft")
			})
		})
	}
}

func TestIMMissingCompletionPreservesCause(t *testing.T) {
	for _, tc := range []struct {
		err  error
		code string
	}{
		{context.DeadlineExceeded, "llm_timeout"},
		{errors.New("HTTP 502 private-marker"), "provider_error"},
		{sandbox.ErrIMSandboxNotFound, "sandbox_unavailable"},
	} {
		for _, mode := range []string{"stream", "full"} {
			t.Run(tc.code+"/"+mode, func(t *testing.T) {
				s, inner, _, order := newFullOutputHarness("")
				a := &failureTrackingAdapter{fullOutputAdapter: inner}
				s.sessionService = &exitSessionService{run: func(context.Context, *event.EventBus) error { return tc.err }}
				ctx, cancel := context.WithCancel(event.WithCompletionEvidence(t.Context()))
				req := &qaRequest{
					ctx: ctx, cancel: cancel, adapter: a, session: &types.Session{ID: "s"},
					msg: &IncomingMessage{Content: "q"}, channel: &IMChannel{OutputMode: mode},
					agent: &types.CustomAgent{Config: types.CustomAgentConfig{AgentMode: types.AgentModeSmartReasoning}},
				}
				s.executeQARequest(req)
				require.Equal(t, []string{"start"}, order.snapshot())
				require.ErrorIs(t, event.CheckCompletionEvidence(context.WithoutCancel(ctx)), event.ErrCompletionEvidence)
				stored := s.messageService.(*fullOutputMessageService).latestUpdate()
				require.NotNil(t, stored)
				require.False(t, stored.IsCompleted)
				require.Empty(t, stored.AgentSteps)
				require.NotContains(t, stored.Content, "private-marker")
				require.Equal(t, tc.code, a.code)
				recordIMFailure(req.ctx, ErrScopeDenied)
				require.Equal(t, FailureCodeScopeRevoked, FailureCodeFromContext(req.ctx))
			})
		}
	}
}

type teardownAdapter struct {
	*failureTrackingAdapter
	cancel context.CancelFunc
	result ProcessingResult
}

func (a *teardownAdapter) StartProcessingProgress(context.Context, *IncomingMessage) ProcessingProgress {
	return a
}
func (*teardownAdapter) Report(string) {}
func (a *teardownAdapter) Finish(result ProcessingResult) {
	a.result = result
	a.cancel()
}

func TestIMCompletedBeforeLeaseCancellation(t *testing.T) {
	s, inner, _, _ := newFullOutputHarness("answer")
	ctx, cancel := context.WithCancel(t.Context())
	a := &teardownAdapter{failureTrackingAdapter: &failureTrackingAdapter{fullOutputAdapter: inner}, cancel: cancel}
	s.executeQARequest(&qaRequest{
		ctx: ctx, cancel: cancel, adapter: a, session: &types.Session{ID: "s"},
		msg: &IncomingMessage{Content: "q"}, channel: &IMChannel{OutputMode: "full"},
	})
	require.Equal(t, ProcessingCompleted, a.result)
	require.Equal(t, "answer", a.finalContent)
	require.ErrorIs(t, ctx.Err(), context.Canceled)
	require.Empty(t, a.code)
}

type failedAttachmentAdapter struct {
	*failureTrackingAdapter
	err error
}

func (a *failedAttachmentAdapter) DownloadFile(context.Context, *IncomingMessage) (io.ReadCloser, string, error) {
	return nil, "", a.err
}

func TestIMAttachmentFailureDiagnostics(t *testing.T) {
	const unavailable = "❌ 无法读取此附件，请重试或改用文字描述。"
	const limit = "附件大小或数量超出限制，请精简附件后重试。"
	for _, tc := range []struct {
		err         error
		code, reply string
	}{
		{errors.New("HTTP 503 private-marker"), "attachment_unavailable", unavailable},
		{context.DeadlineExceeded, "attachment_unavailable", unavailable},
		{errors.New("octo attachment exceeds limit or download failed"), "attachment_unavailable", unavailable},
		{errors.New("attachment parser failed"), "attachment_unavailable", unavailable},
		{errors.New("octo attachment exceeds limit"), "attachment_limit", limit},
		{errors.New("too many Octo rich-text images"), "attachment_limit", limit},
		{errors.New("attachment exceeds the 32 MiB limit"), "attachment_limit", limit},
		{context.Canceled, "task_cancelled", imCancelledFallback},
		{ErrScopeDenied, "scope_revoked", imQAFailureReply(ErrScopeDenied)},
	} {
		s, inner, _, _ := newFullOutputHarness("")
		ctx, cancel := context.WithCancel(t.Context())
		a := &failedAttachmentAdapter{failureTrackingAdapter: &failureTrackingAdapter{fullOutputAdapter: inner}, err: tc.err}
		s.executeQARequest(&qaRequest{
			ctx: ctx, cancel: cancel, adapter: a, session: &types.Session{ID: "s"},
			msg: &IncomingMessage{MessageType: MessageTypeFile, FileKey: "file"}, channel: &IMChannel{},
		})
		require.Equal(t, tc.code, a.code, tc.err.Error())
		require.Equal(t, tc.reply, a.plainContent)
	}
}

func TestIMStreamDraftDoneBeforeProducerFailure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, a, _, order := newFullOutputHarness("")
		s.sessionService = &exitSessionService{run: func(ctx context.Context, bus *event.EventBus) error {
			if err := bus.EmitAndWait(ctx, event.Event{
				Type: event.EventAgentFinalAnswer,
				Data: event.AgentFinalAnswerData{Content: "draft", Done: true},
			}); err != nil {
				return err
			}
			time.Sleep(time.Millisecond)
			return errors.New("HTTP 429")
		}}
		ctx := WithIMFailure(event.WithCompletionEvidence(t.Context()), nil)
		err := s.handleMessageStream(ctx, &IncomingMessage{Content: "q"}, &types.Session{ID: "s"}, streamExitAgent(), nil, nil, nil, a, a, "u", nil)
		require.ErrorIs(t, err, ErrScopeDenied)
		require.Equal(t, []string{"start"}, order.snapshot())
		require.Equal(t, FailureCodeProviderError, FailureCodeFromContext(ctx))
	})
}
