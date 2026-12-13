package hitl

import (
	"context"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

func TestMemoryStoreKeepsHistoricalTimestampsAndInsertionOrderForTies(t *testing.T) {
	ctx, store := context.Background(), NewMemoryStore()
	at := time.Unix(1700000000, 0).UTC()
	for _, p := range []*types.AgentPrompt{
		{ID: "later", CreatedAt: at.Add(time.Second)},
		{ID: "z", CreatedAt: at},
		{ID: "a", CreatedAt: at},
	} {
		p.SessionID, p.Status = "session", types.AgentPromptDone
		require.NoError(t, store.Create(ctx, p))
	}
	rows, err := store.ListBySession(ctx, "session", types.AgentPromptHistoryStatuses)
	require.NoError(t, err)
	require.Len(t, rows, 3)
	require.Equal(t, []string{"z", "a", "later"}, []string{rows[0].ID, rows[1].ID, rows[2].ID})
	require.Equal(t, at, rows[0].CreatedAt)
	require.False(t, rows[0].UpdatedAt.IsZero())
	require.NoError(t, store.Create(ctx, &types.AgentPrompt{ID: "new"}))
	fresh, err := store.Get(ctx, "new")
	require.NoError(t, err)
	require.NotNil(t, fresh)
	require.False(t, fresh.CreatedAt.IsZero())
}
