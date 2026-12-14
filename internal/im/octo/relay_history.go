package octo

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Tencent/WeKnora/internal/im"
	oi "github.com/Tencent/WeKnora/internal/octointegration"
	"github.com/Tencent/WeKnora/internal/types"
	"golang.org/x/text/unicode/norm"
)

// continueTopic runs before reserving a plan. Never migrate a sent or
// uncertain question to a replacement thread, even after a process restart.
func (f *relayChannel) continueTopic(ctx context.Context, before time.Time, selected string) error {
	var quote string
	if q := f.msg.Quote; q != nil {
		if q.SenderID != f.source.uid || q.MessageID == "" {
			return oi.ErrRelayDenied
		}
		quote = q.MessageID
	}
	h, err := f.store.RelayHistory(ctx, f.in.TenantID, f.origin, quote, before)
	if err != nil {
		return err
	}
	t, ok := f.candidates[h.TargetID]
	if !ok || selected != "" && selected != t.ID || t.Revision != h.Revision || h.Generation <= 0 || h.Generation >= f.origin.Generation {
		return oi.ErrRelayDenied
	}
	expert, err := f.store.ExternalExpert(ctx, t)
	if err != nil || !expert.CanReuse() {
		return oi.ErrRelayTopicClosed
	}
	var row Inbox
	var prior im.IncomingMessage
	var grant im.ExecutionScope
	if f.source.inboxQuery(ctx, h.OriginalID).Where("state = ?", "delivered").Take(&row).Error != nil ||
		json.Unmarshal([]byte(row.Input), &prior) != nil || json.Unmarshal([]byte(row.Authority), &grant) != nil ||
		prior.MessageID != h.OriginalID || !f.source.sameTeamConversation(&prior, f.msg) ||
		relayScopeKey(grant) != relayScopeKey(*f.scope) {
		return oi.ErrRelayDenied
	}
	if quote == "" && (row.UpdatedAt.After(before) || !f.uninterruptedTopic(ctx, row.CreatedAt, before, h.OriginalID)) {
		return oi.ErrRelayDenied
	}
	n, err := f.native(ctx, t)
	if err != nil {
		return err
	}
	if err = n.verify(ctx, t); err != nil {
		return err
	}
	deleted, err := n.Adapter.relayThreadMissing(ctx, t.GroupID, h.SubareaID)
	if err != nil {
		return err
	}
	if !deleted {
		// Do not send into a room with intervening traffic. A recovered
		// receipt may already have sent this question, so leave reconciliation
		// to the pinned plan and its exact question sequence.
		turns, e := f.store.ExistingRelayTurns(ctx, f.in.TenantID, f.origin, f.original)
		if e != nil || h.CursorSeq == 0 {
			return oi.ErrRelayDenied
		}
		if len(turns) == 0 {
			tail, e := n.Adapter.ReadRelayPage(ctx, t.GroupID, h.SubareaID, h.CursorSeq)
			if e != nil || len(tail) != 0 {
				return oi.ErrRelayTopicClosed
			}
		}
		f.followup, f.history = h.ID, h
		f.origin.Generation = h.Generation
		return nil
	}
	// Keep the subject even when the immediately preceding input was only
	// "another example". The root must belong to this exact delivered thread.
	if h.FirstID != "" && h.FirstID != h.OriginalID {
		var root Inbox
		var question im.IncomingMessage
		var authority im.ExecutionScope
		if f.source.inboxQuery(ctx, h.FirstID).Where("state = ?", "delivered").Take(&root).Error != nil ||
			json.Unmarshal([]byte(root.Input), &question) != nil || json.Unmarshal([]byte(root.Authority), &authority) != nil ||
			question.MessageID != h.FirstID || !f.source.sameTeamConversation(&question, f.msg) || relayScopeKey(authority) != relayScopeKey(*f.scope) {
			return oi.ErrRelayDenied
		}
		prior = question
	}
	// Only re-use the previously disclosed, single-product question. Never
	// copy quote payloads, historical replies, local results or attachments.
	q, ok := types.OctoAddressedQuestion(prior.Extra)
	if !ok {
		q = prior.Content
	}
	if strings.ContainsAny(q, ";；\n\r") || !relayDisclosureSafe(q, true) {
		return oi.ErrRelayDenied
	}
	f.previousQuestion = strings.Join(strings.Fields(norm.NFKC.String(q)), " ")
	if utf8.RuneCountInString(f.previousQuestion) > 240 {
		f.previousQuestion = string([]rune(f.previousQuestion)[:240]) + "…（节选）"
	}
	f.followup, f.history = h.ID, h
	f.previousGeneration = h.Generation
	f.origin.Generation = h.Generation + 1
	return nil
}

// An intervening local question breaks implicit context even when no relay
// turn was created. Filter in storage without loading other users' messages.
func (f *relayChannel) uninterruptedTopic(ctx context.Context, start, end time.Time, original string) bool {
	db := f.source.db.WithContext(ctx).Model(&Inbox{}).
		Where("tenant_id=? AND channel_id=? AND created_at>=? AND created_at<=?", f.in.TenantID, f.origin.ChannelID, start, end).
		Where("message_id NOT IN ?", []string{original, f.original})
	switch db.Name() {
	case "postgres":
		db = db.Where("input::jsonb->>'UserID'=? AND input::jsonb->>'ChatID'=? AND input::jsonb->>'ThreadID'=?", f.msg.UserID, f.msg.ChatID, f.msg.ThreadID)
	case "sqlite":
		db = db.Where("json_extract(input,'$.UserID')=? AND json_extract(input,'$.ChatID')=? AND json_extract(input,'$.ThreadID')=?", f.msg.UserID, f.msg.ChatID, f.msg.ThreadID)
	default:
		return false
	}
	var count int64
	return db.Count(&count).Error == nil && count == 0
}

// CheckRelayPrevious authorizes only the historical reference. Every actual
// read or write still requires a separately verified live child.
func (f *relayChannel) CheckRelayPrevious(ctx context.Context, t oi.RelayTarget, o oi.RelayOrigin, child string) error {
	prior := f.origin
	prior.Generation = f.previousGeneration
	if o != prior || prior.Generation <= 0 || f.history.ID != f.followup || f.history.TargetID != t.ID ||
		f.history.Revision != t.Revision || f.history.SubareaID != child || f.previousQuestion == "" {
		return oi.ErrRelayDenied
	}
	return f.CheckRelayOrigin(ctx, t, f.origin)
}

// On the pinned Bot API deleted and failed detail queries share a code.
// Rebuild only for an explicit tombstone or repeated semantic query failures
// around a complete, consistent active roster. Archive, network, auth, bare
// HTTP errors and malformed or changing pages never imply deletion.
func (a *Adapter) relayThreadMissing(ctx context.Context, group, child string) (bool, error) {
	info, err := a.InspectRelayThread(ctx, group, child)
	switch {
	case errors.Is(err, errRelayDeleted):
		return true, nil
	case errors.Is(err, errRelayQueryFailed):
		if !a.relayChildAbsent(ctx, group, child) {
			return false, err
		}
		_, second := a.InspectRelayThread(ctx, group, child)
		if errors.Is(second, errRelayQueryFailed) || errors.Is(second, errRelayDeleted) {
			return true, nil
		}
		return false, err
	case err != nil:
		return false, err
	case info.Archived || !info.Writable:
		return false, oi.ErrRelayTopicClosed
	default:
		return false, nil
	}
}

func (a *Adapter) relayChildAbsent(ctx context.Context, group, child string) bool {
	const size = 100
	seen := map[string]bool{}
	total := -1
	for index := 1; index <= 50; index++ {
		var page struct {
			Count *int `json:"count"`
			List  []struct {
				Group   string `json:"group_no"`
				Child   string `json:"short_id"`
				Kind    int    `json:"channel_type"`
				Channel string `json:"channel_id"`
				Status  int    `json:"status"`
			} `json:"list"`
		}
		path := fmt.Sprintf("/v1/bot/groups/%s/threads?page_index=%d&page_size=%d", group, index, size)
		if a.api.request(ctx, http.MethodGet, path, nil, &page) != nil || page.Count == nil || *page.Count < 0 ||
			page.List == nil || total >= 0 && total != *page.Count || len(page.List) != min(size, *page.Count-len(seen)) {
			return false
		}
		total = *page.Count
		for _, r := range page.List {
			if r.Group != group || !relayChild(r.Child) || r.Kind != 5 || r.Channel != group+"____"+r.Child || r.Status != 1 || seen[r.Child] || r.Child == child {
				return false
			}
			seen[r.Child] = true
		}
		if len(seen) == total {
			return true
		}
	}
	return false
}
