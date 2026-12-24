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

	agenttools "github.com/Tencent/WeKnora/internal/agent/tools"
	"github.com/Tencent/WeKnora/internal/event"
	"github.com/Tencent/WeKnora/internal/im"
	"github.com/Tencent/WeKnora/internal/octobusiness"
	"github.com/Tencent/WeKnora/internal/octointegration"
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
	return a.preparePlannedReply(ctx, in, saved, text, evidence, 0)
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
		if existing := source.Extra[nativeAckKey]; existing != "" {
			if existing == expected {
				return nil
			}
			return im.ErrScopeDenied
		}
		source.Extra[nativeAckKey] = expected
		raw, err := json.Marshal(&source)
		if err != nil {
			return err
		}
		ok, err := a.updateInboxSnapshot(ctx, id, row, map[string]any{"input": string(raw), "updated_at": time.Now()})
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
	ack := source.Extra[nativeAckKey]
	if ack == "" {
		return false, nil
	}
	if row.Reply == "" || ack != replyAckDigest(row.Reply) {
		if _, err := a.withholdRevokedAssistant(ctx, source); err != nil {
			return false, err
		}
		if err := a.inboxQuery(ctx, row.MessageID).Where("state = ?", "reply_pending").
			Updates(map[string]any{
				"state": "failed", "error_code": "acknowledgement_mismatch", "reply": "", "updated_at": time.Now(),
			}).Error; err != nil {
			return false, err
		}
		return true, nil
	}
	scope, authErr := a.AuthorizeExecution(ctx, nil, source)
	if authErr != nil || !permitsReply(row.Authority, scope) {
		if _, err := a.withholdRevokedAssistant(ctx, source); err != nil {
			return false, err
		}
		if err := a.inboxQuery(ctx, row.MessageID).
			Where("state = ? AND attempts = ?", "reply_pending", row.Attempts).
			Updates(map[string]any{
				"state": "failed", "error_code": "acknowledgement_revoked", "reply": "", "updated_at": time.Now(),
			}).Error; err != nil {
			return false, err
		}
		return true, nil
	}
	keep, err := a.reconcileAcknowledgedAssistant(ctx, source, scope)
	if err != nil {
		return false, err
	}
	if !keep {
		if err := a.inboxQuery(ctx, row.MessageID).
			Where("state = ? AND attempts = ?", "reply_pending", row.Attempts).
			Updates(map[string]any{
				"state": "failed", "error_code": "acknowledgement_withheld", "reply": "", "updated_at": time.Now(),
			}).Error; err != nil {
			return false, err
		}
		return true, nil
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
				if _, withholdErr := a.withholdRevokedAssistant(ctx, source); withholdErr != nil {
					return false, withholdErr
				}
				return false, nil
			}
		}
		return true, nil
	}
	if _, err = a.withholdInterruptedAssistant(ctx, source); err != nil {
		return false, err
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

type replyRetryProofKey struct{}

type replyRetryProof struct {
	messageID string
	digest    [sha256.Size]byte
}

func hasReplyRetryProof(ctx context.Context, messageID, reply string) bool {
	proof, ok := ctx.Value(replyRetryProofKey{}).(replyRetryProof)
	return ok && proof.messageID == messageID && proof.digest == sha256.Sum256([]byte(reply))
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
	return context.WithValue(ctx, replyRetryProofKey{}, proof), nil
}

func (a *Adapter) preparePlannedReply(ctx context.Context, in *im.IncomingMessage, saved Inbox, text, evidence string, cut int) (bool, error) {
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
			if (source.Extra[teamClaimKey] != "" || source.Extra[replyCutKey] != "") &&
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
		if quality || cut > 0 || required {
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
				}
				if encoded, err := json.Marshal(&original); err == nil {
					fields["input"] = string(encoded)
				}
			}
		}
		if (cut > 0 || required) && fields["input"] == nil {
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
	allowed := map[string]bool{}
	for _, ids := range [][]string{scope.KnowledgeBaseIDs, scope.ManageKnowledgeBaseIDs, scope.ReadIssueKnowledgeBaseIDs} {
		for _, id := range ids {
			if id != "" {
				allowed[id] = true
			}
		}
	}
	verified := 0
	documentRefs := map[string]bool{}
	verifiedDocuments := map[string]bool{}
	for _, ref := range message.KnowledgeReferences {
		if ref == nil || ref.ID == "" || ref.KnowledgeID == "" || ref.KnowledgeBaseID == "" ||
			!allowed[ref.KnowledgeBaseID] {
			return im.ErrScopeDenied
		}
		if strings.HasPrefix(ref.ID, "document:") {
			if ref.ID != agenttools.DocumentResultSourceID(ref.KnowledgeID) {
				return im.ErrScopeDenied
			}
			documentRefs[ref.KnowledgeBaseID+"\x00"+ref.KnowledgeID] = true
			continue
		}
		var doc types.Knowledge
		if err := a.db.WithContext(ctx).Where("id = ? AND tenant_id = ?", ref.KnowledgeID, a.tenantID).First(&doc).Error; err != nil ||
			doc.TenantID != a.tenantID || !types.IsCurrentReferenceDocument(&doc) || doc.KnowledgeBaseID != ref.KnowledgeBaseID {
			return im.ErrScopeDenied
		}
		var chunk types.Chunk
		if err := a.db.WithContext(ctx).Where("id = ? AND tenant_id = ?", ref.ID, a.tenantID).First(&chunk).Error; err != nil ||
			!agenttools.MatchesIMTextReference(&doc, &chunk, ref) {
			return im.ErrScopeDenied
		}
		verified++
	}
	var quality octobusiness.QualityTurn
	if raw := source.Extra[octobusiness.QualityTurnKey]; raw != "" {
		if json.Unmarshal([]byte(raw), &quality) != nil || quality.Status == "failed" || quality.Truncated {
			return im.ErrScopeDenied
		}
		for _, ref := range quality.Sources {
			if !allowed[ref.Library] {
				return im.ErrScopeDenied
			}
			switch {
			case ref.DocumentID != "":
				if ref.DocumentVersion == "" || len(ref.DocumentDigest) != 64 ||
					!types.ValidateDocumentPages(ref.DocumentPages) || scope.OpenOriginals == "" {
					return im.ErrScopeDenied
				}
				var doc types.Knowledge
				if err := a.db.WithContext(ctx).
					Where("id = ? AND tenant_id = ?", ref.DocumentID, a.tenantID).
					First(&doc).Error; err != nil || doc.TenantID != a.tenantID ||
					doc.KnowledgeBaseID != ref.Library || !types.IsCurrentReferenceDocument(&doc) ||
					doc.FilePath == "" || types.KnowledgeDistributionFingerprint(&doc) != ref.DocumentVersion {
					return im.ErrScopeDenied
				}
				if err := octointegration.NewStore(a.db).VerifyOpenOriginalDigest(
					ctx, a.tenantID, scope.OpenOriginals, ref.Library, ref.DocumentID, doc.FilePath, ref.DocumentDigest,
				); err != nil {
					return im.ErrScopeDenied
				}
				verifiedDocuments[ref.Library+"\x00"+ref.DocumentID] = true
			case ref.ChunkID != "":
				var chunk types.Chunk
				if err := a.db.WithContext(ctx).Where("id = ? AND tenant_id = ?", ref.ChunkID, a.tenantID).First(&chunk).Error; err != nil ||
					chunk.KnowledgeBaseID != ref.Library || chunk.DeletedAt.Valid || !chunk.IsEnabled ||
					(chunk.IndexStatus != "" && chunk.IndexStatus != "ready") {
					return im.ErrScopeDenied
				}
				var doc types.Knowledge
				if err := a.db.WithContext(ctx).Where("id = ? AND tenant_id = ?", chunk.KnowledgeID, a.tenantID).First(&doc).Error; err != nil ||
					doc.TenantID != a.tenantID || !types.IsCurrentReferenceDocument(&doc) || doc.KnowledgeBaseID != ref.Library {
					return im.ErrScopeDenied
				}
			case ref.WikiSlug != "":
				if ref.Digest == "" {
					return im.ErrScopeDenied
				}
				var page types.WikiPage
				if err := a.db.WithContext(ctx).
					Where("tenant_id = ? AND knowledge_base_id = ? AND slug = ? AND status = ? AND deleted_at IS NULL",
						a.tenantID, ref.Library, ref.WikiSlug, types.WikiPageStatusPublished).
					First(&page).Error; err != nil || page.TenantID != a.tenantID || page.KnowledgeBaseID != ref.Library ||
					page.Status != types.WikiPageStatusPublished || page.DeletedAt.Valid || page.Version != ref.Version ||
					types.WikiContentDigest(page.Content) != ref.Digest || !a.wikiSourceDocsCurrent(ctx, &page) {
					return im.ErrScopeDenied
				}
			default:
				return im.ErrScopeDenied
			}
			verified++
		}
	}
	for key := range documentRefs {
		if !verifiedDocuments[key] {
			return im.ErrScopeDenied
		}
	}
	if verified == 0 {
		return im.ErrScopeDenied
	}
	return nil
}

// wikiSourceDocsCurrent mirrors currentWikiPages for a persisted Wiki citation:
// a published page is unusable once one of its current source documents is
// removed, disabled, or reviewed against a newer version.
func (a *Adapter) wikiSourceDocsCurrent(ctx context.Context, page *types.WikiPage) bool {
	if a == nil || a.db == nil || page == nil || page.TenantID != a.tenantID {
		return false
	}
	if len(page.SourceRefs) == 0 {
		return true
	}
	ids := page.SourceKnowledgeIDs()
	if len(ids) == 0 || len(ids) != len(page.SourceRefs) {
		return false
	}
	byID := make(map[string]*types.Knowledge, len(ids))
	for start := 0; start < len(ids); start += 128 {
		end := min(start+128, len(ids))
		var docs []types.Knowledge
		if err := a.db.WithContext(ctx).
			Where("tenant_id = ? AND knowledge_base_id = ? AND id IN ?", a.tenantID, page.KnowledgeBaseID, ids[start:end]).
			Find(&docs).Error; err != nil {
			return false
		}
		for i := range docs {
			byID[docs[i].ID] = &docs[i]
		}
	}
	for _, id := range ids {
		doc := byID[id]
		if doc == nil || !types.IsCurrentReferenceDocument(doc) {
			return false
		}
		if !page.UpdatedAt.IsZero() && !doc.UpdatedAt.IsZero() && page.UpdatedAt.Before(doc.UpdatedAt) {
			return false
		}
		if doc.OctoLifecycle != nil {
			var review types.KnowledgeLifecycle
			if json.Unmarshal([]byte(*doc.OctoLifecycle), &review) != nil ||
				(!page.UpdatedAt.IsZero() && !review.ReviewedAt.IsZero() && page.UpdatedAt.Before(review.ReviewedAt)) {
				return false
			}
		}
	}
	return true
}
