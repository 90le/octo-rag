package im

import (
	"context"
	"strings"
	"time"
)

// ProductWaitProgress is a public projection. Receipt keys and remote bodies
// stay out of the card, including its recovery snapshot.
type ProductWaitProgress struct {
	CollectBy       time.Time
	Received, Total int
	Phase           string
	Direct          bool `json:",omitempty"`
}

func (t *productRelayTurn) reportWait(next ProductWaitProgress) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed || t.claimed || t.ctx.Err() != nil {
		return
	}
	if next.Phase == "stop" {
		t.stopped = true
	}
	if card, ok := t.progress.(interface{ ReportProductWait(ProductWaitProgress) }); ok {
		card.ReportProductWait(next)
	}
}

// ProductWaitChoice reads only a complete native text message. In particular,
// a confirmation, a quote body and a file caption can never act as a choice.
func ProductWaitChoice(msg *IncomingMessage) string {
	if msg == nil || msg.Platform != platformOcto ||
		msg.MessageType != MessageTypeText || msg.FileKey != "" || msg.FileName != "" ||
		msg.Extra["octo_card_event_key"] != "" ||
		msg.Extra["raw_msgtype"] != "" || strings.HasSuffix(msg.UserID, "_bot") ||
		(msg.Quote != nil && msg.Quote.FileKey != "") {
		return ""
	}
	switch msg.ChatType {
	case ChatTypeDirect:
		if msg.UserID == "" || msg.ChatID != "" || msg.ThreadID != "" || msg.Extra["octo_channel_type"] != "1" ||
			msg.Extra["octo_group_id"] != "" || msg.Extra["octo_subarea_id"] != "" ||
			msg.Quote == nil || msg.Quote.MessageID == "" || msg.Quote.SenderID != msg.UserID {
			return ""
		}
	case ChatTypeGroup:
		if msg.Extra["octo_addressed"] != "true" {
			return ""
		}
	default:
		return ""
	}
	switch strings.TrimSpace(imQuestionText(msg)) {
	case "继续", "继续等待":
		return "continue"
	case "先答", "用已有结果回答":
		return "answer"
	case "停止":
		return "stop"
	}
	return ""
}

// Do not enqueue a control behind the very operation holding the session
// lock. Only the current authenticated binding can address the original run.
func (s *Service) handleProductWaitControl(ctx context.Context, b *octoExecutionBinding, adapter Adapter, msg *IncomingMessage) (bool, error) {
	handler, ok := adapter.(interface {
		ControlProductWait(context.Context, *IncomingMessage, string, string, *IMChannel) (bool, error)
	})
	if !ok || !b.teamOrigin() || ProductWaitChoice(msg) == "" || isOctoConfirmation(ctx) {
		return false, nil
	}
	live, err := b.recheck(ctx)
	if err != nil {
		return true, err
	}
	if msg.ChatType == ChatTypeDirect {
		policy := OctoTeamPolicyFor(live)
		if !policy.AllowsDMExternalRelay() {
			return false, nil
		}
	}
	return handler.ControlProductWait(ctx, msg, b.ownerDigest(), b.sessionID, live)
}
