package octo

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Tencent/WeKnora/internal/im"
	"github.com/Tencent/WeKnora/internal/im/octo/wire"
)

// DeliverManualReply quotes the saved question with its native identity. Its
// independent client key leaves the original automated delivery intact.
func (a *Adapter) DeliverManualReply(
	ctx context.Context, target im.OctoManualReplyTarget, id, body string,
) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	in, scope, kind, channel, err := a.checkManualReplyTarget(ctx, target)
	if err != nil {
		return "", err
	}
	opts := a.replySplitOptions(in, kind, nil)
	return a.deliverSegmentedText(ctx, segmentedDeliverySpec{
		Text:          body,
		SplitOptions:  opts,
		WriteBoundary: boundaryAfterFirstOrOverflow,
		AllowOverflow: a.canOverflowToMarkdownFile(in, scope, false),
		TryOverflow: func(overflowCtx context.Context) (string, string, error) {
			authorize := func(checkCtx context.Context) error {
				_, liveScope, _, _, aErr := a.checkManualReplyTarget(checkCtx, target)
				if aErr != nil || !a.canOverflowToMarkdownFile(in, liveScope, false) {
					return im.ErrOctoDenied
				}
				return nil
			}
			// Use a dedicated file-journal turn key for this manual reply so it
			// never collides with an earlier automated turn's octo_file_deliveries.
			manualFileIn := *in
			manualFileIn.MessageID = "manual:" + id
			return a.deliverOverflowMarkdownFile(overflowCtx, &manualFileIn, body, "reply", authorize)
		},
		BeforeSegment: func(segCtx context.Context, segIdx, total int, _ string, isLeadIn, overflowAttempted bool) error {
			if isLeadIn || segIdx > 0 || overflowAttempted {
				if _, _, _, _, err := a.checkManualReplyTarget(segCtx, target); err != nil {
					return err
				}
			}
			if isLeadIn || total > 1 || overflowAttempted {
				if err := im.CheckPlatformWrite(segCtx); err != nil {
					return err
				}
			}
			return nil
		},
		SendSegment: func(segCtx context.Context, segIdx, total int, seg string, isLeadIn bool) (string, error) {
			payload, _ := nativeReplyPayloadWithOptions(in, kind, seg, segIdx == 0 || isLeadIn)
			clientNo := id
			if !isLeadIn && segIdx > 0 {
				clientNo = deterministicClientMsgNo(id, segIdx)
			}
			var response struct {
				ID json.RawMessage `json:"message_id"`
			}
			if err := a.api.post(segCtx, "/v1/bot/sendMessage", map[string]any{
				"channel_id": channel, "channel_type": kind, "client_msg_no": clientNo, "payload": payload,
			}, &response); err != nil {
				return "", err
			}
			rcpt := wire.ReadID(response.ID)
			if !isLeadIn && total > 1 && rcpt == "" {
				return "", errors.New("missing Octo delivery acknowledgement")
			}
			return rcpt, nil
		},
	})
}

// ManualReplyRecipientName resolves the display name of the authorized original sender.
func (a *Adapter) ManualReplyRecipientName(ctx context.Context, target im.OctoManualReplyTarget) (string, error) {
	in, _, _, _, err := a.checkManualReplyTarget(ctx, target)
	if err != nil {
		return "", err
	}
	return in.UserName, nil
}

func (a *Adapter) checkManualReplyTarget(
	ctx context.Context, target im.OctoManualReplyTarget,
) (*im.IncomingMessage, *im.ExecutionScope, int, string, error) {
	if a.db == nil || a.tenantID != target.TenantID || a.channelID != target.ChannelID ||
		!strings.HasPrefix(target.InboxID, "octo:"+a.uid+":") {
		return nil, nil, 0, "", im.ErrOctoDenied
	}
	var row Inbox
	var in im.IncomingMessage
	if a.inboxQuery(ctx, target.InboxID).Take(&row).Error != nil ||
		im.OctoManualSourceDigest(row.Input, row.Authority) != target.SourceDigest ||
		json.Unmarshal([]byte(row.Input), &in) != nil || in.UserID == "" ||
		in.Extra["octo_card_event_key"] != "" || !wire.DecimalID(in.Extra["octo_message_id"]) {
		return nil, nil, 0, "", im.ErrOctoDenied
	}
	// A manual reply must quote the exact native message selected in preview.
	// A missing or damaged snapshot must not turn it into an unquoted mention.
	var original struct {
		Type int `json:"type"`
	}
	if target.InboxID != "octo:"+a.uid+":"+in.Extra["octo_message_id"] ||
		json.Unmarshal([]byte(in.Extra["octo_original_payload"]), &original) != nil || original.Type <= 0 {
		return nil, nil, 0, "", im.ErrOctoDenied
	}
	kind, err := strconv.Atoi(in.Extra["octo_channel_type"])
	channel := in.Extra["octo_channel_id"]
	if err != nil || (kind != 1 && kind != 2 && kind != 5) || target.IsDirect != (kind == 1) {
		return nil, nil, 0, "", im.ErrOctoDenied
	}
	if target.IsDirect {
		if in.ChatType != im.ChatTypeDirect || target.ScopeID != "dm:"+in.UserID {
			return nil, nil, 0, "", im.ErrOctoDenied
		}
		channel = in.UserID
	}
	if _, err = wire.ParseScope(channel, byte(kind)); err != nil {
		return nil, nil, 0, "", im.ErrOctoDenied
	}
	scope, err := a.AuthorizeExecution(ctx, nil, &in)
	if err != nil || scope == nil || scope.AccountID != target.AccountID || scope.ScopeID != target.ScopeID ||
		!slices.Contains(scope.KnowledgeBaseIDs, target.LibraryID) {
		return nil, nil, 0, "", im.ErrOctoDenied
	}
	// The retained input can predate nickname resolution. The current scope
	// belongs to this sender; some group rosters supply only a UID.
	name := scope.SenderName
	if !target.IsDirect && (name == "" || name == in.UserID) {
		name = a.profileDisplayName(ctx, in.UserID)
	}
	if name != "" && name != in.UserID {
		in.UserName = name
	}
	return &in, scope, kind, channel, nil
}
