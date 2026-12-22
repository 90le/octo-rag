package collaboration

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/Tencent/WeKnora/internal/types"
)

func TestOwnerUsageSurvivesSettlementAndRestart(t *testing.T) {
	for _, channel := range []bool{true, false} {
		name := "web"
		if channel {
			name = "im"
		}
		t.Run(name, func(t *testing.T) {
			s, scope := testStore(t)
			r := New(s, nil)
			ctx := t.Context()
			acquire, configure := r.AcquireParent, r.Configure
			if channel {
				scope.UserID, scope.ID = "local", "team"
				acquire, configure = r.AcquireLocalParent, r.ConfigureLocal
			}
			p, err := acquire(ctx, scope)
			require.NoError(t, err)
			require.NoError(t, configure(ctx, scope, p.ParentOwner, &types.CollaborationConfig{ModelCallLimit: 4, TokenLimit: 100}))
			b := p.WebModelBudget()
			if channel {
				b = p.ChannelModelBudget()
			}
			reserve := func(summary, retry bool) int {
				id, err := b.ReserveAttempt(ctx, "private-model", true, 25, types.ModelRate{}, summary, retry)
				require.NoError(t, err)
				return id
			}
			first, second, third, fourth := reserve(false, false), reserve(true, false), reserve(true, true), reserve(false, true)
			_, err = b.ReserveBound(ctx, "excess", true, 1)
			require.ErrorIs(t, err, ErrModelBudget)
			u := &types.TokenUsage{PromptTokens: 15, CompletionTokens: 5}
			u.SetPromptCacheUsage(10, 2, 5, true)
			b.Settle(third, u)
			b.Settle(third, nil)
			b.Settle(second, nil)
			b.Settle(first, &types.TokenUsage{PromptTokens: 5, CompletionTokens: 2, CachedTokens: 4})
			reopened := NewStore(s.db)
			g := read(t, reopened, scope)
			require.Nil(t, g.StatusView().ModelUsage)
			v := g.OwnerUsage()
			require.EqualValues(t, 4, v.Total.Calls)
			require.EqualValues(t, 1, v.Total.Pending)
			require.EqualValues(t, 1, v.Summary.Unknown)
			require.EqualValues(t, 20, v.Summary.TotalTokens)
			require.EqualValues(t, 27, v.Total.TotalTokens)
			require.EqualValues(t, 14, v.Total.CacheReadTokens)
			require.EqualValues(t, 2, v.Total.CacheReported)
			require.EqualValues(t, 2, v.Retry.Calls)
			require.EqualValues(t, 20, v.Retry.TotalTokens)
			require.Equal(t, v.Total.TotalTokens, v.Business.TotalTokens+v.Summary.TotalTokens)
			b.Settle(fourth, &types.TokenUsage{TotalTokens: 6, CacheStatus: types.PromptCacheStatusUnsupported})
			v = read(t, reopened, scope).OwnerUsage()
			require.EqualValues(t, 33, v.Total.TotalTokens)
			require.EqualValues(t, 1, v.Business.Unsplit)
			require.EqualValues(t, 1, v.Business.CacheUnsupported)
			require.Zero(t, v.Total.Pending)
			raw, err := json.Marshal(v)
			require.NoError(t, err)
			for _, secret := range []string{"private-model", "ticket", "rate", "currency", "owner", "reserved"} {
				require.NotContains(t, string(raw), secret)
			}
		})
	}
}

func TestLegacyOwnerUsageDoesNotCountReservesAsUsage(t *testing.T) {
	g := &Group{ModelSettled: ModelTotals{Calls: 3, Tokens: 800, Unknown: 1}}
	old := g.OwnerUsage()
	require.EqualValues(t, 3, old.Legacy.Unknown)
	require.Zero(t, old.Total.TotalTokens)
	g.foldAttempt(&ModelAttempt{Purpose: "summary", Finished: true, Usage: &Usage{TotalTokens: 10}})
	next := g.OwnerUsage()
	require.EqualValues(t, 10, next.Total.TotalTokens)
	require.EqualValues(t, 3, next.Total.Unknown)
	require.EqualValues(t, 4, next.Total.Calls)
}
