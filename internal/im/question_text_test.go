package im

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Tencent/WeKnora/internal/agent/tools"
	"github.com/Tencent/WeKnora/internal/octobusiness"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

func TestOctoQuestionDoesNotChangeConfirmationText(t *testing.T) {
	const command = "确认 OP-00000000-0000-0000-0000-000000000001"
	msg := &IncomingMessage{
		Platform: "octo", ChatType: ChatTypeGroup, Content: command + " @Octo 小丘",
		Extra: map[string]string{"octo_addressed": "true", OctoQuestionTextKey: command},
	}
	scope := &ExecutionScope{KnowledgeBaseIDs: []string{"kb"}}
	req := &qaRequest{msg: msg, channel: &IMChannel{Platform: "octo", Name: "Octo 小丘"}}
	ctx := wireTestOctoService(&Service{}).businessContext(context.Background(), req, scope)
	principal, ok := octobusiness.PrincipalFromContext(ctx)
	require.True(t, ok)
	require.Equal(t, command+" @Octo 小丘", principal.MessageText)
	require.Equal(t, command, imQuestionText(msg))
}

func TestOctoQuestionWithOnlyMentionAsksForTextOrKeepsFile(t *testing.T) {
	msg := &IncomingMessage{Platform: "octo", Content: "@Bot", Extra: map[string]string{
		"octo_addressed": "true", OctoQuestionTextKey: "",
	}}
	_, empty := emptyIncomingMessageReply(msg)
	require.True(t, empty)
	msg.MessageType, msg.FileName = MessageTypeImage, "image.png"
	_, empty = emptyIncomingMessageReply(msg)
	require.False(t, empty)
	require.Contains(t, imQuestionText(msg), "image.png")
	require.NotContains(t, imQuestionText(msg), "@Bot")
	msg.Extra[OctoQuestionTextKey] = strings.Repeat("😀", maxContentLength+1)
	require.Equal(t, strings.Repeat("😀", maxContentLength), imQuestionText(msg))
}

type webBridgeAdapter struct{ *bridgeAdapter }

func (a *webBridgeAdapter) AuthorizeExecution(ctx context.Context, ch *IMChannel, msg *IncomingMessage) (*ExecutionScope, error) {
	scope, err := a.bridgeAdapter.AuthorizeExecution(ctx, ch, msg)
	if scope != nil {
		scope.AllowPublicWeb = true
	}
	return scope, err
}

func TestOctoFileWebScopeUsesOnlyTransportCaption(t *testing.T) {
	for _, tc := range []struct {
		name, caption string
		quote         bool
	}{
		{"quote only", "", true}, {"upload only", "", false}, {"caption with upload", "public text", false}, {"caption with quote", "public text", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := newBridgeFixture(t)
			adapter := &webBridgeAdapter{fixture.adapter}
			fixture.service.channels["channel"].Adapter = adapter
			fixture.service.agentService.(*stubIMAgentService).agent.Config.WebSearchEnabled = true
			msg := fixture.input(t, "owner", "group", tc.caption)
			if tc.quote {
				msg.Quote = &QuotedMessage{Content: "private quoted text", FileKey: "first", FileName: "private.md", NonTextType: "file"}
			} else {
				msg.MessageType = MessageTypeFile
				msg.FileKey, msg.FileName = "first", "private.md"
				if tc.caption == "" {
					msg.Content = ""
					delete(msg.Extra, OctoQuestionTextKey)
				}
			}
			scope, err := adapter.AuthorizeExecution(t.Context(), nil, msg)
			require.NoError(t, err)
			require.NoError(t, fixture.service.db.Exec("UPDATE im_channel_sessions SET metadata=?", []byte(sessionScopeMetadata(scope))).Error)
			fixture.send(t, msg)
			require.Len(t, fixture.service.qaQueue.queue, 1)
			queued := fixture.service.qaQueue.queue[0]
			defer queued.cancel()
			request := buildIMQARequest(queued.ctx, queued.session, imQuestionText(queued.msg), "answer", "user", queued.agent, scope.KnowledgeBaseIDs, queued.msg.Quote)
			guard := tools.WebEgressGuardFromContext(queued.ctx)
			if tc.caption == "" {
				require.Contains(t, request.Query, "private.md")
				require.False(t, request.WebSearchEnabled)
				require.Nil(t, guard)
				return
			}
			require.True(t, request.WebSearchEnabled)
			require.NotNil(t, guard)
			require.Equal(t, tc.caption, guard.SearchQuery())
			require.NoError(t, guard.Authorize(queued.ctx))
			require.Nil(t, tools.WebEgressGuardFromContext(types.WithSessionID(queued.ctx, "other-session")))
			adapter.revoked.Store(true)
			require.ErrorIs(t, guard.Authorize(queued.ctx), ErrScopeDenied)
		})
	}
}

type webRecheckObservingAdapter struct {
	*webBridgeAdapter
	recheckCalls atomic.Int32
	remoteCalls  atomic.Int32
	webAllowed   atomic.Bool
	transientErr atomic.Bool
}

func (a *webRecheckObservingAdapter) AuthorizeExecution(ctx context.Context, ch *IMChannel, msg *IncomingMessage) (*ExecutionScope, error) {
	if IsLiveOctoRecheck(ctx, ch) && AdmittedOctoScope(ctx) != nil {
		a.recheckCalls.Add(1)
	} else {
		a.remoteCalls.Add(1)
	}
	if a.transientErr.Load() {
		return nil, ErrOctoMembershipUnavailable
	}
	scope, err := a.webBridgeAdapter.AuthorizeExecution(ctx, ch, msg)
	if scope != nil {
		scope.AllowPublicWeb = a.webAllowed.Load()
	}
	return scope, err
}

func TestBindIMTurnWebUsesLocalRecheckWithoutRemoteCall(t *testing.T) {
	fixture := newBridgeFixture(t)
	adapter := &webRecheckObservingAdapter{webBridgeAdapter: &webBridgeAdapter{fixture.adapter}}
	adapter.webAllowed.Store(true)
	fixture.service.channels["channel"].Adapter = adapter
	fixture.service.agentService.(*stubIMAgentService).agent.Config.WebSearchEnabled = true

	msg := fixture.input(t, "owner", "group", "查最新公开政策")
	scope, err := adapter.AuthorizeExecution(t.Context(), nil, msg)
	require.NoError(t, err)
	require.NoError(t, fixture.service.db.Exec("UPDATE im_channel_sessions SET metadata=?", []byte(sessionScopeMetadata(scope))).Error)
	fixture.send(t, msg)
	require.Len(t, fixture.service.qaQueue.queue, 1)
	queued := fixture.service.qaQueue.queue[0]
	defer queued.cancel()

	guard := tools.WebEgressGuardFromContext(queued.ctx)
	require.NotNil(t, guard)

	// Reset counters after admission; mid-turn web_search/web_fetch authorization must
	// go through local recheck (IsLiveOctoRecheck=true + AdmittedOctoScope!=nil) with 0 remote calls.
	adapter.recheckCalls.Store(0)
	adapter.remoteCalls.Store(0)
	require.NoError(t, guard.Authorize(queued.ctx))
	require.Equal(t, int32(1), adapter.recheckCalls.Load())
	require.Equal(t, int32(0), adapter.remoteCalls.Load(), "mid-turn bindIMTurnWeb must not trigger remote admission calls")

	// Transient unavailability must not be disguised as ErrScopeDenied.
	adapter.transientErr.Store(true)
	err = guard.Authorize(queued.ctx)
	require.ErrorIs(t, err, ErrOctoMembershipUnavailable)
	require.NotErrorIs(t, err, ErrScopeDenied)
	adapter.transientErr.Store(false)

	// Revoking AllowPublicWeb in live DB still blocks with ErrScopeDenied.
	adapter.webAllowed.Store(false)
	require.ErrorIs(t, guard.Authorize(queued.ctx), ErrScopeDenied)
	adapter.webAllowed.Store(true)
	require.NoError(t, guard.Authorize(queued.ctx))

	// Disabling the channel in DB still blocks with ErrScopeDenied.
	require.NoError(t, fixture.service.db.Exec("UPDATE im_channels SET enabled = 0 WHERE id = ?", queued.octoBinding.channelID).Error)
	require.ErrorIs(t, guard.Authorize(queued.ctx), ErrScopeDenied)
	require.Equal(t, int32(0), adapter.remoteCalls.Load())
}
