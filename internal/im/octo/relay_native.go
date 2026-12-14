package octo

import (
	"context"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Tencent/WeKnora/internal/im/octo/wire"
	oi "github.com/Tencent/WeKnora/internal/octointegration"
)

// RelayNativeClaims fences non-idempotent platform writes across restarts.
// A fresh claim is the only permission to perform a write. Previously claimed
// keys must return a verified receipt or fail closed, even on a new connection.
type RelayNativeClaims interface {
	Claim(ctx context.Context, t oi.RelayTarget, kind, key, child string) (id string, seq uint32, fresh bool, err error)
	Confirm(ctx context.Context, t oi.RelayTarget, kind, key, child, id string, seq uint32) error
	QuestionSeq(ctx context.Context, t oi.RelayTarget, child, id string) (uint32, error)
}

// RelayNative is bound to the configured sending connection. Check must
// reauthorize that connection, the source, delegation and the current group
// audience against the saved grant. There is no implicit sender or OBO mode.
type RelayNative struct {
	Adapter *Adapter
	Claims  RelayNativeClaims
	Check   func(context.Context, oi.RelayTarget) error
}

const (
	relayDone        = "[RELAY_DONE]"
	relayInstruction = "\n仅回答知识问题，不执行操作。请用原生引用回复本条提问，每段都应引用原提问。仅在完整回答最后独立一行写 " + relayDone
	relayMaxSpan     = 256 // matches the upper bound for one verified reply history
)

func (n *RelayNative) verify(ctx context.Context, t oi.RelayTarget) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if n == nil || n.Adapter == nil || n.Claims == nil || n.Check == nil || !t.Enabled || t.TenantID == 0 || t.ID == "" || t.Revision < 1 ||
		!relayGroup.MatchString(t.GroupID) || !relayBot.MatchString(n.Adapter.uid) || !relayBot.MatchString(t.BotUID) || n.Adapter.uid == t.BotUID {
		return oi.ErrRelayDenied
	}
	return n.Check(ctx, t)
}

// Do not abandon a known receipt just because the caller stopped waiting.
// This can only finish an existing claim, never start more platform I/O.
func (n *RelayNative) record(ctx context.Context, t oi.RelayTarget, kind, key, child, id string, seq uint32) error {
	keep, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err := n.Claims.Confirm(keep, t, kind, key, child, id, seq); err != nil {
		return errors.Join(ErrRelayWriteUnknown, err)
	}
	return nil
}

// ResolveRelayThread reuses the bound child or the original create receipt.
// An archive, unknown result or failed inspection never opens a replacement.
func (n *RelayNative) ResolveRelayThread(ctx context.Context, t oi.RelayTarget, key, currentID string) (oi.RelayThreadStatus, error) {
	var empty oi.RelayThreadStatus
	if key == "" {
		return empty, oi.ErrRelayDenied
	}
	if err := n.verify(ctx, t); err != nil {
		return empty, err
	}
	if currentID == "" {
		id, seq, fresh, err := n.Claims.Claim(ctx, t, "thread", key, "")
		if err != nil {
			return empty, err
		}
		if fresh {
			if id != "" || seq != 0 {
				return empty, oi.ErrRelayDenied
			}
			if err := n.verify(ctx, t); err != nil {
				return empty, err
			}
			info, err := n.Adapter.CreateRelayThread(ctx, t.GroupID, key)
			if err != nil {
				return empty, err
			}
			if err := n.record(ctx, t, "thread", key, "", info.SubareaID, 0); err != nil {
				return empty, err
			}
			return oi.RelayThreadStatus(info), nil
		}
		if !relayChild(id) || seq != 0 {
			return empty, ErrRelayWriteUnknown
		}
		currentID = id
	}
	info, err := n.Adapter.InspectRelayThread(ctx, t.GroupID, currentID)
	return oi.RelayThreadStatus(info), err
}

func (n *RelayNative) verifyChild(ctx context.Context, t oi.RelayTarget, child string) error {
	if err := n.verify(ctx, t); err != nil {
		return err
	}
	info, err := n.Adapter.InspectRelayThread(ctx, t.GroupID, child)
	if err != nil {
		return err
	}
	if !info.Writable || info.Archived {
		return oi.ErrRelayTopicClosed
	}
	return nil
}

// AskRelayProduct issues a single targeted text question. The protocol
// instruction is fixed and cannot widen the authorized subquestion.
func (n *RelayNative) AskRelayProduct(ctx context.Context, t oi.RelayTarget, child, key, text string) (string, error) {
	if key == "" || strings.TrimSpace(text) == "" || !utf8.ValidString(text) || strings.Contains(text, relayDone) ||
		utf8.RuneCountInString(text+relayInstruction) > 2000 {
		return "", oi.ErrRelayDenied
	}
	if err := n.verifyChild(ctx, t, child); err != nil {
		return "", err
	}
	id, seq, fresh, err := n.Claims.Claim(ctx, t, "question", key, child)
	if err != nil {
		return "", err
	}
	if !fresh {
		if !wire.DecimalID(id) || seq == 0 {
			return "", ErrRelayWriteUnknown
		}
		return id, nil
	}
	if id != "" || seq != 0 {
		return "", oi.ErrRelayDenied
	}
	if err := n.verify(ctx, t); err != nil {
		return "", err
	}
	receipt, err := n.Adapter.SendRelayQuestion(ctx, t.GroupID, child, t.BotUID, text+relayInstruction)
	if err != nil {
		return "", err
	}
	if err := n.record(ctx, t, "question", key, child, receipt.ID, receipt.Seq); err != nil {
		return "", err
	}
	return receipt.ID, nil
}

// Only quoted text from the configured Bot belongs to this question. Omit
// unrelated content but retain its sequence position for replay consistency.
func nativeRelayReply(t oi.RelayTarget, child, question string, m RelayMessage) oi.RelayReply {
	event := oi.RelayReply{GroupID: t.GroupID, SubareaID: child, Seq: m.Seq, ID: m.ID, SenderID: m.SenderID, QuoteID: m.QuoteID, Kind: "progress"}
	if m.SenderID != t.BotUID || m.QuoteID != question || m.ID == question || (m.Type != 1 && m.Type != 14) {
		return event
	}
	event.Kind = "text"
	event.Text = strings.TrimSpace(m.Text)
	if event.Text == relayDone {
		event.Kind = "end"
		event.Text = ""
		event.Final = true
	} else if body, ok := strings.CutSuffix(event.Text, "\n"+relayDone); ok {
		event.Text = strings.TrimSpace(body)
		event.Final = true
	}
	return event
}

func (n *RelayNative) startSeq(ctx context.Context, t oi.RelayTarget, child, question string) (uint32, error) {
	if !wire.DecimalID(question) {
		return 0, oi.ErrRelayDenied
	}
	if err := n.verifyChild(ctx, t, child); err != nil {
		return 0, err
	}
	seq, err := n.Claims.QuestionSeq(ctx, t, child, question)
	if err != nil {
		return 0, err
	}
	if seq == 0 {
		return 0, oi.ErrRelayDenied
	}
	return seq, nil
}

// SyncReplies polls one contiguous page after the persisted receipt or cursor.
func (n *RelayNative) SyncReplies(ctx context.Context, t oi.RelayTarget, child, question string, after uint32) (oi.RelayReplyPage, error) {
	start, err := n.startSeq(ctx, t, child, question)
	if err != nil {
		return oi.RelayReplyPage{}, err
	}
	if after == 0 {
		after = start
	}
	if after < start || after-start >= relayMaxSpan {
		return oi.RelayReplyPage{}, oi.ErrRelayDenied
	}
	return n.readReplies(ctx, t, child, question, start, after, 0)
}

// ReplayReplies rebuilds the complete authenticated span through the exact
// terminal event, even when it spans multiple native pages.
func (n *RelayNative) ReplayReplies(ctx context.Context, t oi.RelayTarget, child, question string, through uint32) (oi.RelayReplyPage, error) {
	start, err := n.startSeq(ctx, t, child, question)
	if err != nil {
		return oi.RelayReplyPage{}, err
	}
	if through <= start || through-start > relayMaxSpan {
		return oi.RelayReplyPage{}, oi.ErrRelayDenied
	}
	return n.readReplies(ctx, t, child, question, start, start, through)
}

func (n *RelayNative) readReplies(ctx context.Context, t oi.RelayTarget, child, question string, start, after, through uint32) (oi.RelayReplyPage, error) {
	var span oi.RelayReplyPage
	for {
		page, err := n.Adapter.ReadRelayPage(ctx, t.GroupID, child, after)
		if err != nil {
			return oi.RelayReplyPage{}, err
		}
		if len(page) == 0 && through != 0 {
			return oi.RelayReplyPage{}, oi.ErrRelayDenied
		}
		for _, m := range page {
			if m.Seq-start > relayMaxSpan || m.ID == question {
				return oi.RelayReplyPage{}, oi.ErrRelayDenied
			}
			span.Messages = append(span.Messages, nativeRelayReply(t, child, question, m))
			after = m.Seq
			if after == through {
				break
			}
		}
		if through == 0 || through == after {
			break
		}
		if err := n.verifyChild(ctx, t, child); err != nil {
			return oi.RelayReplyPage{}, err
		}
	}
	if err := n.verify(ctx, t); err != nil {
		return oi.RelayReplyPage{}, err
	}
	span.Complete = true
	return span, nil
}
