package collaboration

import (
	"context"
	"encoding/json"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

type wrappedTeamLimit string

func (e wrappedTeamLimit) Error() string      { return "private diagnostic" }
func (e wrappedTeamLimit) Unwrap() error      { return ErrModelBudget }
func (e wrappedTeamLimit) ReasonCode() string { return string(e) }

func TestTeamIssueAdmissionCodes(t *testing.T) {
	for _, code := range []string{"model_token_bound", "model_token_budget", "model_cost_bound", "model_cost_budget"} {
		err := fmt.Errorf("wrapped: %w", wrappedTeamLimit(code))
		require.ErrorIs(t, err, ErrModelBudget)
		require.Equal(t, code, issueCode(err))
		require.Equal(t, code, publicRunError(&Run{State: "failed", Failure: issueCode(err), Result: Result{Error: ErrModelBudget.Error()}}))
	}
	require.Equal(t, "budget_exhausted", issueCode(wrappedTeamLimit("private diagnostic")))
}

func TestPolicyIssueSourceIsBoundedToResolverOrigins(t *testing.T) {
	for _, tc := range []struct {
		raw, code, want string
	}{
		{types.PolicySourceDeployment, "budget_exhausted", types.PolicySourceDeployment},
		{types.PolicySourceAgent + "+" + types.PolicySourceTurn, "model_token_budget", types.PolicySourceAgent + "+" + types.PolicySourceTurn},
		{types.PolicySourceLegacyAuto, "deadline", types.PolicySourceLegacyAuto},
		// Team seat/capacity exhaustion is not a deadline and must never
		// inherit the timeout policy provenance.
		{types.PolicySourceLegacyAuto, "task_budget", ""},
		{"user:secret", "budget_exhausted", ""},
		{types.PolicySourceAgent + "+private", "model_cost_bound", ""},
		{types.PolicySourceAgent + "+" + types.PolicySourceAgent, "model_token_bound", ""},
		{types.PolicySourceChannel + "+" + types.PolicySourceAgent + "+" + types.PolicySourceTurn + "+" + types.PolicySourceDeployment + "+" + types.PolicySourceSystemDefault, "budget_exhausted", ""},
		{" ", "deadline", ""},
	} {
		g := &Group{
			PlanRevision: 3,
			ExecutionPolicy: &ExecutionPolicy{Sources: map[string]string{
				types.CollaborationFieldModelCallLimit: tc.raw,
				types.CollaborationFieldTokenLimit:     tc.raw,
				types.CollaborationFieldCostLimit:      tc.raw,
				types.CollaborationFieldTimeoutSeconds: tc.raw,
			}},
		}
		g.noteIssue(tc.code, "member", "")
		require.NotNil(t, g.FirstIssue)
		require.Equal(t, tc.want, g.FirstIssue.PolicySource)
		if tc.want == "" {
			body, err := json.Marshal(g.StatusView())
			require.NoError(t, err)
			require.NotContains(t, string(body), "policy_source")
			require.NotContains(t, string(body), "secret")
		}
	}
}

func TestTeamIssuePartialRetryAndSplitStatus(t *testing.T) {
	s, scope := testStore(t)
	ctx := t.Context()
	var calls, failedAttempts atomic.Int32
	r := New(s, func(_ context.Context, w Work) (Result, error) {
		calls.Add(1)
		if w.Member.Name == "industry" && failedAttempts.Add(1) == 1 {
			return Result{}, fmt.Errorf("private diagnostic: %w", context.DeadlineExceeded)
		}
		return Result{Answer: "trusted result"}, nil
	})
	ids, err := r.SpawnBatch(ctx, scope, []SpawnRequest{
		{Key: "1", Name: "product", Query: "products"},
		{Key: "2", Name: "industry", Query: "industries"},
		{Key: "3", Name: "review", Query: "sources"},
	})
	require.NoError(t, err)
	r.Tick(ctx)
	r.workers.Wait()
	g := read(t, s, scope)
	v := g.StatusView()
	require.NotNil(t, v.FirstIssue)
	require.Equal(t, "timed_out", v.FirstIssue.Code)
	require.Equal(t, "member", v.FirstIssue.Step)
	require.Equal(t, "system", v.FirstIssue.Actor)
	require.False(t, v.FirstIssue.At.IsZero())
	require.Equal(t, v.Tasks[1].RunID, v.FirstIssue.RunID)
	require.Equal(t, "succeeded", v.Tasks[0].Status)
	require.Equal(t, "succeeded", v.Tasks[2].Status)
	require.Equal(t, "timed_out", v.Tasks[1].Error)
	require.NotContains(t, v.Tasks[0].Actions, "retry")
	hot, _, err := s.ReadWebStatus(ctx, scope)
	require.NoError(t, err)
	require.Equal(t, v.FirstIssue, hot.FirstIssue)
	body, err := json.Marshal(hot)
	require.NoError(t, err)
	require.NotContains(t, string(body), "private diagnostic")
	require.Equal(t, int32(3), calls.Load())
	require.Contains(t, v.Tasks[1].Actions, "retry")
	require.NoError(t, r.Control(ctx, scope, ids[1], v.Tasks[1].RunID, "retry", ""))
	require.ErrorIs(t, r.Control(ctx, scope, ids[1], v.Tasks[1].RunID, "retry", ""), ErrConflict)
	r.Tick(ctx)
	r.workers.Wait()
	g = read(t, s, scope)
	require.Equal(t, int32(4), calls.Load())
	require.Equal(t, int32(2), failedAttempts.Load())
	require.Equal(t, v.Tasks[0].RunID, g.StatusView().Tasks[0].RunID)
	require.Equal(t, v.Tasks[2].RunID, g.StatusView().Tasks[2].RunID)
	require.Equal(t, "succeeded", g.StatusView().Tasks[1].Status)
	require.NoError(t, r.CancelAtRevision(ctx, scope, g.Revision))
	after, _, err := s.ReadWebStatus(ctx, scope)
	require.NoError(t, err)
	require.Equal(t, v.FirstIssue, after.FirstIssue)
	require.Equal(t, "user_stop", after.StopReason)
	require.Equal(t, "succeeded", after.Tasks[2].Status)
	require.ErrorIs(t, r.Control(ctx, scope, ids[1], v.Tasks[1].RunID, "retry", ""), ErrClosed)
}

func TestTeamIssueCausalCancellation(t *testing.T) {
	for _, tc := range []struct {
		code, actor string
		cause       error
	}{
		{"access_changed", "system", ErrScope},
		{"deadline", "system", context.DeadlineExceeded},
		{"interrupted", "system", context.Canceled},
		{"user_stop", "user", nil},
		{"admin_stop", "admin", ErrChannelAdminStop},
	} {
		t.Run(tc.code, func(t *testing.T) {
			s, scope := testStore(t)
			ctx := t.Context()
			r := New(s, nil)
			_, err := r.Spawn(ctx, scope, "key", "worker", "", "", "question")
			require.NoError(t, err)
			require.NoError(t, r.CancelChannel(ctx, scope, tc.cause))
			require.NoError(t, r.Cancel(ctx, scope))
			g := read(t, s, scope)
			require.Equal(t, tc.code, g.StopReason)
			require.NotNil(t, g.FirstIssue)
			require.Equal(t, tc.actor, g.FirstIssue.Actor)
			require.Equal(t, tc.code, g.FirstIssue.Code)
			require.Equal(t, "cancelled", g.StatusView().Tasks[0].Status)
		})
	}
}

func TestGenericCleanupIsNotAnOperatorStop(t *testing.T) {
	s, scope := testStore(t)
	r := New(s, nil)
	require.NoError(t, r.CancelMessage(t.Context(), scope, scope.ID))
	g := read(t, s, scope)
	require.Equal(t, "interrupted", g.StopReason)
	require.NotNil(t, g.FirstIssue)
	require.Equal(t, "system", g.FirstIssue.Actor)
}

func TestTeamIssueLostLeaseRejectsLateResults(t *testing.T) {
	s, scope := testStore(t)
	ctx := t.Context()
	r := New(s, nil)
	_, err := r.Spawn(ctx, scope, "key", "worker", "", "", "question")
	require.NoError(t, err)
	var work Work
	require.NoError(t, s.Change(ctx, scope, func(g *Group) error {
		m := g.Members[0]
		v := current(m)
		v.State, v.Owner, v.Lease = "running", "stale-owner", time.Now().Add(-time.Minute)
		work = Work{Scope: scope, Member: *m, Run: *v}
		return nil
	}))
	r.Tick(ctx)
	require.ErrorIs(t, r.commitResult(ctx, work, Result{Answer: "late"}, nil), ErrConflict)
	view := read(t, s, scope).StatusView()
	require.NotNil(t, view.FirstIssue)
	require.Equal(t, "lease_lost", view.FirstIssue.Code)
	require.Equal(t, "needs_attention", view.Tasks[0].Status)
	require.NotContains(t, view.Tasks[0].Actions, "retry")
}
