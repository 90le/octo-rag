package collaboration

import (
	"context"
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
)

// FixedTeamPlan is frozen under the parent lease. Only the current coordinator
// can admit work. An ordinary member never receives a parent binding.
type FixedTeamPlan struct {
	ID                  string
	Revision            int64
	Entry               string
	Coordinator         string
	CoordinatorRevision int64
	Seats               map[string]FixedSeat
}

// FixedSeat pins a member and its prerequisite assignments.
type FixedSeat struct {
	Target       MemberRef
	Dependencies []string
	Optional     bool
}

// FixedTeamState records the effective parent, budget and handoff in the same
// aggregate as the child runs. A coordinating model uses the parent loop, so
// it holds no child execution slot while waiting for an answer.
type FixedTeamState struct {
	ModelLimit      int
	Attempts        []ModelAttempt
	Plan            FixedTeamPlan
	Used            int
	Questions       int
	SharedBudget    bool `json:",omitempty"`
	HandoffRevision int64
	Handoff         string
	CoordinatorRun  *FixedCoordinatorRun `json:",omitempty"`
}

// FixedTeamTaskLimit bounds coordinator, child and follow-up assignments per turn.
const FixedTeamTaskLimit = 12

// FixedProductLimit is the maximum number of distinct products a fixed
// coordinator can bind, including assignments made in separate batches.
const FixedProductLimit = 3

func (p FixedTeamPlan) independent() bool {
	return p.Coordinator != "" && p.Coordinator != p.Entry
}

func (p FixedTeamPlan) valid() bool {
	if !boundedRef(p.ID) || !boundedRef(p.Entry) || p.Revision <= 0 || len(p.Seats) == 0 || len(p.Seats) > types.MaxCollaborationMembers ||
		p.independent() && (!boundedRef(p.Coordinator) || p.CoordinatorRevision <= 0) {
		return false
	}
	used := map[MemberKind]map[string]bool{
		MemberLocal:       {p.Entry: true, p.Coordinator: true},
		MemberOctoProduct: {},
	}
	// ReviewOf has already been folded into Dependencies by TeamSeat.
	// Check the full graph here too: persisted and adapter-built plans cannot
	// rely on having passed the template editor's validation.
	visiting, visited := map[string]bool{}, map[string]bool{}
	var visit func(string) bool
	visit = func(name string) bool {
		seat, exists := p.Seats[name]
		if !exists || visiting[name] {
			return false
		}
		if visited[name] {
			return true
		}
		visiting[name] = true
		seen := map[string]bool{}
		for _, dep := range seat.Dependencies {
			if seat.Target.Kind == MemberOctoProduct || seen[dep] || !visit(dep) {
				return false
			}
			seen[dep] = true
		}
		delete(visiting, name)
		visited[name] = true
		return true
	}
	for name, seat := range p.Seats {
		t := seat.Target
		if !taskName.MatchString(name) || name == "team_coordinator" || !t.valid() || t.Ref == "" || used[t.Kind][t.Ref] {
			return false
		}
		used[t.Kind][t.Ref] = true
		// Optional prerequisites of mandatory seats are also unavoidable.
		if !seat.Optional && !visit(name) {
			return false
		}
	}
	required := len(visited)
	if p.independent() {
		required++
	}
	products := 0
	for name := range visited {
		if p.Seats[name].Target.Kind == MemberOctoProduct {
			products++
		}
	}
	if required > FixedTeamTaskLimit || products > FixedProductLimit {
		return false
	}
	for name := range p.Seats {
		if !visit(name) {
			return false
		}
	}
	return true
}

// BindFixedTeam never overwrites the plan or resets the cumulative budget.
func (b *Binding) BindFixedTeam(ctx context.Context, plan FixedTeamPlan) error {
	if b.Child != nil || b.ParentOwner == "" || !plan.valid() {
		return ErrScope
	}
	return b.Runtime.Store.Change(b.Context(ctx), b.Scope, func(g *Group) error {
		if !g.Configured || g.Config == nil || b.Runtime.admission(g) != nil || len(plan.Seats) != len(g.Config.Members) {
			return ErrScope
		}
		for _, m := range g.Config.Members {
			if _, ok := plan.Seats[m.Name]; !ok {
				return ErrScope
			}
		}
		if g.FixedTeam != nil {
			if !reflect.DeepEqual(g.FixedTeam.Plan, plan) {
				return ErrConflict
			}
			return nil
		}
		if currentTurnMemberCount(g) != 0 {
			return ErrConflict
		}
		g.FixedTeam = &FixedTeamState{Plan: plan, SharedBudget: true}
		g.adoptModelBudget()
		if plan.independent() {
			if err := g.reserveTasks(1); err != nil {
				return err
			}
			g.FixedTeam.Used = 1
		}
		return nil
	})
}

// FixedDecision ties a call to the model's observed plan and exact predecessor
// runs. The channel builds it from authenticated state, never tool arguments.
type FixedDecision struct {
	CoordinatorRunID string
	Actor            string
	Revision         int64
	Inputs           map[string]string
}

type fixedDecisionKey struct{}

// FixedContext authorizes a single plan revision under the live parent lease.
func (b *Binding) FixedContext(ctx context.Context, d FixedDecision) context.Context {
	if b.Child != nil || b.ParentOwner == "" {
		return ctx
	}
	return context.WithValue(b.Context(ctx), fixedDecisionKey{}, d)
}

func (g *Group) checkFixedDecision(ctx context.Context) (FixedDecision, error) {
	d, ok := ctx.Value(fixedDecisionKey{}).(FixedDecision)
	owner, _ := ctx.Value(parentOwnerKey{}).(string)
	if !ok || owner == "" || g.ParentOwner != owner || !time.Now().Before(g.ParentLease) ||
		d.Revision != g.PlanRevision || g.FixedTeam == nil || g.Status != "active" ||
		g.FixedTeam.Handoff != "" && g.FixedTeam.HandoffRevision == g.PlanRevision {
		return d, ErrConflict
	}
	if run := g.FixedTeam.CoordinatorRun; run != nil && run.PlanRevision == d.Revision && (run.ID != d.CoordinatorRunID || run.Status != "running") {
		return d, ErrConflict
	}
	plan := g.FixedTeam.Plan
	if d.Actor != plan.Entry && !plan.independent() || plan.independent() && d.Actor != plan.Coordinator {
		return d, ErrScope
	}
	return d, nil
}

// FixedEvidence reads only the current successful, persisted event. A new
// run invalidates the old answer even if the task name did not change.
func (g *Group) FixedEvidence(name string) (string, Result, bool) {
	id, _, result, ok := g.FixedEvidenceWithSession(name)
	return id, result, ok
}

// FixedEvidenceWithSession returns the child's session binding alongside its
// result so callers can verify the sealed result provenance.
func (g *Group) FixedEvidenceWithSession(name string) (string, string, Result, bool) {
	if g.FixedTeam == nil {
		return "", "", Result{}, false
	}
	m, err := member(g, name)
	seat, ok := g.FixedTeam.Plan.Seats[name]
	if err != nil || !ok || m.Name != name || seat.Target != m.Target || m.Inherited {
		return "", "", Result{}, false
	}
	run := current(m)
	if run == nil || run.CancelRequested || !run.Result.CanDeliverArtifacts(run.State) ||
		g.PlanRevision > 1 && run.AcceptedPlanRevision != g.PlanRevision {
		return "", "", Result{}, false
	}
	for i := len(g.Events) - 1; i >= 0; i-- {
		e := g.Events[i]
		if e.From != name || e.RunID != run.ID || e.Kind != "succeeded" {
			continue
		}
		var payload struct {
			Result    Result `json:"result"`
			SessionID string `json:"session_id"`
		}
		if json.Unmarshal([]byte(e.Content), &payload) != nil || strings.TrimSpace(payload.SessionID) == "" ||
			strings.TrimSpace(payload.Result.Answer) == "" ||
			!payload.Result.CanDeliverArtifacts(run.State) {
			break
		}
		return run.ID, payload.SessionID, payload.Result, true
	}
	return "", "", Result{}, false
}

func (g *Group) guardFixedBatch(ctx context.Context, requests []SpawnRequest) error {
	if g.FixedTeam == nil {
		return nil
	}
	d, err := g.checkFixedDecision(ctx)
	if err != nil {
		return err
	}
	f := g.FixedTeam
	products := map[string]bool{}
	for _, m := range g.Members {
		if m.Target.Kind == MemberOctoProduct {
			products[m.Name] = true
		}
	}
	for _, req := range requests {
		seat, ok := f.Plan.Seats[req.Name]
		if !ok || seat.Target != req.Target {
			return ErrScope
		}
		if id := g.Requests[req.Key]; id != "" {
			prev, err := member(g, id)
			if err != nil || len(prev.Runs) == 0 {
				return ErrConflict
			}
			if g.PlanRevision <= 0 || g.Goals == nil {
				if prev.Runs[0].Query == req.Query && prev.ConfigJSON == req.Config {
					continue
				}
				return ErrConflict
			}
			if g.fixedStepRetained(prev) {
				// Only an exact replay of the retained assignment (current
				// attempt or its earlier spawn before a followup) is free.
				if g.fixedStepMatchesAssignment(prev, g.lookupPlanStepForSpawn(req), req.Query, req.Config) {
					continue
				}
				return ErrConflict
			}
			// A displaced step may be assigned again after a goal revision,
			// whether the new query differs or repeats the old one. The
			// logical member stays the same, one new root assignment is
			// charged and cumulative usage is never reset.
		}
		for _, name := range seat.Dependencies {
			id, _, ok := g.FixedEvidence(name)
			if !ok || id != d.Inputs[name] {
				return ErrConflict
			}
		}
		f.Used++
		if seat.Target.Kind == MemberOctoProduct {
			products[req.Name] = true
			if len(products) > FixedProductLimit {
				return ErrBudgetExceeded
			}
			f.Questions++
		}
	}
	if f.SharedBudget && f.Used > FixedTeamTaskLimit {
		return ErrBudgetExceeded
	}
	if f.Used > FixedTeamTaskLimit || (!f.SharedBudget && f.Questions > 5) {
		return ErrScope
	}
	return nil
}

// fixedStepRetained reports whether the member's current run belongs to the
// active revision's retained set.
func (g *Group) fixedStepRetained(m *Member) bool {
	if m == nil || g.PlanRevision <= 0 || g.Goals == nil {
		return false
	}
	v := current(m)
	if v == nil || v.AcceptedPlanRevision != g.PlanRevision {
		return false
	}
	keep, ok := g.Goals.Keep[m.ID]
	return ok && keep.RunID == v.ID
}

// fixedStepMatchesAssignment reports whether query/config exactly replay an
// assignment that is still part of the retained attempt chain for this step.
// A followup may be the current run while the original spawn remains in Runs.
func (g *Group) fixedStepMatchesAssignment(m *Member, step *PlanStep, query, config string) bool {
	if m == nil || m.ConfigJSON != config {
		return false
	}
	for _, v := range m.Runs {
		if v == nil || v.Query != query || v.CancelRequested {
			continue
		}
		if step != nil && v.StepID != "" && v.StepID != step.ID {
			continue
		}
		return true
	}
	return false
}

func (g *Group) guardFixedFollowup(ctx context.Context, key, name, expected, query string, followup bool) error {
	if g.FixedTeam == nil {
		return nil
	}
	if _, err := g.checkFixedDecision(ctx); err != nil {
		return err
	}
	m, err := member(g, name)
	if err != nil || m.Name != name || !followup || expected == "" {
		return ErrScope
	}
	if id := g.Requests[key]; id != "" {
		for i, v := range m.Runs {
			if i > 0 && v.ID == id && v.Query == query && m.Runs[i-1].ID == expected {
				return nil
			}
		}
		return ErrConflict
	}
	if id, _, ok := g.FixedEvidence(name); !ok || id != expected {
		return ErrConflict
	}
	// A consumed version may not change underneath a report or review.
	for _, other := range g.Members {
		if slices.Contains(g.FixedTeam.Plan.Seats[other.Name].Dependencies, name) {
			return ErrConflict
		}
	}
	for _, v := range m.Runs {
		if strings.TrimSpace(v.Query) == strings.TrimSpace(query) {
			return ErrConflict
		}
	}
	// A new follow-up consumes the same root allowance as a new seat.
	// Duplicate keys returned above must not be charged again. Preserve the
	// limits recorded by earlier releases for in-flight teams.
	if g.FixedTeam.SharedBudget {
		if g.FixedTeam.Used >= FixedTeamTaskLimit {
			return ErrBudgetExceeded
		}
		g.FixedTeam.Used++
	}
	if m.Target.Kind == MemberOctoProduct {
		if !g.FixedTeam.SharedBudget && (len(m.Runs) >= 3 || g.FixedTeam.Questions >= 5) {
			return ErrScope
		}
		g.FixedTeam.Questions++
	}
	return nil
}

// ReturnFixedTeam publishes one conclusion to the entry's mailbox, never to
// the conversation. Any newly accepted result requires a fresh synthesis.
func (b *Binding) ReturnFixedTeam(
	ctx context.Context, d FixedDecision, observed int64, conclusion string, proofs ...*types.ResultSourceProof,
) error {
	if b.Child != nil || b.ParentOwner == "" || strings.TrimSpace(conclusion) == "" || len(conclusion) > memberAnswerBytes {
		return ErrScope
	}
	var proof *types.ResultSourceProof
	if len(proofs) > 0 {
		proof = cloneSourceProof(proofs[0])
	}
	ctx = b.FixedContext(ctx, d)
	return b.Runtime.Store.Change(ctx, b.Scope, func(g *Group) error {
		if _, err := g.checkFixedDecision(ctx); err != nil || observed != g.NextSequence || b.Runtime.admission(g) != nil {
			return ErrConflict
		}
		for _, m := range g.Members {
			if active(current(m)) {
				return ErrConflict
			}
		}
		if run := g.FixedTeam.CoordinatorRun; run != nil && run.PlanRevision == g.PlanRevision {
			run.Status, run.FinishedAt = "succeeded", time.Now().UTC()
		}
		g.FixedTeam.HandoffRevision, g.FixedTeam.Handoff = g.PlanRevision, conclusion
		g.NextSequence++
		event := Event{
			Sequence: g.NextSequence, From: "team_coordinator", Kind: "message", Content: conclusion,
		}
		event.SourceProof = SealEventSourceProof(proof, event)
		g.Events = append(g.Events, event)
		return nil
	})
}
