package octo

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Tencent/WeKnora/internal/im"
	oi "github.com/Tencent/WeKnora/internal/octointegration"
	"github.com/Tencent/WeKnora/internal/types"
	"golang.org/x/text/unicode/norm"
	"gorm.io/gorm/clause"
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
	if expert.Purpose() != "" || len(f.in.Assignments) > 0 {
		current, e := f.load(ctx)
		if e != nil {
			return e
		}
		previous, ok := types.OctoAddressedQuestion(prior.Extra)
		if !ok {
			previous = prior.Content
		}
		// A new question about the same product does not necessarily refer
		// to the preceding task. A new operation always needs its own turn.
		continuation := len(f.in.Assignments) == 1 && f.in.Assignments[0].ContinueTopic
		if len(f.in.Assignments) == 0 {
			continuation = oi.IsRelayContinuation(current.Question)
		}
		if oi.RelayQuestionIntent(current.Question) != oi.RelayConsult ||
			(quote == "" && !continuation && !sameRelayQuestion(previous, current.Question)) {
			return oi.ErrRelayTopicClosed
		}
	}
	// Failure while inspecting an otherwise matching topic is not permission
	// to silently send the same question via a new child.
	linked := false
	defer func() {
		if !linked {
			f.continuityBlocked = true
		}
	}()
	n, err := f.native(ctx, t)
	if err != nil {
		return err
	}
	if err = n.verify(ctx, t); err != nil {
		return err
	}
	reason, err := n.Adapter.relayThreadReason(ctx, t.GroupID, h.SubareaID)
	if err != nil {
		return err
	}
	if reason == "" {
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
		linked = true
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
	plan, err := f.source.relayPlan(ctx, prior.MessageID)
	if err != nil || plan.TargetID != t.ID || plan.Revision != t.Revision {
		return oi.ErrRelayDenied
	}
	lead := strings.HasPrefix(plan.Child, "lead:")
	if lead {
		q, ok = previousLeadQuestion(q, plan.Child)
		if !ok {
			return oi.ErrRelayDenied
		}
	}
	if (!lead && strings.ContainsAny(q, ";；\n\r")) || (expert.Purpose() == "" && !relayDisclosureSafe(q, true)) ||
		(expert.Purpose() != "" && oi.RelayQuestionIntent(q) != oi.RelayConsult) {
		return oi.ErrRelayDenied
	}
	f.previousQuestion = strings.Join(strings.Fields(norm.NFKC.String(q)), " ")
	if expert.Purpose() != "" {
		f.previousQuestion = strings.TrimSpace(q)
	}
	if utf8.RuneCountInString(f.previousQuestion) > 240 {
		if expert.Purpose() != "" {
			return oi.ErrRelayDenied
		}
		f.previousQuestion = string([]rune(f.previousQuestion)[:240]) + "…（节选）"
	}
	f.followup, f.history = h.ID, h
	f.previousGeneration = h.Generation
	f.origin.Generation = h.Generation + 1
	f.rebuildReason = reason
	linked = true
	return nil
}

func sameRelayQuestion(a, b string) bool {
	normalized := func(s string) string {
		return strings.TrimRight(strings.Join(strings.Fields(norm.NFKC.String(s)), " "), "。?!")
	}
	return strings.EqualFold(normalized(a), normalized(b))
}

// Persist the basis for replacement without copying prior messages. The
// native thread claim remains the single write fence across processes.
func (f *relayChannel) pinRebuild(ctx context.Context, t oi.RelayTarget, key string) error {
	if key == "" || f.history.SubareaID == "" || t.ID != f.history.TargetID || t.Revision != f.history.Revision ||
		f.origin.Generation != f.history.Generation+1 || (f.rebuildReason != "deleted" && f.rebuildReason != "inferred_unavailable") {
		return oi.ErrRelayDenied
	}
	turns, err := f.store.ExistingRelayTurns(ctx, t.TenantID, f.origin, f.original)
	if err != nil || len(turns) != 0 {
		return oi.ErrRelayInFlight
	}
	pin := relayClaim{
		TenantID: t.TenantID, Kind: "topic_rebuild", RequestKey: relayKey(key), TargetID: t.ID, Revision: t.Revision,
		Child: relayKey(f.history.SubareaID), Receipt: f.rebuildReason,
	}
	db := f.source.db.WithContext(ctx)
	if err := db.Clauses(clause.OnConflict{DoNothing: true}).Create(&pin).Error; err != nil {
		return err
	}
	var saved relayClaim
	if db.Where("tenant_id=? AND kind=? AND request_key=?", pin.TenantID, pin.Kind, pin.RequestKey).Take(&saved).Error != nil || saved != pin {
		return oi.ErrRelayDenied
	}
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
	reason, err := a.relayThreadReason(ctx, group, child)
	return reason != "", err
}

func (a *Adapter) relayThreadReason(ctx context.Context, group, child string) (string, error) {
	info, err := a.InspectRelayThread(ctx, group, child)
	switch {
	case errors.Is(err, errRelayDeleted):
		return "deleted", nil
	case errors.Is(err, errRelayQueryFailed):
		if !a.relayChildAbsent(ctx, group, child) {
			return "", err
		}
		_, second := a.InspectRelayThread(ctx, group, child)
		if errors.Is(second, errRelayDeleted) {
			return "deleted", nil
		}
		if errors.Is(second, errRelayQueryFailed) {
			return "inferred_unavailable", nil
		}
		return "", err
	case err != nil:
		return "", err
	case info.Archived || !info.Writable:
		return "", oi.ErrRelayTopicClosed
	default:
		return "", nil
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

// The inbound message can include other tasks that were never disclosed.
// Reconstruct only an exact, authorized match to the single-member digest.
// A missing, malformed or multi-member proof cannot authorize a rebuild.
func previousLeadQuestion(original, proof string) (string, bool) {
	fields := strings.Split(proof, ":")
	if len(fields) != 4 || fields[0] != "lead" || len(fields[1]) != 48 || len(fields[2]) != 64 || len(original) > 8000 {
		return "", false
	}
	n, err := strconv.Atoi(fields[3])
	if err != nil || n <= 0 || n > len(original) {
		return "", false
	}
	// Reconstruct the exact disclosed bytes, including punctuation. The length
	// bounds the search; compare the digest before validating the native span.
	for start := range original {
		if start+n > len(original) {
			break
		}
		q := original[start : start+n]
		if relayKey(q) == fields[2] && oi.ValidLeadRelayQuestion(original, q) {
			return q, true
		}
	}
	return "", false
}
