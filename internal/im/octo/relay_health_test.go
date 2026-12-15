package octo

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	oi "github.com/Tencent/WeKnora/internal/octointegration"
	"github.com/stretchr/testify/require"
)

func TestRelayHealthGate(t *testing.T) {
	f := newRelayFlow(t)
	ctx, db := t.Context(), f.a.db
	target := oi.RelayTarget{TenantID: 1, ID: "one", Revision: 1, AccountID: "a", ConnectionRevision: "v1", Enabled: true}
	now := time.Now().Truncate(time.Second)
	reserve := func(target oi.RelayTarget, at time.Time) *relayHealth {
		h, err := reserveHealth(ctx, db, target, at)
		require.NoError(t, err)
		return h
	}
	stale := reserve(target, now)
	for _, err := range []error{context.Canceled, oi.ErrRelayDenied, errors.Join(ErrRelayWriteUnknown, errAPIUnavailable), &apiStatusError{Status: 403}, &apiStatusError{Status: 429}} {
		h := reserve(target, now)
		h.observe(ctx, err, false)
		require.False(t, h.failed.Load())
		require.NoError(t, h.finish(ctx, now))
	}
	for i := 0; i < 3; i++ {
		h := reserve(target, now)
		require.EqualValues(t, i, h.row.Seq)
		h.observe(ctx, &apiStatusError{Status: 503}, false)
		h.observe(ctx, errAPIUnavailable, false)
		require.NoError(t, h.finish(ctx, now))
	}
	require.False(t, stale.current(ctx))
	stale.observe(ctx, nil, true)
	require.NoError(t, stale.finish(ctx, now))
	_, err := reserveHealth(ctx, db, target, now.Add(299*time.Second))
	require.ErrorIs(t, err, errRelayCooling)
	for i := range 4 {
		other := target
		switch i {
		case 0:
			other.AccountID = "b"
		case 1:
			other.TenantID++
		case 2:
			other.Revision++
		case 3:
			other.ConnectionRevision = "v2"
		}
		require.Zero(t, reserve(other, now).row.Seq)
	}
	now = now.Add(5 * time.Minute)
	disabled := target
	disabled.Enabled = false
	_, err = reserveHealth(ctx, db, disabled, now)
	require.ErrorIs(t, err, oi.ErrRelayDenied)
	probe := reserve(target, now)
	require.True(t, probe.current(ctx))
	_, err = reserveHealth(ctx, db, target, now)
	require.ErrorIs(t, err, errRelayCooling)
	probe.observe(ctx, errAPIUnavailable, false)
	require.NoError(t, probe.finish(ctx, now))
	_, err = reserveHealth(ctx, db, target, now.Add(time.Minute))
	require.ErrorIs(t, err, errRelayCooling)
	now = now.Add(5 * time.Minute)
	recovered := reserve(target, now)
	recovered.observe(ctx, nil, true)
	require.NoError(t, recovered.finish(ctx, now))
	require.Zero(t, reserve(target, now).row.Seq)
	require.Zero(t, f.asks.Load())
	require.Zero(t, f.creates.Load())
}

func TestRelayHealthForegroundOnly(t *testing.T) {
	f := newRelayFlow(t)
	path := f.activate(t, "Example", "expert_bot")
	upstream := f.platform(t)
	transport := newRelayTransportTest(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/v1/bot/groups/"+testRelayGroup) {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		upstream(w, r)
	})
	f.a.api.base = transport.api.base
	f.a.api.http = transport.api.http
	for i := 0; i < 3; i++ {
		in := f.question(t, strconv.Itoa(901+i), "alice", "Example 如何配置")
		handled, err := f.run(t, in)
		require.True(t, handled)
		require.Error(t, err)
	}
	var row relayClaim
	require.NoError(t, f.a.db.Where("kind=?", "health").Take(&row).Error)
	require.EqualValues(t, 3, row.Seq)
	in := f.question(t, "905", "alice", "Example 如何配置")
	var answers []string
	in.Reply = func(_ context.Context, text string) error { answers = append(answers, text); return nil }
	handled, err := f.run(t, in)
	require.True(t, handled)
	require.ErrorIs(t, err, ErrRelayWriteUnknown)
	require.Len(t, answers, 1)
	require.Contains(t, answers[0], "通信暂不可用")
	f.adminRequest(t, "POST", path+"/pause", map[string]any{"revision": 3})
	handled, err = f.run(t, f.question(t, "906", "alice", "Example 如何配置"))
	require.NoError(t, err)
	require.False(t, handled)
	require.Zero(t, f.asks.Load())
	require.Zero(t, f.creates.Load())
}
