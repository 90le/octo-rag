package octo

import (
	"context"
	"encoding/json"
	"strconv"

	"github.com/Tencent/WeKnora/internal/im"
	"github.com/Tencent/WeKnora/internal/im/octo/wire"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"
)

// OriginalArtifactInput resolves a native quote to the authenticated incoming
// question, never to a file path or destination. Ordinary reply message IDs are
// not retained by SendReply. A quoted bot message therefore needs a sent file
// receipt; neither its displayed text nor its nested reply payload is evidence.
func (a *Adapter) OriginalArtifactInput(
	ctx context.Context, current *im.IncomingMessage, quoteID string,
) (string, error) {
	if a == nil || a.db == nil || a.tenantID == 0 || a.channelID == "" || a.uid == "" ||
		current == nil || current.Quote == nil || current.Quote.MessageID != quoteID ||
		!wire.DecimalID(quoteID) || !a.nativeArtifactQuestion(current) || a.ignoresGroupMessage(current) {
		return "", im.ErrScopeDenied
	}
	inputID := "octo:" + a.uid + ":" + quoteID
	switch current.Quote.SenderID {
	case a.uid:
		var sources []string
		db := a.db.WithContext(ctx).Session(&gorm.Session{Logger: gormlogger.Discard})
		err := db.Model(&fileDeliveryEntry{}).
			Where("tenant_id = ? AND channel_id = ? AND platform_message_id = ?", a.tenantID, a.channelID, quoteID).
			Where("state = ? AND file_key <> ?", "sent", fileDeliveryTurnKey).
			Limit(2).Pluck("source_message_id", &sources).Error
		if err != nil || len(sources) != 1 || sources[0] == "" {
			return "", im.ErrScopeDenied
		}
		inputID = sources[0]
	case current.UserID:
		// Verify against the original persisted sender and room below.
	default:
		return "", im.ErrScopeDenied
	}
	if inputID == current.MessageID {
		return "", im.ErrScopeDenied
	}
	var row Inbox
	err := a.inboxQuery(ctx, inputID).Session(&gorm.Session{Logger: gormlogger.Discard}).
		Select("input", "authority").
		Where("state IN ?", []string{"delivered", "failed", "reply_pending"}).Take(&row).Error
	var source im.IncomingMessage
	var original im.ExecutionScope
	if err != nil || json.Unmarshal([]byte(row.Input), &source) != nil || source.MessageID != inputID ||
		!a.nativeArtifactQuestion(&source) || !a.sameTeamConversation(&source, current) ||
		json.Unmarshal([]byte(row.Authority), &original) != nil || !original.AllowFileDelivery {
		return "", im.ErrScopeDenied
	}
	scope, err := a.AuthorizeExecution(ctx, nil, current)
	if err != nil || scope == nil || !scope.AllowFileDelivery || !permitsReply(row.Authority, scope) {
		return "", im.ErrScopeDenied
	}
	return source.MessageID, nil
}

func (a *Adapter) nativeArtifactQuestion(msg *im.IncomingMessage) bool {
	id := msg.Extra["octo_message_id"]
	if msg.Platform != Platform || msg.UserID == "" || msg.UserID == a.uid ||
		msg.Extra["octo_card_event_key"] != "" || !wire.DecimalID(id) || msg.MessageID != "octo:"+a.uid+":"+id {
		return false
	}
	kind, err := strconv.ParseUint(msg.Extra["octo_channel_type"], 10, 8)
	if err != nil {
		return false
	}
	room, err := wire.ParseScope(msg.Extra["octo_channel_id"], byte(kind))
	if err != nil || room.Group != msg.Extra["octo_group_id"] || room.Subarea != msg.Extra["octo_subarea_id"] {
		return false
	}
	if kind == 1 {
		return msg.ChatType == im.ChatTypeDirect && msg.ChatID == ""
	}
	return msg.ChatType == im.ChatTypeGroup && msg.ChatID == room.Channel
}
