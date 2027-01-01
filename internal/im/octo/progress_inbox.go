package octo

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/Tencent/WeKnora/internal/event"
	"github.com/Tencent/WeKnora/internal/im"
	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/octobusiness"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/google/uuid"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"
)

// The progress card and answer evidence both extend inbox.input. The column
// is TEXT on both PostgreSQL and SQLite. Compare the actual bytes instead of
// relying on SELECT FOR UPDATE (ignored by SQLite) or a timestamp touched
// by delivery retries. SQL logs must not include the message or reply.
func (a *Adapter) updateInboxSnapshot(ctx context.Context, id string, saved Inbox, fields map[string]any) (bool, error) {
	query := a.inboxQuery(ctx, id).Session(&gorm.Session{Logger: gormlogger.Discard}).
		Where("state = ? AND attempts = ?", saved.State, saved.Attempts)
	if _, writesInput := fields["input"]; writesInput || saved.State == "processing" {
		query = query.Where("input = ?", saved.Input)
	}
	res := query.UpdateColumns(fields)
	return res.RowsAffected == 1, res.Error
}

func (a *Adapter) preparePendingReply(ctx context.Context, in *im.IncomingMessage, saved Inbox, text, evidence string) (bool, error) {
	return a.preparePlannedReply(ctx, in, saved, text, evidence, 0, "")
}

const (
	completionProofKey = "octo_reply_requires_source_proof"
	replySendRejected  = "send_rejected"
	nativeAckKey       = "octo_platform_ack_v1"
)

func replyAckDigest(reply string) string {
	sum := sha256.Sum256([]byte(reply))
	return hex.EncodeToString(sum[:])
}

// inboxAckDigest returns the effective platform acknowledgement digest from the
// hot column, falling back to nativeAckKey in input JSON for legacy rows. If
// both are present and disagree, it fails closed (valid=false).
func inboxAckDigest(row Inbox, source *im.IncomingMessage) (string, bool) {
	col := row.AckDigest
	var legacy string
	if source != nil && source.Extra != nil {
		legacy = source.Extra[nativeAckKey]
	}
	if col != "" && legacy != "" && col != legacy {
		return "", false
	}
	if col != "" {
		return col, true
	}
	return legacy, true
}

// markPlatformAcknowledged records the platform's successful write before the
// local completion hook runs. If the process dies before the Inbox becomes
// delivered, recovery reconciles this proof instead of resending or withholding
// an answer that was already acknowledged by the platform.
func (a *Adapter) markPlatformAcknowledged(ctx context.Context, id, reply string) error {
	if a == nil || a.db == nil || id == "" || strings.TrimSpace(reply) == "" {
		return nil
	}
	expected := replyAckDigest(reply)
	for range 4 {
		var row Inbox
		if err := a.inboxQuery(ctx, id).Where("state = ?", "reply_pending").First(&row).Error; err != nil {
			return err
		}
		if row.Reply != reply {
			return im.ErrScopeDenied
		}
		var source im.IncomingMessage
		if json.Unmarshal([]byte(row.Input), &source) != nil || source.MessageID != id {
			return im.ErrScopeDenied
		}
		if source.Extra == nil {
			source.Extra = map[string]string{}
		}
		existing, valid := inboxAckDigest(row, &source)
		if !valid {
			return im.ErrScopeDenied
		}
		if existing != "" {
			if existing == expected {
				if row.AckDigest == "" {
					_ = a.inboxQuery(ctx, id).Where("state = ? AND ack_digest = ''", "reply_pending").
						UpdateColumn("ack_digest", expected).Error
				}
				return nil
			}
			return im.ErrScopeDenied
		}
		source.Extra[nativeAckKey] = expected
		raw, err := json.Marshal(&source)
		if err != nil {
			return err
		}
		ok, err := a.updateInboxSnapshot(ctx, id, row, map[string]any{
			"input":      string(raw),
			"ack_digest": expected,
			"updated_at": time.Now(),
		})
		if err != nil {
			return err
		}
		if ok {
			return nil
		}
	}
	return errors.New("octo acknowledgement metadata changed repeatedly")
}

// reconcileAcknowledgedReply recovers the only safe intermediate state after a
// crash between platform ACK and the delivered update. It never sends again:
// a completed local answer is preserved, while an incomplete/partial answer is
// withheld fail-closed. A missing or mismatched proof is not treated as ACKed.
func (a *Adapter) reconcileAcknowledgedReply(ctx context.Context, row Inbox, source *im.IncomingMessage) (bool, error) {
	if a == nil || a.db == nil || row.State != "reply_pending" || source == nil {
		return false, nil
	}
	ack, valid := inboxAckDigest(row, source)
	if !valid {
		return a.rejectAcknowledgedReply(ctx, row, source, "acknowledgement_mismatch")
	}
	if ack == "" {
		return false, nil
	}
	if row.Reply == "" || ack != replyAckDigest(row.Reply) {
		return a.rejectAcknowledgedReply(ctx, row, source, "acknowledgement_mismatch")
	}
	scope, authErr := a.AuthorizeExecution(ctx, nil, source)
	if authErr != nil || !permitsReply(row.Authority, scope) {
		return a.rejectAcknowledgedReply(ctx, row, source, "acknowledgement_revoked")
	}
	keep, err := a.reconcileAcknowledgedAssistant(ctx, source, scope)
	if err != nil {
		return false, err
	}
	if !keep {
		return a.rejectAcknowledgedReply(ctx, row, source, "acknowledgement_withheld")
	}
	result := a.inboxQuery(ctx, row.MessageID).
		Where("state = ? AND attempts = ? AND reply = ?", "reply_pending", row.Attempts, row.Reply).
		Updates(map[string]any{"state": "delivered", "error_code": "", "updated_at": time.Now()})
	if result.Error != nil {
		return false, result.Error
	}
	if result.RowsAffected == 1 {
		return true, nil
	}
	var current Inbox
	if err := a.inboxQuery(ctx, row.MessageID).First(&current).Error; err != nil {
		return false, err
	}
	return current.State == "delivered", nil
}

// rejectAcknowledgedReply always clears the durable pending reply, even when
// cleanup of the server-bound assistant or its artifacts returns an error.
// Cleanup errors are returned for logging while the inbox remains terminal, so
// a later recovery cannot resend the revoked or unproven content.
func (a *Adapter) rejectAcknowledgedReply(
	ctx context.Context, row Inbox, source *im.IncomingMessage, code string,
) (bool, error) {
	if a == nil || a.db == nil {
		return false, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	var errs []error
	if _, err := a.withholdRevokedAssistant(cleanupCtx, source); err != nil {
		errs = append(errs, err)
	}
	result := a.inboxQuery(cleanupCtx, row.MessageID).
		Where("state = ? AND attempts = ? AND reply = ?", "reply_pending", row.Attempts, row.Reply).
		Updates(map[string]any{
			"state": "failed", "error_code": code, "reply": "", "updated_at": time.Now(),
		})
	if result.Error != nil {
		errs = append(errs, result.Error)
		return false, errors.Join(errs...)
	}
	if result.RowsAffected == 1 {
		return true, errors.Join(errs...)
	}
	var current Inbox
	if err := a.inboxQuery(cleanupCtx, row.MessageID).First(&current).Error; err != nil {
		errs = append(errs, err)
		return false, errors.Join(errs...)
	}
	if current.State == "failed" || current.State == "delivered" {
		return true, errors.Join(errs...)
	}
	errs = append(errs, errors.New("acknowledged reply state changed before withholding completed"))
	return false, errors.Join(errs...)
}

func (a *Adapter) reconcileAcknowledgedAssistant(
	ctx context.Context, source *im.IncomingMessage, scope *im.ExecutionScope,
) (bool, error) {
	assistantID, sessionID := source.Extra[turnAssistantKey], source.Extra[turnSessionKey]
	if assistantID == "" || sessionID == "" || uuid.Validate(assistantID) != nil {
		return true, nil
	}
	var record types.Message
	err := a.db.WithContext(ctx).Where("id = ? AND session_id = ? AND role = ?", assistantID, sessionID, "assistant").
		First(&record).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	if record.IsCompleted || record.IsFallback || record.RunState == types.MessageRunStateFailed ||
		record.RunState == types.MessageRunStateCancelled || record.RunState == types.MessageRunStateAwaitingInput {
		if a.acknowledgedAssistantNeedsEvidenceCheck(source, &record) {
			if err := a.verifyDeliveredTeamEvidence(ctx, source, scope); err != nil {
				return false, nil
			}
		}
		return true, nil
	}
	return false, nil
}

func (a *Adapter) acknowledgedAssistantNeedsEvidenceCheck(
	source *im.IncomingMessage, record *types.Message,
) bool {
	if source == nil || record == nil {
		return true
	}
	if source.Extra[completionProofKey] != "" || len(record.KnowledgeReferences) > 0 {
		return true
	}
	if raw := source.Extra[octobusiness.QualityTurnKey]; raw != "" {
		var quality octobusiness.QualityTurn
		if json.Unmarshal([]byte(raw), &quality) != nil || quality.Truncated || len(quality.Sources) > 0 {
			return true
		}
	}
	return false
}

type replyRetryProof struct {
	messageID string
	digest    [sha256.Size]byte
}

func hasReplyRetryProof(ctx context.Context, messageID, reply string) bool {
	st := octoTurnStateFromContext(ctx)
	if st == nil || st.replyRetryProof == nil {
		return false
	}
	proof := st.replyRetryProof
	return proof.messageID == messageID && proof.digest == sha256.Sum256([]byte(reply))
}

// AuthorizePendingReplyRetry mints a process-local retry ticket only after a
// fresh live source proof and the current native execution scope both pass,
// and the stored pending row records a definite rejected write. Unknown or
// ambiguous receipts never mint this ticket, so a restarted worker or an old
// proof cannot replay a possibly delivered answer.
func (a *Adapter) AuthorizePendingReplyRetry(
	ctx context.Context, in *im.IncomingMessage, reply string,
) (context.Context, error) {
	if a == nil || a.db == nil || ctx == nil || in == nil || strings.TrimSpace(reply) == "" ||
		!event.HasCompletionEvidence(ctx) || event.CheckCompletionEvidence(ctx) != nil {
		return nil, im.ErrScopeDenied
	}
	var saved Inbox
	if err := a.inboxQuery(ctx, in.MessageID).First(&saved).Error; err != nil ||
		saved.State != "reply_pending" || saved.ErrorCode != replySendRejected || saved.Reply != reply {
		return nil, im.ErrScopeDenied
	}
	var source im.IncomingMessage
	if json.Unmarshal([]byte(saved.Input), &source) != nil ||
		source.MessageID != in.MessageID || source.Extra[completionProofKey] == "" {
		return nil, im.ErrScopeDenied
	}
	scope, err := a.AuthorizeExecution(ctx, nil, in)
	if err != nil || !permitsReply(saved.Authority, scope) {
		return nil, im.ErrScopeDenied
	}
	proof := replyRetryProof{messageID: in.MessageID, digest: sha256.Sum256([]byte(reply))}
	return withOctoTurnState(ctx, func(s *octoTurnState) {
		s.replyRetryProof = &proof
	}), nil
}

func (a *Adapter) preparePlannedReply(ctx context.Context, in *im.IncomingMessage, saved Inbox, text, evidence string, cut int, planJSON string) (bool, error) {
	required := event.HasCompletionEvidence(ctx)
	if event.CheckCompletionEvidence(ctx) != nil {
		return false, im.ErrScopeDenied
	}
	reauthorized := hasReplyRetryProof(ctx, in.MessageID, text)
	originalState, attempts, authority := saved.State, saved.Attempts, saved.Authority
	for range 4 {
		if saved.State == "delivered" {
			return false, nil
		}
		if saved.State != originalState || saved.Attempts != attempts || saved.Authority != authority {
			return false, errors.New("octo delivery state changed")
		}
		if saved.State == "processing" && (strings.Contains(saved.Input, teamEpochKey) || in.Extra[teamEpochKey] != "") {
			var original im.IncomingMessage
			if json.Unmarshal([]byte(saved.Input), &original) != nil || original.Extra[teamEpochKey] != in.Extra[teamEpochKey] {
				return false, errTeamAlreadyClaimed
			}
		}
		if saved.State != "processing" {
			if saved.ReplyPlanState == replyPlanStateUncertain {
				return false, errTeamAlreadyClaimed
			}
			var source im.IncomingMessage
			if json.Unmarshal([]byte(saved.Input), &source) == nil && source.Extra[completionProofKey] != "" &&
				(!reauthorized || saved.Reply != text) {
				// Verification closures cannot be recovered from durable JSON. A
				// retry needs a fresh live proof bound to this exact reply.
				if _, err := a.withholdRevokedAssistant(ctx, &source); err != nil {
					return false, errors.Join(im.ErrScopeDenied, err)
				}
				_, _ = a.updateInboxSnapshot(ctx, in.MessageID, saved, map[string]any{"state": "failed", "reply": "", "error_code": "source_recheck_required"})
				return false, im.ErrScopeDenied
			}
			if source.Extra[relayReplyClaim] != "" {
				return false, im.ErrScopeDenied
			}
			if rawPlan := source.Extra[replyPlanKey]; rawPlan != "" {
				var persisted persistedReplyPlan
				if json.Unmarshal([]byte(rawPlan), &persisted) != nil || !persisted.valid() || persisted.UnknownAt >= 0 {
					return false, errTeamAlreadyClaimed
				}
				if saved.ErrorCode != "" && saved.ErrorCode != replySendRejected {
					return false, errTeamAlreadyClaimed
				}
			}
			if (saved.TeamClaimID != "" || source.Extra[teamClaimKey] != "" || source.Extra[replyCutKey] != "" || source.Extra[replyPlanKey] != "") &&
				(saved.State != "reply_pending" || saved.Attempts >= 3 || text != saved.Reply ||
					(saved.ErrorCode == "" && time.Since(saved.UpdatedAt) < 25*time.Second)) {
				// A late worker cannot reopen an interrupted turn, replace a
				// saved answer or compete with an in-flight delivery attempt.
				return false, errTeamAlreadyClaimed
			}
		}
		fields := map[string]any{
			"state": "reply_pending", "reply": text, "error_code": "",
			"attempts": gorm.Expr("attempts + 1"), "updated_at": time.Now(),
		}
		quality := evidence != "" && in.MessageType == im.MessageTypeText
		if quality || cut > 0 || planJSON != "" || required {
			var original im.IncomingMessage
			if json.Unmarshal([]byte(saved.Input), &original) == nil && original.Extra != nil {
				if required {
					original.Extra[completionProofKey] = "1"
				}
				if quality {
					original.Extra[octobusiness.QualityTurnKey] = evidence
				}
				if cut > 0 {
					original.Extra[replyCutKey] = strconv.Itoa(cut)
					if planJSON == "" && saved.ReplyPlanState == "" {
						fields["reply_plan_state"] = replyPlanStateParts
					}
				}
				if planJSON != "" && original.Extra[replyPlanKey] == "" {
					original.Extra[replyPlanKey] = planJSON
					if planState := replyPlanStateFromJSON(planJSON); planState != "" {
						fields["reply_plan_state"] = planState
					}
				}
				if encoded, err := json.Marshal(&original); err == nil {
					fields["input"] = string(encoded)
				}
			}
		}
		if (cut > 0 || planJSON != "" || required) && fields["input"] == nil {
			return false, im.ErrScopeDenied
		}
		if ok, err := a.updateInboxSnapshot(ctx, in.MessageID, saved, fields); err != nil || ok {
			return ok, err
		}
		// Only a metadata race is safe to retry. A competing answer already
		// claimed its own attempt and must not be sent a second time.
		if err := a.inboxQuery(ctx, in.MessageID).First(&saved).Error; err != nil {
			return false, err
		}
	}
	return false, errors.New("octo reply metadata changed repeatedly")
}

// DeliveredTeamReply may only supply context to an authenticated follow-up
// in the same conversation. Pending or ambiguous deliveries have no result.
func (a *Adapter) DeliveredTeamReply(ctx context.Context, inputID string, caller *im.IncomingMessage) (string, error) {
	if a == nil || a.db == nil || inputID == "" || caller == nil || caller.Platform != Platform ||
		a.ignoresGroupMessage(caller) {
		return "", im.ErrScopeDenied
	}
	var row Inbox
	if err := a.inboxQuery(ctx, inputID).Where("state = ?", "delivered").
		Select("input", "authority", "reply").First(&row).Error; err != nil {
		return "", err
	}
	var source im.IncomingMessage
	if json.Unmarshal([]byte(row.Input), &source) != nil || source.MessageID != inputID ||
		!im.ValidTeamProgressID(source.Extra[teamClaimKey]) || !a.sameTeamConversation(&source, caller) {
		return "", im.ErrScopeDenied
	}
	scope, err := a.AuthorizeExecution(ctx, nil, caller)
	if err != nil || !permitsReply(row.Authority, scope) {
		return "", im.ErrScopeDenied
	}
	if event.CheckCompletionEvidence(ctx) != nil {
		return "", im.ErrScopeDenied
	}
	if source.Extra[completionProofKey] != "" {
		if err := a.verifyDeliveredTeamEvidence(ctx, &source, scope); err != nil {
			return "", im.ErrScopeDenied
		}
	}
	return row.Reply, nil
}

func (a *Adapter) verifyDeliveredTeamEvidence(
	ctx context.Context, source *im.IncomingMessage, scope *im.ExecutionScope,
) error {
	if a == nil || a.db == nil || source == nil || scope == nil {
		return im.ErrScopeDenied
	}
	sessionID, assistantID := source.Extra[turnSessionKey], source.Extra[turnAssistantKey]
	if sessionID == "" || assistantID == "" || uuid.Validate(assistantID) != nil {
		return im.ErrScopeDenied
	}
	var session types.Session
	if err := a.db.WithContext(ctx).Where("id = ? AND tenant_id = ?", sessionID, a.tenantID).First(&session).Error; err != nil {
		return im.ErrScopeDenied
	}
	var message types.Message
	if err := a.db.WithContext(ctx).
		Where("id = ? AND session_id = ? AND role = ?", assistantID, sessionID, "assistant").
		First(&message).Error; err != nil || !message.IsCompleted || message.IsFallback ||
		message.RunState != "" || strings.TrimSpace(message.Content) == "" {
		return im.ErrScopeDenied
	}
	var openFiles octobusiness.OpenFileSource
	if a.business != nil {
		openFiles = a.business.OpenFileSource()
	}
	if err := octobusiness.VerifyIMSourceEvidence(ctx, a.db, octobusiness.SourceEvidenceCheck{
		TenantID:              a.tenantID,
		AllowedKnowledgeBases: im.SourceEvidenceAllowedMap(scope),
		OpenOriginals:         scope.OpenOriginals,
		OpenFileSource:        openFiles,
		References:            message.KnowledgeReferences,
		QualityJSON:           source.Extra[octobusiness.QualityTurnKey],
		RequireSources:        true,
	}); err != nil {
		logger.Warnf(ctx, "[Octo] delivered team reply source evidence rejected: %v", err)
		return im.ErrScopeDenied
	}
	return nil
}
