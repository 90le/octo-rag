package octo

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Tencent/WeKnora/internal/im"
	"github.com/Tencent/WeKnora/internal/im/octo/client"
	"github.com/Tencent/WeKnora/internal/im/octo/wire"
	"github.com/Tencent/WeKnora/internal/logger"
)

var (
	// ErrRelayWriteUnknown means the caller must keep its durable reservation.
	// A missing receipt is never permission to retry a create or send.
	ErrRelayWriteUnknown = errors.New("unconfirmed Octo relay write receipt")
	errRelayProtocol     = errors.New("invalid Octo relay channel or response")
	errRelaySequenceGap  = errors.New("incomplete Octo relay message sequence gap")
	errRelayQueryFailed  = client.ErrRelayQueryFailed
	errRelayDeleted      = errors.New("deleted Octo relay thread")
	relayGroup           = regexp.MustCompile(`^[0-9a-fA-F]{32}$`)
	relayBot             = regexp.MustCompile(`^[A-Za-z0-9_-]{1,124}_bot$`)
)

// RelayThreadInfo describes a verified child in its parent group.
type RelayThreadInfo struct {
	GroupID, SubareaID string
	Writable, Archived bool
}

// RelayReceipt binds the question ID to its sequence in the target child.
type RelayReceipt struct {
	ID  string
	Seq uint32
}

// RelayMessage carries platform identity, native recipients and quotes. Neither
// proximity to a question nor arrival order proves correlation or finality.
type RelayMessage struct {
	fileName, fileURL           string
	fileSize                    int64
	ID, SenderID, QuoteID, Text string
	MentionUID                  string
	quoteSender                 string
	mentionEntities             []wire.Entity
	ambiguousRecipient          bool
	explicitMention             bool
	Seq                         uint32
	Type                        int
}

func relayChild(id string) bool {
	return len(id) >= 15 && wire.DecimalID(id)
}

// CreateRelayThread is a single native write. Its caller must first authorize
// the audience and reserve key durably. The title reveals no source context.
func (a *Adapter) CreateRelayThread(ctx context.Context, group, key string) (RelayThreadInfo, error) {
	if key == "" {
		return RelayThreadInfo{}, errRelayProtocol
	}
	return a.relayThread(ctx, group, "", key)
}

// InspectRelayThread checks ownership and status without reopening the thread.
func (a *Adapter) InspectRelayThread(ctx context.Context, group, child string) (RelayThreadInfo, error) {
	if !relayChild(child) {
		return RelayThreadInfo{}, errRelayProtocol
	}
	return a.relayThread(ctx, group, child, "")
}

func (a *Adapter) relayThread(ctx context.Context, group, child, key string) (RelayThreadInfo, error) {
	if !relayGroup.MatchString(group) || a.api == nil || a.uid == "" {
		return RelayThreadInfo{}, errRelayProtocol
	}
	if err := ctx.Err(); err != nil {
		return RelayThreadInfo{}, err
	}
	var resp struct {
		Group   string `json:"group_no"`
		Child   string `json:"short_id"`
		Kind    int    `json:"channel_type"`
		Channel string `json:"channel_id"`
		Creator string `json:"creator_uid"`
		Status  int    `json:"status"`
	}
	path := "/v1/bot/groups/" + group + "/threads"
	var err error
	var title string
	if child == "" {
		// No invitations, source message, user identity or OBO fallback.
		if err := im.CheckPlatformWrite(ctx); err != nil {
			return RelayThreadInfo{}, err
		}
		digest := sha256.Sum256([]byte(key))
		title = fmt.Sprintf("知识转询-%x", digest[:8])
		err = a.api.post(ctx, path, map[string]string{"name": title}, &resp)
	} else {
		err = a.api.request(ctx, http.MethodGet, path+"/"+child, nil, &resp)
	}
	if err == nil && (resp.Group != group || !relayChild(resp.Child) || (child != "" && resp.Child != child) ||
		resp.Kind != 5 || resp.Channel != group+"____"+resp.Child || resp.Creator != a.uid ||
		(resp.Status != 1 && (child == "" || resp.Status != 2 && resp.Status != 3))) {
		err = errRelayProtocol
	}
	if err == nil && resp.Status == 3 {
		return RelayThreadInfo{}, errRelayDeleted
	}
	if err != nil {
		if child == "" {
			// On write-uncertain error, perform a read-only GET /threads scan
			// matching (creator_uid == a.uid, deterministic title, status == 1)
			// before declaring ErrRelayWriteUnknown.
			if info, ok := a.reconcileCreatedThread(ctx, group, title); ok {
				logger.Infof(ctx, "[Relay] reconciled uncertain CreateRelayThread via read-only GET /threads")
				return info, nil
			}
			return RelayThreadInfo{}, errors.Join(ErrRelayWriteUnknown, err)
		}
		return RelayThreadInfo{}, err
	}
	return RelayThreadInfo{GroupID: group, SubareaID: resp.Child, Writable: resp.Status == 1, Archived: resp.Status == 2}, nil
}

func (a *Adapter) reconcileCreatedThread(ctx context.Context, group, title string) (RelayThreadInfo, bool) {
	if ctx.Err() != nil || title == "" {
		return RelayThreadInfo{}, false
	}
	type threadItem struct {
		Group   string `json:"group_no"`
		Child   string `json:"short_id"`
		Name    string `json:"name"`
		Kind    int    `json:"channel_type"`
		Channel string `json:"channel_id"`
		Creator string `json:"creator_uid"`
		Status  int    `json:"status"`
	}
	const (
		pageSize = 100
		maxPages = 10
	)
	seen := make(map[string]bool)
	total := -1
	var match *RelayThreadInfo
	inspect := func(threads []threadItem) bool {
		for _, t := range threads {
			if t.Child != "" {
				if seen[t.Child] {
					return false
				}
				seen[t.Child] = true
			}
			if t.Group != group || !relayChild(t.Child) || t.Kind != 5 || t.Channel != group+"____"+t.Child ||
				t.Creator != a.uid || t.Name != title || t.Status != 1 {
				continue
			}
			if match != nil {
				// Ambiguous duplicate titles: fail closed.
				return false
			}
			info := RelayThreadInfo{GroupID: group, SubareaID: t.Child, Writable: true}
			match = &info
		}
		return true
	}
	for pageIndex := 1; pageIndex <= maxPages; pageIndex++ {
		var raw json.RawMessage
		path := fmt.Sprintf("/v1/bot/groups/%s/threads?page_index=%d&page_size=%d", group, pageIndex, pageSize)
		if err := a.api.request(ctx, http.MethodGet, path, nil, &raw); err != nil {
			return RelayThreadInfo{}, false
		}
		trimmed := bytes.TrimSpace(raw)
		if len(trimmed) == 0 {
			return RelayThreadInfo{}, false
		}
		if trimmed[0] == '[' {
			var list []threadItem
			if json.Unmarshal(trimmed, &list) != nil || !inspect(list) {
				return RelayThreadInfo{}, false
			}
			break
		}
		var page struct {
			Count *int         `json:"count"`
			List  []threadItem `json:"list"`
		}
		if json.Unmarshal(trimmed, &page) != nil || page.Count == nil || *page.Count < 0 || page.List == nil {
			return RelayThreadInfo{}, false
		}
		if total >= 0 && total != *page.Count {
			return RelayThreadInfo{}, false
		}
		total = *page.Count
		if len(page.List) == 0 || !inspect(page.List) {
			return RelayThreadInfo{}, false
		}
		if len(seen) >= total || len(page.List) < pageSize {
			break
		}
	}
	if match == nil || (total >= 0 && len(seen) < total) {
		return RelayThreadInfo{}, false
	}
	return *match, true
}

// SendRelayQuestion performs exactly one native send after caller-side checks
// and reservation. The parent group is never used as a fallback destination.
func (a *Adapter) SendRelayQuestion(ctx context.Context, group, child, botUID, text string) (RelayReceipt, error) {
	return a.sendRelayQuestionFrom(ctx, group, child, botUID, text, 0)
}

var relaySeqReconcileBackoffs = []time.Duration{150 * time.Millisecond, 450 * time.Millisecond, 1200 * time.Millisecond}

func (a *Adapter) sendRelayQuestionFrom(ctx context.Context, group, child, botUID, text string, startAfter uint32) (RelayReceipt, error) {
	if !relayGroup.MatchString(group) || !relayChild(child) || !relayBot.MatchString(botUID) ||
		a.api == nil || a.uid == "" || botUID == a.uid || strings.TrimSpace(text) == "" ||
		!utf8.ValidString(text) || utf8.RuneCountInString(text) > 2000 {
		return RelayReceipt{}, errRelayProtocol
	}
	if err := ctx.Err(); err != nil {
		return RelayReceipt{}, err
	}
	if err := im.CheckPlatformWrite(ctx); err != nil {
		return RelayReceipt{}, err
	}
	label := "@" + botUID
	req := map[string]any{
		"channel_id": group + "____" + child, "channel_type": 5,
		"payload": map[string]any{
			"type": 1, "content": label + " " + text,
			"mention": wire.Mention{UIDs: []string{botUID}, Entities: []wire.Entity{{UID: botUID, Length: len(label)}}},
		},
	}
	var result struct {
		ID    json.RawMessage `json:"message_id"`
		Seq   json.RawMessage `json:"message_seq"`
		Error json.RawMessage `json:"error"`
	}
	if err := a.api.post(ctx, "/v1/bot/sendMessage", req, &result); err != nil {
		return RelayReceipt{}, errors.Join(ErrRelayWriteUnknown, err)
	}
	id := wire.ReadID(result.ID)
	if id == "" || len(result.Error) != 0 && string(result.Error) != "null" {
		return RelayReceipt{}, ErrRelayWriteUnknown
	}
	switch string(result.Seq) {
	case "", "null", "0", `"0"`:
		// No usable sequence. Reconcile against the original message ID below.
	default:
		seq, err := strconv.ParseUint(wire.ReadID(result.Seq), 10, 32)
		if err != nil || seq == 0 {
			return RelayReceipt{}, ErrRelayWriteUnknown
		}
		return RelayReceipt{ID: id, Seq: uint32(seq)}, nil
	}
	// Some deployments acknowledge the message ID before assigning its
	// sequence. Inspect only this child with backoff starting from startAfter;
	// never retry the outbound write.
	seqBackoffs := a.seqReconcileBackoffs()
	for attempt := 0; attempt <= len(seqBackoffs); attempt++ {
		if attempt > 0 {
			timer := time.NewTimer(seqBackoffs[attempt-1])
			select {
			case <-ctx.Done():
				timer.Stop()
				return RelayReceipt{}, ErrRelayWriteUnknown
			case <-timer.C:
			}
		}
		cursor := startAfter
		for range 10 {
			page, err := a.ReadRelayPage(ctx, group, child, cursor)
			if err != nil || len(page) == 0 {
				break
			}
			for _, m := range page {
				if m.ID == id {
					if m.SenderID != a.uid || m.Type != 1 || !m.explicitMention || m.MentionUID != botUID || m.ambiguousRecipient || m.Text != label+" "+text {
						return RelayReceipt{}, ErrRelayWriteUnknown
					}
					logger.Infof(ctx, "[Relay] reconciled missing message_seq via read-only ReadRelayPage")
					return RelayReceipt{ID: id, Seq: m.Seq}, nil
				}
				cursor = m.Seq
			}
			if len(page) < relayPageSize {
				break
			}
		}
	}
	return RelayReceipt{}, ErrRelayWriteUnknown
}

const relayPageSize = 25

var relayGapRetryBackoffs = []time.Duration{100 * time.Millisecond, 250 * time.Millisecond}

// ReadRelayPage reads forward from an exclusive cursor. Never ask for start=0
// (the latest page), skip a persistent gap or advance past an unverifiable event.
func (a *Adapter) ReadRelayPage(ctx context.Context, group, child string, after uint32) ([]RelayMessage, error) {
	if !relayGroup.MatchString(group) || !relayChild(child) || after == math.MaxUint32 || a.api == nil || a.uid == "" {
		return nil, errRelayProtocol
	}
	const limit = relayPageSize
	channel := group + "____" + child
	req := map[string]any{"channel_id": channel, "channel_type": 5, "start_message_seq": after + 1, "end_message_seq": 0, "limit": limit, "pull_mode": 1}
	gapBackoffs := a.gapRetryBackoffs()
	for attempt := 0; attempt <= len(gapBackoffs); attempt++ {
		if attempt > 0 {
			timer := time.NewTimer(gapBackoffs[attempt-1])
			select {
			case <-ctx.Done():
				timer.Stop()
				return nil, ctx.Err()
			case <-timer.C:
			}
		}
		var page struct {
			Messages []syncedGroupMessage `json:"messages"`
		}
		if err := a.api.post(ctx, "/v1/bot/messages/sync", req, &page); err != nil {
			return nil, err
		}
		if page.Messages == nil || len(page.Messages) > limit {
			return nil, errRelayProtocol
		}
		slices.SortFunc(page.Messages, func(a, b syncedGroupMessage) int { return cmp.Compare(a.Sequence, b.Sequence) })
		out := make([]RelayMessage, 0, len(page.Messages))
		seen := make(map[string]RelayMessage, len(page.Messages))
		cursor := after
		gapped := false
		for _, entry := range page.Messages {
			if entry.Channel != channel || entry.Kind != 5 || entry.Sequence == 0 || entry.Sequence <= cursor {
				return nil, errRelayProtocol
			}
			if entry.Sequence > cursor+1 {
				// Retry briefly to rule out out-of-order arrival. If the gap
				// persists, fail closed instead of pretending the page is complete.
				gapped = true
				if attempt == len(gapBackoffs) {
					logger.Warnf(ctx, "[Relay] persistent sequence gap %d -> %d in thread after %d retries", cursor, entry.Sequence, attempt)
				}
				break
			}
			msg, err := decodeRelayMessage(entry)
			if err != nil {
				return nil, errRelayProtocol
			}
			if prior, ok := seen[msg.ID]; ok {
				// A progress card may be edited in place. A duplicated ID cannot
				// change the sender, quote, native recipient or a final answer.
				if prior.Type != 17 || msg.Type != 17 || prior.Text != "" || prior.SenderID != msg.SenderID ||
					prior.QuoteID != msg.QuoteID || prior.quoteSender != msg.quoteSender ||
					prior.MentionUID != msg.MentionUID || prior.ambiguousRecipient || msg.ambiguousRecipient {
					return nil, errRelayProtocol
				}
			}
			seen[msg.ID] = msg
			out = append(out, msg)
			cursor = entry.Sequence
		}
		if !gapped {
			return out, nil
		}
	}
	return nil, errRelaySequenceGap
}

func decodeRelayMessage(entry syncedGroupMessage) (RelayMessage, error) {
	msg := RelayMessage{ID: wire.ReadID(entry.ID), SenderID: entry.Sender, Seq: entry.Sequence}
	if msg.ID == "" || !validCardIdentifier(msg.SenderID, 128) || entry.Setting&2 != 0 || len(entry.Payload) == 0 {
		return RelayMessage{}, errRelayProtocol
	}
	switch string(entry.Deleted) {
	case "", "false", "0":
	default:
		return RelayMessage{}, errRelayProtocol
	}
	data := entry.Payload
	if data[0] == '"' {
		var encoded string
		if json.Unmarshal(data, &encoded) != nil {
			return RelayMessage{}, errRelayProtocol
		}
		decoded, err := base64.StdEncoding.DecodeString(encoded)
		if err != nil {
			return RelayMessage{}, errRelayProtocol
		}
		data = decoded
	}
	var p struct {
		wire.Payload
		Mention struct {
			wire.Mention
			All    json.RawMessage `json:"all"`
			AIs    json.RawMessage `json:"ais"`
			Humans json.RawMessage `json:"humans"`
		} `json:"mention"`
	}
	if !utf8.Valid(data) || json.Unmarshal(data, &p) != nil || p.Type <= 0 {
		return RelayMessage{}, errRelayProtocol
	}
	msg.Type = p.Type
	// Never downgrade a broadcast, conflicting entity or multiple recipients
	// into an ordinary unaddressed answer. Keep the original outbound text
	// intact for exact receipt reconciliation.
	for _, flag := range []json.RawMessage{p.Mention.All, p.Mention.AIs, p.Mention.Humans} {
		switch string(flag) {
		case "", "false", "0", "null":
		default:
			msg.ambiguousRecipient = true
		}
	}
	addRecipient := func(uid string) {
		if uid == "" || msg.MentionUID != "" && uid != msg.MentionUID {
			msg.ambiguousRecipient = true
		}
		msg.MentionUID = uid
	}
	msg.explicitMention = len(p.Mention.UIDs) == 1
	for _, uid := range p.Mention.UIDs {
		addRecipient(uid)
	}
	msg.mentionEntities = p.Mention.Entities
	for _, e := range msg.mentionEntities {
		addRecipient(e.UID)
	}
	switch p.Type {
	case 1, 14:
		msg.Text = p.Text()
	case 8:
		msg.fileName, msg.fileURL, msg.fileSize = attachmentFileName(&p.Payload), p.URL, p.Size
		if strings.TrimSpace(p.URL) == "" {
			msg.Type = 0
		}
	case 17:
		msg.Text = relayFinalCardText(data)
	}
	if p.Reply != nil {
		msg.quoteSender = p.Reply.Sender
		msg.QuoteID = wire.ReadID(p.Reply.ID)
		if msg.QuoteID == "" {
			return RelayMessage{}, errRelayProtocol
		}
	}
	return msg, nil
}
