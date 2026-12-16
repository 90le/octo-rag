package collaboration

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestGoalDeliveryReviewCountsOriginalsAndReconcilesOneFailure(t *testing.T) {
	r, scope, refs := goalFixture(t, "research", "review", "brief")
	s := r.Store
	ctx := t.Context()
	a, b := strings.Repeat("a", 64), strings.Repeat("b", 64)
	require.NoError(t, s.Change(ctx, scope, func(g *Group) error {
		goalResult(g, g.Members[0], a, b)
		goalResult(g, g.Members[1])
		goalResult(g, g.Members[2])
		return nil
	}))
	done, err := r.Finish(ctx, scope, 3)
	require.NoError(t, err)
	require.True(t, done)
	review := read(t, s, scope).ReviewGoals(nil)
	require.False(t, review.Complete)
	require.Len(t, review.Items, 3)
	require.Len(t, review.Items[0].Requirements, 2)
	require.Equal(t, "missing", review.Items[0].Requirements[1].State)
	first, second := review.Items[0].Requirements[0], review.Items[0].Requirements[1]
	require.Equal(t, refs[0].RunID, first.RunID)
	wrong := second
	wrong.Digest = a
	require.ErrorIs(t, s.ClaimDelivery(ctx, scope, 0, wrong), ErrScope)
	wrong = first
	wrong.Ordinal = -1
	require.ErrorIs(t, s.ClaimDelivery(ctx, scope, 0, wrong), ErrScope)
	require.NoError(t, s.ClaimDelivery(ctx, scope, 0, first))
	require.NoError(t, s.ClaimDelivery(ctx, scope, 0, second))
	first.State = "sent"
	second.State = "failed"
	require.NoError(t, s.CommitDelivery(ctx, scope, 0, first, false))
	require.NoError(t, s.CommitDelivery(ctx, scope, 0, second, false))
	s = NewStore(s.db)
	review = read(t, s, scope).ReviewGoals(nil)
	require.False(t, review.Complete)
	require.Equal(t, "sent", review.Items[0].Requirements[0].State)
	require.Equal(t, "failed", review.Items[0].Requirements[1].State)
	require.ErrorIs(t, s.ClaimDelivery(ctx, scope, 0, first), ErrConflict)
	require.ErrorIs(t, s.ClaimDelivery(ctx, scope, 0, second), ErrConflict)
	second.State = "sent"
	require.ErrorIs(t, s.CommitDelivery(ctx, scope, 0, second, false), ErrConflict)
	wrong = second
	wrong.Digest = a
	require.ErrorIs(t, s.CommitDelivery(ctx, scope, 0, wrong, true), ErrConflict)
	require.NoError(t, s.CommitDelivery(ctx, scope, 0, second, true))
	require.NoError(t, s.CommitDelivery(ctx, scope, 0, second, true))
	g := read(t, s, scope)
	require.True(t, g.ReviewGoals(nil).Complete)
	require.False(t, g.ReviewGoals([]GoalReceipt{first, second, second}).Complete)
	require.False(t, g.ReviewGoals([]GoalReceipt{first, wrong}).Complete)
	require.Len(t, g.Events, 3)
	require.Len(t, g.DeliveryReceipts(), 2)
}

func TestGoalDeliveryUnknownFencesConcurrentSenders(t *testing.T) {
	r, scope, _ := goalFixture(t, "brief")
	s := r.Store
	ctx := t.Context()
	require.NoError(t, s.Change(ctx, scope, func(g *Group) error { goalResult(g, g.Members[0]); return nil }))
	done, err := r.Finish(ctx, scope, 1)
	require.NoError(t, err)
	require.True(t, done)
	file := GoalReceipt{Ordinal: 0, Digest: strings.Repeat("a", 64)}
	start := make(chan struct{})
	claims := make(chan error, 2)
	for range 2 {
		go func() { <-start; claims <- NewStore(s.db).ClaimDelivery(ctx, scope, 0, file) }()
	}
	close(start)
	won := 0
	for range 2 {
		if err := <-claims; err == nil {
			won++
		} else {
			require.ErrorIs(t, err, ErrConflict)
		}
	}
	require.Equal(t, 1, won)
	g := read(t, s, scope)
	require.False(t, g.ReviewGoals(nil).Complete)
	file.State = "sent"
	require.ErrorIs(t, s.CommitDelivery(ctx, scope, 0, file, true), ErrConflict)
	require.NoError(t, s.CommitDelivery(ctx, scope, 0, file, false))
	require.True(t, read(t, s, scope).ReviewGoals(nil).Complete)
}

func TestGoalDeliveryRejectsStoppedAndWithdrawnFiles(t *testing.T) {
	r, scope, _ := goalFixture(t, "brief")
	ctx := t.Context()
	s := r.Store
	file := GoalReceipt{Ordinal: 0, Digest: strings.Repeat("a", 64)}
	cmd := GoalRevision{RequestID: "only-root", Goal: "answer text", NoFiles: true}
	require.NoError(t, r.ReviseGoals(ctx, scope, cmd))
	g := read(t, s, scope)
	done, err := r.Finish(ctx, scope, g.NextSequence)
	require.NoError(t, err)
	require.True(t, done)
	require.ErrorIs(t, s.ClaimDelivery(ctx, scope, 0, file), ErrConflict)
	require.ErrorIs(t, s.ClaimDelivery(ctx, scope, 1, file), ErrScope)
	require.ErrorIs(t, r.ReviseGoals(ctx, scope, GoalRevision{RequestID: "later", Goal: "reopen", Expected: 1}), ErrClosed)

	r, scope, _ = goalFixture(t, "brief")
	require.NoError(t, r.Cancel(ctx, scope))
	require.ErrorIs(t, r.Store.ClaimDelivery(ctx, scope, 0, file), ErrConflict)
	require.ErrorIs(t, r.ReviseGoals(ctx, scope, cmd), ErrClosed)
}
