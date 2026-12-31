package octo

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	oi "github.com/Tencent/WeKnora/internal/octointegration"
	"github.com/stretchr/testify/require"
)

func TestRelayHealthCrossInstance(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	file := filepath.Join(t.TempDir(), "claims.db")
	a := relayHealth{claims: openNativeClaims(t, file), target: oi.RelayTarget{TenantID: 1, ID: "one", AccountID: "conn", ConnectionRevision: "v1", Enabled: true, Revision: 2}, owner: "a"}
	sql, err := os.ReadFile("../../../migrations/sqlite/000087_octo_relay_runtime.up.sql")
	require.NoError(t, err)
	require.NoError(t, a.claims.db.Exec(string(sql)).Error)
	require.NoError(t, a.claims.db.Exec("ALTER TABLE octo_relay_claims ADD COLUMN confirmed_at BIGINT NOT NULL DEFAULT 0").Error)
	b := relayHealth{claims: openNativeClaims(t, file), target: a.target, owner: "b"}
	now := time.Now()
	check := func(h relayHealth, at time.Time, want bool) {
		ok, err := h.available(ctx, at, true)
		require.NoError(t, err)
		require.Equal(t, want, ok)
	}
	failure := &apiStatusError{Status: 503}
	for _, err := range []error{context.Canceled, oi.ErrRelayDenied, oi.ErrRelayRevoked, errors.Join(ErrRelayWriteUnknown, failure), &apiStatusError{Status: 401}, &apiStatusError{Status: 403}, errors.New("unknown")} {
		require.NoError(t, a.record(ctx, now, err))
	}
	require.True(t, relayCommunicationFailure(&apiStatusError{Status: 500}))
	require.True(t, relayCommunicationFailure(&apiStatusError{Status: 504}))
	require.True(t, relayCommunicationFailure(&apiStatusError{Status: 429}))
	require.True(t, relayCommunicationFailure(context.DeadlineExceeded))
	require.False(t, relayCommunicationFailure(&apiStatusError{Status: 401}))
	require.False(t, relayCommunicationFailure(&apiStatusError{Status: 403}))
	require.NoError(t, a.record(ctx, now, failure))
	require.NoError(t, b.record(ctx, now, errRelayConnection))
	check(a, now, true)
	require.NoError(t, a.record(ctx, now, failure))
	step1 := DefaultRelayCooldownSteps[0]
	step2 := DefaultRelayCooldownSteps[1]
	check(b, now.Add(step1-time.Nanosecond), false)
	for _, mutate := range []func(*oi.RelayTarget){
		func(t *oi.RelayTarget) { t.TenantID++ }, func(t *oi.RelayTarget) { t.ID = "two" }, func(t *oi.RelayTarget) { t.AccountID = "another" },
		func(t *oi.RelayTarget) { t.ConnectionRevision = "v2" }, func(t *oi.RelayTarget) { t.Revision++ },
	} {
		other := b
		mutate(&other.target)
		check(other, now, true)
	}
	now = now.Add(step1)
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
	check(loser, now.Add(step2-time.Nanosecond), false)
	now = now.Add(step2)
	check(loser, now, true)
	require.NoError(t, loser.record(ctx, now, nil))
	check(winner, now, true)
}

func TestRelayHealthChannelCooldown(t *testing.T) {
	t.Parallel()
	f := newRelayFlow(t)
	f.activate(t, "Example", "expert_bot")
	var target oi.RelayTarget
	require.NoError(t, f.a.db.Take(&target).Error)
	h := relayHealth{claims: relayClaims{f.a.db}, target: target, owner: "old"}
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
	t.Parallel()
	f := newRelayFlow(t)
	path := f.activate(t, "Example", "expert_bot")
	var target oi.RelayTarget
	require.NoError(t, f.a.db.Take(&target).Error)
	h := relayHealth{claims: relayClaims{f.a.db}, target: target, owner: "old"}
	for range 3 {
		require.NoError(t, h.record(t.Context(), time.Now().Add(-2*DefaultRelayCooldownSteps[0]), errRelayConnection))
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

func TestRelayHealthDedupAndHalfOpenRelease(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	file := filepath.Join(t.TempDir(), "claims.db")
	claims := openNativeClaims(t, file)
	sql, err := os.ReadFile("../../../migrations/sqlite/000087_octo_relay_runtime.up.sql")
	require.NoError(t, err)
	require.NoError(t, claims.db.Exec(string(sql)).Error)
	require.NoError(t, claims.db.Exec("ALTER TABLE octo_relay_claims ADD COLUMN confirmed_at BIGINT NOT NULL DEFAULT 0").Error)

	target := oi.RelayTarget{TenantID: 1, ID: "alpha-target", AccountID: "conn", ConnectionRevision: "v1", Enabled: true, Revision: 1}
	seen := &sync.Map{}
	h := relayHealth{claims: claims, target: target, owner: "turn-1", seen: seen}
	now := time.Now()
	failure := &apiStatusError{Status: 500}

	// Repeated failures within the same (owner, target) must only count once.
	for range 5 {
		require.NoError(t, h.record(ctx, now, failure))
	}
	var row relayClaim
	require.NoError(t, h.query(ctx).Take(&row).Error)
	require.Equal(t, uint32(1), row.Seq)

	// Trip with 2 additional distinct owners.
	require.NoError(t, (relayHealth{claims: claims, target: target, owner: "turn-2"}).record(ctx, now, failure))
	require.NoError(t, (relayHealth{claims: claims, target: target, owner: "turn-3"}).record(ctx, now, failure))

	// Acquire half-open trial lease as turn-4, then exit with non-comm error.
	trial := relayHealth{claims: claims, target: target, owner: "turn-4", seen: &sync.Map{}}
	afterCooldown := now.Add(DefaultRelayCooldownSteps[0])
	ok, err := trial.available(ctx, afterCooldown, true)
	require.NoError(t, err)
	require.True(t, ok)

	// Non-communication error MUST immediately release receipt lease.
	require.NoError(t, trial.record(ctx, afterCooldown, oi.ErrRelayDenied))
	require.NoError(t, trial.query(ctx).Take(&row).Error)
	require.Empty(t, row.Receipt)

	// Next request can immediately acquire the released half-open lease.
	next := relayHealth{claims: claims, target: target, owner: "turn-5", seen: &sync.Map{}}
	ok, err = next.available(ctx, afterCooldown, true)
	require.NoError(t, err)
	require.True(t, ok)
}

func TestRelayHealthSteppedBackoffAndRemainingCooldown(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	file := filepath.Join(t.TempDir(), "claims.db")
	claims := openNativeClaims(t, file)
	sql, err := os.ReadFile("../../../migrations/sqlite/000087_octo_relay_runtime.up.sql")
	require.NoError(t, err)
	require.NoError(t, claims.db.Exec(string(sql)).Error)
	require.NoError(t, claims.db.Exec("ALTER TABLE octo_relay_claims ADD COLUMN confirmed_at BIGINT NOT NULL DEFAULT 0").Error)

	target := oi.RelayTarget{TenantID: 1, ID: "stepped-target", AccountID: "conn", ConnectionRevision: "v1", Enabled: true, Revision: 1}
	failure := &apiStatusError{Status: 503}
	t0 := time.Unix(1_700_000_000, 0).UTC()

	// Healthy initial state: remainingCooldown returns false, 0, nil.
	probe := relayHealth{claims: claims, target: target}
	cooling, retryS, err := probe.remainingCooldown(ctx, t0)
	require.NoError(t, err)
	require.False(t, cooling)
	require.Zero(t, retryS)

	// Failures 1 & 2: seq=1,2 (healthy retries, not cooling).
	require.NoError(t, (relayHealth{claims: claims, target: target, owner: "o1"}).record(ctx, t0, failure))
	require.NoError(t, (relayHealth{claims: claims, target: target, owner: "o2"}).record(ctx, t0, failure))
	cooling, retryS, err = probe.remainingCooldown(ctx, t0)
	require.NoError(t, err)
	require.False(t, cooling)
	require.Zero(t, retryS)

	// Failure 3: trips cooldown step 0 (60s), seq=3.
	require.NoError(t, (relayHealth{claims: claims, target: target, owner: "o3"}).record(ctx, t0, failure))
	var row relayClaim
	require.NoError(t, probe.query(ctx).Take(&row).Error)
	require.Equal(t, uint32(3), row.Seq)
	cooling, retryS, err = probe.remainingCooldown(ctx, t0)
	require.NoError(t, err)
	require.True(t, cooling)
	require.Equal(t, int64(60), retryS)

	// Ceil semantics on sub-second remainders (e.g. 1ms -> 1s, 1500ms -> 2s).
	cooling, retryS, err = probe.remainingCooldown(ctx, t0.Add(59*time.Second+999*time.Millisecond))
	require.NoError(t, err)
	require.True(t, cooling)
	require.Equal(t, int64(1), retryS)
	cooling, retryS, err = probe.remainingCooldown(ctx, t0.Add(58*time.Second+500*time.Millisecond))
	require.NoError(t, err)
	require.True(t, cooling)
	require.Equal(t, int64(2), retryS)

	// At expiry (60s): remainingCooldown returns false, 0, nil.
	t1 := t0.Add(60 * time.Second)
	cooling, retryS, err = probe.remainingCooldown(ctx, t1)
	require.NoError(t, err)
	require.False(t, cooling)
	require.Zero(t, retryS)

	// Half-open trial at seq=3 fails -> escalates to seq=4 (180s).
	trial4 := relayHealth{claims: claims, target: target, owner: "o4"}
	ok, err := trial4.available(ctx, t1, true)
	require.NoError(t, err)
	require.True(t, ok)
	require.NoError(t, trial4.record(ctx, t1, failure))
	require.NoError(t, probe.query(ctx).Take(&row).Error)
	require.Equal(t, uint32(4), row.Seq)
	cooling, retryS, err = probe.remainingCooldown(ctx, t1)
	require.NoError(t, err)
	require.True(t, cooling)
	require.Equal(t, int64(180), retryS)

	// Half-open trial at seq=4 encounters non-communication error -> releases lease WITHOUT escalating seq!
	t2 := t1.Add(180 * time.Second)
	trial4NonComm := relayHealth{claims: claims, target: target, owner: "o4b"}
	ok, err = trial4NonComm.available(ctx, t2, true)
	require.NoError(t, err)
	require.True(t, ok)
	require.NoError(t, trial4NonComm.record(ctx, t2, oi.ErrRelayDenied))
	require.NoError(t, probe.query(ctx).Take(&row).Error)
	require.Equal(t, uint32(4), row.Seq)
	require.Empty(t, row.Receipt)

	// Another instance can immediately acquire the released half-open trial at seq=4, and a comm failure escalates to seq=5 (300s).
	trial5 := relayHealth{claims: claims, target: target, owner: "o5"}
	ok, err = trial5.available(ctx, t2, true)
	require.NoError(t, err)
	require.True(t, ok)
	require.NoError(t, trial5.record(ctx, t2, failure))
	require.NoError(t, probe.query(ctx).Take(&row).Error)
	require.Equal(t, uint32(5), row.Seq)
	cooling, retryS, err = probe.remainingCooldown(ctx, t2)
	require.NoError(t, err)
	require.True(t, cooling)
	require.Equal(t, int64(300), retryS)

	// Further failed half-open trial at seq=5 remains capped at seq=5 and 300s.
	t3 := t2.Add(300 * time.Second)
	trial6 := relayHealth{claims: claims, target: target, owner: "o6"}
	ok, err = trial6.available(ctx, t3, true)
	require.NoError(t, err)
	require.True(t, ok)
	require.NoError(t, trial6.record(ctx, t3, failure))
	require.NoError(t, probe.query(ctx).Take(&row).Error)
	require.Equal(t, uint32(5), row.Seq)
	cooling, retryS, err = probe.remainingCooldown(ctx, t3)
	require.NoError(t, err)
	require.True(t, cooling)
	require.Equal(t, int64(300), retryS)

	// Single success at seq=5 clears row completely and resets streak & backoff to 0.
	t4 := t3.Add(300 * time.Second)
	trialWin := relayHealth{claims: claims, target: target, owner: "o7"}
	ok, err = trialWin.available(ctx, t4, true)
	require.NoError(t, err)
	require.True(t, ok)
	require.NoError(t, trialWin.record(ctx, t4, nil))
	var count int64
	require.NoError(t, probe.query(ctx).Count(&count).Error)
	require.Zero(t, count)

	// Disabled target and canceled context fail closed on remainingCooldown.
	disabled := probe
	disabled.target.Enabled = false
	cooling, retryS, err = disabled.remainingCooldown(ctx, t4)
	require.ErrorIs(t, err, oi.ErrRelayDenied)
	require.False(t, cooling)
	require.Zero(t, retryS)

	canceledCtx, cancel := context.WithCancel(ctx)
	cancel()
	cooling, retryS, err = probe.remainingCooldown(canceledCtx, t4)
	require.ErrorIs(t, err, oi.ErrRelayDenied)
	require.False(t, cooling)
	require.Zero(t, retryS)
}

func TestRelayHealthConfigAndEnvClamping(t *testing.T) {
	t.Setenv("OCTO_RELAY_COOLDOWN_STEPS", "2s, 45s, 900s")
	require.Equal(t, []time.Duration{10 * time.Second, 45 * time.Second, 300 * time.Second}, resolveRelayCooldownSteps(nil))

	t.Setenv("OCTO_RELAY_COOLDOWN_STEPS", "not-a-duration")
	require.Equal(t, DefaultRelayCooldownSteps, resolveRelayCooldownSteps(nil))

	cfg := &RelayHealthConfig{CooldownSteps: []time.Duration{1 * time.Second, 120 * time.Second, 600 * time.Second}}
	require.Equal(t, []time.Duration{10 * time.Second, 120 * time.Second, 300 * time.Second}, resolveRelayCooldownSteps(cfg))

	// Verify recordWithConfig uses custom clamped steps.
	ctx := t.Context()
	file := filepath.Join(t.TempDir(), "claims.db")
	claims := openNativeClaims(t, file)
	sql, err := os.ReadFile("../../../migrations/sqlite/000087_octo_relay_runtime.up.sql")
	require.NoError(t, err)
	require.NoError(t, claims.db.Exec(string(sql)).Error)
	require.NoError(t, claims.db.Exec("ALTER TABLE octo_relay_claims ADD COLUMN confirmed_at BIGINT NOT NULL DEFAULT 0").Error)

	target := oi.RelayTarget{TenantID: 1, ID: "cfg-target", AccountID: "conn", ConnectionRevision: "v1", Enabled: true, Revision: 1}
	failure := &apiStatusError{Status: 502}
	t0 := time.Unix(1_700_000_000, 0).UTC()
	for i := range 3 {
		h := relayHealth{claims: claims, target: target, owner: string(rune('a' + i))}
		require.NoError(t, h.recordWithConfig(ctx, t0, failure, cfg))
	}
	cooling, retryS, err := (relayHealth{claims: claims, target: target}).remainingCooldown(ctx, t0)
	require.NoError(t, err)
	require.True(t, cooling)
	require.Equal(t, int64(10), retryS) // 1s clamped to 10s
}
