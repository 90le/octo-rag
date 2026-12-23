package collaboration

import "time"

const (
	// TaskClockSourceUnlimited records that a logical task has no total-time
	// ceiling. A zero Deadline is authoritative and must never be compared as
	// an elapsed timestamp.
	TaskClockSourceUnlimited = "unlimited"
	// TaskClockSourcePolicy is a finite member execution limit inherited from
	// the collaboration policy at the task's first actual execution.
	TaskClockSourcePolicy = "policy"
	// TaskClockSourcePolicyTightened records a shorter policy limit applied
	// after the logical task started. It is measured from the original start.
	TaskClockSourcePolicyTightened = "policy_tightened"
	// TaskClockSourceGroupDeadline is retained for legacy in-flight groups and
	// any explicit root deadline. Existing deadlines are never relaxed.
	TaskClockSourceGroupDeadline = "group_deadline"
	// TaskClockSourceLegacy preserves a deadline persisted by an older build.
	TaskClockSourceLegacy = "legacy"
	// TaskClockSourceRemoteWait is a bounded third-party reply window. It is
	// still independently enforced on that member and never becomes a root
	// deadline or resets the logical task start.
	TaskClockSourceRemoteWait = "remote_wait"
)

// TaskClock is the independent timer for one logical member task. The member
// ID is the logical task ID; retries, followups, recovery, takeover and model
// changes reuse this record instead of starting a new timer.
type TaskClock struct {
	TaskID         string    `json:"task_id,omitempty"`
	StartedAt      time.Time `json:"started_at,omitzero"`
	EndedAt        time.Time `json:"ended_at,omitzero"`
	TimeoutSeconds int       `json:"timeout_seconds,omitempty"`
	Source         string    `json:"source,omitempty"`
	Deadline       time.Time `json:"deadline,omitzero"`
	Terminal       string    `json:"terminal,omitempty"`
}

// DeadlineReached reports a configured absolute root deadline. A zero
// deadline is intentional and means no total-time ceiling.
func (g *Group) DeadlineReached(now time.Time) bool {
	return g != nil && !g.Deadline.IsZero() && !now.Before(g.Deadline)
}

// HasDeadline reports whether this group carries an explicit or legacy root
// deadline. New groups normally return false.
func (g *Group) HasDeadline() bool {
	return g != nil && !g.Deadline.IsZero()
}

func (g *Group) deadlineReached(now time.Time) bool {
	return g.DeadlineReached(now)
}

func deadlineReached(at, now time.Time) bool {
	return !at.IsZero() && !now.Before(at)
}

func earlierDeadline(a, b time.Time) time.Time {
	switch {
	case a.IsZero():
		return b
	case b.IsZero() || a.Before(b):
		return a
	default:
		return b
	}
}

func timePointer(at time.Time) *time.Time {
	if at.IsZero() {
		return nil
	}
	return &at
}

func cloneTaskClock(c *TaskClock) *TaskClock {
	if c == nil {
		return nil
	}
	copy := *c
	return &copy
}

// syncRunClock mirrors the logical task clock onto the current run's legacy
// fields. Run is the execution attempt; Member.Clock remains the durable
// authority across retries, followups, recovery and model changes.
func (m *Member) syncRunClock(v *Run) {
	if m == nil || v == nil || m.Clock == nil {
		return
	}
	v.StartedAt = timePointer(m.Clock.StartedAt)
	v.Deadline = timePointer(m.Clock.Deadline)
}

func taskDeadlineOfRun(v *Run) time.Time {
	if v == nil || v.Deadline == nil {
		return time.Time{}
	}
	return *v.Deadline
}

func taskDeadlineOfMember(m *Member, v *Run) time.Time {
	at := time.Time{}
	if m != nil && m.Clock != nil {
		at = m.Clock.Deadline
	}
	return earlierDeadline(at, taskDeadlineOfRun(v))
}

// expired checks both durable clocks. Checking Run.Deadline as well keeps old
// aggregates and already-claimed work safe during a rolling upgrade.
func (m *Member) expired(v *Run, now time.Time) bool {
	return deadlineReached(taskDeadlineOfMember(m, v), now)
}

// inheritClock copies the logical task clock onto a new execution attempt. It
// never restarts or extends the clock.
func (m *Member) inheritClock(v *Run) {
	if m == nil || v == nil {
		return
	}
	if m.Clock == nil {
		c := TaskClock{TaskID: m.logicalTaskID(v)}
		if v.StartedAt != nil && !v.StartedAt.IsZero() {
			c.StartedAt = *v.StartedAt
		}
		if v.Deadline != nil && !v.Deadline.IsZero() {
			c.Deadline = *v.Deadline
			c.Source = TaskClockSourceLegacy
			if !c.StartedAt.IsZero() && c.Deadline.After(c.StartedAt) {
				c.TimeoutSeconds = max(1, int(c.Deadline.Sub(c.StartedAt).Seconds()))
			}
		}
		if !c.StartedAt.IsZero() || !c.Deadline.IsZero() {
			m.Clock = &c
		}
	}
	if m.Clock == nil {
		return
	}
	if m.Clock.TaskID == "" {
		m.Clock.TaskID = m.logicalTaskID(v)
	}
	// A retry, followup or model switch reopens non-expired work on the same
	// timer. An expired task remains closed and cannot gain a new execution.
	if m.Clock.Terminal != "" && m.Clock.Terminal != "expired" {
		m.Clock.Terminal = ""
		m.Clock.EndedAt = time.Time{}
	}
	m.syncRunClock(v)
}

func (m *Member) logicalTaskID(v *Run) string {
	if m != nil && m.ID != "" {
		return m.ID
	}
	if v != nil && v.ID != "" {
		return v.ID
	}
	return ""
}

func setClockDeadline(c *TaskClock, at time.Time, source string, timeoutSeconds int) {
	if c == nil || at.IsZero() {
		return
	}
	if c.Deadline.IsZero() || at.Before(c.Deadline) {
		c.Deadline = at
		c.Source = source
		if timeoutSeconds > 0 {
			c.TimeoutSeconds = timeoutSeconds
		}
		return
	}
	if at.Equal(c.Deadline) {
		if c.TimeoutSeconds == 0 && timeoutSeconds > 0 {
			c.TimeoutSeconds = timeoutSeconds
		}
		if c.Source == "" || c.Source == TaskClockSourceUnlimited {
			c.Source = source
		}
	}
}

// startLogicalClock initializes the timer exactly once at first actual
// execution. A queued task has no start time and therefore no elapsed time.
func (m *Member) startLogicalClock(g *Group, v *Run, now time.Time) {
	if m == nil || v == nil {
		return
	}
	wasStarted := (m.Clock != nil && !m.Clock.StartedAt.IsZero()) ||
		(v.StartedAt != nil && !v.StartedAt.IsZero()) ||
		(v.Deadline != nil && !v.Deadline.IsZero())
	if m.Clock == nil {
		c := TaskClock{TaskID: m.logicalTaskID(v)}
		if v.StartedAt != nil && !v.StartedAt.IsZero() {
			c.StartedAt = *v.StartedAt
		}
		if v.Deadline != nil && !v.Deadline.IsZero() {
			c.Deadline = *v.Deadline
			c.Source = TaskClockSourceLegacy
			if !c.StartedAt.IsZero() && c.Deadline.After(c.StartedAt) {
				c.TimeoutSeconds = max(1, int(c.Deadline.Sub(c.StartedAt).Seconds()))
			}
		}
		m.Clock = &c
	}
	c := m.Clock
	if c.TaskID == "" {
		c.TaskID = m.logicalTaskID(v)
	}
	if c.StartedAt.IsZero() {
		if v.StartedAt != nil && !v.StartedAt.IsZero() {
			c.StartedAt = *v.StartedAt
		} else {
			c.StartedAt = now
		}
	}
	if c.Source == "" {
		c.Source = TaskClockSourceUnlimited
	}
	// Preserve a legacy or explicit root deadline before applying the current
	// member policy. Neither can move later, including during recovery.
	setClockDeadline(c, taskDeadlineOfRun(v), TaskClockSourceLegacy, 0)
	if g != nil {
		setClockDeadline(c, g.Deadline, TaskClockSourceGroupDeadline, 0)
		if g.Config != nil && g.Config.TimeoutSeconds > 0 {
			until := c.StartedAt.Add(time.Duration(g.Config.TimeoutSeconds) * time.Second)
			source := TaskClockSourcePolicy
			if wasStarted {
				source = TaskClockSourcePolicyTightened
			}
			setClockDeadline(c, until, source, g.Config.TimeoutSeconds)
		}
	}
	if c.Terminal != "" && c.Terminal != "expired" {
		c.Terminal = ""
		c.EndedAt = time.Time{}
	}
	m.syncRunClock(v)
}

// tightenLogicalClock applies a shortened policy to a task already started.
// It never changes the start time or extends an earlier absolute deadline.
func (m *Member) tightenLogicalClock(g *Group) {
	if m == nil || m.Clock == nil || m.Clock.StartedAt.IsZero() ||
		g == nil || g.Config == nil || g.Config.TimeoutSeconds <= 0 {
		return
	}
	until := m.Clock.StartedAt.Add(time.Duration(g.Config.TimeoutSeconds) * time.Second)
	before := m.Clock.Deadline
	if before.IsZero() || until.Before(before) {
		m.Clock.Deadline = until
		m.Clock.TimeoutSeconds = g.Config.TimeoutSeconds
		m.Clock.Source = TaskClockSourcePolicyTightened
	} else if until.Equal(before) && m.Clock.TimeoutSeconds == 0 {
		m.Clock.TimeoutSeconds = g.Config.TimeoutSeconds
	}
	if v := current(m); v != nil {
		m.syncRunClock(v)
	}
}

// constrainLogicalClock records an adapter-specific wait deadline without
// restarting the original task timer or widening an existing ceiling.
func (m *Member) constrainLogicalClock(v *Run, at time.Time, source string) {
	if m == nil || at.IsZero() {
		return
	}
	if m.Clock == nil {
		m.Clock = &TaskClock{TaskID: m.logicalTaskID(v), Source: TaskClockSourceUnlimited}
		if v != nil && v.StartedAt != nil && !v.StartedAt.IsZero() {
			m.Clock.StartedAt = *v.StartedAt
		}
	}
	setClockDeadline(m.Clock, at, source, 0)
	m.syncRunClock(v)
}

// closeLogicalClock records a terminal timer state without replacing a
// stronger terminal (for example an earlier user stop).
func (m *Member) closeLogicalClock(terminal string, at time.Time) {
	if m == nil || m.Clock == nil || m.Clock.Terminal != "" {
		return
	}
	m.Clock.Terminal = terminal
	if !at.IsZero() {
		m.Clock.EndedAt = at
	}
}
