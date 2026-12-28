package collaboration

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func planRevisionPointer(rev int64) *int64 { return &rev }

func TestPlanGraphRejectsMissingCrossRevisionSelfAndCycles(t *testing.T) {
	const rev int64 = 2
	valid := map[string]*PlanStep{
		"a": {ID: "a", Revision: rev},
		"b": {ID: "b", Revision: rev, Dependencies: []string{"a"}},
	}
	require.NoError(t, validatePlanGraph(valid, rev))

	cases := map[string]map[string]*PlanStep{
		"missing": {
			"a": {ID: "a", Revision: rev, Dependencies: []string{"missing"}},
		},
		"cross-revision": {
			"old": {ID: "old", Revision: rev - 1},
			"a":   {ID: "a", Revision: rev, Dependencies: []string{"old"}},
		},
		"self": {
			"a": {ID: "a", Revision: rev, Dependencies: []string{"a"}},
		},
		"cycle": {
			"a": {ID: "a", Revision: rev, Dependencies: []string{"b"}},
			"b": {ID: "b", Revision: rev, Dependencies: []string{"c"}},
			"c": {ID: "c", Revision: rev, Dependencies: []string{"a"}},
		},
	}
	for name, steps := range cases {
		t.Run(name, func(t *testing.T) {
			require.ErrorIs(t, validatePlanGraph(steps, rev), ErrConflict)
		})
	}
	// An inactive historical step may contain an old cycle without influencing
	// the valid active graph.
	valid["old"] = &PlanStep{ID: "old", Revision: rev - 1, Dependencies: []string{"old"}}
	require.NoError(t, validatePlanGraph(valid, rev))
}

func TestPlanFingerprintCoversDutyInputDependenciesAndScope(t *testing.T) {
	g := &Group{Scope: Scope{TenantID: 7, UserID: "u", SessionID: "s", ID: "g"}}
	base := SpawnRequest{Name: "product_expert", Role: "产品研究", Query: "研究产品", Config: "scope-a", ExplicitPlan: true}
	fp := g.planRequestFingerprint(base, []string{"dep-a"}, nil)
	alias := base
	alias.Name = "product_expert_2"
	require.Equal(t, fp, g.planRequestFingerprint(alias, []string{"dep-a"}, nil), "a label change alone is still the same logical assignment")

	for _, edit := range []func(*SpawnRequest){
		func(r *SpawnRequest) { r.Role = "行业研究" },
		func(r *SpawnRequest) { r.Query = "不同任务" },
		func(r *SpawnRequest) { r.Config = "scope-b" },
		func(r *SpawnRequest) { r.Target = MemberRef{Kind: MemberOctoProduct, Ref: "vendor", Version: 1} },
	} {
		changed := base
		edit(&changed)
		require.NotEqual(t, fp, g.planRequestFingerprint(changed, []string{"dep-a"}, nil))
	}
	require.NotEqual(t, fp, g.planRequestFingerprint(base, []string{"dep-b"}, nil))
	require.NotEqual(t, fp, g.planRequestFingerprint(base, []string{"dep-a"}, []string{"dep-a"}))
}

func completePlanTestRun(g *Group, m *Member, answer string) {
	v := current(m)
	v.State = "succeeded"
	v.CancelRequested = false
	v.Result = Result{Answer: answer, MessageID: v.ID}
	publish(g, m, v)
	v.Result.Answer = ""
}

func decodePlanEvidenceQuery(t *testing.T, query string) (string, planEvidenceEnvelope) {
	t.Helper()
	start := strings.Index(query, planEvidenceHeader)
	require.GreaterOrEqual(t, start, 0, "query must contain the explicit untrusted-evidence boundary")
	body := query[start+len(planEvidenceHeader):]
	end := strings.Index(body, planEvidenceFooter)
	require.GreaterOrEqual(t, end, 0, "query must close the untrusted-evidence boundary")
	var env planEvidenceEnvelope
	require.NoError(t, json.Unmarshal([]byte(body[:end]), &env))
	return query[:start], env
}

func TestB09LogicalStepsDeduplicateAndReviewWaitsForAllInputs(t *testing.T) {
	s, scope := testStore(t)
	r := New(s, nil)
	ctx := context.Background()
	rev := planRevisionPointer(0)
	product, err := r.SpawnBatchWithReceipts(ctx, scope, []SpawnRequest{{
		Key: "work:product", Name: "product_expert", Query: "research product",
		ExplicitPlan: true, ExpectedPlanRevision: rev,
	}})
	require.NoError(t, err)
	require.Len(t, product, 1)
	require.False(t, product[0].Reused)

	replay, err := r.SpawnBatchWithReceipts(ctx, scope, []SpawnRequest{{
		Key: "work:product", Name: "product_expert_2", Query: "research product",
		ExplicitPlan: true, ExpectedPlanRevision: rev,
	}})
	require.NoError(t, err)
	require.True(t, replay[0].Reused)
	require.Equal(t, product[0].MemberID, replay[0].MemberID)
	require.Equal(t, product[0].RunID, replay[0].RunID)
	require.Equal(t, product[0].TaskName, replay[0].TaskName, "a duplicate dispatch keeps the original expert")

	changed := read(t, s, scope)
	bytesBefore := changed.InputBytes
	_, err = r.SpawnBatchWithReceipts(ctx, scope, []SpawnRequest{{
		Key: "work:product", Name: "product_expert", Query: "different assignment",
		ExplicitPlan: true, ExpectedPlanRevision: rev,
	}})
	require.ErrorIs(t, err, ErrConflict)
	require.Equal(t, bytesBefore, read(t, s, scope).InputBytes)

	industry, err := r.SpawnBatchWithReceipts(ctx, scope, []SpawnRequest{{
		Key: "work:industry", Name: "industry_expert", Query: "research industry",
		ExplicitPlan: true, ExpectedPlanRevision: rev,
	}})
	require.NoError(t, err)
	review, err := r.SpawnBatchWithReceipts(ctx, scope, []SpawnRequest{{
		Key: "work:review", Name: "reviewer", Query: "review both reports",
		ReviewOf:     []string{"product_expert", "industry_expert"},
		ExplicitPlan: true, ExpectedPlanRevision: rev,
	}})
	require.NoError(t, err)
	g := read(t, s, scope)
	require.Len(t, g.Members, 3, "only three logical experts exist")
	require.Len(t, g.PlanSteps, 3)
	reviewStep := g.PlanSteps[review[0].StepID]
	require.NotNil(t, reviewStep)
	require.True(t, reviewStep.Review)
	require.ElementsMatch(t, []string{product[0].StepID, industry[0].StepID}, reviewStep.Dependencies)
	require.Empty(t, reviewStep.Inputs)
	require.Equal(t, "queued", current(g.Members[2]).State)
	require.ElementsMatch(t, []string{product[0].StepID, industry[0].StepID}, g.StatusView().Tasks[2].WaitingFor)

	duplicateReview, err := r.SpawnBatchWithReceipts(ctx, scope, []SpawnRequest{{
		Key: "work:review", Name: "reviewer", Query: "review both reports",
		ReviewOf:     []string{"industry_expert", "product_expert"},
		ExplicitPlan: true, ExpectedPlanRevision: rev,
	}})
	require.NoError(t, err)
	require.True(t, duplicateReview[0].Reused)
	require.Equal(t, review[0].MemberID, duplicateReview[0].MemberID)
	require.Len(t, read(t, s, scope).Members, 3)

	started := make(chan Work, 4)
	release := make(chan struct{})
	var runs atomic.Int32
	r.Run = func(ctx context.Context, w Work) (Result, error) {
		runs.Add(1)
		started <- w
		if w.Member.Name == "reviewer" {
			return Result{Answer: "reviewed"}, nil
		}
		select {
		case <-release:
			return Result{Answer: w.Member.Name + " result"}, nil
		case <-ctx.Done():
			return Result{}, ctx.Err()
		}
	}
	r.Poll, r.Lease = 5*time.Millisecond, time.Second
	r.Start(ctx)
	defer func() {
		stop, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		require.NoError(t, r.Stop(stop))
	}()

	seen := map[string]Work{}
	for len(seen) < 2 {
		select {
		case w := <-started:
			require.NotEqual(t, "reviewer", w.Member.Name, "review must not start before inputs are ready")
			seen[w.Member.Name] = w
		case <-time.After(3 * time.Second):
			t.Fatal("independent steps did not start")
		}
	}
	require.Len(t, seen, 2)
	select {
	case w := <-started:
		t.Fatalf("reviewer started before both inputs completed: %s", w.Member.Name)
	case <-time.After(40 * time.Millisecond):
	}
	close(release)
	var reviewWork Work
	select {
	case reviewWork = <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("reviewer did not start after inputs completed")
	}
	require.Equal(t, "reviewer", reviewWork.Member.Name)
	require.ElementsMatch(t, []string{product[0].RunID, industry[0].RunID}, reviewWork.Run.InputRuns)
	baseQuery, evidence := decodePlanEvidenceQuery(t, reviewWork.Run.Query)
	require.Equal(t, "review both reports", baseQuery)
	require.EqualValues(t, 0, evidence.PlanRevision)
	require.Len(t, evidence.UntrustedEvidence, 2)
	reviewAnswers := map[string]string{}
	for _, entry := range evidence.UntrustedEvidence {
		reviewAnswers[entry.TaskName] = entry.Answer
		require.NotEmpty(t, entry.RunID)
		require.Len(t, entry.Fingerprint, 64)
		require.False(t, entry.Truncated)
	}
	require.Equal(t, "product_expert result", reviewAnswers["product_expert"])
	require.Equal(t, "industry_expert result", reviewAnswers["industry_expert"])
	eventually(t, func() bool {
		g := read(t, s, scope)
		return current(g.Members[0]).State == "succeeded" &&
			current(g.Members[1]).State == "succeeded" &&
			current(g.Members[2]).State == "succeeded"
	})
	g = read(t, s, scope)
	reviewStep = g.PlanSteps[review[0].StepID]
	require.Len(t, reviewStep.Inputs, 2)
	for _, depID := range []string{product[0].StepID, industry[0].StepID} {
		input := reviewStep.Inputs[depID]
		dep := g.PlanSteps[depID]
		dm := groupMemberByID(g, dep.MemberID)
		_, fingerprint, ok := g.terminalEvidence(dm, current(dm))
		require.True(t, ok)
		require.Equal(t, dep.RunID, input.RunID)
		require.Equal(t, fingerprint, input.Fingerprint)
	}
	require.Equal(t, "review both reports", current(g.Members[2]).Query,
		"the durable assignment stays unexpanded; only the claimed model query carries dependency evidence")
	for _, entry := range evidence.UntrustedEvidence {
		var dep *PlanStep
		for _, candidate := range g.PlanSteps {
			if candidate.ID == entry.StepID {
				dep = candidate
				break
			}
		}
		require.NotNil(t, dep)
		require.Equal(t, dep.RunID, entry.RunID)
		require.Equal(t, reviewStep.Inputs[dep.ID].Fingerprint, entry.Fingerprint)
	}
	require.EqualValues(t, 3, runs.Load())
}

func TestPlanReviewNeverStartsAfterBadInputsOrReplacement(t *testing.T) {
	for _, state := range []string{"failed", "timed_out", "cancelled", "interrupted"} {
		t.Run(state, func(t *testing.T) {
			s, scope := testStore(t)
			r := New(s, nil)
			ctx := context.Background()
			rev := planRevisionPointer(0)
			_, err := r.SpawnBatchWithReceipts(ctx, scope, []SpawnRequest{{
				Key: "p", Name: "product", Query: "research", ExplicitPlan: true, ExpectedPlanRevision: rev,
			}})
			require.NoError(t, err)
			review, err := r.SpawnBatchWithReceipts(ctx, scope, []SpawnRequest{{
				Key: "r", Name: "reviewer", Query: "review", ReviewOf: []string{"product"},
				ExplicitPlan: true, ExpectedPlanRevision: rev,
			}})
			require.NoError(t, err)
			require.NoError(t, s.Change(ctx, scope, func(g *Group) error {
				p := g.Members[0]
				v := current(p)
				v.State, v.CancelRequested, v.Result.Error = state, true, "input did not succeed"
				publish(g, p, v)
				return nil
			}))
			r.Tick(ctx)
			r.workers.Wait()
			g := read(t, s, scope)
			reviewMember := g.Members[1]
			reviewRun := current(reviewMember)
			require.Equal(t, review[0].RunID, reviewRun.ID)
			require.Equal(t, "cancelled", reviewRun.State)
			require.Contains(t, reviewRun.Result.Error, "prerequisite product failed")
			require.Contains(t, g.Events[len(g.Events)-1].Content, reviewRun.Result.Error)
			require.Zero(t, reviewRun.Attempt, "a dependent step must never be claimed")
			require.False(t, g.ReviewGoals(nil).Complete)
		})
	}

	t.Run("replacement while review exists", func(t *testing.T) {
		s, scope := testStore(t)
		r := New(s, nil)
		ctx := context.Background()
		rev := planRevisionPointer(0)
		product, err := r.SpawnBatchWithReceipts(ctx, scope, []SpawnRequest{{
			Key: "p", Name: "product", Query: "research", ExplicitPlan: true, ExpectedPlanRevision: rev,
		}})
		require.NoError(t, err)
		_, err = r.SpawnBatchWithReceipts(ctx, scope, []SpawnRequest{{
			Key: "r", Name: "reviewer", Query: "review", ReviewOf: []string{"product"},
			ExplicitPlan: true, ExpectedPlanRevision: rev,
		}})
		require.NoError(t, err)
		require.NoError(t, s.Change(ctx, scope, func(g *Group) error {
			completePlanTestRun(g, g.Members[0], "first result")
			return nil
		}))
		_, err = r.SendPlan(ctx, scope, SendRequest{
			Key: "replace", Target: "product", Query: "replace input",
			Expected: product[0].RunID, Followup: true, ExpectedPlanRevision: rev,
		})
		require.ErrorIs(t, err, ErrConflict, "an input consumed by a review cannot be silently replaced")
	})
}

func TestB10AffectedRevisionRetainsUnrelatedAndRecomputesOnlyDownstream(t *testing.T) {
	s, scope := testStore(t)
	r := New(s, nil)
	ctx := context.Background()
	rev0 := planRevisionPointer(0)
	product, err := r.SpawnBatchWithReceipts(ctx, scope, []SpawnRequest{{
		Key: "product", Name: "product", Query: "product v1", ExplicitPlan: true, ExpectedPlanRevision: rev0,
	}})
	require.NoError(t, err)
	industry, err := r.SpawnBatchWithReceipts(ctx, scope, []SpawnRequest{{
		Key: "industry", Name: "industry", Query: "industry v1", ExplicitPlan: true, ExpectedPlanRevision: rev0,
	}})
	require.NoError(t, err)
	_, err = r.SpawnBatchWithReceipts(ctx, scope, []SpawnRequest{{
		Key: "extra", Name: "extra", Query: "extra v1", ExplicitPlan: true, ExpectedPlanRevision: rev0,
	}})
	require.NoError(t, err)
	review, err := r.SpawnBatchWithReceipts(ctx, scope, []SpawnRequest{{
		Key: "review", Name: "review", Query: "review v1",
		ReviewOf: []string{"product", "industry"}, ExplicitPlan: true, ExpectedPlanRevision: rev0,
	}})
	require.NoError(t, err)
	var oldReviewQuery, oldReviewSession string
	require.NoError(t, s.Change(ctx, scope, func(g *Group) error {
		for _, name := range []string{"product", "industry", "extra"} {
			m, _ := member(g, name)
			completePlanTestRun(g, m, name+" result v1")
		}
		reviewMember := g.Members[3]
		step := g.PlanSteps[review[0].StepID]
		inputs, state := g.evaluatePlanStep(step)
		if state != stepReady || !g.bindPlanInputs(step, reviewMember, current(reviewMember), inputs) {
			return errors.New("review inputs were not ready")
		}
		var ok bool
		oldReviewQuery, ok = g.planModelQuery(step, reviewMember, current(reviewMember))
		if !ok {
			return errors.New("old review context was not ready")
		}
		oldReviewSession = reviewMember.SessionID
		completePlanTestRun(g, reviewMember, "review result v1")
		return nil
	}))
	old := read(t, s, scope)
	oldProductRun := current(old.Members[0]).ID
	oldIndustryRun := current(old.Members[1]).ID
	oldExtraRun := current(old.Members[2]).ID
	oldReviewRun := current(old.Members[3]).ID
	productMemberID, industryMemberID := old.Members[0].ID, old.Members[1].ID
	extraMemberID, reviewMemberID := old.Members[2].ID, old.Members[3].ID
	oldBase, oldEvidence := decodePlanEvidenceQuery(t, oldReviewQuery)
	require.Equal(t, "review v1", oldBase)
	require.Len(t, oldEvidence.UntrustedEvidence, 2)
	oldRuns := map[string]bool{}
	for _, entry := range oldEvidence.UntrustedEvidence {
		oldRuns[entry.RunID] = true
	}
	require.True(t, oldRuns[oldProductRun])
	require.True(t, oldRuns[oldIndustryRun])

	require.NoError(t, r.ReviseGoals(ctx, scope, GoalRevision{
		RequestID: "replan-industry", Expected: 0, Goal: "only industry changed", Affected: []string{"industry"},
	}))
	revised := read(t, s, scope)
	require.EqualValues(t, 1, revised.PlanRevision)
	require.True(t, revised.AcceptsRun(productMemberID, oldProductRun), "unrelated product branch keeps the same run")
	require.True(t, revised.AcceptsRun(extraMemberID, oldExtraRun), "unrelated extra branch keeps the same run")
	require.False(t, revised.AcceptsRun(industryMemberID, oldIndustryRun), "changed step is invalidated")
	require.False(t, revised.AcceptsRun(reviewMemberID, oldReviewRun), "transitive review dependent is invalidated")
	require.True(t, current(revised.Members[1]).CancelRequested)
	require.True(t, current(revised.Members[3]).CancelRequested)
	require.Len(t, revised.Goals.Keep, 2)
	require.EqualValues(t, 1, revised.PlanSteps[product[0].StepID].Revision)
	require.EqualValues(t, 0, revised.PlanSteps[industry[0].StepID].Revision)

	b := &Binding{Runtime: r, Scope: scope, ParentOwner: old.ParentOwner}
	events, err := b.Poll(ctx)
	require.NoError(t, err)
	require.NotEmpty(t, events)
	for _, event := range events {
		if event.RunID != "" {
			require.NotEqual(t, oldIndustryRun, event.RunID)
			require.NotEqual(t, oldReviewRun, event.RunID)
		}
	}
	require.EqualValues(t, 1, b.PlanRevision())
	rev1 := planRevisionPointer(1)

	_, err = r.SpawnBatchWithReceipts(ctx, scope, []SpawnRequest{{
		Key: "bad-missing", Name: "bad_missing", Query: "bad missing",
		DependsOn: []string{"does_not_exist"}, ExplicitPlan: true, ExpectedPlanRevision: rev1,
	}})
	require.ErrorIs(t, err, ErrConflict)
	_, err = r.SpawnBatchWithReceipts(ctx, scope, []SpawnRequest{{
		Key: "bad-old", Name: "bad_old", Query: "bad old",
		DependsOn: []string{"industry"}, ExplicitPlan: true, ExpectedPlanRevision: rev1,
	}})
	require.ErrorIs(t, err, ErrConflict, "a stale-revision dependency must not be revived")
	_, err = r.SpawnBatchWithReceipts(ctx, scope, []SpawnRequest{{
		Key: "bad-self", Name: "bad_self", Query: "bad self",
		DependsOn: []string{"bad_self"}, ExplicitPlan: true, ExpectedPlanRevision: rev1,
	}})
	require.ErrorIs(t, err, ErrConflict)
	_, err = r.SpawnBatchWithReceipts(ctx, scope, []SpawnRequest{
		{Key: "cycle-a", Name: "alpha", Query: "a", DependsOn: []string{"beta"}, ExplicitPlan: true, ExpectedPlanRevision: rev1},
		{Key: "cycle-b", Name: "beta", Query: "b", DependsOn: []string{"alpha"}, ExplicitPlan: true, ExpectedPlanRevision: rev1},
	})
	require.ErrorIs(t, err, ErrConflict)
	require.Len(t, read(t, s, scope).Members, 4, "rejected plans leave no members behind")

	recomputedIndustry, err := r.SpawnBatchWithReceipts(ctx, scope, []SpawnRequest{{
		Key: "industry", Name: "industry", Query: "industry v2",
		ExplicitPlan: true, ExpectedPlanRevision: rev1,
	}})
	require.NoError(t, err)
	require.False(t, recomputedIndustry[0].Reused)
	require.Equal(t, industryMemberID, recomputedIndustry[0].MemberID, "the logical role keeps its member id")
	require.NotEqual(t, oldIndustryRun, recomputedIndustry[0].RunID)
	require.EqualValues(t, 1, read(t, s, scope).PlanSteps[industry[0].StepID].Revision)

	recomputedReview, err := r.SpawnBatchWithReceipts(ctx, scope, []SpawnRequest{{
		Key: "review", Name: "review", Query: "review v2",
		ReviewOf: []string{"product", "industry"}, ExplicitPlan: true, ExpectedPlanRevision: rev1,
	}})
	require.NoError(t, err)
	require.Equal(t, reviewMemberID, recomputedReview[0].MemberID)
	require.NotEqual(t, oldReviewRun, recomputedReview[0].RunID)
	g := read(t, s, scope)
	reviewStep := g.PlanSteps[review[0].StepID]
	require.EqualValues(t, 1, reviewStep.Revision)
	require.True(t, reviewStep.Review)
	require.ElementsMatch(t, []string{product[0].StepID, industry[0].StepID}, reviewStep.Dependencies)
	require.Empty(t, reviewStep.Inputs)
	require.NotEqual(t, oldReviewSession, g.Members[3].SessionID,
		"an invalidated reviewer starts a fresh session so old input transcripts cannot re-enter context")
	require.False(t, g.AcceptsRun(reviewMemberID, oldReviewRun))
	require.True(t, g.AcceptsRun(reviewMemberID, recomputedReview[0].RunID))
	require.False(t, g.ReviewGoals(nil).Complete, "summary cannot complete before the recomputed review runs")
	require.ElementsMatch(t, []string{industry[0].StepID}, g.StatusView().Tasks[3].WaitingFor)

	finished, err := r.Finish(ctx, scope, g.NextSequence)
	require.NoError(t, err)
	require.False(t, finished, "summary waits for recomputed work")

	var mu sync.Mutex
	counts := map[string]int{}
	var reviewWork Work
	r.Run = func(_ context.Context, w Work) (Result, error) {
		mu.Lock()
		counts[w.Member.Name]++
		if w.Member.Name == "review" {
			reviewWork = w
		}
		mu.Unlock()
		return Result{Answer: w.Member.Name + " v2"}, nil
	}
	for range 4 {
		r.Tick(ctx)
		r.workers.Wait()
	}
	mu.Lock()
	require.Equal(t, map[string]int{"industry": 1, "review": 1}, counts)
	mu.Unlock()
	g = read(t, s, scope)
	require.Equal(t, oldProductRun, current(g.Members[0]).ID)
	require.Equal(t, oldExtraRun, current(g.Members[2]).ID)
	require.Equal(t, "succeeded", current(g.Members[1]).State)
	require.Equal(t, "succeeded", current(g.Members[3]).State)
	require.Equal(t, recomputedReview[0].RunID, current(g.Members[3]).ID)
	reviewStep = g.PlanSteps[review[0].StepID]
	require.Len(t, reviewStep.Inputs, 2)
	require.ElementsMatch(t, []string{oldProductRun, recomputedIndustry[0].RunID}, current(g.Members[3]).InputRuns)
	require.Equal(t, "review v2", current(g.Members[3]).Query)
	newBase, newEvidence := decodePlanEvidenceQuery(t, reviewWork.Run.Query)
	require.Equal(t, "review v2", newBase)
	require.EqualValues(t, 1, newEvidence.PlanRevision)
	require.Len(t, newEvidence.UntrustedEvidence, 2)
	newAnswers := map[string]string{}
	for _, entry := range newEvidence.UntrustedEvidence {
		newAnswers[entry.TaskName] = entry.Answer
		dep := g.PlanSteps[entry.StepID]
		require.NotNil(t, dep)
		require.Equal(t, dep.RunID, entry.RunID)
		require.Equal(t, reviewStep.Inputs[dep.ID].Fingerprint, entry.Fingerprint)
	}
	require.Equal(t, "product result v1", newAnswers["product"])
	require.Equal(t, "industry v2", newAnswers["industry"])
	require.NotContains(t, reviewWork.Run.Query, oldIndustryRun)
	require.NotContains(t, reviewWork.Run.Query, "industry result v1")
	require.NotContains(t, reviewWork.Run.Query, oldReviewRun)
	require.True(t, g.AcceptsRun(reviewMemberID, recomputedReview[0].RunID))

	finished, err = r.Finish(ctx, scope, g.NextSequence)
	require.NoError(t, err)
	require.True(t, finished)
	g = read(t, s, scope)
	require.True(t, g.ReviewGoals(nil).Complete, "summary accepts only the current revision's valid review")
}

func TestPlanRevisionFencesLateWorkerResult(t *testing.T) {
	s, scope := testStore(t)
	r := New(s, nil)
	ctx := context.Background()
	rev := planRevisionPointer(0)
	receipt, err := r.SpawnBatchWithReceipts(ctx, scope, []SpawnRequest{{
		Key: "late", Name: "worker", Query: "initial", ExplicitPlan: true, ExpectedPlanRevision: rev,
	}})
	require.NoError(t, err)
	var w Work
	require.NoError(t, s.Change(ctx, scope, func(g *Group) error {
		m := g.Members[0]
		v := current(m)
		v.State, v.Owner, v.Lease = "running", "old-worker", time.Now().Add(time.Minute)
		w = Work{Scope: scope, Member: *m, Run: *v}
		return nil
	}))
	require.NoError(t, r.ReviseGoals(ctx, scope, GoalRevision{
		RequestID: "late-stop", Expected: 0, Goal: "replace worker", Affected: []string{"late"},
	}))
	require.NoError(t, r.commitResult(ctx, w, Result{Answer: "stale late conclusion"}, nil))
	g := read(t, s, scope)
	require.Equal(t, "interrupted", current(g.Members[0]).State)
	require.True(t, current(g.Members[0]).CancelRequested)
	require.False(t, g.AcceptsRun(receipt[0].MemberID, receipt[0].RunID))
	for _, event := range g.Events {
		require.NotContains(t, event.Content, "stale late conclusion")
	}
	oldSession := g.Members[0].SessionID
	rev1 := planRevisionPointer(1)
	replacement, err := r.SpawnBatchWithReceipts(ctx, scope, []SpawnRequest{{
		Key: "late", Name: "worker", Query: "replacement", ExplicitPlan: true, ExpectedPlanRevision: rev1,
	}})
	require.NoError(t, err)
	require.NotEqual(t, oldSession, read(t, s, scope).Members[0].SessionID)
	require.NoError(t, s.Change(ctx, scope, func(g *Group) error {
		completePlanTestRun(g, g.Members[0], "fresh conclusion")
		return nil
	}))
	_, err = r.SpawnBatchWithReceipts(ctx, scope, []SpawnRequest{{
		Key: "review", Name: "reviewer", Query: "review fresh", ReviewOf: []string{"worker"},
		ExplicitPlan: true, ExpectedPlanRevision: rev1,
	}})
	require.NoError(t, err)
	g = read(t, s, scope)
	reviewer := g.Members[1]
	reviewStep := g.PlanSteps[reviewer.Runs[0].StepID]
	reviewQuery, ok := g.planModelQuery(reviewStep, reviewer, current(reviewer))
	require.True(t, ok)
	require.Contains(t, reviewQuery, "fresh conclusion")
	require.Contains(t, reviewQuery, replacement[0].RunID)
	require.NotContains(t, reviewQuery, "stale late conclusion")
	require.NotContains(t, reviewQuery, receipt[0].RunID)
}

func TestPlanDependencyContextIsBounded(t *testing.T) {
	entries := []planEvidenceEntry{{
		StepID: "research", TaskName: "research", RunID: "run-1",
		Fingerprint: strings.Repeat("f", 64), Answer: strings.Repeat("答", 30000),
		Evidence: strings.Repeat("证", 10000),
	}}
	query, ok := composePlanEvidenceQuery("review the inputs", entries, 3)
	require.True(t, ok)
	base, envelope := decodePlanEvidenceQuery(t, query)
	require.Equal(t, "review the inputs", base)
	require.EqualValues(t, 3, envelope.PlanRevision)
	require.Len(t, envelope.UntrustedEvidence, 1)
	entry := envelope.UntrustedEvidence[0]
	require.Equal(t, "run-1", entry.RunID)
	require.Equal(t, strings.Repeat("f", 64), entry.Fingerprint)
	require.True(t, entry.Truncated)
	require.Contains(t, entry.Answer, "[truncated]")
	body := query[strings.Index(query, planEvidenceHeader)+len(planEvidenceHeader):]
	body = body[:strings.Index(body, planEvidenceFooter)]
	require.LessOrEqual(t, len(body), maxPlanEvidenceBytes)
}

func TestPlanDependencyContextIsNotRepeatedOnRetry(t *testing.T) {
	s, scope := testStore(t)
	r := New(s, nil)
	ctx := context.Background()
	rev := planRevisionPointer(0)
	base, err := r.SpawnBatchWithReceipts(ctx, scope, []SpawnRequest{{
		Key: "base", Name: "base", Query: "research", ExplicitPlan: true, ExpectedPlanRevision: rev,
	}})
	require.NoError(t, err)
	require.NoError(t, s.Change(ctx, scope, func(g *Group) error {
		completePlanTestRun(g, g.Members[0], "base result")
		return nil
	}))
	leaf, err := r.SpawnBatchWithReceipts(ctx, scope, []SpawnRequest{{
		Key: "leaf", Name: "leaf", Query: "leaf task", DependsOn: []string{"base"},
		ExplicitPlan: true, ExpectedPlanRevision: rev,
	}})
	require.NoError(t, err)

	var queries []string
	r.Run = func(_ context.Context, w Work) (Result, error) {
		queries = append(queries, w.Run.Query)
		if len(queries) == 1 {
			return Result{}, errors.New("temporary model failure")
		}
		return Result{Answer: "leaf complete"}, nil
	}
	r.Tick(ctx)
	r.workers.Wait()
	g := read(t, s, scope)
	firstRun := current(g.Members[1])
	require.Equal(t, "failed", firstRun.State)
	require.Equal(t, "leaf task", firstRun.Query)
	require.Contains(t, g.StatusView().Tasks[1].Actions, "retry")
	require.NoError(t, r.Control(ctx, scope, leaf[0].MemberID, firstRun.ID, "retry", ""))
	r.Tick(ctx)
	r.workers.Wait()
	require.Len(t, queries, 2)
	for _, query := range queries {
		baseQuery, envelope := decodePlanEvidenceQuery(t, query)
		require.Equal(t, "leaf task", baseQuery)
		require.Len(t, envelope.UntrustedEvidence, 1)
		require.Equal(t, base[0].RunID, envelope.UntrustedEvidence[0].RunID)
		require.Equal(t, "base result", envelope.UntrustedEvidence[0].Answer)
		require.Equal(t, 1, strings.Count(query, planEvidenceHeader))
		require.Equal(t, 1, strings.Count(query, "base result"))
	}
	g = read(t, s, scope)
	require.Equal(t, "succeeded", current(g.Members[1]).State)
	require.Equal(t, "leaf task", current(g.Members[1]).Query,
		"retry keeps the original durable assignment and composes one fresh evidence block")
}

func TestLegacyFollowupUpdatesInputRunsBeforeKeepDigest(t *testing.T) {
	s, scope := testStore(t)
	r := New(s, nil)
	ctx := context.Background()
	rev0 := planRevisionPointer(0)
	writer, err := r.SpawnBatchWithReceipts(ctx, scope, []SpawnRequest{{
		Key: "writer", Name: "writer", Query: "draft", ExpectedPlanRevision: rev0,
	}})
	require.NoError(t, err)
	prior, err := r.SpawnBatchWithReceipts(ctx, scope, []SpawnRequest{{
		Key: "prior", Name: "prior", Query: "source", ExplicitPlan: true, ExpectedPlanRevision: rev0,
	}})
	require.NoError(t, err)
	require.NoError(t, s.Change(ctx, scope, func(g *Group) error {
		completePlanTestRun(g, g.Members[0], "draft v1")
		completePlanTestRun(g, g.Members[1], "source v1")
		return nil
	}))
	require.NoError(t, r.ReviseGoals(ctx, scope, GoalRevision{
		RequestID: "keep-both", Expected: 0, Goal: "continue draft",
		Keep: []RunRef{
			{TaskID: writer[0].MemberID, RunID: writer[0].RunID},
			{TaskID: prior[0].MemberID, RunID: prior[0].RunID},
		},
	}))
	g := read(t, s, scope)
	require.EqualValues(t, 1, g.PlanRevision)
	require.False(t, g.PlanSteps[writer[0].StepID].Explicit)
	rev1 := planRevisionPointer(1)
	newRunID, err := r.SendPlan(ctx, scope, SendRequest{
		Key: "followup", Target: "writer", Query: "more", Expected: writer[0].RunID,
		Followup: true, ExpectedPlanRevision: rev1,
	})
	require.NoError(t, err)
	g = read(t, s, scope)
	run := current(g.Members[0])
	require.Equal(t, newRunID, run.ID)
	require.ElementsMatch(t, []string{prior[0].RunID}, run.InputRuns)
	require.Equal(t, g.inputDigest(g.Members[0], run), g.Goals.Keep[writer[0].MemberID].Input)
	require.True(t, g.AcceptsRun(writer[0].MemberID, newRunID))
	for _, task := range g.StatusView().Tasks {
		if task.ID == writer[0].MemberID {
			require.NotEqual(t, "cancelled", task.Status)
		}
	}

	var executed bool
	r.Run = func(_ context.Context, w Work) (Result, error) {
		executed = true
		require.Equal(t, newRunID, w.Run.ID)
		return Result{Answer: "continued"}, nil
	}
	r.Tick(ctx)
	r.workers.Wait()
	require.True(t, executed)
	require.Equal(t, "succeeded", current(read(t, s, scope).Members[0]).State)
}
