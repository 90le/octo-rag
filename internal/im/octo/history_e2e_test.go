package octo

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/agent/collaboration"
	"github.com/Tencent/WeKnora/internal/event"
	"github.com/Tencent/WeKnora/internal/im"
	"github.com/Tencent/WeKnora/internal/models/chat"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

const (
	neutralQuestion = "给三个新文件起中性的名字，只列名称。"
	retryQuestion   = "请重试上一个问题"
)

// Replay persisted turns through the actual single-agent entry points. The
// model and transports stay local. No caller supplies a collaboration query.
func TestOctoHistoryTurnReplay(t *testing.T) {
	for _, tc := range []struct {
		platform string
		scoped   bool
	}{
		{"web", false}, {"octo", true}, {"wecom", false}, {"wecom", true},
	} {
		name := tc.platform
		if tc.scoped {
			name += "_scoped"
		}
		t.Run(name, func(t *testing.T) {
			model := &turnProbe{teamModel: &teamModel{}}
			b := newTeamBot(t, teamScenario{mode: "off", chatOverride: model})
			id, ask := b.historyEntry(tc.platform, tc.scoped)
			b.seedHistory(id)
			require.Equal(t, "甲、乙、丙。", ask("102", neutralQuestion))
			model.check(t, neutralQuestion, tc.scoped)

			// The latest failed turn is still present; only an explicit
			// request to resume it may bring its attachment back into view.
			b.seedTurn(id, "resume", "RETRY_THIS", types.IMErrorFallback, "retry.md", nil, time.Now().UTC())
			require.Equal(t, "已接续上一轮。", ask("103", retryQuestion))
			model.check(t, retryQuestion, tc.scoped)
			var count int64
			oldTurns := []string{"failed", "cancelled", "empty", "resume"}
			require.NoError(t, b.adapter.db.Model(&types.Message{}).
				Where("session_id = ? AND request_id IN ?", id, oldTurns).Count(&count).Error)
			require.Equal(t, int64(8), count, "failed turns must remain in the user's history")
		})
	}
}

func (b *teamBot) seedHistory(id string) {
	stamp := time.Now().UTC().Add(-time.Minute)
	checkpoint := &types.ContextCheckpoint{Summary: "HISTORY_SUMMARY\n\n" + types.IMCancelledFallback}
	b.seedTurn(id, "summary", "BEFORE_SUMMARY", "早期答复", "", checkpoint, stamp)
	b.seedTurn(id, "normal", "上次样本", "RECORDED_FACT", "notes.md", nil, stamp.Add(time.Second))
	b.seedTurn(id, "failed", "OLD_FAILURE", types.IMErrorFallback, "", nil, stamp.Add(2*time.Second))
	b.seedTurn(id, "cancelled", "OLD_CANCELLATION", types.IMCancelledFallback, "", nil, stamp.Add(3*time.Second))
	b.seedTurn(id, "empty", "OLD_EMPTY", types.IMNoAnswerFallback, "", nil, stamp.Add(4*time.Second))
}

func (b *teamBot) seedTurn(id, req, question, answer, file string, checkpoint *types.ContextCheckpoint, stamp time.Time) {
	b.t.Helper()
	user := &types.Message{SessionID: id, RequestID: req, Role: "user", Content: question, IsCompleted: true, CreatedAt: stamp}
	if file != "" {
		user.Attachments = types.MessageAttachments{{
			ID: "doc-" + req, FileName: file,
			ContentMode: types.AttachmentContentModeFull, Content: strings.Repeat("STALE_BODY", 8000),
		}}
	}
	require.NoError(b.t, b.adapter.db.Create(user).Error)
	assistant := &types.Message{
		SessionID: id, RequestID: req, Role: "assistant", Content: answer, IsCompleted: true,
		ContextCheckpoint: checkpoint, CreatedAt: stamp.Add(time.Millisecond),
	}
	// seedTurn writes rows directly, bypassing the completion persistence path.
	// Seal every assistant row as source-free so the history tests exercise
	// turn policy rather than failing at proof admission. Fallback rows are
	// still filtered by the same history policy as before.
	assistant.ExecutionContext.ResultSourceProof = collaboration.SealStoredResultSourceProof(
		&types.ResultSourceProof{
			Version: types.ResultSourceProofVersion, Complete: true,
			Authority: types.SourceProofAuthorityRuntime,
		},
		assistant.Content,
	)
	require.NoError(b.t, b.adapter.db.Create(assistant).Error)
}

// A native receipt is visible before the worker releases the session lock.
// A sequential history replay must wait for both events.
type historyTurnAdapter struct {
	*Adapter
	done *sync.Map
}

func (a *historyTurnAdapter) ExecutionFinished(ctx context.Context, msg *im.IncomingMessage) {
	a.Adapter.ExecutionFinished(ctx, msg)
	a.done.Store(msg.MessageID, true)
}

func (b *teamBot) historyEntry(platform string, scoped bool) (string, func(string, string) string) {
	t := b.t
	if platform == "web" {
		sess := &types.Session{TenantID: 1, UserID: "owner"}
		require.NoError(t, b.adapter.db.Create(sess).Error)
		ctx := context.WithValue(b.ctx, types.TenantIDContextKey, uint64(1))
		ctx = types.WithCaller(ctx, types.Caller{TenantID: 1, UserID: "owner", Role: types.TenantRoleAdmin})
		ctx = types.WithPrincipal(ctx, types.Principal{Type: types.PrincipalWebUser, ID: "owner"})
		return sess.ID, func(id, text string) string {
			bus := event.NewEventBus()
			var answer string
			bus.On(event.EventAgentComplete, func(_ context.Context, evt event.Event) error {
				answer = evt.Data.(event.AgentCompleteData).FinalAnswer
				return nil
			})
			agent := &types.CustomAgent{ID: "agent", TenantID: 1, Config: types.CustomAgentConfig{
				AgentMode: types.AgentModeSmartReasoning, ModelID: "local-model", AllowedTools: []string{"thinking"},
				KBSelectionMode: "none", MultiTurnEnabled: true, MaxIterations: 4,
				Collaboration: &types.CollaborationConfig{Mode: types.CollaborationModeOff},
			}}
			require.NoError(t, b.sessions.AgentQA(ctx, &types.QARequest{
				Session: sess, CustomAgent: agent,
				AssistantMessageID: id, TurnLeaseHeld: true, Query: text,
			}, bus))
			return answer
		}
	}
	ask := func(id, text string) string {
		b.input(id, "user", text, true)
		b.await("native answer and turn release", func() bool {
			_, done := b.finished.Load("octo:bot:" + id)
			return done && b.inputState(id) == "delivered"
		})
		for _, frame := range b.platform.snapshot() {
			if frame.Payload.Type == 1 && frame.Payload.Reply.ID == id {
				return strings.TrimPrefix(frame.Payload.Content, "@user ")
			}
		}
		t.Fatal("no answer quoting the current question")
		return ""
	}
	if platform == "wecom" {
		ask = b.wecomHistoryEntry(scoped)
	}
	require.Equal(t, "已就绪。", ask("101", "你好"))
	var mapping im.ChannelSession
	require.NoError(t, b.adapter.db.Where("platform = ?", platform).First(&mapping).Error)
	return mapping.SessionID, ask
}

type historyAdapter struct {
	im.Adapter
	replies chan string
}

func (*historyAdapter) Platform() im.Platform { return im.PlatformWeCom }
func (a *historyAdapter) SendReply(_ context.Context, _ *im.IncomingMessage, reply *im.ReplyMessage) error {
	if reply.IsFinal {
		a.replies <- reply.Content
	}
	return nil
}

type scopedHistoryAdapter struct{ *historyAdapter }

func (*scopedHistoryAdapter) AuthorizeExecution(context.Context, *im.IMChannel, *im.IncomingMessage) (*im.ExecutionScope, error) {
	return &im.ExecutionScope{KnowledgeBaseIDs: []string{"kb"}, Revision: "revision"}, nil
}

func (b *teamBot) wecomHistoryEntry(scoped bool) func(string, string) string {
	a := &historyAdapter{replies: make(chan string, 4)}
	b.bridge.RegisterAdapterFactory("wecom", func(context.Context, *im.IMChannel, func(context.Context, *im.IncomingMessage) error) (im.Adapter, context.CancelFunc, error) {
		if scoped {
			return &scopedHistoryAdapter{a}, nil, nil
		}
		return a, nil, nil
	})
	ch := &im.IMChannel{ID: "wecom-channel", TenantID: 1, AgentID: "agent", Platform: "wecom", Enabled: true, Mode: "websocket", SessionMode: "user", Credentials: im.Credentials("{}")}
	require.NoError(b.t, b.adapter.db.Create(ch).Error)
	require.NoError(b.t, b.bridge.StartChannel(ch))
	return func(id, text string) string {
		require.NoError(b.t, b.bridge.HandleMessage(b.ctx, &im.IncomingMessage{
			Platform: im.PlatformWeCom, UserID: "user",
			ChatType: im.ChatTypeDirect, MessageID: id, Content: text, MessageType: im.MessageTypeText,
		}, ch.ID))
		select {
		case reply := <-a.replies:
			return reply
		case <-b.ctx.Done():
			b.t.Fatal(b.ctx.Err())
			return ""
		}
	}
}

type turnProbe struct {
	*teamModel
	lock  sync.Mutex
	calls []turnObservation
}

type turnObservation struct {
	query, lastUser, body, toolResult, toolOutput string
	scoped, offered                               bool
}

func (m *turnProbe) ChatStream(ctx context.Context, messages []chat.Message, opts *chat.ChatOptions) (<-chan types.StreamResponse, error) {
	obs := turnObservation{query: types.CollaborationQueryFromContext(ctx), scoped: types.HasIMKnowledgeScope(ctx)}
	var body strings.Builder
	for _, msg := range messages {
		body.WriteString(msg.Content)
		if msg.Role == "user" {
			obs.lastUser = msg.Content
		}
		if msg.Role == "tool" {
			obs.toolResult = msg.ToolCallID
			obs.toolOutput = msg.Content
		}
	}
	obs.body = body.String()
	for _, tool := range opts.Tools {
		if tool.Function.Name == "thinking" {
			obs.offered = true
		}
	}
	answer := "已就绪。"
	if strings.Contains(obs.lastUser, neutralQuestion) {
		answer = "甲、乙、丙。"
	}
	if strings.Contains(obs.lastUser, retryQuestion) {
		answer = "已接续上一轮。"
	}
	m.lock.Lock()
	first := len(m.calls) == 0
	if answer != "已就绪。" {
		m.calls = append(m.calls, obs)
	}
	m.lock.Unlock()
	out := types.StreamResponse{ResponseType: types.ResponseTypeAnswer, Content: answer, Done: true, FinishReason: "stop"}
	if first && answer != "已就绪。" {
		out.Content = ""
		out.FinishReason = "tool_calls"
		out.ToolCalls = []types.LLMToolCall{{ID: "probe", Type: "function", Function: types.FunctionCall{
			Name: "thinking", Arguments: `{"thought":"核对本轮任务","next_thought_needed":false,"thought_number":1,"total_thoughts":1}`,
		}}}
	}
	ch := make(chan types.StreamResponse, 1)
	ch <- out
	close(ch)
	return ch, nil
}

func (m *turnProbe) check(t *testing.T, question string, scoped bool) {
	t.Helper()
	m.lock.Lock()
	defer m.lock.Unlock()
	require.Len(t, m.calls, 2)
	require.True(t, m.calls[0].offered)
	require.Equal(t, "probe", m.calls[1].toolResult, "the first tool must complete before the final answer")
	require.Contains(t, m.calls[1].toolOutput, "Thought process recorded")
	for _, obs := range m.calls {
		require.Equal(t, question, obs.query)
		require.Equal(t, scoped, obs.scoped)
		require.Contains(t, obs.lastUser, question)
		for _, present := range []string{"Past conversation only", "HISTORY_SUMMARY", "RECORDED_FACT", "notes.md"} {
			require.True(t, strings.Contains(obs.body, present), "missing %q", present)
		}
		for _, absent := range []string{"BEFORE_SUMMARY", "OLD_FAILURE", "OLD_CANCELLATION", "OLD_EMPTY", "STALE_BODY", types.IMCancelledFallback, types.IMNoAnswerFallback, types.IMErrorFallback} {
			require.False(t, strings.Contains(obs.body, absent), "unexpected %q", absent)
		}
		for _, marker := range []string{"RETRY_THIS", "retry.md", types.AttachmentPath("doc-resume")} {
			require.Equal(t, question == retryQuestion, strings.Contains(obs.body, marker), "retry marker %q", marker)
		}
	}
	m.calls = nil
}
