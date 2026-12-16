package collaboration

import (
	"sync"
	"sync/atomic"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

func TestModelBudgetSharedAdmissionAndSettlement(t *testing.T) {
	b := NewModelBudget(4)
	var wg sync.WaitGroup
	var admitted atomic.Int32
	for range 32 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if id, err := b.Reserve("worker", false); err == nil {
				admitted.Add(1)
				b.Settle(id, &types.TokenUsage{PromptTokens: 3, CompletionTokens: 2})
				b.Settle(id, nil)
			}
		}()
	}
	wg.Wait()
	require.Equal(t, int32(3), admitted.Load())
	id, err := b.Reserve("entry", true)
	require.NoError(t, err)
	b.Settle(id, nil)
	_, err = b.Reserve("entry", true)
	require.ErrorIs(t, err, ErrModelBudget)
	for _, a := range b.calls[:3] {
		require.True(t, a.Finished)
		require.Equal(t, 5, a.Usage.TotalTokens)
	}
	require.Nil(t, b.calls[3].Usage)
}

func TestModelBudgetRecoveredParentCannotResetOrRefund(t *testing.T) {
	s, scope := testStore(t)
	ctx := t.Context()
	r := New(s, nil)
	p, err := r.AcquireParent(ctx, scope)
	require.NoError(t, err)
	require.NoError(t, s.Change(ctx, scope, func(g *Group) error { g.FixedTeam = &FixedTeamState{}; return nil }))
	b := p.FixedModelBudget(3)
	id, err := b.ReserveContext(ctx, "first", false)
	require.NoError(t, err)
	b.Settle(id, &types.TokenUsage{PromptTokens: 4})
	b.Settle(id, nil)
	_, err = b.ReserveContext(ctx, "second", false)
	require.NoError(t, err)
	recovered := &Binding{ParentOwner: p.ParentOwner, Runtime: New(NewStore(s.db), nil), Scope: scope}
	next := recovered.FixedModelBudget(30)
	_, err = next.ReserveContext(ctx, "second", false)
	require.ErrorIs(t, err, ErrModelBudget)
	_, err = next.ReserveContext(ctx, "entry", true)
	require.NoError(t, err)
	_, err = b.ReserveContext(ctx, "entry", true)
	require.ErrorIs(t, err, ErrModelBudget)
	state := read(t, s, scope).FixedTeam
	require.Len(t, state.Attempts, 3)
	require.Equal(t, 4, state.Attempts[0].Usage.PromptTokens)
	require.False(t, state.Attempts[1].Finished)
}
