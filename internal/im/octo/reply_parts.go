package octo

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Tencent/WeKnora/internal/im"
	"github.com/Tencent/WeKnora/internal/im/octo/wire"
)

const (
	replyCutKey   = "octo_reply_part_boundary"
	replyFirstKey = "octo_reply_part_ack"
)

type replyParts struct {
	source       im.IncomingMessage
	attempt, cut int
	firstDone    bool
	authority    string
}

// SendReplyParts is only for a trusted caller that has verified an opt-in,
// native quoting support and two independently useful, reviewed results.
// Never split model text, consume streaming fragments or read ReplyMessage.Extra.
// Both results must exist before the first send so recovery never reruns QA.
func (a *Adapter) SendReplyParts(ctx context.Context, in *im.IncomingMessage, first, second string) error {
	if in == nil || a.db == nil {
		return im.ErrScopeDenied
	}
	for _, part := range []string{first, second} {
		if !utf8.ValidString(part) || strings.TrimSpace(part) == "" || strings.TrimSpace(part) == "NO_REPLY" {
			return errors.New("invalid Octo result part")
		}
	}
	return a.sendReply(ctx, in, &im.ReplyMessage{Content: first + "\n\n" + second, IsFinal: true}, len(first))
}

// The split boundary is persisted with the answer. A retry must never replace
// that boundary or silently send the whole answer after acknowledging part 1.
func (a *Adapter) replyPlan(in *im.IncomingMessage, row Inbox, answer string, cut int) (replyParts, error) {
	var none replyParts
	if row.State == "delivered" || (cut == 0 && !strings.Contains(row.Input, replyCutKey)) {
		return none, nil
	}
	var src im.IncomingMessage
	if json.Unmarshal([]byte(row.Input), &src) != nil {
		return none, im.ErrScopeDenied
	}
	raw := src.Extra[replyCutKey]
	if raw == "" && cut == 0 {
		return none, nil
	}
	if src.MessageID != in.MessageID || !a.sameTeamConversation(&src, in) || src.Extra["octo_message_id"] != in.Extra["octo_message_id"] {
		return none, im.ErrScopeDenied
	}
	if raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || row.State != "reply_pending" || row.Reply != answer || (cut != 0 && cut != n) {
			return none, im.ErrScopeDenied
		}
		cut = n
	} else {
		if row.State != "processing" || src.Extra[replyFirstKey] != "" {
			return none, im.ErrScopeDenied
		}
		// A card action has no authored message to quote. Preserve the existing
		// single-reply path with its sender mention, authorization and receipt.
		if src.Extra["octo_card_event_key"] != "" {
			return none, nil
		}
	}
	if cut <= 0 || cut >= len(answer)-2 || answer[cut:cut+2] != "\n\n" || !utf8.ValidString(answer[:cut]) || src.Extra["octo_card_event_key"] != "" || !wire.DecimalID(src.Extra["octo_message_id"]) {
		return none, im.ErrScopeDenied
	}
	ack := src.Extra[replyFirstKey]
	if ack != "" && ack != "1" {
		return none, im.ErrScopeDenied
	}
	return replyParts{source: src, attempt: row.Attempts + 1, cut: cut, firstDone: ack == "1", authority: row.Authority}, nil
}

func (a *Adapter) deliverParts(ctx context.Context, p replyParts, answer string) (sendErr error) {
	in := &p.source
	// A cancelled delivery must not queue a new follow-up from recovery.
	defer func() {
		if sendErr != nil && ctx.Err() != nil {
			stop, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer cancel()
			_ = a.inboxQuery(stop, in.MessageID).Where("state = ? AND attempts = ?", "reply_pending", p.attempt).Updates(map[string]any{"state": "failed", "error_code": "reply_parts_cancelled"}).Error
		}
	}()
	for i, part := range []string{answer[:p.cut], answer[p.cut+2:]} {
		if i == 0 && p.firstDone {
			continue
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		scope, err := a.AuthorizeExecution(ctx, nil, in)
		if err != nil || !permitsReply(p.authority, scope) {
			_ = a.inboxQuery(ctx, in.MessageID).Where("state = ? AND attempts = ?", "reply_pending", p.attempt).Updates(map[string]any{"state": "ignored", "error_code": "authorization_changed"}).Error
			return im.ErrScopeDenied
		}
		var row Inbox
		if err = a.inboxQuery(ctx, in.MessageID).Where("state = ? AND attempts = ?", "reply_pending", p.attempt).First(&row).Error; err != nil {
			return err
		}
		var current im.IncomingMessage
		if row.Authority != p.authority || row.Reply != answer || json.Unmarshal([]byte(row.Input), &current) != nil ||
			current.Extra[replyCutKey] != strconv.Itoa(p.cut) || (current.Extra[replyFirstKey] == "1") != (i == 1) {
			return im.ErrScopeDenied
		}
		n := strconv.Itoa(i + 1)
		if err = a.sendText(ctx, in, "["+n+"/2] "+part, ":reply:"+n, true); err != nil {
			return err
		}
		if i == 0 {
			if err = a.ackFirstPart(ctx, p); err != nil {
				return err
			}
		}
	}
	return nil
}

func (a *Adapter) ackFirstPart(ctx context.Context, p replyParts) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	for range 4 {
		var row Inbox
		if err := a.inboxQuery(ctx, p.source.MessageID).Where("state = ? AND attempts = ?", "reply_pending", p.attempt).First(&row).Error; err != nil {
			return err
		}
		var source im.IncomingMessage
		if json.Unmarshal([]byte(row.Input), &source) != nil || source.Extra[replyCutKey] != strconv.Itoa(p.cut) {
			return im.ErrScopeDenied
		}
		source.Extra[replyFirstKey] = "1"
		raw, err := json.Marshal(source)
		if err != nil {
			return err
		}
		ok, err := a.updateInboxSnapshot(ctx, p.source.MessageID, row, map[string]any{"input": string(raw), "updated_at": time.Now()})
		if ok || err != nil {
			return err
		}
	}
	return errors.New("Octo reply part metadata changed repeatedly")
}
