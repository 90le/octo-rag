package octo

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Tencent/WeKnora/internal/event"
	"github.com/Tencent/WeKnora/internal/im"
	"github.com/Tencent/WeKnora/internal/im/octo/wire"
)

const relayReplyClaim = "octo_relay_reply_claim"

// The channel callback is synchronous. Only the native transport may supply
// this ID, never the caller's nonce, a model or message metadata.
func relayReceiptContext(ctx context.Context) (context.Context, *string) {
	id := new(string)
	return withOctoTurnState(ctx, func(s *octoTurnState) {
		s.relayReceipt = id
	}), id
}

// Only the synchronous sender that won the inbox CAS may recheck this
// snapshot after the processing -> relay_unknown transition. This key
// never grants a second write or replaces any live authorization check.
type dmRelayClaimKey struct {
	adapter   *Adapter
	messageID string
}

type dmRelayClaim struct {
	input string
	done  <-chan struct{}
}

func (a *Adapter) claimedDMReceipt(ctx context.Context, row Inbox) bool {
	if row.State != "relay_unknown" || row.Attempts != 1 || row.ErrorCode != "relay_delivery_unknown" {
		return false
	}
	claim, ok := ctx.Value(dmRelayClaimKey{a, row.MessageID}).(dmRelayClaim)
	if !ok || claim.input != row.Input {
		return false
	}
	select {
	case <-claim.done:
		return false
	default:
		return true
	}
}

// Reserve the original inbox row before touching the transport. An interrupted
// or ambiguous reply must never enter ordinary reply_pending recovery. Keep
// the marker in the input even if a late worker changes the terminal state.
func (a *Adapter) sendRelayReceipt(ctx context.Context, in *im.IncomingMessage, reply *im.ReplyMessage, cut int, receipt *string) error {
	if a.db == nil || a.api == nil || in == nil || (in.ChatType != im.ChatTypeGroup && in.ChatType != im.ChatTypeDirect) ||
		reply == nil || !reply.IsFinal || reply.IsStreaming || cut != 0 ||
		!utf8.ValidString(reply.Content) || strings.TrimSpace(reply.Content) == "" || strings.TrimSpace(reply.Content) == "NO_REPLY" {
		return im.ErrScopeDenied
	}
	for range 4 {
		var row Inbox
		if err := a.inboxQuery(ctx, in.MessageID).First(&row).Error; err != nil {
			return err
		}
		var source im.IncomingMessage
		if row.State != "processing" || row.Attempts != 0 || json.Unmarshal([]byte(row.Input), &source) != nil ||
			source.Extra[teamEpochKey] != in.Extra[teamEpochKey] || source.MessageID != in.MessageID || !a.sameTeamConversation(&source, in) ||
			source.Extra["octo_card_event_key"] != "" || source.Extra["raw_msgtype"] != "" ||
			(source.MessageType != im.MessageTypeText && ((source.MessageType != im.MessageTypeFile && source.MessageType != im.MessageTypeImage) || !im.OctoMessageHasExplicitText(&source))) ||
			source.Extra[relayReplyClaim] != "" || source.Extra[replyCutKey] != "" ||
			!wire.DecimalID(source.Extra["octo_message_id"]) || source.Extra["octo_message_id"] != in.Extra["octo_message_id"] ||
			(source.ChatType == im.ChatTypeGroup && source.Extra["octo_channel_type"] != "2" && source.Extra["octo_channel_type"] != "5") {
			return im.ErrScopeDenied
		}
		scope, err := a.AuthorizeExecution(ctx, nil, &source)
		if err != nil || !permitsReply(row.Authority, scope) || a.deletionReceipt(ctx, &source) != nil {
			return im.ErrScopeDenied
		}
		if source.ChatType == im.ChatTypeDirect {
			if !validDMRelaySource(&source, scope.ScopeID) || source.UserID == a.uid ||
				source.MessageID != "octo:"+a.uid+":"+source.Extra["octo_message_id"] ||
				scope.TeamPolicy == nil || !scope.TeamPolicy.AllowsDMExternalRelay() {
				return im.ErrScopeDenied
			}
		}
		// The original inbox snapshot precedes IM profile enrichment and can
		// still carry the raw UID as a placeholder. Trust only the live roster.
		if name := safeDisplayName(scope.SenderName); name != "" && name != source.UserID {
			source.UserName = name
		} else if source.UserName == "" || source.UserName == source.UserID {
			source.UserName = "提问人"
		}
		source.Extra[relayReplyClaim] = "1"
		raw, err := json.Marshal(source)
		if err != nil {
			return err
		}
		claimed, err := a.updateInboxSnapshot(ctx, source.MessageID, row, map[string]any{
			"input": string(raw), "state": "relay_unknown", "attempts": 1,
			"error_code": "relay_delivery_unknown", "updated_at": time.Now(),
		})
		if err != nil {
			return err
		}
		if !claimed {
			continue // A progress card may have added metadata. No send yet.
		}
		id, sendErr := func() (string, error) {
			if source.ChatType == im.ChatTypeDirect {
				if cache, _ := turnAuthCacheFromContext(ctx); cache != nil {
					cache.invalidate()
				}
			}
			sendCtx := withNewWriteBoundary(ctx)
			if source.ChatType == im.ChatTypeDirect {
				done := make(chan struct{})
				defer close(done)
				sendCtx = context.WithValue(sendCtx, dmRelayClaimKey{a, source.MessageID}, dmRelayClaim{string(raw), done})
			}
			kind, kErr := strconv.Atoi(source.Extra["octo_channel_type"])
			if kErr != nil || (kind != 1 && kind != 2 && kind != 5) {
				return "", errors.New("missing Octo reply target")
			}
			opts := a.replySplitOptions(&source, kind, nil)
			segments := splitOctoSegments(reply.Content, opts)
			if len(segments) == 1 {
				return a.sendTextReceipt(sendCtx, &source, segments[0], ":reply", false)
			}
			overflowAttempted := false
			if len(segments) > octoMaxInlineSegments && a.canOverflowToMarkdownFile(&source, scope, false) {
				overflowAttempted = true
				authorize := func(checkCtx context.Context) error {
					if event.CheckCompletionEvidence(checkCtx) != nil {
						return im.ErrScopeDenied
					}
					liveScope, aErr := a.AuthorizeExecution(checkCtx, nil, &source)
					if aErr != nil || !permitsReply(row.Authority, liveScope) || !a.canOverflowToMarkdownFile(&source, liveScope, false) {
						return im.ErrScopeDenied
					}
					return nil
				}
				deliveredName, outcome, fErr := a.deliverOverflowMarkdownFile(sendCtx, &source, reply.Content, "reply", authorize)
				switch outcome {
				case "sent":
					leadIn := buildOverflowLeadIn(reply.Content, deliveredName, opts)
					return a.sendTextReceiptWithMention(withNewWriteBoundary(sendCtx), &source, leadIn, ":reply", false, true)
				case "denied", "unknown":
					return "", fErr
				}
			}
			var firstID string
			for i, seg := range segments {
				segCtx := sendCtx
				if i > 0 {
					if err := a.sleepSegmentDelay(sendCtx); err != nil {
						return firstID, err
					}
				}
				if i > 0 || overflowAttempted {
					segCtx = withNewWriteBoundary(sendCtx)
					liveScope, aErr := a.AuthorizeExecution(segCtx, nil, &source)
					if aErr != nil || !permitsReply(row.Authority, liveScope) {
						return firstID, im.ErrScopeDenied
					}
				}
				suffix := ":reply"
				if i > 0 {
					suffix = fmt.Sprintf(":reply:p%d", i+1)
				}
				segID, err := a.sendTextReceiptWithMention(segCtx, &source, seg, suffix, false, i == 0)
				if err != nil {
					return firstID, err
				}
				if firstID == "" {
					firstID = segID
				}
			}
			return firstID, nil
		}()
		record, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		row.State, row.Attempts = "relay_unknown", 1
		if sendErr != nil {
			_, _ = a.updateInboxSnapshot(record, source.MessageID, row, map[string]any{"state": "failed", "updated_at": time.Now()})
			return errors.Join(ErrRelayWriteUnknown, sendErr)
		}
		*receipt = id
		ok, err := a.updateInboxSnapshot(record, source.MessageID, row, map[string]any{
			"state": "delivered", "error_code": "", "reply": reply.Content, "updated_at": time.Now(),
		})
		if err != nil || !ok {
			return ErrRelayWriteUnknown
		}
		return nil
	}
	return im.ErrScopeDenied
}
