package octo

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	agenttools "github.com/Tencent/WeKnora/internal/agent/tools"
	"github.com/Tencent/WeKnora/internal/event"
	"github.com/Tencent/WeKnora/internal/im"
	"github.com/Tencent/WeKnora/internal/modelcontext"
	"github.com/Tencent/WeKnora/internal/octobusiness"
	"github.com/Tencent/WeKnora/internal/octointegration"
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
	t.Parallel()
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
	t.Parallel()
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
	var stored im.IncomingMessage
	require.NoError(t, json.Unmarshal([]byte(row.Input), &stored))
	require.Equal(t, replyAckDigest("authorized answer"), stored.Extra[nativeAckKey])
}

func TestOctoCompletionEvidenceDurableRetryRequiresFreshReauthorization(t *testing.T) {
	t.Parallel()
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
		require.Equal(t, "failed", row.State)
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
	t.Parallel()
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
	t.Parallel()
	require.Equal(t, replySendRejected, replyFailureCode(&apiStatusError{Status: http.StatusBadRequest}))
	require.Equal(t, replySendRejected, replyFailureCode(&apiStatusError{Status: http.StatusForbidden}))
	require.Equal(t, "send_failed", replyFailureCode(&apiStatusError{Status: http.StatusBadGateway}))
	require.Equal(t, "send_failed", replyFailureCode(errors.New("connection reset after write")))
}

func TestOctoRecoveredCompletedAssistantIsWithheld(t *testing.T) {
	t.Parallel()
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
	var cleaned []string
	a.SetDeliveredArtifactCleaner(func(_ context.Context, messageID string, artifact types.MessageArtifact) error {
		cleaned = append(cleaned, messageID+"|"+artifact.URL)
		return nil
	})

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
	require.Equal(t, []string{assistantID + "|local://private"}, cleaned)
}

func TestOctoWithholdAssistantPersistsMessageWhenArtifactDeleteFails(t *testing.T) {
	t.Parallel()
	a, msg, scope, _ := completionInboxAdapter(t, nil)
	require.NoError(t, a.db.AutoMigrate(&types.Session{}, &types.Message{}, &types.MessageArtifactRecord{}))
	completionInboxRow(t, a, msg, scope, "processing", "", false)
	session := &types.Session{TenantID: a.tenantID}
	require.NoError(t, a.db.Create(session).Error)
	assistant := &types.Message{
		SessionID: session.ID, Role: "assistant", Content: "private completed answer", IsCompleted: true,
		KnowledgeReferences: types.References{{ID: "chunk-secret", KnowledgeID: "doc", KnowledgeBaseID: "kb"}},
	}
	require.NoError(t, a.db.Create(assistant).Error)
	require.NoError(t, a.db.Create(&types.MessageArtifactRecord{
		ID: "artifact-delete-failure", SessionID: session.ID, MessageID: assistant.ID,
		URL: "local://private-artifact", FileName: "private.txt",
	}).Error)
	require.NoError(t, a.BindTurnAssistant(t.Context(), msg, session.ID, assistant.ID))
	var cleaned []string
	a.SetDeliveredArtifactCleaner(func(_ context.Context, _ string, artifact types.MessageArtifact) error {
		cleaned = append(cleaned, artifact.URL)
		return nil
	})
	require.NoError(t, a.db.Exec(
		`CREATE TRIGGER reject_artifact_delete BEFORE DELETE ON message_artifacts BEGIN SELECT RAISE(ABORT, 'blocked'); END`,
	).Error)

	require.Error(t, a.failRevokedInbox(t.Context(), msg.MessageID))
	row := inboxRow(t, a, msg.MessageID)
	require.Equal(t, "failed", row.State)
	require.Equal(t, "recovery_withhold_failed", row.ErrorCode)
	require.Empty(t, row.Reply)
	var stored types.Message
	require.NoError(t, a.db.Where("id = ? AND session_id = ?", assistant.ID, session.ID).First(&stored).Error)
	require.False(t, stored.IsCompleted)
	require.True(t, stored.IsFallback)
	require.Equal(t, types.MessageRunStateFailed, stored.RunState)
	require.NotContains(t, stored.Content, "private")
	require.Empty(t, stored.KnowledgeReferences)
	require.Equal(t, []string{"local://private-artifact"}, cleaned)
	var rows int64
	require.NoError(t, a.db.Model(&types.MessageArtifactRecord{}).Where("message_id = ?", assistant.ID).Count(&rows).Error)
	require.Equal(t, int64(1), rows, "the injected DB failure should leave the row while object cleanup still runs")
}

func TestOctoFailRevokedInboxSurfacesTransientUpdateFailure(t *testing.T) {
	t.Parallel()
	a, msg, scope, _ := completionInboxAdapter(t, nil)
	completionInboxRow(t, a, msg, scope, "reply_pending", "pending secret", false)
	require.NoError(t, a.db.Exec(
		`CREATE TRIGGER reject_transient_inbox_failed BEFORE UPDATE ON octo_message_inbox
		 WHEN NEW.state = 'failed' BEGIN SELECT RAISE(ABORT, 'temporary update failure'); END`,
	).Error)

	require.Error(t, a.failRevokedInbox(t.Context(), msg.MessageID))
	row := inboxRow(t, a, msg.MessageID)
	require.Equal(t, "reply_pending", row.State)
	require.Equal(t, "pending secret", row.Reply)

	require.NoError(t, a.db.Exec("DROP TRIGGER reject_transient_inbox_failed").Error)
	require.NoError(t, a.failRevokedInbox(t.Context(), msg.MessageID))
	row = inboxRow(t, a, msg.MessageID)
	require.Equal(t, "failed", row.State)
	require.Equal(t, "authorization_changed", row.ErrorCode)
	require.Empty(t, row.Reply)
}

func TestOctoAwaitingInputAssistantIsPreserved(t *testing.T) {
	t.Parallel()
	a, msg, scope, _ := completionInboxAdapter(t, nil)
	require.NoError(t, a.db.AutoMigrate(&types.Session{}, &types.Message{}, &types.MessageArtifactRecord{}))
	completionInboxRow(t, a, msg, scope, "processing", "", false)
	session := &types.Session{TenantID: a.tenantID}
	require.NoError(t, a.db.Create(session).Error)
	assistant := &types.Message{
		SessionID: session.ID, Role: "assistant", Content: "请确认后继续", RunState: types.MessageRunStateAwaitingInput,
		KnowledgeReferences: types.References{{ID: "chunk-await", KnowledgeID: "doc-await", KnowledgeBaseID: "kb"}},
	}
	require.NoError(t, a.db.Create(assistant).Error)
	require.NoError(t, a.db.Create(&types.MessageArtifactRecord{
		ID: "artifact-awaiting", SessionID: session.ID, MessageID: assistant.ID,
		URL: "local://awaiting-file", FileName: "awaiting.txt",
	}).Error)
	require.NoError(t, a.BindTurnAssistant(t.Context(), msg, session.ID, assistant.ID))
	var cleaned []string
	a.SetDeliveredArtifactCleaner(func(_ context.Context, _ string, artifact types.MessageArtifact) error {
		cleaned = append(cleaned, artifact.URL)
		return nil
	})

	handled, err := a.withholdInterruptedAssistant(t.Context(), msg)
	require.NoError(t, err)
	require.False(t, handled)
	var stored types.Message
	require.NoError(t, a.db.Where("id = ? AND session_id = ?", assistant.ID, session.ID).First(&stored).Error)
	require.Equal(t, types.MessageRunStateAwaitingInput, stored.RunState)
	require.False(t, stored.IsCompleted)
	require.False(t, stored.IsFallback)
	require.Equal(t, "请确认后继续", stored.Content)
	require.Len(t, stored.KnowledgeReferences, 1)
	var artifacts int64
	require.NoError(t, a.db.Model(&types.MessageArtifactRecord{}).Where("message_id = ?", assistant.ID).Count(&artifacts).Error)
	require.Equal(t, int64(1), artifacts)
	require.Empty(t, cleaned)

	var dispatched atomic.Int32
	a.recoverInbox(t.Context(), func(context.Context, *im.IncomingMessage) error {
		dispatched.Add(1)
		return nil
	})
	require.Zero(t, dispatched.Load(), "a suspended non-team prompt must not be dispatched again")
	row := inboxRow(t, a, msg.MessageID)
	require.Equal(t, "processing", row.State)
	require.Equal(t, "", row.ErrorCode)
	require.NoError(t, a.db.Where("id = ? AND session_id = ?", assistant.ID, session.ID).First(&stored).Error)
	require.Equal(t, types.MessageRunStateAwaitingInput, stored.RunState)
	require.Equal(t, "请确认后继续", stored.Content)
	require.Len(t, stored.KnowledgeReferences, 1)
	require.Equal(t, int64(1), artifacts)
	require.Empty(t, cleaned)
}

func TestOctoAwaitingInputAssistantIsWithheldWhenAuthorizationChanges(t *testing.T) {
	t.Parallel()
	for _, route := range []string{"recover", "send"} {
		t.Run(route, func(t *testing.T) {
			a, msg, scope, calls := completionInboxAdapter(t, nil)
			require.NoError(t, a.db.AutoMigrate(&types.Session{}, &types.Message{}, &types.MessageArtifactRecord{}))
			completionInboxRow(t, a, msg, scope, "processing", "", false)
			session := &types.Session{TenantID: a.tenantID}
			require.NoError(t, a.db.Create(session).Error)
			assistant := &types.Message{
				SessionID: session.ID, Role: "assistant", Content: "revoked suspended body",
				RunState:            types.MessageRunStateAwaitingInput,
				KnowledgeReferences: types.References{{ID: "chunk-secret", KnowledgeID: "doc-secret", KnowledgeBaseID: "kb"}},
			}
			require.NoError(t, a.db.Create(assistant).Error)
			require.NoError(t, a.db.Create(&types.MessageArtifactRecord{
				ID: "artifact-revoked-awaiting", SessionID: session.ID, MessageID: assistant.ID,
				URL: "local://revoked-awaiting-file", FileName: "revoked.txt",
			}).Error)
			require.NoError(t, a.BindTurnAssistant(t.Context(), msg, session.ID, assistant.ID))
			var cleaned []string
			a.SetDeliveredArtifactCleaner(func(_ context.Context, _ string, artifact types.MessageArtifact) error {
				cleaned = append(cleaned, artifact.URL)
				return nil
			})
			a.policy = func(context.Context, *im.IMChannel, *im.IncomingMessage) (*im.ExecutionScope, error) {
				return nil, im.ErrScopeDenied
			}

			if route == "recover" {
				var dispatched atomic.Int32
				a.recoverInbox(t.Context(), func(context.Context, *im.IncomingMessage) error {
					dispatched.Add(1)
					return nil
				})
				require.Zero(t, dispatched.Load())
			} else {
				err := a.SendReply(t.Context(), msg, &im.ReplyMessage{Content: "late answer", IsFinal: true})
				require.ErrorIs(t, err, im.ErrScopeDenied)
			}
			require.Zero(t, calls.Load())
			row := inboxRow(t, a, msg.MessageID)
			require.Equal(t, "failed", row.State)
			require.Equal(t, "authorization_changed", row.ErrorCode)
			var stored types.Message
			require.NoError(t, a.db.Where("id = ? AND session_id = ?", assistant.ID, session.ID).First(&stored).Error)
			require.False(t, stored.IsCompleted)
			require.True(t, stored.IsFallback)
			require.Equal(t, types.MessageRunStateFailed, stored.RunState)
			require.NotContains(t, stored.Content, "revoked suspended")
			require.Empty(t, stored.KnowledgeReferences)
			var artifacts int64
			require.NoError(t, a.db.Model(&types.MessageArtifactRecord{}).
				Where("message_id = ?", assistant.ID).Count(&artifacts).Error)
			require.Zero(t, artifacts)
			require.Equal(t, []string{"local://revoked-awaiting-file"}, cleaned)
		})
	}
}

func TestOctoTeamAwaitingInputAssistantIsWithheldWhenAuthorizationChanges(t *testing.T) {
	t.Parallel()
	for _, change := range []string{"revoked", "authority_changed"} {
		for _, route := range []string{"recover", "expire"} {
			t.Run(change+"/"+route, func(t *testing.T) {
				a, msg, scope, calls := completionInboxAdapter(t, nil)
				require.NoError(t, a.db.AutoMigrate(&types.Session{}, &types.Message{}, &types.MessageArtifactRecord{}))
				msg.Extra[teamClaimKey] = teamCardTaskID
				completionInboxRow(t, a, msg, scope, "processing", "", false)
				session := &types.Session{TenantID: a.tenantID}
				require.NoError(t, a.db.Create(session).Error)
				assistant := &types.Message{
					SessionID: session.ID, Role: "assistant", Content: "revoked suspended team body",
					RunState:            types.MessageRunStateAwaitingInput,
					KnowledgeReferences: types.References{{ID: "chunk-secret", KnowledgeID: "doc-secret", KnowledgeBaseID: "kb"}},
				}
				require.NoError(t, a.db.Create(assistant).Error)
				require.NoError(t, a.db.Create(&types.MessageArtifactRecord{
					ID: "artifact-revoked-team-awaiting", SessionID: session.ID, MessageID: assistant.ID,
					URL: "local://revoked-team-awaiting-file", FileName: "revoked.txt",
				}).Error)
				require.NoError(t, a.BindTurnAssistant(t.Context(), msg, session.ID, assistant.ID))
				var cleaned []string
				a.SetDeliveredArtifactCleaner(func(_ context.Context, _ string, artifact types.MessageArtifact) error {
					cleaned = append(cleaned, artifact.URL)
					return nil
				})
				if change == "revoked" {
					a.policy = func(context.Context, *im.IMChannel, *im.IncomingMessage) (*im.ExecutionScope, error) {
						return nil, im.ErrScopeDenied
					}
				} else {
					a.policy = func(context.Context, *im.IMChannel, *im.IncomingMessage) (*im.ExecutionScope, error) {
						return &im.ExecutionScope{
							ScopeID: scope.ScopeID, AccountID: scope.AccountID, Revision: scope.Revision,
							KnowledgeBaseIDs: []string{"replacement"},
						}, nil
					}
				}

				if route == "recover" {
					var dispatched atomic.Int32
					a.recoverInbox(t.Context(), func(context.Context, *im.IncomingMessage) error {
						dispatched.Add(1)
						return nil
					})
					require.Zero(t, dispatched.Load())
				} else {
					require.NoError(t, a.inboxQuery(t.Context(), msg.MessageID).
						UpdateColumn("updated_at", time.Now().Add(-teamLeaseDuration-time.Minute)).Error)
					a.expireTeamClaims(t.Context())
				}
				require.Zero(t, calls.Load())
				row := inboxRow(t, a, msg.MessageID)
				require.Equal(t, "failed", row.State)
				require.Equal(t, "authorization_changed", row.ErrorCode)
				var stored types.Message
				require.NoError(t, a.db.Where("id = ? AND session_id = ?", assistant.ID, session.ID).First(&stored).Error)
				require.False(t, stored.IsCompleted)
				require.True(t, stored.IsFallback)
				require.Equal(t, types.MessageRunStateFailed, stored.RunState)
				require.NotContains(t, stored.Content, "revoked suspended")
				require.Empty(t, stored.KnowledgeReferences)
				var artifacts int64
				require.NoError(t, a.db.Model(&types.MessageArtifactRecord{}).
					Where("message_id = ?", assistant.ID).Count(&artifacts).Error)
				require.Zero(t, artifacts)
				require.Equal(t, []string{"local://revoked-team-awaiting-file"}, cleaned)
			})
		}
	}
}

func TestOctoAcknowledgedReplyCrashReconcilesWithoutResend(t *testing.T) {
	t.Parallel()
	setup := func(t *testing.T, proof bool) (*Adapter, *im.IncomingMessage, *im.ExecutionScope, *atomic.Int32, *types.Session, *types.Message, *[]string) {
		t.Helper()
		a, msg, scope, calls := completionInboxAdapter(t, nil)
		require.NoError(t, a.db.AutoMigrate(
			&types.Session{}, &types.Message{}, &types.MessageArtifactRecord{},
			&types.Knowledge{}, &types.Chunk{},
		))
		completionInboxRow(t, a, msg, scope, "processing", "", proof)
		session := &types.Session{TenantID: a.tenantID}
		require.NoError(t, a.db.Create(session).Error)
		require.NoError(t, a.db.Create(&types.Knowledge{
			ID: "doc", KnowledgeBaseID: "kb", TenantID: a.tenantID, EnableStatus: "enabled",
		}).Error)
		require.NoError(t, a.db.Create(&types.Chunk{
			ID: "chunk", KnowledgeID: "doc", KnowledgeBaseID: "kb", TenantID: a.tenantID,
			Content: "current evidence", ContentRevision: 2, ChunkType: types.ChunkTypeText,
			IsEnabled: true, IndexStatus: "ready",
		}).Error)
		assistant := &types.Message{
			SessionID: session.ID, Role: "assistant", Content: "delivered answer", IsCompleted: true,
			KnowledgeReferences: types.References{{
				ID: "chunk", KnowledgeID: "doc", KnowledgeBaseID: "kb",
				Content: "current evidence", ContentRevision: 2, ChunkType: types.ChunkTypeText,
			}},
		}
		require.NoError(t, a.db.Create(assistant).Error)
		require.NoError(t, a.db.Create(&types.MessageArtifactRecord{
			ID: "artifact-ack", SessionID: session.ID, MessageID: assistant.ID,
			URL: "local://delivered", FileName: "delivered.txt",
		}).Error)
		require.NoError(t, a.BindTurnAssistant(t.Context(), msg, session.ID, assistant.ID))
		require.NoError(t, a.inboxQuery(t.Context(), msg.MessageID).Updates(map[string]any{
			"state": "reply_pending", "reply": "delivered answer", "attempts": 1, "error_code": "",
		}).Error)
		require.NoError(t, a.markPlatformAcknowledged(t.Context(), msg.MessageID, "delivered answer"))
		var cleaned []string
		a.SetDeliveredArtifactCleaner(func(_ context.Context, messageID string, artifact types.MessageArtifact) error {
			cleaned = append(cleaned, messageID+"|"+artifact.URL)
			return nil
		})
		return a, msg, scope, calls, session, assistant, &cleaned
	}
	reconcile := func(t *testing.T, via string, a *Adapter, msg *im.IncomingMessage) {
		t.Helper()
		var reruns atomic.Int32
		if via == "recover" {
			a.recoverInbox(t.Context(), func(context.Context, *im.IncomingMessage) error {
				reruns.Add(1)
				return nil
			})
		} else {
			a.retryStoredReply(t.Context(), msg, "delivered answer")
		}
		require.Zero(t, reruns.Load())
	}

	for _, via := range []string{"recover", "send_reply"} {
		t.Run(via+"/authorized", func(t *testing.T) {
			a, msg, _, calls, session, assistant, cleaned := setup(t, true)
			reconcile(t, via, a, msg)
			require.Zero(t, calls.Load(), "an ACKed reply must never be sent again")
			row := inboxRow(t, a, msg.MessageID)
			require.Equal(t, "delivered", row.State)
			require.Equal(t, "", row.ErrorCode)
			require.Equal(t, "delivered answer", row.Reply)
			var stored types.Message
			require.NoError(t, a.db.Where("id = ? AND session_id = ?", assistant.ID, session.ID).First(&stored).Error)
			require.True(t, stored.IsCompleted)
			require.False(t, stored.IsFallback)
			require.Equal(t, "delivered answer", stored.Content)
			var artifacts int64
			require.NoError(t, a.db.Model(&types.MessageArtifactRecord{}).
				Where("message_id = ? AND session_id = ?", assistant.ID, session.ID).Count(&artifacts).Error)
			require.Equal(t, int64(1), artifacts)
			require.Empty(t, *cleaned)
		})
		t.Run(via+"/authorization revoke withholds", func(t *testing.T) {
			a, msg, _, calls, session, assistant, cleaned := setup(t, true)
			a.policy = func(context.Context, *im.IMChannel, *im.IncomingMessage) (*im.ExecutionScope, error) {
				return nil, im.ErrScopeDenied
			}
			reconcile(t, via, a, msg)
			require.Zero(t, calls.Load(), "a revoked ACKed reply must not be sent again")
			row := inboxRow(t, a, msg.MessageID)
			require.Equal(t, "failed", row.State)
			require.Equal(t, "acknowledgement_revoked", row.ErrorCode)
			require.Empty(t, row.Reply)
			var stored types.Message
			require.NoError(t, a.db.Where("id = ? AND session_id = ?", assistant.ID, session.ID).First(&stored).Error)
			require.False(t, stored.IsCompleted)
			require.True(t, stored.IsFallback)
			require.NotContains(t, stored.Content, "delivered answer")
			require.Empty(t, stored.KnowledgeReferences)
			var artifacts int64
			require.NoError(t, a.db.Model(&types.MessageArtifactRecord{}).
				Where("message_id = ? AND session_id = ?", assistant.ID, session.ID).Count(&artifacts).Error)
			require.Zero(t, artifacts)
			require.Equal(t, []string{assistant.ID + "|local://delivered"}, *cleaned)
		})
		t.Run(via+"/source revoke withholds", func(t *testing.T) {
			a, msg, _, calls, session, assistant, cleaned := setup(t, true)
			require.NoError(t, a.db.Model(&types.Chunk{}).Where("id = ?", "chunk").
				Update("is_enabled", false).Error)
			reconcile(t, via, a, msg)
			require.Zero(t, calls.Load())
			row := inboxRow(t, a, msg.MessageID)
			require.Equal(t, "failed", row.State)
			require.Equal(t, "acknowledgement_withheld", row.ErrorCode)
			require.Empty(t, row.Reply)
			var stored types.Message
			require.NoError(t, a.db.Where("id = ? AND session_id = ?", assistant.ID, session.ID).First(&stored).Error)
			require.False(t, stored.IsCompleted)
			require.True(t, stored.IsFallback)
			require.NotContains(t, stored.Content, "delivered answer")
			var artifacts int64
			require.NoError(t, a.db.Model(&types.MessageArtifactRecord{}).
				Where("message_id = ? AND session_id = ?", assistant.ID, session.ID).Count(&artifacts).Error)
			require.Zero(t, artifacts)
			require.Equal(t, []string{assistant.ID + "|local://delivered"}, *cleaned)
		})
	}
}

func TestOctoAcknowledgedReplyCleanupFailureStillTerminalizesInbox(t *testing.T) {
	t.Parallel()
	setup := func(t *testing.T) (*Adapter, *im.IncomingMessage, string, string, *atomic.Int32) {
		t.Helper()
		a, msg, scope, _ := completionInboxAdapter(t, nil)
		require.NoError(t, a.db.AutoMigrate(
			&types.Session{}, &types.Message{}, &types.MessageArtifactRecord{},
			&types.Knowledge{}, &types.Chunk{},
		))
		completionInboxRow(t, a, msg, scope, "processing", "", true)
		session := &types.Session{TenantID: a.tenantID}
		require.NoError(t, a.db.Create(session).Error)
		require.NoError(t, a.db.Create(&types.Knowledge{
			ID: "doc", KnowledgeBaseID: "kb", TenantID: a.tenantID, EnableStatus: "enabled",
		}).Error)
		require.NoError(t, a.db.Create(&types.Chunk{
			ID: "chunk", KnowledgeID: "doc", KnowledgeBaseID: "kb", TenantID: a.tenantID,
			Content: "current evidence", ContentRevision: 2, ChunkType: types.ChunkTypeText,
			IsEnabled: true, IndexStatus: "ready",
		}).Error)
		assistant := &types.Message{
			SessionID: session.ID, Role: "assistant", Content: "delivered answer", IsCompleted: true,
			KnowledgeReferences: types.References{{
				ID: "chunk", KnowledgeID: "doc", KnowledgeBaseID: "kb",
				Content: "current evidence", ContentRevision: 2, ChunkType: types.ChunkTypeText,
			}},
		}
		require.NoError(t, a.db.Create(assistant).Error)
		require.NoError(t, a.db.Create(&types.MessageArtifactRecord{
			ID: "artifact-ack-cleanup", SessionID: session.ID, MessageID: assistant.ID,
			URL: "local://ack-cleanup", FileName: "cleanup.txt",
		}).Error)
		require.NoError(t, a.BindTurnAssistant(t.Context(), msg, session.ID, assistant.ID))
		require.NoError(t, a.inboxQuery(t.Context(), msg.MessageID).Updates(map[string]any{
			"state": "reply_pending", "reply": "delivered answer", "attempts": 1, "error_code": "",
		}).Error)
		require.NoError(t, a.markPlatformAcknowledged(t.Context(), msg.MessageID, "delivered answer"))
		require.NoError(t, a.db.Exec(
			`CREATE TRIGGER reject_ack_artifact_delete BEFORE DELETE ON message_artifacts
			 BEGIN SELECT RAISE(ABORT, 'blocked artifact delete'); END`,
		).Error)
		var cleanupCalls atomic.Int32
		a.SetDeliveredArtifactCleaner(func(context.Context, string, types.MessageArtifact) error {
			cleanupCalls.Add(1)
			return errors.New("object cleanup failed")
		})
		return a, msg, session.ID, assistant.ID, &cleanupCalls
	}

	for _, tc := range []struct {
		name   string
		code   string
		mutate func(*testing.T, *Adapter, *im.IncomingMessage)
	}{
		{
			name: "acknowledgement mismatch", code: "acknowledgement_mismatch",
			mutate: func(t *testing.T, a *Adapter, msg *im.IncomingMessage) {
				row := inboxRow(t, a, msg.MessageID)
				var source im.IncomingMessage
				require.NoError(t, json.Unmarshal([]byte(row.Input), &source))
				if source.Extra == nil {
					source.Extra = map[string]string{}
				}
				source.Extra[nativeAckKey] = replyAckDigest("different answer")
				raw, err := json.Marshal(&source)
				require.NoError(t, err)
				require.NoError(t, a.inboxQuery(t.Context(), msg.MessageID).Update("input", string(raw)).Error)
			},
		},
		{
			name: "authorization revoked", code: "acknowledgement_revoked",
			mutate: func(_ *testing.T, a *Adapter, _ *im.IncomingMessage) {
				a.policy = func(context.Context, *im.IMChannel, *im.IncomingMessage) (*im.ExecutionScope, error) {
					return nil, im.ErrScopeDenied
				}
			},
		},
		{
			name: "evidence revoked", code: "acknowledgement_withheld",
			mutate: func(t *testing.T, a *Adapter, _ *im.IncomingMessage) {
				require.NoError(t, a.db.Model(&types.Chunk{}).Where("id = ?", "chunk").
					Update("is_enabled", false).Error)
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, msg, sessionID, assistantID, cleanupCalls := setup(t)
			tc.mutate(t, a, msg)
			row := inboxRow(t, a, msg.MessageID)
			var source im.IncomingMessage
			require.NoError(t, json.Unmarshal([]byte(row.Input), &source))
			handled, err := a.reconcileAcknowledgedReply(t.Context(), row, &source)
			require.True(t, handled)
			require.Error(t, err)
			require.Positive(t, cleanupCalls.Load())

			row = inboxRow(t, a, msg.MessageID)
			require.Equal(t, "failed", row.State)
			require.Equal(t, tc.code, row.ErrorCode)
			require.Empty(t, row.Reply)
			var stored types.Message
			require.NoError(t, a.db.Where("id = ? AND session_id = ?", assistantID, sessionID).First(&stored).Error)
			require.False(t, stored.IsCompleted)
			require.True(t, stored.IsFallback)
			require.NotContains(t, stored.Content, "delivered answer")
			require.Empty(t, stored.KnowledgeReferences)

			before := cleanupCalls.Load()
			a.recoverInbox(t.Context(), func(context.Context, *im.IncomingMessage) error {
				t.Fatal("terminal acknowledged reply was redispatched")
				return nil
			})
			require.Equal(t, before, cleanupCalls.Load(), "a terminal inbox row must not be cleaned or replayed again")
			require.Equal(t, "failed", inboxRow(t, a, msg.MessageID).State)
		})
	}
}

func TestOctoDeliveredTeamReplyRechecksCurrentEvidence(t *testing.T) {
	t.Parallel()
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
			Content: "current evidence", ContentRevision: 2, ChunkType: types.ChunkTypeText, IsEnabled: true, IndexStatus: "ready",
		}).Error)
		refs := types.References(nil)
		if withRefs {
			registry := modelcontext.NewRegistry(true)
			registry.RegisterSearchResults([]*types.SearchResult{{
				ID: "chunk", KnowledgeID: "doc", KnowledgeBaseID: "kb", KnowledgeTitle: "Doc",
				Content: "current evidence", ContentRevision: 2, ChunkType: types.ChunkTypeText,
			}})
			answer := registry.DecodeOutputText(`Evidence. <ref id="chunk://1"/>`)
			refs = types.References(registry.CitedKnowledgeReferences(answer))
			require.Len(t, refs, 1)
			require.Equal(t, "current evidence", refs[0].Content)
			require.Equal(t, 2, refs[0].ContentRevision)
		}
		assistant := &types.Message{
			SessionID: sessionID, Role: "assistant", IsCompleted: true,
			Content: "delivered answer", KnowledgeReferences: refs,
		}
		require.NoError(t, a.db.Create(assistant).Error)
		assistantID := assistant.ID
		var stored types.Message
		require.NoError(t, a.db.Where("id = ? AND session_id = ?", assistantID, sessionID).First(&stored).Error)
		if withRefs {
			require.Len(t, stored.KnowledgeReferences, 1)
			require.Equal(t, "current evidence", stored.KnowledgeReferences[0].Content)
			require.Equal(t, 2, stored.KnowledgeReferences[0].ContentRevision)
		}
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
	t.Run("benign forward revision bump remains deliverable", func(t *testing.T) {
		a, msg, _, _ := setup(t, true)
		require.NoError(t, a.db.Model(&types.Chunk{}).Where("id = ?", "chunk").
			Update("content_revision", 3).Error)
		text, err := a.DeliveredTeamReply(t.Context(), msg.MessageID, msg)
		require.NoError(t, err)
		require.Equal(t, "delivered answer", text)
	})
	t.Run("rolled back revision is rejected", func(t *testing.T) {
		a, msg, _, _ := setup(t, true)
		require.NoError(t, a.db.Model(&types.Chunk{}).Where("id = ?", "chunk").
			Update("content_revision", 1).Error)
		_, err := a.DeliveredTeamReply(t.Context(), msg.MessageID, msg)
		require.ErrorIs(t, err, im.ErrScopeDenied)
	})
	t.Run("foreign tenant chunk is rejected", func(t *testing.T) {
		a, msg, _, _ := setup(t, true)
		require.NoError(t, a.db.Model(&types.Chunk{}).Where("id = ?", "chunk").
			Update("tenant_id", a.tenantID+1).Error)
		_, err := a.DeliveredTeamReply(t.Context(), msg.MessageID, msg)
		require.ErrorIs(t, err, im.ErrScopeDenied)
	})
	t.Run("metadata-only legacy reference fails closed", func(t *testing.T) {
		a, msg, sessionID, assistantID := setup(t, true)
		var stored types.Message
		require.NoError(t, a.db.Where("id = ? AND session_id = ?", assistantID, sessionID).First(&stored).Error)
		require.Len(t, stored.KnowledgeReferences, 1)
		stored.KnowledgeReferences[0].Content = ""
		stored.KnowledgeReferences[0].ContentRevision = 0
		require.NoError(t, a.db.Save(&stored).Error)
		_, err := a.DeliveredTeamReply(t.Context(), msg.MessageID, msg)
		require.ErrorIs(t, err, im.ErrScopeDenied)
	})
	t.Run("evidence without verifiable source fails closed", func(t *testing.T) {
		a, msg, _, _ := setup(t, false)
		_, err := a.DeliveredTeamReply(t.Context(), msg.MessageID, msg)
		require.ErrorIs(t, err, im.ErrScopeDenied)
	})
}

func TestOctoDeliveredTeamReplyTenantScopeAndWikiProof(t *testing.T) {
	t.Parallel()
	setupWiki := func(t *testing.T, page types.WikiPage, quality octobusiness.QualityTurn) (*Adapter, *im.IncomingMessage) {
		t.Helper()
		a, msg, scope, _ := completionInboxAdapter(t, nil)
		require.NoError(t, a.db.AutoMigrate(
			&types.Session{}, &types.Message{}, &types.MessageArtifactRecord{},
			&types.Knowledge{}, &types.Chunk{}, &types.WikiPage{},
		))
		scope.KnowledgeBaseIDs = []string{"kb"}
		scope.ReadIssueKnowledgeBaseIDs = []string{"issue-kb"}
		if msg.Extra == nil {
			msg.Extra = map[string]string{}
		}
		msg.Extra[teamClaimKey] = "012345abcdef"
		rawQuality, err := json.Marshal(quality)
		require.NoError(t, err)
		msg.Extra[octobusiness.QualityTurnKey] = string(rawQuality)
		completionInboxRow(t, a, msg, scope, "processing", "", false)
		session := &types.Session{TenantID: a.tenantID}
		require.NoError(t, a.db.Create(session).Error)
		if page.ID == "" {
			page.ID = "wiki-" + page.Slug
		}
		page.TenantID = a.tenantID
		require.NoError(t, a.db.Create(&page).Error)
		assistant := &types.Message{
			SessionID: session.ID, Role: "assistant", IsCompleted: true,
			Content: "wiki only delivered answer",
		}
		require.NoError(t, a.db.Create(assistant).Error)
		require.NoError(t, a.BindTurnAssistant(t.Context(), msg, session.ID, assistant.ID))
		proofCtx := event.WithCompletionEvidence(t.Context())
		event.BindCompletionEvidence(proofCtx, event.AgentCompleteData{
			RequiresEvidence: true, RecheckEvidence: func(context.Context) error { return nil },
		})
		ok, err := a.preparePendingReply(proofCtx, msg, inboxRow(t, a, msg.MessageID), "delivered answer", "")
		require.NoError(t, err)
		require.True(t, ok)
		require.NoError(t, a.inboxQuery(t.Context(), msg.MessageID).UpdateColumn("state", "delivered").Error)
		return a, msg
	}

	wikiSource := func(page types.WikiPage) octobusiness.QualitySource {
		return octobusiness.QualitySource{
			Library: "kb", WikiSlug: page.Slug, Version: page.Version,
			Digest: types.WikiContentDigest(page.Content),
		}
	}
	t.Run("current wiki-only source succeeds", func(t *testing.T) {
		page := types.WikiPage{
			KnowledgeBaseID: "kb", Slug: "guide", Title: "Guide", Status: types.WikiPageStatusPublished,
			Content: "wiki body", Version: 3,
		}
		a, msg := setupWiki(t, page, octobusiness.QualityTurn{
			Status: "retrieved", Sources: []octobusiness.QualitySource{wikiSource(page)},
		})
		text, err := a.DeliveredTeamReply(t.Context(), msg.MessageID, msg)
		require.NoError(t, err)
		require.Equal(t, "delivered answer", text)
	})
	t.Run("wiki inline ingest citations use the same reader-visible digest", func(t *testing.T) {
		page := types.WikiPage{
			KnowledgeBaseID: "kb", Slug: "guide", Title: "Guide", Status: types.WikiPageStatusPublished,
			Content: "wiki body [c001, c002]", Version: 3,
		}
		a, msg := setupWiki(t, page, octobusiness.QualityTurn{
			Status: "retrieved", Sources: []octobusiness.QualitySource{{
				Library: "kb", WikiSlug: page.Slug, Version: page.Version,
				Digest: types.WikiContentDigest("wiki body"),
			}},
		})
		text, err := a.DeliveredTeamReply(t.Context(), msg.MessageID, msg)
		require.NoError(t, err)
		require.Equal(t, "delivered answer", text)
	})
	t.Run("wiki-only source missing digest cannot bypass", func(t *testing.T) {
		page := types.WikiPage{
			KnowledgeBaseID: "kb", Slug: "guide", Title: "Guide", Status: types.WikiPageStatusPublished,
			Content: "wiki body", Version: 3,
		}
		a, msg := setupWiki(t, page, octobusiness.QualityTurn{
			Status: "retrieved", Sources: []octobusiness.QualitySource{{Library: "kb", WikiSlug: "guide"}},
		})
		_, err := a.DeliveredTeamReply(t.Context(), msg.MessageID, msg)
		require.ErrorIs(t, err, im.ErrScopeDenied)
	})
	for _, tc := range []struct {
		name    string
		allowed bool
		mutate  func(*types.WikiPage)
	}{
		{"changed wiki content remains deliverable", true, func(p *types.WikiPage) { p.Content = "edited wiki body" }},
		{"changed wiki version remains deliverable", true, func(p *types.WikiPage) { p.Version++ }},
		{"archived wiki page", false, func(p *types.WikiPage) { p.Status = types.WikiPageStatusArchived }},
		{"foreign tenant wiki page", false, func(p *types.WikiPage) { p.TenantID++ }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			page := types.WikiPage{
				KnowledgeBaseID: "kb", Slug: "guide", Title: "Guide", Status: types.WikiPageStatusPublished,
				Content: "wiki body", Version: 3,
			}
			a, msg := setupWiki(t, page, octobusiness.QualityTurn{
				Status: "retrieved", Sources: []octobusiness.QualitySource{wikiSource(page)},
			})
			var stored types.WikiPage
			require.NoError(t, a.db.Where("slug = ?", "guide").First(&stored).Error)
			tc.mutate(&stored)
			require.NoError(t, a.db.Save(&stored).Error)
			text, err := a.DeliveredTeamReply(t.Context(), msg.MessageID, msg)
			if tc.allowed {
				require.NoError(t, err)
				require.Equal(t, "delivered answer", text)
			} else {
				require.ErrorIs(t, err, im.ErrScopeDenied)
			}
		})
	}
	t.Run("unpublished wiki page is rejected while historical source_ref disable does not block published wiki", func(t *testing.T) {
		a, msg, _, _ := completionInboxAdapter(t, nil)
		require.NoError(t, a.db.AutoMigrate(
			&types.Session{}, &types.Message{}, &types.MessageArtifactRecord{},
			&types.Knowledge{}, &types.Chunk{}, &types.WikiPage{},
		))
		scope := &im.ExecutionScope{ScopeID: "scope", AccountID: "account", Revision: "r1", KnowledgeBaseIDs: []string{"kb"}}
		a.policy = func(context.Context, *im.IMChannel, *im.IncomingMessage) (*im.ExecutionScope, error) {
			return scope, nil
		}
		if msg.Extra == nil {
			msg.Extra = map[string]string{}
		}
		msg.Extra[teamClaimKey] = "012345abcdef"
		sourceDoc := &types.Knowledge{
			ID: "wiki-source", TenantID: a.tenantID, KnowledgeBaseID: "kb",
			EnableStatus: "enabled", ParseStatus: types.ParseStatusCompleted,
		}
		require.NoError(t, a.db.Create(sourceDoc).Error)
		page := types.WikiPage{
			ID: "wiki-revoked", TenantID: a.tenantID, KnowledgeBaseID: "kb", Slug: "guide", Title: "Guide",
			Status: types.WikiPageStatusPublished, Content: "wiki body", Version: 3,
			SourceRefs: types.StringArray{"wiki-source"},
		}
		require.NoError(t, a.db.Create(&page).Error)
		quality, err := json.Marshal(octobusiness.QualityTurn{
			Status: "retrieved", Sources: []octobusiness.QualitySource{wikiSource(page)},
		})
		require.NoError(t, err)
		msg.Extra[octobusiness.QualityTurnKey] = string(quality)
		completionInboxRow(t, a, msg, scope, "processing", "", false)
		session := &types.Session{TenantID: a.tenantID}
		require.NoError(t, a.db.Create(session).Error)
		assistant := &types.Message{SessionID: session.ID, Role: "assistant", IsCompleted: true, Content: "wiki only delivered answer"}
		require.NoError(t, a.db.Create(assistant).Error)
		require.NoError(t, a.BindTurnAssistant(t.Context(), msg, session.ID, assistant.ID))
		proofCtx := event.WithCompletionEvidence(t.Context())
		event.BindCompletionEvidence(proofCtx, event.AgentCompleteData{
			RequiresEvidence: true, RecheckEvidence: func(context.Context) error { return nil },
		})
		ok, err := a.preparePendingReply(proofCtx, msg, inboxRow(t, a, msg.MessageID), "delivered answer", "")
		require.NoError(t, err)
		require.True(t, ok)
		require.NoError(t, a.inboxQuery(t.Context(), msg.MessageID).UpdateColumn("state", "delivered").Error)
		require.NoError(t, a.db.Model(&types.Knowledge{}).Where("id = ?", "wiki-source").
			Update("enable_status", "disabled").Error)
		text, err := a.DeliveredTeamReply(t.Context(), msg.MessageID, msg)
		require.NoError(t, err)
		require.Equal(t, "delivered answer", text)
		require.NoError(t, a.db.Model(&types.WikiPage{}).Where("id = ?", "wiki-revoked").
			Update("status", types.WikiPageStatusDraft).Error)
		_, err = a.DeliveredTeamReply(t.Context(), msg.MessageID, msg)
		require.ErrorIs(t, err, im.ErrScopeDenied)
	})
	t.Run("issue knowledge base scope is accepted and tenant is enforced", func(t *testing.T) {
		a, msg, scope, _ := completionInboxAdapter(t, nil)
		require.NoError(t, a.db.AutoMigrate(
			&types.Session{}, &types.Message{}, &types.MessageArtifactRecord{}, &types.Knowledge{}, &types.Chunk{},
		))
		scope.KnowledgeBaseIDs = nil
		scope.ManageKnowledgeBaseIDs = []string{"kb"}
		scope.ReadIssueKnowledgeBaseIDs = []string{"issue-kb"}
		a.policy = func(context.Context, *im.IMChannel, *im.IncomingMessage) (*im.ExecutionScope, error) {
			return scope, nil
		}
		if msg.Extra == nil {
			msg.Extra = map[string]string{}
		}
		msg.Extra[teamClaimKey] = "012345abcdef"
		completionInboxRow(t, a, msg, scope, "processing", "", false)
		session := &types.Session{TenantID: a.tenantID}
		require.NoError(t, a.db.Create(session).Error)
		require.NoError(t, a.db.Create(&types.Knowledge{
			ID: "issue-doc", KnowledgeBaseID: "issue-kb", TenantID: a.tenantID, EnableStatus: "enabled",
		}).Error)
		require.NoError(t, a.db.Create(&types.Chunk{
			ID: "issue-chunk", KnowledgeID: "issue-doc", KnowledgeBaseID: "issue-kb", TenantID: a.tenantID,
			Content: "issue evidence", ContentRevision: 1, ChunkType: types.ChunkTypeText, IsEnabled: true, IndexStatus: "ready",
		}).Error)
		refs := types.References{{
			ID: "issue-chunk", KnowledgeID: "issue-doc", KnowledgeBaseID: "issue-kb",
			Content: "issue evidence", ContentRevision: 1, ChunkType: types.ChunkTypeText,
		}}
		assistant := &types.Message{
			SessionID: session.ID, Role: "assistant", IsCompleted: true,
			Content: "delivered answer", KnowledgeReferences: refs,
		}
		require.NoError(t, a.db.Create(assistant).Error)
		require.NoError(t, a.BindTurnAssistant(t.Context(), msg, session.ID, assistant.ID))
		proofCtx := event.WithCompletionEvidence(t.Context())
		event.BindCompletionEvidence(proofCtx, event.AgentCompleteData{
			RequiresEvidence: true, RecheckEvidence: func(context.Context) error { return nil },
		})
		ok, err := a.preparePendingReply(proofCtx, msg, inboxRow(t, a, msg.MessageID), "delivered answer", "")
		require.NoError(t, err)
		require.True(t, ok)
		require.NoError(t, a.inboxQuery(t.Context(), msg.MessageID).UpdateColumn("state", "delivered").Error)
		_, err = a.DeliveredTeamReply(t.Context(), msg.MessageID, msg)
		require.NoError(t, err)
		require.NoError(t, a.db.Model(&types.Knowledge{}).Where("id = ?", "issue-doc").Update("tenant_id", a.tenantID+1).Error)
		_, err = a.DeliveredTeamReply(t.Context(), msg.MessageID, msg)
		require.ErrorIs(t, err, im.ErrScopeDenied)
	})
}

func deliveredPDFProofFixture(t *testing.T) (*Adapter, *im.IncomingMessage, *im.ExecutionScope, string, string) {
	t.Helper()
	a, msg, scope, _ := completionInboxAdapter(t, nil)
	require.NoError(t, a.db.AutoMigrate(
		&types.Session{}, &types.Message{}, &types.MessageArtifactRecord{},
		&types.Knowledge{}, &types.StoredResource{}, &types.ResourceBinding{},
	))
	require.NoError(t, a.db.Exec(`CREATE TABLE knowledge_bases (
		im_visibility TEXT NOT NULL DEFAULT 'restricted',
		id TEXT PRIMARY KEY, tenant_id INTEGER, type TEXT, is_temporary BOOLEAN, deleted_at DATETIME
	)`).Error)
	require.NoError(t, a.db.Exec(`CREATE TABLE octo_open_knowledge_files (
		tenant_id INTEGER, policy_revision TEXT, knowledge_base_id TEXT, knowledge_id TEXT,
		name TEXT, resource_id TEXT, revision TEXT, sha256 TEXT
	)`).Error)
	require.NoError(t, a.db.Exec(`INSERT INTO knowledge_bases(id,tenant_id,type,is_temporary,deleted_at) VALUES ('kb', ?, 'document', false, NULL)`, a.tenantID).Error)

	const handle = "AbCdEfGhIjKlMnOpQrStUv"
	content := []byte("%PDF-1.7 approved team deck")
	sum := sha256.Sum256(content)
	digest := hex.EncodeToString(sum[:])
	updatedAt := time.Now().UTC().Truncate(time.Second)
	resource := &types.StoredResource{
		ID: "res-pdf-proof", Handle: handle, TenantID: a.tenantID, Provider: "local",
		PhysicalPath: "local://approved-team.pdf", LocationHash: "location-proof",
		Kind: "file", OriginalName: "deck.pdf", Size: int64(len(content)), ContentHash: digest,
		Lifecycle: types.ResourceLifecyclePersistent, State: types.ResourceStateActive, UpdatedAt: updatedAt,
	}
	require.NoError(t, a.db.Create(resource).Error)
	require.NoError(t, a.db.Create(&types.ResourceBinding{
		ResourceID: resource.ID, TenantID: a.tenantID, OwnerType: types.ResourceOwnerKnowledge,
		OwnerID: "doc-pdf-proof", Relation: types.ResourceRelationSourceFile,
	}).Error)
	require.NoError(t, a.db.Create(&types.Knowledge{
		ID: "doc-pdf-proof", TenantID: a.tenantID, KnowledgeBaseID: "kb", Title: "deck.pdf",
		Type: "file", ParseStatus: types.ParseStatusCompleted, EnableStatus: "enabled",
		FileName: "deck.pdf", FileType: "pdf", FilePath: types.BuildResourcePath(handle),
		FileSize: int64(len(content)), FileHash: digest, UpdatedAt: updatedAt,
	}).Error)
	var liveDoc types.Knowledge
	require.NoError(t, a.db.Where("id = ?", "doc-pdf-proof").First(&liveDoc).Error)
	var liveResource types.StoredResource
	require.NoError(t, a.db.Where("id = ?", resource.ID).First(&liveResource).Error)
	version := types.KnowledgeDistributionFingerprint(&liveDoc)
	revisionRaw, err := json.Marshal([]any{
		version, liveResource.ID, liveResource.LocationHash, liveResource.Size,
		liveResource.UpdatedAt.UTC().UnixMicro(),
	})
	require.NoError(t, err)
	revisionSum := sha256.Sum256(revisionRaw)
	openRevision := hex.EncodeToString(revisionSum[:])
	require.NoError(t, a.db.Exec(`INSERT INTO octo_open_knowledge_files VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		a.tenantID, "policy", "kb", liveDoc.ID, liveDoc.FileName, liveResource.ID, openRevision, digest).Error)
	approved, err := octointegration.NewStore(a.db).CheckOpenOriginal(
		t.Context(), a.tenantID, "policy", "kb", liveDoc.ID, liveDoc.FilePath,
	)
	require.NoError(t, err)
	require.Equal(t, digest, approved)
	scope.OpenOriginals = "policy"
	scope.Revision = "r1:open:policy"
	if msg.Extra == nil {
		msg.Extra = map[string]string{}
	}
	msg.Extra[teamClaimKey] = teamCardTaskID
	quality := octobusiness.QualityTurn{
		Status: "retrieved",
		Sources: []octobusiness.QualitySource{{
			Library: "kb", DocumentID: liveDoc.ID, DocumentVersion: version,
			DocumentDigest: digest, DocumentPages: "1,2",
		}},
	}
	rawQuality, err := json.Marshal(quality)
	require.NoError(t, err)
	return a, msg, scope, string(rawQuality), digest
}

func prepareDeliveredProofReply(
	t *testing.T, a *Adapter, msg *im.IncomingMessage, scope *im.ExecutionScope, quality string,
) (*types.Session, *types.Message) {
	t.Helper()
	completionInboxRow(t, a, msg, scope, "processing", "", false)
	session := &types.Session{TenantID: a.tenantID}
	require.NoError(t, a.db.Create(session).Error)
	assistant := &types.Message{
		SessionID: session.ID, Role: "assistant", IsCompleted: true,
		Content: "PDF-only delivered answer",
	}
	require.NoError(t, a.db.Create(assistant).Error)
	require.NoError(t, a.BindTurnAssistant(t.Context(), msg, session.ID, assistant.ID))
	proofCtx := event.WithCompletionEvidence(t.Context())
	event.BindCompletionEvidence(proofCtx, event.AgentCompleteData{
		RequiresEvidence: true, RecheckEvidence: func(context.Context) error { return nil },
	})
	ok, err := a.preparePendingReply(proofCtx, msg, inboxRow(t, a, msg.MessageID), "PDF-only delivered answer", quality)
	require.NoError(t, err)
	require.True(t, ok)
	return session, assistant
}

func TestOctoDeliveredTeamReplyPDFOnlyProofAndAckRecovery(t *testing.T) {
	t.Parallel()
	t.Run("follow-up accepts current OpenOriginals PDF proof", func(t *testing.T) {
		a, msg, scope, quality, _ := deliveredPDFProofFixture(t)
		_, _ = prepareDeliveredProofReply(t, a, msg, scope, quality)
		require.NoError(t, a.inboxQuery(t.Context(), msg.MessageID).UpdateColumn("state", "delivered").Error)
		text, err := a.DeliveredTeamReply(t.Context(), msg.MessageID, msg)
		require.NoError(t, err)
		require.Equal(t, "PDF-only delivered answer", text)
	})
	for _, tc := range []struct {
		name   string
		mutate func(*testing.T, *Adapter)
	}{
		{"changed document version", func(t *testing.T, a *Adapter) {
			require.NoError(t, a.db.Model(&types.Knowledge{}).Where("id = ?", "doc-pdf-proof").
				Update("octo_content_revision", 2).Error)
		}},
		{"disabled document", func(t *testing.T, a *Adapter) {
			require.NoError(t, a.db.Model(&types.Knowledge{}).Where("id = ?", "doc-pdf-proof").
				Update("enable_status", "disabled").Error)
		}},
		{"revoked OpenOriginals approval", func(t *testing.T, a *Adapter) {
			require.NoError(t, a.db.Exec("DELETE FROM octo_open_knowledge_files").Error)
		}},
	} {
		t.Run("follow-up rejects "+tc.name, func(t *testing.T) {
			a, msg, scope, quality, _ := deliveredPDFProofFixture(t)
			_, _ = prepareDeliveredProofReply(t, a, msg, scope, quality)
			require.NoError(t, a.inboxQuery(t.Context(), msg.MessageID).UpdateColumn("state", "delivered").Error)
			tc.mutate(t, a)
			_, err := a.DeliveredTeamReply(t.Context(), msg.MessageID, msg)
			require.ErrorIs(t, err, im.ErrScopeDenied)
		})
	}
	t.Run("ACK recovery keeps current PDF proof without resend", func(t *testing.T) {
		a, msg, scope, quality, _ := deliveredPDFProofFixture(t)
		_, _ = prepareDeliveredProofReply(t, a, msg, scope, quality)
		require.NoError(t, a.markPlatformAcknowledged(t.Context(), msg.MessageID, "PDF-only delivered answer"))
		a.recoverInbox(t.Context(), func(context.Context, *im.IncomingMessage) error {
			return errors.New("ACK recovery must not dispatch")
		})
		row := inboxRow(t, a, msg.MessageID)
		require.Equal(t, "delivered", row.State)
		require.Equal(t, "", row.ErrorCode)
	})
	t.Run("ACK recovery with revoked PDF proof withholds answer", func(t *testing.T) {
		a, msg, scope, quality, _ := deliveredPDFProofFixture(t)
		session, assistant := prepareDeliveredProofReply(t, a, msg, scope, quality)
		require.NoError(t, a.markPlatformAcknowledged(t.Context(), msg.MessageID, "PDF-only delivered answer"))
		require.NoError(t, a.db.Exec("DELETE FROM octo_open_knowledge_files").Error)
		a.recoverInbox(t.Context(), func(context.Context, *im.IncomingMessage) error {
			return errors.New("ACK recovery must not dispatch")
		})
		row := inboxRow(t, a, msg.MessageID)
		require.Equal(t, "failed", row.State)
		require.Equal(t, "acknowledgement_withheld", row.ErrorCode)
		var stored types.Message
		require.NoError(t, a.db.Where("id = ? AND session_id = ?", assistant.ID, session.ID).First(&stored).Error)
		require.False(t, stored.IsCompleted)
		require.True(t, stored.IsFallback)
		require.NotContains(t, stored.Content, "PDF-only delivered")
	})
}

func TestOctoDirectAndSingleAgentWikiProofACKRecovery(t *testing.T) {
	t.Parallel()
	for _, chatType := range []im.ChatType{im.ChatTypeDirect, im.ChatTypeGroup} {
		t.Run(string(chatType), func(t *testing.T) {
			for _, revoked := range []bool{false, true} {
				name := "current"
				if revoked {
					name = "revoked"
				}
				t.Run(name, func(t *testing.T) {
					a, msg, scope, _ := completionInboxAdapter(t, nil)
					require.NoError(t, a.db.AutoMigrate(
						&types.Session{}, &types.Message{}, &types.MessageArtifactRecord{},
						&types.Knowledge{}, &types.WikiPage{},
					))
					msg.ChatType = chatType
					delete(msg.Extra, teamClaimKey)
					scope.KnowledgeBaseIDs = []string{"kb"}
					page := types.WikiPage{
						ID: "wiki-single", TenantID: a.tenantID, KnowledgeBaseID: "kb",
						Slug: "guide", Title: "Guide", Status: types.WikiPageStatusPublished,
						Content: "wiki body", Version: 3,
					}
					require.NoError(t, a.db.Create(&page).Error)
					quality := octobusiness.QualityTurn{
						Status: "retrieved",
						Sources: []octobusiness.QualitySource{{
							Library: "kb", WikiSlug: page.Slug, Version: page.Version,
							Digest: types.WikiContentDigest(page.Content),
						}},
					}
					rawQuality, err := json.Marshal(quality)
					require.NoError(t, err)
					completionInboxRow(t, a, msg, scope, "processing", "", false)
					session := &types.Session{TenantID: a.tenantID}
					require.NoError(t, a.db.Create(session).Error)
					assistant := &types.Message{
						SessionID: session.ID, Role: "assistant", IsCompleted: true,
						Content: "wiki-only single agent answer",
					}
					require.NoError(t, a.db.Create(assistant).Error)
					require.NoError(t, a.BindTurnAssistant(t.Context(), msg, session.ID, assistant.ID))
					proofCtx := event.WithCompletionEvidence(t.Context())
					event.BindCompletionEvidence(proofCtx, event.AgentCompleteData{
						RequiresEvidence: true, RecheckEvidence: func(context.Context) error { return nil },
					})
					ok, err := a.preparePendingReply(
						proofCtx, msg, inboxRow(t, a, msg.MessageID), "wiki-only single agent answer", string(rawQuality),
					)
					require.NoError(t, err)
					require.True(t, ok)
					pending := inboxRow(t, a, msg.MessageID)
					require.Contains(t, pending.Input, octobusiness.QualityTurnKey,
						"evidence proof must persist for direct and single-Agent ACK recovery")
					if revoked {
						require.NoError(t, a.db.Model(&types.WikiPage{}).Where("id = ?", page.ID).
							Update("status", types.WikiPageStatusDraft).Error)
					}
					require.NoError(t, a.markPlatformAcknowledged(
						t.Context(), msg.MessageID, "wiki-only single agent answer",
					))
					a.recoverInbox(t.Context(), func(context.Context, *im.IncomingMessage) error {
						return errors.New("ACK recovery must not dispatch")
					})
					row := inboxRow(t, a, msg.MessageID)
					var stored types.Message
					require.NoError(t, a.db.Where("id = ? AND session_id = ?", assistant.ID, session.ID).First(&stored).Error)
					if revoked {
						require.Equal(t, "failed", row.State)
						require.Equal(t, "acknowledgement_withheld", row.ErrorCode)
						require.False(t, stored.IsCompleted)
						require.NotContains(t, stored.Content, "wiki-only single agent")
					} else {
						require.Equal(t, "delivered", row.State)
						require.True(t, stored.IsCompleted)
						require.Equal(t, "wiki-only single agent answer", stored.Content)
					}
				})
			}
		})
	}
}

func TestOctoDeliveredTeamReplyAcceptsOnlyDeterministicIMTextProjection(t *testing.T) {
	t.Parallel()
	const rawContent = "allowed ![private](resource://hidden)\n> **Image text (OCR):** secret"
	run := func(t *testing.T, referenceContent string, project bool) (*Adapter, *im.IncomingMessage, string) {
		t.Helper()
		a, msg, scope, _ := completionInboxAdapter(t, nil)
		require.NoError(t, a.db.AutoMigrate(
			&types.Session{}, &types.Message{}, &types.MessageArtifactRecord{},
			&types.Knowledge{}, &types.Chunk{},
		))
		if msg.Extra == nil {
			msg.Extra = map[string]string{}
		}
		msg.Extra[teamClaimKey] = "012345abcdef"
		completionInboxRow(t, a, msg, scope, "processing", "", false)
		session := &types.Session{TenantID: a.tenantID}
		require.NoError(t, a.db.Create(session).Error)
		doc := types.Knowledge{
			ID: "doc", KnowledgeBaseID: "kb", TenantID: a.tenantID, EnableStatus: "enabled",
		}
		require.NoError(t, a.db.Create(&doc).Error)
		chunk := types.Chunk{
			ID: "chunk", KnowledgeID: "doc", KnowledgeBaseID: "kb", TenantID: a.tenantID,
			Content: rawContent, ContentRevision: 4, ChunkType: types.ChunkTypeText,
			IsEnabled: true, IndexStatus: "ready",
		}
		require.NoError(t, a.db.Create(&chunk).Error)
		if project {
			var ok bool
			referenceContent, ok = agenttools.IMTextProjectionContent(&doc, &chunk)
			require.True(t, ok)
		}
		registry := modelcontext.NewRegistry(true)
		registry.RegisterSearchResults([]*types.SearchResult{{
			ID: chunk.ID, KnowledgeID: doc.ID, KnowledgeBaseID: doc.KnowledgeBaseID,
			KnowledgeTitle: "Doc", Content: referenceContent, ContentRevision: chunk.ContentRevision,
			ChunkType: string(chunk.ChunkType),
		}})
		answer := registry.DecodeOutputText(`Projected evidence. <ref id="chunk://1"/>`)
		refs := types.References(registry.CitedKnowledgeReferences(answer))
		require.Len(t, refs, 1)
		require.Equal(t, referenceContent, refs[0].Content)
		require.Equal(t, chunk.ContentRevision, refs[0].ContentRevision)
		assistant := &types.Message{
			SessionID: session.ID, Role: "assistant", IsCompleted: true,
			Content: "projected answer", KnowledgeReferences: refs,
		}
		require.NoError(t, a.db.Create(assistant).Error)
		require.NoError(t, a.BindTurnAssistant(t.Context(), msg, session.ID, assistant.ID))
		proofCtx := event.WithCompletionEvidence(t.Context())
		event.BindCompletionEvidence(proofCtx, event.AgentCompleteData{
			RequiresEvidence: true, RecheckEvidence: func(context.Context) error { return nil },
		})
		ok, err := a.preparePendingReply(proofCtx, msg, inboxRow(t, a, msg.MessageID), "projected answer", "")
		require.NoError(t, err)
		require.True(t, ok)
		require.NoError(t, a.inboxQuery(t.Context(), msg.MessageID).UpdateColumn("state", "delivered").Error)
		return a, msg, assistant.ID
	}

	t.Run("deterministic projection", func(t *testing.T) {
		a, msg, _ := run(t, "", true)
		text, err := a.DeliveredTeamReply(t.Context(), msg.MessageID, msg)
		require.NoError(t, err)
		require.Equal(t, "projected answer", text)
	})
	t.Run("raw chunk remains accepted", func(t *testing.T) {
		a, msg, _ := run(t, rawContent, false)
		_, err := a.DeliveredTeamReply(t.Context(), msg.MessageID, msg)
		require.NoError(t, err)
	})
	t.Run("disabled parent doc rejected", func(t *testing.T) {
		a, msg, _ := run(t, rawContent, false)
		require.NoError(t, a.db.Model(&types.Knowledge{}).Where("id = ?", "doc").Update("enable_status", "disabled").Error)
		_, err := a.DeliveredTeamReply(t.Context(), msg.MessageID, msg)
		require.ErrorIs(t, err, im.ErrScopeDenied)
	})
}
