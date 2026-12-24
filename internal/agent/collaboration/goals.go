package collaboration

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
)

// RunRef refers to one admitted execution, never a task name or an agent ID.
type RunRef struct {
	TaskID string `json:"task_id"`
	RunID  string `json:"run_id"`
}

// GoalRevision is supplied by an authenticated parent control, never by a worker.
// Keep is the exact set of unchanged inputs that remain useful. An empty set
// withdraws all delegations and leaves the revised answer to the lead.
type GoalRevision struct {
	RequestID string   `json:"request_id"`
	Expected  int64    `json:"expected"`
	Goal      string   `json:"goal"`
	Keep      []RunRef `json:"keep"`
	// Affected names changed step ids, task names or stored keys. The runtime
	// retains every valid unrelated step and invalidates only this set plus all
	// transitive dependents.
	Affected []string `json:"affected,omitempty"`
	// AffectedRuns binds a redo request to exact member runs observed by the
	// channel. Resolution happens inside the same revision CAS as materializing
	// a legacy plan, so a stale reference cannot race a concurrent revision.
	AffectedRuns []RunRef `json:"affected_runs,omitempty"`
	NoFiles      bool     `json:"no_files"`
}

// GoalPlan shares the aggregate CAS with dispatch, prompt and completion.
// Original assignments and terminal events stay immutable in the mailbox.
type GoalPlan struct {
	Goal     string                 `json:"goal,omitempty"`
	NoFiles  bool                   `json:"no_files,omitempty"`
	Sequence int64                  `json:"sequence,omitempty"`
	Keep     map[string]retainedRun `json:"keep,omitempty"`
	Changes  map[string]string      `json:"changes,omitempty"`
	Delivery []GoalReceipt          `json:"delivery,omitempty"`
}

type retainedRun struct {
	RunID    string
	Input    string
	Terminal string
}

func goalDigest(value any) string {
	raw, _ := json.Marshal(value)
	digest := sha256.Sum256(raw)
	return hex.EncodeToString(digest[:])
}

func (g *Group) inputDigest(m *Member, v *Run) string {
	// The IM ConfigJSON is a single-process ticket. A successful restart
	// deliberately rotates that ticket without changing the approved inputs.
	var config any = m.ConfigJSON
	if g.LocalOwner != "" {
		config = g.profile(m.Name)
	}
	return goalDigest([]any{g.Scope, g.OriginDigest, m.ID, m.Name, m.AgentID, m.Target, m.SessionID, config, v.ID, v.Query, v.InputRuns})
}

// CurrentGoal returns the latest user revision or the original question.
func (g *Group) CurrentGoal() string {
	if g.PlanRevision > 0 && g.Goals != nil {
		return g.Goals.Goal
	}
	return g.RootQuery
}

// FilesAllowed checks the plan restriction in addition to channel authorization.
func (g *Group) FilesAllowed() bool {
	return (g.Status == "active" || g.Status == "completed") && !g.Rebinding &&
		(g.PlanRevision == 0 || g.Goals != nil && !g.Goals.NoFiles)
}

// AcceptsRun binds reuse to a specific input snapshot and (if available)
// terminal event. ControlVersion, progress and lease renewals are not inputs.
func (g *Group) AcceptsRun(taskID, runID string) bool {
	if taskID == "" || runID == "" {
		return false
	}
	m, err := member(g, taskID)
	if err != nil || m.ID != taskID || m.Inherited {
		return false
	}
	v := current(m)
	if v == nil || v.CancelRequested || v.Inherited || v.ID != runID {
		return false
	}
	if g.PlanRevision == 0 {
		return true
	}
	if g.Goals == nil || v.AcceptedPlanRevision != g.PlanRevision {
		return false
	}
	keep, ok := g.Goals.Keep[m.ID]
	if !ok || keep.RunID != v.ID || keep.Input != g.inputDigest(m, v) {
		return false
	}
	if keep.Terminal != "" {
		_, fingerprint, ok := g.terminalEvidence(m, v)
		if !ok || keep.Terminal != fingerprint {
			return false
		}
	}
	if step := g.planStepForRun(m, v); step != nil {
		return g.planStepAcceptable(step, m, v)
	}
	return true
}

// Only a unique, complete execution event is evidence. The answer on the
// mutable Run is cleared by commitResult, and progress text is never evidence.
func (g *Group) terminalEvidence(m *Member, v *Run) (Result, string, bool) {
	if m.SessionID == "" || m.SessionID == g.Scope.SessionID || !v.Result.CanDeliverArtifacts(v.State) || v.CancelRequested {
		return Result{}, "", false
	}
	var event *Event
	for i := range g.Events {
		e := &g.Events[i]
		if e.RunID != v.ID || e.Kind != "succeeded" {
			continue
		}
		if event != nil || e.From != m.Name || e.Sequence <= 0 || e.Sequence > g.NextSequence {
			return Result{}, "", false
		}
		event = e
	}
	var payload struct {
		SessionID string `json:"session_id"`
		Result    Result `json:"result"`
	}
	if event == nil || json.Unmarshal([]byte(event.Content), &payload) != nil || payload.SessionID != m.SessionID {
		return Result{}, "", false
	}
	result := payload.Result
	if !result.CanDeliverArtifacts(v.State) || result.MessageID != v.Result.MessageID ||
		(strings.TrimSpace(result.Answer) == "" && strings.TrimSpace(result.Evidence) == "" && len(result.Artifacts) == 0) ||
		len(result.Artifacts) > 5 || (len(result.Artifacts) > 0 && result.MessageID != v.ID) ||
		!slices.EqualFunc(result.Artifacts, v.Result.Artifacts, func(a, b types.MessageArtifact) bool {
			return !a.Deleted() && !b.Deleted() && a.URL != "" && a.URL == b.URL && a.FileSize > 0 && a.FileSize == b.FileSize &&
				a.FileName == b.FileName && a.ContentHash == b.ContentHash && validDeliveryDigest(a.ContentHash)
		}) {
		return Result{}, "", false
	}
	return result, goalDigest(event), true
}

// Newly delegated work may depend on any already published answer. Capture
// those run IDs at admission rather than guessing relationships from the text.
// Parallel siblings that have not yet reported are independent.
func (g *Group) publishedInputs(exclude string) []string {
	var ids []string
	for _, m := range g.Members {
		if v := current(m); v != nil && v.ID != exclude && !m.Inherited && (v.State == "succeeded" || v.State == "taken_over") && !v.CancelRequested {
			ids = append(ids, v.ID)
		}
	}
	return ids
}

func (g *Group) retain(refs []RunRef, now time.Time) (map[string]retainedRun, []string, error) {
	kept := make(map[string]retainedRun, len(refs))
	selected := make(map[string]bool, len(refs))
	names := make([]string, 0, len(refs))
	for _, ref := range refs {
		if kept[ref.TaskID].RunID != "" || selected[ref.RunID] {
			return nil, nil, ErrInvalidControl
		}
		if !g.AcceptsRun(ref.TaskID, ref.RunID) {
			return nil, nil, ErrConflict
		}
		m, _ := member(g, ref.TaskID)
		v := current(m)
		k := retainedRun{RunID: v.ID, Input: g.inputDigest(m, v)}
		if v.PromptID != "" || v.DrainingOwner != "" || len(m.Mail) > 0 {
			return nil, nil, ErrConflict
		}
		if active(v) {
			if m.expired(v, now) || (v.State == "running" && !now.Before(v.Lease)) || (v.State == "waiting" && v.Remote == nil) {
				return nil, nil, ErrConflict
			}
		} else {
			_, fingerprint, ok := g.terminalEvidence(m, v)
			if !ok {
				return nil, nil, ErrConflict
			}
			k.Terminal = fingerprint
		}
		kept[m.ID] = k
		selected[v.ID] = true
		names = append(names, m.Name)
	}
	dependencies := make(map[string][]string, len(kept))
	for _, m := range g.Members {
		if _, ok := kept[m.ID]; !ok {
			continue
		}
		v := current(m)
		deps := append([]string(nil), v.InputRuns...)
		if step := g.planStepForRun(m, v); step != nil && step.Explicit {
			for _, depID := range step.Dependencies {
				dep := g.PlanSteps[depID]
				if dep == nil || !g.stepActive(dep) || dep.MemberID == "" || dep.RunID == "" {
					return nil, nil, ErrConflict
				}
				if dep.ID == step.ID {
					return nil, nil, ErrConflict
				}
				deps = append(deps, dep.RunID)
			}
		}
		dependencies[v.ID] = deps
		for _, id := range deps {
			if !selected[id] {
				return nil, nil, ErrConflict
			}
		}
	}
	// Every retained result must form a closed DAG. Dependencies outside the
	// retained set are rejected above; a cycle inside it is rejected here.
	state := make(map[string]uint8, len(dependencies))
	var visit func(string) bool
	visit = func(id string) bool {
		switch state[id] {
		case 1:
			return false
		case 2:
			return true
		}
		state[id] = 1
		for _, dependency := range dependencies[id] {
			if !visit(dependency) {
				return false
			}
		}
		state[id] = 2
		return true
	}
	for id := range dependencies {
		if !visit(id) {
			return nil, nil, ErrConflict
		}
	}
	return kept, names, nil
}

// ReviseGoals freezes removed work and changes the parent mailbox in one CAS.
// Never call a remote cancel from a retried Store.Change callback.
func (r *Runtime) ReviseGoals(ctx context.Context, s Scope, cmd GoalRevision) error {
	if strings.TrimSpace(cmd.RequestID) == "" || len(cmd.RequestID) > 512 || !validContent(cmd.Goal) ||
		cmd.Expected < 0 || len(cmd.Keep) > types.MaxCollaborationMembers || len(cmd.Affected) > maxPlanSteps ||
		len(cmd.AffectedRuns) > maxPlanSteps {
		return ErrInvalidControl
	}
	modes := 0
	for _, present := range []bool{len(cmd.Keep) > 0, len(cmd.Affected) > 0, len(cmd.AffectedRuns) > 0} {
		if present {
			modes++
		}
	}
	if modes > 1 {
		return ErrInvalidControl
	}
	key, digest := goalDigest(cmd.RequestID), goalDigest(cmd)
	var stops []Work
	err := r.Store.Change(ctx, s, func(g *Group) error {
		stops = nil
		owner, _ := ctx.Value(parentOwnerKey{}).(string)
		if !r.canAccess(g) || (g.LocalOwner != "" && (owner == "" || owner != g.ParentOwner)) {
			return ErrScope
		}
		if g.Goals == nil {
			g.Goals = &GoalPlan{}
		}
		p := g.Goals
		if previous := p.Changes[key]; previous != "" {
			if previous != digest {
				return ErrConflict
			}
			return nil
		}
		if err := r.admission(g); err != nil {
			return err
		}
		now := time.Now()
		if g.DeadlineReached(now) || g.ParentClosePending {
			return ErrClosed
		}
		if cmd.Expected != g.PlanRevision || len(p.Delivery) > 0 || currentTurnMemberCount(g) == 0 {
			return ErrConflict
		}
		if len(p.Changes) >= 32 {
			return ErrHistoryLimit
		}
		g.materializeLegacyPlan()
		keepRefs := cmd.Keep
		var keepErr error
		affected := cmd.Affected
		if len(cmd.AffectedRuns) > 0 {
			affected, keepErr = g.resolveAffectedRuns(cmd.AffectedRuns)
			if keepErr != nil {
				return keepErr
			}
		}
		if len(affected) > 0 {
			keepRefs, keepErr = g.affectedKeepRefs(affected)
			if keepErr != nil {
				return keepErr
			}
		}
		kept, names, err := g.retain(keepRefs, now)
		if err != nil {
			return err
		}
		if err := reserveInput(g, len(cmd.Goal)); err != nil {
			return ErrHistoryLimit
		}
		if p.Changes == nil {
			p.Changes = make(map[string]string)
		}
		p.Changes[key] = digest
		nextRevision := g.PlanRevision + 1
		p.Keep, p.Goal, p.NoFiles = kept, cmd.Goal, p.NoFiles || cmd.NoFiles
		g.PlanRevision = nextRevision
		for _, m := range g.Members {
			v := current(m)
			if m.Inherited || v == nil || v.Inherited || v.CancelRequested {
				continue
			}
			v.ControlVersion++
			if _, ok := kept[m.ID]; ok {
				v.AcceptedPlanRevision = nextRevision
				if step := g.planStepForRun(m, v); step != nil {
					step.Revision = nextRevision
					step.MemberID, step.RunID = m.ID, v.ID
				}
				continue
			}
			if active(v) && v.Remote != nil && v.Remote.Receipt != "" {
				stops = append(stops, remoteWork(g, m, v))
			}
			if active(v) {
				g.closeInvalidatedRun(m, v, now, fmt.Sprintf("invalidated by goal revision %d", nextRevision))
			} else {
				v.CancelRequested = true
				v.RetrySafe = false
				v.Paused = false
				v.PendingRemote = nil
			}
			m.Mail = nil
		}
		g.NextSequence++
		p.Sequence = g.NextSequence
		instruction := fmt.Sprintf("Goal revision %d replaces prior instructions. Only use these retained child results: %q. Discard all other results. Do not repeat previous actions.", g.PlanRevision, names)
		if len(affected) > 0 {
			instruction = fmt.Sprintf("Goal revision %d replaces prior instructions. Retain only these valid results: %q. Discard all other results and recompute only the affected dependent steps.", g.PlanRevision, names)
		}
		if p.NoFiles {
			instruction += " Reply in text only. Do not attach files."
		}
		g.Events = append(g.Events, Event{Sequence: g.NextSequence, From: "user", Kind: "supplement", Content: instruction + "\n" + cmd.Goal})
		return nil
	})
	if err == nil {
		for _, w := range stops {
			r.cancelRemote(ctx, w)
		}
	}
	return err
}

// resolveAffectedRuns maps exact observed member/run pairs to active logical
// steps after lazy legacy materialization. A replaced run is never re-resolved
// to the member's newer attempt.
func (g *Group) resolveAffectedRuns(refs []RunRef) ([]string, error) {
	seen := make(map[string]bool, len(refs))
	out := make([]string, 0, len(refs))
	for _, ref := range refs {
		if ref.TaskID == "" || ref.RunID == "" {
			return nil, ErrInvalidControl
		}
		found := ""
		for _, step := range g.PlanSteps {
			if step == nil || step.MemberID != ref.TaskID || step.RunID != ref.RunID || !g.stepActive(step) {
				continue
			}
			if found != "" && found != step.ID {
				return nil, ErrConflict
			}
			found = step.ID
		}
		if found == "" {
			return nil, ErrConflict
		}
		if !seen[found] {
			seen[found] = true
			out = append(out, found)
		}
	}
	return out, nil
}

func (g *Group) visibleEvent(e Event) bool {
	if g.PlanRevision == 0 {
		return true
	}
	if g.Goals == nil {
		return false
	}
	if e.RunID == "" {
		return e.Sequence >= g.Goals.Sequence
	}
	if e.Kind != "succeeded" && e.Sequence < g.Goals.Sequence {
		return false
	}
	for taskID, k := range g.Goals.Keep {
		if k.RunID == e.RunID {
			return g.AcceptsRun(taskID, e.RunID)
		}
	}
	return false
}

// DeliveredEventsThrough returns the exact visible mailbox prefix a legacy
// parent checkpoint may replay through its saved cursor.
func (g *Group) DeliveredEventsThrough(seen int64) []Event {
	if g == nil || seen <= 0 {
		return nil
	}
	var events []Event
	for _, event := range g.Events {
		if event.Sequence > 0 && event.Sequence <= seen && g.visibleEvent(event) {
			events = append(events, event)
		}
	}
	return events
}
