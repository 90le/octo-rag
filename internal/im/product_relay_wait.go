package im

import (
	"context"
	"time"
)

// Wait controls never use the newest question or any text inside a quote.
type relayWaitChoice struct {
	turn          *productRelayTurn
	start, cutoff time.Time
	choose        func(context.Context, string) bool
}

func (s *Service) handleRelayWaitChoice(ctx context.Context, b *octoExecutionBinding, msg *IncomingMessage) bool {
	if !b.teamOrigin() || msg.Quote == nil || msg.FileKey != "" || msg.MessageType != MessageTypeText {
		return false
	}
	var choice string
	switch msg.Extra["octo_command_text"] {
	case "继续等到收答截止":
		choice = "wait"
	case "用已有结果回答":
		choice = "partial"
	case "停止":
		choice = "stop"
	default:
		return false
	}
	unavailable := func() bool {
		if _, err := b.recheck(ctx); err == nil {
			_ = b.adapter.SendReply(ctx, msg, &ReplyMessage{Content: "无法核实当前等待操作，未执行。请核对原提问和最新进度。", IsFinal: true})
		}
		return true
	}
	id, ok := b.quotedTeamID(octoTeamCommand{nativeSlash: true})
	if !ok {
		return unavailable()
	}
	key := nativeRun{owner: b.ownerDigest(), id: id}
	v, ok := s.relayWaits.Load(key)
	if !ok {
		return unavailable()
	}
	entry := v.(*relayWaitChoice)
	if !entry.accepts(time.Now()) || entry.turn.recheck(ctx) != nil {
		return unavailable()
	}
	if live, _ := s.relayWaits.Load(key); live != entry || !entry.accepts(time.Now()) {
		return unavailable()
	}
	if !entry.choose(ctx, choice) {
		return unavailable()
	}
	if choice == "stop" {
		entry.turn.cancel()
	}
	return true
}

func (w *relayWaitChoice) accepts(now time.Time) bool {
	t := w.turn
	t.mu.Lock()
	defer t.mu.Unlock()
	return !t.closed && !t.claimed && t.ctx.Err() == nil && !now.Before(w.start.Add(time.Minute)) && now.Before(w.cutoff)
}

func (t *productRelayTurn) beginWait(start, cutoff time.Time, choose func(context.Context, string) bool) func() {
	b := t.binding
	key := nativeRun{owner: b.ownerDigest(), id: b.teamID()}
	w := &relayWaitChoice{turn: t, start: start, cutoff: cutoff, choose: choose}
	if _, loaded := b.service.relayWaits.LoadOrStore(key, w); loaded {
		return func() {}
	}
	ctx, cancel := context.WithCancel(t.ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for _, elapsed := range []time.Duration{30 * time.Second, time.Minute} {
			at := start.Add(elapsed)
			if !at.Before(cutoff) {
				return
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(time.Until(at)):
			}
			if !time.Now().Before(cutoff) || t.recheck(ctx) != nil {
				return
			}
			t.mu.Lock()
			if card, ok := t.progress.(interface {
				ReportRelayWait(time.Time, int, int, bool)
			}); ok && !t.closed && !t.claimed && ctx.Err() == nil {
				card.ReportRelayWait(cutoff, t.completed, max(t.total, 1), elapsed == time.Minute)
			}
			t.mu.Unlock()
		}
	}()
	return func() { b.service.relayWaits.CompareAndDelete(key, w); cancel(); <-done }
}
