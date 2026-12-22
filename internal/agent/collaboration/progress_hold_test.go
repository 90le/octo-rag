package collaboration

import (
	"context"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

func TestProgressHoldAllBranchesNeedReview(t *testing.T) {
	s, scope := testStore(t)
	r := New(s, func(context.Context, Work) (Result, error) { return Result{}, types.ErrAgentNoProgress })
	ctx := t.Context()
	b, err := r.AcquireParent(ctx, scope)
	require.NoError(t, err)
	_, err = r.Spawn(b.Context(ctx), scope, "one", "loop", "", "", "question")
	require.NoError(t, err)
	r.Tick(ctx)
	r.workers.Wait()
	_, err = b.Poll(ctx)
	require.NoError(t, err)
	done, err := r.Finish(b.Context(ctx), scope, b.Seen)
	require.False(t, done)
	require.ErrorIs(t, err, types.ErrAgentNoProgress)
	checkpoint := read(t, NewStore(s.db), scope).ExecutionPoint()
	require.Equal(t, "needs_attention", checkpoint.Phase)
	require.Len(t, checkpoint.Uncertain, 1)
}

func TestProgressHoldAcceptsReviewedParentEvidence(t *testing.T) {
	s, scope := testStore(t)
	r := New(s, func(context.Context, Work) (Result, error) { return Result{}, types.ErrAgentNoProgress })
	ctx := t.Context()
	b, err := r.AcquireParent(ctx, scope)
	require.NoError(t, err)
	_, err = r.Spawn(b.Context(ctx), scope, "one", "loop", "", "", "question")
	require.NoError(t, err)
	r.Tick(ctx)
	r.workers.Wait()
	_, err = b.Poll(ctx)
	require.NoError(t, err)
	_, err = b.BeforeReviewedFinish(ctx, true)
	require.NoError(t, err)
	view := read(t, s, scope).StatusView()
	require.Equal(t, "completed", view.Status)
	require.Equal(t, "needs_attention", view.Tasks[0].Status)
	require.Equal(t, "no_progress", view.Tasks[0].Error)
}

func TestProgressHoldPreservesIndependentWork(t *testing.T) {
	s, scope := testStore(t)
	ctx := t.Context()
	r := New(s, func(_ context.Context, w Work) (Result, error) {
		if w.Member.Name == "loop" {
			return Result{Answer: "not completed"}, types.ErrAgentNoProgress
		}
		return Result{Answer: "verified"}, nil
	})
	b, err := r.AcquireParent(ctx, scope)
	require.NoError(t, err)
	_, err = r.SpawnBatch(b.Context(ctx), scope, []SpawnRequest{{Key: "one", Name: "loop", Query: "loop"}, {Key: "two", Name: "safe", Query: "safe"}})
	require.NoError(t, err)
	held, err := b.HoldForProgress(ctx)
	require.NoError(t, err)
	require.False(t, held)
	r.Tick(ctx)
	r.workers.Wait()
	g := read(t, s, scope)
	view := g.StatusView()
	require.Equal(t, "active", g.Status)
	require.Equal(t, "needs_attention", view.Tasks[0].Status)
	require.Equal(t, "no_progress", view.Tasks[0].Error)
	require.NotContains(t, view.Tasks[0].Actions, "retry")
	require.Equal(t, "succeeded", view.Tasks[1].Status)
	held, err = b.HoldForProgress(ctx)
	require.NoError(t, err)
	require.False(t, held, "do not skip results awaiting parent review")
	_, err = b.Poll(ctx)
	require.NoError(t, err)
	held, err = b.HoldForProgress(ctx)
	require.NoError(t, err)
	require.True(t, held)
	reopened := read(t, NewStore(s.db), scope)
	require.Equal(t, "no_progress", reopened.StopReason)
	require.Equal(t, "succeeded", reopened.StatusView().Tasks[1].Status)
	require.Len(t, reopened.Events, 2)
}
