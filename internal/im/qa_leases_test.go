package im

import (
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

func TestLeaseQueueOwnership(t *testing.T) {
	for _, key := range []string{RedisKeyQueueUser + "example", RedisKeyGlobalGate} {
		t.Run(key, func(t *testing.T) {
			ctx := t.Context()
			s := miniredis.RunT(t)
			now := time.Now().UTC().Truncate(time.Second)
			s.SetTime(now)
			client := redis.NewClient(&redis.Options{Addr: s.Addr(), MaxRetries: -1})
			t.Cleanup(func() { _ = client.Close() })
			tick := func(dt time.Duration) { now = now.Add(dt); s.SetTime(now); s.FastForward(dt) }
			// One slot belongs to an old node and has no owner record.
			require.NoError(t, s.Set(key, "1"))
			update := func(owner, op string, expected bool) {
				lease := queueSlot{client: client, key: key, owner: owner, ttl: 5 * time.Minute}
				ok, err := lease.update(ctx, op, 3)
				require.NoError(t, err)
				require.Equal(t, expected, ok, owner+" "+op)
			}
			update("live", "acquire", true)
			update("live", "acquire", true)
			update("dead", "acquire", true)
			update("blocked", "acquire", false)
			for range 6 {
				tick(2 * time.Minute)
				update("live", "renew", true)
			}
			update("dead", "renew", false)
			update("replacement", "acquire", true)
			update("dead", "release", true)
			update("blocked", "acquire", false)
			update("live", "release", true)
			update("live", "release", true)
			update("replacement", "release", true)
			require.Equal(t, "1", client.Get(ctx, key).Val())
			tick(6 * time.Minute)
			update("new", "acquire", true)
			update("live", "renew", false)
			update("live", "release", true)
			require.Equal(t, "1", client.Get(ctx, key).Val())
			update("new", "release", true)
			require.Equal(t, "0", client.Get(ctx, key).Val())
		})
	}
}

func TestLeaseStopTargets(t *testing.T) {
	ctx := t.Context()
	s := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: s.Addr(), MaxRetries: -1})
	t.Cleanup(func() { _ = client.Close() })
	svc := &Service{redis: client}
	reader := &Service{redis: client}
	plain := RedisKeyInflight + "person"
	run := nativeRun{owner: "scope", id: "turn"}
	msg := run.member("answer")
	svc.publishNativeRun(ctx, run, "answer")
	require.NoError(t, client.Set(ctx, plain, "session:answer", inflightTTL).Err())
	renew := func(key, target, mode string, expected int) {
		ok, err := renewMapping.Run(ctx, client, []string{key}, target, mode, time.Now().Add(inflightTTL).Unix(), inflightTTL.Milliseconds()).Int()
		require.NoError(t, err)
		require.Equal(t, expected, ok)
	}
	for range 12 {
		s.FastForward(4 * time.Minute)
		renew(plain, "session:answer", "plain", 1)
		renew(run.key(), msg, "native", 1)
	}
	_, id, ok := reader.loadInflightMapping(ctx, "person")
	require.True(t, ok)
	require.Equal(t, "answer", id)
	require.Equal(t, []string{msg}, client.ZRange(ctx, run.key(), 0, -1).Val())
	require.NoError(t, client.Set(ctx, plain, "session:next", time.Minute).Err())
	renew(plain, "session:answer", "plain", 0)
	svc.clearInflightMapping(ctx, "person", "session", "answer")
	require.Equal(t, "session:next", client.Get(ctx, plain).Val())
	require.Equal(t, time.Minute, s.TTL(plain))
	svc.clearInflightMapping(withIMTurnState(ctx, func(s *imTurnState) { s.inflight = &inflightEntry{native: &run} }), "person", "session", "answer")
	renew(run.key(), msg, "native", 0)
	require.False(t, s.Exists(run.key()))
}
