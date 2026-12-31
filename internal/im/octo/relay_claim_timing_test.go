package octo

import (
	"testing"
	"time"

	oi "github.com/Tencent/WeKnora/internal/octointegration"
	"github.com/stretchr/testify/require"
)

func TestRelayClaimConfirmedAtIsWrittenOnlyOnce(t *testing.T) {
	t.Parallel()
	flow := newRelayFlow(t)
	path := flow.activate(t, "Example", "expert_bot")
	ctx := t.Context()
	target, err := oi.NewStore(flow.a.db).Relay(nil).Target(ctx, 1, path[len("/targets/"):])
	require.NoError(t, err)
	claims := relayClaims{flow.a.db}
	id, seq, fresh, err := claims.Claim(ctx, target, "question", "timing-key", "child")
	require.NoError(t, err)
	require.True(t, fresh)
	require.Empty(t, id)
	require.Zero(t, seq)
	require.NoError(t, claims.Confirm(ctx, target, "question", "timing-key", "child", "12345", 1))

	var row relayClaim
	require.NoError(t, flow.a.db.Where("tenant_id=? AND kind='question' AND request_key=?",
		1, relayKey("timing-key")).Take(&row).Error)
	first := row.ConfirmedAt
	require.NotZero(t, first)
	gotAt, err := claims.ConfirmationTime(ctx, target, "12345")
	require.NoError(t, err)
	require.Equal(t, time.Unix(first, 0), gotAt)

	// A duplicate/retry cannot overwrite the first trusted confirmation time.
	require.NoError(t, flow.a.db.Model(&relayClaim{}).
		Where("tenant_id=? AND kind='question' AND request_key=?", 1, relayKey("timing-key")).
		UpdateColumn("confirmed_at", 42).Error)
	require.ErrorIs(t, claims.Confirm(ctx, target, "question", "timing-key", "child", "12345", 1), ErrRelayWriteUnknown)
	require.NoError(t, flow.a.db.Where("tenant_id=? AND kind='question' AND request_key=?",
		1, relayKey("timing-key")).Take(&row).Error)
	require.EqualValues(t, 42, row.ConfirmedAt)
}
