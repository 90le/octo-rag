package octo

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	oi "github.com/Tencent/WeKnora/internal/octointegration"
	"github.com/stretchr/testify/require"
)

func TestRelayHealthCrossInstance(t *testing.T) {
	ctx := t.Context()
	file := filepath.Join(t.TempDir(), "claims.db")
	a := relayHealth{openNativeClaims(t, file), oi.RelayTarget{TenantID: 1, ID: "one", AccountID: "conn", ConnectionRevision: "v1", Enabled: true, Revision: 2}, "a"}
	sql, err := os.ReadFile("../../../migrations/sqlite/000087_octo_relay_runtime.up.sql")
	require.NoError(t, err)
	require.NoError(t, a.claims.db.Exec(string(sql)).Error)
	require.NoError(t, a.claims.db.Exec("ALTER TABLE octo_relay_claims ADD COLUMN confirmed_at BIGINT NOT NULL DEFAULT 0").Error)
	b := relayHealth{openNativeClaims(t, file), a.target, "b"}
	now := time.Now()
	check := func(h relayHealth, at time.Time, want bool) {
		ok, err := h.available(ctx, at, true)
		require.NoError(t, err)
		require.Equal(t, want, ok)
	}
	failure := &apiStatusError{Status: 503}
	for _, err := range []error{context.Canceled, context.DeadlineExceeded, oi.ErrRelayDenied, oi.ErrRelayRevoked, errors.Join(ErrRelayWriteUnknown, failure), &apiStatusError{Status: 403}, &apiStatusError{Status: 504}, errors.New("unknown")} {
		require.NoError(t, a.record(ctx, now, err))
	}
	require.NoError(t, a.record(ctx, now, failure))
	require.NoError(t, b.record(ctx, now, errRelayConnection))
	check(a, now, true)
	require.NoError(t, a.record(ctx, now, failure))
	check(b, now.Add(relayCooldown-time.Nanosecond), false)
	for _, mutate := range []func(*oi.RelayTarget){
		func(t *oi.RelayTarget) { t.TenantID++ }, func(t *oi.RelayTarget) { t.ID = "two" }, func(t *oi.RelayTarget) { t.AccountID = "another" },
		func(t *oi.RelayTarget) { t.ConnectionRevision = "v2" }, func(t *oi.RelayTarget) { t.Revision++ },
	} {
		other := b
		mutate(&other.target)
		check(other, now, true)
	}
	now = now.Add(relayCooldown)
	results := make(chan bool, 2)
	for _, h := range []relayHealth{a, b} {
		go func() {
			ok, e := h.available(ctx, now, true)
			if e != nil {
				t.Error(e)
			}
			results <- ok
		}()
	}
	require.NotEqual(t, <-results, <-results)
	winner, loser := a, b
	if ok, err := a.available(ctx, now, true); err != nil {
		t.Fatal(err)
	} else if !ok {
		winner, loser = b, a
	}
	require.NoError(t, loser.record(ctx, now, nil))
	check(loser, now, false)
	require.NoError(t, winner.record(ctx, now, failure))
	check(winner, now, false)
	now = now.Add(relayCooldown)
	check(loser, now, true)
	require.NoError(t, loser.record(ctx, now, nil))
	check(winner, now, true)
}

func TestRelayHealthChannelCooldown(t *testing.T) {
	f := newRelayFlow(t)
	f.activate(t, "Example", "expert_bot")
	var target oi.RelayTarget
	require.NoError(t, f.a.db.Take(&target).Error)
	h := relayHealth{relayClaims{f.a.db}, target, "old"}
	for range 3 {
		require.NoError(t, h.record(t.Context(), time.Now(), errRelayConnection))
	}
	in := f.question(t, "43", "alice", "Example 如何配置")
	var notice string
	in.Reply = func(_ context.Context, s string) error { notice = s; return nil }
	handled, err := f.run(t, in)
	require.NoError(t, err)
	require.True(t, handled)
	require.Contains(t, notice, "稍后再试")
	require.Zero(t, f.creates.Load())
	require.Zero(t, f.asks.Load())
	require.NoError(t, h.query(t.Context()).Update("child", "1").Error)
	handled, err = f.run(t, f.question(t, "42", "alice", "Example 如何配置"))
	require.NoError(t, err)
	require.True(t, handled)
	require.EqualValues(t, 1, f.asks.Load())
	var count int64
	require.NoError(t, h.query(t.Context()).Count(&count).Error)
	require.Zero(t, count)
}

func TestRelayHealthPausedBeforeTrial(t *testing.T) {
	f := newRelayFlow(t)
	path := f.activate(t, "Example", "expert_bot")
	var target oi.RelayTarget
	require.NoError(t, f.a.db.Take(&target).Error)
	h := relayHealth{relayClaims{f.a.db}, target, "old"}
	for range 3 {
		require.NoError(t, h.record(t.Context(), time.Now().Add(-2*relayCooldown), errRelayConnection))
	}
	in := f.question(t, "42", "alice", "Example 如何配置")
	f.adminRequest(t, "POST", path+"/pause", map[string]any{"revision": 3})
	_, _ = f.run(t, in)
	require.Zero(t, f.creates.Load())
	require.Zero(t, f.asks.Load())
	var row relayClaim
	require.NoError(t, h.query(t.Context()).Take(&row).Error)
	require.Empty(t, row.Receipt)
}
