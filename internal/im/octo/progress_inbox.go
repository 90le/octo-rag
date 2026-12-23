package octo

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/Tencent/WeKnora/internal/event"
	"github.com/Tencent/WeKnora/internal/im"
	"github.com/Tencent/WeKnora/internal/octobusiness"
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
)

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
		quality := evidence != "" && in.ChatType == im.ChatTypeGroup && in.MessageType == im.MessageTypeText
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
	return row.Reply, nil
}
