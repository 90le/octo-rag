package octo

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"path"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/Tencent/WeKnora/internal/agent/collaboration"
	"github.com/Tencent/WeKnora/internal/im"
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
	// QuestionCheck is the final durable-control gate immediately before a
	// native question send. It runs after every preflight and claim check.
	QuestionCheck func(context.Context, oi.RelayTarget) error
	// Enabled only by the channel that verified a persisted question in
	// a dedicated thread. A general-purpose history reader stays strict.
	dedicated           bool
	onQuestionConfirmed func() error
	questionConfirmed   func()
	// These values come only from the previously delivered turn in the same
	// authenticated employee session. A gap never permits unquoted replies.
	previousChild      string
	previousEnd        uint32
	settled            *settledSyncCache
	settleWaitOverride *time.Duration
}

func (n *RelayNative) settleWait() time.Duration {
	if n != nil && n.settleWaitOverride != nil {
		return *n.settleWaitOverride
	}
	if n != nil && n.Adapter != nil {
		return n.Adapter.relaySettleWait()
	}
	return defaultRelaySettleWait
}

type settledSyncKey struct {
	targetID string
	revision int64
	groupID  string
	botUID   string
	child    string
	question string
	through  uint32
}

type settledSyncEntry struct {
	page oi.RelayReplyPage
	at   time.Time
	uses int
}

type relayScanKey struct {
	targetID string
	revision int64
	groupID  string
	botUID   string
	child    string
	question string
	start    uint32
}

type relayScanState struct {
	messages       []oi.RelayReply
	lastSeq        uint32
	exclusive      bool
	hasProgress    bool
	bodyObservedAt time.Time
	bodyEndSeq     uint32
	bodyCount      int
	updatedAt      time.Time
}

type settledSyncCache struct {
	mu      sync.Mutex
	entries map[settledSyncKey]settledSyncEntry
	scans   map[relayScanKey]*relayScanState
}

func newSettledSyncCache() *settledSyncCache {
	return &settledSyncCache{
		entries: make(map[settledSyncKey]settledSyncEntry),
		scans:   make(map[relayScanKey]*relayScanState),
	}
}

const (
	settledSyncTTL     = 5 * time.Second
	settledSyncMaxUses = 2
	relayScanStateTTL  = 15 * time.Minute
)

func (c *settledSyncCache) getScan(t oi.RelayTarget, child, question string, start uint32) (relayScanState, bool) {
	if c == nil || start == 0 {
		return relayScanState{}, false
	}
	key := relayScanKey{t.ID, t.Revision, t.GroupID, t.BotUID, child, question, start}
	c.mu.Lock()
	defer c.mu.Unlock()
	st, ok := c.scans[key]
	if !ok || st == nil || time.Since(st.updatedAt) > relayScanStateTTL {
		delete(c.scans, key)
		return relayScanState{}, false
	}
	cp := *st
	cp.messages = slices.Clone(st.messages)
	return cp, true
}

func (c *settledSyncCache) putScan(t oi.RelayTarget, child, question string, start uint32, st relayScanState) {
	if c == nil || start == 0 {
		return
	}
	key := relayScanKey{t.ID, t.Revision, t.GroupID, t.BotUID, child, question, start}
	cp := st
	cp.messages = slices.Clone(st.messages)
	cp.updatedAt = time.Now()
	c.mu.Lock()
	if c.scans == nil {
		c.scans = make(map[relayScanKey]*relayScanState)
	}
	c.scans[key] = &cp
	c.mu.Unlock()
}

func (c *settledSyncCache) put(t oi.RelayTarget, child, question string, through uint32, page oi.RelayReplyPage) {
	if c == nil || through == 0 || !page.Complete {
		return
	}
	key := settledSyncKey{t.ID, t.Revision, t.GroupID, t.BotUID, child, question, through}
	stored := oi.RelayReplyPage{Messages: slices.Clone(page.Messages), Complete: true}
	c.mu.Lock()
	c.entries[key] = settledSyncEntry{page: stored, at: time.Now(), uses: settledSyncMaxUses}
	c.mu.Unlock()
}

func (c *settledSyncCache) take(t oi.RelayTarget, child, question string, through uint32) (oi.RelayReplyPage, bool) {
	if c == nil || through == 0 {
		return oi.RelayReplyPage{}, false
	}
	key := settledSyncKey{t.ID, t.Revision, t.GroupID, t.BotUID, child, question, through}
	c.mu.Lock()
	entry, ok := c.entries[key]
	if ok {
		entry.uses--
		if entry.uses <= 0 || time.Since(entry.at) > settledSyncTTL {
			delete(c.entries, key)
		} else {
			c.entries[key] = entry
		}
	}
	c.mu.Unlock()
	if !ok || time.Since(entry.at) > settledSyncTTL {
		return oi.RelayReplyPage{}, false
	}
	return oi.RelayReplyPage{Messages: slices.Clone(entry.page.Messages), Complete: entry.page.Complete}, true
}

func (n *RelayNative) settledCache() *settledSyncCache {
	return n.settled
}

func trimRelayPageThrough(page oi.RelayReplyPage, through uint32) oi.RelayReplyPage {
	out := make([]oi.RelayReply, 0, len(page.Messages))
	for _, m := range page.Messages {
		out = append(out, m)
		if m.Seq == through {
			break
		}
	}
	return oi.RelayReplyPage{Messages: out, Complete: page.Complete}
}

const (
	relayDone    = "[RELAY_DONE]"
	relayMaxSpan = 256 // matches the upper bound for one verified reply history
)

func relayPreSendError(ctx context.Context, err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, ErrRelayWriteUnknown) || errors.Is(err, oi.ErrRelayInFlight) {
		return err
	}
	var typed *oi.RelayNotSentError
	if errors.As(err, &typed) {
		return err
	}
	if ctxErr := ctx.Err(); ctxErr != nil {
		return oi.NewRelayNotSentCause(ctxErr)
	}
	return oi.NewRelayNotSentCause(err)
}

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
	if err := n.verify(withoutForceFresh(ctx), t); err != nil {
		return empty, err
	}
	if currentID == "" {
		if err := im.CheckPlatformWrite(ctx); err != nil {
			return empty, oi.NewRelayNotSentCause(err)
		}
		id, seq, fresh, err := n.Claims.Claim(ctx, t, "thread", key, "")
		if err != nil {
			return empty, err
		}
		if fresh {
			if id != "" || seq != 0 {
				return empty, oi.ErrRelayDenied
			}
			if err := n.verify(withForceFresh(ctx), t); err != nil {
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

// AskRelayProduct sends only the approved question with a native mention.
// External tool choice belongs to the receiving agent.
func (n *RelayNative) AskRelayProduct(ctx context.Context, t oi.RelayTarget, child, key, text string) (string, error) {
	if n == nil || strings.TrimSpace(text) == "" {
		return "", relayPreSendError(ctx, oi.ErrRelayDenied)
	}
	if oi.RelayQuestionIntent(text) == "" {
		return "", relayPreSendError(ctx, oi.ErrRelayDenied)
	}
	if key == "" || !utf8.ValidString(text) || strings.Contains(text, relayDone) ||
		utf8.RuneCountInString(text) > 2000 {
		return "", relayPreSendError(ctx, oi.ErrRelayDenied)
	}
	if err := n.verifyChild(withoutForceFresh(ctx), t, child); err != nil {
		return "", relayPreSendError(ctx, err)
	}
	if err := im.CheckPlatformWrite(ctx); err != nil {
		return "", relayPreSendError(ctx, err)
	}
	id, seq, fresh, err := n.Claims.Claim(ctx, t, "question", key, child)
	if err != nil {
		return "", relayPreSendError(ctx, err)
	}
	if !fresh {
		if !wire.DecimalID(id) || seq == 0 {
			return "", ErrRelayWriteUnknown
		}
		return id, nil
	}
	if id != "" || seq != 0 {
		return "", relayPreSendError(ctx, oi.ErrRelayDenied)
	}
	if err := n.verify(withForceFresh(ctx), t); err != nil {
		return "", relayPreSendError(ctx, err)
	}
	if n.QuestionCheck != nil {
		if err := n.QuestionCheck(ctx, t); err != nil {
			return "", relayPreSendError(ctx, err)
		}
	}
	if err := ctx.Err(); err != nil {
		return "", relayPreSendError(ctx, err)
	}
	var startAfter uint32
	if n.previousChild == child && n.previousEnd > 0 {
		startAfter = n.previousEnd
	}
	receipt, err := n.Adapter.sendRelayQuestionFrom(ctx, t.GroupID, child, t.BotUID, text, startAfter)
	if err != nil {
		return "", err
	}
	if err := n.record(ctx, t, "question", key, child, receipt.ID, receipt.Seq); err != nil {
		return "", err
	}
	if n.questionConfirmed != nil {
		n.questionConfirmed()
	}
	if n.onQuestionConfirmed != nil {
		if err := n.onQuestionConfirmed(); err != nil {
			return "", err
		}
	}
	return receipt.ID, nil
}

// The platform does not define a universal "finished" status for cards.
// Accept only a static, visible, text-only card with an explicit terminator.
// Do not render adaptive content, open links, run actions or read file URLs.
func relayFinalCardText(data []byte) string {
	var p struct {
		Profile string          `json:"profile"`
		Version string          `json:"card_version"`
		Card    json.RawMessage `json:"card"`
	}
	if len(data) > 64<<10 || json.Unmarshal(data, &p) != nil || (p.Profile != "octo/v1" && p.Profile != "octo/v2") || p.Version != "1.5" {
		return ""
	}
	var card struct {
		Type         string          `json:"type"`
		Version      string          `json:"version"`
		Actions      json.RawMessage `json:"actions"`
		SelectAction json.RawMessage `json:"selectAction"`
		Body         []struct {
			Type      string `json:"type"`
			Text      string `json:"text"`
			Wrap      bool   `json:"wrap"`
			Weight    string `json:"weight"`
			IsVisible *bool  `json:"isVisible"`
		} `json:"body"`
	}
	// Tolerate harmless AdaptiveCard presentation fields (e.g. spacing, size,
	// color, id, $schema) while still rejecting interactive actions, hidden
	// blocks, non-TextBlock elements, and cards without [RELAY_DONE].
	dec := json.NewDecoder(bytes.NewReader(p.Card))
	if dec.Decode(&card) != nil || card.Type != "AdaptiveCard" || card.Version != p.Version ||
		len(card.Actions) > 0 && string(card.Actions) != "null" ||
		len(card.SelectAction) > 0 && string(card.SelectAction) != "null" ||
		len(card.Body) > 32 {
		return ""
	}
	var parts []string
	for _, block := range card.Body {
		if block.Type != "TextBlock" || (block.IsVisible != nil && !*block.IsVisible) {
			return ""
		}
		parts = append(parts, block.Text)
	}
	text := strings.Join(parts, "\n")
	if !strings.HasSuffix(strings.TrimRight(text, "\r\n"), "\n"+relayDone) {
		return ""
	}
	return text
}

// A mention alone never proves which question the sender meant in a reused
// conversation. Conflicting native recipients are also rejected with a quote.
func (m RelayMessage) addressedElsewhere(uid string) bool {
	return m.ambiguousRecipient || m.MentionUID != "" && m.MentionUID != uid || m.quoteSender != "" && m.quoteSender != uid
}

// Preserve explicit quotes, including mismatches. An isolated first turn
// can additionally supply independently verified thread ownership.
func nativeRelayReply(t oi.RelayTarget, child, question string, m RelayMessage, exclusive bool) oi.RelayReply {
	event := oi.RelayReply{GroupID: t.GroupID, SubareaID: child, Seq: m.Seq, ID: m.ID, SenderID: m.SenderID, QuoteID: m.QuoteID, Kind: "progress"}
	if m.SenderID != t.BotUID || m.ID == question {
		return event
	}
	switch m.Type {
	case 1, 14, 8:
	case 17:
		if m.Text == "" {
			return event
		}
	default:
		return event
	}
	if m.QuoteID == "" && exclusive {
		event.VerifiedQuestionID = question
	} else if m.QuoteID != question {
		return event
	}
	if m.Type == 8 {
		event.Kind = "file"
		resolved, err := resolveOctoCDNURL(m.fileURL)
		if err == nil && len(resolved) <= 2048 && validFileURL(resolved, false) && validGeneratedFilename(m.fileName) && path.Ext(m.fileName) != "" && m.fileSize >= 0 && m.fileSize <= maxAttachmentBytes {
			event.FileName, event.FileSize, event.FileProof = m.fileName, m.fileSize, relayKey(m.fileURL)
		}
		return event
	}
	if m.MentionUID != "" && len(m.mentionEntities) != 0 {
		m.Text, _ = questionWithoutBotMention(m.Text, m.mentionEntities, m.MentionUID)
	} else if m.explicitMention {
		// Without offsets, recognize only the exact native UID label used by
		// SendRelayQuestion. Never infer the addressee from a display name.
		m.Text = strings.TrimPrefix(m.Text, "@"+m.MentionUID+" ")
	}
	event.Kind = "text"
	if m.Type == 17 {
		event.Kind = "card"
	}
	event.Text = m.Text
	control := strings.TrimRight(m.Text, "\r\n")
	if strings.TrimLeft(control, "\r\n") == relayDone {
		event.Kind = "end"
		event.Text = ""
		event.Final = true
	} else if body, ok := strings.CutSuffix(control, "\n"+relayDone); ok {
		event.Text = strings.TrimSuffix(body, "\r")
		event.Final = true
	}
	if oi.RelayWaitingText(event.Text) {
		event.Kind, event.Text, event.Final = "progress", "", false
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
	if !n.dedicated {
		return n.readReplies(ctx, t, child, question, start, after, 0)
	}
	// Preserve full prefix integrity from start (for foreign-message and
	// exclusive-thread tracking) while fetching only incremental deltas when no
	// editable progress card is pending in the verified prefix.
	page, state, err := n.readDedicatedReplies(ctx, t, child, question, start)
	if err != nil {
		return page, err
	}
	if !settleBody(page.Messages, after) {
		n.settledCache().putScan(t, child, question, start, state)
		// Record an explicit terminal span read from start so the immediate
		// ReplayReplies call in PollReplies avoids re-reading the same messages.
		for _, m := range page.Messages {
			if m.Seq > after && m.Final {
				n.settledCache().put(t, child, question, m.Seq, trimRelayPageThrough(page, m.Seq))
				break
			}
		}
		// An in-place card update may keep its original sequence. Do not
		// advance a dedicated reader past an unresolved progress event.
		if !slices.ContainsFunc(page.Messages, func(m oi.RelayReply) bool { return m.Final }) &&
			slices.ContainsFunc(page.Messages, func(m oi.RelayReply) bool { return m.Kind == "progress" && m.SenderID == t.BotUID }) {
			return oi.RelayReplyPage{Complete: true}, nil
		}
		return page, nil
	}
	now := time.Now()
	end := relayBodyEnd(page.Messages)
	endSeq := page.Messages[end].Seq
	bodyCount := len(page.Messages)
	alreadyObserved := !state.bodyObservedAt.IsZero() &&
		state.bodyEndSeq == endSeq &&
		state.bodyCount == bodyCount
	if !alreadyObserved {
		state.bodyObservedAt = now
		state.bodyEndSeq = endSeq
		state.bodyCount = bodyCount
	}
	n.settledCache().putScan(t, child, question, start, state)

	// Wait only the remaining adaptive settle window (not a mandatory 2s blind
	// sleep). An early WS wakeup may trigger an early re-sync to detect
	// [RELAY_DONE] or newly arrived chunks, but MUST NOT prematurely finalize
	// an unchanged non-[RELAY_DONE] reply before settleWait elapses.
	settleWait := n.settleWait()
	wakeCh, unsubWake := collaboration.SubscribeRemoteWakeup(child)
	defer unsubWake()

	for {
		wokeEarly := false
		remaining := settleWait - time.Since(state.bodyObservedAt)
		if remaining > 0 {
			timer := time.NewTimer(remaining)
			select {
			case <-ctx.Done():
				timer.Stop()
				return oi.RelayReplyPage{}, ctx.Err()
			case <-wakeCh:
				timer.Stop()
				wokeEarly = true
			case <-timer.C:
			}
		} else if err := ctx.Err(); err != nil {
			return oi.RelayReplyPage{}, err
		}

		if err := n.verify(withoutForceFresh(ctx), t); err != nil {
			return oi.RelayReplyPage{}, err
		}
		info, err := n.Adapter.InspectRelayThread(withForceFresh(ctx), t.GroupID, child)
		if err != nil {
			return oi.RelayReplyPage{}, err
		}
		if !info.Writable || info.Archived {
			return oi.RelayReplyPage{}, oi.ErrRelayTopicClosed
		}
		again, nextState, err := n.readDedicatedReplies(ctx, t, child, question, start)
		if err != nil {
			return oi.RelayReplyPage{}, err
		}
		// If a terminal marker arrived during the settle wait, return immediately
		// without waiting out the remainder of the quiet period.
		for _, m := range again.Messages {
			if m.Seq > after && m.Final {
				n.settledCache().putScan(t, child, question, start, nextState)
				n.settledCache().put(t, child, question, m.Seq, trimRelayPageThrough(again, m.Seq))
				return again, nil
			}
		}
		if !slices.Equal(page.Messages, again.Messages) {
			// Record the updated observation timestamp so the next poll does not
			// sleep again once the new messages have stabilized.
			if nextEnd := relayBodyEnd(again.Messages); nextEnd >= 0 {
				nextState.bodyObservedAt = time.Now()
				nextState.bodyEndSeq = again.Messages[nextEnd].Seq
				nextState.bodyCount = len(again.Messages)
			} else {
				nextState.bodyObservedAt = time.Time{}
				nextState.bodyEndSeq = 0
				nextState.bodyCount = 0
			}
			n.settledCache().putScan(t, child, question, start, nextState)
			// Preserve the cursor until the complete set has settled.
			return oi.RelayReplyPage{Complete: true}, nil
		}
		if wokeEarly && settleWait > 0 && time.Since(state.bodyObservedAt) < settleWait {
			// Spurious or delayed WS wakeup for the already-observed message:
			// keep waiting for the remainder of the quiet period.
			continue
		}
		break
	}
	page.Messages[end].Final = true
	// Two identical verified reads separated by the settle window already prove
	// the complete span from start through end; cache for ReplayReplies.
	through := page.Messages[end].Seq
	n.settledCache().put(t, child, question, through, trimRelayPageThrough(page, through))
	return page, nil
}

func (n *RelayNative) readDedicatedReplies(ctx context.Context, t oi.RelayTarget, child, question string, start uint32) (oi.RelayReplyPage, relayScanState, error) {
	if prev, ok := n.settledCache().getScan(t, child, question, start); ok && !prev.hasProgress && prev.lastSeq > start {
		delta, nextLastSeq, nextExclusive, err := n.readRepliesWithState(ctx, t, child, question, start, prev.lastSeq, 0, prev.exclusive)
		if err != nil {
			return oi.RelayReplyPage{}, relayScanState{}, err
		}
		combined := make([]oi.RelayReply, 0, len(prev.messages)+len(delta.Messages))
		combined = append(combined, prev.messages...)
		combined = append(combined, delta.Messages...)
		hasProgress := prev.hasProgress
		for _, m := range delta.Messages {
			if m.Kind == "progress" {
				hasProgress = true
			}
		}
		st := prev
		st.messages = combined
		st.lastSeq = max(prev.lastSeq, nextLastSeq)
		st.exclusive = nextExclusive
		st.hasProgress = hasProgress
		return oi.RelayReplyPage{Messages: combined, Complete: delta.Complete}, st, nil
	}

	initialExclusive := n.dedicated && (start == 1 || child == n.previousChild && n.previousEnd > 0 && start > n.previousEnd && start-n.previousEnd == 1)
	page, nextLastSeq, nextExclusive, err := n.readRepliesWithState(ctx, t, child, question, start, start, 0, initialExclusive)
	if err != nil {
		return oi.RelayReplyPage{}, relayScanState{}, err
	}
	hasProgress := false
	for _, m := range page.Messages {
		if m.Kind == "progress" {
			hasProgress = true
		}
	}
	st := relayScanState{
		messages:    page.Messages,
		lastSeq:     max(start, nextLastSeq),
		exclusive:   nextExclusive,
		hasProgress: hasProgress,
	}
	if prev, ok := n.settledCache().getScan(t, child, question, start); ok {
		st.bodyObservedAt = prev.bodyObservedAt
		st.bodyEndSeq = prev.bodyEndSeq
		st.bodyCount = prev.bodyCount
	}
	return page, st, nil
}

func settleBody(messages []oi.RelayReply, after uint32) bool {
	i := relayBodyEnd(messages)
	return i >= 0 && messages[i].Seq > after
}

// A trailing progress card is not an answer or part of its replay boundary.
// A verified native attachment may complete the reply without a text caption.
func relayBodyEnd(messages []oi.RelayReply) int {
	end := -1
	for i, m := range messages {
		switch {
		case m.Final:
			return -1
		case m.Kind == "text" && m.Text != "" && !oi.RelayWaitingText(m.Text):
			end = i
		case m.Kind == "file" && (end >= 0 || m.FileProof != ""):
			end = i
		}
	}
	return end
}

// ReplayReplies rebuilds the complete authenticated span through the exact
// terminal event, even when it spans multiple native pages.
func (n *RelayNative) ReplayReplies(ctx context.Context, t oi.RelayTarget, child, question string, through uint32) (oi.RelayReplyPage, error) {
	if n.dedicated && n.settledCache() != nil && wire.DecimalID(question) {
		if settled, ok := n.settledCache().take(t, child, question, through); ok {
			seq, err := n.Claims.QuestionSeq(ctx, t, child, question)
			if err != nil || seq == 0 || through <= seq || through-seq > relayMaxSpan {
				return oi.RelayReplyPage{}, oi.ErrRelayDenied
			}
			if err := n.verify(withoutForceFresh(ctx), t); err != nil {
				return oi.RelayReplyPage{}, err
			}
			return settled, nil
		}
	}
	start, err := n.startSeq(ctx, t, child, question)
	if err != nil {
		return oi.RelayReplyPage{}, err
	}
	if through <= start || through-start > relayMaxSpan {
		return oi.RelayReplyPage{}, oi.ErrRelayDenied
	}
	page, err := n.readReplies(ctx, t, child, question, start, start, through)
	if err == nil && n.dedicated && settleBody(page.Messages, start) {
		page.Messages[relayBodyEnd(page.Messages)].Final = true
	}
	return page, err
}

func (n *RelayNative) readReplies(ctx context.Context, t oi.RelayTarget, child, question string, start, after, through uint32) (oi.RelayReplyPage, error) {
	exclusive := n.dedicated && (start == 1 || child == n.previousChild && n.previousEnd > 0 && start > n.previousEnd && start-n.previousEnd == 1)
	span, _, _, err := n.readRepliesWithState(ctx, t, child, question, start, after, through, exclusive)
	return span, err
}

func (n *RelayNative) readRepliesWithState(ctx context.Context, t oi.RelayTarget, child, question string, start, after, through uint32, exclusive bool) (oi.RelayReplyPage, uint32, bool, error) {
	var span oi.RelayReplyPage
	for {
		page, err := n.Adapter.ReadRelayPage(ctx, t.GroupID, child, after)
		if err != nil {
			return oi.RelayReplyPage{}, after, exclusive, err
		}
		if len(page) == 0 && through != 0 {
			return oi.RelayReplyPage{}, after, exclusive, oi.ErrRelayDenied
		}
		for _, m := range page {
			if m.Seq-start > relayMaxSpan || m.ID == question {
				return oi.RelayReplyPage{}, after, exclusive, oi.ErrRelayDenied
			}
			if m.addressedElsewhere(n.Adapter.uid) {
				// Preserve the sequence, but discard the unrelated payload.
				m.Type = 0
				exclusive = false
			}
			if m.SenderID != t.BotUID || m.QuoteID != "" && m.QuoteID != question {
				exclusive = false
			}
			event := nativeRelayReply(t, child, question, m, exclusive)
			span.Messages = append(span.Messages, event)
			after = m.Seq
			if after == through {
				break
			}
		}
		if through == 0 && (!n.dedicated || len(page) < relayPageSize) || through == after {
			break
		}
		if err := n.verifyChild(ctx, t, child); err != nil {
			return oi.RelayReplyPage{}, after, exclusive, err
		}
	}
	if err := n.verify(ctx, t); err != nil {
		return oi.RelayReplyPage{}, after, exclusive, err
	}
	span.Complete = true
	return span, after, exclusive, nil
}
