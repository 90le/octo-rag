package octo

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/Tencent/WeKnora/internal/im"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

func TestOctoReplyPartsQuoteAndRecover(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, room string
		kind       byte
	}{{"group", "room", 2}, {"subarea", "room____33", 5}, {"private", "alice", 1}} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			a, p := scenarioAdapter(t, supportedProgressProfile)
			msg := scenarioInput(t, a, "alice", "21", tc.room, tc.kind)
			authorize := a.policy
			a.policy = func(ctx context.Context, ch *im.IMChannel, in *im.IncomingMessage) (*im.ExecutionScope, error) {
				if len(p.sends) == 1 {
					p.loseAck.Store(true)
				}
				return authorize(ctx, ch, in)
			}
			require.Error(t, a.SendReplyParts(ctx, msg, "产品甲结果", "产品乙结果"))
			first, second := nextScenarioFrame(t, p.sends), nextScenarioFrame(t, p.sends)
			require.Contains(t, first.Payload.Content, "[1/2] 产品甲结果")
			require.Contains(t, second.Payload.Content, "[2/2] 产品乙结果")
			require.NotEqual(t, first.Nonce, second.Nonce)
			for _, frame := range []scenarioFrame{first, second} {
				require.Equal(t, "21", frame.Payload.Reply.ID)
				require.Equal(t, "alice", frame.Payload.Reply.Sender)
				require.Equal(t, tc.room, frame.Target)
				require.NotEmpty(t, frame.Nonce)
			}
			row := inboxRow(t, a, msg.MessageID)
			require.Equal(t, "reply_pending", row.State)
			require.Equal(t, "产品甲结果\n\n产品乙结果", row.Reply)
			require.Error(t, a.SendReplyParts(ctx, msg, "替换", "内容"))
			require.Empty(t, p.sends)
			a.policy = authorize
			var source im.IncomingMessage
			require.NoError(t, json.Unmarshal([]byte(row.Input), &source))
			require.Equal(t, "1", source.Extra[replyFirstKey])
			a.retryStoredReply(ctx, &source, row.Reply)
			replay := nextScenarioFrame(t, p.sends)
			require.Equal(t, second.Nonce, replay.Nonce)
			require.Equal(t, second.Payload, replay.Payload)
			require.Equal(t, "delivered", inboxRow(t, a, msg.MessageID).State)
			a.retryStoredReply(ctx, &source, row.Reply)
			require.Empty(t, p.sends)
		})
	}
}

func TestOctoReplyPartsReauthorizeAndBind(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	a, p := scenarioAdapter(t, supportedProgressProfile)
	msg := scenarioInput(t, a, "alice", "22", "room", 2)
	altered := *msg
	altered.UserID = "someone-else"
	require.ErrorIs(t, a.SendReplyParts(ctx, &altered, "one", "two"), im.ErrScopeDenied)
	require.Empty(t, p.sends)
	authorize := a.policy
	a.policy = func(ctx context.Context, ch *im.IMChannel, in *im.IncomingMessage) (*im.ExecutionScope, error) {
		if len(p.sends) > 0 {
			return nil, im.ErrScopeDenied
		}
		return authorize(ctx, ch, in)
	}
	require.ErrorIs(t, a.SendReplyParts(ctx, msg, "one", "two"), im.ErrScopeDenied)
	require.Len(t, p.sends, 1)
	row := inboxRow(t, a, msg.MessageID)
	require.Equal(t, "failed", row.State)
	require.Equal(t, "authorization_changed", row.ErrorCode)
	require.Empty(t, row.Reply)
	a.policy = authorize
	require.Error(t, a.SendReply(ctx, msg, &im.ReplyMessage{Content: "one\n\ntwo", IsFinal: true}))
	require.Len(t, p.sends, 1)
}

func TestOctoReplyPartsRevocationWithholdsAssistantAndArtifacts(t *testing.T) {
	t.Parallel()
	a, msg, scope, calls := completionInboxAdapter(t, nil)
	require.NoError(t, a.db.AutoMigrate(&types.Session{}, &types.Message{}, &types.MessageArtifactRecord{}))
	completionInboxRow(t, a, msg, scope, "processing", "", false)
	session := &types.Session{TenantID: a.tenantID}
	require.NoError(t, a.db.Create(session).Error)
	assistant := &types.Message{
		SessionID: session.ID, Role: "assistant", Content: "completed answer from private knowledge",
		IsCompleted: true, KnowledgeReferences: types.References{{ID: "chunk-secret", KnowledgeID: "doc", KnowledgeBaseID: "kb"}},
	}
	require.NoError(t, a.db.Create(assistant).Error)
	require.NoError(t, a.db.Create(&types.MessageArtifactRecord{
		ID: "artifact-reply-parts-revoked", SessionID: session.ID, MessageID: assistant.ID,
		URL: "local://reply-parts-private", FileName: "private.txt",
	}).Error)
	require.NoError(t, a.BindTurnAssistant(t.Context(), msg, session.ID, assistant.ID))
	var cleaned []string
	a.SetDeliveredArtifactCleaner(func(_ context.Context, _ string, artifact types.MessageArtifact) error {
		cleaned = append(cleaned, artifact.URL)
		return nil
	})
	authorize := a.policy
	a.policy = func(ctx context.Context, ch *im.IMChannel, in *im.IncomingMessage) (*im.ExecutionScope, error) {
		if calls.Load() > 0 {
			return nil, im.ErrScopeDenied
		}
		return authorize(ctx, ch, in)
	}

	require.ErrorIs(t, a.SendReplyParts(t.Context(), msg, "first part", "second part"), im.ErrScopeDenied)
	require.Equal(t, int32(1), calls.Load())
	row := inboxRow(t, a, msg.MessageID)
	require.Equal(t, "failed", row.State)
	require.Equal(t, "authorization_changed", row.ErrorCode)
	require.Empty(t, row.Reply)
	var stored types.Message
	require.NoError(t, a.db.Where("id = ? AND session_id = ?", assistant.ID, session.ID).First(&stored).Error)
	require.False(t, stored.IsCompleted)
	require.True(t, stored.IsFallback)
	require.NotContains(t, stored.Content, "private knowledge")
	require.Empty(t, stored.KnowledgeReferences)
	require.Equal(t, []string{"local://reply-parts-private"}, cleaned)
	var artifacts int64
	require.NoError(t, a.db.Model(&types.MessageArtifactRecord{}).Where("message_id = ?", assistant.ID).Count(&artifacts).Error)
	require.Zero(t, artifacts)
}

func TestOctoReplyPartsDefaultAndUnquotable(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	a, p := scenarioAdapter(t, supportedProgressProfile)
	msg := scenarioInput(t, a, "alice", "25", "room", 2)
	require.NoError(t, a.SendReply(ctx, msg, &im.ReplyMessage{Content: "one\n\ntwo", IsFinal: true, Extra: map[string]string{replyCutKey: "3"}}))
	one := nextScenarioFrame(t, p.sends)
	require.Equal(t, "@alice one\n\ntwo", one.Payload.Content)
	require.Equal(t, "25", one.Payload.Reply.ID)
	card := scenarioInput(t, a, "alice", "26", "room", 2)
	card.Extra["octo_card_event_key"] = "synthetic"
	raw, err := json.Marshal(card)
	require.NoError(t, err)
	require.NoError(t, a.inboxQuery(ctx, card.MessageID).UpdateColumn("input", string(raw)).Error)
	require.NoError(t, a.SendReplyParts(ctx, card, "one", "two"))
	merged := nextScenarioFrame(t, p.sends)
	require.Empty(t, merged.Payload.Reply.ID)
	require.Equal(t, "@alice one\n\ntwo", merged.Payload.Content)
	require.Empty(t, p.sends)
}

func TestOctoReplyPartsCancelBetweenResults(t *testing.T) {
	t.Parallel()
	a, p := scenarioAdapter(t, supportedProgressProfile)
	msg := scenarioInput(t, a, "alice", "27", "room", 2)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	authorize := a.policy
	a.policy = func(ctx context.Context, ch *im.IMChannel, in *im.IncomingMessage) (*im.ExecutionScope, error) {
		if len(p.sends) > 0 {
			cancel()
		}
		return authorize(ctx, ch, in)
	}
	require.Error(t, a.SendReplyParts(ctx, msg, "one", "two"))
	require.Len(t, p.sends, 1)
	require.Equal(t, "failed", inboxRow(t, a, msg.MessageID).State)
	a.policy = authorize
	a.retryStoredReply(t.Context(), msg, "one\n\ntwo")
	require.Len(t, p.sends, 1)
}
