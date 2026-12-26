package octo

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Tencent/WeKnora/internal/im"
	"github.com/Tencent/WeKnora/internal/im/octo/wire"
)

type relayReceiptKey struct{}

const relayReplyClaim = "octo_relay_reply_claim"

// The channel callback is synchronous. Only the native transport may supply
// this ID, never the caller's nonce, a model or message metadata.
func relayReceiptContext(ctx context.Context) (context.Context, *string) {
	id := new(string)
	return context.WithValue(ctx, relayReceiptKey{}, id), id
}

// Reserve the original inbox row before touching the transport. An interrupted
// or ambiguous reply must never enter ordinary reply_pending recovery. Keep
// the marker in the input even if a late worker changes the terminal state.
func (a *Adapter) sendRelayReceipt(ctx context.Context, in *im.IncomingMessage, reply *im.ReplyMessage, cut int, receipt *string) error {
	if a.db == nil || a.api == nil || in == nil || in.ChatType != im.ChatTypeGroup ||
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
			(source.MessageType != im.MessageTypeText && !((source.MessageType == im.MessageTypeFile || source.MessageType == im.MessageTypeImage) && im.OctoMessageHasExplicitText(&source))) ||
			source.Extra[relayReplyClaim] != "" || source.Extra[replyCutKey] != "" ||
			!wire.DecimalID(source.Extra["octo_message_id"]) || source.Extra["octo_message_id"] != in.Extra["octo_message_id"] ||
			(source.Extra["octo_channel_type"] != "2" && source.Extra["octo_channel_type"] != "5") {
			return im.ErrScopeDenied
		}
		scope, err := a.AuthorizeExecution(ctx, nil, &source)
		if err != nil || !permitsReply(row.Authority, scope) || a.deletionReceipt(ctx, &source) != nil {
			return im.ErrScopeDenied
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
		id, sendErr := a.sendTextReceipt(ctx, &source, reply.Content, ":reply", false)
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
