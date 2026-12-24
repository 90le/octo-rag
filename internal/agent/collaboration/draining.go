package collaboration

import "time"

// findRun resolves a run by its exact ID across the member's attempt history.
func findRun(m *Member, id string) *Run {
	if m == nil || id == "" {
		return nil
	}
	for i := len(m.Runs) - 1; i >= 0; i-- {
		if m.Runs[i] != nil && m.Runs[i].ID == id {
			return m.Runs[i]
		}
	}
	return nil
}

// closeInvalidatedRun terminates a displaced active attempt explicitly.
// Any live owner lease is recorded as the draining owner so its late return
// still counts toward concurrency and can merge accounting without touching a
// newer run. Prompt ownership is pinned to the exact run/session so approval
// reconciliation still cancels only this displaced prompt after session rotation.
func (g *Group) closeInvalidatedRun(m *Member, v *Run, now time.Time, reason string) {
	if g == nil || m == nil || v == nil || !active(v) {
		return
	}
	if v.Owner != "" && now.Before(v.Lease) {
		v.DrainingOwner = v.Owner
	}
	if v.PromptID != "" {
		if v.PromptSessionID == "" {
			v.PromptSessionID = m.SessionID
		}
		v.PromptCancelReason = reason
		v.Prompt = nil
	}
	v.PendingRemote = nil
	v.Paused = false
	v.CancelRequested = true
	v.RetrySafe = false
	v.Owner = ""
	v.State = "interrupted"
	v.Result = Result{
		Error: reason, Usage: v.Result.Usage, ModelID: v.Result.ModelID,
		ConsumedSequence: v.Result.ConsumedSequence, MessageID: v.Result.MessageID,
	}
	m.closeLogicalClock("interrupted", now)
	publish(g, m, v)
}

// activeMemberSlots counts running attempts and live draining owners across
// the full attempt history so a replaced run still occupies concurrency.
func (g *Group) activeMemberSlots() int {
	return g.activeMemberSlotsAt(time.Now())
}

func (g *Group) activeMemberSlotsAt(now time.Time) int {
	if g == nil {
		return 0
	}
	count := 0
	for _, m := range g.Members {
		if m == nil {
			continue
		}
		for _, v := range m.Runs {
			if v == nil {
				continue
			}
			if v.DrainingOwner != "" {
				if now.Before(v.Lease) {
					count++
				}
				continue
			}
			if v.State == "running" {
				count++
			}
		}
	}
	return count
}

// HasLiveDrainingRun reports whether a displaced attempt still holds a live
// lease. Expired drains stop blocking completion even if their old worker
// never returns; Tick/recovery clears the persisted marker on its next pass.
func (g *Group) HasLiveDrainingRun(now time.Time) bool {
	if g == nil {
		return false
	}
	for _, m := range g.Members {
		if m == nil {
			continue
		}
		for _, v := range m.Runs {
			if v != nil && v.DrainingOwner != "" && now.Before(v.Lease) {
				return true
			}
		}
	}
	return false
}
