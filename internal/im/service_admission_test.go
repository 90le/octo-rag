package im

import (
	"context"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/common/redislock"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

type queuedStateSessions struct {
	*bridgeSessions
	queue      *qaQueue
	snapshots  []*types.SessionLastRequestState
	admissions []int64
}

func (s *queuedStateSessions) UpdateSessionLastRequestState(_ context.Context, _ string, state *types.SessionLastRequestState) error {
	s.snapshots = append(s.snapshots, state)
	s.admissions = append(s.admissions, s.queue.Metrics().TotalEnqueued)
	return nil
}

func TestIMLastRequestStateOnlyAfterSuccessfulAdmission(t *testing.T) {
	f := newBridgeFixture(t)
	queue := f.service.qaQueue
	queue.maxSize = 1
	recorder := &queuedStateSessions{bridgeSessions: f.sessions, queue: queue}
	f.service.sessionService = recorder
	agent := f.service.agentService.(*stubIMAgentService).agent
	agent.Config.ModelID = "accepted"
	f.send(t, f.input(t, "owner", "group", "first"))
	require.Equal(t, []int64{1}, recorder.admissions)
	require.Len(t, recorder.snapshots, 1)
	require.Equal(t, "accepted", recorder.snapshots[0].ModelID)
	agent.Config.ModelID = "rejected"
	f.send(t, f.input(t, "owner", "group", "rejected full"))
	require.Equal(t, int64(1), queue.Metrics().TotalRejected)
	queue.maxSize = 2
	queue.maxPerUser = 1
	f.send(t, f.input(t, "owner", "group", "rejected per user"))
	require.Equal(t, int64(2), queue.Metrics().TotalRejected)
	queue.Stop()
	f.send(t, f.input(t, "owner", "group", "rejected closed"))
	require.Len(t, recorder.snapshots, 1)
	require.Equal(t, []int64{1}, recorder.admissions)
	require.Equal(t, "accepted", recorder.snapshots[0].ModelID)
	require.True(t, queue.Remove(queue.queue[0].userKey))
}

func TestWSLeaderScriptsRetainCurrentOwner(t *testing.T) {
	server := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: server.Addr()})
	t.Cleanup(func() { _ = client.Close() })
	first := &Service{redis: client, instanceID: "first"}
	other := &Service{redis: client, instanceID: "other"}
	const id = "channel"
	key := RedisKeyLeader + id
	require.True(t, first.tryAcquireWSLeader(id))
	require.False(t, other.tryAcquireWSLeader(id))
	server.FastForward(time.Second)
	renewed, err := redislock.Renew(t.Context(), client, key, other.instanceID, wsLeaderTTL)
	require.NoError(t, err)
	require.False(t, renewed)
	require.Equal(t, wsLeaderTTL-time.Second, server.TTL(key))
	renewed, err = redislock.Renew(t.Context(), client, key, first.instanceID, wsLeaderTTL)
	require.NoError(t, err)
	require.True(t, renewed)
	require.Equal(t, wsLeaderTTL, server.TTL(key))
	server.FastForward(wsLeaderTTL)
	require.True(t, other.tryAcquireWSLeader(id))
	first.releaseWSLeader(id)
	require.Equal(t, "other", client.Get(t.Context(), key).Val())
	other.releaseWSLeader(id)
	require.False(t, server.Exists(key))
}
