package octo

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/im"
	"github.com/Tencent/WeKnora/internal/octobusiness"
	"github.com/stretchr/testify/require"
)

func TestRelayReceiptNativeOrigin(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		channel string
		kind    byte
	}{{"room", 2}, {"room____123", 5}} {
		t.Run(tc.channel, func(t *testing.T) {
			a, p := scenarioAdapter(t, supportedProgressProfile)
			msg := scenarioInput(t, a, "alice", "21", tc.channel, tc.kind)
			msg.UserName = "changed"
			msg.Extra["octo_original_payload"] = `{"type":1,"content":"changed"}`
			ctx, id := relayReceiptContext(t.Context())
			reply := &im.ReplyMessage{Content: "answer", IsFinal: true}
			require.NoError(t, a.SendReply(ctx, msg, reply))
			require.Equal(t, "700", *id)
			f := nextScenarioFrame(t, p.sends)
			require.Equal(t, tc.channel, f.Target)
			require.Equal(t, "21", f.Payload.Reply.ID)
			require.Equal(t, "alice", f.Payload.Reply.Sender)
			require.NotContains(t, string(f.Payload.Reply.Original), "changed")
			require.NotContains(t, f.Payload.Content, "changed")
			row := inboxRow(t, a, msg.MessageID)
			require.Equal(t, "delivered", row.State)
			require.Equal(t, "answer", row.Reply)
			replay, duplicate := relayReceiptContext(t.Context())
			require.Error(t, a.SendReply(replay, msg, reply))
			require.Empty(t, *duplicate)
			require.Empty(t, p.sends)
		})
	}
}

func TestRelayReceiptUnknownNeverRetries(t *testing.T) {
	t.Parallel()
	a, p := scenarioAdapter(t, supportedProgressProfile)
	msg := scenarioInput(t, a, "alice", "42", "room", 2)
	ctx, id := relayReceiptContext(t.Context())
	p.loseAck.Store(true)
	reply := &im.ReplyMessage{Content: "answer", IsFinal: true}
	require.ErrorIs(t, a.SendReply(ctx, msg, reply), ErrRelayWriteUnknown)
	require.Empty(t, *id)
	nextScenarioFrame(t, p.sends)
	row := inboxRow(t, a, msg.MessageID)
	require.Equal(t, "failed", row.State)
	require.Equal(t, "relay_delivery_unknown", row.ErrorCode)
	require.Equal(t, 1, row.Attempts)
	require.Empty(t, row.Reply)
	require.Error(t, a.SendReply(t.Context(), msg, reply))
	require.Error(t, a.SendReply(ctx, msg, reply))
	require.Error(t, a.markGuardedProcessing(t.Context(), msg))
	a.recoverInbox(t.Context(), func(context.Context, *im.IncomingMessage) error {
		t.Fatal("recovered an ambiguous relay delivery")
		return nil
	})
	require.Empty(t, p.sends)
}

func TestRelayReceiptReservesBeforeSend(t *testing.T) {
	t.Parallel()
	a, _ := scenarioAdapter(t, supportedProgressProfile)
	msg := scenarioInput(t, a, "alice", "22", "room", 2)
	require.NoError(t, a.db.Create(&octobusiness.Contact{
		ID: "contact", TenantID: a.tenantID, KnowledgeBaseID: "kb", Name: "Example", UID: "other",
	}).Error)
	ctx, id := relayReceiptContext(t.Context())
	var observed Inbox
	done := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/bot/sendMessage" {
			t.Error("unexpected contact lookup or other request")
			w.WriteHeader(http.StatusForbidden)
			return
		}
		defer close(done)
		if err := a.inboxQuery(r.Context(), msg.MessageID).First(&observed).Error; err != nil {
			t.Error(err)
		}
		var source im.IncomingMessage
		if err := json.Unmarshal([]byte(observed.Input), &source); err != nil || source.Extra[relayReplyClaim] != "1" {
			t.Error("missing durable claim")
		}
		_, _ = w.Write([]byte(`{"message_id":9007199254740993}`))
	}))
	defer server.Close()
	a.api.base = server.URL
	require.NoError(t, a.SendReply(ctx, msg, &im.ReplyMessage{Content: "answer @Example", IsFinal: true}))
	<-done
	require.Equal(t, "relay_unknown", observed.State)
	require.Empty(t, observed.Reply)
	require.Equal(t, "9007199254740993", *id)
	// Replay the snapshot captured before the acknowledgement to simulate
	// a worker loss. It must not be processed by the ordinary retry loop.
	require.NoError(t, a.db.Save(&observed).Error)
	require.NoError(t, a.inboxQuery(t.Context(), msg.MessageID).UpdateColumn("updated_at", time.Now().Add(-2*time.Minute)).Error)
	a.markExhaustedReplies(t.Context())
	recovered := inboxRow(t, a, msg.MessageID)
	require.Equal(t, "failed", recovered.State)
	require.Equal(t, "relay_delivery_unknown", recovered.ErrorCode)
	require.Error(t, a.markGuardedProcessing(t.Context(), msg))
}

func TestRelayReceiptDeniesRedirectSplitAndRevocation(t *testing.T) {
	t.Parallel()
	a, p := scenarioAdapter(t, supportedProgressProfile)
	msg := scenarioInput(t, a, "alice", "23", "room", 2)
	ctx, id := relayReceiptContext(t.Context())
	reply := &im.ReplyMessage{Content: "answer", IsFinal: true}
	require.Error(t, a.SendReplyParts(ctx, msg, "one", "two"))
	msg.Extra["octo_message_id"] = "24"
	require.Error(t, a.SendReply(ctx, msg, reply))
	msg.Extra["octo_message_id"] = "23"
	msg.Extra[teamEpochKey] = "stale"
	require.ErrorIs(t, a.SendReply(ctx, msg, reply), im.ErrScopeDenied)
	delete(msg.Extra, teamEpochKey)
	msg.UserID = "other"
	require.Error(t, a.SendReply(ctx, msg, reply))
	msg.UserID = "alice"
	a.policy = func(context.Context, *im.IMChannel, *im.IncomingMessage) (*im.ExecutionScope, error) {
		return nil, im.ErrScopeDenied
	}
	require.ErrorIs(t, a.SendReply(ctx, msg, reply), im.ErrScopeDenied)
	require.Empty(t, *id)
	require.Empty(t, p.sends)
	require.Zero(t, inboxRow(t, a, msg.MessageID).Attempts)
}
