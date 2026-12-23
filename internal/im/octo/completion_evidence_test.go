package octo

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/Tencent/WeKnora/internal/event"
	"github.com/Tencent/WeKnora/internal/im"
	"github.com/stretchr/testify/require"
)

func completionInboxAdapter(
	t *testing.T, ack func(int) bool,
) (*Adapter, *im.IncomingMessage, *im.ExecutionScope, *atomic.Int32) {
	t.Helper()
	a, msg := durableAdapter(t)
	scope := &im.ExecutionScope{
		ScopeID: "scope", AccountID: "account", Revision: "r1", KnowledgeBaseIDs: []string{"kb"},
	}
	a.policy = func(context.Context, *im.IMChannel, *im.IncomingMessage) (*im.ExecutionScope, error) {
		return scope, nil
	}
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/bot/sendMessage" {
			http.NotFound(w, r)
			return
		}
		n := int(calls.Add(1))
		if ack == nil || ack(n) {
			_, _ = w.Write([]byte(`{"message_id":"700"}`))
			return
		}
		_, _ = w.Write([]byte(`{}`))
	}))
	t.Cleanup(server.Close)
	a.api.base = server.URL
	return a, msg, scope, &calls
}

func completionInboxRow(
	t *testing.T, a *Adapter, msg *im.IncomingMessage, scope *im.ExecutionScope,
	state, reply string, proof bool,
) {
	t.Helper()
	if msg.Extra == nil {
		msg.Extra = map[string]string{}
	}
	if proof {
		msg.Extra[completionProofKey] = "1"
	} else {
		delete(msg.Extra, completionProofKey)
	}
	raw, err := json.Marshal(msg)
	require.NoError(t, err)
	row := Inbox{
		TenantID: a.tenantID, ChannelID: a.channelID, MessageID: msg.MessageID,
		Input: string(raw), State: state, Reply: reply, Authority: encodeAuthority(scope),
	}
	if state == "reply_pending" {
		row.Attempts = 1
		row.ErrorCode = replySendRejected
	}
	require.NoError(t, a.db.Create(&row).Error)
}

func freshCompletionProof(t *testing.T, revoked *atomic.Bool) context.Context {
	t.Helper()
	ctx := event.WithCompletionEvidence(t.Context())
	event.BindCompletionEvidence(ctx, event.AgentCompleteData{
		RequiresEvidence: true,
		RecheckEvidence: func(context.Context) error {
			if revoked != nil && revoked.Load() {
				return errors.New("revoked")
			}
			return nil
		},
	})
	return ctx
}

func TestOctoCompletionEvidenceRetryRequiresLiveProof(t *testing.T) {
	a, m := durableAdapter(t)
	raw, err := json.Marshal(m)
	require.NoError(t, err)
	row := Inbox{TenantID: a.tenantID, ChannelID: a.channelID, MessageID: m.MessageID, Input: string(raw), State: "processing"}
	require.NoError(t, a.db.Create(&row).Error)
	ctx := event.WithCompletionEvidence(t.Context())
	event.BindCompletionEvidence(ctx, event.AgentCompleteData{RequiresEvidence: true, RecheckEvidence: func(context.Context) error { return nil }})
	send, err := a.preparePendingReply(ctx, m, row, "secret", "")
	require.NoError(t, err)
	require.True(t, send)
	var pending Inbox
	require.NoError(t, a.inboxQuery(ctx, m.MessageID).First(&pending).Error)
	require.Contains(t, pending.Input, completionProofKey)
	send, err = a.preparePendingReply(t.Context(), m, pending, "secret", "")
	require.ErrorIs(t, err, im.ErrScopeDenied)
	require.False(t, send)
	var final Inbox
	require.NoError(t, a.inboxQuery(ctx, m.MessageID).First(&final).Error)
	require.Equal(t, "failed", final.State)
	require.Empty(t, final.Reply)
}

func TestOctoCompletionEvidenceAuthorizedReplyIsDeliveredOnce(t *testing.T) {
	a, msg, scope, calls := completionInboxAdapter(t, nil)
	completionInboxRow(t, a, msg, scope, "processing", "", false)
	ctx := freshCompletionProof(t, nil)
	reply := &im.ReplyMessage{Content: "authorized answer", IsFinal: true}
	require.NoError(t, a.SendReply(ctx, msg, reply))
	require.NoError(t, a.SendReply(ctx, msg, reply))
	require.Equal(t, int32(1), calls.Load())
	row := inboxRow(t, a, msg.MessageID)
	require.Equal(t, "delivered", row.State)
	require.Equal(t, "authorized answer", row.Reply)
}

func TestOctoCompletionEvidenceDurableRetryRequiresFreshReauthorization(t *testing.T) {
	t.Run("missing fresh proof fails closed", func(t *testing.T) {
		a, msg, scope, calls := completionInboxAdapter(t, nil)
		completionInboxRow(t, a, msg, scope, "reply_pending", "stored answer", true)
		_, err := a.AuthorizePendingReplyRetry(t.Context(), msg, "stored answer")
		require.ErrorIs(t, err, im.ErrScopeDenied)
		a.retryStoredReply(t.Context(), msg, "stored answer")
		require.Zero(t, calls.Load())
		row := inboxRow(t, a, msg.MessageID)
		require.Equal(t, "failed", row.State)
		require.Equal(t, "source_recheck_required", row.ErrorCode)
		require.Empty(t, row.Reply)
	})

	t.Run("fresh proof bound to exact reply succeeds once", func(t *testing.T) {
		a, msg, scope, calls := completionInboxAdapter(t, nil)
		completionInboxRow(t, a, msg, scope, "reply_pending", "stored answer", true)
		ctx := freshCompletionProof(t, nil)
		_, err := a.AuthorizePendingReplyRetry(ctx, msg, "different answer")
		require.ErrorIs(t, err, im.ErrScopeDenied)
		retryCtx, err := a.AuthorizePendingReplyRetry(ctx, msg, "stored answer")
		require.NoError(t, err)
		a.retryStoredReply(retryCtx, msg, "stored answer")
		require.Equal(t, int32(1), calls.Load())
		row := inboxRow(t, a, msg.MessageID)
		require.Equal(t, "delivered", row.State)
		require.Equal(t, "stored answer", row.Reply)
		a.retryStoredReply(retryCtx, msg, "stored answer")
		require.Equal(t, int32(1), calls.Load())
	})

	t.Run("revocation after mint still blocks delivery", func(t *testing.T) {
		a, msg, scope, calls := completionInboxAdapter(t, nil)
		completionInboxRow(t, a, msg, scope, "reply_pending", "stored answer", true)
		var revoked atomic.Bool
		ctx := freshCompletionProof(t, &revoked)
		retryCtx, err := a.AuthorizePendingReplyRetry(ctx, msg, "stored answer")
		require.NoError(t, err)
		revoked.Store(true)
		a.retryStoredReply(retryCtx, msg, "stored answer")
		require.Zero(t, calls.Load())
		require.Equal(t, "reply_pending", inboxRow(t, a, msg.MessageID).State)
	})
}

func TestOctoCompletionEvidenceUnknownReceiptDoesNotReplay(t *testing.T) {
	a, msg, scope, calls := completionInboxAdapter(t, func(int) bool { return false })
	completionInboxRow(t, a, msg, scope, "processing", "", false)
	ctx := freshCompletionProof(t, nil)
	err := a.SendReply(ctx, msg, &im.ReplyMessage{Content: "stored answer", IsFinal: true})
	require.Error(t, err)
	require.Equal(t, int32(1), calls.Load())
	row := inboxRow(t, a, msg.MessageID)
	require.Equal(t, "reply_pending", row.State)
	require.Equal(t, "delivery_not_acknowledged", row.ErrorCode)
	_, err = a.AuthorizePendingReplyRetry(ctx, msg, row.Reply)
	require.ErrorIs(t, err, im.ErrScopeDenied, "an unknown receipt must not mint a retry even with fresh proof")

	// The durable worker has no live proof and must not turn an unknown native
	// acknowledgement into a second platform send.
	a.retryStoredReply(t.Context(), msg, row.Reply)
	require.Equal(t, int32(1), calls.Load())
	final := inboxRow(t, a, msg.MessageID)
	require.Equal(t, "failed", final.State)
	require.Equal(t, "source_recheck_required", final.ErrorCode)
	require.Empty(t, final.Reply)
}

func TestOctoReplyFailureClassification(t *testing.T) {
	require.Equal(t, replySendRejected, replyFailureCode(&apiStatusError{Status: http.StatusBadRequest}))
	require.Equal(t, replySendRejected, replyFailureCode(&apiStatusError{Status: http.StatusForbidden}))
	require.Equal(t, "send_failed", replyFailureCode(&apiStatusError{Status: http.StatusBadGateway}))
	require.Equal(t, "send_failed", replyFailureCode(errors.New("connection reset after write")))
}
