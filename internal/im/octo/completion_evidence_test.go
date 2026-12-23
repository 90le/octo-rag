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
	"github.com/Tencent/WeKnora/internal/types"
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

	t.Run("missing fresh proof withholds bound assistant", func(t *testing.T) {
		a, msg, scope, calls := completionInboxAdapter(t, nil)
		require.NoError(t, a.db.AutoMigrate(&types.Session{}, &types.Message{}, &types.MessageArtifactRecord{}))
		session := &types.Session{TenantID: a.tenantID}
		require.NoError(t, a.db.Create(session).Error)
		assistant := &types.Message{
			SessionID: session.ID, Role: "assistant", Content: "unconfirmed private answer", IsCompleted: true,
			KnowledgeReferences: types.References{{ID: "chunk", KnowledgeID: "doc", KnowledgeBaseID: "kb"}},
		}
		require.NoError(t, a.db.Create(assistant).Error)
		require.NoError(t, a.db.Create(&types.MessageArtifactRecord{
			ID: "artifact-pending-retry", SessionID: session.ID, MessageID: assistant.ID,
			URL: "local://private", FileName: "private.xlsx",
		}).Error)
		if msg.Extra == nil {
			msg.Extra = map[string]string{}
		}
		msg.Extra[turnSessionKey], msg.Extra[turnAssistantKey] = session.ID, assistant.ID
		completionInboxRow(t, a, msg, scope, "reply_pending", "stored answer", true)

		a.retryStoredReply(t.Context(), msg, "stored answer")
		require.Zero(t, calls.Load())
		row := inboxRow(t, a, msg.MessageID)
		require.Equal(t, "failed", row.State)
		require.Equal(t, "source_recheck_required", row.ErrorCode)
		var stored types.Message
		require.NoError(t, a.db.Where("id = ? AND session_id = ?", assistant.ID, session.ID).First(&stored).Error)
		require.False(t, stored.IsCompleted)
		require.True(t, stored.IsFallback)
		require.NotContains(t, stored.Content, "unconfirmed")
		require.Empty(t, stored.KnowledgeReferences)
		var artifacts int64
		require.NoError(t, a.db.Model(&types.MessageArtifactRecord{}).
			Where("message_id = ? AND session_id = ?", assistant.ID, session.ID).Count(&artifacts).Error)
		require.Zero(t, artifacts)
	})

	t.Run("revocation before retry withholds bound assistant", func(t *testing.T) {
		a, msg, scope, calls := completionInboxAdapter(t, nil)
		require.NoError(t, a.db.AutoMigrate(&types.Session{}, &types.Message{}, &types.MessageArtifactRecord{}))
		session := &types.Session{TenantID: a.tenantID}
		require.NoError(t, a.db.Create(session).Error)
		assistant := &types.Message{SessionID: session.ID, Role: "assistant", Content: "revoked private answer", IsCompleted: true}
		require.NoError(t, a.db.Create(assistant).Error)
		if msg.Extra == nil {
			msg.Extra = map[string]string{}
		}
		msg.Extra[turnSessionKey], msg.Extra[turnAssistantKey] = session.ID, assistant.ID
		completionInboxRow(t, a, msg, scope, "reply_pending", "stored answer", false)
		a.policy = func(context.Context, *im.IMChannel, *im.IncomingMessage) (*im.ExecutionScope, error) {
			return nil, im.ErrScopeDenied
		}

		a.retryStoredReply(t.Context(), msg, "stored answer")
		require.Zero(t, calls.Load())
		row := inboxRow(t, a, msg.MessageID)
		require.Equal(t, "ignored", row.State)
		require.Equal(t, "authorization_changed", row.ErrorCode)
		var stored types.Message
		require.NoError(t, a.db.Where("id = ? AND session_id = ?", assistant.ID, session.ID).First(&stored).Error)
		require.False(t, stored.IsCompleted)
		require.True(t, stored.IsFallback)
		require.NotContains(t, stored.Content, "revoked")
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

func TestOctoRecoveredCompletedAssistantIsWithheld(t *testing.T) {
	a, msg, scope, _ := completionInboxAdapter(t, nil)
	require.NoError(t, a.db.AutoMigrate(&types.Session{}, &types.Message{}, &types.MessageArtifactRecord{}))
	completionInboxRow(t, a, msg, scope, "processing", "", false)
	session := &types.Session{TenantID: a.tenantID}
	require.NoError(t, a.db.Create(session).Error)
	assistant := &types.Message{SessionID: session.ID, Role: "assistant"}
	require.NoError(t, a.db.Create(assistant).Error)
	sessionID, assistantID := session.ID, assistant.ID
	require.NoError(t, a.BindTurnAssistant(t.Context(), msg, sessionID, assistantID))
	// Reopen as the same channel after the process died between persisting
	// the answer and sending it. The current source authority is now revoked.
	a.policy = func(context.Context, *im.IMChannel, *im.IncomingMessage) (*im.ExecutionScope, error) {
		return nil, im.ErrScopeDenied
	}
	require.NoError(t, a.db.Model(&types.Message{}).Where("id = ? AND session_id = ?", assistantID, sessionID).
		UpdateColumns(map[string]any{
			"is_completed": true, "content": "private completed answer",
			"knowledge_references": types.References{{ID: "chunk", KnowledgeID: "doc", KnowledgeBaseID: "kb"}},
			"agent_steps":          types.AgentSteps{{Thought: "private step"}},
		}).Error)
	require.NoError(t, a.db.Create(&types.MessageArtifactRecord{
		ID: "artifact-recovery", SessionID: sessionID, MessageID: assistantID,
		URL: "local://private", FileName: "private.txt",
	}).Error)

	var reruns atomic.Int32
	a.recoverInbox(t.Context(), func(context.Context, *im.IncomingMessage) error {
		reruns.Add(1)
		return nil
	})
	require.Zero(t, reruns.Load(), "a completed interrupted answer must not be rerun or resent")
	row := inboxRow(t, a, msg.MessageID)
	require.Equal(t, "failed", row.State)
	require.Equal(t, "recovery_assistant_withheld", row.ErrorCode)
	var stored types.Message
	require.NoError(t, a.db.Where("id = ? AND session_id = ?", assistantID, sessionID).First(&stored).Error)
	require.False(t, stored.IsCompleted)
	require.True(t, stored.IsFallback)
	require.Equal(t, types.MessageRunStateFailed, stored.RunState)
	require.NotContains(t, stored.Content, "private")
	require.Empty(t, stored.KnowledgeReferences)
	require.Empty(t, stored.AgentSteps)
	var artifacts int64
	require.NoError(t, a.db.Model(&types.MessageArtifactRecord{}).
		Where("message_id = ? AND session_id = ?", assistantID, sessionID).Count(&artifacts).Error)
	require.Zero(t, artifacts)
}

func TestOctoDeliveredTeamReplyRechecksCurrentEvidence(t *testing.T) {
	setup := func(t *testing.T, withRefs bool) (*Adapter, *im.IncomingMessage, string, string) {
		t.Helper()
		a, msg, scope, _ := completionInboxAdapter(t, nil)
		require.NoError(t, a.db.AutoMigrate(
			&types.Session{}, &types.Message{}, &types.MessageArtifactRecord{}, &types.Knowledge{}, &types.Chunk{},
		))
		if msg.Extra == nil {
			msg.Extra = map[string]string{}
		}
		msg.Extra[teamClaimKey] = "012345abcdef"
		completionInboxRow(t, a, msg, scope, "processing", "", false)
		ctx := t.Context()
		session := &types.Session{TenantID: a.tenantID}
		require.NoError(t, a.db.Create(session).Error)
		sessionID := session.ID
		require.NoError(t, a.db.Create(&types.Knowledge{
			ID: "doc", KnowledgeBaseID: "kb", TenantID: a.tenantID, EnableStatus: "enabled",
		}).Error)
		require.NoError(t, a.db.Create(&types.Chunk{
			ID: "chunk", KnowledgeID: "doc", KnowledgeBaseID: "kb", TenantID: a.tenantID,
			Content: "current evidence", ChunkType: types.ChunkTypeText, IsEnabled: true, IndexStatus: "ready",
		}).Error)
		refs := types.References(nil)
		if withRefs {
			refs = types.References{{
				ID: "chunk", KnowledgeID: "doc", KnowledgeBaseID: "kb",
				Content: "current evidence", ChunkType: string(types.ChunkTypeText),
			}}
		}
		assistant := &types.Message{
			SessionID: sessionID, Role: "assistant", IsCompleted: true,
			Content: "delivered answer", KnowledgeReferences: refs,
		}
		require.NoError(t, a.db.Create(assistant).Error)
		assistantID := assistant.ID
		require.NoError(t, a.BindTurnAssistant(ctx, msg, sessionID, assistantID))
		proofCtx := event.WithCompletionEvidence(ctx)
		event.BindCompletionEvidence(proofCtx, event.AgentCompleteData{
			RequiresEvidence: true, RecheckEvidence: func(context.Context) error { return nil },
		})
		ok, err := a.preparePendingReply(proofCtx, msg, inboxRow(t, a, msg.MessageID), "delivered answer", "")
		require.NoError(t, err)
		require.True(t, ok)
		require.NoError(t, a.inboxQuery(ctx, msg.MessageID).UpdateColumn("state", "delivered").Error)
		return a, msg, sessionID, assistantID
	}

	t.Run("current evidence succeeds", func(t *testing.T) {
		a, msg, _, _ := setup(t, true)
		text, err := a.DeliveredTeamReply(t.Context(), msg.MessageID, msg)
		require.NoError(t, err)
		require.Equal(t, "delivered answer", text)
	})
	t.Run("withheld assistant is rejected", func(t *testing.T) {
		a, msg, sessionID, assistantID := setup(t, true)
		var stored types.Message
		require.NoError(t, a.db.Where("id = ? AND session_id = ?", assistantID, sessionID).First(&stored).Error)
		stored.WithholdDerivedOutput()
		require.NoError(t, a.db.Save(&stored).Error)
		_, err := a.DeliveredTeamReply(t.Context(), msg.MessageID, msg)
		require.ErrorIs(t, err, im.ErrScopeDenied)
	})
	t.Run("revoked source is rejected", func(t *testing.T) {
		a, msg, _, _ := setup(t, true)
		require.NoError(t, a.db.Model(&types.Chunk{}).Where("id = ?", "chunk").Update("is_enabled", false).Error)
		_, err := a.DeliveredTeamReply(t.Context(), msg.MessageID, msg)
		require.ErrorIs(t, err, im.ErrScopeDenied)
	})
	t.Run("evidence without verifiable source fails closed", func(t *testing.T) {
		a, msg, _, _ := setup(t, false)
		_, err := a.DeliveredTeamReply(t.Context(), msg.MessageID, msg)
		require.ErrorIs(t, err, im.ErrScopeDenied)
	})
}
