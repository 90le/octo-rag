package octo

import (
	"context"
	"encoding/json"
	"math/bits"
	"time"

	"github.com/Tencent/WeKnora/internal/im"
	oi "github.com/Tencent/WeKnora/internal/octointegration"
	"github.com/Tencent/WeKnora/internal/types"
)

const relayWindowKey = "octo_relay_window_v1"

// legacyRelayWaitSeconds keeps the existing external request window when a
// team has no member execution limit. It is a transport wait bound, not a
// root or internal-member total-time policy.
const legacyRelayWaitSeconds = 600

// The wait belongs to the original inbox item. A claim only identifies its
// immutable plan. Neither a new worker nor a new child gets a fresh clock.
type relayWindow struct {
	Started, CollectBy, HardBy time.Time
	Owner, Plan                string
	Choice                     string
	Closed                     bool
	// PerRequest marks windows created by the confirmed-send timing model.
	// Omitted on legacy windows so upgrades retain their original cutoffs.
	PerRequest bool   `json:",omitempty"`
	Ready      uint32 `json:",omitempty"`
	BatchSize  int    `json:",omitempty"`
}

// persistedRelayControl rereads the immutable original inbox and verifies the
// window belongs to the same owner and pinned plan. A missing window is legacy
// transport compatibility. Corrupt or substituted controls fail closed.
func (f *relayChannel) persistedRelayControl(ctx context.Context) (relayWindow, string, bool, error) {
	if f == nil || f.source == nil || f.source.db == nil || f.original == "" || f.msg == nil {
		return relayWindow{}, "", false, oi.ErrRelayDenied
	}
	var row Inbox
	var source im.IncomingMessage
	if err := f.source.inboxQuery(ctx, f.original).Select("input", "state").Take(&row).Error; err != nil ||
		json.Unmarshal([]byte(row.Input), &source) != nil || source.MessageID != f.original ||
		!f.source.sameTeamConversation(&source, f.msg) {
		return relayWindow{}, "", false, oi.ErrRelayDenied
	}
	raw := source.Extra[relayWindowKey]
	if raw == "" {
		return relayWindow{}, row.State, false, nil
	}
	w, ok := readRelayWindow(raw)
	owner := f.in.WaitOwner
	if owner == "" {
		owner = "unbound:" + relayKey(f.origin.SessionID, f.original)
	}
	plan, planErr := f.source.relayPlan(ctx, f.original)
	if !ok || w.Owner != owner || planErr != nil || w.Plan != plan.Child {
		return relayWindow{}, "", false, oi.ErrRelayDenied
	}
	return w, row.State, true, nil
}

// checkRelayStopControl is the write/delivery boundary for explicit stop.
// It rereads durable state so a callback or a member which already succeeded
// cannot bypass a stop persisted while it was in flight.
func (f *relayChannel) checkRelayStopControl(ctx context.Context) error {
	w, _, present, err := f.persistedRelayControl(ctx)
	if err != nil || !present || w.Choice != "stop" {
		return err
	}
	f.finishRelayStopNoReply(ctx)
	return oi.NewRelayNotSent("stop")
}

func (f *relayChannel) finishRelayStopNoReply(ctx context.Context) {
	done, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	f.source.finishNoReply(done, f.msg)
}

func (f *relayChannel) terminalRelayStop(ctx context.Context) error {
	readCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	window, _, present, err := f.persistedRelayControl(readCtx)
	if err == nil && present && window.Choice == "stop" {
		return oi.NewRelayNotSent("stop")
	}
	return nil
}

// A member can persist the terminal no-reply state just before the parent
// re-reads its window. Preserve the explicit stop instead of downgrading that
// expected race to a generic unavailable error.
func (f *relayChannel) relayWaitError(ctx context.Context, err error) error {
	if err == nil {
		return nil
	}
	if stopErr := f.terminalRelayStop(ctx); stopErr != nil {
		return stopErr
	}
	return err
}

func (f *relayChannel) relayPreSendError(ctx context.Context, err error) error {
	if err == nil {
		return nil
	}
	if stopErr := f.terminalRelayStop(ctx); stopErr != nil {
		return stopErr
	}
	return relayPreSendError(ctx, err)
}

// checkRelayAskControl runs before every external question. Stop is terminal;
// early-answer/closed windows may still deliver their recorded gap or result,
// but must never dispatch another question.
func (f *relayChannel) checkRelayAskControl(ctx context.Context) error {
	readCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	w, state, present, err := f.persistedRelayControl(readCtx)
	if err != nil {
		return oi.ErrRelayDenied
	}
	if present {
		if w.Choice == "stop" {
			f.finishRelayStopNoReply(ctx)
			var b relayDropBuckets
			b.policyDisabled.Add(1)
			b.warn(ctx, "ask_control", f.strategy, len(f.selected), 0)
			return oi.NewRelayNotSent("stop")
		}
		if w.Choice == "answer" {
			var b relayDropBuckets
			b.originFailed.Add(1)
			b.warn(ctx, "ask_control", f.strategy, len(f.selected), 0)
			if state != "processing" {
				return oi.ErrRelayDenied
			}
			return oi.NewRelayNotSent("answer")
		}
		naturallyCompletedBatch := f.in.Collect != nil && w.Closed &&
			(w.PerRequest || time.Now().Before(w.CollectBy)) &&
			((w.BatchSize > 0 && w.BatchSize <= 30 && w.Ready>>1 == (uint32(1)<<w.BatchSize)-1) ||
				(w.BatchSize == 0 && w.Choice == "" && w.Ready == 0))
		if state != "processing" || (w.Closed && !naturallyCompletedBatch) {
			var b relayDropBuckets
			b.originFailed.Add(1)
			b.warn(ctx, "ask_control", f.strategy, len(f.selected), 0)
			return oi.ErrRelayDenied
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if present && !w.PerRequest && !time.Now().Before(w.HardBy) {
		var b relayDropBuckets
		b.originFailed.Add(1)
		b.warn(ctx, "ask_control", f.strategy, len(f.selected), 0)
		return oi.ErrRelayDenied
	}
	return nil
}

// checkRelayDeliveryControl runs immediately before every final answer send.
// A delivered/ignored inbox cannot send again; an expired answer window may
// still deliver the explicitly requested gap at most once.
func (f *relayChannel) checkRelayDeliveryControl(ctx context.Context) error {
	w, state, present, err := f.persistedRelayControl(ctx)
	if err != nil || !present {
		return err
	}
	if w.Choice == "stop" {
		f.finishRelayStopNoReply(ctx)
		var b relayDropBuckets
		b.policyDisabled.Add(1)
		b.warn(ctx, "delivery_control", f.strategy, len(f.selected), 0)
		return oi.NewRelayNotSent("stop")
	}
	if state != "processing" {
		var b relayDropBuckets
		b.originFailed.Add(1)
		b.warn(ctx, "delivery_control", f.strategy, len(f.selected), 0)
		return oi.ErrRelayDenied
	}
	return nil
}

func relayWindowLimits(now time.Time, limits ...time.Time) (relayWindow, error) {
	// JSON persists wall time only. Compute the reserve in the same clock
	// domain before and after a restart, including sub-second differences.
	now = now.UTC()
	hard := now.Add(types.MaxCollaborationTimeoutSeconds * time.Second)
	bounded := false
	for _, t := range limits {
		if t.IsZero() {
			continue
		}
		bounded = true
		if t.UTC().Before(hard) {
			hard = t.UTC()
		}
	}
	if !bounded {
		seconds := im.DefaultOctoTeamPolicy().TimeoutSeconds
		if seconds <= 0 {
			seconds = legacyRelayWaitSeconds
		}
		hard = now.Add(time.Duration(seconds) * time.Second)
	}
	until := hard.Add(-max(time.Second, hard.Sub(now)/10))
	if !now.Before(until) {
		return relayWindow{}, context.DeadlineExceeded
	}
	return relayWindow{Started: now, CollectBy: until, HardBy: hard}, nil
}

func readRelayWindow(raw string) (relayWindow, bool) {
	var w relayWindow
	if raw == "" || len(raw) > 1024 || json.Unmarshal([]byte(raw), &w) != nil ||
		w.Started.IsZero() || w.Owner == "" || w.Plan == "" {
		return relayWindow{}, false
	}
	switch w.Choice {
	case "", "continue", "stop", "answer":
	default:
		return relayWindow{}, false
	}
	maximum, err := relayWindowLimits(w.Started, w.HardBy)
	return w, err == nil && w.HardBy.Equal(maximum.HardBy) &&
		w.Started.Before(w.CollectBy) && !w.CollectBy.After(maximum.CollectBy)
}

func (w relayWindow) phase(now time.Time) string {
	switch {
	case w.Choice == "stop":
		return "stop"
	case w.Closed || w.Choice == "answer" || !now.Before(w.CollectBy):
		return "summarize"
	case w.Choice == "continue":
		return "continue"
	case now.Sub(w.Started) >= 60*time.Second:
		return "choose"
	case now.Sub(w.Started) >= 30*time.Second:
		return "remind"
	}
	return ""
}

// phasePerRequest is the observer projection for a task whose actual external
// clocks are persisted per request. The card's soft/hard window never turns
// into an automatic summary or cancellation.
func (w relayWindow) phasePerRequest(now time.Time) string {
	switch {
	case w.Choice == "stop":
		return "stop"
	case w.Closed || w.Choice == "answer":
		return "summarize"
	case w.Choice == "continue":
		return "continue"
	case now.Sub(w.Started) >= 60*time.Second:
		return "choose"
	case now.Sub(w.Started) >= 30*time.Second:
		return "remind"
	}
	return ""
}

func (w *relayWindow) choose(at time.Time, choice string) bool {
	if w.Closed || at.Before(w.Started) || w.Choice == "stop" {
		return false
	}
	if !w.PerRequest && !at.Before(w.CollectBy) {
		return false
	}
	switch choice {
	case "stop":
		// Stop wins over a previously selected continue/answer until the
		// observer window closes and collection actually begins.
	case "continue", "answer":
		if w.Choice == "answer" || at.Sub(w.Started) < 60*time.Second {
			return false
		}
	default:
		return false
	}
	w.Choice = choice
	return true
}

func (a *Adapter) relayPlan(ctx context.Context, original string) (relayClaim, error) {
	var plan relayClaim
	err := a.db.WithContext(ctx).Where("tenant_id = ? AND kind = 'plan' AND request_key = ?",
		a.tenantID, relayKey(a.channelID, original)).Take(&plan).Error
	if err != nil || plan.Child == "" || plan.TargetID == "" || plan.Revision < 1 {
		return relayClaim{}, oi.ErrRelayDenied
	}
	return plan, nil
}

// Progress edits, terminal delivery and controls all compare the exact same
// input bytes. On a metadata race we re-read and re-evaluate the operation.
func (a *Adapter) changeRelayWindow(ctx context.Context, msg *im.IncomingMessage, owner, plan string,
	change func(*relayWindow) error,
) (relayWindow, error) {
	for range 5 {
		var row Inbox
		var source im.IncomingMessage
		if owner == "" || plan == "" || a.inboxQuery(ctx, msg.MessageID).Take(&row).Error != nil ||
			row.State != "processing" || row.Attempts != 0 || json.Unmarshal([]byte(row.Input), &source) != nil ||
			source.MessageID != msg.MessageID || !a.sameTeamConversation(&source, msg) ||
			source.Extra["octo_message_id"] != msg.Extra["octo_message_id"] || source.Extra[relayReplyClaim] != "" {
			return relayWindow{}, oi.ErrRelayDenied
		}
		raw := source.Extra[relayWindowKey]
		w, valid := readRelayWindow(raw)
		if raw != "" && (!valid || w.Owner != owner || w.Plan != plan) {
			return relayWindow{}, oi.ErrRelayDenied
		}
		previous := w
		if err := change(&w); err != nil {
			return relayWindow{}, err
		}
		if previous == w {
			return w, nil
		}
		w.Owner, w.Plan = owner, plan
		encoded, err := json.Marshal(w)
		if err != nil {
			return relayWindow{}, err
		}
		source.Extra[relayWindowKey] = string(encoded)
		body, err := json.Marshal(source)
		if err != nil {
			return relayWindow{}, err
		}
		ok, err := a.updateInboxSnapshot(ctx, row.MessageID, row, map[string]any{"input": string(body)})
		if err != nil || ok {
			return w, err
		}
	}
	return relayWindow{}, oi.ErrRelayDenied
}

// Start once after plan admission and before allocating a thread. The caller
// passes the earliest root, channel and member deadline, including any
// restored parent lease's wait deadline. A lease itself is not a time budget.
func (f *relayChannel) openRelayWindow(ctx context.Context, deadline time.Time) (relayWindow, error) {
	if f.recheck(ctx) != nil || len(f.selected) == 0 || deadline.IsZero() {
		return relayWindow{}, oi.ErrRelayDenied
	}
	plan, err := f.source.relayPlan(ctx, f.original)
	if err != nil || plan.TargetID != f.selected[0].ID || plan.Revision != f.selected[0].Revision {
		return relayWindow{}, oi.ErrRelayDenied
	}
	owner := f.in.WaitOwner
	if owner == "" {
		// Adapters without a verified native owner may listen but cannot
		// accept controls from a different capability.
		owner = "unbound:" + relayKey(f.origin.SessionID, f.original)
	}
	limit, _ := ctx.Deadline()
	return f.source.changeRelayWindow(ctx, f.msg, owner, plan.Child, func(w *relayWindow) error {
		now := time.Now()
		if w.Started.IsZero() {
			initial, err := relayWindowLimits(now, deadline, limit)
			if err != nil {
				return err
			}
			initial.PerRequest = f.wait > 0
			*w = initial
			return nil
		}
		if w.Closed {
			return oi.ErrRelayDenied
		}
		if w.Choice == "stop" {
			return context.Canceled
		}
		if w.PerRequest && !now.Before(w.HardBy) && (w.Choice == "" || w.Choice == "continue") {
			// The previous observer card window expired while the durable
			// per-request clocks continued. Rebase only the presentation
			// window for this observer; task timers are never refreshed here.
			initial, err := relayWindowLimits(now, deadline, limit)
			if err != nil {
				return err
			}
			initial.PerRequest = true
			initial.Choice, initial.Ready, initial.BatchSize = w.Choice, w.Ready, w.BatchSize
			*w = initial
			return nil
		}
		bounds, err := relayWindowLimits(w.Started, w.HardBy, deadline, limit)
		if err != nil || !now.Before(bounds.HardBy) {
			return context.DeadlineExceeded
		}
		if bounds.CollectBy.Before(w.CollectBy) {
			w.CollectBy = bounds.CollectBy
		}
		w.HardBy = bounds.HardBy
		return nil
	})
}

// Called on the parent wait loop, even if there was no mailbox event. The
// collection deadline ends remote work only. A partial answer still needs
// its own authorization and the existing original-message receipt claim.
func (f *relayChannel) checkRelayWait(ctx context.Context, initial relayWindow, received, total int) (bool, error) {
	return f.relayWaitState(ctx, initial, received, total, false)
}

// Race the last result against an early answer, a stop and another owner.
// Only the winner may start synthesis. true means collection was cut short.
func (f *relayChannel) closeRelayWait(ctx context.Context, initial relayWindow, received, total int) (bool, error) {
	return f.relayWaitState(ctx, initial, received, total, true)
}

func (f *relayChannel) relayWaitState(ctx context.Context, initial relayWindow, received, total int, closeWait bool) (bool, error) {
	var early bool
	var phase string
	w, err := f.source.changeRelayWindow(ctx, f.msg, initial.Owner, initial.Plan, func(current *relayWindow) error {
		if current.Closed || !current.Started.Equal(initial.Started) ||
			!current.CollectBy.Equal(initial.CollectBy) || !current.HardBy.Equal(initial.HardBy) {
			return oi.ErrRelayDenied
		}
		now := time.Now()
		if !current.PerRequest && !now.Before(current.HardBy) {
			return context.DeadlineExceeded
		}
		if current.PerRequest {
			phase = current.phasePerRequest(now)
		} else {
			phase = current.phase(now)
		}
		// The card window is an observer preference. Its soft cutoff must not
		// cancel an internal task or an external request. Only an explicit
		// answer/stop choice or an explicit close ends collection early.
		if current.PerRequest {
			early = phase == "summarize" && (current.Choice == "answer" || current.Closed)
		} else {
			early = phase == "summarize"
		}
		if closeWait && phase != "stop" {
			current.Closed = true
			phase = "summarize"
			if !early && received > 0 && (current.Choice == "" || current.Choice == "continue") {
				if current.BatchSize == 0 {
					current.BatchSize = 1
				}
				current.Ready |= 1 << 1
			}
		}
		return nil
	})
	if err != nil {
		return false, f.relayWaitError(ctx, err)
	}
	if early {
		received = 0
	}
	if phase != "" && f.in.WaitProgress != nil {
		f.in.WaitProgress(im.ProductWaitProgress{Phase: phase, CollectBy: w.CollectBy, Received: received, Total: total})
	}
	if phase == "stop" {
		f.source.finishNoReply(ctx, f.msg)
		return false, oi.NewRelayNotSent("stop")
	}
	return early, nil
}

// Legacy in-flight receipts have no window and retain their existing
// durable turn deadline. A corrupt window can never downgrade to this case.
func (f *relayChannel) checkRelaySupplement(ctx context.Context) error {
	var row Inbox
	var source im.IncomingMessage
	if f.source.inboxQuery(ctx, f.original).Select("input", "state").Take(&row).Error != nil ||
		row.State != "processing" || json.Unmarshal([]byte(row.Input), &source) != nil ||
		source.MessageID != f.original || !f.source.sameTeamConversation(&source, f.msg) {
		return oi.ErrRelayDenied
	}
	raw := source.Extra[relayWindowKey]
	if raw == "" {
		return nil
	}
	w, ok := readRelayWindow(raw)
	if !ok || w.Closed || (f.in.WaitOwner != "" && w.Owner != f.in.WaitOwner) {
		return oi.ErrRelayDenied
	}
	early, err := f.checkRelayWait(ctx, w, 0, 1)
	if err != nil {
		return err
	}
	if early {
		return context.DeadlineExceeded
	}
	return nil
}

// Save only the verified completion bitmap in the original receipt. A
// concurrent "answer" freezes it via the same CAS as the UI control.
// Bit zero is local evidence and is not an external recipient.
func (f *relayChannel) batchWait(initial relayWindow) oi.RelayBatchWait {
	return func(ctx context.Context, ready uint32, total int, done bool) (uint32, bool, error) {
		var phase string
		w, err := f.source.changeRelayWindow(ctx, f.msg, initial.Owner, initial.Plan, func(current *relayWindow) error {
			if current.Closed || !current.Started.Equal(initial.Started) || !current.CollectBy.Equal(initial.CollectBy) || !current.HardBy.Equal(initial.HardBy) || total != len(f.selected) || current.Ready&^ready != 0 {
				return oi.ErrRelayDenied
			}
			now := time.Now()
			if !current.PerRequest && !now.Before(current.HardBy) {
				return context.DeadlineExceeded
			}
			if current.BatchSize != 0 && current.BatchSize != total {
				return oi.ErrRelayDenied
			}
			current.BatchSize = total
			if current.PerRequest {
				phase = current.phasePerRequest(now)
			} else {
				phase = current.phase(now)
			}
			if phase == "stop" {
				return nil
			}
			if phase != "summarize" {
				current.Ready = ready
			}
			if done || phase == "summarize" {
				current.Closed = true
				phase = "summarize"
			}
			return nil
		})
		if err != nil {
			return 0, false, f.relayWaitError(ctx, err)
		}
		if phase != "" && f.in.WaitProgress != nil {
			f.in.WaitProgress(im.ProductWaitProgress{Phase: phase, CollectBy: w.CollectBy, Received: bits.OnesCount32(w.Ready >> 1), Total: total})
		}
		if phase == "stop" {
			f.source.finishNoReply(ctx, f.msg)
			return 0, false, oi.NewRelayNotSent("stop")
		}
		return w.Ready, w.Closed, nil
	}
}

// A naturally completed round may be followed by another task. An explicit
// early summary or stop is terminal for every member of the same receipt.
func (f *relayChannel) checkRelayContinuation(ctx context.Context) error {
	var row Inbox
	var source im.IncomingMessage
	if f.source.inboxQuery(ctx, f.original).Select("input", "state").Take(&row).Error != nil || row.State != "processing" || json.Unmarshal([]byte(row.Input), &source) != nil || source.MessageID != f.original || !f.source.sameTeamConversation(&source, f.msg) {
		return f.relayWaitError(ctx, oi.ErrRelayDenied)
	}
	raw := source.Extra[relayWindowKey]
	if raw == "" {
		return nil
	}
	w, ok := readRelayWindow(raw)
	if !ok || w.Choice == "answer" || w.Choice == "stop" || (f.in.WaitOwner != "" && w.Owner != f.in.WaitOwner) {
		var b relayDropBuckets
		b.originFailed.Add(1)
		b.warn(ctx, "continuation_control", f.strategy, len(f.selected), 0)
		if stopErr := f.terminalRelayStop(ctx); stopErr != nil {
			return stopErr
		}
		if ok && w.Choice == "answer" {
			return oi.NewRelayNotSent("answer")
		}
		return oi.ErrRelayDenied
	}
	// Legacy receipts retain the old soft cutoff. Confirmed-send tasks keep
	// running past the observer window and can still receive follow-up work.
	if !w.PerRequest && !time.Now().Before(w.CollectBy) {
		var b relayDropBuckets
		b.originFailed.Add(1)
		b.warn(ctx, "continuation_control", f.strategy, len(f.selected), 0)
		return oi.ErrRelayDenied
	}
	return nil
}

// A queued member can be released concurrently with an early answer. Check
// the same inbox control again before crossing the transport boundary.
type waitingBatchChannel struct{ *relayChannel }

func (f waitingBatchChannel) AskRelayProduct(ctx context.Context, t oi.RelayTarget, child, key, text string) (string, error) {
	if err := f.checkRelayAskControl(ctx); err != nil {
		return "", f.relayPreSendError(ctx, err)
	}
	if err := f.checkRelayContinuation(ctx); err != nil {
		return "", f.relayPreSendError(ctx, err)
	}
	return f.relayChannel.AskRelayProduct(ctx, t, child, key, text)
}
