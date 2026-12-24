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
// A running worker that still holds a live lease is recorded as the draining
// owner so its late return can merge accounting without touching a newer run.
func (g *Group) closeInvalidatedRun(m *Member, v *Run, now time.Time, reason string) {
	if g == nil || m == nil || v == nil || !active(v) {
		return
	}
	if v.State == "running" && v.Owner != "" && now.Before(v.Lease) {
		v.DrainingOwner = v.Owner
	}
	v.PendingRemote = nil
	v.Paused = false
	v.CancelRequested = true
	v.RetrySafe = false
	if v.State == "running" {
		v.Owner = ""
	}
	v.State = "interrupted"
	v.Result = Result{
		Error: reason, Usage: v.Result.Usage, ModelID: v.Result.ModelID,
		ConsumedSequence: v.Result.ConsumedSequence, MessageID: v.Result.MessageID,
	}
	m.closeLogicalClock("interrupted", now)
	publish(g, m, v)
}

// activeMemberSlots counts running attempts and draining owners across the
// full attempt history so a replaced run still occupies concurrency.
func (g *Group) activeMemberSlots() int {
	if g == nil {
		return 0
	}
	count := 0
	for _, m := range g.Members {
		if m == nil {
			continue
		}
		for _, v := range m.Runs {
			if v != nil && (v.State == "running" || v.DrainingOwner != "") {
				count++
			}
		}
	}
	return count
}
